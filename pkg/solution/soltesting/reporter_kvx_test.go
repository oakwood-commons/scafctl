// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package soltesting

import (
	"bytes"
	"testing"
	"time"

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
