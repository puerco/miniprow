// SPDX-FileCopyrightText: Copyright 2025 Carabiner Systems, Inc
// SPDX-License-Identifier: Apache-2.0

package owners

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/google/go-github/v73/github"
)

// ClientFactory yields an installation-scoped GitHub client. Declared
// locally to keep this package import-cycle free.
type ClientFactory interface {
	InstallationClient(ctx context.Context, installID int64) (*github.Client, error)
}

// Fetcher loads OWNERS and OWNERS_ALIASES files from a repository's
// main branch and caches the resulting Tree per repo.
// The cache can be invalidated by calling Invalidate (wired to push
// events on the main branch) and by a TTL fallback.
type Fetcher struct {
	factory ClientFactory
	ttl     time.Duration

	mu    sync.Mutex
	cache map[string]*cacheEntry // key = "owner/repo"
}

type cacheEntry struct {
	tree    *Tree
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

// Invalidate drops the cached Tree for owner/repo.
func (f *Fetcher) Invalidate(owner, repo string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.cache, owner+"/"+repo)
}

// Tree returns the cached Tree for owner/repo, fetching and parsing
// OWNERS files from the main branch on miss or TTL expiry.
func (f *Fetcher) Tree(ctx context.Context, installID int64, owner, repo string) (*Tree, error) {
	key := owner + "/" + repo

	f.mu.Lock()
	if e, ok := f.cache[key]; ok && (f.ttl <= 0 || time.Since(e.fetched) < f.ttl) {
		f.mu.Unlock()
		return e.tree, nil
	}
	f.mu.Unlock()

	client, err := f.factory.InstallationClient(ctx, installID)
	if err != nil {
		return nil, fmt.Errorf("creating installation client: %w", err)
	}

	tree, err := f.fetch(ctx, client, owner, repo)
	if err != nil {
		return nil, err
	}

	f.mu.Lock()
	f.cache[key] = &cacheEntry{tree: tree, fetched: time.Now()}
	f.mu.Unlock()
	return tree, nil
}

func (f *Fetcher) fetch(ctx context.Context, client *github.Client, owner, repo string) (*Tree, error) {
	ref := "" // empty string = default branch

	aliases, err := fetchAliases(ctx, client, owner, repo, ref)
	if err != nil {
		return nil, err
	}

	files, err := fetchAllOwners(ctx, client, owner, repo, ref)
	if err != nil {
		return nil, err
	}

	return NewTree(files, aliases)
}

func fetchAliases(ctx context.Context, client *github.Client, owner, repo, ref string) (*AliasFile, error) {
	data, err := getFile(ctx, client, owner, repo, "OWNERS_ALIASES", ref)
	if err != nil {
		return nil, err
	}
	return ParseAliases(data)
}

// fetchAllOwners walks the repository tree from the root downwards and
// returns every OWNERS file found.
func fetchAllOwners(ctx context.Context, client *github.Client, owner, repo, ref string) (map[string]*File, error) {
	out := map[string]*File{}
	var walk func(d string) error
	walk = func(d string) error {
		_, contents, _, err := client.Repositories.GetContents(ctx, owner, repo, d, &github.RepositoryContentGetOptions{Ref: ref})
		if err != nil {
			var errResp *github.ErrorResponse
			if errors.As(err, &errResp) && errResp.Response != nil && errResp.Response.StatusCode == http.StatusNotFound {
				return nil
			}
			return fmt.Errorf("listing %q: %w", d, err)
		}
		for _, entry := range contents {
			name := entry.GetName()
			switch entry.GetType() {
			case "file":
				if name == "OWNERS" {
					data, err := getFile(ctx, client, owner, repo, path.Join(d, name), ref)
					if err != nil {
						return err
					}
					file, err := ParseFile(data)
					if err != nil {
						return fmt.Errorf("parsing %s: %w", path.Join(d, name), err)
					}
					out[cleanDir(d)] = file
				}
			case "dir":
				if strings.HasPrefix(name, ".") {
					continue
				}
				if err := walk(path.Join(d, name)); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := walk(""); err != nil {
		return nil, err
	}
	return out, nil
}

// getFile reads a single file at path p on ref. Returns nil, nil when
// the file is absent.
func getFile(ctx context.Context, client *github.Client, owner, repo, p, ref string) ([]byte, error) {
	file, _, resp, err := client.Repositories.GetContents(ctx, owner, repo, p, &github.RepositoryContentGetOptions{Ref: ref})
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
