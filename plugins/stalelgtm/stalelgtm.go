// SPDX-FileCopyrightText: Copyright 2025 Carabiner Systems, Inc
// SPDX-License-Identifier: Apache-2.0

// Package stalelgtm implements Prow's stale-lgtm behaviour: whenever a
// pull request receives new commits on its head (pull_request action
// `synchronize`), the `lgtm` label is removed. Reviewers must re-lgtm
// the updated diff before merge can proceed.
package stalelgtm

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/chainguard-dev/clog"

	"github.com/carabiner-dev/miniprow/pkg/config"
	"github.com/carabiner-dev/miniprow/pkg/plugins"
)

// Label is the label removed on new commits.
const Label = "lgtm"

// Name is the plugin's registry identifier.
const Name = "stale-lgtm"

// Plugin implements plugins.Plugin.
type Plugin struct {
	factory plugins.ClientFactory
}

// New returns a stale-lgtm plugin bound to the provided client factory.
func New(factory plugins.ClientFactory) *Plugin {
	return &Plugin{factory: factory}
}

// Name implements plugins.Plugin.
func (*Plugin) Name() string { return Name }

// Help implements plugins.HelpProvider.
func (*Plugin) Help() string {
	return `**stale-lgtm** — Removes stale lgtm on new commits

When new commits are pushed to a PR, the ` + "`lgtm`" + ` label is automatically removed. Reviewers must re-review and ` + "`/lgtm`" + ` again after the update.`
}

// Handles implements plugins.Plugin.
func (*Plugin) Handles(t plugins.EventType) bool {
	return t == plugins.EventPullRequest
}

// Handle implements plugins.Plugin.
func (p *Plugin) Handle(ctx context.Context, ev *plugins.Event, _ *config.Config) error {
	pr := ev.PullRequest
	if pr == nil {
		return errors.New("pull request payload missing")
	}
	if pr.GetAction() != "synchronize" {
		return nil
	}

	owner := pr.GetRepo().GetOwner().GetLogin()
	repo := pr.GetRepo().GetName()
	number := pr.GetNumber()

	log := clog.FromContext(ctx).With(
		"repo", owner+"/"+repo,
		"pr", number,
	)
	ctx = clog.WithLogger(ctx, log)

	client, err := p.factory.InstallationClient(ctx, ev.Installation)
	if err != nil {
		return fmt.Errorf("creating installation client: %w", err)
	}

	resp, err := client.Issues.RemoveLabelForIssue(ctx, owner, repo, number, Label)
	if resp != nil && resp.StatusCode == http.StatusNotFound {
		return nil
	}
	if err != nil {
		return fmt.Errorf("removing %q label: %w", Label, err)
	}
	log.InfoContext(ctx, "removed stale lgtm label")
	return nil
}
