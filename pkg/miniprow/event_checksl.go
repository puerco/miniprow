// SPDX-FileCopyrightText: Copyright 2025 Carabiner Systems, Inc
// SPDX-License-Identifier: Apache-2.0

package miniprow

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/google/go-github/v84/github"

	"github.com/carabiner-dev/miniprow/pkg/plugins"
)

// handleCheckSuiteEvent processes check suite events
func (a *App) handleCheckSuiteEvent(body []byte, w http.ResponseWriter, r *http.Request) {
	payload := &github.CheckSuiteEvent{}
	if err := json.Unmarshal(body, payload); err != nil {
		a.Log(r.Context(), "Error parsing check suite payload: %v", err)
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}

	a.Log(r.Context(), "Received check suite event: action=%s, suite_id=%d, status=%s, repo=%s",
		payload.GetAction(), payload.GetCheckSuite().GetID(), payload.GetCheckSuite().GetStatus(), payload.GetRepo().GetFullName())

	a.dispatch(r.Context(), plugins.EventCheckSuite, body)

	// TODO: Implement your check suite logic here
	// Available actions include: completed, requested, rerequested

	switch payload.GetAction() {
	case ActionCompleted:
		a.handleCheckSuiteCompleted(r.Context(), payload)
	case ActionRequested:
		a.handleCheckSuiteRequested(r.Context(), payload)
	case ActionRerequested:
		a.handleCheckSuiteRerequested(r.Context(), payload)
	default:
		a.Log(r.Context(), "Unhandled check suite action: %s", payload.GetAction())
	}

	w.WriteHeader(http.StatusOK)
}

// handleCheckRunEvent processes check run events
func (a *App) handleCheckRunEvent(body []byte, w http.ResponseWriter, r *http.Request) {
	payload := &github.CheckRunEvent{}
	if err := json.Unmarshal(body, payload); err != nil {
		a.Log(r.Context(), "Error parsing check run payload: %v", err)
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}

	a.Log(r.Context(), "Received check run event: action=%s, run_id=%d, name=%s, status=%s, repo=%s",
		payload.GetAction(), payload.GetCheckRun().GetID(), payload.GetCheckRun().GetName(),
		payload.GetCheckRun().GetStatus(), payload.GetRepo().GetFullName(),
	)

	a.dispatch(r.Context(), plugins.EventCheckRun, body)

	// TODO: Implement your check run logic here
	// Available actions include: created, completed, requested_action, rerequested

	switch payload.GetAction() {
	case ActionCreated:
		a.handleCheckRunCreated(r.Context(), payload)
	case ActionCompleted:
		a.handleCheckRunCompleted(r.Context(), payload)
	case ActionRequestedAction:
		a.handleCheckRunRequestedAction(r.Context(), payload)
	case ActionRerequested:
		a.handleCheckRunRerequested(r.Context(), payload)
	default:
		a.Log(r.Context(), "Unhandled check run action: %s", payload.GetAction())
	}

	w.WriteHeader(http.StatusOK)
}

// Check suite event handlers - implement your logic here
func (a *App) handleCheckSuiteCompleted(ctx context.Context, payload *github.CheckSuiteEvent) {
	a.Log(ctx, "Handle check suite completed - suite_id=%d, conclusion=%s, repo=%s",
		payload.GetCheckSuite().GetID(), payload.GetCheckSuite().GetConclusion(), payload.GetRepo().GetFullName())

	for _, pr := range payload.GetCheckSuite().PullRequests {
		a.Log(ctx, "checking PR %s/%s#%d", pr.GetHead().GetRepo().GetOwner(), pr.GetHead().GetRepo().GetName(), pr.GetNumber())
		if err := a.CheckPullRequest(ctx, payload.GetInstallation().GetID(), payload.GetRepo(), pr); err != nil {
			a.Log(ctx, "Error: %v", err)
		}
	}
}

func (a *App) handleCheckSuiteRequested(ctx context.Context, payload *github.CheckSuiteEvent) {
	a.Log(ctx, "TODO: Handle check suite requested - suite_id=%d, head_sha=%s, repo=%s",
		payload.GetCheckSuite().GetID(), payload.GetCheckSuite().GetHeadSHA(), payload.GetRepo().GetFullName())

	// Implement
}

func (a *App) handleCheckSuiteRerequested(ctx context.Context, payload *github.CheckSuiteEvent) {
	a.Log(ctx, "TODO: Handle check suite rerequested - suite_id=%d, head_sha=%s, repo=%s",
		payload.GetCheckSuite().GetID(), payload.GetCheckSuite().GetHeadSHA(), payload.GetRepo().GetFullName())

	// Implement
}

// Check run event handlers - implement your logic here
func (a *App) handleCheckRunCreated(ctx context.Context, payload *github.CheckRunEvent) {
	a.Log(ctx, "TODO: Handle check run created - run_id=%d, name=%s, repo=%s",
		payload.GetCheckRun().GetID(), payload.GetCheckRun().GetName(), payload.GetRepo().GetFullName())

	// Implement
}

func (a *App) handleCheckRunCompleted(ctx context.Context, payload *github.CheckRunEvent) {
	a.Log(ctx, "TODO: Handle check run completed - run_id=%d, name=%s, conclusion=%s, repo=%s",
		payload.GetCheckRun().GetID(), payload.GetCheckRun().GetName(), payload.GetCheckRun().GetConclusion(), payload.GetRepo().GetFullName())

	// Implement
}

func (a *App) handleCheckRunRequestedAction(ctx context.Context, payload *github.CheckRunEvent) {
	a.Log(ctx, "TODO: Handle check run requested action - run_id=%d, name=%s, repo=%s",
		payload.GetCheckRun().GetID(), payload.GetCheckRun().GetName(), payload.GetRepo().GetFullName())

	// Implement
}

func (a *App) handleCheckRunRerequested(ctx context.Context, payload *github.CheckRunEvent) {
	a.Log(ctx, "TODO: Handle check run rerequested - run_id=%d, name=%s, repo=%s",
		payload.GetCheckRun().GetID(), payload.GetCheckRun().GetName(), payload.GetRepo().GetFullName())

	// Implement
}
