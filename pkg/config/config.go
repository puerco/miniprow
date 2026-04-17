// SPDX-FileCopyrightText: Copyright 2025 Carabiner Systems, Inc
// SPDX-License-Identifier: Apache-2.0

// Package config loads a miniprow repository configuration from a
// `.miniprow.yaml` file. Configuration is always read from the repo's
// main branch, if file is missing it returns the defaults.
package config

import (
	"errors"
	"fmt"
	"slices"
	"strings"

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

// Default plugin set applied when the config does not list plugins.
var defaultPlugins = []string{"lgtm", "approve", "merge", "stale-lgtm", "merge-status", "review", "help"}

// Default required labels applied when the config does not list any.
var defaultRequiredLabels = []string{"lgtm", "approved"}

// Config is the parsed `.miniprow.yaml` contents with defaults applied.
type Config struct {
	Plugins        []string    `json:"plugins,omitempty"`
	RequiredLabels []string    `json:"required_labels,omitempty"`
	LGTM    LGTMConfig    `json:"lgtm,omitzero"`
	Approve ApproveConfig `json:"approve,omitzero"`
	Review  ReviewConfig  `json:"review,omitzero"`
	Merge   MergeConfig   `json:"merge,omitzero"`
}

// LGTMConfig configures the lgtm plugin.
type LGTMConfig struct {
	// AllowAuthor lets a PR author /lgtm their own PR. Defaults to false.
	AllowAuthor bool `json:"allow_author,omitempty"`

	// AutoLGTMOwners automatically applies the "lgtm" label when a PR
	// is opened (or updated) by a user listed as a reviewer or approver
	// in OWNERS for any of the changed files. Defaults to false.
	AutoLGTMOwners bool `json:"auto_lgtm_owners,omitempty"`

	// AutoLGTMAllowList restricts auto-lgtm to the listed users (case-
	// insensitive GitHub logins). When empty or nil, any OWNERS
	// reviewer/approver is eligible for auto-lgtm.
	AutoLGTMAllowList []string `json:"auto_lgtm_allow_list,omitempty"`
}

// ApproveConfig configures the approve plugin.
type ApproveConfig struct {
	// AutoApproveOwners automatically applies the "approved" label when
	// a PR is opened (or updated) by a user who is listed as an approver
	// in OWNERS for all changed files. Defaults to false.
	AutoApproveOwners bool `json:"auto_approve_owners,omitempty"`

	// AutoApproveAllowList restricts auto-approve to the listed users
	// (case-insensitive GitHub logins). When empty or nil, any OWNERS
	// approver is eligible for auto-approve.
	AutoApproveAllowList []string `json:"auto_approve_allow_list,omitempty"`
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

// MergeConfig configures the merge plugin.
type MergeConfig struct {
	// Method is one of "merge", "squash", "rebase". Defaults to "merge".
	Method string `json:"method,omitempty"`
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
	return nil
}

// HasPlugin reports whether plugin p is enabled in the configuration.
func (c *Config) HasPlugin(p string) bool {
	return slices.Contains(c.Plugins, p)
}

func (c *Config) applyDefaults() {
	if c.Plugins == nil {
		c.Plugins = append([]string(nil), defaultPlugins...)
	}
	if c.RequiredLabels == nil {
		c.RequiredLabels = append([]string(nil), defaultRequiredLabels...)
	}
	if c.Review.ApproverLabels == nil {
		c.Review.ApproverLabels = []string{"lgtm", "approved"}
	}
	if c.Review.ReviewerLabels == nil {
		c.Review.ReviewerLabels = []string{"lgtm"}
	}
	if c.Merge.Method == "" {
		c.Merge.Method = MergeMethodMerge
	}
}
