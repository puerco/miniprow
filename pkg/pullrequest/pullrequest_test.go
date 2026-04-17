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
	t         *testing.T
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
		if g.mergeCode != 0 {
			w.WriteHeader(g.mergeCode)
			return
		}
		g.merged = true
		if err := json.NewEncoder(w).Encode(&github.PullRequestMergeResult{}); err != nil {
			g.t.Fatalf("encode: %v", err)
		}
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/graphql"):
		g.merged = true
		resp := `{"data":{"enqueuePullRequest":{"mergeQueueEntry":{"id":"MQE_test"}}}}`
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(resp)) //nolint:errcheck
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
		NodeID: "PR_test123",
	}
}

func completed(status string) *github.CheckRun {
	s := "completed"
	return &github.CheckRun{Status: &s, Conclusion: &status}
}

func TestConditionsPassRequiresAllLabels(t *testing.T) {
	t.Parallel()
	gh, srv := newGHServer(t)
	gh.labels = []string{"lgtm"}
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
	gh.labels = []string{"lgtm", ApprovedLabel}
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
	gh.labels = []string{"lgtm"} // missing approved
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
