// SPDX-FileCopyrightText: Copyright 2025 Carabiner Systems, Inc
// SPDX-License-Identifier: Apache-2.0

package plugins

import (
	"context"

	"github.com/google/go-github/v84/github"
)

// IsRepoAdmin returns true if the user has admin permission on the
// repository. Returns false on any error (fail-closed).
func IsRepoAdmin(ctx context.Context, client *github.Client, owner, repo, user string) bool {
	perm, _, err := client.Repositories.GetPermissionLevel(ctx, owner, repo, user)
	if err != nil {
		return false
	}
	return perm.GetPermission() == "admin"
}
