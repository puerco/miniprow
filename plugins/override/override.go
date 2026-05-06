// SPDX-FileCopyrightText: Copyright 2025 Carabiner Systems, Inc
// SPDX-License-Identifier: Apache-2.0

// Package override implements the /override slash command. An
// "/override" comment on a PR tells miniprow to ignore failing check
// runs (except the miniprow check itself) when evaluating merge
// readiness. "/override cancel" removes the override.
//
// The override state is tracked via the "override/checks" label.
// Only users listed in the override.allow config may use this command.
package override

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/chainguard-dev/clog"
	"github.com/google/go-github/v84/github"

	"github.com/carabiner-dev/miniprow/pkg/commands"
	"github.com/carabiner-dev/miniprow/pkg/config"
	"github.com/carabiner-dev/miniprow/pkg/plugins"
)

// Label is the GitHub label used to track an active override.
const Label = "override/checks"

// Name is the plugin's registry identifier.
const Name = "override"

// Plugin implements plugins.Plugin.
type Plugin struct {
	factory plugins.ClientFactory
}

// New returns an override plugin.
func New(factory plugins.ClientFactory) *Plugin {
	return &Plugin{factory: factory}
}

// Name implements plugins.Plugin.
func (*Plugin) Name() string { return Name }

// Help implements plugins.HelpProvider.
func (*Plugin) Help() string {
	return `**override** — Bypass failing checks

**Commands:**
- ` + "`/override`" + ` — overrides all failing check runs (except the miniprow check), allowing merge
- ` + "`/override cancel`" + ` — removes the override

**Who can use it:** only users listed in ` + "`override.allow`" + ` in ` + "`.miniprow.yaml`" + `.
When the allow list is empty, the command is disabled for everyone.`
}

// Labels implements plugins.LabelProvider.
func (*Plugin) Labels() []plugins.Label {
	return []plugins.Label{{
		Name:        Label,
		Color:       "f9d0c4",
		Description: "Overrides failing check runs, allowing merge despite failures",
	}}
}

// Handles implements plugins.Plugin.
func (*Plugin) Handles(t plugins.EventType) bool {
	return t == plugins.EventIssueComment
}

// Handle implements plugins.Plugin.
func (p *Plugin) Handle(ctx context.Context, ev *plugins.Event, cfg *config.Config) error {
	ic := ev.IssueComment
	if ic == nil {
		return errors.New("issue comment payload missing")
	}
	if !ic.GetIssue().IsPullRequest() {
		return nil
	}
	if ic.GetAction() != "created" {
		return nil
	}

	cmds := commands.Parse(ic.GetComment().GetBody())
	var cmd *commands.Command
	for i := range cmds {
		if cmds[i].Name == Name {
			cmd = &cmds[i]
			break
		}
	}
	if cmd == nil {
		return nil
	}

	owner := ic.GetRepo().GetOwner().GetLogin()
	repo := ic.GetRepo().GetName()
	number := ic.GetIssue().GetNumber()
	commenter := ic.GetComment().GetUser().GetLogin()

	log := clog.FromContext(ctx).With(
		"repo", owner+"/"+repo,
		"pr", number,
		"commenter", commenter,
	)
	ctx = clog.WithLogger(ctx, log)

	client, err := p.factory.InstallationClient(ctx, ev.Installation)
	if err != nil {
		return fmt.Errorf("creating installation client: %w", err)
	}

	if !inAllowList(cfg.Override.Allow, commenter) {
		log.InfoContext(ctx, "rejecting /override: user not in allow list")
		return postComment(ctx, client, owner, repo, number,
			fmt.Sprintf("@%s: you are not authorized to /override. Only users in the `override.allow` list may use this command.", commenter))
	}

	if cmd.Cancel {
		log.InfoContext(ctx, "removing override")
		return removeLabel(ctx, client, owner, repo, number, Label)
	}

	// Check if branch protection would block the merge even with an
	// override. The REST merge API returns 403 when enforce_admins is
	// true and any check (even non-required) is failing.
	blocked, warning := overrideBlocked(ctx, client, owner, repo)
	if blocked {
		log.InfoContext(ctx, "rejecting /override: branch protection blocks it", "reason", warning)
		return postComment(ctx, client, owner, repo, number,
			fmt.Sprintf("@%s: /override cannot be applied. %s\n\nTo use /override, disable `enforce_admins` in branch protection.", commenter, warning))
	}

	log.InfoContext(ctx, "applying override")
	if err := addLabel(ctx, client, owner, repo, number, Label); err != nil {
		return err
	}

	// Post a warning if we couldn't verify branch protection.
	if warning != "" {
		return postComment(ctx, client, owner, repo, number,
			fmt.Sprintf("@%s: override applied. **Note:** %s", commenter, warning))
	}
	return nil
}

// overrideBlocked checks if branch protection on the default branch
// has enforce_admins enabled, which would cause the REST merge API to
// reject merges when any check (even non-required) is failing.
func overrideBlocked(ctx context.Context, client *github.Client, owner, repo string) (blocked bool, reason string) {
	prot, resp, err := client.Repositories.GetBranchProtection(ctx, owner, repo, "main")
	if err != nil {
		if resp != nil && resp.StatusCode == http.StatusNotFound {
			// No branch protection — override will work.
			return false, ""
		}
		// 403 or other error — we can't read branch protection.
		// Allow the override but warn that it may not work.
		return false, "warning: cannot verify branch protection settings (the app lacks admin permission). If `enforce_admins` is enabled and a non-required check is failing, the merge will still be rejected by GitHub."
	}
	if prot.GetEnforceAdmins().Enabled {
		return true, "Branch protection has `enforce_admins` enabled. The REST merge API will reject the merge if any check (even non-required) is failing."
	}
	return false, ""
}

// IsOverridden reports whether the override/checks label is present
// in the given label set.
func IsOverridden(labels map[string]struct{}) bool {
	_, ok := labels[strings.ToLower(Label)]
	return ok
}

func inAllowList(list []string, user string) bool {
	for _, u := range list {
		if strings.EqualFold(u, user) {
			return true
		}
	}
	return false
}

func addLabel(ctx context.Context, client *github.Client, owner, repo string, number int, label string) error {
	_, resp, err := client.Issues.AddLabelsToIssue(ctx, owner, repo, number, []string{label})
	if err != nil {
		return fmt.Errorf("adding %q label: %w", label, err)
	}
	if resp != nil && resp.StatusCode >= http.StatusBadRequest {
		return fmt.Errorf("adding %q label: unexpected status %d", label, resp.StatusCode)
	}
	return nil
}

func removeLabel(ctx context.Context, client *github.Client, owner, repo string, number int, label string) error {
	resp, err := client.Issues.RemoveLabelForIssue(ctx, owner, repo, number, label)
	if resp != nil && resp.StatusCode == http.StatusNotFound {
		return nil
	}
	if err != nil {
		return fmt.Errorf("removing %q label: %w", label, err)
	}
	return nil
}

func postComment(ctx context.Context, client *github.Client, owner, repo string, number int, body string) error {
	_, _, err := client.Issues.CreateComment(ctx, owner, repo, number, &github.IssueComment{
		Body: github.Ptr(body),
	})
	if err != nil {
		return fmt.Errorf("posting comment: %w", err)
	}
	return nil
}
