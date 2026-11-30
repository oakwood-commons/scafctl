// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package integration

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func TestIntegration_ActionFailureOutput(t *testing.T) {
	t.Parallel()

	defaultCIEnvVar := settings.SafeEnvPrefix(settings.CliBinaryName) + "_ACTION_CIOUTPUT"
	embedderBin := "mycli"
	embedderCIEnvVar := settings.SafeEnvPrefix(embedderBin) + "_ACTION_CIOUTPUT"

	const workflowFailureSolutionYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: buffered-action-failure-suite
  version: 0.1.0
bundle:
  plugins:
    - name: mockexec
      kind: provider
      version: ^0.1.0
spec:
  resolvers:
    apiToken:
      sensitive: true
      resolve:
        with:
          - provider: static
            inputs:
              value: super-secret-action-token
  workflow:
    actions:
      compile:
        description: Compile packages
        provider: mockexec
        inputs:
          stdout: "compile: ok\n"
          exitCode: 0
      unitTest:
        description: Execute unit tests
        dependsOn:
          - compile
        provider: mockexec
        inputs:
          stdout:
            expr: '"--- FAIL: TestHandler (0.03s)\n    auth_test.go:29: token=" + _.apiToken + "\n"'
          stderr:
            expr: '"FAIL\texample/auth\t0.031s (token=" + _.apiToken + ")\n"'
          exitCode: 1
`

	t.Run("run solution and run action print buffered stdout and stderr with secrets redacted on failure", func(t *testing.T) {
		t.Parallel()
		baseEnv := setupIsolatedCatalogWithMockExec(t, settings.CliBinaryName, "")
		solDir := t.TempDir()
		solFile := filepath.Join(solDir, "solution.yaml")
		require.NoError(t, os.WriteFile(solFile, []byte(workflowFailureSolutionYAML), 0o600))

		env := map[string]string{
			"XDG_CONFIG_HOME": baseEnv["XDG_CONFIG_HOME"],
			"XDG_DATA_HOME":   baseEnv["XDG_DATA_HOME"],
			"XDG_CACHE_HOME":  baseEnv["XDG_CACHE_HOME"],
			"NO_COLOR":        "1",
		}
		unset := []string{"GITHUB_ACTIONS", defaultCIEnvVar}

		for _, args := range [][]string{
			{"run", "solution", "-f", solFile},
			{"run", "action", "unitTest", "-f", solFile},
		} {
			stdout, stderr, code := runBinaryIsolatedEnv(t, binaryPath, solDir, unset, env, args...)
			assert.Equal(t, exitcode.ActionFailed, code, "args=%v stderr=%s", args, stderr)
			assert.Contains(t, stdout, "compile: ok\n", "args=%v", args)
			assert.Contains(t, stdout, "--- FAIL: TestHandler (0.03s)\n", "args=%v", args)
			assert.Contains(t, stdout, "token="+redact.RedactedPlaceholder, "args=%v", args)
			assert.NotContains(t, stdout, "super-secret-action-token", "args=%v", args)

			assert.Contains(t, stderr, "FAIL\texample/auth\t0.031s (token="+redact.RedactedPlaceholder+")\n", "args=%v", args)
			assert.NotContains(t, stderr, "super-secret-action-token", "args=%v", args)
			assert.Equal(t, 1, strings.Count(stdout, "--- FAIL: TestHandler"), "args=%v stdout=%s", args, stdout)
		}
	})

	t.Run("streamed action failure never duplicates stdout or stderr", func(t *testing.T) {
		t.Parallel()
		baseEnv := setupIsolatedCatalogWithMockExec(t, settings.CliBinaryName, "")
		solDir := t.TempDir()
		solFile := filepath.Join(solDir, "solution.yaml")
		streamYAML := strings.Replace(workflowFailureSolutionYAML, "exitCode: 1", "exitCode: 1\n          stream: true", 1)
		require.NoError(t, os.WriteFile(solFile, []byte(streamYAML), 0o600))

		env := map[string]string{
			"XDG_CONFIG_HOME": baseEnv["XDG_CONFIG_HOME"],
			"XDG_DATA_HOME":   baseEnv["XDG_DATA_HOME"],
			"XDG_CACHE_HOME":  baseEnv["XDG_CACHE_HOME"],
			"NO_COLOR":        "1",
		}
		unset := []string{"GITHUB_ACTIONS", defaultCIEnvVar}

		stdout, stderr, code := runBinaryIsolatedEnv(t, binaryPath, solDir, unset, env,
			"run", "solution", "-f", solFile)
		assert.Equal(t, exitcode.ActionFailed, code, "stderr: %s", stderr)
		assert.Equal(t, 1, strings.Count(stdout, "--- FAIL: TestHandler"), "stdout:\n%s", stdout)
		assert.Equal(t, 1, strings.Count(stderr, "FAIL\texample/auth"), "stderr:\n%s", stderr)
		assert.NotContains(t, stdout, "super-secret-action-token")
		assert.NotContains(t, stderr, "super-secret-action-token")
	})

	t.Run("structured json yaml and quiet modes never print raw action stdout on failure", func(t *testing.T) {
		t.Parallel()
		baseEnv := setupIsolatedCatalogWithMockExec(t, settings.CliBinaryName, "")
		solDir := t.TempDir()
		solFile := filepath.Join(solDir, "solution.yaml")
		require.NoError(t, os.WriteFile(solFile, []byte(workflowFailureSolutionYAML), 0o600))

		env := map[string]string{
			"XDG_CONFIG_HOME": baseEnv["XDG_CONFIG_HOME"],
			"XDG_DATA_HOME":   baseEnv["XDG_DATA_HOME"],
			"XDG_CACHE_HOME":  baseEnv["XDG_CACHE_HOME"],
		}
		unset := []string{"GITHUB_ACTIONS", "NO_COLOR", defaultCIEnvVar}

		// 1. -o json stays strictly valid JSON
		jsonStdout, jsonStderr, jsonCode := runBinaryIsolatedEnv(t, binaryPath, solDir, unset, env,
			"run", "solution", "-f", solFile, "-o", "json")
		assert.Equal(t, exitcode.ActionFailed, jsonCode, "stderr: %s", jsonStderr)
		var jsonDoc map[string]any
		require.NoError(t, json.Unmarshal([]byte(jsonStdout), &jsonDoc), "stdout must be valid JSON:\n%s", jsonStdout)
		assert.Equal(t, "failed", jsonDoc["status"])

		// 2. -o yaml stays strictly valid YAML
		yamlStdout, yamlStderr, yamlCode := runBinaryIsolatedEnv(t, binaryPath, solDir, unset, env,
			"run", "solution", "-f", solFile, "-o", "yaml")
		assert.Equal(t, exitcode.ActionFailed, yamlCode, "stderr: %s", yamlStderr)
		assert.False(t, strings.HasPrefix(yamlStdout, "compile: ok"), "raw action stdout must not prefix YAML document:\n%s", yamlStdout)
		var yamlDoc map[string]any
		require.NoError(t, yaml.Unmarshal([]byte(yamlStdout), &yamlDoc), "stdout must be valid YAML:\n%s", yamlStdout)
		assert.Equal(t, "failed", yamlDoc["status"])

		// 3. -o quiet and global --quiet keep stdout empty and scrub stderr diagnostics
		for _, quietArgs := range [][]string{
			{"run", "solution", "-f", solFile, "-o", "quiet"},
			{"run", "solution", "-f", solFile, "--quiet"},
			{"run", "action", "unitTest", "-f", solFile, "-o", "quiet"},
			{"run", "action", "unitTest", "-f", solFile, "--quiet"},
		} {
			qStdout, qStderr, qCode := runBinaryIsolatedEnv(t, binaryPath, solDir, unset, env, quietArgs...)
			assert.Equal(t, exitcode.ActionFailed, qCode, "args=%v stderr=%s", quietArgs, qStderr)
			assert.Empty(t, qStdout, "args=%v must keep stdout empty", quietArgs)
			assert.NotContains(t, qStderr, "super-secret-action-token", "args=%v", quietArgs)
		}
	})

	t.Run("embedder binary mycli renders buffered failure output and keeps structured and quiet modes clean", func(t *testing.T) {
		t.Parallel()
		baseEnv := setupIsolatedCatalogWithMockExec(t, embedderBin, "")
		solDir := t.TempDir()
		solFile := filepath.Join(solDir, "solution.yaml")
		require.NoError(t, os.WriteFile(solFile, []byte(workflowFailureSolutionYAML), 0o600))

		env := map[string]string{
			"XDG_CONFIG_HOME": baseEnv["XDG_CONFIG_HOME"],
			"XDG_DATA_HOME":   baseEnv["XDG_DATA_HOME"],
			"XDG_CACHE_HOME":  baseEnv["XDG_CACHE_HOME"],
			"NO_COLOR":        "1",
		}
		unset := []string{"GITHUB_ACTIONS", defaultCIEnvVar, embedderCIEnvVar}

		stdout, stderr, code := runEmbedderMyCLI(t, solDir, unset, env,
			"run", "solution", "-f", solFile)
		assert.Equal(t, exitcode.ActionFailed, code, "stderr: %s", stderr)
		assert.Contains(t, stdout, "compile: ok\n")
		assert.Contains(t, stdout, "--- FAIL: TestHandler (0.03s)\n")
		assert.NotContains(t, stdout, "super-secret-action-token")
		assert.NotContains(t, stderr, "super-secret-action-token")

		jsonOut, jsonErr, jsonCode := runEmbedderMyCLI(t, solDir, unset, env,
			"run", "solution", "-f", solFile, "-o", "json")
		assert.Equal(t, exitcode.ActionFailed, jsonCode, "stderr: %s", jsonErr)
		var jsonDoc map[string]any
		require.NoError(t, json.Unmarshal([]byte(jsonOut), &jsonDoc), "stdout must be valid JSON:\n%s", jsonOut)
		assert.Equal(t, "failed", jsonDoc["status"])

		qStdout, _, qCode := runEmbedderMyCLI(t, solDir, unset, env,
			"run", "solution", "-f", solFile, "--quiet")
		assert.Equal(t, exitcode.ActionFailed, qCode)
		assert.Empty(t, qStdout)
	})
}
