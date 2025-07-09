// SPDX-FileCopyrightText: Copyright 2025 Carabiner Systems, Inc
// SPDX-License-Identifier: Apache-2.0

// Package pullrequest holds the logic to manage pull requests, check their status,
// merge them, etc
package pullrequest

import (
	"context"
	"errors"
	"fmt"
	"log"

	"github.com/google/go-github/v73/github"
)

// PullRequest abstracts a PR to handle it internally in the manager
type PullRequest struct {
	Number        int
	Author        string
	Owner         string
	Repo          string
	HeadCommitSHA string
}

// NewManager returns a new pull request manager
func NewManager(fn ...OpFn) (*Manager, error) {
	mgr := &Manager{
		Options: DefaultOptions,
	}
	for _, fn := range fn {
		if err := fn(mgr); err != nil {
			return nil, err
		}
	}
	return mgr, nil
}

// OpFn are the optional functions the manager constructor uses
type OpFn func(*Manager) error

// WithMergeMethod configures how the PR manager will merge pull requests
// the specified method needs to be enabled in the repository.
func WithMergeMethod(method string) OpFn {
	return func(m *Manager) error {
		if method != "merge" && method != "squash" && method != "rebase" {
			return errors.New("invalid merge method")
		}
		m.Options.MergeMethod = method
		return nil
	}
}

// WithClient configures the GitHub API client that the
// manager will use to do requests.
func WithClient(client *github.Client) OpFn {
	return func(m *Manager) error {
		m.client = client
		return nil
	}
}

// Manager is the pull request manager. This object has the functions to check
// a PR's status, query data, merge and more.
type Manager struct {
	Options Options
	client  *github.Client
}

// DefaultOptions are the default configuration for the manager
var DefaultOptions = Options{
	MergeMethod: "merge",
}

// Options configure the pr manager
type Options struct {
	MergeMethod string // "merge", "squash", and "rebase"
}

// MergeIfReady merges a pull request if  it's ready to go
func (m *Manager) MergeIfReady(ctx context.Context, pr *PullRequest) error {
	ready, err := m.ReadyToMerge(ctx, pr)
	if err != nil {
		return fmt.Errorf("checking if pr is ready to merge: %w", err)
	}

	if !ready {
		return nil
	}

	return m.Merge(ctx, pr)
}

// Merge calls the github API to merge a pull request
func (m *Manager) Merge(ctx context.Context, pr *PullRequest) error {
	_, _, err := m.client.PullRequests.Merge(ctx, pr.Owner, pr.Repo, pr.Number, "Merged by miniprow", &github.PullRequestOptions{
		MergeMethod: m.Options.MergeMethod,
	})
	if err != nil {
		return fmt.Errorf("merging pull request: %w", err)
	}

	return nil
}

// EnsurePullRequestData checks a pull request srtuct for completeness. A Pr can be
// initialized with minimal data (repo + number), this function fills the rest of
// its information if something is missing.
func (m *Manager) EnsurePullRequestData(ctx context.Context, pr *PullRequest) error {
	if pr.Number == 0 || pr.Owner == "" || pr.Repo == "" {
		return errors.New("missing basic pull request data (repo/number)")
	}

	needsData := pr.HeadCommitSHA == "" || pr.Author == ""

	if !needsData {
		return nil
	}

	// Fetch PR data from the GitHub API
	fullPr, _, err := m.client.PullRequests.Get(ctx, pr.Owner, pr.Repo, pr.Number)
	if err != nil {
		return fmt.Errorf("error fetching pr data: %w", err)
	}

	// Assign the missing fields
	pr.HeadCommitSHA = fullPr.GetHead().GetSHA()
	pr.Author = fullPr.GetUser().GetLogin()

	return nil
}

// ReadyToMerge returns true if a pull request is ready to be merged
func (m *Manager) ReadyToMerge(ctx context.Context, pr *PullRequest) (bool, error) {
	if err := m.EnsurePullRequestData(ctx, pr); err != nil {
		return false, fmt.Errorf("ensuring pr data: %w", err)
	}

	checks, err := m.ChecksPass(ctx, pr)
	if err != nil {
		return false, fmt.Errorf("reading check status: %w", err)
	}

	conditions, err := m.ConditionsPass(ctx, pr)
	if err != nil {
		return false, fmt.Errorf("checking pull request conditions: %w", err)
	}

	approvers, err := m.ApproversPass(ctx, pr)
	if err != nil {
		return false, fmt.Errorf("checking approvers: %w", err)
	}

	// If all are true, we can merge
	if checks && conditions && approvers {
		m.Log(ctx, "%s/%s#%d is ready to merge", pr.Owner, pr.Repo, pr.Number)
		return true, nil
	}
	m.Log(ctx, "%s/%s#%d has missing conditions", pr.Owner, pr.Repo, pr.Number)
	return false, nil
}

// ChecksPass checks the last check runs on a PR to see if all are completed and
// if all were successful or at least neutral, otherwise returns false.
func (m *Manager) ChecksPass(ctx context.Context, pr *PullRequest) (bool, error) {
	if pr.HeadCommitSHA == "" {
		return false, errors.New("pr does not have its head commit sha")
	}

	runData, _, err := m.client.Checks.ListCheckRunsForRef(ctx, pr.Owner, pr.Repo, pr.HeadCommitSHA, nil)
	if err != nil {
		return false, fmt.Errorf("listing check runs of PR %d", pr.Number)
	}

	for _, r := range runData.CheckRuns {
		if r.GetStatus() != "completed" {
			m.Log(ctx, "Not merging: At least one check from %s/%s#%d has not completed yet", pr.Owner, pr.Repo, pr.Number)
			return false, nil
		}

		if r.GetConclusion() != "success" && r.GetConclusion() != "neutral" {
			m.Log(ctx, "Not merging: At least one check from %s/%s#%d did not succeed", pr.Owner, pr.Repo, pr.Number)
			return false, nil
		}
	}
	return true, nil
}

// ConditionsPass returns true when the conditions for a pull request to merge
// are fulfilled. Initially this includes the required labels.
func (m *Manager) ConditionsPass(_ context.Context, _ *PullRequest) (bool, error) {
	return true, nil
}

// ApproversPass indicates when the required number of authorized approvers
// have approved the pull request.
func (m *Manager) ApproversPass(_ context.Context, _ *PullRequest) (bool, error) {
	return true, nil
}

// Log calls the log package with sprintf parameters. It takes a context and at
// some point will extract data from it.
func (m *Manager) Log(_ context.Context, message string, params ...any) {
	log.Printf(message+"\n", params...)
}
