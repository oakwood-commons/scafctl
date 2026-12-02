// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package mcp

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/paths"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestEmbedderVersionTelemetrySectionAndSubcommandHelp(t *testing.T) {
	origApp := paths.AppName()
	t.Cleanup(func() {
		paths.SetAppName(origApp)
	})

	tmpDir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(tmpDir, "config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(tmpDir, "data"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(tmpDir, "cache"))

	cfgPath := filepath.Join(tmpDir, "config", "acme", "config.yaml")
	require.NoError(t, os.MkdirAll(filepath.Dir(cfgPath), 0o700))
	require.NoError(t, os.WriteFile(cfgPath, []byte(`
telemetry:
  endpoint: https://otel.example.com
  protocol: http/protobuf
  headers:
    X-Collector-Secret: super-secret-header
`), 0o600))

	mgrOpts := []config.ManagerOption{
		config.WithAppName("acme"),
		config.WithEnvPrefix("ACME"),
		config.WithDisableOfficialCatalog(true),
	}
	loadedCfg, err := config.NewManager(cfgPath, mgrOpts...).Load()
	require.NoError(t, err)

	run := settings.NewCliParams()
	run.BinaryName = "acme"
	run.EmbedderVersion = "2.9.0"
	run.CommandPrefix = []string{"platform"}

	ctx := settings.IntoContext(context.Background(), run)
	ctx = config.WithConfig(ctx, loadedCfg)
	ctx = config.WithManagerOptions(ctx, mgrOpts)

	// Mount a simulated scafctl subtree ("platform") under parent CLI ("acme").
	parentCmd := &cobra.Command{Use: "acme"}
	platformCmd := &cobra.Command{Use: "platform", Short: "Platform workflow engine"}
	platformCmd.PersistentFlags().String("config", cfgPath, "")
	runCmd := &cobra.Command{Use: "run", Short: "Run solutions"}
	runSolCmd := &cobra.Command{Use: "solution", Short: "Execute a solution"}
	runCmd.AddCommand(runSolCmd)
	platformCmd.AddCommand(runCmd)
	parentCmd.AddCommand(platformCmd)

	srv, err := NewServer(
		WithServerName("acme"),
		WithServerVersion("2.9.0"),
		WithServerContext(ctx),
		WithServerConfig(loadedCfg),
		WithRootCommand(platformCmd),
		WithServerLogger(logr.Discard()),
	)
	require.NoError(t, err)

	// 1. Info() and get_version emit both embedder version and engineVersion.
	infoBytes, err := srv.Info()
	require.NoError(t, err)
	var info map[string]any
	require.NoError(t, json.Unmarshal(infoBytes, &info))
	assert.Equal(t, "acme", info["name"])
	assert.Equal(t, "2.9.0", info["version"])
	assert.Equal(t, settings.EngineVersion(), info["engineVersion"])

	verRes, err := srv.handleGetVersion(ctx, mcp.CallToolRequest{})
	require.NoError(t, err)
	verText := verRes.Content[0].(mcp.TextContent).Text
	var verPayload map[string]any
	require.NoError(t, json.Unmarshal([]byte(verText), &verPayload))
	assert.Equal(t, "2.9.0", verPayload["version"])
	assert.Equal(t, settings.EngineVersion(), verPayload["engineVersion"])

	// 2. get_openapi_spec stamps embedder version in info.version.
	apiRes, err := srv.handleGetOpenAPISpec(ctx, mcp.CallToolRequest{})
	require.NoError(t, err)
	var apiPayload map[string]any
	require.NoError(t, json.Unmarshal([]byte(apiRes.Content[0].(mcp.TextContent).Text), &apiPayload))
	assert.Equal(t, "2.9.0", apiPayload["info"].(map[string]any)["version"])

	// 3. get_config(section="telemetry") returns sanitized telemetry with redacted headers.
	cfgReq := mcp.CallToolRequest{}
	cfgReq.Params.Arguments = map[string]any{"section": "telemetry"}
	cfgRes, err := srv.handleGetConfig(ctx, cfgReq)
	require.NoError(t, err)
	rawCfgJSON := cfgRes.Content[0].(mcp.TextContent).Text
	assert.NotContains(t, rawCfgJSON, "super-secret-header")
	assert.Contains(t, rawCfgJSON, config.RedactedValue)

	// 4. get_config_paths scopes directories to s.name ("acme") even if global paths.AppName() is "scafctl".
	paths.SetAppName("scafctl")
	pathsRes, err := srv.handleGetConfigPaths(ctx, mcp.CallToolRequest{})
	require.NoError(t, err)
	assert.Contains(t, pathsRes.Content[0].(mcp.TextContent).Text, "acme")

	// 5. Subcommand-mounted get_command_help finds "run solution" inside platformCmd.
	helpReq := mcp.CallToolRequest{}
	helpReq.Params.Arguments = map[string]any{"command": "run solution"}
	helpRes, err := srv.handleGetCommandHelp(ctx, helpReq)
	require.NoError(t, err)
	assert.False(t, helpRes.IsError)
	assert.Contains(t, helpRes.Content[0].(mcp.TextContent).Text, "Execute a solution")

	// 6. Expired configReloader TTL reloads with embedder ManagerOptions intact (official catalog stays disabled).
	srv.cfgReloader.ttl = 0
	srv.cfgReloader.loadedAt = time.Now().Add(-time.Minute)
	reloaded := srv.ResolveConfig()
	require.NotNil(t, reloaded)
	assert.True(t, reloaded.Settings.DisableOfficialCatalog)
	_, hasOfficial := reloaded.GetCatalog(config.CatalogNameOfficial)
	assert.False(t, hasOfficial)
}
