// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package render

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"charm.land/lipgloss/v2"
	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	pkglint "github.com/oakwood-commons/scafctl/pkg/lint"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFindingsSchemaJSON_ValidAndParses(t *testing.T) {
	t.Parallel()
	assert.True(t, json.Valid(findingsSchemaJSON))
	hints, ds, err := tui.ParseSchemaWithDisplay(findingsSchemaJSON)
	require.NoError(t, err)
	assert.NotNil(t, hints)
	assert.NotNil(t, ds)
	require.NotNil(t, ds.List)
	assert.Equal(t, tui.SplitPreviewAuto, ds.List.SplitPreview)
	assert.Equal(t, "status", hints["severity"].Format)

	findings := []*pkglint.Finding{
		{
			Severity:   pkglint.SeverityError,
			RuleName:   "schema-violation",
			Location:   "spec.resolvers.foo",
			Message:    "missing provider",
			Suggestion: "add provider: static under resolve.with",
			Category:   "schema",
		},
	}

	narrowSnap, err := kvx.Snapshot(findings,
		kvx.WithNoColor(true),
		kvx.WithDimensions(80, 24),
		kvx.WithDisplaySchemaJSON(findingsSchemaJSON),
	)
	require.NoError(t, err)
	assert.Contains(t, narrowSnap, "schema-violation")
	assert.NotContains(t, narrowSnap, "add provider: static")

	wideSnap, err := kvx.Snapshot(findings,
		kvx.WithNoColor(true),
		kvx.WithDimensions(120, 24),
		kvx.WithDisplaySchemaJSON(findingsSchemaJSON),
	)
	require.NoError(t, err)
	assert.Contains(t, wideSnap, "schema-violation")
	assert.Contains(t, wideSnap, "add provider: static")

	// Table rendering at 120 cols shows full rule names and locations without
	// premature truncation while 80 cols stays cleanly bounded with zero overflow.
	longFindings := []*pkglint.Finding{
		{
			Severity: pkglint.SeverityWarning,
			RuleName: "missing-description",
			Location: "spec.resolvers.target_env",
			Message:  "Resolver is missing a description field",
		},
		{
			Severity: pkglint.SeverityWarning,
			RuleName: "missing-fallback-source",
			Location: "spec.resolvers.api_endpoint",
			Message:  "Consider adding a static fallback source",
		},
	}
	rows := projectFindings(longFindings)
	colOrder := []string{"severity", "ruleName", "location", "message"}
	wideTable, err := kvx.RenderTable(rows, tui.TableOptions{
		Width:       120,
		Bordered:    true,
		NoColor:     true,
		ColumnOrder: colOrder,
		ColumnHints: findingsColumnHints(),
	})
	require.NoError(t, err)
	assert.Contains(t, wideTable, "missing-description")
	assert.Contains(t, wideTable, "missing-fallback-source")
	assert.Contains(t, wideTable, "spec.resolvers.target_env")
	assert.Contains(t, wideTable, "spec.resolvers.api_endpoint")

	narrowTable, err := kvx.RenderTable(rows, tui.TableOptions{
		Width:       80,
		Bordered:    true,
		NoColor:     true,
		ColumnOrder: colOrder,
		ColumnHints: findingsColumnHints(),
	})
	require.NoError(t, err)
	for ln := range strings.SplitSeq(strings.TrimRight(narrowTable, "\n"), "\n") {
		assert.LessOrEqual(t, lipgloss.Width(ln), 80, "80-col findings table line overflows: %q", ln)
	}

	// Batch findings table also displays full rule names at 120 cols and stays bounded at 80 cols.
	batchFindings := []*pkglint.Finding{
		{
			SourceFile: "solutions/app.yaml",
			Severity:   pkglint.SeverityWarning,
			RuleName:   "missing-fallback-source",
			Location:   "spec.resolvers.api_endpoint",
			Message:    "Consider adding a static fallback source",
		},
	}
	batchRows := projectBatchFindings(batchFindings)
	batchOrder := []string{"sourceFile", "severity", "ruleName", "location", "message"}
	wideBatch, err := kvx.RenderTable(batchRows, tui.TableOptions{
		Width:       120,
		Bordered:    true,
		NoColor:     true,
		ColumnOrder: batchOrder,
		ColumnHints: batchFindingsColumnHints(),
	})
	require.NoError(t, err)
	assert.Contains(t, wideBatch, "missing-fallback-source")
	assert.Contains(t, wideBatch, "solutions/app.yaml")

	narrowBatch, err := kvx.RenderTable(batchRows, tui.TableOptions{
		Width:       80,
		Bordered:    true,
		NoColor:     true,
		ColumnOrder: batchOrder,
		ColumnHints: batchFindingsColumnHints(),
	})
	require.NoError(t, err)
	for ln := range strings.SplitSeq(strings.TrimRight(narrowBatch, "\n"), "\n") {
		assert.LessOrEqual(t, lipgloss.Width(ln), 80, "80-col batch findings table line overflows: %q", ln)
	}
}

func TestResult_HumanCleanAndFindings(t *testing.T) {
	t.Parallel()

	t.Run("clean with file path", func(t *testing.T) {
		t.Parallel()
		ioStreams, out, errOut := terminal.NewTestIOStreams()
		params := settings.NewCliParams()
		params.NoColor = true
		ctx := writer.WithWriter(context.Background(), writer.New(ioStreams, params))

		err := Result(ctx, &pkglint.Result{File: "actions.yaml"}, "scafctl validate", ioStreams, flags.KvxOutputFlags{}, true)
		require.NoError(t, err)
		assert.Contains(t, out.String(), "Solution is valid (actions.yaml).")
		assert.Empty(t, errOut.String())
	})

	t.Run("clean stdin omits dash", func(t *testing.T) {
		t.Parallel()
		ioStreams, out, _ := terminal.NewTestIOStreams()
		params := settings.NewCliParams()
		params.NoColor = true
		ctx := writer.WithWriter(context.Background(), writer.New(ioStreams, params))

		err := Result(ctx, &pkglint.Result{File: "-"}, "scafctl validate", ioStreams, flags.KvxOutputFlags{}, true)
		require.NoError(t, err)
		assert.Contains(t, out.String(), "Solution is valid.")
	})

	t.Run("quiet emits nothing", func(t *testing.T) {
		t.Parallel()
		ioStreams, out, errOut := terminal.NewTestIOStreams()
		ctx := writer.WithWriter(context.Background(), writer.New(ioStreams, settings.NewCliParams()))

		withFindings := &pkglint.Result{Findings: []*pkglint.Finding{{
			Severity: pkglint.SeverityError,
			RuleName: "schema-violation",
			Location: "spec",
			Message:  "invalid",
		}}}
		require.NoError(t, Result(ctx, withFindings, "scafctl validate", ioStreams, flags.KvxOutputFlags{Output: "quiet"}, true))
		assert.Empty(t, out.String())
		assert.Empty(t, errOut.String())
	})

	t.Run("structured JSON and table with findings", func(t *testing.T) {
		t.Parallel()
		withFindings := &pkglint.Result{
			File:       "sol.yaml",
			ErrorCount: 1,
			Findings: []*pkglint.Finding{{
				Severity: pkglint.SeverityError,
				RuleName: "schema-violation",
				Location: "spec",
				Message:  "invalid",
			}},
		}

		ioJSON, outJSON, _ := terminal.NewTestIOStreams()
		ctxJSON := writer.WithWriter(context.Background(), writer.New(ioJSON, settings.NewCliParams()))
		require.NoError(t, Result(ctxJSON, withFindings, "scafctl validate", ioJSON, flags.KvxOutputFlags{Output: "json"}, true))
		assert.Contains(t, outJSON.String(), `"ruleName": "schema-violation"`)

		ioTbl, outTbl, _ := terminal.NewTestIOStreams()
		ctxTbl := writer.WithWriter(context.Background(), writer.New(ioTbl, settings.NewCliParams()))
		require.NoError(t, Result(ctxTbl, withFindings, "scafctl validate", ioTbl, flags.KvxOutputFlags{Output: "table"}, true))
		assert.Contains(t, outTbl.String(), "schema-violation")

		require.NoError(t, Result(ctxTbl, nil, "scafctl validate", ioTbl, flags.KvxOutputFlags{}, true))
	})
}

func TestBatchResult_HumanCleanAndSummary(t *testing.T) {
	t.Parallel()

	t.Run("clean batch", func(t *testing.T) {
		t.Parallel()
		ioStreams, out, errOut := terminal.NewTestIOStreams()
		params := settings.NewCliParams()
		params.NoColor = true
		ctx := writer.WithWriter(context.Background(), writer.New(ioStreams, params))

		batch := &pkglint.BatchResult{TotalFiles: 3, CleanFiles: 3}
		require.NoError(t, BatchResult(ctx, batch, "scafctl validate", ioStreams, flags.KvxOutputFlags{}, true))
		assert.Contains(t, out.String(), "All 3 solution file(s) are valid.")
		assert.Empty(t, errOut.String())
	})

	t.Run("batch with findings prints summary on stderr", func(t *testing.T) {
		t.Parallel()
		ioStreams, out, errOut := terminal.NewTestIOStreams()
		params := settings.NewCliParams()
		params.NoColor = true
		ctx := writer.WithWriter(context.Background(), writer.New(ioStreams, params))

		batch := &pkglint.BatchResult{
			TotalFiles:      2,
			CleanFiles:      1,
			FilesWithErrors: 1,
			ErrorCount:      1,
			Findings: []*pkglint.Finding{{
				SourceFile: "bad.yaml",
				Severity:   pkglint.SeverityError,
				RuleName:   "schema-violation",
				Location:   "spec",
				Message:    "unknown field",
			}},
		}
		require.NoError(t, BatchResult(ctx, batch, "scafctl validate", ioStreams, flags.KvxOutputFlags{Output: "table"}, true))
		assert.Contains(t, out.String(), "schema-violation")
		assert.Contains(t, errOut.String(), "Validated 2 file(s): 1 valid, 1 with errors")

		ioJSON, outJSON, _ := terminal.NewTestIOStreams()
		ctxJSON := writer.WithWriter(context.Background(), writer.New(ioJSON, params))
		require.NoError(t, BatchResult(ctxJSON, batch, "scafctl validate", ioJSON, flags.KvxOutputFlags{Output: "json"}, true))
		assert.Contains(t, outJSON.String(), `"totalFiles": 2`)

		require.NoError(t, BatchResult(ctxJSON, nil, "scafctl validate", ioJSON, flags.KvxOutputFlags{}, true))

		// Unsupported format 'test' returns an error instead of falling into human clean output.
		errTestSingle := Result(ctxJSON, &pkglint.Result{File: "a.yaml"}, "scafctl validate", ioJSON, flags.KvxOutputFlags{Output: "test"}, true)
		require.Error(t, errTestSingle)
		errTestBatch := BatchResult(ctxJSON, &pkglint.BatchResult{TotalFiles: 1, CleanFiles: 1}, "scafctl validate", ioJSON, flags.KvxOutputFlags{Output: "test"}, true)
		require.Error(t, errTestBatch)

		// Tree, where, and non-TTY interactive route through kvx rather than human clean prose.
		ioTree, outTree, _ := terminal.NewTestIOStreams()
		ctxTree := writer.WithWriter(context.Background(), writer.New(ioTree, params))
		require.NoError(t, Result(ctxTree, &pkglint.Result{File: "a.yaml"}, "scafctl validate", ioTree, flags.KvxOutputFlags{Output: "tree", FormatExplicit: true}, true))
		assert.NotContains(t, outTree.String(), "Solution is valid")
		assert.Contains(t, outTree.String(), "a.yaml")

		ioWhere, outWhere, _ := terminal.NewTestIOStreams()
		ctxWhere := writer.WithWriter(context.Background(), writer.New(ioWhere, params))
		require.NoError(t, Result(ctxWhere, &pkglint.Result{
			File: "a.yaml",
			Findings: []*pkglint.Finding{
				{Severity: pkglint.SeverityWarning, RuleName: "warn-rule", Location: "spec", Message: "minor"},
				{Severity: pkglint.SeverityError, RuleName: "err-rule", Location: "spec", Message: "major"},
			},
		}, "scafctl validate", ioWhere, flags.KvxOutputFlags{Where: `_.severity == "error"`}, true))
		assert.Contains(t, outWhere.String(), "err-rule")
		assert.NotContains(t, outWhere.String(), "warn-rule")

		errInteractive := Result(ctxTree, &pkglint.Result{File: "a.yaml"}, "scafctl validate", ioTree, flags.KvxOutputFlags{Interactive: true}, true)
		require.Error(t, errInteractive)
		assert.Contains(t, errInteractive.Error(), "interactive mode requires a terminal")
	})
}

func BenchmarkRenderResult(b *testing.B) {
	ioStreams, out, errOut := terminal.NewTestIOStreams()
	ctx := writer.WithWriter(context.Background(), writer.New(ioStreams, settings.NewCliParams()))
	res := &pkglint.Result{
		File:       "solution.yaml",
		ErrorCount: 1,
		Findings: []*pkglint.Finding{{
			Severity: pkglint.SeverityError,
			RuleName: "schema-violation",
			Location: "spec",
			Message:  "invalid",
		}},
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		out.Reset()
		errOut.Reset()
		_ = Result(ctx, res, "scafctl validate", ioStreams, flags.KvxOutputFlags{Output: "json"}, true)
	}
}

func BenchmarkRenderBatchResult(b *testing.B) {
	ioStreams, out, errOut := terminal.NewTestIOStreams()
	ctx := writer.WithWriter(context.Background(), writer.New(ioStreams, settings.NewCliParams()))
	batch := &pkglint.BatchResult{
		TotalFiles:      2,
		CleanFiles:      1,
		FilesWithErrors: 1,
		ErrorCount:      1,
		Findings: []*pkglint.Finding{{
			SourceFile: "bad.yaml",
			Severity:   pkglint.SeverityError,
			RuleName:   "schema-violation",
			Location:   "spec",
			Message:    "invalid",
		}},
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		out.Reset()
		errOut.Reset()
		_ = BatchResult(ctx, batch, "scafctl validate", ioStreams, flags.KvxOutputFlags{Output: "json"}, true)
	}
}
