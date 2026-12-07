// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package run

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/oakwood-commons/kvx/pkg/core"
	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/dryrun"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const kvxRoutingSolutionYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: kvx-routing-sol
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
  workflow:
    actions:
      say:
        provider: message
        inputs:
          message:
            rslvr: greeting
`

func TestCommandProvider_RegistersWhereFlagAndFilters(t *testing.T) {
	t.Parallel()

	var stdout, stderr bytes.Buffer
	streams := &terminal.IOStreams{Out: &stdout, ErrOut: &stderr}
	cliParams := &settings.Run{BinaryName: "mycli", NoColor: true}

	cmd := CommandProvider(cliParams, streams, "mycli/run")
	whereFlag := cmd.Flags().Lookup("where")
	require.NotNil(t, whereFlag, "run provider must expose -w/--where")
	assert.Equal(t, "w", whereFlag.Shorthand)

	outputFlag := cmd.Flags().Lookup("output")
	require.NotNil(t, outputFlag)
	assert.Equal(t, "json", outputFlag.DefValue, "run provider must keep json as the default output format")

	ctx := logger.WithLogger(context.Background(), logger.Get(0))
	ctx = writer.WithWriter(ctx, writer.New(streams, cliParams))
	cmd.SetContext(ctx)
	cmd.SetArgs([]string{
		"static",
		"--input", `value=hello`,
		"-e", "_.data",
	})
	require.NoError(t, cmd.Execute())

	var got any
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &got))
	assert.Equal(t, "hello", got)
}

func TestSharedResolverOptions_ShouldRedactSensitive_Interactive(t *testing.T) {
	t.Parallel()

	opts := &sharedResolverOptions{
		KvxOutputFlags: flags.KvxOutputFlags{
			Output:      "json",
			Interactive: true,
		},
	}
	assert.True(t, opts.shouldRedactSensitive(), "interactive TUI must redact sensitive values even when -o defaults to json")

	opts.ShowSensitive = true
	assert.False(t, opts.shouldRedactSensitive(), "--show-sensitive must override interactive redaction")
}

func TestSolutionOptions_KvxRoutingForActionsAndDryRun(t *testing.T) {
	t.Parallel()

	solPath := filepath.Join(t.TempDir(), "solution.yaml")
	require.NoError(t, os.WriteFile(solPath, []byte(kvxRoutingSolutionYAML), 0o600))

	t.Run("default run solution streams human output", func(t *testing.T) {
		t.Parallel()
		var stdout, stderr bytes.Buffer
		streams := &terminal.IOStreams{Out: &stdout, ErrOut: &stderr}
		cliParams := settings.NewCliParams()
		cliParams.ExitOnError = false

		cmd := CommandSolution(cliParams, streams, "scafctl/run")
		ctx := logger.WithLogger(context.Background(), logger.Get(0))
		ctx = writer.WithWriter(ctx, writer.New(streams, cliParams))
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"-f", solPath})

		require.NoError(t, cmd.Execute())
		assert.Contains(t, stdout.String(), "hello")
	})

	t.Run("expression flag routes action envelope through kvx", func(t *testing.T) {
		t.Parallel()
		var stdout, stderr bytes.Buffer
		streams := &terminal.IOStreams{Out: &stdout, ErrOut: &stderr}
		cliParams := settings.NewCliParams()
		cliParams.ExitOnError = false

		cmd := CommandSolution(cliParams, streams, "scafctl/run")
		ctx := logger.WithLogger(context.Background(), logger.Get(0))
		ctx = writer.WithWriter(ctx, writer.New(streams, cliParams))
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"-f", solPath, "-e", "_.status"})

		require.NoError(t, cmd.Execute())
		assert.Equal(t, "succeeded\n", stdout.String())
	})

	t.Run("json with expression evaluates CEL instead of dumping full envelope", func(t *testing.T) {
		t.Parallel()
		var stdout, stderr bytes.Buffer
		streams := &terminal.IOStreams{Out: &stdout, ErrOut: &stderr}
		cliParams := settings.NewCliParams()
		cliParams.ExitOnError = false

		cmd := CommandSolution(cliParams, streams, "scafctl/run")
		ctx := logger.WithLogger(context.Background(), logger.Get(0))
		ctx = writer.WithWriter(ctx, writer.New(streams, cliParams))
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"-f", solPath, "-o", "json", "-e", "_.status"})

		require.NoError(t, cmd.Execute())
		assert.Equal(t, "\"succeeded\"\n", stdout.String())
	})

	t.Run("interactive flag fails cleanly on non-TTY instead of falling back to human output", func(t *testing.T) {
		t.Parallel()
		var stdout, stderr bytes.Buffer
		streams := &terminal.IOStreams{Out: &stdout, ErrOut: &stderr}
		cliParams := settings.NewCliParams()
		cliParams.ExitOnError = false

		opts := &SolutionOptions{
			ActionTimeout: 30 * time.Second,
		}
		opts.IOStreams = streams
		opts.CliParams = cliParams
		opts.File = solPath
		opts.Interactive = true
		opts.ResolverTimeout = 30 * time.Second
		opts.PhaseTimeout = time.Minute

		ctx := logger.WithLogger(context.Background(), logger.Get(0))
		ctx = writer.WithWriter(ctx, writer.New(streams, cliParams))
		err := opts.Run(ctx)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "interactive mode requires a terminal")
	})

	t.Run("dry-run with expression routes report through kvx", func(t *testing.T) {
		t.Parallel()
		var stdout, stderr bytes.Buffer
		streams := &terminal.IOStreams{Out: &stdout, ErrOut: &stderr}
		cliParams := settings.NewCliParams()
		cliParams.ExitOnError = false

		cmd := CommandSolution(cliParams, streams, "scafctl/run")
		ctx := logger.WithLogger(context.Background(), logger.Get(0))
		ctx = writer.WithWriter(ctx, writer.New(streams, cliParams))
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"-f", solPath, "--dry-run", "-e", "_.solution"})

		require.NoError(t, cmd.Execute())
		assert.Equal(t, "kvx-routing-sol\n", stdout.String())
	})

	t.Run("dry-run interactive fails cleanly on non-TTY", func(t *testing.T) {
		t.Parallel()
		var stdout, stderr bytes.Buffer
		streams := &terminal.IOStreams{Out: &stdout, ErrOut: &stderr}
		cliParams := settings.NewCliParams()
		cliParams.ExitOnError = false

		cmd := CommandSolution(cliParams, streams, "scafctl/run")
		ctx := logger.WithLogger(context.Background(), logger.Get(0))
		ctx = writer.WithWriter(ctx, writer.New(streams, cliParams))
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"-f", solPath, "--dry-run", "-i"})

		err := cmd.Execute()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "interactive mode requires a terminal")
	})
}

func TestDryRunPlan_ResizeSnapshots(t *testing.T) {
	// Not parallelized: kvx snapshot rendering mutates package-level expression provider state.

	report := &dryrun.Report{
		DryRun:       true,
		Solution:     "deploy-app",
		Version:      "1.2.3",
		HasWorkflow:  true,
		TotalActions: 2,
		TotalPhases:  2,
		ActionPlan: []dryrun.WhatIfAction{
			{
				Name:               "build",
				Provider:           "exec",
				Phase:              1,
				WhatIf:             "Would compile Go binary",
				MaterializedInputs: map[string]any{"command": "go build ./..."},
			},
			{
				Name:         "deploy",
				Provider:     "exec",
				Phase:        2,
				WhatIf:       "Would roll out deployment to cluster",
				Dependencies: []string{"build"},
				When:         "_.env == 'prod'",
			},
		},
		Warnings: []string{"Dry-run mode: no external state modified"},
	}

	planView := buildDryRunPlanView(report)
	rootObj, err := core.LoadObject(planView)
	require.NoError(t, err)
	_, ds, err := tui.ParseSchemaWithDisplay(dryRunPlanSchemaJSON)
	require.NoError(t, err)
	require.NotNil(t, ds)
	require.NotNil(t, ds.Plan)

	for _, width := range []int{60, 80, 120} {
		cfg := tui.DefaultConfig()
		cfg.Width = width
		cfg.Height = 24
		cfg.NoColor = true
		cfg.DisplaySchema = ds
		cfg.SummaryFooter = formatDryRunSummary(report)
		snap := tui.RenderSnapshot(rootObj, cfg)
		assert.Contains(t, snap, "Dry-Run Plan")
		assert.Contains(t, snap, "build")
		assert.Contains(t, snap, "deploy")
		for _, ln := range strings.Split(strings.TrimRight(snap, "\n"), "\n") {
			assert.LessOrEqual(t, lipgloss.Width(ln), width, "dry-run plan snapshot exceeds width %d: %q", width, ln)
		}
	}

	// Zero-action workflow with no warnings renders a clean summary instead of falling back to a KEY/VALUE table.
	emptyReport := &dryrun.Report{
		DryRun:      true,
		Solution:    "empty-wf",
		Version:     "0.1.0",
		HasWorkflow: true,
	}
	assert.Contains(t, formatDryRunSummary(emptyReport), "0 action(s) planned")
	emptyView := buildDryRunPlanView(emptyReport)
	_, hasActionPlan := emptyView["actionPlan"]
	assert.True(t, hasActionPlan, "zero-action workflow plan view should keep empty actionPlan for interactive plan mode")

	var stdout, stderr bytes.Buffer
	streams := &terminal.IOStreams{Out: &stdout, ErrOut: &stderr}
	cliParams := &settings.Run{NoColor: true}
	ctx := writer.WithWriter(context.Background(), writer.New(streams, cliParams))
	solOpts := &SolutionOptions{IOStreams: streams, CliParams: cliParams}
	require.NoError(t, solOpts.writeDryRunTable(ctx, emptyReport))
	assert.Contains(t, stdout.String(), "Dry run: empty-wf (v0.1.0) -- 0 action(s) planned.")

	// Finally actions must be ordered after main phases (both top-level and nested),
	// summary phase counts must match the rendered phases (main + finally), and
	// pre-skipped actions must display status "skip".
	finallyReport := &dryrun.Report{
		DryRun:       true,
		Solution:     "with-finally",
		HasWorkflow:  true,
		TotalActions: 4,
		TotalPhases:  2, // main-only phase count from graph.TotalPhases()
		ActionPlan: []dryrun.WhatIfAction{
			{
				Name:    "deploy",
				Phase:   1,
				Section: "actions",
				WhatIf:  "Would deploy",
				Children: []dryrun.WhatIfAction{
					{Name: "childMain", Phase: 1, Section: "actions", WhatIf: "Child main"},
					{Name: "childCleanup", Phase: 1, Section: "finally", WhatIf: "Child cleanup"},
				},
			},
			{
				Name:        "canary",
				Phase:       2,
				Section:     "actions",
				When:        "_.features.enable_canary",
				WhenSkipped: true,
				WhatIf:      `Would be skipped (when condition "_.features.enable_canary" evaluated to false)`,
			},
			{Name: "cleanup", Phase: 1, Section: "finally", WhatIf: "Would clean up"},
			{Name: "notify", Phase: 2, Section: "finally", WhatIf: "Would notify"},
		},
	}
	assert.Contains(t, formatDryRunSummary(finallyReport), "4 action(s) across 4 phase(s)")
	finallyView := buildDryRunPlanView(finallyReport)
	planItems, ok := finallyView["actionPlan"].([]any)
	require.True(t, ok)
	require.Len(t, planItems, 4)
	mainItem := planItems[0].(map[string]any)
	canaryItem := planItems[1].(map[string]any)
	cleanupItem := planItems[2].(map[string]any)
	notifyItem := planItems[3].(map[string]any)
	assert.Equal(t, 1, mainItem["phase"])
	assert.Equal(t, "run", mainItem["status"])
	assert.Equal(t, 2, canaryItem["phase"])
	assert.Equal(t, "skip", canaryItem["status"])
	assert.Equal(t, 3, cleanupItem["phase"])
	assert.Equal(t, "cleanup (finally)", cleanupItem["label"])
	assert.Equal(t, 4, notifyItem["phase"])
	assert.Equal(t, "notify (finally)", notifyItem["label"])
	childItems := mainItem["children"].([]any)
	require.Len(t, childItems, 2)
	assert.Equal(t, 1, childItems[0].(map[string]any)["phase"])
	assert.Equal(t, 2, childItems[1].(map[string]any)["phase"])
	assert.Equal(t, "childCleanup (finally)", childItems[1].(map[string]any)["label"])
}

func TestWriteMetrics_KvxTableAndQuiet(t *testing.T) {
	// Mutates package-level GlobalMetrics; do not mark parallel.
	wasEnabled := provider.GlobalMetrics.IsEnabled()
	provider.GlobalMetrics.Reset()
	provider.GlobalMetrics.Enable()
	t.Cleanup(func() {
		provider.GlobalMetrics.Reset()
		if !wasEnabled {
			provider.GlobalMetrics.Disable()
		}
	})

	provider.GlobalMetrics.RecordWithVersion(context.Background(), "static", "1.0.0", 5*time.Millisecond, true)
	provider.GlobalMetrics.RecordWithVersion(context.Background(), "http", "2.1.0", 12*time.Millisecond, false)

	var stdout, stderr bytes.Buffer
	streams := &terminal.IOStreams{Out: &stdout, ErrOut: &stderr}
	cliParams := &settings.Run{NoColor: true}
	ctx := writer.WithWriter(context.Background(), writer.New(streams, cliParams))

	writeMetrics(ctx)
	errOut := stderr.String()
	assert.Contains(t, errOut, "Provider Execution Metrics:")
	assert.Contains(t, errOut, "static")
	assert.Contains(t, errOut, "http")
	assert.Contains(t, errOut, "Total: 2 execution(s), 1 succeeded, 1 failed (50.0%)")
	assert.Empty(t, stdout.String())

	// --quiet must suppress stderr metrics output.
	stderr.Reset()
	quietParams := &settings.Run{NoColor: true, IsQuiet: true}
	quietCtx := writer.WithWriter(context.Background(), writer.New(streams, quietParams))
	writeMetrics(quietCtx)
	assert.Empty(t, stderr.String())
}
