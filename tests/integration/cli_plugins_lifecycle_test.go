// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package integration

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegration_UnifiedPluginsLifecycle(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	xdgConfig := filepath.Join(tmpDir, "config")
	xdgCache := filepath.Join(tmpDir, "cache")
	xdgData := filepath.Join(tmpDir, "data")
	require.NoError(t, os.MkdirAll(filepath.Join(xdgConfig, "scafctl"), 0o700))

	configYAML := `catalogs:
  - name: local
    type: filesystem
settings:
  disableOfficialCatalog: true
  requireSecureKeyring: false
auth:
  customOAuth2:
    - name: gitlab-sso
      displayName: GitLab SSO
      authorizeUrl: https://gitlab.example.com/oauth/authorize
      tokenUrl: https://gitlab.example.com/oauth/token
      clientId: test-client
`
	require.NoError(t, os.WriteFile(filepath.Join(xdgConfig, "scafctl", "config.yaml"), []byte(configYAML), 0o600))

	env := map[string]string{
		"XDG_CONFIG_HOME":     xdgConfig,
		"XDG_CACHE_HOME":      xdgCache,
		"XDG_DATA_HOME":       xdgData,
		"SCAFCTL_SECRETS_KEY": "integration-test-key",
	}

	platform := runtime.GOOS + "/" + runtime.GOARCH
	binDir := t.TempDir()
	writeDummyBin := func(name string) string {
		p := filepath.Join(binDir, name)
		require.NoError(t, os.WriteFile(p, []byte("dummy-"+name), 0o600))
		return p
	}

	// Publish entra (auth-handler) and both github (provider + auth-handler) into local catalog.
	for _, spec := range []struct {
		name, kind, version string
	}{
		{"entra", "auth-handler", "0.3.0"},
		{"entra", "auth-handler", "0.4.0"},
		{"github", "provider", "0.5.0"},
		{"github", "auth-handler", "0.4.1"},
	} {
		_, buildErr, buildExit := runScafctlWithEnv(t, env, "package", "plugin",
			"--name", spec.name,
			"--kind", spec.kind,
			"--version", spec.version,
			"--platform", platform+"="+writeDummyBin(spec.name+"-"+spec.kind+"-"+spec.version))
		require.Equal(t, 0, buildExit, "package plugin %v failed: %s", spec, buildErr)
	}

	// 1. Empty cache: 'plugins list -o json' emits clean [] on stdout with no stderr noise,
	// while human 'plugins list' emits guidance on stderr.
	listOut, listErr, listExit := runScafctlWithEnv(t, env, "plugins", "list", "-o", "json")
	require.Equal(t, 0, listExit)
	assert.Equal(t, "[]\n", listOut)
	assert.Empty(t, listErr)

	humanOut, humanErr, humanExit := runScafctlWithEnv(t, env, "plugins", "list")
	require.Equal(t, 0, humanExit)
	assert.Empty(t, humanOut)
	assert.Contains(t, humanErr, "No plugins cached")

	// 2. Smart kind install: 'plugins install entra@0.3.0' auto-detects auth-handler; then install latest 0.4.0.
	_, errOut, exitCode := runScafctlWithEnv(t, env, "plugins", "install", "entra@0.3.0")
	require.Equal(t, 0, exitCode, "stderr=%s", errOut)
	_, errOut, exitCode = runScafctlWithEnv(t, env, "plugins", "install", "entra")
	require.Equal(t, 0, exitCode, "stderr=%s", errOut)

	// 3. Versioned dual-kind without --kind fails fast with InvalidInput (exit code 3).
	_, dualVerErr, dualVerExit := runScafctlWithEnv(t, env, "plugins", "install", "github@0.5.0")
	assert.Equal(t, exitcode.InvalidInput, dualVerExit)
	assert.Contains(t, dualVerErr, "--kind provider")
	assert.Contains(t, dualVerErr, "--kind auth-handler")

	// 4. Unversioned dual-kind 'plugins install github' installs BOTH provider and auth-handler.
	instOut, instErr, instExit := runScafctlWithEnv(t, env, "plugins", "install", "github")
	require.Equal(t, 0, instExit, "stdout=%s stderr=%s", instOut, instErr)
	assert.Contains(t, instOut+instErr, "github@0.5.0 (provider")
	assert.Contains(t, instOut+instErr, "github@0.4.1 (auth-handler")

	// 5. 'plugins list' emits clean bare names + kind, and --kind filters properly.
	listOut, listErr, listExit = runScafctlWithEnv(t, env, "plugins", "list", "-o", "json")
	require.Equal(t, 0, listExit, "stderr=%s", listErr)
	var listed []map[string]any
	require.NoError(t, json.Unmarshal([]byte(listOut), &listed))
	require.Len(t, listed, 3)
	assert.Equal(t, "entra", listed[0]["name"])
	assert.Equal(t, "auth-handler", listed[0]["kind"])
	assert.Equal(t, "0.4.0", listed[0]["version"])
	assert.Equal(t, "github", listed[1]["name"])
	assert.Equal(t, "auth-handler", listed[1]["kind"])
	assert.Equal(t, "github", listed[2]["name"])
	assert.Equal(t, "provider", listed[2]["kind"])

	listAuthOut, _, listAuthExit := runScafctlWithEnv(t, env, "plugins", "list", "--kind", "auth-handler", "-o", "json")
	require.Equal(t, 0, listAuthExit)
	var listedAuth []map[string]any
	require.NoError(t, json.Unmarshal([]byte(listAuthOut), &listedAuth))
	require.Len(t, listedAuth, 2)

	// 6. 'plugins prune entra' prunes old 0.3.0 auth-handler version using bare name and reports kind.
	pruneOut, pruneErr, pruneExit := runScafctlWithEnv(t, env, "plugins", "prune", "entra", "-o", "json")
	require.Equal(t, 0, pruneExit, "stderr=%s", pruneErr)
	var pruned []map[string]any
	require.NoError(t, json.Unmarshal([]byte(pruneOut), &pruned))
	require.Len(t, pruned, 1)
	assert.Equal(t, "entra", pruned[0]["name"])
	assert.Equal(t, "auth-handler", pruned[0]["kind"])
	assert.Equal(t, "0.3.0", pruned[0]["version"])

	// 7. 'plugins remove' guardrails (built-in provider + customOAuth2) and selective --kind removal.
	_, rmBuiltinErr, rmBuiltinExit := runScafctlWithEnv(t, env, "plugins", "remove", "http")
	assert.Equal(t, exitcode.InvalidInput, rmBuiltinExit)
	assert.Contains(t, rmBuiltinErr, "built-in provider")

	_, rmCustomErr, rmCustomExit := runScafctlWithEnv(t, env, "plugins", "rm", "gitlab-sso")
	assert.Equal(t, exitcode.InvalidInput, rmCustomExit)
	assert.Contains(t, rmCustomErr, "auth oauth2 remove gitlab-sso")

	rmOut, rmErr, rmExit := runScafctlWithEnv(t, env, "plugins", "remove", "github", "--kind", "auth-handler")
	require.Equal(t, 0, rmExit, "stderr=%s", rmErr)
	assert.Contains(t, rmOut+rmErr, "auth logout github")

	// Verify github (provider) remains while github (auth-handler) was removed.
	afterRmOut, _, afterRmExit := runScafctlWithEnv(t, env, "plugins", "list", "-o", "json")
	require.Equal(t, 0, afterRmExit)
	var afterRm []map[string]any
	require.NoError(t, json.Unmarshal([]byte(afterRmOut), &afterRm))
	require.Len(t, afterRm, 2)
	assert.Equal(t, "entra", afterRm[0]["name"])
	assert.Equal(t, "auth-handler", afterRm[0]["kind"])
	assert.Equal(t, "github", afterRm[1]["name"])
	assert.Equal(t, "provider", afterRm[1]["kind"])
}

func TestIntegration_GetProvidersCapabilityIncludesOfficialPlugins(t *testing.T) {
	t.Parallel()

	env := isolatedCatalogEnv(t)
	stdout, stderr, exitCode := runScafctlWithEnv(t, env, "get", "providers", "--capability", "action", "-o", "json")
	require.Equal(t, 0, exitCode, "stderr=%s", stderr)

	var rows []map[string]any
	require.NoError(t, json.Unmarshal([]byte(stdout), &rows))

	byName := make(map[string]map[string]any, len(rows))
	for _, r := range rows {
		byName[r["name"].(string)] = r
	}
	assert.Contains(t, byName, "http", "built-in action provider should be present")
	assert.Contains(t, byName, "exec", "official action provider exec should be present")
	assert.Contains(t, byName, "github", "official action provider github should be present")
	assert.NotContains(t, byName, "env", "official from-only provider env should be excluded")
}
