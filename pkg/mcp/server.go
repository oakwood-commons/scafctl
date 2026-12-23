// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-logr/logr"
	"github.com/spf13/cobra"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
	"github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/catalog/catalogindex"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/httpc"
	"github.com/oakwood-commons/scafctl/pkg/paths"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/official"
	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/oakwood-commons/scafctl/pkg/secrets"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/prepare"
)

// configReloaderTTL is how long the MCP server caches config before
// re-reading from disk. Keeps long-lived sessions responsive to config
// changes (e.g. auth profile switches) without hitting disk every request.
const configReloaderTTL = 2 * time.Second

// listCacheTTLMs is the SEP-2549 freshness hint (in milliseconds)
// advertised on tools/list, resources/list, resources/templates/list, and
// prompts/list results. List contents are effectively static: tools,
// prompts, and resource templates are registered during NewServer and are
// never removed at runtime (the only visibility change is additive -- lazy
// auth-handler registration can reveal auth tools mid-session, bounded by
// this TTL). Modern-era clients (protocol version 2026-07-28 or later) may
// reuse a cached list for this long instead of re-fetching the full tool
// catalog on every turn. resources/read keeps the SDK's fail-closed default
// (revalidate every time) because resource contents change on disk.
//
// Embedders adding or removing tools at runtime via MCPServer().AddTool()
// should call NotifyToolsChanged so clients invalidate their cache.
const listCacheTTLMs int64 = 5 * 60 * 1000 // 5 minutes

// Server wraps the mcp-go MCPServer and holds shared dependencies
// that tool handlers need.
type Server struct {
	mcpServer     *server.MCPServer
	ctx           context.Context
	logger        logr.Logger
	registry      *provider.Registry
	authReg       *auth.Registry
	config        *config.Config
	version       string
	engineVersion string
	name          string
	rootCmd       *cobra.Command

	// prompts tracks registered prompts for listing. The mcp-go SDK
	// does not expose a public ListPrompts method, so we maintain our
	// own slice during registration.
	prompts []mcp.Prompt

	// coreTools tracks tool names registered by scafctl itself.
	// Tools not in this set are tagged as plugin/embedder tools.
	coreTools map[string]struct{}

	// corePrompts tracks prompt names registered by scafctl itself.
	// Prompts not in this set are tagged as plugin/embedder prompts.
	corePrompts map[string]struct{}

	// versionPool acquires plugin providers on demand for the provider tools,
	// registering them in composite's external tier. Nil when unset.
	versionPool PluginPool

	// composite is the provider registry shared with versionPool. Its base
	// tier is registry.
	composite *provider.CompositeRegistry

	// pluginFetcher reads the plugin cache and backs resolvePlugins.
	pluginFetcher *plugin.Fetcher

	// resolvePlugins binds provider short names to concrete catalog
	// versions, falling back to the plugin cache when a catalog is
	// unreachable. Nil when no fetcher is configured.
	resolvePlugins prepare.ResolvePluginsFunc

	// entrypoint is the host entrypoint this server declares to pooled plugins
	// (e.g. "mcp"), so the metadata provider reports it. See WithEntrypoint.
	entrypoint string

	// cfgReloader provides TTL-based config reloading so long-lived MCP
	// sessions pick up config changes (e.g. auth profile switches).
	cfgReloader *configReloader

	// descriptorCache persists provider descriptors to disk so schemas
	// are available without spawning plugin processes.
	descriptorCache *plugin.DescriptorCache

	// sseServer is the SSE transport server (nil for stdio).
	sseServer *server.SSEServer
	// httpServer is the Streamable HTTP transport server (nil for stdio).
	httpServer *server.StreamableHTTPServer
	// httpHandlerMu guards lazy initialization of httpServer and httpHandler.
	httpHandlerMu sync.Mutex
	// httpHandler is the cached secured http.Handler returned by Handler.
	httpHandler http.Handler

	// HTTP/SSE transport security configuration.
	httpAuthToken      string
	httpAuthMiddleware func(http.Handler) http.Handler
	allowedOrigins     map[string]struct{}
	corsAllowedHeaders string

	// profileOverride holds an optional auth profile name set via the
	// auth_set_profile MCP tool. When non-empty, freshConfigContext injects
	// it into every request context so all tool calls use that profile.
	// Stored as *string so atomic.Value can distinguish "never set" (nil)
	// from "set to a named profile" (non-empty *string). The code never
	// stores an empty string — clearing is done by storing nil.
	profileOverride atomic.Value // *string

	// subscriptions tracks MCP resource subscriptions and delivers live
	// resources/updated notifications when a watched solution file changes.
	subscriptions *subscriptionManager

	// networkTransport is set when the server serves over SSE or Streamable HTTP
	// so request contexts stay fail-closed for HTTP proxy defaults even if an
	// embedder supplied a CLI-marked parent context.
	networkTransport atomic.Bool
}

// ServerOption configures the MCP server.
type ServerOption func(*serverConfig)

type serverConfig struct {
	logger                   *logr.Logger
	registry                 *provider.Registry
	authReg                  *auth.Registry
	secretStore              secrets.Store
	config                   *config.Config
	version                  string
	versionExplicit          bool
	engineVersion            string
	name                     string
	ctx                      context.Context
	paginationLimit          int
	workerPoolSize           int
	queueSize                int
	errorLogger              *log.Logger
	supplementalInstructions string
	rootCmd                  *cobra.Command
	versionPool              PluginPool
	composite                *provider.CompositeRegistry
	pluginFetcher            *plugin.Fetcher
	entrypoint               string
	httpAuthToken            string
	httpAuthMiddleware       func(http.Handler) http.Handler
	allowedOrigins           []string
	corsAllowedHeaders       []string
}

// PluginPool acquires plugin providers on demand. *plugin.VersionPool
// satisfies it; acquired providers must be registered in the composite
// registry passed to WithServerCompositeRegistry.
type PluginPool interface {
	EnsureAndAcquire(ctx context.Context, deps []solution.PluginDependency) (*plugin.Acquisition, error)
}

// WithRootCommand sets the cobra root command for CLI introspection tools.
func WithRootCommand(cmd *cobra.Command) ServerOption {
	return func(c *serverConfig) {
		c.rootCmd = cmd
	}
}

// WithServerVersionPool sets the pool the provider tools (run_provider,
// get_provider_schema, get_provider_output_shape) and the solution tools
// acquire plugin providers from when a name is not host-provided. It requires
// WithServerCompositeRegistry. When unset, only host-provided providers and
// cached plugin descriptors are available.
func WithServerVersionPool(pool PluginPool) ServerOption {
	return func(c *serverConfig) {
		c.versionPool = pool
	}
}

// WithServerCompositeRegistry sets the composite provider registry shared
// with the pool from WithServerVersionPool. Its base tier must be the
// registry passed to WithServerRegistry; when WithServerRegistry is unset,
// the base tier becomes the server registry. When unset, a composite is
// built around the server registry.
func WithServerCompositeRegistry(reg *provider.CompositeRegistry) ServerOption {
	return func(c *serverConfig) {
		c.composite = reg
	}
}

// WithServerPluginFetcher sets the plugin fetcher used to bind provider short
// names to catalog versions and to locate the plugin cache. When unset, names
// that need catalog resolution fail and the cache directory falls back to
// the binary-name default.
func WithServerPluginFetcher(f *plugin.Fetcher) ServerOption {
	return func(c *serverConfig) {
		c.pluginFetcher = f
	}
}

// WithEntrypoint declares the host entrypoint this MCP server represents (e.g.
// "mcp", "api"), delivered to pooled plugins so the metadata provider reports it
// instead of "unknown". It defaults to prepare.EntrypointMCP ("mcp") -- an MCP
// server is by definition an MCP host -- so embedders rarely need to set it. It
// exists so a custom host wrapping pkg/mcp can label itself accurately. An empty
// value is normalized back to the "mcp" default.
//
// The entrypoint is declared on each staged solution run. Pooled plugins
// receive host-static metadata only from the pool's own base config, so hosts
// building a plugin.VersionPool should also pass it via
// plugin.WithVersionPoolBaseProviderConfig (as `mcp serve` does).
func WithEntrypoint(entrypoint string) ServerOption {
	return func(c *serverConfig) {
		c.entrypoint = entrypoint
	}
}

// WithServerLogger sets the logger for the MCP server.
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

type providerLookup interface {
	Get(name string) (provider.Provider, bool)
	Has(name string) bool
	DescriptorLookup() provider.DescriptorLookup
}

// providerLookup returns the server's registry as a ProviderLookup interface,
// or nil if no registry is set. This avoids the Go gotcha where a nil
// *provider.Registry wrapped in an interface appears non-nil.
func (s *Server) providerLookup() providerLookup {
	if s.registry == nil {
		return nil
	}
	return s.registry
}

// WithServerAuthRegistry sets the auth registry.
func WithServerAuthRegistry(reg *auth.Registry) ServerOption {
	return func(c *serverConfig) {
		c.authReg = reg
	}
}

// WithSecretStore sets the shared secret store used by MCP tool handlers when
// resolving scrt: ValueRefs or launching provider plugins.
func WithSecretStore(store secrets.Store) ServerOption {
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
		c.versionExplicit = true
	}
}

// WithServerEngineVersion sets the underlying scafctl engine version reported
// alongside the server's primary version.
func WithServerEngineVersion(version string) ServerOption {
	return func(c *serverConfig) {
		c.engineVersion = version
	}
}

// WithServerName sets the server name (defaults to "scafctl").
// Used for MCP ServerInfo identity when scafctl is embedded in another CLI.
func WithServerName(name string) ServerOption {
	return func(c *serverConfig) {
		c.name = name
	}
}

// WithServerContext sets the base context for the server.
func WithServerContext(ctx context.Context) ServerOption {
	return func(c *serverConfig) {
		c.ctx = ctx
	}
}

// WithPaginationLimit sets the maximum number of items per page
// for list operations (tools, resources, prompts).
func WithPaginationLimit(limit int) ServerOption {
	return func(c *serverConfig) {
		c.paginationLimit = limit
	}
}

// WithWorkerPoolSize sets the number of workers for the stdio transport.
func WithWorkerPoolSize(size int) ServerOption {
	return func(c *serverConfig) {
		c.workerPoolSize = size
	}
}

// WithQueueSize sets the message queue size for the stdio transport.
func WithQueueSize(size int) ServerOption {
	return func(c *serverConfig) {
		c.queueSize = size
	}
}

// WithErrorLog sets the error logger for the stdio transport.
func WithErrorLog(lgr *log.Logger) ServerOption {
	return func(c *serverConfig) {
		c.errorLogger = lgr
	}
}

// WithSupplementalInstructions appends additional instruction text to the
// server instructions returned to AI agents during initialization.
// Embedders use this to provide routing guidance for their custom tools.
//
// The supplemental text is appended after the base server instructions,
// separated by a blank line. Binary-name substitution is automatically
// applied when the server name differs from the default.
//
// Example:
//
//	srv, err := mcp.NewServer(
//		mcp.WithServerName("mycli"),
//		mcp.WithSupplementalInstructions(`
//	This server includes domain-specific migration tools.
//	Use migration tools ONLY when working with legacy solution files.
//	For new solutions, use only the core tools above.
//	`),
//	)
func WithSupplementalInstructions(instructions string) ServerOption {
	return func(c *serverConfig) {
		c.supplementalInstructions = instructions
	}
}

// WithHTTPAuthToken configures static bearer-token authentication for the SSE,
// Streamable HTTP, and Handler transports. Incoming requests must present an
// Authorization: Bearer <token> header (query parameters are never accepted);
// tokens are validated using constant-time comparison and failures return 401
// Unauthorized with WWW-Authenticate: Bearer.
//
// Leading and trailing whitespace is trimmed. An empty or whitespace-only token
// disables static bearer authentication and does not satisfy the non-loopback
// bind guard.
func WithHTTPAuthToken(token string) ServerOption {
	return func(c *serverConfig) {
		c.httpAuthToken = strings.TrimSpace(token)
	}
}

// WithHTTPAuthMiddleware wraps the SSE, Streamable HTTP, and Handler
// transports with custom HTTP authentication middleware. Configuring a non-nil
// middleware also satisfies the non-loopback bind guard on ServeSSE and
// ServeHTTP.
func WithHTTPAuthMiddleware(fn func(http.Handler) http.Handler) ServerOption {
	return func(c *serverConfig) {
		c.httpAuthMiddleware = fn
	}
}

// WithAllowedOrigins configures the explicit list of browser Origin URLs
// (scheme + host + optional port, e.g. "https://app.example.com") allowed to
// access the SSE, Streamable HTTP, and Handler transports.
//
// When non-empty, only listed origins are permitted and receive matching
// Access-Control-Allow-Origin headers (replacing the default loopback-origin
// allowance). Every entry must be a strict http or https origin without path,
// query, fragment, or userinfo; invalid entries cause NewServer to return an
// error.
func WithAllowedOrigins(origins []string) ServerOption {
	return func(c *serverConfig) {
		c.allowedOrigins = slices.Clone(origins)
	}
}

// WithCORSAllowedHeaders appends custom HTTP request header names (such as
// "X-Custom-Auth" or "X-Tenant") to the default MCP headers advertised in
// Access-Control-Allow-Headers on CORS preflight responses.
//
// Each header name must be a non-empty valid RFC 9110 HTTP token; invalid
// entries cause NewServer to return an error.
func WithCORSAllowedHeaders(headers []string) ServerOption {
	return func(c *serverConfig) {
		c.corsAllowedHeaders = slices.Clone(headers)
	}
}

const serverInstructionsTemplate = `scafctl is a CLI and workflow engine to declaratively discover data, shape configuration,
and run portable workflows using CEL expressions, Go templates, and a provider-based architecture. This MCP server exposes tools 
for inspecting solutions, validating configurations, evaluating CEL expressions, 
browsing the solution catalog, previewing resolver outputs, and running functional tests.

Most tools are read-only and safe to call. The following tools execute solution code 
and may have side effects depending on the providers used (e.g., exec, http):
  - run_solution: executes resolvers and workflow actions end-to-end (use actions param for opt-in tasks)
  - package_solution: verifies bundle discovery by default (dry_run=true); writes to local catalog when dry_run=false
  - preview_resolvers: executes the resolver chain
  - preview_action: builds action graph from live resolver data (executes resolvers, but NOT actions)
  - dry_run_solution: full dry-run — resolvers execute in mock mode, action graph is built but NOT executed
  - run_solution_tests: runs functional test cases
  - render_solution: executes resolvers to build graphs
All other tools only inspect, validate, or list — they never modify files or trigger side effects.

Solution Archetypes & CLI Idioms:
  • Repo task runner (./actions.yaml): auto-discovered project tasks (build, test, lint).
    Actions are typically opt-in (explicit: true) and run selectively via
    'scafctl run action <name>' or 'scafctl run solution -f ./actions.yaml --action <name>'.
  • Published catalog solution (./solution.yaml): distributable package with metadata.name
    and metadata.version (and optional bundle:). Keep primary workflow actions default
    (explicit: false, the default) so 'scafctl run solution <name>' executes the main
    workflow out of the box; mark optional tasks (e.g., teardown, smoke-check) with
    explicit: true so users opt in via 'scafctl run solution <name> --action <task>'
    (or run_solution with actions: ["<task>"]).
  • Bundle verification: for multi-file or bundled solutions (compose:, templates, file reads,
    bundle.include), call package_solution (defaults to dry_run: true) to verify static file
    discovery, bundle.include globs, and bundle root boundaries ('../' parent-relative paths
    fail with 'path escapes bundle root'). Package locally with 'scafctl package solution'
    and publish to OCI registries with 'scafctl catalog push'.

Solution Development Workflow:
  For the best AI-assisted solution authoring experience, follow this loop:
  1. Create/edit the solution YAML (or call scaffold_solution to generate a skeleton)
  2. Call lint_solution to validate structure (call explain_lint_rule for help with findings)
  3. Call validate_expression to check CEL/Go-template syntax in isolation
  4. Call preview_resolvers to verify resolver outputs (use resolver param to focus on one)
  5. Call preview_action to dry-run the action graph and see materialized inputs
  6. Call package_solution (dry_run=true) when bundling local files or compose partials
  7. Call run_solution_tests to run functional tests (use verbose=true for full assertion details)
  8. Call diff_solution to compare solution versions before committing changes
  9. Call get_run_command to get the exact CLI command for the user
  For lint findings, call explain_lint_rule with the ruleName, or use the fix_lint prompt.
  When the user wants to run a solution, use the prepare_execution prompt — it validates,
  previews, and generates the CLI command WITHOUT executing.

Reference tools (call these on demand instead of relying on this text):
  - list_context_variables: injected CEL/template context variables per phase (_, __plan,
    __execution, __actions, etc.)
  - list_cel_functions / list_go_template_functions: full function catalogs
  - get_provider_schema: exact input/output fields for a provider (ALWAYS check before
    writing actions/resolvers that use it); provider://reference gives a compact overview
  - get_run_command: exact CLI invocation, including --on-conflict/--backup/--show-execution flags
  - explain_concepts: narrative guidance (context-variables, phase-execution, cel-cost-model,
    template-dependency-inference, snapshot-masking, authoring-workflow)
  - extract_resolver_refs: find _.resolverName references in a tmpl/expr to populate dependsOn
  - generate_test_scaffold / list_tests: starter functional tests and test discovery
  - show_snapshot / diff_snapshots / analyze_execution prompt: post-execution debugging
  - compose_solution prompt / solution://{name}/graph resource: splitting multi-file solutions

IMPORTANT gotchas (not obvious from tool names, keep these in mind):
  • On failure, 'run resolver'/'run solution'/'run action' still write a parseable json/yaml
    document to stdout: 'run resolver' adds '__status': "failed" and '__diagnostics'
    (list of {resolver, phase, message}); 'run solution'/'run action' emit a
    {status: "failed", diagnostics: [...]} envelope (or the full action-result envelope for
    an action-execution failure). Human formats (table/quiet) keep stderr-only errors.
  • Run functional tests from the CLI with 'scafctl test -f <file>' (add '-v' for verbose
    output; 'scafctl test functional -f <file>' is an equivalent alias).
  • 'scafctl run solution' REQUIRES spec.workflow.actions and fails without it; use
    'scafctl run resolver' for solutions with resolvers but no workflow.
  • Resolver parameters use -r/--resolver or positional key=value — there is NO -p flag.
    Values can come from files (@file.yaml), stdin (@-), or raw content (key=@file).
  • When mentioning solution filenames in responses, always use a "./" prefix
    (e.g., "./my-solution.yaml") — bare filenames get auto-linkified into broken URLs by
    some clients.
  • The resolver "type" field is OPTIONAL and should usually be omitted. Only set it for
    known scalars; NEVER set type: string on a resolver whose provider returns an
    object/map (e.g., http returns {statusCode, body, headers}) — it causes coercion errors.`

// serverInstructions returns the MCP server instructions with the binary name
// substituted for all "scafctl" references.
func serverInstructions(name string) string {
	if name == settings.CliBinaryName {
		return serverInstructionsTemplate
	}
	return strings.ReplaceAll(serverInstructionsTemplate, settings.CliBinaryName, name)
}

// buildInstructions combines the base server instructions with optional
// supplemental instructions from embedders. Binary-name substitution is
// applied to supplemental text when the server name differs from the default.
func buildInstructions(name, supplemental string) string {
	base := serverInstructions(name)
	if supplemental == "" {
		return base
	}
	if name != settings.CliBinaryName {
		supplemental = strings.ReplaceAll(supplemental, settings.CliBinaryName, name)
	}
	return base + "\n\n" + supplemental
}

// ResolveConfig returns the server's current effective configuration, reading
// through the TTL-based reloader when active so long-lived hosts (such as
// pooled plugin callbacks) observe mid-session config updates.
func (s *Server) ResolveConfig() *config.Config {
	return s.resolveConfig()
}

// ActiveProfileOverride returns the session-level auth profile override set
// via auth_set_profile, or empty string when no override is active.
func (s *Server) ActiveProfileOverride() string {
	if s == nil {
		return ""
	}
	if p, ok := s.profileOverride.Load().(*string); ok && p != nil {
		return *p
	}
	return ""
}

// resolveConfig returns the effective configuration. When a config reloader
// is present (normal operation), it delegates to the reloader which applies
// TTL-based caching and re-reads from disk as needed. This ensures long-lived
// MCP sessions pick up config changes (e.g. auth profile switches).
//
// Fallback order when no reloader is set (e.g. tests):
//  1. s.config (set during NewServer via WithServerConfig)
//  2. config.FromContext(s.ctx) (set during PersistentPreRun)
//  3. config.Global() (loads from disk)
func (s *Server) resolveConfig() *config.Config {
	if s.cfgReloader != nil {
		return s.cfgReloader.Config()
	}
	if s.config != nil {
		return s.config
	}
	if s.ctx != nil {
		if cfg := config.FromContext(s.ctx); cfg != nil {
			return cfg
		}
	}
	cfg, err := config.Global()
	if err != nil {
		s.logger.V(1).Info("failed to load global config", "error", err)
		return nil
	}
	return cfg
}

// NewServer creates a new MCP server with all tools and resources registered.
func NewServer(opts ...ServerOption) (*Server, error) {
	cfg := &serverConfig{
		version: "dev",
		name:    settings.CliBinaryName,
	}
	for _, opt := range opts {
		opt(cfg)
	}

	// Guard against empty server name.
	if strings.TrimSpace(cfg.name) == "" {
		cfg.name = settings.CliBinaryName
	}

	// An MCP server is by definition an MCP host: default (and normalize an
	// empty override of) the declared entrypoint to "mcp" so pooled plugins'
	// metadata provider reports "mcp" rather than "unknown".
	if strings.TrimSpace(cfg.entrypoint) == "" {
		cfg.entrypoint = prepare.EntrypointMCP
	}

	// The composite's base tier is the server registry: host lookups and the
	// pool's external tier must see the same providers.
	if cfg.composite != nil {
		switch {
		case cfg.registry == nil:
			cfg.registry = cfg.composite.Base()
		case cfg.composite.Base() != cfg.registry:
			return nil, errors.New("WithServerCompositeRegistry base tier must be the WithServerRegistry registry")
		}
	}
	if cfg.versionPool != nil && cfg.composite == nil {
		return nil, errors.New("WithServerVersionPool requires WithServerCompositeRegistry")
	}
	if cfg.composite == nil && cfg.registry != nil {
		cfg.composite = provider.NewCompositeRegistryFromBase(cfg.registry)
	}

	// Build the MCP context for tool handlers
	var ctxOpts []ContextOption
	if cfg.config != nil {
		ctxOpts = append(ctxOpts, WithConfig(cfg.config))
	}
	if cfg.logger != nil {
		ctxOpts = append(ctxOpts, WithLogger(*cfg.logger))
	}
	if cfg.authReg != nil {
		ctxOpts = append(ctxOpts, WithAuthRegistry(cfg.authReg))
	}
	secretStore := cfg.secretStore
	if secretStore == nil && cfg.ctx != nil {
		secretStore = secrets.FromContext(cfg.ctx)
	}
	if secretStore != nil {
		ctxOpts = append(ctxOpts, WithContextSecretStore(secretStore))
	}
	// Inject settings with BinaryName so domain packages can access the
	// configured binary name via settings.BinaryNameFromContext, preserving
	// any embedder-supplied discovery file names from the parent context.
	// IsQuiet and NoColor are true because MCP output goes through JSON-RPC,
	// not the terminal — terminal formatting must be suppressed.
	runSettings := &settings.Run{
		IsQuiet:    true,
		NoColor:    true,
		BinaryName: cfg.name,
	}
	if cfg.ctx != nil {
		if parentSettings, ok := settings.FromContext(cfg.ctx); ok && parentSettings != nil {
			runSettings.EmbedderVersion = parentSettings.EmbedderVersion
			runSettings.CommandPrefix = slices.Clone(parentSettings.CommandPrefix)
			if !cfg.versionExplicit && parentSettings.EmbedderVersion != "" {
				cfg.version = parentSettings.EmbedderVersion
			}
			if !parentSettings.ActionDiscoveryFromConfig {
				runSettings.ActionDiscoveryFileNames = slices.Clone(parentSettings.ActionDiscoveryFileNames)
			}
			if !parentSettings.SolutionDiscoveryFromConfig {
				runSettings.SolutionDiscoveryFileNames = slices.Clone(parentSettings.SolutionDiscoveryFileNames)
			}
		}
	}
	if strings.TrimSpace(cfg.engineVersion) == "" {
		cfg.engineVersion = settings.EngineVersion()
	}
	ctxOpts = append(ctxOpts, WithSettings(runSettings))
	mcpCtx := NewContext(ctxOpts...)

	// If a parent context was provided, layer its cancellation
	if cfg.ctx != nil {
		mcpCtx = mergeContext(cfg.ctx, mcpCtx)
	}

	allowedOrigins, err := normalizeAllowedOrigins(cfg.allowedOrigins)
	if err != nil {
		return nil, err
	}
	corsAllowedHeaders, err := normalizeCORSAllowedHeaders(cfg.corsAllowedHeaders)
	if err != nil {
		return nil, err
	}

	s := &Server{
		ctx:                mcpCtx,
		version:            cfg.version,
		engineVersion:      cfg.engineVersion,
		name:               cfg.name,
		registry:           cfg.registry,
		authReg:            cfg.authReg,
		config:             cfg.config,
		rootCmd:            cfg.rootCmd,
		versionPool:        cfg.versionPool,
		composite:          cfg.composite,
		pluginFetcher:      cfg.pluginFetcher,
		entrypoint:         cfg.entrypoint,
		httpAuthToken:      cfg.httpAuthToken,
		httpAuthMiddleware: cfg.httpAuthMiddleware,
		allowedOrigins:     allowedOrigins,
		corsAllowedHeaders: corsAllowedHeaders,
		coreTools:          make(map[string]struct{}, 64),
		corePrompts:        make(map[string]struct{}, 16),
	}
	if cfg.pluginFetcher != nil {
		s.resolvePlugins = plugin.WithCacheFallback(cfg.pluginFetcher.ResolveConcurrency(), cfg.pluginFetcher.ResolvePlugins, cfg.pluginFetcher.ResolveCached)
	}

	// Ensure the official provider registry is available in the server
	// context so ensureProvider can resolve official plugin names --
	// but only when official providers are not explicitly disabled.
	// Check both the server config field and the config from context
	// (embedders may supply config via WithServerContext).
	officialDisabled := s.config != nil && s.config.Settings.DisableOfficialProviders
	if !officialDisabled {
		if ctxCfg := config.FromContext(s.ctx); ctxCfg != nil {
			officialDisabled = ctxCfg.Settings.DisableOfficialProviders
		}
	}
	if !officialDisabled && official.RegistryFromContext(s.ctx) == nil {
		s.ctx = official.WithRegistry(s.ctx, official.NewRegistry())
	}

	// Always initialize a descriptor cache for offline schema access.
	s.descriptorCache = plugin.NewDescriptorCache(paths.ProviderSchemaCacheDirFor(cfg.name), 24*time.Hour)
	if cfg.logger != nil {
		s.logger = *cfg.logger
	} else {
		s.logger = logr.Discard()
	}

	// Initialize the config reloader so long-lived MCP sessions pick up
	// config changes from disk (e.g. auth profile switches via CLI) while
	// preserving embedder ManagerOptions (ConfigDefaults, DisableOfficial*).
	initialCfg := cfg.config
	if initialCfg == nil {
		initialCfg = config.FromContext(s.ctx)
	}
	var reloadFn func() (*config.Config, error)
	if ctxOpts := config.ManagerOptionsFromContext(s.ctx); len(ctxOpts) > 0 || cfg.name != settings.CliBinaryName {
		reloadOpts := append([]config.ManagerOption{
			config.WithAppName(cfg.name),
			config.WithEnvPrefix(settings.SafeEnvPrefix(cfg.name)),
		}, ctxOpts...)
		var reloadCfgPath string
		if cfg.rootCmd != nil {
			if f := cfg.rootCmd.Flag("config"); f != nil && f.Value.String() != "" {
				reloadCfgPath = f.Value.String()
			} else if f := cfg.rootCmd.Root().Flag("config"); f != nil && f.Value.String() != "" {
				reloadCfgPath = f.Value.String()
			}
		}
		reloadFn = func() (*config.Config, error) {
			return config.NewManager(reloadCfgPath, reloadOpts...).Load()
		}
	}
	s.cfgReloader = newConfigReloaderWithLoader(initialCfg, configReloaderTTL, s.logger, reloadFn)

	// Build observability hooks and add subscription lifecycle hooks so the
	// server can deliver live resources/updated notifications. The hooks
	// close over s, so they observe s.subscriptions once it is initialized
	// below (after the mcp-go server exists).
	obsHooks := newObservabilityHooks(s.logger)
	s.registerSubscriptionHooks(obsHooks)

	// Build server options for mcp-go
	invPrefix := settings.InvocationPrefix(cfg.name, settings.CommandPrefixFromContext(s.ctx))
	serverOpts := []server.ServerOption{
		server.WithToolCapabilities(true),
		server.WithResourceCapabilities(true, true),
		server.WithPromptCapabilities(true),
		server.WithRecovery(),
		server.WithResourceRecovery(),
		server.WithInstructions(buildInstructions(invPrefix, cfg.supplementalInstructions)),
		// Enable advanced protocol capabilities
		server.WithLogging(),
		server.WithRoots(),
		server.WithElicitation(),
		server.WithCompletions(),
		// Task support for async long-running operations
		server.WithTaskCapabilities(true, true, true),
		// Observability hooks & middleware
		server.WithHooks(obsHooks),
		server.WithToolHandlerMiddleware(toolTimingMiddleware(s.logger)),
		server.WithResourceHandlerMiddleware(resourceTimingMiddleware(s.logger)),
		// Completions providers
		server.WithPromptCompletionProvider(&promptCompletionProvider{registry: s.registry}),
		server.WithResourceCompletionProvider(&resourceCompletionProvider{registry: s.registry, logger: s.logger, ctx: s.ctx}),
		// Dynamic tool filtering
		server.WithToolFilter(contextualToolFilter(s)),
		// SEP-2549 cache hints: the tool/prompt/resource catalog is static
		// for the lifetime of the process, so modern-era clients may reuse
		// list results (see listCacheTTLMs). Private scope keeps shared
		// intermediaries from caching across authorization contexts.
		server.WithMethodCacheHints(mcp.MethodToolsList, listCacheTTLMs, mcp.CacheScopePrivate),
		server.WithMethodCacheHints(mcp.MethodPromptsList, listCacheTTLMs, mcp.CacheScopePrivate),
		server.WithMethodCacheHints(mcp.MethodResourcesList, listCacheTTLMs, mcp.CacheScopePrivate),
		server.WithMethodCacheHints(mcp.MethodResourcesTemplatesList, listCacheTTLMs, mcp.CacheScopePrivate),
	}

	// Optional: pagination
	if cfg.paginationLimit > 0 {
		serverOpts = append(serverOpts, server.WithPaginationLimit(cfg.paginationLimit))
	}

	// Create the mcp-go server
	s.mcpServer = server.NewMCPServer(
		cfg.name,
		cfg.version,
		serverOpts...,
	)

	// Enable sampling capability
	s.mcpServer.EnableSampling()

	// Initialize the resource subscription manager now that the mcp-go server
	// (the notifier) exists. The subscription hooks registered above reference
	// s.subscriptions lazily, so they pick this up on the first subscribe.
	s.subscriptions = newSubscriptionManager(s.mcpServer, s.resolveSubscriptionFile, subscriptionDebounceDuration, s.logger)

	// Register all tools
	s.registerTools()

	// Install tool handler middleware that refreshes the context on every
	// tool call.  The stdio transport calls its contextFunc once at startup
	// (not per-request), so session-level state changes (e.g. profile
	// override from auth_set_profile) would otherwise be invisible to
	// subsequent tool handlers.  This middleware is transport-agnostic and
	// harmless for SSE/HTTP where the transport already refreshes per-request.
	s.mcpServer.Use(func(next server.ToolHandlerFunc) server.ToolHandlerFunc {
		return func(ctx context.Context, req mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return next(s.freshConfigContext(ctx), req)
		}
	})

	// Register all resources
	s.registerResources()

	// Register all prompts
	s.registerAllPrompts()

	return s, nil
}

// Close releases resources owned by the server. Safe to call multiple times
// and concurrently with Serve*/Handler/Info.
func (s *Server) Close() {
	if s.subscriptions != nil {
		s.subscriptions.Close()
	}
}

// freshConfigContext returns a context with the latest config overlaid.
// Called per tool call via the Use() middleware registered in NewServer, and
// additionally by each transport's context func.  The middleware ensures that
// even transports that call their context func only once (stdio) still see
// up-to-date configuration on every tool invocation (e.g. after an auth
// profile switch via auth_set_profile).
func (s *Server) freshConfigContext(ctx context.Context) context.Context {
	hasCallerConfig := ctx != nil && !isReloaderManagedConfig(ctx) && (s == nil || (ctx != s.ctx && config.FromContext(ctx) != s.config)) && config.FromContext(ctx) != nil
	hasCallerLoadErr := ctx != nil && !isReloaderManagedConfig(ctx) && (s == nil || ctx != s.ctx) && config.LoadErrorFromContext(ctx) != nil
	merged := redact.WithTracker(mergeContext(ctx, s.ctx), redact.NewTracker())
	if !hasCallerConfig && s.cfgReloader != nil {
		cfg, loadErr := s.cfgReloader.ConfigWithError()
		if cfg != nil {
			merged = config.WithConfig(merged, cfg)
			merged = catalogindex.WithIndex(merged, catalogindex.FromConfig(cfg).Layer(catalogindex.FromContext(merged)))
		}
		if loadErr != nil {
			merged = config.WithLoadError(merged, loadErr)
		} else if !hasCallerLoadErr {
			merged = config.ClearLoadError(merged)
		}
		merged = withReloaderManagedConfig(merged)
	}
	// Apply session-level profile override set by auth_set_profile tool.
	if p, ok := s.profileOverride.Load().(*string); ok && p != nil && *p != "" {
		merged = auth.WithProfile(merged, *p)
		merged = auth.WithProfileResolved(merged)
	}
	if s.networkTransport.Load() {
		merged = httpc.WithoutCLIProxyDefaults(merged)
	}
	return merged
}

// Serve starts the MCP server on stdio transport (blocking).
// Server context values (auth registry, config, settings, logger) are
// automatically injected into the transport's request context so that
// all tool handlers -- including those registered by embedders via
// MCPServer().AddTool() -- can access them.
func (s *Server) Serve(opts ...server.StdioOption) error {
	contextOpt := server.WithStdioContextFunc(func(ctx context.Context) context.Context {
		return s.freshConfigContext(ctx)
	})
	allOpts := make([]server.StdioOption, len(opts)+1)
	copy(allOpts, opts)
	allOpts[len(opts)] = contextOpt
	if s.ctx != nil && s.ctx.Done() != nil {
		stdioSrv := server.NewStdioServer(s.mcpServer)
		for _, opt := range allOpts {
			opt(stdioSrv)
		}
		return stdioSrv.Listen(s.ctx, os.Stdin, os.Stdout)
	}
	return server.ServeStdio(s.mcpServer, allOpts...)
}

func (s *Server) serveWithContextShutdown(startFn func() error, shutdownFn func(context.Context) error) error {
	if s.ctx == nil || s.ctx.Done() == nil {
		return startFn()
	}
	done := make(chan struct{})
	stop := context.AfterFunc(s.ctx, func() {
		defer close(done)
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = shutdownFn(shutdownCtx)
	})
	err := startFn()
	if !stop() {
		<-done
	}
	if errors.Is(err, http.ErrServerClosed) && s.ctx.Err() != nil {
		return s.ctx.Err()
	}
	return err
}

// ServeSSE starts the MCP server on SSE transport at the given address.
// Server context values are injected into every request context (see Serve).
//
// Binding a non-loopback address returns ErrNonLoopbackBindRequiresAuth unless
// HTTP authentication is configured via WithHTTPAuthToken or
// WithHTTPAuthMiddleware. Requests are guarded by Host DNS-rebinding checks
// (on loopback binds), strict Origin validation, wildcard CORS suppression,
// and any configured authentication middleware.
//
// ServeSSE owns the underlying *http.Server to enforce these guards (any
// server.WithHTTPServer option passed in opts is overridden).
func (s *Server) ServeSSE(addr string, opts ...server.SSEOption) error {
	s.networkTransport.Store(true)
	isLoopback, err := s.validateListenAddr(addr)
	if err != nil {
		return err
	}

	contextOpt := server.WithSSEContextFunc(func(ctx context.Context, _ *http.Request) context.Context {
		return s.freshConfigContext(ctx)
	})
	httpSrv := &http.Server{
		Addr:              addr,
		ReadHeaderTimeout: defaultHTTPReadHeaderTimeout,
	}
	allOpts := make([]server.SSEOption, 0, len(opts)+2)
	allOpts = append(allOpts, opts...)
	allOpts = append(allOpts, contextOpt, server.WithHTTPServer(httpSrv))

	sseSrv := server.NewSSEServer(s.mcpServer, allOpts...)
	httpSrv.Handler = s.wrapHTTPHandler(sseSrv, wellKnownMetadataHandler(sseSrv), httpSecurityMode{
		isLoopback: isLoopback,
	})
	s.sseServer = sseSrv

	s.logger.Info("starting SSE server", "addr", addr)
	return s.serveWithContextShutdown(
		func() error { return sseSrv.Start(addr) },
		sseSrv.Shutdown,
	)
}

// ServeHTTP starts the MCP server on Streamable HTTP transport at the given
// address, mounting the MCP endpoint at "/mcp". Server context values are
// injected into every request context (see Serve).
//
// Binding a non-loopback address returns ErrNonLoopbackBindRequiresAuth unless
// HTTP authentication is configured via WithHTTPAuthToken or
// WithHTTPAuthMiddleware. Requests are guarded by Host DNS-rebinding checks
// (on loopback binds), strict Origin validation, wildcard CORS suppression,
// and any configured authentication middleware.
//
// ServeHTTP owns the underlying *http.Server and "/mcp" mux to enforce these
// guards (any server.WithStreamableHTTPServer or server.WithEndpointPath option
// passed in opts is overridden; embedders needing custom routing or a custom
// *http.Server should mount Handler() directly).
func (s *Server) ServeHTTP(addr string, opts ...server.StreamableHTTPOption) error {
	s.networkTransport.Store(true)
	isLoopback, err := s.validateListenAddr(addr)
	if err != nil {
		return err
	}

	contextOpt := server.WithHTTPContextFunc(func(ctx context.Context, _ *http.Request) context.Context {
		return s.freshConfigContext(ctx)
	})
	httpSrv := &http.Server{
		Addr:              addr,
		ReadHeaderTimeout: defaultHTTPReadHeaderTimeout,
	}
	allOpts := make([]server.StreamableHTTPOption, 0, len(opts)+2)
	allOpts = append(allOpts, opts...)
	allOpts = append(allOpts, contextOpt, server.WithStreamableHTTPServer(httpSrv))

	httpTransport := server.NewStreamableHTTPServer(s.mcpServer, allOpts...)
	mux := http.NewServeMux()
	mux.Handle("/mcp", httpTransport)
	wkHandler := wellKnownMetadataHandler(httpTransport)
	httpSrv.Handler = s.wrapHTTPHandler(mux, wkHandler, httpSecurityMode{
		isLoopback: isLoopback,
	})

	s.httpHandlerMu.Lock()
	s.httpServer = httpTransport
	s.httpHandler = s.wrapHTTPHandler(httpTransport, wkHandler, httpSecurityMode{
		detectLoopbackFromConn: true,
	})
	s.httpHandlerMu.Unlock()

	s.logger.Info("starting Streamable HTTP server", "addr", addr)
	return s.serveWithContextShutdown(
		func() error { return httpTransport.Start(addr) },
		httpTransport.Shutdown,
	)
}

// Handler returns an http.Handler for the Streamable HTTP transport wrapped
// with Origin validation, wildcard CORS suppression, loopback DNS-rebinding
// protection (when served over a loopback listener), and any configured HTTP
// authentication middleware.
// Server context values are injected into every request context (see Serve).
// If the HTTP server was already created (by a prior call to Handler or ServeHTTP),
// the existing handler instance is returned and opts are ignored.
func (s *Server) Handler(opts ...server.StreamableHTTPOption) http.Handler {
	s.networkTransport.Store(true)
	s.httpHandlerMu.Lock()
	defer s.httpHandlerMu.Unlock()

	if s.httpHandler != nil {
		return s.httpHandler
	}
	if s.httpServer == nil {
		contextOpt := server.WithHTTPContextFunc(func(ctx context.Context, _ *http.Request) context.Context {
			return s.freshConfigContext(ctx)
		})
		allOpts := make([]server.StreamableHTTPOption, len(opts)+1)
		copy(allOpts, opts)
		allOpts[len(opts)] = contextOpt
		s.httpServer = server.NewStreamableHTTPServer(s.mcpServer, allOpts...)
	}
	s.httpHandler = s.wrapHTTPHandler(s.httpServer, wellKnownMetadataHandler(s.httpServer), httpSecurityMode{
		detectLoopbackFromConn: true,
	})
	return s.httpHandler
}

// MCPServer returns the underlying mcp-go MCPServer.
// This is useful for advanced operations like sending notifications.
//
// Embedders can call MCPServer().AddTool() to register custom tools;
// these are automatically listed by ListCapabilities with SourcePlugin.
//
// Note: prompts added via MCPServer().AddPrompt() will NOT appear in
// ListCapabilities because the mcp-go SDK does not expose a ListPrompts
// method. Use [Server.AddPrompt] instead to register prompts that should
// be discoverable.
func (s *Server) MCPServer() *server.MCPServer {
	return s.mcpServer
}

// SendLog sends a structured log message to connected MCP clients.
// This enables real-time log streaming during tool execution.
func (s *Server) SendLog(ctx context.Context, level mcp.LoggingLevel, loggerName, message string, data any) error {
	notification := mcp.LoggingMessageNotification{
		Notification: mcp.Notification{
			Method: "notifications/message",
		},
	}
	notification.Params.Level = level
	notification.Params.Logger = loggerName

	if data != nil {
		raw, err := json.Marshal(data)
		if err == nil {
			notification.Params.Data = raw
		}
	}

	// Set the message as data if no structured data provided
	if data == nil {
		notification.Params.Data = message
	}

	return s.mcpServer.SendLogMessageToClient(ctx, notification)
}

// RequestRoots asks the MCP client for its workspace root directories.
// This enables workspace-aware file discovery in tools.
//
// Modern-era caveat: protocol version 2026-07-28 replaced server-initiated
// requests (SEP-2322), so for modern-era clients this fails with
// server.ErrServerInitiatedRequestUnsupported unless the bidirectional
// legacy behavior is enabled via server.WithLegacyServerInitiatedRequests.
// Callers must treat that error as "no roots known" and fall back.
func (s *Server) RequestRoots(ctx context.Context) ([]mcp.Root, error) {
	result, err := s.mcpServer.RequestRoots(ctx, mcp.ListRootsRequest{})
	if err != nil {
		return nil, fmt.Errorf("requesting roots: %w", err)
	}
	if result == nil {
		return nil, nil
	}
	return result.Roots, nil
}

// RequestSampling asks the MCP client's LLM to generate content.
// This enables server-side use of the client's AI capabilities.
//
// Deprecated upstream (SEP-2577): sampling was removed in protocol version
// 2026-07-28, so this only works for legacy-era clients; requests arriving
// from modern-era clients fail with
// server.ErrServerInitiatedRequestUnsupported. Retained while legacy
// clients remain supported.
func (s *Server) RequestSampling(ctx context.Context, req mcp.CreateMessageRequest) (*mcp.CreateMessageResult, error) {
	return s.mcpServer.RequestSampling(ctx, req) //nolint:staticcheck // SEP-2577 deprecation; kept for legacy-era clients
}

// RequestElicitation asks the MCP client to prompt the user for input.
// This enables interactive parameter collection during tool execution.
//
// Modern-era caveat: like RequestRoots, server-initiated elicitation was
// replaced in protocol version 2026-07-28 (SEP-2322); modern-era clients
// return server.ErrServerInitiatedRequestUnsupported unless the
// bidirectional legacy behavior is enabled. Callers must handle the error
// by falling back to defaults or surfacing a validation message.
func (s *Server) RequestElicitation(ctx context.Context, req mcp.ElicitationRequest) (*mcp.ElicitationResult, error) {
	return s.mcpServer.RequestElicitation(ctx, req)
}

// NotifyResourcesChanged sends a notification to all connected clients
// that the resource list has changed. Clients should re-list resources.
func (s *Server) NotifyResourcesChanged(ctx context.Context) error {
	return s.mcpServer.SendNotificationToClient(ctx, "notifications/resources/list_changed", nil)
}

// NotifyToolsChanged sends a notification to all connected clients
// that the tool list has changed. Clients should re-list tools.
func (s *Server) NotifyToolsChanged(ctx context.Context) error {
	return s.mcpServer.SendNotificationToClient(ctx, "notifications/tools/list_changed", nil)
}

// Info returns the server's tool and resource information as JSON.
// Used by `scafctl mcp serve --info`.
func (s *Server) Info() ([]byte, error) {
	type toolInfo struct {
		Name        string `json:"name"`
		Description string `json:"description"`
	}
	type serverInfo struct {
		Name          string     `json:"name"`
		Version       string     `json:"version"`
		EngineVersion string     `json:"engineVersion"`
		Tools         []toolInfo `json:"tools"`
	}

	info := serverInfo{
		Name:          s.name,
		Version:       s.version,
		EngineVersion: s.engineVersion,
	}

	// Extract tool info from registered tools, applying the contextual
	// filter so the output matches what MCP clients actually discover.
	registered := s.mcpServer.ListTools()
	allTools := make([]mcp.Tool, 0, len(registered))
	for _, st := range registered {
		allTools = append(allTools, st.Tool)
	}

	filterFn := contextualToolFilter(s)
	visible := filterFn(context.Background(), allTools)

	sort.Slice(visible, func(i, j int) bool {
		return visible[i].Name < visible[j].Name
	})

	for _, tool := range visible {
		info.Tools = append(info.Tools, toolInfo{
			Name:        tool.Name,
			Description: tool.Description,
		})
	}

	return json.MarshalIndent(info, "", "  ")
}

// registerTools registers all MCP tools on the server.
// Each register*Tools() method lives in its own file and calls
// s.mcpServer.AddTool(tool, handler) for each tool in that domain.
func (s *Server) registerTools() {
	// Solution tools (Phase 2)
	s.registerSolutionTools()

	// Provider tools (Phase 2)
	s.registerProviderTools()

	// CEL tools (Phase 2)
	s.registerCELTools()

	// Schema tools (Phase 4)
	s.registerSchemaTools()

	// Example tools (Phase 4)
	s.registerExampleTools()

	// Catalog tools (Phase 3)
	s.registerCatalogTools()
	s.registerCatalogSearchTools()

	// Auth tools (Phase 3)
	s.registerAuthTools()

	// Template & expression tools
	s.registerTemplateTools()

	// Lint explanation tools
	s.registerLintTools()

	// Refactoring tools (positioned find-references and rename)
	s.registerRefactorTools()

	// Error explanation tools
	s.registerErrorTools()

	// Scaffold tools
	s.registerScaffoldTools()

	// Action preview tools
	s.registerActionTools()

	// Diff tools
	s.registerDiffTools()

	// Dry-run tools
	s.registerDryRunTools()

	// Run tools (execute solutions via domain layer)
	s.registerRunTools()

	// Config tools
	s.registerConfigTools()

	// Resolver reference extraction tools
	s.registerRefsTools()

	// Testing tools (scaffold, list)
	s.registerTestingTools()

	// Snapshot inspection & diff tools
	s.registerSnapshotTools()

	// Concept explanation tools
	s.registerConceptTools()

	// Catalog multi-platform tools (list platforms, build plugin)
	s.registerCatalogMultiPlatformTools()

	// Solution packaging and bundle verification tools
	s.registerPackageTools()

	// Plugin cache tools (list, cache path)
	s.registerPluginTools()

	// Version tool
	s.registerVersionTools()

	// REST API tools
	s.registerAPITools()

	// State inspection tools
	s.registerStateTools()

	// Secret metadata discovery tools
	s.registerSecretsTools()

	// CLI introspection tools
	s.registerCLITools()
}

// registerResources registers all MCP resources on the server.
func (s *Server) registerResources() {
	s.registerResourceTemplates()
}

// addTool registers a tool with the MCP server and tracks it as a core
// tool for listing via ListCapabilities. Embedders that call
// MCPServer().AddTool() directly will have their tools listed as plugin.
func (s *Server) addTool(tool mcp.Tool, handler server.ToolHandlerFunc) {
	s.mcpServer.AddTool(tool, handler)
	s.coreTools[tool.Name] = struct{}{}
}

// AddPrompt registers a prompt with the MCP server and tracks it for
// listing via ListCapabilities. Embedders should use this instead of
// MCPServer().AddPrompt() to ensure the prompt appears in listings.
func (s *Server) AddPrompt(prompt mcp.Prompt, handler server.PromptHandlerFunc) {
	s.mcpServer.AddPrompt(prompt, handler)
	s.prompts = append(s.prompts, prompt)
}

// addCorePrompt registers a prompt and marks it as a core prompt.
func (s *Server) addCorePrompt(prompt mcp.Prompt, handler server.PromptHandlerFunc) {
	s.AddPrompt(prompt, handler)
	s.corePrompts[prompt.Name] = struct{}{}
}

// registerAllPrompts registers all MCP prompts on the server.
func (s *Server) registerAllPrompts() {
	s.registerPrompts()
}

// mergeContext returns a context that inherits cancellation/deadline from
// parent but carries all values from values. Wrapping values with WithoutCancel
// ensures internal cancellation keys on values never shadow parent's
// cancellation state or cause.
func mergeContext(parent, values context.Context) context.Context {
	if values != nil {
		values = context.WithoutCancel(values)
	}
	return &mergedCtx{
		Context: parent,
		values:  values,
	}
}

// mergedCtx delegates Done/Err/Deadline to the embedded (parent) Context
// and Value lookups to the values context.
type mergedCtx struct {
	context.Context
	values context.Context
}

func (m *mergedCtx) Value(key any) any {
	// Try the values context first (has our injected deps)
	if m.values != nil {
		if v := m.values.Value(key); v != nil {
			return v
		}
	}
	// Fall back to parent
	return m.Context.Value(key)
}

// fallbackContext returns a context and cleanup function that combine
// cancellation and the earliest deadline from primary and fallback while
// checking primary.Value(key) first and falling back to fallback.Value(key)
// only when primary does not carry key. Callers must invoke the returned
// CancelFunc when the call ends so forwarding hooks registered on long-lived
// fallback contexts are released immediately.
func fallbackContext(primary, fallback context.Context) (context.Context, context.CancelFunc) {
	noopCancel := func() {}
	if primary == nil {
		primary = context.Background()
	}
	if fallback == nil {
		return primary, noopCancel
	}
	if fallback.Done() == nil {
		return &fallbackValueCtx{
			Context:  primary,
			fallback: context.WithoutCancel(fallback),
		}, noopCancel
	}
	if primary.Done() == nil {
		return &fallbackCancelCtx{
			Context:       fallback,
			primaryValues: context.WithoutCancel(primary),
		}, noopCancel
	}

	base := context.Context(&fallbackValueCtx{
		Context:  context.WithoutCancel(primary),
		fallback: context.WithoutCancel(fallback),
	})
	causeHolder, setCause := context.WithCancelCause(base)
	out := &combinedFallbackCtx{
		Context:  causeHolder,
		primary:  primary,
		fallback: fallback,
		done:     make(chan struct{}),
		setCause: setCause,
	}
	if err := primary.Err(); err != nil {
		out.finish(err, context.Cause(primary))
		return out, noopCancel
	}
	if err := fallback.Err(); err != nil {
		out.finish(err, context.Cause(fallback))
		return out, noopCancel
	}
	stopPrimary := context.AfterFunc(primary, func() {
		out.finish(primary.Err(), context.Cause(primary))
	})
	stopFallback := context.AfterFunc(fallback, func() {
		out.finish(fallback.Err(), context.Cause(fallback))
	})
	return out, func() {
		stopPrimary()
		stopFallback()
		if err := primary.Err(); err != nil {
			out.finish(err, context.Cause(primary))
			return
		}
		if err := fallback.Err(); err != nil {
			out.finish(err, context.Cause(fallback))
			return
		}
		out.finish(context.Canceled, context.Canceled)
	}
}

type fallbackValueCtx struct {
	context.Context
	fallback context.Context
}

func (f *fallbackValueCtx) Value(key any) any {
	if v := f.Context.Value(key); v != nil {
		return v
	}
	return f.fallback.Value(key)
}

type fallbackCancelCtx struct {
	context.Context
	primaryValues context.Context
}

func (f *fallbackCancelCtx) Value(key any) any {
	if v := f.primaryValues.Value(key); v != nil {
		return v
	}
	return f.Context.Value(key)
}

// combinedFallbackCtx owns its own done channel distinct from the embedded
// causeHolder so Go's parentCancelCtx never bypasses this wrapper when deriving
// child contexts via WithCancel or WithTimeout. Children therefore observe the
// latched error (such as context.DeadlineExceeded) and preserved cancellation
// cause rather than causeHolder's generic context.Canceled.
type combinedFallbackCtx struct {
	context.Context
	primary  context.Context
	fallback context.Context
	done     chan struct{}
	setCause context.CancelCauseFunc
	once     sync.Once
	latched  atomic.Pointer[error]
}

func (c *combinedFallbackCtx) Done() <-chan struct{} {
	return c.done
}

func (c *combinedFallbackCtx) Deadline() (time.Time, bool) {
	priDeadline, priOK := c.primary.Deadline()
	fbDeadline, fbOK := c.fallback.Deadline()
	switch {
	case priOK && fbOK:
		if fbDeadline.Before(priDeadline) {
			return fbDeadline, true
		}
		return priDeadline, true
	case priOK:
		return priDeadline, true
	case fbOK:
		return fbDeadline, true
	default:
		return time.Time{}, false
	}
}

func (c *combinedFallbackCtx) finish(err, cause error) {
	if err == nil {
		return
	}
	if cause == nil {
		cause = err
	}
	c.once.Do(func() {
		c.latched.Store(&err)
		c.setCause(cause)
		close(c.done)
	})
}

func (c *combinedFallbackCtx) Err() error {
	select {
	case <-c.done:
		if existing := c.latched.Load(); existing != nil {
			return *existing
		}
		return context.Canceled
	default:
		return nil
	}
}
