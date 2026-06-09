// SPDX-FileCopyrightText: Copyright 2025 Carabiner Systems, Inc
// SPDX-License-Identifier: Apache-2.0

// Package config loads a miniprow repository configuration from a
// `.miniprow.yaml` file. Configuration is always read from the repo's
// main branch, if file is missing it returns the defaults.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	papi "github.com/carabiner-dev/policy/api/v1"
	"google.golang.org/protobuf/encoding/protojson"
	"sigs.k8s.io/yaml"
)

// ConfigFile is the canonical name of the repository-level config.
const ConfigFile = ".miniprow.yaml"

// Merge method values accepted by the GitHub merge API.
const (
	MergeMethodMerge  = "merge"
	MergeMethodSquash = "squash"
	MergeMethodRebase = "rebase"
)

// Label name values reused across default configurations.
const (
	labelLGTM     = "lgtm"
	labelApproved = "approved"
)

// Default plugin set applied when the config does not list plugins.
var defaultPlugins = []string{labelLGTM, "approve", "merge", "stale-lgtm", "merge-status", "review", "hold", "override", "assign", "help", "verify", "policy"}

// Default required labels applied when the config does not list any.
var defaultRequiredLabels = []string{labelLGTM, labelApproved}

// Config is the parsed `.miniprow.yaml` contents with defaults applied.
type Config struct {
	Plugins        []string `json:"plugins,omitempty"`
	RequiredLabels []string `json:"required_labels,omitempty"`

	// AdminsAreApprovers treats repository admins as if they are listed
	// in the root OWNERS approvers file. Defaults to true.
	AdminsAreApprovers *bool          `json:"admins_are_approvers,omitempty"`
	LGTM               LGTMConfig     `json:"lgtm,omitzero"`
	Approve            ApproveConfig  `json:"approve,omitzero"`
	Review             ReviewConfig   `json:"review,omitzero"`
	Override           OverrideConfig `json:"override,omitzero"`
	Merge              MergeConfig    `json:"merge,omitzero"`
	Policy             PolicyConfig   `json:"policy,omitzero"`
}

// PolicyConfig configures the policy plugin, which evaluates AMPEL
// policies against a PR's head commit and reports a check run per policy.
type PolicyConfig struct {
	// Enforce controls whether a failing policy blocks the merge. When
	// true (the default), a policy that returns FAIL produces a failing
	// check run. When false, the check run is reported as non-blocking
	// (neutral) so the failure is visible but does not gate the merge.
	Enforce *bool `json:"enforce,omitempty"`

	// Repositories is the list of attestation repository definitions
	// passed to the AMPEL collector. Each is an init string understood by
	// the collector (e.g. "github+release://org/repo", "fs:path", ...)
	// from which AMPEL reads the attestations used to evaluate policies.
	Repositories []string `json:"repositories,omitempty"`

	// Policies is the list of policies to evaluate on each PR. Each entry
	// is an AMPEL policy.proto PolicyRef: an id used to name the check
	// run, an optional version, an optional signing identity, and a
	// location pointing at the policy source.
	Policies []*papi.PolicyRef `json:"policies,omitempty"`
}

// UnmarshalJSON decodes a PolicyConfig. The Policies entries are AMPEL
// protobuf messages (PolicyRef), so they are decoded with protojson
// rather than encoding/json, which cannot handle the proto oneof fields
// nested in the signer Identity and in-toto ResourceDescriptor types.
func (p *PolicyConfig) UnmarshalJSON(data []byte) error {
	var raw struct {
		Enforce      *bool             `json:"enforce,omitempty"`
		Repositories []string          `json:"repositories,omitempty"`
		Policies     []json.RawMessage `json:"policies,omitempty"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return fmt.Errorf("parsing policy config: %w", err)
	}
	p.Enforce = raw.Enforce
	p.Repositories = raw.Repositories
	p.Policies = make([]*papi.PolicyRef, 0, len(raw.Policies))
	for i, rp := range raw.Policies {
		ref := &papi.PolicyRef{}
		if err := protojson.Unmarshal(rp, ref); err != nil {
			return fmt.Errorf("parsing policy #%d: %w", i, err)
		}
		p.Policies = append(p.Policies, ref)
	}
	return nil
}

// LGTMConfig configures the lgtm plugin.
type LGTMConfig struct {
	// AllowAuthor lets any OWNERS reviewer/approver /lgtm their own PR.
	// Defaults to false.
	AllowAuthor bool `json:"allow_author,omitempty"`

	// SelfAllow lists specific users (case-insensitive GitHub logins)
	// who may /lgtm their own PR. When non-empty, implies allow_author
	// for these users. The user must still be an OWNERS reviewer/approver.
	SelfAllow []string `json:"self_allow,omitempty"`

	// AutoApply automatically applies the "lgtm" label when a PR is
	// opened or updated, for any user who would be allowed to self
	// /lgtm (via allow_author or self_allow). Defaults to false.
	AutoApply bool `json:"auto_apply,omitempty"`
}

// CanSelfLGTM reports whether user is allowed to /lgtm their own PR.
// The caller must separately verify the user has an OWNERS role.
func (c LGTMConfig) CanSelfLGTM(user string) bool {
	if len(c.SelfAllow) > 0 {
		return containsFold(c.SelfAllow, user)
	}
	return c.AllowAuthor
}

// ApproveConfig configures the approve plugin.
type ApproveConfig struct {
	// AllowAuthor lets any OWNERS approver /approve their own PR.
	// Defaults to false.
	AllowAuthor bool `json:"allow_author,omitempty"`

	// SelfAllow lists specific users (case-insensitive GitHub logins)
	// who may /approve their own PR. When non-empty, implies allow_author
	// for these users. The user must still be an OWNERS approver.
	SelfAllow []string `json:"self_allow,omitempty"`

	// AutoApply automatically applies the "approved" label when a PR is
	// opened or updated, for any user who would be allowed to self
	// /approve (via allow_author or self_allow). Defaults to false.
	AutoApply bool `json:"auto_apply,omitempty"`
}

// CanSelfApprove reports whether user is allowed to /approve their own PR.
// The caller must separately verify the user is an OWNERS approver.
func (c ApproveConfig) CanSelfApprove(user string) bool {
	if len(c.SelfAllow) > 0 {
		return containsFold(c.SelfAllow, user)
	}
	return c.AllowAuthor
}

func containsFold(list []string, s string) bool {
	for _, item := range list {
		if strings.EqualFold(item, s) {
			return true
		}
	}
	return false
}

// ReviewConfig configures the review plugin that maps GitHub UI
// approvals to miniprow labels based on OWNERS roles.
type ReviewConfig struct {
	// ApproverLabels are applied when a GitHub UI approval comes from
	// an OWNERS-listed approver. Defaults to ["lgtm", "approved"].
	ApproverLabels []string `json:"approver_labels,omitempty"`

	// ReviewerLabels are applied when a GitHub UI approval comes from
	// an OWNERS-listed reviewer (but not approver). Defaults to ["lgtm"].
	ReviewerLabels []string `json:"reviewer_labels,omitempty"`
}

// OverrideConfig configures the override plugin.
type OverrideConfig struct {
	// Allow lists users (case-insensitive GitHub logins) who may use
	// /override. When empty, /override is disabled for everyone.
	Allow []string `json:"allow,omitempty"`
}

// MergeConfig configures the merge plugin.
type MergeConfig struct {
	// Method is one of "merge", "squash", "rebase". Defaults to "merge".
	Method string `json:"method,omitempty"`

	// AutoMerge controls whether miniprow automatically merges PRs when
	// all conditions are met. When false, the miniprow check run still
	// reports readiness but merging is left to the user. Defaults to true.
	AutoMerge *bool `json:"auto_merge,omitempty"`

	// RequireCI blocks merge when no external check runs (other than
	// miniprow itself) are found on the PR. This prevents auto-merging
	// on repos that don't have CI configured. Defaults to true.
	RequireCI *bool `json:"require_ci,omitempty"`
}

// Default returns the configuration used when no `.miniprow.yaml` is
// present in the repository.
func Default() *Config {
	c := &Config{}
	c.applyDefaults()
	return c
}

// Parse decodes a `.miniprow.yaml` payload and applies defaults. An
// empty or nil payload is equivalent to Default(). The returned Config
// is validated; an invalid file yields an error.
func Parse(data []byte) (*Config, error) {
	c := &Config{}
	if len(data) > 0 {
		if err := yaml.Unmarshal(data, c); err != nil {
			return nil, fmt.Errorf("parsing miniprow config: %w", err)
		}
	}
	c.applyDefaults()
	if err := c.Validate(); err != nil {
		return nil, err
	}
	return c, nil
}

// Validate reports configuration errors.
func (c *Config) Validate() error {
	switch c.Merge.Method {
	case MergeMethodMerge, MergeMethodSquash, MergeMethodRebase:
	default:
		return fmt.Errorf("invalid merge.method %q (want merge|squash|rebase)", c.Merge.Method)
	}
	for _, p := range c.Plugins {
		if strings.TrimSpace(p) == "" {
			return errors.New("plugins entries must be non-empty")
		}
	}
	for _, l := range c.RequiredLabels {
		if strings.TrimSpace(l) == "" {
			return errors.New("required_labels entries must be non-empty")
		}
	}
	if err := c.Policy.validate(); err != nil {
		return err
	}
	return nil
}

// validate reports errors in the policy configuration.
func (p *PolicyConfig) validate() error {
	seen := map[string]struct{}{}
	for i, ref := range p.Policies {
		id := strings.TrimSpace(ref.GetId())
		if id == "" {
			return fmt.Errorf("policy #%d: id must be non-empty", i)
		}
		if _, dup := seen[id]; dup {
			return fmt.Errorf("policy #%d: duplicate id %q", i, id)
		}
		seen[id] = struct{}{}
		if strings.TrimSpace(ref.GetLocation().GetUri()) == "" {
			return fmt.Errorf("policy %q: location.uri must be non-empty", id)
		}
	}
	for _, r := range p.Repositories {
		if strings.TrimSpace(r) == "" {
			return errors.New("policy.repositories entries must be non-empty")
		}
	}
	return nil
}

// AreAdminsApprovers returns whether repo admins should be treated as
// OWNERS approvers.
func (c *Config) AreAdminsApprovers() bool {
	if c.AdminsAreApprovers == nil {
		return true
	}
	return *c.AdminsAreApprovers
}

// IsAutoMerge returns whether miniprow should automatically merge PRs.
func (c *Config) IsAutoMerge() bool {
	if c.Merge.AutoMerge == nil {
		return true
	}
	return *c.Merge.AutoMerge
}

// IsRequireCI returns whether merging requires at least one external
// CI check to be present.
func (c *Config) IsRequireCI() bool {
	if c.Merge.RequireCI == nil {
		return true
	}
	return *c.Merge.RequireCI
}

// HasPlugin reports whether plugin p is enabled in the configuration.
func (c *Config) HasPlugin(p string) bool {
	return slices.Contains(c.Plugins, p)
}

// IsPolicyEnforce returns whether failing policies should block the merge.
// Defaults to true.
func (c *Config) IsPolicyEnforce() bool {
	if c.Policy.Enforce == nil {
		return true
	}
	return *c.Policy.Enforce
}

func (c *Config) applyDefaults() {
	if c.Plugins == nil {
		c.Plugins = append([]string(nil), defaultPlugins...)
	}
	if c.RequiredLabels == nil {
		c.RequiredLabels = append([]string(nil), defaultRequiredLabels...)
	}
	if c.AdminsAreApprovers == nil {
		t := true
		c.AdminsAreApprovers = &t
	}
	if c.Review.ApproverLabels == nil {
		c.Review.ApproverLabels = []string{labelLGTM, labelApproved}
	}
	if c.Review.ReviewerLabels == nil {
		c.Review.ReviewerLabels = []string{labelLGTM}
	}
	if c.Merge.Method == "" {
		c.Merge.Method = MergeMethodMerge
	}
	if c.Merge.AutoMerge == nil {
		t := true
		c.Merge.AutoMerge = &t
	}
	if c.Merge.RequireCI == nil {
		t := true
		c.Merge.RequireCI = &t
	}
}
