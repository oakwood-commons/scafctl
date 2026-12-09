// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package prepare

import (
	"context"

	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/solutionprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/official"
)

// SolutionProviderContextConfig holds the host registries and plugin wiring
// needed when executing the built-in "solution" provider outside a prepared
// parent solution (such as `run provider solution` or `get provider solution -i`).
type SolutionProviderContextConfig struct {
	Registry      *provider.Registry
	RuntimePolicy *solutionprovider.RuntimeProviderPolicy
	PluginConfig  *plugin.ProviderConfig
	ClientOpts    []plugin.ClientOption
	// ServerPool, when set, acquires the provider plugins of nested solutions
	// from a long-lived host's version pool instead of fetching per call.
	ServerPool solutionprovider.ChildAcquirePool
	// Composite is the registry ServerPool registers acquired providers into.
	// Used only when ServerPool is set.
	Composite *provider.CompositeRegistry
}

// AttachSolutionProviderContext attaches the sub-solution loader, policy-filtered
// provider and official registries, plugin fetcher, child client tracker, and
// child runtime provider policy to ctx. Callers must invoke the returned cleanup
// function after provider execution completes to release any spawned child clients.
func AttachSolutionProviderContext(
	ctx context.Context,
	cfg SolutionProviderContextConfig,
) (context.Context, func()) {
	filteredReg := cfg.Registry
	if cfg.RuntimePolicy != nil {
		filteredReg = cfg.RuntimePolicy.FilterRegistry(cfg.Registry)
	}
	if solutionprovider.LoaderFromContext(ctx) == nil {
		ctx = solutionprovider.WithLoaderCtx(ctx, NewSubSolutionLoaderFromContext(ctx))
	}
	if filteredReg != nil {
		ctx = solutionprovider.WithProviderRegistry(ctx, filteredReg)
	}

	appCfg := config.FromContext(ctx)
	baseOfficial := official.RegistryFromContext(ctx)
	if baseOfficial == nil {
		if appCfg != nil && appCfg.Settings.DisableOfficialProviders {
			baseOfficial = official.NewRegistryFrom(nil)
		} else {
			baseOfficial = official.NewRegistry()
		}
	}
	filteredOfficial := baseOfficial
	if cfg.RuntimePolicy != nil {
		filteredOfficial = cfg.RuntimePolicy.FilterOfficialRegistry(baseOfficial)
	}
	ctx = solutionprovider.WithOfficialProvidersCtx(ctx, filteredOfficial)

	var provFetcher *plugin.Fetcher
	fOverrides := PluginFetcherOverrides{
		ExcludeOfficialCatalog: appCfg != nil && appCfg.Settings.DisableOfficialProviders,
	}
	if cfg.RuntimePolicy != nil && len(cfg.RuntimePolicy.AllowedCatalogs()) > 0 {
		fOverrides.AllowedCatalogs = cfg.RuntimePolicy.AllowedCatalogs()
		fOverrides.ChainAllowedCatalogs = cfg.RuntimePolicy.AllowedCatalogs()
	}
	if f, fErr := BuildPluginFetcherWithConfig(ctx, fOverrides); fErr == nil {
		provFetcher = f
		ctx = solutionprovider.WithPluginFetcherCtx(ctx, f)
	}
	if cfg.PluginConfig != nil {
		ctx = solutionprovider.WithPluginConfigCtx(ctx, cfg.PluginConfig)
	}
	if len(cfg.ClientOpts) > 0 {
		ctx = solutionprovider.WithClientOptionsCtx(ctx, cfg.ClientOpts)
	}

	childTracker := solutionprovider.NewChildClientTracker()
	ctx = solutionprovider.WithChildClientTracker(ctx, childTracker)

	if cfg.ServerPool != nil && solutionprovider.ChildRuntimePolicyFromContext(ctx) == nil {
		ctx = solutionprovider.WithChildRuntimePolicy(ctx, &solutionprovider.ChildRuntimePolicy{
			FallbackRegistry:          filteredReg,
			FallbackOfficialProviders: filteredOfficial,
			FallbackFetcher:           provFetcher,
			ServerPool:                cfg.ServerPool,
			PoolRegistry:              cfg.Registry,
			CompositeRegistry:         cfg.Composite,
		})
	}

	var childCleanup func()
	if cfg.RuntimePolicy != nil && cfg.RuntimePolicy.HasRestrictions() {
		ctx, childCleanup = solutionprovider.AttachRuntimeProviderChildPolicy(
			ctx,
			cfg.RuntimePolicy,
			filteredReg,
			filteredOfficial,
			provFetcher,
		)
	}

	cleanup := func() {
		if childCleanup != nil {
			childCleanup()
		}
		childTracker.Close()
	}
	return ctx, cleanup
}
