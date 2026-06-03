// SPDX-FileCopyrightText: Copyright 2025 Carabiner Systems, Inc
// SPDX-License-Identifier: Apache-2.0

package lgtm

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

const userAlice = "alice"

type stubTrees struct{ tree *owners.Tree }

func (s *stubTrees) Tree(_ context.Context, _ int64, _, _ string) (*owners.Tree, error) {
	return s.tree, nil
}

// ghServer is a tiny stub of the pieces of the GitHub REST API the
// lgtm plugin touches.
type ghServer struct {
	mu          sync.Mutex
	isCollab    map[string]bool // key = username
	labels      map[string]bool // key = label
	comments    []string
	addErr      bool
	labelStatus int
	changed     []string

	t *testing.T
}

func newGHServer(t *testing.T, collaborators []string) (*ghServer, *httptest.Server) {
	t.Helper()
	gh := &ghServer{
		isCollab: map[string]bool{},
		labels:   map[string]bool{},
		t:        t,
	}
	for _, u := range collaborators {
		gh.isCollab[strings.ToLower(u)] = true
	}
	srv := httptest.NewServer(http.HandlerFunc(gh.serve))
	t.Cleanup(srv.Close)
	return gh, srv
}

func (g *ghServer) serve(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()

	switch {
	// IsCollaborator: GET /repos/{o}/{r}/collaborators/{u}
	case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/collaborators/"):
		parts := strings.Split(r.URL.Path, "/")
		user := strings.ToLower(parts[len(parts)-1])
		if g.isCollab[user] {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.WriteHeader(http.StatusNotFound)
		return

	// AddLabelsToIssue: POST /repos/{o}/{r}/issues/{n}/labels
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/labels"):
		if g.addErr {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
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
		return

	// RemoveLabelForIssue: DELETE /repos/{o}/{r}/issues/{n}/labels/{name}
	case r.Method == http.MethodDelete && strings.Contains(r.URL.Path, "/labels/"):
		parts := strings.Split(r.URL.Path, "/")
		label := parts[len(parts)-1]
		if g.labelStatus != 0 {
			w.WriteHeader(g.labelStatus)
			return
		}
		if !g.labels[label] {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		delete(g.labels, label)
		w.WriteHeader(http.StatusNoContent)
		return

	// ListFiles: GET /repos/{o}/{r}/pulls/{n}/files
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/files"):
		type prFile struct {
			Filename string `json:"filename"`
		}
		out := make([]prFile, 0, len(g.changed))
		for _, f := range g.changed {
			out = append(out, prFile{Filename: f})
		}
		if err := json.NewEncoder(w).Encode(out); err != nil {
			g.t.Fatalf("encode: %v", err)
		}
		return

	// CreateComment: POST /repos/{o}/{r}/issues/{n}/comments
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
		return
	}

	g.t.Logf("unexpected request: %s %s", r.Method, r.URL.Path)
	http.NotFound(w, r)
}

type stubFactory struct {
	baseURL string
}

func (s *stubFactory) InstallationClient(_ context.Context, _ int64) (*github.Client, error) {
	client := github.NewClient(nil)
	// github.Client fetches from BaseURL+path; trailing slash is
	// required per go-github contract.
	parsed := s.baseURL + "/"
	c, err := client.WithEnterpriseURLs(parsed, parsed)
	return c, err
}

func newEvent(author, commenter, body string) *plugins.Event {
	const action = "created"
	return &plugins.Event{
		Type:         plugins.EventIssueComment,
		Installation: 1,
		IssueComment: &github.IssueCommentEvent{
			Action: github.Ptr(action),
			Repo: &github.Repository{
				Name:     github.Ptr("repo"),
				FullName: github.Ptr("owner/repo"),
				Owner:    &github.User{Login: github.Ptr("owner")},
			},
			Issue: &github.Issue{
				Number:           github.Ptr(42),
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

func TestLGTMAddsLabelForCollaborator(t *testing.T) {
	t.Parallel()
	gh, srv := newGHServer(t, []string{userAlice})
	p := New(&stubFactory{baseURL: srv.URL}, nil)

	err := p.Handle(context.Background(), newEvent("bob", userAlice, "/lgtm"), config.Default())
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if !gh.labels[Label] {
		t.Fatalf("label not applied: %#v", gh.labels)
	}
	if len(gh.comments) != 0 {
		t.Fatalf("unexpected comments: %v", gh.comments)
	}
}

func TestLGTMCancelRemovesLabel(t *testing.T) {
	t.Parallel()
	gh, srv := newGHServer(t, []string{userAlice})
	gh.labels[Label] = true
	p := New(&stubFactory{baseURL: srv.URL}, nil)

	err := p.Handle(context.Background(), newEvent("bob", userAlice, "/lgtm cancel"), config.Default())
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if gh.labels[Label] {
		t.Fatalf("label still present")
	}
}

func TestLGTMRejectsSelfLGTM(t *testing.T) {
	t.Parallel()
	gh, srv := newGHServer(t, []string{userAlice})
	p := New(&stubFactory{baseURL: srv.URL}, nil)

	err := p.Handle(context.Background(), newEvent(userAlice, userAlice, "/lgtm"), config.Default())
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if gh.labels[Label] {
		t.Fatalf("label should not have been applied")
	}
	if len(gh.comments) != 1 || !strings.Contains(gh.comments[0], "own pull request") {
		t.Fatalf("expected self-lgtm rejection comment, got: %v", gh.comments)
	}
}

func TestLGTMAllowsSelfWhenConfigured(t *testing.T) {
	t.Parallel()
	gh, srv := newGHServer(t, []string{userAlice})
	gh.changed = []string{"pkg/x.go"}

	ownersFile, err := owners.ParseFile([]byte("reviewers: [alice]\n"))
	if err != nil {
		t.Fatal(err)
	}
	tree, err := owners.NewTree(map[string]*owners.File{"": ownersFile}, nil)
	if err != nil {
		t.Fatal(err)
	}

	p := New(&stubFactory{baseURL: srv.URL}, &stubTrees{tree: tree})

	cfg := config.Default()
	cfg.LGTM.AllowAuthor = true
	if err := p.Handle(context.Background(), newEvent(userAlice, userAlice, "/lgtm"), cfg); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if !gh.labels[Label] {
		t.Fatalf("label not applied")
	}
}

func TestLGTMRejectsNonCollaborator(t *testing.T) {
	t.Parallel()
	gh, srv := newGHServer(t, []string{userAlice})
	p := New(&stubFactory{baseURL: srv.URL}, nil)

	err := p.Handle(context.Background(), newEvent("bob", "mallory", "/lgtm"), config.Default())
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if gh.labels[Label] {
		t.Fatalf("label should not have been applied")
	}
	if len(gh.comments) != 1 || !strings.Contains(gh.comments[0], "collaborators") {
		t.Fatalf("expected rejection comment, got: %v", gh.comments)
	}
}

func TestLGTMIgnoresOtherCommands(t *testing.T) {
	t.Parallel()
	gh, srv := newGHServer(t, []string{userAlice})
	p := New(&stubFactory{baseURL: srv.URL}, nil)

	err := p.Handle(context.Background(), newEvent("bob", userAlice, "/approve\njust looks good"), config.Default())
	if err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if gh.labels[Label] {
		t.Fatalf("label should not have been applied")
	}
}

func TestLGTMIgnoresNonPRIssueComment(t *testing.T) {
	t.Parallel()
	_, srv := newGHServer(t, []string{userAlice})
	p := New(&stubFactory{baseURL: srv.URL}, nil)

	ev := newEvent("bob", userAlice, "/lgtm")
	ev.IssueComment.Issue.PullRequestLinks = nil
	if err := p.Handle(context.Background(), ev, config.Default()); err != nil {
		t.Fatalf("Handle: %v", err)
	}
}

func TestLGTMAllowsOWNERSReviewer(t *testing.T) {
	t.Parallel()
	gh, srv := newGHServer(t, nil) // no collaborators
	gh.changed = []string{"pkg/x.go"}

	ownersFile, err := owners.ParseFile([]byte("reviewers: [Alice]\n"))
	if err != nil {
		t.Fatal(err)
	}
	tree, err := owners.NewTree(map[string]*owners.File{"": ownersFile}, nil)
	if err != nil {
		t.Fatal(err)
	}

	p := New(&stubFactory{baseURL: srv.URL}, &stubTrees{tree: tree})
	if err := p.Handle(context.Background(), newEvent("bob", userAlice, "/lgtm"), config.Default()); err != nil {
		t.Fatal(err)
	}
	if !gh.labels[Label] {
		t.Fatal("label should have been applied via OWNERS fallback")
	}
}

func TestHandles(t *testing.T) {
	t.Parallel()
	p := New(&stubFactory{}, nil)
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
