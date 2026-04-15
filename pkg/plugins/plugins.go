// SPDX-FileCopyrightText: Copyright 2025 Carabiner Systems, Inc
// SPDX-License-Identifier: Apache-2.0

// Package plugins defines the miniprow plugin contract and a registry
// that dispatches GitHub webhook events to subscribed plugins. The
// registry is transport-agnostic: the core webhook handler decodes the
// raw payload into a go-github event struct and hands it to Dispatch.
//
// Plugins implementing this interface do the actual work they interpret
// comments, apply labels, evaluating the merge conditions, etc. Each
// plugin declares the event  types it consumes; the registry delivers
// only wghen those events are received from github.
package plugins

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"

	"github.com/chainguard-dev/clog"
	"github.com/google/go-github/v73/github"

	"github.com/carabiner-dev/miniprow/pkg/config"
)

// EventType enumerates the GitHub webhook events miniprow cares about.
// The string values match the X-Github-Event header.
type EventType string

// Event type constants match the X-Github-Event header values.
const (
	EventPullRequest  EventType = "pull_request"
	EventIssueComment EventType = "issue_comment"
	EventCheckSuite   EventType = "check_suite"
	EventCheckRun     EventType = "check_run"
	EventPush         EventType = "push"
)

// Event is a decoded webhook event handed to plugins. Exactly one of
// the typed fields is non-nil depending on Type.
type Event struct {
	Type         EventType
	Installation int64

	PullRequest  *github.PullRequestEvent
	IssueComment *github.IssueCommentEvent
	CheckSuite   *github.CheckSuiteEvent
	CheckRun     *github.CheckRunEvent
	Push         *github.PushEvent
}

// Plugin is the interface every miniprow plugin implements.
type Plugin interface {
	// Name is the plugin's stable identifier as used in config
	// (.miniprow.yaml plugins: [name, ...]).
	Name() string

	// Handles reports whether the plugin consumes the given event type.
	Handles(EventType) bool

	// Handle processes an event. The provided context carries a
	// configured clog logger scoped to the event.
	Handle(ctx context.Context, ev *Event, cfg *config.Config) error
}

// Registry stores plugins and dispatches events to the subscribed ones.
// It is safe for concurrent use.
type Registry struct {
	mu      sync.RWMutex
	plugins []Plugin
}

// NewRegistry returns an empty registry.
func NewRegistry() *Registry {
	return &Registry{}
}

// Register adds a plugin. It is an error to register two plugins with
// the same Name().
func (r *Registry) Register(p Plugin) error {
	if p == nil {
		return errors.New("nil plugin")
	}
	name := p.Name()
	if name == "" {
		return errors.New("plugin has empty name")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, existing := range r.plugins {
		if existing.Name() == name {
			return fmt.Errorf("plugin %q already registered", name)
		}
	}
	r.plugins = append(r.plugins, p)
	return nil
}

// Names returns the names of registered plugins in registration order.
func (r *Registry) Names() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]string, 0, len(r.plugins))
	for _, p := range r.plugins {
		out = append(out, p.Name())
	}
	return out
}

// Dispatch delivers ev to every registered plugin that (a) declares it
// handles ev.Type and (b) is enabled in cfg.Plugins. Plugins run
// sequentially in registration order; an error from one plugin is
// logged but does not short-circuit the rest.
func (r *Registry) Dispatch(ctx context.Context, ev *Event, cfg *config.Config) {
	if ev == nil || cfg == nil {
		return
	}
	r.mu.RLock()
	snapshot := slices.Clone(r.plugins)
	r.mu.RUnlock()

	log := clog.FromContext(ctx)
	for _, p := range snapshot {
		if !p.Handles(ev.Type) {
			continue
		}
		if !cfg.HasPlugin(p.Name()) {
			continue
		}
		plog := log.With("plugin", p.Name())
		pctx := clog.WithLogger(ctx, plog)
		if err := p.Handle(pctx, ev, cfg); err != nil {
			plog.ErrorContext(pctx, "plugin handler failed", "err", err)
		}
	}
}
