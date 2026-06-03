// SPDX-FileCopyrightText: Copyright 2025 Carabiner Systems, Inc
// SPDX-License-Identifier: Apache-2.0

package owners

import (
	"reflect"
	"testing"
)

const (
	userAlice = "alice"
	userBob   = "bob"
	fileX     = "pkg/x.go"
	pathAB    = "a/b"
)

func mustParseFile(t *testing.T, data string) *File {
	t.Helper()
	f, err := ParseFile([]byte(data))
	if err != nil {
		t.Fatalf("ParseFile: %v", err)
	}
	return f
}

func mustParseAliases(t *testing.T, data string) *AliasFile {
	t.Helper()
	a, err := ParseAliases([]byte(data))
	if err != nil {
		t.Fatalf("ParseAliases: %v", err)
	}
	return a
}

func TestParseFile(t *testing.T) {
	t.Parallel()
	f := mustParseFile(t, `
approvers:
  - Alice
  - bob
reviewers:
  - Carol
options:
  no_parent_owners: true
`)
	if !reflect.DeepEqual(f.Approvers, []string{"Alice", userBob}) {
		t.Fatalf("approvers: %#v", f.Approvers)
	}
	if !reflect.DeepEqual(f.Reviewers, []string{"Carol"}) {
		t.Fatalf("reviewers: %#v", f.Reviewers)
	}
	if !f.Options.NoParentOwners {
		t.Fatalf("no_parent_owners not set")
	}
}

func TestParseAliases(t *testing.T) {
	t.Parallel()
	a := mustParseAliases(t, `
aliases:
  team-a:
    - alice
    - bob
`)
	if !reflect.DeepEqual(a.Aliases["team-a"], []string{userAlice, userBob}) {
		t.Fatalf("aliases: %#v", a.Aliases)
	}
}

func TestTreeInheritance(t *testing.T) {
	t.Parallel()
	tree, err := NewTree(map[string]*File{
		"":         mustParseFile(t, "approvers: [root-app]\nreviewers: [root-rev]\n"),
		"pkg":      mustParseFile(t, "approvers: [pkg-app]\n"),
		"pkg/sub":  mustParseFile(t, "reviewers: [sub-rev]\n"),
		"isolated": mustParseFile(t, "approvers: [iso-app]\noptions:\n  no_parent_owners: true\n"),
	}, nil)
	if err != nil {
		t.Fatal(err)
	}

	got := tree.Approvers("pkg/sub/file.go")
	want := []string{"pkg-app", "root-app"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("approvers: got=%v want=%v", got, want)
	}

	// Reviewers include approvers at same scope.
	gotR := tree.Reviewers("pkg/sub/file.go")
	wantR := []string{"pkg-app", "root-app", "root-rev", "sub-rev"}
	if !reflect.DeepEqual(gotR, wantR) {
		t.Fatalf("reviewers: got=%v want=%v", gotR, wantR)
	}

	// no_parent_owners isolates.
	gotI := tree.Approvers("isolated/foo.go")
	wantI := []string{"iso-app"}
	if !reflect.DeepEqual(gotI, wantI) {
		t.Fatalf("isolated approvers: got=%v want=%v", gotI, wantI)
	}
}

func TestTreeAliases(t *testing.T) {
	t.Parallel()
	tree, err := NewTree(map[string]*File{
		"": mustParseFile(t, "approvers: [team-a, charlie]\n"),
	}, mustParseAliases(t, "aliases:\n  team-a: [alice, BOB]\n"))
	if err != nil {
		t.Fatal(err)
	}
	got := tree.Approvers("x.go")
	want := []string{userAlice, userBob, "charlie"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got=%v want=%v", got, want)
	}
}

func TestRoleFor(t *testing.T) {
	t.Parallel()
	tree, err := NewTree(map[string]*File{
		"":    mustParseFile(t, "approvers: [Alice]\n"),
		"pkg": mustParseFile(t, "reviewers: [Bob]\n"),
	}, nil)
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		user, path string
		want       Role
	}{
		{userAlice, fileX, RoleApprover},
		{"ALICE", fileX, RoleApprover},
		{userBob, fileX, RoleReviewer},
		{userBob, "x.go", RoleNone},
		{"mallory", fileX, RoleNone},
		{"", fileX, RoleNone},
	} {
		if got := tree.RoleFor(tc.user, tc.path); got != tc.want {
			t.Errorf("RoleFor(%q, %q)=%v want %v", tc.user, tc.path, got, tc.want)
		}
	}
}

func TestApproversForPaths(t *testing.T) {
	t.Parallel()
	tree, err := NewTree(map[string]*File{
		"":    mustParseFile(t, "approvers: [root]\n"),
		"a":   mustParseFile(t, "approvers: [a-only]\n"),
		"b":   mustParseFile(t, "approvers: [b-only]\n"),
		"a/x": mustParseFile(t, "approvers: [nested]\noptions:\n  no_parent_owners: true\n"),
	}, nil)
	if err != nil {
		t.Fatal(err)
	}

	// intersection across a/file and b/file: only root
	got := tree.ApproversForPaths([]string{"a/file", "b/file"})
	if !reflect.DeepEqual(got, []string{"root"}) {
		t.Fatalf("got=%v", got)
	}

	// a/x/file isolated — no overlap with b/file
	got = tree.ApproversForPaths([]string{"a/x/file", "b/file"})
	if len(got) != 0 {
		t.Fatalf("expected empty, got=%v", got)
	}

	// empty input
	if tree.ApproversForPaths(nil) != nil {
		t.Fatal("expected nil")
	}
}

func TestCleanDir(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"":       "",
		".":      "",
		"./":     "",
		"/":      "",
		"/a/b/":  pathAB,
		"a\\b":   pathAB,
		"./a/b":  pathAB,
		"a/b/./": "a/b/.",
	} {
		if got := cleanDir(in); got != want {
			t.Errorf("cleanDir(%q)=%q want %q", in, got, want)
		}
	}
}

func TestNewTreeNilFiles(t *testing.T) {
	t.Parallel()
	if _, err := NewTree(nil, nil); err == nil {
		t.Fatal("expected error")
	}
}

func TestParseEmpty(t *testing.T) {
	t.Parallel()
	f, err := ParseFile(nil)
	if err != nil || f == nil {
		t.Fatalf("ParseFile(nil): %v %v", f, err)
	}
	a, err := ParseAliases(nil)
	if err != nil || a == nil || a.Aliases == nil {
		t.Fatalf("ParseAliases(nil): %#v %v", a, err)
	}
}
