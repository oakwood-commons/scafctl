// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package integration

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/refactor"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const splitRootCLIFixture = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: split-cli-test
compose:
  - workflows/release.yaml
spec:
  calls:
    fetch:
      provider: message
      inputs:
        message: fetching
  functions:
    greet:
      params:
        - name: who
      template: "hello {{ .args.who }}"
  resolvers:
    region:
      resolve:
        with:
          - provider: parameter
            inputs:
              value: us-east-1
  workflow:
    actions:
      build:
        provider: message
        inputs:
          message: ok
`

const composedPartCLIFixture = `spec:
  calls:
    fetch:
      provider: message
      inputs:
        message: fetching
  functions:
    greet:
      params:
        - name: who
      template: "hello {{ .args.who }}"
  resolvers:
    areaCode:
      resolve:
        with:
          - provider: parameter
            inputs:
              value: east
  workflow:
    actions:
      deploy:
        provider: message
        inputs:
          message:
            expr: _.region
`

func writeSplitCLIFixture(t *testing.T) (dir, rootPath, composedPath string) {
	t.Helper()
	dir = t.TempDir()
	wfDir := filepath.Join(dir, "workflows")
	require.NoError(t, os.MkdirAll(wfDir, 0o750))
	rootPath = filepath.Join(dir, "solution.yaml")
	composedPath = filepath.Join(wfDir, "release.yaml")
	require.NoError(t, os.WriteFile(rootPath, []byte(splitRootCLIFixture), 0o600))
	require.NoError(t, os.WriteFile(composedPath, []byte(composedPartCLIFixture), 0o600))
	return dir, rootPath, composedPath
}

func assertSplitFilesUnchanged(t *testing.T, dir string) {
	t.Helper()
	r, err := os.OpenRoot(dir)
	require.NoError(t, err)
	defer func() { _ = r.Close() }()

	gotRoot, err := r.ReadFile("solution.yaml")
	require.NoError(t, err)
	assert.Equal(t, splitRootCLIFixture, string(gotRoot))

	gotPart, err := r.ReadFile("workflows/release.yaml")
	require.NoError(t, err)
	assert.Equal(t, composedPartCLIFixture, string(gotPart))
}

func TestIntegration_RefactorRename_RefusesSplitSolutions(t *testing.T) {
	t.Parallel()

	kinds := []struct {
		subcommand  string
		rootOld     string
		composedOld string
		newName     string
	}{
		{"resolver", "region", "areaCode", "renamedSym"},
		{"action", "build", "deploy", "renamedSym"},
		{"call", "fetch", "fetch", "renamedSym"},
		{"function", "greet", "greet", "renamedSym"},
	}

	for _, kc := range kinds {
		t.Run("compose_root_"+kc.subcommand, func(t *testing.T) {
			t.Parallel()
			dir, rootPath, _ := writeSplitCLIFixture(t)

			stdout, stderr, code := runScafctl(t, "refactor", "rename", kc.subcommand, kc.rootOld, kc.newName, "-f", rootPath)
			assert.Equal(t, exitcode.ValidationFailed, code)
			assert.Empty(t, stdout)
			assert.Contains(t, stderr, refactor.ErrComposeRoot.Error())
			assertSplitFilesUnchanged(t, dir)

			stdoutDry, stderrDry, codeDry := runScafctl(t, "refactor", "rename", kc.subcommand, kc.rootOld, kc.newName, "-f", rootPath, "--dry-run", "--include-templates")
			assert.Equal(t, exitcode.ValidationFailed, codeDry)
			assert.Empty(t, stdoutDry)
			assert.Contains(t, stderrDry, refactor.ErrComposeRoot.Error())
			assertSplitFilesUnchanged(t, dir)
		})

		t.Run("composed_file_"+kc.subcommand, func(t *testing.T) {
			t.Parallel()
			dir, _, composedPath := writeSplitCLIFixture(t)

			stdout, stderr, code := runScafctl(t, "refactor", "rename", kc.subcommand, kc.composedOld, kc.newName, "-f", composedPath)
			assert.Equal(t, exitcode.ValidationFailed, code)
			assert.Empty(t, stdout)
			assert.Contains(t, stderr, refactor.ErrComposedFile.Error())
			assertSplitFilesUnchanged(t, dir)

			stdoutDry, stderrDry, codeDry := runScafctl(t, "refactor", "rename", kc.subcommand, kc.composedOld, kc.newName, "-f", composedPath, "--dry-run", "--include-templates")
			assert.Equal(t, exitcode.ValidationFailed, codeDry)
			assert.Empty(t, stdoutDry)
			assert.Contains(t, stderrDry, refactor.ErrComposedFile.Error())
			assertSplitFilesUnchanged(t, dir)
		})
	}
}

func TestIntegration_LspRename_RefusesSplitSolutions(t *testing.T) {
	t.Parallel()

	t.Run("compose root returns ErrComposeRoot", func(t *testing.T) {
		t.Parallel()
		// "region:" is on line 18 (0-based) of splitRootCLIFixture.
		out := runLSPSession(t, splitRootCLIFixture, map[string]any{
			"jsonrpc": "2.0", "id": 2, "method": "textDocument/rename", "params": map[string]any{
				"textDocument": map[string]any{"uri": lspSessionURI},
				"position":     map[string]any{"line": 18, "character": 6},
				"newName":      "area",
			},
		})
		assert.Contains(t, out, `"error"`)
		assert.Contains(t, out, refactor.ErrComposeRoot.Error())
		assert.NotContains(t, out, `"changes"`)
	})

	t.Run("composed file returns ErrComposedFile", func(t *testing.T) {
		t.Parallel()
		// "areaCode:" is on line 12 (0-based) of composedPartCLIFixture.
		out := runLSPSession(t, composedPartCLIFixture, map[string]any{
			"jsonrpc": "2.0", "id": 2, "method": "textDocument/rename", "params": map[string]any{
				"textDocument": map[string]any{"uri": lspSessionURI},
				"position":     map[string]any{"line": 12, "character": 6},
				"newName":      "zone",
			},
		})
		assert.Contains(t, out, `"error"`)
		assert.Contains(t, out, refactor.ErrComposedFile.Error())
		assert.NotContains(t, out, `"changes"`)
	})
}

func TestIntegration_ValidateFix_StillRenamesHyphenatedInSplitRoot(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	wfDir := filepath.Join(dir, "workflows")
	require.NoError(t, os.MkdirAll(wfDir, 0o750))

	composedContent := `spec:
  workflow:
    actions:
      deploy:
        description: Deploy service
        provider: message
        inputs:
          message: ok
`
	composedPath := filepath.Join(wfDir, "release.yaml")
	require.NoError(t, os.WriteFile(composedPath, []byte(composedContent), 0o600))

	rootContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: split-validate-fix
  version: 1.0.0
  description: Split solution for validate --fix test
compose:
  - workflows/release.yaml
spec:
  resolvers:
    my-region:
      description: Deployment region
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: us-east-1
    summary:
      description: Region summary
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value:
                rslvr: my-region
`
	rootPath := filepath.Join(dir, "solution.yaml")
	require.NoError(t, os.WriteFile(rootPath, []byte(rootContent), 0o600))

	_, stderr, code := runScafctl(t, "validate", "solution", "-f", rootPath, "--fix")
	assert.Equal(t, 0, code, "stderr: %s", stderr)

	r, err := os.OpenRoot(dir)
	require.NoError(t, err)
	defer func() { _ = r.Close() }()

	gotRoot, err := r.ReadFile("solution.yaml")
	require.NoError(t, err)
	assert.Contains(t, string(gotRoot), "myRegion:")
	assert.Contains(t, string(gotRoot), "rslvr: myRegion")
	assert.NotContains(t, string(gotRoot), "my-region")

	gotComposed, err := r.ReadFile("workflows/release.yaml")
	require.NoError(t, err)
	assert.Equal(t, composedContent, string(gotComposed))
}

func TestIntegration_ValidateFix_OnComposedPartialLeavesFileUnchanged(t *testing.T) {
	t.Parallel()

	const partialContent = `spec:
  resolvers:
    my-region:
      description: Deployment region
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: us-east-1
`
	dir := t.TempDir()
	wfDir := filepath.Join(dir, "workflows")
	require.NoError(t, os.MkdirAll(wfDir, 0o750))
	partialPath := filepath.Join(wfDir, "release.yaml")
	require.NoError(t, os.WriteFile(partialPath, []byte(partialContent), 0o600))

	_, _, code := runScafctl(t, "validate", "solution", "-f", partialPath, "--fix")
	assert.NotEqual(t, 0, code)

	r, err := os.OpenRoot(dir)
	require.NoError(t, err)
	defer func() { _ = r.Close() }()

	got, err := r.ReadFile("workflows/release.yaml")
	require.NoError(t, err)
	assert.Equal(t, partialContent, string(got), "validate --fix on a composed partial must not rename hyphenated resolvers")
}

func TestIntegration_RefactorRename_SingleFileWithoutHeaderWithMetadataSucceeds(t *testing.T) {
	t.Parallel()

	content := `metadata:
  name: headerless-single # keep comment
spec:
  resolvers:
    region:
      resolve:
        with:
          - provider: parameter
            inputs:
              value: us-east-1
    label:
      dependsOn:
        - region
      resolve:
        with:
          - provider: static
            inputs:
              value:
                expr: _.region
`
	dir := t.TempDir()
	solPath := filepath.Join(dir, "solution.yaml")
	require.NoError(t, os.WriteFile(solPath, []byte(content), 0o600))

	stdout, stderr, code := runScafctl(t, "refactor", "rename", "resolver", "region", "area", "-f", solPath)
	assert.Equal(t, 0, code, "stderr: %s", stderr)
	assert.Contains(t, stdout, "Renamed resolver")

	r, err := os.OpenRoot(dir)
	require.NoError(t, err)
	defer func() { _ = r.Close() }()

	got, err := r.ReadFile("solution.yaml")
	require.NoError(t, err)
	assert.Contains(t, string(got), "area:")
	assert.Contains(t, string(got), "- area")
	assert.Contains(t, string(got), "expr: _.area")
	assert.NotContains(t, string(got), "region")
	assert.Contains(t, string(got), "# keep comment")
}
