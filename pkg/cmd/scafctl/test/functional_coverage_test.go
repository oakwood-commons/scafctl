// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution/load"
	"github.com/oakwood-commons/scafctl/pkg/solution/source"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newFuncTestCtx creates the context and writer needed for runFunctional tests.
func newFuncTestCtx(t *testing.T) (context.Context, *bytes.Buffer) {
	t.Helper()
	var buf bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &buf, &buf, false)
	cliParams := settings.NewCliParams()
	w := writer.New(ioStreams, cliParams)
	ctx := writer.WithWriter(context.Background(), w)
	return ctx, &buf
}

// ── runFunctional error path tests ────────────────────────────────────────────

// TestRunFunctional_NoPathProvided verifies that runFunctional returns an error
// when no file, no tests-path, and no auto-discoverable solution exist.
func TestRunFunctional_NoPathProvided(t *testing.T) {
	ctx, _ := newFuncTestCtx(t)

	// Use a temp dir as CWD so auto-discovery finds nothing
	tmpDir := t.TempDir()
	t.Chdir(tmpDir)

	opts := &FunctionalOptions{
		IOStreams: terminal.NewIOStreams(nil, nil, nil, false),
		CliParams: settings.NewCliParams(),
		// File, TestsPath are both empty — simulates "no solution path provided"
		// Auto-discovery will also return empty since temp dir is empty
	}

	err := runFunctional(ctx, opts)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no solution path provided")
}

// TestRunFunctional_AutoDiscover_NotFound verifies discovery honors the
// context working directory and keeps the --tests-path hint.
func TestRunFunctional_AutoDiscover_NotFound(t *testing.T) {
	t.Parallel()

	ctx, _ := discoveryDir(t, false)
	streams, _, errOut := terminal.NewTestIOStreams()
	cliParams := settings.NewCliParams()
	ctx = writer.WithWriter(ctx, writer.New(streams, cliParams))

	err := runFunctional(ctx, &FunctionalOptions{IOStreams: streams, CliParams: cliParams})
	require.ErrorIs(t, err, load.ErrNoSolutionFound)
	assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))
	assert.Contains(t, err.Error(), "--tests-path")
	assert.Contains(t, errOut.String(), "no solution file found")
}

// TestRunFunctional_FetchesCatalogReference verifies a catalog reference is
// fetched and its tests run from the materialized file.
func TestRunFunctional_FetchesCatalogReference(t *testing.T) {
	t.Parallel()

	ctx, buf := newFuncTestCtx(t)
	fl := &fakeLoader{ms: &load.MaterializedSolution{Solution: parsedSolution(t)}}

	opts := &FunctionalOptions{
		IOStreams:      terminal.NewIOStreams(nil, buf, buf, false),
		CliParams:      settings.NewCliParams(),
		File:           "discovered@1.0.0",
		DryRun:         true,
		NoProgress:     true,
		selector:       newFakeSelector(fl),
		KvxOutputFlags: flags.KvxOutputFlags{Output: "json"},
	}

	require.NoError(t, runFunctional(ctx, opts))
	assert.Equal(t, source.KindBareName, fl.got.Kind)
	assert.Contains(t, buf.String(), "renders", "the fetched solution's test case ran")
}

// TestRunFunctional_FetchError verifies a failed fetch exits with CatalogError.
func TestRunFunctional_FetchError(t *testing.T) {
	t.Parallel()

	ctx, buf := newFuncTestCtx(t)
	opts := &FunctionalOptions{
		IOStreams: terminal.NewIOStreams(nil, buf, buf, false),
		CliParams: settings.NewCliParams(),
		File:      "ghcr.io/org/sol@1.0.0",
		selector:  newFakeSelector(&fakeLoader{err: errors.New("registry unreachable")}),
	}

	err := runFunctional(ctx, opts)
	require.ErrorIs(t, err, load.ErrFetch)
	assert.Equal(t, exitcode.CatalogError, exitcode.GetCode(err))
	assert.Contains(t, buf.String(), "registry unreachable")
}

// TestRunFunctional_FetchedRejectsLocalOnlyFlags verifies that snapshot
// updates and watch mode, which act on the solution directory, are rejected
// for a fetched (temporary) solution.
func TestRunFunctional_FetchedRejectsLocalOnlyFlags(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		update bool
		watch  bool
	}{
		{name: "update snapshots", update: true},
		{name: "watch", watch: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ctx, buf := newFuncTestCtx(t)
			fl := &fakeLoader{ms: &load.MaterializedSolution{Solution: parsedSolution(t)}}
			opts := &FunctionalOptions{
				IOStreams:       terminal.NewIOStreams(nil, buf, buf, false),
				CliParams:       settings.NewCliParams(),
				File:            "discovered@1.0.0",
				UpdateSnapshots: tc.update,
				Watch:           tc.watch,
				selector:        newFakeSelector(fl),
			}

			err := runFunctional(ctx, opts)
			require.Error(t, err)
			assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))
			assert.Contains(t, buf.String(), "require a local solution")
		})
	}
}

// TestRunFunctional_EmptyDirectory verifies that runFunctional returns no error
// when the directory exists but has no solution files.
func TestRunFunctional_EmptyDirectory(t *testing.T) {
	ctx, buf := newFuncTestCtx(t)

	// Create a solutions directory with no YAML files
	tmpDir := t.TempDir()

	opts := &FunctionalOptions{
		IOStreams: terminal.NewIOStreams(nil, buf, buf, false),
		CliParams: settings.NewCliParams(),
		TestsPath: tmpDir, // exists but empty
	}

	err := runFunctional(ctx, opts)
	require.NoError(t, err)
	// Should print "No solutions with tests found."
	assert.Contains(t, buf.String(), "No solutions")
}

// TestRunFunctional_TestsPathSet verifies that an explicit --tests-path takes
// priority over --file when both are set.
func TestRunFunctional_TestsPathTakesPrecedence(t *testing.T) {
	ctx, _ := newFuncTestCtx(t)

	tmpDir := t.TempDir()

	opts := &FunctionalOptions{
		IOStreams: terminal.NewIOStreams(nil, nil, nil, false),
		CliParams: settings.NewCliParams(),
		File:      "/nonexistent/solution.yaml",
		TestsPath: tmpDir, // should be used instead of File
	}

	// The tests-path (tmpDir) exists but is empty → no solutions, returns nil
	err := runFunctional(ctx, opts)
	require.NoError(t, err)
}

// TestRunFunctional_InvalidFile verifies that passing a nonexistent file returns an error.
func TestRunFunctional_InvalidFile(t *testing.T) {
	ctx, _ := newFuncTestCtx(t)

	opts := &FunctionalOptions{
		IOStreams: terminal.NewIOStreams(nil, nil, nil, false),
		CliParams: settings.NewCliParams(),
		File:      "/nonexistent/completely-made-up-path/solution.yaml",
	}

	err := runFunctional(ctx, opts)
	// Should return an error — either path not found or discovery failed
	require.Error(t, err)
}

// TestRunFunctional_PositionalPathError verifies that a pre-set positional path
// error is surfaced as an error return.
func TestRunFunctional_PositionalPathError(t *testing.T) {
	ctx, _ := newFuncTestCtx(t)

	opts := &FunctionalOptions{
		IOStreams:         terminal.NewIOStreams(nil, nil, nil, false),
		CliParams:         settings.NewCliParams(),
		positionalPathErr: fmt.Errorf("ambiguous reference: use --file or a catalog reference"),
	}

	err := runFunctional(ctx, opts)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "ambiguous reference")
}

// TestRunFunctional_DryRun verifies that dry-run mode works with a valid solution.
func TestRunFunctional_DryRun(t *testing.T) {
	ctx, buf := newFuncTestCtx(t)

	// Create a minimal solution with a test
	tmpDir := t.TempDir()
	solFile := filepath.Join(tmpDir, "solution.yaml")
	content := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: dry-run-test
  version: 1.0.0
spec:
  testing:
    tests:
      - name: hello
        command: echo hello
        assertions:
          - type: contains
            value: hello
`
	require.NoError(t, os.WriteFile(solFile, []byte(content), 0o600))

	opts := &FunctionalOptions{
		IOStreams: terminal.NewIOStreams(nil, buf, buf, false),
		CliParams: settings.NewCliParams(),
		File:      solFile,
		DryRun:    true,
		KvxOutputFlags: flags.KvxOutputFlags{
			Output: "quiet",
		},
	}

	err := runFunctional(ctx, opts)
	require.NoError(t, err)
}

// TestRunFunctional_NilWriter verifies runFunctional works even when the writer
// is not injected in context (uses fallback path).
func TestRunFunctional_NilWriter(t *testing.T) {
	// No writer in context — runFunctional should create one as fallback
	ctx := context.Background()

	tmpDir := t.TempDir()
	var buf bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &buf, &buf, false)

	opts := &FunctionalOptions{
		IOStreams: ioStreams,
		CliParams: settings.NewCliParams(),
		TestsPath: tmpDir,
	}

	// Should not panic — fallback writer is created
	err := runFunctional(ctx, opts)
	require.NoError(t, err, "should succeed finding 0 solutions in empty dir")
}

// TestRunFunctional_SequentialAndSkipBuiltins verifies that sequential and skip-builtins
// options are plumbed through without error.
func TestRunFunctional_SequentialAndSkipBuiltins(t *testing.T) {
	ctx, buf := newFuncTestCtx(t)

	tmpDir := t.TempDir()

	opts := &FunctionalOptions{
		IOStreams:    terminal.NewIOStreams(nil, buf, buf, false),
		CliParams:    settings.NewCliParams(),
		TestsPath:    tmpDir,
		Sequential:   true,
		SkipBuiltins: true,
		NoProgress:   true,
	}

	err := runFunctional(ctx, opts)
	require.NoError(t, err)
}

// ── CommandFunctional additional tests ────────────────────────────────────────

// TestCommandFunctional_SilenceUsage verifies that SilenceUsage is set.
func TestCommandFunctional_SilenceUsage(t *testing.T) {
	t.Parallel()

	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandFunctional(cliParams, ioStreams, "scafctl/test")

	assert.True(t, cmd.SilenceUsage)
}

// TestCommandFunctional_SequentialFlag verifies that sequential and concurrency flags exist.
func TestCommandFunctional_ConcurrencyDefault(t *testing.T) {
	t.Parallel()

	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandFunctional(cliParams, ioStreams, "scafctl/test")

	concurrency, err := cmd.Flags().GetInt("concurrency")
	require.NoError(t, err)
	assert.Equal(t, 1, concurrency)
}

// TestCommandFunctional_WatchFlag verifies the watch flag is long-only so -w binds to --where.
func TestCommandFunctional_WatchFlag(t *testing.T) {
	t.Parallel()

	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandFunctional(cliParams, ioStreams, "scafctl/test")

	flag := cmd.Flags().Lookup("watch")
	require.NotNil(t, flag)
	assert.Empty(t, flag.Shorthand)
}

func TestShouldShowTestProgress(t *testing.T) {
	t.Parallel()

	assert.False(t, shouldShowTestProgress(nil))
	assert.True(t, shouldShowTestProgress(&FunctionalOptions{}))
	assert.True(t, shouldShowTestProgress(&FunctionalOptions{KvxOutputFlags: flags.KvxOutputFlags{Output: "table"}}))
	assert.False(t, shouldShowTestProgress(&FunctionalOptions{NoProgress: true}))
	assert.False(t, shouldShowTestProgress(&FunctionalOptions{DryRun: true}))
	assert.False(t, shouldShowTestProgress(&FunctionalOptions{KvxOutputFlags: flags.KvxOutputFlags{Where: `_.status == "fail"`}}))
	assert.False(t, shouldShowTestProgress(&FunctionalOptions{KvxOutputFlags: flags.KvxOutputFlags{Expression: `_.summary`}}))
	assert.False(t, shouldShowTestProgress(&FunctionalOptions{KvxOutputFlags: flags.KvxOutputFlags{Output: "json"}}))
	assert.False(t, shouldShowTestProgress(&FunctionalOptions{KvxOutputFlags: flags.KvxOutputFlags{Output: "quiet"}}))
}

// BenchmarkRunFunctional_EmptyDirectory measures time for runFunctional with empty dir.
func BenchmarkRunFunctional_EmptyDirectory(b *testing.B) {
	var buf bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &buf, &buf, false)
	cliParams := settings.NewCliParams()
	w := writer.New(ioStreams, cliParams)
	ctx := writer.WithWriter(context.Background(), w)
	tmpDir := b.TempDir()
	opts := &FunctionalOptions{
		IOStreams: terminal.NewIOStreams(nil, nil, nil, false),
		CliParams: settings.NewCliParams(),
		TestsPath: tmpDir,
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_ = runFunctional(ctx, opts)
	}
}
