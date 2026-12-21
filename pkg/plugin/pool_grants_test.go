// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/Masterminds/semver/v3"
	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/plugin/identity"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/schemahelper"
	"github.com/oakwood-commons/scafctl/pkg/solution"
)

func TestSameGrants(t *testing.T) {
	t.Parallel()

	base := solution.PluginDependency{
		Name: "deploy", Kind: solution.PluginKindProvider,
		Env: []string{"B_*", "A"}, AuthHandlers: []string{"github", "entra"}, Secrets: []string{"npm-token"},
	}

	tests := map[string]struct {
		other solution.PluginDependency
		want  bool
	}{
		"identical": {other: base, want: true},
		"reordered and repeated entries are the same": {
			other: solution.PluginDependency{
				Env: []string{"A", "B_*", "A"}, AuthHandlers: []string{"entra", "github"}, Secrets: []string{"npm-token", "npm-token"},
			},
			want: true,
		},
		"a different name does not matter": {
			other: solution.PluginDependency{
				Name: "other", Env: base.Env, AuthHandlers: base.AuthHandlers, Secrets: base.Secrets,
			},
			want: true,
		},
		"an extra env grant": {
			other: solution.PluginDependency{Env: []string{"A", "B_*", "C"}, AuthHandlers: base.AuthHandlers, Secrets: base.Secrets},
		},
		"a missing handler": {
			other: solution.PluginDependency{Env: base.Env, AuthHandlers: []string{"github"}, Secrets: base.Secrets},
		},
		"a different secret": {
			other: solution.PluginDependency{Env: base.Env, AuthHandlers: base.AuthHandlers, Secrets: []string{"db-token"}},
		},
		"no grants at all": {other: solution.PluginDependency{}},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, sameGrants(base, tt.other))
			assert.Equal(t, tt.want, sameGrants(tt.other, base), "the comparison is symmetric")
		})
	}

	assert.True(t, sameGrants(solution.PluginDependency{}, solution.PluginDependency{Env: []string{}}), "nil and empty lists grant the same nothing")
}

func TestServesDep(t *testing.T) {
	t.Parallel()

	v := semver.MustParse("1.4.0")
	for name, tt := range map[string]struct {
		version string
		want    bool
	}{
		"latest":           {version: "latest", want: true},
		"empty":            {version: "", want: true},
		"exact match":      {version: "1.4.0", want: true},
		"exact mismatch":   {version: "1.3.0", want: false},
		"constraint match": {version: "^1.0.0", want: true},
		"constraint miss":  {version: "^2.0.0", want: false},
		"unparseable":      {version: "not a version", want: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, servesDep(v, solution.PluginDependency{Version: tt.version}))
		})
	}
	assert.True(t, servesDep(nil, solution.PluginDependency{Version: "1.0.0"}), "an entry with no version might serve")
}

func TestProviderSpawnOptions_DefaultDenyBeforeDeclarationGrants(t *testing.T) {
	t.Parallel()

	// Without the declaration's grants the spawn is default deny, even when the
	// pool's own options carry host deps with nil (unrestricted) lists.
	opts := providerSpawnOptions(true, nil)
	deps := EffectiveProviderHostDeps(&HostServiceDeps{}, opts...)
	require.NotNil(t, deps)
	assert.NotNil(t, deps.AllowedAuthHandlers)
	assert.Empty(t, deps.AllowedAuthHandlers)
	assert.NotNil(t, deps.AllowedSecretPatterns)
	assert.Empty(t, deps.AllowedSecretPatterns)
	assert.True(t, SanitizeEnvEnabled(opts...))

	// The declaration's grants, appended after, win.
	granted := append(slicesClone(opts), GrantClientOptions(solution.PluginDependency{
		Name: "deploy", Kind: solution.PluginKindProvider, AuthHandlers: []string{"github"},
	}, "")...)
	deps = EffectiveProviderHostDeps(&HostServiceDeps{}, granted...)
	assert.Equal(t, []string{"github"}, deps.AllowedAuthHandlers)

	// An unsanitized pool (MCP) still starts default deny.
	unsanitized := providerSpawnOptions(false, nil)
	assert.False(t, SanitizeEnvEnabled(unsanitized...))
	deps = EffectiveProviderHostDeps(&HostServiceDeps{}, unsanitized...)
	assert.NotNil(t, deps.AllowedAuthHandlers)
	assert.Empty(t, deps.AllowedAuthHandlers)
}

// grantPool is a Pool over a one-binary cache whose spawner records the client
// options every process is started with, without launching anything.
type grantPool struct {
	pool   *Pool
	reg    *provider.Registry
	spawns atomic.Int32

	mu   sync.Mutex
	opts [][]ClientOption
}

func newGrantPool(t *testing.T) *grantPool {
	t.Helper()

	cache := NewCache(t.TempDir())
	platform := CurrentPlatform()
	_, err := cache.Put(PluginCacheKey("deploy", solution.PluginKindProvider), "1.0.0", platform, []byte("bin"))
	require.NoError(t, err)

	g := &grantPool{reg: provider.NewRegistry()}
	g.pool = NewPool(
		context.Background(),
		NewFetcher(FetcherConfig{Cache: cache, Platform: platform, BinaryName: "mycli", Logger: logr.Discard()}),
		g.reg,
		logr.Discard(),
		WithIdleTimeout(0),
		WithClientSpawner(func(_ string, opts ...ClientOption) (*Client, error) {
			g.spawns.Add(1)
			g.mu.Lock()
			g.opts = append(g.opts, opts)
			g.mu.Unlock()
			impl := &MockProviderPlugin{
				providers: []string{"deploy"},
				descriptors: map[string]*provider.Descriptor{
					"deploy": {
						Name: "deploy", DisplayName: "Deploy", Description: "Deploy provider", APIVersion: "v1",
						Version: semver.MustParse("1.0.0"), Category: "system",
						Capabilities: []provider.Capability{provider.CapabilityFrom},
						Schema:       schemahelper.ObjectSchema(nil, nil),
					},
				},
			}
			return NewClientFromPlugin(impl, "deploy"), nil
		}),
	)
	t.Cleanup(g.pool.Shutdown)
	return g
}

// lastDeps returns what the most recently started process was handed.
func (g *grantPool) lastDeps(t *testing.T) *HostServiceDeps {
	t.Helper()
	g.mu.Lock()
	defer g.mu.Unlock()
	require.NotEmpty(t, g.opts)
	return EffectiveProviderHostDeps(&HostServiceDeps{}, g.opts[len(g.opts)-1]...)
}

func (g *grantPool) lastEnv(t *testing.T) []string {
	t.Helper()
	g.mu.Lock()
	defer g.mu.Unlock()
	require.NotEmpty(t, g.opts)
	env, _ := SpawnEnvironment(g.opts[len(g.opts)-1]...)
	return env
}

func (g *grantPool) entryDep(t *testing.T) solution.PluginDependency {
	t.Helper()
	g.pool.mu.Lock()
	entry, ok := g.pool.entries["deploy"]
	g.pool.mu.Unlock()
	require.True(t, ok, "the pool must hold the plugin")
	entry.mu.Lock()
	defer entry.mu.Unlock()
	return entry.dep
}

func deployDep(grants solution.PluginDependency) solution.PluginDependency {
	grants.Name = "deploy"
	grants.Kind = solution.PluginKindProvider
	grants.Version = "latest"
	return grants
}

func TestPool_Grants_SpawnCarriesTheDeclarationsGrants(t *testing.T) {
	t.Setenv("DEPLOY_REGION", "eu")
	t.Setenv("DEPLOY_SECRET", "hidden")
	g := newGrantPool(t)

	acq, err := g.pool.EnsureAndAcquire(context.Background(), []solution.PluginDependency{deployDep(solution.PluginDependency{
		Env: []string{"DEPLOY_REGION"}, AuthHandlers: []string{"github"}, Secrets: []string{"npm-token"},
	})})
	require.NoError(t, err)
	defer acq.Release()

	deps := g.lastDeps(t)
	assert.Equal(t, []string{"github"}, deps.AllowedAuthHandlers)
	assert.Equal(t, []string{"npm-token"}, deps.AllowedSecretPatterns)
	assert.Equal(t, "deploy", deps.PluginName)
	env := g.lastEnv(t)
	assert.Contains(t, env, "DEPLOY_REGION=eu")
	assert.NotContains(t, env, "DEPLOY_SECRET=hidden")
}

func TestPool_Grants_NoGrantsStartsDefaultDeny(t *testing.T) {
	t.Parallel()
	g := newGrantPool(t)

	acq, err := g.pool.EnsureAndAcquire(context.Background(), []solution.PluginDependency{deployDep(solution.PluginDependency{})})
	require.NoError(t, err)
	defer acq.Release()

	deps := g.lastDeps(t)
	assert.NotNil(t, deps.AllowedAuthHandlers)
	assert.Empty(t, deps.AllowedAuthHandlers)
	assert.NotNil(t, deps.AllowedSecretPatterns)
	assert.Empty(t, deps.AllowedSecretPatterns)
}

func TestPool_Grants_SameGrantsShareOneProcess(t *testing.T) {
	t.Parallel()
	g := newGrantPool(t)

	first := deployDep(solution.PluginDependency{Env: []string{"A", "B"}, Secrets: []string{"x"}})
	second := deployDep(solution.PluginDependency{Env: []string{"B", "A", "A"}, Secrets: []string{"x"}})

	acq1, err := g.pool.EnsureAndAcquire(context.Background(), []solution.PluginDependency{first})
	require.NoError(t, err)
	acq2, err := g.pool.EnsureAndAcquire(context.Background(), []solution.PluginDependency{second})
	require.NoError(t, err, "a busy process is shared by a request with the same grants")
	acq1.Release()
	acq2.Release()

	assert.Equal(t, int32(1), g.spawns.Load())
}

func TestPool_Grants_IdleProcessIsReplacedForDifferentGrants(t *testing.T) {
	t.Parallel()
	g := newGrantPool(t)

	withGithub := deployDep(solution.PluginDependency{AuthHandlers: []string{"github"}})
	withEntra := deployDep(solution.PluginDependency{AuthHandlers: []string{"entra"}})

	acq, err := g.pool.EnsureAndAcquire(context.Background(), []solution.PluginDependency{withGithub})
	require.NoError(t, err)
	acq.Release()
	require.Equal(t, int32(1), g.spawns.Load())

	acq, err = g.pool.EnsureAndAcquire(context.Background(), []solution.PluginDependency{withEntra})
	require.NoError(t, err)
	defer acq.Release()

	assert.Equal(t, int32(2), g.spawns.Load(), "different grants need a process started with them")
	assert.Equal(t, []string{"entra"}, g.lastDeps(t).AllowedAuthHandlers)
	assert.Equal(t, []string{"entra"}, g.entryDep(t).AuthHandlers, "the pooled entry now carries the new grants")
	assert.True(t, g.reg.Has("deploy"), "the provider stays registered after the swap")
}

func TestPool_Grants_BusyProcessIsNeverHandedToDifferentGrants(t *testing.T) {
	t.Parallel()
	g := newGrantPool(t)

	granted := deployDep(solution.PluginDependency{Secrets: []string{"prod-db"}})
	none := deployDep(solution.PluginDependency{})

	acq, err := g.pool.EnsureAndAcquire(context.Background(), []solution.PluginDependency{granted})
	require.NoError(t, err)

	// A request without the grant must not share the process that holds
	// another solution's secret grant.
	_, err = g.pool.EnsureAndAcquire(context.Background(), []solution.PluginDependency{none})
	require.ErrorIs(t, err, ErrPluginGrantsConflict)
	assert.Equal(t, int32(1), g.spawns.Load(), "the running process is left alone")
	assert.Equal(t, []string{"prod-db"}, g.entryDep(t).Secrets)
	g.pool.mu.Lock()
	entry := g.pool.entries["deploy"]
	g.pool.mu.Unlock()
	assert.Equal(t, int32(1), atomic.LoadInt32(&entry.refCount), "the refused request must not leak a reference")

	// Ensure (no reference) is refused the same way.
	assert.ErrorIs(t, g.pool.Ensure(context.Background(), []solution.PluginDependency{none}), ErrPluginGrantsConflict)

	// Once the first request is done the process can be replaced.
	acq.Release()
	acq2, err := g.pool.EnsureAndAcquire(context.Background(), []solution.PluginDependency{none})
	require.NoError(t, err)
	defer acq2.Release()
	assert.Equal(t, int32(2), g.spawns.Load())
	assert.Empty(t, g.lastDeps(t).AllowedSecretPatterns)
	assert.NotNil(t, g.lastDeps(t).AllowedSecretPatterns, "the replacement is default deny, not unrestricted")
}

func TestPool_Grants_PreloadedProcessIsReplaced(t *testing.T) {
	t.Parallel()
	g := newGrantPool(t)

	// A process preloaded at startup carries no grants and is pinned against
	// idle eviction, but a request that grants the plugin something gets a
	// process started with it.
	g.pool.Adopt("deploy", &Client{name: "deploy", path: "/fake"}, solution.PluginDependency{Name: "deploy", Kind: solution.PluginKindProvider}, []string{"deploy"})

	acq, err := g.pool.EnsureAndAcquire(context.Background(), []solution.PluginDependency{deployDep(solution.PluginDependency{AuthHandlers: []string{"github"}})})
	require.NoError(t, err)
	defer acq.Release()

	assert.Equal(t, int32(1), g.spawns.Load(), "the preloaded process cannot serve a granted request")
	assert.Equal(t, []string{"github"}, g.lastDeps(t).AllowedAuthHandlers)
}

func TestPool_Grants_PreloadedProcessServesRequestsWithoutGrants(t *testing.T) {
	t.Parallel()
	g := newGrantPool(t)

	g.pool.Adopt("deploy", &Client{name: "deploy", path: "/fake"}, solution.PluginDependency{Name: "deploy", Kind: solution.PluginKindProvider}, []string{"deploy"})

	acq, err := g.pool.EnsureAndAcquire(context.Background(), []solution.PluginDependency{deployDep(solution.PluginDependency{})})
	require.NoError(t, err)
	defer acq.Release()

	assert.Equal(t, int32(0), g.spawns.Load(), "a request that grants nothing reuses the default-deny process")
}

// A preloaded plugin is exempt from the pool's spawn policy, so replacing it for
// a request with other grants is only safe when that policy would let the
// replacement start. Otherwise the replacement is refused after the preloaded
// process is gone, and every later request loses the provider.
func TestPool_Grants_PreloadedProcessSurvivesAPolicyThatForbidsRestartingIt(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		policy  func(p *Pool)
		wantErr error
	}{
		{"external plugins disabled", func(p *Pool) { p.opts.disableExternal = true }, ErrExternalDisabled},
		{"not on the allowlist", func(p *Pool) { p.opts.allowedPlugins = map[string]bool{"other": true} }, ErrPluginNotAllowed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			g := newGrantPool(t)
			tt.policy(g.pool)
			g.pool.Adopt("deploy", &Client{name: "deploy", path: "/fake"}, solution.PluginDependency{Name: "deploy", Kind: solution.PluginKindProvider}, []string{"deploy"})

			_, err := g.pool.EnsureAndAcquire(context.Background(), []solution.PluginDependency{deployDep(solution.PluginDependency{AuthHandlers: []string{"github"}})})
			require.ErrorIs(t, err, tt.wantErr)
			assert.Equal(t, 403, PoolErrorHTTPStatus(err))
			assert.Contains(t, err.Error(), "authHandlers")
			assert.Equal(t, int32(0), g.spawns.Load(), "nothing may be started that the policy forbids")

			g.pool.mu.Lock()
			entry, ok := g.pool.entries["deploy"]
			g.pool.mu.Unlock()
			require.True(t, ok, "the preloaded process is still in the pool")
			entry.mu.Lock()
			state := entry.state
			entry.mu.Unlock()
			assert.Equal(t, entryReady, state)

			acq, err := g.pool.EnsureAndAcquire(context.Background(), []solution.PluginDependency{deployDep(solution.PluginDependency{})})
			require.NoError(t, err, "requests that grant nothing keep using it")
			acq.Release()
			assert.Equal(t, int32(0), g.spawns.Load())
		})
	}
}

// The cache-only path matches the allowlist on the plugin's name alone, which
// is narrower than the fetching path. The replacement check has to use the rule
// of the path that will start the process, or a catalog-qualified allowlist
// entry approves a restart that the cache-only path then refuses.
func TestPool_Grants_CacheOnlyPathUsesItsOwnPolicyBeforeReplacing(t *testing.T) {
	t.Parallel()

	reg := provider.NewRegistry()
	p := NewPool(context.Background(), nil, reg, logr.Discard(), WithIdleTimeout(0), WithAllowedPlugins([]string{"official/deploy"}))
	t.Cleanup(p.Shutdown)
	p.Adopt("deploy", &Client{name: "deploy", path: "/fake"}, solution.PluginDependency{Name: "deploy", Kind: solution.PluginKindProvider}, nil)

	withGrants := deployDep(solution.PluginDependency{Secrets: []string{"prod-db"}})
	require.NoError(t, p.spawnPermitted(withGrants), "the fetching path accepts the catalog-qualified entry")

	_, err := p.ensureCacheOnlyGranted(context.Background(), withGrants, CachedResolveConfig{}, false)
	require.ErrorIs(t, err, ErrPluginNotAllowed)
	assert.Equal(t, 403, PoolErrorHTTPStatus(err))

	p.mu.Lock()
	entry, ok := p.entries["deploy"]
	p.mu.Unlock()
	require.True(t, ok, "the running process is left alone")
	assert.Equal(t, int32(0), atomic.LoadInt32(&entry.refCount), "the refused request must not leak a reference")

	rel, err := p.ensureCacheOnlyGranted(context.Background(), deployDep(solution.PluginDependency{}), CachedResolveConfig{}, false)
	require.NoError(t, err, "requests that grant nothing keep using it")
	rel()
}

func TestPool_Grants_CacheOnlyPathChecksGrantsToo(t *testing.T) {
	t.Parallel()

	reg := provider.NewRegistry()
	p := NewPool(context.Background(), nil, reg, logr.Discard(), WithIdleTimeout(0))
	t.Cleanup(p.Shutdown)

	p.Adopt("deploy", &Client{name: "deploy", path: "/fake"}, solution.PluginDependency{Name: "deploy", Kind: solution.PluginKindProvider, Secrets: []string{"prod-db"}}, nil)

	p.mu.Lock()
	entry := p.entries["deploy"]
	p.mu.Unlock()
	atomic.AddInt32(&entry.refCount, 1) // another request is using it

	_, err := p.ensureCacheOnlyGranted(context.Background(), deployDep(solution.PluginDependency{}), CachedResolveConfig{}, false)
	assert.ErrorIs(t, err, ErrPluginGrantsConflict)
	assert.Equal(t, int32(1), atomic.LoadInt32(&entry.refCount), "the refused request must not leak a reference")

	rel, err := p.ensureCacheOnlyGranted(context.Background(), deployDep(solution.PluginDependency{Secrets: []string{"prod-db"}}), CachedResolveConfig{}, false)
	require.NoError(t, err)
	rel()
	assert.Equal(t, int32(1), atomic.LoadInt32(&entry.refCount))
}

// versionGrantPool is a VersionPool whose spawner records the options each
// process is started with.
func newVersionGrantPool(t *testing.T) (*VersionPool, *atomic.Int32, func() *HostServiceDeps) {
	t.Helper()

	var spawns atomic.Int32
	var mu sync.Mutex
	var last []ClientOption

	ff := &fakePluginFetcher{results: []FetchResult{{Version: "1.0.0", Path: "/fake/plugin"}}}
	vp := NewVersionPool(context.Background(), ff, &fakeProviderRegistry{})
	vp.opts.newClient = func(_ string, opts ...ClientOption) (pluginClient, error) {
		spawns.Add(1)
		mu.Lock()
		last = opts
		mu.Unlock()
		return &fakePluginClient{}, nil
	}
	t.Cleanup(vp.Shutdown)
	return vp, &spawns, func() *HostServiceDeps {
		mu.Lock()
		defer mu.Unlock()
		return EffectiveProviderHostDeps(&HostServiceDeps{}, last...)
	}
}

func versionedDep(version string, grants solution.PluginDependency) solution.PluginDependency {
	grants.Name = "plugin"
	grants.Catalog = "official"
	grants.Version = version
	grants.Kind = solution.PluginKindProvider
	return grants
}

func entryGrantsOf(vp *VersionPool, id pluginIdentity, version string) []string {
	entry := vp.GetByVersion(id, semver.MustParse(version))
	if entry == nil {
		return nil
	}
	entry.mu.Lock()
	defer entry.mu.Unlock()
	return entry.dep.AuthHandlers
}

func TestVersionPool_Grants_SpawnCarriesTheDeclarationsGrants(t *testing.T) {
	t.Parallel()
	vp, spawns, lastDeps := newVersionGrantPool(t)

	dep := versionedDep("1.0.0", solution.PluginDependency{AuthHandlers: []string{"github"}, Secrets: []string{"npm-token"}})
	acq, err := vp.EnsureAndAcquire(context.Background(), []solution.PluginDependency{dep})
	require.NoError(t, err)
	defer acq.Release()

	assert.Equal(t, int32(1), spawns.Load())
	assert.Equal(t, []string{"github"}, lastDeps().AllowedAuthHandlers)
	assert.Equal(t, []string{"npm-token"}, lastDeps().AllowedSecretPatterns)
}

func TestVersionPool_Grants_IdleProcessIsReplacedForDifferentGrants(t *testing.T) {
	t.Parallel()
	vp, spawns, lastDeps := newVersionGrantPool(t)
	id := identity.DependencyToPluginIdentity(versionedDep("1.0.0", solution.PluginDependency{}))

	acq, err := vp.EnsureAndAcquire(context.Background(), []solution.PluginDependency{versionedDep("1.0.0", solution.PluginDependency{AuthHandlers: []string{"github"}})})
	require.NoError(t, err)
	acq.Release()

	acq, err = vp.EnsureAndAcquire(context.Background(), []solution.PluginDependency{versionedDep("1.0.0", solution.PluginDependency{AuthHandlers: []string{"entra"}})})
	require.NoError(t, err)
	defer acq.Release()

	assert.Equal(t, int32(2), spawns.Load())
	assert.Equal(t, []string{"entra"}, lastDeps().AllowedAuthHandlers)
	assert.Equal(t, []string{"entra"}, entryGrantsOf(vp, id, "1.0.0"))
}

func TestVersionPool_Grants_UnsanitizedPoolIgnoresEnvForReuseAndConflict(t *testing.T) {
	t.Parallel()
	vp, spawns, lastDeps := newVersionGrantPool(t)
	vp.opts.sanitizeEnv = false
	id := identity.DependencyToPluginIdentity(versionedDep("1.0.0", solution.PluginDependency{}))

	// The pool does not sanitize environments, so a declaration's env grants
	// have no effect on the spawned process: two requests differing only in
	// Env must share one process instead of forking a second.
	acq1, err := vp.EnsureAndAcquire(context.Background(), []solution.PluginDependency{
		versionedDep("1.0.0", solution.PluginDependency{Env: []string{"A"}}),
	})
	require.NoError(t, err)
	acq2, err := vp.EnsureAndAcquire(context.Background(), []solution.PluginDependency{
		versionedDep("1.0.0", solution.PluginDependency{Env: []string{"B"}}),
	})
	require.NoError(t, err, "env-only differences must not conflict when the pool is unsanitized")
	acq1.Release()
	acq2.Release()
	assert.Equal(t, int32(1), spawns.Load(), "env-only differences must not fork a second process")

	// Auth handler and secret grants still apply: they scope credentials
	// regardless of environment sanitization.
	acq3, err := vp.EnsureAndAcquire(context.Background(), []solution.PluginDependency{
		versionedDep("1.0.0", solution.PluginDependency{Env: []string{"A"}, AuthHandlers: []string{"github"}}),
	})
	require.NoError(t, err)
	defer acq3.Release()
	assert.Equal(t, int32(2), spawns.Load(), "an auth handler grant difference still forks a new process")
	assert.Equal(t, []string{"github"}, lastDeps().AllowedAuthHandlers)
	assert.Equal(t, []string{"github"}, entryGrantsOf(vp, id, "1.0.0"))
}

func TestVersionPool_Grants_BusyProcessIsNeverHandedToDifferentGrants(t *testing.T) {
	t.Parallel()
	vp, spawns, _ := newVersionGrantPool(t)
	id := identity.DependencyToPluginIdentity(versionedDep("1.0.0", solution.PluginDependency{}))

	granted := versionedDep("1.0.0", solution.PluginDependency{AuthHandlers: []string{"github"}})
	acq, err := vp.EnsureAndAcquire(context.Background(), []solution.PluginDependency{granted})
	require.NoError(t, err)

	none := versionedDep("1.0.0", solution.PluginDependency{})
	_, err = vp.EnsureAndAcquire(context.Background(), []solution.PluginDependency{none})
	require.ErrorIs(t, err, ErrPluginGrantsConflict)
	assert.ErrorIs(t, vp.Ensure(context.Background(), []solution.PluginDependency{none}), ErrPluginGrantsConflict)

	assert.Equal(t, int32(1), spawns.Load(), "the running process is left alone")
	entry := vp.GetByVersion(id, semver.MustParse("1.0.0"))
	require.NotNil(t, entry)
	assert.Equal(t, int32(1), atomic.LoadInt32(&entry.refCount), "the refused requests must not leak references")

	acq.Release()
	acq2, err := vp.EnsureAndAcquire(context.Background(), []solution.PluginDependency{none})
	require.NoError(t, err)
	defer acq2.Release()
	assert.Equal(t, int32(2), spawns.Load())
}

func TestVersionPool_Grants_ConstraintRoutesOnlyConsiderServingVersions(t *testing.T) {
	t.Parallel()
	vp, spawns, _ := newVersionGrantPool(t)
	id := identity.DependencyToPluginIdentity(versionedDep("1.0.0", solution.PluginDependency{}))

	// A busy 2.x process with another solution's grants is irrelevant to a
	// request pinned to 1.x: it could never serve it, and an acquisition pins
	// execution to the exact version this call acquires, so the single-entry
	// grants check never looks at it.
	busy := versionedDep("2.0.0", solution.PluginDependency{AuthHandlers: []string{"github"}})
	seedEntry(vp, id, "2.0.0", busy)
	vp.mu.RLock()
	busyEntry := vp.GetByVersion(id, semver.MustParse("2.0.0"))
	vp.mu.RUnlock()
	atomic.AddInt32(&busyEntry.refCount, 1)

	acq, err := vp.EnsureAndAcquire(context.Background(), []solution.PluginDependency{versionedDep("1.0.0", solution.PluginDependency{})})
	require.NoError(t, err)
	defer acq.Release()
	assert.Equal(t, int32(1), spawns.Load())

	// A range constraint satisfied by the 1.x entry reuses it and never
	// touches the unrelated busy 2.x process, so no conflict: the pool no
	// longer scans every version that could serve an open request, only the
	// one entry it acquires.
	acq2, err := vp.EnsureAndAcquire(context.Background(), []solution.PluginDependency{versionedDep("^1.0.0", solution.PluginDependency{})})
	require.NoError(t, err)
	defer acq2.Release()
	assert.Equal(t, int32(1), spawns.Load(), "the 1.x entry is reused, not respawned")
}

func TestVersionPool_Grants_PreloadedProcessSurvivesAPolicyThatForbidsRestartingIt(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		policy  func(vp *VersionPool)
		wantErr error
	}{
		{"external plugins disabled", func(vp *VersionPool) { vp.opts.disableExternal = true }, ErrExternalDisabled},
		{"not on the allowlist", func(vp *VersionPool) {
			vp.opts.allowedPlugins = map[string]catalog.PluginPolicy{"elsewhere": {AllowAll: true}}
		}, ErrPluginNotAllowed},
		{"denied", func(vp *VersionPool) {
			vp.opts.deniedPlugins = NewDenyPolicy("official/plugin")
		}, ErrPluginDenied},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			vp, spawns, _ := newVersionGrantPool(t)
			tt.policy(vp)
			dep := versionedDep("1.0.0", solution.PluginDependency{})
			id := identity.DependencyToPluginIdentity(dep)
			vp.Adopt(id, semver.MustParse("1.0.0"), &Client{name: "plugin", path: "/fake/plugin"}, dep, nil)

			_, err := vp.EnsureAndAcquire(context.Background(), []solution.PluginDependency{versionedDep("1.0.0", solution.PluginDependency{AuthHandlers: []string{"github"}})})
			require.ErrorIs(t, err, tt.wantErr)
			assert.Equal(t, int32(0), spawns.Load(), "nothing may be started that the policy forbids")

			entry := vp.GetByVersion(id, semver.MustParse("1.0.0"))
			require.NotNil(t, entry, "the preloaded process is still in the pool")
			entry.mu.Lock()
			state := entry.state
			entry.mu.Unlock()
			assert.Equal(t, entryReady, state)
			assert.True(t, entry.pinned)

			if !errors.Is(tt.wantErr, ErrPluginDenied) {
				acq, err := vp.EnsureAndAcquire(context.Background(), []solution.PluginDependency{dep})
				require.NoError(t, err, "requests that grant nothing keep using it")
				acq.Release()
				assert.Equal(t, int32(0), spawns.Load())
			}
		})
	}
}

func TestVersionPool_Grants_PreloadedProcessIsReplaced(t *testing.T) {
	t.Parallel()
	vp, spawns, lastDeps := newVersionGrantPool(t)
	dep := versionedDep("1.0.0", solution.PluginDependency{})
	id := identity.DependencyToPluginIdentity(dep)

	vp.Adopt(id, semver.MustParse("1.0.0"), &Client{name: "plugin", path: "/fake/plugin"}, dep, nil)

	// A request that grants nothing reuses the preloaded default-deny process.
	acq, err := vp.EnsureAndAcquire(context.Background(), []solution.PluginDependency{dep})
	require.NoError(t, err)
	acq.Release()
	assert.Equal(t, int32(0), spawns.Load())

	// One that grants something replaces it, despite the pin.
	acq, err = vp.EnsureAndAcquire(context.Background(), []solution.PluginDependency{versionedDep("1.0.0", solution.PluginDependency{AuthHandlers: []string{"github"}})})
	require.NoError(t, err)
	defer acq.Release()
	assert.Equal(t, int32(1), spawns.Load())
	assert.Equal(t, []string{"github"}, lastDeps().AllowedAuthHandlers)
}

// TestVersionPool_Grants_EnsureEvictsIdleMismatchedEntryWithoutHoldingARef
// proves the plain-Ensure path (acquire=false) applies the same grants
// guarantee without ever taking a reference: an idle entry with other grants
// is evicted and respawned, the reference count ends at zero, and Ensure never
// blocks another request's grant-driven eviction by holding a transient ref.
func TestVersionPool_Grants_EnsureEvictsIdleMismatchedEntryWithoutHoldingARef(t *testing.T) {
	t.Parallel()
	vp, spawns, _ := newVersionGrantPool(t)
	dep := versionedDep("1.0.0", solution.PluginDependency{})
	id := identity.DependencyToPluginIdentity(dep)

	acq, err := vp.EnsureAndAcquire(context.Background(), []solution.PluginDependency{versionedDep("1.0.0", solution.PluginDependency{AuthHandlers: []string{"github"}})})
	require.NoError(t, err)
	acq.Release()
	require.Equal(t, int32(1), spawns.Load())

	// Ensure (no reference) with different grants: the idle entry is replaced.
	require.NoError(t, vp.Ensure(context.Background(), []solution.PluginDependency{dep}))
	assert.Equal(t, int32(2), spawns.Load(), "the mismatched idle entry is replaced for the new grants")

	entry := vp.GetByVersion(id, semver.MustParse("1.0.0"))
	require.NotNil(t, entry)
	entry.mu.Lock()
	state := entry.state
	refs := atomic.LoadInt32(&entry.refCount)
	grants := entry.dep.AuthHandlers
	entry.mu.Unlock()
	assert.Equal(t, entryReady, state)
	assert.Equal(t, int32(0), refs, "Ensure must not leave a reference behind")
	assert.Empty(t, grants, "the entry now carries the new declaration's grants")
}

// TestVersionPool_Grants_ConcurrentEnsureAndAcquireShareOneProcess proves a
// plain Ensure racing an EnsureAndAcquire with the SAME grants converges on
// one process: the pool never forks a second process for the pair, Ensure
// holds no reference of its own, and neither request can be refused by a
// transient reference the other took. (A concurrent pair with DIFFERENT
// grants is order-dependent by design: whoever replaces the idle entry first
// serves, and the other either replaces it again or, if it is already busy,
// gets the documented grants conflict — so that case is pinned by the
// sequential tests above instead.)
func TestVersionPool_Grants_ConcurrentEnsureAndAcquireShareOneProcess(t *testing.T) {
	t.Parallel()
	vp, spawns, _ := newVersionGrantPool(t)
	dep := versionedDep("1.0.0", solution.PluginDependency{})
	id := identity.DependencyToPluginIdentity(dep)

	// An idle process with different grants to replace.
	acq, err := vp.EnsureAndAcquire(context.Background(), []solution.PluginDependency{versionedDep("1.0.0", solution.PluginDependency{Env: []string{"A"}})})
	require.NoError(t, err)
	acq.Release()
	require.Equal(t, int32(1), spawns.Load())

	// Race a plain Ensure and an EnsureAndAcquire with identical grants.
	var wg sync.WaitGroup
	errCh := make(chan error, 2)
	wg.Add(2)
	go func() {
		defer wg.Done()
		errCh <- vp.Ensure(context.Background(), []solution.PluginDependency{dep})
	}()
	go func() {
		defer wg.Done()
		acq, aErr := vp.EnsureAndAcquire(context.Background(), []solution.PluginDependency{dep})
		if aErr == nil {
			acq.Release()
		}
		errCh <- aErr
	}()
	wg.Wait()
	close(errCh)
	for e := range errCh {
		require.NoError(t, e)
	}

	assert.Equal(t, int32(2), spawns.Load(), "the pair replaces the old-grants process with exactly one new process")
	entry := vp.GetByVersion(id, semver.MustParse("1.0.0"))
	require.NotNil(t, entry)
	entry.mu.Lock()
	refs := atomic.LoadInt32(&entry.refCount)
	entry.mu.Unlock()
	assert.Equal(t, int32(0), refs, "after release no reference may remain -- Ensure never held one")
}
