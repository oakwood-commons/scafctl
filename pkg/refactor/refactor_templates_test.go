// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package refactor

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/refindex"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/sourcepos"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func loadSolutionForTest(t *testing.T, path, content string) *solution.Solution {
	t.Helper()
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	sol := &solution.Solution{}
	sol.SetPath(path)
	require.NoError(t, sol.UnmarshalFromBytes([]byte(content)))
	return sol
}

func TestApplyMulti(t *testing.T) {
	t.Parallel()

	t.Run("edits across two files apply independently", func(t *testing.T) {
		t.Parallel()
		files := map[string][]byte{
			"a.yaml": []byte("environment: dev\n"),
			"b.tf":   []byte("env = \"{{ ._.environment }}\"\n"),
		}
		edits := []TextEdit{
			{
				Range: sourcepos.Range{
					Start: sourcepos.Position{File: "a.yaml", Line: 1, Column: 1},
					End:   sourcepos.Position{File: "a.yaml", Line: 1, Column: 12},
				},
				NewText: "env",
			},
			{
				Range: sourcepos.Range{
					Start: sourcepos.Position{File: "b.tf", Line: 1, Column: 14},
					End:   sourcepos.Position{File: "b.tf", Line: 1, Column: 25},
				},
				NewText: "env",
			},
		}

		got, err := ApplyMulti(files, edits)
		require.NoError(t, err)
		assert.Equal(t, "env: dev\n", string(got["a.yaml"]))
		assert.Equal(t, "env = \"{{ ._.env }}\"\n", string(got["b.tf"]))
		// Originals untouched.
		assert.Equal(t, "environment: dev\n", string(files["a.yaml"]))
	})

	t.Run("empty edits round-trip without mutating inputs", func(t *testing.T) {
		t.Parallel()
		orig := []byte("hello world\n")
		files := map[string][]byte{"a.yaml": orig}
		got, err := ApplyMulti(files, nil)
		require.NoError(t, err)
		assert.Equal(t, "hello world\n", string(got["a.yaml"]))
		got["a.yaml"][0] = 'H'
		assert.Equal(t, byte('h'), orig[0])
	})

	t.Run("missing buffer errors", func(t *testing.T) {
		t.Parallel()
		files := map[string][]byte{"a.yaml": []byte("hello")}
		edits := []TextEdit{{
			Range: sourcepos.Range{
				Start: sourcepos.Position{File: "missing.tf", Line: 1, Column: 1},
				End:   sourcepos.Position{File: "missing.tf", Line: 1, Column: 3},
			},
			NewText: "x",
		}}
		_, err := ApplyMulti(files, edits)
		require.Error(t, err)
		assert.Contains(t, err.Error(), `no buffer for "missing.tf"`)
	})

	t.Run("edit spanning two files errors", func(t *testing.T) {
		t.Parallel()
		files := map[string][]byte{"a.yaml": []byte("hello"), "b.tf": []byte("world")}
		edits := []TextEdit{{
			Range: sourcepos.Range{
				Start: sourcepos.Position{File: "a.yaml", Line: 1, Column: 1},
				End:   sourcepos.Position{File: "b.tf", Line: 1, Column: 3},
			},
			NewText: "x",
		}}
		_, err := ApplyMulti(files, edits)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "spans multiple files")
	})

	t.Run("overlapping edits in one file error", func(t *testing.T) {
		t.Parallel()
		files := map[string][]byte{"a.yaml": []byte("abcdef")}
		edits := []TextEdit{
			{
				Range: sourcepos.Range{
					Start: sourcepos.Position{File: "a.yaml", Line: 1, Column: 1},
					End:   sourcepos.Position{File: "a.yaml", Line: 1, Column: 5},
				},
				NewText: "x",
			},
			{
				Range: sourcepos.Range{
					Start: sourcepos.Position{File: "a.yaml", Line: 1, Column: 3},
					End:   sourcepos.Position{File: "a.yaml", Line: 1, Column: 6},
				},
				NewText: "y",
			},
		}
		_, err := ApplyMulti(files, edits)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "overlapping")
	})
}

func TestRenameSymbolWithTemplates(t *testing.T) {
	t.Parallel()

	solYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: multi-file-rename
bundle:
  include:
    - "templates/*.tf"
spec:
  resolvers:
    environment:
      resolve:
        with:
          - provider: parameter
            inputs:
              value: dev
    greeting:
      resolve:
        with:
          - provider: go-template
            inputs:
              template:
                tmpl: "{{ ._.environment }}"
`

	t.Run("templates off preserves single-file behavior", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		tplDir := filepath.Join(dir, "templates")
		require.NoError(t, os.MkdirAll(tplDir, 0o750))
		tplPath := filepath.Join(tplDir, "main.tf")
		require.NoError(t, os.WriteFile(tplPath, []byte(`env = "{{ ._.environment }}"`), 0o600))

		solPath := filepath.Join(dir, "solution.yaml")
		sol := loadSolutionForTest(t, solPath, solYAML)

		res, err := RenameSymbolWithTemplates(sol, refindex.SymbolResolver, "environment", "env", RenameOptions{})
		require.NoError(t, err)
		assert.Len(t, res.Files, 1)
		assert.Equal(t, solPath, res.Files[0].Path)
		assert.Len(t, res.Edits, 2)
		assert.False(t, res.Incomplete)
	})

	t.Run("templates on rewrites solution YAML and external template via ApplyAll", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		tplDir := filepath.Join(dir, "templates")
		require.NoError(t, os.MkdirAll(tplDir, 0o750))
		tplPath := filepath.Join(tplDir, "main.tf")
		require.NoError(t, os.WriteFile(tplPath, []byte("# comment\nenv = \"{{ ._.environment }}\"\n"), 0o600))
		untouchedPath := filepath.Join(tplDir, "other.tf")
		require.NoError(t, os.WriteFile(untouchedPath, []byte("static = true\n"), 0o600))

		solPath := filepath.Join(dir, "solution.yaml")
		sol := loadSolutionForTest(t, solPath, solYAML)

		res, err := RenameSymbolWithTemplates(sol, refindex.SymbolResolver, "environment", "env", RenameOptions{
			IncludeTemplates: true,
			SolutionDir:      dir,
		})
		require.NoError(t, err)
		assert.False(t, res.Incomplete)
		assert.Empty(t, res.Reasons)
		// Only modified files appear in Files (solution.yaml first, then main.tf; other.tf excluded).
		require.Len(t, res.Files, 2)
		assert.Equal(t, solPath, res.Files[0].Path)
		assert.Equal(t, tplPath, res.Files[1].Path)
		assert.Len(t, res.Edits, 3)

		rewritten, err := res.ApplyAll()
		require.NoError(t, err)
		assert.Contains(t, string(rewritten[solPath]), "env:")
		assert.Contains(t, string(rewritten[solPath]), "{{ ._.env }}")
		assert.Equal(t, "# comment\nenv = \"{{ ._.env }}\"\n", string(rewritten[tplPath]))
		assert.NotContains(t, rewritten, untouchedPath)
	})

	t.Run("missing solution dir returns ErrMissingSolutionDir", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		sol := loadSolutionForTest(t, filepath.Join(dir, "solution.yaml"), solYAML)

		_, err := RenameSymbolWithTemplates(sol, refindex.SymbolResolver, "environment", "env", RenameOptions{
			IncludeTemplates: true,
			SolutionDir:      "",
		})
		require.ErrorIs(t, err, ErrMissingSolutionDir)
	})

	t.Run("aborts fail-safe on unlocatable external ref", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		tplDir := filepath.Join(dir, "templates")
		require.NoError(t, os.MkdirAll(tplDir, 0o750))
		require.NoError(t, os.WriteFile(filepath.Join(tplDir, "ambiguous.tf"), []byte(`{{ .environment }}`), 0o600))

		sol := loadSolutionForTest(t, filepath.Join(dir, "solution.yaml"), solYAML)
		_, err := RenameSymbolWithTemplates(sol, refindex.SymbolResolver, "environment", "env", RenameOptions{
			IncludeTemplates: true,
			SolutionDir:      dir,
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "could not be located")
	})

	t.Run("SymbolCall ignores external templates as no-op", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		tplDir := filepath.Join(dir, "templates")
		require.NoError(t, os.MkdirAll(tplDir, 0o750))
		// Broken template would abort if scanned, proving call skips external scanning.
		require.NoError(t, os.WriteFile(filepath.Join(tplDir, "broken.tf"), []byte(`{{ broken`), 0o600))

		callYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: call-noop
bundle:
  include: ["templates/*.tf"]
spec:
  calls:
    fetch:
      provider: message
      inputs:
        message: hi
  resolvers:
    r1:
      resolve:
        with:
          - call: fetch
`
		sol := loadSolutionForTest(t, filepath.Join(dir, "solution.yaml"), callYAML)
		res, err := RenameSymbolWithTemplates(sol, refindex.SymbolCall, "fetch", "download", RenameOptions{
			IncludeTemplates: true,
			SolutionDir:      dir,
		})
		require.NoError(t, err)
		assert.Len(t, res.Files, 1)
		assert.Len(t, res.Edits, 2)
		assert.False(t, res.Incomplete)
	})

	t.Run("dynamic directory sets Incomplete and Reasons", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		dynYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: dyn-dir
spec:
  resolvers:
    environment:
      resolve:
        with:
          - provider: parameter
            inputs:
              value: dev
    files:
      resolve:
        with:
          - provider: directory
            inputs:
              path:
                expr: _.environment
`
		sol := loadSolutionForTest(t, filepath.Join(dir, "solution.yaml"), dynYAML)
		res, err := RenameSymbolWithTemplates(sol, refindex.SymbolResolver, "environment", "env", RenameOptions{
			IncludeTemplates: true,
			SolutionDir:      dir,
		})
		require.NoError(t, err)
		assert.True(t, res.Incomplete)
		assert.NotEmpty(t, res.Reasons)
	})
}
