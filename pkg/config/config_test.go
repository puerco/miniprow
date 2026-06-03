// SPDX-FileCopyrightText: Copyright 2025 Carabiner Systems, Inc
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"reflect"
	"testing"
)

func TestParseEmptyYieldsDefaults(t *testing.T) {
	t.Parallel()

	for _, in := range [][]byte{nil, {}, []byte("\n")} {
		got, err := Parse(in)
		if err != nil {
			t.Fatalf("Parse(%q) err: %v", string(in), err)
		}
		if !reflect.DeepEqual(got, Default()) {
			t.Fatalf("Parse(%q)\n got: %#v\nwant: %#v", string(in), got, Default())
		}
	}
}

func TestParseOverrides(t *testing.T) {
	t.Parallel()

	in := []byte(`
plugins: [lgtm]
required_labels: [lgtm]
lgtm:
  allow_author: true
merge:
  method: squash
`)
	got, err := Parse(in)
	if err != nil {
		t.Fatalf("Parse err: %v", err)
	}
	trueVal := true
	want := &Config{
		Plugins:            []string{labelLGTM},
		RequiredLabels:     []string{labelLGTM},
		AdminsAreApprovers: &trueVal,
		LGTM:               LGTMConfig{AllowAuthor: true},
		Review:             ReviewConfig{ApproverLabels: []string{labelLGTM, labelApproved}, ReviewerLabels: []string{labelLGTM}},
		Merge:              MergeConfig{Method: MergeMethodSquash, AutoMerge: &trueVal, RequireCI: &trueVal},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("\n got: %#v\nwant: %#v", got, want)
	}
}

func TestParsePartialKeepsDefaults(t *testing.T) {
	t.Parallel()

	got, err := Parse([]byte("lgtm:\n  allow_author: true\n"))
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if !got.LGTM.AllowAuthor {
		t.Fatalf("allow_author not set")
	}
	if got.Merge.Method != MergeMethodMerge {
		t.Fatalf("merge method = %q, want default %q", got.Merge.Method, MergeMethodMerge)
	}
	if len(got.Plugins) == 0 || len(got.RequiredLabels) == 0 {
		t.Fatalf("defaults missing: %#v", got)
	}
}

func TestParseInvalidMergeMethod(t *testing.T) {
	t.Parallel()

	_, err := Parse([]byte("merge:\n  method: fast-forward\n"))
	if err == nil {
		t.Fatal("expected error for invalid merge method")
	}
}

func TestParseMalformedYAML(t *testing.T) {
	t.Parallel()

	_, err := Parse([]byte("plugins: [lgtm\n"))
	if err == nil {
		t.Fatal("expected yaml error")
	}
}

func TestHasPlugin(t *testing.T) {
	t.Parallel()

	c := Default()
	if !c.HasPlugin(labelLGTM) {
		t.Fatal("expected lgtm in defaults")
	}
	if c.HasPlugin("does-not-exist") {
		t.Fatal("unexpected match")
	}
}

func TestExplicitEmptyListOverridesDefault(t *testing.T) {
	t.Parallel()

	got, err := Parse([]byte("plugins: []\nrequired_labels: []\n"))
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if len(got.Plugins) != 0 {
		t.Fatalf("plugins: %v", got.Plugins)
	}
	if len(got.RequiredLabels) != 0 {
		t.Fatalf("required_labels: %v", got.RequiredLabels)
	}
}

func TestParsePolicyConfig(t *testing.T) {
	t.Parallel()

	in := []byte(`
policy:
  enforce: false
  repositories:
    - github+release://carabiner-dev/demo
    - jsonl:attestations.jsonl
  policies:
    - id: slsa-provenance
      version: 2
      location:
        uri: git+https://github.com/org/policies@main#slsa.json
    - id: sbom-present
      location:
        uri: https://example.com/policies/sbom.json
        digest:
          sha256: abc123
`)
	got, err := Parse(in)
	if err != nil {
		t.Fatalf("Parse err: %v", err)
	}

	if got.IsPolicyEnforce() {
		t.Fatal("IsPolicyEnforce: want false")
	}
	if want := []string{"github+release://carabiner-dev/demo", "jsonl:attestations.jsonl"}; !reflect.DeepEqual(got.Policy.Repositories, want) {
		t.Fatalf("repositories: got %v want %v", got.Policy.Repositories, want)
	}
	if len(got.Policy.Policies) != 2 {
		t.Fatalf("policies: got %d want 2", len(got.Policy.Policies))
	}

	first := got.Policy.Policies[0]
	if first.GetId() != "slsa-provenance" {
		t.Fatalf("first id: %q", first.GetId())
	}
	if first.GetVersion() != 2 {
		t.Fatalf("first version: %d", first.GetVersion())
	}
	if first.GetLocation().GetUri() != "git+https://github.com/org/policies@main#slsa.json" {
		t.Fatalf("first uri: %q", first.GetLocation().GetUri())
	}

	second := got.Policy.Policies[1]
	if got := second.GetLocation().GetDigest()["sha256"]; got != "abc123" {
		t.Fatalf("second digest: %q", got)
	}
}

func TestPolicyEnforceDefaultsTrue(t *testing.T) {
	t.Parallel()

	got, err := Parse([]byte("policy:\n  policies:\n    - id: p\n      location:\n        uri: file.json\n"))
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if !got.IsPolicyEnforce() {
		t.Fatal("IsPolicyEnforce: want true by default")
	}
}

func TestPolicyValidation(t *testing.T) {
	t.Parallel()

	for name, in := range map[string]string{
		"missing id":  "policy:\n  policies:\n    - location:\n        uri: file.json\n",
		"missing uri": "policy:\n  policies:\n    - id: p\n      location: {}\n",
		"duplicate id": "policy:\n  policies:\n    - id: p\n      location:\n        uri: a.json\n" +
			"    - id: p\n      location:\n        uri: b.json\n",
		"empty repo": "policy:\n  repositories: [\"\"]\n",
	} {
		if _, err := Parse([]byte(in)); err == nil {
			t.Fatalf("%s: expected validation error", name)
		}
	}
}

func TestPolicyInDefaultPlugins(t *testing.T) {
	t.Parallel()

	if !Default().HasPlugin("policy") {
		t.Fatal("policy should be in the default plugin set")
	}
}
