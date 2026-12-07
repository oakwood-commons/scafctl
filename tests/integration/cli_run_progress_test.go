// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package integration

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegration_CLI_ProgressFlag(t *testing.T) {
	t.Parallel()

	const progressSolutionYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: cli-progress-test
  version: 1.0.0
spec:
  resolvers:
    greeting:
      resolve:
        with:
          - provider: static
            inputs:
              value: hello-progress
  workflow:
    actions:
      condSkip:
        when:
          expr: "false"
        provider: static
        inputs:
          value: skipped
      step1:
        description: First action
        provider: static
        inputs:
          value:
            rslvr: greeting
      batch:
        dependsOn: [step1]
        forEach:
          in:
            expr: '["a", "b"]'
        provider: static
        inputs:
          value:
            expr: '__item'
    outputs:
      greeting:
        value:
          expr: '_.greeting'
`

	dir := t.TempDir()
	solFile := filepath.Join(dir, "solution.yaml")
	require.NoError(t, os.WriteFile(solFile, []byte(progressSolutionYAML), 0o600))
	env := isolatedCatalogEnv(t)
	env["TERM"] = "xterm-256color"
	unset := []string{"GITHUB_ACTIONS", "NO_COLOR", "SCAFCTL_ACTION_CIOUTPUT"}

	t.Run("default non-TTY emits concise uncolored progress and gates scrolling logs behind --verbose", func(t *testing.T) {
		t.Parallel()
		stdout, stderr, code := runBinaryIsolatedEnv(t, binaryPath, dir, unset, env,
			"run", "solution", "-f", solFile)
		require.Equal(t, 0, code, "stderr: %s", stderr)
		assert.NotContains(t, stderr, "\x1b[", "non-TTY progress must not emit ANSI escapes")
		assert.NotContains(t, stderr, "==> step1", "scrolling ==> logs must be gated behind --verbose")
		assert.NotContains(t, stderr, "condSkip", "condition skips must be hidden without --verbose")
		assert.Contains(t, stderr, "✓ step1 (")
		assert.Contains(t, stderr, "✓ batch (2/2,")
		assert.Contains(t, stdout, "Outputs:\n  greeting = hello-progress\n")

		vStdout, vStderr, vCode := runBinaryIsolatedEnv(t, binaryPath, dir, unset, env,
			"run", "solution", "-f", solFile, "--verbose")
		require.Equal(t, 0, vCode, "stderr: %s", vStderr)
		assert.Contains(t, vStderr, "==> step1: First action")
		assert.Contains(t, vStderr, "done: step1 (")
		assert.Contains(t, vStderr, "skipped: condSkip (condition)")
		assert.Contains(t, vStdout, "Outputs:\n  greeting = hello-progress\n")
	})

	t.Run("progress none and false suppress stderr progress and -o json stays pure", func(t *testing.T) {
		t.Parallel()
		for _, modeFlag := range []string{"--progress=none", "--progress=false"} {
			stdout, stderr, code := runBinaryIsolatedEnv(t, binaryPath, dir, unset, env,
				"run", "solution", "-f", solFile, modeFlag)
			require.Equal(t, 0, code, "flag=%s stderr=%s", modeFlag, stderr)
			assert.Empty(t, stderr, "flag=%s must suppress progress output", modeFlag)
			assert.Contains(t, stdout, "Outputs:\n  greeting = hello-progress\n")
		}

		jsonOut, jsonErr, jsonCode := runBinaryIsolatedEnv(t, binaryPath, dir, unset, env,
			"run", "solution", "-f", solFile, "-o", "json", "--progress")
		require.Equal(t, 0, jsonCode, "stderr: %s", jsonErr)
		assert.Empty(t, jsonErr, "structured -o json must suppress progress output")
		var doc map[string]any
		require.NoError(t, json.Unmarshal([]byte(jsonOut), &doc))
		assert.Equal(t, "succeeded", doc["status"])
	})

	t.Run("invalid --progress fails with InvalidInput across run solution, action, and resolver", func(t *testing.T) {
		t.Parallel()
		for _, args := range [][]string{
			{"run", "solution", "-f", solFile, "--progress=invalid"},
			{"run", "action", "step1", "-f", solFile, "--progress=invalid"},
			{"run", "resolver", "-f", solFile, "--progress=invalid"},
		} {
			_, stderr, code := runBinaryIsolatedEnv(t, binaryPath, dir, unset, env, args...)
			assert.Equal(t, exitcode.InvalidInput, code, "args=%v stderr=%s", args, stderr)
			assert.Contains(t, stderr, "invalid progress mode")
		}
	})

	t.Run("run resolver --progress=plain emits uncolored plain progress", func(t *testing.T) {
		t.Parallel()
		stdout, stderr, code := runBinaryIsolatedEnv(t, binaryPath, dir, unset, env,
			"run", "resolver", "-f", solFile, "--progress=plain")
		require.Equal(t, 0, code, "stderr: %s", stderr)
		assert.Contains(t, stderr, "✓ greeting (")
		assert.NotContains(t, stderr, "\x1b[")
		assert.Contains(t, stdout, "hello-progress")
	})
}
