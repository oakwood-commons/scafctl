// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/go-logr/logr"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin"
	"github.com/oakwood-commons/scafctl/pkg/provider/official"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHandleListProviders(t *testing.T) {
	t.Run("returns all providers", func(t *testing.T) {
		reg, err := builtin.DefaultRegistry(context.Background())
		require.NoError(t, err)
		srv, err := NewServer(
			WithServerRegistry(reg),
			WithServerVersion("test"),
		)
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "list_providers"
		request.Params.Arguments = map[string]any{}

		result, err := srv.handleListProviders(context.Background(), request)
		require.NoError(t, err)
		assert.False(t, result.IsError)
		require.NotEmpty(t, result.Content)

		// Verify the response is valid JSON with providers
		text := result.Content[0].(mcp.TextContent).Text
		var envelope struct {
			Items []providerItem `json:"providers"`
		}
		require.NoError(t, json.Unmarshal([]byte(text), &envelope))
		items := envelope.Items
		assert.NotEmpty(t, items, "expected at least one provider")

		// Verify required fields are populated
		for _, item := range items {
			assert.NotEmpty(t, item.Name, "provider name should not be empty")
			// Official providers may not expose capabilities metadata
			if item.Source != "official" {
				assert.NotEmpty(t, item.Capabilities, "builtin provider should have capabilities")
			}
		}
	})

	t.Run("filters by capability", func(t *testing.T) {
		reg, err := builtin.DefaultRegistry(context.Background())
		require.NoError(t, err)
		srv, err := NewServer(
			WithServerRegistry(reg),
			WithServerVersion("test"),
		)
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "list_providers"
		request.Params.Arguments = map[string]any{
			"capability": "from",
		}

		result, err := srv.handleListProviders(context.Background(), request)
		require.NoError(t, err)
		assert.False(t, result.IsError)

		text := result.Content[0].(mcp.TextContent).Text
		var envelope struct {
			Items []providerItem `json:"providers"`
		}
		require.NoError(t, json.Unmarshal([]byte(text), &envelope))
		items := envelope.Items

		// Each returned provider should have the "from" capability
		for _, item := range items {
			assert.Contains(t, item.Capabilities, "from",
				"provider %q should have 'from' capability", item.Name)
		}
	})

	t.Run("filters by category", func(t *testing.T) {
		reg, err := builtin.DefaultRegistry(context.Background())
		require.NoError(t, err)
		srv, err := NewServer(
			WithServerRegistry(reg),
			WithServerVersion("test"),
		)
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "list_providers"
		request.Params.Arguments = map[string]any{
			"category": "filesystem",
		}

		result, err := srv.handleListProviders(context.Background(), request)
		require.NoError(t, err)
		assert.False(t, result.IsError)

		text := result.Content[0].(mcp.TextContent).Text
		var envelope struct {
			Items []providerItem `json:"providers"`
		}
		require.NoError(t, json.Unmarshal([]byte(text), &envelope))
		items := envelope.Items
		assert.NotEmpty(t, items, "expected at least one filesystem provider")

		for _, item := range items {
			assert.Equal(t, "filesystem", item.Category,
				"provider %q should have 'filesystem' category", item.Name)
		}
	})

	t.Run("no matches for nonexistent category", func(t *testing.T) {
		reg, err := builtin.DefaultRegistry(context.Background())
		require.NoError(t, err)
		srv, err := NewServer(
			WithServerRegistry(reg),
			WithServerVersion("test"),
		)
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "list_providers"
		request.Params.Arguments = map[string]any{
			"category": "nonexistent-category-xyz",
		}

		result, err := srv.handleListProviders(context.Background(), request)
		require.NoError(t, err)
		assert.False(t, result.IsError)

		text := result.Content[0].(mcp.TextContent).Text
		var envelope struct {
			Items []providerItem `json:"providers"`
		}
		require.NoError(t, json.Unmarshal([]byte(text), &envelope))
		items := envelope.Items
		assert.Empty(t, items, "expected no providers for nonexistent category")
	})

	t.Run("returns error when registry nil", func(t *testing.T) {
		srv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)
		srv.registry = nil

		request := mcp.CallToolRequest{}
		request.Params.Name = "list_providers"
		request.Params.Arguments = map[string]any{}

		result, err := srv.handleListProviders(context.Background(), request)
		require.NoError(t, err)
		assert.True(t, result.IsError)
	})

	t.Run("includes official providers from context", func(t *testing.T) {
		reg, err := builtin.DefaultRegistry(context.Background())
		require.NoError(t, err)

		officialReg := official.NewRegistryFrom([]official.Provider{
			{Name: "exec", CatalogRef: "exec", DefaultVersion: "latest"},
			{Name: "git", CatalogRef: "git", DefaultVersion: "latest"},
		})
		ctx := official.WithRegistry(context.Background(), officialReg)

		srv, err := NewServer(
			WithServerRegistry(reg),
			WithServerVersion("test"),
			WithServerContext(ctx),
		)
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "list_providers"
		request.Params.Arguments = map[string]any{}

		result, err := srv.handleListProviders(context.Background(), request)
		require.NoError(t, err)
		assert.False(t, result.IsError)

		text := result.Content[0].(mcp.TextContent).Text
		var envelope struct {
			Items []providerItem `json:"providers"`
		}
		require.NoError(t, json.Unmarshal([]byte(text), &envelope))
		items := envelope.Items

		// Should have built-ins plus official providers
		foundExec := false
		foundGit := false
		for _, item := range items {
			if item.Name == "exec" && item.Source == "official" {
				foundExec = true
			}
			if item.Name == "git" && item.Source == "official" {
				foundGit = true
			}
		}
		assert.True(t, foundExec, "expected official 'exec' provider in output")
		assert.True(t, foundGit, "expected official 'git' provider in output")
	})
}

func TestHandleGetProviderSchema(t *testing.T) {
	t.Run("returns provider descriptor", func(t *testing.T) {
		reg, err := builtin.DefaultRegistry(context.Background())
		require.NoError(t, err)
		srv, err := NewServer(
			WithServerRegistry(reg),
			WithServerVersion("test"),
		)
		require.NoError(t, err)

		// Use a known provider name — "cel" is always available
		request := mcp.CallToolRequest{}
		request.Params.Name = "get_provider_schema"
		request.Params.Arguments = map[string]any{
			"name": "cel",
		}

		result, err := srv.handleGetProviderSchema(context.Background(), request)
		require.NoError(t, err)
		assert.False(t, result.IsError)

		text := result.Content[0].(mcp.TextContent).Text
		var desc map[string]any
		require.NoError(t, json.Unmarshal([]byte(text), &desc))
		assert.Equal(t, "cel", desc["name"])
	})

	t.Run("returns error for unknown provider", func(t *testing.T) {
		reg, err := builtin.DefaultRegistry(context.Background())
		require.NoError(t, err)
		srv, err := NewServer(
			WithServerRegistry(reg),
			WithServerVersion("test"),
		)
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "get_provider_schema"
		request.Params.Arguments = map[string]any{
			"name": "nonexistent-provider",
		}

		result, err := srv.handleGetProviderSchema(context.Background(), request)
		require.NoError(t, err)
		assert.True(t, result.IsError)

		text := result.Content[0].(mcp.TextContent).Text
		assert.Contains(t, text, "not found")
	})

	t.Run("returns error when name missing", func(t *testing.T) {
		srv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "get_provider_schema"
		request.Params.Arguments = map[string]any{}

		result, err := srv.handleGetProviderSchema(context.Background(), request)
		require.NoError(t, err)
		assert.True(t, result.IsError)
	})

	t.Run("falls back to official registry for unknown builtin", func(t *testing.T) {
		reg, err := builtin.DefaultRegistry(context.Background())
		require.NoError(t, err)

		officialReg := official.NewRegistryFrom([]official.Provider{
			{Name: "exec", CatalogRef: "exec", DefaultVersion: "latest"},
		})
		ctx := official.WithRegistry(context.Background(), officialReg)

		srv, err := NewServer(
			WithServerRegistry(reg),
			WithServerVersion("test"),
			WithServerContext(ctx),
		)
		require.NoError(t, err)

		// Use an empty temp dir for the descriptor cache so no prior cached
		// entries interfere with the official registry fallback path.
		srv.descriptorCache = plugin.NewDescriptorCache(t.TempDir(), 24*time.Hour)

		request := mcp.CallToolRequest{}
		request.Params.Name = "get_provider_schema"
		request.Params.Arguments = map[string]any{
			"name": "exec",
		}

		result, err := srv.handleGetProviderSchema(context.Background(), request)
		require.NoError(t, err)
		assert.False(t, result.IsError)

		text := result.Content[0].(mcp.TextContent).Text
		var desc map[string]any
		require.NoError(t, json.Unmarshal([]byte(text), &desc))
		assert.Equal(t, "exec", desc["name"])
		assert.Equal(t, "official", desc["source"])
	})
}

func TestHandleRunProvider(t *testing.T) {
	t.Run("executes cel provider", func(t *testing.T) {
		reg, err := builtin.DefaultRegistry(context.Background())
		require.NoError(t, err)
		srv, err := NewServer(
			WithServerRegistry(reg),
			WithServerVersion("test"),
		)
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "run_provider"
		request.Params.Arguments = map[string]any{
			"provider": "cel",
			"inputs":   map[string]any{"expression": "'hello world'"},
		}

		result, err := srv.handleRunProvider(context.Background(), request)
		require.NoError(t, err)
		assert.False(t, result.IsError)

		text := result.Content[0].(mcp.TextContent).Text
		var output map[string]any
		require.NoError(t, json.Unmarshal([]byte(text), &output))
		assert.Equal(t, "cel", output["provider"])
		assert.Equal(t, "transform", output["capability"])
		assert.NotNil(t, output["data"])
	})

	t.Run("returns error for unknown provider", func(t *testing.T) {
		reg, err := builtin.DefaultRegistry(context.Background())
		require.NoError(t, err)
		srv, err := NewServer(
			WithServerRegistry(reg),
			WithServerVersion("test"),
		)
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "run_provider"
		request.Params.Arguments = map[string]any{
			"provider": "nonexistent-provider",
			"inputs":   map[string]any{},
		}

		result, err := srv.handleRunProvider(context.Background(), request)
		require.NoError(t, err)
		assert.True(t, result.IsError)

		text := result.Content[0].(mcp.TextContent).Text
		assert.Contains(t, text, "plugin pool not configured")
	})

	t.Run("returns error when provider name missing", func(t *testing.T) {
		srv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "run_provider"
		request.Params.Arguments = map[string]any{}

		result, err := srv.handleRunProvider(context.Background(), request)
		require.NoError(t, err)
		assert.True(t, result.IsError)

		text := result.Content[0].(mcp.TextContent).Text
		assert.Contains(t, text, "INVALID_INPUT")
	})

	t.Run("rejects invalid profile", func(t *testing.T) {
		reg, err := builtin.DefaultRegistry(context.Background())
		require.NoError(t, err)
		srv, err := NewServer(
			WithServerRegistry(reg),
			WithServerVersion("test"),
		)
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "run_provider"
		request.Params.Arguments = map[string]any{
			"provider": "static",
			"inputs":   map[string]any{"value": "hello"},
			"profile":  "has spaces",
		}

		result, err := srv.handleRunProvider(context.Background(), request)
		require.NoError(t, err)
		assert.True(t, result.IsError)

		text := result.Content[0].(mcp.TextContent).Text
		assert.Contains(t, text, "INVALID_INPUT")
	})

	t.Run("accepts valid profile", func(t *testing.T) {
		reg, err := builtin.DefaultRegistry(context.Background())
		require.NoError(t, err)
		srv, err := NewServer(
			WithServerRegistry(reg),
			WithServerVersion("test"),
		)
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "run_provider"
		request.Params.Arguments = map[string]any{
			"provider": "static",
			"inputs":   map[string]any{"value": "hello"},
			"profile":  "work",
		}

		result, err := srv.handleRunProvider(context.Background(), request)
		require.NoError(t, err)
		assert.False(t, result.IsError)
	})

	t.Run("profile=default marks profile resolved and overrides activeProfile and auth_set_profile", func(t *testing.T) {
		var capturedProfile string
		var capturedResolved bool
		probeProv := &profileProbeProvider{
			desc: &provider.Descriptor{
				Name:        "profile-probe",
				APIVersion:  "scafctl.io/v1",
				Version:     semver.MustParse("1.0.0"),
				Description: "Probes auth profile resolution in context",
				Capabilities: []provider.Capability{
					provider.CapabilityFrom,
				},
				Schema: &jsonschema.Schema{Type: "object"},
				OutputSchemas: map[provider.Capability]*jsonschema.Schema{
					provider.CapabilityFrom: {Type: "object"},
				},
			},
			execFn: func(ctx context.Context, _ any) (*provider.Output, error) {
				capturedProfile = auth.ResolveActiveProfile(ctx, "entra")
				capturedResolved = auth.IsProfileResolved(ctx)
				return &provider.Output{Data: map[string]any{"profile": capturedProfile}}, nil
			},
		}
		reg := provider.NewRegistry()
		require.NoError(t, reg.Register(probeProv))

		appCfg := &config.Config{
			Auth: config.GlobalAuthConfig{
				Entra: &config.EntraAuthConfig{ActiveProfile: "work"},
			},
		}
		baseCtx := config.WithConfig(context.Background(), appCfg)
		srv, err := NewServer(
			WithServerRegistry(reg),
			WithServerContext(baseCtx),
			WithServerVersion("test"),
		)
		require.NoError(t, err)
		srv.cfgReloader = nil
		override := "work"
		srv.profileOverride.Store(&override)

		request := mcp.CallToolRequest{}
		request.Params.Name = "run_provider"
		request.Params.Arguments = map[string]any{
			"provider": "profile-probe",
			"inputs":   map[string]any{},
			"profile":  "default",
		}

		result, err := srv.handleRunProvider(srv.freshConfigContext(baseCtx), request)
		require.NoError(t, err)
		assert.False(t, result.IsError)
		assert.Empty(t, capturedProfile, "profile=default must resolve to empty built-in profile")
		assert.True(t, capturedResolved, "profile=default must mark context profile-resolved")
	})

	t.Run("returns error when registry nil", func(t *testing.T) {
		srv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)
		srv.registry = nil

		request := mcp.CallToolRequest{}
		request.Params.Name = "run_provider"
		request.Params.Arguments = map[string]any{
			"provider": "cel",
			"inputs":   map[string]any{},
		}

		result, err := srv.handleRunProvider(context.Background(), request)
		require.NoError(t, err)
		assert.True(t, result.IsError)

		text := result.Content[0].(mcp.TextContent).Text
		assert.Contains(t, text, "CONFIG_ERROR")
	})

	t.Run("with explicit capability", func(t *testing.T) {
		reg, err := builtin.DefaultRegistry(context.Background())
		require.NoError(t, err)
		srv, err := NewServer(
			WithServerRegistry(reg),
			WithServerVersion("test"),
		)
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "run_provider"
		request.Params.Arguments = map[string]any{
			"provider":   "cel",
			"inputs":     map[string]any{"expression": "'test'"},
			"capability": "transform",
		}

		result, err := srv.handleRunProvider(context.Background(), request)
		require.NoError(t, err)
		assert.False(t, result.IsError)

		text := result.Content[0].(mcp.TextContent).Text
		var output map[string]any
		require.NoError(t, json.Unmarshal([]byte(text), &output))
		assert.Equal(t, "transform", output["capability"])
	})

	t.Run("with unsupported capability", func(t *testing.T) {
		reg, err := builtin.DefaultRegistry(context.Background())
		require.NoError(t, err)
		srv, err := NewServer(
			WithServerRegistry(reg),
			WithServerVersion("test"),
		)
		require.NoError(t, err)

		// cel provider only supports "transform" and "action", so "from" is unsupported
		request := mcp.CallToolRequest{}
		request.Params.Name = "run_provider"
		request.Params.Arguments = map[string]any{
			"provider":   "cel",
			"inputs":     map[string]any{"expression": "'test'"},
			"capability": "from",
		}

		result, err := srv.handleRunProvider(context.Background(), request)
		require.NoError(t, err)
		assert.True(t, result.IsError)

		text := result.Content[0].(mcp.TextContent).Text
		assert.Contains(t, text, "EXECUTION_FAILED")
	})

	t.Run("with dry run", func(t *testing.T) {
		reg, err := builtin.DefaultRegistry(context.Background())
		require.NoError(t, err)
		srv, err := NewServer(
			WithServerRegistry(reg),
			WithServerVersion("test"),
		)
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "run_provider"
		request.Params.Arguments = map[string]any{
			"provider": "cel",
			"inputs":   map[string]any{"expression": "'test'"},
			"dry_run":  true,
		}

		result, err := srv.handleRunProvider(context.Background(), request)
		require.NoError(t, err)
		assert.False(t, result.IsError)

		text := result.Content[0].(mcp.TextContent).Text
		var output map[string]any
		require.NoError(t, json.Unmarshal([]byte(text), &output))
		assert.Equal(t, true, output["dryRun"])
	})

	t.Run("handles nil inputs gracefully", func(t *testing.T) {
		reg, err := builtin.DefaultRegistry(context.Background())
		require.NoError(t, err)
		srv, err := NewServer(
			WithServerRegistry(reg),
			WithServerVersion("test"),
		)
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "run_provider"
		request.Params.Arguments = map[string]any{
			"provider": "cel",
			"inputs":   map[string]any{"expression": "'default'"},
		}

		result, err := srv.handleRunProvider(context.Background(), request)
		require.NoError(t, err)
		assert.False(t, result.IsError)
	})

	t.Run("returns error when inputs is not an object", func(t *testing.T) {
		reg, err := builtin.DefaultRegistry(context.Background())
		require.NoError(t, err)
		srv, err := NewServer(
			WithServerRegistry(reg),
			WithServerVersion("test"),
		)
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "run_provider"
		request.Params.Arguments = map[string]any{
			"provider": "cel",
			"inputs":   "not-an-object",
		}

		result, err := srv.handleRunProvider(context.Background(), request)
		require.NoError(t, err)
		assert.True(t, result.IsError)

		text := result.Content[0].(mcp.TextContent).Text
		assert.Contains(t, text, "INVALID_INPUT")
	})

	t.Run("executes message provider", func(t *testing.T) {
		reg, err := builtin.DefaultRegistry(context.Background())
		require.NoError(t, err)
		srv, err := NewServer(
			WithServerRegistry(reg),
			WithServerVersion("test"),
		)
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "run_provider"
		request.Params.Arguments = map[string]any{
			"provider":   "message",
			"inputs":     map[string]any{"message": "mcp-test-value"},
			"capability": "action",
		}

		result, err := srv.handleRunProvider(context.Background(), request)
		require.NoError(t, err)
		assert.False(t, result.IsError)

		text := result.Content[0].(mcp.TextContent).Text
		var output map[string]any
		require.NoError(t, json.Unmarshal([]byte(text), &output))
		assert.Equal(t, "message", output["provider"])
	})

	t.Run("applies CEL expression to result", func(t *testing.T) {
		reg, err := builtin.DefaultRegistry(context.Background())
		require.NoError(t, err)
		srv, err := NewServer(
			WithServerRegistry(reg),
			WithServerVersion("test"),
		)
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "run_provider"
		request.Params.Arguments = map[string]any{
			"provider":   "cel",
			"inputs":     map[string]any{"expression": "'hello world'"},
			"expression": "_.data",
		}

		result, err := srv.handleRunProvider(context.Background(), request)
		require.NoError(t, err)
		assert.False(t, result.IsError)

		text := result.Content[0].(mcp.TextContent).Text
		// The CEL expression '_.data' extracts just the data field
		assert.Contains(t, text, "hello world")
		// Should NOT contain the wrapper fields like "provider", "capability"
		assert.NotContains(t, text, "\"provider\"")
	})

	t.Run("returns error for invalid CEL expression", func(t *testing.T) {
		reg, err := builtin.DefaultRegistry(context.Background())
		require.NoError(t, err)
		srv, err := NewServer(
			WithServerRegistry(reg),
			WithServerVersion("test"),
		)
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "run_provider"
		request.Params.Arguments = map[string]any{
			"provider":   "cel",
			"inputs":     map[string]any{"expression": "'hello'"},
			"expression": "_.nonexistent.deep.field",
		}

		result, err := srv.handleRunProvider(context.Background(), request)
		require.NoError(t, err)
		assert.True(t, result.IsError)

		text := result.Content[0].(mcp.TextContent).Text
		assert.Contains(t, text, "CEL expression evaluation failed")
	})

	t.Run("no expression returns full result", func(t *testing.T) {
		reg, err := builtin.DefaultRegistry(context.Background())
		require.NoError(t, err)
		srv, err := NewServer(
			WithServerRegistry(reg),
			WithServerVersion("test"),
		)
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "run_provider"
		request.Params.Arguments = map[string]any{
			"provider": "cel",
			"inputs":   map[string]any{"expression": "'hello world'"},
		}

		result, err := srv.handleRunProvider(context.Background(), request)
		require.NoError(t, err)
		assert.False(t, result.IsError)

		text := result.Content[0].(mcp.TextContent).Text
		var output map[string]any
		require.NoError(t, json.Unmarshal([]byte(text), &output))
		// Full result includes wrapper fields
		assert.Equal(t, "cel", output["provider"])
		assert.Equal(t, "transform", output["capability"])
	})
}

func TestEnsureProvider(t *testing.T) {
	t.Run("returns error when pool is nil", func(t *testing.T) {
		srv, err := NewServer(
			WithServerVersion("test"),
		)
		require.NoError(t, err)

		release, err := srv.ensureProvider(context.Background(), "exec")
		assert.Error(t, err)
		assert.Nil(t, release)
		assert.Contains(t, err.Error(), "plugin pool not configured")
	})

	t.Run("returns error when official registry auto-injected but no fetcher", func(t *testing.T) {
		// The official registry is always auto-injected; known providers
		// proceed to the pool load stage which fails without a fetcher.
		reg := provider.NewRegistry()
		pool := plugin.NewPool(context.Background(), nil, reg, logr.Discard(), plugin.WithIdleTimeout(0))
		defer pool.Shutdown()

		srv, err := NewServer(
			WithServerVersion("test"),
			WithServerRegistry(reg),
			WithServerPluginPool(pool),
		)
		require.NoError(t, err)

		release, err := srv.ensureProvider(context.Background(), "exec")
		assert.Error(t, err)
		assert.Nil(t, release)
		assert.Contains(t, err.Error(), "loading plugin")
	})

	t.Run("returns error for unknown provider", func(t *testing.T) {
		reg := provider.NewRegistry()
		officialReg := official.NewRegistry()
		pool := plugin.NewPool(context.Background(), nil, reg, logr.Discard(), plugin.WithIdleTimeout(0))
		defer pool.Shutdown()

		ctx := official.WithRegistry(context.Background(), officialReg)
		srv, err := NewServer(
			WithServerVersion("test"),
			WithServerRegistry(reg),
			WithServerPluginPool(pool),
			WithServerContext(ctx),
		)
		require.NoError(t, err)

		release, err := srv.ensureProvider(context.Background(), "nonexistent-provider")
		assert.Error(t, err)
		assert.Nil(t, release)
		assert.Contains(t, err.Error(), "not a known official provider")
	})

	t.Run("returns error when pool has no fetcher", func(t *testing.T) {
		reg := provider.NewRegistry()
		officialReg := official.NewRegistry()
		pool := plugin.NewPool(context.Background(), nil, reg, logr.Discard(), plugin.WithIdleTimeout(0))
		defer pool.Shutdown()

		ctx := official.WithRegistry(context.Background(), officialReg)
		srv, err := NewServer(
			WithServerVersion("test"),
			WithServerRegistry(reg),
			WithServerPluginPool(pool),
			WithServerContext(ctx),
		)
		require.NoError(t, err)

		release, err := srv.ensureProvider(context.Background(), "exec")
		assert.Error(t, err)
		assert.Nil(t, release)
		assert.Contains(t, err.Error(), "loading plugin")
	})
}

func TestHandleRunProvider_AutoResolve_NoPool(t *testing.T) {
	// Without a plugin pool, unknown providers should return LOAD_FAILED.
	reg, err := builtin.DefaultRegistry(context.Background())
	require.NoError(t, err)
	srv, err := NewServer(
		WithServerRegistry(reg),
		WithServerVersion("test"),
	)
	require.NoError(t, err)

	request := mcp.CallToolRequest{}
	request.Params.Name = "run_provider"
	request.Params.Arguments = map[string]any{
		"provider": "nonexistent",
		"inputs":   map[string]any{},
	}

	result, err := srv.handleRunProvider(context.Background(), request)
	require.NoError(t, err)
	assert.True(t, result.IsError)
	text := result.Content[0].(mcp.TextContent).Text
	assert.Contains(t, text, "LOAD_FAILED")
	assert.Contains(t, text, "plugin pool not configured")
}

func TestHandleGetProviderSchema_AutoResolve_NoPool(t *testing.T) {
	// When no pool is configured, unknown providers should still return NOT_FOUND
	reg, err := builtin.DefaultRegistry(context.Background())
	require.NoError(t, err)
	srv, err := NewServer(
		WithServerRegistry(reg),
		WithServerVersion("test"),
	)
	require.NoError(t, err)

	request := mcp.CallToolRequest{}
	request.Params.Name = "get_provider_schema"
	request.Params.Arguments = map[string]any{
		"name": "nonexistent",
	}

	result, err := srv.handleGetProviderSchema(context.Background(), request)
	require.NoError(t, err)
	assert.True(t, result.IsError)
	text := result.Content[0].(mcp.TextContent).Text
	assert.Contains(t, text, "NOT_FOUND")
}

func TestHandleGetProviderOutputShape_AutoResolve_NoPool(t *testing.T) {
	// When no pool is configured, unknown providers should still return NOT_FOUND
	reg, err := builtin.DefaultRegistry(context.Background())
	require.NoError(t, err)
	srv, err := NewServer(
		WithServerRegistry(reg),
		WithServerVersion("test"),
	)
	require.NoError(t, err)

	request := mcp.CallToolRequest{}
	request.Params.Name = "get_provider_output_shape"
	request.Params.Arguments = map[string]any{
		"name": "nonexistent",
	}

	result, err := srv.handleGetProviderOutputShape(context.Background(), request)
	require.NoError(t, err)
	assert.True(t, result.IsError)
	text := result.Content[0].(mcp.TextContent).Text
	assert.Contains(t, text, "NOT_FOUND")
}

func TestHandleGetProviderOutputShape_AllCapabilities(t *testing.T) {
	reg, err := builtin.DefaultRegistry(context.Background())
	require.NoError(t, err)
	srv, err := NewServer(
		WithServerRegistry(reg),
		WithServerVersion("test"),
	)
	require.NoError(t, err)

	request := mcp.CallToolRequest{}
	request.Params.Name = "get_provider_output_shape"
	request.Params.Arguments = map[string]any{
		"name": "cel",
	}

	result, err := srv.handleGetProviderOutputShape(context.Background(), request)
	require.NoError(t, err)
	assert.False(t, result.IsError)

	text := result.Content[0].(mcp.TextContent).Text
	var output map[string]any
	require.NoError(t, json.Unmarshal([]byte(text), &output))
	assert.Equal(t, "cel", output["provider"])
	assert.NotNil(t, output["outputSchemas"], "expected outputSchemas for all capabilities")
}

func TestHandleGetProviderOutputShape_SingleCapability(t *testing.T) {
	reg, err := builtin.DefaultRegistry(context.Background())
	require.NoError(t, err)
	srv, err := NewServer(
		WithServerRegistry(reg),
		WithServerVersion("test"),
	)
	require.NoError(t, err)

	request := mcp.CallToolRequest{}
	request.Params.Name = "get_provider_output_shape"
	request.Params.Arguments = map[string]any{
		"name":       "cel",
		"capability": "transform",
	}

	result, err := srv.handleGetProviderOutputShape(context.Background(), request)
	require.NoError(t, err)
	assert.False(t, result.IsError)

	text := result.Content[0].(mcp.TextContent).Text
	var output map[string]any
	require.NoError(t, json.Unmarshal([]byte(text), &output))
	assert.Equal(t, "cel", output["provider"])
	assert.Equal(t, "transform", output["capability"])
	assert.NotNil(t, output["outputSchema"])
}

func TestHandleGetProviderOutputShape_InvalidCapability(t *testing.T) {
	reg, err := builtin.DefaultRegistry(context.Background())
	require.NoError(t, err)
	srv, err := NewServer(
		WithServerRegistry(reg),
		WithServerVersion("test"),
	)
	require.NoError(t, err)

	request := mcp.CallToolRequest{}
	request.Params.Name = "get_provider_output_shape"
	request.Params.Arguments = map[string]any{
		"name":       "cel",
		"capability": "authentication",
	}

	result, err := srv.handleGetProviderOutputShape(context.Background(), request)
	require.NoError(t, err)
	assert.True(t, result.IsError)
	text := result.Content[0].(mcp.TextContent).Text
	assert.Contains(t, text, "NOT_FOUND")
}

func TestHandleGetProviderOutputShape_MissingName(t *testing.T) {
	reg, err := builtin.DefaultRegistry(context.Background())
	require.NoError(t, err)
	srv, err := NewServer(
		WithServerRegistry(reg),
		WithServerVersion("test"),
	)
	require.NoError(t, err)

	request := mcp.CallToolRequest{}
	request.Params.Name = "get_provider_output_shape"
	request.Params.Arguments = map[string]any{}

	result, err := srv.handleGetProviderOutputShape(context.Background(), request)
	require.NoError(t, err)
	assert.True(t, result.IsError)
	text := result.Content[0].(mcp.TextContent).Text
	assert.Contains(t, text, "INVALID_INPUT")
}

func TestHandleRunProvider_AutoResolve_PoolError(t *testing.T) {
	// When pool exists with official registry but EnsureAndAcquire fails (no fetcher),
	// handleRunProvider should return LOAD_FAILED with the pool error.
	reg := provider.NewRegistry()
	officialReg := official.NewRegistry()
	ctx := official.WithRegistry(context.Background(), officialReg)
	pool := plugin.NewPool(context.Background(), nil, reg, logr.Discard(), plugin.WithIdleTimeout(0))
	defer pool.Shutdown()

	srv, err := NewServer(
		WithServerRegistry(reg),
		WithServerVersion("test"),
		WithServerContext(ctx),
		WithServerPluginPool(pool),
	)
	require.NoError(t, err)

	request := mcp.CallToolRequest{}
	request.Params.Name = "run_provider"
	request.Params.Arguments = map[string]any{
		"provider": "exec",
		"inputs":   map[string]any{},
	}

	result, err := srv.handleRunProvider(context.Background(), request)
	require.NoError(t, err)
	assert.True(t, result.IsError)
	text := result.Content[0].(mcp.TextContent).Text
	assert.Contains(t, text, "LOAD_FAILED")
	assert.Contains(t, text, "exec")
}

func TestHandleRunProvider_AutoResolve_RegistryMiss(t *testing.T) {
	// When auto-resolve succeeds (adopted entry) but provider is still not in
	// the registry, handleRunProvider should fall through to NOT_FOUND.
	reg := provider.NewRegistry()
	officialReg := official.NewRegistry()
	ctx := official.WithRegistry(context.Background(), officialReg)
	pool := plugin.NewPool(context.Background(), nil, reg, logr.Discard(), plugin.WithIdleTimeout(0))
	defer pool.Shutdown()

	// Adopt a mock client so EnsureAndAcquire succeeds
	mockClient := &plugin.Client{}
	dep := solution.PluginDependency{Name: "exec", Kind: solution.PluginKindProvider}
	pool.Adopt("exec", mockClient, dep, nil)

	srv, err := NewServer(
		WithServerRegistry(reg),
		WithServerVersion("test"),
		WithServerContext(ctx),
		WithServerPluginPool(pool),
	)
	require.NoError(t, err)

	request := mcp.CallToolRequest{}
	request.Params.Name = "run_provider"
	request.Params.Arguments = map[string]any{
		"provider": "exec",
		"inputs":   map[string]any{},
	}

	result, err := srv.handleRunProvider(context.Background(), request)
	require.NoError(t, err)
	assert.True(t, result.IsError)
	text := result.Content[0].(mcp.TextContent).Text
	assert.Contains(t, text, "NOT_FOUND")
}

func TestHandleGetProviderSchema_AutoResolve_RegistryMiss(t *testing.T) {
	// When auto-resolve succeeds but provider is still not in the registry,
	// handleGetProviderSchema should fall back to official registry info.
	reg := provider.NewRegistry()
	officialReg := official.NewRegistry()
	ctx := official.WithRegistry(context.Background(), officialReg)
	pool := plugin.NewPool(context.Background(), nil, reg, logr.Discard(), plugin.WithIdleTimeout(0))
	defer pool.Shutdown()

	// Adopt so EnsureAndAcquire succeeds
	mockClient := &plugin.Client{}
	dep := solution.PluginDependency{Name: "exec", Kind: solution.PluginKindProvider}
	pool.Adopt("exec", mockClient, dep, nil)

	srv, err := NewServer(
		WithServerRegistry(reg),
		WithServerVersion("test"),
		WithServerContext(ctx),
		WithServerPluginPool(pool),
	)
	require.NoError(t, err)

	request := mcp.CallToolRequest{}
	request.Params.Name = "get_provider_schema"
	request.Params.Arguments = map[string]any{
		"name": "exec",
	}

	result, err := srv.handleGetProviderSchema(context.Background(), request)
	require.NoError(t, err)
	// Falls through to official registry fallback
	assert.False(t, result.IsError)
	text := result.Content[0].(mcp.TextContent).Text
	assert.Contains(t, text, "exec")
}

func TestHandleGetProviderOutputShape_AutoResolve_RegistryMiss(t *testing.T) {
	// When auto-resolve succeeds but provider is still not in the registry,
	// handleGetProviderOutputShape should return NOT_FOUND.
	reg := provider.NewRegistry()
	officialReg := official.NewRegistry()
	ctx := official.WithRegistry(context.Background(), officialReg)
	pool := plugin.NewPool(context.Background(), nil, reg, logr.Discard(), plugin.WithIdleTimeout(0))
	defer pool.Shutdown()

	// Adopt so EnsureAndAcquire succeeds
	mockClient := &plugin.Client{}
	dep := solution.PluginDependency{Name: "exec", Kind: solution.PluginKindProvider}
	pool.Adopt("exec", mockClient, dep, nil)

	srv, err := NewServer(
		WithServerRegistry(reg),
		WithServerVersion("test"),
		WithServerContext(ctx),
		WithServerPluginPool(pool),
	)
	require.NoError(t, err)

	// Use an empty temp dir for the descriptor cache so no prior cached
	// entries interfere with this test.
	srv.descriptorCache = plugin.NewDescriptorCache(t.TempDir(), 24*time.Hour)

	request := mcp.CallToolRequest{}
	request.Params.Name = "get_provider_output_shape"
	request.Params.Arguments = map[string]any{
		"name": "exec",
	}

	result, err := srv.handleGetProviderOutputShape(context.Background(), request)
	require.NoError(t, err)
	assert.True(t, result.IsError)
	text := result.Content[0].(mcp.TextContent).Text
	assert.Contains(t, text, "NOT_FOUND")
}

func TestProviderSource(t *testing.T) {
	t.Run("returns official when auto-injected registry has provider", func(t *testing.T) {
		// Official registry is always auto-injected; known providers
		// are recognized even without an explicit WithServerContext.
		srv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)
		assert.Equal(t, "official", srv.providerSource("exec"))
	})

	t.Run("returns official for known official provider", func(t *testing.T) {
		officialReg := official.NewRegistry()
		ctx := official.WithRegistry(context.Background(), officialReg)
		srv, err := NewServer(
			WithServerVersion("test"),
			WithServerContext(ctx),
		)
		require.NoError(t, err)

		// "exec" is a known official provider
		assert.Equal(t, "official", srv.providerSource("exec"))
	})

	t.Run("returns builtin for unknown provider", func(t *testing.T) {
		officialReg := official.NewRegistry()
		ctx := official.WithRegistry(context.Background(), officialReg)
		srv, err := NewServer(
			WithServerVersion("test"),
			WithServerContext(ctx),
		)
		require.NoError(t, err)

		assert.Equal(t, "builtin", srv.providerSource("custom-provider"))
	})
}

func TestHandleGetProviderSchema_DescriptorCacheFallback(t *testing.T) {
	// When plugin fetch fails but descriptor is cached, return cached schema.
	dir := t.TempDir()
	reg := provider.NewRegistry()
	srv, err := NewServer(
		WithServerRegistry(reg),
		WithServerVersion("test"),
	)
	require.NoError(t, err)

	// Replace the descriptor cache with one pointing at temp dir
	srv.descriptorCache = plugin.NewDescriptorCache(dir, 24*time.Hour)

	// Pre-populate cache with a descriptor (must include Version to avoid nil panic)
	ver, _ := semver.NewVersion("1.0.0")
	desc := provider.Descriptor{
		Name:         "cached-provider",
		DisplayName:  "Cached Provider",
		Description:  "Previously cached",
		Version:      ver,
		Capabilities: []provider.Capability{provider.CapabilityFrom},
	}
	err = srv.descriptorCache.Put("cached-provider", desc)
	require.NoError(t, err)

	request := mcp.CallToolRequest{}
	request.Params.Name = "get_provider_schema"
	request.Params.Arguments = map[string]any{
		"name": "cached-provider",
	}

	result, err := srv.handleGetProviderSchema(context.Background(), request)
	require.NoError(t, err)
	assert.False(t, result.IsError)

	text := result.Content[0].(mcp.TextContent).Text
	var detail map[string]any
	require.NoError(t, json.Unmarshal([]byte(text), &detail))
	assert.Equal(t, "cached-provider", detail["name"])
	assert.Equal(t, "cached", detail["source"])
}

func TestHandleGetProviderSchema_CachesOnSuccess(t *testing.T) {
	// When schema lookup succeeds, it should be cached for future offline use.
	dir := t.TempDir()
	reg, err := builtin.DefaultRegistry(context.Background())
	require.NoError(t, err)
	srv, err := NewServer(
		WithServerRegistry(reg),
		WithServerVersion("test"),
	)
	require.NoError(t, err)
	srv.descriptorCache = plugin.NewDescriptorCache(dir, 24*time.Hour)

	request := mcp.CallToolRequest{}
	request.Params.Name = "get_provider_schema"
	request.Params.Arguments = map[string]any{
		"name": "cel",
	}

	result, err := srv.handleGetProviderSchema(context.Background(), request)
	require.NoError(t, err)
	assert.False(t, result.IsError)

	// Verify it was cached
	cached := srv.descriptorCache.Get("cel")
	require.NotNil(t, cached)
	assert.Equal(t, "cel", cached.Name)
}

func TestServerClose_IsNoOp(t *testing.T) {
	reg := provider.NewRegistry()
	srv, err := NewServer(
		WithServerRegistry(reg),
		WithServerVersion("test"),
	)
	require.NoError(t, err)

	// Close should not panic even without an owned pool
	srv.Close()
}

func TestServerClose_WithExternalPool(t *testing.T) {
	reg := provider.NewRegistry()
	pool := plugin.NewPool(context.Background(), nil, reg, logr.Discard(), plugin.WithIdleTimeout(0))

	srv, err := NewServer(
		WithServerRegistry(reg),
		WithServerVersion("test"),
		WithServerPluginPool(pool),
	)
	require.NoError(t, err)

	// Close should not shut down the external pool
	srv.Close()

	// Pool should still be functional
	stats := pool.Stats()
	assert.Equal(t, 0, stats.Total)
	pool.Shutdown()
}

func TestNewServer_DefaultOfficialRegistry(t *testing.T) {
	// Even without an explicit official registry in WithServerContext,
	// the server should inject one so ensureProvider can resolve official
	// plugin names (it should NOT fail with "official registry not available").
	reg := provider.NewRegistry()
	srv, err := NewServer(
		WithServerRegistry(reg),
		WithServerVersion("test"),
	)
	require.NoError(t, err)

	// Verify ensureProvider doesn't fail with "official registry not available"
	// (it will fail with "plugin pool not configured" because no pool is
	// provided, but that's past the official registry check).
	_, err = srv.ensureProvider(context.Background(), "exec")
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "official registry not available",
		"expected official registry to be auto-injected")
	assert.Contains(t, err.Error(), "plugin pool not configured",
		"expected failure because no pool was provided")
}

type profileProbeProvider struct {
	desc   *provider.Descriptor
	execFn func(ctx context.Context, input any) (*provider.Output, error)
}

func (p *profileProbeProvider) Descriptor() *provider.Descriptor { return p.desc }
func (p *profileProbeProvider) Execute(ctx context.Context, input any) (*provider.Output, error) {
	return p.execFn(ctx, input)
}

// versionMismatchProvider is a minimal Provider implementation for testing
// version mismatch paths.
type versionMismatchProvider struct {
	desc *provider.Descriptor
}

func (p *versionMismatchProvider) Descriptor() *provider.Descriptor { return p.desc }
func (p *versionMismatchProvider) Execute(_ context.Context, _ any) (*provider.Output, error) {
	return &provider.Output{Data: "mock"}, nil
}

func TestHandleRunProvider_VersionMismatch_WrongVersion(t *testing.T) {
	t.Parallel()

	// Register a provider with a specific version, then request a different one.
	reg := provider.NewRegistry()
	err := reg.Register(&versionMismatchProvider{
		desc: &provider.Descriptor{
			Name:         "versioned-provider",
			DisplayName:  "Versioned Provider",
			Description:  "A test provider with a specific version",
			APIVersion:   "v1",
			Version:      semver.MustParse("2.0.0"),
			Capabilities: []provider.Capability{provider.CapabilityFrom},
			OutputSchemas: map[provider.Capability]*jsonschema.Schema{
				provider.CapabilityFrom: {Type: "object"},
			},
		},
	})
	require.NoError(t, err)

	srv, err := NewServer(
		WithServerRegistry(reg),
		WithServerVersion("test"),
	)
	require.NoError(t, err)

	request := mcp.CallToolRequest{}
	request.Params.Name = "run_provider"
	request.Params.Arguments = map[string]any{
		"provider":       "versioned-provider",
		"plugin_version": "3.0.0",
		"inputs":         map[string]any{"value": "hello"},
	}

	result, err := srv.handleRunProvider(context.Background(), request)
	require.NoError(t, err)
	assert.True(t, result.IsError)
	text := result.Content[0].(mcp.TextContent).Text
	assert.Contains(t, text, "VERSION_MISMATCH")
	assert.Contains(t, text, "2.0.0")
	assert.Contains(t, text, "3.0.0")
}

func TestHandleRunProvider_VersionMatch_Proceeds(t *testing.T) {
	t.Parallel()

	// Register a provider with version 2.0.0, request 2.0.0 -- should proceed.
	reg := provider.NewRegistry()
	err := reg.Register(&versionMismatchProvider{
		desc: &provider.Descriptor{
			Name:         "matching-provider",
			DisplayName:  "Matching Provider",
			Description:  "A test provider that matches the requested version",
			APIVersion:   "v1",
			Version:      semver.MustParse("2.0.0"),
			Capabilities: []provider.Capability{provider.CapabilityFrom},
			OutputSchemas: map[provider.Capability]*jsonschema.Schema{
				provider.CapabilityFrom: {Type: "object"},
			},
		},
	})
	require.NoError(t, err)

	srv, err := NewServer(
		WithServerRegistry(reg),
		WithServerVersion("test"),
	)
	require.NoError(t, err)

	request := mcp.CallToolRequest{}
	request.Params.Name = "run_provider"
	request.Params.Arguments = map[string]any{
		"provider":       "matching-provider",
		"plugin_version": "2.0.0",
		"inputs":         map[string]any{"value": "hello"},
	}

	result, err := srv.handleRunProvider(context.Background(), request)
	require.NoError(t, err)
	// Should NOT be a VERSION_MISMATCH error -- version matches, so execution proceeds.
	if result.IsError {
		text := result.Content[0].(mcp.TextContent).Text
		assert.NotContains(t, text, "VERSION_MISMATCH")
	}
}

func TestHandleGetProviderSchema_Operations(t *testing.T) {
	t.Parallel()

	buildOpsProvider := func() provider.Provider {
		return &versionMismatchProvider{
			desc: &provider.Descriptor{
				Name:         "scm-ops",
				DisplayName:  "SCM Ops",
				Description:  "Multi-operation SCM provider",
				APIVersion:   "v1",
				Version:      semver.MustParse("1.2.0"),
				Capabilities: []provider.Capability{provider.CapabilityFrom, provider.CapabilityAction},
				Operations: []provider.OperationDescriptor{
					{
						Name:         "get_repo",
						Description:  "Get repository metadata",
						Capabilities: []provider.Capability{provider.CapabilityFrom},
						IsWrite:      false,
						InputSchema: &jsonschema.Schema{
							Type:                 "object",
							AdditionalProperties: &jsonschema.Schema{Type: "string"},
						},
					},
					{
						Name:         "create_issue",
						Description:  "Create a new issue",
						Capabilities: []provider.Capability{provider.CapabilityAction},
						IsWrite:      true,
						InputSchema: &jsonschema.Schema{
							Type:     "object",
							Required: []string{"issue"},
							Properties: map[string]*jsonschema.Schema{
								"issue": {
									Type:     "object",
									Required: []string{"title"},
									Properties: map[string]*jsonschema.Schema{
										"title": {Type: "string"},
									},
								},
							},
						},
						OutputSchema: &jsonschema.Schema{
							Type: "object",
							Properties: map[string]*jsonschema.Schema{
								"number":      {Type: "integer"},
								"snowflakeId": {Type: "integer", Default: json.RawMessage(`9007199254740993`)},
							},
						},
					},
				},
				Schema: &jsonschema.Schema{
					Type:       "object",
					Properties: map[string]*jsonschema.Schema{"operation": {Type: "string"}},
				},
				OutputSchemas: map[provider.Capability]*jsonschema.Schema{
					provider.CapabilityFrom:   {Type: "object"},
					provider.CapabilityAction: {Type: "object", Properties: map[string]*jsonschema.Schema{"success": {Type: "boolean"}}},
				},
			},
		}
	}

	t.Run("full_schema_includes_operations_and_writeOperations", func(t *testing.T) {
		t.Parallel()
		reg := provider.NewRegistry()
		require.NoError(t, reg.Register(buildOpsProvider()))
		srv, err := NewServer(WithServerRegistry(reg), WithServerVersion("test"))
		require.NoError(t, err)
		srv.descriptorCache = plugin.NewDescriptorCache(t.TempDir(), time.Hour)

		req := mcp.CallToolRequest{}
		req.Params.Name = "get_provider_schema"
		req.Params.Arguments = map[string]any{"name": "scm-ops"}

		res, err := srv.handleGetProviderSchema(context.Background(), req)
		require.NoError(t, err)
		require.False(t, res.IsError)

		rawMCPText := res.Content[0].(mcp.TextContent).Text
		assert.Contains(t, rawMCPText, "9007199254740993")
		assert.NotContains(t, rawMCPText, "9007199254740992")
		var got map[string]any
		require.NoError(t, json.Unmarshal([]byte(rawMCPText), &got))
		assert.Equal(t, []any{"create_issue"}, got["writeOperations"])
		ops, ok := got["operations"].([]any)
		require.True(t, ok)
		require.Len(t, ops, 2)
	})

	t.Run("operation_parameter_returns_single_operation_and_cached_fallback", func(t *testing.T) {
		t.Parallel()
		reg := provider.NewRegistry()
		require.NoError(t, reg.Register(buildOpsProvider()))
		cacheDir := t.TempDir()
		srv, err := NewServer(WithServerRegistry(reg), WithServerVersion("test"))
		require.NoError(t, err)
		srv.descriptorCache = plugin.NewDescriptorCache(cacheDir, time.Hour)

		// Live lookup for write operation (also populates descriptorCache).
		req := mcp.CallToolRequest{}
		req.Params.Name = "get_provider_schema"
		req.Params.Arguments = map[string]any{"name": "scm-ops", "operation": "create_issue"}

		res, err := srv.handleGetProviderSchema(context.Background(), req)
		require.NoError(t, err)
		require.False(t, res.IsError)

		rawMCPText := res.Content[0].(mcp.TextContent).Text
		assert.Contains(t, rawMCPText, "9007199254740993")
		assert.NotContains(t, rawMCPText, "9007199254740992")
		var got map[string]any
		require.NoError(t, json.Unmarshal([]byte(rawMCPText), &got))
		assert.Equal(t, "scm-ops", got["provider"])
		assert.Equal(t, "builtin", got["source"])
		assert.Equal(t, "create_issue", got["name"])
		assert.Equal(t, true, got["isWrite"])
		assert.NotNil(t, got["outputSchema"])
		inSchema, ok := got["inputSchema"].(map[string]any)
		require.True(t, ok)
		issueObj := inSchema["properties"].(map[string]any)["issue"].(map[string]any)
		assert.Equal(t, []any{"title"}, issueObj["required"])

		// Cached fallback for read operation when live registry does not have the provider.
		offlineSrv, err := NewServer(WithServerRegistry(provider.NewRegistry()), WithServerVersion("test"))
		require.NoError(t, err)
		offlineSrv.descriptorCache = plugin.NewDescriptorCache(cacheDir, time.Hour)

		cachedReq := mcp.CallToolRequest{}
		cachedReq.Params.Name = "get_provider_schema"
		cachedReq.Params.Arguments = map[string]any{"name": "scm-ops", "operation": "get_repo"}

		cachedRes, err := offlineSrv.handleGetProviderSchema(context.Background(), cachedReq)
		require.NoError(t, err)
		require.False(t, cachedRes.IsError)

		var cachedGot map[string]any
		require.NoError(t, json.Unmarshal([]byte(cachedRes.Content[0].(mcp.TextContent).Text), &cachedGot))
		assert.Equal(t, "cached", cachedGot["source"])
		assert.Equal(t, "get_repo", cachedGot["name"])
		assert.Equal(t, false, cachedGot["isWrite"])
		cachedInSchema, ok := cachedGot["inputSchema"].(map[string]any)
		require.True(t, ok)
		assert.Equal(t, "string", cachedInSchema["additionalProperties"].(map[string]any)["type"])
	})

	t.Run("operation_parameter_errors_on_unknown_op_non_op_provider_and_unfetched_official", func(t *testing.T) {
		t.Parallel()
		reg, err := builtin.DefaultRegistry(context.Background())
		require.NoError(t, err)
		require.NoError(t, reg.Register(buildOpsProvider()))

		officialReg := official.NewRegistryFrom([]official.Provider{
			{Name: "github", CatalogRef: "github-plugin", DefaultVersion: "latest"},
		})
		ctx := official.WithRegistry(context.Background(), officialReg)

		srv, err := NewServer(
			WithServerName("mycli"),
			WithServerRegistry(reg),
			WithServerContext(ctx),
			WithServerVersion("test"),
		)
		require.NoError(t, err)
		srv.descriptorCache = plugin.NewDescriptorCache(t.TempDir(), time.Hour)

		// Unknown operation on an operation-aware provider.
		reqUnknown := mcp.CallToolRequest{}
		reqUnknown.Params.Arguments = map[string]any{"name": "scm-ops", "operation": "missing_op"}
		resUnknown, err := srv.handleGetProviderSchema(context.Background(), reqUnknown)
		require.NoError(t, err)
		assert.True(t, resUnknown.IsError)
		assert.Contains(t, resUnknown.Content[0].(mcp.TextContent).Text, "get_repo, create_issue")

		// Provider without per-operation metadata.
		reqNoOps := mcp.CallToolRequest{}
		reqNoOps.Params.Arguments = map[string]any{"name": "cel", "operation": "eval"}
		resNoOps, err := srv.handleGetProviderSchema(context.Background(), reqNoOps)
		require.NoError(t, err)
		assert.True(t, resNoOps.IsError)
		assert.Contains(t, resNoOps.Content[0].(mcp.TextContent).Text, "does not declare per-operation metadata")

		// Unfetched official plugin with operation parameter uses configured binary name in suggestion.
		reqOfficial := mcp.CallToolRequest{}
		reqOfficial.Params.Arguments = map[string]any{"name": "github", "operation": "create_issue"}
		resOfficial, err := srv.handleGetProviderSchema(context.Background(), reqOfficial)
		require.NoError(t, err)
		assert.True(t, resOfficial.IsError)
		assert.Contains(t, resOfficial.Content[0].(mcp.TextContent).Text, "mycli plugins install github-plugin")
	})
}

func cloneBuiltinRegistry(t *testing.T) *provider.Registry {
	t.Helper()
	baseReg, err := builtin.DefaultRegistry(context.Background())
	require.NoError(t, err)
	cloned := provider.NewRegistry()
	for _, p := range baseReg.ListProviders() {
		require.NoError(t, cloned.Register(p))
	}
	return cloned
}

func TestHandleListProviders_DedupSourceAndCapabilityFilter(t *testing.T) {
	t.Parallel()

	reg := cloneBuiltinRegistry(t)

	// Simulate official plugin "github" having been loaded into an isolated registry.
	require.NoError(t, reg.Register(&versionMismatchProvider{
		desc: &provider.Descriptor{
			Name:         "github",
			DisplayName:  "GitHub",
			Description:  "Loaded GitHub plugin provider",
			APIVersion:   "scafctl.io/v1",
			Version:      semver.MustParse("0.4.0"),
			Category:     "scm",
			Capabilities: []provider.Capability{provider.CapabilityFrom, provider.CapabilityTransform, provider.CapabilityAction},
			OutputSchemas: map[provider.Capability]*jsonschema.Schema{
				provider.CapabilityFrom:      {Type: "object"},
				provider.CapabilityTransform: {Type: "object"},
				provider.CapabilityAction:    {Type: "object", Properties: map[string]*jsonschema.Schema{"success": {Type: "boolean"}}},
			},
		},
	}))

	srv, err := NewServer(
		WithServerRegistry(reg),
		WithServerVersion("test"),
	)
	require.NoError(t, err)
	cacheDir := t.TempDir()
	srv.descriptorCache = plugin.NewDescriptorCache(cacheDir, time.Hour)
	require.NoError(t, srv.descriptorCache.Put("hcl", provider.Descriptor{
		Name:         "hcl",
		DisplayName:  "HCL Parser",
		Description:  "Cached HCL descriptor",
		Version:      semver.MustParse("0.2.0"),
		Category:     "config",
		Capabilities: []provider.Capability{provider.CapabilityFrom, provider.CapabilityTransform},
	}))

	t.Run("unfiltered list deduplicates loaded official provider and preserves official source", func(t *testing.T) {
		t.Parallel()
		req := mcp.CallToolRequest{}
		req.Params.Name = "list_providers"
		req.Params.Arguments = map[string]any{}

		res, err := srv.handleListProviders(context.Background(), req)
		require.NoError(t, err)
		require.False(t, res.IsError)

		var envelope struct {
			Items []providerItem `json:"providers"`
		}
		require.NoError(t, json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &envelope))

		counts := make(map[string]int, len(envelope.Items))
		byName := make(map[string]providerItem, len(envelope.Items))
		for _, item := range envelope.Items {
			counts[item.Name]++
			byName[item.Name] = item
		}

		assert.Equal(t, 1, counts["github"], "loaded official provider must appear once")
		assert.Equal(t, "official", byName["github"].Source)
		assert.Equal(t, "github", byName["github"].AuthHandler)
		assert.Equal(t, "0.4.0", byName["github"].Version)

		assert.Equal(t, "builtin", byName["cel"].Source)
		assert.Equal(t, "HCL Parser", byName["hcl"].DisplayName)
		assert.Equal(t, "0.2.0", byName["hcl"].Version)
	})

	t.Run("capability=action includes loaded and unloaded official providers without duplicates", func(t *testing.T) {
		t.Parallel()
		req := mcp.CallToolRequest{}
		req.Params.Name = "list_providers"
		req.Params.Arguments = map[string]any{"capability": "action"}

		res, err := srv.handleListProviders(context.Background(), req)
		require.NoError(t, err)
		require.False(t, res.IsError)

		var envelope struct {
			Items []providerItem `json:"providers"`
		}
		require.NoError(t, json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &envelope))

		counts := make(map[string]int)
		sources := make(map[string]string)
		for _, item := range envelope.Items {
			counts[item.Name]++
			sources[item.Name] = item.Source
			assert.Contains(t, item.Capabilities, "action")
		}

		assert.Equal(t, 1, counts["github"])
		assert.Equal(t, "official", sources["github"])
		assert.Equal(t, 1, counts["exec"], "unloaded official provider exec should match action capability")
		assert.Equal(t, "official", sources["exec"])
		assert.Equal(t, 1, counts["git"], "unloaded official provider git should match action capability")
		assert.Zero(t, counts["env"], "official provider env does not support action")
		assert.Zero(t, counts["hcl"], "official provider hcl does not support action")
	})

	t.Run("category filter includes cached official provider and intersects with capability", func(t *testing.T) {
		t.Parallel()
		reqCat := mcp.CallToolRequest{}
		reqCat.Params.Name = "list_providers"
		reqCat.Params.Arguments = map[string]any{"category": "config"}

		resCat, err := srv.handleListProviders(context.Background(), reqCat)
		require.NoError(t, err)
		require.False(t, resCat.IsError)

		var envCat struct {
			Items []providerItem `json:"providers"`
		}
		require.NoError(t, json.Unmarshal([]byte(resCat.Content[0].(mcp.TextContent).Text), &envCat))
		foundHCL := false
		for _, item := range envCat.Items {
			assert.Equal(t, "config", item.Category)
			if item.Name == "hcl" {
				foundHCL = true
				assert.Equal(t, "official", item.Source)
			}
		}
		assert.True(t, foundHCL, "cached official provider hcl should match category=config")

		reqBoth := mcp.CallToolRequest{}
		reqBoth.Params.Name = "list_providers"
		reqBoth.Params.Arguments = map[string]any{"capability": "action", "category": "scm"}
		resBoth, err := srv.handleListProviders(context.Background(), reqBoth)
		require.NoError(t, err)
		require.False(t, resBoth.IsError)
		var envBoth struct {
			Items []providerItem `json:"providers"`
		}
		require.NoError(t, json.Unmarshal([]byte(resBoth.Content[0].(mcp.TextContent).Text), &envBoth))
		require.Len(t, envBoth.Items, 1)
		assert.Equal(t, "github", envBoth.Items[0].Name)
	})

	t.Run("get_provider_schema surfaces authHandler across live, cached, and unloaded official paths", func(t *testing.T) {
		t.Parallel()

		schemaCacheDir := t.TempDir()
		schemaSrv, err := NewServer(WithServerRegistry(reg), WithServerVersion("test"))
		require.NoError(t, err)
		schemaSrv.descriptorCache = plugin.NewDescriptorCache(schemaCacheDir, time.Hour)

		// Live lookup on loaded official provider "github".
		liveReq := mcp.CallToolRequest{}
		liveReq.Params.Arguments = map[string]any{"name": "github"}
		liveRes, err := schemaSrv.handleGetProviderSchema(context.Background(), liveReq)
		require.NoError(t, err)
		require.False(t, liveRes.IsError)
		var liveDetail map[string]any
		require.NoError(t, json.Unmarshal([]byte(liveRes.Content[0].(mcp.TextContent).Text), &liveDetail))
		assert.Equal(t, "official", liveDetail["source"])
		assert.Equal(t, "github", liveDetail["authHandler"])

		// Cached lookup when provider is absent from live registry.
		cachedOnlySrv, err := NewServer(WithServerRegistry(provider.NewRegistry()), WithServerVersion("test"))
		require.NoError(t, err)
		cachedOnlySrv.descriptorCache = plugin.NewDescriptorCache(schemaCacheDir, time.Hour)
		cachedRes, err := cachedOnlySrv.handleGetProviderSchema(context.Background(), liveReq)
		require.NoError(t, err)
		require.False(t, cachedRes.IsError)
		var cachedDetail map[string]any
		require.NoError(t, json.Unmarshal([]byte(cachedRes.Content[0].(mcp.TextContent).Text), &cachedDetail))
		assert.Equal(t, "cached", cachedDetail["source"])
		assert.Equal(t, "github", cachedDetail["authHandler"])

		// Unloaded, uncached fallback uses official.Detail with capabilities + authHandler.
		coldSrv, err := NewServer(WithServerRegistry(provider.NewRegistry()), WithServerVersion("test"))
		require.NoError(t, err)
		coldSrv.descriptorCache = plugin.NewDescriptorCache(t.TempDir(), time.Hour)
		coldRes, err := coldSrv.handleGetProviderSchema(context.Background(), liveReq)
		require.NoError(t, err)
		require.False(t, coldRes.IsError)
		var coldDetail map[string]any
		require.NoError(t, json.Unmarshal([]byte(coldRes.Content[0].(mcp.TextContent).Text), &coldDetail))
		assert.Equal(t, "official", coldDetail["source"])
		assert.Equal(t, "github", coldDetail["authHandler"])
		assert.NotEmpty(t, coldDetail["capabilities"])
	})
}

func TestHandleRunProvider_PreservesReloadedConfigAndSessionProfile(t *testing.T) {
	t.Parallel()

	var seenProfile string
	var seenHost string
	probe := &profileProbeProvider{
		desc: &provider.Descriptor{
			Name:         "config-probe",
			APIVersion:   "scafctl.io/v1",
			Version:      semver.MustParse("1.0.0"),
			Description:  "Captures resolved config and auth profile",
			Capabilities: []provider.Capability{provider.CapabilityFrom},
			Schema:       &jsonschema.Schema{Type: "object"},
			OutputSchemas: map[provider.Capability]*jsonschema.Schema{
				provider.CapabilityFrom: {Type: "object"},
			},
		},
		execFn: func(ctx context.Context, _ any) (*provider.Output, error) {
			seenProfile = auth.ResolveActiveProfile(ctx, "github")
			if cfg := config.FromContext(ctx); cfg != nil && cfg.Auth.GitHub != nil {
				seenHost = cfg.Auth.GitHub.Hostname
			}
			return &provider.Output{Data: map[string]any{"profile": seenProfile, "host": seenHost}}, nil
		},
	}

	reg := provider.NewRegistry()
	require.NoError(t, reg.Register(probe))

	startupCfg := &config.Config{
		Auth: config.GlobalAuthConfig{
			GitHub: &config.GitHubAuthConfig{
				ActiveProfile: "startup-prof",
				Hostname:      "startup.example.com",
			},
		},
	}
	reloadedCfg := &config.Config{
		Auth: config.GlobalAuthConfig{
			GitHub: &config.GitHubAuthConfig{
				ActiveProfile: "reloaded-prof",
				Hostname:      "reloaded.example.com",
			},
		},
	}

	baseCtx := config.WithConfig(context.Background(), startupCfg)
	srv, err := NewServer(
		WithServerRegistry(reg),
		WithServerConfig(startupCfg),
		WithServerContext(baseCtx),
		WithServerVersion("test"),
	)
	require.NoError(t, err)
	srv.cfgReloader = newConfigReloader(reloadedCfg, time.Minute, logr.Discard())

	req := mcp.CallToolRequest{}
	req.Params.Name = "run_provider"
	req.Params.Arguments = map[string]any{"provider": "config-probe", "inputs": map[string]any{}}

	// Middleware path: freshConfigContext must not be shadowed by startup s.ctx.
	res, err := srv.handleRunProvider(srv.freshConfigContext(context.Background()), req)
	require.NoError(t, err)
	require.False(t, res.IsError)
	assert.Equal(t, "reloaded-prof", seenProfile)
	assert.Equal(t, "reloaded.example.com", seenHost)

	// Session auth_set_profile override wins on both middleware and bare-context calls.
	setReq := mcp.CallToolRequest{}
	setReq.Params.Name = "auth_set_profile"
	setReq.Params.Arguments = map[string]any{"profile": "session-prof"}
	_, err = srv.handleSetProfile(context.Background(), setReq)
	require.NoError(t, err)

	res, err = srv.handleRunProvider(srv.freshConfigContext(context.Background()), req)
	require.NoError(t, err)
	require.False(t, res.IsError)
	assert.Equal(t, "session-prof", seenProfile)
	assert.Equal(t, "reloaded.example.com", seenHost)

	seenProfile = ""
	seenHost = ""
	res, err = srv.handleRunProvider(context.Background(), req)
	require.NoError(t, err)
	require.False(t, res.IsError)
	assert.Equal(t, "session-prof", seenProfile)
	assert.Equal(t, "reloaded.example.com", seenHost)
}

func TestHandleRunProvider_AuthRequiredErrors(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name         string
		providerName string
		execErr      error
		wantCode     string
		wantSuggest  string
	}{
		{
			name:         "typed ErrNotAuthenticated on github provider uses official authHandler hint",
			providerName: "github",
			execErr:      auth.ErrNotAuthenticated,
			wantCode:     ErrCodeAuthRequired,
			wantSuggest:  "mycli auth login github",
		},
		{
			name:         "typed auth.Error extracts handler name",
			providerName: "http",
			execErr:      auth.NewError("entra", "token", auth.ErrTokenExpired),
			wantCode:     ErrCodeAuthRequired,
			wantSuggest:  "mycli auth login entra",
		},
		{
			name:         "gRPC flattened GetAuthToken error extracts handler name",
			providerName: "github",
			execErr:      errors.New(`rpc error: code = Unknown desc = host GetAuthToken: get token from "gcp": credentials expired`),
			wantCode:     ErrCodeAuthRequired,
			wantSuggest:  "mycli auth login gcp",
		},
		{
			name:         "gRPC invalid grant without handler uses placeholder",
			providerName: "http",
			execErr:      errors.New("invalid grant: refresh token revoked"),
			wantCode:     ErrCodeAuthRequired,
			wantSuggest:  "mycli auth login <handler>",
		},
		{
			name:         "capability not supported remains EXECUTION_FAILED",
			providerName: "http",
			execErr:      auth.ErrCapabilityNotSupported,
			wantCode:     ErrCodeExecFailed,
			wantSuggest:  "get_provider_schema",
		},
		{
			name:         "auth.Error wrapping DeadlineExceeded remains EXECUTION_FAILED",
			providerName: "github",
			execErr:      auth.NewError("github", "get_token", context.DeadlineExceeded),
			wantCode:     ErrCodeExecFailed,
			wantSuggest:  "get_provider_schema",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			reg := provider.NewRegistry()
			require.NoError(t, reg.Register(&profileProbeProvider{
				desc: &provider.Descriptor{
					Name:         tc.providerName,
					APIVersion:   "scafctl.io/v1",
					Version:      semver.MustParse("1.0.0"),
					Description:  "Auth error test provider",
					Capabilities: []provider.Capability{provider.CapabilityFrom},
					Schema:       &jsonschema.Schema{Type: "object"},
					OutputSchemas: map[provider.Capability]*jsonschema.Schema{
						provider.CapabilityFrom: {Type: "object"},
					},
				},
				execFn: func(_ context.Context, _ any) (*provider.Output, error) {
					return nil, tc.execErr
				},
			}))

			srv, err := NewServer(
				WithServerName("mycli"),
				WithServerRegistry(reg),
				WithServerVersion("test"),
			)
			require.NoError(t, err)

			req := mcp.CallToolRequest{}
			req.Params.Name = "run_provider"
			req.Params.Arguments = map[string]any{
				"provider": tc.providerName,
				"inputs":   map[string]any{},
			}

			res, err := srv.handleRunProvider(context.Background(), req)
			require.NoError(t, err)
			require.True(t, res.IsError)

			var te ToolError
			require.NoError(t, json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &te))
			assert.Equal(t, tc.wantCode, te.Code)
			assert.Contains(t, te.Suggestion, tc.wantSuggest)
			if tc.wantCode == ErrCodeAuthRequired {
				assert.Equal(t, []string{"auth_status", "auth_set_profile"}, te.Related)
			}
		})
	}

	t.Run("static provider with unknown unauthenticated input key is not misclassified as AUTH_REQUIRED", func(t *testing.T) {
		t.Parallel()

		reg := cloneBuiltinRegistry(t)
		srv, err := NewServer(
			WithServerName("mycli"),
			WithServerRegistry(reg),
			WithServerVersion("test"),
		)
		require.NoError(t, err)

		req := mcp.CallToolRequest{}
		req.Params.Name = "run_provider"
		req.Params.Arguments = map[string]any{
			"provider": "static",
			"inputs": map[string]any{
				"value":           1,
				"unauthenticated": true,
			},
		}

		res, err := srv.handleRunProvider(context.Background(), req)
		require.NoError(t, err)
		require.True(t, res.IsError)

		var te ToolError
		require.NoError(t, json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &te))
		assert.Equal(t, ErrCodeExecFailed, te.Code)
		assert.Contains(t, te.Message, "unknown input keys")
		assert.Equal(t, []string{"get_provider_schema"}, te.Related)
	})
}
