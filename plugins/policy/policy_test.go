// SPDX-FileCopyrightText: Copyright 2025 Carabiner Systems, Inc
// SPDX-License-Identifier: Apache-2.0

package policy

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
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

// panicEvaluator always panics, modelling a misbehaving embedded verifier.
type panicEvaluator struct{}

func (panicEvaluator) Evaluate(_ context.Context, _ *papi.PolicyRef, _ []string, _ string) (*policyeval.Result, error) {
	panic("boom")
}

// checkOp records a check-run API call made against the fake GitHub server.
type checkOp struct {
	method     string // "create" or "update"
	name       string
	status     string
	conclusion string
	sha        string // head SHA (create only)
}

// ghServer is a minimal fake GitHub serving the check-run and pull-request
// endpoints the policy plugin touches.
type ghServer struct {
	mu      sync.Mutex
	ops     []checkOp
	headSHA string // returned by GET .../pulls/{n}
	nextID  int64
	t       *testing.T
}

func newGHServer(t *testing.T) (*ghServer, *httptest.Server) {
	t.Helper()
	gh := &ghServer{t: t}
	srv := httptest.NewServer(http.HandlerFunc(gh.serve))
	t.Cleanup(srv.Close)
	return gh, srv
}

func (g *ghServer) serve(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()

	switch {
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/check-runs"):
		var opts github.CreateCheckRunOptions
		g.decode(r, &opts)
		g.nextID++
		g.ops = append(g.ops, checkOp{method: "create", name: opts.Name, status: deref(opts.Status), sha: opts.HeadSHA})
		g.encode(w, &github.CheckRun{ID: github.Ptr(g.nextID), Name: github.Ptr(opts.Name)})

	case r.Method == http.MethodPatch && strings.Contains(r.URL.Path, "/check-runs/"):
		var opts github.UpdateCheckRunOptions
		g.decode(r, &opts)
		g.ops = append(g.ops, checkOp{method: "update", name: opts.Name, status: deref(opts.Status), conclusion: deref(opts.Conclusion)})
		g.encode(w, &github.CheckRun{ID: github.Ptr(int64(1))})

	case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/pulls/"):
		g.encode(w, &github.PullRequest{Head: &github.PullRequestBranch{SHA: github.Ptr(g.headSHA)}})

	default:
		g.t.Logf("unexpected request: %s %s", r.Method, r.URL.Path)
		http.NotFound(w, r)
	}
}

func (g *ghServer) decode(r *http.Request, v any) {
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		g.t.Errorf("decoding request body: %v", err)
	}
}

func (g *ghServer) encode(w http.ResponseWriter, v any) {
	if err := json.NewEncoder(w).Encode(v); err != nil {
		g.t.Errorf("encoding response: %v", err)
	}
}

// find returns the first recorded op matching method and check name.
func (g *ghServer) find(method, name string) (checkOp, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, o := range g.ops {
		if o.method == method && o.name == name {
			return o, true
		}
	}
	return checkOp{}, false
}

func (g *ghServer) count() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.ops)
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// stubFactory hands out a GitHub client pointed at the fake server.
type stubFactory struct{ baseURL string }

func (s *stubFactory) InstallationClient(_ context.Context, _ int64) (*github.Client, error) {
	u := s.baseURL + "/"
	return github.NewClient(nil).WithEnterpriseURLs(u, u)
}

func cfgPolicies(enforce bool, refs ...*papi.PolicyRef) *config.Config {
	return &config.Config{Policy: config.PolicyConfig{Enforce: &enforce, Policies: refs}}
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

func TestTriggersReeval(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		body string
		want bool
	}{
		{"please re-run\n/retest\nthanks", true},
		{"/verify", true},
		{"/verify policy", true},
		{"/verify labels", false},
		{"/lgtm", false},
	} {
		if got := triggersReeval(tc.body); got != tc.want {
			t.Errorf("triggersReeval(%q) = %v, want %v", tc.body, got, tc.want)
		}
	}
}

func TestHandlesAndMeta(t *testing.T) {
	t.Parallel()

	p := &Plugin{}
	if p.Name() != Name {
		t.Fatalf("name: got %q want %q", p.Name(), Name)
	}
	if p.Help() == "" {
		t.Fatal("help should not be empty")
	}
	for _, ty := range []plugins.EventType{plugins.EventPullRequest, plugins.EventCheckRun, plugins.EventIssueComment} {
		if !p.Handles(ty) {
			t.Fatalf("should handle %s", ty)
		}
	}
	for _, ty := range []plugins.EventType{plugins.EventPush, plugins.EventCheckSuite, plugins.EventPullRequestReview} {
		if p.Handles(ty) {
			t.Fatalf("should not handle %s", ty)
		}
	}
}

func prOpenedEvent() *plugins.Event {
	return &plugins.Event{
		Type:         plugins.EventPullRequest,
		Installation: 1,
		PullRequest: &github.PullRequestEvent{
			Action: github.Ptr("opened"),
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

func TestHandlePullRequestPostsChecks(t *testing.T) {
	t.Parallel()
	gh, srv := newGHServer(t)
	p := New(&stubFactory{baseURL: srv.URL}, fakeEvaluator{res: &policyeval.Result{Status: policyeval.StatusPASS}})

	cfg := cfgPolicies(true, ref("slsa", "slsa.json"))
	if err := p.Handle(context.Background(), prOpenedEvent(), cfg); err != nil {
		t.Fatal(err)
	}

	name := CheckPrefix + "slsa"
	create, ok := gh.find("create", name)
	if !ok {
		t.Fatalf("no check run created; ops=%+v", gh.ops)
	}
	if create.status != statusInProgress || create.sha != "abc123" {
		t.Fatalf("create op: %+v", create)
	}
	update, ok := gh.find("update", name)
	if !ok {
		t.Fatalf("check run not completed; ops=%+v", gh.ops)
	}
	if update.status != statusCompleted || update.conclusion != conclusionSuccess {
		t.Fatalf("update op: %+v", update)
	}
}

func TestHandleFailingPolicyReportsFailure(t *testing.T) {
	t.Parallel()
	gh, srv := newGHServer(t)
	p := New(&stubFactory{baseURL: srv.URL}, fakeEvaluator{res: &policyeval.Result{Status: policyeval.StatusFAIL}})

	if err := p.Handle(context.Background(), prOpenedEvent(), cfgPolicies(true, ref("sbom", "sbom.json"))); err != nil {
		t.Fatal(err)
	}
	update, ok := gh.find("update", CheckPrefix+"sbom")
	if !ok || update.conclusion != conclusionFailure {
		t.Fatalf("expected failing conclusion; ops=%+v", gh.ops)
	}
}

func TestHandleFailingPolicyNotEnforcedIsNeutral(t *testing.T) {
	t.Parallel()
	gh, srv := newGHServer(t)
	p := New(&stubFactory{baseURL: srv.URL}, fakeEvaluator{res: &policyeval.Result{Status: policyeval.StatusFAIL}})

	if err := p.Handle(context.Background(), prOpenedEvent(), cfgPolicies(false, ref("slsa", "slsa.json"))); err != nil {
		t.Fatal(err)
	}
	update, ok := gh.find("update", CheckPrefix+"slsa")
	if !ok || update.conclusion != conclusionNeutral {
		t.Fatalf("expected neutral conclusion when not enforced; ops=%+v", gh.ops)
	}
}

func TestHandleRetestResolvesHeadSHA(t *testing.T) {
	t.Parallel()
	gh, srv := newGHServer(t)
	gh.headSHA = "resolved99"
	p := New(&stubFactory{baseURL: srv.URL}, fakeEvaluator{res: &policyeval.Result{Status: policyeval.StatusPASS}})

	ev := &plugins.Event{
		Type:         plugins.EventIssueComment,
		Installation: 1,
		IssueComment: &github.IssueCommentEvent{
			Action: github.Ptr("created"),
			Repo: &github.Repository{
				Name:  github.Ptr("repo"),
				Owner: &github.User{Login: github.Ptr("org")},
			},
			Issue: &github.Issue{
				Number:           github.Ptr(4),
				PullRequestLinks: &github.PullRequestLinks{URL: github.Ptr("https://example/pulls/4")},
			},
			Comment: &github.IssueComment{Body: github.Ptr("/retest")},
		},
	}

	if err := p.Handle(context.Background(), ev, cfgPolicies(true, ref("slsa", "slsa.json"))); err != nil {
		t.Fatal(err)
	}
	create, ok := gh.find("create", CheckPrefix+"slsa")
	if !ok {
		t.Fatalf("no check created; ops=%+v", gh.ops)
	}
	if create.sha != "resolved99" {
		t.Fatalf("expected resolved head SHA, got %q", create.sha)
	}
}

func TestHandleNoPoliciesNoop(t *testing.T) {
	t.Parallel()
	gh, srv := newGHServer(t)
	p := New(&stubFactory{baseURL: srv.URL}, fakeEvaluator{res: &policyeval.Result{Status: policyeval.StatusPASS}})

	if err := p.Handle(context.Background(), prOpenedEvent(), &config.Config{}); err != nil {
		t.Fatal(err)
	}
	if n := gh.count(); n != 0 {
		t.Fatalf("expected no API calls, got %d: %+v", n, gh.ops)
	}
}

func TestHandleIgnoredActionNoop(t *testing.T) {
	t.Parallel()
	gh, srv := newGHServer(t)
	p := New(&stubFactory{baseURL: srv.URL}, fakeEvaluator{res: &policyeval.Result{Status: policyeval.StatusPASS}})

	ev := prOpenedEvent()
	ev.PullRequest.Action = github.Ptr("closed")
	if err := p.Handle(context.Background(), ev, cfgPolicies(true, ref("slsa", "slsa.json"))); err != nil {
		t.Fatal(err)
	}
	if n := gh.count(); n != 0 {
		t.Fatalf("expected no API calls for closed PR, got %d", n)
	}
}

func TestTargetForIssueComment(t *testing.T) {
	t.Parallel()
	p := &Plugin{}

	mk := func(body string, isPR bool) *plugins.Event {
		issue := &github.Issue{Number: github.Ptr(9)}
		if isPR {
			issue.PullRequestLinks = &github.PullRequestLinks{URL: github.Ptr("https://example/pulls/9")}
		}
		return &plugins.Event{
			Type: plugins.EventIssueComment,
			IssueComment: &github.IssueCommentEvent{
				Action:  github.Ptr("created"),
				Repo:    &github.Repository{Name: github.Ptr("repo"), Owner: &github.User{Login: github.Ptr("org")}},
				Issue:   issue,
				Comment: &github.IssueComment{Body: github.Ptr(body)},
			},
		}
	}

	tgt, ok := p.targetFor(mk("/retest", true))
	if !ok {
		t.Fatal("/retest on a PR should trigger")
	}
	if tgt.number != 9 || tgt.sha != "" || tgt.owner != "org" || tgt.repo != "repo" {
		t.Fatalf("target: %+v", tgt)
	}
	if _, ok := p.targetFor(mk("/lgtm", true)); ok {
		t.Fatal("non-retest comment should not trigger")
	}
	if _, ok := p.targetFor(mk("/retest", false)); ok {
		t.Fatal("/retest on a plain issue should not trigger")
	}
}

func TestSafeEvaluateRecoversPanic(t *testing.T) {
	t.Parallel()
	p := &Plugin{evaluator: panicEvaluator{}}

	res, err := p.safeEvaluate(context.Background(), ref("p", "p.json"), nil, "deadbeef")
	if err == nil {
		t.Fatal("expected error from recovered panic")
	}
	if res != nil {
		t.Fatalf("expected nil result, got %+v", res)
	}
	if !strings.Contains(err.Error(), "panicked") {
		t.Fatalf("error should mention panic: %v", err)
	}
}

func TestShortSHA(t *testing.T) {
	t.Parallel()
	if got := shortSHA("0123456789abcdef"); got != "01234567" {
		t.Fatalf("long sha: got %q", got)
	}
	if got := shortSHA("abc"); got != "abc" {
		t.Fatalf("short sha: got %q", got)
	}
}
