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

func isolatedKvxEnv(t *testing.T) map[string]string {
	t.Helper()
	base := t.TempDir()
	return map[string]string{
		"XDG_CONFIG_HOME": filepath.Join(base, "config"),
		"XDG_DATA_HOME":   filepath.Join(base, "data"),
		"XDG_CACHE_HOME":  filepath.Join(base, "cache"),
		"NO_COLOR":        "1",
	}
}

func TestIntegration_KvxFlagRouting_RunAndScalarGuardrail(t *testing.T) {
	t.Parallel()

	env := isolatedKvxEnv(t)
	dir := t.TempDir()
	solPath := filepath.Join(dir, "solution.yaml")
	const solYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: int-kvx-sol
  version: 1.0.0
  description: Integration solution for kvx routing
spec:
  resolvers:
    tags:
      type: array
      resolve:
        with:
          - provider: static
            inputs:
              value:
                - alpha
                - beta
                - gamma
  workflow:
    actions:
      greet:
        provider: message
        inputs:
          message: hello-action
`
	require.NoError(t, os.WriteFile(solPath, []byte(solYAML), 0o600))

	// Scalar-slice guardrail: -e returning a slice of scalars emits bare plain-text lines.
	stdout, stderr, code := runScafctlWithEnv(t, env, "run", "resolver", "-f", solPath, "-e", "_.tags")
	require.Equal(t, 0, code, stderr)
	assert.Equal(t, "alpha\nbeta\ngamma\n", stdout)

	// run solution -e routes action envelope through kvx.
	stdout, stderr, code = runScafctlWithEnv(t, env, "run", "solution", "-f", solPath, "-e", "_.status")
	require.Equal(t, 0, code, stderr)
	assert.Equal(t, "succeeded\n", stdout)

	// run solution -o json -e evaluates expression on JSON output.
	stdout, stderr, code = runScafctlWithEnv(t, env, "run", "solution", "-f", solPath, "-o", "json", "-e", "_.status")
	require.Equal(t, 0, code, stderr)
	assert.Equal(t, "\"succeeded\"\n", stdout)

	// run solution -i fails cleanly on non-TTY instead of streaming human output.
	_, stderr, code = runScafctlWithEnv(t, env, "run", "solution", "-f", solPath, "-i")
	assert.NotEqual(t, 0, code)
	assert.Contains(t, stderr, "interactive mode requires a terminal")

	// run solution --dry-run -e routes report through kvx.
	stdout, stderr, code = runScafctlWithEnv(t, env, "run", "solution", "-f", solPath, "--dry-run", "-e", "_.solution")
	require.Equal(t, 0, code, stderr)
	assert.Equal(t, "int-kvx-sol\n", stdout)

	// run provider exposes -w/--where.
	stdout, stderr, code = runScafctlWithEnv(t, env, "run", "provider", "static", "--input", "value=ok", "-w", "_.enabled", "-e", "_.data")
	require.Equal(t, 0, code, stderr)
	assert.Equal(t, "\"ok\"\n", stdout)

	// get solution --usage honors -e and -o quiet.
	stdout, stderr, code = runScafctlWithEnv(t, env, "get", "solution", "-f", solPath, "--usage", "-e", "_.name")
	require.Equal(t, 0, code, stderr)
	assert.Equal(t, "int-kvx-sol\n", stdout)

	stdout, stderr, code = runScafctlWithEnv(t, env, "get", "solution", "-f", solPath, "--usage", "-o", "quiet")
	require.Equal(t, 0, code, stderr)
	assert.Empty(t, stdout)
}

func TestIntegration_KvxFlagRouting_TestReporterAndStateAndSnapshot(t *testing.T) {
	t.Parallel()

	env := isolatedKvxEnv(t)
	dir := t.TempDir()
	solPath := filepath.Join(dir, "solution.yaml")
	const solWithTest = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: tested-sol
  version: 1.0.0
spec:
  resolvers:
    val:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: ok
  testing:
    cases:
      basic:
        command: [run, resolver]
        assertions:
          - expression: __output.val == "ok"
`
	require.NoError(t, os.WriteFile(solPath, []byte(solWithTest), 0o600))

	// test list -o tree renders tree instead of flat reportListTable.
	stdout, stderr, code := runScafctlWithEnv(t, env, "test", "list", "-f", solPath, "-o", "tree")
	require.Equal(t, 0, code, stderr)
	assert.Contains(t, stdout, "basic")
	assert.NotContains(t, stdout, "SOLUTION  TEST")

	// test list -i fails cleanly on non-TTY.
	_, stderr, code = runScafctlWithEnv(t, env, "test", "list", "-f", solPath, "-i")
	assert.NotEqual(t, 0, code)
	assert.Contains(t, stderr, "interactive mode requires a terminal")

	// get snapshot honors -e and -o quiet.
	snapPath := filepath.Join(dir, "snap.json")
	const snapJSON = `{"metadata":{"solution":"snap-sol","version":"1.0.0","timestamp":"2026-01-01T00:00:00Z","status":"success"},"resolvers":{"val":{"status":"success","phase":1,"value":"ok"}}}`
	require.NoError(t, os.WriteFile(snapPath, []byte(snapJSON), 0o600))

	stdout, stderr, code = runScafctlWithEnv(t, env, "get", "snapshot", snapPath, "-e", "_.metadata.solution")
	require.Equal(t, 0, code, stderr)
	assert.Equal(t, "snap-sol\n", stdout)

	stdout, stderr, code = runScafctlWithEnv(t, env, "get", "snapshot", snapPath, "-o", "quiet")
	require.Equal(t, 0, code, stderr)
	assert.Empty(t, stdout)

	// state show honors -o quiet and -o tree without summary header leaks.
	statePath := filepath.Join(dir, "state.json")
	const stateJSON = `{"schemaVersion":2,"metadata":{"solution":"state-sol","version":"1.0.0"},"parameters":{"env":"dev"}}`
	require.NoError(t, os.WriteFile(statePath, []byte(stateJSON), 0o600))

	stdout, stderr, code = runScafctlWithEnv(t, env, "state", "show", "--path", statePath, "-o", "quiet")
	require.Equal(t, 0, code, stderr)
	assert.Empty(t, stdout)

	stdout, stderr, code = runScafctlWithEnv(t, env, "state", "show", "--path", statePath, "-o", "tree")
	require.Equal(t, 0, code, stderr)
	assert.Contains(t, stdout, "state-sol")
	assert.NotContains(t, stdout, "schema v2")
}

func TestIntegration_KvxFlagRouting_ConfigAuthGetAndParityCommands(t *testing.T) {
	t.Parallel()

	env := isolatedKvxEnv(t)
	cfgFile := filepath.Join(t.TempDir(), "config.yaml")
	const cfgYAML = "auth:\n  customOAuth2:\n    - name: demo-idp\n      displayName: \"Demo IDP\"\n      tokenURL: \"https://example.com/oauth/token\"\n      clientID: \"demo-client\"\n      clientSecret: \"demo-secret\"\n      defaultFlow: client_credentials\n"
	require.NoError(t, os.WriteFile(cfgFile, []byte(cfgYAML), 0o600))

	// config view & config get omit synthetic configFile key.
	stdout, stderr, code := runScafctlWithEnv(t, env, "--config", cfgFile, "config", "view", "-o", "json")
	require.Equal(t, 0, code, stderr)
	assert.NotContains(t, stdout, `"configFile"`)

	stdout, stderr, code = runScafctlWithEnv(t, env, "--config", cfgFile, "config", "get", "-o", "json")
	require.Equal(t, 0, code, stderr)
	assert.NotContains(t, stdout, `"configFile"`)

	// auth status -o quiet and -e omit human section headers.
	stdout, stderr, code = runScafctlWithEnv(t, env, "--config", cfgFile, "auth", "status", "-o", "quiet")
	require.Equal(t, 0, code, stderr)
	assert.Empty(t, stdout)

	stdout, stderr, code = runScafctlWithEnv(t, env, "--config", cfgFile, "auth", "status", "-e", "_[0].handler")
	require.Equal(t, 0, code, stderr)
	assert.Equal(t, "demo-idp\n", stdout)

	// auth diagnose -w routes through kvx instead of emitting human lines.
	stdout, _, code = runScafctlWithEnv(t, env, "--config", cfgFile, "auth", "diagnose", "-o", "json", "-w", `_.category == "registry"`)
	assert.True(t, code == 0 || code == 1)
	assert.Contains(t, stdout, `"auth registry"`)
	assert.NotContains(t, stdout, "[ok]")

	// get command -o csv includes full CommandInfo fields.
	stdout, stderr, code = runScafctlWithEnv(t, env, "get", "command", "-o", "csv")
	require.Equal(t, 0, code, stderr)
	assert.Contains(t, stdout, "hasChildren")

	// get cel functions <name> -e routes detail through kvx.
	stdout, stderr, code = runScafctlWithEnv(t, env, "get", "cel", "functions", "map.merge", "-e", "_.name")
	require.Equal(t, 0, code, stderr)
	assert.Equal(t, "map.merge\n", stdout)

	// get template functions <name> -e routes detail through kvx.
	stdout, stderr, code = runScafctlWithEnv(t, env, "get", "template", "functions", "toHcl", "-e", "_.name")
	require.Equal(t, 0, code, stderr)
	assert.Equal(t, "toHcl\n", stdout)

	// cache clear --yes -e routes ClearOutput through kvx.
	stdout, stderr, code = runScafctlWithEnv(t, env, "cache", "clear", "--kind", "http", "--name", "nonexistent-kvx-test-entry-*", "--yes", "-e", "_.removedFiles")
	require.Equal(t, 0, code, stderr)
	assert.Equal(t, "0\n", stdout)

	// credential-helper install & uninstall honor -o json and -e.
	binDir := filepath.Join(t.TempDir(), "bin")
	stdout, stderr, code = runScafctlWithEnv(t, env, "credential-helper", "install", "--bin-dir", binDir, "-o", "json")
	require.Equal(t, 0, code, stderr)
	var inst map[string]any
	require.NoError(t, json.Unmarshal([]byte(stdout), &inst))
	assert.True(t, strings.Contains(inst["helperPath"].(string), "docker-credential-"))

	stdout, stderr, code = runScafctlWithEnv(t, env, "credential-helper", "uninstall", "--bin-dir", binDir, "-e", "_.removed")
	require.Equal(t, 0, code, stderr)
	assert.Equal(t, "true\n", stdout)
}
