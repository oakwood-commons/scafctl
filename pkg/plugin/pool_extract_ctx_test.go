// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"context"
	"sync"
	"testing"

	"github.com/go-logr/logr"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// parityPooledPlugin is a pooled plugin whose provider declares its own
// dependency extraction. ConfigureProvider and ExtractDependencies report that
// they started and then wait to be released, which lets a test hold a spawn open
// with the provider already registered, and a call in flight when the spawn ends.
type parityPooledPlugin struct {
	*stubPoolProviderPlugin
	configured       chan context.Context
	extracting       chan struct{}
	configureGate    chan struct{}
	extractGate      chan struct{}
	releaseConfigure func()
	releaseExtract   func()
}

func newParityPooledPlugin(t *testing.T, name string) *parityPooledPlugin {
	t.Helper()

	configureGate, extractGate := make(chan struct{}), make(chan struct{})
	p := &parityPooledPlugin{
		stubPoolProviderPlugin: &stubPoolProviderPlugin{name: name, version: "1.0.0"},
		configured:             make(chan context.Context, 1),
		extracting:             make(chan struct{}, 1),
		configureGate:          configureGate,
		extractGate:            extractGate,
		releaseConfigure:       sync.OnceFunc(func() { close(configureGate) }),
		releaseExtract:         sync.OnceFunc(func() { close(extractGate) }),
	}
	t.Cleanup(func() {
		p.releaseConfigure()
		p.releaseExtract()
	})
	return p
}

func (p *parityPooledPlugin) GetProviderDescriptor(ctx context.Context, providerName string) (*provider.Descriptor, error) {
	desc, err := p.stubPoolProviderPlugin.GetProviderDescriptor(ctx, providerName)
	if err != nil {
		return nil, err
	}
	desc.ExtractDependencies = func(map[string]any) []string { return nil }
	return desc, nil
}

func (p *parityPooledPlugin) ConfigureProvider(ctx context.Context, _ string, _ ProviderConfig) error {
	p.configured <- ctx
	<-p.configureGate
	return nil
}

func (p *parityPooledPlugin) ExtractDependencies(ctx context.Context, _ string, _ map[string]any) ([]string, error) {
	p.extracting <- struct{}{}
	<-p.extractGate
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return []string{"dep"}, nil
}

// parityExtractAcrossSpawnEnd starts a dependency extraction on a provider a
// pool is registering, lets the spawn end while the call is in flight, and
// expects the plugin's own result. The spawn registers the provider and then
// configures it, which blocks in the plugin; taking the pool's lock there keeps
// the spawn from finishing until the call has started.
func parityExtractAcrossSpawnEnd(t *testing.T, pool *Pool, reg *provider.Registry, plug *parityPooledPlugin, name string) {
	t.Helper()

	spawnCtx := parityReceive(t, plug.configured, "the spawn to configure the provider")
	pool.mu.Lock()
	unlock := sync.OnceFunc(pool.mu.Unlock)
	defer unlock()
	plug.releaseConfigure()

	registered, ok := reg.Get(name)
	require.True(t, ok)
	done := parityExtractAsync(registered)
	parityReceive(t, plug.extracting, "the extraction call to start")

	unlock()
	parityReceive(t, spawnCtx.Done(), "the spawn to end")
	plug.releaseExtract()

	assert.Equal(t, []string{"dep"}, parityReceive(t, done, "extraction to end"))
}

// A request can start a dependency extraction on a provider a pool has just
// registered, while the spawn that registered it is still running. The spawn
// context ends when the spawn does, and the call must survive that.
func TestPool_ExtractionSurvivesTheEndOfTheSpawn(t *testing.T) {
	t.Parallel()

	t.Run("pool loading from the cache", func(t *testing.T) {
		t.Parallel()

		cacheDir := t.TempDir()
		_, err := NewCache(cacheDir).Put("parity-ext", "1.0.0", CurrentPlatform(), []byte("v1"))
		require.NoError(t, err)

		plug := newParityPooledPlugin(t, "parity-ext")
		reg := provider.NewRegistry()
		pool := NewPool(context.Background(), nil, reg, logr.Discard(), WithIdleTimeout(0),
			WithClientSpawner(func(string, ...ClientOption) (*Client, error) {
				return NewClientFromPlugin(plug, "parity-ext"), nil
			}),
		)
		defer pool.Shutdown()

		ensured := make(chan error, 1)
		go func() {
			release, _, ensureErr := pool.EnsureProvider(context.Background(), PoolProviderOptions{Name: "parity-ext", CacheDir: cacheDir})
			if ensureErr == nil {
				release()
			}
			ensured <- ensureErr
		}()

		parityExtractAcrossSpawnEnd(t, pool, reg, plug, "parity-ext")
		require.NoError(t, parityReceive(t, ensured, "EnsureProvider to return"))
	})

	t.Run("pool fetching through its fetcher", func(t *testing.T) {
		t.Parallel()

		cache := NewCache(t.TempDir())
		platform := CurrentPlatform()
		_, err := cache.Put(PluginCacheKey("parity-ext", solution.PluginKindProvider), "1.0.0", platform, []byte("v1"))
		require.NoError(t, err)

		plug := newParityPooledPlugin(t, "parity-ext")
		reg := provider.NewRegistry()
		fetcher := NewFetcher(FetcherConfig{Cache: cache, Platform: platform, BinaryName: "mycli", Logger: logr.Discard()})
		pool := NewPool(context.Background(), fetcher, reg, logr.Discard(), WithIdleTimeout(0),
			WithClientSpawner(func(string, ...ClientOption) (*Client, error) {
				return NewClientFromPlugin(plug, "parity-ext"), nil
			}),
		)
		defer pool.Shutdown()

		ensured := make(chan error, 1)
		go func() {
			ensured <- pool.Ensure(context.Background(), []solution.PluginDependency{{Name: "parity-ext", Kind: solution.PluginKindProvider}})
		}()

		parityExtractAcrossSpawnEnd(t, pool, reg, plug, "parity-ext")
		require.NoError(t, parityReceive(t, ensured, "Ensure to return"))
	})

	t.Run("version pool", func(t *testing.T) {
		t.Parallel()

		plug := newParityPooledPlugin(t, "parity-ext")
		registry := &fakeProviderRegistry{}
		vp := NewVersionPool(context.Background(), nil, registry)
		t.Cleanup(vp.Shutdown)

		spawnCtx, endSpawn := vp.newSpawnContext(context.Background())
		defer endSpawn()
		registered := make(chan []string, 1)
		go func() {
			registered <- vp.registerProviders(spawnCtx, &poolEntry{}, NewClientFromPlugin(plug, "parity-ext"), []string{"parity-ext"})
		}()

		parityReceive(t, plug.configured, "the pool to configure the provider")
		plug.releaseConfigure()

		registry.mu.Lock()
		require.Len(t, registry.registered, 1)
		prov := registry.registered[0]
		registry.mu.Unlock()
		done := parityExtractAsync(prov)
		parityReceive(t, plug.extracting, "the extraction call to start")
		assert.Equal(t, []string{"parity-ext"}, parityReceive(t, registered, "registration to end"))

		endSpawn()
		plug.releaseExtract()

		assert.Equal(t, []string{"dep"}, parityReceive(t, done, "extraction to end"))
	})
}
