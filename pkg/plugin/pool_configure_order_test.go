// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// These tests pin the order in which a Pool makes a plugin's providers
// available, on both of its spawn paths (the fetcher-backed Pool.spawn and the
// cache-only Pool.spawnCacheEntry that EnsureProvider uses without a fetcher):
// each provider is configured first and registered second, so a caller that
// finds a provider in the registry can rely on it being configured, and a
// provider that fails to configure never appears there at all.

const configureOrderTimeout = 10 * time.Second

// configureGatePlugin is a pooled provider plugin whose ConfigureProvider can
// block until released or fail, so a test can inspect the registry while
// configuration is still in flight.
type configureGatePlugin struct {
	*stubPoolProviderPlugin

	// entered is closed when ConfigureProvider is first called.
	entered chan struct{}

	// release, when non-nil, holds ConfigureProvider until it is closed.
	release chan struct{}

	// err is what ConfigureProvider returns once it is let go.
	err error

	once       sync.Once
	configured atomic.Int32
}

func newConfigureGatePlugin(stub *stubPoolProviderPlugin) *configureGatePlugin {
	return &configureGatePlugin{stubPoolProviderPlugin: stub, entered: make(chan struct{})}
}

func (p *configureGatePlugin) ConfigureProvider(ctx context.Context, _ string, _ ProviderConfig) error {
	p.configured.Add(1)
	p.once.Do(func() { close(p.entered) })
	if p.release != nil {
		select {
		case <-p.release:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return p.err
}

// newConfigureOrderPool returns a Pool that spawns plug for the dependency it
// also returns, backed by a cache-only fetcher so no process is started.
func newConfigureOrderPool(t *testing.T, plug ProviderPlugin) (*Pool, *provider.Registry, solution.PluginDependency) {
	t.Helper()
	const name = "acme-echo"
	platform := CurrentPlatform()
	cache := NewCache(t.TempDir())
	_, err := cache.Put(PluginCacheKey(name, solution.PluginKindProvider), "1.0.0", platform, []byte("bin"))
	require.NoError(t, err)

	reg := provider.NewRegistry()
	pool := NewPool(
		context.Background(),
		NewFetcher(FetcherConfig{Cache: cache, Platform: platform, BinaryName: "mycli", Logger: logr.Discard()}),
		reg,
		logr.Discard(),
		WithIdleTimeout(0),
		WithClientSpawner(func(string, ...ClientOption) (*Client, error) {
			return NewClientFromPlugin(plug, name), nil
		}),
	)
	t.Cleanup(pool.Shutdown)
	return pool, reg, solution.PluginDependency{Name: name, Kind: solution.PluginKindProvider}
}

// newCacheOnlyConfigureOrderPool returns a Pool with no fetcher, so
// EnsureProvider resolves the plugin from the local cache and spawns plug.
func newCacheOnlyConfigureOrderPool(t *testing.T, plug ProviderPlugin) (*Pool, *provider.Registry, PoolProviderOptions) {
	t.Helper()
	const name = "acme-echo"
	cacheDir := t.TempDir()
	_, err := NewCache(cacheDir).Put(name, "1.0.0", CurrentPlatform(), []byte("bin"))
	require.NoError(t, err)

	reg := provider.NewRegistry()
	pool := NewPool(context.Background(), nil, reg, logr.Discard(), WithIdleTimeout(0),
		WithClientSpawner(func(string, ...ClientOption) (*Client, error) {
			return NewClientFromPlugin(plug, name), nil
		}))
	t.Cleanup(pool.Shutdown)
	return pool, reg, PoolProviderOptions{Name: name, CacheDir: cacheDir}
}

// assertRegisteredOnlyAfterConfigure runs ensure while plug's Configure is held
// open and checks that the provider is absent from reg until Configure returns.
// A resolver looking the provider up while Configure is running would Execute
// against a plugin that has not yet been told how to reach the host.
func assertRegisteredOnlyAfterConfigure(t *testing.T, plug *configureGatePlugin, reg *provider.Registry, ensure func() error) {
	t.Helper()
	plug.release = make(chan struct{})

	done := make(chan error, 1)
	go func() { done <- ensure() }()

	select {
	case <-plug.entered:
	case <-time.After(configureOrderTimeout):
		t.Fatal("the plugin was never asked to configure its provider")
	}

	assert.False(t, reg.Has("acme-echo"), "the provider is not registered while Configure is still running")
	select {
	case err := <-done:
		t.Fatalf("the pool returned before Configure finished: %v", err)
	default:
	}

	close(plug.release)
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(configureOrderTimeout):
		t.Fatal("the pool did not return after Configure finished")
	}
	assert.True(t, reg.Has("acme-echo"), "the provider is registered once it is configured")
	assert.Equal(t, int32(1), plug.configured.Load(), "the provider was configured exactly once")
}

func TestPool_Spawn_RegistersOnlyAfterConfigure(t *testing.T) {
	plug := newConfigureGatePlugin(&stubPoolProviderPlugin{name: "acme-echo", version: "1.0.0"})
	pool, reg, dep := newConfigureOrderPool(t, plug)

	assertRegisteredOnlyAfterConfigure(t, plug, reg, func() error {
		acq, err := pool.EnsureAndAcquire(context.Background(), []solution.PluginDependency{dep})
		if err == nil {
			acq.Release()
		}
		return err
	})
}

func TestPool_EnsureProvider_CacheOnlyRegistersOnlyAfterConfigure(t *testing.T) {
	plug := newConfigureGatePlugin(&stubPoolProviderPlugin{name: "acme-echo", version: "1.0.0"})
	pool, reg, opts := newCacheOnlyConfigureOrderPool(t, plug)

	assertRegisteredOnlyAfterConfigure(t, plug, reg, func() error {
		rel, _, err := pool.EnsureProvider(context.Background(), opts)
		if err == nil {
			rel()
		}
		return err
	})
}

func TestPool_Spawn_ConfigureFailureLeavesNoRegistration(t *testing.T) {
	plug := newConfigureGatePlugin(&stubPoolProviderPlugin{name: "acme-echo", version: "1.0.0"})
	plug.err = errors.New("configure refused")
	pool, reg, dep := newConfigureOrderPool(t, plug)

	acq, err := pool.EnsureAndAcquire(context.Background(), []solution.PluginDependency{dep})
	require.NoError(t, err, "the plugin itself loaded; only its provider was skipped")
	defer acq.Release()

	assert.Equal(t, int32(1), plug.configured.Load())
	assert.False(t, reg.Has("acme-echo"), "a provider that failed to configure is never registered")
	assert.Empty(t, pool.ProvidersForPlugin("acme-echo"), "the pool does not claim a provider it did not register")
}

func TestPool_EnsureProvider_CacheOnlyConfigureFailureLeavesNoRegistration(t *testing.T) {
	plug := newConfigureGatePlugin(&stubPoolProviderPlugin{name: "acme-echo", version: "1.0.0"})
	plug.err = errors.New("configure refused")
	pool, reg, opts := newCacheOnlyConfigureOrderPool(t, plug)

	rel, _, err := pool.EnsureProvider(context.Background(), opts)
	require.NoError(t, err, "the plugin itself loaded; only its provider was skipped")
	defer rel()

	assert.Equal(t, int32(1), plug.configured.Load())
	assert.False(t, reg.Has("acme-echo"), "a provider that failed to configure is never registered")
	assert.Empty(t, pool.ProvidersForPlugin("acme-echo"), "the pool does not claim a provider it did not register")
}

// A provider the pool could not register because another plugin already owns
// the name was still configured first, and the pool must neither claim it nor
// retract the other plugin's registration when it shuts down.
func TestPool_Spawn_NameTakenAfterConfigureIsSkipped(t *testing.T) {
	plug := newConfigureGatePlugin(&stubPoolProviderPlugin{
		name: "acme-echo", providers: []string{"taken"}, version: "1.0.0",
	})
	pool, reg, dep := newConfigureOrderPool(t, plug)

	owner, err := NewProviderWrapper(NewClientFromPlugin(&stubPoolProviderPlugin{name: "taken", version: "9.0.0"}, "taken"), "taken")
	require.NoError(t, err)
	require.NoError(t, reg.Register(owner))

	acq, err := pool.EnsureAndAcquire(context.Background(), []solution.PluginDependency{dep})
	require.NoError(t, err)
	acq.Release()

	assert.Equal(t, int32(1), plug.configured.Load(), "the provider was configured before registration was attempted")
	assert.Empty(t, pool.ProvidersForPlugin("acme-echo"), "the pool did not claim the name another plugin owns")
	got, ok := reg.Get("taken")
	require.True(t, ok)
	assert.Equal(t, "9.0.0", got.Descriptor().Version.String(), "the existing owner is untouched")

	pool.Shutdown()
	assert.True(t, reg.Has("taken"), "shutting the pool down does not retract another plugin's provider")
}
