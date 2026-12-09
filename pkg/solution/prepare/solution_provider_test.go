// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package prepare

import (
	"context"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/solutionprovider"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type fakeChildAcquirePool struct{}

func (fakeChildAcquirePool) EnsureAndAcquire(_ context.Context, deps []solution.PluginDependency) (*plugin.Acquisition, error) {
	return plugin.NewAcquisition(deps, nil), nil
}

func TestAttachSolutionProviderContext(t *testing.T) {
	t.Parallel()

	newReg := func(t *testing.T) *provider.Registry {
		t.Helper()
		reg := provider.NewRegistry()
		require.NoError(t, reg.Register(&mockProvider{name: "static"}))
		require.NoError(t, reg.Register(&mockProvider{name: "exec"}))
		return reg
	}
	baseCtx := func() context.Context {
		cfg := &config.Config{}
		cfg.Settings.DisableOfficialProviders = true
		return config.WithConfig(context.Background(), cfg)
	}

	t.Run("without server pool attaches registry and loader only", func(t *testing.T) {
		t.Parallel()
		reg := newReg(t)

		ctx, cleanup := AttachSolutionProviderContext(baseCtx(), SolutionProviderContextConfig{Registry: reg})
		defer cleanup()

		assert.Same(t, reg, solutionprovider.ProviderRegistryFromContext(ctx))
		assert.NotNil(t, solutionprovider.LoaderFromContext(ctx))
		assert.Nil(t, solutionprovider.ChildRuntimePolicyFromContext(ctx))
	})

	t.Run("server pool attaches a child runtime policy", func(t *testing.T) {
		t.Parallel()
		reg := newReg(t)
		composite := provider.NewCompositeRegistry()
		pool := fakeChildAcquirePool{}

		ctx, cleanup := AttachSolutionProviderContext(baseCtx(), SolutionProviderContextConfig{
			Registry:   reg,
			ServerPool: pool,
			Composite:  composite,
		})
		defer cleanup()

		policy := solutionprovider.ChildRuntimePolicyFromContext(ctx)
		require.NotNil(t, policy)
		assert.Equal(t, pool, policy.ServerPool)
		assert.Same(t, composite, policy.CompositeRegistry)
		assert.Same(t, reg, policy.PoolRegistry)
		assert.Same(t, reg, policy.FallbackRegistry)
	})

	t.Run("server pool keeps an existing child runtime policy", func(t *testing.T) {
		t.Parallel()
		existing := &solutionprovider.ChildRuntimePolicy{}
		ctx := solutionprovider.WithChildRuntimePolicy(baseCtx(), existing)

		ctx, cleanup := AttachSolutionProviderContext(ctx, SolutionProviderContextConfig{
			Registry:   newReg(t),
			ServerPool: fakeChildAcquirePool{},
		})
		defer cleanup()

		assert.Same(t, existing, solutionprovider.ChildRuntimePolicyFromContext(ctx))
	})

	t.Run("runtime policy filters the registry", func(t *testing.T) {
		t.Parallel()
		reg := newReg(t)

		ctx, cleanup := AttachSolutionProviderContext(baseCtx(), SolutionProviderContextConfig{
			Registry:      reg,
			RuntimePolicy: denyPolicy(t, "exec"),
			ServerPool:    fakeChildAcquirePool{},
		})
		defer cleanup()

		filtered := solutionprovider.ProviderRegistryFromContext(ctx)
		require.NotNil(t, filtered)
		assert.True(t, filtered.Has("static"))
		assert.False(t, filtered.Has("exec"))
		assert.True(t, reg.Has("exec"), "the caller's registry must not be mutated")
		assert.NotNil(t, solutionprovider.ChildRuntimePolicyFromContext(ctx))
	})
}
