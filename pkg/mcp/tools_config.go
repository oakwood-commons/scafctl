// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package mcp

import (
	"context"
	"fmt"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/paths"
)

// registerConfigTools registers configuration-related MCP tools.
func (s *Server) registerConfigTools() {
	getConfigTool := mcp.NewTool("get_config",
		mcp.WithDescription(fmt.Sprintf("Return the current %s configuration. Shows catalogs, settings, logging, telemetry, HTTP client, CEL, goTemplate, resolver, action, auth, build, discovery, plugins, providers, kube, and apiServer configuration. Use the optional 'section' parameter to retrieve only a specific section. Sensitive fields (client secrets, tokens, static headers) are redacted.", s.name)),
		mcp.WithTitleAnnotation("Get Configuration"),
		mcp.WithToolIcons(toolIcons["config"]),
		mcp.WithReadOnlyHintAnnotation(true),
		mcp.WithDestructiveHintAnnotation(false),
		mcp.WithIdempotentHintAnnotation(true),
		mcp.WithOpenWorldHintAnnotation(false),
		mcp.WithRawOutputSchema(outputSchemaGetConfig),
		mcp.WithString("section",
			mcp.Description("Optional section to retrieve: 'catalogs', 'settings', 'logging', 'telemetry', 'httpClient', 'cel', 'goTemplate', 'resolver', 'action', 'auth', 'build', 'discovery', 'plugins', 'providers', 'kube', 'apiServer'. Omit to return the full configuration."),
		),
	)
	s.addTool(getConfigTool, s.handleGetConfig)

	getConfigPathsTool := mcp.NewTool("get_config_paths",
		mcp.WithDescription(fmt.Sprintf("Return all XDG-compliant filesystem paths used by %s. Shows config, data, cache, state, catalog, secrets, plugins, fingerprints, provider-schemas, runtime, and build-cache directories. Useful for debugging path issues, finding where configuration or cached data is stored, and understanding the filesystem layout.", s.name)),
		mcp.WithTitleAnnotation("Get Config Paths"),
		mcp.WithToolIcons(toolIcons["config"]),
		mcp.WithReadOnlyHintAnnotation(true),
		mcp.WithDestructiveHintAnnotation(false),
		mcp.WithIdempotentHintAnnotation(true),
		mcp.WithOpenWorldHintAnnotation(false),
		mcp.WithRawOutputSchema(outputSchemaGetConfigPaths),
	)
	s.addTool(getConfigPathsTool, s.handleGetConfigPaths)
}

// handleGetConfig returns the current configuration (with sensitive fields redacted).
func (s *Server) handleGetConfig(_ context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	cfg := s.resolveConfig()
	if cfg == nil {
		return newStructuredError(ErrCodeConfigError, "no configuration available",
			WithSuggestion(fmt.Sprintf("Run '%s config init' to create a default configuration", s.name)),
			WithRelatedTools("get_config_paths"),
		), nil
	}

	sanitized := config.SanitizeConfig(cfg)
	section := request.GetString("section", "")

	if section == "" {
		return mcp.NewToolResultJSON(sanitized)
	}

	// Return just the requested section
	validSections := map[string]any{
		"catalogs":   sanitized.Catalogs,
		"settings":   sanitized.Settings,
		"logging":    sanitized.Logging,
		"telemetry":  sanitized.Telemetry,
		"httpClient": sanitized.HTTPClient,
		"cel":        sanitized.CEL,
		"goTemplate": sanitized.GoTemplate,
		"resolver":   sanitized.Resolver,
		"action":     sanitized.Action,
		"auth":       sanitized.Auth,
		"build":      sanitized.Build,
		"discovery":  sanitized.Discovery,
		"plugins":    sanitized.Plugins,
		"providers":  cfg.Providers.EffectiveView(),
		"kube":       sanitized.Kube,
		"apiServer":  sanitized.APIServer,
	}

	sectionData, ok := validSections[section]
	if !ok {
		validNames := make([]string, 0, len(validSections))
		for k := range validSections {
			validNames = append(validNames, k)
		}
		return newStructuredError(ErrCodeInvalidInput, fmt.Sprintf("unknown section %q. Valid sections: %v", section, validNames),
			WithField("section"),
			WithSuggestion("Omit the section parameter to get the full config"),
		), nil
	}

	return mcp.NewToolResultJSON(map[string]any{
		"section": section,
		"data":    sectionData,
	})
}

// handleGetConfigPaths returns all XDG-compliant filesystem paths used by the configured application.
func (s *Server) handleGetConfigPaths(_ context.Context, _ mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	type pathEntry struct {
		Name        string `json:"name"`
		Path        string `json:"path"`
		Description string `json:"description"`
		XDGVariable string `json:"xdgVariable"`
	}

	entries := []pathEntry{
		{Name: "config", Path: paths.ConfigDirFor(s.name), Description: "Configuration files (config.yaml)", XDGVariable: "XDG_CONFIG_HOME"},
		{Name: "data", Path: paths.DataDirFor(s.name), Description: "Application data", XDGVariable: "XDG_DATA_HOME"},
		{Name: "cache", Path: paths.CacheDirFor(s.name), Description: "Cache root", XDGVariable: "XDG_CACHE_HOME"},
		{Name: "catalog", Path: paths.CatalogDirFor(s.name), Description: "Local artifact catalogs", XDGVariable: "XDG_DATA_HOME"},
		{Name: "secrets", Path: paths.SecretsDirPathFor(s.name), Description: "Credential storage", XDGVariable: "XDG_DATA_HOME"},
		{Name: "httpCache", Path: paths.HTTPCacheDirFor(s.name), Description: "HTTP response cache", XDGVariable: "XDG_CACHE_HOME"},
		{Name: "buildCache", Path: paths.BuildCacheDirFor(s.name), Description: "Build cache for solutions", XDGVariable: "XDG_CACHE_HOME"},
		{Name: "fingerprints", Path: paths.FingerprintCacheDirFor(s.name), Description: "Action fingerprint cache", XDGVariable: "XDG_CACHE_HOME"},
		{Name: "plugins", Path: paths.PluginCacheDirFor(s.name), Description: "Plugin cache", XDGVariable: "XDG_CACHE_HOME"},
		{Name: "providerSchemas", Path: paths.ProviderSchemaCacheDirFor(s.name), Description: "Cached provider descriptor schemas for offline access", XDGVariable: "XDG_CACHE_HOME"},
		{Name: "runtime", Path: paths.RuntimeDirFor(s.name), Description: "Runtime sockets and pipes", XDGVariable: "XDG_RUNTIME_DIR"},
	}

	return mcp.NewToolResultJSON(map[string]any{
		"paths": entries,
		"count": len(entries),
	})
}
