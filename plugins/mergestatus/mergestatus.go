// SPDX-FileCopyrightText: Copyright 2025 Carabiner Systems, Inc
// SPDX-License-Identifier: Apache-2.0

// Package mergestatus posts a GitHub check run on each PR reflecting
// whether the merge conditions are met (required labels present, all
// checks pass, approved). The check run name is "miniprow" and can be
// required in the repo's branch protection rules to prevent manual
// merges.
package mergestatus

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/chainguard-dev/clog"
	"github.com/google/go-github/v84/github"

	"github.com/carabiner-dev/miniprow/pkg/config"
	"github.com/carabiner-dev/miniprow/pkg/plugins"
	"github.com/carabiner-dev/miniprow/pkg/pullrequest"
	"github.com/carabiner-dev/miniprow/plugins/override"
)

// CheckName is the name of the check run posted on the PR.
const CheckName = "miniprow"

// Name is the plugin's registry identifier.
const Name = "merge-status"

// GitHub check run status and conclusion values.
const (
	statusCompleted   = "completed"
	conclusionSuccess = "success"
)

// Plugin implements plugins.Plugin.
type Plugin struct {
	factory  plugins.ClientFactory
	registry *plugins.Registry

	// mergeFailed tracks PRs where a merge was attempted and failed, keyed
	// by "owner/repo#number". The value records the state fingerprint
	// (SHA + sorted labels) at the time of failure plus an optional
	// expiry. A deterministic rejection (merge conflict / not mergeable)
	// has a zero expiry and blocks retries until the fingerprint changes.
	// A retryable or external failure (e.g. a 403 from a missing App
	// permission, 404, rate limit, 5xx) instead gets a bounded cooldown
	// so the block self-heals once the external cause is fixed, without
	// re-attempting (and re-commenting) on every webhook event.
	mergeMu     sync.Mutex
	mergeFailed map[string]failedMerge // key = "owner/repo#number"
}

// failedMerge records a prior failed merge attempt for a PR.
type failedMerge struct {
	// stateKey is the SHA + sorted label fingerprint at the time of the
	// failure. When the PR's current fingerprint differs, the failure is
	// stale and a fresh attempt is made.
	stateKey string
	// expiry, when non-zero, is the time after which the cached failure
	// is ignored even if the fingerprint is unchanged. Zero means the
	// failure is deterministic for this fingerprint and never expires.
	expiry time.Time
}

// New returns a merge-status plugin.
func New(factory plugins.ClientFactory, registry *plugins.Registry) *Plugin {
	return &Plugin{
		factory:     factory,
		registry:    registry,
		mergeFailed: map[string]failedMerge{},
	}
}

// Name implements plugins.Plugin.
func (*Plugin) Name() string { return Name }

// Help implements plugins.HelpProvider.
func (*Plugin) Help() string {
	return `**merge-status** — Merge readiness check

Posts a ` + "`miniprow`" + ` check run on each PR reflecting whether it is ready to merge. The check passes when all required labels are present and all other checks succeed. Add ` + "`miniprow`" + ` as a required status check in branch protection to prevent manual merges.`
}

// Handles implements plugins.Plugin. We react to any event that can
// change the merge-readiness of a PR.
func (*Plugin) Handles(t plugins.EventType) bool {
	switch t {
	case plugins.EventPullRequest, plugins.EventIssueComment,
		plugins.EventCheckSuite, plugins.EventCheckRun:
		return true
	case plugins.EventPullRequestReview, plugins.EventPush:
		return false
	}
	return false
}

// Handle implements plugins.Plugin.
func (p *Plugin) Handle(ctx context.Context, ev *plugins.Event, cfg *config.Config) error {
	// Skip events triggered by our own check run to avoid loops.
	if ev.Type == plugins.EventCheckRun && ev.CheckRun != nil &&
		ev.CheckRun.GetCheckRun().GetName() == CheckName {
		return nil
	}

	prs, err := affectedPRs(ev)
	if err != nil {
		return err
	}

	client, err := p.factory.InstallationClient(ctx, ev.Installation)
	if err != nil {
		return fmt.Errorf("creating installation client: %w", err)
	}

	// GitHub leaves PullRequests empty on check_run/check_suite events
	// when the PR head is in a fork. Look up PRs by the commit SHA so
	// fork PRs still get their merge status refreshed.
	if len(prs) == 0 {
		prs, err = lookupPRsByCommit(ctx, client, ev)
		if err != nil {
			clog.FromContext(ctx).ErrorContext(ctx, "looking up PRs by commit", "err", err)
			return nil
		}
	}
	if len(prs) == 0 {
		return nil
	}

	for _, pr := range prs {
		if err := p.updateStatus(ctx, ev.Type, client, pr, cfg); err != nil {
			clog.FromContext(ctx).ErrorContext(ctx, "updating merge status",
				"pr", pr.number, "err", err)
		}
	}
	return nil
}

type prRef struct {
	owner  string
	repo   string
	number int
	sha    string
	author string
}

// affectedPRs extracts the PRs that need a status update from the event.
func affectedPRs(ev *plugins.Event) ([]prRef, error) {
	switch ev.Type {
	case plugins.EventPullRequest:
		pr := ev.PullRequest
		if pr == nil {
			return nil, errors.New("pull request payload missing")
		}
		action := pr.GetAction()
		if action != "opened" && action != "synchronize" && action != "reopened" && action != "labeled" && action != "unlabeled" {
			return nil, nil
		}
		return []prRef{{
			owner:  pr.GetRepo().GetOwner().GetLogin(),
			repo:   pr.GetRepo().GetName(),
			number: pr.GetNumber(),
			sha:    pr.GetPullRequest().GetHead().GetSHA(),
			author: pr.GetPullRequest().GetUser().GetLogin(),
		}}, nil

	case plugins.EventIssueComment:
		ic := ev.IssueComment
		if ic == nil || !ic.GetIssue().IsPullRequest() {
			return nil, nil
		}
		// We don't have the head SHA from the issue_comment event, so
		// we leave sha empty — updateStatus will fetch it.
		return []prRef{{
			owner:  ic.GetRepo().GetOwner().GetLogin(),
			repo:   ic.GetRepo().GetName(),
			number: ic.GetIssue().GetNumber(),
		}}, nil

	case plugins.EventCheckSuite:
		cs := ev.CheckSuite
		if cs == nil {
			return nil, nil
		}
		var out []prRef
		for _, pr := range cs.GetCheckSuite().PullRequests {
			out = append(out, prRef{
				owner:  cs.GetRepo().GetOwner().GetLogin(),
				repo:   cs.GetRepo().GetName(),
				number: pr.GetNumber(),
				sha:    pr.GetHead().GetSHA(),
			})
		}
		return out, nil

	case plugins.EventCheckRun:
		cr := ev.CheckRun
		if cr == nil {
			return nil, nil
		}
		var out []prRef
		for _, pr := range cr.GetCheckRun().PullRequests {
			out = append(out, prRef{
				owner:  cr.GetRepo().GetOwner().GetLogin(),
				repo:   cr.GetRepo().GetName(),
				number: pr.GetNumber(),
				sha:    pr.GetHead().GetSHA(),
			})
		}
		return out, nil

	case plugins.EventPullRequestReview, plugins.EventPush:
		return nil, nil
	}
	return nil, nil
}

// lookupPRsByCommit asks GitHub which open PRs include the event's head
// commit. Used as a fallback for fork PRs, where check_run/check_suite
// webhooks omit the pull_requests array.
func lookupPRsByCommit(ctx context.Context, client *github.Client, ev *plugins.Event) ([]prRef, error) {
	var owner, repo, sha string
	switch ev.Type {
	case plugins.EventCheckRun:
		if ev.CheckRun == nil {
			return nil, nil
		}
		owner = ev.CheckRun.GetRepo().GetOwner().GetLogin()
		repo = ev.CheckRun.GetRepo().GetName()
		sha = ev.CheckRun.GetCheckRun().GetHeadSHA()
	case plugins.EventCheckSuite:
		if ev.CheckSuite == nil {
			return nil, nil
		}
		owner = ev.CheckSuite.GetRepo().GetOwner().GetLogin()
		repo = ev.CheckSuite.GetRepo().GetName()
		sha = ev.CheckSuite.GetCheckSuite().GetHeadSHA()
	case plugins.EventPullRequest, plugins.EventIssueComment,
		plugins.EventPullRequestReview, plugins.EventPush:
		return nil, nil
	}
	if owner == "" || repo == "" || sha == "" {
		return nil, nil
	}

	pulls, _, err := client.PullRequests.ListPullRequestsWithCommit(ctx, owner, repo, sha, nil)
	if err != nil {
		return nil, fmt.Errorf("listing PRs for commit %s: %w", sha, err)
	}
	var out []prRef
	for _, pr := range pulls {
		if pr.GetState() != "open" {
			continue
		}
		out = append(out, prRef{
			owner:  owner,
			repo:   repo,
			number: pr.GetNumber(),
			sha:    sha,
			author: pr.GetUser().GetLogin(),
		})
	}
	return out, nil
}

func (p *Plugin) updateStatus(ctx context.Context, eventType plugins.EventType, client *github.Client, pr prRef, cfg *config.Config) error {
	log := clog.FromContext(ctx).With("repo", pr.owner+"/"+pr.repo, "pr", pr.number)

	// Resolve head SHA and author if not available from the event.
	sha := pr.sha
	author := pr.author
	if sha == "" || author == "" {
		fullPR, _, err := client.PullRequests.Get(ctx, pr.owner, pr.repo, pr.number)
		if err != nil {
			return fmt.Errorf("fetching PR: %w", err)
		}
		if sha == "" {
			sha = fullPR.GetHead().GetSHA()
		}
		if author == "" {
			author = fullPR.GetUser().GetLogin()
		}
	}
	if sha == "" {
		return errors.New("could not determine head SHA")
	}

	rd, labels, err := p.computeReadiness(ctx, client, pr.owner, pr.repo, pr.number, sha, author, cfg)
	if err != nil {
		return err
	}

	status, conclusion, title, summary := buildCheckOutput(rd)
	log.InfoContext(ctx, "setting merge status", "status", status, "conclusion", conclusion, "sha", sha[:min(len(sha), 8)])

	opts := github.CreateCheckRunOptions{
		Name:    CheckName,
		HeadSHA: sha,
		Status:  github.Ptr(status),
		Output: &github.CheckRunOutput{
			Title:   github.Ptr(title),
			Summary: github.Ptr(summary),
		},
	}
	if status == statusCompleted {
		opts.Conclusion = github.Ptr(conclusion)
	}
	if _, _, err := client.Checks.CreateCheckRun(ctx, pr.owner, pr.repo, opts); err != nil {
		return fmt.Errorf("creating check run: %w", err)
	}

	p.reconcileMerge(ctx, eventType, client, pr, cfg, sha, conclusion, rd.NoCI, labels)
	return nil
}

// Readiness summarizes whether a PR meets every merge condition. It is
// computed on demand by updateStatus (to post the `miniprow` check run)
// and by the exported Evaluate/Verify methods (used by the /verify
// command). The string slices hold human-readable explanations.
//
// Conditions are split along two axes: label vs. check (so `/verify
// labels` can report just the label subset) and pending vs. problem
// (pending conditions are "waiting", problems are outright failures —
// this drives the check-run colour).
type Readiness struct {
	// SHA is the head commit the evaluation ran against.
	SHA string
	// NoCI is true when require_ci is on but no external check exists. The
	// PR is otherwise ready but miniprow will not merge it without CI.
	NoCI bool

	labelPending  []string // missing required labels + audit "should be present"
	checkPending  []string // external checks not yet completed
	labelProblems []string // audit "should not be present" (e.g. a /hold)
	checkProblems []string // external checks that failed (and not overridden)
}

// NewReadiness assembles a Readiness from its label- and check-related
// issue lists. It is for callers (and tests) that synthesize a result
// rather than computing one via Evaluate/Verify; the issues are recorded
// as pending conditions. An empty result with noCI false is Ready.
func NewReadiness(sha string, noCI bool, labelIssues, checkIssues []string) *Readiness {
	return &Readiness{SHA: sha, NoCI: noCI, labelPending: labelIssues, checkPending: checkIssues}
}

func (r *Readiness) pending() []string {
	return append(append([]string{}, r.labelPending...), r.checkPending...)
}

func (r *Readiness) problems() []string {
	return append(append([]string{}, r.labelProblems...), r.checkProblems...)
}

// Ready reports whether every merge condition is satisfied. It does not
// consider NoCI: a PR can be Ready yet still be held back from merging
// because no CI checks exist (see Verify).
func (r *Readiness) Ready() bool {
	return len(r.labelPending)+len(r.checkPending)+len(r.labelProblems)+len(r.checkProblems) == 0
}

// LabelIssues returns the unmet label-related conditions (missing required
// labels and audit assertions). Used by `/verify labels`.
func (r *Readiness) LabelIssues() []string {
	return append(append([]string{}, r.labelPending...), r.labelProblems...)
}

// AllIssues returns every unmet condition, pending ones first.
func (r *Readiness) AllIssues() []string {
	return append(r.pending(), r.problems()...)
}

// computeReadiness evaluates the merge conditions for a PR: required
// labels, external check runs, and the plugin audit. It returns the
// readiness and the PR's current label set (reused by reconcileMerge).
func (p *Plugin) computeReadiness(ctx context.Context, client *github.Client, owner, repo string, number int, sha, author string, cfg *config.Config) (*Readiness, map[string]struct{}, error) {
	log := clog.FromContext(ctx)
	rd := &Readiness{SHA: sha}

	labels, err := labelSet(ctx, client, owner, repo, number)
	if err != nil {
		return nil, nil, fmt.Errorf("listing labels: %w", err)
	}

	// 1. Required labels from config.
	for _, required := range cfg.RequiredLabels {
		if _, ok := labels[strings.ToLower(required)]; !ok {
			rd.labelPending = append(rd.labelPending, fmt.Sprintf("Missing required label: `%s`", required))
		}
	}

	// 2. Check whether other check runs pass (excluding our own).
	overridden := override.IsOverridden(labels)
	cr := evaluateCheckRuns(ctx, client, owner, repo, sha)
	rd.NoCI = cfg.IsRequireCI() && !cr.hasExternalChecks
	if cr.pending != "" {
		rd.checkPending = append(rd.checkPending, cr.pending)
	}
	if cr.failed != "" && !overridden {
		rd.checkProblems = append(rd.checkProblems, cr.failed)
	} else if cr.failed != "" && overridden {
		log.InfoContext(ctx, "checks failing but override is active, skipping failures")
	}

	// 3. Audit: ask all plugins if labels match the PR state.
	auditInfo := plugins.PRAuditInfo{Owner: owner, Repo: repo, Number: number, Author: author, SHA: sha}
	assertions := p.registry.CollectAudit(ctx, client, auditInfo, cfg)
	missingReq, presentForbid := plugins.EvaluateAudit(assertions, labels)
	for _, a := range missingReq {
		rd.labelPending = append(rd.labelPending, fmt.Sprintf("Audit: label `%s` should be present (%s)", a.Label, a.Reason))
	}
	for _, a := range presentForbid {
		rd.labelProblems = append(rd.labelProblems, fmt.Sprintf("Audit: label `%s` should not be present (%s)", a.Label, a.Reason))
	}

	return rd, labels, nil
}

// buildCheckOutput maps a Readiness to the `miniprow` check run's status,
// conclusion, title and summary.
func buildCheckOutput(rd *Readiness) (status, conclusion, title, summary string) {
	pending := rd.pending()
	problems := rd.problems()
	allProblems := rd.AllIssues()

	switch {
	case len(allProblems) == 0 && rd.NoCI:
		return statusCompleted, conclusionSuccess,
			"Ready to merge (auto-merge disabled — no CI checks found)",
			"All required labels are present and audit is clean, but no external CI checks were found. " +
				"miniprow will not auto-merge until at least one CI check is configured. " +
				"To override this, set `merge.require_ci: false` in `.miniprow.yaml`."
	case len(allProblems) == 0:
		return statusCompleted, conclusionSuccess,
			"Ready to merge",
			"All required labels are present, checks pass, and audit is clean."
	case len(problems) > 0:
		// Actual failures — red (completed + failure).
		title = fmt.Sprintf("Not ready to merge — %s", allProblems[0])
		if len(allProblems) > 1 {
			title = fmt.Sprintf("Not ready to merge — %s (+%d more)", allProblems[0], len(allProblems)-1)
		}
		return statusCompleted, "failure", title, strings.Join(allProblems, "\n")
	default:
		// Only pending conditions — in_progress blocks merge in branch
		// protection (unlike neutral which allows it).
		title = fmt.Sprintf("Waiting — %s", pending[0])
		if len(pending) > 1 {
			title = fmt.Sprintf("Waiting — %s (+%d more)", pending[0], len(pending)-1)
		}
		return "in_progress", "", title, strings.Join(pending, "\n")
	}
}

// Evaluate computes a PR's merge readiness on demand without posting a
// check run or attempting a merge. It is used by `/verify labels`.
func (p *Plugin) Evaluate(ctx context.Context, client *github.Client, owner, repo string, number int, cfg *config.Config) (*Readiness, error) {
	sha, author, err := resolveHead(ctx, client, owner, repo, number)
	if err != nil {
		return nil, err
	}
	rd, _, err := p.computeReadiness(ctx, client, owner, repo, number, sha, author, cfg)
	return rd, err
}

// Verify evaluates merge readiness and, when every condition is met,
// forces a merge attempt. Unlike the event-driven path it bypasses the
// issue_comment timing guard and clears any cached merge failure, so a
// PR that miniprow left stuck is retried. It honours require_ci (it will
// not merge a CI-less PR) but ignores auto_merge, since /verify is an
// explicit human request to merge now. It returns the readiness and
// whether a merge was performed; a non-nil error with a non-nil Readiness
// means the PR was ready but the merge attempt failed.
func (p *Plugin) Verify(ctx context.Context, client *github.Client, owner, repo string, number int, cfg *config.Config) (*Readiness, bool, error) {
	sha, author, err := resolveHead(ctx, client, owner, repo, number)
	if err != nil {
		return nil, false, err
	}
	rd, labels, err := p.computeReadiness(ctx, client, owner, repo, number, sha, author, cfg)
	if err != nil {
		return nil, false, err
	}
	if !rd.Ready() || rd.NoCI {
		return rd, false, nil
	}

	// Explicit /verify: drop any cached failure and force a fresh attempt.
	key := fmt.Sprintf("%s/%s#%d", owner, repo, number)
	p.mergeMu.Lock()
	delete(p.mergeFailed, key)
	p.mergeMu.Unlock()

	pr := prRef{owner: owner, repo: repo, number: number, sha: sha, author: author}
	mergeErr := p.tryMerge(ctx, client, pr, cfg)
	if mergeErr == nil {
		return rd, true, nil
	}

	clog.FromContext(ctx).ErrorContext(ctx, "verify merge attempt failed", "err", mergeErr)
	entry := failedMerge{stateKey: stateKeyFor(sha, labels)}
	if !isDeterministicMergeRejection(mergeErr) {
		entry.expiry = time.Now().Add(mergeFailureCooldown)
	}
	p.mergeMu.Lock()
	p.mergeFailed[key] = entry
	p.mergeMu.Unlock()
	return rd, false, mergeErr
}

// resolveHead fetches a PR's head SHA and author login.
func resolveHead(ctx context.Context, client *github.Client, owner, repo string, number int) (sha, author string, err error) {
	fullPR, _, err := client.PullRequests.Get(ctx, owner, repo, number)
	if err != nil {
		return "", "", fmt.Errorf("fetching PR: %w", err)
	}
	return fullPR.GetHead().GetSHA(), fullPR.GetUser().GetLogin(), nil
}

// stateKeyFor builds the SHA + sorted-label fingerprint used to decide
// whether a cached merge failure still applies to the PR's current state.
func stateKeyFor(sha string, labels map[string]struct{}) string {
	labelNames := make([]string, 0, len(labels))
	for l := range labels {
		labelNames = append(labelNames, l)
	}
	slices.Sort(labelNames)
	return sha + "|" + strings.Join(labelNames, ",")
}

// reconcileMerge attempts the merge when the PR is ready, or clears any
// stale cached failure when it has left the ready state.
//
// Merges are only acted on for events where labels have settled. We skip
// issue_comment events — that is when our own plugins may still be
// modifying labels in the same dispatch cycle (e.g. /hold adding a label).
// pull_request labeled/unlabeled and check_suite/check_run events fire
// AFTER the label change has propagated, making them safe for merge
// decisions.
func (p *Plugin) reconcileMerge(ctx context.Context, eventType plugins.EventType, client *github.Client, pr prRef, cfg *config.Config, sha, conclusion string, noCI bool, labels map[string]struct{}) {
	log := clog.FromContext(ctx).With("repo", pr.owner+"/"+pr.repo, "pr", pr.number)
	canMerge := eventType != plugins.EventIssueComment
	key := fmt.Sprintf("%s/%s#%d", pr.owner, pr.repo, pr.number)

	switch {
	case conclusion == conclusionSuccess && canMerge && !noCI && cfg.IsAutoMerge():
		p.attemptMerge(ctx, client, pr, cfg, sha, key, labels)
	case conclusion != conclusionSuccess && canMerge:
		// The PR left the ready state (a required label was removed or a
		// check is now failing). Forget any cached merge failure so that
		// returning to a ready state is treated as a fresh attempt — this
		// makes removing and re-adding a required label (e.g. `lgtm`) work
		// as an intuitive manual retry instead of replaying the same key.
		p.mergeMu.Lock()
		if _, ok := p.mergeFailed[key]; ok {
			delete(p.mergeFailed, key)
			log.InfoContext(ctx, "clearing cached merge failure: PR left ready state")
		}
		p.mergeMu.Unlock()
	}
}

// attemptMerge merges the PR unless a still-valid cached failure for the
// current state fingerprint blocks it, recording the outcome.
func (p *Plugin) attemptMerge(ctx context.Context, client *github.Client, pr prRef, cfg *config.Config, sha, key string, labels map[string]struct{}) {
	log := clog.FromContext(ctx).With("repo", pr.owner+"/"+pr.repo, "pr", pr.number)

	// Build a state fingerprint from SHA + sorted label names so that any
	// label change (hold, override, lgtm, approved) also triggers a fresh
	// merge attempt on the same commit.
	stateKey := stateKeyFor(sha, labels)

	p.mergeMu.Lock()
	prev, hadPrev := p.mergeFailed[key]
	p.mergeMu.Unlock()

	// A cached failure blocks a retry only while it applies to the current
	// fingerprint and has not expired. Deterministic failures (zero expiry)
	// block until the fingerprint changes; retryable or external failures
	// expire after a cooldown so the block clears once the underlying cause
	// is fixed.
	if hadPrev && prev.stateKey == stateKey &&
		(prev.expiry.IsZero() || time.Now().Before(prev.expiry)) {
		log.InfoContext(ctx, "skipping merge: already failed for this state", "sha", sha[:min(len(sha), 8)])
		return
	}

	mergeErr := p.tryMerge(ctx, client, pr, cfg)
	if mergeErr == nil {
		// Merge succeeded — clear failure state.
		p.mergeMu.Lock()
		delete(p.mergeFailed, key)
		p.mergeMu.Unlock()
		return
	}

	log.ErrorContext(ctx, "merge attempt failed", "err", mergeErr)
	entry := failedMerge{stateKey: stateKey}
	if !isDeterministicMergeRejection(mergeErr) {
		// Retryable/external error (permissions, rate limit, 5xx, ...):
		// don't block permanently — retry after a cooldown rather than on
		// every event.
		entry.expiry = time.Now().Add(mergeFailureCooldown)
	}
	p.mergeMu.Lock()
	p.mergeFailed[key] = entry
	p.mergeMu.Unlock()
	p.postMergeFailure(ctx, client, pr, mergeErr)
}

const maxMergeRetries = 3

// mergeFailureCooldown bounds how long a retryable/external merge failure
// (permissions, rate limit, 5xx, ...) suppresses retries for an unchanged
// PR fingerprint. It stops per-event hammering while still letting the
// merge recover automatically once the cause is fixed.
const mergeFailureCooldown = 5 * time.Minute

func (p *Plugin) tryMerge(ctx context.Context, client *github.Client, pr prRef, cfg *config.Config) error {
	log := clog.FromContext(ctx)

	fullPR, _, err := client.PullRequests.Get(ctx, pr.owner, pr.repo, pr.number)
	if err != nil {
		return fmt.Errorf("fetching PR: %w", err)
	}

	opts := []pullrequest.OpFn{
		pullrequest.WithClient(client),
		pullrequest.WithMergeMethod(cfg.Merge.Method),
		pullrequest.WithRequiredLabels(cfg.RequiredLabels),
		pullrequest.WithRequireCI(cfg.IsRequireCI()),
	}
	if sp, ok := p.factory.(plugins.SignoffProvider); ok {
		opts = append(opts, pullrequest.WithSignoff(sp.SignoffIdentity()))
	}
	mgr, err := pullrequest.NewManager(opts...)
	if err != nil {
		return fmt.Errorf("creating manager: %w", err)
	}

	prData := &pullrequest.PullRequest{
		Number:        pr.number,
		Author:        fullPR.GetUser().GetLogin(),
		Owner:         pr.owner,
		Repo:          pr.repo,
		HeadCommitSHA: fullPR.GetHead().GetSHA(),
	}

	var lastErr error
	for attempt := range maxMergeRetries {
		log.InfoContext(ctx, "attempting merge", "pr", pr.number, "attempt", attempt+1)
		lastErr = mgr.Merge(ctx, prData)
		if lastErr == nil {
			return nil
		}
		// 405 "Merge already in progress" means another attempt is
		// already merging this PR — treat as success.
		if httpStatusCode(lastErr) == http.StatusMethodNotAllowed {
			log.InfoContext(ctx, "merge already in progress (405), treating as success")
			return nil
		}
		// Only retry on transient errors (5xx). Permanent errors (403,
		// 404, 409) should not be retried.
		if !isTransient(lastErr) {
			return lastErr
		}
		log.WarnContext(ctx, "transient merge error, retrying", "attempt", attempt+1, "err", lastErr)
		time.Sleep(time.Duration(attempt+1) * 2 * time.Second)
	}
	return lastErr
}

// httpStatusCode returns the HTTP status code from a GitHub API error, or 0
// if err is not (or does not wrap) a *github.ErrorResponse. Classification
// must key off this rather than substring-matching err.Error(): the error
// text embeds the request URL, whose host:port can contain digit sequences
// like "500" (common with ephemeral ports on Windows), producing false
// matches.
func httpStatusCode(err error) int {
	var ge *github.ErrorResponse
	if errors.As(err, &ge) && ge.Response != nil {
		return ge.Response.StatusCode
	}
	return 0
}

// githubErrorMessage returns the message GitHub attached to an API error
// (e.g. "Resource not accessible by integration"), or "" if err is not a
// GitHub API error.
func githubErrorMessage(err error) string {
	var ge *github.ErrorResponse
	if errors.As(err, &ge) {
		return ge.Message
	}
	return ""
}

// isTransient returns true for errors that are worth retrying (server
// errors, timeouts). Client errors (4xx) are permanent.
func isTransient(err error) bool {
	switch httpStatusCode(err) {
	case http.StatusInternalServerError, http.StatusBadGateway,
		http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return true
	}
	// Network-level failures (timeouts, resets) carry no HTTP status but
	// are still worth a retry.
	return strings.Contains(err.Error(), "timeout")
}

// isDeterministicMergeRejection reports whether err is a merge failure that
// depends only on the PR's own state (its commits/mergeability) and so will
// keep failing until that state changes. These are safe to cache until the
// PR fingerprint (SHA + labels) changes:
//
//   - 405: the PR is not mergeable (conflicts, out of date, ...).
//   - 409: a merge conflict on the head branch.
//
// Everything else — 403 (permissions / branch protection), 404, 429 (rate
// limit), 5xx, network timeouts, unknown errors — is retryable or fixable
// outside the PR, so it must NOT be cached as a permanent verdict.
func isDeterministicMergeRejection(err error) bool {
	switch httpStatusCode(err) {
	case http.StatusMethodNotAllowed, http.StatusConflict:
		return true
	}
	return false
}

// MergeFailureMessage renders a human-readable explanation of a failed
// merge attempt, keyed off the GitHub HTTP status. It is shared by the
// event-driven failure comment and the /verify command.
func MergeFailureMessage(mergeErr error) string {
	switch httpStatusCode(mergeErr) {
	case http.StatusForbidden:
		// A 403 has two very different causes. GitHub returns
		// "Resource not accessible by integration" when the app's
		// installation token lacks a permission the merge needs — most
		// often `workflows: write` (required to write a changed
		// `.github/workflows/` file during the merge) or `contents:
		// write`. Otherwise it is branch protection rejecting the merge.
		// Don't blame branch protection for what is really a missing
		// permission: branch protection doesn't even exist on private
		// repos in free-plan orgs, where this is almost always the
		// permission case.
		if strings.Contains(strings.ToLower(githubErrorMessage(mergeErr)), "not accessible by integration") {
			return "Merge failed: the miniprow app is not authorized to merge " +
				"(403: \"Resource not accessible by integration\"). This is a " +
				"missing app permission, not branch protection.\n\n" +
				"Two common causes:\n" +
				"- The PR changes a file under `.github/workflows/`. Writing a " +
				"workflow file during the merge requires the `workflows: write` " +
				"permission, which is separate from `contents`. If only PRs that " +
				"touch workflows fail to merge, this is it.\n" +
				"- The app is missing `contents: write` for this repository, or a " +
				"recently-added permission has not been accepted yet.\n\n" +
				"To fix: an organization or repository admin should grant the " +
				"missing permission to the miniprow GitHub App and accept the " +
				"update on the installation (Settings → GitHub Apps → miniprow). " +
				"The next merge attempt will then succeed."
		}
		return "Merge failed: GitHub rejected the merge request (403). " +
			"This usually means branch protection has `enforce_admins` enabled " +
			"and a non-required check is failing. The `/override` label only " +
			"affects miniprow's own check — GitHub's merge API independently " +
			"enforces that all checks pass when `enforce_admins` is on.\n\n" +
			"To fix: disable `enforce_admins` in branch protection, or fix the " +
			"failing check. (Note: branch protection and rulesets are unavailable " +
			"on private repositories in free-plan organizations — if this is one, " +
			"the app is more likely missing a required permission.)"
	case http.StatusMethodNotAllowed:
		return "Merge failed: the PR is not in a mergeable state (405). " +
			"This can happen if there are merge conflicts or the branch is out of date."
	case http.StatusConflict:
		return "Merge failed: conflict (409). The head branch may have been modified. " +
			"A new merge attempt will be made when the PR is updated."
	default:
		return fmt.Sprintf("Merge failed: %v\n\nA new attempt will be made when the PR state changes.", mergeErr)
	}
}

func (p *Plugin) postMergeFailure(ctx context.Context, client *github.Client, pr prRef, mergeErr error) {
	_, _, err := client.Issues.CreateComment(ctx, pr.owner, pr.repo, pr.number, &github.IssueComment{
		Body: github.Ptr(MergeFailureMessage(mergeErr)),
	})
	if err != nil {
		clog.FromContext(ctx).ErrorContext(ctx, "posting merge failure comment", "err", err)
	}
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

// checkResult holds the evaluation of all check runs on a commit.
type checkResult struct {
	// pending is non-empty when at least one check hasn't completed.
	pending string
	// failed is non-empty when at least one completed check didn't succeed.
	failed string
	// hasExternalChecks is true when at least one check run other than
	// miniprow exists on the commit.
	hasExternalChecks bool
}

func evaluateCheckRuns(ctx context.Context, client *github.Client, owner, repo, sha string) checkResult {
	runData, _, err := client.Checks.ListCheckRunsForRef(ctx, owner, repo, sha, nil)
	if err != nil {
		return checkResult{failed: fmt.Sprintf("Error listing checks: %v", err)}
	}
	var result checkResult
	for _, r := range runData.CheckRuns {
		if r.GetName() == CheckName {
			continue // skip our own check
		}
		result.hasExternalChecks = true
		if r.GetStatus() != "completed" {
			if result.pending == "" {
				result.pending = fmt.Sprintf("Check %q has not completed yet", r.GetName())
			}
			continue
		}
		if !pullrequest.CheckConclusionPasses(r.GetConclusion()) {
			if result.failed == "" {
				result.failed = fmt.Sprintf("Check %q concluded with %q", r.GetName(), r.GetConclusion())
			}
		}
	}
	return result
}
