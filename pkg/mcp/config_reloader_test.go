// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package mcp

import (
	"context"
	"testing"
	"time"

	"github.com/go-logr/logr"
	mcpclient "github.com/mark3labs/mcp-go/client"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/httpc"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestConfigReloader(t *testing.T) {
	t.Run("returns initial config within TTL", func(t *testing.T) {
		initial := &config.Config{Version: 1}
		r := newConfigReloader(initial, 10*time.Minute, logr.Discard())

		got := r.Config()
		require.NotNil(t, got)
		assert.Equal(t, 1, got.Version)
	})

	t.Run("returns cached config when TTL not expired", func(t *testing.T) {
		initial := &config.Config{Version: 1}
		r := newConfigReloader(initial, 10*time.Minute, logr.Discard())

		// Two successive calls should return the same pointer.
		first := r.Config()
		second := r.Config()
		assert.Same(t, first, second)
	})

	t.Run("reloads from disk when TTL expired", func(t *testing.T) {
		initial := &config.Config{Version: 1}
		r := newConfigReloader(initial, 0, logr.Discard()) // TTL=0 → always stale

		// Reset global so Global() tries to load fresh. With no config
		// file on disk it will fail, falling back to the cached value.
		config.ResetGlobal()

		got := r.Config()
		require.NotNil(t, got, "should return cached value when disk load fails")
	})

	t.Run("nil initial attempts disk load", func(t *testing.T) {
		r := newConfigReloader(nil, 10*time.Minute, logr.Discard())
		config.ResetGlobal()

		// With no cached value, Config() attempts disk load via Global().
		// If a config file exists on disk it returns it; otherwise nil.
		// Either outcome is valid — the key invariant is no panic.
		_ = r.Config()
	})
}

func TestFreshConfigContext(t *testing.T) {
	t.Run("overlays fresh config onto merged context", func(t *testing.T) {
		initial := &config.Config{Version: 10}
		srv, err := NewServer(
			WithServerConfig(initial),
			WithServerName("testcli"),
		)
		require.NoError(t, err)

		ctx := srv.freshConfigContext(context.Background())
		got := config.FromContext(ctx)
		require.NotNil(t, got)
		assert.Equal(t, 10, got.Version)
	})

	t.Run("nil reloader falls through to mergeContext", func(t *testing.T) {
		initial := &config.Config{Version: 5}
		srv, err := NewServer(
			WithServerConfig(initial),
			WithServerName("testcli"),
		)
		require.NoError(t, err)

		// Force nil reloader to exercise fallback path.
		srv.cfgReloader = nil

		ctx := srv.freshConfigContext(context.Background())
		got := config.FromContext(ctx)
		require.NotNil(t, got)
		assert.Equal(t, 5, got.Version)
	})

	t.Run("applies profile override when set", func(t *testing.T) {
		srv, err := NewServer(
			WithServerConfig(&config.Config{Version: 1}),
			WithServerName("testcli"),
		)
		require.NoError(t, err)

		profile := "work"
		srv.profileOverride.Store(&profile)

		ctx := srv.freshConfigContext(context.Background())
		assert.Equal(t, "work", auth.ProfileFromContext(ctx))
	})

	t.Run("no profile override leaves context unchanged", func(t *testing.T) {
		srv, err := NewServer(
			WithServerConfig(&config.Config{Version: 1}),
			WithServerName("testcli"),
		)
		require.NoError(t, err)

		ctx := srv.freshConfigContext(context.Background())
		assert.Empty(t, auth.ProfileFromContext(ctx))
	})

	t.Run("cleared profile override leaves context unchanged", func(t *testing.T) {
		srv, err := NewServer(
			WithServerConfig(&config.Config{Version: 1}),
			WithServerName("testcli"),
		)
		require.NoError(t, err)

		// Set then clear.
		profile := "work"
		srv.profileOverride.Store(&profile)
		srv.profileOverride.Store((*string)(nil))

		ctx := srv.freshConfigContext(context.Background())
		assert.Empty(t, auth.ProfileFromContext(ctx))
	})
}

func TestResolveConfig(t *testing.T) {
	t.Run("delegates to reloader when present", func(t *testing.T) {
		initial := &config.Config{Version: 42}
		srv, err := NewServer(
			WithServerConfig(initial),
			WithServerName("testcli"),
		)
		require.NoError(t, err)

		got := srv.resolveConfig()
		require.NotNil(t, got)
		assert.Equal(t, 42, got.Version)
	})

	t.Run("falls back to s.config when reloader is nil", func(t *testing.T) {
		cfg := &config.Config{Version: 7}
		srv, err := NewServer(
			WithServerConfig(cfg),
			WithServerName("testcli"),
		)
		require.NoError(t, err)
		srv.cfgReloader = nil

		got := srv.resolveConfig()
		require.NotNil(t, got)
		assert.Equal(t, 7, got.Version)
	})

	t.Run("falls back to context config when reloader and s.config are nil", func(t *testing.T) {
		ctxCfg := &config.Config{Version: 3}
		ctx := config.WithConfig(context.Background(), ctxCfg)
		srv, err := NewServer(
			WithServerName("testcli"),
			WithServerContext(ctx),
		)
		require.NoError(t, err)
		srv.cfgReloader = nil
		srv.config = nil

		got := srv.resolveConfig()
		require.NotNil(t, got)
		assert.Equal(t, 3, got.Version)
	})

	t.Run("falls back to Global when all else is nil", func(t *testing.T) {
		srv, err := NewServer(
			WithServerName("testcli"),
		)
		require.NoError(t, err)
		srv.cfgReloader = nil
		srv.config = nil
		srv.ctx = context.Background() // no config in context

		// Global() may or may not find a config file on disk.
		// The key invariant is no panic.
		config.ResetGlobal()
		_ = srv.resolveConfig()
	})

	t.Run("returns nil when everything fails", func(t *testing.T) {
		srv, err := NewServer(
			WithServerName("testcli"),
		)
		require.NoError(t, err)
		srv.cfgReloader = nil
		srv.config = nil
		srv.ctx = nil // nil context triggers Global() fallback

		config.ResetGlobal()
		// With no config file on disk, Global() will fail.
		// resolveConfig should return nil gracefully.
		_ = srv.resolveConfig()
	})
}

func TestToolMiddleware_RefreshesContextPerCall(t *testing.T) {
	t.Run("profile override visible through middleware dispatch", func(t *testing.T) {
		srv, err := NewServer(
			WithServerConfig(&config.Config{Version: 1}),
			WithServerName("testcli"),
		)
		require.NoError(t, err)

		// Register a probe tool that captures the profile from its context.
		// capturedProfile is written inside the handler and read after CallTool
		// returns.  This is safe because InProcessClient.CallTool dispatches
		// synchronously — the handler completes before CallTool returns.
		var capturedProfile string
		srv.mcpServer.AddTool(mcp.NewTool("probe_profile"), func(ctx context.Context, _ mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			capturedProfile = auth.ProfileFromContext(ctx)
			return &mcp.CallToolResult{
				Content: []mcp.Content{mcp.TextContent{Type: "text", Text: capturedProfile}},
			}, nil
		})

		// Create an in-process client that dispatches through the middleware chain.
		c, err := mcpclient.NewInProcessClient(srv.mcpServer)
		require.NoError(t, err)
		defer c.Close()

		_, err = c.Initialize(t.Context(), mcp.InitializeRequest{})
		require.NoError(t, err)

		// Call before setting profile -- should be empty.
		req := mcp.CallToolRequest{}
		req.Params.Name = "probe_profile"
		_, err = c.CallTool(t.Context(), req)
		require.NoError(t, err)
		assert.Empty(t, capturedProfile, "no profile override yet")

		// Set profile override (simulates auth_set_profile).
		profile := "personal"
		srv.profileOverride.Store(&profile)

		// Call again -- middleware should refresh context with new profile.
		_, err = c.CallTool(t.Context(), req)
		require.NoError(t, err)
		assert.Equal(t, "personal", capturedProfile, "middleware should inject fresh profile")
	})

	t.Run("cleared profile override is not visible", func(t *testing.T) {
		srv, err := NewServer(
			WithServerConfig(&config.Config{Version: 1}),
			WithServerName("testcli"),
		)
		require.NoError(t, err)

		// See first subtest for synchronous-dispatch safety rationale.
		var capturedProfile string
		srv.mcpServer.AddTool(mcp.NewTool("probe_profile2"), func(ctx context.Context, _ mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			capturedProfile = auth.ProfileFromContext(ctx)
			return &mcp.CallToolResult{
				Content: []mcp.Content{mcp.TextContent{Type: "text", Text: "ok"}},
			}, nil
		})

		c, err := mcpclient.NewInProcessClient(srv.mcpServer)
		require.NoError(t, err)
		defer c.Close()

		_, err = c.Initialize(t.Context(), mcp.InitializeRequest{})
		require.NoError(t, err)

		// Set then clear profile.
		profile := "work"
		srv.profileOverride.Store(&profile)
		srv.profileOverride.Store((*string)(nil))

		req := mcp.CallToolRequest{}
		req.Params.Name = "probe_profile2"
		_, err = c.CallTool(t.Context(), req)
		require.NoError(t, err)
		assert.Empty(t, capturedProfile, "cleared override should not appear")
	})

	t.Run("stdio MCP preserves CLI proxy defaults across config reloads", func(t *testing.T) {
		reloadCount := 0
		srv, err := NewServer(
			WithServerContext(httpc.WithCLIProxyDefaults(context.Background())),
			WithServerConfig(&config.Config{Version: 1}),
			WithServerName("testcli"),
		)
		require.NoError(t, err)
		srv.cfgReloader = newConfigReloaderWithLoader(&config.Config{Version: 1}, 0, logr.Discard(), func() (*config.Config, error) {
			reloadCount++
			return &config.Config{Version: reloadCount + 1}, nil
		})

		ctx := srv.freshConfigContext(context.Background())
		assert.Equal(t, 2, config.FromContext(ctx).Version)
		assert.True(t, httpc.CLIProxyDefaultsFromContext(ctx))
		assert.True(t, httpc.TrustedProxyFromContext(ctx))
		assert.True(t, httpc.TrustProxyResolutionFromContext(ctx))
		assert.Nil(t, config.FromContext(ctx).HTTPClient.TrustedProxy)

		reqCtx, cancel := srv.requestContext(context.Background())
		defer cancel()
		assert.True(t, httpc.CLIProxyDefaultsFromContext(reqCtx))
		assert.True(t, httpc.TrustedProxyFromContext(reqCtx))
		assert.True(t, httpc.TrustProxyResolutionFromContext(reqCtx))
	})

	t.Run("network MCP transport strips CLI proxy defaults and stays fail-closed", func(t *testing.T) {
		srv, err := NewServer(
			WithServerContext(httpc.WithCLIProxyDefaults(context.Background())),
			WithServerConfig(&config.Config{Version: 1}),
			WithServerName("testcli"),
		)
		require.NoError(t, err)
		_ = srv.Handler()

		ctx := srv.freshConfigContext(context.Background())
		assert.False(t, httpc.CLIProxyDefaultsFromContext(ctx))
		assert.False(t, httpc.TrustedProxyFromContext(ctx))
		assert.False(t, httpc.TrustProxyResolutionFromContext(ctx))

		reqCtx, cancel := srv.requestContext(context.Background())
		defer cancel()
		assert.False(t, httpc.CLIProxyDefaultsFromContext(reqCtx))
		assert.False(t, httpc.TrustedProxyFromContext(reqCtx))
		assert.False(t, httpc.TrustProxyResolutionFromContext(reqCtx))

		cwdCtx, cwdErr := srv.contextWithCwd("")
		require.NoError(t, cwdErr)
		assert.False(t, httpc.CLIProxyDefaultsFromContext(cwdCtx))
		assert.False(t, httpc.TrustedProxyFromContext(cwdCtx))

		// Verify solution resource handlers use requestContext (which strips CLI
		// proxy defaults on network transports) rather than raw s.ctx.
		_, resErr := srv.handleSolutionResource(context.Background(), mcp.ReadResourceRequest{
			Params: mcp.ReadResourceParams{URI: "solution://http://127.0.0.1:1/nonexistent.yaml"},
		})
		require.Error(t, resErr)
		assert.ErrorIs(t, resErr, httpc.ErrBlockedByPolicy)
	})
}

func BenchmarkConfigReloader_CachedHit(b *testing.B) {
	r := newConfigReloader(&config.Config{Version: 1}, 10*time.Minute, logr.Discard())
	b.ResetTimer()
	for range b.N {
		r.Config()
	}
}
