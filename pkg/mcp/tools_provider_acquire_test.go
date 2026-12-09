// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package mcp

import (
	"context"
	"errors"
	"testing"

	"github.com/Masterminds/semver/v3"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/prepare"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestServer_AcquireProvider(t *testing.T) {
	newHostReg := func(t *testing.T) *provider.Registry {
		t.Helper()
		reg := provider.NewRegistry()
		require.NoError(t, reg.Register(&provider.MockProvider{Name: "host-prov"}))
		return reg
	}

	t.Run("no composite", func(t *testing.T) {
		_, err := (&Server{}).acquireProvider(context.Background(), "anything", "", nil)
		require.ErrorIs(t, err, plugin.ErrPoolNotConfigured)
	})

	t.Run("no pool and not host provided", func(t *testing.T) {
		srv, err := NewServer(WithServerRegistry(newHostReg(t)))
		require.NoError(t, err)
		_, err = srv.acquireProvider(context.Background(), "third-party", "", nil)
		require.ErrorIs(t, err, plugin.ErrPoolNotConfigured)
	})

	t.Run("host provider without pool", func(t *testing.T) {
		srv, err := NewServer(WithServerRegistry(newHostReg(t)))
		require.NoError(t, err)
		acq, err := srv.acquireProvider(context.Background(), "host-prov", "", nil)
		require.NoError(t, err)
		defer acq.Release()
		assert.True(t, acq.Host)
		assert.Equal(t, "host-prov", acq.Provider.Descriptor().Name)
	})

	t.Run("pooled provider is acquired and released", func(t *testing.T) {
		pool, opts := newFakePoolServerOpts(t, newHostReg(t), "acme", "1.2.0")
		srv, err := NewServer(append(opts, WithServerName("mycli"))...)
		require.NoError(t, err)
		pool.attach(t, srv)

		acq, err := srv.acquireProvider(context.Background(), "third-party", "", nil)
		require.NoError(t, err)
		assert.False(t, acq.Host)
		assert.Equal(t, "acme", acq.Dep.CatalogName())
		assert.Equal(t, "1.2.0", acq.Dep.Version)
		acq.Release()
		assert.Equal(t, 1, pool.released)
	})

	t.Run("unresolvable provider is not found", func(t *testing.T) {
		_, opts := newFakePoolServerOpts(t, newHostReg(t), "acme", "1.0.0")
		srv, err := NewServer(opts...)
		require.NoError(t, err)
		srv.resolvePlugins = func(_ context.Context, deps []solution.PluginDependency) ([]catalog.ArtifactInfo, error) {
			return nil, &catalog.ArtifactNotFoundError{Reference: catalog.Reference{Kind: catalog.ArtifactKindProvider, Name: deps[0].ArtifactName()}}
		}
		_, err = srv.acquireProvider(context.Background(), "missing", "", nil)
		require.ErrorIs(t, err, catalog.ErrArtifactNotFound)
	})

	t.Run("pool failure propagates", func(t *testing.T) {
		pool, opts := newFakePoolServerOpts(t, newHostReg(t), "acme", "1.0.0")
		pool.acquireErr = errors.New("spawn failed")
		srv, err := NewServer(opts...)
		require.NoError(t, err)
		pool.attach(t, srv)
		_, err = srv.acquireProvider(context.Background(), "third-party", "", nil)
		require.ErrorContains(t, err, "spawn failed")
	})
}

func TestServer_AcquiredSource(t *testing.T) {
	reg := provider.NewRegistry()
	require.NoError(t, reg.Register(&provider.MockProvider{Name: "host-prov"}))
	srv, err := NewServer(WithServerRegistry(reg))
	require.NoError(t, err)

	tests := []struct {
		name string
		acq  *prepare.AcquiredProvider
		want string
	}{
		{name: "host", acq: &prepare.AcquiredProvider{Host: true}, want: "builtin"},
		{name: "official catalog", acq: &prepare.AcquiredProvider{Dep: solution.PluginDependency{Name: "x", Catalog: "official"}}, want: "official"},
		{name: "other catalog", acq: &prepare.AcquiredProvider{Dep: solution.PluginDependency{Name: "x", Catalog: "acme"}}, want: "local"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, srv.acquiredSource(context.Background(), "host-prov", tc.acq))
		})
	}
}

func TestServer_SyncDescriptorCache(t *testing.T) {
	versioned := func(v string) provider.Provider {
		return &provider.MockProvider{Name: "p", DescriptorFunc: func() *provider.Descriptor {
			d := &provider.Descriptor{Name: "p"}
			if v != "" {
				d.Version = semver.MustParse(v)
			}
			return d
		}}
	}

	tests := []struct {
		name      string
		cached    string
		acquired  provider.Provider
		wantCache bool
	}{
		{name: "same version kept", cached: "1.0.0", acquired: versioned("1.0.0"), wantCache: true},
		{name: "different version invalidated", cached: "1.0.0", acquired: versioned("2.0.0"), wantCache: false},
		{name: "unversioned provider invalidates", cached: "1.0.0", acquired: versioned(""), wantCache: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			srv := &Server{descriptorCache: plugin.NewDescriptorCache(t.TempDir(), 0)}
			require.NoError(t, srv.descriptorCache.Put("p", provider.Descriptor{Name: "p", Version: semver.MustParse(tc.cached)}))
			require.NotNil(t, srv.descriptorCache.Get("p"))
			srv.syncDescriptorCache("p", tc.acquired)
			assert.Equal(t, tc.wantCache, srv.descriptorCache.Get("p") != nil)
		})
	}

	t.Run("nil cache is a no-op", func(t *testing.T) {
		assert.NotPanics(t, func() { (&Server{}).syncDescriptorCache("p", versioned("1.0.0")) })
	})
}
