// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package prepare

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"

	"github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/solutionprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/executionregistry"
	"github.com/oakwood-commons/scafctl/pkg/provider/official"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/bundler"
	"github.com/oakwood-commons/scafctl/pkg/solution/execute"
	"golang.org/x/sync/singleflight"
)

// registerFetchedFunc registers fetched plugin binaries into composite and
// returns the clients it started. registerFetched is the real implementation;
// tests substitute a stub that starts no process.
type registerFetchedFunc func(ctx context.Context, composite *provider.CompositeRegistry, results []plugin.FetchResult, cfg *prepareConfig) ([]*plugin.VersionedClient, error)

func registerFetched(ctx context.Context, composite *provider.CompositeRegistry, results []plugin.FetchResult, cfg *prepareConfig) ([]*plugin.VersionedClient, error) {
	return plugin.RegisterFetchedVersionedPlugins(ctx, composite, results, cfg.pluginCfg, nil, nil, cfg.clientOpts...)
}

// childPluginLoader binds child solutions' provider plugins into the root
// run's composite registry on the CLI. RegisterFetchedVersionedPlugins always
// starts a new process, so the loader skips plugins whose
// name@version@catalog is already registered (by the root or an earlier
// child) and funnels each registration through a singleflight, so concurrent
// binds (forEach, parallel resolvers) start one process per plugin version.
// Started clients go into the run's ChildClientTracker and are killed at root
// cleanup; a child's release is a no-op because CLI runs are short.
type childPluginLoader struct {
	composite *provider.CompositeRegistry
	cfg       *prepareConfig
	tracker   *solutionprovider.ChildClientTracker
	// fetch overrides cfg.pluginFetcher.FetchPlugin (tests).
	fetch fetchPluginFunc
	// register registers fetched results into composite.
	register registerFetchedFunc

	group  singleflight.Group
	mu     sync.Mutex
	loaded map[string]struct{}
}

func newChildPluginLoader(composite *provider.CompositeRegistry, cfg *prepareConfig, tracker *solutionprovider.ChildClientTracker) *childPluginLoader {
	return &childPluginLoader{
		composite: composite,
		cfg:       cfg,
		tracker:   tracker,
		register:  registerFetched,
		loaded:    make(map[string]struct{}),
	}
}

// pluginKey identifies one registered plugin version.
func pluginKey(name, version, catalog string) string {
	return name + "@" + version + "@" + catalog
}

// registered reports whether name at the exact version is already registered
// under catalog. Deps without a catalog or with a constraint never match, so
// they are always fetched (a cache hit when already present) and resolved to
// a concrete version before the registration check.
func (l *childPluginLoader) registered(name, version, catalog string) bool {
	if catalog == "" || !isExactVersion(version) {
		return false
	}
	return l.composite.HasExternal(name,
		provider.WithCatalogName(catalog),
		provider.WithVersionOrConstraint(version),
	)
}

// bind is a ProviderBinder. It fetches the deps that are not already
// registered, backfills catalogless deps from the fetch results (so the
// execution registry routes them to the external tier), and registers each
// fetched plugin version at most once per run.
func (l *childPluginLoader) bind(ctx context.Context, deps []solution.PluginDependency, lockPlugins []bundler.LockPlugin) (*provider.CompositeRegistry, func(), error) {
	results, err := l.fetchPending(ctx, deps, lockPlugins)
	if err != nil {
		return nil, nil, err
	}
	for _, r := range results {
		if err := l.registerOnce(ctx, r); err != nil {
			return nil, nil, err
		}
	}
	return l.composite, func() {}, nil
}

// prefetch is the ensure-phase ProviderBinder: it fetches and verifies the
// deps that are not already registered into the plugin cache, and starts no
// process.
func (l *childPluginLoader) prefetch(ctx context.Context, deps []solution.PluginDependency, lockPlugins []bundler.LockPlugin) (*provider.CompositeRegistry, func(), error) {
	results, err := l.fetchPending(ctx, deps, lockPlugins)
	if err != nil {
		return nil, nil, err
	}
	plugin.ReleaseFetchResults(results)
	return l.composite, func() {}, nil
}

// fetchPending fetches the deps that are not already registered and
// backfills catalogless deps from the fetch results. It returns nil when
// every dep is registered.
func (l *childPluginLoader) fetchPending(ctx context.Context, deps []solution.PluginDependency, lockPlugins []bundler.LockPlugin) ([]plugin.FetchResult, error) {
	pending := make([]int, 0, len(deps))
	for i, dep := range deps {
		if !l.registered(dep.ArtifactName(), dep.VersionConstraint(), dep.CatalogName()) {
			pending = append(pending, i)
		}
	}
	if len(pending) == 0 {
		return nil, nil
	}

	fetch := l.fetch
	if fetch == nil {
		if l.cfg.pluginFetcher == nil {
			if l.cfg.pluginFetcherErr != nil {
				return nil, fmt.Errorf("%w: %w", errNilPluginFetcher, l.cfg.pluginFetcherErr)
			}
			return nil, errNilPluginFetcher
		}
		fetch = l.cfg.pluginFetcher.FetchPlugin
	}

	toFetch := make([]solution.PluginDependency, len(pending))
	for j, i := range pending {
		toFetch[j] = deps[i]
	}
	results, err := fetchBackfillingCatalogs(ctx, toFetch, lockPlugins, fetch)
	if err != nil {
		return nil, err
	}
	for j, i := range pending {
		deps[i].Catalog = toFetch[j].Catalog
	}
	return results, nil
}

// registerOnce registers one fetched plugin version unless the root or an
// earlier bind already did. Concurrent calls for the same version share one
// registration.
func (l *childPluginLoader) registerOnce(ctx context.Context, r plugin.FetchResult) error {
	key := pluginKey(r.Name, r.Version, r.Catalog)
	_, err, _ := l.group.Do(key, func() (any, error) {
		l.mu.Lock()
		_, done := l.loaded[key]
		l.mu.Unlock()
		if done || l.registered(r.Name, r.Version, r.Catalog) {
			return nil, nil
		}
		vClients, err := l.register(ctx, l.composite, []plugin.FetchResult{r}, l.cfg)
		if err != nil {
			return nil, fmt.Errorf("registering fetched plugins: %w", err)
		}
		if l.tracker != nil {
			l.tracker.AddVersioned(vClients...)
		}
		l.mu.Lock()
		l.loaded[key] = struct{}{}
		l.mu.Unlock()
		return nil, nil
	})
	return err
}

// cliChildRegistryBuilder returns the CLI per-call ChildRegistryBuilder: each
// child resolves its provider dependencies against its own scoped lock, with
// the same rules as the root (buildExecutionRegistryCLI), and binds them into
// the root's composite through loader.
func cliChildRegistryBuilder(composite *provider.CompositeRegistry, cfg *prepareConfig, loader *childPluginLoader) solutionprovider.ChildRegistryBuilder {
	return func(ctx context.Context, child *solution.Solution, lock *bundler.LockFile) (execute.ProviderLookup, func(), error) {
		execReg, release, err := buildCLIChildRegistry(ctx, child, lock, composite, cfg, loader.bind)
		if err != nil {
			return nil, nil, err
		}
		return execReg, release, nil
	}
}

// cliChildEnsurer returns the CLI ChildEnsurer: each child's provider
// dependencies are resolved exactly as cliChildRegistryBuilder resolves them,
// then fetched into the plugin cache without registering or starting them.
func cliChildEnsurer(composite *provider.CompositeRegistry, cfg *prepareConfig, loader *childPluginLoader) solutionprovider.ChildEnsurer {
	return func(ctx context.Context, child *solution.Solution, lock *bundler.LockFile) error {
		_, _, err := buildCLIChildRegistry(ctx, child, lock, composite, cfg, loader.prefetch)
		return err
	}
}

// buildCLIChildRegistry resolves child's provider dependencies against its
// scoped lock with the root's CLI rules and binds them with binder.
func buildCLIChildRegistry(
	ctx context.Context,
	child *solution.Solution,
	lock *bundler.LockFile,
	composite *provider.CompositeRegistry,
	cfg *prepareConfig,
	binder ProviderBinder,
) (*executionregistry.ExecutionRegistry[solution.PluginDependency], func(), error) {
	return buildExecutionRegistry(
		ctx, child, cfg.lockMode, lock, pluginCatalogResolver(ctx, cfg.pluginFetcher),
		executionRegistryStrategy{
			isHostProvided: composite.HasBase,
			bindCatalogs:   noopCatalogBinder,
			binder:         binder,
			official:       official.NewView(cfg.officialProviders, config.FromContext(ctx)),
			strict:         cfg.strict,
		},
	)
}

// poolChildRegistryBuilder returns the ChildRegistryBuilder for pool mode
// (long-lived servers on the flat plugin.Pool, e.g. MCP). It mirrors the
// root's pool path: the child's dependencies are acquired from the shared pool
// for the child's duration and looked up in the flat registry. The flat
// registry holds one version per name, so the scoped lock is not consulted.
// A child that references a pool-loaded plugin without declaring it also
// acquires that plugin at its current version, so a concurrent replacement
// cannot swap it mid-run.
func poolChildRegistryBuilder(reg *provider.Registry, cfg *prepareConfig) solutionprovider.ChildRegistryBuilder {
	return func(ctx context.Context, child *solution.Solution, _ *bundler.LockFile) (execute.ProviderLookup, func(), error) {
		deps, err := providerPoolDeps(ctx, child, reg, cfg)
		if err != nil {
			return nil, nil, err
		}
		deps = appendPoolOwnedDeps(deps, child, reg, cfg.pluginPool)
		release, err := cfg.pluginPool.EnsureAndAcquire(ctx, deps)
		if err != nil {
			return nil, nil, fmt.Errorf("ensuring provider plugins via pool: %w", err)
		}
		if release == nil {
			release = func() {}
		}
		return reg, release, nil
	}
}

// poolChildEnsurer returns the ChildEnsurer for pool mode: each child's
// provider dependencies are policy-checked and downloaded by the shared pool
// without spawning them.
func poolChildEnsurer(reg *provider.Registry, cfg *prepareConfig) solutionprovider.ChildEnsurer {
	return func(ctx context.Context, child *solution.Solution, _ *bundler.LockFile) error {
		deps, err := providerPoolDeps(ctx, child, reg, cfg)
		if err != nil {
			return err
		}
		if err := cfg.pluginPool.Prefetch(ctx, deps); err != nil {
			return fmt.Errorf("prefetching provider plugins via pool: %w", err)
		}
		return nil
	}
}

// appendPoolOwnedDeps appends a dependency, pinned to the loaded version, for
// each provider sol references that is not already in deps and whose instance
// in reg is owned by pool.
func appendPoolOwnedDeps(deps []solution.PluginDependency, sol *solution.Solution, reg *provider.Registry, pool *plugin.Pool) []solution.PluginDependency {
	if reg == nil || pool == nil {
		return deps
	}
	seen := make(map[string]struct{}, len(deps))
	for _, d := range deps {
		seen[d.LocalName()] = struct{}{}
	}
	for _, name := range sol.ReferencedProviderNames() {
		prov, ok := reg.Get(name)
		if !ok {
			continue
		}
		dep, owned := pool.OwnsProviderInstance(prov)
		if !owned {
			continue
		}
		if _, dup := seen[dep.LocalName()]; dup {
			continue
		}
		seen[dep.LocalName()] = struct{}{}
		deps = append(deps, dep)
	}
	return deps
}

// APIChildRegistryOptions configures APIChildRegistryBuilder. The fields are
// the root request's BuildExecutionRegistryAPI collaborators, so children bind
// against the same shared composite, catalogs, official list and pool.
type APIChildRegistryOptions struct {
	// Shared is the server's shared composite registry. Required.
	Shared *provider.CompositeRegistry
	// Resolver maps registries to catalog names. Required.
	Resolver RegistryAliasResolver
	// OfficialProviders is the official provider list; nil uses the default.
	OfficialProviders *official.Registry
	// ResolvePlugins binds short-name deps to a catalog and version; nil
	// fails only for deps that need upstream resolution.
	ResolvePlugins ResolvePluginsFunc
	// Acquire pins each child's plugins in the version pool for the child's
	// duration (wrap it to apply a deny policy). Nil is valid only when no
	// child declares external plugins.
	Acquire EnsureAndAcquireFunc
	// Prefetch downloads and verifies each child's plugins without starting
	// them, for the up-front ensure (wrap it to apply a deny policy). Nil
	// skips the download; dependency resolution and lock checks still run.
	Prefetch PrefetchFunc
	// Mode is the lock mode; the zero value uses the default mode.
	Mode LockMode
	// Wrap, when set, wraps each child's execution registry (for example to
	// sandbox providers and apply a deny policy). Nil returns it unwrapped.
	Wrap func(*executionregistry.ExecutionRegistry[solution.PluginDependency]) execute.ProviderLookup
}

// APIChildRegistryBuilder returns the API server's ChildRegistryBuilder. Each
// child is resolved against its scoped lock with BuildExecutionRegistryAPI,
// whose PoolBinder acquires references in the shared version pool (one process
// per name@version across scopes); the returned release drops them when the
// child finishes.
func APIChildRegistryBuilder(opts APIChildRegistryOptions) solutionprovider.ChildRegistryBuilder {
	return func(ctx context.Context, child *solution.Solution, lock *bundler.LockFile) (execute.ProviderLookup, func(), error) {
		execReg, release, err := BuildExecutionRegistryAPI(
			ctx, child, opts.Shared, opts.Resolver, opts.OfficialProviders,
			opts.ResolvePlugins, opts.Acquire, opts.Mode.OrDefault(), lock,
		)
		if err != nil {
			return nil, nil, err
		}
		if opts.Wrap != nil {
			return opts.Wrap(execReg), release, nil
		}
		return execReg, release, nil
	}
}

// APIChildEnsurer returns the API server's ChildEnsurer: each child's provider
// dependencies are resolved exactly as APIChildRegistryBuilder resolves them,
// then passed to opts.Prefetch. No plugin is acquired or started.
func APIChildEnsurer(opts APIChildRegistryOptions) solutionprovider.ChildEnsurer {
	return func(ctx context.Context, child *solution.Solution, lock *bundler.LockFile) error {
		if opts.Shared == nil {
			return errNilCompositeRegistry
		}
		_, _, err := buildExecutionRegistryAPI(
			ctx, child, opts.Shared, opts.Resolver, opts.OfficialProviders,
			opts.ResolvePlugins, prefetchBinder(opts.Shared, opts.Prefetch), opts.Mode.OrDefault(), lock,
		)
		return err
	}
}

// PrefetchFunc downloads and verifies the plugin artifacts of deps without
// starting any process. *plugin.Pool.Prefetch and *plugin.VersionPool.Prefetch
// satisfy it.
type PrefetchFunc func(ctx context.Context, deps []solution.PluginDependency) error

// prefetchBinder is the ensure-phase ProviderBinder for pools: it hands the
// deps to prefetch (when set) and binds nothing.
func prefetchBinder(composite *provider.CompositeRegistry, prefetch PrefetchFunc) ProviderBinder {
	return func(ctx context.Context, deps []solution.PluginDependency, _ []bundler.LockPlugin) (*provider.CompositeRegistry, func(), error) {
		if len(deps) > 0 && prefetch != nil {
			if err := prefetch(ctx, deps); err != nil {
				return nil, nil, fmt.Errorf("prefetching plugins: %w", err)
			}
		}
		return composite, func() {}, nil
	}
}

// rootScope returns the solution scope prepare attaches for the root solution:
// the solution, its effective lock, the directory its bundle-relative paths
// resolve against, the child registry builder, a lazy solution catalog
// resolver, the lock policy, and the per-solution settings for children. An
// embedder builder on ctx replaces build.
func rootScope(ctx context.Context, sol *solution.Solution, cfg *prepareConfig, solutionDir, bundleDir string, build solutionprovider.ChildRegistryBuilder) *solutionprovider.Scope {
	if override := solutionprovider.ChildRegistryBuilderFromContext(ctx); override != nil {
		build = override
	}
	root := bundleDir
	if root == "" {
		root = solutionDir
	}
	return &solutionprovider.Scope{
		Solution:    sol,
		Lock:        cfg.effectiveLockFile(),
		BundleRoot:  root,
		Build:       build,
		Catalog:     lazyCatalogResolver(newCatalogResolver),
		RequireLock: cfg.lockMode.OrDefault() != LockModeBestEffort,
		Settings:    ChildSettings(hostEntrypoint(cfg)),
	}
}

// ChildSettings returns a Scope.Settings function that builds each child's
// per-solution execution settings for the host entrypoint.
func ChildSettings(entrypoint string) func(*solution.Solution) map[string]json.RawMessage {
	return func(child *solution.Solution) map[string]json.RawMessage {
		return buildPerSolutionSettings(entrypoint, child)
	}
}

// lazyCatalogResolver returns a Scope.Catalog function that builds the
// resolver with build on first use and reuses it (or its error) for the rest
// of the run.
func lazyCatalogResolver(build func(ctx context.Context) (bundler.SolutionResolver, error)) func(ctx context.Context) (bundler.SolutionResolver, error) {
	var (
		once sync.Once
		r    bundler.SolutionResolver
		err  error
	)
	return func(ctx context.Context) (bundler.SolutionResolver, error) {
		once.Do(func() { r, err = build(ctx) })
		return r, err
	}
}

// newCatalogResolver builds the solution resolver over the configured catalog
// chain (local catalog first) that catalog children are fetched with.
func newCatalogResolver(ctx context.Context) (bundler.SolutionResolver, error) {
	lgr := *logger.FromContext(ctx)
	local, err := catalog.NewLocalCatalog(lgr)
	if err != nil {
		return nil, fmt.Errorf("opening local catalog: %w", err)
	}
	chain, err := catalog.BuildCatalogChain(config.FromContext(ctx), auth.RegistryFromContext(ctx), lgr, catalog.WithLocalCatalog(local))
	if err != nil {
		return nil, fmt.Errorf("building solution catalog chain: %w", err)
	}
	adapter, err := bundler.NewCatalogChainAdapter(chain, local)
	if err != nil {
		return nil, fmt.Errorf("building solution catalog resolver: %w", err)
	}
	return adapter, nil
}
