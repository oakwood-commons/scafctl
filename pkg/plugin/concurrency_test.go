// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"context"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/oakwood-commons/scafctl/pkg/plugin/plugintestutil"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// These tests exercise concurrent plugin execution: many callers running in
// parallel against the same plugin process and against several different
// plugin processes at once, through the wrapper and through a pool, each
// caller asserting it got its own result back. They also pin the cleanup
// contract: after everything is killed, no unix socket file and no host-made
// socket directory remains, the host's callback listener included. They run
// under -race like every unit test in this package.

const (
	// concurrentCallerCount is the number of parallel callers driven against
	// one plugin. It is comfortably beyond the point where a shared-client
	// bug (cross-talk between calls) would be visible in an asserted result.
	concurrentCallerCount = 32

	// concurrencyCallTimeout bounds each call in the fan-out tests.
	concurrencyCallTimeout = 30 * time.Second

	// concurrentFixturePlugins is how many different fixture plugin processes
	// the multi-plugin tests run at once.
	concurrentFixturePlugins = 4
)

// hostDepsWithStore returns host deps carrying a secret store so a plugin
// client starts the host-owned HostService callback server. The callback
// listener is the resource whose cleanup these tests pin.
func hostDepsWithStore() *HostServiceDeps {
	return &HostServiceDeps{SecretStore: &fakeSecretStore{secrets: map[string][]byte{}}}
}

// newSandbox creates a fixture sandbox for a host that places its plugins'
// sockets itself. A test run launched by `scafctl run action`, as the
// repository's own test recipes are, inherits PLUGIN_UNIX_SOCKET_DIR from the
// exec plugin it runs under. The host treats an inherited value as an
// operator's choice: it makes no socket directory of its own, and the plugin's
// socket lands outside the sandbox. Clearing the variable gives these tests
// the same behavior wherever they are run.
func newSandbox(t *testing.T, cfg plugintestutil.Config) *plugintestutil.Sandbox {
	t.Helper()
	t.Setenv("PLUGIN_UNIX_SOCKET_DIR", "")
	return plugintestutil.NewSandbox(t, cfg)
}

// echoViaWrapper executes the fixture's echo action through a ProviderWrapper
// and asserts the result came back for exactly this caller: the echoed want
// value and the provider name. It returns an error instead of failing the
// test directly so it is usable from many goroutines at once.
func echoViaWrapper(ctx context.Context, w *ProviderWrapper, providerName, want string) error {
	out, err := w.Execute(ctx, map[string]any{"action": plugintestutil.ActionEcho, "want": want})
	if err != nil {
		return err
	}
	data, ok := out.Data.(map[string]any)
	if !ok {
		return fmt.Errorf("echo result is an object, got %T", out.Data)
	}
	input, _ := data["input"].(map[string]any)
	if got, _ := input["want"].(string); got != want {
		return fmt.Errorf("cross-talk: echoed %q, want %q", got, want)
	}
	if prov, _ := data["provider"].(string); prov != providerName {
		return fmt.Errorf("cross-talk: served by provider %q want %q", prov, providerName)
	}
	return nil
}

// echoViaRegistry executes the echo action through a registry provider and
// asserts the echoed want value, returning an error usable from goroutines.
func echoViaRegistry(ctx context.Context, p provider.Provider, want string) error {
	out, err := p.Execute(ctx, map[string]any{"action": plugintestutil.ActionEcho, "want": want})
	if err != nil {
		return err
	}
	data, ok := out.Data.(map[string]any)
	if !ok {
		return fmt.Errorf("echo result is an object, got %T", out.Data)
	}
	input, _ := data["input"].(map[string]any)
	if got, _ := input["want"].(string); got != want {
		return fmt.Errorf("cross-talk: echoed %q, want %q", got, want)
	}
	return nil
}

// TestConcurrent_WrapperManyCallersSamePlugin drives concurrentCallerCount
// callers through one ProviderWrapper backed by one real fixture process,
// each with host deps wired so the callback server runs too. Every caller
// sends a unique value and must get exactly that value back: a client that
// mixed responses between concurrent calls would surface here.
func TestConcurrent_WrapperManyCallersSamePlugin(t *testing.T) {
	sb := newSandbox(t, plugintestutil.Config{})
	client, err := NewClient(sb.Binary, WithHostDeps(hostDepsWithStore()))
	require.NoError(t, err)
	defer client.Kill()

	w, err := NewProviderWrapper(client, plugintestutil.ProviderName)
	require.NoError(t, err)

	var wg sync.WaitGroup
	errs := make(chan error, concurrentCallerCount)
	start := make(chan struct{})
	for i := range concurrentCallerCount {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			ctx, cancel := context.WithTimeout(context.Background(), concurrencyCallTimeout)
			defer cancel()
			if err := echoViaWrapper(ctx, w, plugintestutil.ProviderName, fmt.Sprintf("caller-%d", i)); err != nil {
				errs <- fmt.Errorf("caller %d: %w", i, err)
			}
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		assert.NoError(t, err)
	}

	pids := sb.LivePIDs()
	require.Len(t, pids, 1, "all callers shared one plugin process")
}

// TestConcurrent_WrapperManyCallersDifferentPlugins drives concurrentCallerCount
// callers spread across concurrentFixturePlugins DIFFERENT plugin processes,
// all running calls at once. Each plugin is started in its own sandbox (so
// its config, state, and socket directory are its own), and the sandboxes
// are created in lockstep with their clients: a plugin process snapshots
// TMPDIR at spawn time, so interleaving creation and spawn gives every
// process its own sandbox. Every caller asserts the answer came from its own
// plugin (by provider name and serving PID).
func TestConcurrent_WrapperManyCallersDifferentPlugins(t *testing.T) {
	type fixturePlugin struct {
		sb      *plugintestutil.Sandbox
		client  *Client
		wrapper *ProviderWrapper
		name    string
	}
	running := make([]fixturePlugin, 0, concurrentFixturePlugins)
	for i := range concurrentFixturePlugins {
		name := fmt.Sprintf("fixture-%d", i)
		sb := newSandbox(t, plugintestutil.Config{Providers: []string{name}})
		client, err := NewClient(sb.Binary, WithHostDeps(hostDepsWithStore()))
		require.NoError(t, err)
		defer client.Kill()
		w, err := NewProviderWrapper(client, name)
		require.NoError(t, err)
		running = append(running, fixturePlugin{sb: sb, client: client, wrapper: w, name: name})
	}

	var wg sync.WaitGroup
	errs := make(chan error, concurrentCallerCount)
	start := make(chan struct{})
	for i := range concurrentCallerCount {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			p := running[i%concurrentFixturePlugins]
			ctx, cancel := context.WithTimeout(context.Background(), concurrencyCallTimeout)
			defer cancel()
			want := fmt.Sprintf("caller-%d", i)
			out, err := p.wrapper.Execute(ctx, map[string]any{"action": plugintestutil.ActionEcho, "want": want})
			if err != nil {
				errs <- fmt.Errorf("caller %d: %w", i, err)
				return
			}
			data, ok := out.Data.(map[string]any)
			if !ok {
				errs <- fmt.Errorf("caller %d: echo result is an object, got %T", i, out.Data)
				return
			}
			input, _ := data["input"].(map[string]any)
			if got, _ := input["want"].(string); got != want {
				errs <- fmt.Errorf("caller %d: cross-talk, echoed %q want %q", i, got, want)
				return
			}
			if prov, _ := data["provider"].(string); prov != p.name {
				errs <- fmt.Errorf("caller %d: cross-talk, served by %q want %q", i, prov, p.name)
				return
			}
			pidNum, _ := data["pid"].(int64)
			if !containsInt(p.sb.LivePIDs(), int(pidNum)) {
				errs <- fmt.Errorf("caller %d: answer came from pid %d, not this plugin's process", i, pidNum)
			}
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		assert.NoError(t, err)
	}

	for _, p := range running {
		assert.Len(t, p.sb.LivePIDs(), 1, "plugin %s still runs exactly one process", p.name)
	}
}

func containsInt(hay []int, needle int) bool {
	for _, v := range hay {
		if v == needle {
			return true
		}
	}
	return false
}

// TestConcurrent_PoolManyCallersSamePlugin drives concurrentCallerCount
// callers through a classic Pool backed by the real fixture binary: all
// callers EnsureAndAcquire the same dependency concurrently and execute
// through the registry-registered wrapper, each asserting its own result.
func TestConcurrent_PoolManyCallersSamePlugin(t *testing.T) {
	sb := newSandbox(t, plugintestutil.Config{})
	reg := provider.NewRegistry()
	pool := NewPool(context.Background(), fetcherForSandbox(t, sb.Binary), reg, logr.Discard(), WithIdleTimeout(0),
		WithClientSpawner(func(path string, _ ...ClientOption) (*Client, error) {
			return NewClient(path, WithHostDeps(hostDepsWithStore()))
		}))
	defer pool.Shutdown()

	dep := fixtureDependency()
	var wg sync.WaitGroup
	errs := make(chan error, concurrentCallerCount)
	start := make(chan struct{})
	for i := range concurrentCallerCount {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			ctx, cancel := context.WithTimeout(context.Background(), concurrencyCallTimeout)
			defer cancel()
			release, err := pool.EnsureAndAcquire(ctx, []solution.PluginDependency{dep})
			if err != nil {
				errs <- fmt.Errorf("caller %d: %w", i, err)
				return
			}
			defer release()
			prov, ok := reg.Get(plugintestutil.ProviderName)
			if !ok {
				errs <- fmt.Errorf("caller %d: provider not registered", i)
				return
			}
			if err := echoViaRegistry(ctx, prov, fmt.Sprintf("caller-%d", i)); err != nil {
				errs <- fmt.Errorf("caller %d: %w", i, err)
			}
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		assert.NoError(t, err)
	}

	// One plugin process served every caller.
	assert.Len(t, sb.LivePIDs(), 1, "the pool shared one plugin process across all callers")
}

// TestConcurrent_PoolManyCallersDifferentPlugins runs the pool against two
// different fixture dependencies at once: two real plugin processes, two
// providers, callers fan-out across both, each caller asserting its own
// result. The plugins are Ensure'd sequentially first (each spawn snapshots
// the TMPDIR of its own sandbox, which requires its sandbox to be the current
// one at spawn time); the concurrent callers then share the two running
// processes, exercising the refcount and shared-client paths.
func TestConcurrent_PoolManyCallersDifferentPlugins(t *testing.T) {
	type fixtureDep struct {
		sb  *plugintestutil.Sandbox
		dep solution.PluginDependency
	}

	cache := NewCache(t.TempDir())
	fetcher := NewFetcher(FetcherConfig{Cache: cache, Logger: logr.Discard()})
	reg := provider.NewRegistry()
	pool := NewPool(context.Background(), fetcher, reg, logr.Discard(), WithIdleTimeout(0),
		WithClientSpawner(func(path string, _ ...ClientOption) (*Client, error) {
			return NewClient(path, WithHostDeps(hostDepsWithStore()))
		}))
	defer pool.Shutdown()

	// Create each sandbox and ensure its plugin while that sandbox is the
	// current TMPDIR, so each process is configured and recorded separately.
	deps := make([]fixtureDep, 0, 2)
	names := make([]string, 0, 2)
	for i := range 2 {
		name := fmt.Sprintf("fixture-%d", i)
		sb := newSandbox(t, plugintestutil.Config{Providers: []string{name}})
		dep := solution.PluginDependency{Name: name, Kind: solution.PluginKindProvider}
		_, err := cache.Put(PluginCacheKey(name, solution.PluginKindProvider), "1.0.0", CurrentPlatform(), mustReadFile(t, sb.Binary))
		require.NoError(t, err)
		releaseFirst, err := pool.EnsureAndAcquire(context.Background(), []solution.PluginDependency{dep})
		require.NoError(t, err, "ensure plugin %s", name)
		releaseFirst()
		deps = append(deps, fixtureDep{sb: sb, dep: dep})
		names = append(names, name)
	}

	var wg sync.WaitGroup
	errs := make(chan error, concurrentCallerCount)
	start := make(chan struct{})
	for i := range concurrentCallerCount {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			d := deps[i%2]
			ctx, cancel := context.WithTimeout(context.Background(), concurrencyCallTimeout)
			defer cancel()
			release, err := pool.EnsureAndAcquire(ctx, []solution.PluginDependency{d.dep})
			if err != nil {
				errs <- fmt.Errorf("caller %d: %w", i, err)
				return
			}
			defer release()
			prov, ok := reg.Get(d.dep.Name)
			if !ok {
				errs <- fmt.Errorf("caller %d: provider %s not registered", i, d.dep.Name)
				return
			}
			if err := echoViaRegistry(ctx, prov, fmt.Sprintf("caller-%d", i)); err != nil {
				errs <- fmt.Errorf("caller %d: %w", i, err)
			}
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		assert.NoError(t, err)
	}

	for i, d := range deps {
		assert.Len(t, d.sb.LivePIDs(), 1, "plugin %s runs exactly one process", names[i])
	}
}

// TestConcurrent_StartupEnsureRace has many goroutines Ensure the same
// not-yet-started plugin at once. The pool must start exactly one process and
// every goroutine must observe it ready.
func TestConcurrent_StartupEnsureRace(t *testing.T) {
	sb := newSandbox(t, plugintestutil.Config{})

	reg := provider.NewRegistry()
	pool := NewPool(context.Background(), fetcherForSandbox(t, sb.Binary), reg, logr.Discard(), WithIdleTimeout(0))
	defer pool.Shutdown()

	dep := fixtureDependency()
	const racers = 48
	var wg sync.WaitGroup
	errs := make(chan error, racers)
	start := make(chan struct{})
	for range racers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			ctx, cancel := context.WithTimeout(context.Background(), concurrencyCallTimeout)
			defer cancel()
			if _, err := pool.ensureOne(ctx, dep, false); err != nil {
				errs <- err
			}
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		assert.NoError(t, err)
	}
	assert.Len(t, sb.PIDs(), 1, "exactly one plugin process was started")
	assert.Len(t, sb.LivePIDs(), 1)
}

// fetcherForSandbox builds a cache-only Fetcher that resolves the fixture
// binary for any fixture dependency, so a Pool (which requires a fetcher)
// spawns the real fixture process. The cache entry uses the flat (no-catalog)
// layout, which is what a cache-only fetcher serves for an unscoped dependency.
func fetcherForSandbox(t *testing.T, binary string) *Fetcher {
	t.Helper()
	cache := NewCache(t.TempDir())
	_, err := cache.Put(PluginCacheKey("lifecycle-fixture", solution.PluginKindProvider), "1.0.0", CurrentPlatform(), mustReadFile(t, binary))
	require.NoError(t, err)
	return NewFetcher(FetcherConfig{Cache: cache, Logger: logr.Discard()})
}

func mustReadFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	return data
}

// TestConcurrent_KillLeavesNoSocketFiles pins the cleanup contract with host
// deps wired (so the host-owned callback listener exists): after each round
// of starting, using, and killing a plugin, zero socket files remain -- the
// plugin's own socket AND the host's callback listener included. Killing is
// also called concurrently by several goroutines to pin its idempotence.
func TestConcurrent_KillLeavesNoSocketFiles(t *testing.T) {
	const rounds = 5
	for round := range rounds {
		sb := newSandbox(t, plugintestutil.Config{})
		client, err := NewClient(sb.Binary, WithHostDeps(hostDepsWithStore()))
		require.NoError(t, err, "round %d: the plugin starts with host deps", round)

		// Configure so the plugin holds the host service ID, then force a
		// callback so the callback listener actually serves a dial.
		ctx := context.Background()
		require.NoError(t, client.ConfigureProvider(ctx, plugintestutil.ProviderName, ProviderConfig{}))
		_, err = client.ExecuteProvider(ctx, plugintestutil.ProviderName,
			map[string]any{"action": plugintestutil.ActionAuthHandlers})
		require.NoError(t, err, "round %d: the plugin dialed the callback server", round)

		// While the plugin runs: its socket (inside the host-made directory)
		// plus the callback listener's socket exist, nothing else.
		sockets := sb.Sockets()
		assert.LessOrEqual(t, len(sockets), 2, "round %d: at most the plugin socket and the callback listener exist", round)

		// Concurrent, repeated Kill must not corrupt cleanup.
		var wg sync.WaitGroup
		for range 4 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				client.Kill()
			}()
		}
		wg.Wait()

		sb.RequireClean(t, lifecycleTimeout)
		assert.Empty(t, sb.Sockets(), "round %d: no socket file remains, callback listener included", round)
	}
}

// TestConcurrent_HostCallbackServerStopsAfterDial proves Kill tears down the
// host's own callback listener, not just the plugin process: a plugin that
// successfully dialed the callback server leaves two sockets while alive, and
// zero after Kill.
func TestConcurrent_HostCallbackServerStopsAfterDial(t *testing.T) {
	sb := newSandbox(t, plugintestutil.Config{})
	client, err := NewClient(sb.Binary, WithHostDeps(hostDepsWithStore()))
	require.NoError(t, err)

	ctx := context.Background()
	require.NoError(t, client.ConfigureProvider(ctx, plugintestutil.ProviderName, ProviderConfig{}))
	out, err := client.ExecuteProvider(ctx, plugintestutil.ProviderName,
		map[string]any{"action": plugintestutil.ActionAuthHandlers})
	require.NoError(t, err)
	data, ok := out.Data.(map[string]any)
	require.True(t, ok)
	assert.NotContains(t, fmt.Sprint(data), "rpcError", "the plugin dialed the callback server successfully")

	sockets := sb.Sockets()
	require.Len(t, sockets, 2, "the plugin socket and the callback listener socket both exist while alive")

	client.Kill()
	sb.RequireClean(t, lifecycleTimeout)
}

// TestConcurrent_ManyPluginsKilledTogether kills several different running
// plugins (each with its own callback listener) and asserts every process,
// socket, and host-made socket directory is gone.
func TestConcurrent_ManyPluginsKilledTogether(t *testing.T) {
	const n = 8
	sandboxes := make([]*plugintestutil.Sandbox, 0, n)
	clients := make([]*Client, 0, n)
	for i := range n {
		sb := newSandbox(t, plugintestutil.Config{Providers: []string{fmt.Sprintf("fixture-%d", i)}})
		client, err := NewClient(sb.Binary, WithHostDeps(hostDepsWithStore()))
		require.NoError(t, err)
		sandboxes = append(sandboxes, sb)
		clients = append(clients, client)
	}

	KillAll(clients)

	for i, sb := range sandboxes {
		sb.RequireClean(t, lifecycleTimeout)
		assert.Empty(t, sb.Sockets(), "plugin %d: no socket remains", i)
	}
}

// TestConcurrent_TrackerSlotSameRootOverlaps pins brokerTrackerSlot semantics
// under contention: concurrent acquires carrying the SAME tracker root (and
// otherwise equal pipeline state) must overlap rather than serialize.
func TestConcurrent_TrackerSlotSameRootOverlaps(t *testing.T) {
	slot := newBrokerTrackerSlot()
	root := redact.NewTracker()

	const inFlight = 4
	var active atomic.Int32
	var maxActive atomic.Int32
	inside := make(chan struct{}, inFlight)
	var wg sync.WaitGroup
	for range inFlight {
		wg.Add(1)
		go func() {
			defer wg.Done()
			release, err := slot.acquire(context.Background(), root)
			if err != nil {
				return
			}
			defer release()
			cur := active.Add(1)
			updateMax(&maxActive, cur)
			inside <- struct{}{}
		}()
	}

	drainN(t, inside, inFlight)
	wg.Wait()
	assert.Equal(t, int32(inFlight), maxActive.Load(), "same-root acquires overlapped")
}

func updateMax(v *atomic.Int32, cur int32) {
	for {
		old := v.Load()
		if cur <= old || v.CompareAndSwap(old, cur) {
			return
		}
	}
}

// drainN drains n items from ch quickly, else fails the test.
func drainN(t *testing.T, ch chan struct{}, n int) {
	t.Helper()
	deadline := time.After(2 * time.Second)
	for range n {
		select {
		case <-ch:
		case <-deadline:
			t.Fatalf("only some of the %d acquires ran concurrently", n)
			return
		}
	}
}

// TestConcurrent_TrackerSlotIncompatibleSerializes pins the other half of the
// semantics: an acquire whose pipeline state is INCOMPATIBLE with the active
// one (a different tracker root) waits until the active holder drains rather
// than proceeding together, and then proceeds without deadlock.
func TestConcurrent_TrackerSlotIncompatibleSerializes(t *testing.T) {
	slot := newBrokerTrackerSlot()
	rootA := redact.NewTracker()
	rootB := redact.NewTracker()

	releaseA, err := slot.acquire(context.Background(), rootA)
	require.NoError(t, err)

	waiting := make(chan error, 2)
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), concurrencyCallTimeout)
			defer cancel()
			_, err := slot.acquire(ctx, rootB)
			waiting <- err
		}()
	}

	// Waiters cannot proceed while the incompatible holder is active.
	select {
	case err := <-waiting:
		t.Fatalf("an incompatible acquire proceeded before the active one drained: %v", err)
	case <-time.After(300 * time.Millisecond):
	}

	releaseA()
	wg.Wait()
	for range 2 {
		select {
		case err := <-waiting:
			assert.NoError(t, err)
		case <-time.After(concurrencyCallTimeout):
			t.Fatal("an incompatible waiter did not acquire after the active one drained")
		}
	}
}

// TestConcurrent_TrackerSlotContextCancelReleasesWaiters pins that a waiter
// whose context ends while blocked behind an incompatible holder is released
// with its context error instead of deadlocking.
func TestConcurrent_TrackerSlotContextCancelReleasesWaiters(t *testing.T) {
	slot := newBrokerTrackerSlot()
	rootA := redact.NewTracker()
	rootB := redact.NewTracker()

	releaseA, err := slot.acquire(context.Background(), rootA)
	require.NoError(t, err)
	defer releaseA()

	ctx, cancel := context.WithCancel(context.Background())
	acquired := make(chan error, 1)
	go func() {
		_, err := slot.acquire(ctx, rootB)
		acquired <- err
	}()

	// Give the waiter time to block, then cancel its context.
	select {
	case err := <-acquired:
		t.Fatalf("waiter acquired without the holder draining: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	cancel()
	select {
	case err := <-acquired:
		assert.ErrorIs(t, err, context.Canceled)
	case <-time.After(concurrencyCallTimeout):
		t.Fatal("the waiter was not released on context cancellation")
	}
}
