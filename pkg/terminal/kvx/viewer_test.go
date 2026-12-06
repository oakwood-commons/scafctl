// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package kvx

import (
	"bytes"
	"context"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Note: Snapshot tests are not parallelized because kvx's DefaultMenuConfig
// uses a package-level map that is not safe for concurrent access.

func TestSnapshot_SimpleMap(t *testing.T) {
	data := map[string]any{
		"name":    "test-solution",
		"version": "1.0.0",
		"enabled": true,
	}

	result, err := Snapshot(data, WithNoColor(true), WithDimensions(80, 24))
	require.NoError(t, err)
	assert.NotEmpty(t, result)
	assert.Contains(t, result, "name")
	assert.Contains(t, result, "test-solution")
}

func TestSnapshot_SliceOfMaps(t *testing.T) {
	data := []map[string]any{
		{"name": "alpha", "status": "ok"},
		{"name": "beta", "status": "failed"},
	}

	result, err := Snapshot(data, WithNoColor(true), WithDimensions(80, 24))
	require.NoError(t, err)
	assert.NotEmpty(t, result)
	assert.Contains(t, result, "alpha")
	assert.Contains(t, result, "beta")
}

func TestSnapshot_WithExpression(t *testing.T) {
	data := map[string]any{
		"items": []map[string]any{
			{"name": "a"},
			{"name": "b"},
		},
		"count": 2,
	}

	result, err := Snapshot(data,
		WithNoColor(true),
		WithDimensions(80, 24),
		WithExpression("_.items"),
	)
	require.NoError(t, err)
	assert.NotEmpty(t, result)
	assert.Contains(t, result, "a")
	assert.Contains(t, result, "b")
}

func TestSnapshot_InvalidExpression(t *testing.T) {
	data := map[string]any{"key": "value"}

	_, err := Snapshot(data,
		WithNoColor(true),
		WithExpression("_.nonexistent.deep.path"),
	)
	assert.Error(t, err)
}

func TestSnapshot_AppName(t *testing.T) {
	data := map[string]any{"key": "value"}

	result, err := Snapshot(data,
		WithNoColor(true),
		WithDimensions(80, 24),
		WithAppName("mycli"),
	)
	require.NoError(t, err)
	assert.Contains(t, result, "mycli")
}

func TestOutputOptions_Snapshot(t *testing.T) {
	data := map[string]any{
		"name":   "test",
		"status": "ok",
	}

	opts := &OutputOptions{
		NoColor: true,
		AppName: "scafctl",
	}

	result, err := opts.Snapshot(data)
	require.NoError(t, err)
	assert.NotEmpty(t, result)
	assert.Contains(t, result, "test")
	assert.Contains(t, result, "ok")
}

func TestOutputOptions_Snapshot_AllOptions(t *testing.T) {
	data := []map[string]any{
		{"name": "alpha", "enabled": true},
		{"name": "beta", "enabled": false},
	}

	opts := &OutputOptions{
		Ctx:         context.Background(),
		NoColor:     true,
		AppName:     "mycli inspect",
		HelpTitle:   "Test Help",
		HelpLines:   []string{"Line 1", "Line 2"},
		Theme:       "dark",
		Expression:  "",
		Where:       "_.enabled",
		ColumnOrder: []string{"name", "enabled"},
		ColumnHints: map[string]tui.ColumnHint{
			"name": {MaxWidth: 20, Priority: 10},
		},
	}

	result, err := opts.Snapshot(data)
	require.NoError(t, err)
	assert.Contains(t, result, "mycli inspect")
	assert.Contains(t, result, "alpha")
	// "beta" should be filtered out by Where filter (enabled == false)
	assert.NotContains(t, result, "beta")
}

func TestSnapshot_InvalidDisplaySchema(t *testing.T) {
	data := map[string]any{"key": "value"}

	_, err := Snapshot(data,
		WithNoColor(true),
		WithDisplaySchemaJSON([]byte(`{"x-kvx-detail": {"sections": [{"fields": ["key"], "layout": "invalid"}]}}`)),
	)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "display schema")
}

func TestSnapshot_WithWhereFilter(t *testing.T) {
	data := []map[string]any{
		{"name": "keep", "active": true},
		{"name": "drop", "active": false},
	}

	result, err := Snapshot(data,
		WithNoColor(true),
		WithDimensions(80, 24),
		WithWhere("_.active"),
	)
	require.NoError(t, err)
	assert.Contains(t, result, "keep")
	assert.NotContains(t, result, "drop")
}

func TestSnapshot_WithThemeAndHelp(t *testing.T) {
	data := map[string]any{"key": "value"}

	result, err := Snapshot(data,
		WithNoColor(true),
		WithDimensions(80, 24),
		WithTheme("dark"),
		WithHelp("My Help", []string{"Line 1"}),
	)
	require.NoError(t, err)
	assert.NotEmpty(t, result)
}

func TestBuildTUIConfig_ValidDisplaySchema(t *testing.T) {
	schema := []byte(`{
		"type": "object",
		"properties": {
			"name": {"type": "string", "title": "Name"}
		},
		"x-kvx-icon": "name",
		"x-kvx-detail": {
			"sections": [
				{"title": "Info", "fields": ["name"], "layout": "inline"}
			]
		}
	}`)

	options := DefaultViewerOptions()
	options.DisplaySchemaJSON = schema

	cfg, err := buildTUIConfig(options)
	require.NoError(t, err)
	assert.NotNil(t, cfg.DisplaySchema)
}

func TestBuildTUIConfig_InvalidDisplaySchema(t *testing.T) {
	schema := []byte(`{"x-kvx-detail": {"sections": [{"fields": ["key"], "layout": "invalid"}]}}`)

	options := DefaultViewerOptions()
	options.DisplaySchemaJSON = schema

	_, err := buildTUIConfig(options)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "display schema")
}

func TestBuildTUIConfig_MergesColumnHints(t *testing.T) {
	schema := []byte(`{
		"type": "object",
		"properties": {
			"name": {"type": "string", "title": "Display Name", "maxLength": 50}
		}
	}`)

	options := DefaultViewerOptions()
	options.DisplaySchemaJSON = schema
	options.ColumnHints = map[string]tui.ColumnHint{
		"name": {MaxWidth: 30, Priority: 5},
	}

	_, err := buildTUIConfig(options)
	require.NoError(t, err)
	// Programmatic hints should take precedence
	assert.Equal(t, 30, options.ColumnHints["name"].MaxWidth)
}

func BenchmarkSnapshot(b *testing.B) {
	data := make([]map[string]any, 20)
	for i := range data {
		data[i] = map[string]any{
			"name":    "item",
			"index":   i,
			"enabled": i%2 == 0,
		}
	}

	b.ResetTimer()
	for b.Loop() {
		_, _ = Snapshot(data, WithNoColor(true), WithDimensions(120, 40))
	}
}

func TestApplyWhereFilter_Empty(t *testing.T) {
	data := []map[string]any{{"name": "a"}}
	result, err := applyWhereFilter("", data)
	require.NoError(t, err)
	assert.Equal(t, data, result)
}

func TestWithColumnarMode(t *testing.T) {
	opts := DefaultViewerOptions()
	WithColumnarMode(tui.ColumnarModeAlways)(opts)
	assert.Equal(t, tui.ColumnarModeAlways, opts.ColumnarMode)
}

func TestApplyWhereFilter_Filters(t *testing.T) {
	data := []map[string]any{
		{"name": "keep", "ok": true},
		{"name": "drop", "ok": false},
	}
	result, err := applyWhereFilter("_.ok", data)
	require.NoError(t, err)
	filtered, ok := result.([]any)
	require.True(t, ok)
	require.Len(t, filtered, 1)
}

func TestApplyWhereFilter_InvalidExpr(t *testing.T) {
	data := []map[string]any{{"name": "a"}}
	_, err := applyWhereFilter("invalid((", data)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "where filter failed")
}

// TestApplyWhereFilter_NoOpOnNonList pins the object/scalar/byte-slice/nil
// behavior: Engine.FilterWhere reports core.ErrNotList on non-list data, and
// applyWhereFilter returns the original input unchanged so single-object
// commands (config schema, config view, auth token, ...) do not error on -w.
func TestApplyWhereFilter_NoOpOnNonList(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		data any
	}{
		{"map", map[string]any{"name": "solo", "ok": true}},
		{"typed struct", struct{ Name string }{Name: "solo"}},
		{"byte slice", []byte("binary-payload")},
		{"string", "solo"},
		{"int", 42},
		{"bool", true},
		{"nil", nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := applyWhereFilter("_.ok", tt.data)
			require.NoError(t, err,
				"non-list input must not surface kvx's list-required error")
			assert.Equal(t, tt.data, got,
				"non-list input must be returned unchanged")
		})
	}
}

func TestResolveDisplaySchema_Valid(t *testing.T) {
	schema := []byte(`{
		"type": "array",
		"x-kvx-list": {
			"titleField": "handler",
			"badgeFields": ["status"],
			"secondaryFields": ["profile"]
		},
		"x-kvx-detail": {
			"hiddenFields": ["clientId", "tenantId"]
		},
		"items": {
			"type": "object",
			"properties": {
				"handler": {"type": "string"},
				"status": {"type": "string"},
				"profile": {"type": "string"}
			}
		}
	}`)

	ds := resolveDisplaySchema(schema)
	require.NotNil(t, ds)
	require.NotNil(t, ds.List)
	assert.Equal(t, "handler", ds.List.TitleField)

	order, hidden := tui.DeriveTableOptionsFromSchema(ds)
	assert.Equal(t, []string{"handler", "status", "profile"}, order)
	assert.Equal(t, []string{"clientId", "tenantId"}, hidden)
}

func TestResolveDisplaySchema_Empty(t *testing.T) {
	assert.Nil(t, resolveDisplaySchema(nil))
	assert.Nil(t, resolveDisplaySchema([]byte{}))
}

func TestResolveDisplaySchema_Invalid(t *testing.T) {
	assert.Nil(t, resolveDisplaySchema([]byte("not json")))
}

func TestResolveDisplaySchema_NoExtensions(t *testing.T) {
	schema := []byte(`{"type": "array", "items": {"type": "object"}}`)
	assert.Nil(t, resolveDisplaySchema(schema))
}

func TestRenderTable_ColumnarModeAlways_ForcesColumnar(t *testing.T) {
	// Regression test for #440: auth status maps are normalized to have identical
	// key sets (homogeneous) so kvx can render them as multi-column tables.
	// ColumnarModeAlways is used as belt-and-suspenders; in kvx v0.12 it still
	// requires ExtractColumnarData to succeed (homogeneous keys), but it bypasses
	// the type-assertion gate so future kvx versions can relax that constraint.
	data := []map[string]any{
		{"handler": "entra", "status": "authenticated", "expiresIn": "2h"},
		{"handler": "github", "status": "authenticated", "expiresIn": ""},
	}

	out := &bytes.Buffer{}

	err := View(data, WithIO(nil, out), WithNoColor(true), WithColumnarMode("always"), WithColumnOrder([]string{"handler", "status", "expiresIn"}), WithDimensions(100, 24))
	assert.NoError(t, err)

	output := out.String()
	// Should contain column headers, not KEY/VALUE fallback
	assert.Contains(t, output, "handler")
	assert.Contains(t, output, "status")
	assert.NotContains(t, output, "[0]")
	assert.NotContains(t, output, "[1]")
}

func TestRenderTable_ColumnarModeAlways_TypedSlice(t *testing.T) {
	// Regression: RenderTable must normalize after LoadObject so
	// []map[string]any input (not []any) is handled correctly.
	data := []map[string]any{
		{"handler": "entra", "status": "authenticated"},
		{"handler": "github", "expiresIn": "1h"},
	}

	out, err := RenderTable(data, tui.TableOptions{
		ColumnarMode: tui.ColumnarModeAlways,
		NoColor:      true,
		Width:        100,
	})
	require.NoError(t, err)

	assert.Contains(t, out, "handler")
	assert.Contains(t, out, "status")
	assert.Contains(t, out, "expiresIn")
}

func TestScalarSlice_PlainTextGuardrail(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		data       any
		format     OutputFormat
		expression string
		want       string
	}{
		{
			name:   "typed string slice auto format",
			data:   []string{"alpha", "beta", "gamma"},
			format: OutputFormatAuto,
			want:   "alpha\nbeta\ngamma\n",
		},
		{
			name:   "typed int slice auto format",
			data:   []int{10, 20, 30},
			format: OutputFormatAuto,
			want:   "10\n20\n30\n",
		},
		{
			name:   "typed string slice text format",
			data:   []string{"one", "two"},
			format: OutputFormatText,
			want:   "one\ntwo\n",
		},
		{
			name:       "expression returning typed string slice in text format",
			data:       map[string]any{"tags": []string{"x", "y", "z"}},
			format:     OutputFormatText,
			expression: "_.tags",
			want:       "x\ny\nz\n",
		},
		{
			name:       "expression returning scalar list in auto format",
			data:       map[string]any{"items": []any{map[string]any{"name": "first"}, map[string]any{"name": "second"}}},
			format:     OutputFormatAuto,
			expression: "_.items.map(x, x.name)",
			want:       "first\nsecond\n",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			out := &bytes.Buffer{}
			opts := NewOutputOptions(&terminal.IOStreams{Out: out})
			opts.Format = tt.format
			opts.Expression = tt.expression

			require.NoError(t, opts.Write(tt.data))
			assert.Equal(t, tt.want, out.String())
		})
	}
}

func TestView_TypedScalarSlice_PlainText(t *testing.T) {
	t.Parallel()

	out := &bytes.Buffer{}
	err := View(
		map[string]any{"tags": []string{"foo", "bar"}},
		WithIO(nil, out),
		WithExpression("_.tags"),
	)
	require.NoError(t, err)
	assert.Equal(t, "foo\nbar\n", out.String())
}

func TestScalarSliceElements_ExcludesBytesEmptyAndStructs(t *testing.T) {
	t.Parallel()

	_, ok := scalarSliceElements([]byte("binary"))
	assert.False(t, ok, "[]byte must not be treated as a scalar slice")

	_, ok = scalarSliceElements([]string{})
	assert.False(t, ok, "empty slice must not take non-empty scalar slice fast path")

	_, ok = scalarSliceElements([]map[string]any{{"a": 1}})
	assert.False(t, ok, "object slice must not be treated as a scalar slice")

	elems, ok := scalarSliceElements([2]int{7, 8})
	require.True(t, ok)
	assert.Equal(t, []any{7, 8}, elems)

	first, second := 42, 99
	ptrElems, ok := scalarSliceElements([]*int{&first, &second, nil})
	require.True(t, ok)
	assert.Equal(t, []any{42, 99, nil}, ptrElems)

	out := &bytes.Buffer{}
	opts := NewOutputOptions(&terminal.IOStreams{Out: out})
	opts.Format = OutputFormatAuto
	require.NoError(t, opts.Write([]*int{&first, &second}))
	assert.Equal(t, "42\n99\n", out.String())

	out.Reset()
	require.NoError(t, opts.Write(&first))
	assert.Equal(t, "42\n", out.String())
}

func TestBuildViewerOptions_ForwardsWriterAndArrayStyle(t *testing.T) {
	t.Parallel()

	errBuf := &bytes.Buffer{}
	ioStreams := &terminal.IOStreams{Out: &bytes.Buffer{}, ErrOut: errBuf}
	w := writer.New(ioStreams, settings.NewCliParams())

	opts := NewOutputOptions(ioStreams)
	WithOutputWriter(w)(opts)
	WithOutputArrayStyle("bullet")(opts)

	viewerOpts := DefaultViewerOptions()
	for _, fn := range opts.buildViewerOptions() {
		fn(viewerOpts)
	}

	assert.Same(t, w, viewerOpts.Writer)
	assert.Equal(t, "bullet", viewerOpts.ArrayStyle)

	// Verify fallback to writer.FromContext when OutputOptions.Writer is nil
	ctx := writer.WithWriter(context.Background(), w)
	optsFromCtx := NewOutputOptions(ioStreams)
	WithOutputContext(ctx)(optsFromCtx)
	viewerOptsFromCtx := DefaultViewerOptions()
	for _, fn := range optsFromCtx.buildViewerOptions() {
		fn(viewerOptsFromCtx)
	}
	assert.Same(t, w, viewerOptsFromCtx.Writer)
}

func TestBuildTUIConfig_SetsPerInstanceExpressionProvider(t *testing.T) {
	t.Parallel()

	errBuf := &bytes.Buffer{}
	ioStreams := &terminal.IOStreams{Out: &bytes.Buffer{}, ErrOut: errBuf}
	w := writer.New(ioStreams, settings.NewCliParams())

	options := DefaultViewerOptions()
	options.Writer = w

	cfg, err := buildTUIConfig(options)
	require.NoError(t, err)
	require.NotNil(t, cfg.ExpressionProvider, "per-instance ExpressionProvider must be wired on tui.Config")

	res, evalErr := cfg.ExpressionProvider.Evaluate("base64.encode(bytes(_.word))", map[string]any{"word": "hello"})
	require.NoError(t, evalErr)
	assert.Equal(t, "aGVsbG8=", res)
}

func TestView_ScalarAndScalarSlice_InteractiveAndDiagramLayouts(t *testing.T) {
	t.Parallel()

	// Interactive mode on scalar / scalar slice must check terminal and error on non-TTY
	// rather than silently writing plain text.
	errScalar := View("hello", WithIO(strings.NewReader(""), &bytes.Buffer{}), WithInteractive(true))
	require.Error(t, errScalar)
	assert.Contains(t, errScalar.Error(), "interactive mode requires a terminal")

	errSlice := View([]string{"alpha", "beta"}, WithIO(strings.NewReader(""), &bytes.Buffer{}), WithInteractive(true))
	require.Error(t, errSlice)
	assert.Contains(t, errSlice.Error(), "interactive mode requires a terminal")

	// Mermaid and tree layouts on scalar slices must render diagrams, not bare plain text.
	mermaidBuf := &bytes.Buffer{}
	mermaidOpts := NewOutputOptions(&terminal.IOStreams{Out: mermaidBuf})
	mermaidOpts.Format = OutputFormatMermaid
	require.NoError(t, mermaidOpts.Write([]string{"alpha", "beta"}))
	assert.Contains(t, mermaidBuf.String(), "graph TD")
	assert.Contains(t, mermaidBuf.String(), "alpha")

	treeBuf := &bytes.Buffer{}
	treeOpts := NewOutputOptions(&terminal.IOStreams{Out: treeBuf})
	treeOpts.Format = OutputFormatTree
	require.NoError(t, treeOpts.Write([]string{"alpha", "beta"}))
	assert.Contains(t, treeBuf.String(), "[0]: alpha")
	assert.Contains(t, treeBuf.String(), "[1]: beta")
}

func TestCountVisibleDataColumns_SkipsHiddenColumns(t *testing.T) {
	t.Parallel()

	rows := []any{
		map[string]any{
			"name":    "alpha",
			"version": "1.0.0",
			"digest":  "sha256:abc",
			"tags":    []any{"one", "two"},
		},
	}
	hints := map[string]tui.ColumnHint{
		"digest": {Hidden: true},
		"tags":   {Hidden: true},
	}

	assert.Equal(t, 2, countVisibleDataColumns(rows, hints))
	assert.False(t, hasVisibleNestedValues(rows, hints), "hidden nested columns must not trigger wide-table KV fallback")
	assert.True(t, hasVisibleNestedValues(rows, nil), "unhidden nested columns should be detected")
}

func TestSnapshot_ConcurrentRaceSafety(t *testing.T) {
	t.Parallel()

	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			data := map[string]any{"worker": idx, "status": "ok"}
			snap, err := Snapshot(data, WithNoColor(true), WithDimensions(80, 24), WithAppName("test-app"))
			require.NoError(t, err)
			assert.Contains(t, snap, "status")
		}(i)
	}
	wg.Wait()
}

func TestIsTerminal_RejectsDevNull(t *testing.T) {
	t.Parallel()

	devNull, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	require.NoError(t, err)
	defer func() { _ = devNull.Close() }()

	assert.False(t, IsTerminal(devNull), "os.DevNull is a character device but not an interactive TTY")
}

func TestViewerOptions_GroupBySummaryAndRenderBranches(t *testing.T) {
	t.Run("WithGroupBy and WithSummaryFooter populate options and TUI config", func(t *testing.T) {
		opts := DefaultViewerOptions()
		WithGroupBy("category")(opts)
		WithSummaryFooter("3 checks complete")(opts)
		assert.Equal(t, "category", opts.GroupBy)
		assert.Equal(t, "3 checks complete", opts.SummaryFooter)

		cfg, err := buildTUIConfig(opts)
		require.NoError(t, err)
		assert.Equal(t, "3 checks complete", cfg.SummaryFooter)
		require.NotNil(t, cfg.DisplaySchema)
		assert.Equal(t, "category", cfg.DisplaySchema.EffectiveGroupBy())

		// Expression must bypass root DisplaySchema, GroupBy, and SummaryFooter in TUI config.
		exprOpts := DefaultViewerOptions()
		WithGroupBy("category")(exprOpts)
		WithSummaryFooter("stale footer")(exprOpts)
		WithDisplaySchemaJSON([]byte(`{"type":"object","x-kvx-detail":{"titleField":"name"}}`))(exprOpts)
		WithExpression(`_.filter(x, x.ok)`)(exprOpts)
		exprCfg, err := buildTUIConfig(exprOpts)
		require.NoError(t, err)
		assert.Nil(t, exprCfg.DisplaySchema)
		assert.Empty(t, exprCfg.SummaryFooter)
	})

	t.Run("renderTable dispatches card and plan schemas and skips them when Expression is set", func(t *testing.T) {
		detailSchema := []byte(`{
			"type": "object",
			"x-kvx-collectionTitle": "Item Card",
			"x-kvx-detail": {
				"titleField": "name",
				"sections": [{"title": "Info", "fields": ["summary"], "layout": "paragraph"}]
			}
		}`)
		planSchema := []byte(`{
			"type": "object",
			"x-kvx-plan": {
				"actionsField": "actions",
				"idField": "name",
				"summaryField": "summary",
				"phaseField": "phase"
			}
		}`)
		arraySchema := []byte(`{
			"type": "array",
			"x-kvx-collectionTitle": "Items List",
			"x-kvx-list": {"titleField": "name"},
			"x-kvx-detail": {
				"titleField": "name",
				"sections": [{"title": "Info", "fields": ["summary"], "layout": "paragraph"}]
			}
		}`)

		var cardBuf bytes.Buffer
		cardOpts := DefaultViewerOptions()
		cardOpts.Out = &cardBuf
		cardOpts.NoColor = true
		cardOpts.Width = 80
		cardOpts.DisplaySchemaJSON = detailSchema
		cardOpts.SummaryFooter = "card footer"
		require.NoError(t, renderTable(map[string]any{"name": "demo", "summary": "Card body"}, cardOpts))
		assert.Contains(t, cardBuf.String(), "Card body")
		assert.Contains(t, cardBuf.String(), "card footer")

		var planBuf bytes.Buffer
		planOpts := DefaultViewerOptions()
		planOpts.Out = &planBuf
		planOpts.NoColor = true
		planOpts.Width = 80
		planOpts.DisplaySchemaJSON = planSchema
		planOpts.SummaryFooter = "plan footer"
		require.NoError(t, renderTable(map[string]any{
			"actions": []any{map[string]any{"name": "deploy", "phase": 1, "summary": "Deploy app"}},
		}, planOpts))
		assert.Contains(t, planBuf.String(), "Phase 1")
		assert.Contains(t, planBuf.String(), "Deploy app")
		assert.Contains(t, planBuf.String(), "plan footer")

		// Expression results must not be hijacked by root detail schema or summary footer.
		var exprBuf bytes.Buffer
		exprOpts := DefaultViewerOptions()
		exprOpts.Out = &exprBuf
		exprOpts.NoColor = true
		exprOpts.Width = 80
		exprOpts.Expression = `{"count": 2}`
		exprOpts.DisplaySchemaJSON = detailSchema
		exprOpts.SummaryFooter = "stale footer"
		require.NoError(t, renderTable(map[string]any{"count": 2}, exprOpts))
		assert.Contains(t, exprBuf.String(), "count")
		assert.NotContains(t, exprBuf.String(), "stale footer")
		assert.NotContains(t, exprBuf.String(), "Item Card")

		// Array schema with both x-kvx-list and x-kvx-detail must not hijack single-object map rendering.
		var arrBuf bytes.Buffer
		arrOpts := DefaultViewerOptions()
		arrOpts.Out = &arrBuf
		arrOpts.NoColor = true
		arrOpts.Width = 80
		arrOpts.DisplaySchemaJSON = arraySchema
		require.NoError(t, renderTable(map[string]any{"count": 3}, arrOpts))
		assert.Contains(t, arrBuf.String(), "count")
		assert.NotContains(t, arrBuf.String(), "Items List")
	})

	t.Run("renderList honors GroupBy and SummaryFooter and skips them on Expression", func(t *testing.T) {
		rows := []any{
			map[string]any{"group": "alpha", "name": "one"},
			map[string]any{"group": "beta", "name": "two"},
		}
		var listBuf bytes.Buffer
		opts := DefaultViewerOptions()
		opts.Out = &listBuf
		opts.NoColor = true
		opts.Width = 80
		opts.GroupBy = "group"
		opts.SummaryFooter = "2 items"
		require.NoError(t, renderList(rows, opts))
		assert.Contains(t, listBuf.String(), "alpha")
		assert.Contains(t, listBuf.String(), "2 items")

		var exprListBuf bytes.Buffer
		opts.Out = &exprListBuf
		opts.Expression = "_"
		require.NoError(t, renderList(rows, opts))
		assert.NotContains(t, exprListBuf.String(), "2 items")
	})
}
