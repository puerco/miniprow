// SPDX-FileCopyrightText: Copyright 2025 Carabiner Systems, Inc
// SPDX-License-Identifier: Apache-2.0

package policyeval

import (
	"context"
	"strings"
	"testing"
	"time"

	papi "github.com/carabiner-dev/policy/api/v1"
	gointoto "github.com/in-toto/attestation/go/v1"
)

const (
	testSubjectSHA = "deadbeefdeadbeefdeadbeefdeadbeefdeadbeef"
	testPolicyURI  = "policy.json"
)

func fileRef(id, uri string) *papi.PolicyRef {
	return &papi.PolicyRef{Id: id, Location: &gointoto.ResourceDescriptor{Uri: uri}}
}

// TestEvaluatePass runs the embedded AMPEL verifier end-to-end against a
// policy whose only tenet always passes; no attestations are required.
func TestEvaluatePass(t *testing.T) {
	a := New(time.Minute)

	res, err := a.Evaluate(context.Background(), fileRef("pass-policy", "testdata/pass.json"), nil, testSubjectSHA)
	if err != nil {
		t.Fatalf("Evaluate: %v", err)
	}
	if res.Status != StatusPASS {
		t.Fatalf("status: got %q want %q", res.Status, StatusPASS)
	}
	if !res.Passed() {
		t.Fatal("Passed() should be true for a PASS result")
	}
	if res.Summary == "" {
		t.Fatal("summary should not be empty")
	}
}

// TestEvaluateFail runs the verifier against a policy whose tenet always
// fails, confirming the FAIL status flows through.
func TestEvaluateFail(t *testing.T) {
	a := New(time.Minute)

	res, err := a.Evaluate(context.Background(), fileRef("fail-policy", "testdata/fail.json"), nil, testSubjectSHA)
	if err != nil {
		t.Fatalf("Evaluate: %v", err)
	}
	if res.Status != StatusFAIL {
		t.Fatalf("status: got %q want %q", res.Status, StatusFAIL)
	}
	if res.Passed() {
		t.Fatal("Passed() should be false for a FAIL result")
	}
}

// TestEvaluateBadLocation surfaces a compile error when the policy source
// does not exist, rather than panicking or returning a result.
func TestEvaluateBadLocation(t *testing.T) {
	a := New(time.Minute)

	res, err := a.Evaluate(context.Background(), fileRef("missing", "testdata/does-not-exist.json"), nil, testSubjectSHA)
	if err == nil {
		t.Fatal("expected an error for a missing policy file")
	}
	if res != nil {
		t.Fatalf("result should be nil on error, got %+v", res)
	}
	if !strings.Contains(err.Error(), "compiling policy") {
		t.Fatalf("error should mention compilation: %v", err)
	}
}

// TestCompileCaches verifies that a second evaluation of the same ref reuses
// the cached compiled policy (same pointer) within the TTL.
func TestCompileCaches(t *testing.T) {
	a := New(time.Minute)
	ref := fileRef("pass-policy", "testdata/pass.json")

	first, err := a.compile(ref)
	if err != nil {
		t.Fatalf("first compile: %v", err)
	}
	second, err := a.compile(ref)
	if err != nil {
		t.Fatalf("second compile: %v", err)
	}
	if first != second {
		t.Fatal("expected the second compile to return the cached policy")
	}
}

// TestCompileCacheExpires confirms an expired entry is recompiled (yielding a
// different pointer) instead of being served stale.
func TestCompileCacheExpires(t *testing.T) {
	a := New(-time.Minute) // entries are born already expired
	ref := fileRef("pass-policy", "testdata/pass.json")

	first, err := a.compile(ref)
	if err != nil {
		t.Fatalf("first compile: %v", err)
	}
	second, err := a.compile(ref)
	if err != nil {
		t.Fatalf("second compile: %v", err)
	}
	if first == second {
		t.Fatal("expected an expired cache entry to be recompiled")
	}
}

func TestCacheKey(t *testing.T) {
	t.Parallel()

	base := &papi.PolicyRef{
		Id:       "p",
		Version:  1,
		Location: &gointoto.ResourceDescriptor{Uri: testPolicyURI},
	}
	other := &papi.PolicyRef{
		Id:       "p",
		Version:  2, // different version
		Location: &gointoto.ResourceDescriptor{Uri: testPolicyURI},
	}
	if cacheKey(base) == cacheKey(other) {
		t.Fatal("different versions must produce different cache keys")
	}

	// Digests must be incorporated, and the key must be stable regardless of
	// map iteration order.
	d1 := &papi.PolicyRef{Location: &gointoto.ResourceDescriptor{
		Uri:    "policy.json",
		Digest: map[string]string{"sha256": "aa", "sha512": "bb"},
	}}
	d2 := &papi.PolicyRef{Location: &gointoto.ResourceDescriptor{
		Uri:    "policy.json",
		Digest: map[string]string{"sha512": "bb", "sha256": "aa"},
	}}
	if cacheKey(d1) != cacheKey(d2) {
		t.Fatal("cache key must be deterministic across digest order")
	}
	if cacheKey(d1) == cacheKey(base) {
		t.Fatal("pinned digests must change the cache key")
	}
}

func TestResultPassed(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		status string
		want   bool
	}{
		{StatusPASS, true},
		{StatusSOFTFAIL, true},
		{StatusFAIL, false},
		{"", false},
	} {
		if got := (&Result{Status: tt.status}).Passed(); got != tt.want {
			t.Fatalf("Passed(%q): got %v want %v", tt.status, got, tt.want)
		}
	}
}

func TestSummarize(t *testing.T) {
	t.Parallel()

	// A single Result lists the failing tenets with their messages and skips
	// the passing ones.
	single := &papi.Result{
		Status: StatusFAIL,
		Policy: &papi.PolicyRef{Id: "slsa"},
		EvalResults: []*papi.EvalResult{
			{Id: "ok-tenet", Status: StatusPASS},
			{Id: "bad-tenet", Status: StatusFAIL, Error: &papi.Error{Message: "missing provenance"}},
		},
	}
	got := summarize(single)
	if !strings.Contains(got, "**slsa**") || !strings.Contains(got, "bad-tenet") || !strings.Contains(got, "missing provenance") {
		t.Fatalf("single summary missing detail:\n%s", got)
	}
	if strings.Contains(got, "ok-tenet") {
		t.Fatalf("passing tenets should be omitted:\n%s", got)
	}

	// An EvalResult with no error message falls back to the assessment, then
	// to a bare status line.
	assess := &papi.Result{
		Status: StatusFAIL,
		Policy: &papi.PolicyRef{Id: "p"},
		EvalResults: []*papi.EvalResult{
			{Id: "t", Status: StatusFAIL, Assessment: &papi.Assessment{Message: "from assessment"}},
		},
	}
	if g := summarize(assess); !strings.Contains(g, "from assessment") {
		t.Fatalf("assessment fallback missing:\n%s", g)
	}

	// A ResultSet renders the overall status plus each nested result.
	set := &papi.ResultSet{
		Status:  StatusPASS,
		Results: []*papi.Result{{Status: StatusPASS, Policy: &papi.PolicyRef{Id: "a"}}},
	}
	if g := summarize(set); !strings.Contains(g, "Policy set status") || !strings.Contains(g, "**a**") {
		t.Fatalf("result set summary missing detail:\n%s", g)
	}
}
