// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package bundler

import (
	"path/filepath"
	"testing"

	"github.com/Masterminds/semver/v3"
	"github.com/go-logr/logr"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/catalog/catalogindex"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// childLockJSON returns a published child lock (JSON lock layer) that pins a
// plugin and carries a nested dependency with its own lock.
func childLockJSON(t *testing.T) []byte {
	t.Helper()
	data, err := MarshalLockJSON(&LockFile{
		Plugins: []LockPlugin{{Name: "exec", Kind: "provider", Version: "1.2.3", Digest: "sha256:execdigest"}},
		Solutions: map[string]LockSolution{"leaf": {
			Name:         "leaf",
			Constraint:   "1.0.0",
			Version:      "1.0.0",
			Digest:       "sha256:leafdigest",
			ResolvedFrom: "remote-cat",
			VendoredAt:   ".scafctl/vendor/leaf@1.0.0.yaml",
			Lock: &DependencyLock{
				Digest:  "sha256:leaflock",
				Plugins: []LockPlugin{{Name: "http", Kind: "provider", Version: "2.0.0"}},
			},
		}},
	})
	require.NoError(t, err)
	return data
}

func TestNewDependencyLock(t *testing.T) {
	t.Parallel()

	valid := childLockJSON(t)

	tests := []struct {
		name    string
		raw     []byte
		wantNil bool
		wantErr bool
	}{
		{name: "nil layer", raw: nil, wantNil: true},
		{name: "empty layer", raw: []byte{}, wantNil: true},
		{name: "valid lock", raw: valid},
		{name: "corrupt json", raw: []byte("{not json"), wantErr: true},
		{name: "unsupported version", raw: []byte(`{"version":99}`), wantErr: true},
		{name: "pre-solutions lock", raw: []byte(`{"version":1,"dependencies":[]}`), wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := newDependencyLock(tt.raw)
			if tt.wantErr {
				require.ErrorIs(t, err, ErrInvalidLockFile)
				return
			}
			require.NoError(t, err)
			if tt.wantNil {
				assert.Nil(t, got)
				return
			}
			require.NotNil(t, got)
			assert.Equal(t, digestOf(tt.raw), got.Digest)
			require.Len(t, got.Plugins, 1)
			assert.Equal(t, "exec", got.Plugins[0].Name)
			require.Len(t, got.Solutions, 1)
			require.NotNil(t, got.Solutions["leaf"].Lock)
			assert.Equal(t, "sha256:leaflock", got.Solutions["leaf"].Lock.Digest)
		})
	}

	assert.Empty(t, lockDigest(nil))
	assert.Equal(t, "sha256:x", lockDigest(&DependencyLock{Digest: "sha256:x"}))
}

func TestLockFile_NestedLockRoundTrip(t *testing.T) {
	t.Parallel()

	dl, err := newDependencyLock(childLockJSON(t))
	require.NoError(t, err)
	want := &LockFile{Version: LockFileVersion, Solutions: map[string]LockSolution{"child": {
		Name: "child", Constraint: "^1.0.0", Version: "1.0.0", Digest: "sha256:child", ResolvedFrom: "remote-cat",
		ResolvedCanonical: "ghcr.io/org/solutions", Source: &solution.DependencySource{Registry: "ghcr.io/org/solutions"},
		VendoredAt: ".scafctl/vendor/child@1.0.0.yaml", Lock: dl,
	}}}

	data, err := MarshalLockJSON(want)
	require.NoError(t, err)
	gotJSON, err := ParseLockJSON(data)
	require.NoError(t, err)
	assert.Equal(t, want, gotJSON)

	path := filepath.Join(t.TempDir(), DefaultLockFileName)
	require.NoError(t, WriteLockFile(path, want))
	gotYAML, err := LoadLockFile(path)
	require.NoError(t, err)
	assert.Equal(t, want, gotYAML)
}

func TestDependencyLock_LockFile(t *testing.T) {
	t.Parallel()

	t.Run("nil lock", func(t *testing.T) {
		t.Parallel()
		var dl *DependencyLock
		assert.Nil(t, dl.LockFile())
	})

	t.Run("empty lock", func(t *testing.T) {
		t.Parallel()
		got := (&DependencyLock{}).LockFile()
		require.NotNil(t, got)
		assert.Equal(t, &LockFile{Version: LockFileVersion}, got)
	})

	t.Run("round trip from published lock", func(t *testing.T) {
		t.Parallel()
		raw := childLockJSON(t)
		dl, err := newDependencyLock(raw)
		require.NoError(t, err)
		want, err := ParseLockJSON(raw)
		require.NoError(t, err)

		got := dl.LockFile()
		assert.Equal(t, want, got)

		// The nested scope converts the same way.
		leaf, ok := got.FindSolution("leaf")
		require.True(t, ok)
		assert.Equal(t, &LockFile{
			Version: LockFileVersion,
			Plugins: []LockPlugin{{Name: "http", Kind: "provider", Version: "2.0.0"}},
		}, leaf.Lock.LockFile())
	})

	t.Run("result is a copy", func(t *testing.T) {
		t.Parallel()
		dl := &DependencyLock{
			Plugins:   []LockPlugin{{Name: "exec", Kind: "provider", Version: "1.0.0"}},
			Solutions: map[string]LockSolution{"leaf": {Name: "leaf", Version: "1.0.0"}},
		}
		got := dl.LockFile()
		got.Plugins[0].Version = "9.9.9"
		got.Solutions["other"] = LockSolution{Name: "other"}
		delete(got.Solutions, "leaf")

		assert.Equal(t, "1.0.0", dl.Plugins[0].Version)
		assert.Contains(t, dl.Solutions, "leaf")
		assert.NotContains(t, dl.Solutions, "other")
	})
}

func newTestLocalCatalog(t *testing.T) *catalog.LocalCatalog {
	t.Helper()
	local, err := catalog.NewLocalCatalogAt(t.TempDir(), logr.Discard())
	require.NoError(t, err)
	return local
}

func TestCatalogChainAdapter_FetchParts(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	local := newTestLocalCatalog(t)
	ref := catalog.Reference{Kind: catalog.ArtifactKindSolution, Name: "shared", Version: semver.MustParse("1.0.0")}
	content := []byte(childDoc)
	lockData := childLockJSON(t)
	stored, err := local.Store(ctx, ref, content, nil, nil, false, catalog.Layer{MediaType: catalog.MediaTypeSolutionLock, Data: lockData})
	require.NoError(t, err)

	tests := []struct {
		name     string
		opts     []CatalogChainAdapterOption
		wantMode catalog.ChainMode
	}{
		{name: "caching", wantMode: catalog.ChainModeStrict},
		{name: "without cache still serves builds", opts: []CatalogChainAdapterOption{WithoutSolutionCache()}, wantMode: catalog.ChainModeStrict},
		{name: "best-effort still serves builds", opts: []CatalogChainAdapterOption{WithAdapterChainMode(catalog.ChainModeBestEffort)}, wantMode: catalog.ChainModeBestEffort},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			chain, err := catalog.NewChainCatalog(logr.Discard(), local)
			require.NoError(t, err)
			adapter, err := NewCatalogChainAdapter(chain, local, tt.opts...)
			require.NoError(t, err)
			assert.Equal(t, tt.wantMode, adapter.mode, "the chain's best-effort default must not be inherited")

			parts, err := adapter.FetchParts(ctx, ref, catalog.WithSearchOrder(catalog.SearchBuilt()))
			require.NoError(t, err)
			assert.Equal(t, content, parts.Content)
			assert.Equal(t, lockData, parts.Lock)
			assert.Equal(t, local.Name(), parts.Catalog)
			assert.Equal(t, stored.Digest, parts.Ref.Digest)
			_, err = adapter.FetchParts(ctx, catalog.Reference{Kind: catalog.ArtifactKindSolution, Name: "missing"})
			require.Error(t, err)
		})
	}

	var nilAdapter *CatalogChainAdapter
	_, err = nilAdapter.FetchParts(ctx, ref)
	require.ErrorContains(t, err, "not initialized")
}

func TestCatalogChainAdapter_ConfiguredRemote(t *testing.T) {
	t.Parallel()

	a := &CatalogChainAdapter{
		remoteNames: map[string]string{"ghcr.io/acme": "acme"},
		index: catalogindex.FromConfig(&config.Config{Catalogs: []config.CatalogConfig{
			{Name: "acme", URL: "oci://ghcr.io/acme"},
			{Name: "other", URL: "oci://quay.io/other"},
		}}),
	}
	tests := []struct {
		name       string
		adapter    *CatalogChainAdapter
		origin     string
		wantID     string
		wantName   string
		wantRemote bool
	}{
		{name: "canonical id", adapter: a, origin: "ghcr.io/acme", wantID: "ghcr.io/acme", wantName: "acme", wantRemote: true},
		{name: "case-insensitive via index", adapter: a, origin: "GHCR.io/Acme", wantID: "ghcr.io/acme", wantName: "acme", wantRemote: true},
		{name: "configured but not a solution source", adapter: a, origin: "quay.io/other"},
		{name: "unknown", adapter: a, origin: "example.com/x"},
		{name: "empty", adapter: a},
		{name: "nil adapter", origin: "ghcr.io/acme"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			id, name, ok := tt.adapter.ConfiguredRemote(tt.origin)
			assert.Equal(t, tt.wantRemote, ok)
			assert.Equal(t, tt.wantID, id)
			assert.Equal(t, tt.wantName, name)
		})
	}
}

func TestNewCatalogChainAdapter_Errors(t *testing.T) {
	t.Parallel()

	local := newTestLocalCatalog(t)
	chain, err := catalog.NewChainCatalog(logr.Discard(), local)
	require.NoError(t, err)
	restricted, err := catalog.NewChainCatalog(logr.Discard(), catalog.NewAllowlistCatalog(local, []string{"shared"}))
	require.NoError(t, err)

	tests := []struct {
		name    string
		chain   *catalog.ChainCatalog
		local   *catalog.LocalCatalog
		wantErr string
	}{
		{name: "nil chain", local: local, wantErr: "catalog chain is nil"},
		{name: "nil local", chain: chain, wantErr: "local catalog is nil"},
		{name: "unsearchable catalog", chain: restricted, local: local, wantErr: "cannot be searched for solutions"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := NewCatalogChainAdapter(tt.chain, tt.local)
			require.ErrorContains(t, err, tt.wantErr)
		})
	}
}

func TestCatalogChainAdapter_ServedBy(t *testing.T) {
	t.Parallel()

	a := &CatalogChainAdapter{localName: "local", remoteNames: map[string]string{"ghcr.io/acme": "acme"}}
	tests := []struct {
		name string
		ref  catalog.Reference
		want string
	}{
		{name: "local build", ref: catalog.Reference{Built: true}, want: "local"},
		{name: "configured remote", ref: catalog.Reference{Remote: "ghcr.io/acme"}, want: "acme"},
		{name: "unknown remote falls back to its ID", ref: catalog.Reference{Remote: "ghcr.io/other"}, want: "ghcr.io/other"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, a.servedBy(tt.ref))
		})
	}
}

func BenchmarkCatalogChainAdapter_FetchParts(b *testing.B) {
	ctx := b.Context()
	local, err := catalog.NewLocalCatalogAt(b.TempDir(), logr.Discard())
	require.NoError(b, err)
	ref := catalog.Reference{Kind: catalog.ArtifactKindSolution, Name: "shared", Version: semver.MustParse("1.0.0")}
	_, err = local.Store(ctx, ref, []byte(childDoc), nil, nil, false)
	require.NoError(b, err)
	chain, err := catalog.NewChainCatalog(logr.Discard(), local)
	require.NoError(b, err)
	adapter, err := NewCatalogChainAdapter(chain, local)
	require.NoError(b, err)

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, err := adapter.FetchParts(ctx, ref); err != nil {
			b.Fatal(err)
		}
	}
}
