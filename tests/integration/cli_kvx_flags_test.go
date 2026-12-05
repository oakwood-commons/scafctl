// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package integration

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/cmd/cmdutil"
	"github.com/oakwood-commons/scafctl/pkg/cmd/scafctl"
	"github.com/oakwood-commons/scafctl/pkg/paths"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func isolatedXDGEnv(t *testing.T) map[string]string {
	t.Helper()
	base := t.TempDir()
	return map[string]string{
		"XDG_CONFIG_HOME": filepath.Join(base, "config"),
		"XDG_DATA_HOME":   filepath.Join(base, "data"),
		"XDG_CACHE_HOME":  filepath.Join(base, "cache"),
		"NO_COLOR":        "1",
	}
}

func TestIntegration_KvxOutputFlags_Explain(t *testing.T) {
	t.Parallel()
	env := isolatedXDGEnv(t)

	stdout, _, code := runScafctlWithEnv(t, env, "explain", "action", "-o", "json")
	require.Equal(t, 0, code)
	var kindDoc map[string]any
	require.NoError(t, json.Unmarshal([]byte(stdout), &kindDoc))
	assert.Equal(t, "action", kindDoc["kind"])
	assert.NotEmpty(t, kindDoc["fields"])

	stdoutExpr, _, codeExpr := runScafctlWithEnv(t, env, "explain", "action.retry", "-e", "_.fields.map(f, f.name)")
	require.Equal(t, 0, codeExpr)
	lines := strings.Split(strings.TrimSpace(stdoutExpr), "\n")
	assert.Contains(t, lines, "maxAttempts")
	assert.NotContains(t, stdoutExpr, "┌")
	assert.NotContains(t, stdoutExpr, "│")

	stdoutQuiet, _, codeQuiet := runScafctlWithEnv(t, env, "explain", "action", "-o", "quiet")
	require.Equal(t, 0, codeQuiet)
	assert.Empty(t, stdoutQuiet)
}

func TestIntegration_KvxOutputFlags_ValidateSchema(t *testing.T) {
	t.Parallel()
	env := isolatedXDGEnv(t)
	dir := t.TempDir()

	schemaPath := filepath.Join(dir, "schema.json")
	validPath := filepath.Join(dir, "valid.json")
	invalidPath := filepath.Join(dir, "invalid.json")
	require.NoError(t, os.WriteFile(schemaPath, []byte(`{"type":"object","properties":{"name":{"type":"string"}},"required":["name"],"additionalProperties":false}`), 0o600))
	require.NoError(t, os.WriteFile(validPath, []byte(`{"name":"demo"}`), 0o600))
	require.NoError(t, os.WriteFile(invalidPath, []byte(`{"extra":123}`), 0o600))

	// Default plain-text output on -o auto
	stdoutAuto, _, codeAuto := runScafctlWithEnv(t, env, "validate", "schema", "--schema", schemaPath, "--data", validPath)
	require.Equal(t, 0, codeAuto)
	assert.Contains(t, stdoutAuto, "Data is valid against the schema.")
	assert.NotContains(t, stdoutAuto, "{")

	// Structured JSON output on valid and invalid inputs
	stdoutJSON, _, codeJSON := runScafctlWithEnv(t, env, "validate", "schema", "--schema", schemaPath, "--data", validPath, "-o", "json")
	require.Equal(t, 0, codeJSON)
	var validRes map[string]any
	require.NoError(t, json.Unmarshal([]byte(stdoutJSON), &validRes))
	assert.Equal(t, true, validRes["valid"])

	stdoutInv, _, codeInv := runScafctlWithEnv(t, env, "validate", "schema", "--schema", schemaPath, "--data", invalidPath, "-o", "json")
	assert.NotEqual(t, 0, codeInv)
	var invRes map[string]any
	require.NoError(t, json.Unmarshal([]byte(stdoutInv), &invRes))
	assert.Equal(t, false, invRes["valid"])

	// Quiet mode is exit-code-only
	stdoutQuiet, _, codeQuiet := runScafctlWithEnv(t, env, "validate", "schema", "--schema", schemaPath, "--data", invalidPath, "-o", "quiet")
	assert.NotEqual(t, 0, codeQuiet)
	assert.Empty(t, stdoutQuiet)
}

func TestIntegration_KvxOutputFlags_Version(t *testing.T) {
	t.Parallel()
	env := isolatedXDGEnv(t)

	stdoutAuto, _, codeAuto := runScafctlWithEnv(t, env, "version", "--offline")
	require.Equal(t, 0, codeAuto)
	lines := strings.Split(strings.TrimSpace(stdoutAuto), "\n")
	assert.Len(t, lines, 4, "default version output must remain compact 4 lines:\n%s", stdoutAuto)
	assert.NotContains(t, stdoutAuto, "┌")
	assert.NotContains(t, stdoutAuto, "│")

	stdoutExpr, _, codeExpr := runScafctlWithEnv(t, env, "version", "--offline", "-e", "_.buildVersion")
	require.Equal(t, 0, codeExpr)
	assert.NotEmpty(t, strings.TrimSpace(stdoutExpr))
	assert.Len(t, strings.Split(strings.TrimSpace(stdoutExpr), "\n"), 1)

	stdoutQuiet, _, codeQuiet := runScafctlWithEnv(t, env, "version", "--offline", "-o", "quiet")
	require.Equal(t, 0, codeQuiet)
	assert.Empty(t, stdoutQuiet)
}

func TestIntegration_KvxOutputFlags_MutatingCommandsAndPlainTextGuardrail(t *testing.T) {
	t.Parallel()
	env := isolatedXDGEnv(t)
	dir := t.TempDir()

	// 1. new solution: default stdout emits raw YAML; -o json emits envelope
	stdoutYAML, _, codeYAML := runScafctlWithEnvInDir(t, dir, env, "new", "solution", "demo-app", "-d", "Demo scaffold")
	require.Equal(t, 0, codeYAML)
	assert.Contains(t, stdoutYAML, "apiVersion: scafctl.io/v1")
	assert.NotContains(t, stdoutYAML, `"filename"`)

	outFile := filepath.Join(dir, "demo-app.yaml")
	stdoutNewJSON, _, codeNewJSON := runScafctlWithEnvInDir(t, dir, env, "new", "solution", "demo-app", "-d", "Demo scaffold", "--output-file", outFile, "-o", "json")
	require.Equal(t, 0, codeNewJSON)
	var newDoc map[string]any
	require.NoError(t, json.Unmarshal([]byte(stdoutNewJSON), &newDoc))
	assert.Equal(t, "demo-app", newDoc["name"])
	assert.Equal(t, outFile, newDoc["outputFile"])

	// 2. refactor rename resolver: default human preview vs -o json envelope
	solPath := filepath.Join(dir, "rename-sol.yaml")
	solBody := "apiVersion: scafctl.io/v1\nkind: Solution\nmetadata:\n  name: ren-demo\n  version: 1.0.0\nspec:\n  resolvers:\n    oldName:\n      resolve:\n        with:\n          - provider: static\n            inputs:\n              value: ok\n"
	require.NoError(t, os.WriteFile(solPath, []byte(solBody), 0o600))

	stdoutRenAuto, _, codeRenAuto := runScafctlWithEnvInDir(t, dir, env, "refactor", "rename", "resolver", "oldName", "newName", "-f", solPath, "--dry-run")
	require.Equal(t, 0, codeRenAuto)
	assert.Contains(t, stdoutRenAuto, "Would rename resolver")

	stdoutRenJSON, _, codeRenJSON := runScafctlWithEnvInDir(t, dir, env, "refactor", "rename", "resolver", "oldName", "newName", "-f", solPath, "-o", "json")
	require.Equal(t, 0, codeRenJSON)
	var renDoc map[string]any
	require.NoError(t, json.Unmarshal([]byte(stdoutRenJSON), &renDoc))
	assert.Equal(t, "resolver", renDoc["kind"])
	assert.Equal(t, "newName", renDoc["newName"])

	// 3. package solution & catalog delete: -o json and -o quiet
	stdoutPkgExpr, _, codePkgExpr := runScafctlWithEnvInDir(t, dir, env, "package", "solution", "-f", solPath, "-e", "_.reference")
	require.Equal(t, 0, codePkgExpr)
	assert.Equal(t, "ren-demo@1.0.0", strings.TrimSpace(stdoutPkgExpr))

	stdoutDelJSON, _, codeDelJSON := runScafctlWithEnvInDir(t, dir, env, "catalog", "delete", "ren-demo@1.0.0", "-o", "json")
	require.Equal(t, 0, codeDelJSON)
	var delDoc map[string]any
	require.NoError(t, json.Unmarshal([]byte(stdoutDelJSON), &delDoc))
	assert.Equal(t, "ren-demo", delDoc["name"])
	assert.Equal(t, true, delDoc["deleted"])

	// 4. get provider -w/-e and state list/fingerprints -o json|quiet
	stdoutProv, _, codeProv := runScafctlWithEnv(t, env, "get", "provider", "-w", "_.name == 'static'", "-o", "json")
	require.Equal(t, 0, codeProv)
	var provArr []map[string]any
	require.NoError(t, json.Unmarshal([]byte(stdoutProv), &provArr))
	require.Len(t, provArr, 1)
	assert.Equal(t, "static", provArr[0]["name"])

	statePath := filepath.Join(dir, "state.json")
	stateBody := `{"schemaVersion":3,"metadata":{"solution":"s","version":"1.0.0"},"command":{"parameters":{}},"parameters":{},"resolvers":{"env":{"value":"prod","type":"string"}},"fingerprints":{"__fingerprint:deploy:inputs":{"value":"sha256:123"}}}`
	require.NoError(t, os.WriteFile(statePath, []byte(stateBody), 0o600))

	stdoutStateExpr, _, codeStateExpr := runScafctlWithEnv(t, env, "state", "list", "--path", statePath, "-e", "_.env.value")
	require.Equal(t, 0, codeStateExpr)
	assert.Equal(t, "prod", strings.TrimSpace(stdoutStateExpr))

	stdoutFpQuiet, _, codeFpQuiet := runScafctlWithEnv(t, env, "state", "fingerprints", "--path", statePath, "-o", "quiet")
	require.Equal(t, 0, codeFpQuiet)
	assert.Empty(t, stdoutFpQuiet)
}

func TestIntegration_CustomBinaryName_ZeroHelpLeaks(t *testing.T) {
	origApp := paths.AppName()
	t.Cleanup(func() { paths.SetAppName(origApp) })

	rootCmd, cleanup := scafctl.Root(&scafctl.RootOptions{
		BinaryName: "acmecli",
	})
	defer cleanup()
	require.NotNil(t, rootCmd)

	for _, args := range [][]string{
		{"catalog", "logout", "--help"},
		{"catalog", "delete", "--help"},
		{"catalog", "tags", "--help"},
		{"config", "set", "--help"},
		{"config", "unset", "--help"},
		{"eval", "validate", "--help"},
		{"explain", "--help"},
		{"mcp", "--help"},
		{"new", "solution", "--help"},
		{"package", "plugin", "--help"},
		{"lock", "update", "--help"},
	} {
		cmd, _, err := rootCmd.Find(args[:len(args)-1])
		require.NoError(t, err)
		assert.NotContains(t, strings.ToLower(cmdutil.StripFormatFixedTokens(cmd.Short)), "scafctl", "Short leak on %v", args)
		assert.NotContains(t, strings.ToLower(cmdutil.StripFormatFixedTokens(cmd.Long)), "scafctl", "Long leak on %v", args)
		assert.NotContains(t, strings.ToLower(cmdutil.StripFormatFixedTokens(cmd.Example)), "scafctl", "Example leak on %v", args)
	}
}
