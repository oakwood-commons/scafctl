// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package prepare

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/oakwood-commons/scafctl/pkg/catalog/catalogindex"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/solutionprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/official"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
)

// ResolveProviderRequest holds the parameters for resolving, fetching,
// verifying, and registering a single provider plugin by name and optional
// version selector.
type ResolveProviderRequest struct {
	// Name is the provider name to resolve (required).
	Name string

	// Version is an optional exact version or semver constraint (e.g. "0.5.0").
	// When empty, official providers use their DefaultVersion ("latest") and
	// third-party providers resolve the newest eligible version.
	Version string

	// BinaryName overrides settings.BinaryNameFromContext(ctx) when non-empty.
	BinaryName string

	// Registry is the target provider registry where fetched plugins are
	// registered (required).
	Registry *provider.Registry

	// PluginConfig is optional host configuration sent to registered providers.
	// When nil, a default ProviderConfig carrying the resolved BinaryName is
	// constructed. Host runtime metadata and httpClient SSRF settings from ctx
	// are injected into a cloned copy so req.PluginConfig is never mutated.
	PluginConfig *plugin.ProviderConfig

	// ClientOpts are extra options passed when spawning the plugin client.
	// Configured gRPC message size limits and host auth callbacks from ctx are
	// appended automatically when ClientOpts is empty.
	ClientOpts []plugin.ClientOption

	// FetcherOverrides supplies optional overrides for BuildPluginFetcherWithConfig.
	// BinaryName and ExcludeOfficialCatalog are populated automatically when unset.
	FetcherOverrides PluginFetcherOverrides
}

// ResolveProviderResult reports the outcome of ResolveProviderPlugin.
type ResolveProviderResult struct {
	// Clients holds the started plugin clients; the caller must terminate them
	// via plugin.KillAll when finished.
	Clients []*plugin.Client

	// Fetch holds resolution metadata (Version, Catalog, FromCache, Digest,
	// Signature) for the resolved plugin binary. Fetch.Release is always nil
	// because any cache pin is released once the subprocess has started.
	Fetch plugin.FetchResult

	// IsOfficial reports whether Name matched an entry in the official provider
	// registry on ctx.
	IsOfficial bool
}

// PolicyFilteredRegistry returns builtin.DefaultRegistry filtered by the active
// runtime provider policy resolved from ctx.
func PolicyFilteredRegistry(ctx context.Context) (*provider.Registry, error) {
	policy, err := solutionprovider.ResolveRuntimeProviderPolicy(ctx, config.FromContext(ctx), official.RegistryFromContext(ctx))
	if err != nil {
		return nil, err
	}
	baseReg, err := builtin.DefaultRegistry(ctx)
	if err != nil {
		return nil, err
	}
	if policy != nil && policy.HasRestrictions() {
		return policy.FilterRegistry(baseReg), nil
	}
	return baseReg, nil
}

// ResolveProviderDependency constructs the PluginDependency for a provider name
// and optional version selector. Official providers (present in
// official.RegistryFromContext(ctx)) map through Provider.ToPluginDependency
// with Version overridden when non-empty; non-official names produce a provider
// PluginDependency carrying name and version directly.
func ResolveProviderDependency(ctx context.Context, name, version string) (solution.PluginDependency, bool) {
	if officialReg := official.RegistryFromContext(ctx); officialReg != nil {
		if p, ok := officialReg.Get(name); ok {
			dep := p.ToPluginDependency()
			if version != "" {
				dep.Version = version
			}
			return dep, true
		}
	}
	return solution.PluginDependency{
		Name:    name,
		Kind:    solution.PluginKindProvider,
		Version: version,
	}, false
}

// ResolveProviderPlugin resolves, verifies, caches, and registers a provider
// plugin (official or third-party, unversioned or version-pinned) through the
// canonical plugin Fetcher.
//
// Official providers consult the full configured catalog chain (local,
// user-configured remotes, and official). Non-official providers omit the
// built-in official catalog from the chain so unknown or third-party names
// consult only the local catalog, user-configured remote catalogs, and the
// local plugin cache without unintended network calls to the official registry.
func ResolveProviderPlugin(ctx context.Context, req ResolveProviderRequest) (*ResolveProviderResult, error) {
	if req.Registry == nil {
		return nil, fmt.Errorf("provider registry is required")
	}

	dep, isOfficial := ResolveProviderDependency(ctx, req.Name, req.Version)

	runtimePolicy, policyErr := solutionprovider.ResolveRuntimeProviderPolicy(ctx, config.FromContext(ctx), official.RegistryFromContext(ctx))
	if policyErr != nil {
		return nil, policyErr
	}
	if runtimePolicy != nil && runtimePolicy.HasRestrictions() {
		if err := runtimePolicy.CheckPluginDependency(dep); err != nil {
			return nil, err
		}
	}

	if lgr := logger.FromContext(ctx); lgr != nil {
		if isOfficial {
			lgr.V(0).Info("auto-resolving official provider", "provider", req.Name, "version", dep.Version)
		} else {
			lgr.V(1).Info("resolving provider plugin", "provider", req.Name, "version", dep.Version)
		}
	}

	binName := req.BinaryName
	if binName == "" && req.PluginConfig != nil && req.PluginConfig.BinaryName != "" {
		binName = req.PluginConfig.BinaryName
	}
	if binName == "" {
		binName = settings.BinaryNameFromContext(ctx)
	}

	overrides := req.FetcherOverrides
	if overrides.BinaryName == "" {
		overrides.BinaryName = binName
	}
	if !isOfficial {
		overrides.ExcludeOfficialCatalog = true
	}
	if runtimePolicy != nil && len(runtimePolicy.AllowedCatalogs()) > 0 {
		if len(overrides.AllowedCatalogs) == 0 {
			overrides.AllowedCatalogs = runtimePolicy.AllowedCatalogs()
		}
		if len(overrides.ChainAllowedCatalogs) == 0 {
			overrides.ChainAllowedCatalogs = runtimePolicy.AllowedCatalogs()
		}
	}

	fetcher, err := BuildPluginFetcherWithConfig(ctx, overrides)
	if err != nil {
		return nil, fmt.Errorf("building plugin fetcher: %w", err)
	}

	fetchCtx := ctx
	if runtimePolicy != nil && runtimePolicy.HasRestrictions() {
		if len(runtimePolicy.AllowedCatalogs()) > 0 {
			allowedIdx := catalogindex.FromConfig(config.FromContext(ctx)).WithAllowed(runtimePolicy.AllowedCatalogs())
			fetchCtx = catalogindex.WithIndex(fetchCtx, catalogindex.FromContext(ctx).Layer(allowedIdx))
		}
		fetchCtx = plugin.WithFetchedPluginCheck(fetchCtx, runtimePolicy.CheckFetchedPlugin)
	}

	results, err := fetcher.FetchPlugins(fetchCtx, []solution.PluginDependency{dep}, nil)
	defer func() {
		for i := range results {
			if results[i].Release != nil {
				results[i].Release()
			}
		}
	}()
	if err != nil {
		return nil, fmt.Errorf("fetching provider %q: %w", req.Name, err)
	}
	if len(results) == 0 {
		return &ResolveProviderResult{IsOfficial: isOfficial}, nil
	}

	for i := range results {
		verified, verifyErr := fetcher.VerifyCachedResult(ctx, results[i])
		if verifyErr != nil {
			return nil, fmt.Errorf("verifying cached provider %q: %w", req.Name, verifyErr)
		}
		if runtimePolicy != nil && runtimePolicy.HasRestrictions() {
			if err := runtimePolicy.CheckFetchedPlugin(dep, verified); err != nil {
				return nil, err
			}
		}
		results[i] = verified
	}

	var cfgCopy plugin.ProviderConfig
	if req.PluginConfig != nil {
		cfgCopy = *req.PluginConfig
		cfgCopy.Settings = maps.Clone(req.PluginConfig.Settings)
	}
	if cfgCopy.BinaryName == "" {
		cfgCopy.BinaryName = binName
	}
	injectHostMetadataSettings(&cfgCopy, nil)
	injectHTTPClientSettings(ctx, &cfgCopy)

	clientOpts := providerClientOptions(ctx, req.ClientOpts, dep)

	clients, err := plugin.RegisterFetchedPlugins(ctx, req.Registry, results, &cfgCopy, clientOpts...)
	if err != nil {
		return nil, fmt.Errorf("registering provider %q: %w", req.Name, err)
	}

	fetchMeta := results[0]
	fetchMeta.Release = nil

	return &ResolveProviderResult{
		Clients:    clients,
		Fetch:      fetchMeta,
		IsOfficial: isOfficial,
	}, nil
}

// providerClientOptions composes the client options a provider resolved by
// name is spawned with. When the caller supplies none it adds the configured
// gRPC message size limit and the host auth callbacks from ctx. Whatever the
// caller supplied, the plugin process gets the sanitized environment
// (widened by the operator's plugins.env.allow grants) unless the caller
// already requested it, and dep's grants (env, authHandlers, secrets). A
// provider resolved without a declaration (dep carries no grants) therefore
// receives the default-deny credential posture.
func providerClientOptions(ctx context.Context, callerOpts []plugin.ClientOption, dep solution.PluginDependency) []plugin.ClientOption {
	clientOpts := slices.Clone(callerOpts)
	if len(clientOpts) == 0 {
		if appCfg := config.FromContext(ctx); appCfg != nil && appCfg.Plugins.GRPCMaxMessageSize > 0 {
			clientOpts = append(clientOpts, plugin.WithGRPCMaxMessageSize(appCfg.Plugins.GRPCMaxMessageSize))
		}
		clientOpts = append(clientOpts, plugin.AuthClientOptsFromContext(ctx)...)
	}
	if !plugin.SanitizeEnvEnabled(clientOpts...) {
		clientOpts = append(clientOpts, plugin.ProviderClientOptions(ctx)...)
	}
	return append(clientOpts, plugin.GrantClientOptions(dep, "")...)
}
