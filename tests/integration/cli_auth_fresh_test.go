// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package integration

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegration_AuthFreshInstallDayOne(t *testing.T) {
	t.Parallel()

	root := findProjectRoot()
	tmpDir := t.TempDir()
	homeDir := filepath.Join(tmpDir, "home")
	xdgCache := filepath.Join(tmpDir, "cache")
	xdgConfig := filepath.Join(tmpDir, "config")
	xdgData := filepath.Join(tmpDir, "data")
	xdgRuntime := filepath.Join(tmpDir, "run")
	dockerDir := filepath.Join(tmpDir, "docker")
	for _, dir := range []string{homeDir, xdgCache, xdgConfig, xdgData, xdgRuntime, dockerDir} {
		require.NoError(t, os.MkdirAll(dir, 0o700))
	}

	unset := []string{
		"SCAFCTL_CONFIG",
		"SCAFCTL_AUTH_PROFILE",
		"AZURE_CLIENT_ID",
		"AZURE_TENANT_ID",
		"AZURE_CLIENT_SECRET",
		"AZURE_FEDERATED_TOKEN_FILE",
		"AZURE_FEDERATED_TOKEN",
		"GITHUB_TOKEN",
		"GH_TOKEN",
		"GOOGLE_APPLICATION_CREDENTIALS",
		"GOOGLE_EXTERNAL_ACCOUNT",
		"GOOGLE_CLOUD_PROJECT",
	}

	env := map[string]string{
		"HOME":                           homeDir,
		"USERPROFILE":                    homeDir,
		"XDG_CACHE_HOME":                 xdgCache,
		"XDG_CONFIG_HOME":                xdgConfig,
		"XDG_DATA_HOME":                  xdgData,
		"XDG_RUNTIME_DIR":                xdgRuntime,
		"DOCKER_CONFIG":                  dockerDir,
		"NO_COLOR":                       "1",
		"DBUS_SESSION_BUS_ADDRESS":       "unix:path=/nonexistent/scafctl-test-no-dbus",
		"SCAFCTL_SECRET_KEY":             "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=",
		"SCAFCTL_REQUIRE_SECURE_KEYRING": "false",
	}

	// 1. get auth-handlers lists official available handlers offline.
	stdout, stderr, code := runScafctlIsolatedEnv(t, unset, env, "get", "auth-handlers")
	require.Equal(t, 0, code, "stderr: %s", stderr)
	assert.Contains(t, stdout, "entra")
	assert.Contains(t, stdout, "github")

	stdout, stderr, code = runScafctlIsolatedEnv(t, unset, env, "get", "auth-handlers", "-o", "json")
	require.Equal(t, 0, code, "stderr: %s", stderr)
	var handlerRows []map[string]any
	require.NoError(t, json.Unmarshal([]byte(stdout), &handlerRows))
	byName := make(map[string]map[string]any, len(handlerRows))
	for _, r := range handlerRows {
		name, _ := r["name"].(string)
		byName[name] = r
	}
	for _, want := range []string{"entra", "gcp", "github", "openshift"} {
		require.Contains(t, byName, want)
		assert.Equal(t, "available", byName[want]["status"])
		assert.Equal(t, "catalog", byName[want]["source"])
	}

	// 2. auth status renders clean EmptyState on fresh install with zero plugin downloads.
	stdout, stderr, code = runScafctlIsolatedEnv(t, unset, env, "auth", "status")
	require.Equal(t, 0, code, "stderr: %s", stderr)
	assert.Empty(t, stdout)
	assert.Contains(t, stderr, "No active authentication sessions.")
	assert.Contains(t, stderr, "Available handlers: entra, gcp, github, openshift -- run 'scafctl auth login <handler>' to sign in.")

	pluginEntries, _ := os.ReadDir(filepath.Join(xdgCache, "scafctl", "plugins"))
	assert.Empty(t, pluginEntries, "auth status must not download auth-handler plugins")

	// 3. auth status -o json emits [] with empty stderr.
	stdout, stderr, code = runScafctlIsolatedEnv(t, unset, env, "auth", "status", "-o", "json")
	require.Equal(t, 0, code, "stderr: %s", stderr)
	assert.Equal(t, "[]\n", stdout)
	assert.Empty(t, stderr)

	// 4. auth status -o quiet emits nothing on stdout or stderr.
	stdout, stderr, code = runScafctlIsolatedEnv(t, unset, env, "auth", "status", "-o", "quiet")
	require.Equal(t, 0, code, "stderr: %s", stderr)
	assert.Empty(t, stdout)
	assert.Empty(t, stderr)

	// 5. auth status --exit-code fails non-zero while still rendering EmptyState.
	stdout, stderr, code = runScafctlIsolatedEnv(t, unset, env, "auth", "status", "--exit-code")
	assert.Equal(t, 1, code)
	assert.Empty(t, stdout)
	assert.Contains(t, stderr, "No active authentication sessions.")

	// 6. auth diagnose succeeds on fresh install and reports info for uninstalled registry.
	_, stderr, code = runScafctlIsolatedEnv(t, unset, env, "auth", "diagnose")
	require.Equal(t, 0, code, "stderr: %s", stderr)

	stdout, stderr, code = runScafctlIsolatedEnv(t, unset, env, "auth", "diagnose", "-o", "json")
	require.Equal(t, 0, code, "stderr: %s", stderr)
	var diagRows []map[string]any
	require.NoError(t, json.Unmarshal([]byte(stdout), &diagRows))
	foundRegistryCheck := false
	for _, r := range diagRows {
		if r["check"] == "auth registry" {
			foundRegistryCheck = true
			assert.Equal(t, "info", r["status"])
			assert.Contains(t, r["message"], "no handlers installed yet")
		}
	}
	assert.True(t, foundRegistryCheck, "expected auth registry check in auth diagnose -o json")

	// 7. auth oauth2 add / list / remove lifecycle updates auth status without network I/O.
	customOAuthPath := filepath.Join(root, "examples", "solutions", "tutorials", "files", "operations", "auth", "custom-oauth2-handler.yaml")
	_, stderr, code = runScafctlIsolatedEnv(t, unset, env, "auth", "oauth2", "add", "--from-file", customOAuthPath)
	require.Equal(t, 0, code, "stderr: %s", stderr)

	stdout, stderr, code = runScafctlIsolatedEnv(t, unset, env, "auth", "oauth2", "list", "-o", "json")
	require.Equal(t, 0, code, "stderr: %s", stderr)
	var oauthRows []map[string]any
	require.NoError(t, json.Unmarshal([]byte(stdout), &oauthRows))
	require.Len(t, oauthRows, 1)
	assert.Equal(t, "custom-ar", oauthRows[0]["name"])

	stdout, stderr, code = runScafctlIsolatedEnv(t, unset, env, "auth", "status", "-o", "json")
	require.Equal(t, 0, code, "stderr: %s", stderr)
	var statusRows []map[string]any
	require.NoError(t, json.Unmarshal([]byte(stdout), &statusRows))
	require.Len(t, statusRows, 1)
	assert.Equal(t, "custom-ar", statusRows[0]["handler"])
	assert.Equal(t, false, statusRows[0]["authenticated"])

	_, stderr, code = runScafctlIsolatedEnv(t, unset, env, "auth", "oauth2", "remove", "custom-ar")
	require.Equal(t, 0, code, "stderr: %s", stderr)

	stdout, stderr, code = runScafctlIsolatedEnv(t, unset, env, "auth", "oauth2", "list", "-o", "json")
	require.Equal(t, 0, code, "stderr: %s", stderr)
	assert.Equal(t, "[]\n", stdout)

	stdout, stderr, code = runScafctlIsolatedEnv(t, unset, env, "auth", "status")
	require.Equal(t, 0, code, "stderr: %s", stderr)
	assert.Empty(t, stdout)
	assert.Contains(t, stderr, "No active authentication sessions.")

	// 8. Offline --dry-run tkn: placeholder preview succeeds with zero cached plugins.
	dryrunPath := filepath.Join(root, "examples", "solutions", "tutorials", "files", "operations", "auth", "dryrun-token.yaml")
	_, stderr, code = runScafctlIsolatedEnv(t, unset, env, "validate", "--strict", "-f", dryrunPath)
	require.Equal(t, 0, code, "stderr: %s", stderr)

	stdout, stderr, code = runScafctlIsolatedEnv(t, unset, env, "run", "solution", "-f", dryrunPath, "--dry-run", "-o", "json")
	require.Equal(t, 0, code, "stderr: %s", stderr)
	assert.Contains(t, stdout, "tkn:custom-ar")

	pluginEntriesAfter, _ := os.ReadDir(filepath.Join(xdgCache, "scafctl", "plugins"))
	assert.Empty(t, pluginEntriesAfter, "offline walkthrough must not download auth-handler plugins")

	// 9. When all official and third-party handlers are disabled and none configured, auth status exits 1.
	disabledCfgPath := filepath.Join(tmpDir, "disabled-auth-config.yaml")
	disabledCfg := `settings:
  disableOfficialAuthHandlers: true
  disableThirdPartyAuthHandlers: true
  requireSecureKeyring: false
`
	require.NoError(t, os.WriteFile(disabledCfgPath, []byte(disabledCfg), 0o600))

	_, stderr, code = runScafctlIsolatedEnv(t, unset, env, "--config", disabledCfgPath, "auth", "status")
	assert.Equal(t, 1, code)
	assert.Contains(t, stderr, "no auth handlers found")
}
