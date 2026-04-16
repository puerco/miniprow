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

// handlePullRequestEvent processes pull request events
func (a *App) handlePullRequestEvent(body []byte, w http.ResponseWriter, r *http.Request) {
	payload := &github.PullRequestEvent{}
	if err := json.Unmarshal(body, payload); err != nil {
		a.Log(r.Context(), "Error parsing pull request payload: %v", err)
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}

	a.Log(r.Context(), "Received pull request event: action=%s, pr=%d, repo=%s",
		payload.GetAction(), payload.GetNumber(), payload.GetRepo().GetFullName())

	a.dispatch(r.Context(), plugins.EventPullRequest, body)

	switch payload.GetAction() {
	case ActionOpened:
		a.handlePullRequestOpened(r.Context(), payload)
	case ActionClosed:
		a.handlePullRequestClosed(r.Context(), payload)
	case ActionSynchronize:
		a.handlePullRequestSynchronize(r.Context(), payload)
	case ActionReopened:
		a.handlePullRequestReopened(r.Context(), payload)
	default:
		a.Log(r.Context(), "Unhandled pull request action: %s", payload.GetAction())
	}

	w.WriteHeader(http.StatusOK)
}

// Pull request event handlers - implement your logic here
func (a *App) handlePullRequestOpened(ctx context.Context, payload *github.PullRequestEvent) {
	a.Log(ctx, "TODO: Handle pull request opened - PR #%d in %s", payload.GetNumber(), payload.GetRepo().GetFullName())

	// Implement
}

func (a *App) handlePullRequestClosed(ctx context.Context, payload *github.PullRequestEvent) {
	a.Log(ctx, "TODO: Handle pull request closed - PR #%d in %s", payload.GetNumber(), payload.GetRepo().GetFullName())

	// Implement
}

func (a *App) handlePullRequestSynchronize(ctx context.Context, payload *github.PullRequestEvent) {
	a.Log(ctx, "TODO: Handle pull request synchronize - PR #%d in %s", payload.GetNumber(), payload.GetRepo().GetFullName())

	// Implement
}

func (a *App) handlePullRequestReopened(ctx context.Context, payload *github.PullRequestEvent) {
	a.Log(ctx, "TODO: Handle pull request reopened - PR #%d in %s", payload.GetNumber(), payload.GetRepo().GetFullName())

	// Implement
}
