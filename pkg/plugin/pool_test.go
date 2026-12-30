// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/go-logr/logr"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/schemahelper"
	"github.com/oakwood-commons/scafctl/pkg/runmode"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewPool(t *testing.T) {
	reg := provider.NewRegistry()
	p := NewPool(context.Background(), nil, reg, logr.Discard())
	defer p.Shutdown()

	assert.NotNil(t, p)
	assert.False(t, p.closed)
	assert.Empty(t, p.entries)
}

func TestNewPool_Options(t *testing.T) {
	reg := provider.NewRegistry()
	p := NewPool(context.Background(), nil, reg, logr.Discard(),
		WithIdleTimeout(10*time.Minute),
		WithMaxPlugins(100),
		WithHealthCheckInterval(time.Minute),
	)
	defer p.Shutdown()

	assert.Equal(t, 10*time.Minute, p.opts.idleTimeout)
	assert.Equal(t, 100, p.opts.maxPlugins)
	assert.Equal(t, time.Minute, p.opts.healthInterval)
}

func TestNewPool_WithClientOptions(t *testing.T) {
	reg := provider.NewRegistry()
	opt1 := WithSanitizedEnv()
	p := NewPool(context.Background(), nil, reg, logr.Discard(),
		WithIdleTimeout(0),
		WithClientOptions(opt1),
	)
	defer p.Shutdown()

	assert.Len(t, p.opts.clientOpts, 1)
}

func TestNewPool_WithClientOptions_Multiple(t *testing.T) {
	reg := provider.NewRegistry()
	opt1 := WithSanitizedEnv()
	opt2 := WithSanitizedEnv()
	p := NewPool(context.Background(), nil, reg, logr.Discard(),
		WithIdleTimeout(0),
		WithClientOptions(opt1, opt2),
	)
	defer p.Shutdown()

	assert.Len(t, p.opts.clientOpts, 2)
}

func TestNewPool_WithSanitizeEnv(t *testing.T) {
	reg := provider.NewRegistry()

	t.Run("defaults to true", func(t *testing.T) {
		p := NewPool(context.Background(), nil, reg, logr.Discard())
		defer p.Shutdown()
		assert.True(t, p.SanitizeEnv())
	})

	t.Run("can be disabled", func(t *testing.T) {
		p := NewPool(context.Background(), nil, reg, logr.Discard(), WithSanitizeEnv(false))
		defer p.Shutdown()
		assert.False(t, p.SanitizeEnv())
	})

	t.Run("can be explicitly enabled", func(t *testing.T) {
		p := NewPool(context.Background(), nil, reg, logr.Discard(), WithSanitizeEnv(true))
		defer p.Shutdown()
		assert.True(t, p.SanitizeEnv())
	})
}

func TestNewPool_WithBaseProviderConfig(t *testing.T) {
	reg := provider.NewRegistry()

	t.Run("defaults to empty base config", func(t *testing.T) {
		p := NewPool(context.Background(), nil, reg, logr.Discard())
		defer p.Shutdown()
		assert.Empty(t, p.opts.baseConfig.BinaryName)
		assert.Nil(t, p.opts.baseConfig.Settings)
	})

	t.Run("stores the provided base config", func(t *testing.T) {
		base := ProviderConfig{
			BinaryName: "mycli",
			Settings: map[string]json.RawMessage{
				"metadata": json.RawMessage(`{"entrypoint":"mcp"}`),
			},
		}
		p := NewPool(context.Background(), nil, reg, logr.Discard(), WithBaseProviderConfig(base))
		defer p.Shutdown()
		assert.Equal(t, "mycli", p.opts.baseConfig.BinaryName)
		assert.Equal(t, base.Settings, p.opts.baseConfig.Settings)
	})

	t.Run("clones the caller's settings map on store", func(t *testing.T) {
		base := ProviderConfig{
			BinaryName: "mycli",
			Settings: map[string]json.RawMessage{
				"metadata": json.RawMessage(`{"entrypoint":"mcp"}`),
			},
		}
		p := NewPool(context.Background(), nil, reg, logr.Discard(), WithBaseProviderConfig(base))
		defer p.Shutdown()

		// Mutating the caller's map (and the underlying value bytes) after
		// construction must not affect the pool.
		base.Settings["metadata"][0] = 'X'
		base.Settings["metadata"] = json.RawMessage(`{"entrypoint":"tampered"}`)
		base.Settings["injected"] = json.RawMessage(`true`)

		stored := p.opts.baseConfig.Settings
		assert.Equal(t, json.RawMessage(`{"entrypoint":"mcp"}`), stored["metadata"])
		assert.NotContains(t, stored, "injected")
	})

	t.Run("BaseProviderConfig returns a deep clone", func(t *testing.T) {
		base := ProviderConfig{
			BinaryName: "mycli",
			Settings: map[string]json.RawMessage{
				"metadata": json.RawMessage(`{"entrypoint":"mcp"}`),
			},
		}
		p := NewPool(context.Background(), nil, reg, logr.Discard(), WithBaseProviderConfig(base))
		defer p.Shutdown()

		// Mutating the returned map entry or its bytes must not affect the pool.
		got := p.BaseProviderConfig()
		got.Settings["metadata"][0] = 'X'
		got.Settings["metadata"] = json.RawMessage(`{"entrypoint":"tampered"}`)

		assert.Equal(t, json.RawMessage(`{"entrypoint":"mcp"}`), p.opts.baseConfig.Settings["metadata"])
	})
}

func TestPool_BaseEntrypoint(t *testing.T) {
	reg := provider.NewRegistry()

	t.Run("empty when no base config", func(t *testing.T) {
		p := NewPool(context.Background(), nil, reg, logr.Discard())
		defer p.Shutdown()
		assert.Empty(t, p.BaseEntrypoint())
	})

	t.Run("empty when metadata key absent", func(t *testing.T) {
		base := ProviderConfig{
			BinaryName: "mycli",
			Settings: map[string]json.RawMessage{
				"httpClient": json.RawMessage(`{"allowPrivateIPs":true}`),
			},
		}
		p := NewPool(context.Background(), nil, reg, logr.Discard(), WithBaseProviderConfig(base))
		defer p.Shutdown()
		assert.Empty(t, p.BaseEntrypoint())
	})

	t.Run("empty when entrypoint field absent", func(t *testing.T) {
		base := ProviderConfig{
			Settings: map[string]json.RawMessage{
				"metadata": json.RawMessage(`{"version":"1.2.3"}`),
			},
		}
		p := NewPool(context.Background(), nil, reg, logr.Discard(), WithBaseProviderConfig(base))
		defer p.Shutdown()
		assert.Empty(t, p.BaseEntrypoint())
	})

	t.Run("empty when metadata is malformed", func(t *testing.T) {
		base := ProviderConfig{
			Settings: map[string]json.RawMessage{
				"metadata": json.RawMessage(`not-json`),
			},
		}
		p := NewPool(context.Background(), nil, reg, logr.Discard(), WithBaseProviderConfig(base))
		defer p.Shutdown()
		assert.Empty(t, p.BaseEntrypoint())
	})

	t.Run("returns the declared entrypoint", func(t *testing.T) {
		base := ProviderConfig{
			Settings: map[string]json.RawMessage{
				"metadata": json.RawMessage(`{"entrypoint":"mcp"}`),
			},
		}
		p := NewPool(context.Background(), nil, reg, logr.Discard(), WithBaseProviderConfig(base))
		defer p.Shutdown()
		assert.Equal(t, "mcp", p.BaseEntrypoint())
	})
}

func TestPool_SetBaseProviderConfigIfAbsent(t *testing.T) {
	reg := provider.NewRegistry()

	newBase := func(entrypoint string) ProviderConfig {
		return ProviderConfig{
			BinaryName: "mycli",
			Settings: map[string]json.RawMessage{
				"metadata": json.RawMessage(fmt.Sprintf(`{"entrypoint":%q}`, entrypoint)),
			},
		}
	}

	t.Run("applies when no entrypoint is present", func(t *testing.T) {
		p := NewPool(context.Background(), nil, reg, logr.Discard())
		defer p.Shutdown()

		applied := p.SetBaseProviderConfigIfAbsent(newBase("mcp"))
		assert.True(t, applied)
		assert.Equal(t, "mcp", p.BaseEntrypoint())
		assert.Equal(t, "mycli", p.BaseProviderConfig().BinaryName)
	})

	t.Run("no-op when an entrypoint is already declared", func(t *testing.T) {
		p := NewPool(context.Background(), nil, reg, logr.Discard(), WithBaseProviderConfig(newBase("api")))
		defer p.Shutdown()

		applied := p.SetBaseProviderConfigIfAbsent(newBase("mcp"))
		assert.False(t, applied)
		assert.Equal(t, "api", p.BaseEntrypoint(), "existing entrypoint must win")
	})

	t.Run("no-op after a plugin has been loaded", func(t *testing.T) {
		p := NewPool(context.Background(), nil, reg, logr.Discard())
		defer p.Shutdown()

		// Simulate a loaded plugin: any entry means a plugin was already
		// Configure'd with the current (empty) base config.
		p.mu.Lock()
		p.entries["dummy"] = &poolEntry{}
		p.mu.Unlock()

		applied := p.SetBaseProviderConfigIfAbsent(newBase("mcp"))
		assert.False(t, applied)
		assert.Empty(t, p.BaseEntrypoint())
	})

	t.Run("no-op after shutdown", func(t *testing.T) {
		p := NewPool(context.Background(), nil, reg, logr.Discard())
		p.Shutdown()

		applied := p.SetBaseProviderConfigIfAbsent(newBase("mcp"))
		assert.False(t, applied)
	})

	t.Run("preserves unrelated settings and existing binary name on merge", func(t *testing.T) {
		base := ProviderConfig{
			BinaryName: "embedder-cli",
			Settings: map[string]json.RawMessage{
				"httpClient": json.RawMessage(`{"allowPrivateIPs":true}`),
			},
		}
		p := NewPool(context.Background(), nil, reg, logr.Discard(), WithBaseProviderConfig(base))
		defer p.Shutdown()

		// The pool has settings but no entrypoint -- the merge must add the
		// entrypoint without discarding httpClient or overwriting the name.
		applied := p.SetBaseProviderConfigIfAbsent(newBase("mcp"))
		assert.True(t, applied)

		got := p.BaseProviderConfig()
		assert.Equal(t, "mcp", p.BaseEntrypoint(), "entrypoint should be added")
		assert.Equal(t, "embedder-cli", got.BinaryName, "existing binary name must be preserved")
		assert.Equal(t, json.RawMessage(`{"allowPrivateIPs":true}`), got.Settings["httpClient"],
			"unrelated settings must be preserved")
	})

	t.Run("adopts incoming binary name when pool has none", func(t *testing.T) {
		base := ProviderConfig{
			Settings: map[string]json.RawMessage{
				"httpClient": json.RawMessage(`{"allowPrivateIPs":true}`),
			},
		}
		p := NewPool(context.Background(), nil, reg, logr.Discard(), WithBaseProviderConfig(base))
		defer p.Shutdown()

		require.True(t, p.SetBaseProviderConfigIfAbsent(newBase("mcp")))
		assert.Equal(t, "mycli", p.BaseProviderConfig().BinaryName)
	})

	t.Run("deep-clones the provided config", func(t *testing.T) {
		p := NewPool(context.Background(), nil, reg, logr.Discard())
		defer p.Shutdown()

		base := newBase("mcp")
		require.True(t, p.SetBaseProviderConfigIfAbsent(base))

		// Mutating the caller's map/bytes afterward must not affect the pool.
		base.Settings["metadata"][0] = 'X'
		base.Settings["injected"] = json.RawMessage(`true`)

		assert.Equal(t, "mcp", p.BaseEntrypoint())
		assert.NotContains(t, p.BaseProviderConfig().Settings, "injected")
	})

	t.Run("concurrent callers apply exactly once", func(t *testing.T) {
		p := NewPool(context.Background(), nil, reg, logr.Discard())
		defer p.Shutdown()

		const goroutines = 16
		var applies atomic.Int32
		var wg sync.WaitGroup
		wg.Add(goroutines)
		for i := 0; i < goroutines; i++ {
			go func() {
				defer wg.Done()
				if p.SetBaseProviderConfigIfAbsent(newBase("mcp")) {
					applies.Add(1)
				}
			}()
		}
		wg.Wait()

		assert.Equal(t, int32(1), applies.Load(), "exactly one caller must apply the config")
		assert.Equal(t, "mcp", p.BaseEntrypoint())
	})
}

func TestBuildSpawnClientOpts(t *testing.T) {
	// applyOpts applies a slice of ClientOption to a fresh clientOptions struct
	// and returns the result for assertion.
	applyOpts := func(opts []ClientOption) clientOptions {
		var co clientOptions
		for _, o := range opts {
			o(&co)
		}
		return co
	}

	t.Run("sanitize true prepends WithSanitizedEnv", func(t *testing.T) {
		extra := []ClientOption{WithDebugLogging()} // dummy extra opt
		opts := buildSpawnClientOpts(true, extra)
		assert.Len(t, opts, 2)
		// First option should set sanitizeEnv.
		var first clientOptions
		opts[0](&first)
		assert.True(t, first.sanitizeEnv, "first option must set sanitizeEnv")
		// All opts applied should have both flags.
		co := applyOpts(opts)
		assert.True(t, co.sanitizeEnv)
		assert.True(t, co.debugLog)
	})

	t.Run("sanitize false does not prepend", func(t *testing.T) {
		extra := []ClientOption{WithDebugLogging()}
		opts := buildSpawnClientOpts(false, extra)
		assert.Len(t, opts, 1)
		co := applyOpts(opts)
		assert.False(t, co.sanitizeEnv, "sanitizeEnv must not be set")
		assert.True(t, co.debugLog)
	})

	t.Run("sanitize true with no extras", func(t *testing.T) {
		opts := buildSpawnClientOpts(true, nil)
		assert.Len(t, opts, 1)
		co := applyOpts(opts)
		assert.True(t, co.sanitizeEnv)
	})

	t.Run("sanitize false with no extras", func(t *testing.T) {
		opts := buildSpawnClientOpts(false, nil)
		assert.Empty(t, opts)
	})

	t.Run("sanitize true with multiple extras", func(t *testing.T) {
		extra := []ClientOption{WithDebugLogging(), WithDebugLogging()}
		opts := buildSpawnClientOpts(true, extra)
		assert.Len(t, opts, 3)
		// First must be the sanitize option.
		var first clientOptions
		opts[0](&first)
		assert.True(t, first.sanitizeEnv)
		assert.False(t, first.debugLog, "first option must only set sanitizeEnv")
	})
}

func TestPool_Adopt(t *testing.T) {
	reg := provider.NewRegistry()
	p := NewPool(context.Background(), nil, reg, logr.Discard(), WithIdleTimeout(0))
	defer p.Shutdown()

	mockClient := &Client{name: "test-plugin", path: "/fake/path"}
	dep := solution.PluginDependency{Name: "test-plugin", Kind: solution.PluginKindProvider}

	p.Adopt("test-plugin", mockClient, dep, nil)

	p.mu.Lock()
	entry, ok := p.entries["test-plugin"]
	p.mu.Unlock()

	require.True(t, ok)
	assert.Equal(t, entryReady, entry.state)
	assert.Equal(t, mockClient, entry.client)
}

func TestPool_Adopt_ClosedPool(t *testing.T) {
	reg := provider.NewRegistry()
	p := NewPool(context.Background(), nil, reg, logr.Discard(), WithIdleTimeout(0))
	p.Shutdown()

	mockClient := &Client{name: "test-plugin", path: "/fake/path"}
	dep := solution.PluginDependency{Name: "test-plugin", Kind: solution.PluginKindProvider}

	p.Adopt("test-plugin", mockClient, dep, nil)

	p.mu.Lock()
	_, ok := p.entries["test-plugin"]
	p.mu.Unlock()
	assert.False(t, ok)
}

func TestPool_Ensure_AlreadyRegistered(t *testing.T) {
	reg := provider.NewRegistry()
	reg.MarkKnown("existing-provider")

	p := NewPool(context.Background(), nil, reg, logr.Discard(), WithIdleTimeout(0))
	defer p.Shutdown()

	deps := []solution.PluginDependency{
		{Name: "existing-provider", Kind: solution.PluginKindProvider},
	}

	err := p.Ensure(context.Background(), deps)
	assert.NoError(t, err)

	// No entry created in pool
	p.mu.Lock()
	assert.Empty(t, p.entries)
	p.mu.Unlock()
}

func TestPool_Ensure_ClosedPool(t *testing.T) {
	reg := provider.NewRegistry()
	p := NewPool(context.Background(), nil, reg, logr.Discard(), WithIdleTimeout(0))
	p.Shutdown()

	deps := []solution.PluginDependency{
		{Name: "some-plugin", Kind: solution.PluginKindProvider},
	}

	err := p.Ensure(context.Background(), deps)
	assert.ErrorIs(t, err, ErrPoolClosed)
}

func TestPool_Ensure_PoolFull(t *testing.T) {
	reg := provider.NewRegistry()
	p := NewPool(context.Background(), nil, reg, logr.Discard(), WithIdleTimeout(0), WithMaxPlugins(1))
	defer p.Shutdown()

	// Adopt one plugin to fill the pool
	mockClient := &Client{name: "first", path: "/fake"}
	p.Adopt("first", mockClient, solution.PluginDependency{Name: "first", Kind: solution.PluginKindProvider}, nil)

	// Try to ensure a second plugin — should fail
	deps := []solution.PluginDependency{
		{Name: "second", Kind: solution.PluginKindProvider},
	}
	err := p.Ensure(context.Background(), deps)
	assert.ErrorIs(t, err, ErrPoolFull)
}

func TestPool_Ensure_NilFetcher(t *testing.T) {
	reg := provider.NewRegistry()
	p := NewPool(context.Background(), nil, reg, logr.Discard(), WithIdleTimeout(0))
	defer p.Shutdown()

	deps := []solution.PluginDependency{
		{Name: "needs-fetch", Kind: solution.PluginKindProvider},
	}

	err := p.Ensure(context.Background(), deps)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "fetcher not available")
}

func TestPool_Ensure_SkipsNonProvider(t *testing.T) {
	reg := provider.NewRegistry()
	p := NewPool(context.Background(), nil, reg, logr.Discard(), WithIdleTimeout(0))
	defer p.Shutdown()

	deps := []solution.PluginDependency{
		{Name: "auth-thing", Kind: solution.PluginKindAuthHandler},
	}

	err := p.Ensure(context.Background(), deps)
	assert.NoError(t, err)

	p.mu.Lock()
	assert.Empty(t, p.entries)
	p.mu.Unlock()
}

func TestPool_Ensure_ConcurrentSamePlugin(t *testing.T) {
	reg := provider.NewRegistry()
	// Pre-adopt a plugin so Ensure is a no-op wait
	p := NewPool(context.Background(), nil, reg, logr.Discard(), WithIdleTimeout(0))
	defer p.Shutdown()

	mockClient := &Client{name: "shared", path: "/fake"}
	dep := solution.PluginDependency{Name: "shared", Kind: solution.PluginKindProvider}
	p.Adopt("shared", mockClient, dep, nil)

	// Multiple goroutines Ensure the same plugin — all should succeed
	var wg sync.WaitGroup
	errs := make([]error, 10)
	for i := range 10 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			errs[idx] = p.Ensure(context.Background(), []solution.PluginDependency{dep})
		}(i)
	}
	wg.Wait()

	for i, err := range errs {
		assert.NoError(t, err, "goroutine %d", i)
	}
}

func TestPool_Ensure_ContextCancelled(t *testing.T) {
	reg := provider.NewRegistry()
	p := NewPool(context.Background(), nil, reg, logr.Discard(), WithIdleTimeout(0))
	defer p.Shutdown()

	// Create an entry stuck in entryStarting state
	ready := make(chan struct{}) // never closed
	entry := &poolEntry{
		state: entryStarting,
		dep:   solution.PluginDependency{Name: "stuck", Kind: solution.PluginKindProvider},
		ready: ready,
	}
	p.mu.Lock()
	p.entries["stuck"] = entry
	p.mu.Unlock()

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // immediately cancelled

	err := p.Ensure(ctx, []solution.PluginDependency{
		{Name: "stuck", Kind: solution.PluginKindProvider},
	})
	assert.ErrorIs(t, err, context.Canceled)
}

func TestPool_AcquireRelease(t *testing.T) {
	reg := provider.NewRegistry()
	p := NewPool(context.Background(), nil, reg, logr.Discard(), WithIdleTimeout(0))
	defer p.Shutdown()

	mockClient := &Client{name: "acq", path: "/fake"}
	dep := solution.PluginDependency{Name: "acq", Kind: solution.PluginKindProvider}
	p.Adopt("acq", mockClient, dep, nil)

	ok := p.Acquire("acq")
	assert.True(t, ok)

	p.mu.Lock()
	entry := p.entries["acq"]
	p.mu.Unlock()
	assert.Equal(t, int32(1), atomic.LoadInt32(&entry.refCount))

	p.Release("acq")
	assert.Equal(t, int32(0), atomic.LoadInt32(&entry.refCount))
}

func TestPool_Acquire_NotFound(t *testing.T) {
	reg := provider.NewRegistry()
	p := NewPool(context.Background(), nil, reg, logr.Discard(), WithIdleTimeout(0))
	defer p.Shutdown()

	ok := p.Acquire("nonexistent")
	assert.False(t, ok)
}

func TestPool_Acquire_Dead(t *testing.T) {
	reg := provider.NewRegistry()
	p := NewPool(context.Background(), nil, reg, logr.Discard(), WithIdleTimeout(0))
	defer p.Shutdown()

	ready := make(chan struct{})
	close(ready)
	entry := &poolEntry{
		state: entryDead,
		dep:   solution.PluginDependency{Name: "dead", Kind: solution.PluginKindProvider},
		ready: ready,
	}
	p.mu.Lock()
	p.entries["dead"] = entry
	p.mu.Unlock()

	ok := p.Acquire("dead")
	assert.False(t, ok)
}

func TestPool_Release_NotFound(t *testing.T) {
	reg := provider.NewRegistry()
	p := NewPool(context.Background(), nil, reg, logr.Discard(), WithIdleTimeout(0))
	defer p.Shutdown()

	// Should not panic
	p.Release("nonexistent")
}

func TestPool_markDead_AlreadyDead(t *testing.T) {
	reg := provider.NewRegistry()
	p := NewPool(context.Background(), nil, reg, logr.Discard(), WithIdleTimeout(0))
	defer p.Shutdown()

	entry := &poolEntry{
		state: entryDead,
		dep:   solution.PluginDependency{Name: "already-dead", Kind: solution.PluginKindProvider},
		ready: make(chan struct{}),
	}
	close(entry.ready)

	// Should be a no-op — state remains dead, no panic.
	p.markDead("already-dead", entry, errors.New("test"))
	assert.Equal(t, entryDead, entry.state)
}

func TestPool_markDead_ReadyNoClient(t *testing.T) {
	reg := provider.NewRegistry()
	p := NewPool(context.Background(), nil, reg, logr.Discard(), WithIdleTimeout(0))
	defer p.Shutdown()

	entry := &poolEntry{
		state:  entryReady,
		client: nil,
		dep:    solution.PluginDependency{Name: "no-client", Kind: solution.PluginKindProvider},
		ready:  make(chan struct{}),
	}
	close(entry.ready)

	reason := errors.New("connection lost")
	p.markDead("no-client", entry, reason)

	entry.mu.Lock()
	defer entry.mu.Unlock()
	assert.Equal(t, entryDead, entry.state)
	assert.Equal(t, reason, entry.err)
}

func TestPool_markDead_ReadyWithClient(t *testing.T) {
	reg := provider.NewRegistry()
	p := NewPool(context.Background(), nil, reg, logr.Discard(), WithIdleTimeout(0))
	defer p.Shutdown()

	// Use a client with nil pluginClient and nil plugin — Kill is a no-op
	client := &Client{name: "kill-me", path: "/fake"}
	entry := &poolEntry{
		state:  entryReady,
		client: client,
		dep:    solution.PluginDependency{Name: "kill-me", Kind: solution.PluginKindProvider},
		ready:  make(chan struct{}),
	}
	close(entry.ready)

	reason := errors.New("health check failed")
	p.markDead("kill-me", entry, reason)

	entry.mu.Lock()
	defer entry.mu.Unlock()
	assert.Equal(t, entryDead, entry.state)
	assert.Equal(t, reason, entry.err)
}

func TestPoolEntry_failWith(t *testing.T) {
	entry := &poolEntry{
		state: entryStarting,
		ready: make(chan struct{}),
	}

	testErr := errors.New("spawn failed")
	entry.failWith(testErr)

	entry.mu.Lock()
	defer entry.mu.Unlock()
	assert.Equal(t, entryDead, entry.state)
	assert.Equal(t, testErr, entry.err)
}

func TestPool_Ping_NotFound(t *testing.T) {
	reg := provider.NewRegistry()
	p := NewPool(context.Background(), nil, reg, logr.Discard(), WithIdleTimeout(0))
	defer p.Shutdown()

	ok := p.Ping(context.Background(), "nonexistent")
	assert.False(t, ok)
}

func TestPool_Ping_Dead(t *testing.T) {
	reg := provider.NewRegistry()
	p := NewPool(context.Background(), nil, reg, logr.Discard(), WithIdleTimeout(0))
	defer p.Shutdown()

	ready := make(chan struct{})
	close(ready)
	entry := &poolEntry{
		state: entryDead,
		dep:   solution.PluginDependency{Name: "dead-ping", Kind: solution.PluginKindProvider},
		ready: ready,
	}
	p.mu.Lock()
	p.entries["dead-ping"] = entry
	p.mu.Unlock()

	ok := p.Ping(context.Background(), "dead-ping")
	assert.False(t, ok)
}

func TestPool_Stats(t *testing.T) {
	reg := provider.NewRegistry()
	p := NewPool(context.Background(), nil, reg, logr.Discard(), WithIdleTimeout(0))
	defer p.Shutdown()

	// Empty pool
	stats := p.Stats()
	assert.Equal(t, 0, stats.Total)

	// Add an idle entry
	ready1 := make(chan struct{})
	close(ready1)
	p.mu.Lock()
	p.entries["idle1"] = &poolEntry{
		state:  entryReady,
		client: &Client{name: "idle1", path: "/fake"},
		dep:    solution.PluginDependency{Name: "idle1", Kind: solution.PluginKindProvider},
		ready:  ready1,
	}
	p.mu.Unlock()

	// Add an active entry
	ready2 := make(chan struct{})
	close(ready2)
	p.mu.Lock()
	p.entries["active1"] = &poolEntry{
		state:    entryReady,
		client:   &Client{name: "active1", path: "/fake"},
		dep:      solution.PluginDependency{Name: "active1", Kind: solution.PluginKindProvider},
		ready:    ready2,
		refCount: 2,
	}
	p.mu.Unlock()

	// Add a dead entry
	ready3 := make(chan struct{})
	close(ready3)
	p.mu.Lock()
	p.entries["dead1"] = &poolEntry{
		state: entryDead,
		dep:   solution.PluginDependency{Name: "dead1", Kind: solution.PluginKindProvider},
		ready: ready3,
	}
	p.mu.Unlock()

	stats = p.Stats()
	assert.Equal(t, 3, stats.Total)
	assert.Equal(t, 1, stats.Idle)
	assert.Equal(t, 1, stats.Active)
	assert.Equal(t, 1, stats.Dead)
	assert.Equal(t, 0, stats.Evicted)
}

func TestPool_Evict_IdleEntries(t *testing.T) {
	now := time.Now()
	clock := func() time.Time { return now }

	reg := provider.NewRegistry()
	p := NewPool(context.Background(), nil, reg, logr.Discard(),
		WithIdleTimeout(5*time.Minute),
		withClock(clock),
	)
	defer p.Shutdown()

	// Add an idle entry with old lastUsed
	ready := make(chan struct{})
	close(ready)
	p.mu.Lock()
	p.entries["old"] = &poolEntry{
		state:    entryReady,
		client:   &Client{name: "old", path: "/fake"},
		dep:      solution.PluginDependency{Name: "old", Kind: solution.PluginKindProvider},
		ready:    ready,
		lastUsed: now.Add(-10 * time.Minute), // 10 min idle
	}
	p.mu.Unlock()

	// Run eviction
	p.evict()

	p.mu.Lock()
	_, exists := p.entries["old"]
	evicted := p.evicted
	p.mu.Unlock()
	assert.False(t, exists)
	assert.Equal(t, 1, evicted)
}

func TestPool_Evict_SkipsPinnedAdoptedEntries(t *testing.T) {
	now := time.Now()
	current := now.Add(-10 * time.Minute)
	clock := func() time.Time { return current }

	reg := provider.NewRegistry()
	p := NewPool(context.Background(), nil, reg, logr.Discard(),
		WithIdleTimeout(5*time.Minute),
		withClock(clock),
	)
	defer p.Shutdown()

	p.Adopt("git", &Client{name: "git", path: "/fake/git"},
		solution.PluginDependency{Name: "git", Kind: solution.PluginKindProvider}, nil)

	current = now
	p.evict()

	assert.True(t, p.Has("git"), "startup-adopted entry must be pinned against idle eviction")
	assert.Equal(t, 0, p.Stats().Evicted)
}

func TestPool_Ensure_DeniedPlugins(t *testing.T) {
	denyPol, err := BuildDenyPolicy(nil, nil)
	require.NoError(t, err)

	reg := provider.NewRegistry()
	p := NewPool(context.Background(), nil, reg, logr.Discard(),
		WithIdleTimeout(0),
		WithDeniedPlugins(denyPol),
	)
	defer p.Shutdown()

	p.Adopt("exec", &Client{name: "exec", path: "/fake/exec"},
		solution.PluginDependency{Name: "exec", Kind: solution.PluginKindProvider}, nil)

	_, err = p.EnsureAndAcquire(context.Background(), []solution.PluginDependency{
		{Name: "exec", Kind: solution.PluginKindProvider},
	})
	require.ErrorIs(t, err, ErrPluginDenied)
}

func TestPool_Evict_SkipsActiveEntries(t *testing.T) {
	now := time.Now()
	clock := func() time.Time { return now }

	reg := provider.NewRegistry()
	p := NewPool(context.Background(), nil, reg, logr.Discard(),
		WithIdleTimeout(5*time.Minute),
		withClock(clock),
	)
	defer p.Shutdown()

	// Add entry with refCount > 0 even though lastUsed is old
	ready := make(chan struct{})
	close(ready)
	p.mu.Lock()
	p.entries["active"] = &poolEntry{
		state:    entryReady,
		client:   &Client{name: "active", path: "/fake"},
		dep:      solution.PluginDependency{Name: "active", Kind: solution.PluginKindProvider},
		ready:    ready,
		lastUsed: now.Add(-10 * time.Minute),
		refCount: 1, // in use
	}
	p.mu.Unlock()

	p.evict()

	p.mu.Lock()
	_, exists := p.entries["active"]
	p.mu.Unlock()
	assert.True(t, exists, "active entry should not be evicted")
}

func TestPool_Evict_DeadEntries(t *testing.T) {
	reg := provider.NewRegistry()
	p := NewPool(context.Background(), nil, reg, logr.Discard(),
		WithIdleTimeout(5*time.Minute),
	)
	defer p.Shutdown()

	ready := make(chan struct{})
	close(ready)
	p.mu.Lock()
	p.entries["dead"] = &poolEntry{
		state: entryDead,
		dep:   solution.PluginDependency{Name: "dead", Kind: solution.PluginKindProvider},
		ready: ready,
	}
	p.mu.Unlock()

	p.evict()

	p.mu.Lock()
	_, exists := p.entries["dead"]
	evicted := p.evicted
	p.mu.Unlock()
	assert.False(t, exists)
	assert.Equal(t, 1, evicted)
}

func TestPool_Shutdown(t *testing.T) {
	reg := provider.NewRegistry()
	p := NewPool(context.Background(), nil, reg, logr.Discard(), WithIdleTimeout(0))

	mockClient := &Client{name: "shutdown-test", path: "/fake"}
	dep := solution.PluginDependency{Name: "shutdown-test", Kind: solution.PluginKindProvider}
	p.Adopt("shutdown-test", mockClient, dep, nil)

	p.Shutdown()

	assert.True(t, p.closed)
	p.mu.Lock()
	assert.Empty(t, p.entries)
	p.mu.Unlock()
}

func TestPool_Shutdown_Idempotent(t *testing.T) {
	reg := provider.NewRegistry()
	p := NewPool(context.Background(), nil, reg, logr.Discard(), WithIdleTimeout(0))

	// Should not panic when called multiple times
	p.Shutdown()
	p.Shutdown()
	p.Shutdown()
}

func TestPool_Shutdown_UnregistersProviders(t *testing.T) {
	reg := provider.NewRegistry()

	// Register a real provider wrapper into the shared registry so the pool
	// entry has something to unregister on shutdown.
	mock := &MockProviderPlugin{
		providers: []string{"test-provider"},
		descriptors: map[string]*provider.Descriptor{
			"test-provider": {
				Name:         "test-provider",
				DisplayName:  "Test Provider",
				Description:  "A test provider",
				APIVersion:   "v1",
				Version:      semver.MustParse("1.0.0"),
				Category:     "test",
				Capabilities: []provider.Capability{provider.CapabilityFrom},
				Schema:       schemahelper.ObjectSchema(nil, nil),
			},
		},
	}
	wrapper, err := NewProviderWrapper(&Client{plugin: mock, name: "test-provider"}, "test-provider")
	require.NoError(t, err)
	require.NoError(t, reg.Register(wrapper))
	require.True(t, reg.Has("test-provider"))

	p := NewPool(context.Background(), nil, reg, logr.Discard(), WithIdleTimeout(0))
	mockClient := &Client{name: "test-provider", path: "/fake"}
	dep := solution.PluginDependency{Name: "test-provider", Kind: solution.PluginKindProvider}
	p.Adopt("test-provider", mockClient, dep, []string{"test-provider"})

	p.Shutdown()

	assert.False(t, reg.Has("test-provider"),
		"Shutdown must unregister providers so the registry does not outlive the pool with dead-backed wrappers")
	p.mu.Lock()
	assert.Empty(t, p.entries)
	p.mu.Unlock()
}

func BenchmarkPool_Ensure_HotPath(b *testing.B) {
	reg := provider.NewRegistry()
	p := NewPool(context.Background(), nil, reg, logr.Discard(), WithIdleTimeout(0))
	defer p.Shutdown()

	mockClient := &Client{name: "bench", path: "/fake"}
	dep := solution.PluginDependency{Name: "bench", Kind: solution.PluginKindProvider}
	p.Adopt("bench", mockClient, dep, nil)

	ctx := context.Background()
	deps := []solution.PluginDependency{dep}

	b.ResetTimer()
	b.ReportAllocs()
	for range b.N {
		_ = p.Ensure(ctx, deps)
	}
}

func BenchmarkPool_Stats(b *testing.B) {
	reg := provider.NewRegistry()
	p := NewPool(context.Background(), nil, reg, logr.Discard(), WithIdleTimeout(0))
	defer p.Shutdown()

	// Populate with 20 entries
	for i := range 20 {
		name := "plugin-" + string(rune('a'+i))
		ready := make(chan struct{})
		close(ready)
		p.mu.Lock()
		p.entries[name] = &poolEntry{
			state:  entryReady,
			client: &Client{name: name, path: "/fake"},
			dep:    solution.PluginDependency{Name: name, Kind: solution.PluginKindProvider},
			ready:  ready,
		}
		p.mu.Unlock()
	}

	b.ResetTimer()
	b.ReportAllocs()
	for range b.N {
		_ = p.Stats()
	}
}

func BenchmarkPool_AcquireRelease(b *testing.B) {
	reg := provider.NewRegistry()
	p := NewPool(context.Background(), nil, reg, logr.Discard(), WithIdleTimeout(0))
	defer p.Shutdown()

	mockClient := &Client{name: "bench-ar", path: "/fake"}
	dep := solution.PluginDependency{Name: "bench-ar", Kind: solution.PluginKindProvider}
	p.Adopt("bench-ar", mockClient, dep, nil)

	b.ResetTimer()
	b.ReportAllocs()
	for range b.N {
		p.Acquire("bench-ar")
		p.Release("bench-ar")
	}
}

// --- Security mitigation tests ---

func TestPool_Ensure_ExternalDisabled(t *testing.T) {
	reg := provider.NewRegistry()
	p := NewPool(context.Background(), nil, reg, logr.Discard(),
		WithIdleTimeout(0),
		WithDisableExternal(true),
	)
	defer p.Shutdown()

	deps := []solution.PluginDependency{
		{Name: "malicious-plugin", Kind: solution.PluginKindProvider},
	}

	err := p.Ensure(context.Background(), deps)
	assert.ErrorIs(t, err, ErrExternalDisabled)
}

func TestPool_Ensure_ExternalDisabled_AdoptedBypasses(t *testing.T) {
	reg := provider.NewRegistry()
	p := NewPool(context.Background(), nil, reg, logr.Discard(),
		WithIdleTimeout(0),
		WithDisableExternal(true),
	)
	defer p.Shutdown()

	// Pre-adopted plugins should still work
	mockClient := &Client{name: "official", path: "/fake"}
	dep := solution.PluginDependency{Name: "official", Kind: solution.PluginKindProvider}
	p.Adopt("official", mockClient, dep, nil)

	err := p.Ensure(context.Background(), []solution.PluginDependency{dep})
	assert.NoError(t, err)
}

func TestPool_Ensure_AllowedPlugins_Rejected(t *testing.T) {
	reg := provider.NewRegistry()
	p := NewPool(context.Background(), nil, reg, logr.Discard(),
		WithIdleTimeout(0),
		WithAllowedPlugins([]string{"safe-plugin", "another-safe"}),
	)
	defer p.Shutdown()

	deps := []solution.PluginDependency{
		{Name: "not-on-list", Kind: solution.PluginKindProvider},
	}

	err := p.Ensure(context.Background(), deps)
	assert.ErrorIs(t, err, ErrPluginNotAllowed)
}

func TestPool_Ensure_AllowedPlugins_Permitted(t *testing.T) {
	reg := provider.NewRegistry()
	// Use nil fetcher — plugin is allowed but will fail at fetch stage
	p := NewPool(context.Background(), nil, reg, logr.Discard(),
		WithIdleTimeout(0),
		WithAllowedPlugins([]string{"safe-plugin"}),
	)
	defer p.Shutdown()

	deps := []solution.PluginDependency{
		{Name: "safe-plugin", Kind: solution.PluginKindProvider},
	}

	err := p.Ensure(context.Background(), deps)
	// Fails at fetcher (nil), not at allowlist — proving it passed the check
	assert.Error(t, err)
	assert.NotErrorIs(t, err, ErrPluginNotAllowed)
	assert.Contains(t, err.Error(), "fetcher not available")
}

func TestPool_Ensure_AllowedPlugins_Empty_AllowsAll(t *testing.T) {
	reg := provider.NewRegistry()
	p := NewPool(context.Background(), nil, reg, logr.Discard(),
		WithIdleTimeout(0),
		WithAllowedPlugins([]string{}), // empty = no restriction
	)
	defer p.Shutdown()

	deps := []solution.PluginDependency{
		{Name: "any-plugin", Kind: solution.PluginKindProvider},
	}

	err := p.Ensure(context.Background(), deps)
	// Should pass allowlist, fail at fetcher
	assert.Error(t, err)
	assert.NotErrorIs(t, err, ErrPluginNotAllowed)
}

func TestPool_Ensure_AllowedPlugins_AdoptedBypasses(t *testing.T) {
	reg := provider.NewRegistry()
	p := NewPool(context.Background(), nil, reg, logr.Discard(),
		WithIdleTimeout(0),
		WithAllowedPlugins([]string{"only-this"}),
	)
	defer p.Shutdown()

	// Adopt a plugin NOT on the allowlist — should still work via Adopt
	mockClient := &Client{name: "not-on-list", path: "/fake"}
	dep := solution.PluginDependency{Name: "not-on-list", Kind: solution.PluginKindProvider}
	p.Adopt("not-on-list", mockClient, dep, nil)

	err := p.Ensure(context.Background(), []solution.PluginDependency{dep})
	assert.NoError(t, err)
}

func TestWithAllowedPlugins_Nil(t *testing.T) {
	reg := provider.NewRegistry()
	p := NewPool(context.Background(), nil, reg, logr.Discard(),
		WithIdleTimeout(0),
		WithAllowedPlugins(nil),
	)
	defer p.Shutdown()

	assert.Nil(t, p.opts.allowedPlugins)
}

func TestWithDisableExternal(t *testing.T) {
	reg := provider.NewRegistry()
	p := NewPool(context.Background(), nil, reg, logr.Discard(),
		WithIdleTimeout(0),
		WithDisableExternal(true),
	)
	defer p.Shutdown()

	assert.True(t, p.opts.disableExternal)
}

func TestPoolErrorHTTPStatus(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		err      error
		expected int
	}{
		{"not allowed", fmt.Errorf("plugin %q: %w", "foo", ErrPluginNotAllowed), 403},
		{"external disabled", fmt.Errorf("plugin %q: %w", "bar", ErrExternalDisabled), 403},
		{"local build not allowed", fmt.Errorf("plugin %q: %w", "qux", ErrLocalBuildNotAllowed), 403},
		{"unconfigured registry", fmt.Errorf("plugin %q: %w", "qux", ErrUnconfiguredRegistry), 403},
		{"catalog conflict", fmt.Errorf("plugin %q: %w", "qux", ErrCatalogConflict), 400},
		{"busy version conflict", fmt.Errorf("plugin %q: %w", "qux", ErrPluginBusyVersionConflict), 409},
		{"pool full", fmt.Errorf("plugin %q: %w", "baz", ErrPoolFull), 503},
		{"pool closed", ErrPoolClosed, 503},
		{"context canceled", fmt.Errorf("fetching: %w", context.Canceled), 499},
		{"deadline exceeded", fmt.Errorf("fetching: %w", context.DeadlineExceeded), 504},
		{"generic error", errors.New("some rpc failure"), 502},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.expected, PoolErrorHTTPStatus(tt.err))
		})
	}
}

func TestPool_EnsureAndAcquire_Adopted(t *testing.T) {
	t.Parallel()
	reg := provider.NewRegistry()
	p := NewPool(context.Background(), nil, reg, logr.Discard(), WithIdleTimeout(0))
	defer p.Shutdown()

	mockClient := &Client{name: "adopted-plugin", path: "/fake"}
	dep := solution.PluginDependency{Name: "adopted-plugin", Kind: solution.PluginKindProvider}
	p.Adopt("adopted-plugin", mockClient, dep, nil)

	acq, err := p.EnsureAndAcquire(context.Background(), []solution.PluginDependency{dep})
	require.NoError(t, err)
	require.NotNil(t, acq)
	assert.Equal(t, []solution.PluginDependency{dep}, acq.Deps)

	// refCount should be incremented
	p.mu.Lock()
	entry := p.entries["adopted-plugin"]
	p.mu.Unlock()
	assert.Equal(t, int32(1), atomic.LoadInt32(&entry.refCount))

	// After release, refCount goes back to 0; a second release is a no-op.
	acq.Release()
	assert.Equal(t, int32(0), atomic.LoadInt32(&entry.refCount))
	acq.Release()
	assert.Equal(t, int32(0), atomic.LoadInt32(&entry.refCount))
}

func TestPool_EnsureAndAcquire_Error(t *testing.T) {
	t.Parallel()
	reg := provider.NewRegistry()
	p := NewPool(context.Background(), nil, reg, logr.Discard(), WithIdleTimeout(0))
	defer p.Shutdown()

	// No fetcher — Ensure will fail
	deps := []solution.PluginDependency{
		{Name: "unfetchable", Kind: solution.PluginKindProvider},
	}

	acq, err := p.EnsureAndAcquire(context.Background(), deps)
	assert.Error(t, err)
	assert.Nil(t, acq)
}

func TestPool_EnsureOne_RemovesDeadEntry(t *testing.T) {
	t.Parallel()
	reg := provider.NewRegistry()
	p := NewPool(context.Background(), nil, reg, logr.Discard(), WithIdleTimeout(0))
	defer p.Shutdown()

	// Inject a dead entry directly
	ready := make(chan struct{})
	close(ready)
	entry := &poolEntry{
		state: entryDead,
		dep:   solution.PluginDependency{Name: "dead-plugin", Kind: solution.PluginKindProvider},
		err:   errors.New("process crashed"),
		ready: ready,
	}
	p.mu.Lock()
	p.entries["dead-plugin"] = entry
	p.mu.Unlock()

	// Ensure should fail (entry is dead) but also remove the dead entry
	err := p.Ensure(context.Background(), []solution.PluginDependency{
		{Name: "dead-plugin", Kind: solution.PluginKindProvider},
	})
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "dead")

	// The dead entry should have been removed from the map
	p.mu.Lock()
	_, exists := p.entries["dead-plugin"]
	p.mu.Unlock()
	assert.False(t, exists, "dead entry should be removed so plugin can recover")
}

func TestPoolEntry_RegisteredProviders(t *testing.T) {
	t.Parallel()
	// Verify the registeredProviders field is correctly stored
	entry := &poolEntry{
		state:               entryReady,
		registeredProviders: []string{"exec", "git", "directory"},
	}
	assert.Equal(t, []string{"exec", "git", "directory"}, entry.registeredProviders)
}

// TestPool_markDead_DefersKillWhileReferenced is a regression test for the race
// where a plugin was torn down (client killed) while a request still held a
// reference, causing "grpc: the client connection is closing". Teardown must be
// deferred until the final Release drains the last reference.
func TestPool_markDead_DefersKillWhileReferenced(t *testing.T) {
	reg := provider.NewRegistry()
	p := NewPool(context.Background(), nil, reg, logr.Discard(), WithIdleTimeout(0))
	defer p.Shutdown()

	client := &Client{name: "busy", path: "/fake"}
	dep := solution.PluginDependency{Name: "busy", Kind: solution.PluginKindProvider}
	p.Adopt("busy", client, dep, nil)

	// Acquire a reference (simulating an in-flight request).
	require.True(t, p.Acquire("busy"))

	p.mu.Lock()
	entry := p.entries["busy"]
	p.mu.Unlock()

	// Mark dead while referenced: the kill must be deferred.
	p.markDead("busy", entry, errors.New("health probe failed"))

	entry.mu.Lock()
	assert.Equal(t, entryDead, entry.state)
	assert.True(t, entry.pendingKill, "kill should be deferred while referenced")
	assert.NotNil(t, entry.client, "client must be retained until the last release")
	entry.mu.Unlock()

	// Releasing the last reference finalizes the deferred kill.
	p.Release("busy")

	entry.mu.Lock()
	assert.False(t, entry.pendingKill)
	assert.Nil(t, entry.client, "client must be cleared after the final release kills it")
	entry.mu.Unlock()
}

// TestPool_markDead_KillsImmediatelyWhenUnreferenced verifies the common path:
// when no request holds a reference, teardown kills the client immediately.
func TestPool_markDead_KillsImmediatelyWhenUnreferenced(t *testing.T) {
	reg := provider.NewRegistry()
	p := NewPool(context.Background(), nil, reg, logr.Discard(), WithIdleTimeout(0))
	defer p.Shutdown()

	client := &Client{name: "idle", path: "/fake"}
	dep := solution.PluginDependency{Name: "idle", Kind: solution.PluginKindProvider}
	p.Adopt("idle", client, dep, nil)

	p.mu.Lock()
	entry := p.entries["idle"]
	p.mu.Unlock()

	p.markDead("idle", entry, errors.New("boom"))

	entry.mu.Lock()
	assert.Equal(t, entryDead, entry.state)
	assert.False(t, entry.pendingKill)
	assert.Nil(t, entry.client, "unreferenced client should be killed and cleared immediately")
	entry.mu.Unlock()
}

// TestPool_Evict_SkipsReferencedDeadEntry verifies that a dead entry still in
// use is not evicted from the map (so its final Release can finalize teardown),
// and is removed once unreferenced.
func TestPool_Evict_SkipsReferencedDeadEntry(t *testing.T) {
	reg := provider.NewRegistry()
	p := NewPool(context.Background(), nil, reg, logr.Discard(), WithIdleTimeout(0))
	defer p.Shutdown()

	ready := make(chan struct{})
	close(ready)
	entry := &poolEntry{
		state:    entryDead,
		client:   &Client{name: "d", path: "/fake"},
		dep:      solution.PluginDependency{Name: "d", Kind: solution.PluginKindProvider},
		ready:    ready,
		refCount: 1,
	}
	p.mu.Lock()
	p.entries["d"] = entry
	p.mu.Unlock()

	p.evict()
	p.mu.Lock()
	_, exists := p.entries["d"]
	p.mu.Unlock()
	assert.True(t, exists, "referenced dead entry must not be evicted")

	// Drain the reference; now eviction removes it.
	p.Release("d")
	p.evict()
	p.mu.Lock()
	_, exists = p.entries["d"]
	p.mu.Unlock()
	assert.False(t, exists, "unreferenced dead entry should be evicted")
}

// TestPool_EnsureAndAcquire_AtomicAcquire verifies EnsureAndAcquire takes a
// reference on a ready (adopted) provider atomically with readiness validation
// and that the returned release drains it.
func TestPool_EnsureAndAcquire_AtomicAcquire(t *testing.T) {
	reg := provider.NewRegistry()
	p := NewPool(context.Background(), nil, reg, logr.Discard(), WithIdleTimeout(0))
	defer p.Shutdown()

	dep := solution.PluginDependency{Name: "ad", Kind: solution.PluginKindProvider}
	p.Adopt("ad", &Client{name: "ad", path: "/fake"}, dep, nil)

	acq, err := p.EnsureAndAcquire(context.Background(), []solution.PluginDependency{dep})
	require.NoError(t, err)
	require.NotNil(t, acq)

	p.mu.Lock()
	entry := p.entries["ad"]
	p.mu.Unlock()
	assert.Equal(t, int32(1), atomic.LoadInt32(&entry.refCount))

	acq.Release()
	assert.Equal(t, int32(0), atomic.LoadInt32(&entry.refCount))
}

// TestPool_Shutdown_CancelsLifetimeContext verifies Shutdown cancels the
// pool-lifetime context so background spawns and the eviction loop stop.
func TestPool_Shutdown_CancelsLifetimeContext(t *testing.T) {
	reg := provider.NewRegistry()
	p := NewPool(context.Background(), nil, reg, logr.Discard(), WithIdleTimeout(time.Minute))

	poolCtx := p.ctx
	require.NotNil(t, poolCtx)
	select {
	case <-poolCtx.Done():
		t.Fatal("pool context should be live before shutdown")
	default:
	}

	p.Shutdown()

	select {
	case <-poolCtx.Done():
		// expected
	default:
		t.Fatal("pool context should be cancelled after shutdown")
	}
}

// TestNewPool_NilContextDefaultsToBackground verifies a nil context does not
// panic and yields a live pool context.
func TestNewPool_NilContextDefaultsToBackground(t *testing.T) {
	reg := provider.NewRegistry()
	p := NewPool(nil, nil, reg, logr.Discard(), WithIdleTimeout(0)) //nolint:staticcheck // intentionally testing nil ctx
	defer p.Shutdown()

	require.NotNil(t, p.ctx)
	select {
	case <-p.ctx.Done():
		t.Fatal("pool context should be live")
	default:
	}
}

func TestPool_Has_And_EvictIfIdle(t *testing.T) {
	t.Parallel()

	var nilPool *Pool
	assert.False(t, nilPool.Has("exec"))
	assert.False(t, nilPool.EvictIfIdle("exec"))

	reg := provider.NewRegistry()
	p := NewPool(context.Background(), nil, reg, logr.Discard(), WithIdleTimeout(0))
	defer p.Shutdown()

	assert.False(t, p.Has("missing"))
	assert.False(t, p.EvictIfIdle("missing"))

	mock := &MockProviderPlugin{
		providers: []string{"exec"},
		descriptors: map[string]*provider.Descriptor{
			"exec": {
				Name:         "exec",
				DisplayName:  "Exec",
				Description:  "Exec provider",
				APIVersion:   "v1",
				Version:      semver.MustParse("1.0.0"),
				Category:     "system",
				Capabilities: []provider.Capability{provider.CapabilityAction},
				Schema:       schemahelper.ObjectSchema(nil, nil),
			},
		},
	}
	client := NewClientFromPlugin(mock, "exec")
	wrapper, err := NewProviderWrapper(client, "exec")
	require.NoError(t, err)
	require.NoError(t, reg.Register(wrapper))

	dep := solution.PluginDependency{Name: "exec", Kind: solution.PluginKindProvider}
	p.Adopt("exec", client, dep, []string{"exec"})
	assert.True(t, p.Has("exec"))

	// Active reference blocks idle eviction.
	require.True(t, p.Acquire("exec"))
	assert.False(t, p.EvictIfIdle("exec"))
	assert.True(t, p.Has("exec"))
	assert.True(t, reg.Has("exec"))

	// Once released to zero references, EvictIfIdle tears down and unregisters.
	p.Release("exec")
	assert.True(t, p.EvictIfIdle("exec"))
	assert.False(t, p.Has("exec"))
	assert.False(t, reg.Has("exec"))
	assert.Equal(t, 1, p.Stats().Evicted)
}

func TestPool_EnsureAndAcquire_IdleVersionSwapAndBusyConflict(t *testing.T) {
	t.Parallel()

	cacheDir := t.TempDir()
	cache := NewCache(cacheDir)
	platform := CurrentPlatform()
	cacheKey := PluginCacheKey("exec", solution.PluginKindProvider)

	pathV1, err := cache.Put(cacheKey, "1.0.0", platform, []byte("bin-v1"))
	require.NoError(t, err)

	fetcher := NewFetcher(FetcherConfig{
		Cache:      cache,
		Platform:   platform,
		BinaryName: "mycli",
		Logger:     logr.Discard(),
	})

	var spawnCalls atomic.Int32
	versionByPath := sync.Map{}
	versionByPath.Store(pathV1, "1.0.0")

	reg := provider.NewRegistry()
	p := NewPool(
		context.Background(),
		fetcher,
		reg,
		logr.Discard(),
		WithIdleTimeout(0),
		WithMaxPlugins(1),
		WithClientSpawner(func(path string, _ ...ClientOption) (*Client, error) {
			spawnCalls.Add(1)
			verVal, ok := versionByPath.Load(path)
			if !ok {
				return nil, fmt.Errorf("unexpected binary path: %s", path)
			}
			verStr := verVal.(string)
			impl := &MockProviderPlugin{
				providers: []string{"exec"},
				descriptors: map[string]*provider.Descriptor{
					"exec": {
						Name:         "exec",
						DisplayName:  "Exec",
						Description:  "Exec provider",
						APIVersion:   "v1",
						Version:      semver.MustParse(verStr),
						Category:     "system",
						Capabilities: []provider.Capability{provider.CapabilityFrom},
						Schema:       schemahelper.ObjectSchema(nil, nil),
					},
				},
			}
			return NewClientFromPlugin(impl, "exec"), nil
		}),
	)
	defer p.Shutdown()

	openDep := solution.PluginDependency{Name: "exec", Kind: solution.PluginKindProvider, Version: "latest"}

	// Initial load fetches and spawns 1.0.0 from cache.
	rel1, err := p.EnsureAndAcquire(context.Background(), []solution.PluginDependency{openDep})
	require.NoError(t, err)
	prov, ok := reg.Get("exec")
	require.True(t, ok)
	assert.Equal(t, "1.0.0", prov.Descriptor().Version.String())
	assert.Equal(t, int32(1), spawnCalls.Load())
	rel1.Release()

	// Unchanged cache reuses the idle 1.0.0 entry without respawning.
	relReuse, err := p.EnsureAndAcquire(context.Background(), []solution.PluginDependency{openDep})
	require.NoError(t, err)
	assert.Equal(t, int32(1), spawnCalls.Load())
	relReuse.Release()

	// Install 2.0.0 into cache while idle: open lookup swaps cleanly to 2.0.0
	// even with WithMaxPlugins(1).
	pathV2, err := cache.Put(cacheKey, "2.0.0", platform, []byte("bin-v2"))
	require.NoError(t, err)
	versionByPath.Store(pathV2, "2.0.0")

	rel2, err := p.EnsureAndAcquire(context.Background(), []solution.PluginDependency{openDep})
	require.NoError(t, err)
	prov, ok = reg.Get("exec")
	require.True(t, ok)
	assert.Equal(t, "2.0.0", prov.Descriptor().Version.String())
	assert.Equal(t, int32(2), spawnCalls.Load())

	// While 2.0.0 has an active reference (refCount == 1):
	// 1) Explicit version pin to 1.0.0 fails with ErrPluginBusyVersionConflict
	//    without disrupting the active 2.0.0 provider.
	pinV1 := solution.PluginDependency{Name: "exec", Kind: solution.PluginKindProvider, Version: "1.0.0"}
	_, conflictErr := p.EnsureAndAcquire(context.Background(), []solution.PluginDependency{pinV1})
	require.ErrorIs(t, conflictErr, ErrPluginBusyVersionConflict)
	prov, ok = reg.Get("exec")
	require.True(t, ok)
	assert.Equal(t, "2.0.0", prov.Descriptor().Version.String())

	// 2) Even if 3.0.0 lands in cache while 2.0.0 is active, an unpinned
	//    open-constraint caller reuses active 2.0.0 without failing.
	pathV3, err := cache.Put(cacheKey, "3.0.0", platform, []byte("bin-v3"))
	require.NoError(t, err)
	versionByPath.Store(pathV3, "3.0.0")

	relConcurrentOpen, err := p.EnsureAndAcquire(context.Background(), []solution.PluginDependency{openDep})
	require.NoError(t, err)
	relConcurrentOpen.Release()

	// Release active 2.0.0 reference so refCount drops to 0.
	rel2.Release()

	// Explicit pin to 1.0.0 now swaps cleanly while idle.
	relPin1, err := p.EnsureAndAcquire(context.Background(), []solution.PluginDependency{pinV1})
	require.NoError(t, err)
	prov, ok = reg.Get("exec")
	require.True(t, ok)
	assert.Equal(t, "1.0.0", prov.Descriptor().Version.String())
	relPin1.Release()

	// Next unpinned call swaps back to latest cached version (3.0.0).
	relLatest, err := p.EnsureAndAcquire(context.Background(), []solution.PluginDependency{openDep})
	require.NoError(t, err)
	prov, ok = reg.Get("exec")
	require.True(t, ok)
	assert.Equal(t, "3.0.0", prov.Descriptor().Version.String())
	relLatest.Release()

	// Pre-release 4.0.0-alpha.1 in cache without pre-release opt-in must not
	// cause checkEntryStale to thrash/evict stable 3.0.0.
	spawnsBeforePre := spawnCalls.Load()
	_, err = cache.Put(cacheKey, "4.0.0-alpha.1", platform, []byte("bin-v4-pre"))
	require.NoError(t, err)
	relNoThrash, err := p.EnsureAndAcquire(context.Background(), []solution.PluginDependency{openDep})
	require.NoError(t, err)
	assert.Equal(t, spawnsBeforePre, spawnCalls.Load(), "cached pre-release must not trigger evict/respawn thrashing")
	relNoThrash.Release()
}

func TestPool_EnsureAndAcquire_ConcurrentStartingPinConflict(t *testing.T) {
	t.Parallel()

	cacheDir := t.TempDir()
	cache := NewCache(cacheDir)
	platform := CurrentPlatform()
	cacheKey := PluginCacheKey("exec", solution.PluginKindProvider)

	pathV1, err := cache.Put(cacheKey, "1.0.0", platform, []byte("bin-v1"))
	require.NoError(t, err)
	_, err = cache.Put(cacheKey, "2.0.0", platform, []byte("bin-v2"))
	require.NoError(t, err)

	fetcher := NewFetcher(FetcherConfig{
		Cache:      cache,
		Platform:   platform,
		BinaryName: "mycli",
		Logger:     logr.Discard(),
	})

	spawnEntered := make(chan struct{})
	releaseSpawn := make(chan struct{})
	var firstSpawn sync.Once

	reg := provider.NewRegistry()
	p := NewPool(
		context.Background(),
		fetcher,
		reg,
		logr.Discard(),
		WithIdleTimeout(0),
		WithClientSpawner(func(path string, _ ...ClientOption) (*Client, error) {
			firstSpawn.Do(func() {
				close(spawnEntered)
				<-releaseSpawn
			})
			ver := "2.0.0"
			if path == pathV1 {
				ver = "1.0.0"
			}
			impl := &MockProviderPlugin{
				providers: []string{"exec"},
				descriptors: map[string]*provider.Descriptor{
					"exec": {
						Name:         "exec",
						DisplayName:  "Exec",
						Description:  "Exec provider",
						APIVersion:   "v1",
						Version:      semver.MustParse(ver),
						Category:     "system",
						Capabilities: []provider.Capability{provider.CapabilityFrom},
						Schema:       schemahelper.ObjectSchema(nil, nil),
					},
				},
			}
			return NewClientFromPlugin(impl, "exec"), nil
		}),
	)
	defer p.Shutdown()

	// Goroutine A starts spawning 2.0.0 (latest) and holds its reference.
	relACh := make(chan *Acquisition, 1)
	errACh := make(chan error, 1)
	go func() {
		rel, e := p.EnsureAndAcquire(context.Background(), []solution.PluginDependency{
			{Name: "exec", Kind: solution.PluginKindProvider, Version: "2.0.0"},
		})
		relACh <- rel
		errACh <- e
	}()

	<-spawnEntered

	// Goroutine B arrives while entry is still entryStarting, pinning 1.0.0:
	// it must NOT silently acquire 2.0.0!
	errBCh := make(chan error, 1)
	relBCh := make(chan *Acquisition, 1)
	go func() {
		rel, e := p.EnsureAndAcquire(context.Background(), []solution.PluginDependency{
			{Name: "exec", Kind: solution.PluginKindProvider, Version: "1.0.0"},
		})
		relBCh <- rel
		errBCh <- e
	}()

	// Give B a brief moment to enter wait, then release the 2.0.0 spawn.
	time.Sleep(15 * time.Millisecond)
	close(releaseSpawn)

	errA := <-errACh
	relA := <-relACh
	errB := <-errBCh
	relB := <-relBCh

	// Under concurrent scheduling either A acquires 2.0.0 first (blocking B with
	// ErrPluginBusyVersionConflict) or B swaps idle 2.0.0 to 1.0.0 before A
	// acquires (blocking A with ErrPluginBusyVersionConflict). Neither caller
	// may ever silently receive the wrong version.
	require.True(t, errA == nil || errB == nil, "at least one concurrent caller must succeed")
	if errA != nil {
		assert.ErrorIs(t, errA, ErrPluginBusyVersionConflict)
	}
	if errB != nil {
		assert.ErrorIs(t, errB, ErrPluginBusyVersionConflict)
	}
	if relA != nil && relB == nil {
		prov, ok := reg.Get("exec")
		require.True(t, ok)
		assert.Equal(t, "2.0.0", prov.Descriptor().Version.String())
	}
	if relB != nil && relA == nil {
		prov, ok := reg.Get("exec")
		require.True(t, ok)
		assert.Equal(t, "1.0.0", prov.Descriptor().Version.String())
	}
	if relA != nil {
		relA.Release()
	}
	if relB != nil {
		relB.Release()
	}
}

func TestPool_DependencyForProvider_PreservesOwnershipAcrossReplacementAndTracksRemovedProviders(t *testing.T) {
	t.Parallel()

	cacheDir := t.TempDir()
	cache := NewCache(cacheDir)
	platform := CurrentPlatform()
	cacheKey := PluginCacheKey("toolkit", solution.PluginKindProvider)

	pathV1, err := cache.Put(cacheKey, "1.0.0", platform, []byte("toolkit-v1"))
	require.NoError(t, err)
	pathV2, err := cache.Put(cacheKey, "2.0.0", platform, []byte("toolkit-v2"))
	require.NoError(t, err)

	fetcher := NewFetcher(FetcherConfig{
		Cache:      cache,
		Platform:   platform,
		BinaryName: "mycli",
		Logger:     logr.Discard(),
	})

	v2SpawnEntered := make(chan struct{})
	releaseV2Spawn := make(chan struct{})

	reg := provider.NewRegistry()
	p := NewPool(
		context.Background(),
		fetcher,
		reg,
		logr.Discard(),
		WithIdleTimeout(0),
		WithClientSpawner(func(path string, _ ...ClientOption) (*Client, error) {
			if path == pathV1 {
				impl := &MockProviderPlugin{
					providers: []string{"custom-provider", "legacy-provider"},
					descriptors: map[string]*provider.Descriptor{
						"custom-provider": {
							Name:         "custom-provider",
							DisplayName:  "Custom",
							Description:  "Custom provider",
							APIVersion:   "v1",
							Version:      semver.MustParse("1.0.0"),
							Capabilities: []provider.Capability{provider.CapabilityFrom},
							Schema:       schemahelper.ObjectSchema(nil, nil),
						},
						"legacy-provider": {
							Name:         "legacy-provider",
							DisplayName:  "Legacy",
							Description:  "Legacy provider",
							APIVersion:   "v1",
							Version:      semver.MustParse("1.0.0"),
							Capabilities: []provider.Capability{provider.CapabilityFrom},
							Schema:       schemahelper.ObjectSchema(nil, nil),
						},
					},
				}
				return NewClientFromPlugin(impl, "toolkit"), nil
			}
			if path == pathV2 {
				close(v2SpawnEntered)
				<-releaseV2Spawn
			}
			impl := &MockProviderPlugin{
				providers: []string{"custom-provider"},
				descriptors: map[string]*provider.Descriptor{
					"custom-provider": {
						Name:         "custom-provider",
						DisplayName:  "Custom",
						Description:  "Custom provider",
						APIVersion:   "v1",
						Version:      semver.MustParse("2.0.0"),
						Capabilities: []provider.Capability{provider.CapabilityFrom},
						Schema:       schemahelper.ObjectSchema(nil, nil),
					},
				},
			}
			return NewClientFromPlugin(impl, "toolkit"), nil
		}),
	)
	defer p.Shutdown()

	require.NoError(t, p.Ensure(context.Background(), []solution.PluginDependency{
		{Name: "toolkit", Kind: solution.PluginKindProvider, Version: "1.0.0"},
	}))

	swapDone := make(chan error, 1)
	go func() {
		swapDone <- p.Ensure(context.Background(), []solution.PluginDependency{
			{Name: "toolkit", Kind: solution.PluginKindProvider, Version: "2.0.0"},
		})
	}()

	<-v2SpawnEntered
	// While the v2 replacement is still starting (registeredProviders empty),
	// DependencyForProvider preserves ownership from the replaced entry.
	depDuringSwap, ok := p.DependencyForProvider("custom-provider")
	require.True(t, ok, "ownership must remain visible while replacement entry is starting")
	assert.Equal(t, "toolkit", depDuringSwap.LocalName())

	close(releaseV2Spawn)
	require.NoError(t, <-swapDone)

	// After v2 completes without legacy-provider, active ownership drops legacy-provider
	// while ProvidersForPlugin retains both names for cache invalidation.
	_, legacyOwned := p.DependencyForProvider("legacy-provider")
	assert.False(t, legacyOwned, "provider removed in v2 must no longer report active pool ownership")
	allProviders := p.ProvidersForPlugin("toolkit")
	assert.ElementsMatch(t, []string{"custom-provider", "legacy-provider"}, allProviders)
}

func TestPool_ProvenanceForProvider(t *testing.T) {
	t.Parallel()

	var nilPool *Pool
	ver, src, ok := nilPool.ProvenanceForProvider("custom-provider")
	assert.False(t, ok)
	assert.Empty(t, ver)
	assert.Empty(t, src)

	cacheDir := t.TempDir()
	cache := NewCache(cacheDir)
	platform := CurrentPlatform()
	cacheKey := PluginCacheKey("custom-provider", solution.PluginKindProvider)
	_, err := cache.Put(cacheKey, "1.4.2", platform, []byte("bin-v142"))
	require.NoError(t, err)

	fetcher := NewFetcher(FetcherConfig{
		Cache:      cache,
		Platform:   platform,
		BinaryName: "mycli",
		Logger:     logr.Discard(),
	})

	reg := provider.NewRegistry()
	p := NewPool(
		context.Background(),
		fetcher,
		reg,
		logr.Discard(),
		WithIdleTimeout(0),
		WithClientSpawner(func(_ string, _ ...ClientOption) (*Client, error) {
			impl := &MockProviderPlugin{
				providers: []string{"custom-provider"},
				descriptors: map[string]*provider.Descriptor{
					"custom-provider": {
						Name:         "custom-provider",
						DisplayName:  "Custom",
						Description:  "Self-reports 0.1.0 while fetched as 1.4.2",
						APIVersion:   "v1",
						Version:      semver.MustParse("0.1.0"),
						Capabilities: []provider.Capability{provider.CapabilityFrom},
						Schema:       schemahelper.ObjectSchema(nil, nil),
					},
				},
			}
			return NewClientFromPlugin(impl, "custom-provider"), nil
		}),
	)
	defer p.Shutdown()

	_, _, ok = p.ProvenanceForProvider("custom-provider")
	assert.False(t, ok)

	require.NoError(t, p.Ensure(context.Background(), []solution.PluginDependency{
		{Name: "custom-provider", Kind: solution.PluginKindProvider, Version: "1.4.2"},
	}))

	ver, src, ok = p.ProvenanceForProvider("custom-provider")
	require.True(t, ok)
	assert.Equal(t, "1.4.2", ver)
	assert.Equal(t, provider.SourcePlugin, src)

	p.Adopt("unregistered-entry", NewClientFromPlugin(&MockProviderPlugin{}, "unregistered-entry"), solution.PluginDependency{
		Name: "unregistered-entry",
		Kind: solution.PluginKindProvider,
	}, nil)
	_, _, ok = p.ProvenanceForProvider("unregistered-entry")
	assert.False(t, ok, "entry without registered providers must not claim provenance by name")

	assert.Equal(t, "team-catalog", poolEntrySource(FetchResult{Catalog: "team-catalog"}, solution.PluginDependency{}))
	assert.Equal(t, "local", poolEntrySource(FetchResult{Catalog: "local", FromCache: true}, solution.PluginDependency{}))
	assert.Equal(t, "dep-catalog", poolEntrySource(FetchResult{}, solution.PluginDependency{Catalog: "dep-catalog"}))
	assert.Equal(t, "local", poolEntrySource(FetchResult{}, solution.PluginDependency{Source: &solution.PluginSource{Built: true}}))
	assert.Equal(t, provider.SourcePlugin, poolEntrySource(FetchResult{FromCache: true}, solution.PluginDependency{}))
	assert.Equal(t, provider.SourcePlugin, poolEntrySource(FetchResult{}, solution.PluginDependency{}))
}

func BenchmarkPool_EnsureAndAcquire_CachedFreshCheck(b *testing.B) {
	cacheDir := b.TempDir()
	cache := NewCache(cacheDir)
	platform := CurrentPlatform()
	cacheKey := PluginCacheKey("exec", solution.PluginKindProvider)
	_, err := cache.Put(cacheKey, "1.0.0", platform, []byte("bin-v1"))
	if err != nil {
		b.Fatal(err)
	}

	fetcher := NewFetcher(FetcherConfig{
		Cache:      cache,
		Platform:   platform,
		BinaryName: "mycli",
		Logger:     logr.Discard(),
	})

	reg := provider.NewRegistry()
	p := NewPool(
		context.Background(),
		fetcher,
		reg,
		logr.Discard(),
		WithIdleTimeout(0),
		WithClientSpawner(func(_ string, _ ...ClientOption) (*Client, error) {
			impl := &MockProviderPlugin{
				providers: []string{"exec"},
				descriptors: map[string]*provider.Descriptor{
					"exec": {
						Name:         "exec",
						DisplayName:  "Exec",
						Description:  "Exec provider",
						APIVersion:   "v1",
						Version:      semver.MustParse("1.0.0"),
						Category:     "system",
						Capabilities: []provider.Capability{provider.CapabilityFrom},
						Schema:       schemahelper.ObjectSchema(nil, nil),
					},
				},
			}
			return NewClientFromPlugin(impl, "exec"), nil
		}),
	)
	defer p.Shutdown()

	ctx := context.Background()
	deps := []solution.PluginDependency{{Name: "exec", Kind: solution.PluginKindProvider, Version: "latest"}}
	rel, err := p.EnsureAndAcquire(ctx, deps)
	if err != nil {
		b.Fatal(err)
	}
	rel.Release()

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		r, e := p.EnsureAndAcquire(ctx, deps)
		if e != nil {
			b.Fatal(e)
		}
		r.Release()
	}
}

func TestPool_CatalogQualifiedDeny_AdoptedEntryWithUnqualifiedAcquire(t *testing.T) {
	denyPol := NewDenyPolicy(DeniedPlugin("official/exec"))
	reg := provider.NewRegistry()
	p := NewPool(context.Background(), nil, reg, logr.Discard(),
		WithIdleTimeout(0),
		WithDeniedPlugins(denyPol),
	)
	defer p.Shutdown()

	p.Adopt("exec", &Client{name: "exec", path: "/fake/exec"},
		solution.PluginDependency{Name: "exec", Catalog: "official", Kind: solution.PluginKindProvider}, nil)

	_, err := p.EnsureAndAcquire(context.Background(), []solution.PluginDependency{
		{Name: "exec", Kind: solution.PluginKindProvider},
	})
	require.ErrorIs(t, err, ErrPluginDenied)
}

func TestPool_EnsureAndAcquire_SkipsBuiltinProvider(t *testing.T) {
	reg := provider.NewRegistry()
	p := NewPool(context.Background(), nil, reg, logr.Discard(),
		WithDisableExternal(true),
	)
	defer p.Shutdown()

	acq, err := p.EnsureAndAcquire(context.Background(), []solution.PluginDependency{
		{Name: "env", Kind: solution.PluginKindProvider, Version: "latest"},
		{Name: "my-env", Kind: solution.PluginKindProvider, Source: &solution.PluginSource{Artifact: "env"}},
	})
	require.NoError(t, err)
	require.Len(t, acq.Deps, 2)
	assert.Empty(t, p.entries)
	acq.Release()
}

func TestPool_EnsureAndAcquire_ExplicitSourceShadowsExistingBuiltin(t *testing.T) {
	cacheDir := t.TempDir()
	cache := NewCache(cacheDir)
	platform := CurrentPlatform()

	reg := provider.NewRegistry()
	builtinEnv := &provider.MockProvider{Name: "env"}
	require.NoError(t, reg.Register(builtinEnv))

	cat := newMockCatalog()
	cat.addArtifact(testRef("env", "2.0.0"), []byte("ext-env-bin"))

	fetcher := NewFetcher(FetcherConfig{
		CatalogFetcher: cat,
		Cache:          cache,
		Platform:       platform,
		BinaryName:     "mycli",
		Logger:         logr.Discard(),
	})

	p := NewPool(
		context.Background(),
		fetcher,
		reg,
		logr.Discard(),
		WithIdleTimeout(0),
		WithClientSpawner(func(path string, _ ...ClientOption) (*Client, error) {
			require.NotEmpty(t, path)
			impl := &MockProviderPlugin{
				providers: []string{"env"},
				descriptors: map[string]*provider.Descriptor{
					"env": {
						Name:         "env",
						DisplayName:  "External Env",
						Description:  "External env provider",
						APIVersion:   "v1",
						Version:      semver.MustParse("2.0.0"),
						Category:     "system",
						Capabilities: []provider.Capability{provider.CapabilityFrom},
						Schema:       schemahelper.ObjectSchema(nil, nil),
					},
				},
			}
			return NewClientFromPlugin(impl, "env"), nil
		}),
	)
	defer p.Shutdown()

	dep := solution.PluginDependency{
		Name:    "env",
		Kind:    solution.PluginKindProvider,
		Version: "2.0.0",
		Catalog: "test",
	}
	acq, err := p.EnsureAndAcquire(context.Background(), []solution.PluginDependency{dep})
	require.NoError(t, err)
	defer acq.Release()

	// Shared registry retains the host builtin for concurrent callers.
	sharedProv, ok := reg.Get("env")
	require.True(t, ok)
	assert.Same(t, builtinEnv, sharedProv)

	// Entry-scoped lookup returns the external 2.0.0 provider.
	extProv, ok := p.ProviderForDependency(dep)
	require.True(t, ok)
	require.NotNil(t, extProv.Descriptor())
	assert.Equal(t, "2.0.0", extProv.Descriptor().Version.String())

	// RegisteredProvider also prefers the entry-scoped wrapper over the shared builtin.
	regProv, ok := p.RegisteredProvider("env")
	require.True(t, ok)
	require.NotNil(t, regProv.Descriptor())
	assert.Equal(t, "2.0.0", regProv.Descriptor().Version.String())
}

func TestSanitizeDirectoryInputs_MoveAndRelativeTo(t *testing.T) {
	solDir := t.TempDir()
	outDir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(solDir, "src"), 0o750))

	ctx := runmode.WithMode(provider.WithSolutionDirectory(context.Background(), solDir), runmode.API)
	ctx = provider.WithExecutionMode(ctx, provider.CapabilityAction)
	ctx = provider.WithOutputDirectory(ctx, outDir)

	// "copy" reads source from solDir and writes destination into outDir.
	copySanitized, err := sanitizeDirectoryInputs(ctx, map[string]any{
		"operation":   "copy",
		"path":        "src",
		"destination": "copied",
		"relativeTo":  "solution",
	})
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(solDir, "src"), copySanitized["path"])
	assert.Equal(t, filepath.Join(outDir, "copied"), copySanitized["destination"])

	// "move" treats both path and destination as mutating inside outDir and forbids root removal.
	moveSanitized, err := sanitizeDirectoryInputs(ctx, map[string]any{
		"operation":   "move",
		"path":        "copied",
		"destination": "moved",
	})
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(outDir, "copied"), moveSanitized["path"])
	assert.Equal(t, filepath.Join(outDir, "moved"), moveSanitized["destination"])

	_, err = sanitizeDirectoryInputs(ctx, map[string]any{
		"operation":   "move",
		"path":        outDir,
		"destination": "moved",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "cannot remove workspace root")
}
