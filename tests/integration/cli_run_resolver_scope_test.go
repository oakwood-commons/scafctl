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

const resolverScopeIntegrationYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: resolver-scope-e2e
  version: 1.0.0
spec:
  resolvers:
    owner:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: core-team
    rawData:
      type: string
      internal: true
      resolve:
        with:
          - provider: static
            inputs:
              value: raw-items
    publicSecret:
      type: string
      sensitive: true
      resolve:
        with:
          - provider: static
            inputs:
              value: secret-token-val
    summary:
      type: string
      resolve:
        with:
          - provider: cel
            inputs:
              expression: "_.owner + ':' + _.rawData"
    port:
      type: int
      resolve:
        with:
          - provider: static
            inputs:
              value: 8443
    unrelated:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: ignored
  workflow:
    actions:
      announce:
        provider: message
        inputs:
          message:
            rslvr: summary
`

func TestIntegration_RunResolver_PositionalScope(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	solFile := filepath.Join(tmpDir, "solution.yaml")
	require.NoError(t, os.WriteFile(solFile, []byte(resolverScopeIntegrationYAML), 0o600))

	t.Run("single target json omits transitive and internal dependencies", func(t *testing.T) {
		t.Parallel()
		stdout, stderr, exitCode := runScafctl(t, "run", "resolver", "summary", "-f", solFile, "-o", "json")
		require.Equal(t, 0, exitCode, "stderr: %s", stderr)

		var got map[string]any
		require.NoError(t, json.Unmarshal([]byte(stdout), &got))
		assert.Equal(t, map[string]any{"summary": "core-team:raw-items"}, got)
	})

	t.Run("multiple targets with --include-deps emits requested resolvers and dependencies", func(t *testing.T) {
		t.Parallel()
		stdout, stderr, exitCode := runScafctl(t, "run", "resolver", "summary", "port", "--include-deps", "-f", solFile, "-o", "json")
		require.Equal(t, 0, exitCode, "stderr: %s", stderr)

		var got map[string]any
		require.NoError(t, json.Unmarshal([]byte(stdout), &got))
		assert.Equal(t, map[string]any{
			"owner":   "core-team",
			"rawData": "raw-items",
			"summary": "core-team:raw-items",
			"port":    float64(8443),
		}, got)
	})

	t.Run("yaml table and quiet formats scope output to requested resolvers", func(t *testing.T) {
		t.Parallel()

		yamlOut, yamlErr, yamlCode := runScafctl(t, "run", "resolver", "summary", "-f", solFile, "-o", "yaml")
		require.Equal(t, 0, yamlCode, "stderr: %s", yamlErr)
		assert.Contains(t, yamlOut, "summary: core-team:raw-items")
		assert.NotContains(t, yamlOut, "owner:")
		assert.NotContains(t, yamlOut, "rawData:")
		assert.NotContains(t, yamlOut, "unrelated:")

		tableOut, tableErr, tableCode := runScafctl(t, "run", "resolver", "summary", "-f", solFile, "-o", "table")
		require.Equal(t, 0, tableCode, "stderr: %s", tableErr)
		assert.Contains(t, tableOut, "summary")
		assert.Contains(t, tableOut, "core-team:raw-items")
		assert.NotContains(t, tableOut, "owner")
		assert.NotContains(t, tableOut, "rawData")

		quietOut, quietErr, quietCode := runScafctl(t, "run", "resolver", "summary", "-f", solFile, "-o", "quiet")
		require.Equal(t, 0, quietCode, "stderr: %s", quietErr)
		assert.Empty(t, quietOut)
	})

	t.Run("explicit internal target renders in table and json", func(t *testing.T) {
		t.Parallel()

		jsonOut, jsonErr, jsonCode := runScafctl(t, "run", "resolver", "rawData", "-f", solFile, "-o", "json")
		require.Equal(t, 0, jsonCode, "stderr: %s", jsonErr)
		var got map[string]any
		require.NoError(t, json.Unmarshal([]byte(jsonOut), &got))
		assert.Equal(t, map[string]any{"rawData": "raw-items"}, got)

		tableOut, tableErr, tableCode := runScafctl(t, "run", "resolver", "rawData", "-f", solFile, "-o", "table")
		require.Equal(t, 0, tableCode, "stderr: %s", tableErr)
		assert.Contains(t, tableOut, "rawData")
		assert.Contains(t, tableOut, "raw-items")
	})

	t.Run("--action keeps full action dependency subgraph", func(t *testing.T) {
		t.Parallel()
		stdout, stderr, exitCode := runScafctl(t, "run", "resolver", "--action", "announce", "-f", solFile, "-o", "json")
		require.Equal(t, 0, exitCode, "stderr: %s", stderr)

		var got map[string]any
		require.NoError(t, json.Unmarshal([]byte(stdout), &got))
		assert.Contains(t, got, "summary")
		assert.Contains(t, got, "owner")
		assert.Contains(t, got, "rawData")
		assert.NotContains(t, got, "unrelated")
	})

	t.Run("validate resolver scopes positional output and supports --include-deps", func(t *testing.T) {
		t.Parallel()

		scopedOut, scopedErr, scopedCode := runScafctl(t, "validate", "resolver", "summary", "-f", solFile, "-o", "json")
		require.Equal(t, 0, scopedCode, "stderr: %s", scopedErr)
		var scoped map[string]any
		require.NoError(t, json.Unmarshal([]byte(scopedOut), &scoped))
		assert.Equal(t, map[string]any{"summary": "core-team:raw-items"}, scoped)

		depsOut, depsErr, depsCode := runScafctl(t, "validate", "resolver", "summary", "--include-deps", "-f", solFile, "-o", "json")
		require.Equal(t, 0, depsCode, "stderr: %s", depsErr)
		var withDeps map[string]any
		require.NoError(t, json.Unmarshal([]byte(depsOut), &withDeps))
		assert.Contains(t, withDeps, "summary")
		assert.Contains(t, withDeps, "owner")
		assert.Contains(t, withDeps, "rawData")
	})

	t.Run("failing transitive dependency emits structured failure diagnostics", func(t *testing.T) {
		t.Parallel()

		brokenFile := filepath.Join(t.TempDir(), "broken.yaml")
		brokenYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: broken-dep-e2e
  version: 1.0.0
spec:
  resolvers:
    badDep:
      internal: true
      resolve:
        with:
          - provider: cel
            inputs:
              expression: "1 / 0"
    summary:
      resolve:
        with:
          - provider: cel
            inputs:
              expression: "string(_.badDep)"
`
		require.NoError(t, os.WriteFile(brokenFile, []byte(brokenYAML), 0o600))

		stdout, _, exitCode := runScafctl(t, "run", "resolver", "summary", "-f", brokenFile, "-o", "json")
		assert.NotEqual(t, 0, exitCode)

		var got map[string]any
		require.NoError(t, json.Unmarshal([]byte(stdout), &got))
		assert.Equal(t, "failed", got["__status"])
		assert.Contains(t, stdout, "badDep")
	})

	t.Run("-o test generated cases replay cleanly under functional test runner", func(t *testing.T) {
		t.Parallel()

		replayDir := t.TempDir()
		replaySol := filepath.Join(replayDir, "solution.yaml")
		require.NoError(t, os.WriteFile(replaySol, []byte(resolverScopeIntegrationYAML), 0o600))

		genCases := [][]string{
			{"run", "resolver", "summary", "-f", "solution.yaml", "-o", "test", "--test-name", "gen-scoped"},
			{"run", "resolver", "summary", "--include-deps", "-f", "solution.yaml", "-o", "test", "--test-name", "gen-include-deps"},
			{"run", "resolver", "--action", "announce", "-f", "solution.yaml", "-o", "test", "--test-name", "gen-action"},
			{"run", "resolver", "summary", "--resolve-all", "-f", "solution.yaml", "-o", "test", "--test-name", "gen-resolve-all"},
			{"run", "resolver", "publicSecret", "-f", "solution.yaml", "-o", "test", "--test-name", "gen-sensitive-target"},
			{"run", "resolver", "summary", "--show-execution", "-f", "solution.yaml", "-o", "test", "--test-name", "gen-show-execution"},
		}

		var casesBuf strings.Builder
		casesBuf.WriteString(resolverScopeIntegrationYAML)
		casesBuf.WriteString("  testing:\n    cases:\n")
		for _, args := range genCases {
			genOut, genErr, genCode := runScafctlInDir(t, replayDir, args...)
			require.Equal(t, 0, genCode, "args=%v stderr=%s", args, genErr)
			for _, line := range strings.Split(strings.TrimRight(genOut, "\n"), "\n") {
				casesBuf.WriteString("      " + line + "\n")
			}
		}

		require.NoError(t, os.WriteFile(replaySol, []byte(casesBuf.String()), 0o600))

		testOut, testErr, testCode := runScafctlInDir(t, replayDir, "test", "functional", "-f", "solution.yaml")
		require.Equal(t, 0, testCode, "stdout:\n%s\nstderr:\n%s", testOut, testErr)

		// Stdin parameter references cannot be replayed by functional tests and are rejected on -o test.
		stdinOut, stdinErr, stdinCode := runScafctlInDir(t, replayDir, "run", "resolver", "summary", "owner=@-", "-f", "solution.yaml", "-o", "test")
		assert.NotEqual(t, 0, stdinCode)
		assert.Empty(t, stdinOut)
		assert.Contains(t, stdinErr, "stdin parameter references")
	})
}
