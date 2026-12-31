// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/plugin/identity"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/bundler"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// mustConstraintT compiles a semver constraint or fails the test.
func mustConstraintT(t *testing.T, s string) *semver.Constraints {
	t.Helper()
	c, err := semver.NewConstraint(s)
	require.NoError(t, err)
	return c
}

func TestIsLatestConstraint(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		input string
		want  bool
	}{
		{name: "empty string is latest", input: "", want: true},
		{name: "whitespace-only is latest", input: "   ", want: true},
		{name: "exact lowercase latest", input: "latest", want: true},
		{name: "mixed case latest", input: "Latest", want: true},
		{name: "uppercase latest", input: "LATEST", want: true},
		{name: "latest with surrounding whitespace", input: "  latest  ", want: true},
		{name: "exact version is not latest", input: "1.2.3", want: false},
		{name: "caret constraint is not latest", input: "^1.2.0", want: false},
		{name: "range constraint is not latest", input: ">=1.0.0, <2.0.0", want: false},
		{name: "wildcard is not latest", input: "*", want: false},
		{name: "substring is not latest", input: "latest-1", want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, isLatestConstraint(tt.input))
		})
	}
}

func TestVersionPool_GetByVersion(t *testing.T) {
	t.Parallel()

	id := identity.NewPluginIdentity("plugin", "official")

	t.Run("resolves the exact version, not the highest", func(t *testing.T) {
		t.Parallel()
		vp := NewVersionPool(context.Background(), nil, nil)
		v100 := &poolEntry{}
		v200 := &poolEntry{}
		indexEntry(vp, id, "1.0.0", v100)
		indexEntry(vp, id, "2.0.0", v200)

		got := vp.GetByVersion(id, semver.MustParse("1.0.0"))
		assert.Same(t, v100, got, "must resolve the exact version requested")
	})

	t.Run("absent version returns nil", func(t *testing.T) {
		t.Parallel()
		vp := NewVersionPool(context.Background(), nil, nil)
		indexEntry(vp, id, "1.0.0", &poolEntry{})

		assert.Nil(t, vp.GetByVersion(id, semver.MustParse("9.9.9")))
	})

	t.Run("does not interpret ranges", func(t *testing.T) {
		t.Parallel()
		vp := NewVersionPool(context.Background(), nil, nil)
		indexEntry(vp, id, "1.2.3-rc1", &poolEntry{})

		// GetByVersion is exact-only: 1.2.3 must not match an indexed 1.2.3-rc1.
		assert.Nil(t, vp.GetByVersion(id, semver.MustParse("1.2.3")))
	})

	t.Run("missing store entry for an indexed version returns nil", func(t *testing.T) {
		t.Parallel()
		vp := NewVersionPool(context.Background(), nil, nil)
		// Index the version but omit the store entry (invariant violation);
		// GetByVersion must fail closed rather than panic or return a wrong entry.
		vp.index.AddVersion(id, semver.MustParse("1.0.0"))

		assert.Nil(t, vp.GetByVersion(id, semver.MustParse("1.0.0")))
	})

	t.Run("identities are isolated by name and catalog", func(t *testing.T) {
		t.Parallel()
		vp := NewVersionPool(context.Background(), nil, nil)
		want := &poolEntry{}
		indexEntry(vp, id, "1.0.0", want)

		other := identity.NewPluginIdentity("plugin", "other")
		assert.Nil(t, vp.GetByVersion(other, semver.MustParse("1.0.0")), "a different catalog must not resolve")
		assert.Same(t, want, vp.GetByVersion(id, semver.MustParse("1.0.0")))
	})
}

func TestVersionPool_GetByConstraint(t *testing.T) {
	t.Parallel()

	id := identity.NewPluginIdentity("plugin", "official")

	t.Run("resolves the highest matching version", func(t *testing.T) {
		t.Parallel()
		vp := NewVersionPool(context.Background(), nil, nil)
		v120 := &poolEntry{}
		v150 := &poolEntry{}
		v200 := &poolEntry{}
		indexEntry(vp, id, "1.2.0", v120)
		indexEntry(vp, id, "1.5.0", v150)
		indexEntry(vp, id, "2.0.0", v200)

		got := vp.GetByConstraint(id, mustConstraintT(t, ">=1.0.0, <2.0.0"))
		assert.Same(t, v150, got, "must resolve the highest version within the range")
	})

	t.Run("no matching version returns nil", func(t *testing.T) {
		t.Parallel()
		vp := NewVersionPool(context.Background(), nil, nil)
		indexEntry(vp, id, "1.0.0", &poolEntry{})

		assert.Nil(t, vp.GetByConstraint(id, mustConstraintT(t, ">=2.0.0")))
	})

	t.Run("missing store entry for the resolved version returns nil", func(t *testing.T) {
		t.Parallel()
		vp := NewVersionPool(context.Background(), nil, nil)
		// Index a version the constraint matches but omit the store entry;
		// GetByConstraint must fail closed.
		vp.index.AddVersion(id, semver.MustParse("1.5.0"))

		assert.Nil(t, vp.GetByConstraint(id, mustConstraintT(t, "^1.0.0")))
	})

	t.Run("identities are isolated by name and catalog", func(t *testing.T) {
		t.Parallel()
		vp := NewVersionPool(context.Background(), nil, nil)
		want := &poolEntry{}
		indexEntry(vp, id, "1.5.0", want)

		other := identity.NewPluginIdentity("plugin", "other")
		assert.Nil(t, vp.GetByConstraint(other, mustConstraintT(t, "^1.0.0")), "a different catalog must not resolve")
		assert.Same(t, want, vp.GetByConstraint(id, mustConstraintT(t, "^1.0.0")))
	})
}

func TestVersionPool_insert(t *testing.T) {
	t.Parallel()

	id := identity.NewPluginIdentity("plugin", "official")

	t.Run("registers in both index and store", func(t *testing.T) {
		t.Parallel()
		vp := NewVersionPool(context.Background(), nil, nil)
		entry := &poolEntry{}
		sv := semver.MustParse("1.2.3")

		vp.insert(id, sv, entry)

		// Index side: the version is now resolvable by exact and by constraint.
		assert.NotNil(t, vp.index.GetVersion(id, sv), "version must be indexed")
		// Store side: the entry is retrievable through both lookup orchestrators.
		assert.Same(t, entry, vp.GetByVersion(id, sv))
		assert.Same(t, entry, vp.GetByConstraint(id, mustConstraintT(t, "^1.0.0")))
	})

	t.Run("keeps the index and store consistent for delete", func(t *testing.T) {
		t.Parallel()
		vp := NewVersionPool(context.Background(), nil, nil)
		entry := &poolEntry{}
		sv := semver.MustParse("1.2.3")

		vp.insert(id, sv, entry)
		vp.delete(id, sv)

		// delete is the inverse of insert: both structures are cleared.
		assert.Nil(t, vp.index.GetVersion(id, sv), "version must be removed from the index")
		assert.Nil(t, vp.GetByVersion(id, sv), "entry must be removed from the store")
	})

	t.Run("second insert of same version overwrites the store entry", func(t *testing.T) {
		t.Parallel()
		vp := NewVersionPool(context.Background(), nil, nil)
		first := &poolEntry{}
		second := &poolEntry{}
		sv := semver.MustParse("1.2.3")

		vp.insert(id, sv, first)
		vp.insert(id, sv, second)

		// AddVersion dedupes in the index; Set overwrites in the store, so the
		// latest entry wins and no duplicate index entry is created.
		assert.Same(t, second, vp.GetByVersion(id, sv))
	})
}

func TestVersionPool_waitForEntry(t *testing.T) {
	t.Parallel()

	id := identity.NewPluginIdentity("plugin", "official")
	// readyEntry builds a poolEntry whose ready channel is already closed and
	// whose dep/version record the given version, so waitAndValidate proceeds
	// without blocking and waitForEntry can resolve entry.version on cleanup.
	readyEntry := func(state entryState, version string) *poolEntry {
		ready := make(chan struct{})
		close(ready)
		return &poolEntry{
			state:   state,
			ready:   ready,
			version: semver.MustParse(version),
			dep:     solution.PluginDependency{Name: id.Name(), Catalog: id.Catalog(), Version: version},
		}
	}

	t.Run("ready entry without acquire succeeds", func(t *testing.T) {
		t.Parallel()
		vp := NewVersionPool(context.Background(), nil, nil)
		entry := readyEntry(entryReady, "1.0.0")

		_, acquired, err := vp.waitForEntry(context.Background(), id, entry, false)
		require.NoError(t, err)
		assert.False(t, acquired)
		assert.Equal(t, int32(0), atomic.LoadInt32(&entry.refCount))
	})

	t.Run("ready entry with acquire increments refCount", func(t *testing.T) {
		t.Parallel()
		vp := NewVersionPool(context.Background(), nil, nil)
		entry := readyEntry(entryReady, "1.0.0")

		_, acquired, err := vp.waitForEntry(context.Background(), id, entry, true)
		require.NoError(t, err)
		assert.True(t, acquired)
		assert.Equal(t, int32(1), atomic.LoadInt32(&entry.refCount))
	})

	t.Run("cancelled context returns error and leaves entry indexed", func(t *testing.T) {
		t.Parallel()
		vp := NewVersionPool(context.Background(), nil, nil)
		vp.index.AddVersion(id, semver.MustParse("1.0.0"))
		// ready is never closed, so waitAndValidate blocks until ctx is done.
		entry := &poolEntry{
			state: entryStarting,
			ready: make(chan struct{}),
			dep:   solution.PluginDependency{Name: id.Name(), Catalog: id.Catalog(), Version: "1.0.0"},
		}

		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		_, acquired, err := vp.waitForEntry(ctx, id, entry, true)
		assert.ErrorIs(t, err, context.Canceled)
		assert.False(t, acquired)
		// A context cancellation is not an entry failure: the version stays in
		// the index so the background spawn can still complete.
		assert.True(t, vp.index.Has(id), "context cancel must not remove the index entry")
	})

	t.Run("dead unreferenced entry is removed from index and store", func(t *testing.T) {
		t.Parallel()
		vp := NewVersionPool(context.Background(), nil, nil)
		vp.index.AddVersion(id, semver.MustParse("1.0.0"))
		entry := readyEntry(entryDead, "1.0.0")
		entry.err = errors.New("spawn failed")
		// Seed the store so we can assert the composed deletion removes it too.
		vp.store.Set(identity.IdentityWithVersion(id, "1.0.0"), entry)

		_, acquired, err := vp.waitForEntry(context.Background(), id, entry, true)
		assert.Error(t, err)
		assert.False(t, acquired)
		assert.False(t, vp.index.Has(id), "dead unreferenced entry must be removed from the index")
		_, ok := vp.store.Get(identity.IdentityWithVersion(id, "1.0.0"))
		assert.False(t, ok, "dead unreferenced entry must be removed from the store")
	})

	t.Run("dead referenced entry stays in index and store", func(t *testing.T) {
		t.Parallel()
		vp := NewVersionPool(context.Background(), nil, nil)
		vp.index.AddVersion(id, semver.MustParse("1.0.0"))
		entry := readyEntry(entryDead, "1.0.0")
		entry.err = errors.New("spawn failed")
		vp.store.Set(identity.IdentityWithVersion(id, "1.0.0"), entry)
		// Simulate an in-flight reference: teardown must be deferred, so the
		// index and store entries must be retained for the final release.
		atomic.StoreInt32(&entry.refCount, 1)

		_, acquired, err := vp.waitForEntry(context.Background(), id, entry, false)
		assert.Error(t, err)
		assert.False(t, acquired)
		assert.True(t, vp.index.Has(id), "referenced dead entry must remain in the index")
		_, ok := vp.store.Get(identity.IdentityWithVersion(id, "1.0.0"))
		assert.True(t, ok, "referenced dead entry must remain in the store")
	})
}

func TestVersionPool_delete(t *testing.T) {
	t.Parallel()

	id := identity.NewPluginIdentity("plugin", "official")
	vid := func(version string) pluginVersionIdentity {
		return identity.IdentityWithVersion(id, version)
	}

	t.Run("removes the version from both index and store", func(t *testing.T) {
		t.Parallel()
		vp := NewVersionPool(context.Background(), nil, nil)
		vp.index.AddVersion(id, semver.MustParse("1.0.0"))
		vp.index.AddVersion(id, semver.MustParse("2.0.0"))
		vp.store.Set(vid("1.0.0"), &poolEntry{})
		vp.store.Set(vid("2.0.0"), &poolEntry{})

		vp.delete(id, semver.MustParse("1.0.0"))

		// The deleted version is gone from both structures.
		_, ok := vp.store.Get(vid("1.0.0"))
		assert.False(t, ok, "store must no longer hold the deleted version")
		assert.Nil(t, vp.index.GetVersion(id, semver.MustParse("1.0.0")),
			"index must no longer hold the deleted version")

		// The sibling version is untouched, preserving the invariant.
		_, ok = vp.store.Get(vid("2.0.0"))
		assert.True(t, ok, "sibling version must remain in the store")
		got := vp.index.GetVersion(id, semver.MustParse("2.0.0"))
		require.NotNil(t, got)
		assert.Equal(t, "2.0.0", got.String())
	})

	t.Run("deleting the last version removes the index key", func(t *testing.T) {
		t.Parallel()
		vp := NewVersionPool(context.Background(), nil, nil)
		vp.index.AddVersion(id, semver.MustParse("1.0.0"))
		vp.store.Set(vid("1.0.0"), &poolEntry{})

		vp.delete(id, semver.MustParse("1.0.0"))

		assert.False(t, vp.index.Has(id), "index key must be removed when no versions remain")
		_, ok := vp.store.Get(vid("1.0.0"))
		assert.False(t, ok)
	})

	t.Run("deleting an absent version is a no-op", func(t *testing.T) {
		t.Parallel()
		vp := NewVersionPool(context.Background(), nil, nil)
		vp.index.AddVersion(id, semver.MustParse("1.0.0"))
		vp.store.Set(vid("1.0.0"), &poolEntry{})

		vp.delete(id, semver.MustParse("9.9.9"))

		_, ok := vp.store.Get(vid("1.0.0"))
		assert.True(t, ok, "existing version must remain after deleting an absent one")
	})
}

// clockAt returns an Option fixing the pool clock to a constant instant, so
// lastUsed updates are deterministic in tests.
func clockAt(ts time.Time) Option {
	return WithClock(func() time.Time { return ts })
}

func TestVersionPool_waitAndValidate_TouchesLastUsed(t *testing.T) {
	t.Parallel()

	fixed := time.Date(2026, time.July, 16, 12, 0, 0, 0, time.UTC)
	vp := NewVersionPool(context.Background(), nil, nil, clockAt(fixed))

	ready := make(chan struct{})
	close(ready)
	entry := &poolEntry{
		state: entryReady,
		ready: ready,
		dep:   solution.PluginDependency{Name: "plugin", Version: "1.0.0"},
	}

	entry, acquired, err := vp.waitAndValidate(context.Background(), entry, true)
	require.NoError(t, err)
	assert.True(t, acquired)
	require.NotNil(t, entry, "an acquired entry handle must be returned")
	assert.Equal(t, fixed, entry.lastUsed, "acquire must touch lastUsed via the pool clock")
	assert.Equal(t, int32(1), atomic.LoadInt32(&entry.refCount))
}

// fakePluginClient is a pluginClient that records Kill calls, so teardown tests
// can assert whether (and how often) the subprocess was terminated without
// launching a real process.
type fakePluginClient struct {
	mu        sync.Mutex
	killed    int
	providers []string
	provErr   error
}

func (f *fakePluginClient) GetProviders(context.Context) ([]string, error) {
	return f.providers, f.provErr
}

func (f *fakePluginClient) Kill() {
	f.mu.Lock()
	f.killed++
	f.mu.Unlock()
}

func (f *fakePluginClient) killCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.killed
}

// fakeProviderRegistry is an identity-aware providerRegistry that records
// RegisterExternal (and UnregisterExternal) calls, letting teardown tests
// assert which provider names were retracted without touching the global
// registry. The catalog/version options are accepted but ignored: presence is
// keyed by bare name so the simple `has` map drives the skip-path tests.
type fakeProviderRegistry struct {
	mu           sync.Mutex
	has          map[string]bool
	registerErr  error
	registered   []provider.Provider
	unregistered []string
}

func (f *fakeProviderRegistry) RegisterExternal(p provider.Provider, _ ...provider.VersionedRegistryOptionFunc) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.registered = append(f.registered, p)
	return f.registerErr
}

func (f *fakeProviderRegistry) HasExternal(name string, _ ...provider.VersionedRegistryOptionFunc) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.has[name]
}

func (f *fakeProviderRegistry) UnregisterExternal(name string, _ *semver.Version, _ ...provider.VersionedRegistryOptionFunc) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.unregistered = append(f.unregistered, name)
	return nil
}

func (f *fakeProviderRegistry) unregisteredNames() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, len(f.unregistered))
	copy(out, f.unregistered)
	return out
}

func TestVersionPool_teardownEntry(t *testing.T) {
	t.Parallel()

	t.Run("nil client unregisters providers and clears the slice", func(t *testing.T) {
		t.Parallel()
		reg := &fakeProviderRegistry{}
		vp := NewVersionPool(context.Background(), nil, reg)
		entry := &poolEntry{
			registeredProviders: []string{"exec", "git"},
		}

		vp.teardownEntry(entry)

		assert.Nil(t, entry.registeredProviders, "registered providers must be cleared")
		assert.Equal(t, []string{"exec", "git"}, reg.unregisteredNames(),
			"a nil client must still retract the entry's providers")
		assert.False(t, entry.pendingKill)
	})

	t.Run("referenced client defers the kill and marks pendingKill", func(t *testing.T) {
		t.Parallel()
		reg := &fakeProviderRegistry{}
		vp := NewVersionPool(context.Background(), nil, reg)
		fc := &fakePluginClient{}
		entry := &poolEntry{
			client:              fc,
			registeredProviders: []string{"exec"},
		}
		atomic.StoreInt32(&entry.refCount, 1)

		vp.teardownEntry(entry)

		assert.True(t, entry.pendingKill, "kill must be deferred while referenced")
		assert.Same(t, fc, entry.client, "client must be retained until the last release")
		assert.Equal(t, 0, fc.killCount(), "a referenced client must not be killed")
		assert.Nil(t, entry.registeredProviders)
		assert.Equal(t, []string{"exec"}, reg.unregisteredNames(),
			"providers are retracted immediately even when the kill is deferred")
	})

	t.Run("unreferenced client is killed and cleared", func(t *testing.T) {
		t.Parallel()
		reg := &fakeProviderRegistry{}
		vp := NewVersionPool(context.Background(), nil, reg)
		fc := &fakePluginClient{}
		entry := &poolEntry{
			client:              fc,
			registeredProviders: []string{"exec", "git"},
		}

		vp.teardownEntry(entry)

		assert.Nil(t, entry.client, "unreferenced client must be cleared")
		assert.Equal(t, 1, fc.killCount(), "unreferenced client must be killed exactly once")
		assert.False(t, entry.pendingKill)
		assert.Nil(t, entry.registeredProviders)
		assert.Equal(t, []string{"exec", "git"}, reg.unregisteredNames())
	})

	t.Run("nil registry does not panic and still kills the client", func(t *testing.T) {
		t.Parallel()
		// A nil registry exercises the unregisterProviders early return.
		vp := NewVersionPool(context.Background(), nil, nil)
		fc := &fakePluginClient{}
		entry := &poolEntry{
			client:              fc,
			registeredProviders: []string{"exec"},
		}

		assert.NotPanics(t, func() { vp.teardownEntry(entry) })
		assert.Nil(t, entry.client)
		assert.Equal(t, 1, fc.killCount())
		assert.Nil(t, entry.registeredProviders)
	})
}

// fakeRegistrableProvider is a registrableProvider (provider.Provider +
// Configure) whose Configure result is programmable and whose call count is
// recorded, so registration tests can drive the configure-error branch and
// assert Configure was invoked. Descriptor/Execute are unused by the pool's
// registration path (the fakeProviderRegistry only records), so they are stubs.
type fakeRegistrableProvider struct {
	name       string
	configErr  error
	configured int32
}

func (f *fakeRegistrableProvider) Descriptor() *provider.Descriptor { return nil }
func (f *fakeRegistrableProvider) Execute(context.Context, any) (*provider.Output, error) {
	return nil, nil
}

func (f *fakeRegistrableProvider) Configure(context.Context, ProviderConfig) error {
	atomic.AddInt32(&f.configured, 1)
	return f.configErr
}

// TestVersionPool_startAndRegister drives the provider registration loop
// through its real caller, startAndRegister, so the client-start and
// GetProviders branches are covered alongside every registerProviders branch
// (nil registry, name taken, wrap/register/configure failure, and success).
func TestVersionPool_startAndRegister(t *testing.T) {
	t.Parallel()

	dep := solution.PluginDependency{Name: "plugin", Catalog: "official"}
	result := FetchResult{Path: "/fake/plugin", Version: "1.2.3"}

	// clientFor injects a newClient seam that yields fc (or err) without
	// launching a real subprocess.
	clientFor := func(fc pluginClient, err error) clientFactory {
		return func(string, ...ClientOption) (pluginClient, error) { return fc, err }
	}

	// wrapperFor builds a newWrapper seam that returns a distinct fake provider
	// per name (recording them by name) and can be told to fail for specific
	// names. It also counts how many times it was invoked.
	wrapperFor := func(wraps map[string]*fakeRegistrableProvider, failNames map[string]bool, calls *int32) wrapperFactory {
		return func(_ pluginClient, name string, _ ...WrapperOption) (registrableProvider, error) {
			atomic.AddInt32(calls, 1)
			if failNames[name] {
				return nil, errors.New("wrap failed for " + name)
			}
			w := &fakeRegistrableProvider{name: name}
			wraps[name] = w
			return w, nil
		}
	}

	t.Run("client start failure marks the entry dead", func(t *testing.T) {
		t.Parallel()
		vp := NewVersionPool(context.Background(), nil, &fakeProviderRegistry{})
		vp.opts.newClient = clientFor(nil, errors.New("boom"))
		entry := &poolEntry{dep: dep}

		vp.startAndRegister(context.Background(), entry, result)

		assert.Equal(t, entryDead, entry.state, "a start failure must kill the entry")
		assert.ErrorContains(t, entry.err, "starting process")
		assert.Nil(t, entry.client)
	})

	t.Run("GetProviders failure kills the client and marks the entry dead", func(t *testing.T) {
		t.Parallel()
		fc := &fakePluginClient{provErr: errors.New("handshake failed")}
		vp := NewVersionPool(context.Background(), nil, &fakeProviderRegistry{})
		vp.opts.newClient = clientFor(fc, nil)
		entry := &poolEntry{dep: dep}

		vp.startAndRegister(context.Background(), entry, result)

		assert.Equal(t, entryDead, entry.state)
		assert.ErrorContains(t, entry.err, "getting providers")
		assert.Equal(t, 1, fc.killCount(), "a client that cannot enumerate providers must be killed")
		assert.Nil(t, entry.client)
	})

	t.Run("nil registry skips everything without wrapping", func(t *testing.T) {
		t.Parallel()
		var calls int32
		fc := &fakePluginClient{providers: []string{"exec", "git"}}
		vp := NewVersionPool(context.Background(), nil, nil)
		vp.opts.newClient = clientFor(fc, nil)
		vp.opts.newWrapper = wrapperFor(map[string]*fakeRegistrableProvider{}, nil, &calls)
		entry := &poolEntry{dep: dep}

		vp.startAndRegister(context.Background(), entry, result)

		assert.Equal(t, entryReady, entry.state, "the plugin still loads even with no registry")
		assert.Empty(t, entry.registeredProviders, "a nil registry registers nothing")
		assert.Equal(t, int32(0), calls, "a nil registry must short-circuit before wrapping")
	})

	t.Run("already-registered names are skipped", func(t *testing.T) {
		t.Parallel()
		var calls int32
		reg := &fakeProviderRegistry{has: map[string]bool{"exec": true}}
		fc := &fakePluginClient{providers: []string{"exec", "git"}}
		vp := NewVersionPool(context.Background(), nil, reg)
		vp.opts.newClient = clientFor(fc, nil)
		wraps := map[string]*fakeRegistrableProvider{}
		vp.opts.newWrapper = wrapperFor(wraps, nil, &calls)
		entry := &poolEntry{dep: dep}

		vp.startAndRegister(context.Background(), entry, result)

		assert.Equal(t, []string{"git"}, entry.registeredProviders, "the taken name must be skipped, the free one registered")
		assert.Equal(t, int32(1), calls, "the taken name must not be wrapped")
		assert.Equal(t, int32(1), atomic.LoadInt32(&wraps["git"].configured), "the registered provider must be configured")
	})

	t.Run("wrapper factory error skips the provider", func(t *testing.T) {
		t.Parallel()
		var calls int32
		reg := &fakeProviderRegistry{}
		fc := &fakePluginClient{providers: []string{"exec", "git"}}
		vp := NewVersionPool(context.Background(), nil, reg)
		vp.opts.newClient = clientFor(fc, nil)
		wraps := map[string]*fakeRegistrableProvider{}
		vp.opts.newWrapper = wrapperFor(wraps, map[string]bool{"exec": true}, &calls)
		entry := &poolEntry{dep: dep}

		vp.startAndRegister(context.Background(), entry, result)

		assert.Equal(t, []string{"git"}, entry.registeredProviders, "the wrap failure is skipped, the other registered")
		assert.Len(t, reg.registered, 1, "only the successfully wrapped provider is registered")
	})

	t.Run("register error skips the provider", func(t *testing.T) {
		t.Parallel()
		var calls int32
		reg := &fakeProviderRegistry{registerErr: errors.New("dup")}
		fc := &fakePluginClient{providers: []string{"exec"}}
		vp := NewVersionPool(context.Background(), nil, reg)
		vp.opts.newClient = clientFor(fc, nil)
		wraps := map[string]*fakeRegistrableProvider{}
		vp.opts.newWrapper = wrapperFor(wraps, nil, &calls)
		entry := &poolEntry{dep: dep}

		vp.startAndRegister(context.Background(), entry, result)

		assert.Empty(t, entry.registeredProviders, "a registration error yields no registered names")
		assert.Equal(t, int32(0), atomic.LoadInt32(&wraps["exec"].configured),
			"Configure must not run when Register fails")
	})

	t.Run("configure error skips the provider", func(t *testing.T) {
		t.Parallel()
		reg := &fakeProviderRegistry{}
		fc := &fakePluginClient{providers: []string{"exec"}}
		vp := NewVersionPool(context.Background(), nil, reg)
		vp.opts.newClient = clientFor(fc, nil)
		vp.opts.newWrapper = func(_ pluginClient, name string, _ ...WrapperOption) (registrableProvider, error) {
			return &fakeRegistrableProvider{name: name, configErr: errors.New("bad config")}, nil
		}
		entry := &poolEntry{dep: dep}

		vp.startAndRegister(context.Background(), entry, result)

		assert.Empty(t, entry.registeredProviders, "a configure error yields no registered names")
		assert.Len(t, reg.registered, 1, "the provider was registered before Configure failed")
	})

	t.Run("all providers register successfully and the entry becomes ready", func(t *testing.T) {
		t.Parallel()
		var calls int32
		fixed := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
		reg := &fakeProviderRegistry{}
		fc := &fakePluginClient{providers: []string{"exec", "git", "directory"}}
		vp := NewVersionPool(context.Background(), nil, reg, clockAt(fixed))
		vp.opts.newClient = clientFor(fc, nil)
		wraps := map[string]*fakeRegistrableProvider{}
		vp.opts.newWrapper = wrapperFor(wraps, nil, &calls)
		entry := &poolEntry{dep: dep}

		vp.startAndRegister(context.Background(), entry, result)

		assert.Equal(t, entryReady, entry.state)
		assert.Same(t, fc, entry.client, "the started client is retained on the entry")
		assert.Equal(t, result, entry.result, "the fetch result is recorded on the entry")
		assert.Equal(t, fixed, entry.lastUsed, "lastUsed is stamped from the pool clock")
		assert.Equal(t, []string{"exec", "git", "directory"}, entry.registeredProviders, "all names register in input order")
		assert.Len(t, reg.registered, 3)
		for _, name := range []string{"exec", "git", "directory"} {
			assert.Equal(t, int32(1), atomic.LoadInt32(&wraps[name].configured), name+" must be configured once")
		}
	})
}

// describedProvider is a registrableProvider with a real Descriptor (name +
// version), so it can be registered into the REAL provider.ProviderRegistry
// external tier, which requires a non-nil version. It backs the identity
// threading test.
type describedProvider struct {
	name    string
	version *semver.Version
}

func (d *describedProvider) Descriptor() *provider.Descriptor {
	return &provider.Descriptor{
		Name:         d.name,
		APIVersion:   "v1",
		Version:      d.version,
		Description:  "test provider",
		Capabilities: []provider.Capability{provider.CapabilityFrom},
	}
}

func (d *describedProvider) Execute(context.Context, any) (*provider.Output, error) {
	return nil, nil
}
func (d *describedProvider) Configure(context.Context, ProviderConfig) error { return nil }

// TestVersionPool_registerProviders_ThreadsIdentity drives registration and
// teardown against the REAL provider.ProviderRegistry to prove the pool stamps
// each provider with its full {catalog, name, version} external identity: the
// provider resolves only under the exact catalog and version, and teardown
// retracts exactly that identity.
func TestVersionPool_registerProviders_ThreadsIdentity(t *testing.T) {
	t.Parallel()

	reg := provider.NewCompositeRegistry()
	fc := &fakePluginClient{providers: []string{"exec"}}
	vp := NewVersionPool(context.Background(), nil, reg)
	vp.opts.newClient = func(string, ...ClientOption) (pluginClient, error) { return fc, nil }
	vp.opts.newWrapper = func(_ pluginClient, name string, _ ...WrapperOption) (registrableProvider, error) {
		return &describedProvider{name: name, version: semver.MustParse("1.2.3")}, nil
	}
	entry := &poolEntry{
		id:      identity.NewPluginIdentity("plugin", "cat-a"),
		dep:     solution.PluginDependency{Name: "plugin", Catalog: "cat-a"},
		version: semver.MustParse("1.2.3"),
	}
	result := FetchResult{Path: "/fake/plugin", Version: "1.2.3"}

	vp.startAndRegister(context.Background(), entry, result)

	require.Equal(t, []string{"exec"}, entry.registeredProviders)

	// Present under the exact {catalog, version} identity it was registered with.
	assert.True(t, reg.HasExternal("exec",
		provider.WithCatalogName("cat-a"),
		provider.WithVersionOrConstraint("1.2.3")))
	// Absent under a different catalog or a different version — the identity is
	// not a bare name.
	assert.False(t, reg.HasExternal("exec",
		provider.WithCatalogName("cat-b"),
		provider.WithVersionOrConstraint("1.2.3")),
		"a different catalog must not resolve the registered provider")
	assert.False(t, reg.HasExternal("exec",
		provider.WithCatalogName("cat-a"),
		provider.WithVersionOrConstraint("2.0.0")),
		"a different version must not resolve the registered provider")

	// Teardown retracts exactly that identity.
	vp.teardownEntry(entry)
	assert.False(t, reg.HasExternal("exec",
		provider.WithCatalogName("cat-a"),
		provider.WithVersionOrConstraint("1.2.3")),
		"teardown must retract the exact registered identity")
}

// fakePluginFetcher is a pluginFetcher returning canned results, so the fetch
// branches of ensureOneByConstraint are exercised without a real catalog or
// network. hook, when set, runs at the start of FetchPlugins to simulate a
// concurrent caller resolving the same concrete version mid-fetch.
type fakePluginFetcher struct {
	results []FetchResult
	err     error
	calls   int32
	hook    func()

	// resolveInfo and resolveErr drive ResolvePlugin, which backs the
	// dep.Catalog == "" resolution path in ensureOne. resolveCalls counts the
	// number of ResolvePlugin invocations.
	resolveInfo  catalog.ArtifactInfo
	resolveErr   error
	resolveCalls int32

	// fetchedMu guards fetched, which records every dep passed to FetchPlugins.
	fetchedMu sync.Mutex
	fetched   []solution.PluginDependency
}

func (f *fakePluginFetcher) FetchPlugins(_ context.Context, deps []solution.PluginDependency, _ []bundler.LockPlugin) ([]FetchResult, error) {
	atomic.AddInt32(&f.calls, 1)
	f.fetchedMu.Lock()
	f.fetched = append(f.fetched, deps...)
	f.fetchedMu.Unlock()
	if f.hook != nil {
		f.hook()
	}
	if f.err != nil {
		return nil, f.err
	}
	return f.results, nil
}

func (f *fakePluginFetcher) ResolvePlugins(_ context.Context, deps []solution.PluginDependency) ([]catalog.ArtifactInfo, error) {
	atomic.AddInt32(&f.resolveCalls, 1)
	if f.resolveErr != nil {
		return nil, f.resolveErr
	}
	return []catalog.ArtifactInfo{f.resolveInfo}, nil
}

func (f *fakePluginFetcher) fetchedDeps() []solution.PluginDependency {
	f.fetchedMu.Lock()
	defer f.fetchedMu.Unlock()
	return append([]solution.PluginDependency(nil), f.fetched...)
}

func (f *fakePluginFetcher) callCount() int32        { return atomic.LoadInt32(&f.calls) }
func (f *fakePluginFetcher) resolveCallCount() int32 { return atomic.LoadInt32(&f.resolveCalls) }

// providerDep builds a provider-kind PluginDependency in the "official"
// catalog, the shape used across the pool tests.
func providerDep(name, version string) solution.PluginDependency { //nolint:unparam // test helper always called with "plugin" but keeping parameter for clarity
	return solution.PluginDependency{
		Name:    name,
		Catalog: "official",
		Version: version,
		Kind:    solution.PluginKindProvider,
	}
}

// TestVersionPool_AllowedPluginsPolicy exercises the catalog-aware per-catalog
// allowlist enforced by validateEnsure via catalog.CheckPluginPolicy.
func TestVersionPool_AllowedPluginsPolicy(t *testing.T) {
	t.Parallel()

	dep := func(catalogName, name string) solution.PluginDependency {
		return solution.PluginDependency{
			Name:    name,
			Catalog: catalogName,
			Kind:    solution.PluginKindProvider,
		}
	}

	tests := []struct {
		name     string
		policies map[string]catalog.PluginPolicy
		dep      solution.PluginDependency
		wantErr  bool
	}{
		{
			name:     "nil map allows everything",
			policies: nil,
			dep:      dep("official", "aws"),
			wantErr:  false,
		},
		{
			name:     "empty map allows everything",
			policies: map[string]catalog.PluginPolicy{},
			dep:      dep("official", "aws"),
			wantErr:  false,
		},
		{
			name:     "catalog absent is deny-all",
			policies: map[string]catalog.PluginPolicy{"official": {Plugins: []string{"aws"}}},
			dep:      dep("other", "aws"),
			wantErr:  true,
		},
		{
			name:     "AllowAll catalog is unrestricted",
			policies: map[string]catalog.PluginPolicy{"official": {AllowAll: true}},
			dep:      dep("official", "anything"),
			wantErr:  false,
		},
		{
			name:     "explicit list hit is allowed",
			policies: map[string]catalog.PluginPolicy{"official": {Plugins: []string{"aws", "gcp"}}},
			dep:      dep("official", "gcp"),
			wantErr:  false,
		},
		{
			name:     "explicit list miss is denied",
			policies: map[string]catalog.PluginPolicy{"official": {Plugins: []string{"aws", "gcp"}}},
			dep:      dep("official", "azure"),
			wantErr:  true,
		},
		{
			name:     "policy key case is normalized on construction",
			policies: map[string]catalog.PluginPolicy{"Official": {Plugins: []string{"aws"}}},
			dep:      dep("official", "aws"),
			wantErr:  false,
		},
		{
			name:     "dep catalog case is matched case-insensitively",
			policies: map[string]catalog.PluginPolicy{"official": {Plugins: []string{"aws"}}},
			dep:      dep("OFFICIAL", "aws"),
			wantErr:  false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			vp := NewVersionPool(context.Background(), &fakePluginFetcher{}, &fakeProviderRegistry{},
				WithVersionPoolAllowedPlugins(tt.policies))

			err := vp.validateEnsure(tt.dep)
			if tt.wantErr {
				require.ErrorIs(t, err, ErrPluginNotAllowed)
				return
			}
			require.NoError(t, err)
		})
	}
}

// indexEntry registers a caller-provided entry at version in both the index and
// the store, preserving the pool's cross-structure invariant. It is lock-free,
// so callers must run before any concurrent use or hold vp.mu themselves.
func indexEntry(vp *VersionPool, id pluginIdentity, version string, entry *poolEntry) {
	vp.insert(id, semver.MustParse(version), entry)
}

// entryOption customizes a seeded poolEntry before it is indexed.
type entryOption func(*poolEntry)

func withState(s entryState) entryOption    { return func(e *poolEntry) { e.state = s } }
func withLastUsed(ts time.Time) entryOption { return func(e *poolEntry) { e.lastUsed = ts } }
func withClient(c pluginClient) entryOption { return func(e *poolEntry) { e.client = c } }
func withRefs(n int32) entryOption          { return func(e *poolEntry) { atomic.StoreInt32(&e.refCount, n) } }

func withProviders(p []string) entryOption { return func(e *poolEntry) { e.registeredProviders = p } }

// seedEntry builds a ready poolEntry (its ready channel already closed) for id
// at version, applies opts, and indexes it in both the index and the store,
// mirroring a plugin that is already loaded. It is lock-free, so callers must
// run before any concurrent use or hold vp.mu themselves.
func seedEntry(vp *VersionPool, id pluginIdentity, version string, dep solution.PluginDependency, opts ...entryOption) *poolEntry {
	ready := make(chan struct{})
	close(ready)
	entry := &poolEntry{
		state:   entryReady,
		ready:   ready,
		version: semver.MustParse(version),
		dep:     dep,
	}
	for _, o := range opts {
		o(entry)
	}
	vp.insert(id, semver.MustParse(version), entry)
	return entry
}

func TestVersionPool_ensureOneByVersion(t *testing.T) {
	t.Parallel()

	dep := solution.PluginDependency{Name: "plugin", Catalog: "official", Version: "1.2.3", Kind: solution.PluginKindProvider}
	id := identity.DependencyToPluginIdentity(dep)
	v := semver.MustParse("1.2.3")

	t.Run("cache hit acquires the existing entry without fetching", func(t *testing.T) {
		t.Parallel()
		ff := &fakePluginFetcher{}
		vp := NewVersionPool(context.Background(), ff, &fakeProviderRegistry{})
		entry := seedEntry(vp, id, "1.2.3", dep)

		_, acquired, err := vp.ensureOneByVersion(context.Background(), dep, v, true)
		require.NoError(t, err)
		assert.True(t, acquired)
		assert.Equal(t, int32(1), atomic.LoadInt32(&entry.refCount))
		assert.Equal(t, int32(0), ff.callCount(), "a cache hit must not fetch")
	})

	t.Run("cache hit without acquire does not increment refCount", func(t *testing.T) {
		t.Parallel()
		vp := NewVersionPool(context.Background(), &fakePluginFetcher{}, &fakeProviderRegistry{})
		entry := seedEntry(vp, id, "1.2.3", dep)

		_, acquired, err := vp.ensureOneByVersion(context.Background(), dep, v, false)
		require.NoError(t, err)
		assert.False(t, acquired)
		assert.Equal(t, int32(0), atomic.LoadInt32(&entry.refCount))
	})

	t.Run("cache miss spawns, indexes, and acquires", func(t *testing.T) {
		t.Parallel()
		ff := &fakePluginFetcher{results: []FetchResult{{Version: "1.2.3", Path: "/fake/plugin"}}}
		vp := NewVersionPool(context.Background(), ff, &fakeProviderRegistry{})
		vp.opts.newClient = func(string, ...ClientOption) (pluginClient, error) {
			return &fakePluginClient{}, nil
		}

		_, acquired, err := vp.ensureOneByVersion(context.Background(), dep, v, true)
		require.NoError(t, err)
		assert.True(t, acquired)

		got := vp.GetByVersion(id, v)
		require.NotNil(t, got, "the spawned entry must be indexed")
		got.mu.Lock()
		state := got.state
		got.mu.Unlock()
		assert.Equal(t, entryReady, state)
		assert.Equal(t, int32(1), ff.callCount())
	})

	t.Run("cache miss with a failed spawn returns an error and cleans up", func(t *testing.T) {
		t.Parallel()
		// A nil fetcher makes spawnWithEntry fail the entry deterministically,
		// so waitForEntry sees a dead, unreferenced entry and removes it.
		vp := NewVersionPool(context.Background(), nil, &fakeProviderRegistry{})

		_, acquired, err := vp.ensureOneByVersion(context.Background(), dep, v, true)
		require.Error(t, err)
		assert.False(t, acquired)
		assert.Nil(t, vp.GetByVersion(id, v), "a failed, unreferenced entry must be cleaned up")
	})
}

func TestVersionPool_ensureOneByConstraint(t *testing.T) {
	t.Parallel()

	dep := solution.PluginDependency{Name: "plugin", Catalog: "official", Version: "^1.0.0", Kind: solution.PluginKindProvider}
	id := identity.DependencyToPluginIdentity(dep)

	t.Run("fast path resolves an indexed version without fetching", func(t *testing.T) {
		t.Parallel()
		ff := &fakePluginFetcher{}
		vp := NewVersionPool(context.Background(), ff, &fakeProviderRegistry{})
		entry := seedEntry(vp, id, "1.2.0", dep)

		_, acquired, err := vp.ensureOneByConstraint(context.Background(), dep, mustConstraintT(t, "^1.0.0"), true)
		require.NoError(t, err)
		assert.True(t, acquired)
		assert.Equal(t, int32(1), atomic.LoadInt32(&entry.refCount))
		assert.Equal(t, int32(0), ff.callCount(), "a fast-path hit must not fetch")
	})

	t.Run("no fetcher returns an error", func(t *testing.T) {
		t.Parallel()
		vp := NewVersionPool(context.Background(), nil, &fakeProviderRegistry{})

		_, acquired, err := vp.ensureOneByConstraint(context.Background(), dep, mustConstraintT(t, "^1.0.0"), true)
		assert.False(t, acquired)
		require.Error(t, err)
		assert.ErrorContains(t, err, "fetcher not available")
	})

	t.Run("fetch error is wrapped", func(t *testing.T) {
		t.Parallel()
		ff := &fakePluginFetcher{err: errors.New("boom")}
		vp := NewVersionPool(context.Background(), ff, &fakeProviderRegistry{})

		_, acquired, err := vp.ensureOneByConstraint(context.Background(), dep, mustConstraintT(t, "^1.0.0"), true)
		assert.False(t, acquired)
		require.Error(t, err)
		assert.ErrorContains(t, err, "fetching plugin")
	})

	t.Run("empty fetch results return an error", func(t *testing.T) {
		t.Parallel()
		ff := &fakePluginFetcher{results: []FetchResult{}}
		vp := NewVersionPool(context.Background(), ff, &fakeProviderRegistry{})

		_, acquired, err := vp.ensureOneByConstraint(context.Background(), dep, mustConstraintT(t, "^1.0.0"), true)
		assert.False(t, acquired)
		require.Error(t, err)
		assert.ErrorContains(t, err, "no fetch results")
	})

	t.Run("unparseable resolved version errors and releases the pin", func(t *testing.T) {
		t.Parallel()
		var released int32
		ff := &fakePluginFetcher{results: []FetchResult{
			{Version: "not-a-version", Release: func() { atomic.AddInt32(&released, 1) }},
		}}
		vp := NewVersionPool(context.Background(), ff, &fakeProviderRegistry{})

		_, acquired, err := vp.ensureOneByConstraint(context.Background(), dep, mustConstraintT(t, "^1.0.0"), true)
		assert.False(t, acquired)
		require.Error(t, err)
		assert.ErrorContains(t, err, "parsing resolved version")
		assert.Equal(t, int32(1), atomic.LoadInt32(&released), "the redundant fetch pin must be released")
	})

	t.Run("concurrent resolution of the same version reuses the entry", func(t *testing.T) {
		t.Parallel()
		var released, spawned int32
		ff := &fakePluginFetcher{results: []FetchResult{
			{Version: "1.5.0", Release: func() { atomic.AddInt32(&released, 1) }},
		}}
		vp := NewVersionPool(context.Background(), ff, &fakeProviderRegistry{})
		vp.opts.newClient = func(string, ...ClientOption) (pluginClient, error) {
			atomic.AddInt32(&spawned, 1)
			return &fakePluginClient{}, nil
		}
		// hook simulates a concurrent caller that resolves 1.5.0 mid-fetch, so
		// the post-fetch re-check under the lock finds the entry already present.
		var winner *poolEntry
		ff.hook = func() {
			vp.mu.Lock()
			winner = seedEntry(vp, id, "1.5.0", dep)
			vp.mu.Unlock()
		}

		_, acquired, err := vp.ensureOneByConstraint(context.Background(), dep, mustConstraintT(t, "^1.0.0"), true)
		require.NoError(t, err)
		assert.True(t, acquired)
		assert.Same(t, winner, vp.GetByVersion(id, semver.MustParse("1.5.0")),
			"the pre-existing entry must win the race")
		assert.Equal(t, int32(1), atomic.LoadInt32(&released), "the redundant fetch pin must be released")
		assert.Equal(t, int32(0), atomic.LoadInt32(&spawned), "the loser must not spawn a second process")
	})

	t.Run("resolves via fetch then spawns and acquires", func(t *testing.T) {
		t.Parallel()
		var released int32
		ff := &fakePluginFetcher{results: []FetchResult{
			{Version: "1.5.0", Path: "/fake/plugin", Release: func() { atomic.AddInt32(&released, 1) }},
		}}
		vp := NewVersionPool(context.Background(), ff, &fakeProviderRegistry{})
		vp.opts.newClient = func(string, ...ClientOption) (pluginClient, error) {
			return &fakePluginClient{}, nil
		}

		_, acquired, err := vp.ensureOneByConstraint(context.Background(), dep, mustConstraintT(t, "^1.0.0"), true)
		require.NoError(t, err)
		assert.True(t, acquired)
		require.NotNil(t, vp.GetByVersion(id, semver.MustParse("1.5.0")), "the resolved version must be indexed")
		assert.Equal(t, int32(1), atomic.LoadInt32(&released), "spawnFromResult must release the fetch pin")
	})
}

// resolvedInfo builds an ArtifactInfo whose reference pins version, the shape
// ResolvePlugin returns after resolving the "latest" sentinel.
func resolvedInfo(version string) catalog.ArtifactInfo {
	return catalog.ArtifactInfo{Reference: catalog.Reference{Version: semver.MustParse(version)}}
}

func TestVersionPool_ensureOneByLatest(t *testing.T) {
	t.Parallel()

	dep := solution.PluginDependency{Name: "plugin", Catalog: "official", Version: "latest", Kind: solution.PluginKindProvider}
	id := identity.DependencyToPluginIdentity(dep)

	t.Run("no fetcher returns an error", func(t *testing.T) {
		t.Parallel()
		vp := NewVersionPool(context.Background(), nil, &fakeProviderRegistry{})

		_, acquired, err := vp.ensureOneByLatest(context.Background(), dep, true)
		assert.False(t, acquired)
		require.Error(t, err)
		assert.ErrorContains(t, err, "fetcher not available")
	})

	t.Run("resolve error is wrapped", func(t *testing.T) {
		t.Parallel()
		ff := &fakePluginFetcher{resolveErr: errors.New("boom")}
		vp := NewVersionPool(context.Background(), ff, &fakeProviderRegistry{})

		_, acquired, err := vp.ensureOneByLatest(context.Background(), dep, true)
		assert.False(t, acquired)
		require.Error(t, err)
		assert.ErrorContains(t, err, "resolving latest for plugin")
		assert.Equal(t, int32(0), ff.callCount(), "a failed resolve must not fetch")
	})

	t.Run("resolved reference without a version errors", func(t *testing.T) {
		t.Parallel()
		// A resolve that returns no concrete version (nil Reference.Version) is a
		// contract violation the pool cannot key an entry off of.
		ff := &fakePluginFetcher{resolveInfo: catalog.ArtifactInfo{}}
		vp := NewVersionPool(context.Background(), ff, &fakeProviderRegistry{})

		_, acquired, err := vp.ensureOneByLatest(context.Background(), dep, true)
		assert.False(t, acquired)
		require.Error(t, err)
		assert.ErrorContains(t, err, "resolved reference has no version")
		assert.Equal(t, int32(0), ff.callCount(), "a version-less resolve must not fetch")
	})

	t.Run("a configured resolver replaces the fetcher's ResolvePlugins", func(t *testing.T) {
		t.Parallel()
		ff := &fakePluginFetcher{resolveErr: errors.New("fetcher resolve must not be called")}
		var got []solution.PluginDependency
		resolver := func(_ context.Context, deps []solution.PluginDependency) ([]catalog.ArtifactInfo, error) {
			got = deps
			return []catalog.ArtifactInfo{resolvedInfo("1.5.0")}, nil
		}
		vp := NewVersionPool(context.Background(), ff, &fakeProviderRegistry{}, WithVersionPoolResolver(resolver))
		entry := seedEntry(vp, id, "1.5.0", dep)

		_, acquired, err := vp.ensureOneByLatest(context.Background(), dep, true)
		require.NoError(t, err)
		assert.True(t, acquired)
		assert.Equal(t, int32(1), atomic.LoadInt32(&entry.refCount))
		assert.Equal(t, []solution.PluginDependency{dep}, got)
		assert.Zero(t, ff.resolveCallCount())
	})

	t.Run("a nil resolver keeps the fetcher's ResolvePlugins", func(t *testing.T) {
		t.Parallel()
		ff := &fakePluginFetcher{resolveInfo: resolvedInfo("1.5.0")}
		vp := NewVersionPool(context.Background(), ff, &fakeProviderRegistry{}, WithVersionPoolResolver(nil))
		seedEntry(vp, id, "1.5.0", dep)

		_, _, err := vp.ensureOneByLatest(context.Background(), dep, false)
		require.NoError(t, err)
		assert.Equal(t, int32(1), ff.resolveCallCount())
	})

	t.Run("a configured resolver error is wrapped", func(t *testing.T) {
		t.Parallel()
		ff := &fakePluginFetcher{}
		unreachable := &catalog.UnreachableError{Catalog: "official", Cause: errors.New("connection refused")}
		resolver := func(context.Context, []solution.PluginDependency) ([]catalog.ArtifactInfo, error) {
			return nil, unreachable
		}
		vp := NewVersionPool(context.Background(), ff, &fakeProviderRegistry{}, WithVersionPoolResolver(resolver))

		_, acquired, err := vp.ensureOneByLatest(context.Background(), dep, true)
		assert.False(t, acquired)
		require.ErrorIs(t, err, catalog.ErrCatalogUnreachable)
		assert.ErrorContains(t, err, "resolving latest for plugin")
		assert.Zero(t, ff.callCount(), "a failed resolve must not fetch")
	})

	t.Run("already pooled resolved version is reused without fetching", func(t *testing.T) {
		t.Parallel()
		ff := &fakePluginFetcher{resolveInfo: resolvedInfo("1.5.0")}
		vp := NewVersionPool(context.Background(), ff, &fakeProviderRegistry{})
		entry := seedEntry(vp, id, "1.5.0", dep)

		_, acquired, err := vp.ensureOneByLatest(context.Background(), dep, true)
		require.NoError(t, err)
		assert.True(t, acquired)
		assert.Equal(t, int32(1), atomic.LoadInt32(&entry.refCount))
		assert.Equal(t, int32(1), ff.resolveCallCount(), "latest must always resolve")
		assert.Equal(t, int32(0), ff.callCount(), "a pooled resolved version must not fetch")
	})

	t.Run("reuse succeeds even when the pool is at capacity", func(t *testing.T) {
		t.Parallel()
		// Reusing an already-pooled version is net-zero, so a full pool must not
		// reject it. This guards the capacity-ordering bug where an early
		// checkCapacity would wrongly return ErrPoolFull for a reusable entry.
		ff := &fakePluginFetcher{resolveInfo: resolvedInfo("1.5.0")}
		vp := NewVersionPool(context.Background(), ff, &fakeProviderRegistry{},
			WithVersionPoolMaxPlugins(1))
		entry := seedEntry(vp, id, "1.5.0", dep)

		_, acquired, err := vp.ensureOneByLatest(context.Background(), dep, true)
		require.NoError(t, err)
		assert.True(t, acquired)
		assert.Equal(t, int32(1), atomic.LoadInt32(&entry.refCount))
	})

	t.Run("adding a new version at capacity returns ErrPoolFull before fetching", func(t *testing.T) {
		t.Parallel()
		// The pool is full of an older version, so committing the newer resolved
		// version would exceed capacity: reject before the download.
		ff := &fakePluginFetcher{resolveInfo: resolvedInfo("1.5.0")}
		vp := NewVersionPool(context.Background(), ff, &fakeProviderRegistry{},
			WithVersionPoolMaxPlugins(1))
		seedEntry(vp, id, "1.0.0", dep)

		_, acquired, err := vp.ensureOneByLatest(context.Background(), dep, true)
		assert.False(t, acquired)
		require.ErrorIs(t, err, ErrPoolFull)
		assert.Equal(t, int32(0), ff.callCount(), "a capacity rejection must not fetch")
	})

	t.Run("catalog rollback with only higher version pooled reuses higher version even at capacity", func(t *testing.T) {
		t.Parallel()
		ff := &fakePluginFetcher{resolveInfo: resolvedInfo("1.5.0")}
		vp := NewVersionPool(context.Background(), ff, &fakeProviderRegistry{},
			WithVersionPoolMaxPlugins(1))
		v2 := seedEntry(vp, id, "2.0.0", dep)

		got, acquired, err := vp.ensureOneByLatest(context.Background(), dep, true)
		require.NoError(t, err)
		assert.True(t, acquired)
		assert.Same(t, v2, got)
		assert.Equal(t, int32(1), atomic.LoadInt32(&v2.refCount))
		assert.Equal(t, int32(0), ff.callCount(), "higher registered version must be reused without fetching rolled-back v1")
	})

	t.Run("OwnsProviderInstance matches pooled instance across multiple same-version plugins and ignores distinct provider", func(t *testing.T) {
		t.Parallel()
		ver := semver.MustParse("1.2.0")
		baseReg := provider.NewRegistry()
		compReg := provider.NewCompositeRegistryFromBase(baseReg)

		envProv := &stubPoolProviderPlugin{name: "env", version: "1.2.0"}
		envWrapper, envErr := NewProviderWrapper(NewClientFromPlugin(envProv, "env"), "env")
		require.NoError(t, envErr)
		require.NoError(t, compReg.RegisterExternal(WrapAPISandboxedProvider(envWrapper),
			provider.WithCatalogName("official"),
			provider.WithRegistrationVersion(ver),
		))

		pooledProv := &stubPoolProviderPlugin{name: "git", version: "1.2.0"}
		wrapper, wErr := NewProviderWrapper(NewClientFromPlugin(pooledProv, "git"), "git")
		require.NoError(t, wErr)
		require.NoError(t, compReg.RegisterExternal(WrapAPISandboxedProvider(wrapper),
			provider.WithCatalogName("official"),
			provider.WithRegistrationVersion(ver),
		))

		vp := NewVersionPool(context.Background(), nil, compReg)
		envID := identity.NewPluginIdentity("env", "official")
		envEntry := seedEntry(vp, envID, "1.2.0", solution.PluginDependency{Name: "env", Catalog: "official", Kind: solution.PluginKindProvider})
		envEntry.registeredProviders = []string{"env"}

		gitID := identity.NewPluginIdentity("git", "official")
		gitEntry := seedEntry(vp, gitID, "1.2.0", solution.PluginDependency{Name: "git", Catalog: "official", Kind: solution.PluginKindProvider})
		gitEntry.registeredProviders = []string{"git"}

		// Repeat several times so map iteration order over vp.index.All() cannot mask cross-plugin matching.
		for range 20 {
			gotGit, ownedGit := vp.OwnsProviderInstance(wrapper)
			require.True(t, ownedGit)
			assert.Equal(t, "git", gotGit.ArtifactName())
			assert.Equal(t, "official", gotGit.CatalogName())
			assert.Equal(t, "1.2.0", gotGit.Version)

			gotEnv, ownedEnv := vp.OwnsProviderInstance(envWrapper)
			require.True(t, ownedEnv)
			assert.Equal(t, "env", gotEnv.ArtifactName())
		}

		distinctWrapper, wErr2 := NewProviderWrapper(NewClientFromPlugin(pooledProv, "git"), "git")
		require.NoError(t, wErr2)
		_, distinctOwned := vp.OwnsProviderInstance(distinctWrapper)
		assert.False(t, distinctOwned)

		emptyProv := &stubPoolProviderPlugin{name: "cosign", version: "1.2.0"}
		emptyWrapper, ewErr := NewProviderWrapper(NewClientFromPlugin(emptyProv, "cosign"), "cosign")
		require.NoError(t, ewErr)
		require.NoError(t, compReg.RegisterExternal(WrapAPISandboxedProvider(emptyWrapper),
			provider.WithCatalogName("official"),
			provider.WithRegistrationVersion(ver),
		))
		emptyID := identity.NewPluginIdentity("cosign", "official")
		emptyEntry := seedEntry(vp, emptyID, "1.2.0", solution.PluginDependency{})
		emptyEntry.registeredProviders = []string{"cosign"}
		gotEmpty, ownedEmpty := vp.OwnsProviderInstance(emptyWrapper)
		require.True(t, ownedEmpty)
		assert.Equal(t, "cosign", gotEmpty.LocalName())
		assert.Equal(t, "1.2.0", gotEmpty.Version)
	})

	t.Run("resolves then fetches, spawns, indexes, and acquires", func(t *testing.T) {
		t.Parallel()
		var released int32
		ff := &fakePluginFetcher{
			resolveInfo: resolvedInfo("1.5.0"),
			results: []FetchResult{
				{Version: "1.5.0", Path: "/fake/plugin", Release: func() { atomic.AddInt32(&released, 1) }},
			},
		}
		vp := NewVersionPool(context.Background(), ff, &fakeProviderRegistry{})
		vp.opts.newClient = func(string, ...ClientOption) (pluginClient, error) {
			return &fakePluginClient{}, nil
		}

		_, acquired, err := vp.ensureOneByLatest(context.Background(), dep, true)
		require.NoError(t, err)
		assert.True(t, acquired)
		require.NotNil(t, vp.GetByVersion(id, semver.MustParse("1.5.0")), "the resolved version must be indexed")
		assert.Equal(t, int32(1), ff.resolveCallCount(), "latest must always resolve")
		assert.Equal(t, int32(1), ff.callCount(), "a pool miss must fetch the binary")
		assert.Equal(t, int32(1), atomic.LoadInt32(&released), "spawnFromResult must release the fetch pin")
	})

	t.Run("fetch is pinned to the resolved version, not latest", func(t *testing.T) {
		t.Parallel()
		ff := &fakePluginFetcher{
			resolveInfo: resolvedInfo("2.0.0"),
			results:     []FetchResult{{Version: "2.0.0", Path: "/fake/plugin"}},
		}
		vp := NewVersionPool(context.Background(), ff, &fakeProviderRegistry{})
		vp.opts.newClient = func(string, ...ClientOption) (pluginClient, error) {
			return &fakePluginClient{}, nil
		}

		_, _, err := vp.ensureOneByLatest(context.Background(), dep, true)
		require.NoError(t, err)

		fetched := ff.fetchedDeps()
		require.Len(t, fetched, 1)
		assert.Equal(t, "2.0.0", fetched[0].Version, "the fetch must use the resolved version so the fetcher cannot substitute an older cached copy")
		assert.Equal(t, dep.Name, fetched[0].Name)
		assert.Equal(t, dep.Catalog, fetched[0].Catalog)
		assert.Equal(t, "latest", dep.Version, "the caller's dep must not be mutated")
	})
}

func TestVersionPool_ensureOne(t *testing.T) {
	t.Parallel()

	id := identity.NewPluginIdentity("plugin", "official")

	t.Run("closed pool is rejected before any work", func(t *testing.T) {
		t.Parallel()
		ff := &fakePluginFetcher{}
		vp := NewVersionPool(context.Background(), ff, &fakeProviderRegistry{})
		vp.closed.Store(true)

		_, acquired, err := vp.ensureOne(context.Background(), providerDep("plugin", "1.0.0"), true)
		assert.False(t, acquired)
		require.ErrorIs(t, err, ErrPoolClosed)
		assert.Equal(t, int32(0), ff.callCount(), "a closed pool must not fetch")
	})

	t.Run("disabled external plugins are rejected", func(t *testing.T) {
		t.Parallel()
		vp := NewVersionPool(context.Background(), &fakePluginFetcher{}, &fakeProviderRegistry{},
			WithVersionPoolDisableExternal(true))

		_, acquired, err := vp.ensureOne(context.Background(), providerDep("plugin", "1.0.0"), true)
		assert.False(t, acquired)
		require.ErrorIs(t, err, ErrExternalDisabled)
	})

	t.Run("plugin not in allowlist is rejected", func(t *testing.T) {
		t.Parallel()
		vp := NewVersionPool(context.Background(), &fakePluginFetcher{}, &fakeProviderRegistry{},
			WithVersionPoolAllowedPlugins(map[string]catalog.PluginPolicy{
				"official": {Plugins: []string{"other"}},
			}))

		_, acquired, err := vp.ensureOne(context.Background(), providerDep("plugin", "1.0.0"), true)
		assert.False(t, acquired)
		require.ErrorIs(t, err, ErrPluginNotAllowed)
	})

	t.Run("unparseable version string errors", func(t *testing.T) {
		t.Parallel()
		vp := NewVersionPool(context.Background(), &fakePluginFetcher{}, &fakeProviderRegistry{})

		_, acquired, err := vp.ensureOne(context.Background(), providerDep("plugin", "not@a@version"), true)
		assert.False(t, acquired)
		require.Error(t, err)
		assert.ErrorContains(t, err, "parsing version")
	})

	t.Run("exact pin dispatches to the version path", func(t *testing.T) {
		t.Parallel()
		ff := &fakePluginFetcher{}
		vp := NewVersionPool(context.Background(), ff, &fakeProviderRegistry{})
		dep := providerDep("plugin", "1.2.3")
		entry := seedEntry(vp, id, "1.2.3", dep)

		_, acquired, err := vp.ensureOne(context.Background(), dep, true)
		require.NoError(t, err)
		assert.True(t, acquired)
		assert.Equal(t, int32(1), atomic.LoadInt32(&entry.refCount))
		assert.Equal(t, int32(0), ff.callCount(), "an exact pin resolved from the index must not fetch")
	})

	t.Run("constraint dispatches to the constraint path", func(t *testing.T) {
		t.Parallel()
		ff := &fakePluginFetcher{}
		vp := NewVersionPool(context.Background(), ff, &fakeProviderRegistry{})
		dep := providerDep("plugin", "^1.0.0")
		entry := seedEntry(vp, id, "1.4.0", dep)

		_, acquired, err := vp.ensureOne(context.Background(), dep, true)
		require.NoError(t, err)
		assert.True(t, acquired)
		assert.Equal(t, int32(1), atomic.LoadInt32(&entry.refCount))
		assert.Equal(t, int32(0), ff.callCount(), "a constraint satisfied by the index must not fetch")
	})

	t.Run("latest sentinel dispatches to the latest path", func(t *testing.T) {
		t.Parallel()
		ff := &fakePluginFetcher{resolveInfo: resolvedInfo("1.6.0")}
		vp := NewVersionPool(context.Background(), ff, &fakeProviderRegistry{})
		dep := providerDep("plugin", "latest")
		entry := seedEntry(vp, id, "1.6.0", dep)

		_, acquired, err := vp.ensureOne(context.Background(), dep, true)
		require.NoError(t, err)
		assert.True(t, acquired)
		assert.Equal(t, int32(1), atomic.LoadInt32(&entry.refCount))
		assert.Equal(t, int32(1), ff.resolveCallCount(), "latest must always resolve to a concrete version")
		assert.Equal(t, int32(0), ff.callCount(), "a resolved version already pooled must not fetch")
	})

	t.Run("empty version dispatches to the latest path", func(t *testing.T) {
		t.Parallel()
		ff := &fakePluginFetcher{resolveInfo: resolvedInfo("1.6.0")}
		vp := NewVersionPool(context.Background(), ff, &fakeProviderRegistry{})
		dep := providerDep("plugin", "")
		entry := seedEntry(vp, id, "1.6.0", dep)

		_, acquired, err := vp.ensureOne(context.Background(), dep, true)
		require.NoError(t, err)
		assert.True(t, acquired)
		assert.Equal(t, int32(1), atomic.LoadInt32(&entry.refCount))
		assert.Equal(t, int32(1), ff.resolveCallCount(), "an empty version is the latest sentinel and must resolve")
	})

	t.Run("empty catalog fails fast without resolving or fetching", func(t *testing.T) {
		t.Parallel()
		// The pool is a dumb consumer of pre-resolved deps: an unqualified short
		// name (empty catalog) must be bound via ResolveDeps at the boundary
		// before reaching ensureOne. Reaching the pool unresolved is a caller
		// contract violation reported as ErrUnresolvedDependency.
		ff := &fakePluginFetcher{}
		vp := NewVersionPool(context.Background(), ff, &fakeProviderRegistry{})

		dep := solution.PluginDependency{Name: "plugin", Version: "latest", Kind: solution.PluginKindProvider}
		_, acquired, err := vp.ensureOne(context.Background(), dep, true)

		assert.False(t, acquired)
		require.Error(t, err)
		assert.ErrorIs(t, err, ErrUnresolvedDependency)
		assert.ErrorContains(t, err, `plugin "plugin"`)
		assert.Equal(t, int32(0), ff.resolveCallCount(), "the pool must not resolve catalogs itself")
		assert.Equal(t, int32(0), ff.callCount(), "an unresolved dep must not fetch")
	})
}

func TestVersionPool_releaseEntry(t *testing.T) {
	t.Parallel()

	dep := solution.PluginDependency{Name: "plugin", Catalog: "official"}

	t.Run("drops one reference without killing while others remain", func(t *testing.T) {
		t.Parallel()
		vp := NewVersionPool(context.Background(), nil, &fakeProviderRegistry{})
		fc := &fakePluginClient{}
		entry := &poolEntry{client: fc}
		atomic.StoreInt32(&entry.refCount, 2)

		vp.releaseEntry(entry)

		assert.Equal(t, int32(1), atomic.LoadInt32(&entry.refCount), "one reference must remain")
		assert.Same(t, fc, entry.client, "a still-referenced client must not be cleared")
		assert.Equal(t, 0, fc.killCount(), "no pendingKill means no kill")
	})

	t.Run("last release without pendingKill leaves the client intact", func(t *testing.T) {
		t.Parallel()
		vp := NewVersionPool(context.Background(), nil, &fakeProviderRegistry{})
		fc := &fakePluginClient{}
		entry := &poolEntry{client: fc}
		atomic.StoreInt32(&entry.refCount, 1)

		vp.releaseEntry(entry)

		assert.Equal(t, int32(0), atomic.LoadInt32(&entry.refCount))
		assert.Same(t, fc, entry.client, "without pendingKill the entry keeps its client for reuse")
		assert.Equal(t, 0, fc.killCount())
	})

	t.Run("last release with pendingKill kills and clears the client", func(t *testing.T) {
		t.Parallel()
		vp := NewVersionPool(context.Background(), nil, &fakeProviderRegistry{})
		fc := &fakePluginClient{}
		entry := &poolEntry{client: fc, pendingKill: true}
		atomic.StoreInt32(&entry.refCount, 1)

		vp.releaseEntry(entry)

		assert.Equal(t, int32(0), atomic.LoadInt32(&entry.refCount))
		assert.Nil(t, entry.client, "a deferred kill must clear the client")
		assert.False(t, entry.pendingKill, "pendingKill must be consumed")
		assert.Equal(t, 1, fc.killCount(), "the deferred client must be killed exactly once")
	})

	t.Run("release symmetrically undoes an acquire", func(t *testing.T) {
		t.Parallel()
		id := identity.NewPluginIdentity(dep.Name, dep.Catalog)
		vp := NewVersionPool(context.Background(), &fakePluginFetcher{}, &fakeProviderRegistry{})
		entry := seedEntry(vp, id, "1.2.3", dep)

		acquiredEntry, acquired, err := vp.ensureOneByVersion(context.Background(), dep,
			semver.MustParse("1.2.3"), true)
		require.NoError(t, err)
		require.True(t, acquired)
		require.Same(t, entry, acquiredEntry)
		assert.Equal(t, int32(1), atomic.LoadInt32(&entry.refCount))

		vp.releaseEntry(acquiredEntry)
		assert.Equal(t, int32(0), atomic.LoadInt32(&entry.refCount), "release must return to zero references")
	})
}

func TestVersionPool_Ensure(t *testing.T) {
	t.Parallel()

	id := identity.NewPluginIdentity("plugin", "official")
	provDep := solution.PluginDependency{Name: "plugin", Catalog: "official", Version: "1.2.3", Kind: solution.PluginKindProvider}

	t.Run("loads provider deps without taking references", func(t *testing.T) {
		t.Parallel()
		vp := NewVersionPool(context.Background(), &fakePluginFetcher{}, &fakeProviderRegistry{})
		entry := seedEntry(vp, id, "1.2.3", provDep)

		err := vp.Ensure(context.Background(), []solution.PluginDependency{provDep})

		require.NoError(t, err)
		assert.Equal(t, int32(0), atomic.LoadInt32(&entry.refCount), "Ensure must not acquire")
	})

	t.Run("skips non-provider kinds", func(t *testing.T) {
		t.Parallel()
		ff := &fakePluginFetcher{}
		vp := NewVersionPool(context.Background(), ff, &fakeProviderRegistry{})
		other := solution.PluginDependency{Name: "other", Catalog: "official", Version: "1.0.0"}

		err := vp.Ensure(context.Background(), []solution.PluginDependency{other})

		require.NoError(t, err)
		assert.Equal(t, int32(0), ff.callCount(), "a non-provider dep must be skipped before any fetch")
	})

	t.Run("returns the first ensure error", func(t *testing.T) {
		t.Parallel()
		vp := NewVersionPool(context.Background(), &fakePluginFetcher{}, &fakeProviderRegistry{},
			WithVersionPoolDisableExternal(true))

		err := vp.Ensure(context.Background(), []solution.PluginDependency{provDep})

		require.ErrorIs(t, err, ErrExternalDisabled)
	})
}

func TestVersionPool_EnsureAndAcquire(t *testing.T) {
	t.Parallel()

	depA := solution.PluginDependency{Name: "a", Catalog: "official", Version: "1.0.0", Kind: solution.PluginKindProvider}
	depB := solution.PluginDependency{Name: "b", Catalog: "official", Version: "2.0.0", Kind: solution.PluginKindProvider}
	idA := identity.DependencyToPluginIdentity(depA)
	idB := identity.DependencyToPluginIdentity(depB)
	t.Run("acquires every provider and release drops them all", func(t *testing.T) {
		t.Parallel()
		vp := NewVersionPool(context.Background(), &fakePluginFetcher{}, &fakeProviderRegistry{})
		entryA := seedEntry(vp, idA, "1.0.0", depA)
		entryB := seedEntry(vp, idB, "2.0.0", depB)

		acq, err := vp.EnsureAndAcquire(context.Background(), []solution.PluginDependency{depA, depB})

		require.NoError(t, err)
		require.NotNil(t, acq)
		assert.Equal(t, int32(1), atomic.LoadInt32(&entryA.refCount))
		assert.Equal(t, int32(1), atomic.LoadInt32(&entryB.refCount))

		acq.Release()
		assert.Equal(t, int32(0), atomic.LoadInt32(&entryA.refCount), "release must drop a's reference")
		assert.Equal(t, int32(0), atomic.LoadInt32(&entryB.refCount), "release must drop b's reference")

		acq.Release()
		assert.Equal(t, int32(0), atomic.LoadInt32(&entryA.refCount), "a second release must not double-decrement")
		assert.Equal(t, int32(0), atomic.LoadInt32(&entryB.refCount), "a second release must not double-decrement")
	})

	t.Run("a failure releases references already acquired", func(t *testing.T) {
		t.Parallel()
		// a is ready and gets acquired; b is disabled-by-kind? No -- use a
		// missing fetcher for b so its ensure fails after a is acquired.
		vp := NewVersionPool(context.Background(), nil, &fakeProviderRegistry{})
		entryA := seedEntry(vp, idA, "1.0.0", depA)
		// depB is not seeded and the pool has no fetcher, so ensureOne(b) fails.

		acq, err := vp.EnsureAndAcquire(context.Background(), []solution.PluginDependency{depA, depB})

		require.Error(t, err)
		assert.Nil(t, acq, "no acquisition is returned on failure")
		assert.Equal(t, int32(0), atomic.LoadInt32(&entryA.refCount),
			"the reference taken on a must be released when b fails")
	})

	t.Run("skips non-provider kinds", func(t *testing.T) {
		t.Parallel()
		ff := &fakePluginFetcher{}
		vp := NewVersionPool(context.Background(), ff, &fakeProviderRegistry{})
		other := solution.PluginDependency{Name: "other", Catalog: "official", Version: "1.0.0"}

		acq, err := vp.EnsureAndAcquire(context.Background(), []solution.PluginDependency{other})

		require.NoError(t, err)
		require.NotNil(t, acq)
		assert.Equal(t, []solution.PluginDependency{other}, acq.Deps, "non-provider deps pass through unchanged")
		assert.Equal(t, int32(0), ff.callCount(), "a non-provider dep must be skipped before any fetch")
		assert.NotPanics(t, acq.Release, "releasing an empty acquire set is a no-op")
	})
}

func TestVersionPool_EnsureAndAcquire_PinsDepsIndexAligned(t *testing.T) {
	t.Parallel()

	artifact := func(alias, version string) solution.PluginDependency {
		return solution.PluginDependency{
			Name:    alias,
			Kind:    solution.PluginKindProvider,
			Catalog: "official",
			Version: version,
			Source:  &solution.PluginSource{Artifact: "echo"},
		}
	}
	v1 := artifact("echo", "1.4.0")
	id := identity.DependencyToPluginIdentity(v1)

	ff := &fakePluginFetcher{resolveInfo: catalog.ArtifactInfo{
		Reference: catalog.Reference{Kind: catalog.ArtifactKindProvider, Name: "echo", Version: semver.MustParse("2.1.0")},
		Catalog:   "official",
	}}
	vp := NewVersionPool(context.Background(), ff, &fakeProviderRegistry{})
	entryV1 := seedEntry(vp, id, "1.4.0", v1)
	entryV2 := seedEntry(vp, id, "2.1.0", artifact("echo", "2.1.0"))

	authDep := solution.PluginDependency{Name: "auth", Kind: solution.PluginKindAuthHandler, Version: "^1.0.0"}
	deps := []solution.PluginDependency{
		artifact("echo-v1", "^1.0.0"), // range -> 1.4.0
		authDep,                       // non-provider passes through
		artifact("echo-v2", "^2.0.0"), // same artifact, other alias -> 2.1.0
		artifact("echo-latest", "latest"),
		artifact("echo-exact", "1.4.0"),
	}
	original := slices.Clone(deps)

	acq, err := vp.EnsureAndAcquire(context.Background(), deps)
	require.NoError(t, err)
	t.Cleanup(acq.Release)

	assert.Equal(t, original, deps, "the caller's deps must not be mutated")
	require.Len(t, acq.Deps, len(deps))
	for i := range deps {
		assert.Equal(t, deps[i].LocalName(), acq.Deps[i].LocalName(), "index %d must stay aligned", i)
	}
	assert.Equal(t, "1.4.0", acq.Deps[0].Version)
	assert.Equal(t, authDep, acq.Deps[1])
	assert.Equal(t, "2.1.0", acq.Deps[2].Version)
	assert.Equal(t, "2.1.0", acq.Deps[3].Version)
	assert.Equal(t, "1.4.0", acq.Deps[4].Version)

	assert.Equal(t, int32(2), atomic.LoadInt32(&entryV1.refCount))
	assert.Equal(t, int32(2), atomic.LoadInt32(&entryV2.refCount))
	acq.Release()
	assert.Equal(t, int32(0), atomic.LoadInt32(&entryV1.refCount))
	assert.Equal(t, int32(0), atomic.LoadInt32(&entryV2.refCount))
}

func TestWithVersionPoolClientSpawner(t *testing.T) {
	t.Parallel()

	t.Run("spawns through the injected client and registers its providers", func(t *testing.T) {
		t.Parallel()
		dep := solution.PluginDependency{Name: "echo", Catalog: "official", Version: "1.0.0", Kind: solution.PluginKindProvider}
		ff := &fakePluginFetcher{results: []FetchResult{{Version: "1.0.0", Path: "/fake/echo"}}}
		reg := provider.NewCompositeRegistry()
		var spawnedPath string
		vp := NewVersionPool(context.Background(), ff, reg,
			WithVersionPoolClientSpawner(func(path string, _ ...ClientOption) (*Client, error) {
				spawnedPath = path
				return NewClientFromPlugin(&stubPoolProviderPlugin{name: "echo", version: "1.0.0"}, "echo"), nil
			}))
		t.Cleanup(vp.Shutdown)

		acq, err := vp.EnsureAndAcquire(context.Background(), []solution.PluginDependency{dep})
		require.NoError(t, err)
		t.Cleanup(acq.Release)

		assert.Equal(t, "/fake/echo", spawnedPath)
		assert.True(t, reg.HasExternal("echo",
			provider.WithCatalogName("official"),
			provider.WithRegistrationVersion(semver.MustParse("1.0.0"))))
	})

	t.Run("nil restores the default client factory", func(t *testing.T) {
		t.Parallel()
		vp := NewVersionPool(context.Background(), nil, &fakeProviderRegistry{}, WithVersionPoolClientSpawner(nil))
		assert.NotNil(t, vp.opts.newClient)
	})
}

func TestVersionPool_Adopt(t *testing.T) {
	t.Parallel()

	dep := solution.PluginDependency{Name: "plugin", Catalog: "official", Version: "1.2.3", Kind: solution.PluginKindProvider}
	id := identity.DependencyToPluginIdentity(dep)
	t.Run("indexes a ready entry resolvable by its exact version", func(t *testing.T) {
		t.Parallel()
		fixed := time.Date(2026, time.July, 16, 12, 0, 0, 0, time.UTC)
		vp := NewVersionPool(context.Background(), nil, &fakeProviderRegistry{}, clockAt(fixed))
		client := &Client{name: "plugin", path: "/fake/plugin"}
		v := semver.MustParse("1.2.3")

		vp.Adopt(id, v, client, dep, []string{"exec", "git"})

		entry := vp.GetByVersion(id, v)
		require.NotNil(t, entry, "an adopted version must be indexed and stored")
		assert.Equal(t, entryReady, entry.state, "an adopted entry is immediately ready")
		assert.Same(t, client, entry.client, "the adopted client is retained on the entry")
		assert.Same(t, v, entry.version, "the resolved version is recorded on the entry")
		assert.Equal(t, dep, entry.dep)
		assert.Equal(t, []string{"exec", "git"}, entry.registeredProviders)
		assert.Equal(t, fixed, entry.lastUsed, "lastUsed is stamped from the pool clock")

		// The ready channel must already be closed so waiters never block.
		select {
		case <-entry.ready:
		default:
			t.Fatal("an adopted entry's ready channel must be closed")
		}
	})

	t.Run("closed pool does not index the plugin", func(t *testing.T) {
		t.Parallel()
		vp := NewVersionPool(context.Background(), nil, &fakeProviderRegistry{})
		vp.closed.Store(true)
		v := semver.MustParse("1.2.3")

		vp.Adopt(id, v, &Client{name: "plugin", path: "/fake/plugin"}, dep, nil)

		assert.Nil(t, vp.GetByVersion(id, v), "a closed pool must not adopt")
		assert.False(t, vp.index.Has(id), "a closed pool must leave the index untouched")
	})

	t.Run("an adopted plugin is a cache hit that never fetches", func(t *testing.T) {
		t.Parallel()
		ff := &fakePluginFetcher{}
		vp := NewVersionPool(context.Background(), ff, &fakeProviderRegistry{})
		v := semver.MustParse("1.2.3")
		vp.Adopt(id, v, &Client{name: "plugin", path: "/fake/plugin"}, dep, nil)

		entry, acquired, err := vp.ensureOneByVersion(context.Background(), dep, v, true)
		require.NoError(t, err)
		assert.True(t, acquired)
		require.NotNil(t, entry)
		assert.Equal(t, int32(1), atomic.LoadInt32(&entry.refCount))
		assert.Equal(t, int32(0), ff.callCount(), "an adopted plugin must satisfy ensure without fetching")
	})

	t.Run("multiple versions of one identity coexist", func(t *testing.T) {
		t.Parallel()
		vp := NewVersionPool(context.Background(), nil, &fakeProviderRegistry{})
		c100 := &Client{name: "plugin", path: "/fake/v1"}
		c200 := &Client{name: "plugin", path: "/fake/v2"}
		depV1 := solution.PluginDependency{Name: "plugin", Catalog: "official", Version: "1.0.0", Kind: solution.PluginKindProvider}
		depV2 := solution.PluginDependency{Name: "plugin", Catalog: "official", Version: "2.0.0", Kind: solution.PluginKindProvider}

		vp.Adopt(id, semver.MustParse("1.0.0"), c100, depV1, nil)
		vp.Adopt(id, semver.MustParse("2.0.0"), c200, depV2, nil)

		assert.Same(t, c100, vp.GetByVersion(id, semver.MustParse("1.0.0")).client)
		assert.Same(t, c200, vp.GetByVersion(id, semver.MustParse("2.0.0")).client)
		// A range constraint resolves to the highest adopted version.
		assert.Same(t, c200, vp.GetByConstraint(id, mustConstraintT(t, ">=1.0.0")).client,
			"the highest adopted version must satisfy an open range constraint")
	})

	t.Run("identities are isolated by catalog", func(t *testing.T) {
		t.Parallel()
		vp := NewVersionPool(context.Background(), nil, &fakeProviderRegistry{})
		v := semver.MustParse("1.2.3")
		vp.Adopt(id, v, &Client{name: "plugin", path: "/fake/plugin"}, dep, nil)

		other := identity.NewPluginIdentity("plugin", "other")
		assert.Nil(t, vp.GetByVersion(other, v), "a different catalog must not resolve an adopted entry")
	})
}

func TestVersionPool_ClientOptions(t *testing.T) {
	t.Parallel()

	dep := solution.PluginDependency{Name: "plugin", Catalog: "official", Version: "1.2.3", Kind: solution.PluginKindProvider}
	id := identity.DependencyToPluginIdentity(dep)
	v := semver.MustParse("1.2.3")

	// applyClientOpts folds a slice of ClientOption into a clientOptions struct
	// so tests can assert the resolved flags the spawner would pass to NewClient.
	applyClientOpts := func(opts []ClientOption) clientOptions {
		var co clientOptions
		for _, o := range opts {
			o(&co)
		}
		return co
	}

	// spawnDep drives ensureOneByVersion to spawn a plugin, capturing the exact
	// ClientOption slice handed to the newClient seam.
	spawnDep := func(t *testing.T, vp *VersionPool) []ClientOption {
		t.Helper()
		var captured []ClientOption
		vp.opts.newClient = func(_ string, opts ...ClientOption) (pluginClient, error) {
			captured = opts
			return &fakePluginClient{}, nil
		}
		vp.fetcher = &fakePluginFetcher{results: []FetchResult{{Version: "1.2.3", Path: "/fake/plugin"}}}
		_, _, err := vp.ensureOneByVersion(context.Background(), dep, v, false)
		require.NoError(t, err)
		require.NotNil(t, vp.GetByVersion(id, v), "the spawned entry must be indexed")
		return captured
	}

	t.Run("WithVersionPoolClientOptions accumulates opts", func(t *testing.T) {
		t.Parallel()
		vp := NewVersionPool(context.Background(), nil, &fakeProviderRegistry{},
			WithVersionPoolClientOptions(WithGRPCMaxMessageSize(1024)),
			WithVersionPoolClientOptions(WithDebugLogging()))
		assert.Len(t, vp.opts.clientOpts, 2, "options from multiple calls must accumulate")
	})

	t.Run("sanitizeEnv defaults to true", func(t *testing.T) {
		t.Parallel()
		vp := NewVersionPool(context.Background(), nil, &fakeProviderRegistry{})
		assert.True(t, vp.opts.sanitizeEnv, "the pool must sanitize the environment by default")
	})

	t.Run("WithVersionPoolSanitizeEnv can disable sanitization", func(t *testing.T) {
		t.Parallel()
		vp := NewVersionPool(context.Background(), nil, &fakeProviderRegistry{},
			WithVersionPoolSanitizeEnv(false))
		assert.False(t, vp.opts.sanitizeEnv)
	})

	t.Run("spawn forwards sanitize plus extra opts to the client", func(t *testing.T) {
		t.Parallel()
		vp := NewVersionPool(context.Background(), nil, &fakeProviderRegistry{},
			WithVersionPoolClientOptions(WithGRPCMaxMessageSize(4096)))

		captured := spawnDep(t, vp)

		co := applyClientOpts(captured)
		assert.True(t, co.sanitizeEnv, "the default sanitized env must reach the client")
		assert.Equal(t, 4096, co.grpcMaxMessageSize, "extra client options must reach the client")
	})

	t.Run("spawn omits sanitize when disabled", func(t *testing.T) {
		t.Parallel()
		vp := NewVersionPool(context.Background(), nil, &fakeProviderRegistry{},
			WithVersionPoolSanitizeEnv(false),
			WithVersionPoolClientOptions(WithDebugLogging()))

		captured := spawnDep(t, vp)

		co := applyClientOpts(captured)
		assert.False(t, co.sanitizeEnv, "a disabled sanitize must not reach the client")
		assert.True(t, co.debugLog, "extra client options must still reach the client")
	})
}

func TestVersionPool_Capacity(t *testing.T) {
	t.Parallel()

	id := identity.NewPluginIdentity("plugin", "official")

	t.Run("a full pool rejects a new version with ErrPoolFull", func(t *testing.T) {
		t.Parallel()
		ff := &fakePluginFetcher{}
		vp := NewVersionPool(context.Background(), ff, &fakeProviderRegistry{},
			WithVersionPoolMaxPlugins(1))
		// Fill the single slot with an adopted plugin.
		vp.Adopt(id, semver.MustParse("1.0.0"), &Client{name: "plugin", path: "/fake"},
			providerDep("plugin", "1.0.0"), nil)

		_, acquired, err := vp.ensureOneByVersion(context.Background(), providerDep("plugin", "2.0.0"),
			semver.MustParse("2.0.0"), true)

		assert.False(t, acquired)
		require.ErrorIs(t, err, ErrPoolFull)
		assert.Equal(t, int32(0), ff.callCount(), "a full pool must reject before fetching")
	})

	t.Run("a cache hit is never rejected by capacity", func(t *testing.T) {
		t.Parallel()
		vp := NewVersionPool(context.Background(), &fakePluginFetcher{}, &fakeProviderRegistry{},
			WithVersionPoolMaxPlugins(1))
		dep := providerDep("plugin", "1.0.0")
		entry := seedEntry(vp, id, "1.0.0", dep)

		// The pool is at capacity, but the requested version is already loaded,
		// so the existing entry must be returned rather than rejected.
		got, acquired, err := vp.ensureOneByVersion(context.Background(), dep, semver.MustParse("1.0.0"), true)
		require.NoError(t, err)
		assert.True(t, acquired)
		assert.Same(t, entry, got)
	})

	t.Run("the constraint path rejects before fetching when full", func(t *testing.T) {
		t.Parallel()
		ff := &fakePluginFetcher{results: []FetchResult{{Version: "3.0.0", Path: "/fake"}}}
		vp := NewVersionPool(context.Background(), ff, &fakeProviderRegistry{},
			WithVersionPoolMaxPlugins(1))
		vp.Adopt(id, semver.MustParse("1.0.0"), &Client{name: "plugin", path: "/fake"},
			providerDep("plugin", "1.0.0"), nil)

		_, acquired, err := vp.ensureOneByConstraint(context.Background(), providerDep("plugin", "^3.0.0"),
			mustConstraintT(t, "^3.0.0"), true)

		assert.False(t, acquired)
		require.ErrorIs(t, err, ErrPoolFull)
		assert.Equal(t, int32(0), ff.callCount(), "a full pool must reject the constraint path before fetching")
	})

	t.Run("zero maxPlugins means unbounded", func(t *testing.T) {
		t.Parallel()
		vp := NewVersionPool(context.Background(), &fakePluginFetcher{}, &fakeProviderRegistry{})
		for i := 0; i < 5; i++ {
			v := semver.MustParse(fmt.Sprintf("%d.0.0", i+1))
			vp.Adopt(id, v, &Client{name: "plugin", path: "/fake"},
				providerDep("plugin", v.String()), nil)
		}
		assert.NoError(t, vp.checkCapacity(providerDep("plugin", "9.0.0")),
			"an unbounded pool must never report ErrPoolFull")
	})
}

func TestVersionPool_evict(t *testing.T) {
	t.Parallel()

	id := identity.NewPluginIdentity("plugin", "official")
	fixed := time.Date(2026, time.July, 16, 12, 0, 0, 0, time.UTC)

	t.Run("removes an idle unreferenced entry and kills its client", func(t *testing.T) {
		t.Parallel()
		reg := &fakeProviderRegistry{}
		vp := NewVersionPool(context.Background(), nil, reg,
			WithVersionPoolIdleTimeout(time.Minute), clockAt(fixed))
		fc := &fakePluginClient{}
		// lastUsed is two minutes in the past, exceeding the one-minute timeout.
		seedEntry(vp, id, "1.0.0", providerDep("plugin", "1.0.0"),
			withLastUsed(fixed.Add(-2*time.Minute)), withClient(fc))

		vp.evict()

		assert.Nil(t, vp.GetByVersion(id, semver.MustParse("1.0.0")), "an idle entry must be removed")
		assert.Equal(t, 1, fc.killCount(), "an evicted entry's client must be killed")
		assert.Equal(t, 1, vp.evicted, "the eviction counter must increment")
	})

	t.Run("keeps a recently used entry", func(t *testing.T) {
		t.Parallel()
		vp := NewVersionPool(context.Background(), nil, &fakeProviderRegistry{},
			WithVersionPoolIdleTimeout(time.Minute), clockAt(fixed))
		fc := &fakePluginClient{}
		// lastUsed is only 30s in the past, within the one-minute timeout.
		seedEntry(vp, id, "1.0.0", providerDep("plugin", "1.0.0"),
			withLastUsed(fixed.Add(-30*time.Second)), withClient(fc))

		vp.evict()

		assert.NotNil(t, vp.GetByVersion(id, semver.MustParse("1.0.0")), "a fresh entry must survive")
		assert.Equal(t, 0, fc.killCount())
		assert.Equal(t, 0, vp.evicted)
	})

	t.Run("keeps an idle but referenced entry", func(t *testing.T) {
		t.Parallel()
		vp := NewVersionPool(context.Background(), nil, &fakeProviderRegistry{},
			WithVersionPoolIdleTimeout(time.Minute), clockAt(fixed))
		fc := &fakePluginClient{}
		entry := seedEntry(vp, id, "1.0.0", providerDep("plugin", "1.0.0"),
			withLastUsed(fixed.Add(-2*time.Minute)), withClient(fc))
		atomic.StoreInt32(&entry.refCount, 1)

		vp.evict()

		assert.NotNil(t, vp.GetByVersion(id, semver.MustParse("1.0.0")),
			"a referenced entry must not be evicted even when idle")
		assert.Equal(t, 0, fc.killCount(), "a referenced client must not be killed")
	})

	t.Run("removes a dead unreferenced entry", func(t *testing.T) {
		t.Parallel()
		vp := NewVersionPool(context.Background(), nil, &fakeProviderRegistry{},
			WithVersionPoolIdleTimeout(time.Minute), clockAt(fixed))
		fc := &fakePluginClient{}
		// A dead entry is evicted regardless of lastUsed.
		seedEntry(vp, id, "1.0.0", providerDep("plugin", "1.0.0"),
			withState(entryDead), withLastUsed(fixed), withClient(fc))

		vp.evict()

		assert.Nil(t, vp.GetByVersion(id, semver.MustParse("1.0.0")), "a dead entry must be removed")
		assert.Equal(t, 1, fc.killCount())
	})

	t.Run("evicts only the stale versions of one identity", func(t *testing.T) {
		t.Parallel()
		vp := NewVersionPool(context.Background(), nil, &fakeProviderRegistry{},
			WithVersionPoolIdleTimeout(time.Minute), clockAt(fixed))
		stale := &fakePluginClient{}
		fresh := &fakePluginClient{}
		seedEntry(vp, id, "1.0.0", providerDep("plugin", "1.0.0"),
			withLastUsed(fixed.Add(-2*time.Minute)), withClient(stale))
		seedEntry(vp, id, "2.0.0", providerDep("plugin", "2.0.0"),
			withLastUsed(fixed), withClient(fresh))

		vp.evict()

		assert.Nil(t, vp.GetByVersion(id, semver.MustParse("1.0.0")), "the stale version must be evicted")
		assert.NotNil(t, vp.GetByVersion(id, semver.MustParse("2.0.0")), "the fresh version must remain")
		assert.Equal(t, 1, stale.killCount())
		assert.Equal(t, 0, fresh.killCount())
	})

	t.Run("no idle timeout means no idle eviction", func(t *testing.T) {
		t.Parallel()
		// idleTimeout == 0 disables idle eviction; only dead entries are removed.
		vp := NewVersionPool(context.Background(), nil, &fakeProviderRegistry{}, clockAt(fixed))
		fc := &fakePluginClient{}
		seedEntry(vp, id, "1.0.0", providerDep("plugin", "1.0.0"),
			withLastUsed(fixed.Add(-24*time.Hour)), withClient(fc))

		vp.evict()

		assert.NotNil(t, vp.GetByVersion(id, semver.MustParse("1.0.0")),
			"with idleTimeout==0 a ready entry must never be evicted for age")
		assert.Equal(t, 0, fc.killCount())
	})

	t.Run("pinned Adopt entries survive idle eviction while unpinned entries evict", func(t *testing.T) {
		t.Parallel()
		reg := &fakeProviderRegistry{}
		vp := NewVersionPool(context.Background(), nil, reg,
			WithVersionPoolIdleTimeout(time.Minute), clockAt(fixed.Add(-10*time.Minute)))

		adoptedID := identity.NewPluginIdentity("git", "official")
		vp.Adopt(adoptedID, semver.MustParse("1.0.0"), &Client{name: "git", path: "/fake/git"},
			providerDep("git", "1.0.0"), []string{"git"})

		unpinnedClient := &fakePluginClient{}
		seedEntry(vp, id, "1.0.0", providerDep("plugin", "1.0.0"),
			withLastUsed(fixed.Add(-10*time.Minute)), withClient(unpinnedClient))

		// Advance clock past idleTimeout.
		vp.opts.clock = func() time.Time { return fixed }
		vp.evict()

		assert.NotNil(t, vp.GetByVersion(adoptedID, semver.MustParse("1.0.0")),
			"startup-preloaded Adopt entry must be pinned against idle eviction")
		assert.Nil(t, vp.GetByVersion(id, semver.MustParse("1.0.0")),
			"unpinned idle entry must still be evicted")
		assert.Equal(t, 1, unpinnedClient.killCount())
		assert.Equal(t, 1, vp.evicted)

		// Shutdown still tears down and unregisters pinned entries cleanly.
		vp.Shutdown()
		assert.Nil(t, vp.GetByVersion(adoptedID, semver.MustParse("1.0.0")))
		assert.Contains(t, reg.unregisteredNames(), "git")
	})
}

func TestVersionPool_DeniedPluginsAndAdoptedExternalBypass(t *testing.T) {
	t.Parallel()

	execID := identity.NewPluginIdentity("exec", "official")
	hclID := identity.NewPluginIdentity("hcl", "official")

	t.Run("denied plugin is rejected with ErrPluginDenied even when adopted or AllowExternal is true", func(t *testing.T) {
		t.Parallel()
		denyPol, err := BuildDenyPolicy(nil, nil) // default ["exec"]
		require.NoError(t, err)

		vp := NewVersionPool(context.Background(), &fakePluginFetcher{}, &fakeProviderRegistry{},
			WithVersionPoolDeniedPlugins(denyPol))
		t.Cleanup(vp.Shutdown)

		vp.Adopt(execID, semver.MustParse("1.0.0"), &Client{name: "exec", path: "/fake/exec"},
			providerDep("exec", "1.0.0"), []string{"exec"})

		_, err = vp.EnsureAndAcquire(context.Background(), []solution.PluginDependency{
			providerDep("exec", "1.0.0"),
		})
		require.ErrorIs(t, err, ErrPluginDenied)
		assert.Equal(t, 403, PoolErrorHTTPStatus(err))
	})

	t.Run("non-denied adopted plugin succeeds when external plugins are disabled", func(t *testing.T) {
		t.Parallel()
		denyPol, err := BuildDenyPolicy(nil, nil)
		require.NoError(t, err)
		ff := &fakePluginFetcher{}

		vp := NewVersionPool(context.Background(), ff, &fakeProviderRegistry{},
			WithVersionPoolDisableExternal(true),
			WithVersionPoolDeniedPlugins(denyPol))
		t.Cleanup(vp.Shutdown)

		vp.Adopt(hclID, semver.MustParse("1.2.0"), &Client{name: "hcl", path: "/fake/hcl"},
			providerDep("hcl", "1.2.0"), []string{"hcl"})

		for _, ver := range []string{"1.2.0", "^1.0.0", "latest", ""} {
			acq, aErr := vp.EnsureAndAcquire(context.Background(), []solution.PluginDependency{
				{Name: "hcl", Catalog: "official", Kind: solution.PluginKindProvider, Version: ver},
			})
			require.NoErrorf(t, aErr, "adopted plugin must be usable for version=%q", ver)
			assert.Equalf(t, "1.2.0", acq.Deps[0].Version, "version=%q must pin to the adopted version", ver)
			acq.Release()
		}
		assert.Equal(t, int32(0), ff.callCount(), "adopted plugin must not trigger catalog fetches")

		// Un-adopted external plugin is still rejected with ErrExternalDisabled.
		_, err = vp.EnsureAndAcquire(context.Background(), []solution.PluginDependency{
			{Name: "other", Catalog: "official", Kind: solution.PluginKindProvider, Version: "1.0.0"},
		})
		require.ErrorIs(t, err, ErrExternalDisabled)
	})
}

func TestVersionPool_evictionLoop(t *testing.T) {
	t.Parallel()

	t.Run("exits when the context is cancelled", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(context.Background())
		// idleTimeout==0 keeps NewVersionPool from auto-starting a loop, so this
		// test owns the single loop it starts.
		vp := NewVersionPool(ctx, nil, &fakeProviderRegistry{})
		vp.opts.idleTimeout = time.Hour // valid ticker interval for the manual loop

		done := make(chan struct{})
		go func() { vp.evictionLoop(); close(done) }()

		cancel()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("evictionLoop did not exit on context cancel")
		}
	})

	t.Run("exits when the stop channel is closed", func(t *testing.T) {
		t.Parallel()
		vp := NewVersionPool(context.Background(), nil, &fakeProviderRegistry{})
		vp.opts.idleTimeout = time.Hour

		done := make(chan struct{})
		go func() { vp.evictionLoop(); close(done) }()

		close(vp.stop)
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatal("evictionLoop did not exit when stop was closed")
		}
	})
}

func TestVersionPool_Stats(t *testing.T) {
	t.Parallel()

	id := identity.NewPluginIdentity("plugin", "official")

	t.Run("an empty pool reports zeroes", func(t *testing.T) {
		t.Parallel()
		vp := NewVersionPool(context.Background(), nil, &fakeProviderRegistry{})
		assert.Equal(t, PoolStats{}, vp.Stats())
	})

	t.Run("classifies every entry state", func(t *testing.T) {
		t.Parallel()
		vp := NewVersionPool(context.Background(), nil, &fakeProviderRegistry{})
		seedEntry(vp, id, "1.0.0", providerDep("plugin", "1.0.0"), withState(entryStarting)) // Active (spawn in progress)
		seedEntry(vp, id, "2.0.0", providerDep("plugin", "2.0.0"), withRefs(1))              // Active (referenced)
		seedEntry(vp, id, "3.0.0", providerDep("plugin", "3.0.0"))                           // Idle (unreferenced)
		seedEntry(vp, id, "4.0.0", providerDep("plugin", "4.0.0"), withState(entryDead))     // Dead

		stats := vp.Stats()

		assert.Equal(t, 2, stats.Active, "starting and referenced-ready entries are active")
		assert.Equal(t, 1, stats.Idle, "an unreferenced ready entry is idle")
		assert.Equal(t, 1, stats.Dead)
		assert.Equal(t, 4, stats.Total)
		assert.Equal(t, 0, stats.Evicted)
	})

	t.Run("reflects the cumulative eviction counter", func(t *testing.T) {
		t.Parallel()
		fixed := time.Date(2026, time.July, 16, 12, 0, 0, 0, time.UTC)
		vp := NewVersionPool(context.Background(), nil, &fakeProviderRegistry{},
			WithVersionPoolIdleTimeout(time.Minute), clockAt(fixed))
		// An idle-beyond-timeout entry that evict will reap.
		seedEntry(vp, id, "1.0.0", providerDep("plugin", "1.0.0"),
			withLastUsed(fixed.Add(-2*time.Minute)))

		vp.evict()

		stats := vp.Stats()
		assert.Equal(t, 0, stats.Total, "the evicted entry must be gone")
		assert.Equal(t, 1, stats.Evicted, "Stats must surface the eviction count")
	})
}

func TestVersionPool_Shutdown(t *testing.T) {
	t.Parallel()

	id := identity.NewPluginIdentity("plugin", "official")

	t.Run("kills every client and unregisters their providers", func(t *testing.T) {
		t.Parallel()
		reg := &fakeProviderRegistry{}
		vp := NewVersionPool(context.Background(), nil, reg)
		fc1 := &fakePluginClient{}
		fc2 := &fakePluginClient{}
		seedEntry(vp, id, "1.0.0", providerDep("plugin", "1.0.0"),
			withClient(fc1), withProviders([]string{"exec"}))
		seedEntry(vp, id, "2.0.0", providerDep("plugin", "2.0.0"),
			withClient(fc2), withProviders([]string{"git"}))

		vp.Shutdown()

		assert.Equal(t, 1, fc1.killCount(), "each client must be killed once")
		assert.Equal(t, 1, fc2.killCount())
		assert.ElementsMatch(t, []string{"exec", "git"}, reg.unregisteredNames(),
			"all registered providers must be unregistered")
	})

	t.Run("marks the pool closed and clears the store", func(t *testing.T) {
		t.Parallel()
		vp := NewVersionPool(context.Background(), nil, &fakeProviderRegistry{})
		seedEntry(vp, id, "1.0.0", providerDep("plugin", "1.0.0"), withClient(&fakePluginClient{}))

		vp.Shutdown()

		assert.True(t, vp.closed.Load(), "Shutdown must mark the pool closed")
		assert.Equal(t, 0, vp.store.Len(), "the store must be cleared")
		assert.Nil(t, vp.GetByVersion(id, semver.MustParse("1.0.0")), "no entry must remain resolvable")
	})

	t.Run("a closed pool rejects further loads", func(t *testing.T) {
		t.Parallel()
		vp := NewVersionPool(context.Background(), &fakePluginFetcher{}, &fakeProviderRegistry{})

		vp.Shutdown()

		_, acquired, err := vp.ensureOne(context.Background(), providerDep("plugin", "1.0.0"), true)
		assert.False(t, acquired)
		require.ErrorIs(t, err, ErrPoolClosed)
	})

	t.Run("is idempotent", func(t *testing.T) {
		t.Parallel()
		vp := NewVersionPool(context.Background(), nil, &fakeProviderRegistry{})
		fc := &fakePluginClient{}
		seedEntry(vp, id, "1.0.0", providerDep("plugin", "1.0.0"), withClient(fc))

		assert.NotPanics(t, func() {
			vp.Shutdown()
			vp.Shutdown()
		}, "a second Shutdown must not panic (stop is closed once)")
		assert.Equal(t, 1, fc.killCount(), "the client must be killed exactly once")
	})

	t.Run("cancels the pool context", func(t *testing.T) {
		t.Parallel()
		vp := NewVersionPool(context.Background(), nil, &fakeProviderRegistry{})

		vp.Shutdown()

		select {
		case <-vp.ctx.Done():
		default:
			t.Fatal("Shutdown must cancel the pool context")
		}
	})
}

func TestVersionPool_EnsureAndAcquire_PinnedV1AndUnpinnedV2Latest(t *testing.T) {
	t.Parallel()

	fixed := time.Date(2026, time.July, 16, 12, 0, 0, 0, time.UTC)
	v1 := semver.MustParse("1.0.0")
	v2 := semver.MustParse("2.0.0")

	fetcher := &fakePluginFetcher{
		resolveInfo: catalog.ArtifactInfo{
			Reference: catalog.Reference{
				Kind:    catalog.ArtifactKindProvider,
				Name:    "echo",
				Version: v2,
			},
			Catalog: "official",
		},
	}
	reg := &fakeProviderRegistry{}
	vp := NewVersionPool(
		context.Background(),
		fetcher,
		reg,
		WithVersionPoolIdleTimeout(5*time.Minute),
		clockAt(fixed),
	)
	t.Cleanup(vp.Shutdown)

	clientV2 := &fakePluginClient{providers: []string{"echo"}}

	depV1 := solution.PluginDependency{
		Name:    "echo",
		Kind:    solution.PluginKindProvider,
		Catalog: "official",
		Version: "1.0.0",
	}
	depV2 := solution.PluginDependency{
		Name:    "echo",
		Kind:    solution.PluginKindProvider,
		Catalog: "official",
		Version: "2.0.0",
	}

	id := identity.DependencyToPluginIdentity(depV1)
	vp.Adopt(id, v1, new(Client), depV1, []string{"echo"})
	seedEntry(vp, id, "2.0.0", depV2,
		withClient(clientV2),
		withProviders([]string{"echo"}),
		withLastUsed(fixed.Add(-10*time.Minute)),
	)

	// Requesting latest/empty version must acquire a reference on v2 (the
	// version the catalog resolves), NOT pinned v1, and pin the returned dep to
	// it so execution routes to the entry this request holds.
	acq, err := vp.EnsureAndAcquire(context.Background(), []solution.PluginDependency{
		{Name: "echo", Kind: solution.PluginKindProvider, Catalog: "official", Version: ""},
	})
	require.NoError(t, err)
	assert.Equal(t, "2.0.0", acq.Deps[0].Version)

	entryV1 := vp.GetByVersion(id, v1)
	entryV2 := vp.GetByVersion(id, v2)
	require.NotNil(t, entryV1)
	require.NotNil(t, entryV2)
	assert.Equal(t, int32(0), atomic.LoadInt32(&entryV1.refCount))
	assert.Equal(t, int32(1), atomic.LoadInt32(&entryV2.refCount))

	vp.evict()
	assert.Equal(t, 0, clientV2.killCount(), "acquired v2 entry must not be evicted while in use")

	acq.Release()
	assert.Equal(t, int32(0), atomic.LoadInt32(&entryV2.refCount))

	// After a catalog tag rollback, "latest" still reuses the highest
	// registered non-dead version (v2). The acquisition references v2 and pins
	// the dep to 2.0.0, so execution routes to exactly the entry it holds.
	fetcher.resolveInfo.Reference.Version = v1
	acqRollback, err := vp.EnsureAndAcquire(context.Background(), []solution.PluginDependency{
		{Name: "echo", Kind: solution.PluginKindProvider, Catalog: "official", Version: "latest"},
	})
	require.NoError(t, err)
	assert.Equal(t, "2.0.0", acqRollback.Deps[0].Version)
	assert.Equal(t, int32(0), atomic.LoadInt32(&entryV1.refCount))
	assert.Equal(t, int32(1), atomic.LoadInt32(&entryV2.refCount))

	vp.evict()
	assert.Equal(t, 0, clientV2.killCount(), "v2 must stay protected while acquired")

	acqRollback.Release()
	assert.Equal(t, int32(0), atomic.LoadInt32(&entryV2.refCount))
}

func TestVersionPool_EnsureAndAcquire_SkipsBuiltinProvider(t *testing.T) {
	t.Parallel()

	reg := &fakeProviderRegistry{}
	vp := NewVersionPool(context.Background(), nil, reg, WithVersionPoolIdleTimeout(0))
	t.Cleanup(vp.Shutdown)

	acq, err := vp.EnsureAndAcquire(context.Background(), []solution.PluginDependency{
		{Name: "sleep", Kind: solution.PluginKindProvider, Version: "latest"},
		{Name: "my-secret", Kind: solution.PluginKindProvider, Source: &solution.PluginSource{Artifact: "secret"}},
	})
	require.NoError(t, err)
	require.Len(t, acq.Deps, 2)
	assert.Zero(t, vp.Stats().Total)
	acq.Release()
}
