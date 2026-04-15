// SPDX-FileCopyrightText: Copyright 2025 Carabiner Systems, Inc
// SPDX-License-Identifier: Apache-2.0

package miniprow

import (
	"net/http"

	"github.com/carabiner-dev/miniprow/pkg/plugins"
)

// handlePushEvent forwards push events to registered plugins. Push is
// used by the config / OWNERS caches to invalidate on changes to the
// repository's main branch.
func (a *App) handlePushEvent(body []byte, w http.ResponseWriter, r *http.Request) {
	a.dispatch(r.Context(), plugins.EventPush, body)
	w.WriteHeader(http.StatusOK)
}
