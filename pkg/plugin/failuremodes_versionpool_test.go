// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/plugin/identity"
	"github.com/oakwood-commons/scafctl/pkg/plugin/plugintestutil"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The VersionPool holds each version of a plugin as its own entry. These tests
// repeat the pooled-host failure scenarios against it with the real fixture
// process: see failuremodes_pool_test.go for what they establish.

const (
	fixtureCatalog = "official"
	fixtureVersion = "1.0.0"
)

// fixtureVersionPool is a VersionPool whose plugin is the real fixture process.
type fixtureVersionPool struct {
	pool   *VersionPool
	reg    *provider.CompositeRegistry
	spawns atomic.Int32
	logs   *logRecorder
	deps   []solution.PluginDependency
}

func newFixtureVersionPool(t *testing.T, sb *plugintestutil.Sandbox) *fixtureVersionPool {
	t.Helper()
	fetcher := &fakePluginFetcher{results: []FetchResult{{
		Name:    plugintestutil.ProviderName,
		Kind:    solution.PluginKindProvider,
		Version: fixtureVersion,
		Path:    sb.Binary,
		Catalog: fixtureCatalog,
	}}}
	fp := &fixtureVersionPool{
		reg:  provider.NewCompositeRegistry(),
		logs: &logRecorder{},
		deps: []solution.PluginDependency{{
			Name:    plugintestutil.ProviderName,
			Catalog: fixtureCatalog,
			Version: fixtureVersion,
			Kind:    solution.PluginKindProvider,
		}},
	}
	fp.pool = NewVersionPool(context.Background(), fetcher, fp.reg, WithVersionPoolIdleTimeout(0), WithLogger(fp.logs.logger()))
	fp.pool.opts.newClient = func(path string, o ...ClientOption) (pluginClient, error) {
		fp.spawns.Add(1)
		client, err := NewClient(path, o...)
		if err != nil {
			return nil, err
		}
		return client, nil
	}
	t.Cleanup(fp.pool.Shutdown)
	return fp
}

func (fp *fixtureVersionPool) lookup() (provider.Provider, bool) {
	return fp.reg.GetExternal(plugintestutil.ProviderName,
		provider.WithCatalogName(fixtureCatalog),
		provider.WithVersionOrConstraint(fixtureVersion))
}

func (fp *fixtureVersionPool) registered() bool {
	return fp.reg.HasExternal(plugintestutil.ProviderName,
		provider.WithCatalogName(fixtureCatalog),
		provider.WithVersionOrConstraint(fixtureVersion))
}

func (fp *fixtureVersionPool) acquire(t *testing.T) (provider.Provider, func()) {
	t.Helper()
	acq, err := fp.pool.EnsureAndAcquire(context.Background(), fp.deps)
	require.NoError(t, err)
	require.NoError(t, CheckAcquisition(acq, len(fp.deps)))
	prov, ok := fp.lookup()
	require.True(t, ok, "the pool registered the provider")
	return prov, acq.Release
}

func TestVersionPoolFailureModes_RetiredEntryIsRespawned(t *testing.T) {
	for _, mode := range callModes {
		for name, f := range poolFailures {
			t.Run(mode.name+"/"+name, func(t *testing.T) {
				sb := plugintestutil.NewSandbox(t, plugintestutil.Config{})
				fp := newFixtureVersionPool(t, sb)
				prov, release := fp.acquire(t)
				first := echoPID(t, prov, mode)

				_, err := callProvider(prov, mode, f.limit, f.input)
				require.Error(t, err)
				assert.Regexp(t, f.message, err.Error())
				assert.Equal(t, f.exit, exitcode.GetCode(err))

				assert.False(t, fp.registered(), "the provider is unregistered")
				assert.Equal(t, 1, fp.pool.Stats().Dead)
				_, ensureErr := fp.pool.EnsureAndAcquire(context.Background(), fp.deps)
				require.Error(t, ensureErr, "a plugin that failed is not reused while its callers drain")
				assert.Contains(t, ensureErr.Error(), "is dead")
				assert.Equal(t, int32(1), fp.spawns.Load(), "no second process is started alongside the failed one")

				if f.processSurvives {
					assert.Contains(t, sb.LivePIDs(), int(first), "the wedged process runs until its request ends")
				} else {
					assert.True(t, sb.WaitForExit(int(first), lifecycleTimeout))
				}

				release()
				sb.RequireClean(t, lifecycleTimeout)
				assert.Equal(t, 0, fp.pool.Stats().Total)

				prov2, release2 := fp.acquire(t)
				assert.Equal(t, int32(2), fp.spawns.Load())
				assert.NotEqual(t, first, echoPID(t, prov2, mode), "served by a new process")
				release2()
			})
		}
	}
}

// A call whose deadline has already passed when its turn on the plugin comes
// never reaches the plugin: it fails with the caller's timeout, the entry stays
// live, and the next call is served by the same process.
func TestVersionPoolFailureModes_EndedContextDoesNotRetireAHealthyPlugin(t *testing.T) {
	for name, call := range endedContextCalls {
		t.Run(name, func(t *testing.T) {
			sb := plugintestutil.NewSandbox(t, plugintestutil.Config{})
			fp := newFixtureVersionPool(t, sb)
			prov, release := fp.acquire(t)
			defer release()
			first := echoPID(t, prov, callModes[0])

			err := call(prov)

			requireCallerTimeout(t, err)
			assert.Equal(t, 0, fp.pool.Stats().Dead, "the plugin was not retired")
			assert.True(t, fp.registered(), "the provider is still registered")
			assert.Equal(t, first, echoPID(t, prov, callModes[0]), "the same process serves the next call")
			assert.Equal(t, int32(1), fp.spawns.Load(), "no replacement was started")
		})
	}
}

func TestVersionPoolFailureModes_SlowPluginIsReplacedAfterATimeout(t *testing.T) {
	for _, mode := range callModes {
		t.Run(mode.name, func(t *testing.T) {
			sb := plugintestutil.NewSandbox(t, plugintestutil.Config{})
			fp := newFixtureVersionPool(t, sb)
			prov, release := fp.acquire(t)
			first := echoPID(t, prov, mode)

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

func TestVersionPoolFailureModes_CallersFailingAtOnceRetireTheEntryOnce(t *testing.T) {
	for _, mode := range callModes {
		for name, f := range poolFailures {
			t.Run(mode.name+"/"+name, func(t *testing.T) {
				const callers = 6
				sb := plugintestutil.NewSandbox(t, plugintestutil.Config{})
				fp := newFixtureVersionPool(t, sb)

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

func TestVersionPoolFailureModes_LateFailureFromAReplacedClientLeavesTheNewEntryAlone(t *testing.T) {
	sb := plugintestutil.NewSandbox(t, plugintestutil.Config{})
	fp := newFixtureVersionPool(t, sb)
	mode := callModes[0]

	stale, release := fp.acquire(t)
	_, err := callProvider(stale, mode, defaultCallLimit, map[string]any{"action": plugintestutil.ActionCrash})
	require.Error(t, err)
	release()

	fresh, release2 := fp.acquire(t)
	defer release2()
	require.Equal(t, int32(2), fp.spawns.Load())

	_, err = callProvider(stale, mode, defaultCallLimit, map[string]any{"action": plugintestutil.ActionEcho})
	require.Error(t, err)

	assert.Equal(t, 0, fp.pool.Stats().Dead, "the replacement was not retired by the old client's failure")
	assert.True(t, fp.registered())
	echoPID(t, fresh, mode)
	assert.Equal(t, int32(2), fp.spawns.Load())
}

func TestVersionPoolFailureModes_AdoptedPluginIsRetiredNotRestarted(t *testing.T) {
	for _, mode := range callModes {
		t.Run(mode.name, func(t *testing.T) {
			sb := plugintestutil.NewSandbox(t, plugintestutil.Config{})
			fp := newFixtureVersionPool(t, sb)

			client, err := NewClient(sb.Binary)
			require.NoError(t, err)
			wrapper, err := NewProviderWrapper(client, plugintestutil.ProviderName)
			require.NoError(t, err)
			version := semver.MustParse(fixtureVersion)
			idOpts := []provider.VersionedRegistryOptionFunc{
				provider.WithCatalogName(fixtureCatalog),
				provider.WithRegistrationVersion(version),
			}
			require.NoError(t, fp.reg.RegisterExternal(wrapper, idOpts...))
			fp.pool.Adopt(identity.DependencyToPluginIdentity(fp.deps[0]), version, client, fp.deps[0], []string{plugintestutil.ProviderName})

			// Hold the adopted entry the way a request does.
			acq, err := fp.pool.EnsureAndAcquire(context.Background(), fp.deps)
			require.NoError(t, err)
			require.NoError(t, CheckAcquisition(acq, len(fp.deps)))

			_, err = callProvider(wrapper, mode, defaultCallLimit, map[string]any{"action": plugintestutil.ActionCrash})
			require.Error(t, err)
			assert.ErrorIs(t, err, ErrPluginExited)

			assert.False(t, fp.registered(), "its providers are unregistered")
			acq.Release()
			sb.RequireClean(t, lifecycleTimeout)
			assert.Equal(t, 0, fp.pool.Stats().Total, "the entry is dropped")
			assert.Equal(t, int32(0), fp.spawns.Load(), "the pool did not start it again")

			prov, release2 := fp.acquire(t)
			defer release2()
			assert.Equal(t, int32(1), fp.spawns.Load())
			echoPID(t, prov, mode)
		})
	}
}

func TestVersionPoolFailureModes_RetryAfterACrashSucceedsOnARespawnedPlugin(t *testing.T) {
	for _, mode := range callModes {
		t.Run(mode.name, func(t *testing.T) {
			sb := plugintestutil.NewSandbox(t, plugintestutil.Config{})
			fp := newFixtureVersionPool(t, sb)
			input := map[string]any{"action": plugintestutil.ActionCrashOnce}

			var succeeded int
			var failures []error
			for attempt := 1; attempt <= 3 && succeeded == 0; attempt++ {
				prov, release := fp.acquire(t)
				_, err := callProvider(prov, mode, defaultCallLimit, input)
				release()
				if err != nil {
					failures = append(failures, err)
					continue
				}
				succeeded++
			}

			require.Len(t, failures, 1, "only the first attempt, served by the plugin that crashed, failed")
			assert.Regexp(t, exitedMessage(), failures[0].Error())
			assert.Equal(t, 1, succeeded, "the retry succeeded")
			assert.Equal(t, int32(2), fp.spawns.Load(), "the retry was served by a respawned plugin")
		})
	}
}

func TestVersionPoolFailureModes_HealthyAndProviderErrorsDoNotRetire(t *testing.T) {
	sb := plugintestutil.NewSandbox(t, plugintestutil.Config{})
	fp := newFixtureVersionPool(t, sb)
	mode := callModes[0]
	prov, release := fp.acquire(t)
	defer release()
	first := echoPID(t, prov, mode)

	_, err := callProvider(prov, mode, defaultCallLimit, map[string]any{"action": plugintestutil.ActionError, "message": "boom"})
	require.Error(t, err)
	_, err = callProvider(prov, mode, defaultCallLimit, map[string]any{"action": plugintestutil.ActionMalformed, "kind": plugintestutil.MalformedArray})
	require.Error(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(hangLimit, cancel)
	_, err = prov.Execute(ctx, map[string]any{"action": plugintestutil.ActionSleep, "ms": 5000})
	require.Error(t, err)

	assert.Equal(t, 0, fp.pool.Stats().Dead)
	assert.True(t, fp.registered())
	assert.Equal(t, first, echoPID(t, prov, mode), "the same process still serves")
	assert.Equal(t, int32(1), fp.spawns.Load())
}
