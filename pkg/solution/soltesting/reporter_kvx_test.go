// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package soltesting

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/oakwood-commons/kvx/pkg/core"
	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReportResults_InteractiveAndTreeAndYAMLTags(t *testing.T) {
	t.Parallel()

	results := []TestResult{
		{
			Solution:     "demo-sol",
			Test:         "happy-path",
			Status:       StatusPass,
			Duration:     15 * time.Millisecond,
			RetryAttempt: 1,
		},
	}

	t.Run("interactive mode on non-TTY returns terminal error instead of human table", func(t *testing.T) {
		t.Parallel()
		var out bytes.Buffer
		opts := kvx.NewOutputOptions(&terminal.IOStreams{Out: &out})
		opts.Format = kvx.OutputFormatAuto
		opts.Interactive = true

		err := ReportResults(results, opts, false, 20*time.Millisecond, nil)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "interactive mode requires a terminal")
	})

	t.Run("tree format delegates to kvx tree renderer", func(t *testing.T) {
		t.Parallel()
		var out bytes.Buffer
		opts := kvx.NewOutputOptions(&terminal.IOStreams{Out: &out})
		opts.Format = kvx.OutputFormatTree
		opts.NoColor = true

		require.NoError(t, ReportResults(results, opts, false, 20*time.Millisecond, nil))
		assert.Contains(t, out.String(), "demo-sol")
		assert.Contains(t, out.String(), "summary")
	})

	t.Run("yaml format preserves camelCase field tags", func(t *testing.T) {
		t.Parallel()
		var out bytes.Buffer
		opts := kvx.NewOutputOptions(&terminal.IOStreams{Out: &out})
		opts.Format = kvx.OutputFormatYAML

		require.NoError(t, ReportResults(results, opts, false, 20*time.Millisecond, nil))
		assert.Contains(t, out.String(), "wallDuration:")
		assert.Contains(t, out.String(), "retryAttempt:")
	})
}

func TestReportList_InteractiveTreeAndEmptyJSON(t *testing.T) {
	t.Parallel()

	solutions := []SolutionTests{
		{
			SolutionName: "demo-sol",
			Cases: map[string]*TestCase{
				"smoke": {
					Name:    "smoke",
					Command: []string{"run", "resolver"},
					Tags:    []string{"unit"},
				},
			},
		},
	}

	t.Run("interactive mode on non-TTY returns terminal error instead of flat table", func(t *testing.T) {
		t.Parallel()
		var out bytes.Buffer
		opts := kvx.NewOutputOptions(&terminal.IOStreams{Out: &out})
		opts.Format = kvx.OutputFormatAuto
		opts.Interactive = true

		err := ReportList(solutions, opts, false)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "interactive mode requires a terminal")
	})

	t.Run("tree format renders tree instead of flat table", func(t *testing.T) {
		t.Parallel()
		var out bytes.Buffer
		opts := kvx.NewOutputOptions(&terminal.IOStreams{Out: &out})
		opts.Format = kvx.OutputFormatTree
		opts.NoColor = true

		require.NoError(t, ReportList(solutions, opts, false))
		assert.Contains(t, out.String(), "smoke")
		assert.NotContains(t, out.String(), "SOLUTION  TEST", "tree format must not fall back to reportListTable")
	})

	t.Run("empty list emits empty JSON array rather than null", func(t *testing.T) {
		t.Parallel()
		var out bytes.Buffer
		opts := kvx.NewOutputOptions(&terminal.IOStreams{Out: &out})
		opts.Format = kvx.OutputFormatJSON

		require.NoError(t, ReportList(nil, opts, false))
		assert.Equal(t, "[]\n", out.String())
	})
}

func TestTestListDisplaySchema_SnapshotListAndDetail(t *testing.T) {
	t.Parallel()

	entries := []listEntry{
		{Solution: "demo-sol", Test: "smoke", Command: "run resolver", Tags: "unit", Skip: "false"},
	}

	listSnap, err := kvx.Snapshot(entries,
		kvx.WithNoColor(true),
		kvx.WithDimensions(90, 24),
		kvx.WithDisplaySchemaJSON(testListSchemaJSON),
	)
	require.NoError(t, err)
	assert.Contains(t, listSnap, "smoke")
	assert.Contains(t, listSnap, "demo-sol")

	detailSnap, err := kvx.Snapshot(entries,
		kvx.WithNoColor(true),
		kvx.WithDimensions(90, 24),
		kvx.WithDisplaySchemaJSON(testListSchemaJSON),
		kvx.WithExpression("_[0]"),
	)
	require.NoError(t, err)
	assert.Contains(t, detailSnap, "run resolver")
	assert.Contains(t, detailSnap, "unit")
}

func TestTestResultsAndList_GroupedResizeSnapshots(t *testing.T) {
	// Not parallelized: kvx snapshot rendering mutates package-level expression provider state.

	results := []TestResult{
		{Solution: "sol-alpha", Test: "happy-path", Status: StatusPass, Duration: 25 * time.Millisecond},
		{Solution: "sol-beta", Test: "edge-case", Status: StatusFail, Duration: 40 * time.Millisecond, Message: "expected 0"},
	}
	report := buildReportData(results, 65*time.Millisecond)
	summary := formatSummaryText(results, 65*time.Millisecond)

	for _, width := range []int{60, 80, 120} {
		snap, err := kvx.Snapshot(report.Results,
			kvx.WithNoColor(true),
			kvx.WithDimensions(width, 24),
			kvx.WithDisplaySchemaJSON(testResultsSchemaJSON),
			kvx.WithSummaryFooter(summary),
		)
		require.NoError(t, err)
		assert.Contains(t, snap, "happy-path")
		assert.Contains(t, snap, "edge-case")
		for _, ln := range strings.Split(strings.TrimRight(snap, "\n"), "\n") {
			assert.LessOrEqual(t, lipgloss.Width(ln), width, "test results snapshot line exceeds width %d: %q", width, ln)
		}
	}

	// Detail drill-down with populated assertions must render assertions table and hide internal fields.
	richResults := []TestResult{
		{
			Solution:    "sol-detail",
			Test:        "check-assertions",
			Status:      StatusFail,
			Duration:    15 * time.Millisecond,
			Message:     "assertion failed",
			SandboxPath: "/tmp/hidden-sandbox",
			MaskMatches: map[string]int{"secret": 3},
			Assertions: []AssertionResult{
				{Type: "expression", Input: "__exitCode == 0", Passed: true},
				{Type: "contains", Input: "expected-text", Passed: false, Message: "substring missing"},
			},
		},
	}
	richReport := buildReportData(richResults, 15*time.Millisecond)
	_, ds, err := tui.ParseSchemaWithDisplay(testResultsSchemaJSON)
	require.NoError(t, err)
	require.NotNil(t, ds)
	rootObj, err := core.LoadObject(richReport.Results)
	require.NoError(t, err)
	rootItems, ok := rootObj.([]any)
	require.True(t, ok)
	require.Len(t, rootItems, 1)
	detailSnap := tui.RenderDetailView(rootItems[0], tui.DetailViewOptions{
		Width:   100,
		Height:  30,
		Schema:  ds,
		NoColor: true,
	})
	assert.Contains(t, detailSnap, "Assertions")
	assert.Contains(t, detailSnap, "substring missing")
	assert.NotContains(t, detailSnap, "/tmp/hidden-sandbox")
	assert.NotContains(t, detailSnap, "maskMatches")
}

func TestTestResultsDisplaySchema_SemanticFormatsAndSplitPreview(t *testing.T) {
	// Not parallelized: kvx snapshot rendering mutates package-level expression provider state.

	hints, ds, err := tui.ParseSchemaWithDisplay(TestResultsDisplaySchemaJSON())
	require.NoError(t, err)
	require.NotNil(t, ds)
	require.NotNil(t, ds.List)
	assert.Equal(t, tui.SplitPreviewAuto, ds.List.SplitPreview)
	assert.Equal(t, "status", hints["status"].Format)
	assert.Equal(t, "duration", hints["duration"].Format)

	rows := []testResultOutput{
		{
			Solution: "demo-sol",
			Test:     "happy-path",
			Status:   StatusPass,
			Duration: "15ms",
			Message:  "all assertions passed",
			Stdout:   "resolved: ok\n",
		},
	}

	narrowSnap, err := kvx.Snapshot(rows,
		kvx.WithNoColor(true),
		kvx.WithDimensions(80, 24),
		kvx.WithDisplaySchemaJSON(TestResultsDisplaySchemaJSON()),
	)
	require.NoError(t, err)
	assert.Contains(t, narrowSnap, "happy-path")
	assert.NotContains(t, narrowSnap, "resolved: ok")

	wideSnap, err := kvx.Snapshot(rows,
		kvx.WithNoColor(true),
		kvx.WithDimensions(120, 24),
		kvx.WithDisplaySchemaJSON(TestResultsDisplaySchemaJSON()),
	)
	require.NoError(t, err)
	assert.Contains(t, wideSnap, "happy-path")
	assert.Contains(t, wideSnap, "resolved: ok")
}
