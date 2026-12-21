// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"context"
	"sync"
	"testing"

	"github.com/Masterminds/semver/v3"
	"github.com/go-logr/logr"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/schemahelper"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// A pool registers a plugin's providers before it marks the entry ready, and a
// provider can be looked up and called as soon as it is registered. These tests
// run the spawn against an in-process plugin whose process is gone by the time
// its provider is configured, which happens after the provider is registered: a
// call that fails then retires the entry like any other failing call, and the
// spawn does not turn the retired entry back into a ready one. The retired
// entry's process is stopped and its providers are unregistered.

// errSpawnTestGone is the error a call to a plugin whose process is gone fails with.
var errSpawnTestGone = status.Error(codes.Unavailable, "error reading from server: EOF")

// goneWhileConfiguring is a ProviderPlugin that makes a call to its own
// provider, through the client, when the pool configures that provider. The
// call fails because the process is gone, as a request that found the provider
// already registered would see. A plugin that is not broken behaves.
type goneWhileConfiguring struct {
	*MockProviderPlugin
	client *Client
	broken bool
}

func (g *goneWhileConfiguring) ConfigureProvider(ctx context.Context, name string, cfg ProviderConfig) error {
	if g.broken {
		_, _ = g.client.ExecuteProvider(ctx, name, nil)
	}
	return g.MockProviderPlugin.ConfigureProvider(ctx, name, cfg)
}

// spawnedClients hands out the in-process clients a pool spawns, and records the
// directory each owns. A client removes its socket directory when it is stopped,
// which is how a test sees a plugin process being stopped.
type spawnedClients struct {
	t    *testing.T
	mu   sync.Mutex
	dirs []string
	// brokenFirst makes the first client broken and every later one healthy.
	brokenFirst bool
}

func (s *spawnedClients) next() *Client {
	s.mu.Lock()
	defer s.mu.Unlock()

	impl := &goneWhileConfiguring{
		MockProviderPlugin: &MockProviderPlugin{
			providers: []string{"exec"},
			descriptors: map[string]*provider.Descriptor{
				"exec": {
					Name:         "exec",
					DisplayName:  "Exec",
					Description:  "Exec provider",
					APIVersion:   "v1",
					Version:      semver.MustParse("1.0.0"),
					Capabilities: []provider.Capability{provider.CapabilityFrom},
					Schema:       schemahelper.ObjectSchema(nil, nil),
				},
			},
			execFunc: func(context.Context, string, map[string]any) (*provider.Output, error) {
				return nil, errSpawnTestGone
			},
		},
		broken: s.brokenFirst && len(s.dirs) == 0,
	}
	client := NewClientFromPlugin(impl, "exec")
	client.socketDir = s.t.TempDir()
	impl.client = client
	s.dirs = append(s.dirs, client.socketDir)
	return client
}

func (s *spawnedClients) dir(i int) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.dirs[i]
}

func (s *spawnedClients) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.dirs)
}

func TestPool_FailureWhileRegisteringRetiresTheEntry(t *testing.T) {
	t.Parallel()

	cache := NewCache(t.TempDir())
	platform := CurrentPlatform()
	_, err := cache.Put(PluginCacheKey("exec", solution.PluginKindProvider), "1.0.0", platform, []byte("placeholder"))
	require.NoError(t, err)
	fetcher := NewFetcher(FetcherConfig{Cache: cache, Platform: platform, BinaryName: "mycli", Logger: logr.Discard()})

	clients := &spawnedClients{t: t, brokenFirst: true}
	reg := provider.NewRegistry()
	p := NewPool(context.Background(), fetcher, reg, logr.Discard(),
		WithIdleTimeout(0),
		WithClientSpawner(func(string, ...ClientOption) (*Client, error) { return clients.next(), nil }),
	)
	t.Cleanup(p.Shutdown)
	deps := []solution.PluginDependency{{Name: "exec", Kind: solution.PluginKindProvider, Version: "latest"}}

	// The request that starts the plugin is told it died, and nothing of it is
	// left: its providers are unregistered, the entry is dropped, its process
	// is stopped.
	_, err = p.EnsureAndAcquire(context.Background(), deps)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "is dead")
	assert.ErrorIs(t, err, errSpawnTestGone)
	assert.False(t, reg.Has("exec"), "its providers are unregistered")
	assert.False(t, p.Has("exec"), "the entry is dropped")
	assert.Equal(t, 0, p.Stats().Total)
	assert.NoDirExists(t, clients.dir(0), "its process was stopped")

	// The next request starts a fresh process that serves.
	acq, err := p.EnsureAndAcquire(context.Background(), deps)
	require.NoError(t, err)
	defer acq.Release()
	assert.True(t, reg.Has("exec"))
	assert.Equal(t, 2, clients.count(), "one replacement was started")
	assert.Equal(t, 0, p.Stats().Dead)
	assert.DirExists(t, clients.dir(1), "the replacement is running")
}

func TestVersionPool_FailureWhileRegisteringRetiresTheEntry(t *testing.T) {
	t.Parallel()

	fetcher := &fakePluginFetcher{results: []FetchResult{{
		Name:    "exec",
		Kind:    solution.PluginKindProvider,
		Version: "1.0.0",
		Path:    "/fake/plugin",
		Catalog: "official",
	}}}
	reg := provider.NewCompositeRegistry()
	vp := NewVersionPool(context.Background(), fetcher, reg, WithVersionPoolIdleTimeout(0))
	t.Cleanup(vp.Shutdown)
	clients := &spawnedClients{t: t, brokenFirst: true}
	vp.opts.newClient = func(string, ...ClientOption) (pluginClient, error) { return clients.next(), nil }
	registered := func() bool {
		return reg.HasExternal("exec",
			provider.WithCatalogName("official"),
			provider.WithVersionOrConstraint("1.0.0"))
	}
	deps := []solution.PluginDependency{{Name: "exec", Catalog: "official", Version: "1.0.0", Kind: solution.PluginKindProvider}}

	_, err := vp.EnsureAndAcquire(context.Background(), deps)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "is dead")
	assert.ErrorIs(t, err, errSpawnTestGone)
	assert.False(t, registered(), "its providers are unregistered")
	assert.Equal(t, 0, vp.Stats().Total, "the entry is dropped")
	assert.NoDirExists(t, clients.dir(0), "its process was stopped")

	acq, err := vp.EnsureAndAcquire(context.Background(), deps)
	require.NoError(t, err)
	defer acq.Release()
	assert.True(t, registered())
	assert.Equal(t, 2, clients.count(), "one replacement was started")
	assert.Equal(t, 0, vp.Stats().Dead)
	assert.DirExists(t, clients.dir(1), "the replacement is running")
}
