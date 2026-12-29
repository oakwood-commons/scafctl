// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package integration

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/doctor"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTutorialsCwdWorkflow(t *testing.T) {
	t.Parallel()

	root := findProjectRoot()
	solPath := filepath.Join(root, "examples", "solutions", "tutorials", "solution.yaml")
	env := isolatedTutorialTestEnv(t)

	workDir := t.TempDir()
	out, errOut, code := runScafctlWithEnvInDir(t, workDir, env, "run", "solution", "-f", solPath)
	require.Equal(t, 0, code, "tutorials workspace materialization failed:\n%s\n%s", out, errOut)

	wsDir := filepath.Join(workDir, "scafctl-tutorials")
	readmeBytes, err := os.ReadFile(filepath.Join(wsDir, "README.md"))
	require.NoError(t, err)
	readme := string(readmeBytes)
	assert.Contains(t, readme, "Running Tracks")
	assert.Contains(t, readme, "-C getting-started/01-getting-started run solution -f hello.yaml")
	assert.Contains(t, readme, "-C core/auto-discovery run solution")
	assert.Contains(t, readme, "-C operations/config config view --config minimal-config.yaml")

	t.Run("run solution track with -C and -f", func(t *testing.T) {
		t.Parallel()
		stdout, stderr, exitCode := runScafctlWithEnvInDir(t, wsDir, env, "-C", "getting-started/01-getting-started", "run", "solution", "-f", "hello.yaml")
		require.Equal(t, 0, exitCode, "stderr: %s", stderr)
		assert.Contains(t, stdout, "Hello, World!")
	})

	t.Run("run auto-discovery track with -C without -f", func(t *testing.T) {
		t.Parallel()
		stdout, stderr, exitCode := runScafctlWithEnvInDir(t, wsDir, env, "-C", "core/auto-discovery", "run", "solution")
		require.Equal(t, 0, exitCode, "stderr: %s", stderr)
		assert.Contains(t, stdout, "Auto-discovered root solution.yaml")
	})

	t.Run("config view and config get resolve relative --config against -C", func(t *testing.T) {
		t.Parallel()
		stdout, stderr, exitCode := runScafctlWithEnvInDir(t, wsDir, env, "-C", "operations/config", "config", "view", "--config", "minimal-config.yaml", "-o", "json")
		require.Equal(t, 0, exitCode, "stderr: %s", stderr)

		var parsed map[string]any
		require.NoError(t, json.Unmarshal([]byte(stdout), &parsed))
		settingsMap, ok := parsed["settings"].(map[string]any)
		require.True(t, ok, "expected settings object in JSON output: %s", stdout)
		assert.Equal(t, "local", settingsMap["defaultCatalog"])

		getOut, getErr, getCode := runScafctlWithEnvInDir(t, wsDir, env, "-C", "operations/config", "config", "get", "settings.defaultCatalog", "--config", "minimal-config.yaml")
		require.Equal(t, 0, getCode, "stderr: %s", getErr)
		assert.Contains(t, getOut, "local")
	})

	t.Run("config validate resolves positional relative file against -C", func(t *testing.T) {
		t.Parallel()
		stdout, stderr, exitCode := runScafctlWithEnvInDir(t, wsDir, env, "-C", "operations/config", "config", "validate", "minimal-config.yaml")
		require.Equal(t, 0, exitCode, "stderr: %s", stderr)
		assert.Contains(t, stdout, "Valid:")
	})

	t.Run("doctor resolves relative --config against -C", func(t *testing.T) {
		t.Parallel()
		stdout, stderr, exitCode := runScafctlWithEnvInDir(t, wsDir, env, "-C", "core/security-hardening", "--config", "production-config.yaml", "doctor", "--offline", "--category", "config", "-o", "json")
		require.Equal(t, 0, exitCode, "stderr: %s", stderr)

		var checks []doctor.CheckResult
		require.NoError(t, json.Unmarshal([]byte(stdout), &checks))
		var found bool
		for _, chk := range checks {
			if chk.Category == doctor.CategoryConfig && chk.Check == "config file" {
				found = true
				assert.Equal(t, doctor.StatusPass, chk.Status)
				assert.Contains(t, chk.Message, "production-config.yaml")
			}
		}
		assert.True(t, found, "expected config file check in doctor JSON output")
	})

	t.Run("relative --log-file writes inside -C directory", func(t *testing.T) {
		t.Parallel()
		_, stderr, exitCode := runScafctlWithEnvInDir(t, wsDir, env, "-C", "operations/config", "--log-file", "cwd-run.log", "--log-level", "info", "version", "--offline")
		require.Equal(t, 0, exitCode, "stderr: %s", stderr)
		assert.FileExists(t, filepath.Join(wsDir, "operations", "config", "cwd-run.log"))
		assert.NoFileExists(t, filepath.Join(wsDir, "cwd-run.log"))
	})

	t.Run("invalid -C exits cleanly with --cwd error", func(t *testing.T) {
		t.Parallel()
		_, stderr, exitCode := runScafctlWithEnvInDir(t, wsDir, env, "-C", "nonexistent/track", "config", "view", "--config", "minimal-config.yaml")
		require.Equal(t, 1, exitCode)
		assert.Contains(t, stderr, "--cwd:")
		assert.Contains(t, stderr, "does not exist")
	})
}
