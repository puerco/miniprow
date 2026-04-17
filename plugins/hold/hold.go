// SPDX-FileCopyrightText: Copyright 2025 Carabiner Systems, Inc
// SPDX-License-Identifier: Apache-2.0

// Package hold implements the /hold slash command. A "/hold" comment on
// a pull request adds the "do-not-merge/hold" label, preventing the PR
// from merging. "/hold cancel" removes it.
package hold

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
)

// Label is the GitHub label the plugin applies on /hold.
const Label = "do-not-merge/hold"

// Name is the plugin's registry identifier.
const Name = "hold"

// TreeProvider yields an OWNERS Tree for a repository.
type TreeProvider interface {
	Tree(ctx context.Context, installID int64, owner, repo string) (*owners.Tree, error)
}

// Plugin implements plugins.Plugin.
type Plugin struct {
	factory plugins.ClientFactory
	trees   TreeProvider
}

// New returns a hold plugin.
func New(factory plugins.ClientFactory, trees TreeProvider) *Plugin {
	return &Plugin{factory: factory, trees: trees}
}

// Name implements plugins.Plugin.
func (*Plugin) Name() string { return Name }

// Help implements plugins.HelpProvider.
func (*Plugin) Help() string {
	return `**hold** — Prevent a PR from merging

**Commands:**
- ` + "`/hold`" + ` — adds the ` + "`do-not-merge/hold`" + ` label, blocking merge
- ` + "`/hold cancel`" + ` — removes the label, allowing merge to proceed

**Who can use it:** the PR author, or anyone listed as a reviewer or approver in OWNERS for the changed files.`
}

// Labels implements plugins.LabelProvider.
func (*Plugin) Labels() []plugins.Label {
	return []plugins.Label{{
		Name:        Label,
		Color:       "e11d21",
		Description: "Indicates that a PR should not merge because someone has issued a /hold command",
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
	if ic.GetAction() != "created" && ic.GetAction() != "edited" {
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
	author := ic.GetIssue().GetUser().GetLogin()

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

	// Authorize: PR author, OWNERS reviewer/approver, or repo admin.
	if !strings.EqualFold(commenter, author) {
		isAdmin := cfg.AreAdminsApprovers() && plugins.IsRepoAdmin(ctx, client, owner, repo, commenter)
		allowed, err := p.isOWNERSMember(ctx, ev.Installation, client, owner, repo, number, commenter)
		if err != nil {
			return fmt.Errorf("checking OWNERS membership: %w", err)
		}
		allowed = allowed || isAdmin
		if !allowed {
			log.InfoContext(ctx, "rejecting /hold: not the PR author or an OWNERS member")
			return postComment(ctx, client, owner, repo, number,
				fmt.Sprintf("@%s: only the PR author or OWNERS reviewers/approvers may /hold", commenter))
		}
	}

	if cmd.Cancel {
		log.InfoContext(ctx, "removing hold")
		return removeLabel(ctx, client, owner, repo, number, Label)
	}

	log.InfoContext(ctx, "placing hold")
	return addLabel(ctx, client, owner, repo, number, Label)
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
	_, _, err := client.Issues.CreateComment(ctx, owner, repo, number, &github.IssueComment{
		Body: github.Ptr(body),
	})
	if err != nil {
		return fmt.Errorf("posting comment: %w", err)
	}
	return nil
}

// Audit implements plugins.Auditor. If the do-not-merge/hold label is
// present, it asserts the label as forbidden — meaning the merge-status
// check will fail.
func (p *Plugin) Audit(ctx context.Context, client *github.Client, pr plugins.PRAuditInfo, _ *config.Config) ([]plugins.LabelAssertion, error) {
	labels, err := labelSet(ctx, client, pr.Owner, pr.Repo, pr.Number)
	if err != nil {
		return nil, fmt.Errorf("listing labels: %w", err)
	}

	if _, ok := labels[strings.ToLower(Label)]; ok {
		return []plugins.LabelAssertion{{
			Label:    Label,
			Required: false,
			Reason:   "a /hold is active on this PR",
		}}, nil
	}
	return nil, nil
}

func labelSet(ctx context.Context, client *github.Client, owner, repo string, number int) (map[string]struct{}, error) {
	out := map[string]struct{}{}
	opt := &github.ListOptions{PerPage: 100}
	for {
		labels, resp, err := client.Issues.ListLabelsByIssue(ctx, owner, repo, number, opt)
		if err != nil {
			return nil, err
		}
		for _, l := range labels {
			out[strings.ToLower(l.GetName())] = struct{}{}
		}
		if resp == nil || resp.NextPage == 0 {
			break
		}
		opt.Page = resp.NextPage
	}
	return out, nil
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
