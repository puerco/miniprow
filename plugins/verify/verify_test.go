// SPDX-FileCopyrightText: Copyright 2025 Carabiner Systems, Inc
// SPDX-License-Identifier: Apache-2.0

package verify

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/google/go-github/v84/github"

	"github.com/carabiner-dev/miniprow/pkg/config"
	"github.com/carabiner-dev/miniprow/pkg/owners"
	"github.com/carabiner-dev/miniprow/pkg/plugins"
	"github.com/carabiner-dev/miniprow/plugins/mergestatus"
)

const (
	testOwner = "octo"
	testRepo  = "repo"
	testPR    = 7
	testSHA   = "deadbeef"
)

// fakeMerger is a stand-in MergeVerifier with canned results.
type fakeMerger struct {
	rd        *mergestatus.Readiness
	merged    bool
	verr      error
	called    string // "Evaluate" or "Verify"
	wasCalled bool
}

func (f *fakeMerger) Evaluate(_ context.Context, _ *github.Client, _, _ string, _ int, _ *config.Config) (*mergestatus.Readiness, error) {
	f.wasCalled = true
	f.called = "Evaluate"
	return f.rd, f.verr
}

func (f *fakeMerger) Verify(_ context.Context, _ *github.Client, _, _ string, _ int, _ *config.Config) (*mergestatus.Readiness, bool, error) {
	f.wasCalled = true
	f.called = "Verify"
	return f.rd, f.merged, f.verr
}

// fakeTrees returns an empty OWNERS tree (everyone is RoleNone).
type fakeTrees struct{}

func (fakeTrees) Tree(_ context.Context, _ int64, _, _ string) (*owners.Tree, error) {
	return owners.NewTree(map[string]*owners.File{}, nil)
}

// fakeGH records comments posted and answers the auth/file endpoints.
type fakeGH struct {
	mu       sync.Mutex
	t        *testing.T
	admin    bool     // permission level returned for the commenter
	comments []string // bodies posted via CreateComment
}

func newFakeGH(t *testing.T) (*fakeGH, *github.Client) {
	t.Helper()
	f := &fakeGH{t: t}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	c := github.NewClient(nil)
	u := srv.URL + "/"
	gc, err := c.WithEnterpriseURLs(u, u)
	if err != nil {
		t.Fatalf("client: %v", err)
	}
	return f, gc
}

func (f *fakeGH) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	path := r.URL.Path
	switch {
	case r.Method == http.MethodPost && strings.HasSuffix(path, "/comments"):
		var body github.IssueComment
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			f.t.Fatalf("decode comment: %v", err)
		}
		f.comments = append(f.comments, body.GetBody())
		w.WriteHeader(http.StatusCreated)
		f.encode(w, &github.IssueComment{ID: github.Ptr(int64(1))})
	case strings.Contains(path, "/collaborators/") && strings.HasSuffix(path, "/permission"):
		perm := "read"
		if f.admin {
			perm = "admin"
		}
		f.encode(w, &github.RepositoryPermissionLevel{Permission: github.Ptr(perm)})
	case strings.HasSuffix(path, "/files"):
		f.encode(w, []*github.CommitFile{{Filename: github.Ptr("main.go")}})
	default:
		f.t.Errorf("unexpected request: %s %s", r.Method, path)
		http.NotFound(w, r)
	}
}

func (f *fakeGH) encode(w http.ResponseWriter, v any) {
	if err := json.NewEncoder(w).Encode(v); err != nil {
		f.t.Fatalf("encode: %v", err)
	}
}

// factory adapts a *github.Client to plugins.ClientFactory.
type factory struct{ c *github.Client }

func (f factory) InstallationClient(context.Context, int64) (*github.Client, error) {
	return f.c, nil
}

func commentEvent(body, commenter, author, state string) *plugins.Event {
	return &plugins.Event{
		Type:         plugins.EventIssueComment,
		Installation: 1,
		IssueComment: &github.IssueCommentEvent{
			Action: github.Ptr("created"),
			Repo: &github.Repository{
				Owner: &github.User{Login: github.Ptr(testOwner)},
				Name:  github.Ptr(testRepo),
			},
			Issue: &github.Issue{
				Number:           github.Ptr(testPR),
				State:            github.Ptr(state),
				PullRequestLinks: &github.PullRequestLinks{URL: github.Ptr("http://example/pr/7")},
				User:             &github.User{Login: github.Ptr(author)},
			},
			Comment: &github.IssueComment{
				Body: github.Ptr(body),
				User: &github.User{Login: github.Ptr(commenter)},
			},
		},
	}
}

func newPlugin(t *testing.T, m *fakeMerger) (*Plugin, *fakeGH) {
	t.Helper()
	gh, gc := newFakeGH(t)
	return New(factory{gc}, fakeTrees{}, m), gh
}

func TestVerifyMerged(t *testing.T) {
	m := &fakeMerger{rd: mergestatus.NewReadiness(testSHA, false, nil, nil), merged: true}
	p, gh := newPlugin(t, m)

	// Author runs /verify on their own PR — no OWNERS/admin lookup needed.
	if err := p.Handle(context.Background(), commentEvent("/verify", "alice", "alice", "open"), config.Default()); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if m.called != "Verify" {
		t.Fatalf("expected Verify to be called, got %q", m.called)
	}
	if len(gh.comments) != 1 || !strings.Contains(gh.comments[0], "has been merged") {
		t.Fatalf("comments: %#v", gh.comments)
	}
}

func TestVerifyNotReady(t *testing.T) {
	m := &fakeMerger{
		rd:     mergestatus.NewReadiness(testSHA, false, []string{"Missing required label: `lgtm`"}, []string{`Check "ci" has not completed yet`}),
		merged: false,
	}
	p, gh := newPlugin(t, m)

	if err := p.Handle(context.Background(), commentEvent("/verify", "alice", "alice", "open"), config.Default()); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if len(gh.comments) != 1 {
		t.Fatalf("want 1 comment, got %#v", gh.comments)
	}
	c := gh.comments[0]
	if !strings.Contains(c, "not ready") || !strings.Contains(c, "lgtm") || !strings.Contains(c, "ci") {
		t.Fatalf("summary missing details: %q", c)
	}
}

func TestVerifyLabelsAuditOnly(t *testing.T) {
	m := &fakeMerger{rd: mergestatus.NewReadiness(testSHA, false, []string{"Missing required label: `approved`"}, []string{"should-not-appear"})}
	p, gh := newPlugin(t, m)

	if err := p.Handle(context.Background(), commentEvent("/verify labels", "alice", "alice", "open"), config.Default()); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if m.called != "Evaluate" {
		t.Fatalf("expected Evaluate (no merge), got %q", m.called)
	}
	c := gh.comments[0]
	if !strings.Contains(c, "Label audit") || !strings.Contains(c, "approved") {
		t.Fatalf("label audit missing: %q", c)
	}
	// Check issues must NOT appear in the labels-only report.
	if strings.Contains(c, "should-not-appear") {
		t.Fatalf("labels report leaked check issues: %q", c)
	}
}

func TestVerifyPolicyIsNoop(t *testing.T) {
	m := &fakeMerger{rd: mergestatus.NewReadiness(testSHA, false, nil, nil)}
	p, gh := newPlugin(t, m)

	if err := p.Handle(context.Background(), commentEvent("/verify policy", "alice", "bob", "open"), config.Default()); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if m.wasCalled {
		t.Fatal("/verify policy must not call the merger")
	}
	if len(gh.comments) != 0 {
		t.Fatalf("/verify policy should post nothing, got %#v", gh.comments)
	}
}

func TestVerifyUnauthorized(t *testing.T) {
	m := &fakeMerger{rd: mergestatus.NewReadiness(testSHA, false, nil, nil), merged: true}
	p, gh := newPlugin(t, m)

	// commenter != author, not an OWNERS member (empty tree), not admin.
	if err := p.Handle(context.Background(), commentEvent("/verify", "mallory", "alice", "open"), config.Default()); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if m.wasCalled {
		t.Fatal("unauthorized /verify must not reach the merger")
	}
	if len(gh.comments) != 1 || !strings.Contains(gh.comments[0], "only the PR author") {
		t.Fatalf("expected rejection comment, got %#v", gh.comments)
	}
}

func TestVerifyAdminAuthorized(t *testing.T) {
	m := &fakeMerger{rd: mergestatus.NewReadiness(testSHA, false, nil, nil), merged: true}
	p, gh := newPlugin(t, m)
	gh.admin = true

	if err := p.Handle(context.Background(), commentEvent("/verify", "mallory", "alice", "open"), config.Default()); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if !m.wasCalled {
		t.Fatal("admin should be authorized to /verify")
	}
}

func TestVerifyUnknownSubcommand(t *testing.T) {
	m := &fakeMerger{rd: mergestatus.NewReadiness(testSHA, false, nil, nil)}
	p, gh := newPlugin(t, m)

	if err := p.Handle(context.Background(), commentEvent("/verify wat", "alice", "alice", "open"), config.Default()); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if m.wasCalled {
		t.Fatal("unknown subcommand must not call the merger")
	}
	if len(gh.comments) != 1 || !strings.Contains(gh.comments[0], "unknown") {
		t.Fatalf("expected usage comment, got %#v", gh.comments)
	}
}

func TestVerifyClosedPR(t *testing.T) {
	m := &fakeMerger{rd: mergestatus.NewReadiness(testSHA, false, nil, nil), merged: true}
	p, gh := newPlugin(t, m)

	if err := p.Handle(context.Background(), commentEvent("/verify", "alice", "alice", "closed"), config.Default()); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if m.wasCalled {
		t.Fatal("closed PR must not reach the merger")
	}
	if len(gh.comments) != 1 || !strings.Contains(gh.comments[0], "closed") {
		t.Fatalf("expected closed-PR notice, got %#v", gh.comments)
	}
}

func TestVerifyIgnoresNonCommand(t *testing.T) {
	m := &fakeMerger{rd: mergestatus.NewReadiness(testSHA, false, nil, nil)}
	p, gh := newPlugin(t, m)

	if err := p.Handle(context.Background(), commentEvent("just chatting", "alice", "alice", "open"), config.Default()); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	if m.wasCalled || len(gh.comments) != 0 {
		t.Fatalf("non-command comment should be ignored: called=%v comments=%#v", m.wasCalled, gh.comments)
	}
}
