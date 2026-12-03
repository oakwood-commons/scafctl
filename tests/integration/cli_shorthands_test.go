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
	"gopkg.in/yaml.v3"
)

func TestIntegration_CatalogSave_OutputFileAndStructuredFormat(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	env := map[string]string{
		"XDG_DATA_HOME":  tmpDir,
		"XDG_CACHE_HOME": tmpDir,
	}

	_, stderr, exitCode := runScafctlWithEnv(t, env, "package", "solution", "-f", "tests/integration/testdata/builtin-resolver-demo.yaml", "--version", "1.2.0")
	require.Equal(t, 0, exitCode, "stderr: %s", stderr)

	// JSON output via -o json alongside --output-file.
	jsonTar := filepath.Join(tmpDir, "demo-json.tar")
	stdout, stderr, exitCode := runScafctlWithEnv(t, env, "catalog", "save", "builtin-resolver-demo@1.2.0", "--output-file", jsonTar, "-o", "json")
	require.Equal(t, 0, exitCode, "stderr: %s", stderr)
	assert.FileExists(t, jsonTar)

	var jsonOut struct {
		Name       string `json:"name"`
		Version    string `json:"version"`
		Kind       string `json:"kind"`
		Digest     string `json:"digest"`
		Size       int64  `json:"size"`
		OutputPath string `json:"outputPath"`
	}
	require.NoError(t, json.Unmarshal([]byte(stdout), &jsonOut), "stdout must be valid JSON: %s", stdout)
	assert.Equal(t, "builtin-resolver-demo", jsonOut.Name)
	assert.Equal(t, "1.2.0", jsonOut.Version)
	assert.Equal(t, "solution", jsonOut.Kind)
	assert.True(t, strings.HasPrefix(jsonOut.Digest, "sha256:"), "digest=%s", jsonOut.Digest)
	jsonInfo, statErr := os.Stat(jsonTar)
	require.NoError(t, statErr)
	assert.Equal(t, jsonInfo.Size(), jsonOut.Size)
	assert.Equal(t, jsonTar, jsonOut.OutputPath)

	// Unsupported -o test is rejected before overwriting an existing archive.
	_, stderr, exitCode = runScafctlWithEnv(t, env, "catalog", "save", "builtin-resolver-demo@1.2.0", "--output-file", jsonTar, "-o", "test")
	assert.NotEqual(t, 0, exitCode)
	assert.Contains(t, stderr, `output format "test" is not supported`)
	afterTestErrInfo, statErr := os.Stat(jsonTar)
	require.NoError(t, statErr)
	assert.Equal(t, jsonInfo.Size(), afterTestErrInfo.Size(), "existing archive must remain intact")

	// YAML output via -o yaml alongside --output-file.
	yamlTar := filepath.Join(tmpDir, "demo-yaml.tar")
	stdout, stderr, exitCode = runScafctlWithEnv(t, env, "catalog", "save", "builtin-resolver-demo@1.2.0", "--output-file", yamlTar, "-o", "yaml")
	require.Equal(t, 0, exitCode, "stderr: %s", stderr)
	assert.FileExists(t, yamlTar)

	var yamlOut map[string]any
	require.NoError(t, yaml.Unmarshal([]byte(stdout), &yamlOut), "stdout must be valid YAML: %s", stdout)
	assert.Equal(t, "builtin-resolver-demo", yamlOut["name"])
	assert.Equal(t, "1.2.0", yamlOut["version"])

	// Quiet output via -o quiet emits nothing on stdout while still creating the archive.
	quietTar := filepath.Join(tmpDir, "demo-quiet.tar")
	stdout, stderr, exitCode = runScafctlWithEnv(t, env, "catalog", "save", "builtin-resolver-demo@1.2.0", "--output-file", quietTar, "-o", "quiet")
	require.Equal(t, 0, exitCode, "stderr: %s", stderr)
	assert.Empty(t, strings.TrimSpace(stdout))
	assert.FileExists(t, quietTar)

	// Passing a file path to -o without --output-file is rejected rather than writing to that path.
	misusedTar := filepath.Join(tmpDir, "misused.tar")
	_, stderr, exitCode = runScafctlWithEnv(t, env, "catalog", "save", "builtin-resolver-demo@1.2.0", "-o", misusedTar)
	assert.NotEqual(t, 0, exitCode)
	assert.NoFileExists(t, misusedTar)
	assert.True(t, strings.Contains(stderr, "output-file") || strings.Contains(stderr, "invalid output format"), "stderr: %s", stderr)
}

func TestIntegration_ReservedShorthands_ForceFlagsRejectShortF(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	env := map[string]string{
		"XDG_DATA_HOME":   tmpDir,
		"XDG_CONFIG_HOME": tmpDir,
		"XDG_CACHE_HOME":  tmpDir,
	}

	rejectedArgs := [][]string{
		{"auth", "login", "github", "-f"},
		{"auth", "logout", "github", "-f"},
		{"auth", "profile", "delete", "github", "work", "-f"},
		{"auth", "token", "github", "-f"},
		{"cache", "clear", "-f"},
		{"catalog", "delete", "--all", "-f"},
		{"catalog", "load", "--input", filepath.Join(tmpDir, "missing.tar"), "-f"},
		{"catalog", "pull", "ghcr.io/example/solutions/demo@1.0.0", "-f"},
		{"catalog", "push", "ghcr.io/example/solutions/demo@1.0.0", "-f"},
		{"catalog", "remote", "add", "local", "--type", "filesystem", "--path", tmpDir, "-f"},
		{"secrets", "delete", "my-secret", "-f"},
	}

	for _, args := range rejectedArgs {
		t.Run(strings.Join(args[:len(args)-1], "_"), func(t *testing.T) {
			t.Parallel()
			_, stderr, exitCode := runScafctlWithEnv(t, env, args...)
			assert.NotEqual(t, 0, exitCode, "args %v must fail", args)
			assert.Contains(t, stderr, "unknown shorthand flag: 'f'", "args %v stderr: %s", args, stderr)
		})
	}

	// Confirmation bypass uses --yes (-y); long-only --force continues to work on overwrite commands.
	stdout, stderr, exitCode := runScafctlWithEnv(t, env, "cache", "clear", "--yes", "-o", "json")
	require.Equal(t, 0, exitCode, "stderr: %s", stderr)
	assert.Contains(t, stdout, `"removedFiles"`)

	_, stderr, exitCode = runScafctlWithEnv(t, env, "catalog", "remote", "add", "mirror", "--type", "filesystem", "--path", tmpDir, "--force")
	require.Equal(t, 0, exitCode, "stderr: %s", stderr)

	// Ensure tmpDir stays clean of accidental files named after flags.
	_, err := os.Stat(filepath.Join(tmpDir, "-f"))
	assert.True(t, os.IsNotExist(err))
}
