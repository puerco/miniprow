// SPDX-FileCopyrightText: Copyright 2025 Carabiner Systems, Inc
// SPDX-License-Identifier: Apache-2.0

// Package approve implements the /approve slash command and optional
// auto-approval for OWNERS-listed PR authors.
//
// An "/approve" comment on a pull request causes miniprow to add the
// "approved" label, provided the commenter is listed as an approver in
// the OWNERS tree for the set of files changed by the PR.
// "/approve cancel" removes the label.
//
// When `approve.auto_approve_owners` is true in `.miniprow.yaml`, the
// plugin also listens for pull_request events (opened/synchronize) and
// automatically applies the "approved" label if the PR author is an
// approver for all changed files.
//
// OWNERS are always read from the repository's main branch. A PR author
// may not manually /approve their own PR (auto-approval is distinct).
package approve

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

// Label is the GitHub label applied on a successful /approve.
const Label = "approved"

// Name is the plugin's registry identifier.
const Name = "approve"

// TreeProvider yields an OWNERS Tree for a repository. The approve
// plugin depends on this narrow interface so the fetcher/cache can be
// swapped in tests.
type TreeProvider interface {
	Tree(ctx context.Context, installID int64, owner, repo string) (*owners.Tree, error)
}

// Plugin implements plugins.Plugin.
type Plugin struct {
	factory plugins.ClientFactory
	trees   TreeProvider
}

// New returns an approve plugin bound to the client factory and the
// OWNERS tree provider.
func New(factory plugins.ClientFactory, trees TreeProvider) *Plugin {
	return &Plugin{factory: factory, trees: trees}
}

// Name implements plugins.Plugin.
func (*Plugin) Name() string { return Name }

// Help implements plugins.HelpProvider.
func (*Plugin) Help() string {
	return `**approve** — OWNERS-based approval

**Commands:**
- ` + "`/approve`" + ` — adds the ` + "`approved`" + ` label if you are an approver in OWNERS for all changed files
- ` + "`/approve cancel`" + ` — removes the ` + "`approved`" + ` label

**Who can use it:** users listed as approvers in OWNERS for the files changed by the PR.

**Notes:**
- PR authors cannot ` + "`/approve`" + ` their own PRs
- When ` + "`approve.auto_approve_owners`" + ` is enabled, the label is auto-applied on PRs from OWNERS approvers
- OWNERS files are always read from the repository's main branch`
}

// Labels implements plugins.LabelProvider.
func (*Plugin) Labels() []plugins.Label {
	return []plugins.Label{{
		Name:        Label,
		Color:       "0ffa16",
		Description: "Indicates a PR has been approved by an approver from all required OWNERS files",
	}}
}

// Handles implements plugins.Plugin.
func (*Plugin) Handles(t plugins.EventType) bool {
	return t == plugins.EventIssueComment || t == plugins.EventPullRequest
}

// Handle implements plugins.Plugin.
func (p *Plugin) Handle(ctx context.Context, ev *plugins.Event, cfg *config.Config) error {
	switch ev.Type {
	case plugins.EventIssueComment:
		return p.handleComment(ctx, ev, cfg)
	case plugins.EventPullRequest:
		return p.handlePullRequest(ctx, ev, cfg)
	}
	return nil
}

// handleComment processes /approve commands from PR comments.
func (p *Plugin) handleComment(ctx context.Context, ev *plugins.Event, cfg *config.Config) error {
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

	paths, err := listChangedFiles(ctx, client, owner, repo, number)
	if err != nil {
		return fmt.Errorf("listing changed files: %w", err)
	}
	if len(paths) == 0 {
		return reject(ctx, client, owner, repo, number, commenter, "unable to determine changed files")
	}

	tree, err := p.trees.Tree(ctx, ev.Installation, owner, repo)
	if err != nil {
		return fmt.Errorf("loading OWNERS tree: %w", err)
	}

	isAdmin := cfg.AreAdminsApprovers() && plugins.IsRepoAdmin(ctx, client, owner, repo, commenter)
	isApprover := owners.IsApproverOrAdmin(tree, commenter, paths, isAdmin)

	// Self-approval is blocked unless auto_approve_owners is enabled
	// and the author qualifies and is in the allow list.
	if strings.EqualFold(commenter, author) {
		if !cfg.Approve.AutoApproveOwners || !isApprover || !inAllowList(cfg.Approve.Allow, commenter) {
			return reject(ctx, client, owner, repo, number, commenter, "you may not `/approve` your own pull request")
		}
		log.InfoContext(ctx, "self-approve allowed via auto_approve_owners config")
	} else if !isApprover {
		return reject(ctx, client, owner, repo, number, commenter,
			"you are not listed as an approver in OWNERS for the changed files")
	}

	if cmd.Cancel {
		return removeLabel(ctx, client, owner, repo, number, Label)
	}
	return addLabel(ctx, client, owner, repo, number, Label)
}

// handlePullRequest auto-approves PRs when the author is an approver
// for all changed files and auto_approve_owners is enabled.
func (p *Plugin) handlePullRequest(ctx context.Context, ev *plugins.Event, cfg *config.Config) error {
	if !cfg.Approve.AutoApproveOwners {
		return nil
	}

	pr := ev.PullRequest
	if pr == nil {
		return errors.New("pull request payload missing")
	}

	action := pr.GetAction()
	if action != "opened" && action != "synchronize" && action != "reopened" {
		return nil
	}

	owner := pr.GetRepo().GetOwner().GetLogin()
	repo := pr.GetRepo().GetName()
	number := pr.GetNumber()
	author := pr.GetPullRequest().GetUser().GetLogin()

	log := clog.FromContext(ctx).With(
		"repo", owner+"/"+repo,
		"pr", number,
		"author", author,
	)
	ctx = clog.WithLogger(ctx, log)

	client, err := p.factory.InstallationClient(ctx, ev.Installation)
	if err != nil {
		return fmt.Errorf("creating installation client: %w", err)
	}

	paths, err := listChangedFiles(ctx, client, owner, repo, number)
	if err != nil {
		return fmt.Errorf("listing changed files: %w", err)
	}
	if len(paths) == 0 {
		log.InfoContext(ctx, "auto-approve: no changed files found, skipping")
		return nil
	}

	tree, err := p.trees.Tree(ctx, ev.Installation, owner, repo)
	if err != nil {
		return fmt.Errorf("loading OWNERS tree: %w", err)
	}

	isAdmin := cfg.AreAdminsApprovers() && plugins.IsRepoAdmin(ctx, client, owner, repo, author)
	if !owners.IsApproverOrAdmin(tree, author, paths, isAdmin) {
		log.InfoContext(ctx, "auto-approve: author is not an approver for all changed files")
		return nil
	}

	if !inAllowList(cfg.Approve.Allow, author) {
		log.InfoContext(ctx, "auto-approve: author is an approver but not in allow list")
		return nil
	}

	log.InfoContext(ctx, "auto-approve: author is an approver, applying label")
	return addLabel(ctx, client, owner, repo, number, Label)
}

// Audit implements plugins.Auditor. It checks whether the PR has a
// valid approval (via /approve comment from an OWNERS approver, or via
// auto-approve) and asserts the "approved" label accordingly.
func (p *Plugin) Audit(ctx context.Context, client *github.Client, pr plugins.PRAuditInfo, cfg *config.Config) ([]plugins.LabelAssertion, error) {
	tree, err := p.trees.Tree(ctx, 0, pr.Owner, pr.Repo)
	if err != nil {
		return nil, fmt.Errorf("loading OWNERS: %w", err)
	}

	paths, err := listChangedFiles(ctx, client, pr.Owner, pr.Repo, pr.Number)
	if err != nil {
		return nil, fmt.Errorf("listing changed files: %w", err)
	}
	if len(paths) == 0 {
		return nil, nil
	}

	// Check auto-approve: author is an approver for all changed files.
	if cfg.Approve.AutoApproveOwners {
		isAdmin := cfg.AreAdminsApprovers() && plugins.IsRepoAdmin(ctx, client, pr.Owner, pr.Repo, pr.Author)
		if owners.IsApproverOrAdmin(tree, pr.Author, paths, isAdmin) && inAllowList(cfg.Approve.Allow, pr.Author) {
			return []plugins.LabelAssertion{{
				Label:    Label,
				Required: true,
				Reason:   fmt.Sprintf("auto-approve: author %s is an OWNERS approver for all changed files", pr.Author),
			}}, nil
		}
	}

	// Check /approve comments: look for a valid approve from an OWNERS approver.
	comments, err := listIssueComments(ctx, client, pr.Owner, pr.Repo, pr.Number)
	if err != nil {
		return nil, fmt.Errorf("listing comments: %w", err)
	}

	for _, c := range comments {
		commenter := c.GetUser().GetLogin()
		if strings.EqualFold(commenter, pr.Author) {
			continue // authors can't approve their own PR
		}
		cmds := commands.Parse(c.GetBody())
		for _, cmd := range cmds {
			commenterAdmin := cfg.AreAdminsApprovers() && plugins.IsRepoAdmin(ctx, client, pr.Owner, pr.Repo, commenter)
			if cmd.Name == Name && !cmd.Cancel && owners.IsApproverOrAdmin(tree, commenter, paths, commenterAdmin) {
				return []plugins.LabelAssertion{{
					Label:    Label,
					Required: true,
					Reason:   fmt.Sprintf("/approve from OWNERS approver %s", commenter),
				}}, nil
			}
		}
	}

	// Check GitHub UI reviews.
	reviews, err := listReviews(ctx, client, pr.Owner, pr.Repo, pr.Number)
	if err != nil {
		return nil, fmt.Errorf("listing reviews: %w", err)
	}
	for _, r := range reviews {
		if !strings.EqualFold(r.GetState(), "APPROVED") {
			continue
		}
		reviewer := r.GetUser().GetLogin()
		reviewerAdmin := cfg.AreAdminsApprovers() && plugins.IsRepoAdmin(ctx, client, pr.Owner, pr.Repo, reviewer)
		if owners.IsApproverOrAdmin(tree, reviewer, paths, reviewerAdmin) {
			return []plugins.LabelAssertion{{
				Label:    Label,
				Required: true,
				Reason:   fmt.Sprintf("GitHub approval from OWNERS approver %s", reviewer),
			}}, nil
		}
	}

	return nil, nil
}

func listIssueComments(ctx context.Context, client *github.Client, owner, repo string, number int) ([]*github.IssueComment, error) {
	var out []*github.IssueComment
	opt := &github.IssueListCommentsOptions{ListOptions: github.ListOptions{PerPage: 100}}
	for {
		comments, resp, err := client.Issues.ListComments(ctx, owner, repo, number, opt)
		if err != nil {
			return nil, err
		}
		out = append(out, comments...)
		if resp == nil || resp.NextPage == 0 {
			break
		}
		opt.Page = resp.NextPage
	}
	return out, nil
}

func listReviews(ctx context.Context, client *github.Client, owner, repo string, number int) ([]*github.PullRequestReview, error) {
	var out []*github.PullRequestReview
	opt := &github.ListOptions{PerPage: 100}
	for {
		reviews, resp, err := client.PullRequests.ListReviews(ctx, owner, repo, number, opt)
		if err != nil {
			return nil, err
		}
		out = append(out, reviews...)
		if resp == nil || resp.NextPage == 0 {
			break
		}
		opt.Page = resp.NextPage
	}
	return out, nil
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

func containsFold(set []string, needle string) bool {
	for _, s := range set {
		if strings.EqualFold(s, needle) {
			return true
		}
	}
	return false
}

// inAllowList returns true if the list is empty (everyone allowed) or
// if user is in the list (case-insensitive).
func inAllowList(list []string, user string) bool {
	if len(list) == 0 {
		return true
	}
	for _, u := range list {
		if strings.EqualFold(u, user) {
			return true
		}
	}
	return false
}

func reject(ctx context.Context, client *github.Client, owner, repo string, number int, commenter, reason string) error {
	clog.FromContext(ctx).InfoContext(ctx, "rejecting /approve", "reason", reason)
	_, _, err := client.Issues.CreateComment(ctx, owner, repo, number, &github.IssueComment{
		Body: github.Ptr(fmt.Sprintf("@%s: %s", commenter, reason)),
	})
	if err != nil {
		return fmt.Errorf("posting comment: %w", err)
	}
	return nil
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
