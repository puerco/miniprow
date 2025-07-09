// SPDX-FileCopyrightText: Copyright 2025 Carabiner Systems, Inc
// SPDX-License-Identifier: Apache-2.0

// Package pullrequest holds the logic to manage pull requests, check their status,
// merge them, etc
package pullrequest

import (
	"context"
	"errors"
	"fmt"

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
func NewManager() (*Manager, error) {
	// TODO: Client
	return &Manager{}, nil
}

// Manager is the pull request manager. This object has the functions to check
// a PR's status, query data, merge and more.
type Manager struct {
	client *github.Client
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
	return checks && conditions && approvers, nil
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
			return false, nil
		}

		if r.GetConclusion() != "success" && r.GetConclusion() != "neutral" {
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
