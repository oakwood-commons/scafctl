// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/Masterminds/semver/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/oakwood-commons/scafctl/pkg/plugin/identity"
	"github.com/oakwood-commons/scafctl/pkg/solution"
)

// liveCountingClient is a pluginClient that counts how many processes are
// running: it is alive from spawn until its first Kill.
type liveCountingClient struct {
	fakePluginClient
	live *atomic.Int32
	once sync.Once
}

func (c *liveCountingClient) Kill() {
	c.fakePluginClient.Kill()
	c.once.Do(func() { c.live.Add(-1) })
}

// grantRace tallies what each request of a concurrent run got back and
// collects every way a pool handed a request a process it must not have.
type grantRace struct {
	granted, conflicts, exhausted, other atomic.Int32

	mu         sync.Mutex
	violations []string
}

func (r *grantRace) violatef(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.violations = append(r.violations, fmt.Sprintf(format, args...))
}

// record classifies a failed request. A conflict is the documented refusal for
// a process serving other requests with other grants; exhausted attempts are
// the bounded retry giving up under contention. Anything else is a defect.
func (r *grantRace) record(err error) {
	switch {
	case errors.Is(err, ErrPluginGrantsConflict):
		r.conflicts.Add(1)
	case strings.Contains(err.Error(), "concurrent pool state changed repeatedly"):
		r.exhausted.Add(1)
	default:
		r.other.Add(1)
		r.violatef("unexpected error: %v", err)
	}
}

func (r *grantRace) requireClean(t *testing.T, attempts int) {
	t.Helper()
	t.Logf("requests: granted=%d conflicts=%d exhausted=%d other=%d",
		r.granted.Load(), r.conflicts.Load(), r.exhausted.Load(), r.other.Load())
	assert.Empty(t, r.violations)
	assert.Zero(t, r.other.Load(), "a refusal must be a grants conflict, never another error")
	assert.Positive(t, r.granted.Load(), "requests must make progress")
	assert.Equal(t, int32(attempts), r.granted.Load()+r.conflicts.Load()+r.exhausted.Load()+r.other.Load(),
		"every request must end exactly one way")
}

// TestVersionPool_Grants_ConcurrentRequestsNeverRunOnAnotherRequestsGrants runs
// requests carrying three different grant sets against one plugin from many
// goroutines. A request that is granted a process must find it started with
// exactly its own grants for as long as it holds the reference; every other
// request is refused; and no reference or process is left behind. Run with
// -race, it also covers the grants check and the replacement of idle processes.
func TestVersionPool_Grants_ConcurrentRequestsNeverRunOnAnotherRequestsGrants(t *testing.T) {
	t.Parallel()

	var live, spawns atomic.Int32
	vp := NewVersionPool(context.Background(),
		&fakePluginFetcher{results: []FetchResult{{Version: "1.0.0", Path: "/fake/plugin"}}},
		&fakeProviderRegistry{})
	vp.opts.newClient = func(string, ...ClientOption) (pluginClient, error) {
		spawns.Add(1)
		live.Add(1)
		return &liveCountingClient{live: &live}, nil
	}
	t.Cleanup(vp.Shutdown)

	id := identity.DependencyToPluginIdentity(versionedDep("1.0.0", solution.PluginDependency{}))
	version := semver.MustParse("1.0.0")
	grantSets := [][]string{nil, {"github"}, {"entra"}}

	const workers, iterations = 16, 30
	var race grantRace
	var wg sync.WaitGroup
	for w := range workers {
		wg.Go(func() {
			for i := range iterations {
				want := grantSets[(w+i)%len(grantSets)]
				dep := versionedDep("1.0.0", solution.PluginDependency{AuthHandlers: want})

				acq, err := vp.EnsureAndAcquire(context.Background(), []solution.PluginDependency{dep})
				if err != nil {
					race.record(err)
					continue
				}
				race.granted.Add(1)

				// While this request holds its reference the entry cannot be
				// replaced, so it must be the one started with this request's grants.
				vp.mu.RLock()
				entry := vp.GetByVersion(id, version)
				vp.mu.RUnlock()
				if entry == nil {
					race.violatef("worker %d: the process serving a held reference is gone", w)
				} else {
					entry.mu.Lock()
					served := entry.dep.AuthHandlers
					entry.mu.Unlock()
					if !slices.Equal(grantSet(served), grantSet(want)) {
						race.violatef("worker %d: wanted grants %v but the process was started with %v", w, want, served)
					}
					if refs := atomic.LoadInt32(&entry.refCount); refs < 1 {
						race.violatef("worker %d: holds an acquisition but the entry counts %d references", w, refs)
					}
				}

				runtime.Gosched()
				acq.Release()
			}
		})
	}
	wg.Wait()

	race.requireClean(t, workers*iterations)

	vp.mu.RLock()
	entry := vp.GetByVersion(id, version)
	vp.mu.RUnlock()
	if entry != nil {
		assert.Zero(t, atomic.LoadInt32(&entry.refCount), "every reference must have been released")
	}
	assert.LessOrEqual(t, live.Load(), int32(1), "one plugin version has at most one live process")

	// Whatever the interleaving was, the pool is still sound afterwards: it
	// hands out a process with the requested grants and replaces an idle one
	// for different grants.
	before := spawns.Load()
	for _, want := range [][]string{{"github"}, {"entra"}} {
		dep := versionedDep("1.0.0", solution.PluginDependency{AuthHandlers: want})
		acq, err := vp.EnsureAndAcquire(context.Background(), []solution.PluginDependency{dep})
		require.NoError(t, err)
		assert.Equal(t, want, entryGrantsOf(vp, id, "1.0.0"))
		acq.Release()
	}
	assert.GreaterOrEqual(t, spawns.Load()-before, int32(1), "an idle process must be replaced for different grants")
	assert.LessOrEqual(t, live.Load(), int32(1), "replacement must not leave a second process alive")

	vp.Shutdown()
	assert.Zero(t, live.Load(), "no process may outlive the pool")
}

// TestVersionPool_Grants_ConcurrentEnvOnlyDifferencesShareOneProcessWhenUnsanitized
// proves a pool that does not sanitize environments never forks a process, nor
// refuses a request, over differences in env grants alone: every process there
// inherits the full host environment.
func TestVersionPool_Grants_ConcurrentEnvOnlyDifferencesShareOneProcessWhenUnsanitized(t *testing.T) {
	t.Parallel()

	var live, spawns atomic.Int32
	vp := NewVersionPool(context.Background(),
		&fakePluginFetcher{results: []FetchResult{{Version: "1.0.0", Path: "/fake/plugin"}}},
		&fakeProviderRegistry{},
		WithVersionPoolSanitizeEnv(false))
	vp.opts.newClient = func(string, ...ClientOption) (pluginClient, error) {
		spawns.Add(1)
		live.Add(1)
		return &liveCountingClient{live: &live}, nil
	}
	t.Cleanup(vp.Shutdown)

	const workers, iterations = 16, 20
	var race grantRace
	var wg sync.WaitGroup
	for w := range workers {
		wg.Go(func() {
			for range iterations {
				dep := versionedDep("1.0.0", solution.PluginDependency{
					Env: []string{fmt.Sprintf("WORKER_%d_*", w)}, AuthHandlers: []string{"github"},
				})
				acq, err := vp.EnsureAndAcquire(context.Background(), []solution.PluginDependency{dep})
				if err != nil {
					race.record(err)
					continue
				}
				race.granted.Add(1)
				runtime.Gosched()
				acq.Release()
			}
		})
	}
	wg.Wait()

	race.requireClean(t, workers*iterations)
	assert.Equal(t, int32(workers*iterations), race.granted.Load(), "env-only differences must never refuse a request")
	assert.Equal(t, int32(1), spawns.Load(), "env-only differences must never fork a process")
	assert.Equal(t, int32(1), live.Load())

	vp.Shutdown()
	assert.Zero(t, live.Load(), "no process may outlive the pool")
}

// TestPool_Grants_ConcurrentRequestsNeverRunOnAnotherRequestsGrants is the
// same run against the name-keyed pool.
func TestPool_Grants_ConcurrentRequestsNeverRunOnAnotherRequestsGrants(t *testing.T) {
	t.Parallel()

	g := newGrantPool(t)
	grantSets := [][]string{nil, {"github"}, {"entra"}}

	const workers, iterations = 16, 30
	var race grantRace
	var wg sync.WaitGroup
	for w := range workers {
		wg.Go(func() {
			for i := range iterations {
				want := grantSets[(w+i)%len(grantSets)]
				dep := deployDep(solution.PluginDependency{AuthHandlers: want})

				acq, err := g.pool.EnsureAndAcquire(context.Background(), []solution.PluginDependency{dep})
				if err != nil {
					race.record(err)
					continue
				}
				race.granted.Add(1)

				g.pool.mu.Lock()
				entry, ok := g.pool.entries["deploy"]
				g.pool.mu.Unlock()
				if !ok {
					race.violatef("worker %d: the process serving a held reference is gone", w)
				} else {
					entry.mu.Lock()
					served := entry.dep.AuthHandlers
					entry.mu.Unlock()
					if !slices.Equal(grantSet(served), grantSet(want)) {
						race.violatef("worker %d: wanted grants %v but the process was started with %v", w, want, served)
					}
					if refs := atomic.LoadInt32(&entry.refCount); refs < 1 {
						race.violatef("worker %d: holds an acquisition but the entry counts %d references", w, refs)
					}
				}

				runtime.Gosched()
				acq.Release()
			}
		})
	}
	wg.Wait()

	race.requireClean(t, workers*iterations)

	g.pool.mu.Lock()
	entry, ok := g.pool.entries["deploy"]
	g.pool.mu.Unlock()
	require.True(t, ok)
	assert.Zero(t, atomic.LoadInt32(&entry.refCount), "every reference must have been released")

	// Whatever the interleaving was, the pool is still sound afterwards: it
	// hands out a process with the requested grants and replaces an idle one
	// for different grants.
	before := g.spawns.Load()
	for _, want := range [][]string{{"github"}, {"entra"}} {
		acq, err := g.pool.EnsureAndAcquire(context.Background(), []solution.PluginDependency{deployDep(solution.PluginDependency{AuthHandlers: want})})
		require.NoError(t, err)
		assert.Equal(t, want, g.entryDep(t).AuthHandlers)
		acq.Release()
	}
	assert.GreaterOrEqual(t, g.spawns.Load()-before, int32(1), "an idle process must be replaced for different grants")
}

// TestVersionPool_WaitForEntry_DeadEntryNeverRemovesItsReplacement pins the
// cleanup of a request that waited on an entry which was evicted while idle
// and replaced before the request looked at it: the request fails with the
// eviction error and tears down only the entry it waited on, leaving the live
// replacement stored under the same key.
func TestVersionPool_WaitForEntry_DeadEntryNeverRemovesItsReplacement(t *testing.T) {
	t.Parallel()

	var live atomic.Int32
	vp := NewVersionPool(context.Background(), &fakePluginFetcher{}, &fakeProviderRegistry{})
	t.Cleanup(vp.Shutdown)

	dep := versionedDep("1.0.0", solution.PluginDependency{AuthHandlers: []string{"github"}})
	id := identity.DependencyToPluginIdentity(dep)
	version := semver.MustParse("1.0.0")

	// The entry the request waited on: evicted for a request with other grants.
	evictedClient := &liveCountingClient{live: &live}
	live.Add(1)
	evicted := seedEntry(vp, id, "1.0.0", dep, withState(entryDead), withClient(evictedClient))
	evicted.id = id
	evicted.err = errEntryEvictedIdle

	// Its replacement, stored under the same key by the request that evicted it.
	replacementClient := &liveCountingClient{live: &live}
	live.Add(1)
	replacement := &poolEntry{
		state:   entryReady,
		ready:   evicted.ready,
		client:  replacementClient,
		version: version,
		id:      id,
		dep:     versionedDep("1.0.0", solution.PluginDependency{}),
	}
	vp.store.Set(identity.IdentityWithVersion(id, version.String()), replacement)

	_, acquired, err := vp.waitForEntry(context.Background(), id, evicted, true)
	require.ErrorIs(t, err, errEntryEvictedIdle)
	assert.False(t, acquired)

	vp.mu.RLock()
	current := vp.GetByVersion(id, version)
	vp.mu.RUnlock()
	assert.Same(t, replacement, current, "the live replacement must stay in the pool")
	assert.Zero(t, replacementClient.killCount(), "the replacement's process must not be stopped")
	assert.Equal(t, int32(1), live.Load(), "only the evicted entry's process is torn down")
}

// TestVersionPool_WaitForEntry_FailedEntryIsRemoved keeps the other half of
// that cleanup: an entry that itself failed and holds no references is removed.
func TestVersionPool_WaitForEntry_FailedEntryIsRemoved(t *testing.T) {
	t.Parallel()

	vp := NewVersionPool(context.Background(), &fakePluginFetcher{}, &fakeProviderRegistry{})
	t.Cleanup(vp.Shutdown)

	dep := versionedDep("1.0.0", solution.PluginDependency{})
	id := identity.DependencyToPluginIdentity(dep)
	failed := seedEntry(vp, id, "1.0.0", dep, withState(entryDead))
	failed.id = id
	failed.err = errors.New("spawn failed")

	_, _, err := vp.waitForEntry(context.Background(), id, failed, true)
	require.Error(t, err)

	vp.mu.RLock()
	current := vp.GetByVersion(id, semver.MustParse("1.0.0"))
	vp.mu.RUnlock()
	assert.Nil(t, current, "a failed entry with no references must be removed from the pool")
}
