// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package catalog

import (
	"testing"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newNamedRemoteCatalog(t *testing.T, name, repository string) *RemoteCatalog {
	t.Helper()
	cat, err := NewRemoteCatalog(RemoteCatalogConfig{
		Name:       name,
		Registry:   "ghcr.io",
		Repository: repository,
		Logger:     logr.Discard(),
	})
	require.NoError(t, err)
	return cat
}

func TestChainSolutionSources(t *testing.T) {
	t.Parallel()

	local, err := NewLocalCatalogAt(t.TempDir(), logr.Discard())
	require.NoError(t, err)
	acme := newNamedRemoteCatalog(t, "acme", "acme/solutions")
	providersOnly := newNamedRemoteCatalog(t, "providers", "acme/providers")
	solutionsOnly := newNamedRemoteCatalog(t, "sols", "acme/sols")
	official := newNamedRemoteCatalog(t, "official", "oakwood/official")
	acmeAlias := newNamedRemoteCatalog(t, "acme-alias", "acme/solutions")

	type want struct {
		name   string
		search SearchSource
		remote bool
	}
	tests := []struct {
		name     string
		catalogs []Catalog
		want     []want
		wantErr  string
	}{
		{
			name:     "local catalog searches builds",
			catalogs: []Catalog{local},
			want:     []want{{name: local.Name(), search: SearchBuilt()}},
		},
		{
			name: "chain priority order with kind filters and duplicates",
			catalogs: []Catalog{
				newBuiltOnlyLocalCatalog(local),
				acme,
				NewKindFilterCatalog(providersOnly, []ArtifactKind{ArtifactKindProvider}),
				NewKindFilterCatalog(solutionsOnly, []ArtifactKind{ArtifactKindSolution}),
				acmeAlias,
				official,
			},
			want: []want{
				{name: local.Name(), search: SearchBuilt()},
				{name: "acme", search: SearchRemote(acme.CanonicalID()), remote: true},
				{name: "sols", search: SearchRemote(solutionsOnly.CanonicalID()), remote: true},
				{name: "official", search: SearchRemote(official.CanonicalID()), remote: true},
			},
		},
		{
			name:     "allowlisted catalog is rejected",
			catalogs: []Catalog{NewAllowlistCatalog(acme, []string{"demo"})},
			wantErr:  `catalog "acme"`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			chain, err := NewChainCatalog(logr.Discard(), tt.catalogs...)
			require.NoError(t, err)
			got, err := ChainSolutionSources(chain)
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			require.Len(t, got, len(tt.want))
			for i, w := range tt.want {
				assert.Equal(t, w.name, got[i].Name)
				assert.Equal(t, w.search, got[i].Search)
				assert.Equal(t, w.remote, got[i].Remote != nil)
			}
		})
	}

	_, err = ChainSolutionSources(nil)
	require.ErrorContains(t, err, "catalog chain is nil")
}

// TestChainSolutionSources_FetchCachesBundle pins that fetching through a
// chain's solution sources caches a pulled artifact with its bundle and lock.
func TestChainSolutionSources_FetchCachesBundle(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	remote, ts := newTestRemoteCatalog(t)
	defer ts.Close()
	local, err := NewLocalCatalogAt(t.TempDir(), logr.Discard())
	require.NoError(t, err)

	ref := testRef("chain-sol", "1.0.0")
	ref.Kind = ArtifactKindSolution
	content := []byte("name: chain-sol\n")
	bundle := []byte("bundle-bytes")
	lockData := []byte(`{"version":1}`)
	_, err = remote.Store(ctx, ref, content, bundle, nil, false, Layer{MediaType: MediaTypeSolutionLock, Data: lockData})
	require.NoError(t, err)

	chain, err := NewChainCatalog(logr.Discard(), local, remote)
	require.NoError(t, err)
	sources, err := ChainSolutionSources(chain)
	require.NoError(t, err)
	var remotes []SolutionRemote
	order := make([]SearchSource, 0, len(sources))
	for _, s := range sources {
		order = append(order, s.Search)
		if s.Remote != nil {
			remotes = append(remotes, s.Remote)
		}
	}
	fetcher := NewSolutionFetcher(NewLocalSolutionStore(local), "", remotes)

	pulled, err := fetcher.FetchSolution(ctx, ref, WithSearchOrder(order...))
	require.NoError(t, err)
	assert.True(t, pulled.Pulled)
	assert.Equal(t, remote.CanonicalID(), pulled.Ref.Remote)
	assert.Equal(t, bundle, pulled.Bundle)
	assert.Equal(t, lockData, pulled.Lock)

	cached, err := fetcher.FetchSolution(ctx, ref, WithSearchOrder(order...))
	require.NoError(t, err)
	assert.False(t, cached.Pulled, "second fetch is served from the local cache")
	assert.Equal(t, content, cached.Content)
	assert.Equal(t, bundle, cached.Bundle, "cache keeps the bundle layer")
	assert.Equal(t, lockData, cached.Lock, "cache keeps the lock layer")
}
