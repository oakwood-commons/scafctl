// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package lint

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHasGlobMeta(t *testing.T) {
	t.Parallel()

	assert.True(t, HasGlobMeta("examples/**/solution.yaml"))
	assert.True(t, HasGlobMeta("dir/*.yaml"))
	assert.True(t, HasGlobMeta("dir/sol?.yaml"))
	assert.True(t, HasGlobMeta("dir/[ab].yaml"))
	assert.True(t, HasGlobMeta("dir/{a,b}.yaml"))
	assert.False(t, HasGlobMeta("dir/solution.yaml"))
	assert.False(t, HasGlobMeta("dir/{unclosed.yaml"))
}

func TestValidateLintFileTarget(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	solFile := filepath.Join(dir, "solution.yaml")
	require.NoError(t, os.WriteFile(solFile, []byte("apiVersion: scafctl.io/v1\nkind: Solution\n"), 0o600))
	ctx := provider.WithWorkingDirectory(context.Background(), dir)

	require.NoError(t, ValidateLintFileTarget(ctx, "", "scafctl lint"))
	require.NoError(t, ValidateLintFileTarget(ctx, "-", "scafctl lint"))
	require.NoError(t, ValidateLintFileTarget(ctx, ".", "scafctl lint"))
	require.NoError(t, ValidateLintFileTarget(ctx, "solution.yaml", "scafctl lint"))
	require.NoError(t, ValidateLintFileTarget(ctx, "**/*.yaml", "scafctl lint"))

	errBadGlob := ValidateLintFileTarget(ctx, "dir/[unclosed", "scafctl lint")
	require.ErrorIs(t, errBadGlob, ErrInvalidLintTarget)

	errURL := ValidateLintFileTarget(ctx, "https://example.com/solution.yaml", "scafctl lint")
	require.Error(t, errURL)
}

func TestExpandTargets_And_Batch(t *testing.T) {
	t.Parallel()

	root := t.TempDir()

	// 1. Recognized embedder binary filename with invalid YAML -> discovered & surfaces parse-error in Batch.
	require.NoError(t, os.WriteFile(filepath.Join(root, "mycli.yaml"), []byte("apiVersion: [\n"), 0o600))

	// 2. Embedder-configured custom action filename via settings.Run (replaces default actions.yaml).
	require.NoError(t, os.WriteFile(filepath.Join(root, "ci-workflow.yaml"), []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: custom-ci
  version: 1.0.0
spec:
  resolvers:
    msg:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: ok
  workflow:
    actions:
      echo:
        provider: message
        inputs:
          message:
            rslvr: msg
`), 0o600))
	// Default actions.yaml without solution header is ignored when ActionDiscoveryFileNames replaces it.
	require.NoError(t, os.WriteFile(filepath.Join(root, "actions.yaml"), []byte("not_a_solution: true\n"), 0o600))

	// 3. JSON solution file with top-level apiVersion/kind header is discovered; plain JSON config is skipped.
	require.NoError(t, os.WriteFile(filepath.Join(root, "app.json"), []byte(`{
  "apiVersion": "scafctl.io/v1",
  "kind": "Solution",
  "metadata": {"name": "json-sol", "version": "1.0.0"},
  "spec": {
    "resolvers": {
      "val": {
        "type": "string",
        "resolve": {"with": [{"provider": "static", "inputs": {"value": "hi"}}]}
      }
    }
  }
}`), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(root, "package.json"), []byte(`{"name": "not-scafctl"}`), 0o600))

	// 4. Brace glob target file.
	subDir := filepath.Join(root, "brace")
	require.NoError(t, os.MkdirAll(subDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(subDir, "alpha.yaml"), []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: alpha-sol
  version: 1.0.0
spec:
  resolvers:
    val:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: a
`), 0o600))

	runSettings := &settings.Run{
		BinaryName:               "mycli",
		ActionDiscoveryFileNames: []string{"ci-workflow.yaml"},
	}
	ctx := settings.IntoContext(provider.WithWorkingDirectory(context.Background(), root), runSettings)

	// Invalid --exclude pattern fails with ErrInvalidLintTarget.
	_, badExErr := ExpandTargets(ctx, []string{"."}, []string{"[unclosed"}, "mycli")
	require.ErrorIs(t, badExErr, ErrInvalidLintTarget)

	// Combining '-' with multiple targets fails with ErrInvalidLintTarget.
	_, stdinErr := ExpandTargets(ctx, []string{"-", "."}, nil, "mycli")
	require.ErrorIs(t, stdinErr, ErrInvalidLintTarget)

	expanded, err := ExpandTargets(ctx, []string{".", "brace/{alpha,beta}.yaml"}, nil, "mycli")
	require.NoError(t, err)
	assert.True(t, expanded.IsBatch)

	dispList := make([]string, 0, len(expanded.Files))
	for _, f := range expanded.Files {
		dispList = append(dispList, expanded.DisplayPaths[f])
	}
	assert.Equal(t, []string{
		"app.json",
		"brace/alpha.yaml",
		"ci-workflow.yaml",
		"mycli.yaml",
	}, dispList)

	reg, err := builtin.DefaultRegistry(context.Background())
	require.NoError(t, err)

	batch := Batch(ctx, expanded, "error", reg)
	assert.Equal(t, 4, batch.TotalFiles)
	assert.Equal(t, 3, batch.CleanFiles)
	assert.Equal(t, 1, batch.FilesWithErrors)
	assert.Equal(t, 1, batch.ErrorCount)
	require.Len(t, batch.Findings, 1)
	assert.Equal(t, "parse-error", batch.Findings[0].RuleName)
	assert.Equal(t, "mycli.yaml", batch.Findings[0].SourceFile)
}

func TestShouldUseBatchLint_IgnoresRemoteURLsAndCatalogVersionConstraints(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	assert.False(t, ShouldUseBatchLint(ctx, []string{"https://example.com/solution.yaml?ref=main"}, nil))
	assert.False(t, ShouldUseBatchLint(ctx, []string{"oci://ghcr.io/example/sol:1.0.0"}, nil))
	assert.False(t, ShouldUseBatchLint(ctx, []string{"ghcr.io/example/sol:1.*"}, nil))
	assert.False(t, ShouldUseBatchLint(ctx, []string{"my-app@1.*"}, nil))
	assert.True(t, ShouldUseBatchLint(ctx, []string{"examples/**/*.yaml"}, nil))
}

func TestBatch_WithCustomWorkingDirectoryResolvesTemplateFilesViaAbsPath(t *testing.T) {
	t.Parallel()

	// Create workspace outside process os.Getwd() so relative display paths
	// would fail template scanning if SolutionWithContext received disp instead of absFile.
	workRoot := t.TempDir()
	subDir := filepath.Join(workRoot, "nested")
	tmplDir := filepath.Join(subDir, "templates")
	require.NoError(t, os.MkdirAll(tmplDir, 0o755))

	require.NoError(t, os.WriteFile(filepath.Join(tmplDir, "hello.tmpl"), []byte("Hello {{ .onlyInTemplate }}\n"), 0o600))
	solPath := filepath.Join(subDir, "solution.yaml")
	require.NoError(t, os.WriteFile(solPath, []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: cwd-tmpl-sol
  version: 1.0.0
  description: Template ref check outside process cwd
bundle:
  include:
    - templates/*.tmpl
spec:
  resolvers:
    onlyInTemplate:
      description: Referenced exclusively from templates/hello.tmpl
      resolve:
        with:
          - provider: static
            inputs:
              value: world
  workflow:
    actions:
      noop:
        description: Placeholder action
        provider: message
        inputs:
          message: ok
`), 0o600))

	ctx := provider.WithWorkingDirectory(context.Background(), workRoot)
	expanded, err := ExpandTargets(ctx, []string{"nested"}, nil, "scafctl")
	require.NoError(t, err)
	require.Len(t, expanded.Files, 1)
	assert.Equal(t, "nested/solution.yaml", expanded.DisplayPaths[expanded.Files[0]])

	reg, err := builtin.DefaultRegistry(context.Background())
	require.NoError(t, err)

	batch := Batch(ctx, expanded, "info", reg)
	require.Len(t, batch.Files, 1)
	assert.Equal(t, "nested/solution.yaml", batch.Files[0].File)
	for _, f := range batch.Findings {
		assert.NotEqual(t, "unused-resolver", f.RuleName, "template file under --cwd must be scanned using absFile")
		assert.Equal(t, "nested/solution.yaml", f.SourceFile)
	}
}

func BenchmarkExpandTargets(b *testing.B) {
	root := b.TempDir()
	for _, name := range []string{"a", "b", "c"} {
		dir := filepath.Join(root, name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			b.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "solution.yaml"), []byte("apiVersion: scafctl.io/v1\nkind: Solution\n"), 0o600); err != nil {
			b.Fatal(err)
		}
	}
	ctx := provider.WithWorkingDirectory(context.Background(), root)

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_, _ = ExpandTargets(ctx, []string{"."}, nil, "scafctl")
	}
}

func TestFixBatch_DryRunDiffAndWrite(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	solPath := filepath.Join(dir, "solution.yaml")
	rawSol := []byte("apiVersion: scafctl.io/v1\nkind: Solution\nmetadata:\n  name: batch-fix-test\n  version: 1.0.0\n  description: Batch fix domain test\nspec:\n  resolvers:\n    my-service-name:\n      description: Service name\n      type: string\n      resolve:\n        with:\n          - provider: static\n            inputs:\n              value: hello\n")
	require.NoError(t, os.WriteFile(solPath, rawSol, 0o600))

	ctx := provider.WithWorkingDirectory(context.Background(), dir)
	expanded, err := ExpandTargets(ctx, []string{dir}, nil, "scafctl")
	require.NoError(t, err)

	// 1. Diff preview leaves file untouched on disk and emits unified diff.
	diffRes, err := FixBatch(ctx, expanded, BatchFixConfig{Diff: true}, nil)
	require.NoError(t, err)
	assert.True(t, diffRes.AnyChanged)
	assert.GreaterOrEqual(t, diffRes.TotalApplied, 1)
	assert.NotEmpty(t, diffRes.Diffs)

	diskAfterDiff, err := os.ReadFile(solPath)
	require.NoError(t, err)
	assert.Equal(t, rawSol, diskAfterDiff)

	// 2. Write mode applies fix atomically and returns residual summary without panicking on nil registry.
	writeRes, err := FixBatch(ctx, expanded, BatchFixConfig{Write: true, BaseDir: dir}, nil)
	require.NoError(t, err)
	assert.True(t, writeRes.AnyChanged)
	assert.GreaterOrEqual(t, writeRes.TotalApplied, 1)
	require.NotNil(t, writeRes.Residual)
	assert.Equal(t, 1, writeRes.Residual.TotalFiles)
	require.Len(t, writeRes.Residual.Files, 1)

	diskAfterWrite, err := os.ReadFile(solPath)
	require.NoError(t, err)
	assert.Contains(t, string(diskAfterWrite), "myServiceName:")
}
