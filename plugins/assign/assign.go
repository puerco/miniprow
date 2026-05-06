// SPDX-FileCopyrightText: Copyright 2025 Carabiner Systems, Inc
// SPDX-License-Identifier: Apache-2.0

// Package assign implements the /assign and /unassign slash commands.
// "/assign @user1 @user2" adds users as assignees on the PR.
// "/unassign @user1" removes them. Without arguments, /assign assigns
// the commenter and /unassign removes the commenter.
//
// By default, only OWNERS reviewers/approvers (or repo admins when
// admins_are_approvers is true) can be assigned.
package assign

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/chainguard-dev/clog"
	"github.com/google/go-github/v84/github"

	"github.com/carabiner-dev/miniprow/pkg/commands"
	"github.com/carabiner-dev/miniprow/pkg/config"
	"github.com/carabiner-dev/miniprow/pkg/owners"
	"github.com/carabiner-dev/miniprow/pkg/plugins"
)

// Name is the plugin's registry identifier.
const Name = "assign"

// TreeProvider yields an OWNERS Tree for a repository.
type TreeProvider interface {
	Tree(ctx context.Context, installID int64, owner, repo string) (*owners.Tree, error)
}

// Plugin implements plugins.Plugin.
type Plugin struct {
	factory plugins.ClientFactory
	trees   TreeProvider
}

// New returns an assign plugin.
func New(factory plugins.ClientFactory, trees TreeProvider) *Plugin {
	return &Plugin{factory: factory, trees: trees}
}

// Name implements plugins.Plugin.
func (*Plugin) Name() string { return Name }

// Help implements plugins.HelpProvider.
func (*Plugin) Help() string {
	return `**assign** — Manage PR assignees

**Commands:**
- ` + "`/assign @user1 @user2`" + ` — assigns users to the PR
- ` + "`/assign`" + ` — assigns yourself
- ` + "`/unassign @user1`" + ` — removes users from the PR
- ` + "`/unassign`" + ` — removes yourself

**Who can be assigned:** OWNERS reviewers/approvers for the changed files (or repo admins when ` + "`admins_are_approvers`" + ` is true).

**Unassign:** You can always unassign yourself. To unassign others, you must be an OWNERS reviewer/approver or repo admin.`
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

	owner := ic.GetRepo().GetOwner().GetLogin()
	repo := ic.GetRepo().GetName()
	number := ic.GetIssue().GetNumber()
	commenter := ic.GetComment().GetUser().GetLogin()

	for _, cmd := range cmds {
		if cmd.Name != "assign" && cmd.Name != "unassign" {
			continue
		}

		log := clog.FromContext(ctx).With(
			"repo", owner+"/"+repo,
			"pr", number,
			"commenter", commenter,
			"command", cmd.Name,
		)
		ctx := clog.WithLogger(ctx, log)

		client, err := p.factory.InstallationClient(ctx, ev.Installation)
		if err != nil {
			return fmt.Errorf("creating installation client: %w", err)
		}

		users := parseUsers(cmd.Args, commenter)

		if cmd.Name == "unassign" {
			return p.unassign(ctx, log, client, ev.Installation, cfg, owner, repo, number, commenter, users)
		}
		return p.assign(ctx, log, client, ev.Installation, cfg, owner, repo, number, users)
	}
	return nil
}

// parseUsers extracts GitHub logins from args, stripping leading '@'.
// If no args, defaults to the commenter.
func parseUsers(args []string, commenter string) []string {
	if len(args) == 0 {
		return []string{commenter}
	}
	out := make([]string, 0, len(args))
	for _, a := range args {
		u := strings.TrimPrefix(a, "@")
		if u != "" {
			out = append(out, u)
		}
	}
	if len(out) == 0 {
		return []string{commenter}
	}
	return out
}

func (p *Plugin) assign(
	ctx context.Context,
	log *clog.Logger,
	client *github.Client,
	installID int64,
	cfg *config.Config,
	owner, repo string,
	number int,
	users []string,
) error {
	// Load OWNERS and changed files to validate assignees.
	var tree *owners.Tree
	if p.trees != nil {
		var err error
		tree, err = p.trees.Tree(ctx, installID, owner, repo)
		if err != nil {
			return fmt.Errorf("loading OWNERS: %w", err)
		}
	}

	paths, err := listChangedFiles(ctx, client, owner, repo, number)
	if err != nil {
		return fmt.Errorf("listing changed files: %w", err)
	}

	var allowed []string
	var rejected []string
	for _, user := range users {
		if isAllowedAssignee(ctx, client, cfg, tree, owner, repo, user, paths) {
			allowed = append(allowed, user)
		} else {
			rejected = append(rejected, user)
		}
	}

	if len(rejected) > 0 {
		msg := fmt.Sprintf("Cannot assign %s — not listed in OWNERS for the changed files.",
			formatUsers(rejected))
		if err := postComment(ctx, client, owner, repo, number, msg); err != nil {
			return err
		}
	}

	if len(allowed) == 0 {
		return nil
	}

	log.InfoContext(ctx, "assigning users", "users", allowed)
	_, _, err = client.Issues.AddAssignees(ctx, owner, repo, number, allowed)
	if err != nil {
		return fmt.Errorf("assigning users: %w", err)
	}
	return nil
}

func (p *Plugin) unassign(
	ctx context.Context,
	log *clog.Logger,
	client *github.Client,
	installID int64,
	cfg *config.Config,
	owner, repo string,
	number int,
	commenter string,
	users []string,
) error {
	// Users can always unassign themselves. To unassign others, the
	// commenter must be an OWNERS reviewer/approver or repo admin.
	var selfOnly []string
	var others []string
	for _, u := range users {
		if strings.EqualFold(u, commenter) {
			selfOnly = append(selfOnly, u)
		} else {
			others = append(others, u)
		}
	}

	if len(others) > 0 {
		authorized := p.isAuthorized(ctx, client, installID, cfg, owner, repo, number, commenter)
		if !authorized {
			log.InfoContext(ctx, "rejecting /unassign: not authorized to unassign others")
			msg := fmt.Sprintf("@%s: you can only /unassign yourself. To unassign others you must be an OWNERS reviewer/approver.", commenter)
			if err := postComment(ctx, client, owner, repo, number, msg); err != nil {
				log.WarnContext(ctx, "posting /unassign rejection comment", "err", err)
			}
			// Still allow self-unassign if present.
			if len(selfOnly) == 0 {
				return nil
			}
			others = nil
		}
	}

	toRemove := make([]string, 0, len(selfOnly)+len(others))
	toRemove = append(toRemove, selfOnly...)
	toRemove = append(toRemove, others...)
	if len(toRemove) == 0 {
		return nil
	}

	log.InfoContext(ctx, "unassigning users", "users", toRemove)
	_, _, err := client.Issues.RemoveAssignees(ctx, owner, repo, number, toRemove)
	if err != nil {
		return fmt.Errorf("unassigning users: %w", err)
	}
	return nil
}

func (p *Plugin) isAuthorized(ctx context.Context, client *github.Client, installID int64, cfg *config.Config, owner, repo string, number int, user string) bool {
	if cfg.AreAdminsApprovers() && plugins.IsRepoAdmin(ctx, client, owner, repo, user) {
		return true
	}
	if p.trees == nil {
		return false
	}
	tree, err := p.trees.Tree(ctx, installID, owner, repo)
	if err != nil {
		return false
	}
	paths, err := listChangedFiles(ctx, client, owner, repo, number)
	if err != nil {
		return false
	}
	for _, path := range paths {
		if tree.RoleFor(user, path) != owners.RoleNone {
			return true
		}
	}
	return false
}

func isAllowedAssignee(ctx context.Context, client *github.Client, cfg *config.Config, tree *owners.Tree, repoOwner, repo, user string, paths []string) bool {
	if tree != nil {
		for _, path := range paths {
			if tree.RoleFor(user, path) != owners.RoleNone {
				return true
			}
		}
	}
	if cfg.AreAdminsApprovers() {
		return plugins.IsRepoAdmin(ctx, client, repoOwner, repo, user)
	}
	return false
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

func formatUsers(users []string) string {
	formatted := make([]string, len(users))
	for i, u := range users {
		formatted[i] = "@" + u
	}
	return strings.Join(formatted, ", ")
}

func postComment(ctx context.Context, client *github.Client, owner, repo string, number int, body string) error {
	if _, _, err := client.Issues.CreateComment(ctx, owner, repo, number, &github.IssueComment{
		Body: github.Ptr(body),
	}); err != nil {
		return fmt.Errorf("posting comment: %w", err)
	}
	return nil
}
