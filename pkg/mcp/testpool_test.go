// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package mcp

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/Masterminds/semver/v3"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/prepare"
	"github.com/stretchr/testify/require"
)

// versionPoolOpts wires a real VersionPool over reg (as the composite base
// tier) for the provider tools. A nil fetcher leaves catalog resolution
// unconfigured.
func versionPoolOpts(t *testing.T, ctx context.Context, fetcher *plugin.Fetcher, reg *provider.Registry, opts ...plugin.Option) []ServerOption {
	t.Helper()
	composite := provider.NewCompositeRegistryFromBase(reg)
	var vp *plugin.VersionPool
	if fetcher == nil {
		vp = plugin.NewVersionPool(ctx, nil, composite, opts...)
	} else {
		vp = plugin.NewVersionPool(ctx, fetcher, composite, opts...)
	}
	t.Cleanup(vp.Shutdown)
	return []ServerOption{
		WithServerRegistry(reg),
		WithServerCompositeRegistry(composite),
		WithServerVersionPool(vp),
		WithServerPluginFetcher(fetcher),
	}
}

// fakePluginPool binds every dependency to a fixed catalog/version and
// registers a stub provider for it in the composite external tier on acquire.
type fakePluginPool struct {
	composite *provider.CompositeRegistry
	catalog   string
	version   string
	// newProvider builds the provider registered for a dependency. Defaults
	// to a MockProvider named after the dependency.
	newProvider func(dep solution.PluginDependency) provider.Provider
	// acquireErr, when set, fails every acquisition.
	acquireErr error

	mu       sync.Mutex
	acquired [][]solution.PluginDependency
	released int
}

// newFakePoolServerOpts returns server options backed by a fakePluginPool
// over reg, plus the pool for assertions.
func newFakePoolServerOpts(t *testing.T, reg *provider.Registry, cat, version string) (*fakePluginPool, []ServerOption) {
	t.Helper()
	pool := &fakePluginPool{
		composite: provider.NewCompositeRegistryFromBase(reg),
		catalog:   cat,
		version:   version,
	}
	return pool, []ServerOption{
		WithServerRegistry(reg),
		WithServerCompositeRegistry(pool.composite),
		WithServerVersionPool(pool),
	}
}

// resolve pins every dependency to the pool's catalog and version.
func (p *fakePluginPool) resolve(ctx context.Context, deps []solution.PluginDependency) ([]catalog.ArtifactInfo, error) {
	return pinnedResolver(p.catalog, p.version)(ctx, deps)
}

// pinnedResolver returns a catalog resolver that binds every dependency to
// cat without network access. Exact-version dependencies keep their version;
// all others pin to version.
func pinnedResolver(cat, version string) prepare.ResolvePluginsFunc {
	return func(_ context.Context, deps []solution.PluginDependency) ([]catalog.ArtifactInfo, error) {
		out := make([]catalog.ArtifactInfo, len(deps))
		for i, dep := range deps {
			v, err := semver.StrictNewVersion(strings.TrimPrefix(dep.Version, "v"))
			if err != nil {
				v = semver.MustParse(version)
			}
			out[i] = catalog.ArtifactInfo{
				Catalog:   cat,
				Reference: catalog.Reference{Version: v},
			}
		}
		return out, nil
	}
}

func (p *fakePluginPool) EnsureAndAcquire(_ context.Context, deps []solution.PluginDependency) (*plugin.Acquisition, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.acquireErr != nil {
		return nil, p.acquireErr
	}
	p.acquired = append(p.acquired, slices.Clone(deps))
	pinned := slices.Clone(deps)
	for i, dep := range pinned {
		// Like the real pool, pin any non-exact version to the pool's version.
		v, err := semver.StrictNewVersion(strings.TrimPrefix(dep.Version, "v"))
		if err != nil {
			v = semver.MustParse(p.version)
			pinned[i].Version = v.String()
		}
		opts := []provider.VersionedRegistryOptionFunc{
			provider.WithCatalogName(dep.CatalogName()),
			provider.WithRegistrationVersion(v),
		}
		if p.composite.HasExternal(dep.LocalName(), opts...) {
			continue
		}
		var prov provider.Provider = &provider.MockProvider{Name: dep.LocalName()}
		if p.newProvider != nil {
			prov = p.newProvider(pinned[i])
		}
		if err := p.composite.RegisterExternal(prov, opts...); err != nil {
			return nil, err
		}
	}
	return plugin.NewAcquisition(pinned, func() {
		p.mu.Lock()
		p.released++
		p.mu.Unlock()
	}), nil
}

// attach installs the pool's resolver on srv.
func (p *fakePluginPool) attach(t *testing.T, srv *Server) {
	t.Helper()
	require.NotNil(t, srv)
	srv.resolvePlugins = p.resolve
}

// offlineCatalogFetcher is a plugin.CatalogFetcher that serves nothing, so a
// Fetcher built on it resolves only from the cache (using the request's
// catalog index) and fails fast on a miss instead of touching the network.
type offlineCatalogFetcher struct{}

func (offlineCatalogFetcher) ResolvePlugin(_ context.Context, name string, kind catalog.ArtifactKind, _ string, _ ...catalog.Option) (catalog.ArtifactInfo, error) {
	return catalog.ArtifactInfo{}, &catalog.ArtifactNotFoundError{Reference: catalog.Reference{Kind: kind, Name: name}}
}

func (offlineCatalogFetcher) FetchPlugin(_ context.Context, name string, kind catalog.ArtifactKind, _, _ string, _ ...catalog.Option) ([]byte, catalog.ArtifactInfo, error) {
	return nil, catalog.ArtifactInfo{}, &catalog.ArtifactNotFoundError{Reference: catalog.Reference{Kind: kind, Name: name}}
}

func (offlineCatalogFetcher) ResolveContentDigest(_ context.Context, name string, kind catalog.ArtifactKind, _, _, _ string, _ ...catalog.Option) (catalog.ContentDigestInfo, error) {
	return catalog.ContentDigestInfo{}, &catalog.ArtifactNotFoundError{Reference: catalog.Reference{Kind: kind, Name: name}}
}
