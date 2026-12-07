// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package refindex

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/tmplfiles"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func loadSolAtPath(t *testing.T, solPath, yamlContent string) *solution.Solution {
	t.Helper()
	require.NoError(t, os.WriteFile(solPath, []byte(yamlContent), 0o600))
	sol := &solution.Solution{}
	sol.SetPath(solPath)
	require.NoError(t, sol.UnmarshalFromBytes([]byte(yamlContent)))
	return sol
}

func TestBuildWithTemplates_IndexesResolverActionAndFunction(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	tplDir := filepath.Join(dir, "templates")
	require.NoError(t, os.MkdirAll(tplDir, 0o750))

	tplPath := filepath.Join(tplDir, "main.tf")
	tplContent := `# Terraform template
env    = "{{ ._.environment }}"
out    = "{{ .__actions.deploy.results.stdout }}"
banner = "{{ greet ._.environment }}"
`
	require.NoError(t, os.WriteFile(tplPath, []byte(tplContent), 0o600))

	solYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: ext-index-test
bundle:
  include:
    - "templates/*.tf"
spec:
  functions:
    greet:
      params:
        - name: who
      template: "hi {{ .args.who }}"
  resolvers:
    environment:
      resolve:
        with:
          - provider: parameter
            inputs:
              value: dev
  workflow:
    actions:
      deploy:
        provider: message
        inputs:
          message: ok
`
	solPath := filepath.Join(dir, "solution.yaml")
	sol := loadSolAtPath(t, solPath, solYAML)

	idx, buffers, disc, err := BuildWithTemplates(sol, BuildOptions{
		IncludeTemplates: true,
		SolutionDir:      dir,
	})
	require.NoError(t, err)
	assert.False(t, disc.Incomplete)
	assert.Empty(t, disc.Reasons)
	assert.Equal(t, 0, idx.Unresolved())
	assert.Contains(t, buffers, solPath)
	assert.Contains(t, buffers, tplPath)

	// Resolver occurrences: 1 definition in solution.yaml + 2 explicit template refs in main.tf.
	resOcc := idx.Occurrences(SymbolResolver, "environment")
	require.Len(t, resOcc, 3)
	extRes := 0
	for _, r := range resOcc {
		if r.Range.Start.File == tplPath {
			extRes++
			assert.Equal(t, OriginTemplate, r.Origin)
			assert.Equal(t, tplPath, r.Range.End.File)
		}
	}
	assert.Equal(t, 2, extRes)

	// Action occurrences: 1 definition in solution.yaml + 1 template ref in main.tf.
	actOcc := idx.Occurrences(SymbolAction, "deploy")
	require.Len(t, actOcc, 2)
	assert.Equal(t, tplPath, actOcc[1].Range.Start.File)

	// Function occurrences: 1 definition in solution.yaml + 1 invocation in main.tf.
	fnOcc := idx.Occurrences(SymbolFunction, "greet")
	require.Len(t, fnOcc, 2)
	assert.Equal(t, tplPath, fnOcc[1].Range.Start.File)
	assert.Equal(t, OriginFunctionCall, fnOcc[1].Origin)
}

func TestBuildWithTemplates_CustomDelimsAndRawGlobs(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	tplDir := filepath.Join(dir, "templates")
	require.NoError(t, os.MkdirAll(tplDir, 0o750))

	customPath := filepath.Join(tplDir, "app.tf")
	require.NoError(t, os.WriteFile(customPath, []byte(`env = "<% ._.environment %>"`), 0o600))
	// Raw file with invalid Go template syntax must be excluded by rawGlobs and not cause unresolved.
	rawPath := filepath.Join(tplDir, "broken.raw")
	require.NoError(t, os.WriteFile(rawPath, []byte(`{{ not valid go template`), 0o600))

	solYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: custom-delim-test
bundle:
  include:
    - "templates/**"
spec:
  resolvers:
    environment:
      resolve:
        with:
          - provider: parameter
            inputs:
              value: prod
    src:
      resolve:
        with:
          - provider: directory
            inputs:
              path: templates
    rendered:
      dependsOn: [environment, src]
      resolve:
        with:
          - provider: go-template
            inputs:
              operation: render-tree
              entries:
                rslvr: src
              rawGlobs:
                - "*.raw"
              leftDelim: "<%"
              rightDelim: "%>"
`
	solPath := filepath.Join(dir, "solution.yaml")
	sol := loadSolAtPath(t, solPath, solYAML)

	idx, buffers, _, err := BuildWithTemplates(sol, BuildOptions{
		IncludeTemplates: true,
		SolutionDir:      dir,
	})
	require.NoError(t, err)
	assert.Equal(t, 0, idx.Unresolved())
	assert.NotContains(t, buffers, rawPath)
	require.Contains(t, buffers, customPath)

	// definition + dependsOn + custom-delim external template ref = 3.
	occ := idx.Occurrences(SymbolResolver, "environment")
	require.Len(t, occ, 3)
	foundExternal := false
	for _, r := range occ {
		if r.Range.Start.File == customPath {
			foundExternal = true
		}
	}
	assert.True(t, foundExternal)
}

func TestBuildWithTemplates_UnresolvedOnBareRefAndUnreadableFile(t *testing.T) {
	t.Parallel()

	t.Run("bare template accessor marks symbol unresolved", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		tplDir := filepath.Join(dir, "templates")
		require.NoError(t, os.MkdirAll(tplDir, 0o750))
		require.NoError(t, os.WriteFile(filepath.Join(tplDir, "bare.tpl"), []byte("{{ .environment }}"), 0o600))

		solYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: bare-ref
bundle:
  include: ["templates/*.tpl"]
spec:
  resolvers:
    environment:
      resolve:
        with:
          - provider: parameter
            inputs:
              value: dev
    other:
      resolve:
        with:
          - provider: parameter
            inputs:
              value: ok
`
		sol := loadSolAtPath(t, filepath.Join(dir, "solution.yaml"), solYAML)
		idx, _, _, err := BuildWithTemplates(sol, BuildOptions{IncludeTemplates: true, SolutionDir: dir})
		require.NoError(t, err)
		assert.Greater(t, idx.UnresolvedFor(SymbolResolver, "environment"), 0)
		// Symbol-scoped: unrelated resolver is not blocked by bare ref to environment.
		assert.Equal(t, 0, idx.UnresolvedFor(SymbolResolver, "other"))
	})

	t.Run("unreadable in-tree file registers unresolved without panic", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		missingInTree := filepath.Join(dir, "templates", "vanished.tpl")

		solYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: unreadable
spec:
  resolvers:
    environment:
      resolve:
        with:
          - provider: parameter
            inputs:
              value: dev
`
		sol := loadSolAtPath(t, filepath.Join(dir, "solution.yaml"), solYAML)
		preDisc := tmplfiles.Discovery{
			Files: []tmplfiles.DiscoveredFile{{
				Path:      missingInTree,
				Source:    tmplfiles.OriginBundleInclude,
				OutOfTree: false,
			}},
		}
		idx, _, _, err := BuildWithTemplates(sol, BuildOptions{
			IncludeTemplates: true,
			SolutionDir:      dir,
			Discovery:        &preDisc,
		})
		require.NoError(t, err)
		assert.Greater(t, idx.UnresolvedFor(SymbolResolver, "environment"), 0)
	})
}

func TestBuildWithTemplates_SkipsOutOfTreeEmptyAndSolutionFile(t *testing.T) {
	t.Parallel()

	outer := t.TempDir()
	solDir := filepath.Join(outer, "sol")
	sharedDir := filepath.Join(outer, "shared")
	tplDir := filepath.Join(solDir, "templates")
	require.NoError(t, os.MkdirAll(tplDir, 0o750))
	require.NoError(t, os.MkdirAll(sharedDir, 0o750))

	// Out-of-tree file contains invalid template syntax -- must NEVER be read.
	outFile := filepath.Join(sharedDir, "outside.tf")
	require.NoError(t, os.WriteFile(outFile, []byte("{{ broken syntax"), 0o600))
	// Empty in-tree file must not cause a spurious parse error.
	emptyFile := filepath.Join(tplDir, "empty.tf")
	require.NoError(t, os.WriteFile(emptyFile, nil, 0o600))
	// Valid in-tree file.
	inFile := filepath.Join(tplDir, "valid.tf")
	require.NoError(t, os.WriteFile(inFile, []byte("{{ ._.environment }}"), 0o600))

	solYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: out-of-tree-skip
bundle:
  include:
    - "**/*"
spec:
  resolvers:
    environment:
      resolve:
        with:
          - provider: parameter
            inputs:
              value: dev
    extDir:
      resolve:
        with:
          - provider: directory
            inputs:
              path: ../shared
`
	solPath := filepath.Join(solDir, "solution.yaml")
	sol := loadSolAtPath(t, solPath, solYAML)

	idx, buffers, disc, err := BuildWithTemplates(sol, BuildOptions{
		IncludeTemplates: true,
		SolutionDir:      solDir,
	})
	require.NoError(t, err)
	assert.Equal(t, 0, idx.Unresolved(), "out-of-tree syntax error and empty file must not cause unresolved")
	assert.NotContains(t, buffers, outFile, "out-of-tree file must never be read")
	assert.Contains(t, buffers, inFile)
	assert.NotEmpty(t, disc.Reasons)
	// definition in solution.yaml + 1 ref in valid.tf = 2 (solution.yaml not double-indexed).
	assert.Len(t, idx.Occurrences(SymbolResolver, "environment"), 2)
}

func TestBuildWithTemplates_MasksIgnoredBlocks(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	tplDir := filepath.Join(dir, "templates")
	require.NoError(t, os.MkdirAll(tplDir, 0o750))

	tplPath := filepath.Join(tplDir, "workflow.yaml")
	tplContent := `env: "{{ ._.environment }}"
token: "${{ secrets.TOKEN }}" # scafctl:ignore
{{/* scafctl:ignore:start */}}
verbatim: "{{ ._.environment }}"
{{/* scafctl:ignore:end */}}
after: "{{ ._.environment }}"
`
	require.NoError(t, os.WriteFile(tplPath, []byte(tplContent), 0o600))

	solYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: ignored-blocks-test
bundle:
  include:
    - "templates/*.yaml"
spec:
  resolvers:
    environment:
      resolve:
        with:
          - provider: static
            inputs:
              value: prod
`
	sol := loadSolAtPath(t, filepath.Join(dir, "solution.yaml"), solYAML)
	idx, _, _, err := BuildWithTemplates(sol, BuildOptions{
		IncludeTemplates: true,
		SolutionDir:      dir,
	})
	require.NoError(t, err)
	assert.Equal(t, 0, idx.Unresolved(), "ignored GitHub Actions syntax must not cause unresolved error")

	// definition in solution.yaml + line 1 + line 6 in workflow.yaml = 3 (line 4 inside ignore fence skipped).
	occ := idx.Occurrences(SymbolResolver, "environment")
	require.Len(t, occ, 3)
	var lines []int
	for _, r := range occ {
		if r.Range.Start.File == tplPath {
			lines = append(lines, r.Range.Start.Line)
		}
	}
	assert.Equal(t, []int{1, 6}, lines)
}

func TestBuildWithTemplates_ConflictingRenderConfigMarksUnresolved(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	tplDir := filepath.Join(dir, "templates")
	require.NoError(t, os.MkdirAll(tplDir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(tplDir, "app.tf"), []byte("<% ._.environment %>"), 0o600))

	solYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: conflicting-delims
spec:
  resolvers:
    environment:
      resolve:
        with:
          - provider: static
            inputs:
              value: prod
    src:
      resolve:
        with:
          - provider: directory
            inputs:
              path: templates
    rt1:
      resolve:
        with:
          - provider: go-template
            inputs:
              operation: render-tree
              entries:
                rslvr: src
              leftDelim: "<%"
              rightDelim: "%>"
    rt2:
      resolve:
        with:
          - provider: go-template
            inputs:
              operation: render-tree
              entries:
                rslvr: src
              leftDelim: "[["
              rightDelim: "]]"
`
	sol := loadSolAtPath(t, filepath.Join(dir, "solution.yaml"), solYAML)
	idx, _, disc, err := BuildWithTemplates(sol, BuildOptions{
		IncludeTemplates: true,
		SolutionDir:      dir,
	})
	require.NoError(t, err)
	assert.True(t, disc.Incomplete)
	require.Len(t, disc.Files, 1)
	assert.True(t, disc.Files[0].ConflictingConfig)
	assert.Greater(t, idx.UnresolvedFor(SymbolResolver, "environment"), 0, "conflicting render config must fail safe as unresolved")
}
