// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package validate

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution/load"
	"github.com/oakwood-commons/scafctl/pkg/solution/source"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const hyphenatedFixSolution = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: fix-test
  version: 1.0.0
spec:
  resolvers:
    # hyphenated
    my-service-name:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: hello
    consumer:
      dependsOn:
        - my-service-name
      resolve:
        with:
          - provider: static
            inputs:
              value:
                rslvr: my-service-name
`

func testCliParams() *settings.Run {
	p := settings.NewCliParams()
	p.ExitOnError = false
	p.NoColor = true
	return p
}

func testContext(ioStreams *terminal.IOStreams) context.Context {
	ctx := context.Background()
	ctx = logger.WithLogger(ctx, logger.GetNoopLogger())
	ctx = writer.WithWriter(ctx, writer.New(ioStreams, testCliParams()))
	return ctx
}

func writeFixSolution(t *testing.T) (*os.Root, string) {
	t.Helper()
	dir := t.TempDir()
	solPath := filepath.Join(dir, "solution.yaml")
	require.NoError(t, os.WriteFile(solPath, []byte(hyphenatedFixSolution), 0o600))
	root, err := os.OpenRoot(dir)
	require.NoError(t, err)
	t.Cleanup(func() { _ = root.Close() })
	return root, solPath
}

func fixOptions(solPath string, ioStreams *terminal.IOStreams) *SolutionOptions {
	return &SolutionOptions{
		File:           solPath,
		Subcommand:     "validate",
		KvxOutputFlags: flags.KvxOutputFlags{Output: "table"},
		Severity:       "info",
		CliParams:      testCliParams(),
		IOStreams:      ioStreams,
		BinaryName:     "scafctl",
	}
}

func TestRunSolutionFix_WritesFile(t *testing.T) {
	t.Parallel()
	root, solPath := writeFixSolution(t)
	ioStreams, _, errBuf := terminal.NewTestIOStreams()
	ctx := testContext(ioStreams)

	opts := fixOptions(solPath, ioStreams)
	opts.Fix = true

	require.NoError(t, RunSolutionFix(ctx, opts))

	got, err := root.ReadFile("solution.yaml")
	require.NoError(t, err)
	content := string(got)
	assert.Contains(t, content, "myServiceName:")
	assert.NotContains(t, content, "my-service-name")
	assert.Contains(t, content, "rslvr: myServiceName")
	assert.Contains(t, content, "# hyphenated")
	assert.Contains(t, errBuf.String(), "fixed")
}

func TestRunSolutionFix_DryRunAndDiff(t *testing.T) {
	t.Parallel()

	t.Run("dry run does not write and exits ValidationFailed on pending fixes", func(t *testing.T) {
		t.Parallel()
		root, solPath := writeFixSolution(t)
		ioStreams, _, errBuf := terminal.NewTestIOStreams()
		opts := fixOptions(solPath, ioStreams)
		opts.FixDryRun = true

		err := RunSolutionFix(testContext(ioStreams), opts)
		require.Error(t, err)
		assert.Equal(t, exitcode.ValidationFailed, exitcode.GetCode(err))

		got, rerr := root.ReadFile("solution.yaml")
		require.NoError(t, rerr)
		assert.Equal(t, hyphenatedFixSolution, string(got))
		assert.Contains(t, errBuf.String(), "would fix")
	})

	t.Run("diff emits unified hunks without writing", func(t *testing.T) {
		t.Parallel()
		_, solPath := writeFixSolution(t)
		ioStreams, outBuf, _ := terminal.NewTestIOStreams()
		opts := fixOptions(solPath, ioStreams)
		opts.Fix = true
		opts.Diff = true

		err := RunSolutionFix(testContext(ioStreams), opts)
		require.Error(t, err)
		assert.Equal(t, exitcode.ValidationFailed, exitcode.GetCode(err))
		assert.Contains(t, outBuf.String(), "@@")
		assert.Contains(t, outBuf.String(), "+    myServiceName:")
	})

	t.Run("flag validation errors", func(t *testing.T) {
		t.Parallel()
		_, solPath := writeFixSolution(t)

		io1, _, _ := terminal.NewTestIOStreams()
		o1 := fixOptions(solPath, io1)
		o1.Diff = true
		err1 := RunSolutionFix(testContext(io1), o1)
		require.Error(t, err1)
		assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err1))
		assert.Contains(t, err1.Error(), "--diff requires")

		io2, _, _ := terminal.NewTestIOStreams()
		o2 := fixOptions(solPath, io2)
		o2.Fix = true
		o2.FixDryRun = true
		err2 := RunSolutionFix(testContext(io2), o2)
		require.Error(t, err2)
		assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err2))
		assert.Contains(t, err2.Error(), "mutually exclusive")

		ioDiffJSON, _, _ := terminal.NewTestIOStreams()
		oDiffJSON := fixOptions(solPath, ioDiffJSON)
		oDiffJSON.FixDryRun = true
		oDiffJSON.Diff = true
		oDiffJSON.KvxOutputFlags.Output = "json"
		errDiffJSON := RunSolutionFix(testContext(ioDiffJSON), oDiffJSON)
		require.Error(t, errDiffJSON)
		assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(errDiffJSON))
		assert.Contains(t, errDiffJSON.Error(), "--diff cannot be combined")

		io3, _, _ := terminal.NewTestIOStreams()
		o3 := fixOptions("-", io3)
		o3.Fix = true
		err3 := RunSolutionFix(testContext(io3), o3)
		require.Error(t, err3)
		assert.Contains(t, err3.Error(), "validate --fix requires a file path; stdin")
	})

	t.Run("source resolution and ambiguous discovery", func(t *testing.T) {
		t.Parallel()

		io1, _, _ := terminal.NewTestIOStreams()
		o1 := fixOptions("my-solution@1.0.0", io1)
		o1.Fix = true
		err1 := RunSolutionFix(testContext(io1), o1)
		require.Error(t, err1)
		assert.Equal(t, exitcode.ValidationFailed, exitcode.GetCode(err1))
		assert.Contains(t, err1.Error(), "requires a local solution file")

		io2, _, _ := terminal.NewTestIOStreams()
		o2 := fixOptions("ftp://example.com/sol.yaml", io2)
		o2.Fix = true
		err2 := RunSolutionFix(testContext(io2), o2)
		require.ErrorIs(t, err2, source.ErrInvalidRef)
		assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err2))

		ambDir := t.TempDir()
		for _, name := range []string{"solution.yaml", "scafctl.yaml"} {
			require.NoError(t, os.WriteFile(filepath.Join(ambDir, name), []byte(hyphenatedFixSolution), 0o600))
		}
		io3, _, _ := terminal.NewTestIOStreams()
		o3 := fixOptions("", io3)
		o3.Fix = true
		err3 := RunSolutionFix(provider.WithWorkingDirectory(testContext(io3), ambDir), o3)
		require.ErrorIs(t, err3, load.ErrAmbiguousSolution)
		assert.Equal(t, exitcode.FileNotFound, exitcode.GetCode(err3))
	})

	t.Run("quiet suppresses output on dry-run and diff while preserving exit code", func(t *testing.T) {
		t.Parallel()
		_, solPath := writeFixSolution(t)

		ioQuiet, outQuiet, errQuiet := terminal.NewTestIOStreams()
		oQuiet := fixOptions(solPath, ioQuiet)
		oQuiet.FixDryRun = true
		oQuiet.Diff = true
		oQuiet.KvxOutputFlags.Output = "quiet"
		err := RunSolutionFix(testContext(ioQuiet), oQuiet)
		require.Error(t, err)
		assert.Equal(t, exitcode.ValidationFailed, exitcode.GetCode(err))
		assert.Empty(t, outQuiet.String())
		assert.Empty(t, errQuiet.String())
	})

	t.Run("preserves existing file permissions and does not mutate caller options", func(t *testing.T) {
		t.Parallel()
		solPath := filepath.Join(t.TempDir(), "solution.yaml")
		require.NoError(t, os.WriteFile(solPath, []byte(hyphenatedFixSolution), 0o600))

		ioStreams, _, _ := terminal.NewTestIOStreams()
		opts := fixOptions("", ioStreams)
		opts.Files = []string{solPath}
		opts.Fix = true

		require.NoError(t, RunSolutionFix(testContext(ioStreams), opts))
		assert.Empty(t, opts.File, "caller SolutionOptions.File must not be mutated")
		assert.Equal(t, []string{solPath}, opts.Files, "caller SolutionOptions.Files must not be mutated")

		fi, err := os.Stat(solPath)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o600), fi.Mode().Perm())
	})

	t.Run("diff on unfixable error still exits ValidationFailed", func(t *testing.T) {
		t.Parallel()
		brokenPath := filepath.Join(t.TempDir(), "broken.yaml")
		require.NoError(t, os.WriteFile(brokenPath, []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: broken
  version: 1.0.0
spec:
  resolvers:
    r1:
      dependsOn:
        - missingDep
      resolve:
        with:
          - provider: static
            inputs:
              value: x
`), 0o600))

		ioStreams, _, _ := terminal.NewTestIOStreams()
		opts := fixOptions(brokenPath, ioStreams)
		opts.FixDryRun = true
		opts.Diff = true
		err := RunSolutionFix(testContext(ioStreams), opts)
		require.Error(t, err)
		assert.Equal(t, exitcode.ValidationFailed, exitcode.GetCode(err))
	})
}
