// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package prepare

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/Masterminds/semver/v3"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/official"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	acqChainCatalog   = "prod"
	acqChainVersion   = "1.4.2"
	acqOfficialPinned = "1.2.0"
)

// acquireFixture is a shared composite registry plus recording fakes for the
// pool and the catalog resolver.
type acquireFixture struct {
	shared    *provider.CompositeRegistry
	official  *official.Registry
	providers map[string]provider.Provider // "name@catalog@version" -> instance

	resolveCalls [][]solution.PluginDependency
	acquireCalls [][]solution.PluginDependency
	released     int
}

func newAcquireFixture(t *testing.T) *acquireFixture {
	t.Helper()
	f := &acquireFixture{
		shared:    provider.NewCompositeRegistry(),
		official:  official.NewRegistryFrom([]official.Provider{{Name: "exec", DefaultVersion: ">=1.0.0"}}),
		providers: map[string]provider.Provider{},
	}
	require.NoError(t, f.shared.RegisterBase(&provider.MockProvider{Name: "hostp"}))
	f.register(t, "exec", official.CatalogName, "1.0.0")
	f.register(t, "exec", official.CatalogName, acqOfficialPinned)
	f.register(t, "exec", acqChainCatalog, acqChainVersion)
	f.register(t, "echo", acqChainCatalog, acqChainVersion)
	f.register(t, "echo", acqChainCatalog, "2.0.0")
	return f
}

func (f *acquireFixture) register(t *testing.T, name, cat, version string) {
	t.Helper()
	p := &provider.MockProvider{Name: name}
	require.NoError(t, f.shared.RegisterExternal(p,
		provider.WithCatalogName(cat),
		provider.WithRegistrationVersion(semver.MustParse(version)),
	))
	f.providers[name+"@"+cat+"@"+version] = p
}

// resolve binds catalogless deps to the chain catalog.
func (f *acquireFixture) resolve(_ context.Context, deps []solution.PluginDependency) ([]catalog.ArtifactInfo, error) {
	f.resolveCalls = append(f.resolveCalls, slices.Clone(deps))
	out := make([]catalog.ArtifactInfo, len(deps))
	for i := range deps {
		out[i] = resolvedInfo(acqChainCatalog, acqChainVersion)
	}
	return out, nil
}

// acquire records deps and, like the real pool, pins any non-exact version
// (only official deps reach it unpinned) to acqOfficialPinned.
func (f *acquireFixture) acquire(_ context.Context, deps []solution.PluginDependency) (*plugin.Acquisition, error) {
	f.acquireCalls = append(f.acquireCalls, slices.Clone(deps))
	pinned := slices.Clone(deps)
	for i, dep := range pinned {
		if _, err := semver.StrictNewVersion(dep.Version); err != nil {
			pinned[i].Version = acqOfficialPinned
		}
	}
	return plugin.NewAcquisition(pinned, func() { f.released++ }), nil
}

func (f *acquireFixture) options(allowChain bool) AcquireProviderOptions {
	return AcquireProviderOptions{
		Shared:            f.shared,
		Acquire:           f.acquire,
		ResolvePlugins:    f.resolve,
		OfficialProviders: f.official,
		AllowCatalogChain: allowChain,
	}
}

func ctxWithSettings(providersDisabled, catalogDisabled bool) context.Context {
	cfg := &config.Config{}
	cfg.Settings.DisableOfficialProviders = providersDisabled
	cfg.Settings.DisableOfficialCatalog = catalogDisabled
	return config.WithConfig(context.Background(), cfg)
}

func TestAcquireProvider(t *testing.T) {
	t.Parallel()

	chainDep := func(name string) solution.PluginDependency {
		return solution.PluginDependency{Name: name, Kind: solution.PluginKindProvider, Catalog: acqChainCatalog, Version: acqChainVersion}
	}

	tests := []struct {
		name              string
		provider          string
		version           string
		allowChain        bool
		providersDisabled bool
		catalogDisabled   bool
		wantErr           error
		wantDep           solution.PluginDependency
		wantResolveCalls  int
		// wantResolveDep is the dep handed to the resolver, when called.
		wantResolveDep solution.PluginDependency
		// wantAcquireDep is the dep handed to the pool; zero means wantDep.
		wantAcquireDep solution.PluginDependency
	}{
		{
			name:           "official short name hands its default constraint to the pool",
			provider:       "exec",
			wantDep:        solution.PluginDependency{Name: "exec", Kind: solution.PluginKindProvider, Catalog: official.CatalogName, Version: acqOfficialPinned},
			wantAcquireDep: solution.PluginDependency{Name: "exec", Kind: solution.PluginKindProvider, Catalog: official.CatalogName, Version: ">=1.0.0"},
		},
		{
			name:     "official short name with an exact version skips resolution",
			provider: "exec",
			version:  "1.0.0",
			wantDep:  solution.PluginDependency{Name: "exec", Kind: solution.PluginKindProvider, Catalog: official.CatalogName, Version: "1.0.0"},
		},
		{
			name:           "official short name with latest is pinned by the pool",
			provider:       "exec",
			version:        provider.VersionLatest,
			wantDep:        solution.PluginDependency{Name: "exec", Kind: solution.PluginKindProvider, Catalog: official.CatalogName, Version: acqOfficialPinned},
			wantAcquireDep: solution.PluginDependency{Name: "exec", Kind: solution.PluginKindProvider, Catalog: official.CatalogName, Version: provider.VersionLatest},
		},
		{
			name:           "official short name ignores the chain flag",
			provider:       "exec",
			allowChain:     true,
			wantDep:        solution.PluginDependency{Name: "exec", Kind: solution.PluginKindProvider, Catalog: official.CatalogName, Version: acqOfficialPinned},
			wantAcquireDep: solution.PluginDependency{Name: "exec", Kind: solution.PluginKindProvider, Catalog: official.CatalogName, Version: ">=1.0.0"},
		},
		{
			name:             "unknown name resolves through the catalog chain",
			provider:         "echo",
			allowChain:       true,
			wantDep:          chainDep("echo"),
			wantResolveCalls: 1,
			wantResolveDep:   solution.PluginDependency{Name: "echo", Kind: solution.PluginKindProvider, Version: provider.VersionLatest},
		},
		{
			name:             "unknown name keeps the requested constraint for the chain",
			provider:         "echo",
			version:          "^1.0.0",
			allowChain:       true,
			wantDep:          chainDep("echo"),
			wantResolveCalls: 1,
			wantResolveDep:   solution.PluginDependency{Name: "echo", Kind: solution.PluginKindProvider, Version: "^1.0.0"},
		},
		{
			name:     "unknown name without the chain is not found",
			provider: "echo",
			wantErr:  ErrProviderNotFound,
		},
		{
			name:              "disabled official providers resolve through the chain as a plain short name",
			provider:          "exec",
			allowChain:        true,
			providersDisabled: true,
			wantDep:           chainDep("exec"),
			wantResolveCalls:  1,
			wantResolveDep:    solution.PluginDependency{Name: "exec", Kind: solution.PluginKindProvider, Version: provider.VersionLatest},
		},
		{
			name:              "disabled official providers without the chain fail",
			provider:          "exec",
			providersDisabled: true,
			wantErr:           official.ErrProvidersDisabled,
		},
		{
			name:             "disabled official catalog resolves through the chain",
			provider:         "exec",
			allowChain:       true,
			catalogDisabled:  true,
			wantDep:          chainDep("exec"),
			wantResolveCalls: 1,
			wantResolveDep:   solution.PluginDependency{Name: "exec", Kind: solution.PluginKindProvider, Version: provider.VersionLatest},
		},
		{
			name:            "disabled official catalog without the chain fails",
			provider:        "exec",
			catalogDisabled: true,
			wantErr:         official.ErrCatalogDisabled,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newAcquireFixture(t)
			ctx := ctxWithSettings(tt.providersDisabled, tt.catalogDisabled)

			got, err := AcquireProvider(ctx, tt.provider, tt.version, f.options(tt.allowChain))
			require.Len(t, f.resolveCalls, tt.wantResolveCalls)
			if tt.wantResolveCalls > 0 {
				assert.Equal(t, []solution.PluginDependency{tt.wantResolveDep}, f.resolveCalls[0])
			}
			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr)
				assert.Nil(t, got)
				assert.Empty(t, f.acquireCalls)
				return
			}
			require.NoError(t, err)
			require.NotNil(t, got)
			assert.False(t, got.Host)
			assert.Equal(t, tt.wantDep, got.Dep)
			wantAcquire := tt.wantAcquireDep
			if wantAcquire.Name == "" {
				wantAcquire = tt.wantDep
			}
			require.Equal(t, [][]solution.PluginDependency{{wantAcquire}}, f.acquireCalls)
			assert.Same(t, f.providers[tt.wantDep.Name+"@"+tt.wantDep.Catalog+"@"+tt.wantDep.Version], got.Provider)

			assert.Zero(t, f.released)
			got.Release()
			got.Release()
			assert.Equal(t, 1, f.released)
		})
	}
}

func TestAcquireProviderHost(t *testing.T) {
	t.Parallel()

	for _, allowChain := range []bool{false, true} {
		f := newAcquireFixture(t)
		got, err := AcquireProvider(context.Background(), "hostp", "", f.options(allowChain))
		require.NoError(t, err)
		require.True(t, got.Host)
		assert.Zero(t, got.Dep)
		want, _ := f.shared.GetBase("hostp")
		assert.Same(t, want, got.Provider)
		assert.Empty(t, f.resolveCalls)
		assert.Empty(t, f.acquireCalls)
		got.Release()
		assert.Zero(t, f.released)
	}
}

// The host tier wins over an external plugin of the same name: a host name
// never reaches the pool.
func TestAcquireProviderHostShadowsExternal(t *testing.T) {
	t.Parallel()

	f := newAcquireFixture(t)
	f.register(t, "hostp", acqChainCatalog, acqChainVersion)
	got, err := AcquireProvider(context.Background(), "hostp", acqChainVersion, f.options(true))
	require.NoError(t, err)
	require.True(t, got.Host)
	assert.Empty(t, f.acquireCalls)
}

func TestAcquireProviderPreconditions(t *testing.T) {
	t.Parallel()

	t.Run("nil shared registry", func(t *testing.T) {
		t.Parallel()
		f := newAcquireFixture(t)
		o := f.options(true)
		o.Shared = nil
		got, err := AcquireProvider(context.Background(), "echo", "", o)
		require.ErrorIs(t, err, errNilCompositeRegistry)
		assert.Nil(t, got)
	})

	t.Run("nil acquire fails once a plugin is needed", func(t *testing.T) {
		t.Parallel()
		f := newAcquireFixture(t)
		o := f.options(true)
		o.Acquire = nil
		got, err := AcquireProvider(context.Background(), "echo", "", o)
		require.ErrorIs(t, err, errNilAcquire)
		assert.Nil(t, got)
	})

	t.Run("nil acquire is fine for a host name", func(t *testing.T) {
		t.Parallel()
		f := newAcquireFixture(t)
		o := f.options(false)
		o.Acquire = nil
		got, err := AcquireProvider(context.Background(), "hostp", "", o)
		require.NoError(t, err)
		assert.True(t, got.Host)
	})

	t.Run("nil resolver fails when resolution is needed", func(t *testing.T) {
		t.Parallel()
		f := newAcquireFixture(t)
		o := f.options(true)
		o.ResolvePlugins = nil
		got, err := AcquireProvider(context.Background(), "echo", "", o)
		require.ErrorIs(t, err, errNilPluginResolver)
		assert.Nil(t, got)
		assert.Empty(t, f.acquireCalls)
	})

	t.Run("nil resolver is fine for an official name", func(t *testing.T) {
		t.Parallel()
		f := newAcquireFixture(t)
		o := f.options(false)
		o.ResolvePlugins = nil
		got, err := AcquireProvider(context.Background(), "exec", "", o)
		require.NoError(t, err)
		assert.Equal(t, acqOfficialPinned, got.Dep.Version)
		got.Release()
	})

	t.Run("nil official registry uses the default list", func(t *testing.T) {
		t.Parallel()
		f := newAcquireFixture(t)
		o := f.options(false)
		o.OfficialProviders = nil
		got, err := AcquireProvider(context.Background(), "exec", "", o)
		require.NoError(t, err)
		assert.Equal(t, official.CatalogName, got.Dep.Catalog)
		assert.Empty(t, f.resolveCalls)
		require.Len(t, f.acquireCalls, 1)
		assert.Equal(t, provider.VersionLatest, f.acquireCalls[0][0].Version)
		got.Release()
	})

	t.Run("empty official registry makes no name official", func(t *testing.T) {
		t.Parallel()
		f := newAcquireFixture(t)
		o := f.options(false)
		o.OfficialProviders = official.NewRegistryFrom(nil)
		got, err := AcquireProvider(context.Background(), "exec", "", o)
		require.ErrorIs(t, err, ErrProviderNotFound)
		assert.Nil(t, got)
	})
}

func TestAcquireProviderCheck(t *testing.T) {
	t.Parallel()

	errDenied := errors.New("denied")

	t.Run("rejection skips the pool", func(t *testing.T) {
		t.Parallel()
		f := newAcquireFixture(t)
		o := f.options(true)
		var checked []solution.PluginDependency
		o.Check = func(dep solution.PluginDependency) error {
			checked = append(checked, dep)
			return errDenied
		}
		got, err := AcquireProvider(context.Background(), "echo", "", o)
		require.ErrorIs(t, err, errDenied)
		assert.Nil(t, got)
		assert.Empty(t, f.acquireCalls)
		// The check sees the catalog-bound, pinned dependency.
		assert.Equal(t, []solution.PluginDependency{{
			Name: "echo", Kind: solution.PluginKindProvider, Catalog: acqChainCatalog, Version: acqChainVersion,
		}}, checked)
	})

	t.Run("acceptance continues to the pool", func(t *testing.T) {
		t.Parallel()
		f := newAcquireFixture(t)
		o := f.options(true)
		o.Check = func(solution.PluginDependency) error { return nil }
		got, err := AcquireProvider(context.Background(), "echo", "", o)
		require.NoError(t, err)
		assert.Len(t, f.acquireCalls, 1)
		got.Release()
	})

	t.Run("not consulted for a host name", func(t *testing.T) {
		t.Parallel()
		f := newAcquireFixture(t)
		o := f.options(true)
		o.Check = func(solution.PluginDependency) error { return errDenied }
		got, err := AcquireProvider(context.Background(), "hostp", "", o)
		require.NoError(t, err)
		assert.True(t, got.Host)
	})
}

// Every failure after the pool hands out a reference must release it.
func TestAcquireProviderReleasesOnFailure(t *testing.T) {
	t.Parallel()

	errPool := errors.New("pool exploded")

	tests := []struct {
		name         string
		acquire      func(released *int) EnsureAndAcquireFunc
		wantErr      error
		wantReleased int
	}{
		{
			name: "acquire error without an acquisition",
			acquire: func(*int) EnsureAndAcquireFunc {
				return func(context.Context, []solution.PluginDependency) (*plugin.Acquisition, error) {
					return nil, errPool
				}
			},
			wantErr: errPool,
		},
		{
			name: "acquire error with a partial acquisition",
			acquire: func(released *int) EnsureAndAcquireFunc {
				return func(_ context.Context, deps []solution.PluginDependency) (*plugin.Acquisition, error) {
					return plugin.NewAcquisition(deps, func() { (*released)++ }), errPool
				}
			},
			wantErr:      errPool,
			wantReleased: 1,
		},
		{
			name: "nil acquisition",
			acquire: func(*int) EnsureAndAcquireFunc {
				return func(context.Context, []solution.PluginDependency) (*plugin.Acquisition, error) {
					return nil, nil
				}
			},
			wantErr: plugin.ErrInvalidAcquisition,
		},
		{
			name: "mismatched acquisition",
			acquire: func(released *int) EnsureAndAcquireFunc {
				return func(context.Context, []solution.PluginDependency) (*plugin.Acquisition, error) {
					return plugin.NewAcquisition(nil, func() { (*released)++ }), nil
				}
			},
			wantErr:      plugin.ErrInvalidAcquisition,
			wantReleased: 1,
		},
		{
			name: "pinned version missing from the shared registry",
			acquire: func(released *int) EnsureAndAcquireFunc {
				return func(_ context.Context, deps []solution.PluginDependency) (*plugin.Acquisition, error) {
					pinned := slices.Clone(deps)
					pinned[0].Version = "9.9.9"
					return plugin.NewAcquisition(pinned, func() { (*released)++ }), nil
				}
			},
			wantErr:      ErrProviderNotFound,
			wantReleased: 1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newAcquireFixture(t)
			var released int
			o := f.options(true)
			o.Acquire = tt.acquire(&released)
			got, err := AcquireProvider(context.Background(), "echo", "", o)
			require.ErrorIs(t, err, tt.wantErr)
			assert.Nil(t, got)
			assert.Equal(t, tt.wantReleased, released)
		})
	}
}

// The provider is looked up at the version the pool pinned, not the newest
// registered one.
func TestAcquireProviderUsesPinnedVersion(t *testing.T) {
	t.Parallel()

	f := newAcquireFixture(t)
	o := f.options(true)
	o.Acquire = func(_ context.Context, deps []solution.PluginDependency) (*plugin.Acquisition, error) {
		pinned := slices.Clone(deps)
		pinned[0].Version = "2.0.0"
		return plugin.NewAcquisition(pinned, nil), nil
	}
	got, err := AcquireProvider(context.Background(), "echo", "", o)
	require.NoError(t, err)
	assert.Equal(t, "2.0.0", got.Dep.Version)
	assert.Same(t, f.providers["echo@"+acqChainCatalog+"@2.0.0"], got.Provider)
	got.Release()
}

func TestAcquiredProviderReleaseNil(t *testing.T) {
	t.Parallel()

	var a *AcquiredProvider
	assert.NotPanics(t, a.Release)
	assert.NotPanics(t, (&AcquiredProvider{}).Release)
}
