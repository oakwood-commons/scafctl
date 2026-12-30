// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package kvx

import (
	"bytes"
	"context"
	"encoding/base64"
	"os"
	"strings"
	"sync"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/oakwood-commons/kvx/pkg/core"
	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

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

	cfg, err := buildTUIConfig(options)
	require.NoError(t, err)
	// Programmatic hints should take precedence and propagate onto cfg.ColumnHints.
	assert.Equal(t, 30, options.ColumnHints["name"].MaxWidth)
	assert.Equal(t, 30, cfg.ColumnHints["name"].MaxWidth)
	assert.Equal(t, 5, cfg.ColumnHints["name"].Priority)
}

func TestBuildTUIConfig_TableHiddenDoesNotHideDetailSections(t *testing.T) {
	schema := []byte(`{
		"type": "array",
		"x-kvx-list": {"titleField": "name"},
		"x-kvx-detail": {
			"titleField": "name",
			"hiddenFields": ["internalId"],
			"sections": [
				{"title": "Details", "fields": ["path", "content"], "layout": "table"}
			]
		},
		"items": {
			"type": "object",
			"properties": {
				"name": {"type": "string"},
				"path": {"type": "string"},
				"content": {"type": "string", "x-kvx-visible": false},
				"internalId": {"type": "string"}
			}
		}
	}`)

	options := DefaultViewerOptions()
	options.DisplaySchemaJSON = schema
	options.ColumnHints = map[string]tui.ColumnHint{
		"name":       {DisplayName: "Name", Priority: 20},
		"path":       {Hidden: true},
		"content":    {Hidden: true},
		"internalId": {Hidden: true},
	}

	cfg, err := buildTUIConfig(options)
	require.NoError(t, err)
	// Table hints remain hidden on options.ColumnHints, while detail-referenced
	// fields are unhidden on cfg.ColumnHints and cfg.DisplaySchema.ColumnHints.
	assert.True(t, options.ColumnHints["path"].Hidden)
	assert.False(t, cfg.ColumnHints["path"].Hidden)
	assert.False(t, cfg.ColumnHints["content"].Hidden)
	assert.False(t, cfg.DisplaySchema.ColumnHints["content"].Hidden)
	assert.True(t, cfg.ColumnHints["internalId"].Hidden, "explicit x-kvx-detail.hiddenFields must remain hidden")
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
	// FormatAuto humanizes column headers to Title Case; should not fall back to KEY/VALUE.
	assert.Contains(t, output, "Handler")
	assert.Contains(t, output, "Status")
	assert.Contains(t, output, "Expires In")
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
	require.ErrorIs(t, errScalar, ErrNonInteractive)
	assert.Contains(t, errScalar.Error(), "interactive mode requires a terminal")

	errSlice := View([]string{"alpha", "beta"}, WithIO(strings.NewReader(""), &bytes.Buffer{}), WithInteractive(true))
	require.Error(t, errSlice)
	require.ErrorIs(t, errSlice, ErrNonInteractive)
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

	// Graph format renders phased DAGs even when piped (non-TTY).
	graphBuf := &bytes.Buffer{}
	graphOpts := NewOutputOptions(&terminal.IOStreams{Out: graphBuf})
	graphOpts.Format = OutputFormatGraph
	graphOpts.NoColor = true
	graphData := map[string]any{
		"nodes": []any{
			map[string]any{"id": "init", "status": "succeeded"},
			map[string]any{"id": "deploy", "status": "pending", "dependsOn": []any{"init"}},
		},
	}
	require.NoError(t, graphOpts.Write(graphData))
	assert.Contains(t, graphBuf.String(), "Phase 1")
	assert.Contains(t, graphBuf.String(), "Phase 2")
	assert.Contains(t, graphBuf.String(), "init")
	assert.Contains(t, graphBuf.String(), "deploy")

	// RenderGraph and RenderCard helpers load structs/maps cleanly.
	directGraph, err := RenderGraph(graphData, tui.GraphOptions{Width: 96, NoColor: true})
	require.NoError(t, err)
	assert.Contains(t, directGraph, "Phase 1")

	cardSchema := []byte(`{
		"type": "object",
		"x-kvx-detail": {
			"titleField": "title",
			"sections": [{"title": "Summary", "layout": "inline", "fields": ["status"]}]
		}
	}`)
	_, ds, err := tui.ParseSchemaWithDisplay(cardSchema)
	require.NoError(t, err)
	cardOut, err := RenderCard(map[string]any{"title": "Demo", "status": "succeeded"}, tui.TableOptions{
		Width:   80,
		NoColor: true,
		Schema:  ds,
	})
	require.NoError(t, err)
	assert.Contains(t, cardOut, "Demo")
	assert.Contains(t, cardOut, "succeeded")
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
		renderTable(map[string]any{"name": "demo", "summary": "Card body"}, cardOpts)
		assert.Contains(t, cardBuf.String(), "Card body")
		assert.Contains(t, cardBuf.String(), "card footer")

		var planBuf bytes.Buffer
		planOpts := DefaultViewerOptions()
		planOpts.Out = &planBuf
		planOpts.NoColor = true
		planOpts.Width = 80
		planOpts.DisplaySchemaJSON = planSchema
		planOpts.SummaryFooter = "plan footer"
		renderTable(map[string]any{
			"actions": []any{map[string]any{"name": "deploy", "phase": 1, "summary": "Deploy app"}},
		}, planOpts)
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
		renderTable(map[string]any{"count": 2}, exprOpts)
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
		renderTable(map[string]any{"count": 3}, arrOpts)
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
		renderList(rows, opts)
		assert.Contains(t, listBuf.String(), "alpha")
		assert.Contains(t, listBuf.String(), "2 items")

		var exprListBuf bytes.Buffer
		opts.Out = &exprListBuf
		opts.Expression = "_"
		renderList(rows, opts)
		assert.NotContains(t, exprListBuf.String(), "2 items")
	})

	t.Run("buildTUIConfigLocked clones caller DisplaySchema hints and card layout keeps detail fields visible", func(t *testing.T) {
		_, callerDS, err := tui.ParseSchemaWithDisplay([]byte(`{
			"type": "object",
			"properties": {
				"name": { "type": "string", "title": "Name" },
				"secretPath": { "type": "string", "title": "Path", "x-kvx-visible": false }
			},
			"x-kvx-detail": {
				"titleField": "name",
				"sections": [
					{ "title": "Binary", "fields": ["secretPath"], "layout": "table" }
				]
			}
		}`))
		require.NoError(t, err)
		require.NotNil(t, callerDS)
		require.True(t, callerDS.ColumnHints["secretPath"].Hidden)

		opts := DefaultViewerOptions()
		WithDisplaySchema(callerDS)(opts)
		cfg, err := buildTUIConfig(opts)
		require.NoError(t, err)
		assert.True(t, callerDS.ColumnHints["secretPath"].Hidden, "caller DisplaySchema.ColumnHints must not be mutated")
		require.NotNil(t, cfg.DisplaySchema)
		assert.False(t, cfg.DisplaySchema.ColumnHints["secretPath"].Hidden, "TUI config must unhide detail section fields")

		var cardBuf bytes.Buffer
		err = View(
			map[string]any{"name": "entra", "secretPath": "/cache/plugins/entra"},
			WithIO(strings.NewReader(""), &cardBuf),
			WithNoColor(true),
			WithDimensions(80, 24),
			WithLayout("card"),
			WithDisplaySchema(callerDS),
			WithColumnHints(map[string]tui.ColumnHint{
				"secretPath": {DisplayName: "Path", Hidden: true},
			}),
		)
		require.NoError(t, err)
		assert.Contains(t, cardBuf.String(), "/cache/plugins/entra")
		assert.True(t, callerDS.ColumnHints["secretPath"].Hidden)
	})
}

func TestRenderCard_NoColorAndFallback(t *testing.T) {
	t.Parallel()

	schemaJSON := []byte(`{
		"type": "object",
		"x-kvx-detail": {
			"titleField": "name",
			"sections": [
				{"title": "", "fields": ["origin"], "layout": "inline"},
				{"title": "Examples", "fields": ["exampleCode"], "layout": "code"}
			]
		},
		"properties": {
			"name": {"type": "string"},
			"origin": {"type": "string"},
			"exampleCode": {"type": "array", "items": {"type": "string"}}
		}
	}`)
	_, ds, err := tui.ParseSchemaWithDisplay(schemaJSON)
	require.NoError(t, err)
	require.NotNil(t, ds)

	card, err := RenderCard(map[string]any{
		"name":        "map.merge",
		"origin":      "custom",
		"exampleCode": []string{"# Merge two maps\nmap.merge(a, b)"},
	}, tui.TableOptions{
		Schema:  ds,
		Width:   80,
		NoColor: true,
	})
	require.NoError(t, err)
	assert.Contains(t, card, "map.merge")
	assert.Contains(t, card, "custom")
	assert.Contains(t, card, "Examples")
	assert.Contains(t, card, "# Merge two maps")
	assert.Contains(t, card, "map.merge(a, b)")
	assert.NotContains(t, card, "\x1b[", "NoColor card must emit zero ANSI escape sequences")

	// Fallback when schema is nil renders table output without error.
	fallback, err := RenderCard(map[string]any{"k": "v"}, tui.TableOptions{NoColor: true})
	require.NoError(t, err)
	assert.Contains(t, fallback, "v")

	// Unloadable data propagates LoadObject error.
	_, err = RenderCard(make(chan int), tui.TableOptions{Schema: ds})
	require.Error(t, err)
}

func TestWithAutoDecode_ConfigAndLazyJWTSnapshot(t *testing.T) {
	// Not parallel: tui.RenderSnapshot reads/writes package-level kvx theme state.
	opts := NewOutputOptions(&terminal.IOStreams{Out: &bytes.Buffer{}})
	WithOutputAutoDecode(AutoDecodeLazy)(opts)
	assert.Equal(t, AutoDecodeLazy, opts.AutoDecode)

	viewerOpts := DefaultViewerOptions()
	for _, fn := range opts.buildViewerOptions() {
		fn(viewerOpts)
	}
	assert.Equal(t, AutoDecodeLazy, viewerOpts.AutoDecode)

	cfg, err := buildTUIConfig(viewerOpts)
	require.NoError(t, err)
	assert.Equal(t, AutoDecodeLazy, cfg.AutoDecode)

	// Construct a synthetic unsigned JWT at runtime rather than embedding a literal JWT string.
	jwtHeader := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none","typ":"JWT"}`))
	jwtPayload := base64.RawURLEncoding.EncodeToString([]byte(`{"sub":"demo-user","role":"reader"}`))
	sampleJWT := jwtHeader + "." + jwtPayload + ".sig"
	data := map[string]any{
		"accessToken": sampleJWT,
		"embedded":    `{"env":"staging","replicas":3}`,
	}
	root, err := core.LoadObject(data)
	require.NoError(t, err)

	tuiLifecycleMu.Lock()
	defer tuiLifecycleMu.Unlock()

	cfg.Width = 100
	cfg.Height = 24
	cfg.NoColor = true
	cfg.HideFooter = true
	cfg.StartKeys = []string{"<Right>", "<Enter>"}
	snapJWT := tui.RenderSnapshot(root, cfg)
	assert.Contains(t, snapJWT, "header")
	assert.Contains(t, snapJWT, "payload")

	// Navigate to second row ("embedded") and trigger lazy decode of embedded JSON string.
	cfg.StartKeys = []string{"j", "<Right>"}
	snapJSON := tui.RenderSnapshot(root, cfg)
	assert.Contains(t, snapJSON, "staging")
}

func TestResolveColumnHints_PreservesSemanticFormat(t *testing.T) {
	t.Parallel()

	schemaJSON := []byte(`{
		"type": "array",
		"items": {
			"type": "object",
			"properties": {
				"status": {"type": "string", "x-kvx-format": "status"},
				"size":   {"type": "integer", "x-kvx-format": "bytes"}
			}
		}
	}`)
	programmatic := map[string]tui.ColumnHint{
		"status": {MaxWidth: 10, Priority: 10},
		"size":   {MaxWidth: 12, Priority: 5},
	}

	merged := resolveColumnHints(schemaJSON, programmatic)
	require.Contains(t, merged, "status")
	assert.Equal(t, "status", merged["status"].Format)
	assert.Equal(t, 10, merged["status"].MaxWidth)
	assert.Equal(t, "bytes", merged["size"].Format)
	assert.Equal(t, "right", merged["size"].Align)

	// DisplaySchemaJSON semantic format also propagates when SchemaJSON is nil.
	effective := resolveEffectiveColumnHints(nil, schemaJSON, programmatic)
	assert.Equal(t, "status", effective["status"].Format)
	assert.Equal(t, "bytes", effective["size"].Format)
	// Programmatic map must not be mutated in place.
	assert.Empty(t, programmatic["status"].Format)

	// When both SchemaJSON and programmatic hints are nil, semantic formats from
	// DisplaySchemaJSON are still surfaced for list/table rendering.
	fromDisplayOnly := resolveEffectiveColumnHints(nil, schemaJSON, nil)
	require.Contains(t, fromDisplayOnly, "status")
	assert.Equal(t, "status", fromDisplayOnly["status"].Format)
	require.Contains(t, fromDisplayOnly, "size")
	assert.Equal(t, "bytes", fromDisplayOnly["size"].Format)
	assert.Equal(t, "right", fromDisplayOnly["size"].Align)
}

func TestShouldDisableColor(t *testing.T) {
	t.Parallel()

	assert.True(t, ShouldDisableColor(nil), "nil writer must disable color")

	noColorParams := settings.NewCliParams()
	noColorParams.NoColor = true
	wNoColor := writer.New(&terminal.IOStreams{Out: &bytes.Buffer{}}, noColorParams)
	assert.True(t, ShouldDisableColor(wNoColor), "NoColor=true writer must disable color")

	// Non-TTY buffer with NoColor=false still disables ANSI color for clean piped output.
	wPiped := writer.New(&terminal.IOStreams{Out: &bytes.Buffer{}}, settings.NewCliParams())
	assert.True(t, ShouldDisableColor(wPiped), "non-TTY output stream must disable color")

	// Nil IOStreams disables color safely without panicking.
	wNilStreams := writer.New(nil, settings.NewCliParams())
	assert.True(t, ShouldDisableColor(wNilStreams), "nil IOStreams must disable color")
}

func TestSplitPreview_WindowSizeMsgAndWidthTransitions(t *testing.T) {
	// Not parallel: tui.RenderSnapshot and tui.Run touch package-level kvx TUI state.
	schemaJSON := []byte(`{
		"type": "array",
		"x-kvx-collectionTitle": "Checks",
		"x-kvx-list": {
			"titleField": "name",
			"subtitleField": "summary",
			"badgeFields": ["status"],
			"splitPreview": "auto"
		},
		"x-kvx-detail": {
			"titleField": "name",
			"sections": [
				{"title": "Details", "fields": ["detailOnly"], "layout": "code"}
			]
		},
		"items": {
			"type": "object",
			"properties": {
				"name":       {"type": "string"},
				"status":     {"type": "string", "x-kvx-format": "status"},
				"summary":    {"type": "string"},
				"detailOnly": {"type": "string"}
			}
		}
	}`)

	items := []map[string]any{
		{
			"name":       "config-check",
			"status":     "pass",
			"summary":    "Configuration loaded",
			"detailOnly": "apiVersion: scafctl.io/v1\nkind: Solution",
		},
	}

	// Narrow width (< 110 cols): split preview stays off; detail-only YAML is not rendered inline.
	narrowSnap, err := Snapshot(items,
		WithNoColor(true),
		WithDimensions(80, 24),
		WithDisplaySchemaJSON(schemaJSON),
	)
	require.NoError(t, err)
	assert.Contains(t, narrowSnap, "config-check")
	assert.NotContains(t, narrowSnap, "apiVersion: scafctl.io/v1")

	// Wide width (>= 110 cols): split preview activates automatically and shows detail-only YAML.
	wideSnap, err := Snapshot(items,
		WithNoColor(true),
		WithDimensions(120, 24),
		WithDisplaySchemaJSON(schemaJSON),
	)
	require.NoError(t, err)
	assert.Contains(t, wideSnap, "config-check")
	assert.Contains(t, wideSnap, "apiVersion: scafctl.io/v1")

	// Live Bubble Tea WindowSizeMsg resize cycle via tui.Run with tea.WithWindowSize.
	root, err := core.LoadObject(items)
	require.NoError(t, err)
	_, ds, err := tui.ParseSchemaWithDisplay(schemaJSON)
	require.NoError(t, err)

	tuiLifecycleMu.Lock()
	defer tuiLifecycleMu.Unlock()

	for _, tc := range []struct {
		name      string
		width     int
		wantSplit bool
	}{
		{name: "wide WindowSizeMsg enables split preview", width: 120, wantSplit: true},
		{name: "narrow WindowSizeMsg collapses split preview", width: 80, wantSplit: false},
	} {
		var out bytes.Buffer
		cfg := tui.DefaultConfig()
		cfg.AppName = "scafctl test"
		cfg.Width = tc.width
		cfg.Height = 24
		cfg.NoColor = true
		cfg.DisplaySchema = ds
		cfg.StartKeys = []string{"q"}
		runErr := tui.Run(root, cfg,
			tea.WithInput(strings.NewReader("")),
			tea.WithOutput(&out),
			tea.WithWindowSize(tc.width, 24),
		)
		require.NoError(t, runErr, tc.name)
		if tc.wantSplit {
			assert.Contains(t, out.String(), "apiVersion: scafctl.io/v1", tc.name)
		} else {
			assert.NotContains(t, out.String(), "apiVersion: scafctl.io/v1", tc.name)
		}
	}
}

func TestView_HeterogeneousRowsNormalizeForTTY(t *testing.T) {
	rows := []map[string]any{
		{
			"handler":   "entra",
			"kind":      "access",
			"status":    "valid",
			"expiresIn": "55m",
		},
		{
			"handler": "github",
			"kind":    "access",
			"status":  "expired",
			// expiresIn intentionally omitted on expired token rows
		},
	}

	for _, layout := range []string{"auto", "table"} {
		t.Run(layout, func(t *testing.T) {
			var out bytes.Buffer
			err := View(rows,
				WithIO(nil, &out),
				WithNoColor(true),
				WithLayout(layout),
				WithDimensions(120, 24),
				WithColumnOrder([]string{"handler", "kind", "status", "expiresIn"}),
				WithColumnHints(map[string]tui.ColumnHint{
					"handler":   {DisplayName: "Handler", Required: true, Priority: 20},
					"kind":      {DisplayName: "Kind", Priority: 15},
					"status":    {DisplayName: "Status", Priority: 18},
					"expiresIn": {DisplayName: "Expires In", Priority: 10},
				}),
			)
			require.NoError(t, err)
			rendered := out.String()
			assert.Contains(t, rendered, "Handler")
			assert.Contains(t, rendered, "Expires In")
			assert.Contains(t, rendered, "entra")
			assert.Contains(t, rendered, "github")
			assert.Contains(t, rendered, "55m")
			assert.Contains(t, rendered, "expired")
		})
	}
}

func TestRunInteractiveWithResult_AndShellQuote(t *testing.T) {
	assert.Equal(t, `"my world is 'cool'"`, ShellQuote("my world is 'cool'", ShellDialectPOSIX))
	assert.Equal(t, `'it''s $HOME'`, ShellQuote("it's $HOME", ShellDialectPowerShell))

	_, err := RunInteractiveWithResult(func() {}, nil)
	require.Error(t, err)

	var out bytes.Buffer
	res, runErr := RunInteractiveWithResult(
		map[string]any{"name": "alpha", "status": "ok"},
		[]tea.ProgramOption{
			tea.WithoutRenderer(),
			tea.WithInput(strings.NewReader("")),
		},
		WithIO(strings.NewReader(""), &out),
		WithNoColor(true),
		WithDimensions(80, 24),
		WithStartKeys([]string{"q"}),
	)
	require.NoError(t, runErr)
	assert.False(t, res.PrintedToStdout)
}
