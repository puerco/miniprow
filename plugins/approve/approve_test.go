// SPDX-FileCopyrightText: Copyright 2025 Carabiner Systems, Inc
// SPDX-License-Identifier: Apache-2.0

package approve

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/google/go-github/v84/github"

	"github.com/carabiner-dev/miniprow/pkg/config"
	"github.com/carabiner-dev/miniprow/pkg/owners"
	"github.com/carabiner-dev/miniprow/pkg/plugins"
)

const ownersAlice = "approvers: [alice]\n"

type ghServer struct {
	mu       sync.Mutex
	files    []string
	labels   map[string]bool
	comments []string
	t        *testing.T
}

func newGHServer(t *testing.T, changed []string) (*ghServer, *httptest.Server) {
	t.Helper()
	gh := &ghServer{files: changed, labels: map[string]bool{}, t: t}
	srv := httptest.NewServer(http.HandlerFunc(gh.serve))
	t.Cleanup(srv.Close)
	return gh, srv
}

func (g *ghServer) serve(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()

	switch {
	// ListFiles: GET /repos/{o}/{r}/pulls/{n}/files
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/files"):
		type prFile struct {
			Filename string `json:"filename"`
		}
		out := make([]prFile, 0, len(g.files))
		for _, f := range g.files {
			out = append(out, prFile{Filename: f})
		}
		if err := json.NewEncoder(w).Encode(out); err != nil {
			g.t.Fatalf("encode: %v", err)
		}
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/labels"):
		var labels []string
		if err := json.NewDecoder(r.Body).Decode(&labels); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		for _, l := range labels {
			g.labels[l] = true
		}
		if err := json.NewEncoder(w).Encode([]github.Label{}); err != nil {
			g.t.Fatalf("encode: %v", err)
		}
	case r.Method == http.MethodDelete && strings.Contains(r.URL.Path, "/labels/"):
		parts := strings.Split(r.URL.Path, "/")
		label := parts[len(parts)-1]
		if !g.labels[label] {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		delete(g.labels, label)
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/comments"):
		body, err := io.ReadAll(r.Body)
		if err != nil {
			g.t.Fatalf("read: %v", err)
		}
		var payload struct {
			Body string `json:"body"`
		}
		if err := json.Unmarshal(body, &payload); err != nil {
			g.t.Fatalf("unmarshal: %v", err)
		}
		g.comments = append(g.comments, payload.Body)
		if err := json.NewEncoder(w).Encode(github.IssueComment{}); err != nil {
			g.t.Fatalf("encode: %v", err)
		}
	default:
		g.t.Logf("unexpected: %s %s", r.Method, r.URL.Path)
		http.NotFound(w, r)
	}
}

type stubFactory struct{ baseURL string }

func (s *stubFactory) InstallationClient(_ context.Context, _ int64) (*github.Client, error) {
	c := github.NewClient(nil)
	u := s.baseURL + "/"
	return c.WithEnterpriseURLs(u, u)
}

type stubTrees struct{ tree *owners.Tree }

func (s *stubTrees) Tree(_ context.Context, _ int64, _, _ string) (*owners.Tree, error) {
	return s.tree, nil
}

func mustTree(t *testing.T, ownersMap map[string]string) *owners.Tree {
	t.Helper()
	files := map[string]*owners.File{}
	for dir, content := range ownersMap {
		f, err := owners.ParseFile([]byte(content))
		if err != nil {
			t.Fatal(err)
		}
		files[dir] = f
	}
	tree, err := owners.NewTree(files, nil)
	if err != nil {
		t.Fatal(err)
	}
	return tree
}

func newEvent(author, commenter, body string) *plugins.Event {
	return &plugins.Event{
		Type:         plugins.EventIssueComment,
		Installation: 1,
		IssueComment: &github.IssueCommentEvent{
			Action: github.Ptr("created"),
			Repo: &github.Repository{
				Name:     github.Ptr("repo"),
				FullName: github.Ptr("owner/repo"),
				Owner:    &github.User{Login: github.Ptr("owner")},
			},
			Issue: &github.Issue{
				Number:           github.Ptr(7),
				User:             &github.User{Login: github.Ptr(author)},
				PullRequestLinks: &github.PullRequestLinks{URL: github.Ptr("http://x")},
			},
			Comment: &github.IssueComment{
				Body: github.Ptr(body),
				User: &github.User{Login: github.Ptr(commenter)},
			},
		},
	}
}

func TestApproveHappyPath(t *testing.T) {
	t.Parallel()
	gh, srv := newGHServer(t, []string{"pkg/a.go", "pkg/b.go"})
	tree := mustTree(t, map[string]string{"": ownersAlice})
	p := New(&stubFactory{baseURL: srv.URL}, &stubTrees{tree: tree})

	if err := p.Handle(context.Background(), newEvent("bob", "alice", "/approve"), config.Default()); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if !gh.labels[Label] {
		t.Fatalf("label not applied")
	}
	if len(gh.comments) != 0 {
		t.Fatalf("unexpected comments: %v", gh.comments)
	}
}

func TestApproveCancel(t *testing.T) {
	t.Parallel()
	gh, srv := newGHServer(t, []string{"a.go"})
	gh.labels[Label] = true
	tree := mustTree(t, map[string]string{"": ownersAlice})
	p := New(&stubFactory{baseURL: srv.URL}, &stubTrees{tree: tree})

	if err := p.Handle(context.Background(), newEvent("bob", "alice", "/approve cancel"), config.Default()); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if gh.labels[Label] {
		t.Fatal("label should have been removed")
	}
}

func TestApproveRejectsSelfApprove(t *testing.T) {
	t.Parallel()
	gh, srv := newGHServer(t, []string{"a.go"})
	tree := mustTree(t, map[string]string{"": ownersAlice})
	p := New(&stubFactory{baseURL: srv.URL}, &stubTrees{tree: tree})

	if err := p.Handle(context.Background(), newEvent("alice", "alice", "/approve"), config.Default()); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if gh.labels[Label] {
		t.Fatal("label should not have been applied")
	}
	if len(gh.comments) != 1 || !strings.Contains(gh.comments[0], "own pull request") {
		t.Fatalf("expected rejection comment, got %v", gh.comments)
	}
}

func TestApproveRejectsNonApprover(t *testing.T) {
	t.Parallel()
	gh, srv := newGHServer(t, []string{"pkg/a.go"})
	tree := mustTree(t, map[string]string{"": ownersAlice})
	p := New(&stubFactory{baseURL: srv.URL}, &stubTrees{tree: tree})

	if err := p.Handle(context.Background(), newEvent("bob", "mallory", "/approve"), config.Default()); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if gh.labels[Label] {
		t.Fatal("label should not have been applied")
	}
	if len(gh.comments) != 1 || !strings.Contains(gh.comments[0], "not listed as an approver") {
		t.Fatalf("expected rejection comment, got %v", gh.comments)
	}
}

func TestApproveRequiresIntersectionAcrossPaths(t *testing.T) {
	t.Parallel()
	// alice approves only `a`; bob approves only `b`; a PR touching
	// both needs someone in BOTH sets or at the root — nobody here.
	gh, srv := newGHServer(t, []string{"a/f", "b/f"})
	tree := mustTree(t, map[string]string{
		"a": "approvers: [alice]\noptions:\n  no_parent_owners: true\n",
		"b": "approvers: [bob]\noptions:\n  no_parent_owners: true\n",
	})
	p := New(&stubFactory{baseURL: srv.URL}, &stubTrees{tree: tree})

	if err := p.Handle(context.Background(), newEvent("carol", "alice", "/approve"), config.Default()); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if gh.labels[Label] {
		t.Fatal("alice should not approve b/f")
	}
	if len(gh.comments) != 1 {
		t.Fatalf("expected rejection, got %v", gh.comments)
	}
}

func TestHandles(t *testing.T) {
	t.Parallel()
	p := New(&stubFactory{}, &stubTrees{})
	if !p.Handles(plugins.EventIssueComment) {
		t.Fatal("should handle issue_comment")
	}
	if !p.Handles(plugins.EventPullRequest) {
		t.Fatal("should handle pull_request")
	}
	if p.Handles(plugins.EventPush) {
		t.Fatal("should not handle push")
	}
}
