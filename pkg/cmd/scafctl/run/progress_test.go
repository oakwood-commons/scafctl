// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package run

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/output"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewProgressReporter(t *testing.T) {
	t.Parallel()
	pr := NewProgressReporter(io.Discard, 5)
	require.NotNil(t, pr)
	assert.Equal(t, 5, pr.total)
	assert.NotNil(t, pr.Renderer())
	pr.Wait()
}

func TestProgressReporter_Lifecycle(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	r := output.NewLiveRenderer(&buf,
		output.WithProgressMode(output.ProgressModePlain),
		output.WithNoColor(true),
		output.WithTotal(3),
		output.WithLabel("Resolving"),
	)
	pr := NewProgressReporterWithRenderer(r, 3)

	pr.StartPhase(1, []string{"resolver-a", "resolver-b", "resolver-c"})
	snap := pr.Renderer().Snapshot()
	assert.Equal(t, 1, snap.CurrentPhase)
	assert.Len(t, snap.Active, 3)

	pr.Complete("resolver-a", 150*time.Millisecond)
	pr.Failed("resolver-b", errors.New("boom"))
	pr.Skipped("resolver-c")

	dur := pr.Wait()
	assert.GreaterOrEqual(t, dur, time.Duration(0))
	assert.GreaterOrEqual(t, pr.TotalDuration(), time.Duration(0))

	finalSnap := pr.Renderer().Snapshot()
	assert.Equal(t, 1, finalSnap.Succeeded)
	assert.Equal(t, 1, finalSnap.Failed)
	assert.Equal(t, 1, finalSnap.Skipped)
	assert.Empty(t, finalSnap.Active)

	out := buf.String()
	assert.Contains(t, out, "[ok] resolver-a (150ms)")
	assert.Contains(t, out, "[fail] resolver-b")
	assert.NotContains(t, out, "boom", "resolver progress failure must not leak raw unredacted error text")
	assert.NotContains(t, out, "resolver-c", "condition-skipped resolvers stay hidden unless verbose")
}

func TestProgressReporter_UnknownResolversDoNotPanic(t *testing.T) {
	t.Parallel()
	pr := NewProgressReporter(io.Discard, 1)
	pr.Complete("nonexistent", 10*time.Millisecond)
	pr.Failed("nonexistent", errors.New("boom"))
	pr.Skipped("nonexistent")
	pr.Wait()
}

func TestProgressCallback(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	pr := NewProgressReporter(&buf, 4)
	cb := NewProgressCallback(pr)

	cb.OnPhaseStart(1, []string{"r1", "r2", "r3", "r4"})
	cb.OnResolverComplete("r1", 50*time.Millisecond)
	cb.OnResolverFailed("r2", errors.New("failed"))
	cb.OnResolverSkipped("r3")
	cb.OnResolverSkippedWithReason("r4", resolver.SkipReasonDependencyFailed)
	pr.Wait()

	snap := pr.Renderer().Snapshot()
	assert.Equal(t, 1, snap.Succeeded)
	assert.Equal(t, 1, snap.Failed)
	assert.Equal(t, 2, snap.Skipped)
	assert.Equal(t, 1, snap.ConditionSkipped)
	assert.Equal(t, 1, snap.DepFailedSkipped)
}

func TestProgressReporter_MultiPhase_ConcurrentSafety(t *testing.T) {
	t.Parallel()

	done := make(chan struct{})
	go func() {
		defer close(done)
		pr := NewProgressReporter(io.Discard, 20)
		for phase := 1; phase <= 4; phase++ {
			names := make([]string, 5)
			for i := range names {
				names[i] = fmt.Sprintf("p%d-r%d", phase, i)
			}
			pr.StartPhase(phase, names)
			var wg sync.WaitGroup
			for i, name := range names {
				wg.Add(1)
				go func(idx int, n string) {
					defer wg.Done()
					switch idx % 3 {
					case 0:
						pr.Complete(n, time.Millisecond)
					case 1:
						pr.Failed(n, errors.New("err"))
					case 2:
						pr.Skipped(n)
					}
				}(i, name)
			}
			wg.Wait()
		}
		pr.Wait()
	}()

	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("deadlock: ProgressReporter.Wait() did not return within 10s")
	}
}

func TestNewProgressReporterWithRenderer_NilSafety(t *testing.T) {
	t.Parallel()
	pr := NewProgressReporterWithRenderer(nil, 2)
	require.NotNil(t, pr)
	pr.StartPhase(1, []string{"a"})
	pr.Complete("a", time.Millisecond)
	pr.Wait()
}

func BenchmarkProgressReporter_Lifecycle(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		pr := NewProgressReporter(io.Discard, 3)
		pr.StartPhase(1, []string{"r1", "r2", "r3"})
		pr.Complete("r1", 10*time.Millisecond)
		pr.Failed("r2", errors.New("err"))
		pr.Skipped("r3")
		pr.Wait()
	}
}

func TestRunCommands_ProgressFlagModesAndCompat(t *testing.T) {
	t.Parallel()

	const solYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: progress-modes-test
  version: 1.0.0
spec:
  resolvers:
    greeting:
      resolve:
        with:
          - provider: static
            inputs:
              value: hello
  workflow:
    actions:
      condSkip:
        when:
          expr: "false"
        provider: static
        inputs:
          value: skipped
      step1:
        description: First step
        provider: static
        inputs:
          value:
            rslvr: greeting
      batch:
        dependsOn: [step1]
        forEach:
          in:
            expr: '["a", "b", "c"]'
        provider: static
        inputs:
          value:
            expr: '__item'
    outputs:
      result:
        value:
          expr: '_.greeting'
`

	solDir := t.TempDir()
	solFile := filepath.Join(solDir, "solution.yaml")
	require.NoError(t, os.WriteFile(solFile, []byte(solYAML), 0o600))

	t.Run("run solution default gates scrolling logs and hides condition skip while preserving Outputs", func(t *testing.T) {
		t.Parallel()
		var stdout, stderr bytes.Buffer
		streams := &terminal.IOStreams{Out: &stdout, ErrOut: &stderr}
		cliParams := settings.NewCliParams()
		cliParams.BinaryName = "mycli"
		cliParams.NoColor = true
		cliParams.ExitOnError = false

		cmd := CommandSolution(cliParams, streams, "mycli/run")
		cmd.SetArgs([]string{"-f", solFile, "--ci-output=none"})
		ctx := writer.WithWriter(logger.WithLogger(context.Background(), logger.Get(0)), writer.New(streams, cliParams))
		cmd.SetContext(ctx)

		require.NoError(t, cmd.Execute(), stderr.String())
		errText := stderr.String()
		assert.NotContains(t, errText, "==> step1")
		assert.NotContains(t, errText, "done: step1")
		assert.NotContains(t, errText, "condSkip")
		assert.Contains(t, errText, "[ok] step1 (")
		assert.Contains(t, errText, "[ok] batch (3/3,")
		assert.NotContains(t, errText, "batch[0]")
		assert.Contains(t, stdout.String(), "Outputs:\n  result = hello\n")
	})

	t.Run("run solution --verbose emits scrolling transcript and condition skips", func(t *testing.T) {
		t.Parallel()
		var stdout, stderr bytes.Buffer
		streams := &terminal.IOStreams{Out: &stdout, ErrOut: &stderr}
		cliParams := settings.NewCliParams()
		cliParams.NoColor = true
		cliParams.Verbose = true
		cliParams.ExitOnError = false

		cmd := CommandSolution(cliParams, streams, "scafctl/run")
		cmd.SetArgs([]string{"-f", solFile})
		ctx := writer.WithWriter(logger.WithLogger(context.Background(), logger.Get(0)), writer.New(streams, cliParams))
		cmd.SetContext(ctx)

		require.NoError(t, cmd.Execute(), stderr.String())
		errText := stderr.String()
		assert.Contains(t, errText, "==> step1: First step")
		assert.Contains(t, errText, "done: step1 (")
		assert.Contains(t, errText, "skipped: condSkip (condition)")
	})

	t.Run("run solution --progress=none and --progress=false suppress progress chatter", func(t *testing.T) {
		t.Parallel()
		for _, flagVal := range []string{"--progress=none", "--progress=false"} {
			var stdout, stderr bytes.Buffer
			streams := &terminal.IOStreams{Out: &stdout, ErrOut: &stderr}
			cliParams := settings.NewCliParams()
			cliParams.NoColor = true
			cliParams.ExitOnError = false

			cmd := CommandSolution(cliParams, streams, "scafctl/run")
			cmd.SetArgs([]string{"-f", solFile, "--ci-output=none", flagVal})
			ctx := writer.WithWriter(logger.WithLogger(context.Background(), logger.Get(0)), writer.New(streams, cliParams))
			cmd.SetContext(ctx)

			require.NoError(t, cmd.Execute(), "flag=%s stderr=%s", flagVal, stderr.String())
			assert.Empty(t, stderr.String(), "flag=%s must suppress progress on stderr", flagVal)
			assert.Contains(t, stdout.String(), "Outputs:\n  result = hello\n")
		}
	})

	t.Run("run solution -o json suppresses progress chatter and emits valid JSON", func(t *testing.T) {
		t.Parallel()
		var stdout, stderr bytes.Buffer
		streams := &terminal.IOStreams{Out: &stdout, ErrOut: &stderr}
		cliParams := settings.NewCliParams()
		cliParams.NoColor = true
		cliParams.ExitOnError = false

		cmd := CommandSolution(cliParams, streams, "scafctl/run")
		cmd.SetArgs([]string{"-f", solFile, "--ci-output=none", "-o", "json", "--progress=tty"})
		ctx := writer.WithWriter(logger.WithLogger(context.Background(), logger.Get(0)), writer.New(streams, cliParams))
		cmd.SetContext(ctx)

		require.NoError(t, cmd.Execute(), stderr.String())
		assert.Empty(t, stderr.String(), "structured -o json must suppress progress chatter without --verbose")
		var doc map[string]any
		require.NoError(t, json.Unmarshal(stdout.Bytes(), &doc), "stdout must be valid JSON:\n%s", stdout.String())
		assert.Equal(t, "succeeded", doc["status"])
	})

	t.Run("bare --progress and --progress=true parse as tty across run solution, action, and resolver", func(t *testing.T) {
		t.Parallel()
		for _, modeArg := range []string{"--progress", "--progress=true", "--progress=plain"} {
			for _, kind := range []string{"solution", "action", "resolver"} {
				var stdout, stderr bytes.Buffer
				streams := &terminal.IOStreams{Out: &stdout, ErrOut: &stderr}
				cliParams := settings.NewCliParams()
				cliParams.NoColor = true
				cliParams.ExitOnError = false

				var cmdArgs []string
				var err error
				ctx := writer.WithWriter(logger.WithLogger(context.Background(), logger.Get(0)), writer.New(streams, cliParams))
				switch kind {
				case "solution":
					cmd := CommandSolution(cliParams, streams, "scafctl/run")
					cmdArgs = []string{"-f", solFile, modeArg}
					cmd.SetArgs(cmdArgs)
					cmd.SetContext(ctx)
					err = cmd.Execute()
				case "action":
					cmd := CommandAction(cliParams, streams, "scafctl/run")
					cmdArgs = []string{"step1", "-f", solFile, modeArg}
					cmd.SetArgs(cmdArgs)
					cmd.SetContext(ctx)
					err = cmd.Execute()
				case "resolver":
					cmd := CommandResolver(cliParams, streams, "scafctl/run")
					cmdArgs = []string{"-f", solFile, "-o", "json", modeArg}
					cmd.SetArgs(cmdArgs)
					cmd.SetContext(ctx)
					err = cmd.Execute()
				}
				require.NoError(t, err, "kind=%s args=%v stderr=%s", kind, cmdArgs, stderr.String())
			}
		}
	})

	t.Run("invalid --progress value fails with InvalidInput across all three run commands", func(t *testing.T) {
		t.Parallel()
		for _, kind := range []string{"solution", "action", "resolver"} {
			var stdout, stderr bytes.Buffer
			streams := &terminal.IOStreams{Out: &stdout, ErrOut: &stderr}
			cliParams := settings.NewCliParams()
			cliParams.NoColor = true
			cliParams.ExitOnError = false
			ctx := writer.WithWriter(logger.WithLogger(context.Background(), logger.Get(0)), writer.New(streams, cliParams))

			var err error
			switch kind {
			case "solution":
				cmd := CommandSolution(cliParams, streams, "scafctl/run")
				cmd.SetArgs([]string{"-f", solFile, "--progress=bogus"})
				cmd.SetContext(ctx)
				err = cmd.Execute()
			case "action":
				cmd := CommandAction(cliParams, streams, "scafctl/run")
				cmd.SetArgs([]string{"step1", "-f", solFile, "--progress=bogus"})
				cmd.SetContext(ctx)
				err = cmd.Execute()
			case "resolver":
				cmd := CommandResolver(cliParams, streams, "scafctl/run")
				cmd.SetArgs([]string{"-f", solFile, "--progress=bogus"})
				cmd.SetContext(ctx)
				err = cmd.Execute()
			}
			require.Error(t, err, "kind=%s should reject --progress=bogus", kind)
			assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err), "kind=%s", kind)
			assert.Contains(t, err.Error(), "invalid progress mode")
		}
	})

	t.Run("run solution collapses downstream dependency-failed skips on mid-DAG failure", func(t *testing.T) {
		t.Parallel()
		const failingDAG = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: mid-dag-fail
  version: 1.0.0
spec:
  workflow:
    actions:
      step1:
        provider: static
        inputs:
          value: ok
      broken:
        dependsOn: [step1]
        provider: go-template
        inputs:
          template: "{{ undefinedFunc }}"
      downstream1:
        dependsOn: [broken]
        provider: static
        inputs:
          value: never1
      downstream2:
        dependsOn: [downstream1]
        provider: static
        inputs:
          value: never2
`
		failFile := filepath.Join(t.TempDir(), "solution.yaml")
		require.NoError(t, os.WriteFile(failFile, []byte(failingDAG), 0o600))

		var stdout, stderr bytes.Buffer
		streams := &terminal.IOStreams{Out: &stdout, ErrOut: &stderr}
		cliParams := settings.NewCliParams()
		cliParams.NoColor = true
		cliParams.ExitOnError = false

		cmd := CommandSolution(cliParams, streams, "scafctl/run")
		cmd.SetArgs([]string{"-f", failFile})
		ctx := writer.WithWriter(logger.WithLogger(context.Background(), logger.Get(0)), writer.New(streams, cliParams))
		cmd.SetContext(ctx)

		err := cmd.Execute()
		require.Error(t, err)
		assert.Equal(t, exitcode.ActionFailed, exitcode.GetCode(err))

		errText := stderr.String()
		assert.Contains(t, errText, "[ok] step1 (")
		assert.Contains(t, errText, "[fail] broken (")
		assert.Contains(t, errText, "[skip] 2 downstream actions skipped (use --verbose for full list)")
		assert.NotContains(t, errText, "skipped: downstream1")
		assert.NotContains(t, errText, "skipped: downstream2")
	})

	t.Run("run resolver --progress=plain emits plain resolver progress lines and suppresses explicit display formats", func(t *testing.T) {
		t.Parallel()
		var stdout, stderr bytes.Buffer
		streams := &terminal.IOStreams{Out: &stdout, ErrOut: &stderr}
		cliParams := settings.NewCliParams()
		cliParams.NoColor = true
		cliParams.ExitOnError = false

		cmd := CommandResolver(cliParams, streams, "scafctl/run")
		cmd.SetArgs([]string{"-f", solFile, "--progress=plain"})
		ctx := writer.WithWriter(logger.WithLogger(context.Background(), logger.Get(0)), writer.New(streams, cliParams))
		cmd.SetContext(ctx)

		require.NoError(t, cmd.Execute(), stderr.String())
		assert.Contains(t, stderr.String(), "[ok] greeting (")
		assert.NotContains(t, stderr.String(), "\x1b[")

		for _, format := range []string{"card", "table", "list", "text"} {
			var outFmt, errFmt bytes.Buffer
			fmtStreams := &terminal.IOStreams{Out: &outFmt, ErrOut: &errFmt}
			fmtCmd := CommandResolver(cliParams, fmtStreams, "scafctl/run")
			fmtCmd.SetArgs([]string{"-f", solFile, "--progress=plain", "-o", format})
			fmtCtx := writer.WithWriter(logger.WithLogger(context.Background(), logger.Get(0)), writer.New(fmtStreams, cliParams))
			fmtCmd.SetContext(fmtCtx)

			require.NoError(t, fmtCmd.Execute(), "format=%s stderr=%s", format, errFmt.String())
			assert.NotContains(t, errFmt.String(), "[ok] greeting", "explicit -o %s must suppress routine resolver progress", format)
		}
	})

	t.Run("run solution --quiet suppresses progress lines on stderr", func(t *testing.T) {
		t.Parallel()
		var stdout, stderr bytes.Buffer
		streams := &terminal.IOStreams{Out: &stdout, ErrOut: &stderr}
		cliParams := settings.NewCliParams()
		cliParams.NoColor = true
		cliParams.IsQuiet = true
		cliParams.ExitOnError = false

		cmd := CommandSolution(cliParams, streams, "scafctl/run")
		cmd.SetArgs([]string{"-f", solFile, "--ci-output=none", "--progress=tty"})
		ctx := writer.WithWriter(logger.WithLogger(context.Background(), logger.Get(0)), writer.New(streams, cliParams))
		cmd.SetContext(ctx)

		require.NoError(t, cmd.Execute(), stderr.String())
		assert.Empty(t, strings.TrimSpace(stderr.String()))
		assert.Empty(t, strings.TrimSpace(stdout.String()))
	})

	t.Run("run resolver --progress=plain never leaks sensitive resolver value on validation failure", func(t *testing.T) {
		t.Parallel()
		const secretSol = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: sensitive-resolver-progress
  version: 1.0.0
spec:
  resolvers:
    apiKey:
      sensitive: true
      resolve:
        with:
          - provider: static
            inputs:
              value: super-secret-key-999
      validate:
        with:
          - provider: validation
            inputs:
              expression: 'false'
              message:
                expr: '"invalid key: " + __self'
`
		secFile := filepath.Join(t.TempDir(), "solution.yaml")
		require.NoError(t, os.WriteFile(secFile, []byte(secretSol), 0o600))

		var stdout, stderr bytes.Buffer
		streams := &terminal.IOStreams{Out: &stdout, ErrOut: &stderr}
		cliParams := settings.NewCliParams()
		cliParams.NoColor = true
		cliParams.ExitOnError = false

		cmd := CommandResolver(cliParams, streams, "scafctl/run")
		cmd.SetArgs([]string{"-f", secFile, "--progress=plain", "--on-validation-error=error"})
		ctx := writer.WithWriter(logger.WithLogger(context.Background(), logger.Get(0)), writer.New(streams, cliParams))
		cmd.SetContext(ctx)

		err := cmd.Execute()
		require.Error(t, err)
		assert.NotContains(t, stderr.String(), "super-secret-key-999", "progress output must never leak sensitive resolver values")
		assert.NotContains(t, stdout.String(), "super-secret-key-999")
	})

	t.Run("run resolver --progress=plain emits condition false for skipped resolvers", func(t *testing.T) {
		t.Parallel()
		const condSol = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: conditional-resolver-progress
  version: 1.0.0
spec:
  resolvers:
    env:
      resolve:
        with:
          - provider: static
            inputs:
              value: dev
    prod_secrets:
      when:
        expr: "_.env == 'prod'"
      resolve:
        with:
          - provider: static
            inputs:
              value: secret
`
		condFile := filepath.Join(t.TempDir(), "solution.yaml")
		require.NoError(t, os.WriteFile(condFile, []byte(condSol), 0o600))

		var stdout, stderr bytes.Buffer
		streams := &terminal.IOStreams{Out: &stdout, ErrOut: &stderr}
		cliParams := settings.NewCliParams()
		cliParams.NoColor = true
		cliParams.ExitOnError = false

		cmd := CommandResolver(cliParams, streams, "scafctl/run")
		cmd.SetArgs([]string{"-f", condFile, "--progress=plain"})
		ctx := writer.WithWriter(logger.WithLogger(context.Background(), logger.Get(0)), writer.New(streams, cliParams))
		cmd.SetContext(ctx)

		require.NoError(t, cmd.Execute(), stderr.String())
		assert.Contains(t, stderr.String(), "[ok] env (")
		assert.Contains(t, stderr.String(), "[skip] prod_secrets (condition false)")
	})

	t.Run("run resolver --progress=plain reports dependency-failed skips without condition false", func(t *testing.T) {
		t.Parallel()
		const depFailSol = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: dep-fail-resolver-progress
  version: 1.0.0
spec:
  resolvers:
    upstream:
      resolve:
        with:
          - provider: cel
            inputs:
              expression: "missingVar + 1"
    downstream:
      dependsOn: [upstream]
      resolve:
        with:
          - provider: static
            inputs:
              value: ok
`
		depFailFile := filepath.Join(t.TempDir(), "solution.yaml")
		require.NoError(t, os.WriteFile(depFailFile, []byte(depFailSol), 0o600))

		var stdout, stderr bytes.Buffer
		streams := &terminal.IOStreams{Out: &stdout, ErrOut: &stderr}
		cliParams := settings.NewCliParams()
		cliParams.NoColor = true
		cliParams.ExitOnError = false

		cmd := CommandResolver(cliParams, streams, "scafctl/run")
		cmd.SetArgs([]string{"-f", depFailFile, "--progress=plain"})
		ctx := writer.WithWriter(logger.WithLogger(context.Background(), logger.Get(0)), writer.New(streams, cliParams))
		cmd.SetContext(ctx)

		err := cmd.Execute()
		require.Error(t, err)
		errText := stderr.String()
		assert.Contains(t, errText, "[fail] upstream")
		assert.Contains(t, errText, "[skip] 1 downstream resolver skipped (use --verbose for full list)")
		assert.NotContains(t, errText, "downstream (condition false)")

		var vOut, vErr bytes.Buffer
		vStreams := &terminal.IOStreams{Out: &vOut, ErrOut: &vErr}
		vParams := settings.NewCliParams()
		vParams.NoColor = true
		vParams.Verbose = true
		vParams.ExitOnError = false

		vCmd := CommandResolver(vParams, vStreams, "scafctl/run")
		vCmd.SetArgs([]string{"-f", depFailFile, "--progress=plain"})
		vCtx := writer.WithWriter(logger.WithLogger(context.Background(), logger.Get(0)), writer.New(vStreams, vParams))
		vCmd.SetContext(vCtx)

		err = vCmd.Execute()
		require.Error(t, err)
		assert.Contains(t, vErr.String(), "skipped: downstream (dependency-failed)")
		assert.NotContains(t, vErr.String(), "condition false")
	})

	t.Run("run resolver --progress=tty suppresses duplicate fail progress line while run action retains it", func(t *testing.T) {
		t.Parallel()
		const failResSol = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: tty-fail-progress
  version: 1.0.0
spec:
  resolvers:
    email:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: "bad"
      validate:
        with:
          - provider: validation
            inputs:
              match: "^ok$"
              message: "Invalid email format"
  workflow:
    actions:
      broken:
        provider: go-template
        inputs:
          template: "{{ undefinedFunc }}"
`
		failFile := filepath.Join(t.TempDir(), "solution.yaml")
		require.NoError(t, os.WriteFile(failFile, []byte(failResSol), 0o600))

		var resOut, resErr bytes.Buffer
		resStreams := &terminal.IOStreams{Out: &resOut, ErrOut: &resErr}
		cliParams := settings.NewCliParams()
		cliParams.NoColor = true
		cliParams.ExitOnError = false

		resCmd := CommandResolver(cliParams, resStreams, "scafctl/run")
		resCmd.SetArgs([]string{"-f", failFile, "--progress=tty"})
		resCtx := writer.WithWriter(logger.WithLogger(context.Background(), logger.Get(0)), writer.New(resStreams, cliParams))
		resCmd.SetContext(resCtx)
		require.NoError(t, resCmd.Execute(), resErr.String())
		assert.NotContains(t, resErr.String(), "[fail] email")
		assert.Contains(t, resErr.String(), "[warn] 1 resolver(s) failed validation:")

		var actOut, actErr bytes.Buffer
		actStreams := &terminal.IOStreams{Out: &actOut, ErrOut: &actErr}
		actCmd := CommandAction(cliParams, actStreams, "scafctl/run")
		actCmd.SetArgs([]string{"broken", "-f", failFile, "--progress=tty", "--on-validation-error=ignore"})
		actCtx := writer.WithWriter(logger.WithLogger(context.Background(), logger.Get(0)), writer.New(actStreams, cliParams))
		actCmd.SetContext(actCtx)
		err := actCmd.Execute()
		require.Error(t, err)
		assert.Contains(t, actErr.String(), "[fail] broken")
	})
}
