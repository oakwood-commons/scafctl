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
// its first provider is configured. That happens after the provider is
// registered, so a call that fails then is recorded on the entry, and the spawn
// retires the entry with it instead of marking it ready.
//
// The entry is not dropped from the pool until the spawn has torn down the
// client and providers it started. Until then a request for the plugin waits for
// the spawn, so no second process is started alongside the failed one and the
// replacement registers its providers on a clean registry.
//
// The plugin offers two providers so that the spawn can be held with nothing
// locked: the failed call is made while the first provider is configured, and the
// hold is placed when the second provider's descriptor is read, after the first
// provider's wrapper has been released.

const (
	spawnTestPlugin         = "execplugin"
	spawnTestProvider       = "exec"
	spawnTestSecondProvider = "exec2"

	// overlapQuiet is how long the spawn waits, after a request for the plugin
	// has been made, for the request to show that it did not wait for the
	// spawn. A pool that makes the request wait shows nothing, so the whole
	// period passes.
	overlapQuiet = 300 * time.Millisecond

	// overlapFinish bounds how long a request that started a second spawn is
	// given to finish it.
	overlapFinish = 10 * time.Second
)

// errSpawnTestGone is the error a call to a plugin whose process is gone fails with.
var errSpawnTestGone = status.Error(codes.Unavailable, "error reading from server: EOF")

// goneWhileConfiguring is a ProviderPlugin whose process is gone. It makes a call
// to its first provider, through the client, when the pool configures that
// provider; the call fails, as it would for a request that found the provider
// already registered. A plugin that is not broken behaves.
type goneWhileConfiguring struct {
	*MockProviderPlugin
	client *Client
	broken bool
	// holdSpawn, when set, runs when the second provider's descriptor is read,
	// which is after the failed call has returned.
	holdSpawn func()
}

func (g *goneWhileConfiguring) ExecuteProvider(ctx context.Context, name string, input map[string]any) (*provider.Output, error) {
	if g.broken {
		return nil, errSpawnTestGone
	}
	return g.MockProviderPlugin.ExecuteProvider(ctx, name, input)
}

func (g *goneWhileConfiguring) ConfigureProvider(ctx context.Context, name string, cfg ProviderConfig) error {
	if g.broken && name == spawnTestProvider {
		_, _ = g.client.ExecuteProvider(ctx, name, nil)
	}
	return g.MockProviderPlugin.ConfigureProvider(ctx, name, cfg)
}

func (g *goneWhileConfiguring) GetProviderDescriptor(ctx context.Context, name string) (*provider.Descriptor, error) {
	if g.broken && name == spawnTestSecondProvider && g.holdSpawn != nil {
		g.holdSpawn()
	}
	return g.MockProviderPlugin.GetProviderDescriptor(ctx, name)
}

func spawnTestDescriptor(name string) *provider.Descriptor {
	return &provider.Descriptor{
		Name:         name,
		DisplayName:  name,
		Description:  "Provider of a plugin used to test spawning",
		APIVersion:   "v1",
		Version:      semver.MustParse("1.0.0"),
		Capabilities: []provider.Capability{provider.CapabilityFrom},
		Schema:       schemahelper.ObjectSchema(nil, nil),
	}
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
	// holdSpawn runs on the first client, after the call that fails while its
	// first provider is being configured has returned. Set it before the first
	// spawn.
	holdSpawn func()
}

func (s *spawnedClients) next() *Client {
	s.mu.Lock()
	defer s.mu.Unlock()

	first := len(s.dirs) == 0
	impl := &goneWhileConfiguring{
		MockProviderPlugin: &MockProviderPlugin{
			providers: []string{spawnTestProvider, spawnTestSecondProvider},
			descriptors: map[string]*provider.Descriptor{
				spawnTestProvider:       spawnTestDescriptor(spawnTestProvider),
				spawnTestSecondProvider: spawnTestDescriptor(spawnTestSecondProvider),
			},
		},
		broken: s.brokenFirst && first,
	}
	if first {
		impl.holdSpawn = s.holdSpawn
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

// settle lets the spawn carry on once the request has shown what the pool does
// with it. A pool that lets the request start a second spawn alongside the first
// shows it at once, and the request is then given time to finish, so that the
// second spawn has made its registrations before the first spawn's teardown. A
// pool that makes the request wait for the first spawn shows nothing, and settle
// returns after overlapQuiet.
func (r *overlappingRequest) settle(startedAnotherSpawn func() bool) {
	quiet := time.After(overlapQuiet)
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-r.done:
			return
		case <-quiet:
			return
		case <-tick.C:
			if startedAnotherSpawn() {
				select {
				case <-r.done:
				case <-time.After(overlapFinish):
				}
				return
			}
		}
	}
}

// finish waits for the request to finish and gives back what it acquired.
func (r *overlappingRequest) finish(t *testing.T) {
	t.Helper()
	select {
	case <-r.done:
	case <-time.After(overlapFinish):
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

// versionPoolProvider looks a provider up in the VersionPool's registry.
func versionPoolProvider(reg *provider.CompositeRegistry, name string) (provider.Provider, bool) {
	return reg.GetExternal(name,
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
	assert.False(t, reg.Has(spawnTestSecondProvider), "its providers are unregistered")
	assert.False(t, p.Has(spawnTestPlugin), "the entry is dropped")
	assert.Equal(t, 0, p.Stats().Total)
	assert.NoDirExists(t, clients.dir(0), "its process was stopped")

	// The next request starts a fresh process that serves.
	acq, err := p.EnsureAndAcquire(context.Background(), deps)
	require.NoError(t, err)
	defer acq.Release()
	assert.True(t, reg.Has(spawnTestProvider))
	assert.True(t, reg.Has(spawnTestSecondProvider))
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
	clients.holdSpawn = func() {
		overlapping = startOverlappingRequest(func() (func(), error) {
			acq, err := p.EnsureAndAcquire(context.Background(), deps)
			if err != nil {
				return nil, err
			}
			return acq.Release, nil
		})
		overlapping.settle(func() bool { return clients.count() > 1 })
	}

	_, err := p.EnsureAndAcquire(context.Background(), deps)
	require.Error(t, err, "the request that started the failed spawn is told it died")
	overlapping.finish(t)

	// Whatever the second request was told, the next one is served by a live
	// process whose providers are registered and work.
	acq, err := p.EnsureAndAcquire(context.Background(), deps)
	require.NoError(t, err)
	defer acq.Release()
	for _, name := range []string{spawnTestProvider, spawnTestSecondProvider} {
		prov, ok := reg.Get(name)
		require.True(t, ok, "%s is registered", name)
		_, err = prov.Execute(context.Background(), map[string]any{})
		require.NoError(t, err, "%s is served by the replacement", name)
	}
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
	for _, name := range []string{spawnTestProvider, spawnTestSecondProvider} {
		_, ok := versionPoolProvider(reg, name)
		assert.False(t, ok, "%s is unregistered", name)
	}
	assert.Equal(t, 0, vp.Stats().Total, "the entry is dropped")
	assert.NoDirExists(t, clients.dir(0), "its process was stopped")

	acq, err := vp.EnsureAndAcquire(context.Background(), deps)
	require.NoError(t, err)
	defer acq.Release()
	for _, name := range []string{spawnTestProvider, spawnTestSecondProvider} {
		_, ok := versionPoolProvider(reg, name)
		assert.True(t, ok, "%s is registered", name)
	}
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
	clients.holdSpawn = func() {
		overlapping = startOverlappingRequest(func() (func(), error) {
			acq, err := vp.EnsureAndAcquire(context.Background(), deps)
			if err != nil {
				return nil, err
			}
			return acq.Release, nil
		})
		overlapping.settle(func() bool { return clients.count() > 1 })
	}

	_, err := vp.EnsureAndAcquire(context.Background(), deps)
	require.Error(t, err, "the request that started the failed spawn is told it died")
	overlapping.finish(t)

	acq, err := vp.EnsureAndAcquire(context.Background(), deps)
	require.NoError(t, err)
	defer acq.Release()
	for _, name := range []string{spawnTestProvider, spawnTestSecondProvider} {
		prov, ok := versionPoolProvider(reg, name)
		require.True(t, ok, "%s is registered", name)
		_, err = prov.Execute(context.Background(), map[string]any{})
		require.NoError(t, err, "%s is served by the replacement", name)
	}
	assert.Equal(t, 0, vp.Stats().Dead)
	assert.NoDirExists(t, clients.dir(0), "the failed process was stopped")
	assert.Equal(t, 1, clients.live(), "only the replacement is running")
}
