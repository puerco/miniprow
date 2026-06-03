// SPDX-FileCopyrightText: Copyright 2025 Carabiner Systems, Inc
// SPDX-License-Identifier: Apache-2.0

// Package policyeval embeds the AMPEL policy verifier. It compiles a
// policy reference, pulls attestations from a set of collector
// repositories, and verifies a subject (a git commit SHA) against the
// policy, returning a normalized PASS/FAIL/SOFTFAIL result.
//
// All AMPEL/collector/policy imports are confined to this package so the
// rest of miniprow depends only on the small Evaluator interface and can
// be unit-tested with a fake.
package policyeval

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/carabiner-dev/ampel/pkg/verifier"
	"github.com/carabiner-dev/collector"
	"github.com/carabiner-dev/policy"
	papi "github.com/carabiner-dev/policy/api/v1"
	gointoto "github.com/in-toto/attestation/go/v1"
)

// Status values mirror the AMPEL policy result statuses.
const (
	StatusPASS     = papi.StatusPASS
	StatusFAIL     = papi.StatusFAIL
	StatusSOFTFAIL = papi.StatusSOFTFAIL
)

// Result is the normalized outcome of evaluating one policy reference.
type Result struct {
	// Status is the overall policy status (PASS, FAIL, or SOFTFAIL).
	Status string

	// Summary is human-readable detail suitable for a check-run body.
	Summary string
}

// Passed reports whether the result is a passing one (PASS or SOFTFAIL).
func (r *Result) Passed() bool {
	return r.Status == StatusPASS || r.Status == StatusSOFTFAIL
}

// Evaluator verifies a policy reference against a subject commit SHA
// using attestations pulled from the given collector repositories.
type Evaluator interface {
	Evaluate(ctx context.Context, ref *papi.PolicyRef, repositories []string, sha string) (*Result, error)
}

// loadRepoTypes registers the collector's built-in repository types
// exactly once. The underlying call is idempotent, but guarding it keeps
// concurrent evaluations from racing on the registry.
var loadRepoTypes = sync.OnceValue(collector.LoadDefaultRepositoryTypes)

// Ampel is the AMPEL-backed Evaluator. Compiled policies are cached with
// a TTL so repeated evaluations (every PR event) don't refetch and
// recompile the policy source each time.
type Ampel struct {
	ttl   time.Duration
	mu    sync.Mutex
	cache map[string]cacheEntry
}

type cacheEntry struct {
	policy any
	expiry time.Time
}

// New returns an Ampel evaluator that caches compiled policies for ttl.
func New(ttl time.Duration) *Ampel {
	return &Ampel{
		ttl:   ttl,
		cache: map[string]cacheEntry{},
	}
}

// Evaluate compiles the referenced policy, builds a verifier over the
// given repositories, and verifies the commit SHA against the policy.
func (a *Ampel) Evaluate(ctx context.Context, ref *papi.PolicyRef, repositories []string, sha string) (*Result, error) {
	if err := loadRepoTypes(); err != nil {
		return nil, fmt.Errorf("loading repository types: %w", err)
	}

	pol, err := a.compile(ref)
	if err != nil {
		return nil, fmt.Errorf("compiling policy: %w", err)
	}

	v, err := verifier.New(verifier.WithCollectorInits(repositories))
	if err != nil {
		return nil, fmt.Errorf("creating verifier: %w", err)
	}

	// A git commit SHA is a sha1 digest. We also tag it as gitCommit so
	// that attestations recorded under either digest type match (AMPEL's
	// GitCommitShaHack normalizes the two when reading attestations).
	subject := &gointoto.ResourceDescriptor{
		Digest: map[string]string{
			"sha1":      sha,
			"gitCommit": sha,
		},
	}

	opts := verifier.NewVerificationOptions()
	results, err := v.Verify(ctx, &opts, pol, subject)
	if err != nil {
		return nil, fmt.Errorf("verifying subject: %w", err)
	}

	return &Result{
		Status:  results.GetStatus(),
		Summary: summarize(results),
	}, nil
}

// compile resolves and compiles the policy source, caching the result.
func (a *Ampel) compile(ref *papi.PolicyRef) (any, error) {
	uri := ref.GetLocation().GetUri()
	key := cacheKey(ref)

	a.mu.Lock()
	if e, ok := a.cache[key]; ok && time.Now().Before(e.expiry) {
		a.mu.Unlock()
		return e.policy, nil
	}
	a.mu.Unlock()

	set, pcy, grp, err := policy.NewCompiler().CompileLocation(uri)
	if err != nil {
		return nil, fmt.Errorf("compiling %q: %w", uri, err)
	}
	pol := policy.PolicyOrSetOrGroup(set, pcy, grp)
	if pol == nil {
		return nil, fmt.Errorf("no policy found at %q", uri)
	}

	a.mu.Lock()
	a.cache[key] = cacheEntry{policy: pol, expiry: time.Now().Add(a.ttl)}
	a.mu.Unlock()
	return pol, nil
}

// cacheKey identifies a compiled policy by its location, version, and any
// pinned digests so different references never share a cache entry.
func cacheKey(ref *papi.PolicyRef) string {
	var b strings.Builder
	b.WriteString(ref.GetLocation().GetUri())
	fmt.Fprintf(&b, "@%d", ref.GetVersion())
	digest := ref.GetLocation().GetDigest()
	algos := make([]string, 0, len(digest))
	for algo := range digest {
		algos = append(algos, algo)
	}
	slices.Sort(algos)
	for _, algo := range algos {
		fmt.Fprintf(&b, "|%s:%s", algo, digest[algo])
	}
	return b.String()
}

// summarize renders a short markdown summary of a verification result.
func summarize(results papi.Results) string {
	var b strings.Builder
	switch r := results.(type) {
	case *papi.Result:
		summarizeResult(&b, r)
	case *papi.ResultSet:
		fmt.Fprintf(&b, "Policy set status: **%s**\n", r.GetStatus())
		for _, res := range r.GetResults() {
			summarizeResult(&b, res)
		}
	case *papi.ResultGroup:
		fmt.Fprintf(&b, "Policy group status: **%s**\n", r.GetStatus())
	default:
		fmt.Fprintf(&b, "Status: **%s**\n", results.GetStatus())
	}
	return strings.TrimSpace(b.String())
}

func summarizeResult(b *strings.Builder, r *papi.Result) {
	id := r.GetPolicy().GetId()
	if id == "" {
		id = "policy"
	}
	fmt.Fprintf(b, "**%s** — %s\n", id, r.GetStatus())
	for _, ev := range r.GetEvalResults() {
		if ev.GetStatus() == StatusPASS {
			continue
		}
		msg := ev.GetError().GetMessage()
		if msg == "" {
			msg = ev.GetAssessment().GetMessage()
		}
		if msg == "" {
			fmt.Fprintf(b, "- tenet `%s`: %s\n", ev.GetId(), ev.GetStatus())
			continue
		}
		fmt.Fprintf(b, "- tenet `%s`: %s — %s\n", ev.GetId(), ev.GetStatus(), msg)
	}
}
