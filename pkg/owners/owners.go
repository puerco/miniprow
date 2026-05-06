// SPDX-FileCopyrightText: Copyright 2025 Carabiner Systems, Inc
// SPDX-License-Identifier: Apache-2.0

// Package owners parses Kubernetes-style OWNERS and OWNERS_ALIASES
// files and resolves approvers/reviewers for paths in a repository.
// See https://www.kubernetes.dev/docs/guide/owners/ for the format.
//
// The package is pure: callers fetch file bytes from GitHub (always on
// the repository's main branch) and hand a Tree to NewTree. No network
// calls happen here.
package owners

import (
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"

	"sigs.k8s.io/yaml"
)

// Role identifies the authority level of a user over a path.
type Role int

const (
	// RoleNone means the user has no listed authority.
	RoleNone Role = iota
	// RoleReviewer means the user is listed as a reviewer.
	RoleReviewer
	// RoleApprover means the user is listed as an approver.
	RoleApprover
)

// String returns the role name.
func (r Role) String() string {
	switch r {
	case RoleReviewer:
		return "reviewer"
	case RoleApprover:
		return "approver"
	case RoleNone:
		return "none"
	default:
		return "none"
	}
}

// IsApproverOrAdmin returns true if the user is an approver for all
// paths in the OWNERS tree, OR if isAdmin is true (indicating the
// caller has already verified the user is a repo admin and the config
// treats admins as approvers).
func IsApproverOrAdmin(tree *Tree, user string, paths []string, isAdmin bool) bool {
	if isAdmin {
		return true
	}
	approvers := tree.ApproversForPaths(paths)
	for _, a := range approvers {
		if strings.EqualFold(a, user) {
			return true
		}
	}
	return false
}

// IsReviewerOrAdmin returns true if the user has any OWNERS role
// (reviewer or approver) for any of the paths, OR if isAdmin is true.
func IsReviewerOrAdmin(tree *Tree, user string, paths []string, isAdmin bool) bool {
	if isAdmin {
		return true
	}
	for _, path := range paths {
		if tree.RoleFor(user, path) != RoleNone {
			return true
		}
	}
	return false
}

// File is the on-disk representation of a single OWNERS file.
// Only the fields miniprow currently uses are modelled.
type File struct {
	Approvers []string `json:"approvers,omitempty"`
	Reviewers []string `json:"reviewers,omitempty"`
	// Options controls inheritance behaviour.
	Options FileOptions `json:"options,omitzero"`
}

// FileOptions are the OWNERS option toggles miniprow honours.
type FileOptions struct {
	// NoParentOwners, when true, stops inheritance from parent OWNERS
	// files for this directory and below.
	NoParentOwners bool `json:"no_parent_owners,omitempty"`
}

// AliasFile is the on-disk representation of an OWNERS_ALIASES file.
type AliasFile struct {
	Aliases map[string][]string `json:"aliases,omitempty"`
}

// ParseFile decodes an OWNERS file. An empty payload yields an empty
// File with no error (equivalent to a missing file).
func ParseFile(data []byte) (*File, error) {
	f := &File{}
	if len(data) == 0 {
		return f, nil
	}
	if err := yaml.Unmarshal(data, f); err != nil {
		return nil, fmt.Errorf("parsing OWNERS: %w", err)
	}
	return f, nil
}

// ParseAliases decodes an OWNERS_ALIASES file. Empty payload is OK.
func ParseAliases(data []byte) (*AliasFile, error) {
	a := &AliasFile{Aliases: map[string][]string{}}
	if len(data) == 0 {
		return a, nil
	}
	if err := yaml.Unmarshal(data, a); err != nil {
		return nil, fmt.Errorf("parsing OWNERS_ALIASES: %w", err)
	}
	if a.Aliases == nil {
		a.Aliases = map[string][]string{}
	}
	return a, nil
}

// Tree holds every OWNERS file discovered in a repository plus the
// repository-wide aliases.
type Tree struct {
	// Files maps a directory path (forward-slash, relative to repo
	// root, "" = root) to the parsed OWNERS file at that directory.
	files   map[string]*File
	aliases *AliasFile
}

// NewTree builds a resolver from pre-parsed OWNERS files and an
// optional alias file. Directory keys must be relative to the repo
// root, use forward slashes, have no leading slash, and use "" for the
// repo root. A nil aliases argument is treated as empty.
func NewTree(files map[string]*File, aliases *AliasFile) (*Tree, error) {
	if files == nil {
		return nil, errors.New("files map is nil")
	}
	if aliases == nil {
		aliases = &AliasFile{Aliases: map[string][]string{}}
	}
	cleaned := make(map[string]*File, len(files))
	for dir, f := range files {
		if f == nil {
			return nil, fmt.Errorf("nil OWNERS file for %q", dir)
		}
		cleaned[cleanDir(dir)] = f
	}
	return &Tree{files: cleaned, aliases: aliases}, nil
}

// Approvers returns the expanded set of approvers for a file path,
// walking up the tree from the file's directory and stopping when a
// no_parent_owners option is encountered.
func (t *Tree) Approvers(filePath string) []string {
	return t.collect(filePath, RoleApprover)
}

// Reviewers returns the expanded set of reviewers for a file path. The
// reviewer set includes approvers from the same scope (an approver is
// implicitly also authorised to LGTM).
func (t *Tree) Reviewers(filePath string) []string {
	seen := map[string]struct{}{}
	for _, u := range t.collect(filePath, RoleReviewer) {
		seen[u] = struct{}{}
	}
	for _, u := range t.collect(filePath, RoleApprover) {
		seen[u] = struct{}{}
	}
	out := make([]string, 0, len(seen))
	for u := range seen {
		out = append(out, u)
	}
	return sortedLower(out)
}

// RoleFor returns the strongest Role user has over filePath across the
// whole tree (walked to the root, honouring no_parent_owners). User
// names are compared case-insensitively.
func (t *Tree) RoleFor(user, filePath string) Role {
	user = strings.ToLower(strings.TrimSpace(user))
	if user == "" {
		return RoleNone
	}
	if slices.Contains(t.Approvers(filePath), user) {
		return RoleApprover
	}
	if slices.Contains(t.Reviewers(filePath), user) {
		return RoleReviewer
	}
	return RoleNone
}

// ApproversForPaths returns the intersection of approvers across every
// file in paths — i.e. the users who can approve *all* of them. An
// empty input returns nil.
func (t *Tree) ApproversForPaths(paths []string) []string {
	return t.intersect(paths, RoleApprover)
}

// ReviewersForPaths returns the intersection of reviewers (union with
// approvers per path) across every file in paths.
func (t *Tree) ReviewersForPaths(paths []string) []string {
	if len(paths) == 0 {
		return nil
	}
	var acc map[string]struct{}
	for i, p := range paths {
		set := map[string]struct{}{}
		for _, u := range t.Reviewers(p) {
			set[u] = struct{}{}
		}
		if i == 0 {
			acc = set
			continue
		}
		for u := range acc {
			if _, ok := set[u]; !ok {
				delete(acc, u)
			}
		}
	}
	out := make([]string, 0, len(acc))
	for u := range acc {
		out = append(out, u)
	}
	return sortedLower(out)
}

func (t *Tree) intersect(paths []string, role Role) []string {
	if len(paths) == 0 {
		return nil
	}
	var acc map[string]struct{}
	for i, p := range paths {
		set := map[string]struct{}{}
		for _, u := range t.collect(p, role) {
			set[u] = struct{}{}
		}
		if i == 0 {
			acc = set
			continue
		}
		for u := range acc {
			if _, ok := set[u]; !ok {
				delete(acc, u)
			}
		}
	}
	out := make([]string, 0, len(acc))
	for u := range acc {
		out = append(out, u)
	}
	return sortedLower(out)
}

// collect walks from the file's directory up to the root, expanding
// aliases and lower-casing names. It stops walking upwards at the
// first directory whose OWNERS file has no_parent_owners: true.
func (t *Tree) collect(filePath string, role Role) []string {
	dir := cleanDir(path.Dir(filePath))
	seen := map[string]struct{}{}

	for {
		if f, ok := t.files[dir]; ok {
			for _, name := range pickNames(f, role) {
				for _, expanded := range t.expandAlias(name) {
					seen[strings.ToLower(expanded)] = struct{}{}
				}
			}
			if f.Options.NoParentOwners {
				break
			}
		}
		if dir == "" {
			break
		}
		dir = cleanDir(path.Dir(dir))
		if dir == "." {
			dir = ""
		}
	}

	out := make([]string, 0, len(seen))
	for u := range seen {
		out = append(out, u)
	}
	return sortedLower(out)
}

func pickNames(f *File, role Role) []string {
	switch role {
	case RoleApprover:
		return f.Approvers
	case RoleReviewer:
		return f.Reviewers
	case RoleNone:
		return nil
	default:
		return nil
	}
}

func (t *Tree) expandAlias(name string) []string {
	key := strings.ToLower(strings.TrimSpace(name))
	if key == "" {
		return nil
	}
	// Alias lookup is case-insensitive on the key.
	for k, members := range t.aliases.Aliases {
		if strings.EqualFold(k, key) {
			out := make([]string, 0, len(members))
			for _, m := range members {
				m = strings.TrimSpace(m)
				if m != "" {
					out = append(out, m)
				}
			}
			return out
		}
	}
	return []string{name}
}

// cleanDir normalises a directory key: no leading "./" or slash, "" for
// the repo root, forward slashes only.
func cleanDir(d string) string {
	d = strings.TrimSpace(d)
	d = strings.ReplaceAll(d, "\\", "/")
	d = strings.TrimPrefix(d, "./")
	d = strings.Trim(d, "/")
	if d == "." {
		return ""
	}
	return d
}

func sortedLower(in []string) []string {
	out := make([]string, 0, len(in))
	seen := map[string]struct{}{}
	for _, s := range in {
		s = strings.ToLower(strings.TrimSpace(s))
		if s == "" {
			continue
		}
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	slices.Sort(out)
	return out
}
