// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/go-logr/logr"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/oakwood-commons/scafctl/pkg/auth"
	authofficial "github.com/oakwood-commons/scafctl/pkg/auth/official"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/catalog/catalogindex"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin"
	"github.com/oakwood-commons/scafctl/pkg/provider/official"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHandleListProviders(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())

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
			{Name: "exec", DefaultVersion: "latest"},
			{Name: "hcl", DefaultVersion: "latest"},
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
		foundHCL := false
		for _, item := range items {
			if item.Name == "exec" && item.Source == "official" {
				foundExec = true
			}
			if item.Name == "hcl" && item.Source == "official" {
				foundHCL = true
			}
		}
		assert.True(t, foundExec, "expected official 'exec' provider in output")
		assert.True(t, foundHCL, "expected official 'hcl' provider in output")
	})

	t.Run("list_providers documents provider hierarchy and preserves exec fallback description over generic cache", func(t *testing.T) {
		reg, err := builtin.DefaultRegistry(context.Background())
		require.NoError(t, err)
		ctx := official.WithRegistry(context.Background(), official.NewRegistry())

		srv, err := NewServer(
			WithServerRegistry(reg),
			WithServerVersion("test"),
			WithServerContext(ctx),
		)
		require.NoError(t, err)

		tools := srv.mcpServer.ListTools()
		lpTool, ok := tools["list_providers"]
		require.True(t, ok)
		assert.Contains(t, lpTool.Tool.Description, "Provider selection order")
		assert.Contains(t, lpTool.Tool.Description, "when, forEach, dependsOn")
		assert.Contains(t, lpTool.Tool.Description, "disabled by default on the API server")

		// Seed a generic cached descriptor for exec to ensure fallback guidance is not overwritten.
		srv.descriptorCache = plugin.NewDescriptorCache(t.TempDir(), 24*time.Hour)
		require.NoError(t, srv.descriptorCache.Put("exec", provider.Descriptor{
			Name:         "exec",
			Description:  "Execute shell commands and capture their output",
			Capabilities: []provider.Capability{provider.CapabilityAction, provider.CapabilityFrom},
		}))

		request := mcp.CallToolRequest{}
		request.Params.Name = "list_providers"
		request.Params.Arguments = map[string]any{}

		result, err := srv.handleListProviders(context.Background(), request)
		require.NoError(t, err)
		require.False(t, result.IsError)

		var envelope struct {
			Items []providerItem `json:"providers"`
		}
		require.NoError(t, json.Unmarshal([]byte(result.Content[0].(mcp.TextContent).Text), &envelope))

		var execDesc string
		for _, item := range envelope.Items {
			if item.Name == "exec" {
				execDesc = item.Description
				break
			}
		}
		assert.Contains(t, execDesc, "Fallback provider")
		assert.Contains(t, execDesc, "disabled by default on the API server")
	})
}

func TestHandleGetProviderSchema(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())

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
			{Name: "exec", DefaultVersion: "latest"},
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
	t.Setenv("XDG_CACHE_HOME", t.TempDir())

	t.Run("returns error when pool is nil", func(t *testing.T) {
		srv, err := NewServer(
			WithServerVersion("test"),
		)
		require.NoError(t, err)

		acq, err := srv.ensureProvider(context.Background(), "exec")
		assert.Error(t, err)
		assert.Nil(t, acq)
		assert.ErrorIs(t, err, plugin.ErrPoolNotConfigured)
	})

	t.Run("returns error when official provider needs a fetcher", func(t *testing.T) {
		reg := provider.NewRegistry()
		srv, err := NewServer(append(versionPoolOpts(t, context.Background(), nil, reg, plugin.WithVersionPoolIdleTimeout(0)),
			WithServerVersion("test"),
		)...)
		require.NoError(t, err)

		acq, err := srv.ensureProvider(context.Background(), "exec")
		assert.Error(t, err)
		assert.Nil(t, acq)
		assert.Contains(t, err.Error(), `provider "exec"`)
	})

	t.Run("returns not found for unknown provider", func(t *testing.T) {
		reg := provider.NewRegistry()
		ctx := official.WithRegistry(context.Background(), official.NewRegistry())
		srv, err := NewServer(append(versionPoolOpts(t, context.Background(), nil, reg, plugin.WithVersionPoolIdleTimeout(0)),
			WithServerVersion("test"),
			WithServerContext(ctx),
		)...)
		require.NoError(t, err)

		acq, err := srv.ensureProvider(context.Background(), "nonexistent-provider")
		assert.Error(t, err)
		assert.Nil(t, acq)
	})

	t.Run("acquires plugin provider from the pool", func(t *testing.T) {
		reg := provider.NewRegistry()
		pool, opts := newFakePoolServerOpts(t, reg, "acme", "1.2.3")
		srv, err := NewServer(append(opts, WithServerVersion("test"))...)
		require.NoError(t, err)
		pool.attach(t, srv)

		acq, err := srv.ensureProvider(context.Background(), "custom-prov")
		require.NoError(t, err)
		require.NotNil(t, acq)
		assert.False(t, acq.Host)
		assert.Equal(t, "custom-prov", acq.Provider.Descriptor().Name)
		assert.Equal(t, "acme", acq.Dep.CatalogName())
		assert.Equal(t, "1.2.3", acq.Dep.Version)
		acq.Release()
		acq.Release()
		assert.Equal(t, 1, pool.released)
	})

	t.Run("host provider is returned without a pool reference", func(t *testing.T) {
		reg := provider.NewRegistry()
		require.NoError(t, reg.Register(&provider.MockProvider{Name: "hostp"}))
		pool, opts := newFakePoolServerOpts(t, reg, "acme", "1.2.3")
		srv, err := NewServer(append(opts, WithServerVersion("test"))...)
		require.NoError(t, err)
		pool.attach(t, srv)

		acq, err := srv.ensureProvider(context.Background(), "hostp")
		require.NoError(t, err)
		assert.True(t, acq.Host)
		acq.Release()
		assert.Empty(t, pool.acquired)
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
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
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
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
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
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	// When the version pool exists but acquisition fails (no fetcher),
	// handleRunProvider should return LOAD_FAILED with the pool error.
	reg := provider.NewRegistry()
	officialReg := official.NewRegistry()
	ctx := official.WithRegistry(context.Background(), officialReg)

	srv, err := NewServer(append(versionPoolOpts(t, context.Background(), nil, reg, plugin.WithVersionPoolIdleTimeout(0)),
		WithServerVersion("test"),
		WithServerContext(ctx),
	)...)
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
	// When acquisition succeeds but the plugin does not export the requested
	// provider, handleRunProvider should fall through to NOT_FOUND.
	reg := provider.NewRegistry()
	pool, opts := newFakePoolServerOpts(t, reg, "acme", "1.0.0")
	pool.newProvider = func(solution.PluginDependency) provider.Provider {
		return &provider.MockProvider{Name: "other-prov"}
	}

	srv, err := NewServer(append(opts, WithServerVersion("test"))...)
	require.NoError(t, err)
	pool.attach(t, srv)

	request := mcp.CallToolRequest{}
	request.Params.Name = "run_provider"
	request.Params.Arguments = map[string]any{
		"provider": "custom-prov",
		"inputs":   map[string]any{},
	}

	result, err := srv.handleRunProvider(context.Background(), request)
	require.NoError(t, err)
	assert.True(t, result.IsError)
	text := result.Content[0].(mcp.TextContent).Text
	assert.Contains(t, text, "NOT_FOUND")
	assert.Equal(t, 1, pool.released, "failed lookup must release the pool reference")
}

func TestHandleGetProviderSchema_AutoResolve_RegistryMiss(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	// When acquisition succeeds but provider is still not in the registry,
	// handleGetProviderSchema should fall back to official registry info.
	reg := provider.NewRegistry()
	officialReg := official.NewRegistry()
	ctx := official.WithRegistry(context.Background(), officialReg)
	pool, opts := newFakePoolServerOpts(t, reg, official.CatalogName, "1.0.0")
	pool.newProvider = func(solution.PluginDependency) provider.Provider {
		return &provider.MockProvider{Name: "other-prov"}
	}

	srv, err := NewServer(append(opts,
		WithServerVersion("test"),
		WithServerContext(ctx),
	)...)
	require.NoError(t, err)
	pool.attach(t, srv)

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
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	// When acquisition succeeds but provider is still not in the registry,
	// handleGetProviderOutputShape should return NOT_FOUND.
	reg := provider.NewRegistry()
	officialReg := official.NewRegistry()
	ctx := official.WithRegistry(context.Background(), officialReg)
	pool, opts := newFakePoolServerOpts(t, reg, official.CatalogName, "1.0.0")
	pool.newProvider = func(solution.PluginDependency) provider.Provider {
		return &provider.MockProvider{Name: "other-prov"}
	}

	srv, err := NewServer(append(opts,
		WithServerVersion("test"),
		WithServerContext(ctx),
	)...)
	require.NoError(t, err)
	pool.attach(t, srv)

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
	t.Setenv("XDG_CACHE_HOME", t.TempDir())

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
	composite := provider.NewCompositeRegistryFromBase(reg)
	pool := plugin.NewVersionPool(context.Background(), nil, composite, plugin.WithVersionPoolIdleTimeout(0))

	srv, err := NewServer(
		WithServerRegistry(reg),
		WithServerVersion("test"),
		WithServerCompositeRegistry(composite),
		WithServerVersionPool(pool),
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

type testInProcProviderPlugin struct {
	name      string
	providers []string
	version   string
	onExec    func(ctx context.Context) (*provider.Output, error)
}

func (p *testInProcProviderPlugin) GetProviders(_ context.Context) ([]string, error) {
	if len(p.providers) > 0 {
		return p.providers, nil
	}
	return []string{p.name}, nil
}

func (p *testInProcProviderPlugin) GetProviderDescriptor(_ context.Context, providerName string) (*provider.Descriptor, error) {
	allowed := providerName == p.name
	for _, n := range p.providers {
		if n == providerName {
			allowed = true
			break
		}
	}
	if !allowed {
		return nil, fmt.Errorf("unknown provider: %s", providerName)
	}
	return &provider.Descriptor{
		Name:         providerName,
		DisplayName:  providerName,
		Description:  "Pooled test provider",
		APIVersion:   "v1",
		Version:      semver.MustParse(p.version),
		Category:     "system",
		Capabilities: []provider.Capability{provider.CapabilityFrom},
		Schema: &jsonschema.Schema{
			Type:       "object",
			Properties: map[string]*jsonschema.Schema{},
		},
		OutputSchemas: map[provider.Capability]*jsonschema.Schema{
			provider.CapabilityFrom: {Type: "object"},
		},
	}, nil
}

func (p *testInProcProviderPlugin) ExecuteProvider(ctx context.Context, _ string, _ map[string]any) (*provider.Output, error) {
	if p.onExec != nil {
		return p.onExec(ctx)
	}
	return &provider.Output{Data: map[string]any{"version": p.version}}, nil
}

func (p *testInProcProviderPlugin) DescribeWhatIf(_ context.Context, providerName string, _ map[string]any) (string, error) {
	return "what-if " + providerName, nil
}

func (p *testInProcProviderPlugin) ConfigureProvider(_ context.Context, _ string, _ plugin.ProviderConfig) error {
	return nil
}

func (p *testInProcProviderPlugin) ExecuteProviderStream(_ context.Context, _ string, _ map[string]any, _ func(plugin.StreamChunk)) error {
	return plugin.ErrStreamingNotSupported
}

func (p *testInProcProviderPlugin) StopProvider(_ context.Context, _ string) error {
	return nil
}

func (p *testInProcProviderPlugin) ExtractDependencies(_ context.Context, _ string, _ map[string]any) ([]string, error) {
	return nil, nil
}

func TestHandleRunProvider_VersionPoolPinsCoexistAndSyncDescriptorCache(t *testing.T) {
	t.Parallel()

	const provName = "toolkit-prov"
	cfg := &config.Config{Catalogs: []config.CatalogConfig{
		{Name: "acme", Type: config.CatalogTypeOCI, URL: "oci://acme.example.com/plugins"},
	}}
	idx := catalogindex.FromConfig(cfg)
	acmeID, ok := idx.IdentityForAlias("acme")
	require.True(t, ok)
	inAcme := plugin.WithRegistryHash(acmeID.RegistryHash())

	cacheDir := t.TempDir()
	cache := plugin.NewCache(cacheDir)
	platform := plugin.CurrentPlatform()
	cacheKey := plugin.PluginCacheKey(provName, solution.PluginKindProvider)

	pathV1, err := cache.Put(cacheKey, "1.0.0", platform, []byte("v1"), inAcme)
	require.NoError(t, err)
	pathV2, err := cache.Put(cacheKey, "2.0.0", platform, []byte("v2"), inAcme)
	require.NoError(t, err)

	fetcher := plugin.NewFetcher(plugin.FetcherConfig{
		Cache:      cache,
		Platform:   platform,
		BinaryName: "mycli",
		Logger:     logr.Discard(),
	})

	blockV1 := make(chan struct{})
	enteredV1SecondCall := make(chan struct{})
	var v1Calls int32

	// The catalog index reaches the pool's fetch via the request context only.
	poolCtx := catalogindex.WithIndex(config.WithConfig(context.Background(), cfg), idx)
	reg := provider.NewRegistry()
	poolOpts := versionPoolOpts(t, context.Background(), fetcher, reg,
		plugin.WithVersionPoolIdleTimeout(0),
		plugin.WithVersionPoolClientSpawner(func(path string, _ ...plugin.ClientOption) (*plugin.Client, error) {
			switch path {
			case pathV1:
				return plugin.NewClientFromPlugin(&testInProcProviderPlugin{
					name:    provName,
					version: "1.0.0",
					onExec: func(_ context.Context) (*provider.Output, error) {
						if n := atomic.AddInt32(&v1Calls, 1); n == 2 {
							close(enteredV1SecondCall)
							<-blockV1
						}
						return &provider.Output{Data: map[string]any{"version": "1.0.0"}}, nil
					},
				}, provName), nil
			case pathV2:
				return plugin.NewClientFromPlugin(&testInProcProviderPlugin{
					name:    provName,
					version: "2.0.0",
				}, provName), nil
			default:
				return plugin.NewClientFromPlugin(&testInProcProviderPlugin{
					name:    provName,
					version: "3.0.0",
				}, provName), nil
			}
		}),
	)

	srv, err := NewServer(append(poolOpts,
		WithServerName("mycli"),
		WithServerVersion("test"),
		WithServerConfig(cfg),
		WithServerContext(poolCtx),
	)...)
	require.NoError(t, err)
	srv.descriptorCache = plugin.NewDescriptorCache(t.TempDir(), time.Hour)
	// Unpinned requests resolve to 3.0.0 offline; exact pins keep their version.
	srv.resolvePlugins = pinnedResolver("acme", "3.0.0")

	runReq := func(ver string) (*mcp.CallToolResult, error) {
		req := mcp.CallToolRequest{}
		req.Params.Name = "run_provider"
		args := map[string]any{
			"provider": provName,
			"inputs":   map[string]any{},
		}
		if ver != "" {
			args["plugin_version"] = ver
		}
		req.Params.Arguments = args
		return srv.handleRunProvider(context.Background(), req)
	}

	// Seed a stale persisted 0.9.0 descriptor: loading 1.0.0 must invalidate it.
	require.NoError(t, srv.descriptorCache.Put(provName, provider.Descriptor{
		Name:         provName,
		DisplayName:  "Toolkit",
		APIVersion:   "v1",
		Version:      semver.MustParse("0.9.0"),
		Capabilities: []provider.Capability{provider.CapabilityFrom},
	}))

	// 1. Explicit pin to 1.0.0 invalidates the stale 0.9.0 descriptor.
	res1, err := runReq("1.0.0")
	require.NoError(t, err)
	require.False(t, res1.IsError, res1.Content[0].(mcp.TextContent).Text)
	assert.Contains(t, res1.Content[0].(mcp.TextContent).Text, `"1.0.0"`)
	assert.Nil(t, srv.descriptorCache.Get(provName), "stale persisted descriptor must be invalidated")

	// 2. While 1.0.0 is executing, a 2.0.0 request runs side by side.
	secondDone := make(chan *mcp.CallToolResult, 1)
	go func() {
		r, callErr := runReq("1.0.0")
		assert.NoError(t, callErr)
		secondDone <- r
	}()
	<-enteredV1SecondCall

	resV2, err := runReq("2.0.0")
	require.NoError(t, err)
	require.False(t, resV2.IsError, resV2.Content[0].(mcp.TextContent).Text)
	assert.Contains(t, resV2.Content[0].(mcp.TextContent).Text, `"2.0.0"`)

	close(blockV1)
	res2 := <-secondDone
	require.NotNil(t, res2)
	require.False(t, res2.IsError)
	assert.Contains(t, res2.Content[0].(mcp.TextContent).Text, `"1.0.0"`)

	// 3. A matching cached descriptor is kept across runs.
	require.NoError(t, srv.descriptorCache.Put(provName, provider.Descriptor{
		Name:         provName,
		APIVersion:   "v1",
		Version:      semver.MustParse("2.0.0"),
		Capabilities: []provider.Capability{provider.CapabilityFrom},
	}))
	resV2Again, err := runReq("2.0.0")
	require.NoError(t, err)
	require.False(t, resV2Again.IsError)
	assert.NotNil(t, srv.descriptorCache.Get(provName), "descriptor matching the acquired version must be kept")

	// 4. Unpinned run resolves to the newly cached 3.0.0.
	_, err = cache.Put(cacheKey, "3.0.0", platform, []byte("v3"), inAcme)
	require.NoError(t, err)

	resLatest, err := runReq("")
	require.NoError(t, err)
	require.False(t, resLatest.IsError, resLatest.Content[0].(mcp.TextContent).Text)
	assert.Contains(t, resLatest.Content[0].(mcp.TextContent).Text, `"3.0.0"`)
	assert.Nil(t, srv.descriptorCache.Get(provName), "descriptor must be invalidated when the acquired version changes")
}

func TestMCPAuthDiscovery_MidSessionCachedOfficialHandler(t *testing.T) {
	t.Parallel()

	var githubInstalled atomic.Bool
	authReg := auth.NewRegistry()
	authReg.SetDiscoveryFunc(func(_ context.Context) error {
		if _, ok := authReg.GetRegistered("github"); ok || !githubInstalled.Load() {
			return nil
		}
		mock := auth.NewMockHandler("github")
		mock.DisplayNameValue = "GitHub"
		mock.FlowsValue = []auth.Flow{auth.FlowDeviceCode}
		mock.CapabilitiesValue = []auth.Capability{auth.CapScopesOnLogin}
		mock.SetAuthenticated(&auth.Claims{Username: "octocat"})
		return authReg.Register(mock)
	})

	officialAuthReg := authofficial.NewRegistryFrom([]authofficial.AuthHandler{
		{Name: "github", DefaultVersion: "latest"},
	})
	ctx := authofficial.WithRegistry(context.Background(), officialAuthReg)

	srv, err := NewServer(
		WithServerName("mycli"),
		WithServerRegistry(provider.NewRegistry()),
		WithServerAuthRegistry(authReg),
		WithServerContext(ctx),
		WithServerVersion("test"),
	)
	require.NoError(t, err)

	statusReq := mcp.CallToolRequest{}
	statusReq.Params.Name = "auth_status"

	// Initially github is not cached: auth_status reports it unauthenticated
	// from static catalog metadata without failing.
	resBefore, err := srv.handleAuthStatus(context.Background(), statusReq)
	require.NoError(t, err)
	require.False(t, resBefore.IsError)
	assert.Contains(t, resBefore.Content[0].(mcp.TextContent).Text, `"authenticated":false`)

	// Simulate user running 'mycli auth login github' in a separate terminal.
	githubInstalled.Store(true)

	resAfter, err := srv.handleAuthStatus(context.Background(), statusReq)
	require.NoError(t, err)
	require.False(t, resAfter.IsError)
	textAfter := resAfter.Content[0].(mcp.TextContent).Text
	assert.Contains(t, textAfter, `"authenticated":true`)
	assert.Contains(t, textAfter, `"octocat"`)

	listReq := mcp.CallToolRequest{}
	listReq.Params.Name = "list_auth_handlers"
	listRes, err := srv.handleListAuthHandlers(context.Background(), listReq)
	require.NoError(t, err)
	require.False(t, listRes.IsError)
	assert.Contains(t, listRes.Content[0].(mcp.TextContent).Text, `"device_code"`)
}

func TestHandleRunProvider_HostVersionPinAndDefaultVersionConstraint(t *testing.T) {
	t.Parallel()

	t.Run("host provider rejects mismatched plugin_version", func(t *testing.T) {
		t.Parallel()
		reg := provider.NewRegistry()
		require.NoError(t, reg.Register(&versionMismatchProvider{
			desc: &provider.Descriptor{
				Name:         "exec",
				DisplayName:  "Exec",
				Description:  "Host exec",
				APIVersion:   "v1",
				Version:      semver.MustParse("1.0.0"),
				Capabilities: []provider.Capability{provider.CapabilityFrom},
				OutputSchemas: map[provider.Capability]*jsonschema.Schema{
					provider.CapabilityFrom: {Type: "object"},
				},
			},
		}))

		pool, poolOpts := newFakePoolServerOpts(t, reg, official.CatalogName, "2.0.0")
		srv, err := NewServer(append(poolOpts,
			WithServerName("mycli"),
			WithServerVersion("test"),
		)...)
		require.NoError(t, err)
		pool.attach(t, srv)

		req := mcp.CallToolRequest{}
		req.Params.Name = "run_provider"
		req.Params.Arguments = map[string]any{
			"provider":       "exec",
			"plugin_version": "2.0.0",
			"inputs":         map[string]any{},
		}
		res, err := srv.handleRunProvider(context.Background(), req)
		require.NoError(t, err)
		require.True(t, res.IsError)
		assert.Contains(t, res.Content[0].(mcp.TextContent).Text, "VERSION_MISMATCH")
		assert.Empty(t, pool.acquired, "host providers must not be acquired from the pool")
	})

	t.Run("unpinned official provider hands its DefaultVersion constraint to the pool", func(t *testing.T) {
		t.Parallel()
		reg := provider.NewRegistry()
		pool, poolOpts := newFakePoolServerOpts(t, reg, official.CatalogName, "1.2.0")
		customOfficial := official.NewRegistryFrom([]official.Provider{
			{Name: "constrained-scm", DefaultVersion: "^1.0.0", Capabilities: []string{"from"}},
		})
		srv, err := NewServer(append(poolOpts,
			WithServerName("mycli"),
			WithServerContext(official.WithRegistry(context.Background(), customOfficial)),
			WithServerVersion("test"),
		)...)
		require.NoError(t, err)

		var resolveCalls atomic.Int32
		srv.resolvePlugins = func(ctx context.Context, deps []solution.PluginDependency) ([]catalog.ArtifactInfo, error) {
			resolveCalls.Add(1)
			return pool.resolve(ctx, deps)
		}

		req := mcp.CallToolRequest{}
		req.Params.Name = "run_provider"
		req.Params.Arguments = map[string]any{
			"provider": "constrained-scm",
			"inputs":   map[string]any{},
		}
		for range 2 {
			res, err := srv.handleRunProvider(context.Background(), req)
			require.NoError(t, err)
			require.False(t, res.IsError, res.Content[0].(mcp.TextContent).Text)
		}

		assert.Zero(t, resolveCalls.Load(), "official deps are already catalog-bound and must not hit the resolver")
		require.Len(t, pool.acquired, 2)
		for _, deps := range pool.acquired {
			require.Len(t, deps, 1)
			assert.Equal(t, "^1.0.0", deps[0].Version, "the pool pins the DefaultVersion constraint")
			assert.Equal(t, official.CatalogName, deps[0].CatalogName())
		}
		assert.True(t, pool.composite.HasExternal("constrained-scm",
			provider.WithCatalogName(official.CatalogName),
			provider.WithRegistrationVersion(semver.MustParse("1.2.0")),
		), "the provider must be registered at the pool-pinned version")
		assert.Equal(t, 2, pool.released)
	})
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
			{Name: "github", DefaultVersion: "latest"},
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
		assert.Contains(t, resOfficial.Content[0].(mcp.TextContent).Text, "mycli plugins install github")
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

	poolOpts := versionPoolOpts(t, context.Background(),
		plugin.NewFetcher(plugin.FetcherConfig{
			Cache:  plugin.NewCache(t.TempDir()),
			Logger: logr.Discard(),
		}),
		reg,
		plugin.WithVersionPoolIdleTimeout(0),
	)

	srv, err := NewServer(append(poolOpts,
		WithServerVersion("test"),
	)...)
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
		assert.Equal(t, 1, counts["git"], "built-in provider git should match action capability")
		assert.Equal(t, "builtin", sources["git"])
		assert.Zero(t, counts["env"], "built-in provider env does not support action")
		assert.Zero(t, counts["identity"], "official provider identity does not support action")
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
		coldSrv, err := NewServer(
			WithServerName("mycli-cold-test"),
			WithServerRegistry(provider.NewRegistry()),
			WithServerVersion("test"),
		)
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

var (
	mcpEchoPluginOnce  sync.Once
	mcpEchoPluginBytes []byte
	mcpEchoPluginErr   error
)

func buildMCPEchoPluginBytes(t *testing.T) []byte {
	t.Helper()
	mcpEchoPluginOnce.Do(func() {
		projectRoot, err := filepath.Abs(filepath.Join("..", ".."))
		if err != nil {
			mcpEchoPluginErr = err
			return
		}
		tmpDir, err := os.MkdirTemp("", "scafctl-mcp-echo-*")
		if err != nil {
			mcpEchoPluginErr = err
			return
		}
		defer os.RemoveAll(tmpDir)

		binName := "scafctl-plugin-echo"
		if runtime.GOOS == "windows" {
			binName += ".exe"
		}
		binPath := filepath.Join(tmpDir, binName)

		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()

		cmd := exec.CommandContext(ctx, "go", "build", "-o", binPath, "./examples/plugins/echo/main.go")
		cmd.Dir = projectRoot
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
		if out, buildErr := cmd.CombinedOutput(); buildErr != nil {
			mcpEchoPluginErr = fmt.Errorf("building echo plugin: %w\n%s", buildErr, out)
			return
		}
		mcpEchoPluginBytes, mcpEchoPluginErr = os.ReadFile(binPath)
	})
	require.NoError(t, mcpEchoPluginErr)
	require.NotEmpty(t, mcpEchoPluginBytes)
	return mcpEchoPluginBytes
}

func TestThirdPartyPluginProviders_EndToEnd(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping compiled plugin MCP test in short mode")
	}

	echoBytes := buildMCPEchoPluginBytes(t)
	cacheHome := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cacheHome)

	// Install echo@1.0.0 and an auth-handler artifact under custom embedder binary name "mycli".
	mycliCacheDir := settings.PluginCacheDirFor("mycli")
	cache := plugin.NewCache(mycliCacheDir)
	platform := plugin.CurrentPlatform()
	_, err := cache.Put("echo", "1.0.0", platform, echoBytes)
	require.NoError(t, err)
	_, err = cache.Put(plugin.PluginCacheKey("corp-sso", solution.PluginKindAuthHandler), "1.0.0", platform, []byte("auth-bin"))
	require.NoError(t, err)

	t.Run("offline list_providers, get_provider_schema, and get_provider_output_shape without pluginPool", func(t *testing.T) {
		reg := cloneBuiltinRegistry(t)
		srv, err := NewServer(
			WithServerName("mycli"),
			WithServerRegistry(reg),
			WithServerVersion("test"),
		)
		require.NoError(t, err)
		descDir := t.TempDir()
		srv.descriptorCache = plugin.NewDescriptorCache(descDir, time.Hour)

		assert.Equal(t, "local", srv.providerSource("echo"))
		assert.Equal(t, "builtin", srv.providerSource("cel"))

		// 1. list_providers discovers echo with source="local", capabilities=["transform"], category="utility",
		//    and ignores auth-handler-corp-sso.
		listReq := mcp.CallToolRequest{}
		listReq.Params.Name = "list_providers"
		listReq.Params.Arguments = map[string]any{"capability": "transform", "category": "utility"}

		listRes, err := srv.handleListProviders(context.Background(), listReq)
		require.NoError(t, err)
		require.False(t, listRes.IsError)

		var listEnv struct {
			Items []providerItem `json:"providers"`
		}
		require.NoError(t, json.Unmarshal([]byte(listRes.Content[0].(mcp.TextContent).Text), &listEnv))
		var foundEcho *providerItem
		for i := range listEnv.Items {
			assert.NotContains(t, listEnv.Items[i].Name, "corp-sso")
			if listEnv.Items[i].Name == "echo" {
				foundEcho = &listEnv.Items[i]
			}
		}
		require.NotNil(t, foundEcho, "expected cached third-party provider 'echo' in filtered list_providers")
		assert.Equal(t, "local", foundEcho.Source)
		assert.Equal(t, "Echo Provider", foundEcho.DisplayName)
		assert.Equal(t, "1.0.0", foundEcho.Version)
		assert.Equal(t, []string{"transform"}, foundEcho.Capabilities)
		assert.Equal(t, "utility", foundEcho.Category)

		// 2. Offline get_provider_schema probes binary when descriptorCache is cold, returning source="local"
		//    and persisting into descriptorCache.
		coldDescDir := t.TempDir()
		srv.descriptorCache = plugin.NewDescriptorCache(coldDescDir, time.Hour)

		schemaReq := mcp.CallToolRequest{}
		schemaReq.Params.Name = "get_provider_schema"
		schemaReq.Params.Arguments = map[string]any{"name": "echo"}

		schemaRes, err := srv.handleGetProviderSchema(context.Background(), schemaReq)
		require.NoError(t, err)
		require.False(t, schemaRes.IsError)

		var schemaDetail map[string]any
		require.NoError(t, json.Unmarshal([]byte(schemaRes.Content[0].(mcp.TextContent).Text), &schemaDetail))
		assert.Equal(t, "echo", schemaDetail["name"])
		assert.Equal(t, "local", schemaDetail["source"])
		assert.NotNil(t, schemaDetail["schema"])

		// Verify cachedAt timestamp is preserved on subsequent warm get_provider_schema
		// and get_provider_output_shape hits (not re-written).
		cachedFile := filepath.Join(coldDescDir, "echo.json")
		beforeBytes, err := os.ReadFile(cachedFile)
		require.NoError(t, err)
		var beforeEntry struct {
			CachedAt time.Time `json:"cachedAt"`
		}
		require.NoError(t, json.Unmarshal(beforeBytes, &beforeEntry))
		require.False(t, beforeEntry.CachedAt.IsZero())

		time.Sleep(5 * time.Millisecond)
		warmSchemaRes, err := srv.handleGetProviderSchema(context.Background(), schemaReq)
		require.NoError(t, err)
		require.False(t, warmSchemaRes.IsError)
		var warmSchemaDetail map[string]any
		require.NoError(t, json.Unmarshal([]byte(warmSchemaRes.Content[0].(mcp.TextContent).Text), &warmSchemaDetail))
		assert.Equal(t, "cached", warmSchemaDetail["source"])

		// 3. Offline get_provider_output_shape reads descriptorCache without resetting cachedAt,
		//    and also works from cold binary probe when descriptorCache is cleared.
		shapeReq := mcp.CallToolRequest{}
		shapeReq.Params.Name = "get_provider_output_shape"
		shapeReq.Params.Arguments = map[string]any{"name": "echo", "capability": "transform"}

		shapeRes, err := srv.handleGetProviderOutputShape(context.Background(), shapeReq)
		require.NoError(t, err)
		require.False(t, shapeRes.IsError)

		afterBytes, err := os.ReadFile(cachedFile)
		require.NoError(t, err)
		var afterEntry struct {
			CachedAt time.Time `json:"cachedAt"`
		}
		require.NoError(t, json.Unmarshal(afterBytes, &afterEntry))
		assert.True(t, beforeEntry.CachedAt.Equal(afterEntry.CachedAt), "descriptorCache hit must not reset cachedAt")

		srv.descriptorCache = plugin.NewDescriptorCache(t.TempDir(), time.Hour)
		coldShapeRes, err := srv.handleGetProviderOutputShape(context.Background(), shapeReq)
		require.NoError(t, err)
		require.False(t, coldShapeRes.IsError)
		var shapeDetail map[string]any
		require.NoError(t, json.Unmarshal([]byte(coldShapeRes.Content[0].(mcp.TextContent).Text), &shapeDetail))
		assert.Equal(t, "echo", shapeDetail["provider"])
		assert.Equal(t, "transform", shapeDetail["capability"])
		assert.NotNil(t, shapeDetail["outputSchema"])
	})

	t.Run("pooled run_provider, get_provider_schema, DisableOfficialProviders, and enforce signature policy", func(t *testing.T) {
		// Also seed an official-catalog-attributed binary in the cache so we verify
		// DisableOfficialProviders excludes cached official binaries while serving third-party 'echo'.
		officialIdx := catalogindex.FromConfig(&config.Config{
			Catalogs: []config.CatalogConfig{
				{
					Name: config.CatalogNameOfficial,
					Type: config.CatalogTypeOCI,
					URL:  config.DefaultOfficialCatalogURL,
				},
			},
		})
		officialID, hasOffID := officialIdx.IdentityForAlias(config.CatalogNameOfficial)
		require.True(t, hasOffID)
		officialHash := officialID.RegistryHash()
		require.NotEmpty(t, officialHash)
		_, err := cache.Put("official-cached-prov", "1.0.0", platform, echoBytes, plugin.WithRegistryHash(officialHash))
		require.NoError(t, err)

		// Serve echo@1.0.0 from catalog "acme". The offline catalog fetcher keeps
		// the test off the network: anything not in the acme cache fails.
		acmeCatalog := config.CatalogConfig{Name: "acme", Type: config.CatalogTypeOCI, URL: "oci://acme.example.com/plugins"}
		acmeIdx := catalogindex.FromConfig(&config.Config{Catalogs: []config.CatalogConfig{acmeCatalog}})
		acmeID, hasAcme := acmeIdx.IdentityForAlias("acme")
		require.True(t, hasAcme)
		_, err = cache.Put("echo", "1.0.0", platform, echoBytes, plugin.WithRegistryHash(acmeID.RegistryHash()))
		require.NoError(t, err)
		newFetcher := func(sig *plugin.SignaturePolicy) *plugin.Fetcher {
			return plugin.NewFetcher(plugin.FetcherConfig{
				CatalogFetcher:  offlineCatalogFetcher{},
				Cache:           cache,
				Platform:        platform,
				BinaryName:      "mycli",
				SignaturePolicy: sig,
				Logger:          logr.Discard(),
			})
		}
		echoResolver := func(_ context.Context, deps []solution.PluginDependency) ([]catalog.ArtifactInfo, error) {
			out := make([]catalog.ArtifactInfo, len(deps))
			for i, d := range deps {
				if d.ArtifactName() != "echo" {
					return nil, &catalog.ArtifactNotFoundError{
						Reference: catalog.Reference{Kind: catalog.ArtifactKindProvider, Name: d.ArtifactName()},
						Catalog:   "acme",
					}
				}
				out[i] = catalog.ArtifactInfo{Catalog: "acme", Reference: catalog.Reference{Version: semver.MustParse("1.0.0")}}
			}
			return out, nil
		}
		serverCtx := func(cfg *config.Config) context.Context {
			return catalogindex.WithIndex(config.WithConfig(context.Background(), cfg), acmeIdx)
		}

		reg := cloneBuiltinRegistry(t)
		disabledOfficialCfg := &config.Config{
			Settings: config.Settings{DisableOfficialProviders: true},
			Catalogs: []config.CatalogConfig{acmeCatalog},
		}
		srv, err := NewServer(append(versionPoolOpts(t, context.Background(), newFetcher(nil), reg, plugin.WithVersionPoolIdleTimeout(0)),
			WithServerName("mycli"),
			WithServerConfig(disabledOfficialCfg),
			WithServerContext(serverCtx(disabledOfficialCfg)),
			WithServerVersion("test"),
		)...)
		require.NoError(t, err)
		srv.cfgReloader = nil
		srv.resolvePlugins = echoResolver
		srv.descriptorCache = plugin.NewDescriptorCache(t.TempDir(), time.Hour)

		// DisableOfficialProviders hides unloaded and cached official providers in list_providers while keeping cached third-party 'echo'.
		listReq := mcp.CallToolRequest{}
		listReq.Params.Name = "list_providers"
		listReq.Params.Arguments = map[string]any{}
		listRes, err := srv.handleListProviders(context.Background(), listReq)
		require.NoError(t, err)
		require.False(t, listRes.IsError)
		var listEnv struct {
			Items []providerItem `json:"providers"`
		}
		require.NoError(t, json.Unmarshal([]byte(listRes.Content[0].(mcp.TextContent).Text), &listEnv))
		byName := make(map[string]providerItem, len(listEnv.Items))
		for _, it := range listEnv.Items {
			byName[it.Name] = it
		}
		assert.Contains(t, byName, "echo", "cached third-party provider must remain visible when official providers are disabled")
		assert.Equal(t, "local", byName["echo"].Source)
		assert.NotContains(t, byName, "github", "unloaded official provider must be omitted when DisableOfficialProviders is true")
		assert.NotContains(t, byName, "official-cached-prov", "cached official-hash binary must be omitted when DisableOfficialProviders is true")

		// Cached official-hash binary is also blocked across schema, output shape, and run_provider when DisableOfficialProviders is true.
		offSchemaReq := mcp.CallToolRequest{}
		offSchemaReq.Params.Name = "get_provider_schema"
		offSchemaReq.Params.Arguments = map[string]any{"name": "official-cached-prov"}
		offSchemaRes, err := srv.handleGetProviderSchema(context.Background(), offSchemaReq)
		require.NoError(t, err)
		assert.True(t, offSchemaRes.IsError)

		offShapeReq := mcp.CallToolRequest{}
		offShapeReq.Params.Name = "get_provider_output_shape"
		offShapeReq.Params.Arguments = map[string]any{"name": "official-cached-prov"}
		offShapeRes, err := srv.handleGetProviderOutputShape(context.Background(), offShapeReq)
		require.NoError(t, err)
		assert.True(t, offShapeRes.IsError)

		offRunReq := mcp.CallToolRequest{}
		offRunReq.Params.Name = "run_provider"
		offRunReq.Params.Arguments = map[string]any{"provider": "official-cached-prov"}
		offRunRes, err := srv.handleRunProvider(context.Background(), offRunReq)
		require.NoError(t, err)
		assert.True(t, offRunRes.IsError)

		// Third-party 'echo' output shape succeeds under DisableOfficialProviders.
		echoShapeReq := mcp.CallToolRequest{}
		echoShapeReq.Params.Name = "get_provider_output_shape"
		echoShapeReq.Params.Arguments = map[string]any{"name": "echo", "capability": "transform"}
		echoShapeRes, err := srv.handleGetProviderOutputShape(context.Background(), echoShapeReq)
		require.NoError(t, err)
		require.False(t, echoShapeRes.IsError)

		// run_provider executes cached third-party 'echo' plugin via the pool and returns uppercase output.
		runReq := mcp.CallToolRequest{}
		runReq.Params.Name = "run_provider"
		runReq.Params.Arguments = map[string]any{
			"provider":       "echo",
			"plugin_version": "1.0.0",
			"inputs": map[string]any{
				"message":   "hello mcp",
				"uppercase": true,
			},
		}
		runRes, err := srv.handleRunProvider(context.Background(), runReq)
		require.NoError(t, err)
		require.False(t, runRes.IsError, runRes.Content[0].(mcp.TextContent).Text)
		var runOut map[string]any
		require.NoError(t, json.Unmarshal([]byte(runRes.Content[0].(mcp.TextContent).Text), &runOut))
		assert.Equal(t, "echo", runOut["provider"])
		dataMap, ok := runOut["data"].(map[string]any)
		require.True(t, ok)
		assert.Equal(t, "HELLO MCP", dataMap["echoed"])
		assert.Equal(t, "local", srv.providerSource("echo"))

		// Live get_provider_schema on now-pooled third-party provider reports source="local".
		schemaReq := mcp.CallToolRequest{}
		schemaReq.Params.Name = "get_provider_schema"
		schemaReq.Params.Arguments = map[string]any{"name": "echo"}
		schemaRes, err := srv.handleGetProviderSchema(context.Background(), schemaReq)
		require.NoError(t, err)
		require.False(t, schemaRes.IsError)
		var schemaDetail map[string]any
		require.NoError(t, json.Unmarshal([]byte(schemaRes.Content[0].(mcp.TextContent).Text), &schemaDetail))
		assert.Equal(t, "local", schemaDetail["source"])

		// Startup-scoped SignatureModeEnforce fails closed across run_provider, get_provider_schema, get_provider_output_shape, and list_providers.
		enforceCfg := &config.Config{
			Settings: config.Settings{DisableOfficialProviders: true},
			Catalogs: []config.CatalogConfig{acmeCatalog},
			Plugins: config.PluginsConfig{
				Signatures: config.PluginSignaturesConfig{
					Mode:              "enforce",
					TrustedIssuers:    []string{"https://token.actions.githubusercontent.com"},
					TrustedIdentities: []string{"https://github.com/example/*"},
				},
			},
		}
		enforceSigPol := &plugin.SignaturePolicy{
			Mode:              plugin.SignatureModeEnforce,
			TrustedIssuers:    []string{"https://token.actions.githubusercontent.com"},
			TrustedIdentities: []string{"https://github.com/example/*"},
		}
		enforceSrv, err := NewServer(append(versionPoolOpts(t, context.Background(), newFetcher(enforceSigPol), cloneBuiltinRegistry(t), plugin.WithVersionPoolIdleTimeout(0)),
			WithServerName("mycli"),
			WithServerConfig(enforceCfg),
			WithServerContext(serverCtx(enforceCfg)),
			WithServerVersion("test"),
		)...)
		require.NoError(t, err)
		enforceSrv.cfgReloader = nil
		enforceSrv.resolvePlugins = echoResolver
		enforceSrv.descriptorCache = plugin.NewDescriptorCache(t.TempDir(), time.Hour)

		enfRunRes, err := enforceSrv.handleRunProvider(context.Background(), runReq)
		require.NoError(t, err)
		assert.True(t, enfRunRes.IsError)
		assert.Contains(t, enfRunRes.Content[0].(mcp.TextContent).Text, ErrCodeLoadFailed)

		enfSchemaRes, err := enforceSrv.handleGetProviderSchema(context.Background(), schemaReq)
		require.NoError(t, err)
		assert.True(t, enfSchemaRes.IsError)
		assert.Contains(t, enfSchemaRes.Content[0].(mcp.TextContent).Text, ErrCodeNotFound)

		enfShapeRes, err := enforceSrv.handleGetProviderOutputShape(context.Background(), echoShapeReq)
		require.NoError(t, err)
		assert.True(t, enfShapeRes.IsError)
		assert.Contains(t, enfShapeRes.Content[0].(mcp.TextContent).Text, ErrCodeNotFound)

		enfListRes, err := enforceSrv.handleListProviders(context.Background(), listReq)
		require.NoError(t, err)
		require.False(t, enfListRes.IsError)
		var enfListEnv struct {
			Items []providerItem `json:"providers"`
		}
		require.NoError(t, json.Unmarshal([]byte(enfListRes.Content[0].(mcp.TextContent).Text), &enfListEnv))
		for _, it := range enfListEnv.Items {
			assert.NotEqual(t, "echo", it.Name, "unverified cached plugin must not appear in list_providers under enforce mode")
		}

		// Pool DisableExternal, a per-catalog allowlist, a fetcher signature policy,
		// and a context signature policy all deny schema/output-shape even when
		// descriptorCache holds a persisted descriptor.
		persistedDescCache := srv.descriptorCache
		require.NotNil(t, persistedDescCache.Get("echo"))
		for _, tc := range []struct {
			name    string
			fetcher *plugin.Fetcher
			opts    []plugin.Option
			ctx     context.Context
		}{
			{name: "disable external", opts: []plugin.Option{plugin.WithVersionPoolDisableExternal(true)}, ctx: context.Background()},
			{name: "allowed plugins", opts: []plugin.Option{plugin.WithVersionPoolAllowedPlugins(map[string]catalog.PluginPolicy{"acme": {Plugins: []string{"other"}}})}, ctx: context.Background()},
			{name: "fetcher signature policy", fetcher: newFetcher(enforceSigPol), ctx: context.Background()},
			{name: "context signature policy", ctx: plugin.WithSignaturePolicy(context.Background(), enforceSigPol)},
		} {
			t.Run(tc.name, func(t *testing.T) {
				restrictedSrv, sErr := NewServer(append(versionPoolOpts(t, context.Background(), tc.fetcher, cloneBuiltinRegistry(t), tc.opts...),
					WithServerName("mycli"),
					WithServerContext(tc.ctx),
					WithServerVersion("test"),
				)...)
				require.NoError(t, sErr)
				restrictedSrv.resolvePlugins = echoResolver
				restrictedSrv.descriptorCache = persistedDescCache

				rSchema, rErr := restrictedSrv.handleGetProviderSchema(context.Background(), schemaReq)
				require.NoError(t, rErr)
				assert.True(t, rSchema.IsError, rSchema.Content[0].(mcp.TextContent).Text)
				rShape, rErr := restrictedSrv.handleGetProviderOutputShape(context.Background(), echoShapeReq)
				require.NoError(t, rErr)
				assert.True(t, rShape.IsError, rShape.Content[0].(mcp.TextContent).Text)
			})
		}
	})
}
