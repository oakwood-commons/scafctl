// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/go-logr/logr/funcr"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/plugin/plugintestutil"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// These tests run the real fixture plugin behind a pool, the way a long-lived
// host (the API server, the MCP server) holds plugins. What they establish: a
// plugin whose process exited or whose call timed out is never handed out
// again, the pool does not leak its process, and the next Ensure after the
// failed requests have finished starts a fresh process.

// callMode is how the provider is called: the unary RPC, or the streaming one.
// ProviderWrapper streams for actions, so an action execution mode selects it.
type callMode struct {
	name string
	ctx  func(context.Context) context.Context
}

var callModes = []callMode{
	{name: "unary", ctx: func(ctx context.Context) context.Context { return ctx }},
	{name: "streaming", ctx: func(ctx context.Context) context.Context {
		return provider.WithExecutionMode(ctx, provider.CapabilityAction)
	}},
}

// callProvider calls prov the way a request would, bounded by limit.
func callProvider(prov provider.Provider, mode callMode, limit time.Duration, input map[string]any) (*provider.Output, error) {
	ctx, cancel := context.WithTimeout(mode.ctx(context.Background()), limit)
	defer cancel()
	return prov.Execute(ctx, input)
}

// echoPID calls the provider with the default action and returns the ID of the
// process that served it.
func echoPID(t *testing.T, prov provider.Provider, mode callMode) int64 {
	t.Helper()
	out, err := callProvider(prov, mode, defaultCallLimit, map[string]any{"action": plugintestutil.ActionEcho})
	require.NoError(t, err)
	data, ok := out.Data.(map[string]any)
	require.True(t, ok, "output data is %T", out.Data)
	pid, ok := data["pid"].(int64)
	require.True(t, ok, "pid is %T", data["pid"])
	return pid
}

// withEndedContext runs call with a context whose deadline passed a second ago.
func withEndedContext(call func(ctx context.Context) error) error {
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	return call(ctx)
}

// endedContextCalls call a provider with a context whose deadline passed before
// the call began: an execution through each of the two RPCs, and a what-if
// preview.
var endedContextCalls = map[string]func(prov provider.Provider) error{
	"unary": func(prov provider.Provider) error {
		return withEndedContext(func(ctx context.Context) error {
			_, err := prov.Execute(callModes[0].ctx(ctx), map[string]any{"action": plugintestutil.ActionEcho})
			return err
		})
	},
	"streaming": func(prov provider.Provider) error {
		return withEndedContext(func(ctx context.Context) error {
			_, err := prov.Execute(callModes[1].ctx(ctx), map[string]any{"action": plugintestutil.ActionEcho})
			return err
		})
	},
	"what-if": func(prov provider.Provider) error {
		return withEndedContext(func(ctx context.Context) error {
			_, err := prov.Descriptor().WhatIf(ctx, map[string]any{"action": plugintestutil.ActionEcho})
			return err
		})
	},
}

// requireCallerTimeout checks that err is the caller's own timeout: a deadline
// error that exits with the timeout code and does not say the plugin exited.
func requireCallerTimeout(t *testing.T, err error) {
	t.Helper()
	require.Error(t, err)
	assert.ErrorIs(t, err, context.DeadlineExceeded)
	assert.NotErrorIs(t, err, ErrPluginExited)
	assert.Equal(t, exitcode.TimeoutError, exitcode.GetCode(err))
}

// logRecorder captures what a pool logs, so a test can count events.
type logRecorder struct {
	mu    sync.Mutex
	lines []string
}

func (r *logRecorder) logger() logr.Logger {
	return funcr.New(func(prefix, args string) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.lines = append(r.lines, prefix+" "+args)
	}, funcr.Options{Verbosity: 1})
}

func (r *logRecorder) count(substr string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, l := range r.lines {
		if strings.Contains(l, substr) {
			n++
		}
	}
	return n
}

// failure is one way a plugin call fails, as input to the fixture.
type failure struct {
	input map[string]any
	limit time.Duration
	// message is a regexp the failed call's message must match.
	message string
	// processSurvives is whether the plugin process is still running after the
	// failed call: a process that exited is gone, one that is wedged is not.
	processSurvives bool
	exit            int
}

var poolFailures = map[string]failure{
	"the plugin exits": {
		input:   map[string]any{"action": plugintestutil.ActionCrash},
		limit:   defaultCallLimit,
		message: exitedMessage(),
		exit:    exitcode.GeneralError,
	},
	"the plugin panics": {
		input:   map[string]any{"action": plugintestutil.ActionPanic},
		limit:   defaultCallLimit,
		message: exitedMessage(),
		exit:    exitcode.GeneralError,
	},
	"the plugin never answers": {
		input:           map[string]any{"action": plugintestutil.ActionHang},
		limit:           hangLimit,
		message:         timeoutMessageRE(),
		processSurvives: true,
		exit:            exitcode.TimeoutError,
	},
}

// fixturePool is a Pool whose plugin is the real fixture process.
type fixturePool struct {
	pool   *Pool
	reg    *provider.Registry
	spawns atomic.Int32
	logs   *logRecorder
	deps   []solution.PluginDependency
}

func newFixturePool(t *testing.T, sb *plugintestutil.Sandbox) *fixturePool {
	t.Helper()
	cache := NewCache(t.TempDir())
	platform := CurrentPlatform()
	_, err := cache.Put(PluginCacheKey(plugintestutil.ProviderName, solution.PluginKindProvider), "1.0.0", platform, []byte("placeholder"))
	require.NoError(t, err)
	fetcher := NewFetcher(FetcherConfig{Cache: cache, Platform: platform, BinaryName: "mycli", Logger: logr.Discard()})

	fp := &fixturePool{
		reg:  provider.NewRegistry(),
		logs: &logRecorder{},
		deps: []solution.PluginDependency{{Name: plugintestutil.ProviderName, Kind: solution.PluginKindProvider, Version: "latest"}},
	}
	fp.pool = NewPool(context.Background(), fetcher, fp.reg, fp.logs.logger(),
		WithIdleTimeout(0),
		WithClientSpawner(func(_ string, o ...ClientOption) (*Client, error) {
			fp.spawns.Add(1)
			return NewClient(sb.Binary, o...)
		}),
	)
	t.Cleanup(fp.pool.Shutdown)
	return fp
}

// acquire ensures the plugin and returns its provider and the release func.
func (fp *fixturePool) acquire(t *testing.T) (provider.Provider, func()) {
	t.Helper()
	acq, err := fp.pool.EnsureAndAcquire(context.Background(), fp.deps)
	require.NoError(t, err)
	require.NoError(t, CheckAcquisition(acq, len(fp.deps)))
	prov, ok := fp.reg.Get(plugintestutil.ProviderName)
	require.True(t, ok, "the pool registered the provider")
	return prov, acq.Release
}

func TestPoolFailureModes_RetiredEntryIsRespawned(t *testing.T) {
	for _, mode := range callModes {
		for name, f := range poolFailures {
			t.Run(mode.name+"/"+name, func(t *testing.T) {
				sb := plugintestutil.NewSandbox(t, plugintestutil.Config{})
				fp := newFixturePool(t, sb)
				prov, release := fp.acquire(t)
				first := echoPID(t, prov, mode)

				// The call fails with a message that names what happened.
				_, err := callProvider(prov, mode, f.limit, f.input)
				require.Error(t, err)
				assert.Regexp(t, f.message, err.Error())
				assert.Equal(t, f.exit, exitcode.GetCode(err))

				// The entry is retired at once: nothing can look the provider
				// up, and the pool will not hand the plugin to anyone else.
				assert.False(t, fp.reg.Has(plugintestutil.ProviderName), "the provider is unregistered")
				assert.Equal(t, 1, fp.pool.Stats().Dead)
				_, ensureErr := fp.pool.EnsureAndAcquire(context.Background(), fp.deps)
				require.Error(t, ensureErr, "a plugin that failed is not reused while its callers drain")
				assert.Contains(t, ensureErr.Error(), "is dead")
				assert.Equal(t, int32(1), fp.spawns.Load(), "no second process is started alongside the failed one")

				// A wedged process is not killed under the request still using
				// it; one that exited is already gone.
				if f.processSurvives {
					assert.Contains(t, sb.LivePIDs(), int(first), "the wedged process runs until its request ends")
				} else {
					assert.True(t, sb.WaitForExit(int(first), lifecycleTimeout))
				}

				// When the last request lets go, the process is stopped, the
				// entry is dropped, and nothing is left behind.
				release()
				sb.RequireClean(t, lifecycleTimeout)
				assert.False(t, fp.pool.Has(plugintestutil.ProviderName))
				assert.Equal(t, 0, fp.pool.Stats().Total)

				// The next Ensure starts a fresh process that works.
				prov2, release2 := fp.acquire(t)
				assert.Equal(t, int32(2), fp.spawns.Load())
				assert.NotEqual(t, first, echoPID(t, prov2, mode), "served by a new process")
				release2()
			})
		}
	}
}

// A plugin that is merely slow is replaced after a caller's timeout, like a
// wedged one: the pool cannot tell them apart, so it does not take the chance
// of serving the next caller from a plugin that already missed a deadline.
func TestPoolFailureModes_SlowPluginIsReplacedAfterATimeout(t *testing.T) {
	for _, mode := range callModes {
		t.Run(mode.name, func(t *testing.T) {
			sb := plugintestutil.NewSandbox(t, plugintestutil.Config{})
			fp := newFixturePool(t, sb)
			prov, release := fp.acquire(t)
			first := echoPID(t, prov, mode)

			// It honors cancellation and would answer, given time.
			_, err := callProvider(prov, mode, hangLimit, map[string]any{"action": plugintestutil.ActionSleep, "ms": 5000})
			require.Error(t, err)
			assert.Regexp(t, timeoutMessageRE(), err.Error())
			assert.Equal(t, 1, fp.pool.Stats().Dead)

			release()
			prov2, release2 := fp.acquire(t)
			defer release2()
			assert.NotEqual(t, first, echoPID(t, prov2, mode))
			assert.Equal(t, int32(2), fp.spawns.Load())
		})
	}
}

// Several callers can observe one failure at once. The entry is retired once,
// every caller gets the message, and one new process replaces the old.
func TestPoolFailureModes_CallersFailingAtOnceRetireTheEntryOnce(t *testing.T) {
	for _, mode := range callModes {
		for name, f := range poolFailures {
			t.Run(mode.name+"/"+name, func(t *testing.T) {
				const callers = 6
				sb := plugintestutil.NewSandbox(t, plugintestutil.Config{})
				fp := newFixturePool(t, sb)

				// Every caller already holds the plugin when it fails, and all
				// belong to one run (one tracker), so their calls are in flight
				// together rather than taking turns.
				releases := make([]func(), 0, callers)
				var prov provider.Provider
				for range callers {
					p, rel := fp.acquire(t)
					prov = p
					releases = append(releases, rel)
				}
				first := echoPID(t, prov, mode)
				run := redact.NewTracker()

				errs := make([]error, callers)
				var wg sync.WaitGroup
				for i := range callers {
					wg.Add(1)
					go func() {
						defer wg.Done()
						ctx, cancel := context.WithTimeout(redact.WithTracker(mode.ctx(context.Background()), redact.NewChildTracker(run)), f.limit)
						defer cancel()
						_, errs[i] = prov.Execute(ctx, f.input)
					}()
				}
				wg.Wait()

				for i, err := range errs {
					require.Error(t, err, "caller %d", i)
					assert.Regexp(t, f.message, err.Error(), "caller %d", i)
				}
				assert.Equal(t, 1, fp.logs.count("plugin marked dead"), "the entry was retired once, however many callers saw the failure")
				assert.Equal(t, 1, fp.pool.Stats().Dead)
				assert.Equal(t, 1, fp.pool.Stats().Total)

				for _, rel := range releases {
					rel()
				}
				sb.RequireClean(t, lifecycleTimeout)
				assert.Equal(t, 0, fp.pool.Stats().Total)

				prov2, release := fp.acquire(t)
				defer release()
				assert.NotEqual(t, first, echoPID(t, prov2, mode))
				assert.Equal(t, int32(2), fp.spawns.Load(), "exactly one replacement process was started")
			})
		}
	}
}

// A provider handle taken before a plugin was replaced belongs to the old
// client. Using it after the replacement fails on its own and does not retire
// the entry that holds the new process.
func TestPoolFailureModes_LateFailureFromAReplacedClientLeavesTheNewEntryAlone(t *testing.T) {
	sb := plugintestutil.NewSandbox(t, plugintestutil.Config{})
	fp := newFixturePool(t, sb)
	mode := callModes[0]

	stale, release := fp.acquire(t)
	_, err := callProvider(stale, mode, defaultCallLimit, map[string]any{"action": plugintestutil.ActionCrash})
	require.Error(t, err)
	release()

	fresh, release2 := fp.acquire(t)
	defer release2()
	require.Equal(t, int32(2), fp.spawns.Load())

	// The old handle reaches a client that has been stopped.
	_, err = callProvider(stale, mode, defaultCallLimit, map[string]any{"action": plugintestutil.ActionEcho})
	require.Error(t, err)
	t.Logf("call through the stale handle: %v", err)

	assert.Equal(t, 0, fp.pool.Stats().Dead, "the replacement was not retired by the old client's failure")
	assert.True(t, fp.reg.Has(plugintestutil.ProviderName))
	echoPID(t, fresh, mode)
	assert.Equal(t, int32(2), fp.spawns.Load())
}

// A plugin that was adopted at startup has no recipe to start it again. When
// its process exits the pool unregisters it and stops it, and does not restart
// it on its own.
func TestPoolFailureModes_AdoptedPluginIsRetiredNotRestarted(t *testing.T) {
	for _, mode := range callModes {
		t.Run(mode.name, func(t *testing.T) {
			sb := plugintestutil.NewSandbox(t, plugintestutil.Config{})
			fp := newFixturePool(t, sb)

			client, err := NewClient(sb.Binary)
			require.NoError(t, err)
			wrapper, err := NewProviderWrapper(client, plugintestutil.ProviderName)
			require.NoError(t, err)
			require.NoError(t, fp.reg.Register(wrapper))
			fp.pool.Adopt(plugintestutil.ProviderName, client, fp.deps[0], []string{plugintestutil.ProviderName})
			require.True(t, fp.pool.Acquire(plugintestutil.ProviderName))

			_, err = callProvider(wrapper, mode, defaultCallLimit, map[string]any{"action": plugintestutil.ActionCrash})
			require.Error(t, err)
			assert.ErrorIs(t, err, ErrPluginExited)

			assert.False(t, fp.reg.Has(plugintestutil.ProviderName), "its providers are unregistered")
			fp.pool.Release(plugintestutil.ProviderName)
			sb.RequireClean(t, lifecycleTimeout)
			assert.False(t, fp.pool.Has(plugintestutil.ProviderName), "the entry is dropped")
			assert.Equal(t, int32(0), fp.spawns.Load(), "the pool did not start it again")

			// A later Ensure of the dependency starts a fresh copy through the
			// normal load path, as for any plugin the pool is asked for.
			prov, release := fp.acquire(t)
			defer release()
			assert.Equal(t, int32(1), fp.spawns.Load())
			echoPID(t, prov, mode)
		})
	}
}

// Retrying a call that failed because the plugin crashed succeeds in a pooled
// host: the failed attempt retired the entry, and the retry starts a new process.
// The host does not retry by itself; the caller asks again.
func TestPoolFailureModes_RetryAfterACrashSucceedsOnARespawnedPlugin(t *testing.T) {
	for _, mode := range callModes {
		t.Run(mode.name, func(t *testing.T) {
			sb := plugintestutil.NewSandbox(t, plugintestutil.Config{})
			fp := newFixturePool(t, sb)
			input := map[string]any{"action": plugintestutil.ActionCrashOnce}

			var pids []int64
			var failures []error
			for attempt := 1; attempt <= 3; attempt++ {
				prov, release := fp.acquire(t)
				out, err := callProvider(prov, mode, defaultCallLimit, input)
				release()
				if err != nil {
					failures = append(failures, err)
					continue
				}
				pids = append(pids, out.Data.(map[string]any)["pid"].(int64))
				break
			}

			require.Len(t, failures, 1, "only the first attempt, served by the plugin that crashed, failed")
			assert.Regexp(t, exitedMessage(), failures[0].Error())
			require.Len(t, pids, 1, "the retry succeeded")
			assert.Equal(t, int32(2), fp.spawns.Load(), "the retry was served by a respawned plugin")
			assert.Len(t, sb.PIDs(), 2)
		})
	}
}

// The first call after a restart pays for the restart and nothing more: calling
// a healthy plugin never retires it.
// A call whose deadline has already passed when its turn on the plugin comes
// never reaches the plugin, so it says nothing about the plugin: it fails with
// the caller's timeout, the entry stays live, and the next call is served by
// the same process.
func TestPoolFailureModes_EndedContextDoesNotRetireAHealthyPlugin(t *testing.T) {
	for name, call := range endedContextCalls {
		t.Run(name, func(t *testing.T) {
			sb := plugintestutil.NewSandbox(t, plugintestutil.Config{})
			fp := newFixturePool(t, sb)
			prov, release := fp.acquire(t)
			defer release()
			first := echoPID(t, prov, callModes[0])

			err := call(prov)

			requireCallerTimeout(t, err)
			assert.Equal(t, 0, fp.pool.Stats().Dead, "the plugin was not retired")
			assert.True(t, fp.reg.Has(plugintestutil.ProviderName), "the provider is still registered")
			assert.Equal(t, first, echoPID(t, prov, callModes[0]), "the same process serves the next call")
			assert.Equal(t, int32(1), fp.spawns.Load(), "no replacement was started")
		})
	}
}

func TestPoolFailureModes_HealthyAndProviderErrorsDoNotRetire(t *testing.T) {
	sb := plugintestutil.NewSandbox(t, plugintestutil.Config{})
	fp := newFixturePool(t, sb)
	mode := callModes[0]
	prov, release := fp.acquire(t)
	defer release()
	first := echoPID(t, prov, mode)

	// An application error, undecodable output, and a cancelled call say
	// nothing about the process.
	_, err := callProvider(prov, mode, defaultCallLimit, map[string]any{"action": plugintestutil.ActionError, "message": "boom"})
	require.Error(t, err)
	_, err = callProvider(prov, mode, defaultCallLimit, map[string]any{"action": plugintestutil.ActionMalformed, "kind": plugintestutil.MalformedArray})
	require.Error(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(hangLimit, cancel)
	_, err = prov.Execute(ctx, map[string]any{"action": plugintestutil.ActionSleep, "ms": 5000})
	require.Error(t, err)

	assert.Equal(t, 0, fp.pool.Stats().Dead)
	assert.True(t, fp.reg.Has(plugintestutil.ProviderName))
	assert.Equal(t, first, echoPID(t, prov, mode), "the same process still serves")
	assert.Equal(t, int32(1), fp.spawns.Load())
}
