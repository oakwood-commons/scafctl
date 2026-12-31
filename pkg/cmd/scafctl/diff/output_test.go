// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package diff

import (
	"bytes"
	"context"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestDiffDisplaySchema_ParsesAndRenders validates the x-kvx-diff interactive
// display schema across wide (side-by-side Before/After) and narrow (stacked)
// terminal dimensions.
func TestDiffDisplaySchema_ParsesAndRenders(t *testing.T) {
	ds := kvx.DefaultDiffDisplaySchema()
	require.NotNil(t, ds)
	require.NotNil(t, ds.Diff)
	assert.Equal(t, "entries", ds.Diff.EntriesField)

	report := kvx.NewDiffReport("snapshot", "before.json", "after.json")
	report.Add(kvx.DiffEntry{Group: "res", Path: "value", Kind: kvx.DiffChangeModified, Before: "old-val", After: "new-val"})
	report.Add(kvx.DiffEntry{Path: "extra", Kind: kvx.DiffChangeAdded, After: "added-val"})

	wideOut, err := kvx.DiffSnapshot(report,
		kvx.WithAppName("scafctl diff snapshot"),
		kvx.WithDimensions(120, 28),
		kvx.WithNoColor(true),
	)
	require.NoError(t, err)
	assert.Contains(t, wideOut, "value")
	assert.Contains(t, wideOut, "old-val")
	assert.Contains(t, wideOut, "new-val")

	narrowOut, err := kvx.DiffSnapshot(report,
		kvx.WithAppName("scafctl diff snapshot"),
		kvx.WithDimensions(70, 28),
		kvx.WithNoColor(true),
	)
	require.NoError(t, err)
	assert.Contains(t, narrowOut, "value")
	assert.Contains(t, narrowOut, "old-val")
	assert.Contains(t, narrowOut, "new-val")

	t.Run("nil payloads render human fallbacks instead of null", func(t *testing.T) {
		addedReport := kvx.NewDiffReport("snapshot", "before.json", "after.json")
		addedReport.Add(kvx.DiffEntry{Path: "added_field", Kind: kvx.DiffChangeAdded})
		addedOut, addedErr := kvx.DiffSnapshot(addedReport,
			kvx.WithAppName("scafctl diff snapshot"),
			kvx.WithDimensions(120, 24),
			kvx.WithNoColor(true),
		)
		require.NoError(t, addedErr)
		assert.Contains(t, addedOut, "(none)")
		assert.Contains(t, addedOut, "(added)")
		assert.NotContains(t, addedOut, "null")

		removedReport := kvx.NewDiffReport("snapshot", "before.json", "after.json")
		removedReport.Add(kvx.DiffEntry{Path: "removed_field", Kind: kvx.DiffChangeRemoved})
		removedOut, removedErr := kvx.DiffSnapshot(removedReport,
			kvx.WithAppName("scafctl diff snapshot"),
			kvx.WithDimensions(120, 24),
			kvx.WithNoColor(true),
		)
		require.NoError(t, removedErr)
		assert.Contains(t, removedOut, "(removed)")
		assert.Contains(t, removedOut, "(none)")
		assert.NotContains(t, removedOut, "null")
	})
}

func TestIsDefaultReportFormat(t *testing.T) {
	tests := []struct {
		name string
		opts kvx.OutputOptions
		want bool
	}{
		{name: "auto", opts: kvx.OutputOptions{Format: kvx.OutputFormatAuto}, want: true},
		{name: "text", opts: kvx.OutputOptions{Format: kvx.OutputFormatText}, want: true},
		{name: "table", opts: kvx.OutputOptions{Format: kvx.OutputFormatTable}, want: false},
		{name: "auto interactive", opts: kvx.OutputOptions{Format: kvx.OutputFormatAuto, Interactive: true}, want: false},
		{name: "auto with expression", opts: kvx.OutputOptions{Format: kvx.OutputFormatAuto, Expression: "_"}, want: false},
		{name: "auto with where", opts: kvx.OutputOptions{Format: kvx.OutputFormatAuto, Where: "_.kind == 'added'"}, want: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			opts := tc.opts
			assert.Equal(t, tc.want, isDefaultReportFormat(&opts))
		})
	}
}

func TestWriteDiffOutput_TableHasFieldColumns(t *testing.T) {
	report := kvx.NewDiffReport("snapshot", "a", "b")
	report.Add(kvx.DiffEntry{Group: "res1", Path: "value", Kind: kvx.DiffChangeModified, Before: "x", After: "y"})
	report.Add(kvx.DiffEntry{Path: "res2", Kind: kvx.DiffChangeAdded})

	var stdout, stderr bytes.Buffer
	ioStreams := &terminal.IOStreams{Out: &stdout, ErrOut: &stderr}
	w := writer.New(ioStreams, &settings.Run{NoColor: true})
	outputFlags := &flags.KvxOutputFlags{Output: "table"}

	err := writeDiffOutput(context.Background(), w, ioStreams, outputFlags, "scafctl diff snapshot", map[string]any{}, report)
	require.NoError(t, err)

	out := stdout.String()
	// Field-name column headers, not a two-column KEY/VALUE object view.
	assert.Contains(t, out, "kind")
	assert.Contains(t, out, "path")
	assert.NotContains(t, out, "KEY")
	assert.NotContains(t, out, "VALUE")
}

func TestWriteDiffOutput_Routing(t *testing.T) {
	report := kvx.NewDiffReport("solution", "a", "b")
	report.Add(kvx.DiffEntry{Path: "metadata.name", Kind: kvx.DiffChangeModified, Before: "x", After: "y"})
	native := map[string]any{"nativeField": "present"}

	tests := []struct {
		name        string
		format      string
		interactive bool
		wantContain string
		wantEmpty   bool
		wantErr     string
	}{
		{name: "default auto renders report", format: "", wantContain: "Diff (solution): a -> b"},
		{name: "text renders report", format: "text", wantContain: "Diff (solution): a -> b"},
		{name: "json uses native", format: "json", wantContain: "nativeField"},
		{name: "quiet is empty", format: "quiet", wantEmpty: true},
		{name: "table uses entries", format: "table", wantContain: "metadata.name"},
		{name: "interactive non-tty errors", interactive: true, wantErr: "interactive mode requires a terminal"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			ioStreams := &terminal.IOStreams{Out: &stdout, ErrOut: &stderr}
			w := writer.New(ioStreams, &settings.Run{NoColor: true})
			outputFlags := &flags.KvxOutputFlags{Output: tc.format, Interactive: tc.interactive}

			err := writeDiffOutput(context.Background(), w, ioStreams, outputFlags, "scafctl diff solution", native, report)
			if tc.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tc.wantErr)
				return
			}
			require.NoError(t, err)

			if tc.wantEmpty {
				assert.Empty(t, stdout.String())
				return
			}
			assert.Contains(t, stdout.String(), tc.wantContain)
		})
	}
}
