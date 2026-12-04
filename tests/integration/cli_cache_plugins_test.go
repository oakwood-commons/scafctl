// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package integration

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	cachelib "github.com/oakwood-commons/scafctl/pkg/cache"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func seedIntegrationPlugin(t *testing.T, cacheHome, name, version string, content []byte) {
	t.Helper()
	pluginDir := filepath.Join(cacheHome, "scafctl", "plugins")
	_, err := plugin.NewCache(pluginDir).Put(name, version, plugin.CurrentPlatform(), content)
	require.NoError(t, err)
}

func TestIntegration_CacheInfo_PluginCachePopulated(t *testing.T) {
	t.Parallel()

	cacheHome := t.TempDir()
	env := map[string]string{
		"XDG_CACHE_HOME": cacheHome,
	}

	seedIntegrationPlugin(t, cacheHome, "aws-provider", "1.2.0", []byte("aws-plugin-binary"))

	stdout, stderr, exitCode := runScafctlWithEnv(t, env, "cache", "info", "-o", "json")
	require.Equal(t, 0, exitCode, "stderr: %s", stderr)

	var info cachelib.InfoOutput
	require.NoError(t, json.Unmarshal([]byte(stdout), &info))
	require.Len(t, info.Caches, 4)

	var sawPlugin, sawFingerprints bool
	for _, entry := range info.Caches {
		assert.NotEqual(t, "Artifact Cache", entry.Name)
		if entry.Name == "Plugin Cache" {
			sawPlugin = true
			assert.Equal(t, int64(1), entry.FileCount)
			assert.Equal(t, int64(len("aws-plugin-binary")), entry.Size)
			assert.Equal(t, "Downloaded provider and auth-handler plugins", entry.Description)
		}
		if entry.Name == "Fingerprint Cache" {
			sawFingerprints = true
			assert.Equal(t, "Action up-to-date fingerprints", entry.Description)
		}
	}
	assert.True(t, sawPlugin, "expected Plugin Cache entry in cache info")
	assert.True(t, sawFingerprints, "expected Fingerprint Cache entry in cache info")
}

func TestIntegration_CacheClear_PluginsKindAndGlob(t *testing.T) {
	t.Parallel()

	cacheHome := t.TempDir()
	env := map[string]string{
		"XDG_CACHE_HOME": cacheHome,
	}

	httpDir := filepath.Join(cacheHome, "scafctl", "http-cache")
	buildDir := filepath.Join(cacheHome, "scafctl", "build-cache")
	fpDir := filepath.Join(cacheHome, "scafctl", "fingerprints")
	schemaDir := filepath.Join(cacheHome, "scafctl", "provider-schemas")
	require.NoError(t, os.MkdirAll(httpDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(httpDir, "http1"), []byte("http-data"), 0o600))
	require.NoError(t, os.MkdirAll(buildDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(buildDir, "fp1"), []byte("build-data"), 0o600))
	require.NoError(t, os.MkdirAll(fpDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(fpDir, "actfp.json"), []byte("fp-data"), 0o600))
	require.NoError(t, os.MkdirAll(schemaDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(schemaDir, "desc.json"), []byte("schema-data"), 0o600))

	// Clear only action fingerprints via --kind fingerprints.
	stdoutFP, stderrFP, exitFP := runScafctlWithEnv(t, env, "cache", "clear", "--kind", "fingerprints", "--yes", "-o", "json")
	require.Equal(t, 0, exitFP, "stderr: %s", stderrFP)
	var clearFP cachelib.ClearOutput
	require.NoError(t, json.Unmarshal([]byte(stdoutFP), &clearFP))
	assert.Equal(t, int64(1), clearFP.RemovedFiles)
	assert.Equal(t, "fingerprints", clearFP.Kind)
	assert.NoFileExists(t, filepath.Join(fpDir, "actfp.json"))

	seedIntegrationPlugin(t, cacheHome, "aws-provider", "1.0.0", []byte("aws"))
	seedIntegrationPlugin(t, cacheHome, "azure-provider", "1.0.0", []byte("azure"))
	seedIntegrationPlugin(t, cacheHome, "github", "2.0.0", []byte("github"))

	// Clear matching plugins via --kind plugins --name "a*-provider".
	stdout, stderr, exitCode := runScafctlWithEnv(t, env,
		"cache", "clear", "--kind", "plugins", "--name", "a*-provider", "--yes", "-o", "json")
	require.Equal(t, 0, exitCode, "stderr: %s", stderr)

	var clearPartial cachelib.ClearOutput
	require.NoError(t, json.Unmarshal([]byte(stdout), &clearPartial))
	assert.Equal(t, int64(2), clearPartial.RemovedFiles)
	assert.Equal(t, "plugins", clearPartial.Kind)
	assert.Equal(t, "a*-provider", clearPartial.Name)

	// github plugin, HTTP cache, and build cache remain untouched.
	remaining, err := plugin.NewCache(filepath.Join(cacheHome, "scafctl", "plugins")).List()
	require.NoError(t, err)
	require.Len(t, remaining, 1)
	assert.Equal(t, "github", remaining[0].Name)
	assert.FileExists(t, filepath.Join(httpDir, "http1"))
	assert.FileExists(t, filepath.Join(buildDir, "fp1"))

	// Clear all remaining caches via default --kind all (including provider-schemas).
	stdoutAll, stderrAll, exitAll := runScafctlWithEnv(t, env, "cache", "clear", "--yes", "-o", "json")
	require.Equal(t, 0, exitAll, "stderr: %s", stderrAll)

	var clearAll cachelib.ClearOutput
	require.NoError(t, json.Unmarshal([]byte(stdoutAll), &clearAll))
	assert.Equal(t, int64(4), clearAll.RemovedFiles)
	assert.NoFileExists(t, filepath.Join(schemaDir, "desc.json"))

	remainingAfterAll, err := plugin.NewCache(filepath.Join(cacheHome, "scafctl", "plugins")).List()
	require.NoError(t, err)
	assert.Empty(t, remainingAfterAll)

	// Removed artifact kind fails with InvalidInput.
	_, stderrBad, exitBad := runScafctlWithEnv(t, env, "cache", "clear", "--kind", "artifact", "--yes")
	assert.NotEqual(t, 0, exitBad)
	assert.Contains(t, stderrBad, "invalid cache kind")
	assert.Contains(t, stderrBad, "plugins")
}

func TestIntegration_RunResolver_LogsCatalogPullAndCachedStatusToStderr(t *testing.T) {
	t.Parallel()

	registryAddr, _ := startOCIRegistry(t)

	// Publish a minimal self-contained solution to the in-process OCI registry.
	authorEnv := isolatedCatalogEnv(t)
	writeCatalogConfig(t, authorEnv, registryAddr)

	solDir := t.TempDir()
	solPath := filepath.Join(solDir, "solution.yaml")
	solYAML := "apiVersion: scafctl.io/v1\n" +
		"kind: Solution\n" +
		"metadata:\n" +
		"  name: pull-status-demo\n" +
		"  version: 1.0.0\n" +
		"spec:\n" +
		"  resolvers:\n" +
		"    greeting:\n" +
		"      resolve:\n" +
		"        with:\n" +
		"          - provider: static\n" +
		"            inputs:\n" +
		"              value: hello\n"
	require.NoError(t, os.WriteFile(solPath, []byte(solYAML), 0o600))

	_, stderr, code := runScafctlWithEnv(t, authorEnv, "package", "solution", "-f", solPath, "--version", "1.0.0")
	require.Equal(t, 0, code, "package failed: %s", stderr)

	_, stderr, code = runScafctlWithEnv(t, authorEnv, "catalog", "push", "pull-status-demo@1.0.0", "-k", "solution", "--insecure")
	require.Equal(t, 0, code, "push failed: %s", stderr)

	// 1. Fresh pull logs status on stderr while keeping stdout strictly valid JSON.
	consumerEnv := isolatedCatalogEnv(t)
	writeCatalogConfig(t, consumerEnv, registryAddr)

	stdoutPull, stderrPull, codePull := runScafctlWithEnvInDir(t, t.TempDir(), consumerEnv,
		"run", "resolver", "pull-status-demo@1.0.0", "-o", "json")
	require.Equal(t, 0, codePull, "first run failed: %s", stderrPull)
	assert.True(t, json.Valid([]byte(strings.TrimSpace(stdoutPull))), "stdout must be valid JSON, got: %q", stdoutPull)
	assert.NotContains(t, stdoutPull, "Pulled")
	assert.Contains(t, stderrPull, "Pulled pull-status-demo@1.0.0 from "+registryAddr+"/scafctl")

	// 2. Subsequent run (served from local catalog) is silent without --verbose.
	stdoutCached, stderrCached, codeCached := runScafctlWithEnvInDir(t, t.TempDir(), consumerEnv,
		"run", "resolver", "pull-status-demo@1.0.0", "-o", "json")
	require.Equal(t, 0, codeCached, "second run failed: %s", stderrCached)
	assert.True(t, json.Valid([]byte(strings.TrimSpace(stdoutCached))))
	assert.NotContains(t, stderrCached, "Pulled")
	assert.NotContains(t, stderrCached, "Using cached solution")

	// 3. Subsequent run with --verbose logs local catalog cache hit on stderr.
	stdoutVerbose, stderrVerbose, codeVerbose := runScafctlWithEnvInDir(t, t.TempDir(), consumerEnv,
		"run", "resolver", "pull-status-demo@1.0.0", "--verbose", "-o", "json")
	require.Equal(t, 0, codeVerbose, "verbose run failed: %s", stderrVerbose)
	assert.True(t, json.Valid([]byte(strings.TrimSpace(stdoutVerbose))), "stdout must remain valid JSON under --verbose")
	assert.Contains(t, stderrVerbose, "Using cached solution pull-status-demo@1.0.0 from local catalog")

	// 4. Fresh pull with -q/--quiet suppresses the pull status line on stderr.
	quietEnv := isolatedCatalogEnv(t)
	writeCatalogConfig(t, quietEnv, registryAddr)

	stdoutQuiet, stderrQuiet, codeQuiet := runScafctlWithEnvInDir(t, t.TempDir(), quietEnv,
		"run", "resolver", "pull-status-demo@1.0.0", "-q", "-o", "json")
	require.Equal(t, 0, codeQuiet, "quiet run failed: %s", stderrQuiet)
	assert.Empty(t, stderrQuiet, "-q must suppress pull status on stderr")
	assert.True(t, json.Valid([]byte(strings.TrimSpace(stdoutQuiet))), "explicit -o json still emits valid JSON")
}
