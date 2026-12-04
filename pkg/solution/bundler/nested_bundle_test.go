// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package bundler

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// pathParent returns a parent solution that declares one source.path
// sub-solution per alias=path pair and runs each from a resolver.
func pathParent(pairs ...string) string {
	doc := solDepsHeader + "bundle:\n  solutions:\n"
	for i := 0; i < len(pairs); i += 2 {
		doc += fmt.Sprintf("    - name: %s\n      source:\n        path: %s\n", pairs[i], pairs[i+1])
	}
	doc += "spec:\n  resolvers:\n"
	for i := 0; i < len(pairs); i += 2 {
		doc += fmt.Sprintf("    run-%s:\n      resolve:\n        with:\n          - provider: solution\n            inputs:\n              source: %s\n", pairs[i], pairs[i])
	}
	return doc
}

const fileReadChild = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: child
  version: 1.0.0
spec:
  resolvers:
    template:
      resolve:
        with:
          - provider: file
            inputs:
              path: templates/child.tmpl
              operation: read
`

func relPaths(result *DiscoveryResult) []string {
	paths := make([]string, 0, len(result.LocalFiles))
	for _, f := range result.LocalFiles {
		paths = append(paths, f.RelPath)
	}
	sort.Strings(paths)
	return paths
}

func TestDiscoverFiles_PathSubSolution(t *testing.T) {
	t.Parallel()

	actionParent := solDepsHeader + `bundle:
  solutions:
    - name: deploy
      source:
        path: ./actions/deploy.yaml
spec:
  workflow:
    actions:
      deploy:
        provider: solution
        inputs:
          source: deploy
`
	includeChild := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: child
  version: 1.0.0
bundle:
  include:
    - "configs/*.yaml"
    - "missing/*.txt"
spec:
  resolvers:
    config:
      resolve:
        with:
          - provider: file
            inputs:
              path:
                expr: "'configs/' + _.env + '.yaml'"
`

	tests := []struct {
		name   string
		parent string
		files  map[string]string
		noPlan bool
		want   []string
		check  func(t *testing.T, result *DiscoveryResult)
	}{
		{
			name:   "child file and its own file reads",
			parent: pathParent("child", "./sub/child.yaml"),
			files:  map[string]string{"sub/child.yaml": fileReadChild, "sub/templates/child.tmpl": "child template"},
			want:   []string{"sub/child.yaml", "sub/templates/child.tmpl"},
		},
		{
			name:   "child run from an action",
			parent: actionParent,
			files: map[string]string{
				"actions/deploy.yaml": "apiVersion: scafctl.io/v1\nkind: Solution\nmetadata:\n  name: deploy\n  version: 1.0.0\nspec:\n  resolvers:\n    script:\n      resolve:\n        with:\n          - provider: file\n            inputs:\n              path: deploy.sh\n              operation: read\n",
				"actions/deploy.sh":   "#!/bin/bash\necho deploy",
			},
			want: []string{"actions/deploy.sh", "actions/deploy.yaml"},
		},
		{
			name:   "child bundle.include and diagnostics are scoped to the child",
			parent: pathParent("child", "./sub/child.yaml"),
			files:  map[string]string{"sub/child.yaml": includeChild, "sub/configs/dev.yaml": "env: dev", "sub/configs/prod.yaml": "env: prod"},
			want:   []string{"sub/child.yaml", "sub/configs/dev.yaml", "sub/configs/prod.yaml"},
			check: func(t *testing.T, result *DiscoveryResult) {
				assert.Equal(t, []UnmatchedInclude{{Pattern: "missing/*.txt", SolutionPath: "sub/child.yaml"}}, result.UnmatchedIncludes)
				require.NotEmpty(t, result.DynamicPaths)
				assert.Contains(t, result.DynamicPaths[0].Location, "sub/child.yaml:")
			},
		},
		{
			name:   "two aliases of the same file are bundled once",
			parent: pathParent("first", "./sub/child.yaml", "second", "./sub/child.yaml"),
			files:  map[string]string{"sub/child.yaml": fileReadChild, "sub/templates/child.tmpl": "child template"},
			want:   []string{"sub/child.yaml", "sub/templates/child.tmpl"},
		},
		{
			name:   "without a plan the child is not discovered",
			parent: pathParent("child", "./sub/child.yaml"),
			files:  map[string]string{"sub/child.yaml": fileReadChild, "sub/templates/child.tmpl": "child template"},
			noPlan: true,
			want:   []string{},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			for rel, content := range tt.files {
				writeFile(t, root, rel, content)
			}
			sol := &solution.Solution{}
			require.NoError(t, sol.UnmarshalFromBytes([]byte(tt.parent)))

			var opts []DiscoverOption
			if !tt.noPlan {
				plan, err := PlanSolutionDeps(sol, root, root)
				require.NoError(t, err)
				opts = append(opts, WithSolutionPlan(plan))
			}
			result, err := DiscoverFiles(sol, root, opts...)
			require.NoError(t, err)
			assert.Equal(t, tt.want, relPaths(result))
			for _, f := range result.LocalFiles {
				if f.RelPath == "sub/child.yaml" || f.RelPath == "actions/deploy.yaml" {
					assert.Equal(t, StaticAnalysis, f.Source)
				}
			}
			if tt.check != nil {
				tt.check(t, result)
			}
		})
	}
}

func TestDiscoverFiles_PathSubSolutionUnreadable(t *testing.T) {
	t.Parallel()

	plan := depPlan(PlannedSolutionDep{
		Dep:    solution.SubSolution{Name: "child", Source: &solution.DependencySource{Path: "./sub/child.yaml"}},
		Origin: OriginPath,
		File:   "sub/child.yaml",
	})

	t.Run("unparseable child is bundled but not walked", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		writeFile(t, root, "sub/child.yaml", "this is not valid solution yaml")
		result, err := DiscoverFiles(&solution.Solution{}, root, WithSolutionPlan(plan))
		require.NoError(t, err)
		assert.Equal(t, []string{"sub/child.yaml"}, relPaths(result))
	})

	t.Run("missing child fails", func(t *testing.T) {
		t.Parallel()
		_, err := DiscoverFiles(&solution.Solution{}, t.TempDir(), WithSolutionPlan(plan))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "file not found")
	})
}

// --- Nested Tar Extraction Tests ---

func TestExtractBundleTar_NestedBundle(t *testing.T) {
	// Create a nested bundle tar: inner tar inside the outer tar

	// Create the inner bundle tar manually
	var innerBuf bytes.Buffer
	innerTw := tar.NewWriter(&innerBuf)

	innerManifest := &BundleManifest{
		Version: 1,
		Root:    ".",
		Files: []BundleFileEntry{
			{Path: "inner-template.tmpl", Size: 13, Digest: fmt.Sprintf("sha256:%x", sha256.Sum256([]byte("inner content")))},
		},
	}
	manifestJSON, err := json.Marshal(innerManifest)
	require.NoError(t, err)
	require.NoError(t, writeToTar(innerTw, BundleManifestPath, manifestJSON))
	require.NoError(t, writeToTar(innerTw, "inner-template.tmpl", []byte("inner content")))
	require.NoError(t, innerTw.Close())

	// Create the outer bundle tar containing the inner tar as a .bundle.tar
	var outerBuf bytes.Buffer
	outerTw := tar.NewWriter(&outerBuf)

	outerManifest := &BundleManifest{
		Version: 1,
		Root:    ".",
		Files: []BundleFileEntry{
			{Path: "sub/child.yaml", Size: 11, Digest: fmt.Sprintf("sha256:%x", sha256.Sum256([]byte("child yaml")))},
			{Path: "sub/child.bundle.tar", Size: int64(innerBuf.Len()), Digest: fmt.Sprintf("sha256:%x", sha256.Sum256(innerBuf.Bytes()))},
		},
	}
	outerManifestJSON, err := json.Marshal(outerManifest)
	require.NoError(t, err)
	require.NoError(t, writeToTar(outerTw, BundleManifestPath, outerManifestJSON))
	require.NoError(t, writeToTar(outerTw, "sub/child.yaml", []byte("child yaml")))
	require.NoError(t, writeToTar(outerTw, "sub/child.bundle.tar", innerBuf.Bytes()))
	require.NoError(t, outerTw.Close())

	// Extract and verify
	destDir := t.TempDir()
	manifest, err := ExtractBundleTar(outerBuf.Bytes(), destDir)
	require.NoError(t, err)
	require.NotNil(t, manifest)

	// The inner template should be extracted into sub/ directory
	innerTemplatePath := filepath.Join(destDir, "sub", "inner-template.tmpl")
	content, err := os.ReadFile(innerTemplatePath)
	require.NoError(t, err)
	assert.Equal(t, "inner content", string(content))
}

func TestExtractBundleTar_NoNestedTar(t *testing.T) {
	// Regular tar without nested bundles should still work
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)

	manifest := &BundleManifest{
		Version: 1,
		Root:    ".",
		Files: []BundleFileEntry{
			{Path: "template.tmpl", Size: 7, Digest: fmt.Sprintf("sha256:%x", sha256.Sum256([]byte("content")))},
		},
	}
	manifestJSON, err := json.Marshal(manifest)
	require.NoError(t, err)
	require.NoError(t, writeToTar(tw, BundleManifestPath, manifestJSON))
	require.NoError(t, writeToTar(tw, "template.tmpl", []byte("content")))
	require.NoError(t, tw.Close())

	destDir := t.TempDir()
	result, err := ExtractBundleTar(buf.Bytes(), destDir)
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.Len(t, result.Files, 1)
	assert.Equal(t, "template.tmpl", result.Files[0].Path)
}

// --- Integration: Full Bundle Round-Trip with a source.path Sub-Solution ---

func TestNestedBundle_FullRoundTrip(t *testing.T) {
	tmpDir := t.TempDir()

	parentYAML := pathParent("child", "./sub/child.yaml") + `    template:
      resolve:
        with:
          - provider: file
            inputs:
              path: "parent-template.tmpl"
              operation: read
`
	writeFile(t, tmpDir, "sub/child.yaml", fileReadChild)
	writeFile(t, tmpDir, "sub/templates/child.tmpl", "child tmpl")
	writeFile(t, tmpDir, "parent-template.tmpl", "parent tmpl")

	var sol solution.Solution
	require.NoError(t, sol.UnmarshalFromBytes([]byte(parentYAML)))
	plan, err := PlanSolutionDeps(&sol, tmpDir, tmpDir)
	require.NoError(t, err)

	// Step 1: Discover files, including the source.path child's
	discovery, err := DiscoverFiles(&sol, tmpDir, WithSolutionPlan(plan))
	require.NoError(t, err)
	assert.Equal(t, []string{"parent-template.tmpl", "sub/child.yaml", "sub/templates/child.tmpl"}, relPaths(discovery))

	// Step 2: Create bundle tar
	tarData, manifest, err := CreateBundleTar(snapshotOf(t, tmpDir, discovery.LocalFiles), nil)
	require.NoError(t, err)
	require.NotNil(t, manifest)
	assert.Len(t, manifest.Files, 3)

	// Step 3: Extract and verify all files are present
	extractDir := t.TempDir()
	_, err = ExtractBundleTar(tarData, extractDir)
	require.NoError(t, err)

	for _, f := range discovery.LocalFiles {
		_, err := os.Stat(filepath.Join(extractDir, f.RelPath))
		assert.NoError(t, err, "expected file to be extracted: %s", f.RelPath)
	}
}

func TestIsNestedBundleTar(t *testing.T) {
	// Create a valid nested bundle tar
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	manifest := &BundleManifest{Version: 1, Root: ".", Files: nil}
	manifestJSON, _ := json.Marshal(manifest)
	require.NoError(t, writeToTar(tw, BundleManifestPath, manifestJSON))
	require.NoError(t, tw.Close())

	assert.True(t, isNestedBundleTar("sub/child.bundle.tar", buf.Bytes()), "should detect .bundle.tar extension")
	assert.True(t, isNestedBundleTar("sub/child.tar", buf.Bytes()), "should detect tar with bundle manifest content")
	assert.False(t, isNestedBundleTar("template.tmpl", []byte("plain text")), "should not detect plain text")
	assert.False(t, isNestedBundleTar("small.tar", []byte("too small")), "should not detect too-small content")
}
