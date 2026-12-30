// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package prepare

import (
	"context"
	"slices"
	"testing"

	"github.com/Masterminds/semver/v3"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/stretchr/testify/require"
)

func TestBuildExecutionRegistryCLIPreconditions(t *testing.T) {
	t.Parallel()

	validResolver := fakeAliasResolver{}

	tests := []struct {
		name     string
		reg      *provider.CompositeRegistry
		resolver RegistryAliasResolver
		cfg      *prepareConfig
		wantErr  error
	}{
		{
			name:     "rejects a nil prepare config",
			reg:      provider.NewCompositeRegistry(),
			resolver: validResolver,
			cfg:      nil,
			wantErr:  errNilPrepareConfig,
		},
		{
			name:     "rejects a nil provider registry",
			reg:      nil,
			resolver: validResolver,
			cfg:      &prepareConfig{},
			wantErr:  errNilCompositeRegistry,
		},
		{
			name:     "rejects a nil alias resolver",
			reg:      provider.NewCompositeRegistry(),
			resolver: nil,
			cfg:      &prepareConfig{},
			wantErr:  errNilAliasResolver,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, _, err := buildExecutionRegistryCLI(context.Background(), nil, tt.reg, tt.resolver, tt.cfg)
			require.ErrorIs(t, err, tt.wantErr)
		})
	}
}

func TestBuildExecutionRegistryAPIPreconditions(t *testing.T) {
	t.Parallel()

	validResolver := fakeAliasResolver{}
	validPluginResolver := func(context.Context, []solution.PluginDependency) ([]catalog.ArtifactInfo, error) {
		return nil, nil
	}
	validAcquire := func(_ context.Context, deps []solution.PluginDependency) (*plugin.Acquisition, error) {
		return plugin.NewAcquisition(deps, nil), nil
	}

	tests := []struct {
		name           string
		shared         *provider.CompositeRegistry
		resolver       RegistryAliasResolver
		pluginResolver ResolvePluginsFunc
		acquire        EnsureAndAcquireFunc
		wantErr        error
	}{
		{
			name:           "rejects a nil shared composite registry",
			shared:         nil,
			resolver:       validResolver,
			pluginResolver: validPluginResolver,
			acquire:        validAcquire,
			wantErr:        errNilCompositeRegistry,
		},
		{
			name:           "rejects a nil alias resolver",
			shared:         provider.NewCompositeRegistry(),
			resolver:       nil,
			pluginResolver: validPluginResolver,
			acquire:        validAcquire,
			wantErr:        errNilAliasResolver,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, _, err := BuildExecutionRegistryAPI(context.Background(), nil, tt.shared, tt.resolver, nil, tt.pluginResolver, tt.acquire, LockModeBestEffort, nil)
			require.ErrorIs(t, err, tt.wantErr)
		})
	}
}

// poisonPluginResolver is the default injected when a caller supplies no plugin
// resolver. It must fail with errNilPluginResolver whenever it is actually
// invoked, so the deferred "need the upstream catalog" failure stays loud.
func TestPoisonPluginResolver(t *testing.T) {
	t.Parallel()

	artifacts, err := poisonPluginResolver(context.Background(), []solution.PluginDependency{{Name: "exec"}})
	require.ErrorIs(t, err, errNilPluginResolver)
	require.Nil(t, artifacts)
}

// PoolBinder treats a nil acquire lazily: it is a valid no-op when there is
// nothing to pin, but must error with errNilAcquire once a non-empty dependency
// set actually needs pinning.
func TestPoolBinderNilAcquire(t *testing.T) {
	t.Parallel()

	shared := provider.NewCompositeRegistry()

	t.Run("no deps is a valid no-op", func(t *testing.T) {
		t.Parallel()
		reg, acq, err := PoolBinder(shared, nil)(context.Background(), nil, nil)
		require.NoError(t, err)
		require.Same(t, shared, reg)
		require.NotNil(t, acq)
		acq.Release()
	})

	t.Run("errors when deps need pinning", func(t *testing.T) {
		t.Parallel()
		reg, acq, err := PoolBinder(shared, nil)(
			context.Background(), []solution.PluginDependency{{Name: "exec"}}, nil,
		)
		require.ErrorIs(t, err, errNilAcquire)
		require.Nil(t, reg)
		require.Nil(t, acq)
	})
}

// PoolBinder must reject an acquisition that violates the EnsureAndAcquire
// contract (nil, or deps not index-aligned) instead of panicking downstream,
// releasing whatever the misbehaving pool did acquire.
func TestPoolBinderInvalidAcquisition(t *testing.T) {
	t.Parallel()

	deps := []solution.PluginDependency{{Name: "exec"}}
	tests := []struct {
		name         string
		acquire      func(released *int) EnsureAndAcquireFunc
		wantReleased int
	}{
		{
			name: "nil acquisition",
			acquire: func(*int) EnsureAndAcquireFunc {
				return func(context.Context, []solution.PluginDependency) (*plugin.Acquisition, error) { return nil, nil }
			},
		},
		{
			name: "mismatched deps",
			acquire: func(released *int) EnsureAndAcquireFunc {
				return func(context.Context, []solution.PluginDependency) (*plugin.Acquisition, error) {
					return plugin.NewAcquisition(nil, func() { (*released)++ }), nil
				}
			},
			wantReleased: 1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var released int
			reg, acq, err := PoolBinder(provider.NewCompositeRegistry(), tt.acquire(&released))(context.Background(), deps, nil)
			require.ErrorIs(t, err, plugin.ErrInvalidAcquisition)
			require.Nil(t, reg)
			require.Nil(t, acq)
			require.Equal(t, tt.wantReleased, released)
		})
	}
}

// The execution registry must route on the deps the pool pinned, not the
// declared ones: a "latest" declaration resolves to the exact version the
// request acquired even when a newer version is registered in the shared
// composite.
func TestBuildExecutionRegistryAPIRoutesOnPinnedDeps(t *testing.T) {
	t.Parallel()

	const cat = "test-cat"
	shared := provider.NewCompositeRegistry()
	for _, v := range []string{"1.0.0", "2.0.0"} {
		require.NoError(t, shared.RegisterExternal(
			&provider.MockProvider{Name: "echo"},
			provider.WithCatalogName(cat),
			provider.WithRegistrationVersion(semver.MustParse(v)),
		))
	}

	echo := solution.PluginDependency{Name: "echo", Kind: solution.PluginKindProvider, Catalog: cat, Version: "latest"}
	sol := solReferencing([]string{"echo"}, echo)

	var released int
	var gotDeps []solution.PluginDependency
	acquire := func(_ context.Context, deps []solution.PluginDependency) (*plugin.Acquisition, error) {
		gotDeps = deps
		pinned := slices.Clone(deps)
		pinned[0].Version = "1.0.0"
		return plugin.NewAcquisition(pinned, func() { released++ }), nil
	}

	reg, cleanup, err := BuildExecutionRegistryAPI(
		context.Background(), sol, shared, fakeAliasResolver{}, nil, nil, acquire, LockModeBestEffort, nil,
	)
	require.NoError(t, err)
	require.Len(t, gotDeps, 1)
	require.Equal(t, "latest", gotDeps[0].Version)

	version, source, found := reg.ProviderInfo("echo")
	require.True(t, found)
	require.Equal(t, "1.0.0", version)
	require.Equal(t, cat, source)

	cleanup()
	cleanup()
	require.Equal(t, 1, released)
}

func TestBuildExecutionRegistryAPI_LegacyBuiltinAliasAndExplicitSource(t *testing.T) {
	t.Parallel()

	t.Run("legacy builtin declaration without source is ignored under strict lock mode", func(t *testing.T) {
		t.Parallel()
		shared := provider.NewCompositeRegistry()
		require.NoError(t, shared.RegisterBase(&provider.MockProvider{Name: "env"}))

		legacyEnv := solution.PluginDependency{
			Name:    "env",
			Kind:    solution.PluginKindProvider,
			Version: ">= 0.1.0",
		}
		sol := solReferencing([]string{"env"}, legacyEnv)

		reg, cleanup, err := BuildExecutionRegistryAPI(
			context.Background(), sol, shared, fakeAliasResolver{}, nil, nil, nil, LockModeStrict, nil,
		)
		require.NoError(t, err)
		defer cleanup()

		require.True(t, reg.Has("env"))
		got, _, src, found := reg.GetWithInfo("env")
		require.True(t, found)
		require.NotNil(t, got)
		require.Equal(t, provider.SourceBuiltin, src)
	})

	t.Run("explicitly sourced builtin routes to external tier instead of base", func(t *testing.T) {
		t.Parallel()
		shared := provider.NewCompositeRegistry()
		require.NoError(t, shared.RegisterBase(&provider.MockProvider{Name: "env"}))
		require.NoError(t, shared.RegisterExternal(
			&provider.MockProvider{Name: "env"},
			provider.WithCatalogName("local"),
			provider.WithRegistrationVersion(semver.MustParse("2.0.0")),
		))

		builtEnv := solution.PluginDependency{
			Name:    "env",
			Kind:    solution.PluginKindProvider,
			Version: "2.0.0",
			Source:  &solution.PluginSource{Built: true},
		}
		sol := solReferencing([]string{"env"}, builtEnv)

		acquire := func(_ context.Context, deps []solution.PluginDependency) (*plugin.Acquisition, error) {
			return plugin.NewAcquisition(deps, nil), nil
		}

		reg, cleanup, err := BuildExecutionRegistryAPI(
			context.Background(), sol, shared, fakeAliasResolver{}, nil, nil, acquire, LockModeBestEffort, nil,
		)
		require.NoError(t, err)
		defer cleanup()

		ver, src, found := reg.ProviderInfo("env")
		require.True(t, found)
		require.Equal(t, "2.0.0", ver)
		require.Equal(t, "local", src)
	})
}
