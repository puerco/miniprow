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
	"strings"
	"sync"

	"github.com/chainguard-dev/clog"
	"github.com/google/go-github/v84/github"

	"github.com/carabiner-dev/miniprow/pkg/config"
)

// EventType enumerates the GitHub webhook events miniprow cares about.
// The string values match the X-Github-Event header.
type EventType string

// Event type constants match the X-Github-Event header values.
const (
	EventPullRequest       EventType = "pull_request"
	EventPullRequestReview EventType = "pull_request_review"
	EventIssueComment      EventType = "issue_comment"
	EventCheckSuite        EventType = "check_suite"
	EventCheckRun          EventType = "check_run"
	EventPush              EventType = "push"
)

// Event is a decoded webhook event handed to plugins. Exactly one of
// the typed fields is non-nil depending on Type.
type Event struct {
	Type         EventType
	Installation int64

	PullRequest       *github.PullRequestEvent
	PullRequestReview *github.PullRequestReviewEvent
	IssueComment      *github.IssueCommentEvent
	CheckSuite        *github.CheckSuiteEvent
	CheckRun          *github.CheckRunEvent
	Push              *github.PushEvent
}

// Label describes a GitHub label a plugin requires to function.
type Label struct {
	Name        string
	Color       string // hex color without leading '#'
	Description string
}

// LabelProvider is an optional interface plugins can implement to
// declare the labels they need. The registry ensures these labels
// exist on a repo before dispatching events.
type LabelProvider interface {
	Labels() []Label
}

// LabelAssertion is a single claim about what label state a plugin
// expects on a PR based on its current state.
type LabelAssertion struct {
	// Label is the GitHub label name.
	Label string

	// Required is true when the plugin believes this label should be
	// present, false when the plugin believes it should be absent.
	Required bool

	// Reason explains why (shown in the check run summary).
	Reason string
}

// PRAuditInfo holds the PR data needed for an audit. Callers populate
// it before passing it to Auditor.Audit.
type PRAuditInfo struct {
	Owner  string
	Repo   string
	Number int
	Author string
	SHA    string
}

// Auditor is an optional interface plugins implement to declare what
// label state they expect on a PR given its current status.
type Auditor interface {
	Audit(ctx context.Context, client *github.Client, pr PRAuditInfo, cfg *config.Config) ([]LabelAssertion, error)
}

// HelpProvider is an optional interface plugins can implement to
// supply help text for the /help command.
type HelpProvider interface {
	Help() string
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

	// ensuredLabels tracks repos where labels have already been
	// verified so we don't re-check on every event.
	labelMu       sync.Mutex
	ensuredLabels map[string]bool // key = "owner/repo"
}

// NewRegistry returns an empty registry.
func NewRegistry() *Registry {
	return &Registry{
		ensuredLabels: map[string]bool{},
	}
}

// InvalidateLabels drops the label-ensured cache for a repo, forcing
// a re-check on the next event. Wire to push events on main.
func (r *Registry) InvalidateLabels(owner, repo string) {
	r.labelMu.Lock()
	defer r.labelMu.Unlock()
	delete(r.ensuredLabels, owner+"/"+repo)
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

// Get returns the plugin with the given name, or nil if not registered.
func (r *Registry) Get(name string) Plugin {
	r.mu.RLock()
	defer r.mu.RUnlock()
	for _, p := range r.plugins {
		if p.Name() == name {
			return p
		}
	}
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

// CollectAudit runs Audit on every registered plugin that implements
// Auditor and is enabled in cfg, returning the merged assertions.
func (r *Registry) CollectAudit(ctx context.Context, client *github.Client, pr PRAuditInfo, cfg *config.Config) []LabelAssertion {
	r.mu.RLock()
	snapshot := slices.Clone(r.plugins)
	r.mu.RUnlock()

	log := clog.FromContext(ctx)
	var out []LabelAssertion
	for _, p := range snapshot {
		if !cfg.HasPlugin(p.Name()) {
			continue
		}
		a, ok := p.(Auditor)
		if !ok {
			continue
		}
		assertions, err := a.Audit(ctx, client, pr, cfg)
		if err != nil {
			log.ErrorContext(ctx, "audit failed", "plugin", p.Name(), "err", err)
			continue
		}
		out = append(out, assertions...)
	}
	return out
}

// EvaluateAudit checks assertions against the actual labels on a PR.
// Returns lists of unsatisfied required labels and present-but-forbidden
// labels, each with their reasons.
func EvaluateAudit(assertions []LabelAssertion, actualLabels map[string]struct{}) (missingRequired []LabelAssertion, presentForbidden []LabelAssertion) {
	// Collect the strongest assertion per label. If ANY plugin requires
	// it, it's required. If ANY plugin forbids it, it's forbidden.
	required := map[string][]string{}  // label -> reasons
	forbidden := map[string][]string{} // label -> reasons
	for _, a := range assertions {
		lower := strings.ToLower(a.Label)
		if a.Required {
			required[lower] = append(required[lower], a.Reason)
		} else {
			forbidden[lower] = append(forbidden[lower], a.Reason)
		}
	}

	for label, reasons := range required {
		if _, ok := actualLabels[label]; !ok {
			missingRequired = append(missingRequired, LabelAssertion{
				Label:    label,
				Required: true,
				Reason:   strings.Join(reasons, "; "),
			})
		}
	}
	for label, reasons := range forbidden {
		if _, ok := actualLabels[label]; ok {
			presentForbidden = append(presentForbidden, LabelAssertion{
				Label:    label,
				Required: false,
				Reason:   strings.Join(reasons, "; "),
			})
		}
	}
	return missingRequired, presentForbidden
}

// RequiredLabels collects the labels declared by all registered plugins
// that implement LabelProvider and are enabled in cfg.
func (r *Registry) RequiredLabels(cfg *config.Config) []Label {
	r.mu.RLock()
	defer r.mu.RUnlock()
	seen := map[string]bool{}
	var out []Label
	for _, p := range r.plugins {
		if !cfg.HasPlugin(p.Name()) {
			continue
		}
		lp, ok := p.(LabelProvider)
		if !ok {
			continue
		}
		for _, l := range lp.Labels() {
			if !seen[l.Name] {
				seen[l.Name] = true
				out = append(out, l)
			}
		}
	}
	return out
}

// EnsureLabels creates any missing labels on a repo. It is called once
// per repo and cached until InvalidateLabels is called.
func (r *Registry) EnsureLabels(ctx context.Context, client ClientFactory, installID int64, owner, repo string, cfg *config.Config) {
	key := owner + "/" + repo
	r.labelMu.Lock()
	if r.ensuredLabels[key] {
		r.labelMu.Unlock()
		return
	}
	r.labelMu.Unlock()

	log := clog.FromContext(ctx)
	required := r.RequiredLabels(cfg)
	if len(required) == 0 {
		return
	}

	gh, err := client.InstallationClient(ctx, installID)
	if err != nil {
		log.ErrorContext(ctx, "ensuring labels: creating client", "err", err)
		return
	}

	// Fetch existing labels (paginated).
	existing := map[string]bool{}
	opt := &github.ListOptions{PerPage: 100}
	for {
		labels, resp, err := gh.Issues.ListLabels(ctx, owner, repo, opt)
		if err != nil {
			log.ErrorContext(ctx, "ensuring labels: listing labels", "err", err)
			return
		}
		for _, l := range labels {
			existing[l.GetName()] = true
		}
		if resp == nil || resp.NextPage == 0 {
			break
		}
		opt.Page = resp.NextPage
	}

	for _, l := range required {
		if existing[l.Name] {
			continue
		}
		_, _, err := gh.Issues.CreateLabel(ctx, owner, repo, &github.Label{
			Name:        github.Ptr(l.Name),
			Color:       github.Ptr(l.Color),
			Description: github.Ptr(l.Description),
		})
		if err != nil {
			log.ErrorContext(ctx, "ensuring labels: creating label", "label", l.Name, "err", err)
			continue
		}
		log.InfoContext(ctx, "created missing label", "repo", key, "label", l.Name)
	}

	r.labelMu.Lock()
	r.ensuredLabels[key] = true
	r.labelMu.Unlock()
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
