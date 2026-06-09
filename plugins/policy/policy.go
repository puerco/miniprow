// SPDX-FileCopyrightText: Copyright 2025 Carabiner Systems, Inc
// SPDX-License-Identifier: Apache-2.0

// Package policy evaluates AMPEL policies against a pull request's head
// commit and reports the outcome as a check run per policy. Each policy
// listed under `policy.policies` in `.miniprow.yaml` gets a check named
// "miniprow/policy/<id>". A failing policy produces a failing check
// (which blocks the merge via branch protection / the merge-status
// plugin) unless `policy.enforce` is false, in which case the failure is
// reported as non-blocking (neutral).
package policy

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	papi "github.com/carabiner-dev/policy/api/v1"
	"github.com/chainguard-dev/clog"
	"github.com/google/go-github/v84/github"

	"github.com/carabiner-dev/miniprow/pkg/commands"
	"github.com/carabiner-dev/miniprow/pkg/config"
	"github.com/carabiner-dev/miniprow/pkg/plugins"
	"github.com/carabiner-dev/miniprow/pkg/policyeval"
)

// Name is the plugin's registry identifier.
const Name = "policy"

// CheckPrefix is prepended to a policy id to form its check run name.
const CheckPrefix = "miniprow/policy/"

// RetestCommand re-runs all policy checks for a PR without a new commit.
const RetestCommand = "retest"

// verifyCommand and verifyPolicyArg let `/verify` (bare) and
// `/verify policy` re-trigger policy evaluation alongside `/retest`.
const (
	verifyCommand   = "verify"
	verifyPolicyArg = "policy"
)

// GitHub check run status and conclusion values.
const (
	statusInProgress  = "in_progress"
	statusCompleted   = "completed"
	conclusionSuccess = "success"
	conclusionFailure = "failure"
	conclusionNeutral = "neutral"
)

// Plugin implements plugins.Plugin.
type Plugin struct {
	factory   plugins.ClientFactory
	evaluator policyeval.Evaluator
}

// New returns a policy plugin backed by the given evaluator.
func New(factory plugins.ClientFactory, evaluator policyeval.Evaluator) *Plugin {
	return &Plugin{factory: factory, evaluator: evaluator}
}

// Name implements plugins.Plugin.
func (*Plugin) Name() string { return Name }

// Help implements plugins.HelpProvider.
func (*Plugin) Help() string {
	return `**policy** — AMPEL policy checks

Evaluates the policies listed under ` + "`policy.policies`" + ` in ` + "`.miniprow.yaml`" + ` against the PR's head commit, posting a ` + "`" + CheckPrefix + "<id>`" + ` check run per policy. A failing policy blocks the merge unless ` + "`policy.enforce`" + ` is ` + "`false`" + `.

**Commands:**
- ` + "`/retest`" + ` — re-evaluates all policies for the PR (e.g. after new attestations are published).
- ` + "`/verify policy`" + ` — same as ` + "`/retest`" + `; re-evaluates all policies (also runs as part of a bare ` + "`/verify`" + `).`
}

// Handles implements plugins.Plugin.
func (*Plugin) Handles(t plugins.EventType) bool {
	switch t {
	case plugins.EventPullRequest, plugins.EventCheckRun, plugins.EventIssueComment:
		return true
	case plugins.EventPullRequestReview, plugins.EventCheckSuite, plugins.EventPush:
		return false
	}
	return false
}

// target identifies a PR to evaluate, optionally narrowed to a single
// policy id (used when re-running a specific policy check).
type target struct {
	owner    string
	repo     string
	number   int
	sha      string
	policyID string // empty means "all configured policies"
}

// Handle implements plugins.Plugin.
func (p *Plugin) Handle(ctx context.Context, ev *plugins.Event, cfg *config.Config) error {
	if len(cfg.Policy.Policies) == 0 {
		return nil
	}

	tgt, ok := p.targetFor(ev)
	if !ok {
		return nil
	}

	client, err := p.factory.InstallationClient(ctx, ev.Installation)
	if err != nil {
		return fmt.Errorf("creating installation client: %w", err)
	}

	// Resolve the head SHA when the event did not carry it.
	if tgt.sha == "" {
		fullPR, _, err := client.PullRequests.Get(ctx, tgt.owner, tgt.repo, tgt.number)
		if err != nil {
			return fmt.Errorf("fetching PR: %w", err)
		}
		tgt.sha = fullPR.GetHead().GetSHA()
	}
	if tgt.sha == "" {
		return errors.New("could not determine head SHA")
	}

	refs := selectPolicies(cfg.Policy.Policies, tgt.policyID)
	if len(refs) == 0 {
		return nil
	}

	p.evaluateAll(ctx, client, tgt, cfg, refs)
	return nil
}

// targetFor decides whether and how an event triggers policy evaluation.
func (p *Plugin) targetFor(ev *plugins.Event) (target, bool) {
	switch ev.Type {
	case plugins.EventPullRequest:
		pr := ev.PullRequest
		if pr == nil {
			return target{}, false
		}
		switch pr.GetAction() {
		case "opened", "synchronize", "reopened":
		default:
			return target{}, false
		}
		return target{
			owner:  pr.GetRepo().GetOwner().GetLogin(),
			repo:   pr.GetRepo().GetName(),
			number: pr.GetNumber(),
			sha:    pr.GetPullRequest().GetHead().GetSHA(),
		}, true

	case plugins.EventCheckRun:
		cr := ev.CheckRun
		if cr == nil || cr.GetAction() != "rerequested" {
			return target{}, false
		}
		name := cr.GetCheckRun().GetName()
		if !strings.HasPrefix(name, CheckPrefix) {
			return target{}, false
		}
		prs := cr.GetCheckRun().PullRequests
		if len(prs) == 0 {
			return target{}, false
		}
		return target{
			owner:    cr.GetRepo().GetOwner().GetLogin(),
			repo:     cr.GetRepo().GetName(),
			number:   prs[0].GetNumber(),
			sha:      cr.GetCheckRun().GetHeadSHA(),
			policyID: strings.TrimPrefix(name, CheckPrefix),
		}, true

	case plugins.EventIssueComment:
		ic := ev.IssueComment
		if ic == nil || ic.GetAction() != "created" || !ic.GetIssue().IsPullRequest() {
			return target{}, false
		}
		// Skip closed/merged PRs so a bare /verify that merges a PR in the
		// same dispatch doesn't trigger a pointless re-evaluation on it.
		if ic.GetIssue().GetState() == "closed" {
			return target{}, false
		}
		if !triggersReeval(ic.GetComment().GetBody()) {
			return target{}, false
		}
		return target{
			owner:  ic.GetRepo().GetOwner().GetLogin(),
			repo:   ic.GetRepo().GetName(),
			number: ic.GetIssue().GetNumber(),
			// issue_comment carries no head SHA; Handle resolves it.
		}, true

	case plugins.EventPullRequestReview, plugins.EventCheckSuite, plugins.EventPush:
		return target{}, false
	}
	return target{}, false
}

// triggersReeval reports whether the comment body asks for a fresh policy
// evaluation. That is `/retest`, a bare `/verify` (full-recovery sweep),
// or `/verify policy`. `/verify labels` does not re-evaluate policies.
func triggersReeval(body string) bool {
	for _, c := range commands.Parse(body) {
		switch c.Name {
		case RetestCommand:
			return true
		case verifyCommand:
			if len(c.Args) == 0 || strings.EqualFold(c.Args[0], verifyPolicyArg) {
				return true
			}
		}
	}
	return false
}

// selectPolicies returns the policies to evaluate. When id is non-empty,
// only the matching policy is returned.
func selectPolicies(all []*papi.PolicyRef, id string) []*papi.PolicyRef {
	if id == "" {
		return all
	}
	for _, ref := range all {
		if ref.GetId() == id {
			return []*papi.PolicyRef{ref}
		}
	}
	return nil
}

// evaluateAll posts an in-progress check for each policy, then evaluates
// them concurrently and completes each check with the outcome. Work runs
// within the calling (request) goroutine so it survives on platforms that
// pause instances between requests.
func (p *Plugin) evaluateAll(ctx context.Context, client *github.Client, tgt target, cfg *config.Config, refs []*papi.PolicyRef) {
	log := clog.FromContext(ctx).With("repo", tgt.owner+"/"+tgt.repo, "pr", tgt.number)

	var wg sync.WaitGroup
	for _, ref := range refs {
		wg.Add(1)
		go func(ref *papi.PolicyRef) {
			defer wg.Done()
			p.evaluateOne(ctx, client, tgt, cfg, ref)
		}(ref)
	}
	wg.Wait()
	log.InfoContext(ctx, "evaluated policies", "count", len(refs))
}

// evaluateOne creates an in-progress check, runs the policy, and updates
// the check with the result.
func (p *Plugin) evaluateOne(ctx context.Context, client *github.Client, tgt target, cfg *config.Config, ref *papi.PolicyRef) {
	id := ref.GetId()
	name := CheckPrefix + id
	log := clog.FromContext(ctx).With("repo", tgt.owner+"/"+tgt.repo, "pr", tgt.number, "policy", id)

	run, _, err := client.Checks.CreateCheckRun(ctx, tgt.owner, tgt.repo, github.CreateCheckRunOptions{
		Name:    name,
		HeadSHA: tgt.sha,
		Status:  github.Ptr(statusInProgress),
		Output: &github.CheckRunOutput{
			Title:   github.Ptr("Evaluating policy"),
			Summary: github.Ptr(fmt.Sprintf("Evaluating policy `%s` against `%s`.", id, shortSHA(tgt.sha))),
		},
	})
	if err != nil {
		log.ErrorContext(ctx, "creating policy check run", "err", err)
		return
	}

	conclusion, title, summary := p.runPolicy(ctx, tgt, cfg, ref)
	log.InfoContext(ctx, "policy evaluated", "conclusion", conclusion)

	_, _, err = client.Checks.UpdateCheckRun(ctx, tgt.owner, tgt.repo, run.GetID(), github.UpdateCheckRunOptions{
		Name:       name,
		Status:     github.Ptr(statusCompleted),
		Conclusion: github.Ptr(conclusion),
		Output: &github.CheckRunOutput{
			Title:   github.Ptr(title),
			Summary: github.Ptr(summary),
		},
	})
	if err != nil {
		log.ErrorContext(ctx, "updating policy check run", "err", err)
	}
}

// runPolicy evaluates a single policy and maps its outcome to a GitHub
// check conclusion plus a title and summary.
func (p *Plugin) runPolicy(ctx context.Context, tgt target, cfg *config.Config, ref *papi.PolicyRef) (conclusion, title, summary string) {
	id := ref.GetId()
	res, err := p.safeEvaluate(ctx, ref, cfg.Policy.Repositories, tgt.sha)
	if err != nil {
		// Fail closed when enforcing: an unverifiable policy must not let
		// the PR merge. When not enforcing, surface it as non-blocking.
		if cfg.IsPolicyEnforce() {
			return conclusionFailure, "Policy evaluation error",
				fmt.Sprintf("Could not evaluate policy `%s`:\n\n```\n%v\n```\n\nUse `/retest` to try again.", id, err)
		}
		return conclusionNeutral, "Policy evaluation error (not enforced)",
			fmt.Sprintf("Could not evaluate policy `%s` (not enforced):\n\n```\n%v\n```", id, err)
	}

	switch res.Status {
	case policyeval.StatusPASS:
		return conclusionSuccess, "Policy passed", orDefault(res.Summary, fmt.Sprintf("Policy `%s` passed.", id))
	case policyeval.StatusSOFTFAIL:
		return conclusionNeutral, "Policy soft-failed", orDefault(res.Summary, fmt.Sprintf("Policy `%s` soft-failed.", id))
	default: // FAIL (and any unexpected status) is treated as a failure.
		if cfg.IsPolicyEnforce() {
			return conclusionFailure, "Policy failed", orDefault(res.Summary, fmt.Sprintf("Policy `%s` failed.", id))
		}
		return conclusionNeutral, "Policy failed (not enforced)",
			"Policy is not enforced (`policy.enforce: false`), so this failure does not block the merge.\n\n" +
				orDefault(res.Summary, fmt.Sprintf("Policy `%s` failed.", id))
	}
}

// safeEvaluate runs the evaluator, converting a panic from the embedded
// verifier into an error so a misbehaving policy or attestation can never
// take down the server process.
func (p *Plugin) safeEvaluate(ctx context.Context, ref *papi.PolicyRef, repositories []string, sha string) (res *policyeval.Result, err error) {
	defer func() {
		if r := recover(); r != nil {
			res = nil
			err = fmt.Errorf("policy evaluation panicked: %v", r)
		}
	}()
	return p.evaluator.Evaluate(ctx, ref, repositories, sha)
}

func orDefault(s, def string) string {
	if strings.TrimSpace(s) == "" {
		return def
	}
	return s
}

func shortSHA(sha string) string {
	if len(sha) > 8 {
		return sha[:8]
	}
	return sha
}
