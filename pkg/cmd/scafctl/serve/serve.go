// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package serve

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/MakeNowJust/heredoc/v2"
	"github.com/Masterminds/semver/v3"
	"github.com/go-logr/logr"
	"github.com/oakwood-commons/scafctl/pkg/api"
	"github.com/oakwood-commons/scafctl/pkg/api/endpoints"
	"github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/catalog/catalogindex"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/httpc"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	pluginidentity "github.com/oakwood-commons/scafctl/pkg/plugin/identity"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin"
	"github.com/oakwood-commons/scafctl/pkg/provider/official"
	"github.com/oakwood-commons/scafctl/pkg/secrets"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/builder"
	"github.com/oakwood-commons/scafctl/pkg/solution/bundler"
	"github.com/oakwood-commons/scafctl/pkg/solution/prepare"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
)

// Options holds the options for the serve command.
type Options struct {
	Host       string
	Port       int
	TLSCert    string
	TLSKey     string
	EnableTLS  bool
	APIVersion string
	CliParams  *settings.Run
	IOStreams  *terminal.IOStreams
}

// CommandServe creates the `scafctl serve` command.
func CommandServe(cliParams *settings.Run, ioStreams *terminal.IOStreams, _ string) *cobra.Command {
	opts := &Options{
		CliParams: cliParams,
		IOStreams: ioStreams,
	}

	cmd := &cobra.Command{
		Use:   "serve",
		Short: "Start the REST API server",
		Long: strings.ReplaceAll(heredoc.Doc(`
			Start the scafctl REST API server.

			The API server exposes all major scafctl features as REST endpoints:
			solutions, providers, catalogs, schemas, eval, config, and more.

			The server uses chi for routing and Huma for OpenAPI-compliant
			endpoint registration, with support for Entra OIDC authentication,
			Prometheus metrics, OpenTelemetry tracing, and audit logging.

			Health probes at /health, /health/live, and /health/ready bypass
			authentication for orchestrator integration.

			OpenAPI documentation is served at /{version}/docs and the spec
			at /{version}/openapi.json.
		`), settings.CliBinaryName, cliParams.BinaryName),
		Example: strings.ReplaceAll(heredoc.Doc(`
			# Start the API server with defaults (port 8080)
			scafctl serve

			# Start on a custom port
			scafctl serve --port 9090

			# Start with TLS
			scafctl serve --enable-tls --tls-cert cert.pem --tls-key key.pem
		`), settings.CliBinaryName, cliParams.BinaryName),
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runServe(cmd.Context(), opts)
		},
	}

	cmd.Flags().StringVar(&opts.Host, "host", "", "Host to bind to (default from config or 127.0.0.1)")
	cmd.Flags().IntVar(&opts.Port, "port", 0, "Port to listen on (default from config or 8080)")
	cmd.Flags().StringVar(&opts.TLSCert, "tls-cert", "", "Path to TLS certificate")
	cmd.Flags().StringVar(&opts.TLSKey, "tls-key", "", "Path to TLS private key")
	cmd.Flags().BoolVar(&opts.EnableTLS, "enable-tls", false, "Enable TLS")
	cmd.Flags().StringVar(&opts.APIVersion, "api-version", "", "API version prefix (default from config or v1)")

	cmd.AddCommand(CommandOpenAPI(cliParams, ioStreams))

	return cmd
}

func runServe(ctx context.Context, opts *Options) error {
	lgr := logger.FromContext(ctx)
	cfg := config.FromContext(ctx)
	authReg := auth.RegistryFromContext(ctx)

	// Apply CLI flag overrides to config
	if cfg == nil {
		cfg = &config.Config{}
	}
	if opts.Host != "" {
		cfg.APIServer.Host = opts.Host
	}
	if opts.Port > 0 {
		cfg.APIServer.Port = opts.Port
	}
	if opts.EnableTLS {
		cfg.APIServer.TLS.Enabled = true
	}
	if opts.TLSCert != "" {
		cfg.APIServer.TLS.Cert = opts.TLSCert
	}
	if opts.TLSKey != "" {
		cfg.APIServer.TLS.Key = opts.TLSKey
	}
	if opts.APIVersion != "" {
		cfg.APIServer.APIVersion = opts.APIVersion
	}

	// Load provider registry
	reg, err := builtin.DefaultRegistry(ctx)
	if err != nil {
		return fmt.Errorf("initializing provider registry: %w", err)
	}

	if err := configureAuthServerMode(ctx, authReg, cfg, lgr); err != nil {
		return fmt.Errorf("configuring auth server mode: %w", err)
	}

	// Build official provider registry for auto-resolution before parsing
	// plugin allow/deny policies so unqualified official plugin names in
	// allowedPlugins (e.g. "exec") normalize cleanly to "official/exec".
	var officialReg *official.Registry
	if cfg.Settings.DisableOfficialProviders {
		lgr.V(1).Info("official provider auto-resolution disabled by settings")
	} else if officialReg = official.RegistryFromContext(ctx); officialReg == nil {
		officialReg = official.NewRegistry()
	}

	denyPolicy, denyErr := plugin.BuildDenyPolicy(cfg.APIServer.Plugins.DeniedPlugins, cfg.APIServer.Plugins.AllowedPlugins)
	if denyErr != nil {
		return fmt.Errorf("invalid plugin denylist: %w", denyErr)
	}

	// Parse plugin allowlist at startup boundary (validates "catalog/plugin" format).
	var perCatalog map[string]catalog.PluginPolicy
	if len(cfg.APIServer.Plugins.AllowedPlugins) > 0 {
		normalizedAllowed := normalizeServerAllowedPlugins(cfg.APIServer.Plugins.AllowedPlugins, officialReg)
		parsed, parseErr := plugin.ParseAllowedPlugins(normalizedAllowed)
		if parseErr != nil {
			return fmt.Errorf("invalid plugin allowlist: %w", parseErr)
		}
		perCatalog = plugin.GroupByCatalog(parsed)
	}

	// AllowedCatalogs controls which catalogs participate in the chain.
	catalogNames := cfg.APIServer.Plugins.AllowedCatalogs

	// If a catalog is in allowedCatalogs but has no plugins assigned in
	// allowedPlugins, backfill it with a deny-all policy so
	// BuildCatalogChain wraps it with an empty allowlist.
	perCatalog = populateCatalogPolicies(catalogNames, perCatalog)
	perCatalog = denyPolicy.FilterCatalogPolicies(perCatalog)
	// Build plugin fetcher for auto-fetching plugin binaries from catalogs.
	// Chain construction respects catalog and per-catalog artifact allowlists.
	var pluginFetcher *plugin.Fetcher
	var pluginCache *plugin.Cache
	if !cfg.APIServer.Plugins.DisableDiskCache {
		cacheMaxSize, sizeErr := pluginCacheMaxSize(cfg)
		if sizeErr != nil {
			return fmt.Errorf("invalid plugin cache size: %w", sizeErr)
		}
		mc, cacheErr := plugin.NewManagedCache(settings.PluginCacheDirFor(opts.CliParams.BinaryName), cacheMaxSize)
		if cacheErr != nil {
			lgr.V(1).Info("managed plugin cache unavailable, falling back to unbounded", "error", cacheErr)
		} else {
			if warmErr := mc.WarmUp(); warmErr != nil {
				lgr.V(1).Info("plugin cache warm-up failed", "error", warmErr)
			}
			pluginCache = mc
		}
	}
	if fetcher, fetchErr := prepare.BuildPluginFetcherWithConfig(
		ctx,
		buildServerPluginFetcherOverrides(catalogNames, perCatalog, pluginCache, cfg.APIServer.Plugins.DisableDiskCache),
	); fetchErr == nil {
		pluginFetcher = fetcher
	} else if errors.As(fetchErr, new(*catalog.CatalogBuildError)) || errors.Is(fetchErr, prepare.ErrSignaturePolicy) {
		return fmt.Errorf("building plugin fetcher: %w", fetchErr)
	} else {
		lgr.V(1).Info("plugin fetcher not available; official providers will not be pre-loaded", "error", fetchErr)
	}
	compositeReg := provider.NewCompositeRegistryFromBase(reg)
	pluginPool := createVersionedPluginPool(ctx, officialReg, pluginFetcher, perCatalog, compositeReg, lgr, cfg)
	// Pre-load official providers (filtered by per-catalog allowlist).
	// pluginPool := createPluginPool(ctx, officialReg, pluginFetcher, perCatalog, reg, lgr, cfg, bareNames)

	// Build the catalog index once at server start so handlers can bind a
	// fully-qualified provider reference's registry to a configured catalog.
	catalogIndex := catalogindex.FromConfig(cfg)

	// Build server options
	serverOpts := []api.ServerOption{
		api.WithServerLogger(*lgr),
		api.WithServerConfig(cfg),
		api.WithServerRegistry(reg),
		api.WithServerCompositeRegistry(compositeReg),
		api.WithServerContext(ctx),
		api.WithServerVersion(settings.EffectiveVersionFromContext(ctx)),
		api.WithServerEngineVersion(settings.EngineVersion()),
		api.WithServerPluginPool(pluginPool),
		api.WithServerCatalogIndex(catalogIndex),
	}
	if authReg != nil {
		serverOpts = append(serverOpts, api.WithServerAuthRegistry(authReg))
	}
	if secretStore := secrets.FromContext(ctx); secretStore != nil {
		serverOpts = append(serverOpts, api.WithServerSecretStore(secretStore))
	}
	if pluginFetcher != nil {
		serverOpts = append(serverOpts, api.WithServerPluginFetcher(pluginFetcher))
	}
	if officialReg != nil {
		serverOpts = append(serverOpts, api.WithServerOfficialProviders(officialReg))
	}

	// Create server
	srv, err := api.NewServer(serverOpts...)
	if err != nil {
		return fmt.Errorf("creating API server: %w", err)
	}

	// Setup middleware (two-layer: global + API)
	// Use the server's own cancellable context so the rate-limit cleanup
	// goroutine is stopped when the server shuts down, not when the outer
	// cobra command context is eventually cancelled.
	apiRouter, err := api.SetupMiddleware(srv.Context(), srv.Router(), &cfg.APIServer, *lgr)
	if err != nil {
		return fmt.Errorf("setting up middleware: %w", err)
	}
	srv.SetAPIRouter(apiRouter)

	// Initialize Huma API
	srv.InitAPI()

	// Register all endpoints
	handlerCtx := srv.HandlerCtx()
	endpoints.RegisterAll(srv.API(), srv.Router(), handlerCtx)

	// Surface exposure warnings on stderr before the server blocks.
	emitStartupWarnings(writer.FromContext(ctx), srv.StartupWarnings())

	// Start server (blocks until SIGINT/SIGTERM)
	return srv.Start()
}

func buildServerPluginFetcherOverrides(
	catalogNames []string,
	perCatalog map[string]catalog.PluginPolicy,
	pluginCache *plugin.Cache,
	disableDiskCache bool,
) prepare.PluginFetcherOverrides {
	strictChain := catalog.ChainModeStrict
	return prepare.PluginFetcherOverrides{
		AllowedCatalogs:      catalogNames,
		ChainAllowedCatalogs: catalogNames,
		PerCatalogArtifacts:  perCatalog,
		Cache:                pluginCache,
		NoCache:              disableDiskCache,
		// The server only runs published plugins, never ones built on its host,
		// and never falls through past an unavailable/unauthenticated catalog.
		DisallowLocalBuilds: true,
		ChainMode:           &strictChain,
	}
}

// emitStartupWarnings writes each startup warning to stderr via w.
//
// These go through the writer's stderr stream rather than the logger because
// the default logging level discards Info, which would make a security
// warning invisible in exactly the default configuration an operator is most
// likely to be running. stderr also keeps stdout clean for machine-readable
// output. Extracted as its own function so the emission path (which stream,
// which format) has direct test coverage independent of the rest of the
// server bring-up in runServe.
func emitStartupWarnings(w *writer.Writer, warnings []string) {
	for _, warning := range warnings {
		w.WarnStderrf("%s", warning)
	}
}

func createPluginPool(ctx context.Context, officialReg *official.Registry, pluginFetcher *plugin.Fetcher, perCatalog map[string]catalog.PluginPolicy, reg *provider.Registry, lgr *logr.Logger, cfg *config.Config, bareNames []string) *plugin.Pool { //nolint:unused //will remove when versioned pool is fully integrated
	denyPolicy := resolveServeDenyPolicy(cfg)
	var pluginClients []*plugin.Client
	if officialReg != nil && pluginFetcher != nil {
		preloadOpts := configurePreloadOptions(perCatalog, []PreLoadOption{
			WithDeniedPlugins(denyPolicy),
			withPreloadConfig(cfg),
		}, official.CatalogName)
		clients, preloadErr := preloadOfficialProviders(ctx, reg, officialReg, pluginFetcher, preloadOpts...)
		if preloadErr != nil {
			lgr.V(0).Info("warning: some official providers could not be pre-loaded", "error", preloadErr)
		}
		pluginClients = clients
	}

	// Create plugin pool (bare-name fast-reject for external plugins).
	pluginPool := buildPluginPool(ctx, cfg, pluginFetcher, reg, lgr, pluginClients, bareNames)
	return pluginPool
}

// createVersionedPluginPool pre-loads official providers into the composite registry
// and builds a VersionPool, the version-aware analogue of createPluginPool.
// Official providers are registered into the composite's external (versioned)
// tier via preloadVersionedOfficialProviders and adopted into the returned
// *plugin.VersionPool keyed by {catalog, name, version}. Pre-load failures are
// logged and do not abort server startup.
func createVersionedPluginPool(ctx context.Context, officialReg *official.Registry, pluginFetcher *plugin.Fetcher, perCatalog map[string]catalog.PluginPolicy, reg *provider.CompositeRegistry, lgr *logr.Logger, cfg *config.Config) *plugin.VersionPool {
	denyPolicy := resolveServeDenyPolicy(cfg)
	var pluginClients []*plugin.VersionedClient
	if officialReg != nil && pluginFetcher != nil {
		preloadOpts := configurePreloadOptions(perCatalog, []PreLoadOption{
			WithDeniedPlugins(denyPolicy),
			withPreloadConfig(cfg),
		}, official.CatalogName)
		clients, preloadErr := preloadVersionedOfficialProviders(ctx, reg, officialReg, pluginFetcher.FetchPlugins, buildVersionedPreloadDeps, preloadOpts...)
		if preloadErr != nil {
			lgr.V(0).Info("warning: some official providers could not be pre-loaded", "error", preloadErr)
		}
		pluginClients = clients
	}

	// Create versioned plugin pool (catalog-aware per-catalog allowlist fast-reject).
	pluginPool := buildVersionedPluginPool(ctx, cfg, pluginFetcher, reg, lgr, pluginClients, perCatalog)
	return pluginPool
}

// resolveServeDenyPolicy builds the effective DenyPolicy from cfg, failing
// closed (default ["exec"] deny) if an unvalidated Config carries malformed
// entries rather than returning nil.
func resolveServeDenyPolicy(cfg *config.Config) *plugin.DenyPolicy {
	if cfg == nil {
		pol, _ := plugin.BuildDenyPolicy(nil, nil)
		return pol
	}
	pol, err := plugin.BuildDenyPolicy(cfg.APIServer.Plugins.DeniedPlugins, cfg.APIServer.Plugins.AllowedPlugins)
	if err != nil {
		return plugin.NewDenyPolicy(plugin.DeniedPlugin("exec"))
	}
	return pol
}

func normalizeServerAllowedPlugins(raw []string, officialReg *official.Registry) []string {
	if len(raw) == 0 || officialReg == nil {
		return raw
	}
	out := make([]string, len(raw))
	for i, entry := range raw {
		if !strings.Contains(entry, "/") {
			if _, ok := officialReg.Get(entry); ok {
				out[i] = official.CatalogName + "/" + entry
				continue
			}
		}
		out[i] = entry
	}
	return out
}

func populateCatalogPolicies(catalogNames []string, perCatalog map[string]catalog.PluginPolicy) map[string]catalog.PluginPolicy {
	if len(catalogNames) > 0 {
		if perCatalog == nil {
			perCatalog = make(map[string]catalog.PluginPolicy, len(catalogNames))
		}
		for _, name := range catalogNames {
			if _, exists := perCatalog[name]; !exists {
				perCatalog[name] = catalog.PluginPolicy{Plugins: []string{}}
			}
		}
	}
	return perCatalog
}

// pluginCacheMaxSize returns the configured plugin cache size in bytes.
// Falls back to settings.DefaultPluginCacheMaxSize when the config field is empty.
func pluginCacheMaxSize(cfg *config.Config) (int64, error) {
	raw := cfg.APIServer.Plugins.DiskCacheMaxSize
	if raw == "" {
		raw = settings.DefaultPluginCacheMaxSize
	}
	return builder.ParseByteSize(raw)
}

func configurePreloadOptions(perCatalog map[string]catalog.PluginPolicy, preloadOpts []PreLoadOption, catalogName string) []PreLoadOption {
	// When perCatalog is nil (no allowlist configured), no filter is applied.
	if perCatalog != nil {
		// An allowlist is configured; determine official catalog policy.
		policy, ok := perCatalog[catalogName]
		switch {
		case !ok:
			// catalog absent from policy map: deny all.
			preloadOpts = append(preloadOpts, WithAllowedPlugins([]string{}))
		case policy.AllowAll:
			// Wildcard ("catalog/*"): no filter needed.
		default:
			// Explicit list of allowed plugins.
			preloadOpts = append(preloadOpts, WithAllowedPlugins(policy.Plugins))
		}
	}
	return preloadOpts
}

type preLoadOptions struct {
	allowedPlugins     map[string]bool
	denyPolicy         *plugin.DenyPolicy
	grpcMaxMessageSize int
}

type PreLoadOption func(*preLoadOptions)

func WithDeniedPlugins(policy *plugin.DenyPolicy) PreLoadOption {
	return func(opts *preLoadOptions) {
		opts.denyPolicy = policy
	}
}

func withPreloadConfig(cfg *config.Config) PreLoadOption {
	return func(opts *preLoadOptions) {
		if cfg != nil && cfg.Plugins.GRPCMaxMessageSize > 0 {
			opts.grpcMaxMessageSize = cfg.Plugins.GRPCMaxMessageSize
		}
	}
}

type sandboxWrappingExternalRegistry struct {
	inner *provider.CompositeRegistry
}

func (r sandboxWrappingExternalRegistry) RegisterExternal(p provider.Provider, opts ...provider.VersionedRegistryOptionFunc) error {
	return r.inner.RegisterExternal(plugin.WrapAPISandboxedProvider(p), opts...)
}

func preloadServerClientOpts(ctx context.Context, grpcMaxMsgSize int) []plugin.ClientOption {
	opts := plugin.ProviderClientOptions(ctx)
	opts = append(opts, plugin.AuthClientOptsFromContext(ctx)...)
	if grpcMaxMsgSize > 0 {
		opts = append(opts, plugin.WithGRPCMaxMessageSize(grpcMaxMsgSize))
	}
	return opts
}

func WithAllowedPlugins(plugins []string) PreLoadOption {
	return func(opts *preLoadOptions) {
		if plugins == nil {
			// nil means "no filter" — leave allowedPlugins unchanged.
			return
		}
		// Non-nil (including empty) sets an explicit allowlist.
		// An empty slice means "deny all".
		if opts.allowedPlugins == nil {
			opts.allowedPlugins = make(map[string]bool, len(plugins))
		}
		for _, p := range plugins {
			opts.allowedPlugins[p] = true
		}
	}
}

// preloadOfficialProviders fetches all official providers and registers them
// into the provider registry. This is called at server startup so that
// extracted providers (exec, directory, git, etc.) are immediately available
// for all API endpoints without per-request gRPC spawn overhead.
//
// Returns the plugin clients that must be killed on server shutdown.
// Logs warnings for providers that fail to load but does not fail the
// server startup.
func preloadOfficialProviders(
	ctx context.Context,
	reg *provider.Registry,
	officialReg *official.Registry,
	fetcher *plugin.Fetcher,
	opts ...PreLoadOption,
) ([]*plugin.Client, error) {
	options := &preLoadOptions{}
	for _, opt := range opts {
		opt(options)
	}
	lgr := logger.FromContext(ctx)

	deps := buildPreloadDeps(officialReg, reg, options, lgr)

	if len(deps) == 0 {
		return nil, nil
	}

	if fetcher == nil {
		if lgr != nil {
			lgr.V(1).Info("plugin fetcher not available; cannot pre-load official providers")
		}
		return nil, nil
	}

	if lgr != nil {
		names := make([]string, len(deps))
		for i, d := range deps {
			names[i] = d.DisplayName()
		}
		lgr.V(0).Info("pre-loading official providers for API server", "providers", names)
	}
	start := time.Now()
	fetchResults, fetchErr := fetcher.FetchPlugins(ctx, deps, nil)
	lgr.V(1).Info("official provider fetch complete", "duration", time.Since(start).String(), "success", fetchErr == nil)
	// Release cache pins — once RegisterFetchedPlugins execs each binary,
	// the OS has it mapped in memory and the on-disk file can be evicted.
	// Placed before the error check so partial results are released on failure.
	defer func() {
		for i := range fetchResults {
			if fetchResults[i].Release != nil {
				fetchResults[i].Release()
			}
		}
	}()
	if fetchErr != nil {
		return nil, fmt.Errorf("fetching official providers: %w", fetchErr)
	}

	clientOpts := preloadServerClientOpts(ctx, options.grpcMaxMessageSize)
	baseCfg := apiBaseProviderConfig(ctx, config.FromContext(ctx))

	clients, regErr := plugin.RegisterFetchedPlugins(ctx, reg, fetchResults, &baseCfg, clientOpts...)
	if regErr != nil {
		return nil, fmt.Errorf("registering official providers: %w", regErr)
	}
	for _, provName := range []string{"env", "directory"} {
		if p, ok := reg.Get(provName); ok {
			reg.Unregister(provName)
			_ = reg.Register(plugin.WrapAPISandboxedProvider(p))
		}
	}

	if lgr != nil {
		lgr.V(0).Info("pre-loaded official providers", "count", len(clients))
	}

	return clients, nil
}

// buildPreloadDeps determines which official providers need to be fetched
// based on the allowlist and what's already registered.
func buildPreloadDeps(
	officialReg *official.Registry,
	reg *provider.Registry,
	options *preLoadOptions,
	lgr *logr.Logger,
) []solution.PluginDependency {
	providers := officialReg.Names()
	deps := make([]solution.PluginDependency, 0, len(providers))
	for _, name := range providers {
		if options.denyPolicy.IsDenied(official.CatalogName, name) {
			if lgr != nil {
				lgr.V(1).Info("official provider denied by policy, skipping pre-load", "provider", name)
			}
			continue
		}
		if options.allowedPlugins != nil && !options.allowedPlugins[name] {
			if lgr != nil {
				lgr.V(1).Info("official provider not allowed, skipping pre-load", "provider", name)
			}
			continue
		}
		p, ok := officialReg.Get(name)
		if !ok {
			continue
		}
		// Skip providers already in the registry (e.g., builtins)
		if reg.Has(name) {
			if lgr != nil {
				lgr.V(1).Info("official provider already registered, skipping pre-load", "provider", name)
			}
			continue
		}
		deps = append(deps, p.ToPluginDependency())
	}
	return deps
}

// fetchPluginsFunc fetches plugin binaries for the given dependencies. Its
// signature matches (*plugin.Fetcher).FetchPlugins, so a fetcher's method value
// can be passed directly; tests can inject a fake without a real fetcher.
type fetchPluginsFunc func(ctx context.Context, plugins []solution.PluginDependency, lockPlugins []bundler.LockPlugin) ([]plugin.FetchResult, error)

// buildPreloadDepsFunc determines which official providers need to be fetched.
// It is injected into preloadVersionedOfficialProviders so callers can supply
// buildVersionedPreloadDeps (or a test double).
type buildPreloadDepsFunc func(officialReg *official.Registry, options *preLoadOptions, lgr *logr.Logger) []solution.PluginDependency

// preloadVersionedOfficialProviders fetches all official providers and registers them
// into the composite provider registry via RegisterFetchedPluginsV2. Unlike
// preloadOfficialProviders it does not take a *plugin.Fetcher; instead it takes
// a fetchPlugins function value and a buildDeps function, keeping it decoupled
// from concrete fetcher and dedup implementations for testability.
//
// Returns the versioned plugin clients that must be killed on server shutdown.
// Logs warnings for providers that fail to load but does not fail startup.
func preloadVersionedOfficialProviders(
	ctx context.Context,
	reg *provider.CompositeRegistry,
	officialReg *official.Registry,
	fetchPlugins fetchPluginsFunc,
	buildDeps buildPreloadDepsFunc,
	opts ...PreLoadOption,
) ([]*plugin.VersionedClient, error) {
	options := &preLoadOptions{}
	for _, opt := range opts {
		opt(options)
	}
	lgr := logger.FromContext(ctx)

	deps := buildDeps(officialReg, options, lgr)
	for i := range deps {
		deps[i].Catalog = official.CatalogName
	}
	if len(deps) == 0 {
		return nil, nil
	}

	if fetchPlugins == nil {
		if lgr != nil {
			lgr.V(1).Info("plugin fetcher not available; cannot pre-load official providers")
		}
		return nil, nil
	}

	if lgr != nil {
		names := make([]string, len(deps))
		for i, d := range deps {
			names[i] = d.DisplayName()
		}
		lgr.V(0).Info("pre-loading official providers for API server", "providers", names)
	}
	start := time.Now()
	fetchResults, fetchErr := fetchPlugins(ctx, deps, nil)
	lgr.V(1).Info("official provider fetch complete", "duration", time.Since(start).String(), "success", fetchErr == nil)
	// Release cache pins — once RegisterFetchedPluginsV2 execs each binary,
	// the OS has it mapped in memory and the on-disk file can be evicted.
	// Placed before the error check so partial results are released on failure.
	defer func() {
		for i := range fetchResults {
			if fetchResults[i].Release != nil {
				fetchResults[i].Release()
			}
		}
	}()
	if fetchErr != nil {
		return nil, fmt.Errorf("fetching official providers: %w", fetchErr)
	}

	clientOpts := preloadServerClientOpts(ctx, options.grpcMaxMessageSize)
	baseCfg := apiBaseProviderConfig(ctx, config.FromContext(ctx))

	clients, regErr := plugin.RegisterFetchedVersionedPlugins(ctx, sandboxWrappingExternalRegistry{inner: reg}, fetchResults, &baseCfg, nil, nil, clientOpts...)
	if regErr != nil {
		return nil, fmt.Errorf("registering official providers: %w", regErr)
	}

	if lgr != nil {
		lgr.V(0).Info("pre-loaded official providers", "count", len(clients))
	}

	return clients, nil
}

// buildVersionedPreloadDeps determines which official providers need to be fetched
// based on the allowlist. Unlike buildPreloadDeps it does not consult a
// provider registry to skip already-registered providers; instead it skips
// duplicate consecutive names by comparing each name against the previously
// accepted one. This works because official.Registry.Names() returns a sorted
// list, so any duplicates are adjacent.
func buildVersionedPreloadDeps(
	officialReg *official.Registry,
	options *preLoadOptions,
	lgr *logr.Logger,
) []solution.PluginDependency {
	providers := officialReg.Names()
	deps := make([]solution.PluginDependency, 0, len(providers))
	prev := ""
	for _, name := range providers {
		if options.denyPolicy.IsDenied(official.CatalogName, name) {
			if lgr != nil {
				lgr.V(1).Info("official provider denied by policy, skipping pre-load", "provider", name)
			}
			continue
		}
		if options.allowedPlugins != nil && !options.allowedPlugins[name] {
			if lgr != nil {
				lgr.V(1).Info("official provider not allowed, skipping pre-load", "provider", name)
			}
			continue
		}
		// Skip duplicate consecutive names (Names() is sorted).
		if name == prev {
			if lgr != nil {
				lgr.V(1).Info("official provider already seen, skipping pre-load", "provider", name)
			}
			continue
		}
		p, ok := officialReg.Get(name)
		if !ok {
			continue
		}
		deps = append(deps, p.ToPluginDependency())
		prev = name
	}
	return deps
}

// buildPluginPool creates a Pool configured from the API server settings and
// adopts any pre-loaded official plugin clients into it.
func buildPluginPool(ctx context.Context, cfg *config.Config, fetcher *plugin.Fetcher, reg *provider.Registry, lgr *logr.Logger, preloaded []*plugin.Client, allowedPluginNames []string) *plugin.Pool {
	denyPolicy := resolveServeDenyPolicy(cfg)
	baseCfg := apiBaseProviderConfig(ctx, cfg)
	poolOpts := []plugin.PoolOption{
		plugin.WithIdleTimeout(5 * time.Minute),
		plugin.WithMaxPlugins(50),
		plugin.WithDisableExternal(!cfg.APIServer.Plugins.AllowExternal),
		plugin.WithDeniedPlugins(denyPolicy),
		// Deliver host-static runtime metadata (build info, entrypoint,
		// command, args) and explicit httpClient policy to pooled plugins so
		// Settings-driven plugins behave consistently under this long-lived
		// API host while keeping fail-closed proxy defaults.
		plugin.WithBaseProviderConfig(baseCfg),
	}
	if len(allowedPluginNames) > 0 {
		poolOpts = append(poolOpts, plugin.WithAllowedPlugins(allowedPluginNames))
	}
	// Wire auth host dependencies so plugins can use host auth
	if authOpts := plugin.AuthClientOptsFromContext(ctx); len(authOpts) > 0 {
		poolOpts = append(poolOpts, plugin.WithClientOptions(authOpts...))
	}
	// Operator-wide environment grants (plugins.env.allow) widen every
	// sanitized pooled plugin's environment; per-plugin grants arrive with
	// the solution dependency at Ensure time.
	if grants := plugin.EnvGrantOptions(ctx, cfg); len(grants) > 0 {
		poolOpts = append(poolOpts, plugin.WithClientOptions(grants...))
	}
	// Wire gRPC max message size from config
	if cfg.Plugins.GRPCMaxMessageSize > 0 {
		poolOpts = append(poolOpts, plugin.WithClientOptions(plugin.WithGRPCMaxMessageSize(cfg.Plugins.GRPCMaxMessageSize)))
	}
	pool := plugin.NewPool(ctx, fetcher, reg, *lgr, poolOpts...)
	for _, c := range preloaded {
		// Query the client for provider names it registered so the pool can
		// unregister them on eviction/death.
		var providers []string
		if names, err := c.GetProviders(ctx); err == nil {
			providers = names
		}
		pool.Adopt(c.Name(), c, solution.PluginDependency{
			Name: c.Name(),
			Kind: solution.PluginKindProvider,
		}, providers)
	}
	return pool
}

// buildVersionedPluginPool creates a VersionPool configured from the API server
// settings and adopts any pre-loaded official plugin clients into it. Each
// client is adopted under its full external identity: the catalog and resolved
// version recorded on the VersionedClient, so the pool keys it by
// {catalog, name, version} exactly as a spawned plugin would be. A client whose
// recorded version is not a concrete semver is skipped (it cannot be keyed in
// the version index) and logged.
func buildVersionedPluginPool(ctx context.Context, cfg *config.Config, fetcher *plugin.Fetcher, reg *provider.CompositeRegistry, lgr *logr.Logger, preloaded []*plugin.VersionedClient, perCatalog map[string]catalog.PluginPolicy) *plugin.VersionPool {
	denyPolicy := resolveServeDenyPolicy(cfg)
	perCatalog = denyPolicy.FilterCatalogPolicies(perCatalog)
	baseCfg := apiBaseProviderConfig(ctx, cfg)
	poolOpts := []plugin.Option{
		plugin.WithVersionPoolIdleTimeout(5 * time.Minute),
		plugin.WithVersionPoolMaxPlugins(50),
		plugin.WithVersionPoolDisableExternal(!cfg.APIServer.Plugins.AllowExternal),
		plugin.WithVersionPoolDeniedPlugins(denyPolicy),
		plugin.WithLogger(*lgr),
		// Deliver host-static runtime metadata (build info, entrypoint,
		// command, args) and explicit httpClient policy to pooled plugins so
		// Settings-driven plugins behave consistently under this long-lived
		// API host while keeping fail-closed proxy defaults.
		plugin.WithVersionPoolBaseProviderConfig(baseCfg),
	}
	if len(perCatalog) > 0 {
		poolOpts = append(poolOpts, plugin.WithVersionPoolAllowedPlugins(perCatalog))
	}
	// Wire auth host dependencies so plugins can use host auth
	if authOpts := plugin.AuthClientOptsFromContext(ctx); len(authOpts) > 0 {
		poolOpts = append(poolOpts, plugin.WithVersionPoolClientOptions(authOpts...))
	}
	// Operator-wide environment grants (plugins.env.allow) widen every
	// sanitized pooled plugin's environment; per-plugin grants arrive with
	// the solution dependency at Ensure time.
	if grants := plugin.EnvGrantOptions(ctx, cfg); len(grants) > 0 {
		poolOpts = append(poolOpts, plugin.WithVersionPoolClientOptions(grants...))
	}
	// Wire gRPC max message size from config
	if cfg.Plugins.GRPCMaxMessageSize > 0 {
		poolOpts = append(poolOpts, plugin.WithVersionPoolClientOptions(plugin.WithGRPCMaxMessageSize(cfg.Plugins.GRPCMaxMessageSize)))
	}
	pool := plugin.NewVersionPool(ctx, fetcher, reg, poolOpts...)
	for _, vc := range preloaded {
		if vc == nil {
			continue
		}
		version, err := semver.NewVersion(vc.Version)
		if err != nil {
			lgr.V(1).Info("skipping adopt of preloaded plugin with unparseable version",
				"plugin", vc.Name(), "version", vc.Version, "error", err)
			continue
		}
		// Query the client for provider names it registered so the pool can
		// unregister them on eviction/death.
		var providers []string
		if names, gErr := vc.GetProviders(ctx); gErr == nil {
			providers = names
		}
		id := pluginidentity.NewPluginIdentity(vc.Name(), vc.Catalog)
		pool.Adopt(id, version, vc.Client, solution.PluginDependency{
			Name:    vc.Name(),
			Kind:    solution.PluginKindProvider,
			Catalog: vc.Catalog,
		}, providers)
	}
	return pool
}

func authPluginSettings(cfg *config.Config, handlerName string) ([]byte, error) {
	raw, ok := cfg.APIServer.Auth.Handlers[handlerName]
	if !ok || raw == nil {
		return nil, nil
	}
	data, err := json.Marshal(raw)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal auth plugin settings for %q: %w", handlerName, err)
	}
	return data, nil
}

// activateAuthPluginServerMode iterates registered auth handlers and calls
// ActivateServerMode on each one that has server-mode settings configured
// in cfg.APIServer.Auth.Handlers. This switches plugins from CLI flows to
// server flows (client_credentials, WIF, OBO).
func activateAuthPluginServerMode(ctx context.Context, registry *auth.Registry, cfg *config.Config, lgr *logr.Logger) error {
	if len(cfg.APIServer.Auth.Handlers) == 0 {
		return nil
	}

	if registry == nil {
		return fmt.Errorf("auth registry not available for server-mode activation")
	}

	for handlerName := range cfg.APIServer.Auth.Handlers {
		handler, err := registry.Get(handlerName)
		if err != nil {
			return fmt.Errorf("auth handler %q not found in registry: %w", handlerName, err)
		}

		activator, ok := handler.(auth.ServerMode)
		if !ok {
			return fmt.Errorf("auth handler %q does not support server mode", handlerName)
		}

		settings, err := authPluginSettings(cfg, handlerName)
		if err != nil {
			return fmt.Errorf("auth handler %q settings: %w", handlerName, err)
		}
		if settings == nil {
			return fmt.Errorf("auth handler %q has no server mode settings configured", handlerName)
		}

		if err := activator.ActivateServerMode(ctx, settings); err != nil {
			return fmt.Errorf("activating server mode on auth handler %q: %w", handlerName, err)
		}
		lgr.V(0).Info("activated server mode on auth plugin", "handler", handlerName)
	}

	return nil
}

// disableNonServerModeHandlers disables all auth handlers that were not
// activated in server mode. This prevents CLI-only handlers (device-code,
// browser-based flows) from being invoked in the non-interactive API server.
func disableNonServerModeHandlers(registry *auth.Registry, cfg *config.Config, lgr *logr.Logger) {
	for _, name := range registry.List() {
		if _, configured := cfg.APIServer.Auth.Handlers[name]; configured {
			continue
		}
		if err := registry.Disable(name, "not configured for server mode"); err == nil {
			lgr.V(0).Info("disabled auth handler not configured for server mode", "handler", name)
		}
	}
}

// configureAuthServerMode activates server mode on auth handler plugins for API-mode token acquisition.
// This tells plugins to switch from CLI flows  to server flows
// and disables non-server-mode handlers.
func configureAuthServerMode(ctx context.Context, registry *auth.Registry, cfg *config.Config, lgr *logr.Logger) error {
	if err := activateAuthPluginServerMode(ctx, registry, cfg, lgr); err != nil {
		return fmt.Errorf("activating auth plugin server mode: %w", err)
	}
	if registry != nil {
		// Disable auth handlers that were not activated in server mode.
		// In API mode, only handlers with explicit server-mode settings should
		// be usable — others would fall back to CLI flows (device-code) which
		// cannot work in a non-interactive server process.
		disableNonServerModeHandlers(registry, cfg, lgr)
	}

	return nil
}

// apiBaseProviderConfig constructs the host-static ProviderConfig for API
// server plugin pools and preloaded providers, stripping any CLI proxy-defaults
// marker so pooled API plugins remain fail-closed unless explicitly configured.
func apiBaseProviderConfig(ctx context.Context, cfg *config.Config) plugin.ProviderConfig {
	baseCfg := prepare.HostStaticProviderConfig(settings.BinaryNameFromContext(ctx), prepare.EntrypointAPI)
	policyCtx := httpc.WithoutCLIProxyDefaults(ctx)
	if cfg != nil {
		policyCtx = config.WithConfig(policyCtx, cfg)
	}
	prepare.InjectHTTPClientSettings(policyCtx, &baseCfg)
	return baseCfg
}
