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
	pkglint "github.com/oakwood-commons/scafctl/pkg/lint"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution/load"
	"github.com/oakwood-commons/scafctl/pkg/solution/source"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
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

		for _, fmtName := range []string{"json", "yaml", "test"} {
			ioDiffFmt, _, _ := terminal.NewTestIOStreams()
			oDiffFmt := fixOptions(solPath, ioDiffFmt)
			oDiffFmt.FixDryRun = true
			oDiffFmt.Diff = true
			oDiffFmt.KvxOutputFlags.Output = fmtName
			errDiffFmt := RunSolutionFix(testContext(ioDiffFmt), oDiffFmt)
			require.Error(t, errDiffFmt)
			assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(errDiffFmt))
			assert.Contains(t, errDiffFmt.Error(), "--diff cannot be combined")
		}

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

		// Clean solution returns nil without pending diffs.
		cleanDir := t.TempDir()
		cleanPath := filepath.Join(cleanDir, "clean.yaml")
		cleanYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: clean-test
  version: 1.0.0
spec:
  resolvers:
    greeting:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: hello
`
		require.NoError(t, os.WriteFile(cleanPath, []byte(cleanYAML), 0o600))
		ioClean, _, errClean := terminal.NewTestIOStreams()
		oClean := fixOptions(cleanPath, ioClean)
		oClean.FixDryRun = true
		oClean.Diff = true
		require.NoError(t, RunSolutionFix(testContext(ioClean), oClean))
		assert.Contains(t, errClean.String(), "No auto-fixable findings.")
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

	t.Run("interactive diff errors cleanly on non-tty single and batch without modifying files", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name   string
			fix    bool
			dryRun bool
			output string
		}{
			{name: "dry-run default output", dryRun: true, output: "auto"},
			{name: "dry-run text output", dryRun: true, output: "text"},
			{name: "fix mode", fix: true, output: "auto"},
		} {
			t.Run("single_"+tc.name, func(t *testing.T) {
				t.Parallel()
				root, solPath := writeFixSolution(t)
				ioStreams, _, errBuf := terminal.NewTestIOStreams()
				opts := fixOptions(solPath, ioStreams)
				opts.Fix = tc.fix
				opts.FixDryRun = tc.dryRun
				opts.Diff = true
				opts.KvxOutputFlags.Output = tc.output
				opts.KvxOutputFlags.Interactive = true

				err := RunSolutionFix(testContext(ioStreams), opts)
				require.Error(t, err)
				require.ErrorIs(t, err, kvx.ErrNonInteractive)
				assert.Equal(t, exitcode.GeneralError, exitcode.GetCode(err))
				assert.Contains(t, errBuf.String(), "interactive mode requires a terminal")

				got, rerr := root.ReadFile("solution.yaml")
				require.NoError(t, rerr)
				assert.Equal(t, hyphenatedFixSolution, string(got))
			})
		}

		for _, mode := range []struct {
			name   string
			fix    bool
			dryRun bool
		}{
			{name: "batch_dry_run", dryRun: true},
			{name: "batch_fix_mode", fix: true},
		} {
			t.Run(mode.name, func(t *testing.T) {
				t.Parallel()
				dir := t.TempDir()
				solA := filepath.Join(dir, "a", "solution.yaml")
				solB := filepath.Join(dir, "b", "solution.yaml")
				require.NoError(t, os.MkdirAll(filepath.Dir(solA), 0o700))
				require.NoError(t, os.MkdirAll(filepath.Dir(solB), 0o700))
				require.NoError(t, os.WriteFile(solA, []byte(hyphenatedFixSolution), 0o600))
				require.NoError(t, os.WriteFile(solB, []byte(hyphenatedFixSolution), 0o600))

				ioStreams, _, errBuf := terminal.NewTestIOStreams()
				opts := fixOptions("", ioStreams)
				opts.Files = []string{dir}
				opts.Fix = mode.fix
				opts.FixDryRun = mode.dryRun
				opts.Diff = true
				opts.KvxOutputFlags.Output = "auto"
				opts.KvxOutputFlags.Interactive = true

				err := RunSolutionFix(provider.WithWorkingDirectory(testContext(ioStreams), dir), opts)
				require.Error(t, err)
				require.ErrorIs(t, err, kvx.ErrNonInteractive)
				assert.Equal(t, exitcode.GeneralError, exitcode.GetCode(err))
				assert.Contains(t, errBuf.String(), "interactive mode requires a terminal")

				gotA, errA := os.ReadFile(solA)
				require.NoError(t, errA)
				gotB, errB := os.ReadFile(solB)
				require.NoError(t, errB)
				assert.Equal(t, hyphenatedFixSolution, string(gotA))
				assert.Equal(t, hyphenatedFixSolution, string(gotB))
			})
		}

		t.Run("batch_quiet_interactive_preserves_files_and_exit_code", func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			solA := filepath.Join(dir, "a", "solution.yaml")
			require.NoError(t, os.MkdirAll(filepath.Dir(solA), 0o700))
			require.NoError(t, os.WriteFile(solA, []byte(hyphenatedFixSolution), 0o600))

			ioStreams, outBuf, errBuf := terminal.NewTestIOStreams()
			opts := fixOptions("", ioStreams)
			opts.Files = []string{dir}
			opts.Fix = true
			opts.Diff = true
			opts.KvxOutputFlags.Output = "quiet"
			opts.KvxOutputFlags.Interactive = true

			err := RunSolutionFix(provider.WithWorkingDirectory(testContext(ioStreams), dir), opts)
			require.Error(t, err)
			assert.Equal(t, exitcode.ValidationFailed, exitcode.GetCode(err))
			assert.Empty(t, outBuf.String())
			assert.Empty(t, errBuf.String())
			got, rerr := os.ReadFile(solA)
			require.NoError(t, rerr)
			assert.Equal(t, hyphenatedFixSolution, string(got))
		})
	})

	t.Run("fix diff report snapshots render before and after YAML across widths", func(t *testing.T) {
		t.Parallel()
		_, solPath := writeFixSolution(t)
		raw, err := os.ReadFile(solPath)
		require.NoError(t, err)

		ctx := context.Background()
		reg := defaultRegistry(ctx)
		plan, err := pkglint.ComputeFixPlan(raw, solPath, reg)
		require.NoError(t, err)

		report := buildSingleFixDiffReport(solPath, raw, plan)
		require.Len(t, report.Entries, 1)
		assert.Equal(t, kvx.DiffChangeModified, report.Entries[0].Kind)
		assert.Contains(t, report.Entries[0].Before, "my-service-name")
		assert.Contains(t, report.Entries[0].After, "myServiceName")

		wideSnap, err := kvx.DiffSnapshot(report,
			kvx.WithAppName("scafctl validate"),
			kvx.WithDimensions(120, 28),
			kvx.WithNoColor(true),
		)
		require.NoError(t, err)
		assert.Contains(t, wideSnap, "my-service-name")
		assert.Contains(t, wideSnap, "myServiceName")

		narrowSnap, err := kvx.DiffSnapshot(report,
			kvx.WithAppName("scafctl validate"),
			kvx.WithDimensions(68, 30),
			kvx.WithNoColor(true),
		)
		require.NoError(t, err)
		assert.Contains(t, narrowSnap, "Before:")
		assert.Contains(t, narrowSnap, "After:")
		assert.Contains(t, narrowSnap, "my-service-name")
		assert.Contains(t, narrowSnap, "myServiceName")

		// Batch report builder filters clean files and renders modified ones.
		dir := t.TempDir()
		solA := filepath.Join(dir, "a", "solution.yaml")
		solClean := filepath.Join(dir, "clean", "solution.yaml")
		require.NoError(t, os.MkdirAll(filepath.Dir(solA), 0o700))
		require.NoError(t, os.MkdirAll(filepath.Dir(solClean), 0o700))
		require.NoError(t, os.WriteFile(solA, raw, 0o600))
		require.NoError(t, os.WriteFile(solClean, []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: clean
  version: 1.0.0
spec:
  resolvers:
    okName:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: ok
`), 0o600))
		expanded, expErr := pkglint.ExpandTargets(ctx, []string{dir}, nil, "scafctl")
		require.NoError(t, expErr)

		batchReport, err := buildBatchFixDiffReport(expanded, reg)
		require.NoError(t, err)
		require.Len(t, batchReport.Entries, 1)

		batchWideSnap, err := kvx.DiffSnapshot(batchReport,
			kvx.WithAppName("scafctl validate"),
			kvx.WithDimensions(120, 28),
			kvx.WithNoColor(true),
		)
		require.NoError(t, err)
		assert.Contains(t, batchWideSnap, "my-service-name")
		assert.Contains(t, batchWideSnap, "myServiceName")

		emptySnap, err := kvx.DiffSnapshot(buildSingleFixDiffReport(solPath, raw, &pkglint.FixPlan{Changed: false}),
			kvx.WithAppName("scafctl validate"),
			kvx.WithDimensions(100, 24),
			kvx.WithNoColor(true),
		)
		require.NoError(t, err)
		assert.Contains(t, emptySnap, "No differences found.")

		// summarizeAppliedOutcomes handles 0, 1, and multiple fixes; nil report fails cleanly on non-TTY.
		assert.Equal(t, "", summarizeAppliedOutcomes(nil))
		assert.Equal(t, "2 fixes applied", summarizeAppliedOutcomes(&pkglint.FixPlan{
			Outcomes: []pkglint.FixOutcome{{Applied: true}, {Applied: true}},
		}))
		nilIO, _, _ := terminal.NewTestIOStreams()
		nilOpts := fixOptions(solPath, nilIO)
		nilOpts.KvxOutputFlags.Interactive = true
		nilErr := renderInteractiveFixDiff(testContext(nilIO), nilOpts, nil)
		require.ErrorIs(t, nilErr, kvx.ErrNonInteractive)
	})
}
