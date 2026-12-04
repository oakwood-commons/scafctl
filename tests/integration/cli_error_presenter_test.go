// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package integration

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegration_ErrorPresenter_NoSolutionFoundHintAndQuiet(t *testing.T) {
	t.Parallel()

	emptyDir := t.TempDir()
	env := isolatedCatalogEnv(t)

	stdout, stderr, code := runScafctlWithEnv(t, env, "--cwd", emptyDir, "--no-color", "run", "solution")
	assert.Equal(t, exitcode.FileNotFound, code)
	assert.Empty(t, stdout)
	assert.Contains(t, stderr, "no solution path provided")
	assert.Contains(t, stderr, `Hint: pass -f <path> or run 'scafctl new solution <name> --description "<description>" --output-file solution.yaml' to scaffold one.`)

	stdoutQ, stderrQ, codeQ := runScafctlWithEnv(t, env, "--cwd", emptyDir, "--no-color", "--quiet", "run", "solution")
	assert.Equal(t, exitcode.FileNotFound, codeQ)
	assert.Empty(t, stdoutQ)
	assert.Contains(t, stderrQ, "no solution path provided")
	assert.NotContains(t, stderrQ, "Hint:", "--quiet must suppress remediation hints while keeping the error visible")
}

func TestIntegration_ErrorPresenter_FileNotFoundDeduplicationAndDebug(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	missing := filepath.Join(dir, "nonexistent.yaml")
	env := isolatedCatalogEnv(t)

	stdout, stderr, code := runScafctlWithEnv(t, env, "--no-color", "build", "solution", "-f", missing, "--version", "1.0.0")
	assert.Equal(t, exitcode.FileNotFound, code)
	assert.Empty(t, stdout)
	assert.Contains(t, stderr, "reading solution")
	assert.Contains(t, stderr, "nonexistent.yaml")
	assert.NotContains(t, stderr, "loading solution:", "outer pass-through wrapper must be deduplicated")
	assert.NotContains(t, stderr, "open "+missing, "duplicate *fs.PathError path suffix must be collapsed")

	_, debugStderr, debugCode := runScafctlWithEnv(t, env, "--no-color", "--debug", "build", "solution", "-f", missing, "--version", "1.0.0")
	assert.Equal(t, exitcode.FileNotFound, debugCode)
	assert.Contains(t, debugStderr, "loading solution: reading solution")
	assert.Contains(t, debugStderr, "open "+missing)
}

func TestIntegration_ErrorPresenter_MalformedReferenceHint(t *testing.T) {
	t.Parallel()

	env := isolatedCatalogEnv(t)

	stdout, stderr, code := runScafctlWithEnv(t, env, "--no-color", "run", "solution", "my-app@")
	assert.Equal(t, exitcode.InvalidInput, code)
	assert.Empty(t, stdout)
	assert.Contains(t, stderr, "invalid solution reference")
	assert.Contains(t, stderr, "Hint:")
	assert.Contains(t, stderr, "my-app@1.2.0")
	assert.Contains(t, stderr, "-f ./solution.yaml")
}

func TestIntegration_ErrorPresenter_AmbiguousSolutionNoDuplicateHint(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	for _, name := range []string{"solution.yaml", "scafctl.yaml"} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(grammarCatalogSolutionYAML), 0o600))
	}
	env := isolatedCatalogEnv(t)

	stdout, stderr, code := runScafctlWithEnv(t, env, "--cwd", dir, "--no-color", "build", "solution", "--version", "1.0.0")
	assert.Equal(t, exitcode.InvalidInput, code)
	assert.Empty(t, stdout)
	assert.Contains(t, stderr, "multiple solution files found")
	assert.Contains(t, stderr, "solution.yaml")
	assert.Contains(t, stderr, "scafctl.yaml")
	assert.Contains(t, stderr, "use -f/--file")
	assert.Equal(t, 0, strings.Count(stderr, "Hint:"), "inline -f/--file guidance must not emit a duplicate Hint: line")
}

func TestIntegration_ErrorPresenter_ValidateSchemaFileNotFoundDeduplication(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	dataFile := filepath.Join(dir, "data.yaml")
	require.NoError(t, os.WriteFile(dataFile, []byte("name: demo\n"), 0o600))
	missingSchema := filepath.Join(dir, "missing-schema.json")
	env := isolatedCatalogEnv(t)

	stdout, stderr, code := runScafctlWithEnv(t, env, "--no-color", "validate", "schema", "--schema", missingSchema, "--data", dataFile)
	assert.Equal(t, exitcode.FileNotFound, code)
	assert.Empty(t, stdout)
	assert.Contains(t, stderr, "reading schema file")
	assert.Contains(t, stderr, "missing-schema.json")
	assert.NotContains(t, stderr, "open "+missingSchema)
}

func TestIntegration_ErrorPresenter_MalformedLockFileHint(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "solution.yaml"), []byte(grammarCatalogSolutionYAML), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "solution.lock"), []byte("version: [\n"), 0o600))
	env := isolatedCatalogEnv(t)

	stdout, stderr, code := runScafctlWithEnv(t, env, "--cwd", dir, "--no-color", "run", "solution")
	assert.Equal(t, exitcode.InvalidInput, code)
	assert.Empty(t, stdout)
	assert.Contains(t, stderr, "Hint: repair or restore solution.lock, or remove it and run 'scafctl build solution' to regenerate it.")
	assert.NotContains(t, stderr, "lock update")
	assert.NotContains(t, stderr, "plugins install")
}
