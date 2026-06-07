// SPDX-FileCopyrightText: Copyright 2025 Carabiner Systems, Inc
// SPDX-License-Identifier: Apache-2.0

package plugins

import (
	"context"

	"github.com/google/go-github/v84/github"
)

// ClientFactory returns an installation-scoped GitHub client for the
// given installation ID. The core App implements this; plugins accept
// it as a dependency so they can be unit-tested without a live App.
type ClientFactory interface {
	InstallationClient(ctx context.Context, installID int64) (*github.Client, error)
}

// SignoffProvider exposes the GitHub App's commit signoff identity
// (name and email of the `<slug>[bot]` account). It is optional —
// callers should type-assert and skip the signoff when unsupported.
type SignoffProvider interface {
	SignoffIdentity() (name, email string)
}
