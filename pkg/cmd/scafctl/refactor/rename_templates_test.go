// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package refactor

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/refindex"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const multiFileSolFixture = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: multi-file-cli-test # keep comment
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

const multiFileTplFixture = `# external template
env = "{{ ._.environment }}"
`

type multiFileFixture struct {
	dir     string
	solPath string
	tplPath string
}

func (f multiFileFixture) readSolution(t *testing.T) string {
	t.Helper()
	root, err := os.OpenRoot(f.dir)
	require.NoError(t, err)
	defer func() { _ = root.Close() }()
	data, err := root.ReadFile("solution.yaml")
	require.NoError(t, err)
	return string(data)
}

func (f multiFileFixture) readTemplate(t *testing.T) string {
	t.Helper()
	root, err := os.OpenRoot(f.dir)
	require.NoError(t, err)
	defer func() { _ = root.Close() }()
	data, err := root.ReadFile("templates/main.tf")
	require.NoError(t, err)
	return string(data)
}

func setupMultiFileFixture(t *testing.T) multiFileFixture {
	t.Helper()
	dir := t.TempDir()
	tplDir := filepath.Join(dir, "templates")
	require.NoError(t, os.MkdirAll(tplDir, 0o750))
	solPath := filepath.Join(dir, "solution.yaml")
	tplPath := filepath.Join(tplDir, "main.tf")
	require.NoError(t, os.WriteFile(solPath, []byte(multiFileSolFixture), 0o600))
	require.NoError(t, os.WriteFile(tplPath, []byte(multiFileTplFixture), 0o600))
	return multiFileFixture{dir: dir, solPath: solPath, tplPath: tplPath}
}

func TestRunRename_IncludeTemplatesDefaultOffLeavesExternalUntouched(t *testing.T) {
	t.Parallel()

	fix := setupMultiFileFixture(t)
	ctx, bufs := testContext(t)

	err := runRename(ctx, &renameOptions{
		File:      fix.solPath,
		CliParams: testCliParams(),
	}, refindex.SymbolResolver, "environment", "env")
	require.NoError(t, err)

	solGot := fix.readSolution(t)
	assert.Contains(t, solGot, "env:")
	assert.Contains(t, solGot, "{{ ._.env }}")

	tplGot := fix.readTemplate(t)
	assert.Equal(t, multiFileTplFixture, tplGot, "without --include-templates external file must remain untouched")
	assert.Contains(t, bufs.out.String(), "Renamed resolver")
}

func TestRunRename_IncludeTemplatesRewritesBothFiles(t *testing.T) {
	t.Parallel()

	fix := setupMultiFileFixture(t)
	ctx, bufs := testContext(t)

	err := runRename(ctx, &renameOptions{
		File:             fix.solPath,
		IncludeTemplates: true,
		CliParams:        testCliParams(),
	}, refindex.SymbolResolver, "environment", "env")
	require.NoError(t, err)

	solGot := fix.readSolution(t)
	assert.Contains(t, solGot, "env:")
	assert.Contains(t, solGot, "# keep comment")
	assert.NotContains(t, solGot, "environment")

	tplGot := fix.readTemplate(t)
	assert.Equal(t, "# external template\nenv = \"{{ ._.env }}\"\n", tplGot)

	out := bufs.out.String()
	assert.Contains(t, out, "across 2 file(s)")
	assert.Contains(t, out, fix.solPath)
	assert.Contains(t, out, fix.tplPath)
}

func TestRunRename_IncludeTemplatesDryRunAndJSON(t *testing.T) {
	t.Parallel()

	t.Run("human dry-run prints per-file edit plan without writing", func(t *testing.T) {
		t.Parallel()
		fix := setupMultiFileFixture(t)
		ctx, bufs := testContext(t)

		err := runRename(ctx, &renameOptions{
			File:             fix.solPath,
			DryRun:           true,
			IncludeTemplates: true,
			CliParams:        testCliParams(),
		}, refindex.SymbolResolver, "environment", "env")
		require.NoError(t, err)

		assert.Equal(t, multiFileSolFixture, fix.readSolution(t))
		assert.Equal(t, multiFileTplFixture, fix.readTemplate(t))

		out := bufs.out.String()
		assert.Contains(t, out, "across 2 file(s)")
		assert.Contains(t, out, fix.solPath)
		assert.Contains(t, out, fix.tplPath)
		assert.Contains(t, out, "environment -> env")
	})

	t.Run("-o json dry-run emits per-file summaries", func(t *testing.T) {
		t.Parallel()
		fix := setupMultiFileFixture(t)
		ioStreams, outBuf, errBuf := terminal.NewTestIOStreams()
		cliParams := testCliParams()
		ctx := writer.WithWriter(t.Context(), writer.New(ioStreams, cliParams))

		cmd := CommandRenameResolver(cliParams, ioStreams, "scafctl/refactor/rename")
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"environment", "env", "-f", fix.solPath, "--include-templates", "--dry-run", "-o", "json"})
		require.NoError(t, cmd.Execute())
		assert.Empty(t, errBuf.String())

		var got RenameOutput
		require.NoError(t, json.Unmarshal(outBuf.Bytes(), &got))
		assert.True(t, got.DryRun)
		assert.Equal(t, 3, got.Occurrences)
		require.Len(t, got.Files, 2)
		assert.Equal(t, fix.solPath, got.Files[0].Path)
		assert.Equal(t, fix.tplPath, got.Files[1].Path)
	})
}

func TestRunRename_IncludeTemplatesIncompleteAndOutOfTreeWarnings(t *testing.T) {
	t.Parallel()

	outer := t.TempDir()
	solDir := filepath.Join(outer, "sol")
	sharedDir := filepath.Join(outer, "shared")
	require.NoError(t, os.MkdirAll(solDir, 0o750))
	require.NoError(t, os.MkdirAll(sharedDir, 0o750))

	outFile := filepath.Join(sharedDir, "outside.tf")
	require.NoError(t, os.WriteFile(outFile, []byte(`env = "{{ ._.environment }}"`), 0o600))

	solYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: warn-test
spec:
  resolvers:
    environment:
      resolve:
        with:
          - provider: parameter
            inputs:
              value: dev
    externalDir:
      resolve:
        with:
          - provider: directory
            inputs:
              path: ../shared
    dynamicDir:
      resolve:
        with:
          - provider: directory
            inputs:
              path:
                expr: _.environment
`
	solPath := filepath.Join(solDir, "solution.yaml")
	require.NoError(t, os.WriteFile(solPath, []byte(solYAML), 0o600))

	ctx, bufs := testContext(t)
	err := runRename(ctx, &renameOptions{
		File:             solPath,
		IncludeTemplates: true,
		DryRun:           true,
		CliParams:        testCliParams(),
	}, refindex.SymbolResolver, "environment", "env")
	require.NoError(t, err)

	stderr := bufs.errOut.String()
	assert.Contains(t, stderr, "incomplete")
	assert.Contains(t, stderr, "dynamic path input")
	assert.Contains(t, stderr, "outside the solution directory")

	// Even on a real run, out-of-tree file must never be modified.
	ctxReal, _ := testContext(t)
	err = runRename(ctxReal, &renameOptions{
		File:             solPath,
		IncludeTemplates: true,
		CliParams:        testCliParams(),
	}, refindex.SymbolResolver, "environment", "env")
	require.NoError(t, err)

	sharedRoot, err := os.OpenRoot(sharedDir)
	require.NoError(t, err)
	defer func() { _ = sharedRoot.Close() }()
	outGot, err := sharedRoot.ReadFile("outside.tf")
	require.NoError(t, err)
	assert.Equal(t, `env = "{{ ._.environment }}"`, string(outGot))
}

func TestWriteFilesChecked_PreflightAndPartialFailure(t *testing.T) {
	t.Parallel()

	t.Run("preflight fails when second file is read-only leaving all files untouched", func(t *testing.T) {
		t.Parallel()
		if runtime.GOOS == "windows" || os.Geteuid() == 0 {
			t.Skip("chmod read-only test requires non-root POSIX")
		}
		dir := t.TempDir()
		f1 := filepath.Join(dir, "a.yaml")
		f2 := filepath.Join(dir, "b.tf")
		require.NoError(t, os.WriteFile(f1, []byte("orig1"), 0o600))
		require.NoError(t, os.WriteFile(f2, []byte("orig2"), 0o400))
		t.Cleanup(func() { _ = os.Chmod(f2, 0o600) })

		called := 0
		err := writeFilesChecked([]fileWriteTarget{
			{path: f1, data: []byte("new1")},
			{path: f2, data: []byte("new2")},
		}, func(_ string, _ []byte, _ os.FileMode) error {
			called++
			return nil
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "preflight check failed")
		assert.Contains(t, err.Error(), "no files were modified")
		assert.Equal(t, 0, called, "writeFn must not be called when preflight fails")
	})

	t.Run("post-preflight write error emits exact written and unwritten report", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		f1 := filepath.Join(dir, "a.yaml")
		f2 := filepath.Join(dir, "b.tf")
		f3 := filepath.Join(dir, "c.tf")
		require.NoError(t, os.WriteFile(f1, []byte("1"), 0o600))
		require.NoError(t, os.WriteFile(f2, []byte("2"), 0o600))
		require.NoError(t, os.WriteFile(f3, []byte("3"), 0o600))

		diskErr := errors.New("simulated EIO")
		err := writeFilesChecked([]fileWriteTarget{
			{path: f1, data: []byte("1b")},
			{path: f2, data: []byte("2b")},
			{path: f3, data: []byte("3b")},
		}, func(path string, _ []byte, _ os.FileMode) error {
			if path == f2 {
				return diskErr
			}
			return nil
		})
		require.Error(t, err)
		assert.ErrorIs(t, err, diskErr)
		assert.Contains(t, err.Error(), "partial multi-file write failure")
		assert.Contains(t, err.Error(), "written (1): "+f1)
		assert.Contains(t, err.Error(), "unwritten (2): "+f2+", "+f3)
	})

	t.Run("failure on first file reports none written", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		f1 := filepath.Join(dir, "a.yaml")
		require.NoError(t, os.WriteFile(f1, []byte("1"), 0o600))

		err := writeFilesChecked([]fileWriteTarget{
			{path: f1, data: []byte("1b")},
		}, func(_ string, _ []byte, _ os.FileMode) error {
			return errors.New("boom")
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "written: none")
		assert.Contains(t, err.Error(), "unwritten: "+f1)
	})
}

func TestRunRenameCall_IncludeTemplatesIsNoOp(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	tplDir := filepath.Join(dir, "templates")
	require.NoError(t, os.MkdirAll(tplDir, 0o750))
	// Broken template proves call ignores external templates completely.
	require.NoError(t, os.WriteFile(filepath.Join(tplDir, "broken.tf"), []byte("{{ broken"), 0o600))

	solPath := filepath.Join(dir, "solution.yaml")
	solYAML := `apiVersion: scafctl.io/v1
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
	require.NoError(t, os.WriteFile(solPath, []byte(solYAML), 0o600))

	ctx, bufs := testContext(t)
	err := runRename(ctx, &renameOptions{
		File:             solPath,
		IncludeTemplates: true,
		CliParams:        testCliParams(),
	}, refindex.SymbolCall, "fetch", "download")
	require.NoError(t, err)
	assert.Empty(t, bufs.errOut.String())

	dirRoot, err := os.OpenRoot(dir)
	require.NoError(t, err)
	defer func() { _ = dirRoot.Close() }()
	got, err := dirRoot.ReadFile("solution.yaml")
	require.NoError(t, err)
	assert.Contains(t, string(got), "download:")
	assert.Contains(t, string(got), "- call: download")
}

func TestCommandRefactor_AllSubcommandsHaveIncludeTemplatesAndEmbedderName(t *testing.T) {
	t.Parallel()

	p := settings.NewCliParams()
	p.ExitOnError = false
	p.BinaryName = "mycli"
	ioStreams, _, _ := terminal.NewTestIOStreams()
	root := CommandRefactor(p, ioStreams, "mycli")

	for _, sub := range []string{"resolver", "action", "call", "function"} {
		cmd, _, err := root.Find([]string{"rename", sub})
		require.NoError(t, err)
		flag := cmd.Flags().Lookup("include-templates")
		require.NotNil(t, flag, "subcommand %s must define --include-templates", sub)
		assert.Equal(t, "false", flag.DefValue)
		assert.Contains(t, cmd.Example, "mycli refactor rename "+sub)
		assert.NotContains(t, cmd.Example, "scafctl refactor rename "+sub)
	}
}

func TestRunRename_IncludeTemplatesAbortsOnUnlocatableExternalRef(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	tplDir := filepath.Join(dir, "templates")
	require.NoError(t, os.MkdirAll(tplDir, 0o750))
	tplPath := filepath.Join(tplDir, "main.tf")
	require.NoError(t, os.WriteFile(tplPath, []byte(`env = "{{ .environment }}"`), 0o600))
	solPath := filepath.Join(dir, "solution.yaml")
	require.NoError(t, os.WriteFile(solPath, []byte(multiFileSolFixture), 0o600))

	ctx, bufs := testContext(t)
	err := runRename(ctx, &renameOptions{
		File:             solPath,
		IncludeTemplates: true,
		CliParams:        testCliParams(),
	}, refindex.SymbolResolver, "environment", "env")
	require.Error(t, err)
	assert.Equal(t, exitcode.ValidationFailed, exitcode.GetCode(err))
	assert.Contains(t, bufs.errOut.String(), "could not be located")

	// Neither file may be modified.
	dirRoot, rErr := os.OpenRoot(dir)
	require.NoError(t, rErr)
	defer func() { _ = dirRoot.Close() }()
	solGot, _ := dirRoot.ReadFile("solution.yaml")
	tplGot, _ := dirRoot.ReadFile("templates/main.tf")
	assert.Equal(t, multiFileSolFixture, string(solGot))
	assert.Equal(t, `env = "{{ .environment }}"`, string(tplGot))
}
