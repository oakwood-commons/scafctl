// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package mcp

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/adrg/xdg"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/oakwood-commons/scafctl/pkg/paths"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/provider/official"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHandleListPlugins(t *testing.T) {
	t.Run("returns empty when no plugins cached", func(t *testing.T) {
		tmpDir := t.TempDir()
		t.Setenv("XDG_CACHE_HOME", tmpDir)
		xdg.Reload()

		srv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "list_plugins"
		request.Params.Arguments = map[string]any{}

		result, err := srv.handleListPlugins(context.Background(), request)
		require.NoError(t, err)
		assert.False(t, result.IsError)
		// Empty cache still returns a JSON envelope (not plain text) so strict
		// MCP clients receive a valid structuredContent record.
		text := extractJSONContent(t, result)
		var envelope struct {
			Plugins []plugin.CachedPlugin `json:"plugins"`
			Message string                `json:"message"`
		}
		require.NoError(t, json.Unmarshal([]byte(text), &envelope))
		assert.Empty(t, envelope.Plugins, "empty cache should yield an empty plugins array")
		assert.Contains(t, envelope.Message, "No cached plugins")
	})

	t.Run("returns plugins when cache populated", func(t *testing.T) {
		t.Setenv("XDG_CACHE_HOME", t.TempDir())
		xdg.Reload()

		// Create cache structure under an isolated plugin cache dir
		cacheDir := paths.PluginCacheDir()
		pluginDir := filepath.Join(cacheDir, "mcp-test-provider", "1.0.0", "linux-amd64")
		require.NoError(t, os.MkdirAll(pluginDir, 0o755))
		binPath := filepath.Join(pluginDir, "mcp-test-provider")
		require.NoError(t, os.WriteFile(binPath, []byte("binary"), 0o755))

		srv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "list_plugins"
		request.Params.Arguments = map[string]any{}

		result, err := srv.handleListPlugins(context.Background(), request)
		require.NoError(t, err)
		assert.False(t, result.IsError)

		text := result.Content[0].(mcp.TextContent).Text
		var envelope struct {
			Plugins []plugin.CachedPlugin `json:"plugins"`
		}
		require.NoError(t, json.Unmarshal([]byte(text), &envelope))
		plugins := envelope.Plugins

		// Find our test plugin in the results
		var found bool
		for _, p := range plugins {
			if p.Name == "mcp-test-provider" {
				found = true
				assert.Equal(t, "1.0.0", p.Version)
				assert.Equal(t, "linux/amd64", p.Platform)
				break
			}
		}
		assert.True(t, found, "expected mcp-test-provider in plugin list")
	})

	t.Run("dedupes to latest version by default and all_versions restores full list", func(t *testing.T) {
		t.Setenv("XDG_CACHE_HOME", t.TempDir())
		xdg.Reload()

		cacheDir := paths.PluginCacheDir()
		for _, version := range []string{"0.1.1", "0.2.0"} {
			pluginDir := filepath.Join(cacheDir, "mcp-dedup-provider", version, "linux-amd64")
			require.NoError(t, os.MkdirAll(pluginDir, 0o755))
			binPath := filepath.Join(pluginDir, "mcp-dedup-provider")
			require.NoError(t, os.WriteFile(binPath, []byte("binary"), 0o755))
		}

		srv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)

		countVersions := func(plugins []plugin.CachedPlugin) int {
			count := 0
			for _, p := range plugins {
				if p.Name == "mcp-dedup-provider" {
					count++
				}
			}
			return count
		}

		// Default: latest only.
		request := mcp.CallToolRequest{}
		request.Params.Name = "list_plugins"
		request.Params.Arguments = map[string]any{}

		result, err := srv.handleListPlugins(context.Background(), request)
		require.NoError(t, err)
		assert.False(t, result.IsError)

		text := result.Content[0].(mcp.TextContent).Text
		var envelope struct {
			Plugins []plugin.CachedPlugin `json:"plugins"`
		}
		require.NoError(t, json.Unmarshal([]byte(text), &envelope))
		assert.Equal(t, 1, countVersions(envelope.Plugins), "default should dedupe to latest version only")
		for _, p := range envelope.Plugins {
			if p.Name == "mcp-dedup-provider" {
				assert.Equal(t, "0.2.0", p.Version)
			}
		}

		// all_versions=true: full listing restored.
		requestAll := mcp.CallToolRequest{}
		requestAll.Params.Name = "list_plugins"
		requestAll.Params.Arguments = map[string]any{"all_versions": true}

		resultAll, err := srv.handleListPlugins(context.Background(), requestAll)
		require.NoError(t, err)
		assert.False(t, resultAll.IsError)

		textAll := resultAll.Content[0].(mcp.TextContent).Text
		var envelopeAll struct {
			Plugins []plugin.CachedPlugin `json:"plugins"`
		}
		require.NoError(t, json.Unmarshal([]byte(textAll), &envelopeAll))
		assert.Equal(t, 2, countVersions(envelopeAll.Plugins), "all_versions=true should return every cached version")
	})

	t.Run("strips auth-handler prefix, emits kind, filters by kind, and honors embedder server name", func(t *testing.T) {
		tmpDir := t.TempDir()
		t.Setenv("XDG_CACHE_HOME", tmpDir)
		xdg.Reload()
		t.Cleanup(xdg.Reload)

		// Seed default scafctl cache with a decoy plugin that must not leak into mycli.
		scafctlCache := settings.PluginCacheDirFor("scafctl")
		_, err := plugin.NewCache(scafctlCache).Put("decoy-provider", "1.0.0", "linux/amd64", []byte("decoy"))
		require.NoError(t, err)

		// Seed embedder mycli cache with both provider and auth-handler plugins.
		mycliCache := settings.PluginCacheDirFor("mycli")
		_, err = plugin.NewCache(mycliCache).Put("github", "0.5.0", "linux/amd64", []byte("prov"))
		require.NoError(t, err)
		_, err = plugin.NewCache(mycliCache).Put("auth-handler-entra", "0.4.0", "linux/amd64", []byte("auth"))
		require.NoError(t, err)

		srv, err := NewServer(WithServerVersion("test"), WithServerName("mycli"))
		require.NoError(t, err)

		reqAll := mcp.CallToolRequest{}
		reqAll.Params.Name = "list_plugins"
		reqAll.Params.Arguments = map[string]any{}

		resAll, err := srv.handleListPlugins(context.Background(), reqAll)
		require.NoError(t, err)
		assert.False(t, resAll.IsError)

		var envAll struct {
			Plugins []cachedPluginEntry `json:"plugins"`
		}
		require.NoError(t, json.Unmarshal([]byte(extractJSONContent(t, resAll)), &envAll))
		require.Len(t, envAll.Plugins, 2)
		assert.Equal(t, "entra", envAll.Plugins[0].Name)
		assert.Equal(t, "auth-handler", envAll.Plugins[0].Kind)
		assert.Equal(t, "github", envAll.Plugins[1].Name)
		assert.Equal(t, "provider", envAll.Plugins[1].Kind)

		// Filter kind=auth-handler
		reqAuth := mcp.CallToolRequest{}
		reqAuth.Params.Name = "list_plugins"
		reqAuth.Params.Arguments = map[string]any{"kind": "auth-handler"}
		resAuth, err := srv.handleListPlugins(context.Background(), reqAuth)
		require.NoError(t, err)
		assert.False(t, resAuth.IsError)

		var envAuth struct {
			Plugins []cachedPluginEntry `json:"plugins"`
		}
		require.NoError(t, json.Unmarshal([]byte(extractJSONContent(t, resAuth)), &envAuth))
		require.Len(t, envAuth.Plugins, 1)
		assert.Equal(t, "entra", envAuth.Plugins[0].Name)
		assert.Equal(t, "auth-handler", envAuth.Plugins[0].Kind)

		// Invalid kind returns structured error
		reqBad := mcp.CallToolRequest{}
		reqBad.Params.Name = "list_plugins"
		reqBad.Params.Arguments = map[string]any{"kind": "invalid"}
		resBad, err := srv.handleListPlugins(context.Background(), reqBad)
		require.NoError(t, err)
		assert.True(t, resBad.IsError)
	})
}

func TestHandleGetPluginCachePath(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", tmpDir)
	xdg.Reload()
	t.Cleanup(xdg.Reload)

	srv, err := NewServer(WithServerVersion("test"), WithServerName("mycli"))
	require.NoError(t, err)

	request := mcp.CallToolRequest{}
	request.Params.Name = "get_plugin_cache_path"
	request.Params.Arguments = map[string]any{}

	result, err := srv.handleGetPluginCachePath(context.Background(), request)
	require.NoError(t, err)
	assert.False(t, result.IsError)

	text := result.Content[0].(mcp.TextContent).Text
	assert.Equal(t, settings.PluginCacheDirFor("mycli"), text)
}

func TestHandleListOfficialProviders(t *testing.T) {
	t.Run("returns default official providers when no registry in context", func(t *testing.T) {
		srv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "list_official_providers"
		request.Params.Arguments = map[string]any{}

		result, err := srv.handleListOfficialProviders(context.Background(), request)
		require.NoError(t, err)
		assert.False(t, result.IsError)

		text := result.Content[0].(mcp.TextContent).Text
		var envelope struct {
			Items []officialProviderItem `json:"providers"`
		}
		require.NoError(t, json.Unmarshal([]byte(text), &envelope))
		items := envelope.Items

		// Should contain all the default official providers
		assert.Len(t, items, len(official.DefaultProviders()))

		// Verify they are sorted alphabetically
		names := make([]string, len(items))
		for i, item := range items {
			names[i] = item.Name
		}
		assert.Equal(t, "cosign", names[0])
		assert.Contains(t, names, "oci")
		assert.Equal(t, "sleep", names[len(names)-1])

		// Verify structure
		for _, item := range items {
			assert.NotEmpty(t, item.Name)
			assert.NotEmpty(t, item.CatalogRef)
			assert.NotEmpty(t, item.DefaultVersion)
		}
	})

	t.Run("uses registry from context when available", func(t *testing.T) {
		customProviders := []official.Provider{
			{Name: "custom-one", CatalogRef: "custom-one", DefaultVersion: "^2.0.0"},
			{Name: "custom-two", CatalogRef: "my-custom-two", DefaultVersion: "latest"},
		}
		reg := official.NewRegistryFrom(customProviders)
		ctx := official.WithRegistry(context.Background(), reg)

		srv, err := NewServer(WithServerVersion("test"), WithServerContext(ctx))
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "list_official_providers"
		request.Params.Arguments = map[string]any{}

		result, err := srv.handleListOfficialProviders(context.Background(), request)
		require.NoError(t, err)
		assert.False(t, result.IsError)

		text := result.Content[0].(mcp.TextContent).Text
		var envelope struct {
			Items []officialProviderItem `json:"providers"`
		}
		require.NoError(t, json.Unmarshal([]byte(text), &envelope))
		items := envelope.Items

		assert.Len(t, items, 2)
		assert.Equal(t, "custom-one", items[0].Name)
		assert.Equal(t, "custom-one", items[0].CatalogRef)
		assert.Equal(t, "^2.0.0", items[0].DefaultVersion)
		assert.Equal(t, "custom-two", items[1].Name)
		assert.Equal(t, "my-custom-two", items[1].CatalogRef)
	})

	t.Run("returns default official providers including cosign and oci for custom embedder binary name", func(t *testing.T) {
		srv, err := NewServer(WithServerName("mycli"), WithServerVersion("test"))
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "list_official_providers"
		request.Params.Arguments = map[string]any{}

		result, err := srv.handleListOfficialProviders(context.Background(), request)
		require.NoError(t, err)
		assert.False(t, result.IsError)

		text := result.Content[0].(mcp.TextContent).Text
		var envelope struct {
			Items []officialProviderItem `json:"providers"`
		}
		require.NoError(t, json.Unmarshal([]byte(text), &envelope))

		gotNames := make([]string, len(envelope.Items))
		for i, item := range envelope.Items {
			gotNames[i] = item.Name
		}
		assert.Equal(t, official.NewRegistry().Names(), gotNames)
		assert.Contains(t, gotNames, "cosign")
		assert.Contains(t, gotNames, "oci")
	})
}

func TestHandleGetSignaturePolicy(t *testing.T) {
	t.Run("returns off mode with no config", func(t *testing.T) {
		srv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "get_signature_policy"
		request.Params.Arguments = map[string]any{}

		result, err := srv.handleGetSignaturePolicy(context.Background(), request)
		require.NoError(t, err)
		assert.False(t, result.IsError)

		text := result.Content[0].(mcp.TextContent).Text
		var resp signaturePolicyResponse
		require.NoError(t, json.Unmarshal([]byte(text), &resp))

		assert.Equal(t, "off", resp.Mode)
		assert.Empty(t, resp.TrustedIssuers)
		assert.Empty(t, resp.TrustedIdentities)
		// Without cosign build tag, cosignAvailable should be false.
		assert.False(t, resp.CosignAvailable)
	})

	t.Run("returns policy from context", func(t *testing.T) {
		policy := &plugin.SignaturePolicy{
			Mode:              plugin.SignatureModeEnforce,
			TrustedIssuers:    []string{"https://token.actions.githubusercontent.com"},
			TrustedIdentities: []string{"https://github.com/oakwood-commons/*"},
		}
		ctx := plugin.WithSignaturePolicy(context.Background(), policy)

		srv, err := NewServer(WithServerVersion("test"), WithServerContext(ctx))
		require.NoError(t, err)

		request := mcp.CallToolRequest{}
		request.Params.Name = "get_signature_policy"
		request.Params.Arguments = map[string]any{}

		result, err := srv.handleGetSignaturePolicy(context.Background(), request)
		require.NoError(t, err)
		assert.False(t, result.IsError)

		text := result.Content[0].(mcp.TextContent).Text
		var resp signaturePolicyResponse
		require.NoError(t, json.Unmarshal([]byte(text), &resp))

		assert.Equal(t, "enforce", resp.Mode)
		assert.Equal(t, []string{"https://token.actions.githubusercontent.com"}, resp.TrustedIssuers)
		assert.Equal(t, []string{"https://github.com/oakwood-commons/*"}, resp.TrustedIdentities)
	})
}
