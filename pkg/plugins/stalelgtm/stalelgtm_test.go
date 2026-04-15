// SPDX-FileCopyrightText: Copyright 2025 Carabiner Systems, Inc
// SPDX-License-Identifier: Apache-2.0

package stalelgtm

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/google/go-github/v73/github"

	"github.com/carabiner-dev/miniprow/pkg/config"
	"github.com/carabiner-dev/miniprow/pkg/plugins"
)

type ghServer struct {
	mu       sync.Mutex
	labels   map[string]bool
	removals []string
	t        *testing.T
}

func newGHServer(t *testing.T) (*ghServer, *httptest.Server) {
	t.Helper()
	gh := &ghServer{labels: map[string]bool{}, t: t}
	srv := httptest.NewServer(http.HandlerFunc(gh.serve))
	t.Cleanup(srv.Close)
	return gh, srv
}

func (g *ghServer) serve(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()

	if r.Method == http.MethodDelete && strings.Contains(r.URL.Path, "/labels/") {
		parts := strings.Split(r.URL.Path, "/")
		label := parts[len(parts)-1]
		g.removals = append(g.removals, label)
		if !g.labels[label] {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		delete(g.labels, label)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	g.t.Logf("unexpected: %s %s", r.Method, r.URL.Path)
	http.NotFound(w, r)
}

type stubFactory struct{ baseURL string }

func (s *stubFactory) InstallationClient(_ context.Context, _ int64) (*github.Client, error) {
	c := github.NewClient(nil)
	u := s.baseURL + "/"
	return c.WithEnterpriseURLs(u, u)
}

func newEvent(action string) *plugins.Event {
	return &plugins.Event{
		Type:         plugins.EventPullRequest,
		Installation: 1,
		PullRequest: &github.PullRequestEvent{
			Action: github.Ptr(action),
			Number: github.Ptr(5),
			Repo: &github.Repository{
				Name:  github.Ptr("repo"),
				Owner: &github.User{Login: github.Ptr("owner")},
			},
		},
	}
}

func TestSynchronizeRemovesLGTM(t *testing.T) {
	t.Parallel()
	gh, srv := newGHServer(t)
	gh.labels[Label] = true
	p := New(&stubFactory{baseURL: srv.URL})

	if err := p.Handle(context.Background(), newEvent("synchronize"), config.Default()); err != nil {
		t.Fatal(err)
	}
	if gh.labels[Label] {
		t.Fatal("label still present")
	}
	if len(gh.removals) != 1 || gh.removals[0] != Label {
		t.Fatalf("removals=%v", gh.removals)
	}
}

func TestSynchronizeToleratesMissingLabel(t *testing.T) {
	t.Parallel()
	_, srv := newGHServer(t)
	p := New(&stubFactory{baseURL: srv.URL})

	if err := p.Handle(context.Background(), newEvent("synchronize"), config.Default()); err != nil {
		t.Fatalf("expected nil on 404, got %v", err)
	}
}

func TestOtherActionsIgnored(t *testing.T) {
	t.Parallel()
	gh, srv := newGHServer(t)
	gh.labels[Label] = true
	p := New(&stubFactory{baseURL: srv.URL})

	for _, a := range []string{"opened", "edited", "closed", "reopened", "labeled"} {
		if err := p.Handle(context.Background(), newEvent(a), config.Default()); err != nil {
			t.Fatalf("%s: %v", a, err)
		}
	}
	if !gh.labels[Label] {
		t.Fatal("label should still be present")
	}
	if len(gh.removals) != 0 {
		t.Fatalf("expected no removals, got %v", gh.removals)
	}
}

func TestHandles(t *testing.T) {
	t.Parallel()
	p := New(&stubFactory{})
	if !p.Handles(plugins.EventPullRequest) {
		t.Fatal("should handle pull_request")
	}
	if p.Handles(plugins.EventIssueComment) {
		t.Fatal("should not handle issue_comment")
	}
}
