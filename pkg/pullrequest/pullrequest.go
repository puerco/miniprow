// SPDX-FileCopyrightText: Copyright 2025 Carabiner Systems, Inc
// SPDX-License-Identifier: Apache-2.0

// Package pullrequest holds the logic to manage pull requests, check their status,
// merge them, etc
package pullrequest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/chainguard-dev/clog"
	"github.com/google/go-github/v84/github"
)

// ApprovedLabel is the label applied by the approve plugin once an
// OWNERS-listed approver has /approve'd all changed files.
const ApprovedLabel = "approved"

// LGTMLabel is the label applied by the lgtm plugin once an OWNERS-listed
// reviewer has /lgtm'd the pull request.
const LGTMLabel = "lgtm"

// OverrideLabel is the label applied by the override plugin to bypass
// failing check runs.
const OverrideLabel = "override/checks"

// PullRequest abstracts a PR to handle it internally in the manager
type PullRequest struct {
	Number        int
	Author        string
	Owner         string
	Repo          string
	HeadCommitSHA string
}

// NewManager returns a new pull request manager
func NewManager(fn ...OpFn) (*Manager, error) {
	mgr := &Manager{
		Options: DefaultOptions,
	}
	for _, fn := range fn {
		if err := fn(mgr); err != nil {
			return nil, err
		}
	}
	return mgr, nil
}

// OpFn are the optional functions the manager constructor uses
type OpFn func(*Manager) error

// WithMergeMethod configures how the PR manager will merge pull requests
// the specified method needs to be enabled in the repository.
func WithMergeMethod(method string) OpFn {
	return func(m *Manager) error {
		if method != "merge" && method != "squash" && method != "rebase" {
			return errors.New("invalid merge method")
		}
		m.Options.MergeMethod = method
		return nil
	}
}

// WithRequiredLabels configures the set of labels that must all be
// present on the PR for ConditionsPass to succeed.
func WithRequiredLabels(labels []string) OpFn {
	return func(m *Manager) error {
		m.Options.RequiredLabels = slices.Clone(labels)
		return nil
	}
}

// WithRequireCI configures whether at least one external CI check
// must exist on the PR before merging.
func WithRequireCI(require bool) OpFn {
	return func(m *Manager) error {
		m.Options.RequireCI = require
		return nil
	}
}

// WithClient configures the GitHub API client that the
// manager will use to do requests.
func WithClient(client *github.Client) OpFn {
	return func(m *Manager) error {
		m.client = client
		return nil
	}
}

// WithSignoff configures the identity used to add a `Signed-off-by:`
// trailer to merge commit messages. Both name and email must be
// non-empty for the trailer to be emitted.
func WithSignoff(name, email string) OpFn {
	return func(m *Manager) error {
		m.Options.SignoffName = name
		m.Options.SignoffEmail = email
		return nil
	}
}

// Manager is the pull request manager. This object has the functions to check
// a PR's status, query data, merge and more.
type Manager struct {
	Options Options
	client  *github.Client
}

// DefaultOptions are the default configuration for the manager
var DefaultOptions = Options{
	MergeMethod:    "merge",
	RequiredLabels: []string{LGTMLabel, ApprovedLabel},
}

// Options configure the pr manager
type Options struct {
	MergeMethod string // "merge", "squash", and "rebase"

	// RequiredLabels are labels that must all be present on a PR for
	// ConditionsPass to succeed. Defaults cover Prow-like behaviour
	// (lgtm + approved).
	RequiredLabels []string

	// RequireCI blocks merge when no external check runs are found.
	RequireCI bool

	// SignoffName and SignoffEmail, when both set, are used to add a
	// `Signed-off-by:` trailer to the merge commit message body.
	SignoffName  string
	SignoffEmail string
}

// MergeIfReady merges a pull request if  it's ready to go
func (m *Manager) MergeIfReady(ctx context.Context, pr *PullRequest) error {
	ready, err := m.ReadyToMerge(ctx, pr)
	if err != nil {
		return fmt.Errorf("checking if pr is ready to merge: %w", err)
	}

	if !ready {
		return nil
	}

	return m.Merge(ctx, pr)
}

// Merge calls the GitHub REST API to merge a pull request.
func (m *Manager) Merge(ctx context.Context, pr *PullRequest) error {
	_, _, err := m.client.PullRequests.Merge(ctx, pr.Owner, pr.Repo, pr.Number, m.mergeCommitMessage(), &github.PullRequestOptions{
		MergeMethod: m.Options.MergeMethod,
	})
	if err != nil {
		return fmt.Errorf("merging pull request: %w", err)
	}
	return nil
}

// mergeCommitMessage builds the body GitHub appends to the merge
// commit. When a signoff identity is configured, a DCO-style
// `Signed-off-by:` trailer is added so the bot's merge commit carries
// its app email. Rebase merges ignore this body — DCO compliance for
// rebases must come from the individual commits.
func (m *Manager) mergeCommitMessage() string {
	msg := "Merged by miniprow"
	if m.Options.SignoffName != "" && m.Options.SignoffEmail != "" {
		msg += fmt.Sprintf("\n\nSigned-off-by: %s <%s>", m.Options.SignoffName, m.Options.SignoffEmail)
	}
	return msg
}

// EnsurePullRequestData checks a pull request srtuct for completeness. A Pr can be
// initialized with minimal data (repo + number), this function fills the rest of
// its information if something is missing.
func (m *Manager) EnsurePullRequestData(ctx context.Context, pr *PullRequest) error {
	if pr.Number == 0 || pr.Owner == "" || pr.Repo == "" {
		return errors.New("missing basic pull request data (repo/number)")
	}

	needsData := pr.HeadCommitSHA == "" || pr.Author == ""

	if !needsData {
		return nil
	}

	// Fetch PR data from the GitHub API
	fullPr, _, err := m.client.PullRequests.Get(ctx, pr.Owner, pr.Repo, pr.Number)
	if err != nil {
		return fmt.Errorf("error fetching pr data: %w", err)
	}

	// Assign the missing fields
	pr.HeadCommitSHA = fullPr.GetHead().GetSHA()
	pr.Author = fullPr.GetUser().GetLogin()

	return nil
}

// ReadyToMerge returns true if a pull request is ready to be merged
func (m *Manager) ReadyToMerge(ctx context.Context, pr *PullRequest) (bool, error) {
	if err := m.EnsurePullRequestData(ctx, pr); err != nil {
		return false, fmt.Errorf("ensuring pr data: %w", err)
	}

	pending, failed, hasExternal, err := m.ChecksStatus(ctx, pr)
	if err != nil {
		return false, fmt.Errorf("reading check status: %w", err)
	}

	// Block merge when no external CI checks exist and require_ci is on.
	if m.Options.RequireCI && !hasExternal {
		m.Log(ctx, "Not merging: %s/%s#%d has no external CI checks", pr.Owner, pr.Repo, pr.Number)
		return false, nil
	}

	// Pending checks always block — even with an override.
	if pending {
		m.Log(ctx, "Not merging: %s/%s#%d has checks still running", pr.Owner, pr.Repo, pr.Number)
		return false, nil
	}

	checks := !failed
	// When the override/checks label is present, skip failures.
	if failed {
		labels, err := m.labelSet(ctx, pr)
		if err != nil {
			return false, fmt.Errorf("checking override label: %w", err)
		}
		if _, ok := labels[OverrideLabel]; ok {
			m.Log(ctx, "%s/%s#%d has checks overridden", pr.Owner, pr.Repo, pr.Number)
			checks = true
		}
	}

	conditions, err := m.ConditionsPass(ctx, pr)
	if err != nil {
		return false, fmt.Errorf("checking pull request conditions: %w", err)
	}

	approvers, err := m.ApproversPass(ctx, pr)
	if err != nil {
		return false, fmt.Errorf("checking approvers: %w", err)
	}

	// If all are true, we can merge
	if checks && conditions && approvers {
		m.Log(ctx, "%s/%s#%d is ready to merge", pr.Owner, pr.Repo, pr.Number)
		return true, nil
	}
	m.Log(ctx, "%s/%s#%d has missing conditions", pr.Owner, pr.Repo, pr.Number)
	return false, nil
}

// CheckConclusionPasses reports whether a completed check run's
// conclusion counts as passing. Mirrors GitHub's own semantics for
// required status checks: "neutral" and "skipped" satisfy a required
// check just like "success" does.
func CheckConclusionPasses(conclusion string) bool {
	switch conclusion {
	case "success", "neutral", "skipped":
		return true
	default:
		return false
	}
}

// ChecksStatus reports whether any check runs are still pending or have
// failed. The miniprow check itself is excluded. hasExternal reports
// whether at least one non-miniprow check exists.
func (m *Manager) ChecksStatus(ctx context.Context, pr *PullRequest) (pending, failed, hasExternal bool, err error) {
	if pr.HeadCommitSHA == "" {
		return false, false, false, errors.New("pr does not have its head commit sha")
	}

	runData, _, err := m.client.Checks.ListCheckRunsForRef(ctx, pr.Owner, pr.Repo, pr.HeadCommitSHA, nil)
	if err != nil {
		return false, false, false, fmt.Errorf("listing check runs of PR %d", pr.Number)
	}

	for _, r := range runData.CheckRuns {
		if r.GetName() == "miniprow" {
			continue
		}
		hasExternal = true
		if r.GetStatus() != "completed" {
			pending = true
			continue
		}
		if !CheckConclusionPasses(r.GetConclusion()) {
			failed = true
		}
	}
	return pending, failed, hasExternal, nil
}

// ConditionsPass returns true when all labels listed in
// Options.RequiredLabels are present on the pull request.
func (m *Manager) ConditionsPass(ctx context.Context, pr *PullRequest) (bool, error) {
	if len(m.Options.RequiredLabels) == 0 {
		return true, nil
	}
	labels, err := m.labelSet(ctx, pr)
	if err != nil {
		return false, err
	}
	for _, required := range m.Options.RequiredLabels {
		if _, ok := labels[strings.ToLower(required)]; !ok {
			m.Log(ctx, "Not merging: %s/%s#%d missing required label %q", pr.Owner, pr.Repo, pr.Number, required)
			return false, nil
		}
	}
	return true, nil
}

// ApproversPass indicates whether the PR has received approval from an
// authorised OWNERS-listed approver. The approve plugin enforces the
// OWNERS check and applies the `approved` label on success, so here we
// only need to look for that label.
func (m *Manager) ApproversPass(ctx context.Context, pr *PullRequest) (bool, error) {
	labels, err := m.labelSet(ctx, pr)
	if err != nil {
		return false, err
	}
	if _, ok := labels[ApprovedLabel]; !ok {
		m.Log(ctx, "Not merging: %s/%s#%d is not approved", pr.Owner, pr.Repo, pr.Number)
		return false, nil
	}
	return true, nil
}

// labelSet returns the lower-cased labels currently set on a PR.
func (m *Manager) labelSet(ctx context.Context, pr *PullRequest) (map[string]struct{}, error) {
	out := map[string]struct{}{}
	opt := &github.ListOptions{PerPage: 100}
	for {
		labels, resp, err := m.client.Issues.ListLabelsByIssue(ctx, pr.Owner, pr.Repo, pr.Number, opt)
		if err != nil {
			return nil, fmt.Errorf("listing labels for PR %d: %w", pr.Number, err)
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

// Log emits a log line via the clog logger carried on ctx.
func (m *Manager) Log(ctx context.Context, message string, params ...any) {
	clog.FromContext(ctx).InfoContext(ctx, fmt.Sprintf(message, params...))
}
