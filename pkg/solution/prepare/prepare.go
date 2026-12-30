// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

// Package prepare provides a standalone function for loading and preparing
// a solution for execution. It decouples solution preparation from CLI-specific
// types, making it reusable by both CLI commands and the MCP server.
package prepare

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/go-logr/logr"
	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/auth"
	authofficial "github.com/oakwood-commons/scafctl/pkg/auth/official"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/catalog/catalogindex"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/httpc"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/paths"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/solutionprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/official"
	"github.com/oakwood-commons/scafctl/pkg/runmode"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/bundler"
	"github.com/oakwood-commons/scafctl/pkg/solution/load"
	"github.com/oakwood-commons/scafctl/pkg/solution/providerdeps"
	"github.com/oakwood-commons/scafctl/pkg/solution/source"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
)

// Option configures SolutionFromLoader.
type Option func(*prepareConfig)

type prepareConfig struct {
	registry             *provider.Registry
	authRegistry         *auth.Registry
	showMetrics          bool
	metricsOut           io.Writer
	pluginFetcher        *plugin.Fetcher
	pluginFetcherErr     error
	lockPlugins          []bundler.LockPlugin
	pluginCfg            *plugin.ProviderConfig
	clientOpts           []plugin.ClientOption
	officialProviders    *official.Registry
	officialAuthHandlers *authofficial.Registry
	strict               bool
	pluginPool           *plugin.Pool
	lockFile             *bundler.LockFile
	lockMode             LockMode
}

// WithRegistry provides a custom provider registry. If not set,
// builtin.DefaultRegistry is used.
func WithRegistry(r *provider.Registry) Option {
	return func(c *prepareConfig) {
		c.registry = r
	}
}

// WithMetrics enables metrics collection and specifies where to write metrics output.
func WithMetrics(out io.Writer) Option {
	return func(c *prepareConfig) {
		c.showMetrics = true
		c.metricsOut = out
	}
}

// WithAuthRegistry provides an auth handler registry for registering
// auth handler plugins. If not set, auth handler plugin loading is skipped.
func WithAuthRegistry(r *auth.Registry) Option {
	return func(c *prepareConfig) {
		c.authRegistry = r
	}
}

// WithPluginFetcher provides a plugin fetcher for auto-fetching plugin
// binaries from catalogs at runtime. If not set, plugin auto-fetching
// is skipped (plugins must be available via --plugin-dir).
func WithPluginFetcher(f *plugin.Fetcher) Option {
	return func(c *prepareConfig) {
		c.pluginFetcher = f
		if f != nil {
			c.pluginFetcherErr = nil
		}
	}
}

// WithPluginFetcherError records the error from constructing a plugin fetcher
// so solutions that actually require plugin acquisition surface the underlying
// cause while builtin-only solutions continue to execute without one.
func WithPluginFetcherError(err error) Option {
	return func(c *prepareConfig) {
		c.pluginFetcherErr = err
		if err != nil {
			c.pluginFetcher = nil
		}
	}
}

// WithLockPlugins provides lock file plugin entries for reproducible
// plugin resolution. When provided, pinned versions and digests are
// used instead of resolving constraints against catalogs.
func WithLockPlugins(plugins []bundler.LockPlugin) Option {
	return func(c *prepareConfig) {
		c.lockPlugins = plugins
	}
}

// WithPluginConfig provides configuration that is sent to plugin providers
// after registration via ConfigureProvider. If not set, plugins use defaults.
func WithPluginConfig(cfg *plugin.ProviderConfig) Option {
	return func(c *prepareConfig) {
		c.pluginCfg = cfg
	}
}

// WithClientOptions provides options for plugin client creation, such as
// host-side dependencies (secrets, auth) for callback services.
func WithClientOptions(opts ...plugin.ClientOption) Option {
	return func(c *prepareConfig) {
		c.clientOpts = append(c.clientOpts, opts...)
	}
}

// WithOfficialProviders provides the official provider registry, which decides
// which provider short names resolve from the official catalog. A referenced
// official provider needs no bundle.plugins entry (unless strict) and resolves
// implicitly at its default version; a declared official short name resolves
// from the official catalog with its declared version. When unset, the
// default official provider set applies (honoring
// settings.disableOfficialProviders and settings.disableOfficialCatalog);
// pass an empty registry (official.NewRegistryFrom(nil)) to treat no short
// name as official, so every external provider must be declared in
// bundle.plugins.
func WithOfficialProviders(r *official.Registry) Option {
	return func(c *prepareConfig) {
		c.officialProviders = r
	}
}

// WithOfficialAuthHandlers provides an official auth handler registry for
// auto-resolving missing auth handlers at runtime. When set (and strict is
// false), auth handlers referenced by the identity provider that are not in
// the auth registry are checked against the official list and auto-fetched
// via the plugin fetcher.
func WithOfficialAuthHandlers(r *authofficial.Registry) Option {
	return func(c *prepareConfig) {
		c.officialAuthHandlers = r
	}
}

// WithStrict disables implicit resolution of official providers. When strict
// is true, a referenced official provider must be declared in bundle.plugins;
// an undeclared one produces an error instructing the user to declare it.
func WithStrict(strict bool) Option {
	return func(c *prepareConfig) {
		c.strict = strict
	}
}

// WithLockFile provides the parsed lock file for reproducible, version-pinned
// plugin resolution in the versioned registry pipeline. BuildProviderDependency
// uses this to look up pinned versions and digests by plugin name.
func WithLockFile(lf *bundler.LockFile) Option {
	return func(c *prepareConfig) {
		c.lockFile = lf
	}
}

// WithLockMode sets the lock mode that controls how BuildProviderDependency
// handles version constraints. See LockMode constants for available modes.
func WithLockMode(mode LockMode) Option {
	return func(c *prepareConfig) {
		c.lockMode = mode
	}
}

// WithPluginPool delegates provider plugin lifecycle to a shared, long-lived
// plugin pool instead of fetching, registering, and killing plugin processes
// per call. This is the correct mode for long-lived servers (MCP, HTTP API):
// the pool registers provider wrappers into the shared registry exactly once
// and keeps the processes alive across requests, while each prepared solution
// merely acquires a reference for its lifetime and releases (never kills) it on
// cleanup. This prevents registry poisoning where a per-request Kill would leave
// dead-backed provider wrappers in a registry shared by future requests.
//
// The pool MUST have been constructed with the same provider registry passed
// via WithRegistry. When nil, prepare falls back to the per-call
// fetch/register/kill behavior suitable for one-shot CLI invocations.
func WithPluginPool(p *plugin.Pool) Option {
	return func(c *prepareConfig) {
		c.pluginPool = p
	}
}

type providerLookup interface {
	DescriptorLookup() provider.DescriptorLookup
	Get(name string) (provider.Provider, bool)
	Has(name string) bool
}

// Result holds the output of SolutionFromLoader.
type Result struct {
	// Solution is the loaded and prepared solution.
	Solution *solution.Solution `json:"solution" yaml:"solution" doc:"The loaded solution"`
	// Registry is the provider registry with all providers registered,
	// including the solution provider. In per-call mode this is an
	// ExecutionRegistry backed by a CompositeRegistry; in pool mode or when no
	// plugins are involved it is the flat *provider.Registry whose plugin
	// wrappers carry bound fetched provenance. Callers that only need lookup
	// (Get/Has/DescriptorLookup) should use this field. Callers that need
	// mutation (Register) should use the flat registry from ProviderCtx
	// instead.
	Registry providerLookup `json:"-" yaml:"-"`
	// SolutionDir is the directory containing the solution file, resolved to
	// an absolute path. Empty when loaded from stdin or a catalog reference.
	// Callers can use this to set provider.WithSolutionDirectory for relative
	// path resolution during execution.
	SolutionDir string `json:"solutionDir,omitempty" yaml:"solutionDir,omitempty" doc:"Directory containing the solution file"`
	// BundleDir is the temporary bundle extraction directory when the solution
	// carried an embedded bundle archive, or empty when no bundle was extracted.
	BundleDir string `json:"-" yaml:"-"`
	// Cleanup must be deferred by the caller. It handles temp directory
	// removal, working directory restoration, and metrics output.
	Cleanup func() `json:"-" yaml:"-"`
	// DiscoveredFrom holds metadata about how the solution file was discovered.
	// Only populated when auto-discovery is used (path was empty).
	DiscoveredFrom load.Discovery `json:"-" yaml:"-"`
	// ProviderCtx enriches a context with per-execution provider settings and
	// solution provider dependencies (loader, registry, plugin deps, client
	// tracker). Callers must apply this to the execution context before running
	// resolvers or actions so that per-solution provider settings reach plugins
	// on every execution and the solution provider can resolve sub-solutions.
	// Always non-nil.
	ProviderCtx func(ctx context.Context) context.Context `json:"-" yaml:"-"`
}

// finishPrepare is the source-independent half of SolutionFromLoader: it
// switches into the bundle directory (when one was extracted), merges plugin
// defaults, sets up the provider registry and plugins, and builds the Result.
// The solution provider loads sub-solutions through subLoader. cleanup must
// already remove bundleDir; on error it is invoked before returning.
func finishPrepare(
	ctx context.Context,
	cfg *prepareConfig,
	subLoader solutionprovider.Loader,
	sol *solution.Solution,
	solutionDir, bundleDir string,
	cleanup func(),
	discoveredFrom load.Discovery,
) (*Result, error) {
	lgr := logger.FromContext(ctx)
	invokingDir, hasInvokingDir := provider.InvokingDirectoryFromContext(ctx)
	if runmode.FromContext(ctx) == runmode.API {
		invokingDir = ""
		hasInvokingDir = true
	} else if !hasInvokingDir {
		if wd, wdErr := provider.GetWorkingDirectory(ctx); wdErr == nil {
			invokingDir = wd
			hasInvokingDir = true
		}
	}

	// Change to bundle directory if needed
	if bundleDir != "" {
		originalDir, wdErr := os.Getwd()
		if wdErr != nil {
			cleanup()
			return nil, fmt.Errorf("failed to get working directory: %w", wdErr)
		}
		if chErr := os.Chdir(bundleDir); chErr != nil {
			cleanup()
			return nil, fmt.Errorf("failed to change to bundle directory: %w", chErr)
		}
		origCleanup := cleanup
		cleanup = func() {
			_ = os.Chdir(originalDir)
			origCleanup()
		}
		if lgr != nil {
			lgr.V(1).Info("using bundle extraction directory as working directory", "dir", bundleDir)
		}
	}

	if lgr != nil {
		lgr.V(1).Info("loaded solution",
			"name", sol.Metadata.Name,
			"version", sol.Metadata.Version,
			"hasResolvers", sol.Spec.HasResolvers(),
			"hasWorkflow", sol.Spec.HasWorkflow())
	}

	// Merge plugin defaults into provider inputs before DAG construction
	if len(sol.Bundle.Plugins) > 0 {
		bundler.MergePluginDefaults(sol)
		if lgr != nil {
			lgr.V(1).Info("merged plugin defaults", "pluginCount", len(sol.Bundle.Plugins))
		}
	}

	// Set up provider registry
	reg := cfg.registry
	if reg == nil {
		var regErr error
		reg, regErr = builtin.DefaultRegistry(ctx)
		if regErr != nil {
			if lgr != nil {
				lgr.V(0).Info("warning: failed to register some providers", "error", regErr)
			}
			reg = provider.GetGlobalRegistry()
		}
	}

	// Inject host metadata into plugin config so providers like "metadata"
	// can return runtime information about the scafctl process.
	injectHostMetadataSettings(cfg.pluginCfg, sol)

	// Inject httpClient settings (e.g. allowPrivateIPs) from the app config
	// so external plugins can apply the same SSRF policy as the host.
	injectHTTPClientSettings(ctx, cfg.pluginCfg)

	// Resolve and enforce runtime provider allowlist/denylist policy (from
	// config, env vars, CLI flags, or embedder defaults) before fetching or
	// acquiring any provider plugins.
	runtimePolicy, policyErr := solutionprovider.ResolveRuntimeProviderPolicy(ctx, config.FromContext(ctx), cfg.officialProviders)
	if policyErr != nil {
		cleanup()
		return nil, policyErr
	}
	if err := enforceSolutionProviderPolicy(ctx, sol, reg, cfg, runtimePolicy); err != nil {
		cleanup()
		return nil, err
	}

	appCfg := config.FromContext(ctx)
	providerCfg := cfg
	if (runtimePolicy != nil && runtimePolicy.HasRestrictions()) ||
		(appCfg != nil && appCfg.Settings.DisableOfficialProviders && cfg.officialProviders == nil) {
		cfgCopy := *cfg
		baseOfficial := cfg.officialProviders
		if baseOfficial == nil && appCfg != nil && appCfg.Settings.DisableOfficialProviders {
			baseOfficial = official.NewRegistryFrom(nil)
		}
		if runtimePolicy != nil && runtimePolicy.HasRestrictions() {
			cfgCopy.officialProviders = runtimePolicy.FilterOfficialRegistry(baseOfficial)
		} else {
			cfgCopy.officialProviders = baseOfficial
		}
		providerCfg = &cfgCopy
	}
	execBaseReg := runtimePolicy.FilterRegistry(reg)

	// Provider plugin lifecycle. In pool mode (long-lived servers), the shared
	// pool owns provider processes: it registers wrappers into the shared
	// registry once and keeps them alive across requests. We merely acquire a
	// reference for this prepared solution and release (never kill) on cleanup,
	// which prevents registry poisoning. In per-call mode (one-shot CLI), we
	// classify, fetch, and register the external plugins into a versioned
	// composite registry, and build a ExecutionRegistry that routes lookups to
	// the correct catalog+version. Official provider short names resolve from
	// the official catalog, implicitly when undeclared (unless strict); declared
	// non-official short names resolve through the catalog chain; any other
	// non-builtin reference is rejected.
	//
	// resultRegistry is the registry exposed via Result.Registry for downstream
	// lookup (Get/Has/DescriptorLookup). In pool mode it is a per-request
	// policy-filtered view over the shared *provider.Registry; in per-call mode
	// it is the ExecutionRegistry.
	var resultRegistry providerLookup = execBaseReg
	if cfg.pluginPool != nil {
		deps, depsErr := providerPoolDeps(ctx, sol, reg, providerCfg)
		if depsErr != nil {
			cleanup()
			return nil, depsErr
		}
		if runtimePolicy != nil && runtimePolicy.HasRestrictions() {
			for _, dep := range deps {
				if err := runtimePolicy.CheckPluginDependency(dep); err != nil {
					cleanup()
					return nil, err
				}
			}
		}
		if len(deps) > 0 && errors.Is(cfg.pluginFetcherErr, ErrSignaturePolicy) {
			cleanup()
			return nil, fmt.Errorf("ensuring provider plugins via pool: %w", cfg.pluginFetcherErr)
		}
		poolCtx := ctx
		if runtimePolicy != nil && runtimePolicy.HasRestrictions() {
			if len(runtimePolicy.AllowedCatalogs()) > 0 {
				allowedIdx := catalogindex.FromConfig(config.FromContext(ctx)).WithAllowed(runtimePolicy.AllowedCatalogs())
				poolCtx = catalogindex.WithIndex(poolCtx, catalogindex.FromContext(ctx).Layer(allowedIdx))
			}
			poolCtx = plugin.WithFetchedPluginCheck(poolCtx, runtimePolicy.CheckFetchedPlugin)
		}
		acq, ensErr := cfg.pluginPool.EnsureAndAcquire(poolCtx, deps)
		if ensErr != nil {
			cleanup()
			return nil, fmt.Errorf("ensuring provider plugins via pool: %w", ensErr)
		}
		origCleanup := cleanup
		cleanup = func() {
			acq.Release()
			origCleanup()
		}
		if runtimePolicy != nil && runtimePolicy.HasRestrictions() {
			for _, dep := range deps {
				poolCat := dep.CatalogName()
				if _, src, hasProv := cfg.pluginPool.ProvenanceForProvider(dep.LocalName()); hasProv && src != "" && src != provider.SourcePlugin && poolCat == "" {
					poolCat = src
				}
				if err := runtimePolicy.CheckFetchedPlugin(dep, plugin.FetchResult{
					Name:    dep.ArtifactName(),
					Catalog: poolCat,
					Kind:    solution.PluginKindProvider,
				}); err != nil {
					cleanup()
					return nil, err
				}
			}
			execBaseReg = runtimePolicy.FilterRegistry(reg)
			resultRegistry = execBaseReg
		}
		if len(deps) > 0 {
			resultRegistry = buildPoolOverlayRegistry(execBaseReg, deps, cfg.pluginPool, runtimePolicy)
		}

		// Auth handler plugins are not pool-managed. Register any declared in
		// the bundle into the shared auth registry, but do NOT kill them per
		// request -- the long-lived server owns their lifetime, and killing them
		// would poison the shared auth registry for subsequent requests.
		if cfg.authRegistry != nil && bundleHasAuthHandlers(sol) {
			if cfg.pluginFetcher == nil {
				if errors.Is(cfg.pluginFetcherErr, ErrSignaturePolicy) {
					cleanup()
					return nil, fmt.Errorf("bundle declares auth handler plugins but no plugin fetcher is available: %w", cfg.pluginFetcherErr)
				}
			} else if _, ahErr := registerBundleAuthHandlers(ctx, sol, cfg); ahErr != nil {
				cleanup()
				return nil, ahErr
			}
		}
	} else {
		declaresProviders := slices.ContainsFunc(sol.Bundle.Plugins, func(p solution.PluginDependency) bool {
			return p.Kind == solution.PluginKindProvider
		})
		if declaresProviders && errors.Is(cfg.pluginFetcherErr, ErrSignaturePolicy) {
			cleanup()
			return nil, fmt.Errorf("%w: %w", errNilPluginFetcher, cfg.pluginFetcherErr)
		}
		composite := provider.NewCompositeRegistryFromBase(execBaseReg)
		// Per-call mode: classify, fetch, and register the external plugins
		// into a versioned composite registry, and build a ExecutionRegistry
		// that routes lookups to the correct catalog+version. Providers that
		// are neither builtin, official, nor declared are rejected by
		// providerdeps.Effective.
		execReg, vCleanup, vErr := buildExecutionRegistryCLI(ctx, sol, composite, pluginCatalogResolver(ctx, providerCfg.pluginFetcher), providerCfg)
		if vErr != nil {
			cleanup()
			return nil, vErr
		}

		// Chain the execution-registry cleanup (kills the versioned clients
		// started during registration) into the cleanup chain.
		origCleanup := cleanup
		cleanup = func() {
			vCleanup()
			origCleanup()
		}

		// Register auth handler plugins declared in the bundle. The
		// buildExecutionRegistryCLI path only fetches provider-kind plugins, so
		// auth handlers must be fetched separately.
		if bundleHasAuthHandlers(sol) {
			if cfg.authRegistry == nil {
				cleanup()
				return nil, fmt.Errorf("bundle declares auth handler plugins but no auth registry is configured")
			}
			if cfg.pluginFetcher == nil {
				cleanup()
				if cfg.pluginFetcherErr != nil {
					return nil, fmt.Errorf("bundle declares auth handler plugins but no plugin fetcher is available: %w", cfg.pluginFetcherErr)
				}
				return nil, fmt.Errorf("bundle declares auth handler plugins but no plugin fetcher is available")
			}
			authClients, authRegErr := registerBundleAuthHandlers(ctx, sol, cfg)
			if authRegErr != nil {
				cleanup()
				return nil, authRegErr
			}
			if len(authClients) > 0 {
				origCleanup := cleanup
				cleanup = func() {
					for _, c := range authClients {
						c.Kill()
					}
					origCleanup()
				}
			}
		}

		resultRegistry = execReg
	}

	// Auto-resolve official auth handlers that are referenced in the solution
	// (via identity provider) but not already in the auth registry.
	officialAuthClients, officialAuthErr := autoResolveOfficialAuthHandlers(ctx, sol, cfg.authRegistry, cfg)
	if officialAuthErr != nil {
		cleanup()
		return nil, officialAuthErr
	}
	// In pool mode, auth handler clients are owned by the long-lived server and
	// must not be killed per request (doing so would poison the shared auth
	// registry). In per-call mode, they are killed on cleanup.
	if len(officialAuthClients) > 0 && cfg.pluginPool == nil {
		origCleanup := cleanup
		cleanup = func() {
			for _, c := range officialAuthClients {
				c.Kill()
			}
			origCleanup()
		}
	}

	// Build a context enrichment function that injects per-execution provider
	// settings and (when present) solution provider dependencies via context.
	// This avoids mutating the shared singleton in DefaultRegistry and keeps
	// per-execution state isolated.
	//
	// The per-solution settings blob is attached unconditionally -- it must not
	// be gated on the solution provider being registered, since it carries the
	// per-solution metadata that pooled plugins (e.g. the metadata provider)
	// rely on for every execution.
	execSettings := buildPerSolutionSettings(hostEntrypoint(cfg), sol)

	hasSolutionProvider := execBaseReg.Has(solutionprovider.ProviderName)
	var tracker *solutionprovider.ChildClientTracker
	if hasSolutionProvider {
		tracker = solutionprovider.NewChildClientTracker()
	}

	providerCtx := func(ctx context.Context) context.Context {
		if hasInvokingDir {
			if _, alreadySet := provider.InvokingDirectoryFromContext(ctx); !alreadySet {
				ctx = provider.WithInvokingDirectory(ctx, invokingDir)
			}
		}
		if len(execSettings) > 0 {
			ctx = provider.WithExecutionSettings(ctx, execSettings)
		}
		if hasSolutionProvider {
			ctx = solutionprovider.WithLoaderCtx(ctx, subLoader)
			ctx = solutionprovider.WithProviderRegistry(ctx, execBaseReg)
			if cfg.pluginPool != nil {
				ctx = solutionprovider.WithPluginPoolCtx(ctx, cfg.pluginPool)
			}
			ctx = solutionprovider.WithChildClientTracker(ctx, tracker)
			if providerCfg.officialProviders != nil {
				ctx = solutionprovider.WithOfficialProvidersCtx(ctx, providerCfg.officialProviders)
			}
			if providerCfg.pluginFetcher != nil {
				ctx = solutionprovider.WithPluginFetcherCtx(ctx, providerCfg.pluginFetcher)
			}
			if cfg.pluginCfg != nil {
				ctx = solutionprovider.WithPluginConfigCtx(ctx, cfg.pluginCfg)
			}
			if len(cfg.clientOpts) > 0 {
				ctx = solutionprovider.WithClientOptionsCtx(ctx, cfg.clientOpts)
			}
			if runtimePolicy != nil && runtimePolicy.HasRestrictions() {
				ctx, _ = solutionprovider.AttachRuntimeProviderChildPolicy(
					ctx,
					runtimePolicy,
					execBaseReg,
					providerCfg.officialProviders,
					providerCfg.pluginFetcher,
				)
			}
		}
		return ctx
	}

	if hasSolutionProvider {
		// Add tracker cleanup to kill child plugin clients for this run only.
		origCleanup := cleanup
		cleanup = func() {
			tracker.Close()
			origCleanup()
		}
	}

	return &Result{
		Solution:       sol,
		Registry:       resultRegistry,
		SolutionDir:    solutionDir,
		BundleDir:      bundleDir,
		Cleanup:        cleanup,
		DiscoveredFrom: discoveredFrom,
		ProviderCtx:    providerCtx,
	}, nil
}

// SolutionFromLoader prepares the solution that loader loads for c. The
// returned Result.Cleanup function must be deferred. loader also loads
// sub-solutions for the solution provider. Verbose output (the source, the
// discovered path, and the loaded solution) goes to the writer in ctx.
func SolutionFromLoader(ctx context.Context, loader load.Loader, c source.Classification, opts ...Option) (*Result, error) {
	cfg := &prepareConfig{}
	for _, opt := range opts {
		opt(cfg)
	}

	lgr := logger.FromContext(ctx)

	if cfg.showMetrics {
		provider.GlobalMetrics.Enable()
	}

	// Capture the caller's invoking working directory before loader.Load or
	// extractBundle/finishPrepare can mutate the process working directory.
	if runmode.FromContext(ctx) == runmode.API {
		ctx = provider.WithInvokingDirectory(ctx, "")
	} else if _, ok := provider.InvokingDirectoryFromContext(ctx); !ok {
		if wd, wdErr := provider.GetWorkingDirectory(ctx); wdErr == nil {
			ctx = provider.WithInvokingDirectory(ctx, wd)
		}
	}

	load.ReportSource(ctx, c)
	ms, err := loader.Load(ctx, c)
	if err != nil {
		return nil, err
	}
	load.ReportDiscovery(ctx, ms)
	load.ReportCatalogStatus(ctx, ms)
	sol := ms.Solution

	// Parse the lock before extracting the bundle so an invalid lock layer
	// fails without leaving a temp directory behind.
	if err := applyOCILockLayer(cfg, ms.Lock); err != nil {
		return nil, err
	}
	applyDefaultLockMode(cfg, c.Ref, isCatalogSource(ms.Source.Kind), lgr)

	bundleDir, removeBundle, err := extractBundle(ctx, sol, ms.Bundle)
	if err != nil {
		return nil, err
	}

	solutionDir := resolveSolutionDir(ctx, sol, c.Ref, bundleDir)

	var discoveredFrom load.Discovery
	if ms.Discovery != nil {
		discoveredFrom = *ms.Discovery
	}

	cleanup := func() {
		if cfg.showMetrics && cfg.metricsOut != nil {
			noColor := cfg.pluginCfg != nil && cfg.pluginCfg.NoColor
			quiet := cfg.pluginCfg != nil && cfg.pluginCfg.Quiet
			if w := writer.FromContext(ctx); w != nil {
				noColor = noColor || w.NoColor()
				quiet = quiet || w.IsQuiet()
			}
			writeMetrics(cfg.metricsOut, noColor, quiet)
		}
		removeBundle()
	}

	result, err := finishPrepare(ctx, cfg, subSolutionLoader{loader: loader}, sol, solutionDir, bundleDir, cleanup, discoveredFrom)
	if err != nil {
		return nil, err
	}
	reportLoaded(ctx, result)
	return result, nil
}

// subSolutionLoader adapts a load.Loader to solutionprovider.BundleLoader so
// the solution provider can load sub-solutions (and any bundled files) through
// the load package. Stdin is rejected because the parent solution owns it.
type subSolutionLoader struct {
	loader load.Loader
}

// NewSubSolutionLoaderFromContext constructs a BundleLoader backed by
// load.NewRouterFromContext(ctx, ...) for direct provider invocations (such as
// CLI 'run provider solution' and MCP 'run_provider') that do not go through
// SolutionFromLoader.
func NewSubSolutionLoaderFromContext(ctx context.Context) solutionprovider.BundleLoader {
	var lgr logr.Logger
	if l := logger.FromContext(ctx); l != nil {
		lgr = *l
	} else {
		lgr = logr.Discard()
	}
	return subSolutionLoader{loader: load.NewRouterFromContext(ctx, lgr)}
}

var _ solutionprovider.BundleLoader = subSolutionLoader{}

// Get classifies path and loads it with the wrapped loader.
func (s subSolutionLoader) Get(ctx context.Context, path string) (*solution.Solution, error) {
	sol, _, err := s.GetWithBundle(ctx, path)
	return sol, err
}

// GetWithBundle classifies path and loads both the solution and its raw bundle
// tar archive (nil when unbundled) with the wrapped loader.
func (s subSolutionLoader) GetWithBundle(ctx context.Context, path string) (*solution.Solution, []byte, error) {
	c, err := source.Classify(path)
	if err != nil {
		return nil, nil, fmt.Errorf("classifying sub-solution %q: %w", path, err)
	}
	if c.Kind == source.KindStdin {
		return nil, nil, fmt.Errorf("sub-solution %q: %w: stdin is reserved for the parent solution", path, load.ErrSourceNotEnabled)
	}
	ms, err := s.loader.Load(ctx, c)
	if err != nil {
		return nil, nil, err
	}
	return ms.Solution, ms.Bundle, nil
}

// resolveSolutionDir determines the directory used for relative path
// resolution: the bundle extraction directory when present, the parent
// directory of a file-based solution, or empty for stdin and unbundled catalog
// solutions (which fall back to CWD). It prefers sol.GetPath() over path.
func resolveSolutionDir(ctx context.Context, sol *solution.Solution, path, bundleDir string) string {
	resolvedPath := sol.GetPath()
	if resolvedPath == "" {
		resolvedPath = path
	}
	isCatalogRef := strings.HasPrefix(resolvedPath, "catalog:") || strings.HasPrefix(resolvedPath, "remote:")
	switch {
	case bundleDir != "":
		return bundleDir
	case resolvedPath != "" && resolvedPath != "-" && !isCatalogRef:
		absPath, absErr := provider.AbsFromContext(ctx, resolvedPath)
		if absErr == nil {
			return filepath.Dir(absPath)
		}
	case isCatalogRef:
		// Unbundled catalog solutions have no local directory tree.
		// Providers that reference relative paths (e.g. directory provider)
		// will resolve against CWD, which is likely not the intended base.
		if lgr := logger.FromContext(ctx); lgr != nil {
			lgr.V(1).Info("solution loaded from catalog without bundle; relative paths in providers will resolve against CWD. "+
				"If this is unintended, run 'catalog pull' first to extract files locally.",
				"path", sol.GetPath())
		}
	}
	return ""
}

// isCatalogSource reports whether kind is served from a catalog or registry.
func isCatalogSource(kind source.Kind) bool {
	switch kind {
	case source.KindRemoteRef, source.KindCatalogQualified, source.KindBareName:
		return true
	case source.KindUnknown, source.KindAutoDiscover, source.KindStdin, source.KindURL, source.KindLocalFile:
	}
	return false
}

// bundleSolutionFileName is the file the parsed solution is written to inside
// an extracted bundle directory so bundle-relative paths resolve against it.
const bundleSolutionFileName = "solution.yaml"

// extractBundle extracts a solution bundle tar into a new temp directory and
// writes the solution YAML alongside it. It returns the directory and a func
// that removes it. When bundle is empty it returns ("", noop, nil). On error,
// any partially-created directory is removed before returning.
func extractBundle(ctx context.Context, sol *solution.Solution, bundle []byte) (string, func(), error) {
	noop := func() {}
	if len(bundle) == 0 {
		return "", noop, nil
	}

	lgr := logger.FromContext(ctx)
	if lgr != nil {
		lgr.V(1).Info("extracting solution bundle", "size", len(bundle))
	}

	dir, err := os.MkdirTemp("", paths.AppName()+"-bundle-*")
	if err != nil {
		return "", noop, fmt.Errorf("failed to create temp directory for bundle: %w", err)
	}
	remove := func() { _ = os.RemoveAll(dir) }

	solYAML, err := sol.ToYAML()
	if err != nil {
		remove()
		return "", noop, fmt.Errorf("failed to serialize solution: %w", err)
	}
	if err := os.WriteFile(filepath.Join(dir, bundleSolutionFileName), solYAML, 0o600); err != nil {
		remove()
		return "", noop, fmt.Errorf("failed to write solution to temp dir: %w", err)
	}

	manifest, err := bundler.ExtractBundleTar(bundle, dir)
	if err != nil {
		remove()
		return "", noop, fmt.Errorf("failed to extract bundle: %w", err)
	}

	if lgr != nil {
		lgr.V(1).Info("extracted bundle", "files", len(manifest.Files), "dir", dir)
	}
	return dir, remove, nil
}

// applyOCILockLayer parses raw OCI lock layer bytes into cfg when the caller
// did not supply a lock file explicitly. No-op when lockData is nil or cfg
// already has a caller-supplied lock (WithLockFile takes precedence). A
// present-but-invalid lock layer -- unparseable JSON or an unsupported format
// version -- is returned as an error rather than silently ignored: dropping it
// would downgrade a packaged, locked artifact to apparently-unlocked and let
// source defaulting select best-effort and run its plugins unpinned.
func applyOCILockLayer(cfg *prepareConfig, lockData []byte) error {
	if cfg.lockFile != nil || len(lockData) == 0 {
		return nil
	}
	var lf bundler.LockFile
	if err := json.Unmarshal(lockData, &lf); err != nil {
		return fmt.Errorf("parsing embedded lock layer: %w", err)
	}
	if lf.Version != bundler.LockFileVersion {
		return fmt.Errorf("embedded lock layer has unsupported version %d (expected %d)", lf.Version, bundler.LockFileVersion)
	}
	cfg.lockFile = &lf
	cfg.lockPlugins = lf.Plugins
	return nil
}

// effectiveLockFile returns the lock the lock mode resolves against: the
// caller-supplied or embedded lock file, else one synthesized from the bare
// WithLockPlugins entries, else nil.
func (c *prepareConfig) effectiveLockFile() *bundler.LockFile {
	if c.lockFile != nil {
		return c.lockFile
	}
	if len(c.lockPlugins) > 0 {
		return &bundler.LockFile{Version: bundler.LockFileVersion, Plugins: c.lockPlugins}
	}
	return nil
}

// applyDefaultLockMode sets cfg.lockMode when the caller did not supply one
// via WithLockMode. The default depends on the solution source:
//
//   - Local file / stdin: BestEffort -- dev-iteration friendly: a usable lock
//     entry pins its version, an out-of-date one is ignored with a warning.
//   - Catalog/remote with lock layer: Strict -- exact pins from the embedded
//     lock; fetches by digest so catalog yanking is not a concern.
//   - Catalog/remote without lock layer: BestEffort + warning -- old artifact
//     predating the lock feature; plugins resolve unpinned.
func applyDefaultLockMode(cfg *prepareConfig, path string, isCatalogOrRemote bool, lgr *logr.Logger) {
	if cfg.lockMode != LockModeAuto {
		return // caller explicitly set a mode via WithLockMode
	}
	cfg.lockMode = defaultLockMode(path, isCatalogOrRemote, cfg.lockFile != nil, lgr)
}

// defaultLockMode returns the source-aware lock mode described on
// applyDefaultLockMode. path is only used in the unpinned-catalog warning.
func defaultLockMode(path string, isCatalogOrRemote, hasLock bool, lgr *logr.Logger) LockMode {
	switch {
	case !isCatalogOrRemote:
		return LockModeBestEffort
	case hasLock:
		return LockModeStrict
	default:
		if lgr != nil {
			lgr.V(0).Info("solution has no embedded lock layer; external plugin versions are unpinned; re-package to embed a lock if it uses external providers", "path", path)
		}
		return LockModeBestEffort
	}
}

var metricsColumnOrder = []string{"provider", "version", "total", "success", "failure", "avgDuration", "successRate"}

var metricsColumnHints = map[string]tui.ColumnHint{
	"provider":    {DisplayName: "Provider", MaxWidth: 32, Priority: 10},
	"version":     {DisplayName: "Version", MaxWidth: 10, Priority: 8},
	"total":       {DisplayName: "Total", MaxWidth: 6, Priority: 9, Align: "right"},
	"success":     {DisplayName: "Success", MaxWidth: 7, Priority: 7, Align: "right"},
	"failure":     {DisplayName: "Failure", MaxWidth: 7, Priority: 7, Align: "right"},
	"avgDuration": {DisplayName: "Avg", MaxWidth: 10, Priority: 6, Align: "right"},
	"successRate": {DisplayName: "Rate", MaxWidth: 7, Priority: 8, Align: "right"},
}

// WriteMetrics outputs provider execution metrics as a kvx table with a summary
// footer to out (or the context writer's ErrOut when out is nil). It respects
// quiet mode, NoColor, and terminal width/TTY detection.
func WriteMetrics(ctx context.Context, out io.Writer) {
	noColor := false
	quiet := false
	if w := writer.FromContext(ctx); w != nil {
		quiet = w.IsQuiet()
		noColor = w.NoColor()
		if out == nil && w.IOStreams() != nil {
			out = w.IOStreams().ErrOut
		}
	}
	writeMetrics(out, noColor, quiet)
}

// writeMetrics renders provider execution metrics as a kvx table + summary footer.
func writeMetrics(out io.Writer, noColor, quiet bool) {
	writeMetricsWithTTY(out, noColor, quiet, kvx.IsTerminal(out))
}

func writeMetricsWithTTY(out io.Writer, noColor, quiet, isTTY bool) {
	if out == nil || quiet {
		return
	}
	rows := provider.GlobalMetrics.GetVersionedMetrics()
	if len(rows) == 0 {
		return
	}

	tableRows := make([]any, 0, len(rows))
	var totalExec, totalSuccess, totalFailure uint64
	for row := range slices.Values(rows) {
		m := row.Metrics
		ver := m.Version
		if ver == "" {
			ver = "-"
		}
		totalExec += m.ExecutionCount
		totalSuccess += m.SuccessCount
		totalFailure += m.FailureCount
		tableRows = append(tableRows, map[string]any{
			"provider":    row.Provider,
			"version":     ver,
			"total":       m.ExecutionCount,
			"success":     m.SuccessCount,
			"failure":     m.FailureCount,
			"avgDuration": m.AverageDuration().Round(time.Millisecond).String(),
			"successRate": fmt.Sprintf("%.1f%%", m.SuccessRate()),
		})
	}

	var overallRate float64
	if totalExec > 0 {
		overallRate = float64(totalSuccess) / float64(totalExec) * 100
	}
	summary := fmt.Sprintf("Total: %d execution(s), %d succeeded, %d failed (%.1f%%)", totalExec, totalSuccess, totalFailure, overallRate)

	effectiveNoColor := noColor || !isTTY
	rendered, err := kvx.RenderTable(tableRows, tui.TableOptions{
		AppName:       "Provider Execution Metrics",
		Bordered:      isTTY,
		NoColor:       effectiveNoColor,
		ArrayStyle:    tui.ArrayStyleNone,
		ColumnOrder:   metricsColumnOrder,
		ColumnHints:   metricsColumnHints,
		ColumnarMode:  tui.ColumnarModeAlways,
		SummaryFooter: summary,
	})
	if err != nil {
		fmt.Fprintf(out, "\nProvider Execution Metrics: %v\n", err)
		return
	}
	if !isTTY {
		rendered = strings.ReplaceAll(rendered, "─", "-")
	}

	fmt.Fprintln(out, "")
	if !isTTY {
		fmt.Fprintln(out, "Provider Execution Metrics:")
	}
	fmt.Fprintln(out, strings.TrimRight(rendered, "\n"))
}

// providerPoolDeps computes the provider plugin dependencies to acquire from
// the shared pool for a solution, classified by providerdeps.Effective: every
// provider-kind bundle plugin the host does not provide plus an implicit
// official dependency for each referenced, undeclared official provider
// (official short names are bound to the official catalog). Declared and
// official providers are included whether or not they are already registered
// so that pool-managed entries get a reference on each request (preventing
// idle eviction of an in-use provider); the pool deduplicates already-loaded
// entries internally. reg is the flat pool registry, which mixes host
// providers with pool-loaded plugins, so the host-provided predicate excludes
// declared and official names explicitly; any other name registered in reg
// (builtins and embedder providers) is host provided and omitted -- it lives
// outside the pool and is never evicted. A reference that is none of these is
// rejected.
//
// Only the pool path (WithPluginPool) calls this; in-repo that is the MCP
// server alone -- the API server uses BuildExecutionRegistryAPI with the
// version pool.
//
// TODO: migrate MCP off the flat plugin.Pool onto the version pool (or a
// per-call composite registry) so it shares the API/CLI execution-registry
// pipeline, whose host-provided predicate is HasBase. That closes the
// pool-loaded-plugin gap noted in isHostProvided below and lets this function
// and the flat-pool branch of finishPrepare be deleted.
func providerPoolDeps(ctx context.Context, sol *solution.Solution, reg *provider.Registry, cfg *prepareConfig) ([]solution.PluginDependency, error) {
	declared := make(map[string]struct{})
	explicitExternal := make(map[string]struct{})
	for _, p := range sol.Bundle.Plugins {
		if p.Kind == solution.PluginKindProvider {
			localName := p.LocalName()
			declared[localName] = struct{}{}
			if p.HasBuilt() || p.HasRegistry() ||
				(p.CatalogName() != "" && !strings.EqualFold(p.CatalogName(), official.CatalogName) && !strings.EqualFold(p.CatalogName(), provider.SourceBuiltin)) {
				explicitExternal[localName] = struct{}{}
			}
		}
	}
	// One official view drives both the host predicate and classification, so
	// a nil cfg.officialProviders means the same default set in both places.
	off := official.NewView(cfg.officialProviders, config.FromContext(ctx))
	// reg is the flat pool registry: it holds builtins, embedder-registered
	// providers, AND every plugin the pool has loaded (for this or any earlier
	// solution). reg.Has alone cannot tell pool-loaded plugins from host
	// providers, so the predicate narrows it.
	isHostProvided := func(name string) bool {
		// Explicitly sourced entries retain external routing over host builtins.
		if _, ok := explicitExternal[name]; ok {
			return false
		}
		// Builtins are always host provided.
		if provider.IsBuiltinProvider(name) {
			return true
		}
		// Declared names must go through the pool even when already loaded, so
		// this request acquires a reference and the entry is not evicted while
		// in use.
		if _, ok := declared[name]; ok {
			return false
		}
		// Official names must likewise go through the pool even if the pool
		// loaded them for an earlier solution. Membership comes from the same
		// view used for classification, including disabled-but-official names,
		// which Effective reports as errors instead of treating them as host.
		if _, avail := off.Lookup(name); avail != official.NotOfficial {
			return false
		}
		// Anything else registered is assumed host provided (an embedder
		// provider). Known gap: a plugin the pool loaded for another solution
		// also matches here, so this solution can use it without declaring
		// it. Moving pool mode onto a composite registry (HasBase) fixes it.
		return reg != nil && reg.Has(name)
	}
	effective, err := providerdeps.Effective(sol,
		providerdeps.WithHostProvided(isHostProvided),
		providerdeps.WithOfficial(off),
		providerdeps.WithStrict(cfg.strict),
	)
	if err != nil {
		return nil, err
	}
	deps := make([]solution.PluginDependency, len(effective))
	for i, d := range effective {
		deps[i] = d.PluginDependency
	}
	return deps, nil
}

func buildPoolOverlayRegistry(
	execBaseReg *provider.Registry,
	deps []solution.PluginDependency,
	pool *plugin.Pool,
	runtimePolicy *solutionprovider.RuntimeProviderPolicy,
) providerLookup {
	overrides := make(map[string]provider.Provider)
	for _, dep := range deps {
		if provider.IsBuiltinProviderDependency(string(dep.PluginKind()), dep.ArtifactName(), dep.CatalogName(), dep.HasBuilt(), dep.HasRegistry()) {
			if dep.LocalName() != "" && dep.LocalName() != dep.ArtifactName() {
				if baseProv, ok := execBaseReg.Get(dep.ArtifactName()); ok {
					if runtimePolicy == nil || !runtimePolicy.HasRestrictions() || runtimePolicy.CheckProviderInstance(baseProv) == nil {
						overrides[dep.LocalName()] = solutionprovider.AliasProvider(baseProv, dep.LocalName())
					}
				}
			}
			continue
		}
		if !dep.HasBuilt() && !dep.HasRegistry() &&
			(dep.CatalogName() == "" || strings.EqualFold(dep.CatalogName(), official.CatalogName) || strings.EqualFold(dep.CatalogName(), provider.SourceBuiltin)) {
			continue
		}
		if pool != nil {
			if ovProv, ok := pool.ProviderForDependency(dep); ok {
				if runtimePolicy == nil || !runtimePolicy.HasRestrictions() || runtimePolicy.CheckProviderInstance(ovProv) == nil {
					overrides[dep.LocalName()] = solutionprovider.AliasProvider(ovProv, dep.LocalName())
				}
			}
		}
	}
	if len(overrides) > 0 {
		return &poolOverlayLookup{base: execBaseReg, overrides: overrides}
	}
	return execBaseReg
}

type poolOverlayLookup struct {
	base      *provider.Registry
	overrides map[string]provider.Provider
}

func (l *poolOverlayLookup) Get(name string) (provider.Provider, bool) {
	if p, ok := l.overrides[name]; ok {
		return p, true
	}
	return l.base.Get(name)
}

func (l *poolOverlayLookup) Has(name string) bool {
	if _, ok := l.overrides[name]; ok {
		return true
	}
	return l.base.Has(name)
}

func (l *poolOverlayLookup) DescriptorLookup() provider.DescriptorLookup {
	baseLookup := l.base.DescriptorLookup()
	return func(name string) *provider.Descriptor {
		if p, ok := l.overrides[name]; ok {
			return p.Descriptor()
		}
		return baseLookup(name)
	}
}

func (l *poolOverlayLookup) GetWithInfo(name string) (provider.Provider, string, string, bool) {
	if p, ok := l.overrides[name]; ok {
		v, s := provider.InfoFromInstance(name, p)
		return p, v, s, true
	}
	return provider.ResolveProvider(l.base, name)
}

func (l *poolOverlayLookup) ProviderInfo(name string) (string, string, bool) {
	if p, ok := l.overrides[name]; ok {
		v, s := provider.InfoFromInstance(name, p)
		return v, s, true
	}
	return provider.ResolveProviderInfo(l.base, name)
}

func enforceSolutionProviderPolicy(
	_ context.Context,
	sol *solution.Solution,
	reg *provider.Registry,
	cfg *prepareConfig,
	runtimePolicy *solutionprovider.RuntimeProviderPolicy,
) error {
	if runtimePolicy == nil || !runtimePolicy.HasRestrictions() || sol == nil {
		return nil
	}

	declaredLocal := make(map[string]struct{}, len(sol.Bundle.Plugins))
	for _, dep := range sol.Bundle.Plugins {
		if dep.Kind != "" && dep.Kind != solution.PluginKindProvider {
			continue
		}
		if err := runtimePolicy.CheckPluginDependency(dep); err != nil {
			return err
		}
		if ln := dep.LocalName(); ln != "" {
			declaredLocal[ln] = struct{}{}
		}
	}

	for _, refName := range sol.ReferencedProviderNames() {
		if _, isDeclared := declaredLocal[refName]; isDeclared {
			continue
		}
		src := ""
		switch {
		case provider.IsBuiltinProvider(refName):
			src = provider.SourceBuiltin
		case cfg.pluginPool != nil:
			if _, poolSrc, inPool := cfg.pluginPool.ProvenanceForProvider(refName); inPool && poolSrc != "" && poolSrc != provider.SourcePlugin {
				src = poolSrc
			} else if reg != nil {
				if prov, ok := reg.Get(refName); ok {
					_, src = provider.InfoFromInstance(refName, prov)
				}
			}
		case reg != nil && reg.Has(refName):
			if prov, ok := reg.Get(refName); ok {
				_, src = provider.InfoFromInstance(refName, prov)
			}
		}
		if err := runtimePolicy.CheckProvider(refName, src); err != nil {
			return err
		}
	}
	return nil
}

// bundleHasAuthHandlers reports whether the solution's bundle declares at least
// one auth-handler-kind plugin dependency.
func bundleHasAuthHandlers(sol *solution.Solution) bool {
	for _, p := range sol.Bundle.Plugins {
		if p.Kind == solution.PluginKindAuthHandler {
			return true
		}
	}
	return false
}

func pluginCatalogResolver(ctx context.Context, fetcher *plugin.Fetcher) *catalogindex.Index {
	if fetcher != nil && fetcher.CatalogIndex() != nil {
		return fetcher.CatalogIndex()
	}
	return catalogindex.FromContext(ctx)
}

// registerBundleAuthHandlers fetches and registers any auth-handler-kind
// plugins declared in the solution bundle into the shared auth registry. It is
// used in pool mode, where the returned clients are owned by the long-lived
// server and are intentionally NOT killed per request. Returns nil when the
// bundle declares no auth handler plugins.
func registerBundleAuthHandlers(ctx context.Context, sol *solution.Solution, cfg *prepareConfig) ([]*plugin.AuthHandlerClient, error) {
	var authDeps []solution.PluginDependency
	for _, p := range sol.Bundle.Plugins {
		if p.Kind == solution.PluginKindAuthHandler {
			authDeps = append(authDeps, p)
		}
	}
	if len(authDeps) == 0 {
		return nil, nil
	}
	// Auth handlers follow the same lock-mode rules as providers, including
	// withholding the lock entries best-effort mode ignores from the fetcher.
	lockFile := cfg.effectiveLockFile()
	resolver := pluginCatalogResolver(ctx, cfg.pluginFetcher)
	var ignored []*bundler.LockPlugin
	for i, dep := range authDeps {
		resolved, skip, err := resolveByLockModeInternal(ctx, dep, lockFile, cfg.lockMode, resolver)
		if err != nil {
			return nil, fmt.Errorf("resolving auth handler plugin %q: %w", dep.ArtifactName(), err)
		}
		if skip != nil {
			ignored = append(ignored, skip)
		}
		authDeps[i] = resolved
	}
	fetchResults, err := cfg.pluginFetcher.FetchPlugins(ctx, authDeps, usableLockPlugins(lockFile, ignored))
	if err != nil {
		return nil, fmt.Errorf("auto-fetching auth handler plugins: %w", err)
	}
	clients, err := plugin.RegisterFetchedAuthHandlerPlugins(ctx, cfg.authRegistry, fetchResults, cfg.pluginCfg, cfg.clientOpts...)
	if err != nil {
		return nil, fmt.Errorf("registering fetched auth handler plugins: %w", err)
	}
	return clients, nil
}

// autoResolveOfficialAuthHandlers scans the solution's resolvers for auth
// handler references (via the identity provider) that are not already
// registered. For each missing handler found in the official auth handler
// registry, a synthetic PluginDependency is created and fetched.
//
// When strict is true, this function returns an error listing the missing
// official auth handlers instead of auto-fetching them.
//
// Returns the auth handler plugin clients that were created (caller must add
// to cleanup) or nil when no auth handlers were auto-resolved.
func autoResolveOfficialAuthHandlers(
	ctx context.Context,
	sol *solution.Solution,
	authReg *auth.Registry,
	cfg *prepareConfig,
) ([]*plugin.AuthHandlerClient, error) {
	// Default to the registry from context if not explicitly provided via option.
	officialReg := cfg.officialAuthHandlers
	if officialReg == nil {
		officialReg = authofficial.RegistryFromContext(ctx)
	}
	if officialReg == nil || officialReg.Len() == 0 {
		return nil, nil
	}

	lgr := logger.FromContext(ctx)

	// Collect auth handler names referenced in the solution's resolvers.
	missing := missingOfficialAuthHandlers(sol, authReg, officialReg)
	if len(missing) == 0 {
		return nil, nil
	}

	// In strict mode, refuse to auto-resolve and return an actionable error.
	if cfg.strict {
		entries := make([]string, len(missing))
		for i, h := range missing {
			entries[i] = h.Name
		}
		return nil, fmt.Errorf(
			"strict mode: auth handlers %v are official but not declared in bundle.plugins; "+
				"add their catalog references explicitly or disable strict mode",
			entries,
		)
	}

	if cfg.pluginFetcher == nil {
		if errors.Is(cfg.pluginFetcherErr, ErrSignaturePolicy) {
			return nil, cfg.pluginFetcherErr
		}
		if lgr != nil {
			lgr.V(1).Info("official auth handlers need auto-resolution but no plugin fetcher available")
		}
		return nil, nil
	}

	// Build synthetic plugin dependencies for each missing official auth handler.
	deps := make([]solution.PluginDependency, len(missing))
	for i, h := range missing {
		deps[i] = h.ToPluginDependency()
	}

	if lgr != nil {
		names := make([]string, len(missing))
		for i, h := range missing {
			names[i] = h.Name
		}
		lgr.V(0).Info("auto-resolving official auth handlers", "handlers", names)
	}

	fetchResults, fetchErr := cfg.pluginFetcher.FetchPlugins(ctx, deps, cfg.lockPlugins)
	if fetchErr != nil {
		return nil, fmt.Errorf("auto-fetching official auth handlers: %w", fetchErr)
	}

	if authReg == nil {
		return nil, nil
	}

	authClients, regErr := plugin.RegisterFetchedAuthHandlerPlugins(ctx, authReg, fetchResults, cfg.pluginCfg, cfg.clientOpts...)
	if regErr != nil {
		return nil, fmt.Errorf("registering auto-resolved official auth handlers: %w", regErr)
	}

	return authClients, nil
}

// missingOfficialAuthHandlers returns the subset of official auth handlers
// that are referenced by solution resolvers (via identity provider) but not
// present in the auth registry.
func missingOfficialAuthHandlers(
	sol *solution.Solution,
	authReg *auth.Registry,
	officialReg *authofficial.Registry,
) []authofficial.AuthHandler {
	var missing []authofficial.AuthHandler
	for _, name := range sol.ReferencedAuthHandlerNames() {
		if authReg != nil && authReg.Has(name) {
			continue
		}
		if h, ok := officialReg.Get(name); ok {
			missing = append(missing, h)
		}
	}
	return missing
}

// BuildPluginFetcher creates a plugin.Fetcher from the context's config and
// auth registry. Returns an error when the catalog chain cannot be built.
// Callers should treat errors as non-fatal: plugin auto-fetch is simply disabled.
func BuildPluginFetcher(ctx context.Context) (*plugin.Fetcher, error) {
	return BuildPluginFetcherWithConfig(ctx, PluginFetcherOverrides{})
}

// PluginFetcherOverrides holds the subset of FetcherConfig fields that
// BuildPluginFetcherWithConfig can override. Other fields (Catalog,
// BinaryName, Logger, Cache) are always derived from context.
type PluginFetcherOverrides struct {
	// AllowedCatalogs restricts which catalog names plugins may be fetched from
	// (Fetcher-level post-resolve check, belt-and-suspenders).
	AllowedCatalogs []string
	// ChainAllowedCatalogs restricts which catalogs are included in the chain
	// during construction. Catalogs not in this list are excluded entirely.
	ChainAllowedCatalogs []string
	// PerCatalogArtifacts restricts which artifact names each catalog may serve.
	// Keys are catalog names, values describe the policy for that catalog.
	// Each matching catalog is wrapped with an AllowlistCatalog decorator.
	PerCatalogArtifacts map[string]catalog.PluginPolicy
	// Cache overrides the local plugin cache. When nil, a default unbounded
	// cache is created inside the Fetcher.
	Cache *plugin.Cache
	// Platform overrides the target platform. If empty, auto-detected.
	Platform string
	// NoCache bypasses the local cache when true.
	NoCache bool
	// SignaturePolicy overrides the signature verification policy derived
	// from config. When non-nil, takes precedence over config values.
	SignaturePolicy *plugin.SignaturePolicy
	// DisallowLocalBuilds rejects locally built plugins (see
	// plugin.FetcherConfig.DisallowLocalBuilds).
	DisallowLocalBuilds bool
	// ChainMode overrides the catalog chain mode for unpinned plugin lookups.
	// ChainMode overrides the plugin catalog chain traversal mode.
	// When nil, BuildPluginFetcher defaults to catalog.ChainModeBestEffort.
	ChainMode *catalog.ChainMode
	// BinaryName overrides settings.BinaryNameFromContext(ctx) when non-empty.
	BinaryName string
	// ExcludeOfficialCatalog omits the built-in official catalog from the
	// remote catalog chain while keeping the local catalog and any
	// user-configured remote catalogs active.
	ExcludeOfficialCatalog bool
	// ReadOnly builds the catalog chain and credential store strictly read-only
	// without creating XDG catalog directories or secrets master keys.
	ReadOnly bool
}

// BuildPluginFetcherWithConfig creates a plugin.Fetcher from the context's
// config and auth registry, applying optional overrides for policy fields.
// Catalog, BinaryName, Logger, and Cache are always derived from context unless overridden.
func BuildPluginFetcherWithConfig(ctx context.Context, override PluginFetcherOverrides) (*plugin.Fetcher, error) {
	lgr := logger.FromContext(ctx)
	var fetcherLogger logr.Logger
	if lgr != nil {
		fetcherLogger = *lgr
	} else {
		fetcherLogger = logr.Discard()
	}
	appCfg := config.FromContext(ctx)
	authReg := auth.RegistryFromContext(ctx)

	binName := override.BinaryName
	if binName == "" {
		binName = settings.BinaryNameFromContext(ctx)
	}

	chainOpts := []catalog.ChainCatalogOption{
		catalog.WithChainContext(ctx),
	}
	if binName != "" {
		chainOpts = append(chainOpts, catalog.WithChainBinaryName(binName))
	}
	if override.ReadOnly {
		chainOpts = append(chainOpts, catalog.WithReadOnlyChain(binName))
	}
	if override.ChainAllowedCatalogs != nil {
		chainOpts = append(chainOpts, catalog.WithAllowedCatalogs(override.ChainAllowedCatalogs))
	}
	if override.PerCatalogArtifacts != nil {
		chainOpts = append(chainOpts, catalog.WithPerCatalogArtifacts(override.PerCatalogArtifacts))
	}
	if override.DisallowLocalBuilds {
		// Keep local builds out of resolution entirely, so one cannot shadow a
		// published plugin of the same name only to be rejected by the fetcher.
		chainOpts = append(chainOpts, catalog.WithoutLocalBuilds())
	}
	if override.ChainMode != nil {
		chainOpts = append(chainOpts, catalog.WithPluginChainMode(*override.ChainMode))
	}
	if w := writer.FromContext(ctx); w != nil {
		chainOpts = append(chainOpts, catalog.WithPluginWarningHandler(func(msg string) {
			w.WarnStderrf("%s", msg)
		}))
	}

	sigPolicy, err := ResolveSignaturePolicy(ctx, appCfg, override.SignaturePolicy, fetcherLogger)
	if err != nil {
		return nil, err
	}

	chainAppCfg := appCfg
	if override.ExcludeOfficialCatalog && appCfg != nil && !appCfg.Settings.DisableOfficialCatalog {
		cfgCopy := *appCfg
		cfgCopy.Settings.DisableOfficialCatalog = true
		chainAppCfg = &cfgCopy
	}

	catalogFetcher, err := catalog.BuildPluginFetcher(chainAppCfg, authReg, fetcherLogger, chainOpts...)
	if err != nil {
		var catBuildErr *catalog.CatalogBuildError
		if override.ExcludeOfficialCatalog && !errors.As(err, &catBuildErr) {
			catalogFetcher, err = catalog.NewPluginFetcher(fetcherLogger, nil)
		}
		if err != nil {
			fetcherLogger.V(1).Info("plugin catalogs not available, plugin auto-fetch disabled", "error", err)
			return nil, fmt.Errorf("building plugin catalog fetcher: %w", err)
		}
	}

	cfg := plugin.FetcherConfig{
		CatalogFetcher:      catalogFetcher,
		Cache:               override.Cache,
		BinaryName:          binName,
		Logger:              fetcherLogger,
		AllowedCatalogs:     override.AllowedCatalogs,
		PerCatalogArtifacts: override.PerCatalogArtifacts,
		SignaturePolicy:     sigPolicy,
		DisallowLocalBuilds: override.DisallowLocalBuilds,
		ReadOnly:            override.ReadOnly,
	}
	if override.Platform != "" {
		cfg.Platform = override.Platform
	}
	if override.NoCache {
		cfg.NoCache = true
	}
	if err := ApplyPluginFetchConfig(appCfg, &cfg); err != nil {
		return nil, err
	}
	return plugin.NewFetcher(cfg), nil
}

// ApplyPluginFetchConfig copies the plugins.fetchTimeout, resolveTimeout,
// fetchConcurrency, and resolveConcurrency values from appCfg onto cfg. Unset
// config values resolve to the settings defaults. A nil appCfg leaves cfg
// unchanged so plugin.NewFetcher applies its own defaults.
func ApplyPluginFetchConfig(appCfg *config.Config, cfg *plugin.FetcherConfig) error {
	if appCfg == nil || cfg == nil {
		return nil
	}
	vals, err := appCfg.Plugins.ToFetchValues()
	if err != nil {
		return fmt.Errorf("plugins: %w", err)
	}
	cfg.FetchTimeout = vals.FetchTimeout
	cfg.ResolveTimeout = vals.ResolveTimeout
	cfg.FetchConcurrency = vals.FetchConcurrency
	cfg.ResolveConcurrency = vals.ResolveConcurrency
	return nil
}

// ErrSignaturePolicy indicates that the plugin signature verification policy
// could not be resolved or validated.
var ErrSignaturePolicy = errors.New("plugin signature policy")

// ResolveSignaturePolicy resolves and validates the effective plugin signature
// policy in priority order: explicit override, context policy (embedder), then
// application config. When falling back to application config, any saved
// configuration load error on ctx fails closed so invalid signature settings
// cannot disable verification, and the raw signature config is validated
// before disabled modes ("off" or empty) are converted to a nil policy.
func ResolveSignaturePolicy(ctx context.Context, appCfg *config.Config, override *plugin.SignaturePolicy, lgr logr.Logger) (*plugin.SignaturePolicy, error) {
	sigPolicy := override
	if sigPolicy == nil {
		sigPolicy = plugin.SignaturePolicyFromContext(ctx)
	}
	if sigPolicy == nil {
		if loadErr := config.LoadErrorFromContext(ctx); loadErr != nil {
			return nil, fmt.Errorf("%w: configuration failed to load: %w", ErrSignaturePolicy, loadErr)
		}
		if appCfg != nil {
			if err := appCfg.Plugins.Signatures.Validate(); err != nil {
				return nil, fmt.Errorf("%w: %w", ErrSignaturePolicy, err)
			}
		}
		sigPolicy = signaturePolicyFromConfig(appCfg, lgr)
	}
	if err := sigPolicy.Validate(); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrSignaturePolicy, err)
	}
	return sigPolicy, nil
}

// signaturePolicyFromConfig converts the app configuration's plugin signature
// settings into a SignaturePolicy using the shared plugin.SignaturePolicyFromRaw
// helper. Returns nil when the config is nil, mode is "off", empty, or invalid.
func signaturePolicyFromConfig(appCfg *config.Config, lgr logr.Logger) *plugin.SignaturePolicy {
	if appCfg == nil {
		return nil
	}
	sigCfg := appCfg.Plugins.Signatures
	policy, err := plugin.SignaturePolicyFromRaw(sigCfg.Mode, sigCfg.TrustedIssuers, sigCfg.TrustedIdentities)
	if err != nil {
		lgr.Info("invalid plugin signature mode in config, defaulting to off",
			"mode", sigCfg.Mode, "error", err)
		return nil
	}
	return policy
}

// ResolveOfficialAuthHandlers fetches all official auth handlers that are not
// already registered in the auth registry. Unlike the solution-level
// autoResolveOfficialAuthHandlers (which only resolves handlers referenced in a
// solution), this function resolves ALL missing official handlers to support
// direct CLI commands like "scafctl auth login github".
//
// It reads the official auth handler registry and auth registry from context,
// builds a plugin fetcher on demand, and uses the provided FetchCooldown to
// skip recently-failed fetches.
//
// Returns the auth handler plugin clients created (caller must defer Kill on
// each), or nil when no handlers needed resolution or fetching was not possible.
func ResolveOfficialAuthHandlers(
	ctx context.Context,
	authReg *auth.Registry,
	cooldown *plugin.FetchCooldown,
	pluginCfg *plugin.ProviderConfig,
	clientOpts ...plugin.ClientOption,
) ([]*plugin.AuthHandlerClient, error) {
	officialReg := authofficial.RegistryFromContext(ctx)
	if officialReg == nil || officialReg.Len() == 0 {
		return nil, nil
	}
	if authReg == nil {
		return nil, nil
	}

	// Collect handlers that are official but not yet registered.
	var missing []authofficial.AuthHandler
	for _, name := range officialReg.Names() {
		if authReg.Has(name) {
			continue
		}
		h, _ := officialReg.Get(name)
		if cooldown != nil && cooldown.OnCooldown(name) {
			continue
		}
		missing = append(missing, h)
	}
	if len(missing) == 0 {
		return nil, nil
	}

	lgr := logger.FromContext(ctx)
	fetcher, err := BuildPluginFetcher(ctx)
	if err != nil {
		if errors.Is(err, ErrSignaturePolicy) {
			return nil, err
		}
		if lgr != nil {
			lgr.V(1).Info("plugin fetcher not available for official auth handler auto-resolution", "error", err)
		}
		return nil, nil
	}

	deps := make([]solution.PluginDependency, len(missing))
	for i, h := range missing {
		deps[i] = h.ToPluginDependency()
	}
	if lgr != nil {
		names := make([]string, len(missing))
		for i, h := range missing {
			names[i] = h.Name
		}
		lgr.V(0).Info("auto-resolving official auth handlers", "handlers", names)
	}

	results, fetchErr := fetcher.FetchPlugins(ctx, deps, nil)
	if fetchErr != nil {
		// Record cooldown for all missing handlers on fetch failure.
		if cooldown != nil {
			for _, h := range missing {
				_ = cooldown.RecordFailure(h.Name)
			}
		}
		if lgr != nil {
			lgr.V(0).Info("auto-fetch of official auth handlers failed", "error", fetchErr)
		}
		return nil, nil // Best-effort -- don't fail CLI on fetch errors.
	}

	authClients, regErr := plugin.RegisterFetchedAuthHandlerPlugins(ctx, authReg, results, pluginCfg, clientOpts...)
	if regErr != nil {
		if lgr != nil {
			lgr.V(0).Info("registering auto-resolved official auth handlers failed", "error", regErr)
		}
		return nil, nil
	}

	return authClients, nil
}

// Entrypoint values reported by the metadata provider's "entrypoint" field.
// They describe how the host process was invoked. The host derives the value
// and delivers it to plugins via ProviderConfig.Settings["metadata"].
const (
	// EntrypointCLI is a one-shot command-line invocation (scafctl run ...).
	EntrypointCLI = "cli"
	// EntrypointAPI is a long-lived HTTP API server (scafctl serve).
	EntrypointAPI = "api"
	// EntrypointMCP is a long-lived MCP server (scafctl mcp serve).
	EntrypointMCP = "mcp"
	// EntrypointUnknown is used when the host could not be classified.
	EntrypointUnknown = "unknown"
)

// hostMetadataSettingsKey is the ProviderConfig.Settings key under which host
// runtime metadata is delivered to plugins.
const hostMetadataSettingsKey = "metadata"

// buildHostMetadataSettings serializes host runtime metadata (build info,
// entrypoint, command, args) plus the given solution metadata into the JSON
// blob delivered under Settings["metadata"]. A nil solution yields an empty
// solution object, which is the correct shape for pool-mode hosts that serve
// many solutions (per-solution metadata is delivered per-execution instead).
//
// An empty entrypoint is normalized to EntrypointUnknown so the serialized
// metadata never reports a blank/invalid entrypoint, regardless of caller.
func buildHostMetadataSettings(entrypoint string, sol *solution.Solution) (json.RawMessage, error) {
	if entrypoint == "" {
		entrypoint = EntrypointUnknown
	}

	type solutionMeta struct {
		Name        string   `json:"name"`
		Version     string   `json:"version"`
		DisplayName string   `json:"displayName"`
		Description string   `json:"description"`
		Category    string   `json:"category"`
		Tags        []string `json:"tags"`
		Source      string   `json:"source,omitempty"`
	}

	// Tags is documented as string[], so default to an empty slice; a nil
	// slice marshals to JSON null, which breaks consumers expecting an array
	// (this happens in pool mode and whenever the solution has no tags).
	solMeta := solutionMeta{Tags: []string{}}
	if sol != nil && sol.Metadata.Name != "" {
		solMeta.Name = sol.Metadata.Name
		solMeta.DisplayName = sol.Metadata.DisplayName
		solMeta.Description = sol.Metadata.Description
		solMeta.Category = sol.Metadata.Category
		if sol.Metadata.Tags != nil {
			solMeta.Tags = sol.Metadata.Tags
		}
		// Report the solution's runtime provenance (local path, else the
		// author-declared metadata.source) so the metadata provider surfaces
		// the same origin the proto SolutionMeta.Source carries.
		solMeta.Source = sol.Provenance()
		if sol.Metadata.Version != nil {
			solMeta.Version = sol.Metadata.Version.String()
		}
	}

	type hostMetadata struct {
		BuildVersion string       `json:"buildVersion"`
		Commit       string       `json:"commit"`
		BuildTime    string       `json:"buildTime"`
		Entrypoint   string       `json:"entrypoint"`
		Command      string       `json:"command"`
		Args         []string     `json:"args"`
		Solution     solutionMeta `json:"solution"`
	}

	meta := hostMetadata{
		BuildVersion: settings.VersionInformation.BuildVersion,
		Commit:       settings.VersionInformation.Commit,
		BuildTime:    settings.VersionInformation.BuildTime,
		Entrypoint:   entrypoint,
		Command:      strings.Join(os.Args, " "),
		Args:         os.Args,
		Solution:     solMeta,
	}

	return json.Marshal(meta)
}

// injectHostMetadataSettings populates cfg.Settings["metadata"] with host runtime
// information so that the metadata plugin (and any other plugin that cares) can
// return version, entrypoint, args, and solution metadata to callers.
//
// This is the per-call (one-shot) path: the plugin process is spawned for a
// single solution, so both host-static and per-solution metadata are delivered
// together via the one-time ConfigureProvider call. Pool-mode hosts must use
// HostStaticProviderConfig instead (see its doc for why).
//
// NOTE: os.Args is included in the serialized settings. This means command-line
// arguments (potentially including sensitive values) are visible to every plugin
// that receives this config over the local gRPC socket. For built-in and other
// first-party plugins this is acceptable, but scafctl can be configured to allow
// external (third-party/untrusted) plugins (disabled by default; see the API
// server's AllowExternal / DisableExternal controls). Operators who enable
// external plugins are trusting those binaries with the host command line, so
// avoid passing secrets via CLI flags in that configuration.
func injectHostMetadataSettings(cfg *plugin.ProviderConfig, sol *solution.Solution) {
	if cfg == nil {
		return
	}

	// Determine entrypoint from binary name heuristic.
	entrypoint := EntrypointCLI
	if cfg.BinaryName == "" {
		entrypoint = EntrypointUnknown
	}

	settings := buildPerSolutionSettings(entrypoint, sol)
	if settings == nil {
		return
	}

	if cfg.Settings == nil {
		cfg.Settings = make(map[string]json.RawMessage)
	}
	for k, v := range settings {
		cfg.Settings[k] = v
	}
}

// buildPerSolutionSettings builds the settings map delivered to plugins on every
// provider execution via ExecuteProviderRequest.settings. It returns the
// complete host metadata blob (host-static fields plus the per-solution
// sub-object) under the "metadata" key.
//
// The blob must be complete rather than solution-only because the SDK merges
// execute-time settings over configure-time settings at the key level: the
// execute-time "metadata" entry fully replaces the configure-time one. Pool-mode
// hosts configure pooled plugins once with an empty-solution blob, so this
// per-execution blob is what carries correct per-solution values (name, version,
// source, ...) to those plugins. Callers pass the entrypoint that matches the
// configure-time blob (see hostEntrypoint) so host-static fields -- crucially
// the entrypoint -- are preserved through the override.
//
// Returns nil when the blob cannot be marshaled, matching the fail-soft
// behavior of the configure-time injection path.
func buildPerSolutionSettings(entrypoint string, sol *solution.Solution) map[string]json.RawMessage {
	raw, err := buildHostMetadataSettings(entrypoint, sol)
	if err != nil {
		return nil
	}
	return map[string]json.RawMessage{hostMetadataSettingsKey: raw}
}

// hostEntrypoint resolves the host entrypoint (cli/api/mcp) used to build the
// per-execution metadata blob. In pool mode the authoritative value is the
// entrypoint the pool baked into its host-static baseConfig at load time, so it
// is read back from there to guarantee the per-execution blob preserves it
// through the key-level settings override. In per-call mode (no pool) it falls
// back to the binary-name heuristic used by injectHostMetadataSettings.
func hostEntrypoint(cfg *prepareConfig) string {
	if cfg.pluginPool != nil {
		base := cfg.pluginPool.BaseProviderConfig()
		if raw, ok := base.Settings[hostMetadataSettingsKey]; ok {
			var meta struct {
				Entrypoint string `json:"entrypoint"`
			}
			if err := json.Unmarshal(raw, &meta); err == nil && meta.Entrypoint != "" {
				return meta.Entrypoint
			}
		}
		// A pool is a long-lived server, never the one-shot CLI path, so fall
		// back to Unknown rather than the CLI heuristic when the base config
		// could not supply an entrypoint.
		return EntrypointUnknown
	}

	if cfg.pluginCfg != nil && cfg.pluginCfg.BinaryName != "" {
		return EntrypointCLI
	}
	return EntrypointUnknown
}

// HostStaticProviderConfig builds a ProviderConfig that carries host-static
// metadata (build version/commit/time, entrypoint, command, args) for delivery
// to pooled plugins at load time.
//
// Pool-mode hosts (long-lived MCP/API servers) start a plugin process once and
// share it across many solutions and concurrent requests, so the one-time
// ConfigureProvider call cannot safely carry per-solution metadata. The
// solution object is therefore intentionally left empty here; per-solution
// metadata is delivered per-execution via ExecuteProviderRequest.SolutionMetadata.
//
// Without this, pooled plugins would only ever receive an empty ProviderConfig,
// causing the metadata provider to report entrypoint "unknown" and empty
// version/command fields under pool-mode hosts.
func HostStaticProviderConfig(binaryName, entrypoint string) plugin.ProviderConfig {
	cfg := plugin.ProviderConfig{BinaryName: binaryName}

	raw, err := buildHostMetadataSettings(entrypoint, nil)
	if err != nil {
		return cfg
	}
	cfg.Settings = map[string]json.RawMessage{hostMetadataSettingsKey: raw}
	return cfg
}

// InjectHTTPClientSettings propagates the effective httpClient network policy
// (SSRF allowlists and proxy defaults) from ctx onto cfg.Settings["httpClient"]
// so external plugin providers configured once at startup or per-call observe
// the same rules as built-in HTTP clients.
//
// The field names match the host's own configuration keys, so a plugin reading
// them gets the same precedence: allowedPrivateCIDRs, when present, narrows the
// plugin to those ranges regardless of allowPrivateIPs.
func InjectHTTPClientSettings(ctx context.Context, cfg *plugin.ProviderConfig) {
	injectHTTPClientSettings(ctx, cfg)
}

func injectHTTPClientSettings(ctx context.Context, cfg *plugin.ProviderConfig) {
	if cfg == nil {
		return
	}

	appCfg := config.FromContext(ctx)
	cliDefaults := httpc.CLIProxyDefaultsFromContext(ctx)
	if appCfg == nil && !cliDefaults {
		return
	}

	var cidrs []string
	var cidrsSet bool
	var hasAppHTTPSetting bool
	if appCfg != nil {
		cidrs, cidrsSet = appCfg.HTTPClient.PrivateCIDRs()
		hasAppHTTPSetting = appCfg.HTTPClient.AllowPrivateIPs != nil ||
			cidrsSet ||
			appCfg.HTTPClient.TrustProxyResolution != nil ||
			appCfg.HTTPClient.TrustedProxy != nil
	}

	trustedProxy := httpc.TrustedProxyFromContext(ctx)
	trustProxyResolution := httpc.TrustProxyResolutionFromContext(ctx)

	// Only inject if there's something to communicate: either an explicit app
	// config field or an active CLI proxy default.
	if !hasAppHTTPSetting && !trustedProxy && !trustProxyResolution {
		return
	}

	// No omitempty on the allowlist: a present-but-empty list means "no
	// exceptions" and overrides allowPrivateIPs, while an absent one leaves the
	// flag in force. omitempty erases exactly that distinction, so a plugin
	// given {allowPrivateIPs: true, allowedPrivateCIDRs: []} would see only the
	// flag and widen back to every private range. nil marshals as null and an
	// empty slice as [], which keeps the two apart -- and PrivateCIDRs
	// guarantees a non-nil slice whenever the field was set.
	type httpClientSettings struct {
		AllowPrivateIPs      bool     `json:"allowPrivateIPs"`
		AllowedPrivateCIDRs  []string `json:"allowedPrivateCIDRs"`
		TrustProxyResolution bool     `json:"trustProxyResolution"`
		TrustedProxy         bool     `json:"trustedProxy"`
	}

	settings := httpClientSettings{
		TrustProxyResolution: trustProxyResolution,
		TrustedProxy:         trustedProxy,
	}
	if cidrsSet {
		settings.AllowedPrivateCIDRs = cidrs
	}
	if appCfg != nil && appCfg.HTTPClient.AllowPrivateIPs != nil {
		settings.AllowPrivateIPs = *appCfg.HTTPClient.AllowPrivateIPs
	}

	raw, err := json.Marshal(settings)
	if err != nil {
		return
	}

	if cfg.Settings == nil {
		cfg.Settings = make(map[string]json.RawMessage)
	}
	cfg.Settings["httpClient"] = json.RawMessage(raw)
}
