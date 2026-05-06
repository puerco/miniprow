// SPDX-FileCopyrightText: Copyright 2025 Carabiner Systems, Inc
// SPDX-License-Identifier: Apache-2.0

// Package review maps GitHub UI pull request approvals to miniprow
// labels based on the reviewer's OWNERS role. When someone clicks
// "Approve" in the GitHub review UI:
//
//   - If the reviewer is an OWNERS approver for all changed files →
//     apply the approver label set (default: lgtm + approved).
//   - If the reviewer is an OWNERS reviewer for any changed file →
//     apply the reviewer label set (default: lgtm).
//   - Otherwise the approval is ignored (no labels added).
//
// Both label sets are configurable via `.miniprow.yaml`.
package review

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/chainguard-dev/clog"
	"github.com/google/go-github/v84/github"

	"github.com/carabiner-dev/miniprow/pkg/config"
	"github.com/carabiner-dev/miniprow/pkg/owners"
	"github.com/carabiner-dev/miniprow/pkg/plugins"
)

// Name is the plugin's registry identifier.
const Name = "review"

// TreeProvider yields an OWNERS Tree for a repository.
type TreeProvider interface {
	Tree(ctx context.Context, installID int64, owner, repo string) (*owners.Tree, error)
}

// Plugin implements plugins.Plugin.
type Plugin struct {
	factory plugins.ClientFactory
	trees   TreeProvider
}

// New returns a review plugin.
func New(factory plugins.ClientFactory, trees TreeProvider) *Plugin {
	return &Plugin{factory: factory, trees: trees}
}

// Name implements plugins.Plugin.
func (*Plugin) Name() string { return Name }

// Help implements plugins.HelpProvider.
func (*Plugin) Help() string {
	return `**review** — Maps GitHub UI approvals to labels

When someone clicks "Approve" in the GitHub review UI:
- **OWNERS approver** (for all changed files) → applies approver labels (default: ` + "`lgtm`" + ` + ` + "`approved`" + `)
- **OWNERS reviewer** (for any changed file) → applies reviewer labels (default: ` + "`lgtm`" + `)
- **Non-OWNERS user** → no labels added

Configurable via ` + "`review.approver_labels`" + ` and ` + "`review.reviewer_labels`" + ` in ` + "`.miniprow.yaml`" + `.`
}

// Handles implements plugins.Plugin.
func (*Plugin) Handles(t plugins.EventType) bool {
	return t == plugins.EventPullRequestReview
}

// Handle implements plugins.Plugin.
func (p *Plugin) Handle(ctx context.Context, ev *plugins.Event, cfg *config.Config) error {
	prr := ev.PullRequestReview
	if prr == nil {
		return errors.New("pull request review payload missing")
	}

	// Only act on submitted approvals.
	if prr.GetAction() != "submitted" {
		return nil
	}
	if !strings.EqualFold(prr.GetReview().GetState(), "approved") {
		return nil
	}

	reviewer := prr.GetReview().GetUser().GetLogin()
	owner := prr.GetRepo().GetOwner().GetLogin()
	repo := prr.GetRepo().GetName()
	number := prr.GetPullRequest().GetNumber()

	log := clog.FromContext(ctx).With(
		"repo", owner+"/"+repo,
		"pr", number,
		"reviewer", reviewer,
	)
	ctx = clog.WithLogger(ctx, log)

	client, err := p.factory.InstallationClient(ctx, ev.Installation)
	if err != nil {
		return fmt.Errorf("creating installation client: %w", err)
	}

	// Determine the reviewer's OWNERS role across the changed files.
	tree, err := p.trees.Tree(ctx, ev.Installation, owner, repo)
	if err != nil {
		return fmt.Errorf("loading OWNERS tree: %w", err)
	}

	paths, err := listChangedFiles(ctx, client, owner, repo, number)
	if err != nil {
		return fmt.Errorf("listing changed files: %w", err)
	}
	if len(paths) == 0 {
		log.InfoContext(ctx, "no changed files found, skipping")
		return nil
	}

	isAdmin := cfg.AreAdminsApprovers() && plugins.IsRepoAdmin(ctx, client, owner, repo, reviewer)
	role := highestRole(tree, reviewer, paths)
	if role == owners.RoleNone && isAdmin {
		role = owners.RoleApprover
	}

	var labels []string
	switch role {
	case owners.RoleApprover:
		labels = cfg.Review.ApproverLabels
		log.InfoContext(ctx, "GitHub approval from OWNERS approver", "labels", labels)
	case owners.RoleReviewer:
		labels = cfg.Review.ReviewerLabels
		log.InfoContext(ctx, "GitHub approval from OWNERS reviewer", "labels", labels)
	case owners.RoleNone:
		log.InfoContext(ctx, "GitHub approval from non-OWNERS user, ignoring")
		return nil
	}

	for _, label := range labels {
		if err := addLabel(ctx, client, owner, repo, number, label); err != nil {
			return err
		}
	}
	return nil
}

// Audit implements plugins.Auditor. It checks GitHub UI reviews and
// asserts labels based on the reviewer's OWNERS role.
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

	reviews, err := listReviews(ctx, client, pr.Owner, pr.Repo, pr.Number)
	if err != nil {
		return nil, fmt.Errorf("listing reviews: %w", err)
	}

	var out []plugins.LabelAssertion
	for _, r := range reviews {
		if !strings.EqualFold(r.GetState(), "APPROVED") {
			continue
		}
		reviewer := r.GetUser().GetLogin()
		role := highestRole(tree, reviewer, paths)
		if role == owners.RoleNone && cfg.AreAdminsApprovers() && plugins.IsRepoAdmin(ctx, client, pr.Owner, pr.Repo, reviewer) {
			role = owners.RoleApprover
		}
		var labels []string
		switch role {
		case owners.RoleApprover:
			labels = cfg.Review.ApproverLabels
		case owners.RoleReviewer:
			labels = cfg.Review.ReviewerLabels
		case owners.RoleNone:
			continue
		}
		for _, l := range labels {
			out = append(out, plugins.LabelAssertion{
				Label:    l,
				Required: true,
				Reason:   fmt.Sprintf("GitHub approval from OWNERS %s %s", role, reviewer),
			})
		}
		break // one valid review is sufficient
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

// highestRole returns the strongest OWNERS role the user has across
// any of the changed paths. RoleApprover > RoleReviewer > RoleNone.
// For approver status we require the user to be an approver of ALL
// paths (matching /approve semantics); for reviewer status any single
// path suffices.
func highestRole(tree *owners.Tree, user string, paths []string) owners.Role {
	// Check approver: must cover all paths.
	allApprover := true
	anyReviewer := false
	for _, path := range paths {
		r := tree.RoleFor(user, path)
		if r != owners.RoleApprover {
			allApprover = false
		}
		if r != owners.RoleNone {
			anyReviewer = true
		}
	}
	if allApprover {
		return owners.RoleApprover
	}
	if anyReviewer {
		return owners.RoleReviewer
	}
	return owners.RoleNone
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
