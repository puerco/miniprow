// SPDX-FileCopyrightText: Copyright 2025 Carabiner Systems, Inc
// SPDX-License-Identifier: Apache-2.0

package policy

import (
	"context"
	"errors"
	"testing"

	papi "github.com/carabiner-dev/policy/api/v1"
	"github.com/google/go-github/v84/github"
	gointoto "github.com/in-toto/attestation/go/v1"

	"github.com/carabiner-dev/miniprow/pkg/config"
	"github.com/carabiner-dev/miniprow/pkg/plugins"
	"github.com/carabiner-dev/miniprow/pkg/policyeval"
)

// fakeEvaluator returns a fixed result or error.
type fakeEvaluator struct {
	res *policyeval.Result
	err error
}

func (f fakeEvaluator) Evaluate(_ context.Context, _ *papi.PolicyRef, _ []string, _ string) (*policyeval.Result, error) {
	return f.res, f.err
}

func ref(id, uri string) *papi.PolicyRef {
	return &papi.PolicyRef{Id: id, Location: &gointoto.ResourceDescriptor{Uri: uri}}
}

func cfgEnforce(enforce bool) *config.Config {
	return &config.Config{Policy: config.PolicyConfig{Enforce: &enforce}}
}

func TestRunPolicyMapping(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		eval      fakeEvaluator
		enforce   bool
		wantConcl string
	}{
		{"pass enforced", fakeEvaluator{res: &policyeval.Result{Status: policyeval.StatusPASS}}, true, conclusionSuccess},
		{"pass not enforced", fakeEvaluator{res: &policyeval.Result{Status: policyeval.StatusPASS}}, false, conclusionSuccess},
		{"fail enforced", fakeEvaluator{res: &policyeval.Result{Status: policyeval.StatusFAIL}}, true, conclusionFailure},
		{"fail not enforced", fakeEvaluator{res: &policyeval.Result{Status: policyeval.StatusFAIL}}, false, conclusionNeutral},
		{"softfail enforced", fakeEvaluator{res: &policyeval.Result{Status: policyeval.StatusSOFTFAIL}}, true, conclusionNeutral},
		{"error enforced", fakeEvaluator{err: errors.New("boom")}, true, conclusionFailure},
		{"error not enforced", fakeEvaluator{err: errors.New("boom")}, false, conclusionNeutral},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			p := &Plugin{evaluator: tt.eval}
			gotConcl, _, summary := p.runPolicy(context.Background(), target{sha: "deadbeef"}, cfgEnforce(tt.enforce), ref("p", "file.json"))
			if gotConcl != tt.wantConcl {
				t.Fatalf("conclusion: got %q want %q", gotConcl, tt.wantConcl)
			}
			if summary == "" {
				t.Fatal("summary should not be empty")
			}
		})
	}
}

func TestSelectPolicies(t *testing.T) {
	t.Parallel()

	all := []*papi.PolicyRef{ref("a", "a.json"), ref("b", "b.json")}
	if got := selectPolicies(all, ""); len(got) != 2 {
		t.Fatalf("all: got %d", len(got))
	}
	if got := selectPolicies(all, "b"); len(got) != 1 || got[0].GetId() != "b" {
		t.Fatalf("by id: got %v", got)
	}
	if got := selectPolicies(all, "missing"); got != nil {
		t.Fatalf("missing: got %v", got)
	}
}

func TestTargetForPullRequest(t *testing.T) {
	t.Parallel()

	mk := func(action string) *plugins.Event {
		return &plugins.Event{
			Type: plugins.EventPullRequest,
			PullRequest: &github.PullRequestEvent{
				Action: github.Ptr(action),
				Number: github.Ptr(7),
				Repo: &github.Repository{
					Name:  github.Ptr("repo"),
					Owner: &github.User{Login: github.Ptr("org")},
				},
				PullRequest: &github.PullRequest{
					Head: &github.PullRequestBranch{SHA: github.Ptr("abc123")},
				},
			},
		}
	}

	p := &Plugin{}
	tgt, ok := p.targetFor(mk("opened"))
	if !ok {
		t.Fatal("opened should trigger")
	}
	if tgt.sha != "abc123" || tgt.number != 7 || tgt.owner != "org" || tgt.repo != "repo" {
		t.Fatalf("target: %+v", tgt)
	}
	if _, ok := p.targetFor(mk("closed")); ok {
		t.Fatal("closed should not trigger")
	}
}

func TestTargetForCheckRunRerequest(t *testing.T) {
	t.Parallel()

	ev := &plugins.Event{
		Type: plugins.EventCheckRun,
		CheckRun: &github.CheckRunEvent{
			Action: github.Ptr("rerequested"),
			Repo: &github.Repository{
				Name:  github.Ptr("repo"),
				Owner: &github.User{Login: github.Ptr("org")},
			},
			CheckRun: &github.CheckRun{
				Name:    github.Ptr(CheckPrefix + "slsa"),
				HeadSHA: github.Ptr("feed01"),
				PullRequests: []*github.PullRequest{
					{Number: github.Ptr(3)},
				},
			},
		},
	}

	p := &Plugin{}
	tgt, ok := p.targetFor(ev)
	if !ok {
		t.Fatal("rerequested policy check should trigger")
	}
	if tgt.policyID != "slsa" || tgt.sha != "feed01" || tgt.number != 3 {
		t.Fatalf("target: %+v", tgt)
	}

	// A re-request for a non-policy check must not trigger.
	ev.CheckRun.CheckRun.Name = github.Ptr("some-other-check")
	if _, ok := p.targetFor(ev); ok {
		t.Fatal("non-policy check should not trigger")
	}
}

func TestHasRetest(t *testing.T) {
	t.Parallel()

	if !hasRetest("please re-run\n/retest\nthanks") {
		t.Fatal("should detect /retest")
	}
	if hasRetest("/lgtm") {
		t.Fatal("should not detect /retest in /lgtm")
	}
}
