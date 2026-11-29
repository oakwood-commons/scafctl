// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package integration

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegration_GetAuthHandlerAndTokenSubcommands(t *testing.T) {
	tmpDir := t.TempDir()
	xdgConfig := filepath.Join(tmpDir, "config")
	xdgCache := filepath.Join(tmpDir, "cache")
	xdgData := filepath.Join(tmpDir, "data")
	require.NoError(t, os.MkdirAll(xdgConfig, 0o700))

	configPath := filepath.Join(xdgConfig, "config.yaml")
	configYAML := `settings:
  requireSecureKeyring: false
auth:
  customOAuth2:
    - name: gitlab-sso
      displayName: GitLab SSO
      authorizeUrl: https://gitlab.example.com/oauth/authorize
      tokenUrl: https://gitlab.example.com/oauth/token
      clientId: test-client
  handlers:
    pinned-vault:
      plugin:
        ref: vault-auth
        version: "^1.0.0"
`
	require.NoError(t, os.WriteFile(configPath, []byte(configYAML), 0o600))

	// Seed a cached third-party auth-handler binary and warm static metadata cache
	// under xdgCache/scafctl/ so listing never spawns the stub binary.
	pluginCache := plugin.NewCache(filepath.Join(xdgCache, "scafctl", "plugins"))
	cacheKey := plugin.PluginCacheKey("custom-idp", solution.PluginKindAuthHandler)
	cachedBinPath, err := pluginCache.Put(cacheKey, "0.4.0", plugin.CurrentPlatform(), []byte("#!/bin/sh\nexit 1\n"))
	require.NoError(t, err)

	infoCache := plugin.NewAuthHandlerInfoCache(filepath.Join(xdgCache, "scafctl", "auth-handler-schemas"), 0)
	require.NoError(t, infoCache.PutForBinary("custom-idp", cachedBinPath, plugin.AuthHandlerInfo{
		Name:         "custom-idp",
		DisplayName:  "Custom IDP Plugin",
		Flows:        []auth.Flow{auth.FlowDeviceCode},
		Capabilities: []auth.Capability{auth.CapHostname},
	}))

	env := map[string]string{
		"XDG_CONFIG_HOME":     xdgConfig,
		"XDG_CACHE_HOME":      xdgCache,
		"XDG_DATA_HOME":       xdgData,
		"SCAFCTL_SECRETS_KEY": "integration-test-key",
	}

	// 1. 'get auth-handler', 'get auth-handlers', 'get ah', and 'auth handlers' return matching handler sets.
	for _, subArgs := range [][]string{
		{"get", "auth-handler", "-o", "json"},
		{"get", "auth-handlers", "-o", "json"},
		{"get", "ah", "-o", "json"},
		{"auth", "handlers", "-o", "json"},
	} {
		args := append([]string{"--config", configPath}, subArgs...)
		stdout, stderr, exitCode := runScafctlWithEnv(t, env, args...)
		require.Equal(t, 0, exitCode, "args=%v stderr=%s", subArgs, stderr)

		var rows []map[string]any
		require.NoError(t, json.Unmarshal([]byte(stdout), &rows), "args=%v stdout=%s", subArgs, stdout)
		byName := make(map[string]map[string]any, len(rows))
		for _, r := range rows {
			byName[r["name"].(string)] = r
		}

		// Custom OAuth2 handler
		require.Contains(t, byName, "gitlab-sso")
		assert.Equal(t, "custom-oauth2", byName["gitlab-sso"]["source"])
		assert.Equal(t, "installed", byName["gitlab-sso"]["status"])

		// Cached third-party plugin handler (served from AuthHandlerInfoCache without spawning binary)
		require.Contains(t, byName, "custom-idp")
		assert.Equal(t, "plugin", byName["custom-idp"]["source"])
		assert.Equal(t, "installed", byName["custom-idp"]["status"])
		assert.Equal(t, "Custom IDP Plugin", byName["custom-idp"]["displayName"])
		assert.Equal(t, "0.4.0", byName["custom-idp"]["version"])
		assert.Equal(t, "device_code", byName["custom-idp"]["flows"])

		// Uncached config-pinned handler
		require.Contains(t, byName, "pinned-vault")
		assert.Equal(t, "config", byName["pinned-vault"]["source"])
		assert.Equal(t, "available", byName["pinned-vault"]["status"])

		// Official uncached handlers
		require.Contains(t, byName, "github")
		assert.Equal(t, "catalog", byName["github"]["source"])
		assert.Equal(t, "available", byName["github"]["status"])
	}

	// 2. Single-handler detail for installed and config-pinned available handlers, plus -w filter and -o quiet.
	stdout, stderr, exitCode := runScafctlWithEnv(t, env, "--config", configPath, "get", "auth-handler", "pinned-vault", "-o", "json")
	require.Equal(t, 0, exitCode, "stderr=%s", stderr)
	var pinnedDetail map[string]any
	require.NoError(t, json.Unmarshal([]byte(stdout), &pinnedDetail))
	assert.Equal(t, "config", pinnedDetail["source"])
	assert.Equal(t, "available", pinnedDetail["status"])

	stdout, stderr, exitCode = runScafctlWithEnv(t, env, "--config", configPath, "get", "auth-handlers", "-w", `_.source == "config"`, "-o", "json")
	require.Equal(t, 0, exitCode, "stderr=%s", stderr)
	var filtered []map[string]any
	require.NoError(t, json.Unmarshal([]byte(stdout), &filtered))
	require.Len(t, filtered, 1)
	assert.Equal(t, "pinned-vault", filtered[0]["name"])

	stdout, stderr, exitCode = runScafctlWithEnv(t, env, "--config", configPath, "get", "auth-handlers", "-o", "quiet")
	require.Equal(t, 0, exitCode, "stderr=%s", stderr)
	assert.Empty(t, stdout)

	// 3. 'scafctl auth list' is removed and exits non-zero.
	_, stderr, exitCode = runScafctlWithEnv(t, env, "--config", configPath, "auth", "list")
	assert.NotEqual(t, 0, exitCode)
	assert.Contains(t, stderr, "unknown command")

	// 4. 'auth token list', 'auth token ls', 'auth tokens list', 'auth token purge', and 'auth token get --help' succeed.
	for _, subArgs := range [][]string{
		{"auth", "token", "list", "gitlab-sso", "-o", "json"},
		{"auth", "token", "ls", "gitlab-sso", "-o", "json"},
		{"auth", "tokens", "list", "gitlab-sso", "-o", "json"},
	} {
		args := append([]string{"--config", configPath}, subArgs...)
		stdout, stderr, exitCode = runScafctlWithEnv(t, env, args...)
		require.Equal(t, 0, exitCode, "args=%v stderr=%s", subArgs, stderr)
		assert.Equal(t, "[]\n", stdout)
	}

	stdout, stderr, exitCode = runScafctlWithEnv(t, env, "--config", configPath, "auth", "token", "purge", "gitlab-sso", "-o", "json")
	require.Equal(t, 0, exitCode, "stderr=%s", stderr)
	assert.Contains(t, stdout, `"totalPurged": 0`)

	stdout, stderr, exitCode = runScafctlWithEnv(t, env, "--config", configPath, "auth", "token", "get", "--help")
	require.Equal(t, 0, exitCode, "stderr=%s", stderr)
	assert.Contains(t, stdout, "get <handler>")
}
