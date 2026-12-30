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

func TestIntegration_SolutionDiff_DeepFieldsAndPayloads(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	solA := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: deep-diff
  version: 1.0.0
  description: First version
spec:
  resolvers:
    greeting:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: hello
    removedRes:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: old
  calls:
    fetch:
      provider: http
      inputs:
        method: GET
  functions:
    fmt:
      cel: "_.args.v"
  workflow:
    actions:
      deploy:
        provider: exec
        inputs:
          command: "echo v1"
    outputs:
      result:
        value:
          expr: "_.greeting"
  testing:
    cases:
      smoke:
        command: [run, resolver]
        assertions:
          - contains: hello
`

	solB := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: deep-diff
  version: 2.0.0
  description: Second version
spec:
  resolvers:
    greeting:
      type: string
      sensitive: true
      resolve:
        with:
          - provider: static
            inputs:
              value: world
    addedRes:
      type: int
      resolve:
        with:
          - provider: static
            inputs:
              value: 42
  calls:
    fetch:
      provider: http
      dedup: true
      inputs:
        method: POST
  functions:
    fmt:
      cel: "_.args.v.upperAscii()"
  workflow:
    actions:
      deploy:
        provider: exec
        inputs:
          command: "echo v2"
        retry:
          maxAttempts: 3
    outputs:
      result:
        value:
          expr: "_.greeting + '!'"
  testing:
    cases:
      smoke:
        command: [run, solution]
        assertions:
          - contains: world
`

	pathA := filepath.Join(dir, "a.yaml")
	pathB := filepath.Join(dir, "b.yaml")
	require.NoError(t, os.WriteFile(pathA, []byte(solA), 0o600))
	require.NoError(t, os.WriteFile(pathB, []byte(solB), 0o600))

	jsonOut, stderr, code := runScafctl(t, "diff", "solution", "-f", pathA, "-f", pathB, "-o", "json")
	require.Equal(t, 0, code, "stderr: %s", stderr)

	var parsed struct {
		Changes []struct {
			Field    string `json:"field"`
			Type     string `json:"type"`
			OldValue any    `json:"oldValue"`
			NewValue any    `json:"newValue"`
		} `json:"changes"`
		Summary struct {
			Total int `json:"total"`
		} `json:"summary"`
	}
	require.NoError(t, json.Unmarshal([]byte(jsonOut), &parsed))
	assert.Positive(t, parsed.Summary.Total)

	byField := make(map[string]struct {
		typ      string
		oldValue any
		newValue any
	}, len(parsed.Changes))
	for _, c := range parsed.Changes {
		byField[c.Field] = struct {
			typ      string
			oldValue any
			newValue any
		}{typ: c.Type, oldValue: c.OldValue, newValue: c.NewValue}
	}

	assert.Equal(t, "added", byField["spec.resolvers.addedRes"].typ)
	assert.NotNil(t, byField["spec.resolvers.addedRes"].newValue)
	assert.Equal(t, "removed", byField["spec.resolvers.removedRes"].typ)
	assert.NotNil(t, byField["spec.resolvers.removedRes"].oldValue)

	assert.Equal(t, "world", byField["spec.resolvers.greeting.resolve.with[0].inputs.value"].newValue)
	assert.Equal(t, true, byField["spec.resolvers.greeting.sensitive"].newValue)
	assert.Equal(t, "POST", byField["spec.calls.fetch.inputs.method"].newValue)
	assert.Equal(t, true, byField["spec.calls.fetch.dedup"].newValue)
	assert.Equal(t, "_.args.v.upperAscii()", byField["spec.functions.fmt.cel"].newValue)
	assert.Equal(t, "echo v2", byField["spec.workflow.actions.deploy.inputs.command"].newValue)
	assert.Equal(t, "_.greeting + '!'", byField["spec.workflow.outputs.result.value.expr"].newValue)
	assert.Equal(t, "world", byField["spec.testing.cases.smoke.assertions[0].contains"].newValue)

	textOut, textErr, textCode := runScafctl(t, "diff", "solution", "-f", pathA, "-f", pathB)
	require.Equal(t, 0, textCode, "stderr: %s", textErr)
	assert.Contains(t, textOut, "Diff (solution):")
	assert.Contains(t, textOut, "spec.resolvers.addedRes")
	assert.Contains(t, textOut, "spec.resolvers.greeting.resolve.with[0].inputs.value")
}

func TestIntegration_BundleDiff_ModifiedMetadataResolversAndFilePayloads(t *testing.T) {
	t.Parallel()
	tmpXDG := t.TempDir()
	env := map[string]string{
		"XDG_DATA_HOME":  tmpXDG,
		"XDG_CACHE_HOME": tmpXDG,
	}

	dirA := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dirA, "templates"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dirA, "templates", "shared.txt"), []byte("hello v1\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dirA, "templates", "removed.txt"), []byte("gone soon\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dirA, "solution.yaml"), []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: greeting
  version: 1.0.0
  description: First greeting bundle
bundle:
  include:
    - templates/*.txt
  plugins:
    - name: custom-plug
      kind: provider
      version: "^1.0.0"
spec:
  resolvers:
    unchanged:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: constant
    message:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: hi
`), 0o600))

	dirB := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(dirB, "templates"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dirB, "templates", "shared.txt"), []byte("hello v2\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dirB, "templates", "added.txt"), []byte("brand new\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dirB, "templates", "data.bin"), []byte{0x00, 0xfe, 0x01, 0x02}, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dirB, "solution.yaml"), []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: greeting
  version: 2.0.0
  description: Second greeting bundle
bundle:
  include:
    - templates/*.txt
    - templates/*.bin
  plugins:
    - name: custom-plug
      kind: provider
      version: "^2.0.0"
spec:
  resolvers:
    unchanged:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: constant
    message:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: hello
`), 0o600))

	_, stderrA, codeA := runScafctlWithEnvInDir(t, dirA, env,
		"package", "solution", "-f", "solution.yaml", "--version", "1.0.0",
		"--no-vendor", "--skip-lint", "--skip-tests", "--no-verify")
	require.Equal(t, 0, codeA, "stderr: %s", stderrA)

	_, stderrB, codeB := runScafctlWithEnvInDir(t, dirB, env,
		"package", "solution", "-f", "solution.yaml", "--version", "2.0.0",
		"--no-vendor", "--skip-lint", "--skip-tests", "--no-verify", "--no-cache")
	require.Equal(t, 0, codeB, "stderr: %s", stderrB)

	humanOut, humanErr, humanCode := runScafctlWithEnv(t, env, "diff", "bundle", "greeting@1.0.0", "greeting@2.0.0")
	require.Equal(t, 0, humanCode, "stderr: %s", humanErr)
	assert.Contains(t, humanOut, "Diff (bundle):")
	assert.Contains(t, humanOut, "metadata.version")
	assert.Contains(t, humanOut, "metadata.description")
	assert.Contains(t, humanOut, "spec.resolvers.message.resolve.with[0].inputs.value")
	assert.Contains(t, humanOut, "templates/shared.txt")
	assert.Contains(t, humanOut, "templates/added.txt")
	assert.Contains(t, humanOut, "templates/removed.txt")
	assert.Contains(t, humanOut, "custom-plug")
	assert.NotContains(t, humanOut, "spec.resolvers.unchanged")

	jsonOut, jsonErr, jsonCode := runScafctlWithEnv(t, env, "diff", "bundle", "greeting@1.0.0", "greeting@2.0.0", "-o", "json")
	require.Equal(t, 0, jsonCode, "stderr: %s", jsonErr)

	var bundleDiff struct {
		Solution struct {
			Resolvers struct {
				Modified []string `json:"modified"`
			} `json:"resolvers"`
			Changes []struct {
				Field string `json:"field"`
				Type  string `json:"type"`
			} `json:"changes"`
		} `json:"solution"`
		Files struct {
			Added []struct {
				Path  string `json:"path"`
				After any    `json:"after"`
			} `json:"added"`
			Removed []struct {
				Path   string `json:"path"`
				Before any    `json:"before"`
			} `json:"removed"`
			Modified []struct {
				Path   string `json:"path"`
				Before any    `json:"before"`
				After  any    `json:"after"`
			} `json:"modified"`
		} `json:"files"`
		Plugins struct {
			Modified []struct {
				Name        string `json:"name"`
				VersionFrom string `json:"versionFrom"`
				VersionTo   string `json:"versionTo"`
			} `json:"modified"`
		} `json:"plugins"`
	}
	require.NoError(t, json.Unmarshal([]byte(jsonOut), &bundleDiff))
	assert.Equal(t, []string{"message"}, bundleDiff.Solution.Resolvers.Modified)
	assert.NotEmpty(t, bundleDiff.Solution.Changes)

	addedByPath := make(map[string]any, len(bundleDiff.Files.Added))
	for _, f := range bundleDiff.Files.Added {
		addedByPath[f.Path] = f.After
	}
	assert.Equal(t, "brand new\n", addedByPath["templates/added.txt"])
	assert.Equal(t, "(binary file, 4 B)", addedByPath["templates/data.bin"])

	require.Len(t, bundleDiff.Files.Removed, 1)
	assert.Equal(t, "gone soon\n", bundleDiff.Files.Removed[0].Before)

	require.Len(t, bundleDiff.Files.Modified, 1)
	assert.Equal(t, "hello v1\n", bundleDiff.Files.Modified[0].Before)
	assert.Equal(t, "hello v2\n", bundleDiff.Files.Modified[0].After)

	require.Len(t, bundleDiff.Plugins.Modified, 1)
	assert.Equal(t, "custom-plug", bundleDiff.Plugins.Modified[0].Name)
	assert.Equal(t, "^1.0.0", bundleDiff.Plugins.Modified[0].VersionFrom)
	assert.Equal(t, "^2.0.0", bundleDiff.Plugins.Modified[0].VersionTo)

	_, iErr, iCode := runScafctlWithEnv(t, env, "diff", "bundle", "greeting@1.0.0", "greeting@2.0.0", "-i")
	assert.NotEqual(t, 0, iCode)
	assert.Contains(t, iErr, "interactive mode requires a terminal")
}

func TestIntegration_Validate_FixDiffInteractiveAndUnified(t *testing.T) {
	t.Parallel()

	solContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: fix-diff-int
  version: 1.0.0
spec:
  resolvers:
    my-service-name:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: hello
`

	dir := t.TempDir()
	solPath := filepath.Join(dir, "solution.yaml")
	require.NoError(t, os.WriteFile(solPath, []byte(solContent), 0o600))

	// Non-interactive --diff stays unified diff text and exits ValidationFailed.
	diffOut, _, diffCode := runScafctl(t, "validate", "-f", solPath, "--fix-dry-run", "--diff")
	assert.Equal(t, exitcode.ValidationFailed, diffCode)
	assert.Contains(t, diffOut, "--- ")
	assert.Contains(t, diffOut, "+++ ")
	assert.Contains(t, diffOut, "+    myServiceName:")

	// Interactive --diff -i fails cleanly on non-TTY without mutating the file.
	for _, flag := range []string{"--fix-dry-run", "--fix"} {
		_, errOut, iCode := runScafctl(t, "validate", "-f", solPath, flag, "--diff", "-i")
		assert.NotEqual(t, 0, iCode)
		assert.Contains(t, errOut, "interactive mode requires a terminal")
	}

	got, err := os.ReadFile(solPath) //nolint:gosec // test-controlled temp file
	require.NoError(t, err)
	assert.Equal(t, solContent, string(got))

	// Batch interactive --diff -i also fails cleanly on non-TTY without mutating files.
	batchDir := t.TempDir()
	batchA := filepath.Join(batchDir, "a", "solution.yaml")
	batchB := filepath.Join(batchDir, "b", "solution.yaml")
	require.NoError(t, os.MkdirAll(filepath.Dir(batchA), 0o750))
	require.NoError(t, os.MkdirAll(filepath.Dir(batchB), 0o750))
	require.NoError(t, os.WriteFile(batchA, []byte(solContent), 0o600))
	require.NoError(t, os.WriteFile(batchB, []byte(solContent), 0o600))

	_, batchErr, batchCode := runScafctlInDir(t, batchDir, "validate", "-f", ".", "--fix-dry-run", "--diff", "-i")
	assert.NotEqual(t, 0, batchCode)
	assert.Contains(t, batchErr, "interactive mode requires a terminal")
}
