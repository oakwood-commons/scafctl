// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package prepare

import (
	"context"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/catalog"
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
	validAcquire := func(context.Context, []solution.PluginDependency) (func(), error) {
		return func() {}, nil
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
		reg, release, err := PoolBinder(shared, nil)(context.Background(), nil, nil)
		require.NoError(t, err)
		require.Same(t, shared, reg)
		require.NotNil(t, release)
		release()
	})

	t.Run("errors when deps need pinning", func(t *testing.T) {
		t.Parallel()
		reg, release, err := PoolBinder(shared, nil)(
			context.Background(), []solution.PluginDependency{{Name: "exec"}}, nil,
		)
		require.ErrorIs(t, err, errNilAcquire)
		require.Nil(t, reg)
		require.Nil(t, release)
	})
}
