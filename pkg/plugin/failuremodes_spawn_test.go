// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"context"
	"os"
	"sync"
	"testing"
	"time"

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
// its provider is configured. That happens after the provider is registered, so
// a call that fails then is recorded on the entry, and the spawn retires the
// entry with it instead of marking it ready.
//
// The entry is not dropped from the pool until the spawn has torn down the
// client and providers it started. Until then a request for the plugin waits for
// the spawn, so no second process is started alongside the failed one and the
// replacement registers its providers on a clean registry.

const (
	spawnTestPlugin   = "execplugin"
	spawnTestProvider = "exec"

	// overlapWait is how long a request made during a spawn is given to finish
	// before the spawn carries on. A pool that lets a second spawn run alongside
	// the first finishes the request well within it; a pool that makes the
	// request wait for the first spawn uses all of it.
	overlapWait = 300 * time.Millisecond
)

// errSpawnTestGone is the error a call to a plugin whose process is gone fails with.
var errSpawnTestGone = status.Error(codes.Unavailable, "error reading from server: EOF")

// goneWhileConfiguring is a ProviderPlugin whose process is gone. It makes a call
// to its own provider, through the client, when the pool configures that
// provider; the call fails, as it would for a request that found the provider
// already registered. A plugin that is not broken behaves.
type goneWhileConfiguring struct {
	*MockProviderPlugin
	client *Client
	broken bool
	// afterFailure, when set, runs once the failed call has returned.
	afterFailure func()
}

func (g *goneWhileConfiguring) ExecuteProvider(ctx context.Context, name string, input map[string]any) (*provider.Output, error) {
	if g.broken {
		return nil, errSpawnTestGone
	}
	return g.MockProviderPlugin.ExecuteProvider(ctx, name, input)
}

func (g *goneWhileConfiguring) ConfigureProvider(ctx context.Context, name string, cfg ProviderConfig) error {
	if g.broken {
		_, _ = g.client.ExecuteProvider(ctx, name, nil)
		if g.afterFailure != nil {
			g.afterFailure()
		}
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
	// afterFailure runs on the first client, once the call that fails while its
	// provider is being configured has returned. Set it before the first spawn.
	afterFailure func()
}

func (s *spawnedClients) next() *Client {
	s.mu.Lock()
	defer s.mu.Unlock()

	first := len(s.dirs) == 0
	impl := &goneWhileConfiguring{
		MockProviderPlugin: &MockProviderPlugin{
			providers: []string{spawnTestProvider},
			descriptors: map[string]*provider.Descriptor{
				spawnTestProvider: {
					Name:         spawnTestProvider,
					DisplayName:  "Exec",
					Description:  "Exec provider",
					APIVersion:   "v1",
					Version:      semver.MustParse("1.0.0"),
					Capabilities: []provider.Capability{provider.CapabilityFrom},
					Schema:       schemahelper.ObjectSchema(nil, nil),
				},
			},
		},
		broken: s.brokenFirst && first,
	}
	if first {
		impl.afterFailure = s.afterFailure
	}
	client := NewClientFromPlugin(impl, spawnTestPlugin)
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

// live is how many of the clients have not been stopped.
func (s *spawnedClients) live() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, dir := range s.dirs {
		if _, err := os.Stat(dir); err == nil {
			n++
		}
	}
	return n
}

// overlappingRequest is a request for the plugin made from another goroutine
// while the first spawn is still running.
type overlappingRequest struct {
	done    chan struct{}
	release func()
	err     error
}

func startOverlappingRequest(ensure func() (release func(), err error)) *overlappingRequest {
	r := &overlappingRequest{done: make(chan struct{})}
	go func() {
		defer close(r.done)
		r.release, r.err = ensure()
	}()
	return r
}

// settle waits for the request to finish, for at most overlapWait.
func (r *overlappingRequest) settle() {
	select {
	case <-r.done:
	case <-time.After(overlapWait):
	}
}

// finish waits for the request to finish and gives back what it acquired.
func (r *overlappingRequest) finish(t *testing.T) {
	t.Helper()
	select {
	case <-r.done:
	case <-time.After(10 * time.Second):
		t.Fatal("the request made during the spawn did not finish")
	}
	if r.release != nil {
		r.release()
	}
}

func newSpawnPool(t *testing.T, clients *spawnedClients) (*Pool, *provider.Registry, []solution.PluginDependency) {
	t.Helper()
	cache := NewCache(t.TempDir())
	platform := CurrentPlatform()
	_, err := cache.Put(PluginCacheKey(spawnTestPlugin, solution.PluginKindProvider), "1.0.0", platform, []byte("placeholder"))
	require.NoError(t, err)
	fetcher := NewFetcher(FetcherConfig{Cache: cache, Platform: platform, BinaryName: "mycli", Logger: logr.Discard()})

	reg := provider.NewRegistry()
	p := NewPool(context.Background(), fetcher, reg, logr.Discard(),
		WithIdleTimeout(0),
		WithClientSpawner(func(string, ...ClientOption) (*Client, error) { return clients.next(), nil }),
	)
	t.Cleanup(p.Shutdown)
	deps := []solution.PluginDependency{{Name: spawnTestPlugin, Kind: solution.PluginKindProvider, Version: "latest"}}
	return p, reg, deps
}

func newSpawnVersionPool(t *testing.T, clients *spawnedClients) (*VersionPool, *provider.CompositeRegistry, []solution.PluginDependency) {
	t.Helper()
	fetcher := &fakePluginFetcher{results: []FetchResult{{
		Name:    spawnTestPlugin,
		Kind:    solution.PluginKindProvider,
		Version: "1.0.0",
		Path:    "/fake/plugin",
		Catalog: "official",
	}}}
	reg := provider.NewCompositeRegistry()
	vp := NewVersionPool(context.Background(), fetcher, reg, WithVersionPoolIdleTimeout(0))
	t.Cleanup(vp.Shutdown)
	vp.opts.newClient = func(string, ...ClientOption) (pluginClient, error) { return clients.next(), nil }
	deps := []solution.PluginDependency{{Name: spawnTestPlugin, Catalog: "official", Version: "1.0.0", Kind: solution.PluginKindProvider}}
	return vp, reg, deps
}

func registeredInVersionPool(reg *provider.CompositeRegistry) bool {
	return reg.HasExternal(spawnTestProvider,
		provider.WithCatalogName("official"),
		provider.WithVersionOrConstraint("1.0.0"))
}

func TestPool_FailureWhileRegisteringRetiresTheEntry(t *testing.T) {
	t.Parallel()

	clients := &spawnedClients{t: t, brokenFirst: true}
	p, reg, deps := newSpawnPool(t, clients)

	// The request that starts the plugin is told it died, and nothing of it is
	// left: its providers are unregistered, the entry is dropped, its process
	// is stopped.
	_, err := p.EnsureAndAcquire(context.Background(), deps)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "is dead")
	assert.ErrorIs(t, err, errSpawnTestGone)
	assert.False(t, reg.Has(spawnTestProvider), "its providers are unregistered")
	assert.False(t, p.Has(spawnTestPlugin), "the entry is dropped")
	assert.Equal(t, 0, p.Stats().Total)
	assert.NoDirExists(t, clients.dir(0), "its process was stopped")

	// The next request starts a fresh process that serves.
	acq, err := p.EnsureAndAcquire(context.Background(), deps)
	require.NoError(t, err)
	defer acq.Release()
	assert.True(t, reg.Has(spawnTestProvider))
	assert.Equal(t, 2, clients.count(), "one replacement was started")
	assert.Equal(t, 0, p.Stats().Dead)
	assert.DirExists(t, clients.dir(1), "the replacement is running")
}

// A request for the plugin that arrives while the failed spawn is still running
// waits for it instead of starting a second spawn alongside. Two spawns at once
// would register the same providers, and the first one's teardown would remove
// the registrations the second one depends on.
func TestPool_RequestDuringAFailedSpawnGetsAWorkingPlugin(t *testing.T) {
	t.Parallel()

	clients := &spawnedClients{t: t, brokenFirst: true}
	p, reg, deps := newSpawnPool(t, clients)
	var overlapping *overlappingRequest
	clients.afterFailure = func() {
		overlapping = startOverlappingRequest(func() (func(), error) {
			acq, err := p.EnsureAndAcquire(context.Background(), deps)
			if err != nil {
				return nil, err
			}
			return acq.Release, nil
		})
		overlapping.settle()
	}

	_, err := p.EnsureAndAcquire(context.Background(), deps)
	require.Error(t, err, "the request that started the failed spawn is told it died")
	overlapping.finish(t)

	// Whatever the second request was told, the next one is served by a live
	// process whose provider is registered and works.
	acq, err := p.EnsureAndAcquire(context.Background(), deps)
	require.NoError(t, err)
	defer acq.Release()
	prov, ok := reg.Get(spawnTestProvider)
	require.True(t, ok, "the provider is registered")
	_, err = prov.Execute(context.Background(), map[string]any{})
	require.NoError(t, err, "and served by the replacement")
	assert.Equal(t, 0, p.Stats().Dead)
	assert.NoDirExists(t, clients.dir(0), "the failed process was stopped")
	assert.Equal(t, 1, clients.live(), "only the replacement is running")
}

func TestVersionPool_FailureWhileRegisteringRetiresTheEntry(t *testing.T) {
	t.Parallel()

	clients := &spawnedClients{t: t, brokenFirst: true}
	vp, reg, deps := newSpawnVersionPool(t, clients)

	_, err := vp.EnsureAndAcquire(context.Background(), deps)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "is dead")
	assert.ErrorIs(t, err, errSpawnTestGone)
	assert.False(t, registeredInVersionPool(reg), "its providers are unregistered")
	assert.Equal(t, 0, vp.Stats().Total, "the entry is dropped")
	assert.NoDirExists(t, clients.dir(0), "its process was stopped")

	acq, err := vp.EnsureAndAcquire(context.Background(), deps)
	require.NoError(t, err)
	defer acq.Release()
	assert.True(t, registeredInVersionPool(reg))
	assert.Equal(t, 2, clients.count(), "one replacement was started")
	assert.Equal(t, 0, vp.Stats().Dead)
	assert.DirExists(t, clients.dir(1), "the replacement is running")
}

// See TestPool_RequestDuringAFailedSpawnGetsAWorkingPlugin.
func TestVersionPool_RequestDuringAFailedSpawnGetsAWorkingPlugin(t *testing.T) {
	t.Parallel()

	clients := &spawnedClients{t: t, brokenFirst: true}
	vp, reg, deps := newSpawnVersionPool(t, clients)
	var overlapping *overlappingRequest
	clients.afterFailure = func() {
		overlapping = startOverlappingRequest(func() (func(), error) {
			acq, err := vp.EnsureAndAcquire(context.Background(), deps)
			if err != nil {
				return nil, err
			}
			return acq.Release, nil
		})
		overlapping.settle()
	}

	_, err := vp.EnsureAndAcquire(context.Background(), deps)
	require.Error(t, err, "the request that started the failed spawn is told it died")
	overlapping.finish(t)

	acq, err := vp.EnsureAndAcquire(context.Background(), deps)
	require.NoError(t, err)
	defer acq.Release()
	prov, ok := reg.GetExternal(spawnTestProvider,
		provider.WithCatalogName("official"),
		provider.WithVersionOrConstraint("1.0.0"))
	require.True(t, ok, "the provider is registered")
	_, err = prov.Execute(context.Background(), map[string]any{})
	require.NoError(t, err, "and served by the replacement")
	assert.Equal(t, 0, vp.Stats().Dead)
	assert.NoDirExists(t, clients.dir(0), "the failed process was stopped")
	assert.Equal(t, 1, clients.live(), "only the replacement is running")
}
