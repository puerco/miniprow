// SPDX-FileCopyrightText: Copyright 2025 Carabiner Systems, Inc
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/google/go-github/v84/github"
)

// ClientFactory yields an installation-scoped GitHub client. This
// mirrors plugins.ClientFactory but is declared here to avoid an
// import cycle (plugins depends on config).
type ClientFactory interface {
	InstallationClient(ctx context.Context, installID int64) (*github.Client, error)
}

// Fetcher loads `.miniprow.yaml` from a repository's default branch
// (main) and caches the parsed Config per repo. The cache is busted
// by Invalidate (wire to push on main) or by a TTL fallback.
type Fetcher struct {
	factory ClientFactory
	ttl     time.Duration

	mu    sync.Mutex
	cache map[string]*cacheEntry // key = "owner/repo"
}

type cacheEntry struct {
	cfg     *Config
	fetched time.Time
}

// NewFetcher returns a Fetcher using the given client factory.
// ttl <= 0 disables the time-based expiry.
func NewFetcher(factory ClientFactory, ttl time.Duration) *Fetcher {
	return &Fetcher{
		factory: factory,
		ttl:     ttl,
		cache:   map[string]*cacheEntry{},
	}
}

// Invalidate drops the cached config for owner/repo.
func (f *Fetcher) Invalidate(owner, repo string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.cache, owner+"/"+repo)
}

// Config returns the parsed `.miniprow.yaml` for owner/repo, using a
// cached value when available. Missing files yield Default(). The
// returned Config is shared across callers; do not mutate it.
func (f *Fetcher) Config(ctx context.Context, installID int64, owner, repo string) (*Config, error) {
	key := owner + "/" + repo

	f.mu.Lock()
	if e, ok := f.cache[key]; ok && (f.ttl <= 0 || time.Since(e.fetched) < f.ttl) {
		f.mu.Unlock()
		return e.cfg, nil
	}
	f.mu.Unlock()

	client, err := f.factory.InstallationClient(ctx, installID)
	if err != nil {
		return nil, fmt.Errorf("creating installation client: %w", err)
	}

	data, err := getFile(ctx, client, owner, repo, ConfigFile)
	if err != nil {
		return nil, err
	}

	cfg, err := Parse(data)
	if err != nil {
		return nil, err
	}

	f.mu.Lock()
	f.cache[key] = &cacheEntry{cfg: cfg, fetched: time.Now()}
	f.mu.Unlock()
	return cfg, nil
}

func getFile(ctx context.Context, client *github.Client, owner, repo, p string) ([]byte, error) {
	file, _, resp, err := client.Repositories.GetContents(ctx, owner, repo, p, nil)
	if err != nil {
		var errResp *github.ErrorResponse
		if errors.As(err, &errResp) && errResp.Response != nil && errResp.Response.StatusCode == http.StatusNotFound {
			return nil, nil
		}
		if resp != nil && resp.StatusCode == http.StatusNotFound {
			return nil, nil
		}
		return nil, fmt.Errorf("fetching %s: %w", p, err)
	}
	if file == nil {
		return nil, nil
	}
	content, err := file.GetContent()
	if err != nil {
		return nil, fmt.Errorf("decoding %s: %w", p, err)
	}
	return []byte(content), nil
}
