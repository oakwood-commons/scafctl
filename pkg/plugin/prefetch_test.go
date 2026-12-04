// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/Masterminds/semver/v3"
	"github.com/go-logr/logr"
	"github.com/oakwood-commons/scafctl/pkg/plugin/identity"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/schemahelper"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// prefetchPool returns a Pool whose fetcher serves exec@1.0.0 from a local
// cache (every other version fails), and the number of processes it has
// spawned.
func prefetchPool(t *testing.T, opts ...PoolOption) (*Pool, *provider.Registry, *atomic.Int32) {
	t.Helper()
	cache := NewCache(t.TempDir())
	_, err := cache.Put(PluginCacheKey("exec", solution.PluginKindProvider), "1.0.0", CurrentPlatform(), []byte("bin"))
	require.NoError(t, err)
	fetcher := NewFetcher(FetcherConfig{
		CatalogFetcher: &unreachableCatalogFetcher{err: errors.New("catalog unavailable")},
		Cache:          cache, Platform: CurrentPlatform(), BinaryName: "mycli", Logger: logr.Discard(),
	})

	var spawns atomic.Int32
	reg := provider.NewRegistry()
	opts = append([]PoolOption{
		WithIdleTimeout(0),
		WithClientSpawner(func(string, ...ClientOption) (*Client, error) {
			spawns.Add(1)
			return NewClientFromPlugin(execPlugin(), "exec"), nil
		}),
	}, opts...)
	p := NewPool(context.Background(), fetcher, reg, logr.Discard(), opts...)
	t.Cleanup(p.Shutdown)
	return p, reg, &spawns
}

func execPlugin() *MockProviderPlugin {
	return &MockProviderPlugin{
		providers: []string{"exec"},
		descriptors: map[string]*provider.Descriptor{"exec": {
			Name: "exec", DisplayName: "Exec", Description: "Exec provider", APIVersion: "v1",
			Version: semver.MustParse("1.0.0"), Category: "system",
			Capabilities: []provider.Capability{provider.CapabilityFrom},
			Schema:       schemahelper.ObjectSchema(nil, nil),
		}},
	}
}

func execDep(version string) solution.PluginDependency {
	return solution.PluginDependency{Name: "exec", Kind: solution.PluginKindProvider, Version: version}
}

func TestPool_Prefetch(t *testing.T) {
	t.Parallel()

	t.Run("fetches without spawning or pooling", func(t *testing.T) {
		t.Parallel()
		p, reg, spawns := prefetchPool(t)
		require.NoError(t, p.Prefetch(context.Background(), []solution.PluginDependency{execDep("1.0.0")}))
		assert.Zero(t, spawns.Load())
		assert.False(t, p.Has("exec"))
		assert.False(t, reg.Has("exec"))
	})

	t.Run("skips a fresh pooled entry", func(t *testing.T) {
		t.Parallel()
		p, _, spawns := prefetchPool(t)
		require.NoError(t, p.Ensure(context.Background(), []solution.PluginDependency{execDep("1.0.0")}))
		require.NoError(t, p.Prefetch(context.Background(), []solution.PluginDependency{execDep("1.0.0")}))
		assert.Equal(t, int32(1), spawns.Load())
	})

	t.Run("skips non-provider kinds and registered providers", func(t *testing.T) {
		t.Parallel()
		reg := provider.NewRegistry()
		wrapper, err := NewProviderWrapper(&Client{plugin: execPlugin(), name: "exec"}, "exec")
		require.NoError(t, err)
		require.NoError(t, reg.Register(wrapper))
		p := NewPool(context.Background(), nil, reg, logr.Discard())
		t.Cleanup(p.Shutdown)
		require.NoError(t, p.Prefetch(context.Background(), []solution.PluginDependency{
			execDep("1.0.0"),
			{Name: "sso", Kind: solution.PluginKindAuthHandler},
		}))
	})

	t.Run("fetch failure", func(t *testing.T) {
		t.Parallel()
		p, _, _ := prefetchPool(t)
		err := p.Prefetch(context.Background(), []solution.PluginDependency{execDep("2.0.0")})
		require.Error(t, err)
		assert.Contains(t, err.Error(), `plugin "exec": fetching`)
	})

	denied, err := BuildDenyPolicy([]string{"exec"}, nil)
	require.NoError(t, err)
	errTests := []struct {
		name   string
		pool   func(t *testing.T) *Pool
		wantIs error
	}{
		{
			name:   "denied",
			pool:   func(t *testing.T) *Pool { p, _, _ := prefetchPool(t, WithDeniedPlugins(denied)); return p },
			wantIs: ErrPluginDenied,
		},
		{
			name:   "external disabled",
			pool:   func(t *testing.T) *Pool { p, _, _ := prefetchPool(t, WithDisableExternal(true)); return p },
			wantIs: ErrExternalDisabled,
		},
		{
			name:   "not allowed",
			pool:   func(t *testing.T) *Pool { p, _, _ := prefetchPool(t, WithAllowedPlugins([]string{"other"})); return p },
			wantIs: ErrPluginNotAllowed,
		},
		{
			name: "closed",
			pool: func(t *testing.T) *Pool {
				p, _, _ := prefetchPool(t)
				p.Shutdown()
				return p
			},
			wantIs: ErrPoolClosed,
		},
		{
			name: "no fetcher",
			pool: func(t *testing.T) *Pool {
				p := NewPool(context.Background(), nil, provider.NewRegistry(), logr.Discard())
				t.Cleanup(p.Shutdown)
				return p
			},
			wantIs: errPoolNoFetcher,
		},
	}
	for _, tt := range errTests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := tt.pool(t).Prefetch(context.Background(), []solution.PluginDependency{execDep("1.0.0")})
			require.ErrorIs(t, err, tt.wantIs)
		})
	}
}

func TestVersionPool_Prefetch(t *testing.T) {
	t.Parallel()

	dep := providerDep("plugin", "1.2.3")
	id := identity.DependencyToPluginIdentity(dep)
	pinned := func(e *poolEntry) { e.pinned = true }

	t.Run("fetches and releases without spawning", func(t *testing.T) {
		t.Parallel()
		var released atomic.Int32
		f := &fakePluginFetcher{results: []FetchResult{{Name: "plugin", Version: "1.2.3", Release: func() { released.Add(1) }}}}
		vp := NewVersionPool(context.Background(), f, &fakeProviderRegistry{})
		t.Cleanup(vp.Shutdown)

		require.NoError(t, vp.Prefetch(context.Background(), []solution.PluginDependency{dep, {Name: "sso", Kind: solution.PluginKindAuthHandler}}))
		assert.Equal(t, int32(1), f.callCount())
		assert.Equal(t, int32(1), released.Load(), "the cache pin is released")
		assert.Zero(t, vp.Stats().Active+vp.Stats().Idle, "no entry is created")
	})

	skipTests := []struct {
		name   string
		dep    solution.PluginDependency
		seed   string
		opts   []entryOption
		policy []Option
	}{
		{name: "pooled exact version", dep: dep, seed: "1.2.3"},
		{name: "pooled constraint match", dep: providerDep("plugin", "^1.0.0"), seed: "1.4.0"},
		{name: "pinned entry with external disabled", dep: dep, seed: "1.2.3", opts: []entryOption{pinned}, policy: []Option{WithVersionPoolDisableExternal(true)}},
	}
	for _, tt := range skipTests {
		t.Run("skips "+tt.name, func(t *testing.T) {
			t.Parallel()
			f := &fakePluginFetcher{}
			vp := NewVersionPool(context.Background(), f, &fakeProviderRegistry{}, tt.policy...)
			t.Cleanup(vp.Shutdown)
			seedEntry(vp, id, tt.seed, tt.dep, tt.opts...)
			require.NoError(t, vp.Prefetch(context.Background(), []solution.PluginDependency{tt.dep}))
			assert.Zero(t, f.callCount())
		})
	}

	t.Run("latest always fetches", func(t *testing.T) {
		t.Parallel()
		f := &fakePluginFetcher{results: []FetchResult{{Name: "plugin", Version: "1.2.3"}}}
		vp := NewVersionPool(context.Background(), f, &fakeProviderRegistry{})
		t.Cleanup(vp.Shutdown)
		seedEntry(vp, id, "1.2.3", dep)
		require.NoError(t, vp.Prefetch(context.Background(), []solution.PluginDependency{providerDep("plugin", "latest")}))
		assert.Equal(t, int32(1), f.callCount())
	})

	denied, err := BuildDenyPolicy([]string{"plugin"}, nil)
	require.NoError(t, err)
	boom := errors.New("registry down")
	errTests := []struct {
		name    string
		fetcher pluginFetcher
		opts    []Option
		dep     solution.PluginDependency
		closed  bool
		wantIs  error
		wantErr string
	}{
		{name: "closed", fetcher: &fakePluginFetcher{}, dep: dep, closed: true, wantIs: ErrPoolClosed},
		{name: "unresolved catalog", fetcher: &fakePluginFetcher{}, dep: solution.PluginDependency{Name: "plugin", Kind: solution.PluginKindProvider}, wantIs: ErrUnresolvedDependency},
		{name: "denied", fetcher: &fakePluginFetcher{}, opts: []Option{WithVersionPoolDeniedPlugins(denied)}, dep: dep, wantIs: ErrPluginDenied},
		{name: "external disabled", fetcher: &fakePluginFetcher{}, opts: []Option{WithVersionPoolDisableExternal(true)}, dep: dep, wantIs: ErrExternalDisabled},
		{name: "bad version", fetcher: &fakePluginFetcher{}, dep: providerDep("plugin", "not-a-version"), wantErr: "parsing version"},
		{name: "no fetcher", dep: dep, wantIs: errPoolNoFetcher},
		{name: "fetch error", fetcher: &fakePluginFetcher{err: boom}, dep: dep, wantIs: boom},
		{name: "no results", fetcher: &fakePluginFetcher{}, dep: dep, wantErr: "no fetch results"},
	}
	for _, tt := range errTests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			vp := NewVersionPool(context.Background(), tt.fetcher, &fakeProviderRegistry{}, tt.opts...)
			t.Cleanup(vp.Shutdown)
			if tt.closed {
				vp.Shutdown()
			}
			err := vp.Prefetch(context.Background(), []solution.PluginDependency{tt.dep})
			require.Error(t, err)
			if tt.wantIs != nil {
				require.ErrorIs(t, err, tt.wantIs)
			}
			if tt.wantErr != "" {
				assert.Contains(t, err.Error(), tt.wantErr)
			}
		})
	}
}
