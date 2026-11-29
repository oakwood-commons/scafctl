// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"

	"github.com/go-logr/logr"
	"github.com/oakwood-commons/scafctl-plugin-sdk/plugin/proto"
	"github.com/oakwood-commons/scafctl/pkg/auth"
	authofficial "github.com/oakwood-commons/scafctl/pkg/auth/official"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/logger"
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

func TestBuildMCPPluginPool(t *testing.T) {
	t.Run("nil config enables official registry", func(t *testing.T) {
		reg := provider.NewRegistry()
		lgr := logr.Discard()
		pool, ctx := buildMCPPluginPool(context.Background(), nil, reg, &lgr)
		defer pool.Shutdown()

		// Official registry should be injected into context
		officialReg := official.RegistryFromContext(ctx)
		assert.NotNil(t, officialReg, "official registry should be in context")
	})

	t.Run("DisableOfficialProviders skips official registry", func(t *testing.T) {
		t.Setenv("XDG_DATA_HOME", t.TempDir())
		t.Setenv("XDG_CACHE_HOME", t.TempDir())

		reg := provider.NewRegistry()
		lgr := logr.Discard()
		cfg := &config.Config{
			Settings: config.Settings{DisableOfficialProviders: true},
		}
		pool, ctx := buildMCPPluginPool(context.Background(), cfg, reg, &lgr)
		defer pool.Shutdown()

		// Official registry should NOT be in context, while plugin fetcher stays wired
		// so third-party and local plugin providers still load on demand.
		officialReg := official.RegistryFromContext(ctx)
		assert.Nil(t, officialReg, "official registry should not be in context when disabled")
		assert.True(t, pool.HasFetcher(), "plugin fetcher should remain wired when official providers are disabled")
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
		lgr := logr.Discard()
		pool, poolCtx := buildMCPPluginPool(baseCtx, cfg, reg, &lgr)
		defer pool.Shutdown()

		assert.Nil(t, official.RegistryFromContext(poolCtx))
		assert.True(t, pool.HasFetcher())
		assert.Equal(t, settings.PluginCacheDirFor("mycli"), pool.CacheDir())
	})

	t.Run("enabled config creates official registry", func(t *testing.T) {
		reg := provider.NewRegistry()
		lgr := logr.Discard()
		cfg := &config.Config{
			Settings: config.Settings{DisableOfficialProviders: false},
		}
		pool, ctx := buildMCPPluginPool(context.Background(), cfg, reg, &lgr)
		defer pool.Shutdown()

		officialReg := official.RegistryFromContext(ctx)
		assert.NotNil(t, officialReg, "official registry should be in context")
	})

	t.Run("pool does not sanitize env for MCP interactive sessions", func(t *testing.T) {
		reg := provider.NewRegistry()
		lgr := logr.Discard()
		pool, _ := buildMCPPluginPool(context.Background(), nil, reg, &lgr)
		defer pool.Shutdown()

		// MCP pools should not sanitize env so host credentials are available
		assert.False(t, pool.SanitizeEnv(), "MCP pool should not sanitize env")
	})

	t.Run("wires host-static metadata base config with mcp entrypoint", func(t *testing.T) {
		reg := provider.NewRegistry()
		lgr := logr.Discard()
		pool, _ := buildMCPPluginPool(context.Background(), nil, reg, &lgr)
		defer pool.Shutdown()

		base := pool.BaseProviderConfig()
		raw, ok := base.Settings["metadata"]
		require.True(t, ok, "base config should carry host metadata settings")

		var meta map[string]any
		require.NoError(t, json.Unmarshal(raw, &meta))
		assert.Equal(t, prepare.EntrypointMCP, meta["entrypoint"])
		assert.Contains(t, meta, "buildVersion")
	})

	t.Run("wires auth client opts when auth registry in context", func(t *testing.T) {
		reg := provider.NewRegistry()
		lgr := logr.Discard()
		authReg := auth.NewRegistry()
		ctx := auth.WithRegistry(context.Background(), authReg)

		pool, resultCtx := buildMCPPluginPool(ctx, nil, reg, &lgr)
		defer pool.Shutdown()

		// Auth opts should be wired into the pool via WithClientOptions
		opts := plugin.AuthClientOptsFromContext(resultCtx)
		assert.NotNil(t, opts, "auth client opts should be available from context")
		assert.False(t, pool.SanitizeEnv())
		// Verify client opts were actually wired into the pool configuration
		assert.Greater(t, pool.ClientOptsLen(), 0, "pool should have client opts configured from auth registry")
	})

	t.Run("no auth client opts when no auth registry", func(t *testing.T) {
		reg := provider.NewRegistry()
		lgr := logr.Discard()
		pool, resultCtx := buildMCPPluginPool(context.Background(), nil, reg, &lgr)
		defer pool.Shutdown()

		opts := plugin.AuthClientOptsFromContext(resultCtx)
		assert.Nil(t, opts, "no auth client opts when no auth registry")
		assert.Equal(t, 0, pool.ClientOptsLen(), "pool should have no client opts without auth registry")
	})

	t.Run("wires gRPC max message size from config", func(t *testing.T) {
		reg := provider.NewRegistry()
		lgr := logr.Discard()
		cfg := &config.Config{
			Plugins: config.PluginsConfig{
				GRPCMaxMessageSize: 128 * 1024 * 1024, // 128 MB
			},
		}
		pool, _ := buildMCPPluginPool(context.Background(), cfg, reg, &lgr)
		defer pool.Shutdown()

		// Exactly one client option should be added for the gRPC max message size.
		assert.Equal(t, 1, pool.ClientOptsLen(), "pool should have exactly one client opt for gRPC max message size")
	})

	t.Run("zero GRPCMaxMessageSize is noop", func(t *testing.T) {
		reg := provider.NewRegistry()
		lgr := logr.Discard()
		cfg := &config.Config{} // GRPCMaxMessageSize defaults to 0
		pool, _ := buildMCPPluginPool(context.Background(), cfg, reg, &lgr)
		defer pool.Shutdown()

		// No extra client opts should be added when size is zero.
		assert.Equal(t, 0, pool.ClientOptsLen(), "zero GRPCMaxMessageSize should not add a client opt")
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
			{Name: "custom-prov", CatalogRef: "custom-prov", DefaultVersion: "latest", Capabilities: []string{"from"}},
		})
		ctxWithProv := official.WithRegistry(context.Background(), customProvReg)
		pool, resultCtx := buildMCPPluginPool(ctxWithProv, nil, reg, &lgr)
		defer pool.Shutdown()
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
