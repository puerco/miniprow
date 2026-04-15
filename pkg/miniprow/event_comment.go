// SPDX-FileCopyrightText: Copyright 2025 Carabiner Systems, Inc
// SPDX-License-Identifier: Apache-2.0

package miniprow

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/google/go-github/v73/github"

	"github.com/carabiner-dev/miniprow/pkg/plugins"
)

// handleCommentEvent processes issue comment events (includes PR comments)
func (a *App) handleCommentEvent(body []byte, w http.ResponseWriter, r *http.Request) {
	payload := &github.IssueCommentEvent{}
	if err := json.Unmarshal(body, payload); err != nil {
		a.Log(r.Context(), "Error parsing issue comment payload: %v", err)
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}

	// Check if this is a pull request comment
	if !payload.GetIssue().IsPullRequest() {
		a.Log(r.Context(), "Ignoring issue comment (not a pull request)")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("Issue comments are not handled")) //nolint:errcheck,gosec
		return
	}
	a.Log(r.Context(), "Received pull request comment event: action=%s, pr=%d, repo=%s, user=%s",
		payload.GetAction(), payload.GetIssue().GetNumber(), payload.GetRepo().GetFullName(), payload.GetComment().GetUser().GetLogin())

	a.dispatch(r.Context(), plugins.EventIssueComment, body)

	switch payload.GetAction() {
	case ActionCreated:
		a.handlePullRequestCommentCreated(r.Context(), payload)
	case ActionEdited:
		a.handlePullRequestCommentEdited(r.Context(), payload)
	case ActionDeleted:
		a.handlePullRequestCommentDeleted(r.Context(), payload)
	default:
		a.Log(r.Context(), "Unhandled comment action: %s", payload.GetAction())
	}

	w.WriteHeader(http.StatusOK)
}

// Pull request comment event handlers - implement your logic here
func (a *App) handlePullRequestCommentCreated(ctx context.Context, payload *github.IssueCommentEvent) {
	a.Log(ctx, "TODO: Handle pull request comment created - PR #%d in %s by %s",
		payload.GetIssue().GetNumber(), payload.GetRepo().GetFullName(), payload.GetComment().GetUser().GetLogin())

	// Implement
}

func (a *App) handlePullRequestCommentEdited(ctx context.Context, payload *github.IssueCommentEvent) {
	a.Log(ctx, "TODO: Handle pull request comment edited - PR #%d in %s by %s",
		payload.GetIssue().GetNumber(), payload.GetRepo().GetFullName(), payload.GetComment().GetUser().GetLogin())
	// Add your logic here
}

func (a *App) handlePullRequestCommentDeleted(ctx context.Context, payload *github.IssueCommentEvent) {
	a.Log(ctx, "TODO: Handle pull request comment deleted - PR #%d in %s",
		payload.GetIssue().GetNumber(), payload.GetRepo().GetFullName())
	// Add your logic here
}
