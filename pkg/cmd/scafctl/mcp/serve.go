// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package mcp

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync/atomic"

	"github.com/MakeNowJust/heredoc/v2"
	"github.com/go-logr/logr"
	"github.com/mark3labs/mcp-go/server"
	"github.com/oakwood-commons/scafctl/pkg/auth"
	authofficial "github.com/oakwood-commons/scafctl/pkg/auth/official"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	mcpserver "github.com/oakwood-commons/scafctl/pkg/mcp"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin"
	"github.com/oakwood-commons/scafctl/pkg/provider/official"
	"github.com/oakwood-commons/scafctl/pkg/secrets"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution/prepare"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
)

// ServeOptions holds the options for the serve command.
type ServeOptions struct {
	Transport      string
	Addr           string
	AllowedOrigins []string
	LogFile        string
	Info           bool
	WorkerPoolSize int
	QueueSize      int
	CliParams      *settings.Run
	IOStreams      *terminal.IOStreams
	rootCmd        *cobra.Command
}

const mcpAuthTokenEnvSuffix = "_MCP_AUTH_TOKEN" //nolint:gosec // environment variable name suffix, not a credential

func mcpAuthTokenEnvVar(binaryName string) string {
	if strings.TrimSpace(binaryName) == "" {
		binaryName = settings.CliBinaryName
	}
	return settings.SafeEnvPrefix(binaryName) + mcpAuthTokenEnvSuffix
}

// CommandServe creates the `scafctl mcp serve` command.
func CommandServe(cliParams *settings.Run, ioStreams *terminal.IOStreams, _ string) *cobra.Command {
	opts := &ServeOptions{
		CliParams: cliParams,
		IOStreams: ioStreams,
	}

	binName := settings.CliBinaryName
	if cliParams != nil && strings.TrimSpace(cliParams.BinaryName) != "" {
		binName = cliParams.BinaryName
	}
	authTokenEnvVar := mcpAuthTokenEnvVar(binName)

	cmd := &cobra.Command{
		Use:   "serve",
		Short: "Start the MCP server",
		Long: fmt.Sprintf(heredoc.Doc(`
			Start the Model Context Protocol (MCP) server for AI agent integration.

			The MCP server exposes %[1]s capabilities as tools that AI agents can discover
			and invoke programmatically. It supports multiple transport protocols:

			  - stdio: JSON-RPC 2.0 over stdin/stdout (default)
			  - sse: Server-Sent Events over HTTP
			  - http: Streamable HTTP transport

			Network transport security (sse, http):
			  - Listens on loopback (127.0.0.1:8080) by default with Origin, CORS, and
			    Host DNS-rebinding protections enabled.
			  - Binding a non-loopback address (such as :8080 or 0.0.0.0:8080) is refused
			    unless bearer token authentication is configured via %[2]s.
			    When %[2]s is set, all HTTP/SSE requests must include an
			    "Authorization: Bearer <token>" header.
			  - Use --allowed-origins to permit cross-origin browser requests from specific
			    http(s) origins.

			Example VS Code configuration (.vscode/mcp.json):

			  {
			    "servers": {
			      "%[1]s": {
			        "type": "stdio",
			        "command": "%[1]s",
			        "args": ["mcp", "serve"]
			      }
			    }
			  }

			Use --info to print the server's capabilities and exit (useful for debugging):

			  %[1]s mcp serve --info
		`), binName, authTokenEnvVar),
		Example: fmt.Sprintf(heredoc.Doc(`
			# Start the MCP server (stdio transport)
			%[1]s mcp serve

			# Start with SSE transport on loopback port 8080
			%[1]s mcp serve --transport sse --addr 127.0.0.1:8080

			# Start with streamable HTTP transport on loopback port 8080
			%[1]s mcp serve --transport http --addr 127.0.0.1:8080

			# Bind all interfaces with required bearer token authentication
			%[2]s=<secret> %[1]s mcp serve --transport http --addr 0.0.0.0:8080

			# Allow specific browser origins for HTTP/SSE transport
			%[1]s mcp serve --transport http --addr 127.0.0.1:8080 --allowed-origins https://app.example.com

			# Print server capabilities as JSON and exit
			%[1]s mcp serve --info

			# Start with file-based logging for debugging
			%[1]s mcp serve --log-file /tmp/%[1]s-mcp.log

			# Tune stdio worker pool and queue
			%[1]s mcp serve --worker-pool-size 4 --queue-size 200
		`), binName, authTokenEnvVar),
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			opts.rootCmd = scafctlSubtreeRoot(cmd)
			return runServe(cmd.Context(), opts)
		},
	}

	cmd.Flags().StringVar(&opts.Transport, "transport", "stdio", "Transport protocol (stdio, sse, http)")
	cmd.Flags().StringVar(&opts.Addr, "addr", "127.0.0.1:8080", fmt.Sprintf("Listen address for SSE/HTTP transports (defaults to loopback; non-loopback binds require %s)", authTokenEnvVar))
	cmd.Flags().StringSliceVar(&opts.AllowedOrigins, "allowed-origins", nil, "Allowed browser Origin URLs for SSE/HTTP transports (e.g. https://app.example.com); defaults to loopback origins on loopback binds")
	cmd.Flags().StringVar(&opts.LogFile, "log-file", "", "Write server logs to file (default: stderr)")
	cmd.Flags().BoolVar(&opts.Info, "info", false, "Print server capabilities as JSON and exit")
	cmd.Flags().IntVar(&opts.WorkerPoolSize, "worker-pool-size", 0, "Stdio worker pool size (0 = SDK default)")
	cmd.Flags().IntVar(&opts.QueueSize, "queue-size", 0, "Stdio message queue size (0 = SDK default)")

	return cmd
}

func scafctlSubtreeRoot(cmd *cobra.Command) *cobra.Command {
	if cmd != nil && cmd.Parent() != nil && cmd.Parent().Parent() != nil {
		return cmd.Parent().Parent()
	}
	if cmd != nil {
		return cmd.Root()
	}
	return nil
}

func runServe(ctx context.Context, opts *ServeOptions) error {
	// Get dependencies from context (injected by PersistentPreRun)
	lgr := logger.FromContext(ctx)

	// Config may be nil if no config file exists
	cfg := config.FromContext(ctx)

	// Auth registry from context
	authReg := auth.RegistryFromContext(ctx)

	// Load the built-in provider registry (http, cel, file, exec, etc.)
	reg, err := builtin.DefaultRegistry(ctx)
	if err != nil {
		return fmt.Errorf("initializing provider registry: %w", err)
	}

	// Ensure official auth handler catalog is available for cold-start discovery
	// unless explicitly disabled in config (preserves any embedder-supplied catalog).
	if (cfg == nil || !cfg.Settings.DisableOfficialAuthHandlers) && authofficial.RegistryFromContext(ctx) == nil {
		ctx = authofficial.WithRegistry(ctx, authofficial.NewRegistry())
	}

	// Build the plugin host for on-demand official and third-party plugin provider
	// resolution, wiring lazy closures over srv so HostService callbacks observe
	// reloaded config and session-level auth_set_profile overrides without restarting.
	var srvRef atomic.Pointer[mcpserver.Server]
	hostCfgFn := func() *config.Config {
		if s := srvRef.Load(); s != nil {
			return s.ResolveConfig()
		}
		return cfg
	}
	profileOverrideFn := func() string {
		if s := srvRef.Load(); s != nil {
			return s.ActiveProfileOverride()
		}
		return ""
	}
	unbindLiveAuth := plugin.BindAuthRegistryLiveHost(authReg, ctx, hostCfgFn, profileOverrideFn)
	defer unbindLiveAuth()
	pluginHost, hostCtx := buildMCPPluginHostWithDynamicConfig(ctx, cfg, reg, lgr, hostCfgFn, profileOverrideFn)
	defer pluginHost.Shutdown()
	ctx = hostCtx

	// Build server options
	serverOpts := []mcpserver.ServerOption{
		mcpserver.WithServerLogger(*lgr),
		mcpserver.WithServerRegistry(reg),
		mcpserver.WithServerContext(ctx),
		mcpserver.WithServerVersion(settings.EffectiveVersionFromContext(ctx)),
		mcpserver.WithServerEngineVersion(settings.EngineVersion()),
	}
	serverOpts = append(serverOpts, pluginHost.serverOptions()...)
	if s, ok := settings.FromContext(ctx); ok && s.BinaryName != "" {
		serverOpts = append(serverOpts, mcpserver.WithServerName(s.BinaryName))
	}
	if cfg != nil {
		serverOpts = append(serverOpts, mcpserver.WithServerConfig(cfg))
	}
	if authReg != nil {
		serverOpts = append(serverOpts, mcpserver.WithServerAuthRegistry(authReg))
	}
	if secretStore := secrets.FromContext(ctx); secretStore != nil {
		serverOpts = append(serverOpts, mcpserver.WithSecretStore(secretStore))
	}
	if opts.WorkerPoolSize > 0 {
		serverOpts = append(serverOpts, mcpserver.WithWorkerPoolSize(opts.WorkerPoolSize))
	}
	if opts.QueueSize > 0 {
		serverOpts = append(serverOpts, mcpserver.WithQueueSize(opts.QueueSize))
	}
	if opts.rootCmd != nil {
		serverOpts = append(serverOpts, mcpserver.WithRootCommand(opts.rootCmd))
	}

	var binName string
	if s, ok := settings.FromContext(ctx); ok && s != nil && strings.TrimSpace(s.BinaryName) != "" {
		binName = s.BinaryName
	} else if opts.CliParams != nil {
		binName = opts.CliParams.BinaryName
	}
	authTokenEnvVar := mcpAuthTokenEnvVar(binName)
	if authToken := strings.TrimSpace(os.Getenv(authTokenEnvVar)); authToken != "" {
		serverOpts = append(serverOpts, mcpserver.WithHTTPAuthToken(authToken))
	}
	if len(opts.AllowedOrigins) > 0 {
		serverOpts = append(serverOpts, mcpserver.WithAllowedOrigins(opts.AllowedOrigins))
	}

	// Create server
	srv, err := mcpserver.NewServer(serverOpts...)
	if err != nil {
		return fmt.Errorf("creating MCP server: %w", err)
	}
	srvRef.Store(srv)
	defer srv.Close()

	// --info: print capabilities and exit
	if opts.Info {
		info, err := srv.Info()
		if err != nil {
			return fmt.Errorf("getting server info: %w", err)
		}
		w := writer.FromContext(ctx)
		w.Plainln(string(info))
		return nil
	}

	// Start serving on the requested transport
	lgr.Info("starting MCP server", "transport", opts.Transport)

	switch opts.Transport {
	case "stdio":
		var stdioOpts []server.StdioOption
		if opts.WorkerPoolSize > 0 {
			stdioOpts = append(stdioOpts, server.WithStdioContextFunc(func(ctx context.Context) context.Context {
				return ctx
			}))
		}
		return srv.Serve(stdioOpts...)
	case "sse":
		lgr.Info("SSE server listening", "addr", opts.Addr)
		if err := srv.ServeSSE(opts.Addr); err != nil {
			if errors.Is(err, mcpserver.ErrNonLoopbackBindRequiresAuth) {
				return fmt.Errorf("%w (set %s to configure bearer authentication)", err, authTokenEnvVar)
			}
			return err
		}
		return nil
	case "http":
		lgr.Info("HTTP server listening", "addr", opts.Addr)
		if err := srv.ServeHTTP(opts.Addr); err != nil {
			if errors.Is(err, mcpserver.ErrNonLoopbackBindRequiresAuth) {
				return fmt.Errorf("%w (set %s to configure bearer authentication)", err, authTokenEnvVar)
			}
			return err
		}
		return nil
	default:
		return fmt.Errorf("unsupported transport %q: use stdio, sse, or http", opts.Transport)
	}
}

// mcpPluginHost is the plugin runtime `mcp serve` shares across requests:
// a composite registry whose base tier is the host registry, the fetcher that
// binds and downloads plugins, and the version pool that runs them.
type mcpPluginHost struct {
	Composite *provider.CompositeRegistry
	// Fetcher is nil when no catalog chain could be built.
	Fetcher *plugin.Fetcher
	// Pool is nil when Fetcher is nil: the pool cannot resolve plugins
	// without one, so only host-provided providers are available.
	Pool *plugin.VersionPool
}

// serverOptions returns the MCP server options that wire this plugin host.
func (h *mcpPluginHost) serverOptions() []mcpserver.ServerOption {
	opts := []mcpserver.ServerOption{mcpserver.WithServerCompositeRegistry(h.Composite)}
	if h.Fetcher != nil {
		opts = append(opts, mcpserver.WithServerPluginFetcher(h.Fetcher))
	}
	if h.Pool != nil {
		opts = append(opts, mcpserver.WithServerVersionPool(h.Pool))
	}
	return opts
}

// Shutdown stops every plugin process the pool started.
func (h *mcpPluginHost) Shutdown() {
	if h.Pool != nil {
		h.Pool.Shutdown()
	}
}

// buildMCPPluginHost creates the official provider registry (unless disabled),
// plugin fetcher, and version pool for on-demand official and third-party
// plugin provider resolution. When enabled, the returned context has the
// official registry injected.
func buildMCPPluginHost(ctx context.Context, cfg *config.Config, reg *provider.Registry, lgr *logr.Logger) (*mcpPluginHost, context.Context) {
	return buildMCPPluginHostWithDynamicConfig(ctx, cfg, reg, lgr, nil, nil)
}

func buildMCPPluginHostWithDynamicConfig(
	ctx context.Context,
	cfg *config.Config,
	reg *provider.Registry,
	lgr *logr.Logger,
	hostCfgFn func() *config.Config,
	profileOverrideFn func() string,
) (*mcpPluginHost, context.Context) {
	// Build official provider registry for auto-resolution
	var officialReg *official.Registry
	if cfg == nil || !cfg.Settings.DisableOfficialProviders {
		officialReg = official.RegistryFromContext(ctx)
		if officialReg == nil {
			officialReg = official.NewRegistry()
			ctx = official.WithRegistry(ctx, officialReg)
		}
	} else {
		lgr.V(1).Info("official provider auto-resolution disabled by settings")
	}

	// Build plugin fetcher for on-demand official and third-party plugin loading.
	// When official providers are disabled, exclude the built-in official catalog
	// while keeping local and user-configured catalogs active.
	var pluginFetcher *plugin.Fetcher
	fetchCtx := ctx
	if cfg != nil && config.FromContext(fetchCtx) == nil {
		fetchCtx = config.WithConfig(fetchCtx, cfg)
	}
	fetcherOverrides := prepare.PluginFetcherOverrides{
		ExcludeOfficialCatalog: cfg != nil && cfg.Settings.DisableOfficialProviders,
	}
	if fetcher, fetchErr := prepare.BuildPluginFetcherWithConfig(fetchCtx, fetcherOverrides); fetchErr == nil {
		pluginFetcher = fetcher
	} else {
		lgr.V(1).Info("plugin fetcher not available; only host-provided providers are available", "error", fetchErr)
	}

	host := &mcpPluginHost{
		Composite: provider.NewCompositeRegistryFromBase(reg),
		Fetcher:   pluginFetcher,
	}
	if pluginFetcher == nil {
		return host, ctx
	}

	// MCP is interactive so plugin providers are allowed unless restricted by
	// config (enforced per request). Disable env sanitization so plugins can
	// access host credentials (SSH_AUTH_SOCK, GITHUB_TOKEN, etc.) during
	// interactive sessions. Deliver host-static runtime metadata (build info,
	// entrypoint, command, args) so the metadata provider and any other
	// Settings-driven plugin behave the same under this long-lived host as
	// under one-shot per-call hosts.
	// VersionPool BaseConfig is initialized at server startup (restarting the MCP server applies config changes to pooled plugins).
	baseProviderCfg := prepare.HostStaticProviderConfig(settings.BinaryNameFromContext(ctx), prepare.EntrypointMCP)
	prepare.InjectHTTPClientSettings(fetchCtx, &baseProviderCfg)
	poolOpts := []plugin.Option{
		plugin.WithLogger(*lgr),
		plugin.WithVersionPoolSanitizeEnv(false),
		plugin.WithVersionPoolIdleTimeout(plugin.DefaultVersionPoolIdleTimeout),
		plugin.WithVersionPoolMaxPlugins(plugin.DefaultVersionPoolMaxPlugins),
		plugin.WithVersionPoolBaseProviderConfig(baseProviderCfg),
		// Resolve "latest" from the plugin cache when a catalog is unreachable.
		plugin.WithVersionPoolResolver(plugin.WithCacheFallback(pluginFetcher.ResolveConcurrency(), pluginFetcher.ResolvePlugins, pluginFetcher.ResolveCached)),
	}
	// Wire auth host dependencies so plugins can use host auth
	if authOpts := plugin.AuthClientOptsWithDynamicConfig(ctx, hostCfgFn, profileOverrideFn); len(authOpts) > 0 {
		poolOpts = append(poolOpts, plugin.WithVersionPoolClientOptions(authOpts...))
	}
	// Wire gRPC max message size from config
	if cfg != nil && cfg.Plugins.GRPCMaxMessageSize > 0 {
		poolOpts = append(poolOpts, plugin.WithVersionPoolClientOptions(plugin.WithGRPCMaxMessageSize(cfg.Plugins.GRPCMaxMessageSize)))
	}
	host.Pool = plugin.NewVersionPool(ctx, pluginFetcher, host.Composite, poolOpts...)
	return host, ctx
}
