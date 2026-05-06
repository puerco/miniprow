// SPDX-FileCopyrightText: Copyright 2025 Carabiner Systems, Inc
// SPDX-License-Identifier: Apache-2.0

// Package lgtm implements the /lgtm slash command.
//
// An "/lgtm" comment on a pull request causes miniprow to add the
// "lgtm" label and "/lgtm cancel" removes it. Authors may not /lgtm
// their own PRs unless LGTMConfig.AllowAuthor is true. Authorisation
// is granted to org members, repo collaborators, and anyone listed as
// an approver or reviewer in OWNERS.
// Note that the OWNERS check will be implemented later when the OWNERS
// support is wired in. For now the plugin relies solely on the collaborators.
package lgtm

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

// TreeProvider yields an OWNERS Tree for a repository. The lgtm
// plugin uses it to recognise OWNERS-listed approvers/reviewers as
// authorised commenters when they are not direct collaborators.
type TreeProvider interface {
	Tree(ctx context.Context, installID int64, owner, repo string) (*owners.Tree, error)
}

// Label is the GitHub label the plugin applies on a successful /lgtm.
const Label = "lgtm"

// Name is the plugin's registry identifier.
const Name = "lgtm"

// Plugin implements plugins.Plugin.
type Plugin struct {
	factory plugins.ClientFactory
	trees   TreeProvider
}

// New returns an lgtm plugin bound to the provided client factory and
// OWNERS tree provider. A nil TreeProvider disables the OWNERS
// fallback (only repo collaborators will be authorised).
func New(factory plugins.ClientFactory, trees TreeProvider) *Plugin {
	return &Plugin{factory: factory, trees: trees}
}

// Name implements plugins.Plugin.
func (*Plugin) Name() string { return Name }

// Help implements plugins.HelpProvider.
func (*Plugin) Help() string {
	return `**lgtm** — Looks Good To Me

**Commands:**
- ` + "`/lgtm`" + ` — adds the ` + "`lgtm`" + ` label (indicates the PR code has been reviewed)
- ` + "`/lgtm cancel`" + ` — removes the ` + "`lgtm`" + ` label

**Who can use it:** repository collaborators, org members, or anyone listed as a reviewer/approver in OWNERS.

**Notes:**
- By default, PR authors cannot ` + "`/lgtm`" + ` their own PRs (configurable via ` + "`lgtm.allow_author`" + ` or ` + "`lgtm.self_allow`" + `)
- The ` + "`lgtm`" + ` label is automatically removed when new commits are pushed (stale-lgtm)
- When ` + "`lgtm.auto_apply`" + ` is enabled, the label is auto-applied for users who can self-lgtm`
}

// Labels implements plugins.LabelProvider.
func (*Plugin) Labels() []plugins.Label {
	return []plugins.Label{{
		Name:        Label,
		Color:       "15dd18",
		Description: "Indicates that a PR is ready to be merged (Looks Good To Me)",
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
	case plugins.EventPullRequestReview, plugins.EventCheckSuite, plugins.EventCheckRun, plugins.EventPush:
		// Not handled by lgtm.
	}
	return nil
}

// handleComment processes /lgtm commands from PR comments.
func (p *Plugin) handleComment(ctx context.Context, ev *plugins.Event, cfg *config.Config) error {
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

	log := clog.FromContext(ctx).With(
		"repo", ic.GetRepo().GetFullName(),
		"pr", ic.GetIssue().GetNumber(),
		"commenter", ic.GetComment().GetUser().GetLogin(),
	)
	ctx = clog.WithLogger(ctx, log)

	client, err := p.factory.InstallationClient(ctx, ev.Installation)
	if err != nil {
		return fmt.Errorf("creating installation client: %w", err)
	}

	owner := ic.GetRepo().GetOwner().GetLogin()
	repo := ic.GetRepo().GetName()
	number := ic.GetIssue().GetNumber()
	commenter := ic.GetComment().GetUser().GetLogin()
	author := ic.GetIssue().GetUser().GetLogin()

	if equalFoldNonEmpty(commenter, author) {
		// Self-lgtm: check if config allows it and user is an OWNERS member.
		if !cfg.LGTM.CanSelfLGTM(commenter) {
			log.InfoContext(ctx, "rejecting /lgtm", "reason", "you may not /lgtm your own pull request")
			return postComment(ctx, client, owner, repo, number, fmt.Sprintf("@%s: you may not /lgtm your own pull request", commenter))
		}
		// Verify OWNERS role.
		isReviewer := false
		if p.trees != nil {
			tree, err := p.trees.Tree(ctx, ev.Installation, owner, repo)
			if err == nil {
				paths, err := listChangedFiles(ctx, client, owner, repo, number)
				if err == nil {
					isAdmin := cfg.AreAdminsApprovers() && plugins.IsRepoAdmin(ctx, client, owner, repo, commenter)
					isReviewer = owners.IsReviewerOrAdmin(tree, commenter, paths, isAdmin)
				}
			}
		}
		if !isReviewer {
			log.InfoContext(ctx, "rejecting /lgtm", "reason", "you are not in OWNERS")
			return postComment(ctx, client, owner, repo, number, fmt.Sprintf("@%s: you may not /lgtm your own pull request (not in OWNERS)", commenter))
		}
		log.InfoContext(ctx, "self-lgtm allowed")
	} else {
		authorised, reason, err := p.authorise(ctx, client, ev.Installation, owner, repo, number, commenter, author, cfg.LGTM)
		if err != nil {
			return fmt.Errorf("authorising commenter: %w", err)
		}
		if !authorised {
			log.InfoContext(ctx, "rejecting /lgtm", "reason", reason)
			return postComment(ctx, client, owner, repo, number, fmt.Sprintf("@%s: %s", commenter, reason))
		}
	}

	if cmd.Cancel {
		return removeLabel(ctx, client, owner, repo, number, Label)
	}
	return addLabel(ctx, client, owner, repo, number, Label)
}

// handlePullRequest auto-applies lgtm when auto_apply is enabled and
// the author would be allowed to self /lgtm.
func (p *Plugin) handlePullRequest(ctx context.Context, ev *plugins.Event, cfg *config.Config) error {
	if !cfg.LGTM.AutoApply {
		return nil
	}

	pr := ev.PullRequest
	if pr == nil {
		return errors.New("pull request payload missing")
	}

	// Skip "synchronize" so auto-apply does not fight stale-lgtm,
	// which removes the label on new commits.
	action := pr.GetAction()
	if action != "opened" && action != "reopened" {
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

	if p.trees == nil {
		return nil
	}

	tree, err := p.trees.Tree(ctx, ev.Installation, owner, repo)
	if err != nil {
		return fmt.Errorf("loading OWNERS: %w", err)
	}

	client, err := p.factory.InstallationClient(ctx, ev.Installation)
	if err != nil {
		return fmt.Errorf("creating installation client: %w", err)
	}

	// Auto-apply uses the same self-lgtm authorization.
	if !cfg.LGTM.CanSelfLGTM(author) {
		log.InfoContext(ctx, "auto-lgtm: author not allowed to self-lgtm")
		return nil
	}

	paths, err := listChangedFiles(ctx, client, owner, repo, number)
	if err != nil {
		return fmt.Errorf("listing changed files: %w", err)
	}

	isAdmin := cfg.AreAdminsApprovers() && plugins.IsRepoAdmin(ctx, client, owner, repo, author)
	if !owners.IsReviewerOrAdmin(tree, author, paths, isAdmin) {
		log.InfoContext(ctx, "auto-lgtm: author is not in OWNERS for any changed file")
		return nil
	}

	log.InfoContext(ctx, "auto-lgtm: applying label")
	return addLabel(ctx, client, owner, repo, number, Label)
}

// Audit implements plugins.Auditor. It checks whether the PR has a
// valid /lgtm from an authorised user or meets auto-lgtm conditions,
// and asserts the "lgtm" label accordingly.
func (p *Plugin) Audit(ctx context.Context, client *github.Client, pr plugins.PRAuditInfo, cfg *config.Config) ([]plugins.LabelAssertion, error) {
	// Check auto/self-lgtm: author is allowed and is in OWNERS.
	if cfg.LGTM.CanSelfLGTM(pr.Author) && p.trees != nil {
		tree, err := p.trees.Tree(ctx, 0, pr.Owner, pr.Repo)
		if err != nil {
			return nil, fmt.Errorf("loading OWNERS: %w", err)
		}
		paths, err := listChangedFiles(ctx, client, pr.Owner, pr.Repo, pr.Number)
		if err != nil {
			return nil, fmt.Errorf("listing changed files: %w", err)
		}
		isAdmin := cfg.AreAdminsApprovers() && plugins.IsRepoAdmin(ctx, client, pr.Owner, pr.Repo, pr.Author)
		if owners.IsReviewerOrAdmin(tree, pr.Author, paths, isAdmin) {
			return []plugins.LabelAssertion{{
				Label:    Label,
				Required: true,
				Reason:   fmt.Sprintf("self-lgtm: author %s is an OWNERS reviewer/approver", pr.Author),
			}}, nil
		}
	}

	// Check /lgtm comments — verify the commenter is authorized.
	comments, err := listIssueComments(ctx, client, pr.Owner, pr.Repo, pr.Number)
	if err != nil {
		return nil, fmt.Errorf("listing comments: %w", err)
	}

	// Load OWNERS tree and changed files for authorization checks.
	var tree *owners.Tree
	var paths []string
	if p.trees != nil {
		var treeErr, pathsErr error
		tree, treeErr = p.trees.Tree(ctx, 0, pr.Owner, pr.Repo)
		if treeErr != nil {
			tree = nil
		}
		paths, pathsErr = listChangedFiles(ctx, client, pr.Owner, pr.Repo, pr.Number)
		if pathsErr != nil {
			paths = nil
		}
	}

	for _, c := range comments {
		commenter := c.GetUser().GetLogin()
		if !cfg.LGTM.AllowAuthor && equalFoldNonEmpty(commenter, pr.Author) {
			continue
		}
		cmds := commands.Parse(c.GetBody())
		for _, cmd := range cmds {
			if cmd.Name != Name || cmd.Cancel {
				continue
			}
			// Verify the commenter is a collaborator or OWNERS member.
			isCollab, _, collabErr := client.Repositories.IsCollaborator(ctx, pr.Owner, pr.Repo, commenter)
			if collabErr != nil {
				isCollab = false
			}
			isOwner := false
			if tree != nil {
				isAdmin := cfg.AreAdminsApprovers() && plugins.IsRepoAdmin(ctx, client, pr.Owner, pr.Repo, commenter)
				isOwner = owners.IsReviewerOrAdmin(tree, commenter, paths, isAdmin)
			}
			if isCollab || isOwner {
				return []plugins.LabelAssertion{{
					Label:    Label,
					Required: true,
					Reason:   fmt.Sprintf("/lgtm from %s", commenter),
				}}, nil
			}
		}
	}

	// Check GitHub UI reviews (the review plugin may also assert this,
	// but that's fine — duplicate assertions are unioned).
	reviews, err := listReviews(ctx, client, pr.Owner, pr.Repo, pr.Number)
	if err != nil {
		return nil, fmt.Errorf("listing reviews: %w", err)
	}
	for _, r := range reviews {
		if strings.EqualFold(r.GetState(), "APPROVED") {
			return []plugins.LabelAssertion{{
				Label:    Label,
				Required: true,
				Reason:   fmt.Sprintf("GitHub approval from %s", r.GetUser().GetLogin()),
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

// authorise returns (ok, reason, err). reason is used in the comment
// posted back to the user when ok is false.
func (p *Plugin) authorise(
	ctx context.Context,
	client *github.Client,
	installID int64,
	owner, repo string,
	number int,
	commenter, author string,
	cfg config.LGTMConfig,
) (ok bool, reason string, err error) {
	if commenter == "" {
		return false, "cannot determine commenter", nil
	}
	if !cfg.AllowAuthor && equalFoldNonEmpty(commenter, author) {
		return false, "you may not /lgtm your own pull request", nil
	}

	// Repo collaborator check covers both direct collaborators and org
	// members with access to the repo.
	isCollab, _, err := client.Repositories.IsCollaborator(ctx, owner, repo, commenter)
	if err != nil {
		return false, "", fmt.Errorf("checking collaborator status: %w", err)
	}
	if isCollab {
		return true, "", nil
	}

	// OWNERS fallback: accept anyone listed as an approver or reviewer
	// for any of the changed files. Skipped when no TreeProvider is
	// configured.
	if p.trees == nil {
		return false, "only repository collaborators or OWNERS may /lgtm", nil
	}
	tree, err := p.trees.Tree(ctx, installID, owner, repo)
	if err != nil {
		return false, "", fmt.Errorf("loading OWNERS: %w", err)
	}
	paths, err := listChangedFiles(ctx, client, owner, repo, number)
	if err != nil {
		return false, "", fmt.Errorf("listing changed files: %w", err)
	}
	for _, path := range paths {
		if tree.RoleFor(commenter, path) != owners.RoleNone {
			return true, "", nil
		}
	}
	return false, "only repository collaborators or OWNERS may /lgtm", nil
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
	// 404 means the label was already absent — treat as success.
	if resp != nil && resp.StatusCode == http.StatusNotFound {
		return nil
	}
	if err != nil {
		return fmt.Errorf("removing %q label: %w", label, err)
	}
	return nil
}

func postComment(ctx context.Context, client *github.Client, owner, repo string, number int, body string) error {
	_, _, err := client.Issues.CreateComment(ctx, owner, repo, number, &github.IssueComment{Body: github.Ptr(body)})
	if err != nil {
		return fmt.Errorf("posting comment: %w", err)
	}
	return nil
}

func equalFoldNonEmpty(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	return strings.EqualFold(a, b)
}
