// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package prepare

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/Masterminds/semver/v3"
	"github.com/go-logr/logr"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/solutionprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/executionregistry"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/bundler"
	"github.com/oakwood-commons/scafctl/pkg/solution/execute"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// childLoaderStubs counts fetches and registrations made by a
// childPluginLoader. Registration puts a mockProvider into the composite under
// regName (the fetched plugin name when empty), so a plugin whose provider has
// a different name can be simulated.
type childLoaderStubs struct {
	fetches   atomic.Int32
	registers atomic.Int32
	catalog   string
	version   string
	regName   string
	fetchErr  error
	regErr    error
}

func (s *childLoaderStubs) fetch(_ context.Context, dep solution.PluginDependency, _ []bundler.LockPlugin) (plugin.FetchResult, error) {
	s.fetches.Add(1)
	if s.fetchErr != nil {
		return plugin.FetchResult{}, s.fetchErr
	}
	return plugin.FetchResult{Name: dep.ArtifactName(), Kind: solution.PluginKindProvider, Version: s.version, Catalog: s.catalog}, nil
}

func (s *childLoaderStubs) register(_ context.Context, composite *provider.CompositeRegistry, results []plugin.FetchResult, _ *prepareConfig) ([]*plugin.VersionedClient, error) {
	s.registers.Add(1)
	if s.regErr != nil {
		return nil, s.regErr
	}
	for _, r := range results {
		name := s.regName
		if name == "" {
			name = r.Name
		}
		if err := composite.RegisterExternal(&mockProvider{name: name},
			provider.WithCatalogName(r.Catalog),
			provider.WithRegistrationVersion(semver.MustParse(r.Version)),
		); err != nil {
			return nil, err
		}
	}
	return nil, nil
}

func newStubbedLoader(composite *provider.CompositeRegistry, s *childLoaderStubs) *childPluginLoader {
	l := newChildPluginLoader(composite, &prepareConfig{}, solutionprovider.NewChildClientTracker())
	l.fetch = s.fetch
	l.register = s.register
	return l
}

// registerEcho registers external provider echo@1.0.0 from catalog "cat".
func registerEcho(t *testing.T, composite *provider.CompositeRegistry) {
	t.Helper()
	require.NoError(t, composite.RegisterExternal(&mockProvider{name: "echo"},
		provider.WithCatalogName("cat"),
		provider.WithRegistrationVersion(semver.MustParse("1.0.0")),
	))
}

func TestChildPluginLoader_Bind(t *testing.T) {
	t.Parallel()

	echoDep := func(version, catalogName string) solution.PluginDependency {
		return solution.PluginDependency{Name: "echo", Kind: solution.PluginKindProvider, Version: version, Catalog: catalogName}
	}

	tests := []struct {
		name          string
		preRegistered bool
		deps          []solution.PluginDependency
		stubs         *childLoaderStubs
		wantFetches   int32
		wantRegisters int32
		wantCatalog   string
		wantErr       string
	}{
		{
			name:  "no deps",
			stubs: &childLoaderStubs{},
		},
		{
			name:          "exact version already registered is neither fetched nor registered",
			preRegistered: true,
			deps:          []solution.PluginDependency{echoDep("1.0.0", "cat")},
			stubs:         &childLoaderStubs{catalog: "cat", version: "1.0.0"},
			wantCatalog:   "cat",
		},
		{
			name:          "constraint is fetched but an already registered version is not registered again",
			preRegistered: true,
			deps:          []solution.PluginDependency{echoDep("^1.0.0", "cat")},
			stubs:         &childLoaderStubs{catalog: "cat", version: "1.0.0"},
			wantFetches:   1,
			wantCatalog:   "cat",
		},
		{
			name:          "catalogless dep is fetched, backfilled and registered",
			deps:          []solution.PluginDependency{echoDep("1.0.0", "")},
			stubs:         &childLoaderStubs{catalog: "cat", version: "1.0.0"},
			wantFetches:   1,
			wantRegisters: 1,
			wantCatalog:   "cat",
		},
		{
			name:          "registered version in another catalog is registered again",
			preRegistered: true,
			deps:          []solution.PluginDependency{echoDep("1.0.0", "other")},
			stubs:         &childLoaderStubs{catalog: "other", version: "1.0.0"},
			wantFetches:   1,
			wantRegisters: 1,
			wantCatalog:   "other",
		},
		{
			name:        "fetch error",
			deps:        []solution.PluginDependency{echoDep("1.0.0", "cat")},
			stubs:       &childLoaderStubs{fetchErr: errors.New("boom")},
			wantFetches: 1,
			wantErr:     "auto-fetching plugins",
		},
		{
			name:          "register error",
			deps:          []solution.PluginDependency{echoDep("1.0.0", "cat")},
			stubs:         &childLoaderStubs{catalog: "cat", version: "1.0.0", regErr: errors.New("spawn failed")},
			wantFetches:   1,
			wantRegisters: 1,
			wantErr:       "registering fetched plugins",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			composite := provider.NewCompositeRegistry()
			if tt.preRegistered {
				registerEcho(t, composite)
			}
			l := newStubbedLoader(composite, tt.stubs)

			got, release, err := l.bind(t.Context(), tt.deps, nil)
			assert.Equal(t, tt.wantFetches, tt.stubs.fetches.Load(), "fetches")
			assert.Equal(t, tt.wantRegisters, tt.stubs.registers.Load(), "registers")
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			require.NotNil(t, release)
			release()
			assert.Same(t, composite, got)
			if len(tt.deps) > 0 {
				assert.Equal(t, tt.wantCatalog, tt.deps[0].Catalog)
			}
		})
	}
}

func TestChildPluginLoader_BindTwiceRegistersOnce(t *testing.T) {
	t.Parallel()

	// The plugin's provider is registered under a different name, so only the
	// loader's own bookkeeping prevents a second registration.
	stubs := &childLoaderStubs{catalog: "cat", version: "1.0.0", regName: "echo-provider"}
	l := newStubbedLoader(provider.NewCompositeRegistry(), stubs)
	dep := solution.PluginDependency{Name: "echo", Kind: solution.PluginKindProvider, Version: "1.0.0", Catalog: "cat"}

	for range 2 {
		_, _, err := l.bind(t.Context(), []solution.PluginDependency{dep}, nil)
		require.NoError(t, err)
	}
	assert.Equal(t, int32(2), stubs.fetches.Load())
	assert.Equal(t, int32(1), stubs.registers.Load())
}

func TestChildPluginLoader_ConcurrentBindsRegisterOnce(t *testing.T) {
	t.Parallel()

	composite := provider.NewCompositeRegistry()
	stubs := &childLoaderStubs{catalog: "cat", version: "1.0.0"}
	l := newStubbedLoader(composite, stubs)

	const binds = 16
	var wg sync.WaitGroup
	errs := make([]error, binds)
	for i := range binds {
		wg.Go(func() {
			deps := []solution.PluginDependency{{Name: "echo", Kind: solution.PluginKindProvider, Version: "^1.0.0", Catalog: "cat"}}
			_, _, errs[i] = l.bind(t.Context(), deps, nil)
		})
	}
	wg.Wait()

	for _, err := range errs {
		require.NoError(t, err)
	}
	assert.Equal(t, int32(1), stubs.registers.Load())
	assert.True(t, composite.HasExternal("echo", provider.WithCatalogName("cat"), provider.WithVersionOrConstraint("1.0.0")))
}

func TestRegisterFetched_NoProviderResults(t *testing.T) {
	t.Parallel()

	// Non-provider results are skipped, so nothing is spawned.
	clients, err := registerFetched(t.Context(), provider.NewCompositeRegistry(),
		[]plugin.FetchResult{{Name: "auth", Kind: solution.PluginKindAuthHandler}}, &prepareConfig{})
	require.NoError(t, err)
	assert.Empty(t, clients)
}

func TestChildPluginLoader_NilFetcher(t *testing.T) {
	t.Parallel()

	dep := solution.PluginDependency{Name: "echo", Kind: solution.PluginKindProvider, Version: "1.0.0", Catalog: "cat"}
	fetcherErr := errors.New("signature policy")

	tests := []struct {
		name    string
		cfg     *prepareConfig
		wantErr []error
	}{
		{name: "no fetcher", cfg: &prepareConfig{}, wantErr: []error{errNilPluginFetcher}},
		{name: "fetcher construction failed", cfg: &prepareConfig{pluginFetcherErr: fetcherErr}, wantErr: []error{errNilPluginFetcher, fetcherErr}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			l := newChildPluginLoader(provider.NewCompositeRegistry(), tt.cfg, nil)
			_, _, err := l.bind(t.Context(), []solution.PluginDependency{dep}, nil)
			for _, want := range tt.wantErr {
				require.ErrorIs(t, err, want)
			}
		})
	}
}

func TestCLIChildRegistryBuilder(t *testing.T) {
	t.Parallel()

	echo := solution.PluginDependency{Name: "echo", Kind: solution.PluginKindProvider, Version: "1.0.0"}

	t.Run("binds a child's declared plugin into the root composite", func(t *testing.T) {
		t.Parallel()
		composite := provider.NewCompositeRegistry()
		cfg := &prepareConfig{lockMode: LockModeBestEffort}
		stubs := &childLoaderStubs{catalog: "cat", version: "1.0.0"}
		l := newChildPluginLoader(composite, cfg, nil)
		l.fetch = stubs.fetch
		l.register = stubs.register

		build := cliChildRegistryBuilder(composite, cfg, l)
		lookup, release, err := build(t.Context(), solReferencing([]string{"echo"}, echo), nil)
		require.NoError(t, err)
		require.NotNil(t, release)
		defer release()
		assert.True(t, lookup.Has("echo"))
		assert.Equal(t, int32(1), stubs.registers.Load())

		// A second child pinning the same version reuses the registration.
		_, release2, err := build(t.Context(), solReferencing([]string{"echo"}, echo), nil)
		require.NoError(t, err)
		release2()
		assert.Equal(t, int32(1), stubs.registers.Load())
	})

	t.Run("undeclared provider fails", func(t *testing.T) {
		t.Parallel()
		composite := provider.NewCompositeRegistry()
		cfg := &prepareConfig{lockMode: LockModeBestEffort}
		build := cliChildRegistryBuilder(composite, cfg, newChildPluginLoader(composite, cfg, nil))
		_, _, err := build(t.Context(), solReferencing([]string{"missing"}), nil)
		require.ErrorIs(t, err, ErrUndeclaredProvider)
	})
}

func TestPoolChildRegistryBuilder(t *testing.T) {
	t.Parallel()

	reg := provider.NewRegistry()
	require.NoError(t, reg.Register(&mockProvider{name: "cel"}))
	pool := plugin.NewPool(context.Background(), nil, reg, logr.Discard())
	cfg := &prepareConfig{pluginPool: pool}
	build := poolChildRegistryBuilder(reg, cfg)

	t.Run("host provided child", func(t *testing.T) {
		t.Parallel()
		lookup, release, err := build(t.Context(), solReferencing([]string{"cel"}), nil)
		require.NoError(t, err)
		require.NotNil(t, release)
		release()
		assert.Same(t, reg, lookup)
	})

	t.Run("undeclared provider fails", func(t *testing.T) {
		t.Parallel()
		_, _, err := build(t.Context(), solReferencing([]string{"missing"}), nil)
		require.ErrorIs(t, err, ErrUndeclaredProvider)
	})

	t.Run("acquire failure", func(t *testing.T) {
		t.Parallel()
		echo := solution.PluginDependency{Name: "echo", Kind: solution.PluginKindProvider, Version: "1.0.0"}
		_, _, err := build(t.Context(), solReferencing([]string{"echo"}, echo), nil)
		require.ErrorContains(t, err, "ensuring provider plugins via pool")
	})
}

// TestAppendPoolOwnedDeps covers the branches that leave deps unchanged; the
// pool-owned branch needs a loaded plugin and is exercised end to end by
// pkg/mcp TestHandleRunSolution_PooledChildConcurrentReplacementBoundProvenance.
func TestAppendPoolOwnedDeps(t *testing.T) {
	t.Parallel()

	reg := provider.NewRegistry()
	require.NoError(t, reg.Register(&mockProvider{name: "cel"}))
	pool := plugin.NewPool(context.Background(), nil, reg, logr.Discard())
	declared := solution.PluginDependency{Name: "echo", Kind: solution.PluginKindProvider, Version: "1.0.0"}

	tests := []struct {
		name string
		reg  *provider.Registry
		pool *plugin.Pool
		refs []string
	}{
		{name: "nil registry", pool: pool, refs: []string{"cel"}},
		{name: "nil pool", reg: reg, refs: []string{"cel"}},
		{name: "unregistered provider", reg: reg, pool: pool, refs: []string{"missing"}},
		{name: "host provider not owned by the pool", reg: reg, pool: pool, refs: []string{"cel"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			deps := []solution.PluginDependency{declared}
			got := appendPoolOwnedDeps(deps, solReferencing(tt.refs), tt.reg, tt.pool)
			assert.Equal(t, []solution.PluginDependency{declared}, got)
		})
	}
}

// wrappedLookup marks a lookup produced by an APIChildRegistryOptions.Wrap.
type wrappedLookup struct {
	execute.ProviderLookup
}

func TestAPIChildRegistryBuilder(t *testing.T) {
	t.Parallel()

	echo := solution.PluginDependency{Name: "echo", Kind: solution.PluginKindProvider, Version: "1.0.0"}
	resolve := func(_ context.Context, deps []solution.PluginDependency) ([]catalog.ArtifactInfo, error) {
		out := make([]catalog.ArtifactInfo, len(deps))
		for i := range deps {
			out[i] = resolvedInfo("cat", "1.0.0")
		}
		return out, nil
	}

	newShared := func(t *testing.T) *provider.CompositeRegistry {
		t.Helper()
		shared := provider.NewCompositeRegistry()
		registerEcho(t, shared)
		return shared
	}

	t.Run("acquires per child and releases", func(t *testing.T) {
		t.Parallel()
		var acquired, released atomic.Int32
		var gotLock *bundler.LockFile
		build := APIChildRegistryBuilder(APIChildRegistryOptions{
			Shared:         newShared(t),
			Resolver:       fakeAliasResolver{},
			ResolvePlugins: resolve,
			Acquire: func(_ context.Context, deps []solution.PluginDependency) (func(), error) {
				acquired.Add(int32(len(deps)))
				return func() { released.Add(1) }, nil
			},
			Mode: LockModeBestEffort,
			Wrap: func(r *executionregistry.ExecutionRegistry[solution.PluginDependency]) execute.ProviderLookup {
				return wrappedLookup{r}
			},
		})
		lock := &bundler.LockFile{Version: bundler.LockFileVersion}
		gotLock = lock
		lookup, release, err := build(t.Context(), solReferencing([]string{"echo"}, echo), gotLock)
		require.NoError(t, err)
		assert.IsType(t, wrappedLookup{}, lookup)
		assert.True(t, lookup.Has("echo"))
		assert.Equal(t, int32(1), acquired.Load())
		release()
		assert.Equal(t, int32(1), released.Load())
	})

	t.Run("unwrapped", func(t *testing.T) {
		t.Parallel()
		build := APIChildRegistryBuilder(APIChildRegistryOptions{
			Shared:   newShared(t),
			Resolver: fakeAliasResolver{},
		})
		lookup, release, err := build(t.Context(), solReferencing(nil), nil)
		require.NoError(t, err)
		release()
		assert.IsType(t, &executionregistry.ExecutionRegistry[solution.PluginDependency]{}, lookup)
	})

	t.Run("missing shared registry", func(t *testing.T) {
		t.Parallel()
		build := APIChildRegistryBuilder(APIChildRegistryOptions{Resolver: fakeAliasResolver{}})
		_, _, err := build(t.Context(), solReferencing(nil), nil)
		require.ErrorIs(t, err, errNilCompositeRegistry)
	})
}

func TestChildPluginLoader_Prefetch(t *testing.T) {
	t.Parallel()

	echo := func() solution.PluginDependency {
		return solution.PluginDependency{Name: "echo", Kind: solution.PluginKindProvider, Version: "1.0.0", Catalog: "cat"}
	}
	tests := []struct {
		name          string
		preRegistered bool
		stubs         *childLoaderStubs
		wantFetches   int32
		wantErr       string
	}{
		{name: "fetches without registering", stubs: &childLoaderStubs{catalog: "cat", version: "1.0.0"}, wantFetches: 1},
		{name: "registered version is skipped", preRegistered: true, stubs: &childLoaderStubs{}},
		{name: "fetch error", stubs: &childLoaderStubs{fetchErr: errors.New("boom")}, wantFetches: 1, wantErr: "auto-fetching plugins"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			composite := provider.NewCompositeRegistry()
			if tt.preRegistered {
				registerEcho(t, composite)
			}
			l := newStubbedLoader(composite, tt.stubs)

			got, release, err := l.prefetch(t.Context(), []solution.PluginDependency{echo()}, nil)
			assert.Equal(t, tt.wantFetches, tt.stubs.fetches.Load(), "fetches")
			assert.Zero(t, tt.stubs.registers.Load(), "registers")
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			release()
			assert.Same(t, composite, got)
			assert.Equal(t, tt.preRegistered, composite.HasExternal("echo", provider.WithCatalogName("cat"), provider.WithVersionOrConstraint("1.0.0")))
		})
	}
}

func TestCLIChildEnsurer(t *testing.T) {
	t.Parallel()

	echo := solution.PluginDependency{Name: "echo", Kind: solution.PluginKindProvider, Version: "1.0.0"}
	newEnsurer := func(stubs *childLoaderStubs) (*provider.CompositeRegistry, solutionprovider.ChildEnsurer) {
		composite := provider.NewCompositeRegistry()
		cfg := &prepareConfig{lockMode: LockModeBestEffort}
		l := newChildPluginLoader(composite, cfg, nil)
		l.fetch = stubs.fetch
		l.register = stubs.register
		return composite, cliChildEnsurer(composite, cfg, l)
	}

	t.Run("fetches a child's declared plugin without registering it", func(t *testing.T) {
		t.Parallel()
		stubs := &childLoaderStubs{catalog: "cat", version: "1.0.0"}
		composite, ensure := newEnsurer(stubs)
		require.NoError(t, ensure(t.Context(), solReferencing([]string{"echo"}, echo), nil))
		assert.Equal(t, int32(1), stubs.fetches.Load())
		assert.Zero(t, stubs.registers.Load())
		assert.False(t, composite.HasExternal("echo", provider.WithCatalogName("cat"), provider.WithVersionOrConstraint("1.0.0")))
	})

	t.Run("undeclared provider fails", func(t *testing.T) {
		t.Parallel()
		_, ensure := newEnsurer(&childLoaderStubs{})
		require.ErrorIs(t, ensure(t.Context(), solReferencing([]string{"missing"}), nil), ErrUndeclaredProvider)
	})
}

func TestPoolChildEnsurer(t *testing.T) {
	t.Parallel()

	reg := provider.NewRegistry()
	require.NoError(t, reg.Register(&mockProvider{name: "cel"}))
	pool := plugin.NewPool(context.Background(), nil, reg, logr.Discard())
	t.Cleanup(pool.Shutdown)
	ensure := poolChildEnsurer(reg, &prepareConfig{pluginPool: pool})

	t.Run("host provided child", func(t *testing.T) {
		t.Parallel()
		require.NoError(t, ensure(t.Context(), solReferencing([]string{"cel"}), nil))
	})

	t.Run("undeclared provider fails", func(t *testing.T) {
		t.Parallel()
		require.ErrorIs(t, ensure(t.Context(), solReferencing([]string{"missing"}), nil), ErrUndeclaredProvider)
	})

	t.Run("prefetch failure", func(t *testing.T) {
		t.Parallel()
		echo := solution.PluginDependency{Name: "echo", Kind: solution.PluginKindProvider, Version: "1.0.0"}
		err := ensure(t.Context(), solReferencing([]string{"echo"}, echo), nil)
		require.ErrorContains(t, err, "prefetching provider plugins via pool")
		assert.False(t, pool.Has("echo"))
	})
}

func TestAPIChildEnsurer(t *testing.T) {
	t.Parallel()

	echo := solution.PluginDependency{Name: "echo", Kind: solution.PluginKindProvider, Version: "1.0.0"}
	resolve := func(_ context.Context, deps []solution.PluginDependency) ([]catalog.ArtifactInfo, error) {
		out := make([]catalog.ArtifactInfo, len(deps))
		for i := range deps {
			out[i] = resolvedInfo("cat", "1.0.0")
		}
		return out, nil
	}
	newOpts := func(t *testing.T, prefetch PrefetchFunc) APIChildRegistryOptions {
		t.Helper()
		shared := provider.NewCompositeRegistry()
		registerEcho(t, shared)
		return APIChildRegistryOptions{
			Shared:         shared,
			Resolver:       fakeAliasResolver{},
			ResolvePlugins: resolve,
			Prefetch:       prefetch,
			Mode:           LockModeBestEffort,
		}
	}

	t.Run("prefetches the child's resolved plugins", func(t *testing.T) {
		t.Parallel()
		var got []solution.PluginDependency
		ensure := APIChildEnsurer(newOpts(t, func(_ context.Context, deps []solution.PluginDependency) error {
			got = append(got, deps...)
			return nil
		}))
		require.NoError(t, ensure(t.Context(), solReferencing([]string{"echo"}, echo), nil))
		require.Len(t, got, 1)
		assert.Equal(t, "echo", got[0].Name)
		assert.Equal(t, "cat", got[0].Catalog)
	})

	t.Run("nil prefetch only resolves", func(t *testing.T) {
		t.Parallel()
		ensure := APIChildEnsurer(newOpts(t, nil))
		require.NoError(t, ensure(t.Context(), solReferencing([]string{"echo"}, echo), nil))
	})

	t.Run("prefetch error", func(t *testing.T) {
		t.Parallel()
		boom := errors.New("denied")
		ensure := APIChildEnsurer(newOpts(t, func(context.Context, []solution.PluginDependency) error { return boom }))
		err := ensure(t.Context(), solReferencing([]string{"echo"}, echo), nil)
		require.ErrorIs(t, err, boom)
		assert.ErrorContains(t, err, "prefetching plugins")
	})

	t.Run("missing shared registry", func(t *testing.T) {
		t.Parallel()
		ensure := APIChildEnsurer(APIChildRegistryOptions{Resolver: fakeAliasResolver{}})
		require.ErrorIs(t, ensure(t.Context(), solReferencing(nil), nil), errNilCompositeRegistry)
	})
}

func TestRootScope(t *testing.T) {
	t.Parallel()

	sol := &solution.Solution{}
	lock := &bundler.LockFile{Version: bundler.LockFileVersion}
	builtinBuild := solutionprovider.ChildRegistryBuilder(func(context.Context, *solution.Solution, *bundler.LockFile) (execute.ProviderLookup, func(), error) {
		return nil, func() {}, errors.New("builtin")
	})
	override := solutionprovider.ChildRegistryBuilder(func(context.Context, *solution.Solution, *bundler.LockFile) (execute.ProviderLookup, func(), error) {
		return nil, func() {}, errors.New("override")
	})

	tests := []struct {
		name            string
		ctx             context.Context
		bundleDir       string
		mode            LockMode
		wantRoot        string
		wantErrMsg      string
		wantRequireLock bool
	}{
		{name: "solution dir without bundle", ctx: context.Background(), mode: LockModeBestEffort, wantRoot: "/sol", wantErrMsg: "builtin"},
		{name: "bundle dir wins", ctx: context.Background(), bundleDir: "/bundle", mode: LockModeConstrained, wantRoot: "/bundle", wantErrMsg: "builtin", wantRequireLock: true},
		{name: "embedder override", ctx: solutionprovider.WithChildRegistryBuilder(context.Background(), override), wantRoot: "/sol", wantErrMsg: "override", wantRequireLock: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg := &prepareConfig{lockFile: lock, lockMode: tt.mode}
			s := rootScope(tt.ctx, sol, cfg, "/sol", tt.bundleDir, builtinBuild)
			assert.Same(t, sol, s.Solution)
			assert.Same(t, lock, s.Lock)
			assert.Equal(t, tt.wantRoot, s.BundleRoot)
			assert.Equal(t, tt.wantRequireLock, s.RequireLock)
			assert.NotNil(t, s.Catalog)
			require.NotNil(t, s.Settings)
			assert.Contains(t, s.Settings(sol), hostMetadataSettingsKey)
			_, _, err := s.Build(context.Background(), sol, nil)
			assert.EqualError(t, err, tt.wantErrMsg)
		})
	}
}

func TestLazyCatalogResolver(t *testing.T) {
	t.Parallel()

	calls := 0
	want := &bundler.MockSolutionResolver{}
	get := lazyCatalogResolver(func(context.Context) (bundler.SolutionResolver, error) {
		calls++
		return want, nil
	})
	for range 3 {
		got, err := get(t.Context())
		require.NoError(t, err)
		assert.Same(t, want, got)
	}
	assert.Equal(t, 1, calls)

	failing := lazyCatalogResolver(func(context.Context) (bundler.SolutionResolver, error) {
		return nil, errors.New("boom")
	})
	_, err := failing(t.Context())
	require.EqualError(t, err, "boom")
}

func TestNewCatalogResolver(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	r, err := newCatalogResolver(t.Context())
	require.NoError(t, err)
	assert.NotNil(t, r)
}

func TestChildSettings(t *testing.T) {
	t.Parallel()

	settings := ChildSettings(EntrypointAPI)(&solution.Solution{})
	require.Contains(t, settings, hostMetadataSettingsKey)
	assert.Contains(t, string(settings[hostMetadataSettingsKey]), EntrypointAPI)
}
