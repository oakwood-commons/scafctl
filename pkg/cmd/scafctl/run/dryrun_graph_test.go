// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package run

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/dryrun"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const dryRunGraphSolutionYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: dag-demo
  version: 1.0.0
spec:
  workflow:
    actions:
      lint:
        description: Lint codebase
        provider: message
        inputs:
          message: lint
      unit:
        description: Unit tests
        provider: message
        inputs:
          message: unit
      ci:
        description: Full CI gate
        dependsOn: [lint, unit]
        provider: message
        inputs:
          message: ci
`

func TestDryRun_GraphOutputForRunSolutionAndRunAction(t *testing.T) {
	dir := t.TempDir()
	solFile := filepath.Join(dir, "actions.yaml")
	require.NoError(t, os.WriteFile(solFile, []byte(dryRunGraphSolutionYAML), 0o600))

	t.Run("run solution --dry-run -o graph", func(t *testing.T) {
		var out, errBuf bytes.Buffer
		ioStreams := &terminal.IOStreams{Out: &out, ErrOut: &errBuf}
		cliParams := &settings.Run{NoColor: true, BinaryName: "mycli"}
		ctx := writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams))

		cmd := CommandSolution(cliParams, ioStreams, "run")
		cmd.SetArgs([]string{"-f", solFile, "--dry-run", "-o", "graph"})
		cmd.SetContext(ctx)

		require.NoError(t, cmd.Execute())
		got := out.String()
		assert.Contains(t, got, "Action Phase 1")
		assert.Contains(t, got, "Action Phase 2")
		assert.Contains(t, got, "lint")
		assert.Contains(t, got, "unit")
		assert.Contains(t, got, "ci")
	})

	t.Run("run action --dry-run -o graph", func(t *testing.T) {
		var out, errBuf bytes.Buffer
		ioStreams := &terminal.IOStreams{Out: &out, ErrOut: &errBuf}
		cliParams := &settings.Run{NoColor: true, BinaryName: "mycli"}
		ctx := writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams))

		cmd := CommandAction(cliParams, ioStreams, "run")
		cmd.SetArgs([]string{"-f", solFile, "ci", "--dry-run", "-o", "graph"})
		cmd.SetContext(ctx)

		require.NoError(t, cmd.Execute())
		got := out.String()
		assert.Contains(t, got, "Action Phase 1")
		assert.Contains(t, got, "Action Phase 2")
		assert.Contains(t, got, "lint")
		assert.Contains(t, got, "unit")
		assert.Contains(t, got, "ci")
	})

	t.Run("empty action plan --dry-run -o graph emits clean fallback", func(t *testing.T) {
		var out, errBuf bytes.Buffer
		ioStreams := &terminal.IOStreams{Out: &out, ErrOut: &errBuf}
		cliParams := &settings.Run{NoColor: true, BinaryName: "mycli"}
		ctx := writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams))

		opts := &SolutionOptions{
			BinaryName: "mycli",
			sharedResolverOptions: sharedResolverOptions{
				IOStreams: ioStreams,
				CliParams: cliParams,
			},
		}
		opts.Output = "graph"
		opts.FormatExplicit = true

		require.NoError(t, opts.writeDryRunOutput(ctx, &dryrun.Report{
			DryRun:      true,
			Solution:    "no-wf",
			HasWorkflow: false,
		}))
		assert.Empty(t, out.String())
		assert.Contains(t, errBuf.String(), "No workflow actions defined.")
	})
}

func TestDryRunGraphSchema_SnapshotAndWindowSizeResize(t *testing.T) {
	_, ds, err := tui.ParseSchemaWithDisplay(dryrunGraphSchemaJSON)
	require.NoError(t, err)
	require.NotNil(t, ds)
	require.NotNil(t, ds.Graph)
	assert.Equal(t, "actionPlan", ds.Graph.NodesField)
	assert.Equal(t, "stage", ds.Graph.StageLabelField)
	assert.Equal(t, tui.SplitPreviewAuto, ds.Graph.SplitPreview)
	require.NotNil(t, ds.Detail)
	assert.Equal(t, []string{"stage"}, ds.Detail.HiddenFields)

	report := dryrun.BuildGraphView(&dryrun.Report{
		DryRun:      true,
		Solution:    "dag-demo",
		HasWorkflow: true,
		TotalPhases: 2,
		ActionPlan: []dryrun.WhatIfAction{
			{Name: "lint", Provider: "message", Phase: 1, WhatIf: "Print lint"},
			{Name: "unit", Provider: "message", Phase: 1, WhatIf: "Print unit"},
			{Name: "ci", Provider: "message", Phase: 2, Dependencies: []string{"lint", "unit"}, WhatIf: "Print ci"},
		},
	})

	wideSnap, err := kvx.Snapshot(report,
		kvx.WithAppName("scafctl run action"),
		kvx.WithDimensions(130, 28),
		kvx.WithNoColor(true),
		kvx.WithDisplaySchemaJSON(dryrunGraphSchemaJSON),
	)
	require.NoError(t, err)
	assert.Contains(t, wideSnap, "Action Phase 1")
	assert.Contains(t, wideSnap, "Action Phase 2")
	assert.Contains(t, wideSnap, "ci")
	assert.NotContains(t, wideSnap, "Other")

	narrowSnap, err := kvx.Snapshot(report,
		kvx.WithAppName("scafctl run action"),
		kvx.WithDimensions(68, 24),
		kvx.WithNoColor(true),
		kvx.WithDisplaySchemaJSON(dryrunGraphSchemaJSON),
	)
	require.NoError(t, err)
	assert.Contains(t, narrowSnap, "Action Phase 1")
	assert.Contains(t, narrowSnap, "Action Phase 2")
	assert.Contains(t, narrowSnap, "ci")

	var sawResize atomic.Bool
	pr, pw := io.Pipe()
	defer pr.Close()
	defer pw.Close()
	err = kvx.View(report,
		kvx.WithInteractive(true),
		kvx.WithNoColor(true),
		kvx.WithDimensions(120, 28),
		kvx.WithDisplaySchemaJSON(dryrunGraphSchemaJSON),
		kvx.WithProgramOptions(
			tea.WithoutRenderer(),
			tea.WithInput(pr),
			tea.WithWindowSize(120, 28),
			tea.WithFilter(func(_ tea.Model, msg tea.Msg) tea.Msg {
				if _, ok := msg.(tea.WindowSizeMsg); ok && sawResize.CompareAndSwap(false, true) {
					go func() {
						_, _ = pw.Write([]byte("q"))
						_ = pw.Close()
					}()
				}
				return msg
			}),
		),
	)
	require.NoError(t, err)
	assert.True(t, sawResize.Load(), "expected WindowSizeMsg on interactive dry-run graph")
}

func TestDryRun_GraphOffsetsFinallyWhileJSONPreservesNativePhases(t *testing.T) {
	t.Parallel()

	report := &dryrun.Report{
		DryRun:       true,
		Solution:     "finally-demo",
		HasWorkflow:  true,
		TotalActions: 3,
		TotalPhases:  2,
		ActionPlan: []dryrun.WhatIfAction{
			{Name: "build", Provider: "message", Section: "actions", Phase: 1, WhatIf: "Print build"},
			{Name: "deploy", Provider: "message", Section: "actions", Phase: 2, Dependencies: []string{"build"}, WhatIf: "Print deploy"},
			{Name: "cleanup", Provider: "message", Section: "finally", Phase: 1, WhatIf: "Print cleanup"},
		},
	}

	var graphOut, graphErr bytes.Buffer
	ioStreams := &terminal.IOStreams{Out: &graphOut, ErrOut: &graphErr}
	cliParams := &settings.Run{NoColor: true, BinaryName: "mycli"}
	ctx := writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams))

	opts := &SolutionOptions{
		BinaryName: "mycli",
		sharedResolverOptions: sharedResolverOptions{
			IOStreams: ioStreams,
			CliParams: cliParams,
		},
	}
	opts.Output = "graph"
	opts.FormatExplicit = true
	require.NoError(t, opts.writeDryRunOutput(ctx, report))

	gotGraph := graphOut.String()
	assert.Contains(t, gotGraph, "Action Phase 1")
	assert.Contains(t, gotGraph, "Action Phase 2")
	assert.Contains(t, gotGraph, "Finally")
	assert.Contains(t, gotGraph, "cleanup")

	// Native report must remain unmutated so -o json still reports finally phase 1.
	assert.Equal(t, 1, report.ActionPlan[2].Phase)
}
