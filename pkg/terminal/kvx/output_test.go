// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package kvx

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestOutputFormat_String(t *testing.T) {
	tests := []struct {
		format   OutputFormat
		expected string
	}{
		{OutputFormatAuto, "auto"},
		{OutputFormatTable, "table"},
		{OutputFormatList, "list"},
		{OutputFormatJSON, "json"},
		{OutputFormatYAML, "yaml"},
		{OutputFormatQuiet, "quiet"},
	}

	for _, tt := range tests {
		t.Run(tt.expected, func(t *testing.T) {
			assert.Equal(t, tt.expected, tt.format.String())
		})
	}
}

func TestBaseOutputFormats(t *testing.T) {
	formats := BaseOutputFormats()

	assert.Contains(t, formats, "auto")
	assert.Contains(t, formats, "table")
	assert.Contains(t, formats, "list")
	assert.Contains(t, formats, "card")
	assert.Contains(t, formats, "json")
	assert.Contains(t, formats, "yaml")
	assert.Contains(t, formats, "quiet")
	assert.Contains(t, formats, "test")
	assert.Contains(t, formats, "tree")
	assert.Contains(t, formats, "graph")
	assert.Contains(t, formats, "mermaid")
	assert.Contains(t, formats, "text")
	assert.Contains(t, formats, "csv")
	assert.Contains(t, formats, "toml")
	assert.Len(t, formats, 14)
}

func TestIsStructuredFormat(t *testing.T) {
	tests := []struct {
		format   OutputFormat
		expected bool
	}{
		{OutputFormatAuto, false},
		{OutputFormatTable, false},
		{OutputFormatList, false},
		{OutputFormatJSON, true},
		{OutputFormatYAML, true},
		{OutputFormatMermaid, true},
		{OutputFormatQuiet, false},
	}

	for _, tt := range tests {
		t.Run(string(tt.format), func(t *testing.T) {
			assert.Equal(t, tt.expected, IsStructuredFormat(tt.format))
		})
	}
}

func TestIsKvxFormat(t *testing.T) {
	tests := []struct {
		format   OutputFormat
		expected bool
	}{
		{OutputFormatAuto, true},
		{OutputFormatTable, true},
		{OutputFormatList, true},
		{OutputFormatTree, true},
		{OutputFormatGraph, true},
		{"", true},
		{OutputFormatJSON, false},
		{OutputFormatYAML, false},
		{OutputFormatQuiet, false},
	}

	for _, tt := range tests {
		t.Run(string(tt.format), func(t *testing.T) {
			assert.Equal(t, tt.expected, IsKvxFormat(tt.format))
		})
	}
}

func TestIsQuietFormat(t *testing.T) {
	tests := []struct {
		format   OutputFormat
		expected bool
	}{
		{OutputFormatQuiet, true},
		{OutputFormatAuto, false},
		{OutputFormatTable, false},
		{OutputFormatList, false},
		{OutputFormatJSON, false},
		{OutputFormatYAML, false},
	}

	for _, tt := range tests {
		t.Run(string(tt.format), func(t *testing.T) {
			assert.Equal(t, tt.expected, IsQuietFormat(tt.format))
		})
	}
}

func TestParseOutputFormat(t *testing.T) {
	tests := []struct {
		input    string
		expected OutputFormat
		ok       bool
	}{
		{"auto", OutputFormatAuto, true},
		{"table", OutputFormatTable, true},
		{"list", OutputFormatList, true},
		{"", OutputFormatAuto, true},
		{"json", OutputFormatJSON, true},
		{"yaml", OutputFormatYAML, true},
		{"quiet", OutputFormatQuiet, true},
		{"test", OutputFormatTest, true},
		{"tree", OutputFormatTree, true},
		{"mermaid", OutputFormatMermaid, true},
		{"graph", OutputFormatGraph, true},
		{"invalid", "", false},
		{"JSON", "", false},
	}

	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			format, ok := ParseOutputFormat(tt.input)
			assert.Equal(t, tt.expected, format)
			assert.Equal(t, tt.ok, ok)
		})
	}
}

func TestOutputOptions_Write_QuietMode(t *testing.T) {
	out := &bytes.Buffer{}
	ioStreams := &terminal.IOStreams{Out: out}

	opts := NewOutputOptions(ioStreams)
	opts.Format = OutputFormatQuiet

	err := opts.Write(map[string]any{"key": "value"})

	require.NoError(t, err)
	assert.Empty(t, out.String())
}

func TestOutputOptions_Write_JSON(t *testing.T) {
	out := &bytes.Buffer{}
	ioStreams := &terminal.IOStreams{Out: out}

	opts := NewOutputOptions(ioStreams)
	opts.Format = OutputFormatJSON

	data := map[string]any{"name": "test", "count": 42}
	err := opts.Write(data)

	require.NoError(t, err)
	assert.Contains(t, out.String(), `"name": "test"`)
	assert.Contains(t, out.String(), `"count": 42`)
}

func TestOutputOptions_Write_YAML(t *testing.T) {
	out := &bytes.Buffer{}
	ioStreams := &terminal.IOStreams{Out: out}

	opts := NewOutputOptions(ioStreams)
	opts.Format = OutputFormatYAML

	data := map[string]any{"name": "test", "count": 42}
	err := opts.Write(data)

	require.NoError(t, err)
	assert.Contains(t, out.String(), "name: test")
	assert.Contains(t, out.String(), "count: 42")
}

func TestOutputOptions_Write_JSONWithExpression(t *testing.T) {
	out := &bytes.Buffer{}
	ioStreams := &terminal.IOStreams{Out: out}

	opts := NewOutputOptions(ioStreams)
	opts.Format = OutputFormatJSON
	opts.Expression = "_.name"

	data := map[string]any{"name": "test", "count": 42}
	err := opts.Write(data)

	require.NoError(t, err)
	assert.Contains(t, out.String(), "test")
	assert.NotContains(t, out.String(), "count")
}

func TestOutputOptions_Write_YAMLWithExpression(t *testing.T) {
	out := &bytes.Buffer{}
	ioStreams := &terminal.IOStreams{Out: out}

	opts := NewOutputOptions(ioStreams)
	opts.Format = OutputFormatYAML
	opts.Expression = "_.items"

	data := map[string]any{
		"items": []string{"a", "b", "c"},
		"other": "ignored",
	}
	err := opts.Write(data)

	require.NoError(t, err)
	outputStr := out.String()
	assert.Contains(t, outputStr, "- a")
	assert.Contains(t, outputStr, "- b")
	assert.Contains(t, outputStr, "- c")
	assert.NotContains(t, outputStr, "ignored")
}

func TestOutputOptions_Write_InvalidExpression(t *testing.T) {
	out := &bytes.Buffer{}
	ioStreams := &terminal.IOStreams{Out: out}

	opts := NewOutputOptions(ioStreams)
	opts.Format = OutputFormatJSON
	opts.Expression = "invalid((syntax"

	data := map[string]any{"name": "test"}
	err := opts.Write(data)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "expression evaluation failed")
}

func TestOutputOptions_Write_JSONNoPrettyPrint(t *testing.T) {
	out := &bytes.Buffer{}
	ioStreams := &terminal.IOStreams{Out: out}

	opts := NewOutputOptions(ioStreams)
	opts.Format = OutputFormatJSON
	opts.PrettyPrint = false

	data := map[string]any{"name": "test", "count": 42}
	err := opts.Write(data)

	require.NoError(t, err)
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	assert.Len(t, lines, 1)
}

func TestOutputOptions_Functional_Options(t *testing.T) {
	out := &bytes.Buffer{}
	ioStreams := &terminal.IOStreams{Out: out}

	opts := NewOutputOptions(ioStreams)

	WithOutputFormat(OutputFormatJSON)(opts)
	WithOutputInteractive(true)(opts)
	WithOutputExpression("_.name")(opts)
	WithOutputNoColor(true)(opts)
	WithOutputAppName("test-app")(opts)
	WithOutputHelp("Test Help", []string{"Line 1", "Line 2"})(opts)
	WithOutputTheme("dark")(opts)
	WithOutputPrettyPrint(false)(opts)
	WithOutputColumnarMode("always")(opts)

	assert.Equal(t, OutputFormatJSON, opts.Format)
	assert.True(t, opts.Interactive)
	assert.Equal(t, "_.name", opts.Expression)
	assert.True(t, opts.NoColor)
	assert.Equal(t, "test-app", opts.AppName)
	assert.Equal(t, "Test Help", opts.HelpTitle)
	assert.Equal(t, []string{"Line 1", "Line 2"}, opts.HelpLines)
	assert.Equal(t, "dark", opts.Theme)
	assert.False(t, opts.PrettyPrint)
	assert.Equal(t, "always", opts.ColumnarMode)
}

func TestOutputOptions_WithOutputFormatString(t *testing.T) {
	out := &bytes.Buffer{}
	ioStreams := &terminal.IOStreams{Out: out}

	tests := []struct {
		input    string
		expected OutputFormat
	}{
		{"json", OutputFormatJSON},
		{"yaml", OutputFormatYAML},
		{"auto", OutputFormatAuto},
		{"table", OutputFormatTable},
		{"list", OutputFormatList},
		{"quiet", OutputFormatQuiet},
		{"invalid", OutputFormatAuto},
	}

	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			opts := NewOutputOptions(ioStreams)
			WithOutputFormatString(tt.input)(opts)
			assert.Equal(t, tt.expected, opts.Format)
		})
	}
}

func TestNewOutputOptions_Defaults(t *testing.T) {
	out := &bytes.Buffer{}
	ioStreams := &terminal.IOStreams{Out: out}

	opts := NewOutputOptions(ioStreams)

	assert.Equal(t, OutputFormatAuto, opts.Format)
	assert.True(t, opts.PrettyPrint)
	assert.False(t, opts.Interactive)
	assert.Empty(t, opts.Expression)
	assert.Same(t, ioStreams, opts.IOStreams)
}

func TestOutputOptions_Write_TableFallbackToTextWhenNotTTY(t *testing.T) {
	out := &bytes.Buffer{}
	ioStreams := &terminal.IOStreams{Out: out}

	opts := NewOutputOptions(ioStreams)
	opts.Format = OutputFormatAuto

	data := map[string]any{"name": "test"}
	err := opts.Write(data)

	require.NoError(t, err)
	// Non-TTY output falls back to plain text table, not JSON
	assert.Contains(t, out.String(), "name")
	assert.Contains(t, out.String(), "test")
	assert.NotContains(t, out.String(), `"name"`, "should not produce JSON output")
}

func TestOutputOptions_Write_InteractiveErrorWhenNotTTY(t *testing.T) {
	out := &bytes.Buffer{}
	ioStreams := &terminal.IOStreams{Out: out}

	opts := NewOutputOptions(ioStreams)
	opts.Format = OutputFormatAuto
	opts.Interactive = true

	data := map[string]any{"name": "test"}
	err := opts.Write(data)

	require.Error(t, err)
	require.ErrorIs(t, err, ErrNonInteractive)
	assert.Contains(t, err.Error(), "interactive mode requires a terminal")

	nilOpts := NewOutputOptions(nil)
	nilOpts.Interactive = true
	nilErr := nilOpts.Write(data)
	require.Error(t, nilErr)
	require.ErrorIs(t, nilErr, ErrNonInteractive)
	assert.Contains(t, nilErr.Error(), "interactive mode requires a terminal")
}

func TestOutputOptions_Write_KvxNonTTY_WithExpression(t *testing.T) {
	// Tests the non-TTY auto-fallback path in writeKvx WITH an expression filter
	out := &bytes.Buffer{}
	ioStreams := &terminal.IOStreams{Out: out}

	opts := NewOutputOptions(ioStreams)
	opts.Format = OutputFormatAuto
	opts.Expression = "_"

	data := map[string]any{"key": "value"}
	err := opts.Write(data)
	require.NoError(t, err)
	assert.Contains(t, out.String(), "key")
}

func TestOutputOptions_Write_KvxNonTTY_WithInvalidExpression(t *testing.T) {
	// Tests expression evaluation error in non-TTY writeKvx path
	out := &bytes.Buffer{}
	ioStreams := &terminal.IOStreams{Out: out}

	opts := NewOutputOptions(ioStreams)
	opts.Format = OutputFormatAuto
	opts.Expression = "undefined_var_xyz_not_valid_in_this_context"

	data := map[string]any{"key": "value"}
	err := opts.Write(data)
	// May or may not error depending on CEL env; just ensure no panic
	_ = err
}

func TestOutputOptions_Write_TextFormat(t *testing.T) {
	out := &bytes.Buffer{}
	ioStreams := &terminal.IOStreams{Out: out}

	opts := NewOutputOptions(ioStreams)
	opts.Format = OutputFormatText

	data := map[string]any{"name": "test", "count": 42}
	err := opts.Write(data)

	require.NoError(t, err)
	output := out.String()
	assert.Contains(t, output, "name")
	assert.Contains(t, output, "test")
	assert.NotContains(t, output, `"name"`, "text format should not produce JSON")
}

func TestOutputOptions_Write_TextFormat_WithExpression(t *testing.T) {
	out := &bytes.Buffer{}
	ioStreams := &terminal.IOStreams{Out: out}

	opts := NewOutputOptions(ioStreams)
	opts.Format = OutputFormatText
	opts.Expression = "_.name"

	data := map[string]any{"name": "filtered-value"}
	err := opts.Write(data)

	require.NoError(t, err)
	assert.Contains(t, out.String(), "filtered-value")
}

func TestOutputOptions_Write_TextFormat_Scalar(t *testing.T) {
	out := &bytes.Buffer{}
	ioStreams := &terminal.IOStreams{Out: out}

	opts := NewOutputOptions(ioStreams)
	opts.Format = OutputFormatText

	err := opts.Write("hello world")

	require.NoError(t, err)
	assert.Equal(t, "hello world\n", out.String())
}

func TestParseOutputFormat_Text(t *testing.T) {
	f, ok := ParseOutputFormat("text")
	assert.True(t, ok)
	assert.Equal(t, OutputFormatText, f)
}

func TestOutputOptions_FormatExplicit(t *testing.T) {
	opts := NewOutputOptions(nil)
	assert.False(t, opts.FormatExplicit, "default should be false")

	WithFormatExplicit(true)(opts)
	assert.True(t, opts.FormatExplicit)
}

func TestIsAutoFormat(t *testing.T) {
	assert.True(t, IsAutoFormat(OutputFormatAuto))
	assert.False(t, IsAutoFormat(OutputFormatJSON))
	assert.False(t, IsAutoFormat(OutputFormatTable))
}

func TestIsListFormat(t *testing.T) {
	assert.True(t, IsListFormat(OutputFormatList))
	assert.False(t, IsListFormat(OutputFormatJSON))
	assert.False(t, IsListFormat(OutputFormatTable))
}

func TestWithOutputContext(t *testing.T) {
	out := &bytes.Buffer{}
	ioStreams := &terminal.IOStreams{Out: out}
	opts := NewOutputOptions(ioStreams)
	WithOutputContext(context.TODO())(opts)
	assert.NotNil(t, opts)
}

func TestWithOutputColumnOrder(t *testing.T) {
	out := &bytes.Buffer{}
	ioStreams := &terminal.IOStreams{Out: out}
	opts := NewOutputOptions(ioStreams)
	WithOutputColumnOrder([]string{"name", "value"})(opts)
	assert.Equal(t, []string{"name", "value"}, opts.ColumnOrder)
}

func TestWithOutputColumnHints(t *testing.T) {
	out := &bytes.Buffer{}
	ioStreams := &terminal.IOStreams{Out: out}
	opts := NewOutputOptions(ioStreams)
	WithOutputColumnHints(nil)(opts)
	assert.NotNil(t, opts)
}

func TestWithOutputSchemaJSON(t *testing.T) {
	out := &bytes.Buffer{}
	ioStreams := &terminal.IOStreams{Out: out}
	schema := []byte(`{"type":"object"}`)
	opts := NewOutputOptions(ioStreams)
	WithOutputSchemaJSON(schema)(opts)
	assert.Equal(t, schema, opts.SchemaJSON)
}

func TestWithOutputDisplaySchemaJSON(t *testing.T) {
	out := &bytes.Buffer{}
	ioStreams := &terminal.IOStreams{Out: out}
	schema := []byte(`{"type":"object"}`)
	opts := NewOutputOptions(ioStreams)
	WithOutputDisplaySchemaJSON(schema)(opts)
	assert.Equal(t, schema, opts.DisplaySchemaJSON)
}

func TestWithOutputColumnarMode(t *testing.T) {
	out := &bytes.Buffer{}
	ioStreams := &terminal.IOStreams{Out: out}
	opts := NewOutputOptions(ioStreams)
	WithOutputColumnarMode("always")(opts)
	assert.Equal(t, "always", opts.ColumnarMode)
}

func TestWithIOStreams(t *testing.T) {
	out := &bytes.Buffer{}
	ioStreams := &terminal.IOStreams{Out: out}
	opts := NewOutputOptions(&terminal.IOStreams{})
	WithIOStreams(ioStreams)(opts)
	assert.Equal(t, ioStreams, opts.IOStreams)
}

func TestWriteTo_JSON(t *testing.T) {
	src := &bytes.Buffer{}
	dst := &bytes.Buffer{}
	ioStreams := &terminal.IOStreams{Out: src}
	opts := NewOutputOptions(ioStreams)
	WithOutputFormat(OutputFormatJSON)(opts)
	data := map[string]any{"key": "value"}
	err := opts.WriteTo(dst, data)
	require.NoError(t, err)
	assert.Contains(t, dst.String(), "key")
}

func TestDefaultViewerOptions(t *testing.T) {
	opts := DefaultViewerOptions()
	assert.NotNil(t, opts)
	assert.Equal(t, settings.CliBinaryName, opts.AppName)
	assert.NotNil(t, opts.In)
	assert.NotNil(t, opts.Out)
}

func TestWithAppName(t *testing.T) {
	opts := DefaultViewerOptions()
	WithAppName("myapp")(opts)
	assert.Equal(t, "myapp", opts.AppName)
}

func TestWithDimensions(t *testing.T) {
	opts := DefaultViewerOptions()
	WithDimensions(80, 24)(opts)
	assert.Equal(t, 80, opts.Width)
	assert.Equal(t, 24, opts.Height)
}

func TestWithNoColor(t *testing.T) {
	opts := DefaultViewerOptions()
	WithNoColor(true)(opts)
	assert.True(t, opts.NoColor)
}

func TestWithIO(t *testing.T) {
	opts := DefaultViewerOptions()
	in := strings.NewReader("input")
	out := &bytes.Buffer{}
	WithIO(in, out)(opts)
	assert.Equal(t, in, opts.In)
	assert.Equal(t, out, opts.Out)
}

func TestWithExpression(t *testing.T) {
	opts := DefaultViewerOptions()
	WithExpression("result.status == 'ok'")(opts)
	assert.Equal(t, "result.status == 'ok'", opts.Expression)
}

func TestWithInteractive(t *testing.T) {
	opts := DefaultViewerOptions()
	WithInteractive(true)(opts)
	assert.True(t, opts.Interactive)
}

func TestWithHelp(t *testing.T) {
	opts := DefaultViewerOptions()
	lines := []string{"line1", "line2"}
	WithHelp("My Title", lines)(opts)
	assert.Equal(t, "My Title", opts.HelpTitle)
	assert.Equal(t, lines, opts.HelpLines)
}

func TestWithTheme(t *testing.T) {
	opts := DefaultViewerOptions()
	WithTheme("dark")(opts)
	assert.Equal(t, "dark", opts.Theme)
}

func TestWithLayout(t *testing.T) {
	opts := DefaultViewerOptions()
	WithLayout("table")(opts)
	assert.Equal(t, "table", opts.Layout)
}

func TestWithInitialExpr(t *testing.T) {
	opts := DefaultViewerOptions()
	WithInitialExpr("_.status")(opts)
	assert.Equal(t, "_.status", opts.InitialExpr)
}

func TestWithColumnOrder(t *testing.T) {
	opts := DefaultViewerOptions()
	order := []string{"name", "status", "age"}
	WithColumnOrder(order)(opts)
	assert.Equal(t, order, opts.ColumnOrder)
}

func TestWithSchemaJSON(t *testing.T) {
	opts := DefaultViewerOptions()
	schema := []byte(`{"type":"object"}`)
	WithSchemaJSON(schema)(opts)
	assert.Equal(t, schema, opts.SchemaJSON)
}

func TestWithDisplaySchemaJSON(t *testing.T) {
	opts := DefaultViewerOptions()
	schema := []byte(`{"type":"array"}`)
	WithDisplaySchemaJSON(schema)(opts)
	assert.Equal(t, schema, opts.DisplaySchemaJSON)
}

func TestWithContext(t *testing.T) {
	opts := DefaultViewerOptions()
	ctx := context.Background()
	WithContext(ctx)(opts)
	assert.Equal(t, ctx, opts.Ctx)
}

func TestWithColumnHints(t *testing.T) {
	opts := DefaultViewerOptions()
	hints := map[string]tui.ColumnHint{
		"name": {DisplayName: "Name"},
	}
	WithColumnHints(hints)(opts)
	assert.Equal(t, hints, opts.ColumnHints)
}

func TestRenderTable(t *testing.T) {
	data := []map[string]any{
		{"name": "alice", "age": 30},
		{"name": "bob", "age": 25},
	}
	result, err := RenderTable(data, tui.TableOptions{})
	assert.NoError(t, err)
	assert.Contains(t, result, "alice")
	assert.Contains(t, result, "bob")
}

func TestRenderList(t *testing.T) {
	data := map[string]any{
		"name":    "scafctl",
		"version": "1.0.0",
	}
	result, err := RenderList(data, tui.ListOptions{NoColor: true})
	assert.NoError(t, err)
	assert.Contains(t, result, "scafctl")
}

func TestOutputOptions_Write_TestFormat_Error(t *testing.T) {
	out := &bytes.Buffer{}
	ioStreams := &terminal.IOStreams{Out: out}
	opts := NewOutputOptions(ioStreams)
	opts.Format = OutputFormatTest

	err := opts.Write(map[string]any{"key": "val"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not supported")
}

func TestOutputOptions_Write_YAML_Success(t *testing.T) {
	out := &bytes.Buffer{}
	ioStreams := &terminal.IOStreams{Out: out}
	opts := NewOutputOptions(ioStreams)
	opts.Format = OutputFormatYAML

	err := opts.Write(map[string]any{"status": "ok"})
	require.NoError(t, err)
	assert.Contains(t, out.String(), "status")
}

func TestOutputOptions_Write_JSON_PrettyPrint(t *testing.T) {
	out := &bytes.Buffer{}
	ioStreams := &terminal.IOStreams{Out: out}
	opts := NewOutputOptions(ioStreams)
	opts.Format = OutputFormatJSON
	opts.PrettyPrint = true

	err := opts.Write(map[string]any{"key": "val"})
	require.NoError(t, err)
	// Pretty-printed JSON has indentation
	assert.Contains(t, out.String(), "  \"key\"")
}

func TestOutputOptions_Write_TableFormat_FallbackJSON(t *testing.T) {
	out := &bytes.Buffer{}
	ioStreams := &terminal.IOStreams{Out: out}
	opts := NewOutputOptions(ioStreams)
	opts.Format = OutputFormatTable

	err := opts.Write(map[string]any{"name": "alice"})
	require.NoError(t, err)
	assert.Contains(t, out.String(), "alice")
}

func TestOutputOptions_Write_ListFormat_FallbackJSON(t *testing.T) {
	out := &bytes.Buffer{}
	ioStreams := &terminal.IOStreams{Out: out}
	opts := NewOutputOptions(ioStreams)
	opts.Format = OutputFormatList

	err := opts.Write(map[string]any{"name": "bob"})
	require.NoError(t, err)
	assert.Contains(t, out.String(), "bob")
}

func TestOutputOptions_Write_TableFallback_WithExpression(t *testing.T) {
	out := &bytes.Buffer{}
	ioStreams := &terminal.IOStreams{Out: out}
	opts := NewOutputOptions(ioStreams)
	opts.Format = OutputFormatAuto
	opts.Expression = "_"
	opts.Ctx = context.Background()

	err := opts.Write(map[string]any{"x": 1})
	require.NoError(t, err)
}

// ---- viewer.go coverage tests ----

func TestView_NonInteractive_Table(t *testing.T) {
	out := &bytes.Buffer{}
	data := []map[string]any{
		{"name": "alice", "age": 30},
		{"name": "bob", "age": 25},
	}
	err := View(data, WithIO(strings.NewReader(""), out), WithNoColor(true))
	require.NoError(t, err)
	// Table output should contain the data
	assert.Contains(t, out.String(), "alice")
}

func TestView_NonInteractive_List(t *testing.T) {
	out := &bytes.Buffer{}
	data := map[string]any{"name": "scafctl", "version": "1.0"}
	err := View(data, WithIO(strings.NewReader(""), out), WithLayout("list"), WithNoColor(true))
	require.NoError(t, err)
	assert.Contains(t, out.String(), "scafctl")
}

func TestView_WithExpression(t *testing.T) {
	out := &bytes.Buffer{}
	data := map[string]any{"items": []string{"a", "b"}, "other": "skip"}
	err := View(data,
		WithIO(strings.NewReader(""), out),
		WithExpression("_.items"),
		WithNoColor(true),
	)
	require.NoError(t, err)
}

func TestView_WithInvalidExpression(t *testing.T) {
	out := &bytes.Buffer{}
	data := map[string]any{"name": "test"}
	err := View(data,
		WithIO(strings.NewReader(""), out),
		WithExpression("invalid((syntax"),
		WithNoColor(true),
	)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "expression evaluation failed")
}

func TestView_Interactive_NonTTY(t *testing.T) {
	out := &bytes.Buffer{}
	data := map[string]any{"key": "val"}
	err := View(data, WithIO(strings.NewReader(""), out), WithInteractive(true))
	require.Error(t, err)
	require.ErrorIs(t, err, ErrNonInteractive)
	assert.Contains(t, err.Error(), "interactive mode requires a terminal")
}

func TestView_NonInteractive_Tree(t *testing.T) {
	out := &bytes.Buffer{}
	data := map[string]any{"name": "scafctl", "version": "1.0"}
	err := View(data, WithIO(strings.NewReader(""), out), WithLayout("tree"), WithNoColor(true))
	require.NoError(t, err)
	assert.Contains(t, out.String(), "scafctl")
}

func TestView_NonInteractive_Mermaid(t *testing.T) {
	out := &bytes.Buffer{}
	data := map[string]any{"name": "scafctl", "version": "1.0"}
	err := View(data, WithIO(strings.NewReader(""), out), WithLayout("mermaid"))
	require.NoError(t, err)
	assert.NotEmpty(t, out.String())
}

func TestView_WithWhere(t *testing.T) {
	out := &bytes.Buffer{}
	data := []map[string]any{
		{"name": "alice", "enabled": true},
		{"name": "bob", "enabled": false},
	}
	err := View(data,
		WithIO(strings.NewReader(""), out),
		WithWhere("_.enabled == true"),
		WithNoColor(true),
	)
	require.NoError(t, err)
	output := out.String()
	assert.Contains(t, output, "alice")
	assert.NotContains(t, output, "bob")
}

func TestView_WithWhere_InvalidExpression(t *testing.T) {
	out := &bytes.Buffer{}
	data := []map[string]any{{"name": "test"}}
	err := View(data,
		WithIO(strings.NewReader(""), out),
		WithWhere("invalid((syntax"),
		WithNoColor(true),
	)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "where filter failed")
}

func TestOutputOptions_Write_Mermaid(t *testing.T) {
	out := &bytes.Buffer{}
	ioStreams := &terminal.IOStreams{Out: out}

	opts := NewOutputOptions(ioStreams)
	opts.Format = OutputFormatMermaid

	data := map[string]any{"name": "test", "version": "1.0"}
	err := opts.Write(data)

	require.NoError(t, err)
	assert.NotEmpty(t, out.String())
}

func TestOutputOptions_Write_Tree(t *testing.T) {
	out := &bytes.Buffer{}
	ioStreams := &terminal.IOStreams{Out: out}

	opts := NewOutputOptions(ioStreams)
	opts.Format = OutputFormatTree

	data := map[string]any{"name": "test", "version": "1.0"}
	err := opts.Write(data)

	require.NoError(t, err)
	assert.Contains(t, out.String(), "test")
}

func TestOutputOptions_Write_JSON_WithWhere(t *testing.T) {
	out := &bytes.Buffer{}
	ioStreams := &terminal.IOStreams{Out: out}

	opts := NewOutputOptions(ioStreams)
	opts.Format = OutputFormatJSON
	opts.Where = "_.enabled == true"

	data := []map[string]any{
		{"name": "alice", "enabled": true},
		{"name": "bob", "enabled": false},
	}
	err := opts.Write(data)

	require.NoError(t, err)
	output := out.String()
	assert.Contains(t, output, "alice")
	assert.NotContains(t, output, "bob")
}

func TestOutputOptions_Write_YAML_WithWhere(t *testing.T) {
	out := &bytes.Buffer{}
	ioStreams := &terminal.IOStreams{Out: out}

	opts := NewOutputOptions(ioStreams)
	opts.Format = OutputFormatYAML
	opts.Where = "_.enabled == true"

	data := []map[string]any{
		{"name": "keep", "enabled": true},
		{"name": "drop", "enabled": false},
	}
	err := opts.Write(data)

	require.NoError(t, err)
	output := out.String()
	assert.Contains(t, output, "keep")
	assert.NotContains(t, output, "drop")
}

func TestOutputOptions_Write_JSON_WithWhere_InvalidExpression(t *testing.T) {
	out := &bytes.Buffer{}
	ioStreams := &terminal.IOStreams{Out: out}

	opts := NewOutputOptions(ioStreams)
	opts.Format = OutputFormatJSON
	opts.Where = "invalid((syntax"

	data := []map[string]any{{"name": "test"}}
	err := opts.Write(data)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "where filter failed")
}

func TestOutputOptions_Write_StructuredWithWhere_TypedStructSlice(t *testing.T) {
	t.Parallel()

	type summaryRow struct {
		Name        string `json:"name" yaml:"name"`
		DisplayName string `json:"displayName" yaml:"displayName"`
		Category    string `json:"category" yaml:"category"`
		Deprecated  bool   `json:"deprecated" yaml:"deprecated"`
	}

	items := []summaryRow{
		{Name: "http", DisplayName: "HTTP Provider", Category: "network"},
		{Name: "exec", DisplayName: "Exec Provider", Category: "system"},
	}

	t.Run("JSON filters typed struct slice using json tag names", func(t *testing.T) {
		t.Parallel()
		out := &bytes.Buffer{}
		opts := NewOutputOptions(&terminal.IOStreams{Out: out})
		opts.Format = OutputFormatJSON
		opts.Where = `_.displayName == "HTTP Provider"`

		require.NoError(t, opts.Write(items))
		assert.Contains(t, out.String(), `"name": "http"`)
		assert.Contains(t, out.String(), `"displayName": "HTTP Provider"`)
		assert.NotContains(t, out.String(), `"exec"`)
	})

	t.Run("YAML filters typed struct slice using yaml tag names", func(t *testing.T) {
		t.Parallel()
		out := &bytes.Buffer{}
		opts := NewOutputOptions(&terminal.IOStreams{Out: out})
		opts.Format = OutputFormatYAML
		opts.Where = `_.category == "system"`

		require.NoError(t, opts.Write(items))
		assert.Contains(t, out.String(), "name: exec")
		assert.Contains(t, out.String(), "displayName: Exec Provider")
		assert.NotContains(t, out.String(), "http")
	})

	t.Run("JSON emits [] when 0 items match on typed struct slice", func(t *testing.T) {
		t.Parallel()
		out := &bytes.Buffer{}
		opts := NewOutputOptions(&terminal.IOStreams{Out: out})
		opts.Format = OutputFormatJSON
		opts.Where = `_.name == "nonexistent"`

		require.NoError(t, opts.Write(items))
		assert.Equal(t, "[]\n", out.String())
	})

	t.Run("YAML emits [] when 0 items match on typed struct slice", func(t *testing.T) {
		t.Parallel()
		out := &bytes.Buffer{}
		opts := NewOutputOptions(&terminal.IOStreams{Out: out})
		opts.Format = OutputFormatYAML
		opts.Where = `_.name == "nonexistent"`

		require.NoError(t, opts.Write(items))
		assert.Equal(t, "[]\n\n", out.String())
	})

	t.Run("typed nil struct slice with -w emits []", func(t *testing.T) {
		t.Parallel()
		var nilItems []summaryRow
		out := &bytes.Buffer{}
		opts := NewOutputOptions(&terminal.IOStreams{Out: out})
		opts.Format = OutputFormatJSON
		opts.Where = `_.name == "http"`

		require.NoError(t, opts.Write(nilItems))
		assert.Equal(t, "[]\n", out.String())
	})

	t.Run("non-list struct with -w passes through unchanged via ErrNotList", func(t *testing.T) {
		t.Parallel()
		out := &bytes.Buffer{}
		opts := NewOutputOptions(&terminal.IOStreams{Out: out})
		opts.Format = OutputFormatJSON
		opts.Where = `_.name == "other"`

		single := summaryRow{Name: "solo", DisplayName: "Solo"}
		require.NoError(t, opts.Write(single))
		assert.Contains(t, out.String(), `"name": "solo"`)
	})
}

func TestResolveColumnHints_BothEmpty(t *testing.T) {
	result := resolveColumnHints(nil, nil)
	assert.Nil(t, result)
}

func TestResolveColumnHints_ProgrammaticOnly(t *testing.T) {
	hints := map[string]tui.ColumnHint{"name": {DisplayName: "Name"}}
	result := resolveColumnHints(nil, hints)
	assert.Equal(t, hints, result)
}

func TestResolveColumnHints_SchemaJSON_Valid(t *testing.T) {
	// Valid schema JSON (tui.ParseSchema expects a schema with properties)
	schema := []byte(`{"type":"object","properties":{"name":{"type":"string","description":"The name"}}}`)
	result := resolveColumnHints(schema, nil)
	// May be nil if schema doesn't produce hints, but should not panic
	_ = result
}

func TestResolveColumnHints_SchemaJSON_Invalid(t *testing.T) {
	// Invalid JSON — ParseSchema will error, merged stays nil
	schema := []byte(`{not valid json`)
	result := resolveColumnHints(schema, nil)
	assert.Nil(t, result)
}

func TestResolveColumnHints_BothProvided(t *testing.T) {
	// Programmatic hints should take precedence over schema hints
	schema := []byte(`{"type":"object","properties":{"name":{"type":"string"}}}`)
	programmatic := map[string]tui.ColumnHint{"status": {DisplayName: "Status"}}
	result := resolveColumnHints(schema, programmatic)
	// Should contain the programmatic hint
	assert.NotNil(t, result)
}

func TestIsTerminal_WithBuffer(t *testing.T) {
	out := &bytes.Buffer{}
	assert.False(t, IsTerminal(out))
}

// ---- cel.go coverage tests ----

func TestSetupScafctlCELProvider_Success(t *testing.T) {
	// Should not panic or return error
	err := SetupScafctlCELProvider(nil)
	require.NoError(t, err)
}

func TestBuildFunctionHints_NotEmpty(t *testing.T) {
	hints := buildFunctionHints()
	// Should return a non-empty map with known function hints
	assert.NotEmpty(t, hints)
	assert.Contains(t, hints, "regex.match")
	assert.Contains(t, hints, "regex.replace")
}

func TestStructToMap(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		input    any
		expected any
		wantErr  bool
	}{
		{
			name: "struct to map",
			input: struct {
				Name  string `json:"name"`
				Count int    `json:"count"`
			}{Name: "test", Count: 42},
			expected: map[string]any{"name": "test", "count": float64(42)},
		},
		{
			name: "slice of structs",
			input: []struct {
				V string `json:"v"`
			}{{V: "a"}, {V: "b"}},
			expected: []any{map[string]any{"v": "a"}, map[string]any{"v": "b"}},
		},
		{
			name:     "nil input",
			input:    nil,
			expected: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			result, err := StructToMap(tt.input)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestOutputOptions_Write_KvxNonTTY_WithWhere(t *testing.T) {
	// Tests the non-TTY auto-fallback path in writeKvx with Where filter
	out := &bytes.Buffer{}
	ioStreams := &terminal.IOStreams{Out: out}

	opts := NewOutputOptions(ioStreams)
	opts.Format = OutputFormatAuto
	opts.Where = "_.active"

	data := []map[string]any{
		{"name": "keep", "active": true},
		{"name": "drop", "active": false},
	}
	err := opts.Write(data)
	require.NoError(t, err)
	assert.Contains(t, out.String(), "keep")
	assert.NotContains(t, out.String(), "drop")
}

func TestOutputOptions_Write_KvxNonTTY_WithWhereAndExpression(t *testing.T) {
	// Tests the non-TTY auto-fallback path with both Where and Expression
	out := &bytes.Buffer{}
	ioStreams := &terminal.IOStreams{Out: out}

	opts := NewOutputOptions(ioStreams)
	opts.Format = OutputFormatTable
	opts.Where = "_.active"
	opts.Expression = "_"

	data := []map[string]any{
		{"name": "alpha", "active": true},
		{"name": "beta", "active": false},
	}
	err := opts.Write(data)
	require.NoError(t, err)
	assert.Contains(t, out.String(), "alpha")
	assert.NotContains(t, out.String(), "beta")
}

func TestOutputOptions_Write_KvxNonTTY_InvalidWhere(t *testing.T) {
	out := &bytes.Buffer{}
	ioStreams := &terminal.IOStreams{Out: out}

	opts := NewOutputOptions(ioStreams)
	opts.Format = OutputFormatAuto
	opts.Where = "invalid((syntax"

	data := []map[string]any{{"name": "test"}}
	err := opts.Write(data)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "where filter failed")
}

func TestOutputOptions_Write_ScalarWithExpression_NotShortCircuited(t *testing.T) {
	out := &bytes.Buffer{}
	ioStreams := &terminal.IOStreams{Out: out}

	opts := NewOutputOptions(ioStreams)
	opts.Format = OutputFormatJSON
	opts.Expression = "_.name"

	// Scalar data with expression should not take the scalar fast-path;
	// it should fall through so the expression is applied.
	err := opts.Write("plain-string")
	// Expression may fail on a scalar — the point is it must NOT silently
	// print the raw scalar and skip the expression.
	if err == nil {
		assert.NotEqual(t, "plain-string\n", out.String(), "scalar fast-path must not bypass expression")
	}
}

func TestOutputOptions_Write_ScalarWithWhere_NotShortCircuited(t *testing.T) {
	out := &bytes.Buffer{}
	ioStreams := &terminal.IOStreams{Out: out}

	opts := NewOutputOptions(ioStreams)
	opts.Format = OutputFormatJSON
	opts.Where = "_ == true"

	err := opts.Write("plain-string")
	if err == nil {
		assert.NotEqual(t, "plain-string\n", out.String(), "scalar fast-path must not bypass where filter")
	}
}

func TestOutputOptions_Write_ScalarNoFilters_FastPath(t *testing.T) {
	out := &bytes.Buffer{}
	ioStreams := &terminal.IOStreams{Out: out}

	opts := NewOutputOptions(ioStreams)
	opts.Format = OutputFormatAuto

	err := opts.Write("hello world")
	require.NoError(t, err)
	assert.Equal(t, "hello world\n", out.String(), "scalar without filters should use fast-path")
}

func TestDominantArray_MapWithSingleArray(t *testing.T) {
	data := map[string]any{
		"file":       "solution.yaml",
		"errorCount": 2,
		"findings": []any{
			map[string]any{"severity": "error", "message": "bad field"},
			map[string]any{"severity": "warning", "message": "unused resolver"},
		},
	}

	arr, summary, ok := dominantArray(data)
	require.True(t, ok)
	assert.Len(t, arr, 2)
	assert.Equal(t, "solution.yaml", summary["file"])
	assert.Equal(t, 2, summary["errorCount"])
	_, hasFindingsInSummary := summary["findings"]
	assert.False(t, hasFindingsInSummary, "array key must not appear in summary")
}

func TestDominantArray_MultipleArrays_ReturnsFalse(t *testing.T) {
	data := map[string]any{
		"items":    []any{map[string]any{"a": 1}},
		"metadata": []any{map[string]any{"b": 2}},
	}

	_, _, ok := dominantArray(data)
	assert.False(t, ok, "multiple array-of-objects fields should be ambiguous")
}

func TestDominantArray_NoArrays_ReturnsFalse(t *testing.T) {
	data := map[string]any{
		"name":  "test",
		"count": 5,
	}

	_, _, ok := dominantArray(data)
	assert.False(t, ok)
}

func TestDominantArray_ScalarArray_Ignored(t *testing.T) {
	data := map[string]any{
		"tags": []any{"a", "b", "c"},
	}

	_, _, ok := dominantArray(data)
	assert.False(t, ok, "arrays of scalars should not be treated as dominant")
}

func TestDominantArray_EmptyMap(t *testing.T) {
	_, _, ok := dominantArray(map[string]any{})
	assert.False(t, ok)
}

func TestDominantArray_NotAMap(t *testing.T) {
	_, _, ok := dominantArray([]any{"a", "b"})
	assert.False(t, ok)
}

func TestDominantArray_NilData(t *testing.T) {
	_, _, ok := dominantArray(nil)
	assert.False(t, ok)
}

func TestOutputOptions_Write_TextFormat_DominantArray(t *testing.T) {
	out := &bytes.Buffer{}
	ioStreams := &terminal.IOStreams{Out: out}

	opts := NewOutputOptions(ioStreams)
	opts.Format = OutputFormatText

	data := map[string]any{
		"file":       "solution.yaml",
		"errorCount": float64(2),
		"findings": []any{
			map[string]any{"severity": "error", "message": "bad field"},
			map[string]any{"severity": "warning", "message": "unused resolver"},
		},
	}

	err := opts.Write(data)
	require.NoError(t, err)

	output := out.String()
	// Summary line should contain the scalar fields
	assert.Contains(t, output, "errorCount=2")
	assert.Contains(t, output, "file=solution.yaml")
	// Columnar table should contain finding data
	assert.Contains(t, output, "error")
	assert.Contains(t, output, "bad field")
	assert.Contains(t, output, "warning")
	assert.Contains(t, output, "unused resolver")
}

func TestWriteSummaryLine(t *testing.T) {
	out := &bytes.Buffer{}
	summary := map[string]any{
		"file":       "test.yaml",
		"errorCount": 3,
		"nested":     map[string]any{"skip": true},
	}

	writeSummaryLine(out, summary)
	output := out.String()

	assert.Contains(t, output, "errorCount=3")
	assert.Contains(t, output, "file=test.yaml")
	assert.NotContains(t, output, "nested", "non-scalar fields should be skipped")
}

func TestOutputOptions_Write_CSV(t *testing.T) {
	out := &bytes.Buffer{}
	ioStreams := &terminal.IOStreams{Out: out}

	opts := NewOutputOptions(ioStreams)
	opts.Format = OutputFormatCSV

	data := []map[string]any{
		{"name": "alice", "age": 30},
		{"name": "bob", "age": 25},
	}

	err := opts.Write(data)
	require.NoError(t, err)

	lines := out.String()
	assert.Contains(t, lines, "age")
	assert.Contains(t, lines, "name")
	assert.Contains(t, lines, "alice")
	assert.Contains(t, lines, "bob")
}

func TestOutputOptions_Write_CSV_SingleMap(t *testing.T) {
	out := &bytes.Buffer{}
	ioStreams := &terminal.IOStreams{Out: out}

	opts := NewOutputOptions(ioStreams)
	opts.Format = OutputFormatCSV

	data := map[string]any{"name": "alice", "role": "admin"}
	err := opts.Write(data)
	require.NoError(t, err)

	lines := out.String()
	assert.Contains(t, lines, "name")
	assert.Contains(t, lines, "alice")
}

func TestOutputOptions_Write_CSV_Empty(t *testing.T) {
	out := &bytes.Buffer{}
	ioStreams := &terminal.IOStreams{Out: out}

	opts := NewOutputOptions(ioStreams)
	opts.Format = OutputFormatCSV

	data := []any{}
	err := opts.Write(data)
	require.NoError(t, err)
	assert.Empty(t, out.String())
}

func TestOutputOptions_Write_CSV_ColumnOrder(t *testing.T) {
	out := &bytes.Buffer{}
	ioStreams := &terminal.IOStreams{Out: out}

	opts := NewOutputOptions(ioStreams)
	opts.Format = OutputFormatCSV
	opts.ColumnOrder = []string{"name", "age"}

	data := []map[string]any{{"age": 30, "name": "alice"}}
	err := opts.Write(data)
	require.NoError(t, err)

	lines := out.String()
	headerEnd := lines[:len("name,age")]
	assert.Equal(t, "name,age", headerEnd)
}

func TestOutputOptions_Write_CSV_ScalarSlice(t *testing.T) {
	out := &bytes.Buffer{}
	ioStreams := &terminal.IOStreams{Out: out}

	opts := NewOutputOptions(ioStreams)
	opts.Format = OutputFormatCSV

	data := []any{"foo", "bar", "baz"}
	err := opts.Write(data)
	require.NoError(t, err)

	lines := out.String()
	assert.Contains(t, lines, "foo")
	assert.Contains(t, lines, "bar")
	assert.Contains(t, lines, "baz")
}

func TestOutputOptions_Write_CSV_ScalarValue(t *testing.T) {
	out := &bytes.Buffer{}
	ioStreams := &terminal.IOStreams{Out: out}

	opts := NewOutputOptions(ioStreams)
	opts.Format = OutputFormatCSV

	err := opts.Write("hello")
	require.NoError(t, err)
	assert.Equal(t, "hello\n", out.String())
}

func TestOutputOptions_Write_TOML(t *testing.T) {
	out := &bytes.Buffer{}
	ioStreams := &terminal.IOStreams{Out: out}

	opts := NewOutputOptions(ioStreams)
	opts.Format = OutputFormatTOML

	data := map[string]any{"name": "alice", "role": "admin"}
	err := opts.Write(data)
	require.NoError(t, err)

	output := out.String()
	assert.Contains(t, output, "name = 'alice'")
	assert.Contains(t, output, "role = 'admin'")
}

func TestOutputOptions_Write_TOML_Nested(t *testing.T) {
	out := &bytes.Buffer{}
	ioStreams := &terminal.IOStreams{Out: out}

	opts := NewOutputOptions(ioStreams)
	opts.Format = OutputFormatTOML

	data := map[string]any{
		"name": "test",
		"settings": map[string]any{
			"verbose": true,
			"timeout": 30,
		},
	}
	err := opts.Write(data)
	require.NoError(t, err)

	output := out.String()
	assert.Contains(t, output, "name = 'test'")
	assert.Contains(t, output, "[settings]")
	assert.Contains(t, output, "verbose = true")
	assert.Contains(t, output, "timeout = 30")
}

func TestParseOutputFormat_CSV(t *testing.T) {
	format, ok := ParseOutputFormat("csv")
	assert.True(t, ok)
	assert.Equal(t, OutputFormatCSV, format)
}

func TestParseOutputFormat_TOML(t *testing.T) {
	format, ok := ParseOutputFormat("toml")
	assert.True(t, ok)
	assert.Equal(t, OutputFormatTOML, format)
}

func TestIsStructuredFormat_CSV(t *testing.T) {
	assert.True(t, IsStructuredFormat(OutputFormatCSV))
}

func TestIsStructuredFormat_TOML(t *testing.T) {
	assert.True(t, IsStructuredFormat(OutputFormatTOML))
}

func TestOutputOptions_Write_TypedStructSlice_CSV_TOML_Expression(t *testing.T) {
	t.Parallel()

	type row struct {
		Name        string `json:"name" yaml:"name"`
		DisplayName string `json:"displayName,omitempty" yaml:"displayName,omitempty"`
		Secret      string `json:"secret,omitempty" yaml:"secret,omitempty"`
	}
	rows := []row{
		{Name: "quay", DisplayName: "Quay.io", Secret: "***REDACTED***"},
	}

	t.Run("CSV uses json tag headers instead of fmt.Sprintf dump", func(t *testing.T) {
		t.Parallel()
		out := &bytes.Buffer{}
		opts := NewOutputOptions(&terminal.IOStreams{Out: out})
		opts.Format = OutputFormatCSV
		require.NoError(t, opts.Write(rows))
		assert.Contains(t, out.String(), "displayName,name,secret\n")
		assert.Contains(t, out.String(), "Quay.io,quay,***REDACTED***\n")
	})

	t.Run("CSV empty typed slice emits empty output", func(t *testing.T) {
		t.Parallel()
		out := &bytes.Buffer{}
		opts := NewOutputOptions(&terminal.IOStreams{Out: out})
		opts.Format = OutputFormatCSV
		require.NoError(t, opts.Write([]row{}))
		assert.Empty(t, out.String())
	})

	t.Run("TOML uses json tag keys and honors omitempty", func(t *testing.T) {
		t.Parallel()
		out := &bytes.Buffer{}
		opts := NewOutputOptions(&terminal.IOStreams{Out: out})
		opts.Format = OutputFormatTOML
		require.NoError(t, opts.Write([]row{{Name: "quay"}}))
		assert.Contains(t, out.String(), "name = 'quay'")
		assert.NotContains(t, out.String(), "DisplayName")
		assert.NotContains(t, out.String(), "Secret")
	})

	t.Run("JSON with CEL expression evaluates over typed struct slice", func(t *testing.T) {
		t.Parallel()
		out := &bytes.Buffer{}
		opts := NewOutputOptions(&terminal.IOStreams{Out: out})
		opts.Format = OutputFormatJSON
		opts.Expression = "_[0].displayName"
		require.NoError(t, opts.Write(rows))
		assert.Equal(t, "\"Quay.io\"\n", out.String())
	})

	t.Run("preserves integral-valued float64/float32 and int64 numeric kinds for CEL and TOML", func(t *testing.T) {
		t.Parallel()
		type embeddedMetrics struct {
			Weight float32 `json:"weight"`
		}
		type metricRow struct {
			embeddedMetrics
			Name  string  `json:"name"`
			Ratio float64 `json:"ratio"`
			Count int64   `json:"count"`
			Port  uint16  `json:"port"`
		}
		items := []metricRow{
			{
				embeddedMetrics: embeddedMetrics{Weight: 2.0},
				Name:            "alpha",
				Ratio:           1.0,
				Count:           42,
				Port:            8400,
			},
			{
				embeddedMetrics: embeddedMetrics{Weight: 2.5},
				Name:            "beta",
				Ratio:           1.5,
				Count:           100,
				Port:            8443,
			},
		}

		normalized, err := normalizeForStructured(items)
		require.NoError(t, err)
		normSlice, ok := normalized.([]any)
		require.True(t, ok)
		require.Len(t, normSlice, 2)
		firstMap, ok := normSlice[0].(map[string]any)
		require.True(t, ok)
		assert.IsType(t, float64(0), firstMap["ratio"], "integral-valued float64(1.0) must remain float64")
		assert.IsType(t, float64(0), firstMap["weight"], "integral-valued float32(2.0) must normalize to float64")
		assert.IsType(t, int64(0), firstMap["count"], "int64 field must remain int64")
		assert.IsType(t, int64(0), firstMap["port"], "uint16 field must normalize to int64")

		// CEL float arithmetic on integral-valued float64(1.0) must succeed.
		floatOut := &bytes.Buffer{}
		floatOpts := NewOutputOptions(&terminal.IOStreams{Out: floatOut})
		floatOpts.Format = OutputFormatJSON
		floatOpts.Expression = "_[0].ratio + 0.5"
		require.NoError(t, floatOpts.Write(items))
		assert.Equal(t, "1.5\n", floatOut.String())

		// CEL int64 arithmetic on int64 field must succeed.
		intOut := &bytes.Buffer{}
		intOpts := NewOutputOptions(&terminal.IOStreams{Out: intOut})
		intOpts.Format = OutputFormatJSON
		intOpts.Expression = "_[0].count + 8"
		require.NoError(t, intOpts.Write(items))
		assert.Equal(t, "50\n", intOut.String())

		// TOML serialization keeps consistent numeric types across integral and fractional float rows.
		tomlOut := &bytes.Buffer{}
		tomlOpts := NewOutputOptions(&terminal.IOStreams{Out: tomlOut})
		tomlOpts.Format = OutputFormatTOML
		require.NoError(t, tomlOpts.Write(items))
		assert.Contains(t, tomlOut.String(), "count = 42")
		assert.Contains(t, tomlOut.String(), "ratio = 1.0")
		assert.Contains(t, tomlOut.String(), "ratio = 1.5")

		// Competing promoted fields across embedded depths and tag precedence:
		// First{Deep{Ratio float64 `json:"ratio"`}} (depth 2) vs Second{Ratio int64 `json:"ratio"`} (depth 1),
		// plus untagged vs tagged at the same depth (UntaggedVal float64 vs TaggedVal int64 `json:"UntaggedVal"`).
		type deepFloat struct {
			Ratio float64 `json:"ratio"`
		}
		type firstEmbed struct {
			deepFloat
			UntaggedVal float64
		}
		type secondEmbed struct {
			Ratio     int64 `json:"ratio"`
			TaggedVal int64 `json:"UntaggedVal"`
		}
		type competingRow struct {
			firstEmbed
			secondEmbed
		}
		competing := []competingRow{
			{
				firstEmbed:  firstEmbed{deepFloat: deepFloat{Ratio: 1.0}, UntaggedVal: 2.0},
				secondEmbed: secondEmbed{Ratio: 42, TaggedVal: 99},
			},
		}

		compOut := &bytes.Buffer{}
		compOpts := NewOutputOptions(&terminal.IOStreams{Out: compOut})
		compOpts.Format = OutputFormatJSON
		compOpts.Expression = "_[0].ratio + 8"
		require.NoError(t, compOpts.Write(competing))
		assert.Equal(t, "50\n", compOut.String(), "shallower embedded int64 field must win over deeper embedded float64 field")

		tagOut := &bytes.Buffer{}
		tagOpts := NewOutputOptions(&terminal.IOStreams{Out: tagOut})
		tagOpts.Format = OutputFormatJSON
		tagOpts.Expression = "_[0].UntaggedVal + 1"
		require.NoError(t, tagOpts.Write(competing))
		assert.Equal(t, "100\n", tagOut.String(), "tagged embedded int64 field must win over untagged float64 field at the same depth")
	})
}

func BenchmarkOutputOptions_Write_CSV(b *testing.B) {
	data := []map[string]any{
		{"name": "alice", "age": 30, "role": "admin"},
		{"name": "bob", "age": 25, "role": "user"},
	}
	b.ReportAllocs()
	b.ResetTimer()

	for b.Loop() {
		out := &bytes.Buffer{}
		ioStreams := &terminal.IOStreams{Out: out}
		opts := NewOutputOptions(ioStreams)
		opts.Format = OutputFormatCSV
		_ = opts.Write(data)
	}
}

func BenchmarkOutputOptions_Write_TOML(b *testing.B) {
	data := map[string]any{
		"name": "alice",
		"age":  30,
		"settings": map[string]any{
			"verbose": true,
		},
	}
	b.ReportAllocs()
	b.ResetTimer()

	for b.Loop() {
		out := &bytes.Buffer{}
		ioStreams := &terminal.IOStreams{Out: out}
		opts := NewOutputOptions(ioStreams)
		opts.Format = OutputFormatTOML
		_ = opts.Write(data)
	}
}

func TestCountDataColumns(t *testing.T) {
	tests := []struct {
		name     string
		data     any
		expected int
	}{
		{"nil", nil, 0},
		{"scalar", "hello", 0},
		{"empty slice", []any{}, 0},
		{"map", map[string]any{"a": 1, "b": 2, "c": 3}, 3},
		{"slice of maps", []any{
			map[string]any{"a": 1, "b": 2},
			map[string]any{"a": 3, "b": 4},
		}, 2},
		{"slice of non-maps", []any{1, 2, 3}, 0},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.expected, countDataColumns(tc.data))
		})
	}
}

func TestFilterSliceWhere(t *testing.T) {
	t.Parallel()

	type row struct {
		Name    string
		Enabled bool
	}

	items := []row{
		{Name: "alpha", Enabled: true},
		{Name: "beta", Enabled: false},
	}

	t.Run("empty where returns original slice", func(t *testing.T) {
		t.Parallel()
		got, err := FilterSliceWhere("", items, nil)
		require.NoError(t, err)
		assert.Equal(t, items, got)
	})

	t.Run("nil project filters items directly", func(t *testing.T) {
		t.Parallel()
		maps := []map[string]any{
			{"name": "a", "ok": true},
			{"name": "b", "ok": false},
		}
		got, err := FilterSliceWhere("_.ok == true", maps, nil)
		require.NoError(t, err)
		require.Len(t, got, 1)
		assert.Equal(t, "a", got[0]["name"])
	})

	t.Run("project function maps typed items for CEL evaluation", func(t *testing.T) {
		t.Parallel()
		got, err := FilterSliceWhere(`_.name == "alpha" && _.enabled`, items, func(r row) any {
			return map[string]any{"name": r.Name, "enabled": r.Enabled}
		})
		require.NoError(t, err)
		require.Len(t, got, 1)
		assert.Equal(t, "alpha", got[0].Name)
	})

	t.Run("zero matches returns non-nil empty slice", func(t *testing.T) {
		t.Parallel()
		got, err := FilterSliceWhere(`_.name == "none"`, items, func(r row) any {
			return map[string]any{"name": r.Name}
		})
		require.NoError(t, err)
		assert.NotNil(t, got)
		assert.Empty(t, got)
	})

	t.Run("empty input still validates CEL syntax and boolean return type", func(t *testing.T) {
		t.Parallel()
		_, err := FilterSliceWhere("invalid(((", []row{}, nil)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "where filter failed")

		_, err = FilterSliceWhere("123", []row{}, nil)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "where filter failed")
	})
}

func TestWriteText_FallsBackToListWhenTooManyColumns(t *testing.T) {
	// Create data with many columns -- enough that 80 / (cols+1) < minColumnWidth
	row := make(map[string]any)
	for i := range 20 {
		row[fmt.Sprintf("column_%02d", i)] = fmt.Sprintf("value_%d", i)
	}
	data := []any{row}

	out := &bytes.Buffer{}
	ioStreams := &terminal.IOStreams{Out: out}
	opts := NewOutputOptions(ioStreams)

	err := opts.writeText(data)
	require.NoError(t, err)

	output := out.String()
	// With 20 columns and 80 char width, avg is 80/21 ≈ 3 < minColumnWidth(10),
	// so it should render as a list (vertical key: value), not a table (horizontal headers).
	// List format uses "key: value" lines, not padded header rows.
	assert.Contains(t, output, "column_00")
	// A table would have all column headers on a single line; list format would not.
	lines := strings.Split(output, "\n")
	// First non-empty line should not contain all 20 column names (that's a table header)
	firstLine := ""
	for _, l := range lines {
		if strings.TrimSpace(l) != "" {
			firstLine = l
			break
		}
	}
	// In list format, the first line should not have more than a few column names
	colCount := 0
	for i := range 20 {
		if strings.Contains(firstLine, fmt.Sprintf("column_%02d", i)) {
			colCount++
		}
	}
	assert.Less(t, colCount, 5, "expected list format (few columns per line), got table-like output")
}

func TestWriteYAML_MultilineStrings(t *testing.T) {
	data := map[string]any{
		"description": "line1\nline2\nline3",
		"name":        "simple",
	}

	out := &bytes.Buffer{}
	ioStreams := &terminal.IOStreams{Out: out}
	opts := NewOutputOptions(ioStreams)

	err := opts.writeYAML(data)
	require.NoError(t, err)

	output := out.String()
	// yaml.Marshal natively renders strings with real newlines as block scalars.
	assert.Contains(t, output, "line1\n")
	assert.Contains(t, output, "line2\n")
}

func TestHasNestedValues(t *testing.T) {
	tests := []struct {
		name     string
		data     any
		expected bool
	}{
		{"nil", nil, false},
		{"scalar", "hello", false},
		{"flat map", map[string]any{"a": 1, "b": "two"}, false},
		{"map with nested map", map[string]any{"a": 1, "nested": map[string]any{"x": 1}}, true},
		{"map with nested slice", map[string]any{"a": 1, "items": []any{1, 2}}, true},
		{"slice of flat maps", []any{map[string]any{"a": 1, "b": 2}}, false},
		{"slice of nested maps", []any{map[string]any{"a": 1, "nested": map[string]any{"x": 1}}}, true},
		{"empty slice", []any{}, false},
		{"slice of non-maps", []any{1, 2}, false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.expected, hasNestedValues(tc.data))
		})
	}
}

func TestWriteText_ReplacesUnicodeBoxDrawingWhenPiped(t *testing.T) {
	// Use a bytes.Buffer (not *os.File), which IsTerminal treats as non-TTY.
	data := []any{
		map[string]any{"name": "alice", "age": 30},
		map[string]any{"name": "bob", "age": 25},
	}

	out := &bytes.Buffer{}
	ioStreams := &terminal.IOStreams{Out: out}
	opts := NewOutputOptions(ioStreams)

	err := opts.writeText(data)
	require.NoError(t, err)

	output := out.String()
	// Non-TTY output should not contain Unicode box-drawing characters
	assert.NotContains(t, output, "─", "piped output should use ASCII dashes, not Unicode box-drawing")
	// Should still contain the separator line (as ASCII dashes)
	assert.Contains(t, output, "---")
}

func TestWriteText_FallsBackToListForNestedValuesWhenPiped(t *testing.T) {
	// Data with nested objects — piped output should use list format
	data := []any{
		map[string]any{
			"name":    "myapp",
			"version": map[string]any{"major": 1, "minor": 2},
		},
	}

	out := &bytes.Buffer{}
	ioStreams := &terminal.IOStreams{Out: out}
	opts := NewOutputOptions(ioStreams)

	err := opts.writeText(data)
	require.NoError(t, err)

	output := out.String()
	// List format renders key: value vertically, not as a columnar table.
	// The output should contain the nested fields expanded, not truncated JSON.
	assert.NotContains(t, output, "...", "nested values should not be truncated")
	assert.Contains(t, output, "name")
	assert.Contains(t, output, "myapp")
}

func TestNormalizeSliceKeys(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		input    any
		expected any
	}{
		{
			name:     "non-slice passthrough",
			input:    map[string]any{"a": 1},
			expected: map[string]any{"a": 1},
		},
		{
			name:     "single element passthrough",
			input:    []any{map[string]any{"a": 1}},
			expected: []any{map[string]any{"a": 1}},
		},
		{
			name: "pads missing keys with empty string",
			input: []any{
				map[string]any{"a": 1, "b": 2},
				map[string]any{"a": 3, "c": 4},
			},
			expected: []any{
				map[string]any{"a": 1, "b": 2, "c": ""},
				map[string]any{"a": 3, "b": "", "c": 4},
			},
		},
		{
			name: "already homogeneous unchanged",
			input: []any{
				map[string]any{"x": 1, "y": 2},
				map[string]any{"x": 3, "y": 4},
			},
			expected: []any{
				map[string]any{"x": 1, "y": 2},
				map[string]any{"x": 3, "y": 4},
			},
		},
		{
			name:     "mixed types passthrough",
			input:    []any{"str", 42},
			expected: []any{"str", 42},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			result := normalizeSliceKeys(tt.input)
			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestNormalizeSliceKeys_DoesNotMutateInput(t *testing.T) {
	t.Parallel()

	original := []any{
		map[string]any{"a": 1, "b": 2},
		map[string]any{"a": 3, "c": 4},
	}

	result := normalizeSliceKeys(original)

	// Original maps must be unmodified.
	assert.Equal(t, map[string]any{"a": 1, "b": 2}, original[0])
	assert.Equal(t, map[string]any{"a": 3, "c": 4}, original[1])

	// Result should have padded copies.
	resultSlice, ok := result.([]any)
	require.True(t, ok)
	assert.Equal(t, map[string]any{"a": 1, "b": 2, "c": ""}, resultSlice[0])
	assert.Equal(t, map[string]any{"a": 3, "b": "", "c": 4}, resultSlice[1])
}

func TestOutputOptions_GroupBySummaryCardAndPlan(t *testing.T) {
	t.Parallel()

	t.Run("grouped table with summary footer omits footer in json", func(t *testing.T) {
		t.Parallel()
		rows := []map[string]any{
			{"group": "alpha", "name": "one", "status": "ok"},
			{"group": "beta", "name": "two", "status": "warn"},
		}
		var out bytes.Buffer
		opts := NewOutputOptions(&terminal.IOStreams{Out: &out})
		WithOutputGroupBy("group")(opts)
		WithOutputSummaryFooter("2 checks complete")(opts)
		WithOutputColumnOrder([]string{"name", "status"})(opts)
		require.NoError(t, opts.Write(rows))
		rendered := out.String()
		assert.Contains(t, rendered, "-- alpha")
		assert.Contains(t, rendered, "-- beta")
		assert.Contains(t, rendered, "2 checks complete")

		out.Reset()
		WithOutputFormat(OutputFormatJSON)(opts)
		require.NoError(t, opts.Write(rows))
		assert.NotContains(t, out.String(), "2 checks complete")
		var decoded []map[string]any
		require.NoError(t, json.Unmarshal(out.Bytes(), &decoded))
		assert.Len(t, decoded, 2)
	})

	t.Run("detail schema renders card in auto mode", func(t *testing.T) {
		t.Parallel()
		schema := []byte(`{
			"type": "object",
			"x-kvx-detail": {
				"titleField": "name",
				"sections": [
					{ "title": "Summary", "fields": ["summary"], "layout": "paragraph" }
				]
			}
		}`)
		var out bytes.Buffer
		opts := NewOutputOptions(&terminal.IOStreams{Out: &out})
		WithOutputDisplaySchemaJSON(schema)(opts)
		WithOutputSummaryFooter("card footer")(opts)
		require.NoError(t, opts.Write(map[string]any{"name": "demo", "summary": "Hello card"}))
		rendered := out.String()
		assert.Contains(t, rendered, "demo")
		assert.Contains(t, rendered, "Hello card")
		assert.Contains(t, rendered, "card footer")
	})

	t.Run("plan schema renders phased plan in auto mode", func(t *testing.T) {
		t.Parallel()
		schema := []byte(`{
			"type": "object",
			"x-kvx-plan": {
				"actionsField": "actions",
				"idField": "name",
				"summaryField": "wouldDo",
				"phaseField": "phase"
			}
		}`)
		var out bytes.Buffer
		opts := NewOutputOptions(&terminal.IOStreams{Out: &out})
		WithOutputDisplaySchemaJSON(schema)(opts)
		WithOutputSummaryFooter("plan footer")(opts)
		require.NoError(t, opts.Write(map[string]any{
			"actions": []any{
				map[string]any{"name": "build", "phase": 1, "wouldDo": "Compile binary"},
			},
		}))
		rendered := out.String()
		assert.Contains(t, rendered, "Phase 1")
		assert.Contains(t, rendered, "build")
		assert.Contains(t, rendered, "Compile binary")
		assert.Contains(t, rendered, "plan footer")
	})

	t.Run("expression bypasses root detail schema, groupBy, and summaryFooter", func(t *testing.T) {
		t.Parallel()
		schema := []byte(`{
			"type": "array",
			"x-kvx-collectionTitle": "Providers",
			"x-kvx-groupBy": "group",
			"x-kvx-list": {"titleField": "name"},
			"x-kvx-detail": {
				"titleField": "name",
				"sections": [{"title": "Info", "fields": ["name"], "layout": "paragraph"}]
			}
		}`)
		var out bytes.Buffer
		opts := NewOutputOptions(&terminal.IOStreams{Out: &out})
		WithOutputDisplaySchemaJSON(schema)(opts)
		WithOutputGroupBy("group")(opts)
		WithOutputSummaryFooter("pre-expression summary")(opts)
		WithOutputExpression(`{"count": size(_)}`)(opts)
		require.NoError(t, opts.Write([]map[string]any{{"group": "a", "name": "one"}}))
		rendered := out.String()
		assert.Contains(t, rendered, "count")
		assert.NotContains(t, rendered, "Providers")
		assert.NotContains(t, rendered, "pre-expression summary")
	})

	t.Run("detail schema falls back cleanly on non-map input and list format honors groupBy and summaryFooter", func(t *testing.T) {
		t.Parallel()
		detailSchema := []byte(`{
			"type": "object",
			"x-kvx-detail": {
				"titleField": "name",
				"sections": [{"title": "Summary", "fields": ["summary"], "layout": "paragraph"}]
			}
		}`)
		var nonMapOut bytes.Buffer
		opts := NewOutputOptions(&terminal.IOStreams{Out: &nonMapOut})
		WithOutputDisplaySchemaJSON(detailSchema)(opts)
		require.NoError(t, opts.Write([]map[string]any{{"name": "row1", "summary": "val1"}}))
		assert.Contains(t, nonMapOut.String(), "row1")

		var listOut bytes.Buffer
		listOpts := NewOutputOptions(&terminal.IOStreams{Out: &listOut})
		WithOutputFormat(OutputFormatList)(listOpts)
		WithOutputGroupBy("group")(listOpts)
		WithOutputSummaryFooter("list footer")(listOpts)
		require.NoError(t, listOpts.Write([]map[string]any{
			{"group": "g1", "name": "alpha"},
			{"group": "g2", "name": "beta"},
		}))
		assert.Contains(t, listOut.String(), "alpha")
		assert.Contains(t, listOut.String(), "list footer")
	})
}

func TestOutputOptions_Write_AutoNestedMapRendersTreeAndOmitEmpty(t *testing.T) {
	t.Parallel()

	nested := map[string]any{
		"settings": map[string]any{
			"defaultCatalog": "local",
			"noColor":        false,
		},
		"emptySection": map[string]any{},
		"nestedEmpty":  map[string]any{"child": map[string]any{}},
	}

	t.Run("non-TTY auto renders FormatTree for nested map", func(t *testing.T) {
		t.Parallel()
		out := &bytes.Buffer{}
		opts := NewOutputOptions(&terminal.IOStreams{Out: out})
		opts.Format = OutputFormatAuto

		require.NoError(t, opts.Write(nested))
		got := out.String()
		assert.Contains(t, got, "├──")
		assert.Contains(t, got, "defaultCatalog: local")
		assert.Contains(t, got, "emptySection: {}")
		assert.NotContains(t, got, `"defaultCatalog"`, "tree output must not serialize nested maps as JSON blobs")
	})

	t.Run("non-TTY auto with OmitEmpty elides empty sections", func(t *testing.T) {
		t.Parallel()
		out := &bytes.Buffer{}
		opts := NewOutputOptions(&terminal.IOStreams{Out: out})
		opts.Format = OutputFormatAuto
		WithOutputOmitEmpty(true)(opts)

		require.NoError(t, opts.Write(nested))
		got := out.String()
		assert.Contains(t, got, "defaultCatalog: local")
		assert.Contains(t, got, "noColor: false")
		assert.NotContains(t, got, "emptySection")
		assert.NotContains(t, got, "nestedEmpty")
	})

	t.Run("structured JSON retains empty sections even with OmitEmpty", func(t *testing.T) {
		t.Parallel()
		out := &bytes.Buffer{}
		opts := NewOutputOptions(&terminal.IOStreams{Out: out})
		opts.Format = OutputFormatJSON
		WithOutputOmitEmpty(true)(opts)

		require.NoError(t, opts.Write(nested))
		got := out.String()
		assert.Contains(t, got, `"emptySection": {}`)
		assert.Contains(t, got, `"nestedEmpty"`)
	})

	t.Run("flat map remains 2-column table in auto mode", func(t *testing.T) {
		t.Parallel()
		out := &bytes.Buffer{}
		opts := NewOutputOptions(&terminal.IOStreams{Out: out})
		opts.Format = OutputFormatAuto

		require.NoError(t, opts.Write(map[string]any{"host": "localhost", "port": 5432}))
		got := out.String()
		assert.NotContains(t, got, "├──")
		assert.Contains(t, got, "host")
		assert.Contains(t, got, "localhost")
	})

	t.Run("explicit table layout forces table on nested map via View", func(t *testing.T) {
		t.Parallel()
		out := &bytes.Buffer{}
		require.NoError(t, View(nested, WithIO(strings.NewReader(""), out), WithNoColor(true), WithLayout("table"), WithDimensions(100, 24)))
		got := out.String()
		assert.Contains(t, got, "KEY")
		assert.NotContains(t, got, "├──")
	})

	t.Run("auto layout renders tree on nested map via View", func(t *testing.T) {
		t.Parallel()
		out := &bytes.Buffer{}
		require.NoError(t, View(nested, WithIO(strings.NewReader(""), out), WithNoColor(true), WithLayout("auto"), WithOmitEmpty(true), WithDimensions(100, 24)))
		got := out.String()
		assert.Contains(t, got, "defaultCatalog: local")
		assert.NotContains(t, got, "emptySection")
	})

	t.Run("piped typed map slice with long nested value falls back to list without truncating", func(t *testing.T) {
		t.Parallel()
		longEndpoint := "https://very-long-service-endpoint.internal.example.com/v2/clusters/prod-us-east-1/deployments/primary"
		typedRows := []map[string]any{
			{
				"key": "cluster_config",
				"value": map[string]any{
					"endpoint": longEndpoint,
					"region":   "us-east-1",
				},
			},
		}
		out := &bytes.Buffer{}
		opts := NewOutputOptions(&terminal.IOStreams{Out: out})
		opts.Format = OutputFormatAuto

		require.NoError(t, opts.Write(typedRows))
		got := out.String()
		assert.Contains(t, got, longEndpoint, "long nested value in typed []map[string]any must not be truncated into a table cell")
	})

	t.Run("piped native map with typed child preserves int64 precision and CEL integer checks", func(t *testing.T) {
		t.Parallel()
		data := map[string]any{
			"count": int64(9007199254740993),
			"tags":  []string{"a"},
		}
		out := &bytes.Buffer{}
		opts := NewOutputOptions(&terminal.IOStreams{Out: out})
		opts.Format = OutputFormatAuto
		require.NoError(t, opts.Write(data))
		assert.Contains(t, out.String(), "9007199254740993")

		celOut := &bytes.Buffer{}
		celOpts := NewOutputOptions(&terminal.IOStreams{Out: celOut})
		celOpts.Format = OutputFormatAuto
		celOpts.Expression = "_.count == 9007199254740993"
		require.NoError(t, celOpts.Write(data))
		assert.Equal(t, "true\n", celOut.String())
	})

	t.Run("non-string-key maps render cleanly and preserve colliding distinct keys", func(t *testing.T) {
		t.Parallel()
		out := &bytes.Buffer{}
		opts := NewOutputOptions(&terminal.IOStreams{Out: out})
		opts.Format = OutputFormatAuto
		require.NoError(t, opts.Write(map[any]any{int64(80): "http"}))
		assert.Contains(t, out.String(), "80")
		assert.Contains(t, out.String(), "http")

		collidingOut := &bytes.Buffer{}
		collidingOpts := NewOutputOptions(&terminal.IOStreams{Out: collidingOut})
		collidingOpts.Format = OutputFormatAuto
		require.NoError(t, collidingOpts.Write(map[any]any{
			int64(80):    "int-port",
			"80":         "str-port",
			"80 (int64)": "literal-port",
		}))
		got := collidingOut.String()
		assert.Contains(t, got, "int-port")
		assert.Contains(t, got, "str-port")
		assert.Contains(t, got, "literal-port")
	})

	t.Run("piped OutputFormatList renders vertical list without unwrapping dominant array into a table", func(t *testing.T) {
		t.Parallel()
		longProfile := "work / api.prod-us-east-1-cluster.internal.example.com:6443 (active)"
		doc := map[string]any{
			"summary": "1/1 authenticated",
			"handlers": []map[string]any{
				{
					"handler": "openshift",
					"profile": longProfile,
					"status":  "authenticated",
				},
			},
		}
		out := &bytes.Buffer{}
		opts := NewOutputOptions(&terminal.IOStreams{Out: out})
		opts.Format = OutputFormatList
		require.NoError(t, opts.Write(doc))
		got := out.String()
		assert.Contains(t, got, longProfile)
		assert.Contains(t, got, "authenticated")
		assert.NotContains(t, got, "---", "list format must not render a columnar table separator")
	})

	t.Run("cyclic maps and slices return errors without stack overflow while shared DAG maps succeed", func(t *testing.T) {
		t.Parallel()

		cyclicMap := map[string]any{}
		cyclicMap["self"] = cyclicMap
		out1 := &bytes.Buffer{}
		opts1 := NewOutputOptions(&terminal.IOStreams{Out: out1})
		opts1.Format = OutputFormatAuto
		require.ErrorIs(t, opts1.Write(cyclicMap), errCyclicData)
		require.ErrorIs(t, View(cyclicMap, WithIO(strings.NewReader(""), &bytes.Buffer{}), WithNoColor(true)), errCyclicData)

		cyclicAnyMap := map[any]any{}
		cyclicAnyMap[1] = cyclicAnyMap
		out2 := &bytes.Buffer{}
		opts2 := NewOutputOptions(&terminal.IOStreams{Out: out2})
		opts2.Format = OutputFormatAuto
		require.ErrorIs(t, opts2.Write(cyclicAnyMap), errCyclicData)
		require.ErrorIs(t, View(cyclicAnyMap, WithIO(strings.NewReader(""), &bytes.Buffer{}), WithNoColor(true)), errCyclicData)

		cyclicSlice := make([]any, 1)
		cyclicSlice[0] = cyclicSlice
		out3 := &bytes.Buffer{}
		opts3 := NewOutputOptions(&terminal.IOStreams{Out: out3})
		opts3.Format = OutputFormatAuto
		require.ErrorIs(t, opts3.Write(cyclicSlice), errCyclicData)
		require.ErrorIs(t, View(cyclicSlice, WithIO(strings.NewReader(""), &bytes.Buffer{}), WithNoColor(true)), errCyclicData)

		shared := map[string]any{"k": "v"}
		dag := map[string]any{"a": shared, "b": shared}
		out4 := &bytes.Buffer{}
		opts4 := NewOutputOptions(&terminal.IOStreams{Out: out4})
		opts4.Format = OutputFormatAuto
		require.NoError(t, opts4.Write(dag))
		assert.Contains(t, out4.String(), "k: v")

		// Deep multi-level diamond DAG (2^30 paths without memoization) with a
		// typed []string leaf must normalize and project a scalar in linear time
		// without exponential JSON expansion.
		typedLeaf := map[string]any{"tags": []string{"alpha", "beta"}, "count": int64(9007199254740993)}
		deepTypedDAG := typedLeaf
		for range 30 {
			deepTypedDAG = map[string]any{"left": deepTypedDAG, "right": deepTypedDAG}
		}
		deepRoot := map[string]any{"graph": deepTypedDAG, "title": "scalar-ok"}
		projOut := &bytes.Buffer{}
		projOpts := NewOutputOptions(&terminal.IOStreams{Out: projOut})
		projOpts.Format = OutputFormatAuto
		projOpts.Expression = "_.title"
		require.NoError(t, projOpts.Write(deepRoot))
		assert.Equal(t, "scalar-ok\n", projOut.String())

		nonStrLeaf := map[any]any{80: "http"}
		deepNonStr := map[string]any{"leaf": nonStrLeaf}
		for range 30 {
			deepNonStr = map[string]any{"left": deepNonStr, "right": deepNonStr}
		}
		normDeep, err := normalizeNonStringMaps(deepNonStr)
		require.NoError(t, err)
		assert.NotNil(t, normDeep)
	})

	t.Run("json.Number stays numeric for piped auto/text CEL expressions", func(t *testing.T) {
		t.Parallel()
		data := map[string]any{"count": json.Number("9007199254740993")}
		out := &bytes.Buffer{}
		opts := NewOutputOptions(&terminal.IOStreams{Out: out})
		opts.Format = OutputFormatAuto
		opts.Expression = "_.count + 1 == 9007199254740994"
		require.NoError(t, opts.Write(data))
		assert.Equal(t, "true\n", out.String())
	})

	t.Run("unexported embedded structs promote exported fields and ambiguous equal-depth fields are omitted", func(t *testing.T) {
		t.Parallel()
		type unexportedBase struct {
			Weight float32 `json:"weight"`
		}
		type embedA struct {
			Conflict string
			Tagged   string `json:"Chosen"`
		}
		type embedB struct {
			Conflict string
			Chosen   string // untagged at same depth: tagged embedA.Tagged dominates
		}
		type row struct {
			unexportedBase
			embedA
			embedB
			Name string `json:"name"`
		}

		out := &bytes.Buffer{}
		opts := NewOutputOptions(&terminal.IOStreams{Out: out})
		opts.Format = OutputFormatAuto
		require.NoError(t, opts.Write(row{
			unexportedBase: unexportedBase{Weight: 2.5},
			embedA:         embedA{Conflict: "a", Tagged: "winner"},
			embedB:         embedB{Conflict: "b", Chosen: "loser"},
			Name:           "alpha",
		}))
		got := out.String()
		assert.Contains(t, got, "weight")
		assert.Contains(t, got, "2.5")
		assert.Contains(t, got, "winner")
		assert.NotContains(t, got, "Conflict", "ambiguous equal-depth embedded fields must be omitted")
		assert.NotContains(t, got, "loser", "tagged embedded field must dominate untagged sibling at equal depth")
	})

	t.Run("omitempty retains zero structs while omitzero omits them in piped auto/text output", func(t *testing.T) {
		t.Parallel()
		type childStruct struct {
			Value string `json:"value"`
		}
		type holder struct {
			Keep   childStruct `json:"keep,omitempty"`
			Drop   childStruct `json:"drop,omitzero"`
			Status string      `json:"status"`
		}

		out := &bytes.Buffer{}
		opts := NewOutputOptions(&terminal.IOStreams{Out: out})
		opts.Format = OutputFormatAuto
		opts.Expression = `_.keep.value == "" && !("drop" in _)`
		require.NoError(t, opts.Write(holder{Status: "ok"}))
		assert.Equal(t, "true\n", out.String())
	})
}

func TestOutputOptions_WriteWithResult_DetailCardAndQuit(t *testing.T) {
	items := []map[string]any{
		{
			"name":        "hello-world",
			"description": "Minimal example solution",
			"content":     "apiVersion: scafctl.io/v1\nkind: Solution\nmetadata:\n  name: hello-world\n",
		},
	}
	ds := []byte(`{
		"type": "array",
		"x-kvx-list": { "titleField": "name", "subtitleField": "description" },
		"x-kvx-detail": {
			"titleField": "name",
			"sections": [
				{ "title": "Description", "fields": ["description"], "layout": "paragraph" },
				{ "title": "Solution", "fields": ["content"], "layout": "code" }
			]
		}
	}`)

	t.Run("p inside detail view returns PrintedToStdout true", func(t *testing.T) {
		origStdout := os.Stdout
		r, w, err := os.Pipe()
		require.NoError(t, err)
		os.Stdout = w
		t.Cleanup(func() {
			os.Stdout = origStdout
			_ = w.Close()
			_ = r.Close()
		})

		capturedCh := make(chan []byte, 1)
		readErrCh := make(chan error, 1)
		go func() {
			b, rErr := io.ReadAll(r)
			capturedCh <- b
			readErrCh <- rErr
		}()

		opts := NewOutputOptions(&terminal.IOStreams{In: io.NopCloser(bytes.NewReader(nil)), Out: &bytes.Buffer{}})
		opts.Interactive = true
		opts.NoColor = true
		opts.Width = 80
		opts.Height = 24
		opts.DisplaySchemaJSON = ds
		WithOutputStartKeys([]string{"<Enter>", "p"})(opts)
		WithOutputShellDialect(ShellDialectPowerShell)(opts)
		WithOutputProgramOptions(
			tea.WithoutRenderer(),
			tea.WithInput(bytes.NewReader(nil)),
		)(opts)
		assert.Equal(t, ShellDialectPowerShell, opts.ShellDialect)
		require.Len(t, opts.ProgramOptions, 2)

		res, writeErr := opts.WriteWithResult(items)
		require.NoError(t, w.Close())
		captured := <-capturedCh
		readErr := <-readErrCh
		require.NoError(t, readErr)

		require.NoError(t, writeErr)
		assert.True(t, res.PrintedToStdout)
		assert.Contains(t, string(captured), "hello-world")
		assert.Contains(t, string(captured), "apiVersion: scafctl.io/v1")
	})

	t.Run("q inside detail view returns PrintedToStdout false", func(t *testing.T) {
		opts := NewOutputOptions(&terminal.IOStreams{In: io.NopCloser(bytes.NewReader(nil)), Out: &bytes.Buffer{}})
		opts.Interactive = true
		opts.NoColor = true
		opts.Width = 80
		opts.Height = 24
		opts.DisplaySchemaJSON = ds
		opts.StartKeys = []string{"<Enter>", "q"}
		opts.ProgramOptions = []tea.ProgramOption{
			tea.WithoutRenderer(),
			tea.WithInput(bytes.NewReader(nil)),
		}

		res, writeErr := opts.WriteWithResult(items)
		require.NoError(t, writeErr)
		assert.False(t, res.PrintedToStdout)
	})
}
