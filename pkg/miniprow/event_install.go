// SPDX-FileCopyrightText: Copyright 2025 Carabiner Systems, Inc
// SPDX-License-Identifier: Apache-2.0

package miniprow

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/google/go-github/v73/github"
)

// handleInstallationEvent processes installation events
func (a *App) handleInstallationEvent(body []byte, w http.ResponseWriter, r *http.Request) {
	payload := &github.InstallationEvent{}
	if err := json.Unmarshal(body, payload); err != nil {
		a.Log(r.Context(), "Error parsing installation payload: %v", err)
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}

	a.Log(r.Context(), "Received installation event: action=%s, installation_id=%d, account=%s (%s)",
		payload.GetAction(), payload.GetInstallation().GetID(),
		payload.GetInstallation().GetAccount().GetLogin(), payload.GetInstallation().GetAccount().GetType(),
	)

	switch payload.GetAction() {
	case ActionCreated:
		a.handleInstallationCreated(r.Context(), payload)
	case ActionDeleted:
		a.handleInstallationDeleted(r.Context(), payload)
	case ActionSuspend:
		a.handleInstallationSuspended(r.Context(), payload)
	case ActionUnsuspend:
		a.handleInstallationUnsuspended(r.Context(), payload)
	case ActionNewPermissionsAccepted:
		a.handleInstallationNewPermissionsAccepted(r.Context(), payload)
	default:
		a.Log(r.Context(), "Unhandled installation action: %s", payload.GetAction())
	}

	w.WriteHeader(http.StatusOK)
}

// handleInstallationRepositoriesEvent processes installation repositories events
func (a *App) handleInstallationRepositoriesEvent(body []byte, w http.ResponseWriter, r *http.Request) {
	payload := &github.InstallationRepositoriesEvent{}
	if err := json.Unmarshal(body, payload); err != nil {
		a.Log(r.Context(), "Error parsing installation repositories payload: %v", err)
		http.Error(w, "Bad request", http.StatusBadRequest)
		return
	}

	a.Log(r.Context(), "Received installation repositories event: action=%s, installation_id=%d, added=%d, removed=%d",
		payload.GetAction(), payload.GetInstallation().GetID(), len(payload.RepositoriesAdded), len(payload.RepositoriesRemoved))

	// TODO: Implement your installation repositories logic here
	// Available actions include: added, removed

	switch payload.GetAction() {
	case "added":
		a.handleInstallationRepositoriesAdded(r.Context(), payload)
	case "removed":
		a.handleInstallationRepositoriesRemoved(r.Context(), payload)
	default:
		a.Log(r.Context(), "Unhandled installation repositories action: %s", payload.GetAction())
	}

	w.WriteHeader(http.StatusOK)
}

// Installation event handlers - implement your logic here
func (a *App) handleInstallationCreated(ctx context.Context, payload *github.InstallationEvent) {
	a.Log(ctx, "TODO: Handle installation created - installation_id=%d, account=%s (%s)",
		payload.GetInstallation().GetID(), payload.GetInstallation().GetAccount().GetLogin(), payload.GetInstallation().GetAccount().GetType())
	// Add your logic here
	// Use case: Initialize app for new installation, send welcome message, setup defaults
}

func (a *App) handleInstallationDeleted(ctx context.Context, payload *github.InstallationEvent) {
	a.Log(ctx, "TODO: Handle installation deleted - installation_id=%d, account=%s (%s)",
		payload.GetInstallation().GetID(), payload.GetInstallation().GetAccount().GetLogin(), payload.GetInstallation().GetAccount().GetType())
	// Add your logic here
	// Use case: Cleanup app data, remove webhooks, send goodbye message
}

func (a *App) handleInstallationSuspended(ctx context.Context, payload *github.InstallationEvent) {
	a.Log(ctx, "TODO: Handle installation suspended - installation_id=%d, account=%s (%s)",
		payload.GetInstallation().GetID(), payload.GetInstallation().GetAccount().GetLogin(), payload.GetInstallation().GetAccount().GetType())
	// Add your logic here
	// Use case: Pause app functionality, stop background jobs
}

func (a *App) handleInstallationUnsuspended(ctx context.Context, payload *github.InstallationEvent) {
	a.Log(ctx, "TODO: Handle installation unsuspended - installation_id=%d, account=%s (%s)",
		payload.GetInstallation().GetID(), payload.GetInstallation().GetAccount().GetLogin(), payload.GetInstallation().GetAccount().GetType())
	// Add your logic here
	// Use case: Resume app functionality, restart background jobs
}

func (a *App) handleInstallationNewPermissionsAccepted(ctx context.Context, payload *github.InstallationEvent) {
	a.Log(ctx, "TODO: Handle installation new permissions accepted - installation_id=%d, account=%s (%s)",
		payload.GetInstallation().GetID(), payload.GetInstallation().GetAccount().GetLogin(), payload.GetInstallation().GetAccount().GetType())
	// Add your logic here
	// Use case: Enable new features, update app capabilities
}

// Installation repositories event handlers - implement your logic here
func (a *App) handleInstallationRepositoriesAdded(ctx context.Context, payload *github.InstallationRepositoriesEvent) {
	a.Log(ctx, "TODO: Handle installation repositories added - installation_id=%d, repositories=%d",
		payload.Installation.ID, len(payload.RepositoriesAdded))
	for _, repo := range payload.RepositoriesAdded {
		a.Log(ctx, "  - Added repository: %s", repo.GetFullName())
	}
	// Add your logic here
	// Use case: Initialize app for new repositories, setup webhooks, scan existing PRs
}

func (a *App) handleInstallationRepositoriesRemoved(ctx context.Context, payload *github.InstallationRepositoriesEvent) {
	a.Log(ctx, "TODO: Handle installation repositories removed - installation_id=%d, repositories=%d",
		payload.GetInstallation().GetID(), len(payload.RepositoriesRemoved))
	for _, repo := range payload.RepositoriesRemoved {
		a.Log(ctx, "  - Removed repository: %s", repo.GetFullName())
	}
	// Add your logic here
	// Use case: Cleanup app data for removed repositories, remove webhooks
}
