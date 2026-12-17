// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

// Package api provides a chi+Huma REST API server for scafctl.
// It mirrors all major CLI features with authentication, metrics,
// tracing, and audit logging.
package api

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	catalogindex "github.com/oakwood-commons/scafctl/pkg/catalog/catalogindex"

	"github.com/danielgtaylor/huma/v2"
	"github.com/go-chi/chi/v5"
	"github.com/go-logr/logr"

	"github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/credentials"
	"github.com/oakwood-commons/scafctl/pkg/httpc"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/official"
	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/oakwood-commons/scafctl/pkg/runmode"
	"github.com/oakwood-commons/scafctl/pkg/secrets"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/spec"
)

// Server is the REST API server backed by chi and Huma.
type Server struct {
	cfg               *config.Config
	router            *chi.Mux
	apiRouter         chi.Router
	api               huma.API
	httpSrv           *http.Server
	isShuttingDown    int32
	lifecycleMu       sync.Mutex
	shutdownStarted   bool
	shutdownInitiated chan struct{}
	shutdownComplete  chan struct{}
	drainWaiters      int
	drainCancel       context.CancelCauseFunc
	shutdownErr       error
	startTime         time.Time
	logger            logr.Logger
	providerReg       *provider.Registry
	compositeReg      *provider.CompositeRegistry
	authReg           *auth.Registry
	secretStore       secrets.Store
	pluginFetcher     *plugin.Fetcher
	officialProviders *official.Registry
	pluginClients     []*plugin.Client
	pluginPool        PluginPool
	version           string
	engineVersion     string
	ctx               context.Context
	cancel            context.CancelFunc

	// catalogIndex is built once at server start from the configured catalogs
	// and shared with every HandlerContext.
	catalogIndex *catalogindex.Index

	// solutionLoader builds per-request solution loaders; nil uses the
	// remote-only default (see HandlerContext.SolutionLoader).
	solutionLoader SolutionLoaderFactory

	// denyPolicy enforces apiServer.plugins.deniedPlugins (and its default ["exec"]
	// deny rule) across API endpoints and injected plugin pools.
	denyPolicy *plugin.DenyPolicy
}

// serverConfig collects all configuration options before building the server.
type serverConfig struct {
	logger            *logr.Logger
	registry          *provider.Registry
	compositeReg      *provider.CompositeRegistry
	authReg           *auth.Registry
	secretStore       secrets.Store
	pluginFetcher     *plugin.Fetcher
	officialProviders *official.Registry
	pluginClients     []*plugin.Client
	pluginPool        PluginPool
	config            *config.Config
	version           string
	engineVersion     string
	ctx               context.Context

	catalogIndex *catalogindex.Index

	solutionLoader         SolutionLoaderFactory
	sandboxOverride        *config.APISandboxConfig
	requestContextOverride *config.APIRequestContextConfig
}

// ServerOption configures the API server.
type ServerOption func(*serverConfig)

// WithServerLogger sets the logger for the API server.
func WithServerLogger(lgr logr.Logger) ServerOption {
	return func(c *serverConfig) {
		c.logger = &lgr
	}
}

// WithServerRegistry sets the provider registry.
func WithServerRegistry(reg *provider.Registry) ServerOption {
	return func(c *serverConfig) {
		c.registry = reg
	}
}

// WithServerCompositeRegistry sets the composite (builtin + external) provider
// registry used by solution endpoints to build a request-scoped registry via
// prepare.ScopeSolutionProviders. It is separate from WithServerRegistry, which
// wires the legacy *provider.Registry surface still consumed by other handlers.
func WithServerCompositeRegistry(reg *provider.CompositeRegistry) ServerOption {
	return func(c *serverConfig) {
		c.compositeReg = reg
	}
}

// WithServerAuthRegistry sets the auth registry.
func WithServerAuthRegistry(reg *auth.Registry) ServerOption {
	return func(c *serverConfig) {
		c.authReg = reg
	}
}

// WithServerSecretStore sets the shared secret store exposed to credential
// ValueRefs (scrt:) and provider plugin HostService callbacks on API requests.
// When unset, NewServer falls back to secrets.FromContext(baseCtx) if present.
func WithServerSecretStore(store secrets.Store) ServerOption {
	return func(c *serverConfig) {
		c.secretStore = store
	}
}

// WithServerConfig sets the application config.
func WithServerConfig(cfg *config.Config) ServerOption {
	return func(c *serverConfig) {
		c.config = cfg
	}
}

// WithServerVersion sets the server version string.
func WithServerVersion(version string) ServerOption {
	return func(c *serverConfig) {
		c.version = version
	}
}

// WithServerEngineVersion sets the underlying scafctl engine version string.
func WithServerEngineVersion(version string) ServerOption {
	return func(c *serverConfig) {
		c.engineVersion = version
	}
}

// WithServerContext sets the base context for the server.
func WithServerContext(ctx context.Context) ServerOption {
	return func(c *serverConfig) {
		c.ctx = ctx
	}
}

// WithServerPluginFetcher sets the plugin fetcher for auto-fetching plugin
// binaries from catalogs. This enables solution endpoints to resolve
// bundle.plugins declarations and official provider auto-resolution.
func WithServerPluginFetcher(f *plugin.Fetcher) ServerOption {
	return func(c *serverConfig) {
		c.pluginFetcher = f
	}
}

// WithServerOfficialProviders sets the official provider registry for
// auto-resolution of first-party extracted providers.
func WithServerOfficialProviders(r *official.Registry) ServerOption {
	return func(c *serverConfig) {
		c.officialProviders = r
	}
}

// WithServerPluginClients sets the pre-loaded plugin clients that should be
// killed when the server shuts down.
func WithServerPluginClients(clients []*plugin.Client) ServerOption {
	return func(c *serverConfig) {
		c.pluginClients = clients
	}
}

// WithServerPluginPool sets the plugin pool for managing shared, long-lived
// plugin processes with lazy initialization and idle eviction. Any type
// satisfying PluginPool (e.g. *plugin.Pool or *plugin.VersionPool) is accepted.
func WithServerPluginPool(pool PluginPool) ServerOption {
	return func(c *serverConfig) {
		c.pluginPool = pool
	}
}

// WithServerCatalogIndex sets the config-derived catalog topology shared with
// every HandlerContext. It is built once at server start from the configured
// catalogs (see catalogindex.FromConfig).
func WithServerCatalogIndex(idx *catalogindex.Index) ServerOption {
	return func(c *serverConfig) {
		c.catalogIndex = idx
	}
}

// WithServerSolutionLoader sets the factory solution endpoints use to build a
// per-request solution loader. Unset, endpoints use NewSolutionLoaderFactory,
// which reads only remote sources (URLs and catalog references). A custom
// factory owns the source policy: whatever its loaders accept, the endpoints
// will load.
func WithServerSolutionLoader(f SolutionLoaderFactory) ServerOption {
	return func(c *serverConfig) {
		c.solutionLoader = f
	}
}

// WithServerSandbox overrides the API server's provider and template sandboxing
// policy without mutating the caller's *config.Config.
func WithServerSandbox(sandbox config.APISandboxConfig) ServerOption {
	return func(c *serverConfig) {
		copied := config.APISandboxConfig{
			AllowedEnvPrefixes:   slices.Clone(sandbox.AllowedEnvPrefixes),
			AllowedUpstreamHosts: slices.Clone(sandbox.AllowedUpstreamHosts),
		}
		c.sandboxOverride = &copied
	}
}

// WithServerRequestContext overrides the API server's sanitized inbound request
// metadata (__request) policy without mutating the caller's *config.Config.
func WithServerRequestContext(rc config.APIRequestContextConfig) ServerOption {
	return func(c *serverConfig) {
		copied := config.APIRequestContextConfig{
			AllowedHeaders: slices.Clone(rc.AllowedHeaders),
			IncludePII:     rc.IncludePII,
			TrustProxy:     rc.TrustProxy,
		}
		c.requestContextOverride = &copied
	}
}

// NewServer creates a new API server with the given options.
func NewServer(opts ...ServerOption) (*Server, error) {
	sc := &serverConfig{}
	for _, o := range opts {
		o(sc)
	}

	lgr := logr.Discard()
	if sc.logger != nil {
		lgr = *sc.logger
	}

	cfg := sc.config
	if cfg == nil {
		cfg = &config.Config{}
	}
	if sc.sandboxOverride != nil || sc.requestContextOverride != nil {
		cfgCopy := *cfg
		if sc.sandboxOverride != nil {
			cfgCopy.APIServer.Sandbox = config.APISandboxConfig{
				AllowedEnvPrefixes:   slices.Clone(sc.sandboxOverride.AllowedEnvPrefixes),
				AllowedUpstreamHosts: slices.Clone(sc.sandboxOverride.AllowedUpstreamHosts),
			}
		}
		if sc.requestContextOverride != nil {
			cfgCopy.APIServer.RequestContext = config.APIRequestContextConfig{
				AllowedHeaders: slices.Clone(sc.requestContextOverride.AllowedHeaders),
				IncludePII:     sc.requestContextOverride.IncludePII,
				TrustProxy:     sc.requestContextOverride.TrustProxy,
			}
		}
		cfg = &cfgCopy
	}

	// Validate the API section here, not just in the config loader.
	// config.Manager.Load is the only other caller of Validate, so an embedder
	// passing a hand-built config through WithServerConfig would otherwise skip
	// every advertised apiServer bound -- including maxHeaderBytes, which sizes
	// a per-connection buffer before any request handling. Failing at
	// construction keeps the documented limits true for every path that can
	// start a server.
	if err := cfg.APIServer.Validate(); err != nil {
		return nil, fmt.Errorf("invalid apiServer configuration: %w", err)
	}
	denyPolicy, err := EffectiveDenyPolicy(cfg)
	if err != nil {
		return nil, fmt.Errorf("invalid apiServer plugin deny policy: %w", err)
	}

	baseCtx := sc.ctx
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	// API servers remain fail-closed for HTTP proxy defaults even if an embedder
	// supplied a CLI-marked parent context.
	baseCtx = httpc.WithoutCLIProxyDefaults(baseCtx)
	secretStore := sc.secretStore
	if secretStore == nil {
		secretStore = secrets.FromContext(baseCtx)
	}
	if secretStore != nil {
		baseCtx = secrets.WithStore(baseCtx, secretStore)
	}
	if spec.CredentialResolverFromContext(baseCtx) == nil {
		baseCtx = credentials.WithResolver(baseCtx, credentials.NewResolver())
	}
	ctx, cancel := context.WithCancel(baseCtx)

	version := sc.version
	if version == "" {
		version = settings.EffectiveVersionFromContext(baseCtx)
	}
	engineVersion := sc.engineVersion
	if engineVersion == "" {
		engineVersion = settings.EngineVersion()
	}

	if sc.registry != nil {
		for _, provName := range []string{"env", "directory"} {
			if p, ok := sc.registry.Get(provName); ok {
				sc.registry.Unregister(provName)
				_ = sc.registry.Register(plugin.WrapAPISandboxedProvider(p))
			}
		}
	}

	s := &Server{
		cfg:               cfg,
		router:            chi.NewRouter(),
		logger:            lgr,
		providerReg:       sc.registry,
		compositeReg:      sc.compositeReg,
		authReg:           sc.authReg,
		secretStore:       secretStore,
		pluginFetcher:     sc.pluginFetcher,
		officialProviders: sc.officialProviders,
		pluginClients:     sc.pluginClients,
		pluginPool:        sc.pluginPool,
		version:           version,
		engineVersion:     engineVersion,
		ctx:               ctx,
		cancel:            cancel,
		shutdownInitiated: make(chan struct{}),
		shutdownComplete:  make(chan struct{}),
		startTime:         time.Now(),

		catalogIndex:   sc.catalogIndex,
		solutionLoader: sc.solutionLoader,
		denyPolicy:     denyPolicy,
	}

	// Attach the application config to every request context, matching what the
	// CLI (cmd/scafctl/root.go) and MCP server (pkg/mcp/context.go) already do.
	//
	// Without this, config.FromContext returns nil inside API handlers, so
	// config-driven behaviour -- including the httpClient.allowPrivateIPs SSRF
	// setting consulted when fetching a solution by URL -- silently fell back to
	// defaults and could not be configured by an operator at all.
	s.router.Use(withAppConfig(cfg))
	s.router.Use(withServerRuntimeDeps(s.authReg, s.secretStore))

	return s, nil
}

// withAppConfig returns middleware that places cfg in each request's context.
func withAppConfig(cfg *config.Config) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(config.WithConfig(r.Context(), cfg)))
		})
	}
}

// withServerRuntimeDeps attaches the server's auth registry, secret store,
// credential resolver, and a fresh request-isolated redaction tracker (with CI
// mask commands and process stdout/stderr fallback streams suppressed) to every
// HTTP request context.
func withServerRuntimeDeps(authReg *auth.Registry, secretStore secrets.Store) func(http.Handler) http.Handler {
	resolver := credentials.NewResolver()
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			rctx := r.Context()
			if authReg != nil && auth.RegistryFromContext(rctx) == nil {
				rctx = auth.WithRegistry(rctx, authReg)
			}
			if secretStore != nil && secrets.FromContext(rctx) == nil {
				rctx = secrets.WithStore(rctx, secretStore)
			}
			if spec.CredentialResolverFromContext(rctx) == nil {
				rctx = credentials.WithResolver(rctx, resolver)
			}
			rctx = runmode.WithMode(rctx, runmode.API)
			rctx = httpc.WithoutCLIProxyDefaults(rctx)
			rctx = redact.WithTracker(rctx, redact.NewTracker())
			rctx = redact.WithSuppressGitHubActionsMasks(rctx)
			rctx = provider.WithFallbackWriters(rctx, io.Discard, io.Discard)
			next.ServeHTTP(w, r.WithContext(rctx))
		})
	}
}

// IsEnvVarAllowed reports whether reading host environment variable name is
// permitted under ctx's execution mode and API sandbox policy. Outside
// runmode.API it returns true; in runmode.API it enforces deny-by-default unless
// name matches one of apiServer.sandbox.allowedEnvPrefixes.
func IsEnvVarAllowed(ctx context.Context, name string) bool {
	if runmode.FromContext(ctx) != runmode.API {
		return true
	}
	cfg := config.FromContext(ctx)
	if cfg == nil {
		return false
	}
	return cfg.APIServer.Sandbox.IsEnvAllowed(name)
}

// Router returns the root chi router for global middleware setup.
func (s *Server) Router() *chi.Mux {
	return s.router
}

// SetAPIRouter sets the API route group (returned by SetupMiddleware).
func (s *Server) SetAPIRouter(r chi.Router) {
	s.apiRouter = r
}

// APIRouter returns the API route group. Falls back to the root router if unset.
func (s *Server) APIRouter() chi.Router {
	if s.apiRouter != nil {
		return s.apiRouter
	}
	return s.router
}

// API returns the Huma API instance for endpoint registration.
// Panics if called before InitAPI().
func (s *Server) API() huma.API {
	if s.api == nil {
		panic("api.Server.API() called before InitAPI(): call InitAPI() after SetupMiddleware()")
	}
	return s.api
}

// Config returns the server's application config.
func (s *Server) Config() *config.Config {
	return s.cfg
}

// Version returns the server version string.
func (s *Server) Version() string {
	return s.version
}

// EngineVersion returns the underlying scafctl engine version string.
func (s *Server) EngineVersion() string {
	return s.engineVersion
}

// IsShuttingDown returns true if the server is in graceful shutdown.
func (s *Server) IsShuttingDown() bool {
	return atomic.LoadInt32(&s.isShuttingDown) == 1
}

// StartTime returns when the server started.
func (s *Server) StartTime() time.Time {
	return s.startTime
}

// Context returns the server's cancellable context. It is cancelled when the
// server shuts down (Shutdown is called or Start exits). Middleware that
// launches background goroutines should use this context rather than the outer
// cobra command context so goroutines are stopped as part of server shutdown.
func (s *Server) Context() context.Context {
	return s.ctx
}

// HandlerCtx returns the handler context for endpoint registration.
func (s *Server) HandlerCtx() *HandlerContext {
	hctx := NewHandlerContext(
		s.cfg,
		s.providerReg,
		s.authReg,
		s.logger,
		&s.isShuttingDown,
		s.startTime,
	)
	hctx.PluginFetcher = s.pluginFetcher
	hctx.OfficialProviders = s.officialProviders
	hctx.ServerContext = s.ctx
	hctx.SecretStore = s.secretStore
	hctx.PluginPool = s.pluginPool
	hctx.CompositeRegistry = s.compositeReg
	hctx.CatalogIndex = s.catalogIndex
	hctx.NewSolutionLoader = s.solutionLoader
	hctx.DenyPolicy = s.denyPolicy
	hctx.Version = s.version
	hctx.EngineVersion = s.engineVersion
	return hctx
}

// EffectiveDenyPolicy constructs the server's plugin deny policy from cfg. When
// apiServer.plugins.deniedPlugins is nil (omitted), DefaultAPIDeniedPlugins()
// applies unless explicitly overridden by allowedPlugins; when non-nil
// (including an explicit empty slice), the configured rules govern.
func EffectiveDenyPolicy(cfg *config.Config) (*plugin.DenyPolicy, error) {
	if cfg == nil {
		return plugin.BuildDenyPolicy(nil, nil)
	}
	return plugin.BuildDenyPolicy(cfg.APIServer.Plugins.DeniedPlugins, cfg.APIServer.Plugins.AllowedPlugins)
}

// IsProviderDenied reports whether provider provName from source is blocked by
// policy. Built-in providers check unqualified rules; catalog-bound providers
// check their concrete catalog; unattributed external/base providers check
// official.CatalogName so both unqualified ("exec") and official-qualified
// ("official/exec") policies match consistently.
func IsProviderDenied(policy *plugin.DenyPolicy, provName, source string) bool {
	if policy == nil || provName == "" {
		return false
	}
	if source != "" && source != provider.SourceBuiltin && source != provider.SourcePlugin && source != "local" {
		return policy.IsDenied(source, provName)
	}
	if provider.IsBuiltinProvider(provName) {
		return policy.IsDenied("", provName)
	}
	return policy.IsDenied(official.CatalogName, provName)
}

func (s *Server) ensureLifecycleLocked() (initiated, done chan struct{}) {
	if s.shutdownInitiated == nil {
		s.shutdownInitiated = make(chan struct{})
	}
	if s.shutdownComplete == nil {
		s.shutdownComplete = make(chan struct{})
	}
	return s.shutdownInitiated, s.shutdownComplete
}

// Start starts the HTTP server and blocks until shutdown.
//
// When Start returns, by whatever path, the server has also released the plugin
// processes it holds: the pool and any preloaded clients. This is the plugin
// counterpart of cancelling the server context below. It matters because
// plugins ignore SIGINT and nothing else will stop them once the process exits.
// The release happens after in-flight requests are drained, since the deferred
// call runs only once the shutdown goroutine has finished draining.
func (s *Server) Start() error {
	// Cancel the server context when Start returns so background goroutines
	// (e.g. rate-limit cleanup) are stopped on all exit paths, including
	// early TLS validation failures.
	defer s.cancel()

	// Registered after the cancel above, so it runs first: plugins are released
	// on every exit path too, including failing to listen and invalid TLS.
	defer s.stopPlugins()
	apiCfg := s.cfg.APIServer

	// TLS configuration
	var tlsCfg *tls.Config
	if apiCfg.TLS.Enabled {
		if apiCfg.TLS.Cert == "" || apiCfg.TLS.Key == "" {
			return fmt.Errorf("TLS enabled but cert or key path is empty")
		}
		cert, err := tls.LoadX509KeyPair(apiCfg.TLS.Cert, apiCfg.TLS.Key)
		if err != nil {
			return fmt.Errorf("loading TLS certificate: %w", err)
		}
		tlsCfg = &tls.Config{
			Certificates: []tls.Certificate{cert},
			MinVersion:   tls.VersionTLS12,
		}
	}

	s.lifecycleMu.Lock()
	initiated, done := s.ensureLifecycleLocked()
	if s.shutdownStarted {
		s.lifecycleMu.Unlock()
		<-done
		return s.readShutdownErr()
	}
	addr := s.buildHTTPServerLocked()
	if tlsCfg != nil {
		s.httpSrv.TLSConfig = tlsCfg
	}
	httpSrv := s.httpSrv
	s.lifecycleMu.Unlock()

	// Registered after defer s.cancel() so LIFO stops and joins the watcher
	// goroutine before s.cancel() fires on non-Shutdown errors (e.g. bind failure).
	stopWatch := make(chan struct{})
	watchExited := make(chan struct{})
	defer func() {
		close(stopWatch)
		<-watchExited
	}()

	// Graceful shutdown goroutine
	shutdownDone := make(chan error, 1)
	go func() {
		defer close(watchExited)
		sigCh := make(chan os.Signal, 1)
		signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
		defer signal.Stop(sigCh)

		select {
		case sig := <-sigCh:
			s.logger.Info("received signal, starting graceful shutdown", "signal", sig.String())
		case <-s.ctx.Done():
			select {
			case <-initiated:
				<-done
				shutdownDone <- s.readShutdownErr()
				return
			default:
			}
			s.logger.Info("context cancelled, starting graceful shutdown")
		case <-initiated:
			<-done
			shutdownDone <- s.readShutdownErr()
			return
		case <-stopWatch:
			return
		}

		timeout := parseTimeoutOrDefault(apiCfg.ShutdownTimeout, settings.DefaultAPIShutdownTimeout)
		shutCtx, shutCancel := context.WithTimeout(context.Background(), timeout)
		defer shutCancel()
		shutErr := s.Shutdown(shutCtx)
		<-done
		if shutErr != nil {
			shutdownDone <- shutErr
			return
		}
		shutdownDone <- s.readShutdownErr()
	}()

	s.logger.Info("starting API server", "addr", addr, "tls", apiCfg.TLS.Enabled, "version", s.version)

	var err error
	if apiCfg.TLS.Enabled {
		// TLSConfig already set, pass empty cert/key paths
		err = httpSrv.ListenAndServeTLS("", "")
	} else {
		err = httpSrv.ListenAndServe()
	}

	if err == http.ErrServerClosed {
		// Wait for shutdown and provider/plugin teardown to complete.
		return <-shutdownDone
	}
	return err
}

func (s *Server) readShutdownErr() error {
	s.lifecycleMu.Lock()
	defer s.lifecycleMu.Unlock()
	return s.shutdownErr
}

// Shutdown gracefully drains in-flight HTTP requests, cancels the server
// context, stops plugin processes, and closes any registered providers
// implementing io.Closer. Concurrent callers wait on shared completion while
// respecting each caller's own context deadline or cancellation; HTTP draining
// continues as long as at least one Shutdown caller's context remains active.
func (s *Server) Shutdown(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}

	s.lifecycleMu.Lock()
	initiated, done := s.ensureLifecycleLocked()
	select {
	case <-done:
		err := s.shutdownErr
		s.lifecycleMu.Unlock()
		return err
	default:
	}

	s.drainWaiters++
	first := !s.shutdownStarted
	var (
		httpSrv  *http.Server
		drainCtx context.Context
	)
	if first {
		s.shutdownStarted = true
		atomic.StoreInt32(&s.isShuttingDown, 1)
		httpSrv = s.httpSrv
		drainCtx, s.drainCancel = context.WithCancelCause(context.Background())
		close(initiated)
	}
	s.lifecycleMu.Unlock()

	if first {
		go func() {
			var err error
			// Drain in-flight HTTP requests BEFORE cancelling s.ctx because
			// buildHTTPServer wires s.ctx as httpSrv.BaseContext.
			if httpSrv != nil {
				err = httpSrv.Shutdown(drainCtx)
				if errors.Is(err, context.Canceled) {
					if cause := context.Cause(drainCtx); cause != nil {
						err = cause
					}
				}
			}
			s.cancel()

			s.stopPlugins()

			s.closeProviders()

			s.lifecycleMu.Lock()
			s.shutdownErr = err
			if s.drainCancel != nil {
				s.drainCancel(nil)
			}
			close(done)
			s.lifecycleMu.Unlock()
		}()
	}

	select {
	case <-done:
		s.lifecycleMu.Lock()
		s.drainWaiters--
		err := s.shutdownErr
		s.lifecycleMu.Unlock()
		return err
	case <-ctx.Done():
		cause := ctx.Err()
		s.lifecycleMu.Lock()
		s.drainWaiters--
		if s.drainWaiters == 0 && s.drainCancel != nil {
			s.drainCancel(cause)
		}
		s.lifecycleMu.Unlock()
		return cause
	}
}

// stopPlugins stops every plugin process the server holds: the pool's, and the
// clients preloaded outside it. It is idempotent, so every path that ends the
// server can call it without coordinating with the others.
func (s *Server) stopPlugins() {
	// Shut down plugin pool (kills all managed plugin processes)
	if s.pluginPool != nil {
		s.pluginPool.Shutdown()
	}

	// Kill pre-loaded plugin clients not managed by the pool
	for _, c := range s.pluginClients {
		c.Kill()
	}
}

func sameProviderInstance(a, b provider.Provider) bool {
	if a == nil || b == nil {
		return a == b
	}
	ta := reflect.TypeOf(a)
	if ta != reflect.TypeOf(b) || !ta.Comparable() {
		return false
	}
	return a == b
}

// closeProviders closes every registered provider that implements io.Closer,
// deduplicating identical provider instances shared across providerReg and
// compositeReg while still closing distinct instances registered under the
// same name.
func (s *Server) closeProviders() {
	var closed []provider.Provider
	closeOnce := func(p provider.Provider) {
		closer, ok := p.(io.Closer)
		if !ok {
			return
		}
		for _, seen := range closed {
			if sameProviderInstance(seen, p) {
				return
			}
		}
		closed = append(closed, p)
		_ = closer.Close()
	}

	if s.providerReg != nil {
		for _, p := range s.providerReg.ListProviders() {
			closeOnce(p)
		}
	}
	if s.compositeReg != nil {
		for _, name := range s.compositeReg.ListBase() {
			if p, ok := s.compositeReg.GetBase(name); ok {
				closeOnce(p)
			}
		}
	}
}

// buildHTTPServer constructs s.httpSrv from configuration and returns the
// resolved listen address. It performs no I/O and binds no port, so the
// server's resource limits and exposure warning can be exercised in tests
// without starting a listener.
func (s *Server) buildHTTPServer() string {
	s.lifecycleMu.Lock()
	defer s.lifecycleMu.Unlock()
	return s.buildHTTPServerLocked()
}

func (s *Server) buildHTTPServerLocked() string {
	apiCfg := s.cfg.APIServer

	host := apiCfg.Host
	if host == "" {
		host = settings.DefaultAPIHost
	}
	port := apiCfg.Port
	if port <= 0 {
		port = settings.DefaultAPIPort
	}

	addr := net.JoinHostPort(host, fmt.Sprintf("%d", port))

	// Exposure warnings are NOT emitted here. They are returned by
	// StartupWarnings so the caller can put them on stderr, where a human sees
	// them regardless of logging level -- see that function for why a logger is
	// the wrong channel for them.

	maxHeaderBytes := apiCfg.MaxHeaderBytes
	if maxHeaderBytes <= 0 {
		maxHeaderBytes = settings.DefaultAPIMaxHeaderBytes
	}

	s.httpSrv = &http.Server{
		Addr:              addr,
		Handler:           s.router,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       parseTimeoutOrDefault(apiCfg.RequestTimeout, settings.DefaultAPIRequestTimeout),
		WriteTimeout:      parseTimeoutOrDefault(apiCfg.RequestTimeout, settings.DefaultAPIRequestTimeout),
		IdleTimeout:       parseTimeoutOrDefault(apiCfg.IdleTimeout, settings.DefaultAPIIdleTimeout),
		MaxHeaderBytes:    maxHeaderBytes,
		BaseContext: func(_ net.Listener) context.Context {
			return httpc.WithoutCLIProxyDefaults(runmode.WithMode(s.ctx, runmode.API))
		},
	}

	return addr
}

// parseTimeoutOrDefault parses a duration string, returning a default on failure.
func parseTimeoutOrDefault(value, defaultValue string) time.Duration {
	if value == "" {
		value = defaultValue
	}
	d, err := time.ParseDuration(value)
	if err != nil {
		d, _ = time.ParseDuration(defaultValue)
	}
	return d
}

// isLoopbackHost reports whether host refers only to the local machine.
//
// It recognises loopback IP literals and the "localhost" name. An empty host
// is treated as loopback because the caller substitutes the loopback default
// before this is called. The wildcard addresses ("0.0.0.0", "::") are NOT
// loopback: they bind every interface and are the case worth warning about.
func isLoopbackHost(host string) bool {
	if host == "" {
		return true
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	// Tolerate a bracketed IPv6 literal (e.g. "[::1]").
	trimmed := strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	if ip := net.ParseIP(trimmed); ip != nil {
		return ip.IsLoopback()
	}
	// An unresolvable hostname is not provably local; treat it as exposed so
	// the warning errs toward being shown rather than silently skipped.
	return false
}
