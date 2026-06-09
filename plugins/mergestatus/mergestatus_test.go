// SPDX-FileCopyrightText: Copyright 2025 Carabiner Systems, Inc
// SPDX-License-Identifier: Apache-2.0

package mergestatus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-github/v84/github"

	"github.com/carabiner-dev/miniprow/pkg/config"
	"github.com/carabiner-dev/miniprow/pkg/plugins"
)

const (
	testOwner = "owner"
	testRepo  = "repo"
	testPR    = 7
	testSHA   = "deadbeefcafe"
	testKey   = "owner/repo#7"
	lblLGTM   = "lgtm"
	lblApprvd = "approved"
	// stateKey produced for {lgtm, approved}: SHA + "|" + sorted, lowercased.
	readyStateKey = testSHA + "|approved,lgtm"
)

// fakeGH is a minimal GitHub API stand-in covering only the endpoints
// updateStatus + tryMerge exercise. Fields are mutated between calls to
// drive different scenarios; access is guarded by mu.
type fakeGH struct {
	mu sync.Mutex
	t  *testing.T

	labels     []string // label names present on the PR
	hasCI      bool     // whether a passing external check exists
	ciFailed   bool     // whether the external check failed
	mergeCode  int      // HTTP status returned by PUT .../merge
	mergeCalls int      // number of merge attempts observed
}

func newFakeGH(t *testing.T) (*fakeGH, *github.Client) {
	t.Helper()
	f := &fakeGH{t: t, labels: []string{lblLGTM, lblApprvd}, hasCI: true, mergeCode: http.StatusOK}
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
	// List labels on the PR (issue).
	case r.Method == http.MethodGet && strings.HasSuffix(path, "/labels"):
		out := make([]*github.Label, 0, len(f.labels))
		for _, l := range f.labels {
			out = append(out, &github.Label{Name: github.Ptr(l)})
		}
		f.encode(w, out)

	// List check runs for the head ref.
	case r.Method == http.MethodGet && strings.Contains(path, "/commits/") && strings.HasSuffix(path, "/check-runs"):
		var runs []*github.CheckRun
		if f.hasCI {
			concl := "success"
			if f.ciFailed {
				concl = "failure"
			}
			runs = append(runs, &github.CheckRun{
				Name:       github.Ptr("ci"),
				Status:     github.Ptr("completed"),
				Conclusion: github.Ptr(concl),
			})
		}
		f.encode(w, &github.ListCheckRunsResults{
			Total:     github.Ptr(len(runs)),
			CheckRuns: runs,
		})

	// Create our own check run.
	case r.Method == http.MethodPost && strings.HasSuffix(path, "/check-runs"):
		f.encode(w, &github.CheckRun{ID: github.Ptr(int64(1))})

	// Merge the PR.
	case r.Method == http.MethodPut && strings.HasSuffix(path, "/merge"):
		f.mergeCalls++
		if f.mergeCode == http.StatusOK {
			f.encode(w, &github.PullRequestMergeResult{
				Merged: github.Ptr(true),
				SHA:    github.Ptr("mergedsha"),
			})
			return
		}
		w.WriteHeader(f.mergeCode)
		f.encode(w, map[string]string{"message": "merge rejected"})

	// Failure comment posted by postMergeFailure.
	case r.Method == http.MethodPost && strings.HasSuffix(path, "/comments"):
		f.encode(w, &github.IssueComment{ID: github.Ptr(int64(1))})

	// Fetch the PR (used by tryMerge).
	case r.Method == http.MethodGet && strings.HasSuffix(path, "/pulls/7"):
		f.encode(w, &github.PullRequest{
			Number: github.Ptr(testPR),
			Head:   &github.PullRequestBranch{SHA: github.Ptr(testSHA)},
			User:   &github.User{Login: github.Ptr("alice")},
		})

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

func (f *fakeGH) merges() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.mergeCalls
}

func (f *fakeGH) set(fn func(*fakeGH)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f)
}

func newTestPlugin() *Plugin {
	return New(nil, plugins.NewRegistry())
}

func runStatus(t *testing.T, p *Plugin, gc *github.Client, ev plugins.EventType) {
	t.Helper()
	pr := prRef{owner: testOwner, repo: testRepo, number: testPR, sha: testSHA, author: "alice"}
	if err := p.updateStatus(context.Background(), ev, gc, pr, config.Default()); err != nil {
		t.Fatalf("updateStatus: %v", err)
	}
}

// ghError builds a github.ErrorResponse carrying the given HTTP status
// and GitHub message, as MergeFailureMessage inspects both.
func ghError(status int, message string) error {
	return &github.ErrorResponse{
		Response: &http.Response{StatusCode: status},
		Message:  message,
	}
}

// A 403 must be explained by its actual cause: a missing/pending
// `contents: write` permission ("Resource not accessible by
// integration") versus branch protection. Blaming branch protection for
// a permission problem misleads users — especially on free-plan private
// repos where branch protection does not exist.
func TestMergeFailureMessage_403(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		err         error
		wantContain string
		wantAbsent  string
	}{
		{
			name:        "missing permission",
			err:         ghError(http.StatusForbidden, "Resource not accessible by integration"),
			wantContain: "workflows: write",
			wantAbsent:  "enforce_admins",
		},
		{
			name:        "branch protection",
			err:         ghError(http.StatusForbidden, "Required status check \"ci\" is expected."),
			wantContain: "enforce_admins",
			wantAbsent:  "not authorized to merge",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := MergeFailureMessage(tc.err)
			if !strings.Contains(got, tc.wantContain) {
				t.Errorf("message = %q, want it to contain %q", got, tc.wantContain)
			}
			if strings.Contains(got, tc.wantAbsent) {
				t.Errorf("message = %q, want it to NOT contain %q", got, tc.wantAbsent)
			}
		})
	}
}

func cacheEntry(t *testing.T, p *Plugin) (failedMerge, bool) {
	t.Helper()
	p.mergeMu.Lock()
	defer p.mergeMu.Unlock()
	e, ok := p.mergeFailed[testKey]
	return e, ok
}

// A retryable/external failure (403) is cached with a cooldown expiry,
// suppresses retries while the cooldown is active, and retries once it
// elapses — never blocking permanently for an unchanged fingerprint.
func TestUpdateStatus_RetryableFailureExpires(t *testing.T) {
	t.Parallel()
	f, gc := newFakeGH(t)
	f.set(func(g *fakeGH) { g.mergeCode = http.StatusForbidden })
	p := newTestPlugin()

	runStatus(t, p, gc, plugins.EventCheckRun)
	if got := f.merges(); got != 1 {
		t.Fatalf("first attempt: merge calls = %d, want 1", got)
	}
	e, ok := cacheEntry(t, p)
	if !ok {
		t.Fatal("expected a cached failure after a 403")
	}
	if e.stateKey != readyStateKey {
		t.Fatalf("stateKey = %q, want %q", e.stateKey, readyStateKey)
	}
	if e.expiry.IsZero() {
		t.Fatal("retryable failure must carry a non-zero (cooldown) expiry")
	}

	// Same fingerprint, still within cooldown -> blocked, no new attempt.
	runStatus(t, p, gc, plugins.EventCheckRun)
	if got := f.merges(); got != 1 {
		t.Fatalf("within cooldown: merge calls = %d, want 1 (blocked)", got)
	}

	// Simulate the cooldown elapsing -> a fresh attempt is made.
	p.mergeMu.Lock()
	p.mergeFailed[testKey] = failedMerge{stateKey: readyStateKey, expiry: time.Now().Add(-time.Minute)}
	p.mergeMu.Unlock()
	runStatus(t, p, gc, plugins.EventCheckRun)
	if got := f.merges(); got != 2 {
		t.Fatalf("after cooldown: merge calls = %d, want 2 (retried)", got)
	}
}

// A deterministic rejection (409 conflict) is cached with a zero expiry and
// blocks retries for the unchanged fingerprint regardless of any cooldown.
func TestUpdateStatus_DeterministicFailureSticky(t *testing.T) {
	t.Parallel()
	f, gc := newFakeGH(t)
	f.set(func(g *fakeGH) { g.mergeCode = http.StatusConflict })
	p := newTestPlugin()

	runStatus(t, p, gc, plugins.EventCheckRun)
	if got := f.merges(); got != 1 {
		t.Fatalf("first attempt: merge calls = %d, want 1", got)
	}
	e, ok := cacheEntry(t, p)
	if !ok {
		t.Fatal("expected a cached failure after a 409")
	}
	if !e.expiry.IsZero() {
		t.Fatalf("deterministic failure must have zero expiry, got %v", e.expiry)
	}

	runStatus(t, p, gc, plugins.EventCheckRun)
	if got := f.merges(); got != 1 {
		t.Fatalf("deterministic block: merge calls = %d, want 1", got)
	}
}

// Leaving the ready state (a required label removed) clears any cached
// failure, so returning to ready retries fresh — i.e. an lgtm toggle works.
func TestUpdateStatus_ClearOnLeavingReady(t *testing.T) {
	t.Parallel()
	f, gc := newFakeGH(t)
	f.set(func(g *fakeGH) { g.mergeCode = http.StatusConflict })
	p := newTestPlugin()

	// Record a (sticky, zero-expiry) failure first.
	runStatus(t, p, gc, plugins.EventCheckRun)
	if _, ok := cacheEntry(t, p); !ok {
		t.Fatal("expected a cached failure")
	}

	// Remove a required label -> conclusion is no longer success -> the
	// cached failure must be evicted (and no merge attempted).
	before := f.merges()
	f.set(func(g *fakeGH) { g.labels = []string{lblApprvd} })
	runStatus(t, p, gc, plugins.EventPullRequest)
	if _, ok := cacheEntry(t, p); ok {
		t.Fatal("cached failure should be cleared when the PR leaves the ready state")
	}
	if got := f.merges(); got != before {
		t.Fatalf("no merge should be attempted while not ready: calls = %d, want %d", got, before)
	}

	// Restore the label and let the merge succeed -> fresh attempt merges.
	f.set(func(g *fakeGH) { g.labels = []string{lblLGTM, lblApprvd}; g.mergeCode = http.StatusOK })
	runStatus(t, p, gc, plugins.EventPullRequest)
	if got := f.merges(); got != before+1 {
		t.Fatalf("expected a fresh merge attempt after returning to ready: calls = %d, want %d", got, before+1)
	}
	if _, ok := cacheEntry(t, p); ok {
		t.Fatal("cache should be empty after a successful merge")
	}
}

// issue_comment events must not clear the cache (labels may still be
// settling within the same dispatch cycle).
func TestUpdateStatus_IssueCommentDoesNotClear(t *testing.T) {
	t.Parallel()
	f, gc := newFakeGH(t)
	f.set(func(g *fakeGH) { g.mergeCode = http.StatusConflict })
	p := newTestPlugin()

	runStatus(t, p, gc, plugins.EventCheckRun)
	if _, ok := cacheEntry(t, p); !ok {
		t.Fatal("expected a cached failure")
	}

	// Not ready + issue_comment -> must leave the cache untouched.
	f.set(func(g *fakeGH) { g.labels = []string{lblApprvd} })
	runStatus(t, p, gc, plugins.EventIssueComment)
	if _, ok := cacheEntry(t, p); !ok {
		t.Fatal("issue_comment must not clear the cached failure")
	}
}

func TestIsDeterministicMergeRejection(t *testing.T) {
	t.Parallel()
	cases := map[int]bool{
		http.StatusMethodNotAllowed:    true,  // 405 not mergeable
		http.StatusConflict:            true,  // 409 conflict
		http.StatusForbidden:           false, // 403 permissions
		http.StatusNotFound:            false, // 404
		http.StatusTooManyRequests:     false, // 429 rate limit
		http.StatusInternalServerError: false, // 500
	}
	for code, want := range cases {
		// Wrap like tryMerge does, to prove errors.As unwraps correctly.
		err := fmt.Errorf("merging pull request: %w", ghErr(code))
		if got := isDeterministicMergeRejection(err); got != want {
			t.Errorf("isDeterministicMergeRejection(%d) = %v, want %v", code, got, want)
		}
	}
	// A non-GitHub error (e.g. a network timeout) has no HTTP status and is
	// therefore not a deterministic rejection.
	if isDeterministicMergeRejection(errors.New("dial tcp: i/o timeout")) {
		t.Error("a network timeout must not be classified as deterministic")
	}
}

// ghErr builds a *github.ErrorResponse carrying the given HTTP status, the
// way go-github surfaces a non-2xx API response — letting tests exercise
// classification by status code rather than by error text.
func ghErr(code int) *github.ErrorResponse {
	return &github.ErrorResponse{
		Response: &http.Response{StatusCode: code},
		Message:  http.StatusText(code),
	}
}
