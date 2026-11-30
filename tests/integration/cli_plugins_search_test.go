// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package integration

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Masterminds/semver/v3"
	"github.com/go-logr/logr"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/cmd/scafctl"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegration_PluginsSearch(t *testing.T) {
	t.Parallel()

	regAddr, _ := startOCIRegistry(t)

	tmpDir := t.TempDir()
	xdgConfig := filepath.Join(tmpDir, "config")
	xdgCache := filepath.Join(tmpDir, "cache")
	xdgData := filepath.Join(tmpDir, "data")
	require.NoError(t, os.MkdirAll(filepath.Join(xdgConfig, settings.CliBinaryName), 0o700))

	configYAML := "catalogs:\n" +
		"  - name: local\n" +
		"    type: filesystem\n" +
		"  - name: team\n" +
		"    type: oci\n" +
		"    url: oci://" + regAddr + "/org\n" +
		"    insecure: true\n" +
		"settings:\n" +
		"  defaultCatalog: team\n" +
		"  disableOfficialCatalog: true\n" +
		"  requireSecureKeyring: false\n"
	require.NoError(t, os.WriteFile(filepath.Join(xdgConfig, settings.CliBinaryName, "config.yaml"), []byte(configYAML), 0o600))

	envPrefix := settings.SafeEnvPrefix(settings.CliBinaryName)
	env := map[string]string{
		"XDG_CONFIG_HOME":          xdgConfig,
		"XDG_CACHE_HOME":           xdgCache,
		"XDG_DATA_HOME":            xdgData,
		envPrefix + "_SECRETS_KEY": "integration-test-key",
	}

	// 1. Empty catalog: structured output emits '[]', human output writes notice on stderr.
	emptyJSONOut, emptyJSONErr, emptyExit := runScafctlWithEnv(t, env, "plugins", "search", "--local", "-o", "json")
	require.Equal(t, 0, emptyExit, "stderr=%s", emptyJSONErr)
	assert.Equal(t, "[]", strings.TrimSpace(emptyJSONOut))

	emptyHumanOut, emptyHumanErr, emptyHumanExit := runScafctlWithEnv(t, env, "plugins", "search", "missing-plugin", "--local")
	require.Equal(t, 0, emptyHumanExit)
	assert.Empty(t, emptyHumanOut)
	assert.Contains(t, emptyHumanErr, `No plugins matching "missing-plugin" found in catalog.`)

	// 2. Rejects --kind solution (and other non-plugin kinds) with InvalidInput.
	_, badKindErr, badKindExit := runScafctlWithEnv(t, env, "plugins", "search", "--kind", "solution")
	assert.Equal(t, exitcode.InvalidInput, badKindExit)
	assert.Contains(t, badKindErr, "invalid plugin kind")

	// 3. Package provider + auth-handler plugins and a solution into local catalog.
	platform := runtime.GOOS + "/" + runtime.GOARCH
	binDir := t.TempDir()
	writeDummyBin := func(name string) string {
		p := filepath.Join(binDir, name)
		require.NoError(t, os.WriteFile(p, []byte("dummy-"+name), 0o600))
		return p
	}

	for _, spec := range []struct {
		name, kind, version string
	}{
		{"entra", "auth-handler", "0.4.0"},
		{"github", "provider", "0.4.0"},
		{"github", "provider", "0.5.0"},
		{"github", "provider", "0.6.0-rc.1"},
		{"github", "auth-handler", "0.4.1"},
	} {
		_, buildErr, buildExit := runScafctlWithEnv(t, env, "package", "plugin",
			"--name", spec.name,
			"--kind", spec.kind,
			"--version", spec.version,
			"--platform", platform+"="+writeDummyBin(spec.name+"-"+spec.kind+"-"+spec.version))
		require.Equal(t, 0, buildExit, "package plugin %v failed: %s", spec, buildErr)
	}

	solFile := filepath.Join(t.TempDir(), "solution.yaml")
	solYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: github-deploy
  version: 1.0.0
  description: Deploy via GitHub Actions
spec:
  resolvers:
    msg:
      resolve:
        with:
          - provider: static
            inputs:
              value: ok
`
	require.NoError(t, os.WriteFile(solFile, []byte(solYAML), 0o600))
	_, solErr, solExit := runScafctlWithEnv(t, env, "package", "solution", "-f", solFile, "--skip-tests")
	require.Equal(t, 0, solExit, "package solution failed: %s", solErr)

	// 4. Install only entra (auth-handler) and github@0.4.0 (provider), leaving github (auth-handler) uninstalled.
	_, instEntraErr, instEntraExit := runScafctlWithEnv(t, env, "plugins", "install", "entra")
	require.Equal(t, 0, instEntraExit, "install entra failed: %s", instEntraErr)

	_, instGhErr, instGhExit := runScafctlWithEnv(t, env, "plugins", "install", "github@0.4.0", "--kind", "provider")
	require.Equal(t, 0, instGhExit, "install github@0.4.0 failed: %s", instGhErr)

	// 5. Search via 'plugins search' and 'plugin find' alias: excludes github-deploy solution and enriches install state.
	searchOut, searchErr, searchExit := runScafctlWithEnv(t, env, "plugin", "find", "--local", "-o", "json")
	require.Equal(t, 0, searchExit, "stderr=%s", searchErr)

	var results []map[string]any
	require.NoError(t, json.Unmarshal([]byte(searchOut), &results))
	require.Len(t, results, 3)

	byKey := make(map[string]map[string]any, len(results))
	for _, r := range results {
		assert.NotEqual(t, "solution", r["kind"])
		byKey[r["kind"].(string)+"/"+r["name"].(string)] = r
	}

	assert.Equal(t, "0.5.0", byKey["provider/github"]["version"])
	assert.Equal(t, true, byKey["provider/github"]["installed"])
	assert.Equal(t, "0.4.0", byKey["provider/github"]["installedVersion"])

	assert.Equal(t, "0.4.1", byKey["auth-handler/github"]["version"])
	assert.Equal(t, false, byKey["auth-handler/github"]["installed"])
	_, hasUninstalledVer := byKey["auth-handler/github"]["installedVersion"]
	assert.False(t, hasUninstalledVer)

	assert.Equal(t, "0.4.0", byKey["auth-handler/entra"]["version"])
	assert.Equal(t, true, byKey["auth-handler/entra"]["installed"])
	assert.Equal(t, "0.4.0", byKey["auth-handler/entra"]["installedVersion"])

	// 6. Narrow by --kind, expand with --all + --pre-release, and filter via -w CEL.
	provAllOut, provAllErr, provAllExit := runScafctlWithEnv(t, env,
		"plugins", "search", "github", "--local", "--kind", "provider", "--all", "--pre-release", "-o", "json")
	require.Equal(t, 0, provAllExit, "stderr=%s", provAllErr)
	var allVers []map[string]any
	require.NoError(t, json.Unmarshal([]byte(provAllOut), &allVers))
	require.Len(t, allVers, 3)
	assert.Equal(t, "0.6.0-rc.1", allVers[0]["version"])
	assert.Equal(t, false, allVers[0]["installed"])
	assert.Equal(t, "0.5.0", allVers[1]["version"])
	assert.Equal(t, false, allVers[1]["installed"])
	assert.Equal(t, "0.4.0", allVers[2]["version"])
	assert.Equal(t, true, allVers[2]["installed"])
	assert.Equal(t, "0.4.0", allVers[2]["installedVersion"])

	whereOut, whereErr, whereExit := runScafctlWithEnv(t, env,
		"plugins", "search", "--local", "-w", "!_.installed", "-o", "json")
	require.Equal(t, 0, whereExit, "stderr=%s", whereErr)
	var uninstalled []map[string]any
	require.NoError(t, json.Unmarshal([]byte(whereOut), &uninstalled))
	require.Len(t, uninstalled, 1)
	assert.Equal(t, "github", uninstalled[0]["name"])
	assert.Equal(t, "auth-handler", uninstalled[0]["kind"])

	// 7. Push provider + solution to remote 'team' catalog and verify -c team returns only plugin kinds with cache enrichment.
	_, pushProvErr, pushProvExit := runScafctlWithEnv(t, env, "catalog", "push", "github@0.5.0", "-k", "provider", "-c", "team", "--insecure")
	require.Equal(t, 0, pushProvExit, "push provider failed: %s", pushProvErr)

	_, pushSolErr, pushSolExit := runScafctlWithEnv(t, env, "catalog", "push", "github-deploy@1.0.0", "-k", "solution", "-c", "team", "--insecure")
	require.Equal(t, 0, pushSolExit, "push solution failed: %s", pushSolErr)

	teamOut, teamErr, teamExit := runScafctlWithEnv(t, env, "plugins", "search", "-c", "team", "--insecure", "-o", "json")
	require.Equal(t, 0, teamExit, "stderr=%s", teamErr)
	var teamResults []map[string]any
	require.NoError(t, json.Unmarshal([]byte(teamOut), &teamResults))
	require.Len(t, teamResults, 1, "remote catalog search must exclude solution artifacts")
	assert.Equal(t, "github", teamResults[0]["name"])
	assert.Equal(t, "provider", teamResults[0]["kind"])
	assert.Equal(t, "0.5.0", teamResults[0]["version"])
	assert.Equal(t, "team", teamResults[0]["catalog"])
	assert.Equal(t, true, teamResults[0]["installed"])
	assert.Equal(t, "0.4.0", teamResults[0]["installedVersion"])
}

func TestIntegration_PluginsSearch_EmbedderBinaryName(t *testing.T) {
	tmpDir := t.TempDir()
	xdgConfig := filepath.Join(tmpDir, "config")
	xdgCache := filepath.Join(tmpDir, "cache")
	xdgData := filepath.Join(tmpDir, "data")
	t.Setenv("XDG_CONFIG_HOME", xdgConfig)
	t.Setenv("XDG_CACHE_HOME", xdgCache)
	t.Setenv("XDG_DATA_HOME", xdgData)
	t.Setenv(settings.SafeEnvPrefix("mycli")+"_SECRETS_KEY", "embedder-test-key")

	cfgFile := filepath.Join(xdgConfig, "mycli", "config.yaml")
	require.NoError(t, os.MkdirAll(filepath.Dir(cfgFile), 0o700))
	cfgYAML := "catalogs:\n  - name: local\n    type: filesystem\nsettings:\n  disableOfficialCatalog: true\n  requireSecureKeyring: false\n"
	require.NoError(t, os.WriteFile(cfgFile, []byte(cfgYAML), 0o600))

	mycliCache := plugin.NewCache(filepath.Join(xdgCache, "mycli", "plugins"))
	_, err := mycliCache.Put("embed-prov", "1.0.0", plugin.CurrentPlatform(), []byte("bin"))
	require.NoError(t, err)

	streams, outBuf, errBuf := terminal.NewTestIOStreams()
	root, cleanup := scafctl.Root(&scafctl.RootOptions{
		BinaryName: "mycli",
		ConfigPath: cfgFile,
		IOStreams:  streams,
		ExitFunc:   func(_ int) {},
	})
	defer cleanup()

	// Open the local catalog after scafctl.Root runs paths.SetAppName so the test
	// seeds the exact XDG catalog path regardless of process-wide sync.Once order,
	// while mycliCache proves settings.PluginCacheDirFor("mycli") is used.
	lc, err := catalog.NewLocalCatalog(logr.Discard())
	require.NoError(t, err)
	_, err = lc.Store(t.Context(), catalog.Reference{
		Kind:    catalog.ArtifactKindProvider,
		Name:    "embed-prov",
		Version: semver.MustParse("1.0.0"),
	}, []byte("bin"), nil, map[string]string{catalog.AnnotationDescription: "Embedder provider"}, false)
	require.NoError(t, err)

	root.SetOut(outBuf)
	root.SetErr(errBuf)
	root.SetArgs([]string{"plugins", "search", "--help"})
	require.NoError(t, root.Execute())
	helpOut := outBuf.String()
	assert.Contains(t, helpOut, "mycli plugins search")
	assert.Contains(t, helpOut, "$XDG_CACHE_HOME/mycli/plugins/")
	assert.NotContains(t, helpOut, settings.CliBinaryName+" plugins search")

	outBuf.Reset()
	errBuf.Reset()
	root2, cleanup2 := scafctl.Root(&scafctl.RootOptions{
		BinaryName: "mycli",
		ConfigPath: cfgFile,
		IOStreams:  streams,
		ExitFunc:   func(_ int) {},
	})
	defer cleanup2()
	root2.SetArgs([]string{"plugins", "search", "embed-prov", "--local", "-o", "json"})
	require.NoError(t, root2.Execute())
	var items []map[string]any
	require.NoError(t, json.Unmarshal(outBuf.Bytes(), &items))
	require.Len(t, items, 1)
	assert.Equal(t, "embed-prov", items[0]["name"])
	assert.Equal(t, true, items[0]["installed"])
	assert.Equal(t, "1.0.0", items[0]["installedVersion"])
}
