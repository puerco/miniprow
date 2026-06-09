// SPDX-FileCopyrightText: Copyright 2025 Carabiner Systems, Inc
// SPDX-License-Identifier: Apache-2.0

// Package verify implements the /verify slash command, an on-demand
// re-evaluation of a pull request's merge requirements. Unlike the normal
// event-driven flow — which communicates only through the `miniprow`
// check run — /verify posts a human-readable comment summarising what is
// still missing, and force-merges the PR when every condition is met
// (useful when miniprow was left stuck and never retried a ready PR).
//
//	/verify          full sweep: re-evaluate everything, merge if ready,
//	                 else post a summary of what is missing
//	/verify labels   audit the label conditions and report them (read-only)
//	/verify policy   re-evaluate the AMPEL policies (handled by the policy
//	                 plugin; this plugin leaves it alone)
package verify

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
	"github.com/carabiner-dev/miniprow/pkg/owners"
	"github.com/carabiner-dev/miniprow/pkg/plugins"
	"github.com/carabiner-dev/miniprow/plugins/mergestatus"
)

// Name is the plugin's registry identifier.
const Name = "verify"

// Subcommand arguments accepted after /verify.
const (
	argLabels = "labels"
	argPolicy = "policy"
)

// TreeProvider yields an OWNERS Tree for a repository (used to authorize
// the commenter).
type TreeProvider interface {
	Tree(ctx context.Context, installID int64, owner, repo string) (*owners.Tree, error)
}

// MergeVerifier evaluates merge readiness and force-merges a ready PR. It
// is satisfied by *mergestatus.Plugin; the interface keeps this plugin
// testable without a live merge engine.
type MergeVerifier interface {
	Evaluate(ctx context.Context, client *github.Client, owner, repo string, number int, cfg *config.Config) (*mergestatus.Readiness, error)
	Verify(ctx context.Context, client *github.Client, owner, repo string, number int, cfg *config.Config) (*mergestatus.Readiness, bool, error)
}

// Plugin implements plugins.Plugin.
type Plugin struct {
	factory plugins.ClientFactory
	trees   TreeProvider
	merger  MergeVerifier
}

// New returns a verify plugin. merger is the merge-status plugin, which
// owns the authoritative readiness computation and merge logic.
func New(factory plugins.ClientFactory, trees TreeProvider, merger MergeVerifier) *Plugin {
	return &Plugin{factory: factory, trees: trees, merger: merger}
}

// Name implements plugins.Plugin.
func (*Plugin) Name() string { return Name }

// Help implements plugins.HelpProvider.
func (*Plugin) Help() string {
	return `**verify** — On-demand merge verification

Re-evaluates a PR's merge requirements and reports what is missing. Handy when miniprow appears stuck.

**Commands:**
- ` + "`/verify`" + ` — re-evaluates every requirement; merges the PR if all conditions are met, otherwise posts a summary of what is missing
- ` + "`/verify labels`" + ` — audits the label conditions and reports them (does not change anything)
- ` + "`/verify policy`" + ` — re-evaluates the AMPEL policies

**Who can use it:** the PR author, or anyone listed as a reviewer or approver in OWNERS for the changed files (repo admins too).`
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
	if !ic.GetIssue().IsPullRequest() || ic.GetAction() != "created" {
		return nil
	}

	cmd := findVerify(ic.GetComment().GetBody())
	if cmd == nil {
		return nil
	}

	owner := ic.GetRepo().GetOwner().GetLogin()
	repo := ic.GetRepo().GetName()
	number := ic.GetIssue().GetNumber()
	commenter := ic.GetComment().GetUser().GetLogin()
	author := ic.GetIssue().GetUser().GetLogin()

	log := clog.FromContext(ctx).With("repo", owner+"/"+repo, "pr", number, "commenter", commenter)
	ctx = clog.WithLogger(ctx, log)

	sub := ""
	if len(cmd.Args) > 0 {
		sub = strings.ToLower(cmd.Args[0])
	}

	// Policy re-evaluation is owned by the policy plugin, which self-triggers
	// on the same comment. Nothing to do here (and no auth: it mirrors
	// /retest, which is unauthenticated).
	if sub == argPolicy {
		return nil
	}
	if sub != "" && sub != argLabels {
		client, err := p.factory.InstallationClient(ctx, ev.Installation)
		if err != nil {
			return fmt.Errorf("creating installation client: %w", err)
		}
		return postComment(ctx, client, owner, repo, number,
			fmt.Sprintf("@%s: unknown `/verify` subcommand %q. Use `/verify`, `/verify labels`, or `/verify policy`.", commenter, sub))
	}

	client, err := p.factory.InstallationClient(ctx, ev.Installation)
	if err != nil {
		return fmt.Errorf("creating installation client: %w", err)
	}

	if ic.GetIssue().GetState() == "closed" {
		return postComment(ctx, client, owner, repo, number,
			fmt.Sprintf("@%s: this PR is closed, so there is nothing to verify.", commenter))
	}

	// Authorize: PR author, OWNERS reviewer/approver, or repo admin.
	if !strings.EqualFold(commenter, author) {
		isAdmin := cfg.AreAdminsApprovers() && plugins.IsRepoAdmin(ctx, client, owner, repo, commenter)
		allowed, err := p.isOWNERSMember(ctx, ev.Installation, client, owner, repo, number, commenter)
		if err != nil {
			return fmt.Errorf("checking OWNERS membership: %w", err)
		}
		if !allowed && !isAdmin {
			log.InfoContext(ctx, "rejecting /verify: not the PR author, an OWNERS member, or an admin")
			return postComment(ctx, client, owner, repo, number,
				fmt.Sprintf("@%s: only the PR author, OWNERS reviewers/approvers, or repo admins may use `/verify`.", commenter))
		}
	}

	if sub == argLabels {
		return p.verifyLabels(ctx, client, owner, repo, number, cfg)
	}
	return p.verifyAll(ctx, client, owner, repo, number, cfg)
}

// verifyLabels audits the label conditions and reports them. It is
// read-only: it never applies or removes labels.
func (p *Plugin) verifyLabels(ctx context.Context, client *github.Client, owner, repo string, number int, cfg *config.Config) error {
	rd, err := p.merger.Evaluate(ctx, client, owner, repo, number, cfg)
	if err != nil {
		return fmt.Errorf("evaluating labels: %w", err)
	}

	issues := rd.LabelIssues()
	var b strings.Builder
	b.WriteString("### Label audit\n\n")
	if len(issues) == 0 {
		b.WriteString(":white_check_mark: All label conditions are satisfied.\n")
	} else {
		b.WriteString("The following label conditions are not met:\n\n")
		for _, s := range issues {
			fmt.Fprintf(&b, "- :warning: %s\n", s)
		}
	}
	return postComment(ctx, client, owner, repo, number, b.String())
}

// verifyAll re-evaluates every requirement, merging the PR when ready and
// otherwise posting a summary of what is missing.
func (p *Plugin) verifyAll(ctx context.Context, client *github.Client, owner, repo string, number int, cfg *config.Config) error {
	rd, merged, err := p.merger.Verify(ctx, client, owner, repo, number, cfg)
	if err != nil {
		if rd != nil {
			// Ready, but the merge attempt itself failed.
			return postComment(ctx, client, owner, repo, number,
				"### Merge verification\n\nThis PR meets all merge conditions, but the merge attempt failed:\n\n"+
					mergestatus.MergeFailureMessage(err))
		}
		return fmt.Errorf("verifying PR: %w", err)
	}

	var b strings.Builder
	b.WriteString("### Merge verification\n\n")
	switch {
	case merged:
		b.WriteString(":white_check_mark: All requirements are met — the PR has been merged.\n")
	case rd.Ready() && rd.NoCI:
		b.WriteString(":warning: All required labels and the audit are satisfied, but no external CI checks were found, " +
			"so miniprow will not merge. Set `merge.require_ci: false` in `.miniprow.yaml` to allow merging without CI.\n")
	default:
		b.WriteString("This PR is not ready to merge yet. The following requirements are not met:\n\n")
		for _, s := range rd.AllIssues() {
			fmt.Fprintf(&b, "- :warning: %s\n", s)
		}
		b.WriteString("\nIf any of these are pending checks, miniprow will merge automatically once they pass.\n")
	}
	return postComment(ctx, client, owner, repo, number, b.String())
}

// findVerify returns the first /verify command in a comment body, or nil.
func findVerify(body string) *commands.Command {
	cmds := commands.Parse(body)
	for i := range cmds {
		if cmds[i].Name == Name {
			return &cmds[i]
		}
	}
	return nil
}

func (p *Plugin) isOWNERSMember(ctx context.Context, installID int64, client *github.Client, owner, repo string, number int, user string) (bool, error) {
	if p.trees == nil {
		return false, nil
	}
	tree, err := p.trees.Tree(ctx, installID, owner, repo)
	if err != nil {
		return false, err
	}
	paths, err := listChangedFiles(ctx, client, owner, repo, number)
	if err != nil {
		return false, err
	}
	for _, path := range paths {
		if tree.RoleFor(user, path) != owners.RoleNone {
			return true, nil
		}
	}
	return false, nil
}

func listChangedFiles(ctx context.Context, client *github.Client, owner, repo string, number int) ([]string, error) {
	var out []string
	opt := &github.ListOptions{PerPage: 100}
	for {
		files, resp, err := client.PullRequests.ListFiles(ctx, owner, repo, number, opt)
		if err != nil {
			return nil, err
		}
		for _, f := range files {
			if name := f.GetFilename(); name != "" {
				out = append(out, name)
			}
		}
		if resp == nil || resp.NextPage == 0 {
			break
		}
		opt.Page = resp.NextPage
	}
	return out, nil
}

func postComment(ctx context.Context, client *github.Client, owner, repo string, number int, body string) error {
	_, resp, err := client.Issues.CreateComment(ctx, owner, repo, number, &github.IssueComment{
		Body: github.Ptr(body),
	})
	if err != nil {
		return fmt.Errorf("posting comment: %w", err)
	}
	if resp != nil && resp.StatusCode >= http.StatusBadRequest {
		return fmt.Errorf("posting comment: unexpected status %d", resp.StatusCode)
	}
	return nil
}
