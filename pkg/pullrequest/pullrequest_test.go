// SPDX-FileCopyrightText: Copyright 2025 Carabiner Systems, Inc
// SPDX-License-Identifier: Apache-2.0

package pullrequest

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/google/go-github/v84/github"
)

type ghServer struct {
	mu        sync.Mutex
	labels    []string
	checks    []*github.CheckRun
	merged    bool
	mergeCode int
	mergeBody mergeRequest
	t         *testing.T
}

type mergeRequest struct {
	CommitMessage string `json:"commit_message"`
	MergeMethod   string `json:"merge_method"`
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
	case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/issues/") && strings.HasSuffix(r.URL.Path, "/labels"):
		out := make([]github.Label, 0, len(g.labels))
		for _, l := range g.labels {
			n := l
			out = append(out, github.Label{Name: &n})
		}
		if err := json.NewEncoder(w).Encode(out); err != nil {
			g.t.Fatalf("encode: %v", err)
		}
	case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/check-runs"):
		if err := json.NewEncoder(w).Encode(&github.ListCheckRunsResults{
			CheckRuns: g.checks,
		}); err != nil {
			g.t.Fatalf("encode: %v", err)
		}
	case r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/merge"):
		if err := json.NewDecoder(r.Body).Decode(&g.mergeBody); err != nil {
			g.t.Fatalf("decode merge body: %v", err)
		}
		if g.mergeCode != 0 {
			w.WriteHeader(g.mergeCode)
			return
		}
		g.merged = true
		if err := json.NewEncoder(w).Encode(&github.PullRequestMergeResult{}); err != nil {
			g.t.Fatalf("encode: %v", err)
		}
	default:
		g.t.Logf("unexpected: %s %s", r.Method, r.URL.Path)
		http.NotFound(w, r)
	}
}

func newClient(t *testing.T, baseURL string) *github.Client {
	t.Helper()
	c := github.NewClient(nil)
	u := baseURL + "/"
	out, err := c.WithEnterpriseURLs(u, u)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func newPR() *PullRequest {
	return &PullRequest{
		Number: 1, Owner: "owner", Repo: "repo",
		Author: "alice", HeadCommitSHA: "deadbeef",
	}
}

func completed(status string) *github.CheckRun {
	s := "completed"
	return &github.CheckRun{Status: &s, Conclusion: &status}
}

func TestConditionsPassRequiresAllLabels(t *testing.T) {
	t.Parallel()
	gh, srv := newGHServer(t)
	gh.labels = []string{LGTMLabel}
	m, err := NewManager(WithClient(newClient(t, srv.URL)))
	if err != nil {
		t.Fatal(err)
	}
	ok, err := m.ConditionsPass(context.Background(), newPR())
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		t.Fatal("expected false: missing approved label")
	}

	gh.labels = append(gh.labels, ApprovedLabel)
	ok, err = m.ConditionsPass(context.Background(), newPR())
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Fatal("expected true with both labels present")
	}
}

func TestApproversPassChecksApprovedLabel(t *testing.T) {
	t.Parallel()
	gh, srv := newGHServer(t)
	m, err := NewManager(WithClient(newClient(t, srv.URL)))
	if err != nil {
		t.Fatal(err)
	}

	ok, err := m.ApproversPass(context.Background(), newPR())
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		t.Fatal("expected false: no approved label")
	}

	gh.labels = []string{ApprovedLabel}
	ok, err = m.ApproversPass(context.Background(), newPR())
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Fatal("expected true with approved label")
	}
}

func TestMergeIfReadyHappyPath(t *testing.T) {
	t.Parallel()
	gh, srv := newGHServer(t)
	gh.labels = []string{LGTMLabel, ApprovedLabel}
	gh.checks = []*github.CheckRun{completed("success")}
	m, err := NewManager(WithClient(newClient(t, srv.URL)))
	if err != nil {
		t.Fatal(err)
	}

	if err := m.MergeIfReady(context.Background(), newPR()); err != nil {
		t.Fatal(err)
	}
	if !gh.merged {
		t.Fatal("expected merge")
	}
}

func TestMergeIfReadySkipsWhenMissingLabel(t *testing.T) {
	t.Parallel()
	gh, srv := newGHServer(t)
	gh.labels = []string{LGTMLabel} // missing approved
	gh.checks = []*github.CheckRun{completed("success")}
	m, err := NewManager(WithClient(newClient(t, srv.URL)))
	if err != nil {
		t.Fatal(err)
	}

	if err := m.MergeIfReady(context.Background(), newPR()); err != nil {
		t.Fatal(err)
	}
	if gh.merged {
		t.Fatal("should not have merged")
	}
}

func TestCheckConclusionPasses(t *testing.T) {
	t.Parallel()
	passing := map[string]bool{
		"success": true, "neutral": true, "skipped": true,
		"failure": false, "cancelled": false, "timed_out": false,
		"action_required": false, "stale": false, "": false,
	}
	for conclusion, want := range passing {
		if got := CheckConclusionPasses(conclusion); got != want {
			t.Errorf("CheckConclusionPasses(%q) = %v, want %v", conclusion, got, want)
		}
	}
}

func TestChecksStatusSkippedDoesNotFail(t *testing.T) {
	t.Parallel()
	gh, srv := newGHServer(t)
	gh.checks = []*github.CheckRun{completed("success"), completed("skipped")}
	m, err := NewManager(WithClient(newClient(t, srv.URL)))
	if err != nil {
		t.Fatal(err)
	}

	pending, failed, hasExternal, err := m.ChecksStatus(context.Background(), newPR())
	if err != nil {
		t.Fatal(err)
	}
	if pending || failed || !hasExternal {
		t.Fatalf("skipped check should not block: pending=%v failed=%v hasExternal=%v", pending, failed, hasExternal)
	}

	gh.checks = append(gh.checks, completed("cancelled"))
	_, failed, _, err = m.ChecksStatus(context.Background(), newPR())
	if err != nil {
		t.Fatal(err)
	}
	if !failed {
		t.Fatal("cancelled check should still count as failed")
	}
}

func TestMergeAddsSignoffTrailer(t *testing.T) {
	t.Parallel()
	gh, srv := newGHServer(t)
	gh.labels = []string{LGTMLabel, ApprovedLabel}
	gh.checks = []*github.CheckRun{completed("success")}
	m, err := NewManager(
		WithClient(newClient(t, srv.URL)),
		WithSignoff("miniprow", "1234+miniprow[bot]@users.noreply.github.com"),
	)
	if err != nil {
		t.Fatal(err)
	}

	if err := m.MergeIfReady(context.Background(), newPR()); err != nil {
		t.Fatal(err)
	}
	want := "Signed-off-by: miniprow <1234+miniprow[bot]@users.noreply.github.com>"
	if !strings.Contains(gh.mergeBody.CommitMessage, want) {
		t.Fatalf("commit_message missing signoff trailer:\n%s", gh.mergeBody.CommitMessage)
	}
}

func TestMergeOmitsSignoffWhenUnset(t *testing.T) {
	t.Parallel()
	gh, srv := newGHServer(t)
	gh.labels = []string{LGTMLabel, ApprovedLabel}
	gh.checks = []*github.CheckRun{completed("success")}
	m, err := NewManager(WithClient(newClient(t, srv.URL)))
	if err != nil {
		t.Fatal(err)
	}

	if err := m.MergeIfReady(context.Background(), newPR()); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(gh.mergeBody.CommitMessage, "Signed-off-by:") {
		t.Fatalf("unexpected signoff trailer with no identity configured:\n%s", gh.mergeBody.CommitMessage)
	}
}

func TestWithRequiredLabels(t *testing.T) {
	t.Parallel()
	gh, srv := newGHServer(t)
	gh.labels = []string{"ship-it"}
	m, err := NewManager(
		WithClient(newClient(t, srv.URL)),
		WithRequiredLabels([]string{"ship-it"}),
	)
	if err != nil {
		t.Fatal(err)
	}
	ok, err := m.ConditionsPass(context.Background(), newPR())
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Fatal("expected true with custom required label")
	}
}
