// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package integration

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const integrationDirectRenderSolutionYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: render-direct-demo
  displayName: Render Direct Demo
  version: 1.2.0
  description: Demo solution for get solution and direct render integration tests
  tags: [demo, cli]
  usage:
    synopsis: Render and inspect this demo solution
spec:
  resolvers:
    env:
      description: Deployment environment
      type: string
      example: prod
      resolve:
        with:
          - provider: parameter
            inputs:
              key: env
              default: dev
  workflow:
    actions:
      deploy:
        description: Emit deployment message
        when: '_.env == "prod" || _.env == "dev"'
        provider: message
        inputs:
          message:
            expr: "'deploy-' + _.env"
`

func TestIntegration_TopLevelInspect_Removed(t *testing.T) {
	t.Parallel()

	_, stderr, exitCode := runScafctl(t, "inspect", "solution")
	assert.NotEqual(t, 0, exitCode)
	assert.Contains(t, stderr, "unknown command")
}

func TestIntegration_GetSolutions_EmptyAndCatalogChain(t *testing.T) {
	t.Parallel()

	t.Run("empty catalog emits [] on json and human hint on stderr only", func(t *testing.T) {
		t.Parallel()
		env := isolatedCatalogEnv(t)

		jsonOut, jsonErr, jsonCode := runScafctlWithEnv(t, env, "get", "solutions", "-o", "json")
		require.Equal(t, 0, jsonCode, "stderr: %s", jsonErr)
		assert.Equal(t, "[]", strings.TrimSpace(jsonOut))
		assert.Empty(t, jsonErr)

		yamlOut, yamlErr, yamlCode := runScafctlWithEnv(t, env, "get", "solutions", "-o", "yaml")
		require.Equal(t, 0, yamlCode, "stderr: %s", yamlErr)
		assert.Equal(t, "[]", strings.TrimSpace(yamlOut))

		quietOut, quietErr, quietCode := runScafctlWithEnv(t, env, "get", "solutions", "-o", "quiet")
		require.Equal(t, 0, quietCode)
		assert.Empty(t, quietOut)
		assert.Empty(t, quietErr)

		humanOut, humanErr, humanCode := runScafctlWithEnv(t, env, "get", "solutions")
		require.Equal(t, 0, humanCode)
		assert.Empty(t, humanOut, "human hint must not be written to stdout")
		assert.Contains(t, humanErr, "No solutions found in catalog. Try 'scafctl get solution .'")
	})

	t.Run("lists local and configured remote catalog chain with -w/-e/-c support", func(t *testing.T) {
		t.Parallel()
		registryAddr, _ := startOCIRegistry(t)
		tmpDir := t.TempDir()
		cfgPath := filepath.Join(tmpDir, "config.yaml")
		cfgContent := "version: 1\nsettings:\n  defaultCatalog: test-remote\n  disableOfficialCatalog: true\ncatalogs:\n  - name: test-remote\n    type: oci\n    url: oci://" + registryAddr + "/scafctl\n    insecure: true\n"
		require.NoError(t, os.WriteFile(cfgPath, []byte(cfgContent), 0o600))

		env := map[string]string{
			"XDG_DATA_HOME":   filepath.Join(tmpDir, "data"),
			"XDG_CACHE_HOME":  filepath.Join(tmpDir, "cache"),
			"XDG_CONFIG_HOME": filepath.Join(tmpDir, "config"),
		}

		solDir := t.TempDir()
		solFile := filepath.Join(solDir, "solution.yaml")
		require.NoError(t, os.WriteFile(solFile, []byte(integrationDirectRenderSolutionYAML), 0o600))

		// Package render-direct-demo@1.2.0 locally and push to test-remote, then delete local copy
		// so test-remote is the sole source for render-direct-demo while resolver-demo lives in local.
		_, stderr, code := runScafctlWithEnv(t, env, "--config", cfgPath, "package", "solution", "-f", solFile, "--skip-tests")
		require.Equal(t, 0, code, "package failed: %s", stderr)

		_, stderr, code = runScafctlWithEnv(t, env, "--config", cfgPath, "catalog", "push",
			registryAddr+"/scafctl/solutions/render-direct-demo@1.2.0", "--insecure")
		require.Equal(t, 0, code, "push failed: %s", stderr)

		_, stderr, code = runScafctlWithEnv(t, env, "--config", cfgPath, "catalog", "delete", "solution", "render-direct-demo@1.2.0")
		require.Equal(t, 0, code, "delete local failed: %s", stderr)

		_, stderr, code = runScafctlWithEnv(t, env, "--config", cfgPath, "package", "solution", "-f", "examples/resolver-demo.yaml", "--version", "1.0.0", "--skip-tests")
		require.Equal(t, 0, code, "package resolver-demo failed: %s", stderr)

		// 0-arg get solutions merges local + default remote catalog
		stdout, stderr, code := runScafctlWithEnv(t, env, "--config", cfgPath, "get", "solutions", "-o", "json")
		require.Equal(t, 0, code, "get solutions failed: %s", stderr)
		var rows []map[string]any
		require.NoError(t, json.Unmarshal([]byte(stdout), &rows))
		require.Len(t, rows, 2)
		assert.Equal(t, "render-direct-demo", rows[0]["name"])
		assert.Equal(t, "test-remote", rows[0]["catalog"])
		assert.Equal(t, "resolver-demo", rows[1]["name"])
		assert.Equal(t, "local", rows[1]["catalog"])

		// -c local scopes listing to local catalog only
		localOut, stderr, code := runScafctlWithEnv(t, env, "--config", cfgPath, "get", "solutions", "-c", "local", "-o", "json")
		require.Equal(t, 0, code, "get solutions -c local failed: %s", stderr)
		assert.Contains(t, localOut, "resolver-demo")
		assert.NotContains(t, localOut, "render-direct-demo")

		// -w and -e filter kvx output
		whereOut, stderr, code := runScafctlWithEnv(t, env, "--config", cfgPath, "get", "solutions", "-o", "json", "-w", `_.catalog == "test-remote"`, "-e", "_[0].name")
		require.Equal(t, 0, code, "get solutions -w -e failed: %s", stderr)
		assert.Contains(t, whereOut, "render-direct-demo")
	})
}

func TestIntegration_GetSolution_TargetsAndFormats(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	solFile := filepath.Join(dir, "solution.yaml")
	require.NoError(t, os.WriteFile(solFile, []byte(integrationDirectRenderSolutionYAML), 0o600))

	subDir := filepath.Join(dir, "nested")
	require.NoError(t, os.MkdirAll(subDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(subDir, "solution.yaml"), []byte(integrationDirectRenderSolutionYAML), 0o600))

	// 1. 'get solution .' inspects directory target cleanly without '-f ./.'
	dotOut, stderr, code := runScafctlInDir(t, dir, "get", "solution", ".", "-o", "json")
	require.Equal(t, 0, code, "get solution . failed: %s", stderr)
	var inspected map[string]any
	require.NoError(t, json.Unmarshal([]byte(dotOut), &inspected))
	assert.Equal(t, "render-direct-demo", inspected["name"])
	assert.Equal(t, true, inspected["hasWorkflow"])
	assert.Equal(t, true, inspected["hasResolvers"])
	assert.NotContains(t, inspected["runCommand"], "-f ./.")

	// 2. 'get solution ./nested' inspects subdirectory
	nestedOut, stderr, code := runScafctlInDir(t, dir, "get", "solution", "./nested", "-o", "json")
	require.Equal(t, 0, code, "get solution ./nested failed: %s", stderr)
	assert.Contains(t, nestedOut, `"name": "render-direct-demo"`)

	// 3. 'get solution --usage' (0-arg with --usage) auto-discovers in working directory
	usageText, stderr, code := runScafctlInDir(t, dir, "get", "solution", "--usage")
	require.Equal(t, 0, code, "get solution --usage failed: %s", stderr)
	assert.Contains(t, usageText, "Render Direct Demo (1.2.0)")
	assert.Contains(t, usageText, "Render and inspect this demo solution")
	assert.Contains(t, usageText, "Parameters")
	assert.Contains(t, usageText, "Actions")

	// 4. tree, mermaid, -e, -w, and aliases (sol, sols, solutions, s)
	for _, format := range []string{"tree", "mermaid"} {
		fmtOut, fmtErr, fmtCode := runScafctl(t, "get", "solution", "-f", solFile, "-o", format)
		require.Equal(t, 0, fmtCode, "get solution -o %s failed: %s", format, fmtErr)
		assert.NotEmpty(t, fmtOut)
	}

	for _, alias := range []string{"solution", "solutions", "sol", "sols", "s"} {
		alOut, alErr, alCode := runScafctl(t, "get", alias, "-f", solFile, "-o", "json", "-e", "_.resolvers", "-w", `_.name == "env"`)
		require.Equal(t, 0, alCode, "get %s failed: %s", alias, alErr)
		assert.Contains(t, alOut, `"name": "env"`)
	}
}

func TestIntegration_Render_DirectAndSubcommand(t *testing.T) {
	t.Parallel()

	env := isolatedCatalogEnv(t)
	dir := t.TempDir()
	solFile := filepath.Join(dir, "solution.yaml")
	require.NoError(t, os.WriteFile(solFile, []byte(integrationDirectRenderSolutionYAML), 0o600))

	_, stderr, code := runScafctlWithEnv(t, env, "package", "solution", "-f", solFile, "--skip-tests")
	require.Equal(t, 0, code, "package failed: %s", stderr)

	// 1. Bare 'scafctl render' auto-discovers solution.yaml in working dir
	bareOut, stderr, code := runScafctlWithEnvInDir(t, dir, env, "render", "--no-timestamp")
	require.Equal(t, 0, code, "bare render failed: %s", stderr)
	assert.Contains(t, bareOut, "deploy-dev")

	// 2. 'scafctl render -f <file> -r env=prod --no-timestamp' matches 'scafctl render solution ...'
	directOut, stderr, code := runScafctlWithEnv(t, env, "render", "-f", solFile, "-r", "env=prod", "--no-timestamp")
	require.Equal(t, 0, code, "direct render -f failed: %s", stderr)

	subOut, stderr, code := runScafctlWithEnv(t, env, "render", "solution", "-f", solFile, "-r", "env=prod", "--no-timestamp")
	require.Equal(t, 0, code, "render solution -f failed: %s", stderr)
	assert.Equal(t, subOut, directOut)
	assert.Contains(t, directOut, "deploy-prod")

	// 3. 'scafctl render --effective -o yaml' works directly
	effOut, stderr, code := runScafctlWithEnvInDir(t, dir, env, "render", "--effective", "-o", "yaml")
	require.Equal(t, 0, code, "render --effective failed: %s", stderr)
	assert.Contains(t, effOut, "name: render-direct-demo")

	// 4. 'scafctl render <catalog-name>' and 'scafctl rn <catalog-name>' render from catalog
	catOut, stderr, code := runScafctlWithEnvInDir(t, t.TempDir(), env, "render", "render-direct-demo", "--no-timestamp")
	require.Equal(t, 0, code, "render <catalog-name> failed: %s", stderr)
	assert.Contains(t, catOut, "deploy-dev")

	aliasOut, stderr, code := runScafctlWithEnvInDir(t, t.TempDir(), env, "rn", "render-direct-demo", "--no-timestamp")
	require.Equal(t, 0, code, "rn <catalog-name> failed: %s", stderr)
	assert.Equal(t, catOut, aliasOut)
}
