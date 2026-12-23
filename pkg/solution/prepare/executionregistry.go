// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package prepare

import (
	"context"
	"errors"
	"fmt"

	"github.com/oakwood-commons/scafctl/pkg/catalog/catalogindex"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/solutionprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/executionregistry"
	"github.com/oakwood-commons/scafctl/pkg/provider/official"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/bundler"
	"golang.org/x/sync/errgroup"
)

// EnsureAndAcquireFunc loads every plugin dependency in deps and pins a
// reference on each for the duration of a unit of work. The returned
// Acquisition carries deps index-aligned with the input, with each acquired
// provider pinned to the exact version that was loaded, and must be released
// when the caller is done (typically via defer). Both
// *plugin.Pool.EnsureAndAcquire and *plugin.VersionPool.EnsureAndAcquire
// satisfy this signature, so a caller can pass the method value directly.
// Passing nil is valid only when there are no external plugins to pin;
// PoolBinder errors with errNilAcquire if a nil acquire is reached with a
// non-empty dependency set.
type EnsureAndAcquireFunc func(ctx context.Context, deps []solution.PluginDependency) (*plugin.Acquisition, error)

// fetchPluginFunc fetches a single plugin dependency. *plugin.Fetcher.FetchPlugin
// satisfies this signature, so callers pass the method value directly and tests
// can pass a stub.
type fetchPluginFunc func(ctx context.Context, dep solution.PluginDependency, lockPlugins []bundler.LockPlugin) (plugin.FetchResult, error)

// fetchDependencies fetches each dependency individually, returning the fetch
// results in the same order as deps. The positional correspondence is
// guaranteed: out[i] is the result for deps[i], so callers can pair results back
// to dependencies by index without carrying the dependency alongside each
// result. Fetches run concurrently, bounded by limit (zero or negative uses
// settings.DefaultFetchConcurrency); if any fetch fails, the first error is
// returned and partial results are discarded.
func fetchDependencies(
	ctx context.Context,
	deps []solution.PluginDependency,
	lockPlugins []bundler.LockPlugin,
	limit int,
	fetch fetchPluginFunc,
) ([]plugin.FetchResult, error) {
	if limit <= 0 {
		limit = settings.DefaultFetchConcurrency
	}
	out := make([]plugin.FetchResult, len(deps))
	g, ctx := errgroup.WithContext(ctx)
	g.SetLimit(limit)
	for i, dep := range deps {
		g.Go(func() error {
			res, err := fetch(ctx, dep, lockPlugins)
			if err != nil {
				return fmt.Errorf("fetching %s: %w", dep.DisplayName(), err)
			}
			out[i] = res
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}
	return out, nil
}

// fetchAndRegisterIntoComposite fetches plugin dependencies and registers them
// into the composite registry's external (versioned) tier. Before fetching it
// records the indexes of deps that arrive without a catalog, then -- relying on
// the positional order guaranteed by fetchDependencies -- backfills each such
// dep's Catalog from its fetch result before registration. deps is mutated in
// place, so on return every dep that could be resolved carries a concrete
// catalog and callers keying on it (e.g. the execution-registry resolution map)
// route to the external tier. lockPlugins are the lock entries the fetcher may
// use. Returns the fetch results (deps-order) and the versioned clients
// started during registration.
func fetchAndRegisterIntoComposite(
	ctx context.Context,
	composite *provider.CompositeRegistry,
	deps []solution.PluginDependency,
	lockPlugins []bundler.LockPlugin,
	cfg *prepareConfig,
) ([]plugin.FetchResult, []*plugin.VersionedClient, error) {
	// Record which deps arrive catalogless so we can backfill the resolved
	// catalog after fetch (positional order is guaranteed by fetchDependenciesV2).
	catalogless := make([]int, 0, len(deps))
	for i, dep := range deps {
		if dep.CatalogName() == "" {
			catalogless = append(catalogless, i)
		}
	}

	runtimePolicy, policyErr := solutionprovider.ResolveRuntimeProviderPolicy(ctx, config.FromContext(ctx), cfg.officialProviders)
	if policyErr != nil {
		return nil, nil, policyErr
	}
	fetchCtx := ctx
	if runtimePolicy != nil && runtimePolicy.HasRestrictions() {
		if len(runtimePolicy.AllowedCatalogs()) > 0 {
			allowedIdx := catalogindex.FromConfig(config.FromContext(ctx)).WithAllowed(runtimePolicy.AllowedCatalogs())
			fetchCtx = catalogindex.WithIndex(fetchCtx, catalogindex.FromContext(ctx).Layer(allowedIdx))
		}
		fetchCtx = plugin.WithFetchedPluginCheck(fetchCtx, runtimePolicy.CheckFetchedPlugin)
	}

	fetchResults, fetchErr := fetchDependencies(fetchCtx, deps, lockPlugins, cfg.pluginFetcher.FetchConcurrency(), cfg.pluginFetcher.FetchPlugin)
	if fetchErr != nil {
		return nil, nil, fmt.Errorf("auto-fetching plugins: %w", fetchErr)
	}

	// Backfill the resolved catalog onto each catalogless dep before
	// registration so downstream routing keys on the concrete catalog.
	for _, i := range catalogless {
		if i < len(fetchResults) && i < len(deps) && fetchResults[i].Catalog != "" {
			deps[i].Catalog = fetchResults[i].Catalog
		}
	}

	if runtimePolicy != nil && runtimePolicy.HasRestrictions() {
		for i := range fetchResults {
			var dep solution.PluginDependency
			if i < len(deps) {
				dep = deps[i]
			}
			if err := runtimePolicy.CheckFetchedPlugin(dep, fetchResults[i]); err != nil {
				for j := range fetchResults {
					if fetchResults[j].Release != nil {
						fetchResults[j].Release()
					}
				}
				return nil, nil, err
			}
		}
	}

	vClients, regErr := plugin.RegisterFetchedVersionedPlugins(
		ctx, composite, fetchResults, cfg.pluginCfg, nil, nil, cfg.clientOpts...,
	)
	if regErr != nil {
		return nil, nil, fmt.Errorf("registering fetched plugins: %w", regErr)
	}

	return fetchResults, vClients, nil
}

// Boundary preconditions for the execution-registry wrappers. Each wrapper is
// the single point where its collaborators cross from "not guaranteed" to
// "guaranteed": it validates them here, unconditionally, so every stage
// downstream (and each injected binder) may trust them without re-checking.
// They are package-level sentinels so callers and tests can assert with
// errors.Is.
var (
	errNilAliasResolver     = errors.New("prepare: registry alias resolver is required")
	errNilPrepareConfig     = errors.New("prepare: prepare config is required")
	errNilPluginFetcher     = errors.New("prepare: plugin fetcher is required")
	errNilCompositeRegistry = errors.New("prepare: provider registry is required")
	errNilPluginResolver    = errors.New("prepare: plugin resolver is required")
	errNilAcquire           = errors.New("prepare: plugin acquire function is required")
)

// buildExecutionRegistryCLI is the fetch-path wrapper: it supplies no plugin
// resolver (noopCatalogBinder) so declared non-official short-name deps stay
// catalogless and learn their catalog from fetch results (official short names
// are already bound to the official catalog), and binds providers with
// FetchBinder, which builds a fresh composite off reg and fetches + registers
// the external plugins (declared, and implicit official ones from
// cfg.officialProviders). The returned cleanup kills the versioned clients
// started during registration.
//
// It validates its fetch-path collaborators up front: cfg, reg, and resolver
// must all be present before the pipeline runs. The plugin fetcher is validated
// lazily by FetchBinder at the point of use, so builtin-only and pure-CEL
// solutions (which never fetch) do not require one.
func buildExecutionRegistryCLI(
	ctx context.Context,
	sol *solution.Solution,
	composite *provider.CompositeRegistry,
	resolver RegistryAliasResolver,
	cfg *prepareConfig,
) (*executionregistry.ExecutionRegistry[solution.PluginDependency], func(), error) {
	if cfg == nil {
		return nil, nil, errNilPrepareConfig
	}
	if composite == nil {
		return nil, nil, errNilCompositeRegistry
	}
	if resolver == nil {
		return nil, nil, errNilAliasResolver
	}
	isHostProvided := func(s string) bool {
		return composite.HasBase(s)
	}
	return buildExecutionRegistry(
		ctx, sol, cfg.lockMode, cfg.effectiveLockFile(), resolver,
		executionRegistryStrategy{
			isHostProvided: isHostProvided,
			bindCatalogs:   noopCatalogBinder,
			binder:         FetchBinder(composite, cfg),
			official:       official.NewView(cfg.officialProviders, config.FromContext(ctx)),
			strict:         cfg.strict,
		},
	)
}

// buildExecutionRegistryAPI is the pool-path wrapper: it supplies a real batch
// plugin resolver so every short-name dep is bound to a concrete catalog and
// version before the pool sees it, and binds providers with PoolBinder, which
// acquires references on the shared composite. The returned cleanup releases
// those references.
//
// It validates its pool-path collaborators up front: shared and resolver must
// be present before the pipeline runs. pluginResolver and acquire are both
// optional and validated lazily at the point of use: pluginResolver defaults to
// poisonPluginResolver (which fails only if a catalogless dep actually needs
// upstream resolution), and acquire is only required by
// PoolBinder when there are external plugins to pin, so builtin-only and
// pure-CEL solutions may omit both.
//
// officialProviders is the official provider list; nil uses the default
// list. The config on ctx narrows it: settings.disableOfficialProviders turns
// off implicit resolution and settings.disableOfficialCatalog disables the
// official catalog. Pass an empty registry to make no provider official, so
// every external provider must be declared in bundle.plugins.
func BuildExecutionRegistryAPI(
	ctx context.Context,
	sol *solution.Solution,
	shared *provider.CompositeRegistry,
	resolver RegistryAliasResolver,
	officialProviders *official.Registry,
	pluginResolver ResolvePluginsFunc,
	acquire EnsureAndAcquireFunc,
	mode LockMode,
	lock *bundler.LockFile,
) (*executionregistry.ExecutionRegistry[solution.PluginDependency], func(), error) {
	if shared == nil {
		return nil, nil, errNilCompositeRegistry
	}
	if resolver == nil {
		return nil, nil, errNilAliasResolver
	}
	if pluginResolver == nil {
		pluginResolver = poisonPluginResolver
	}
	isHostProvided := func(s string) bool {
		return shared.HasBase(s)
	}
	return buildExecutionRegistry(
		ctx, sol, mode, lock, resolver,
		executionRegistryStrategy{
			isHostProvided: isHostProvided,
			bindCatalogs:   registryCatalogBinder(pluginResolver),
			binder:         PoolBinder(shared, acquire),
			official:       official.NewView(officialProviders, config.FromContext(ctx)),
		},
	)
}
