// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/oakwood-commons/scafctl-plugin-sdk/plugin/proto"
	"github.com/oakwood-commons/scafctl/pkg/auth"
	authofficial "github.com/oakwood-commons/scafctl/pkg/auth/official"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/httpc"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	mcpserver "github.com/oakwood-commons/scafctl/pkg/mcp"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/official"
	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution/prepare"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCommandMCP(t *testing.T) {
	t.Run("creates command with serve subcommand", func(t *testing.T) {
		cliParams := &settings.Run{}
		ioStreams := &terminal.IOStreams{}
		cmd := CommandMCP(cliParams, ioStreams, "scafctl")

		assert.Equal(t, "mcp", cmd.Use)
		assert.NotEmpty(t, cmd.Short)
		assert.NotEmpty(t, cmd.Long)
		assert.True(t, cmd.SilenceUsage)

		// Verify init, serve, and list subcommands are registered
		subCmds := cmd.Commands()
		require.NotEmpty(t, subCmds)

		found := make(map[string]bool, len(subCmds))
		for _, sub := range subCmds {
			found[sub.Name()] = true
		}
		assert.True(t, found["init"], "expected 'init' subcommand")
		assert.True(t, found["serve"], "expected 'serve' subcommand")
		assert.True(t, found["list"], "expected 'list' subcommand")
	})
}

func TestCommandServe(t *testing.T) {
	t.Run("creates command with correct flags", func(t *testing.T) {
		cliParams := &settings.Run{}
		ioStreams := &terminal.IOStreams{}
		cmd := CommandServe(cliParams, ioStreams, "scafctl/mcp")

		assert.Equal(t, "serve", cmd.Use)
		assert.NotEmpty(t, cmd.Short)
		assert.NotEmpty(t, cmd.Long)
		assert.NotEmpty(t, cmd.Example)
		assert.True(t, cmd.SilenceUsage)

		// Verify flags exist
		transportFlag := cmd.Flags().Lookup("transport")
		require.NotNil(t, transportFlag)
		assert.Equal(t, "stdio", transportFlag.DefValue)

		logFileFlag := cmd.Flags().Lookup("log-file")
		require.NotNil(t, logFileFlag)
		assert.Equal(t, "", logFileFlag.DefValue)

		infoFlag := cmd.Flags().Lookup("info")
		require.NotNil(t, infoFlag)
		assert.Equal(t, "false", infoFlag.DefValue)

		addrFlag := cmd.Flags().Lookup("addr")
		require.NotNil(t, addrFlag)
		assert.Equal(t, "127.0.0.1:8080", addrFlag.DefValue)
		assert.Contains(t, addrFlag.Usage, "SCAFCTL_MCP_AUTH_TOKEN")

		originsFlag := cmd.Flags().Lookup("allowed-origins")
		require.NotNil(t, originsFlag)
		assert.Contains(t, cmd.Long, "SCAFCTL_MCP_AUTH_TOKEN")
	})

	t.Run("derives auth env var from custom binary name", func(t *testing.T) {
		cliParams := &settings.Run{BinaryName: "mycli"}
		ioStreams := &terminal.IOStreams{}
		cmd := CommandServe(cliParams, ioStreams, "mycli/mcp")

		assert.Contains(t, cmd.Long, "MYCLI_MCP_AUTH_TOKEN")
		assert.NotContains(t, cmd.Long, "SCAFCTL_MCP_AUTH_TOKEN")
		assert.Contains(t, cmd.Example, "MYCLI_MCP_AUTH_TOKEN")
		addrFlag := cmd.Flags().Lookup("addr")
		require.NotNil(t, addrFlag)
		assert.Contains(t, addrFlag.Usage, "MYCLI_MCP_AUTH_TOKEN")
	})

	t.Run("has RunE set", func(t *testing.T) {
		cliParams := &settings.Run{}
		ioStreams := &terminal.IOStreams{}
		cmd := CommandServe(cliParams, ioStreams, "scafctl/mcp")

		assert.NotNil(t, cmd.RunE, "expected RunE to be set")
	})
}

func TestServeOptions(t *testing.T) {
	t.Run("default options", func(t *testing.T) {
		opts := &ServeOptions{
			CliParams: &settings.Run{},
			IOStreams: &terminal.IOStreams{},
		}
		assert.Empty(t, opts.Transport)
		assert.Empty(t, opts.LogFile)
		assert.False(t, opts.Info)
	})
}

// buildTestPluginHost builds the MCP plugin host, registers its shutdown, and
// requires the version pool to be wired.
func buildTestPluginHost(t *testing.T, ctx context.Context, cfg *config.Config, reg *provider.Registry) (*mcpPluginHost, context.Context) {
	t.Helper()
	lgr := logr.Discard()
	host, hostCtx := buildMCPPluginHost(ctx, cfg, reg, &lgr)
	t.Cleanup(host.Shutdown)
	require.NotNil(t, host.Fetcher, "plugin fetcher should be wired")
	require.NotNil(t, host.Pool, "version pool should be wired when a fetcher exists")
	return host, hostCtx
}

func TestMCPPluginHost(t *testing.T) {
	t.Run("composite base tier is the host registry", func(t *testing.T) {
		reg := provider.NewRegistry()
		host, _ := buildTestPluginHost(t, context.Background(), nil, reg)
		assert.Same(t, reg, host.Composite.Base())
		assert.Len(t, host.serverOptions(), 3, "composite, fetcher, and pool options")
	})

	t.Run("without fetcher only the composite is wired", func(t *testing.T) {
		host := &mcpPluginHost{Composite: provider.NewCompositeRegistryFromBase(provider.NewRegistry())}
		assert.Len(t, host.serverOptions(), 1)
		assert.NotPanics(t, host.Shutdown)
	})

	t.Run("server accepts the host options", func(t *testing.T) {
		reg := provider.NewRegistry()
		host, ctx := buildTestPluginHost(t, context.Background(), nil, reg)
		opts := append([]mcpserver.ServerOption{
			mcpserver.WithServerRegistry(reg),
			mcpserver.WithServerContext(ctx),
			mcpserver.WithServerName("mycli"),
		}, host.serverOptions()...)
		srv, err := mcpserver.NewServer(opts...)
		require.NoError(t, err)
		srv.Close()
	})
}

func TestBuildMCPPluginHost(t *testing.T) {
	t.Run("nil config enables official registry", func(t *testing.T) {
		reg := provider.NewRegistry()
		_, ctx := buildTestPluginHost(t, context.Background(), nil, reg)

		// Official registry should be injected into context
		officialReg := official.RegistryFromContext(ctx)
		assert.NotNil(t, officialReg, "official registry should be in context")
	})

	t.Run("DisableOfficialProviders skips official registry", func(t *testing.T) {
		t.Setenv("XDG_DATA_HOME", t.TempDir())
		t.Setenv("XDG_CACHE_HOME", t.TempDir())

		reg := provider.NewRegistry()
		cfg := &config.Config{
			Settings: config.Settings{DisableOfficialProviders: true},
		}
		// Official registry should NOT be in context, while the plugin fetcher and
		// pool stay wired so third-party and local plugin providers still load on
		// demand (buildTestPluginHost requires both).
		_, ctx := buildTestPluginHost(t, context.Background(), cfg, reg)
		assert.Nil(t, official.RegistryFromContext(ctx), "official registry should not be in context when disabled")
	})

	t.Run("DisableOfficialProviders keeps third-party cached plugin resolution active for custom binary", func(t *testing.T) {
		dataHome := t.TempDir()
		cacheHome := t.TempDir()
		t.Setenv("XDG_DATA_HOME", dataHome)
		t.Setenv("XDG_CACHE_HOME", cacheHome)

		cliParams := &settings.Run{BinaryName: "mycli", NoColor: true}
		cfg := &config.Config{
			Settings: config.Settings{DisableOfficialProviders: true},
			Catalogs: []config.CatalogConfig{
				{Name: "custom", Type: config.CatalogTypeOCI, URL: "oci://registry.example.com/plugins"},
				{Name: config.CatalogNameOfficial, Type: config.CatalogTypeOCI, URL: "oci://127.0.0.1:1/scafctl", Insecure: true},
			},
		}
		baseCtx := settings.IntoContext(config.WithConfig(context.Background(), cfg), cliParams)

		reg := provider.NewRegistry()
		host, hostCtx := buildTestPluginHost(t, baseCtx, cfg, reg)

		assert.Nil(t, official.RegistryFromContext(hostCtx))
		assert.Equal(t, settings.PluginCacheDirFor("mycli"), host.Fetcher.CacheDir())

		var meta map[string]any
		require.NoError(t, json.Unmarshal(host.Pool.BaseProviderConfig().Settings["metadata"], &meta))
		assert.Equal(t, prepare.EntrypointMCP, meta["entrypoint"])
		assert.Equal(t, "mycli", host.Pool.BaseProviderConfig().BinaryName)
	})

	t.Run("enabled config creates official registry", func(t *testing.T) {
		reg := provider.NewRegistry()
		cfg := &config.Config{
			Settings: config.Settings{DisableOfficialProviders: false},
		}
		_, ctx := buildTestPluginHost(t, context.Background(), cfg, reg)

		officialReg := official.RegistryFromContext(ctx)
		assert.NotNil(t, officialReg, "official registry should be in context")
	})

	t.Run("pool does not sanitize env for MCP interactive sessions", func(t *testing.T) {
		reg := provider.NewRegistry()
		host, _ := buildTestPluginHost(t, context.Background(), nil, reg)

		// MCP pools should not sanitize env so host credentials are available
		assert.False(t, host.Pool.SanitizeEnv(), "MCP pool should not sanitize env")
	})

	t.Run("wires host-static metadata base config with mcp entrypoint", func(t *testing.T) {
		reg := provider.NewRegistry()
		host, _ := buildTestPluginHost(t, context.Background(), nil, reg)

		base := host.Pool.BaseProviderConfig()
		raw, ok := base.Settings["metadata"]
		require.True(t, ok, "base config should carry host metadata settings")

		var meta map[string]any
		require.NoError(t, json.Unmarshal(raw, &meta))
		assert.Equal(t, prepare.EntrypointMCP, meta["entrypoint"])
		assert.Contains(t, meta, "buildVersion")
	})

	t.Run("propagates CLI proxy defaults to pooled plugin base config in stdio mode", func(t *testing.T) {
		reg := provider.NewRegistry()
		stdioCtx := httpc.WithCLIProxyDefaults(context.Background())
		host, _ := buildTestPluginHost(t, stdioCtx, &config.Config{}, reg)

		raw, ok := host.Pool.BaseProviderConfig().Settings["httpClient"]
		require.True(t, ok, "stdio MCP pool base config should carry httpClient proxy defaults")

		var httpSettings map[string]any
		require.NoError(t, json.Unmarshal(raw, &httpSettings))
		assert.Equal(t, true, httpSettings["trustedProxy"])
		assert.Equal(t, true, httpSettings["trustProxyResolution"])
	})

	t.Run("preserves explicit false opt-out in stdio MCP pooled plugin base config", func(t *testing.T) {
		reg := provider.NewRegistry()
		disabled := false
		cfg := &config.Config{
			HTTPClient: config.HTTPClientConfig{TrustedProxy: &disabled},
		}
		stdioCtx := httpc.WithCLIProxyDefaults(config.WithConfig(context.Background(), cfg))
		host, _ := buildTestPluginHost(t, stdioCtx, cfg, reg)

		raw, ok := host.Pool.BaseProviderConfig().Settings["httpClient"]
		require.True(t, ok)

		var httpSettings map[string]any
		require.NoError(t, json.Unmarshal(raw, &httpSettings))
		assert.Equal(t, false, httpSettings["trustedProxy"])
		assert.Equal(t, true, httpSettings["trustProxyResolution"])
	})

	t.Run("keeps pooled plugin base config fail-closed in network MCP mode", func(t *testing.T) {
		reg := provider.NewRegistry()
		netCtx := httpc.WithoutCLIProxyDefaults(context.Background())
		host, _ := buildTestPluginHost(t, netCtx, &config.Config{}, reg)

		_, ok := host.Pool.BaseProviderConfig().Settings["httpClient"]
		assert.False(t, ok, "network MCP pool base config must remain fail-closed when unset")
	})

	t.Run("wires auth client opts when auth registry in context", func(t *testing.T) {
		reg := provider.NewRegistry()
		authReg := auth.NewRegistry()
		ctx := auth.WithRegistry(context.Background(), authReg)

		host, resultCtx := buildTestPluginHost(t, ctx, nil, reg)

		// Auth opts should be wired into the pool via WithVersionPoolClientOptions
		opts := plugin.AuthClientOptsFromContext(resultCtx)
		assert.NotNil(t, opts, "auth client opts should be available from context")
		assert.False(t, host.Pool.SanitizeEnv())
		assert.Greater(t, host.Pool.ClientOptsLen(), 0, "pool should have client opts configured from auth registry")
	})

	t.Run("no auth client opts when no auth registry", func(t *testing.T) {
		reg := provider.NewRegistry()
		host, resultCtx := buildTestPluginHost(t, context.Background(), nil, reg)

		opts := plugin.AuthClientOptsFromContext(resultCtx)
		assert.Nil(t, opts, "no auth client opts when no auth registry")
		assert.Equal(t, 0, host.Pool.ClientOptsLen(), "pool should have no client opts without auth registry")
	})

	t.Run("wires gRPC max message size from config", func(t *testing.T) {
		reg := provider.NewRegistry()
		cfg := &config.Config{
			Plugins: config.PluginsConfig{
				GRPCMaxMessageSize: 128 * 1024 * 1024, // 128 MB
			},
		}
		host, _ := buildTestPluginHost(t, context.Background(), cfg, reg)

		// Exactly one client option should be added for the gRPC max message size.
		assert.Equal(t, 1, host.Pool.ClientOptsLen(), "pool should have exactly one client opt for gRPC max message size")
	})

	t.Run("zero GRPCMaxMessageSize is noop", func(t *testing.T) {
		reg := provider.NewRegistry()
		cfg := &config.Config{} // GRPCMaxMessageSize defaults to 0
		host, _ := buildTestPluginHost(t, context.Background(), cfg, reg)

		// No extra client opts should be added when size is zero.
		assert.Equal(t, 0, host.Pool.ClientOptsLen(), "zero GRPCMaxMessageSize should not add a client opt")
	})

	t.Run("runServe --info exposes cold-start auth tools with empty auth registry", func(t *testing.T) {
		var outBuf, errBuf bytes.Buffer
		ios := &terminal.IOStreams{Out: &outBuf, ErrOut: &errBuf}
		cliParams := &settings.Run{BinaryName: "mycli", NoColor: true}
		lgr := logr.Discard()

		ctx := context.Background()
		ctx = logger.WithLogger(ctx, &lgr)
		ctx = settings.IntoContext(ctx, cliParams)
		ctx = auth.WithRegistry(ctx, auth.NewRegistry())
		ctx = redact.WithSuppressGitHubActionsMasks(ctx)
		ctx = writer.WithWriter(ctx, writer.New(ios, cliParams))

		err := runServe(ctx, &ServeOptions{
			Info:      true,
			Transport: "stdio",
			CliParams: cliParams,
			IOStreams: ios,
		})
		require.NoError(t, err)

		var parsed struct {
			Name  string `json:"name"`
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
		}
		require.NoError(t, json.Unmarshal(outBuf.Bytes(), &parsed))
		assert.Equal(t, "mycli", parsed.Name)

		toolSet := make(map[string]bool, len(parsed.Tools))
		for _, tool := range parsed.Tools {
			toolSet[tool.Name] = true
		}
		assert.True(t, toolSet["auth_status"], "auth_status should be visible on cold start")
		assert.True(t, toolSet["list_auth_handlers"], "list_auth_handlers should be visible on cold start")
	})

	t.Run("preserves embedder official registries and honors DisableOfficialAuthHandlers", func(t *testing.T) {
		reg := provider.NewRegistry()
		lgr := logr.Discard()
		customProvReg := official.NewRegistryFrom([]official.Provider{
			{Name: "custom-prov", DefaultVersion: "latest", Capabilities: []string{"from"}},
		})
		ctxWithProv := official.WithRegistry(context.Background(), customProvReg)
		_, resultCtx := buildTestPluginHost(t, ctxWithProv, nil, reg)
		assert.Same(t, customProvReg, official.RegistryFromContext(resultCtx))

		// DisableOfficialAuthHandlers hides auth_status/list_auth_handlers when authReg is empty.
		var outBuf, errBuf bytes.Buffer
		ios := &terminal.IOStreams{Out: &outBuf, ErrOut: &errBuf}
		cliParams := &settings.Run{BinaryName: "mycli", NoColor: true}
		disabledCfg := &config.Config{Settings: config.Settings{DisableOfficialAuthHandlers: true}}

		ctx := context.Background()
		ctx = logger.WithLogger(ctx, &lgr)
		ctx = settings.IntoContext(ctx, cliParams)
		ctx = config.WithConfig(ctx, disabledCfg)
		ctx = auth.WithRegistry(ctx, auth.NewRegistry())
		ctx = authofficial.WithRegistry(ctx, authofficial.NewRegistry())
		ctx = redact.WithSuppressGitHubActionsMasks(ctx)
		ctx = writer.WithWriter(ctx, writer.New(ios, cliParams))

		err := runServe(ctx, &ServeOptions{
			Info:      true,
			Transport: "stdio",
			CliParams: cliParams,
			IOStreams: ios,
		})
		require.NoError(t, err)

		var parsed struct {
			Tools []struct {
				Name string `json:"name"`
			} `json:"tools"`
		}
		require.NoError(t, json.Unmarshal(outBuf.Bytes(), &parsed))
		toolSet := make(map[string]bool, len(parsed.Tools))
		for _, tool := range parsed.Tools {
			toolSet[tool.Name] = true
		}
		assert.False(t, toolSet["auth_status"])
		assert.False(t, toolSet["list_auth_handlers"])
	})

	t.Run("runServe detaches live auth host binding on exit", func(t *testing.T) {
		var outBuf, errBuf bytes.Buffer
		ios := &terminal.IOStreams{Out: &outBuf, ErrOut: &errBuf}
		cliParams := &settings.Run{BinaryName: "mycli", NoColor: true}
		lgr := logr.Discard()
		authReg := auth.NewRegistry()
		mock := auth.NewMockHandler("github")
		mock.SetToken(&auth.Token{AccessToken: "tok", TokenType: "Bearer"})
		require.NoError(t, authReg.Register(mock))

		deps := plugin.HostDepsFromAuthRegistry(authReg)
		require.NotNil(t, deps)
		deps.ProfileResolverFunc = func(string) string { return "startup-only" }

		ctx := context.Background()
		ctx = logger.WithLogger(ctx, &lgr)
		ctx = settings.IntoContext(ctx, cliParams)
		ctx = auth.WithRegistry(ctx, authReg)
		ctx = redact.WithSuppressGitHubActionsMasks(ctx)
		ctx = writer.WithWriter(ctx, writer.New(ios, cliParams))

		err := runServe(ctx, &ServeOptions{
			Info:      true,
			Transport: "stdio",
			CliParams: cliParams,
			IOStreams: ios,
		})
		require.NoError(t, err)

		// After runServe returns, unbindLiveAuth must have restored static fallback.
		hostSrv := &plugin.HostServiceServer{Deps: *deps}
		tokResp, tokErr := hostSrv.GetAuthToken(context.Background(), &proto.GetAuthTokenRequest{HandlerName: "github"})
		require.NoError(t, tokErr)
		require.Empty(t, tokResp.Error)
		assert.Equal(t, "startup-only", mock.LastContextProfile)
	})
}

func TestRunServe_NetworkSecurity(t *testing.T) {
	newServeCtx := func(t *testing.T, base context.Context, binName string) (context.Context, *settings.Run, *terminal.IOStreams) {
		t.Helper()
		var outBuf, errBuf bytes.Buffer
		ios := &terminal.IOStreams{Out: &outBuf, ErrOut: &errBuf}
		cliParams := &settings.Run{BinaryName: binName, NoColor: true}
		lgr := logr.Discard()

		ctx := logger.WithLogger(base, &lgr)
		ctx = settings.IntoContext(ctx, cliParams)
		ctx = auth.WithRegistry(ctx, auth.NewRegistry())
		ctx = redact.WithSuppressGitHubActionsMasks(ctx)
		ctx = writer.WithWriter(ctx, writer.New(ios, cliParams))
		return ctx, cliParams, ios
	}

	t.Run("rejects non-loopback http and sse binds without auth env var", func(t *testing.T) {
		t.Setenv("SCAFCTL_MCP_AUTH_TOKEN", "")
		for _, transport := range []string{"http", "sse"} {
			for _, addr := range []string{"0.0.0.0:8080", ":8080", "[::]:8080"} {
				ctx, cliParams, ios := newServeCtx(t, context.Background(), "scafctl")
				err := runServe(ctx, &ServeOptions{
					Transport: transport,
					Addr:      addr,
					CliParams: cliParams,
					IOStreams: ios,
				})
				require.Error(t, err, "transport=%s addr=%s should fail without auth", transport, addr)
				assert.ErrorIs(t, err, mcpserver.ErrNonLoopbackBindRequiresAuth)
				assert.Contains(t, err.Error(), "SCAFCTL_MCP_AUTH_TOKEN")
			}
		}
	})

	t.Run("rejects invalid allowed-origins flag value", func(t *testing.T) {
		ctx, cliParams, ios := newServeCtx(t, context.Background(), "scafctl")
		err := runServe(ctx, &ServeOptions{
			Transport:      "http",
			Addr:           "127.0.0.1:8080",
			AllowedOrigins: []string{"*"},
			CliParams:      cliParams,
			IOStreams:      ios,
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "invalid allowed origin")
	})

	t.Run("reads binary-scoped auth env var and allowed-origins for non-loopback bind", func(t *testing.T) {
		t.Setenv("MYCLI_MCP_AUTH_TOKEN", "cli-secret-token")

		var lc net.ListenConfig
		ln, err := lc.Listen(t.Context(), "tcp4", "0.0.0.0:0")
		require.NoError(t, err)
		_, port, err := net.SplitHostPort(ln.Addr().String())
		require.NoError(t, err)
		require.NoError(t, ln.Close())

		runCtx, cancel := context.WithCancel(context.Background())
		ctx, cliParams, ios := newServeCtx(t, runCtx, "mycli")

		errCh := make(chan error, 1)
		go func() {
			errCh <- runServe(ctx, &ServeOptions{
				Transport:      "http",
				Addr:           "0.0.0.0:" + port,
				AllowedOrigins: []string{"https://app.example.com"},
				CliParams:      cliParams,
				IOStreams:      ios,
			})
		}()
		t.Cleanup(func() {
			cancel()
			select {
			case <-errCh:
			case <-time.After(10 * time.Second):
				t.Errorf("runServe did not shut down after context cancellation")
			}
		})

		connectAddr := "127.0.0.1:" + port
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			var d net.Dialer
			d.Timeout = 50 * time.Millisecond
			conn, dialErr := d.DialContext(t.Context(), "tcp", connectAddr)
			if dialErr == nil {
				_ = conn.Close()
				break
			}
			time.Sleep(15 * time.Millisecond)
		}

		client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
		t.Cleanup(client.CloseIdleConnections)

		// Disallowed origin -> 403.
		badOriginReq, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://"+connectAddr+"/mcp", bytes.NewReader([]byte(`{}`)))
		require.NoError(t, err)
		badOriginReq.Header.Set("Origin", "https://evil.com")
		badOriginResp, err := client.Do(badOriginReq)
		require.NoError(t, err)
		_, _ = io.Copy(io.Discard, badOriginResp.Body)
		_ = badOriginResp.Body.Close()
		assert.Equal(t, http.StatusForbidden, badOriginResp.StatusCode)

		// Allowed origin without token -> 401 + WWW-Authenticate: Bearer.
		noAuthReq, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://"+connectAddr+"/mcp", bytes.NewReader([]byte(`{}`)))
		require.NoError(t, err)
		noAuthReq.Header.Set("Origin", "https://app.example.com")
		noAuthResp, err := client.Do(noAuthReq)
		require.NoError(t, err)
		_, _ = io.Copy(io.Discard, noAuthResp.Body)
		_ = noAuthResp.Body.Close()
		assert.Equal(t, http.StatusUnauthorized, noAuthResp.StatusCode)
		assert.Equal(t, "Bearer", noAuthResp.Header.Get("WWW-Authenticate"))

		// Allowed origin with valid token -> 200 on initialize request.
		initBody := []byte(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test","version":"1.0"}}}`)
		okReq, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "http://"+connectAddr+"/mcp", bytes.NewReader(initBody))
		require.NoError(t, err)
		okReq.Header.Set("Content-Type", "application/json")
		okReq.Header.Set("Accept", "application/json, text/event-stream")
		okReq.Header.Set("Origin", "https://app.example.com")
		okReq.Header.Set("Authorization", "Bearer cli-secret-token")
		okResp, err := client.Do(okReq)
		require.NoError(t, err)
		_, _ = io.Copy(io.Discard, okResp.Body)
		_ = okResp.Body.Close()
		assert.Equal(t, http.StatusOK, okResp.StatusCode)
		assert.Equal(t, "https://app.example.com", okResp.Header.Get("Access-Control-Allow-Origin"))
	})
}
