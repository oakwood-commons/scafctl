// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package gotmplfunction

import (
	"bytes"
	"context"
	"testing"

	"github.com/oakwood-commons/kvx/pkg/tui"
	cmdflags "github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/gotmpl"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ── Helpers ──────────────────────────────────────────────────────────────────

func newGotmplCtx(t *testing.T) (context.Context, *bytes.Buffer, *Options) {
	t.Helper()
	var buf bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &buf, &buf, false)
	cliParams := settings.NewCliParams()
	cliParams.NoColor = true
	w := writer.New(ioStreams, cliParams)
	ctx := writer.WithWriter(context.Background(), w)

	opts := &Options{
		IOStreams: ioStreams,
		CliParams: cliParams,
	}
	return ctx, &buf, opts
}

// mockFunctionList returns a small deterministic function list for tests.
func mockFunctionList() gotmpl.ExtFunctionList {
	return gotmpl.ExtFunctionList{
		{
			Name:        "testFunc",
			Description: "A test function for unit testing",
			Custom:      true,
		},
		{
			Name:        "sprigFunc",
			Description: "A sprig function for testing",
			Custom:      false,
		},
	}
}

// ── getFunctions tests ────────────────────────────────────────────────────────

func TestGetFunctions_All(t *testing.T) {
	t.Parallel()

	called := false
	opts := &Options{
		allFn: func() gotmpl.ExtFunctionList {
			called = true
			return mockFunctionList()
		},
	}

	result := opts.getFunctions()
	assert.True(t, called)
	assert.Len(t, result, 2)
}

func TestGetFunctions_Custom(t *testing.T) {
	t.Parallel()

	customList := gotmpl.ExtFunctionList{{Name: "custom1", Custom: true}}
	opts := &Options{
		Custom: true,
		customFn: func() gotmpl.ExtFunctionList {
			return customList
		},
		allFn: func() gotmpl.ExtFunctionList {
			return mockFunctionList()
		},
	}

	result := opts.getFunctions()
	assert.Len(t, result, 1)
	assert.Equal(t, "custom1", result[0].Name)
}

func TestGetFunctions_Sprig(t *testing.T) {
	t.Parallel()

	sprigList := gotmpl.ExtFunctionList{{Name: "sprig1", Custom: false}}
	opts := &Options{
		Sprig: true,
		sprigFn: func() gotmpl.ExtFunctionList {
			return sprigList
		},
		allFn: func() gotmpl.ExtFunctionList {
			return mockFunctionList()
		},
	}

	result := opts.getFunctions()
	assert.Len(t, result, 1)
	assert.Equal(t, "sprig1", result[0].Name)
}

func TestGetFunctions_Embedder(t *testing.T) {
	t.Parallel()

	embedderList := gotmpl.ExtFunctionList{{Name: "emb1", Source: gotmpl.SourceEmbedder}}
	opts := &Options{
		Embedder: true,
		embedderFn: func() gotmpl.ExtFunctionList {
			return embedderList
		},
		allFn: func() gotmpl.ExtFunctionList {
			return mockFunctionList()
		},
	}

	result := opts.getFunctions()
	assert.Len(t, result, 1)
	assert.Equal(t, "emb1", result[0].Name)
	assert.Equal(t, gotmpl.SourceEmbedder, result[0].Source)
}

func TestGetFunctions_DefaultAppendsEmbedder(t *testing.T) {
	t.Parallel()

	opts := &Options{
		allFn: func() gotmpl.ExtFunctionList {
			return mockFunctionList()
		},
		embedderFn: func() gotmpl.ExtFunctionList {
			return gotmpl.ExtFunctionList{{Name: "emb1", Source: gotmpl.SourceEmbedder}}
		},
	}

	result := opts.getFunctions()
	// Default (no filter) appends embedder functions onto the full built-in list.
	assert.Len(t, result, 3)
	names := make([]string, len(result))
	for i, fn := range result {
		names[i] = fn.Name
	}
	assert.Contains(t, names, "emb1")
}

func TestGetFunctions_DefaultDedupesEmbedderOverride(t *testing.T) {
	t.Parallel()

	opts := &Options{
		allFn: func() gotmpl.ExtFunctionList {
			return mockFunctionList() // testFunc (custom), sprigFunc (sprig)
		},
		embedderFn: func() gotmpl.ExtFunctionList {
			// Shadows the built-in "sprigFunc".
			return gotmpl.ExtFunctionList{{Name: "sprigFunc", Source: gotmpl.SourceEmbedder}}
		},
	}

	result := opts.getFunctions()

	count := 0
	var source string
	for _, fn := range result {
		if fn.Name == "sprigFunc" {
			count++
			source = fn.Source
		}
	}
	assert.Equal(t, 1, count, "shadowed built-in must not be duplicated")
	assert.Equal(t, gotmpl.SourceEmbedder, source, "embedder override must win")
}

func TestGetFunctions_DefaultsToAll_WhenNoInjected(t *testing.T) {
	t.Parallel()

	// When no injection functions are set, it should return a non-empty list
	// (from the real gotmpl extension registry)
	opts := &Options{}

	result := opts.getFunctions()
	assert.NotEmpty(t, result)
}

// ── RunListFunctions tests ────────────────────────────────────────────────────

func TestRunListFunctions_SimpleList(t *testing.T) {
	t.Parallel()

	ctx, buf, opts := newGotmplCtx(t)
	opts.allFn = func() gotmpl.ExtFunctionList {
		return mockFunctionList()
	}

	err := opts.RunListFunctions(ctx)
	require.NoError(t, err)

	output := buf.String()
	assert.Contains(t, output, "testFunc")
	assert.Contains(t, output, "A test function for unit testing")
}

func TestRunListFunctions_QuietOutput(t *testing.T) {
	t.Parallel()

	ctx, buf, opts := newGotmplCtx(t)
	opts.KvxOutputFlags = cmdflags.KvxOutputFlags{Output: "quiet"}
	opts.allFn = func() gotmpl.ExtFunctionList {
		return mockFunctionList()
	}

	err := opts.RunListFunctions(ctx)
	require.NoError(t, err)

	// Quiet mode suppresses all output
	assert.Empty(t, buf.String())
}

func TestRunListFunctions_JSONOutput(t *testing.T) {
	t.Parallel()

	var out bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &out, &out, false)
	cliParams := settings.NewCliParams()
	cliParams.NoColor = true
	w := writer.New(ioStreams, cliParams)
	ctx := writer.WithWriter(context.Background(), w)

	opts := &Options{
		IOStreams:      ioStreams,
		CliParams:      cliParams,
		KvxOutputFlags: cmdflags.KvxOutputFlags{Output: "json"},
		allFn: func() gotmpl.ExtFunctionList {
			return mockFunctionList()
		},
	}

	err := opts.RunListFunctions(ctx)
	require.NoError(t, err)

	output := out.String()
	assert.Contains(t, output, "testFunc")
	assert.Contains(t, output, "sprigFunc")
}

func TestRunListFunctions_CustomFilter(t *testing.T) {
	t.Parallel()

	ctx, buf, opts := newGotmplCtx(t)
	opts.Custom = true
	opts.customFn = func() gotmpl.ExtFunctionList {
		return gotmpl.ExtFunctionList{
			{Name: "myCustom", Description: "My custom function", Custom: true},
		}
	}

	err := opts.RunListFunctions(ctx)
	require.NoError(t, err)

	output := buf.String()
	assert.Contains(t, output, "myCustom")
}

// ── RunGetFunction tests ──────────────────────────────────────────────────────

func TestRunGetFunction_Found(t *testing.T) {
	t.Parallel()

	ctx, buf, opts := newGotmplCtx(t)
	opts.allFn = func() gotmpl.ExtFunctionList {
		return mockFunctionList()
	}

	err := opts.RunGetFunction(ctx, "testFunc")
	require.NoError(t, err)

	output := buf.String()
	assert.Contains(t, output, "testFunc")
}

func TestRunGetFunction_CaseInsensitive(t *testing.T) {
	t.Parallel()

	ctx, buf, opts := newGotmplCtx(t)
	opts.allFn = func() gotmpl.ExtFunctionList {
		return mockFunctionList()
	}

	err := opts.RunGetFunction(ctx, "TESTFUNC")
	require.NoError(t, err)

	output := buf.String()
	assert.Contains(t, output, "testFunc")
}

func TestRunGetFunction_NotFound(t *testing.T) {
	t.Parallel()

	ctx, _, opts := newGotmplCtx(t)
	opts.allFn = func() gotmpl.ExtFunctionList {
		return mockFunctionList()
	}

	err := opts.RunGetFunction(ctx, "nonExistentFunction")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not found")
}

func TestRunGetFunction_JSONOutput(t *testing.T) {
	t.Parallel()

	var out bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &out, &out, false)
	cliParams := settings.NewCliParams()
	cliParams.NoColor = true
	w := writer.New(ioStreams, cliParams)
	ctx := writer.WithWriter(context.Background(), w)

	opts := &Options{
		IOStreams:      ioStreams,
		CliParams:      cliParams,
		KvxOutputFlags: cmdflags.KvxOutputFlags{Output: "json"},
		allFn: func() gotmpl.ExtFunctionList {
			return mockFunctionList()
		},
	}

	err := opts.RunGetFunction(ctx, "testFunc")
	require.NoError(t, err)

	output := out.String()
	assert.Contains(t, output, "testFunc")
}

// ── printFunctionDetail tests ─────────────────────────────────────────────────

func TestPrintFunctionDetail_NoColor(t *testing.T) {
	t.Parallel()

	ctx, buf, opts := newGotmplCtx(t)

	fn := &gotmpl.ExtFunction{
		Name:        "myFunc",
		Description: "Does something useful",
		Custom:      true,
		Examples: []gotmpl.Example{
			{Description: "Basic usage", Template: `{{ myFunc "arg" }}`},
		},
		Links: []string{"https://docs.example.com/myFunc"},
	}

	err := opts.printFunctionDetail(ctx, fn)
	require.NoError(t, err)

	output := buf.String()
	assert.Contains(t, output, "myFunc")
	assert.Contains(t, output, "custom")
	assert.Contains(t, output, "Does something useful")
	assert.Contains(t, output, "Basic usage")
	assert.Contains(t, output, `{{ myFunc "arg" }}`)
	assert.Contains(t, output, "https://docs.example.com/myFunc")
	assert.NotContains(t, output, "\x1b[", "NoColor detail card must not contain raw ANSI escapes")
	assert.NotContains(t, output, "Custom", "hidden custom boolean must not appear as trailing fallback row")
	assert.NotContains(t, output, "{description:", "raw examples map slice must not appear as trailing fallback row")
}

func TestPrintFunctionDetail_SprigFunction(t *testing.T) {
	t.Parallel()

	ctx, buf, opts := newGotmplCtx(t)

	fn := &gotmpl.ExtFunction{
		Name:        "sprigDate",
		Description: "A sprig date function",
		Custom:      false,
	}

	err := opts.printFunctionDetail(ctx, fn)
	require.NoError(t, err)

	output := buf.String()
	assert.Contains(t, output, "sprigDate")
	assert.Contains(t, output, "sprig")
	assert.NotContains(t, output, "\x1b[", "NoColor detail card must not contain raw ANSI escapes")
}

func TestGotmplFunctionSchema_SplitPreviewAndCodeExamples(t *testing.T) {
	t.Parallel()

	_, ds, err := tui.ParseSchemaWithDisplay(gotmplFunctionSchemaJSON)
	require.NoError(t, err)
	require.NotNil(t, ds)
	require.NotNil(t, ds.List)
	require.NotNil(t, ds.Detail)
	assert.Equal(t, tui.SplitPreviewAuto, ds.List.SplitPreview)

	var foundCode bool
	for _, sec := range ds.Detail.Sections {
		if sec.Title == "Examples" && sec.Layout == tui.DisplayLayoutCode {
			foundCode = true
			break
		}
	}
	assert.True(t, foundCode, "Examples section must use DisplayLayoutCode")
}

func TestGotmplFunction_InteractivePayloadsAllRoutes(t *testing.T) {
	t.Parallel()

	funcs := gotmpl.ExtFunctionList{
		{
			Name:        "myFunc",
			Description: "Custom template helper",
			Custom:      true,
			Examples: []gotmpl.Example{
				{Description: "Basic usage", Template: `{{ myFunc "arg" }}`},
			},
		},
		{
			Name:        "sprigDate",
			Description: "Sprig date helper",
			Custom:      false,
		},
	}

	for _, tc := range []struct {
		name   string
		expr   string
		format kvx.OutputFormat
	}{
		{name: "interactive default", format: kvx.OutputFormatAuto},
		{name: "interactive with expression", expr: "_", format: kvx.OutputFormatAuto},
		{name: "interactive with tree format", format: kvx.OutputFormatTree},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			opts := &Options{}
			opts.Interactive = true
			opts.Expression = tc.expr
			opts.Output = tc.format.String()

			payload := opts.buildListPayload(funcs, tc.format)
			items, ok := payload.([]map[string]any)
			require.True(t, ok)
			require.Len(t, items, 2)
			assert.Equal(t, "custom", items[0]["source"])
			assert.Equal(t, []string{"# Basic usage\n{{ myFunc \"arg\" }}"}, items[0]["exampleCode"])
			assert.Equal(t, "sprig", items[1]["source"])

			snap, err := kvx.Snapshot(payload,
				kvx.WithNoColor(true),
				kvx.WithDimensions(120, 28),
				kvx.WithDisplaySchemaJSON(gotmplFunctionSchemaJSON),
				kvx.WithExpression(tc.expr),
			)
			require.NoError(t, err)
			if tc.expr == "" {
				assert.Contains(t, snap, `{{ myFunc "arg" }}`)
			} else {
				// Expression projections bypass the root DisplaySchema, so the generic
				// split-preview pane renders the raw enriched map fields.
				assert.Contains(t, snap, "exampleCode")
				assert.Contains(t, snap, "myFunc")
			}
		})
	}

	t.Run("named interactive detail includes source and exampleCode", func(t *testing.T) {
		t.Parallel()
		opts := &Options{}
		opts.Interactive = true

		detail := opts.buildDetailPayload(&funcs[0])
		assert.Equal(t, "custom", detail["source"])
		assert.Equal(t, []string{"# Basic usage\n{{ myFunc \"arg\" }}"}, detail["exampleCode"])

		snap, err := kvx.Snapshot([]map[string]any{detail},
			kvx.WithNoColor(true),
			kvx.WithDimensions(120, 28),
			kvx.WithDisplaySchemaJSON(gotmplFunctionSchemaJSON),
		)
		require.NoError(t, err)
		assert.Contains(t, snap, `{{ myFunc "arg" }}`)
	})

	t.Run("interactive filter expressions tolerate empty optional fields", func(t *testing.T) {
		t.Parallel()
		opts := &Options{}
		opts.Interactive = true

		payload := opts.buildListPayload(funcs, kvx.OutputFormatAuto)
		for _, expr := range []string{
			"_.filter(f, size(f.examples) > 0)",
			"_.filter(f, size(f.links) == 0)",
		} {
			snap, err := kvx.Snapshot(payload,
				kvx.WithNoColor(true),
				kvx.WithDimensions(120, 28),
				kvx.WithDisplaySchemaJSON(gotmplFunctionSchemaJSON),
				kvx.WithExpression(expr),
			)
			require.NoError(t, err, "expression %q must not fail on functions missing optional fields", expr)
			assert.Contains(t, snap, "myFunc")
		}
	})

	t.Run("non-interactive card output enriches detail and list payloads", func(t *testing.T) {
		t.Parallel()
		ctx, buf, opts := newGotmplCtx(t)
		opts.Output = "card"
		opts.allFn = func() gotmpl.ExtFunctionList { return funcs }

		detail := opts.buildDetailPayload(&funcs[0])
		assert.Equal(t, "custom", detail["source"])
		assert.Equal(t, []string{"# Basic usage\n{{ myFunc \"arg\" }}"}, detail["exampleCode"])

		listPayload := opts.buildListPayload(funcs, kvx.OutputFormatCard)
		items, ok := listPayload.([]map[string]any)
		require.True(t, ok)
		require.Len(t, items, 2)
		assert.Equal(t, "custom", items[0]["source"])
		assert.Equal(t, []string{"# Basic usage\n{{ myFunc \"arg\" }}"}, items[0]["exampleCode"])
		assert.Equal(t, "sprig", items[1]["source"])

		require.NoError(t, opts.RunGetFunction(ctx, "myFunc"))
		assert.Contains(t, buf.String(), `{{ myFunc "arg" }}`)
		assert.Contains(t, buf.String(), "custom")

		opts.Expression = "_.examples"
		exprDetail := opts.buildDetailPayload(&funcs[0])
		assert.NotContains(t, exprDetail, "exampleCode")
	})

	t.Run("non-interactive structured output omits card-only fields", func(t *testing.T) {
		t.Parallel()
		opts := &Options{}
		opts.Output = "json"

		listPayload := opts.buildListPayload(funcs, kvx.OutputFormatJSON)
		items, ok := listPayload.([]map[string]any)
		require.True(t, ok)
		require.Len(t, items, 2)
		assert.NotContains(t, items[0], "exampleCode")

		detailPayload := opts.buildDetailPayload(&funcs[0])
		assert.NotContains(t, detailPayload, "exampleCode")
	})

	t.Run("interactive non-TTY returns ErrNonInteractive", func(t *testing.T) {
		t.Parallel()
		ctx, _, opts := newGotmplCtx(t)
		opts.Interactive = true
		opts.allFn = func() gotmpl.ExtFunctionList { return funcs }

		err := opts.RunListFunctions(ctx)
		require.Error(t, err)
		require.ErrorIs(t, err, kvx.ErrNonInteractive)
		assert.Contains(t, err.Error(), "interactive mode requires a terminal")
	})
}

// ── writeQuietOutput tests ────────────────────────────────────────────────────

// ── Benchmark tests ───────────────────────────────────────────────────────────

func BenchmarkGetFunctions_All(b *testing.B) {
	opts := &Options{
		allFn: func() gotmpl.ExtFunctionList {
			return mockFunctionList()
		},
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		opts.getFunctions()
	}
}

func BenchmarkRunGetFunction(b *testing.B) {
	var out bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &out, &out, false)
	cliParams := settings.NewCliParams()
	cliParams.NoColor = true
	w := writer.New(ioStreams, cliParams)
	ctx := writer.WithWriter(context.Background(), w)

	opts := &Options{
		IOStreams: ioStreams,
		CliParams: cliParams,
		allFn: func() gotmpl.ExtFunctionList {
			return mockFunctionList()
		},
	}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		out.Reset()
		_ = opts.RunGetFunction(ctx, "testFunc")
	}
}

// TestWriteOutput_EmptyBinaryNameFallback verifies writeOutput does not blank
// the kvx app name when BinaryName is unset (embedder didn't set it): the
// local fallback to settings.CliBinaryName keeps the name non-blank.
func TestWriteOutput_EmptyBinaryNameFallback(t *testing.T) {
	t.Parallel()
	ctx, buf, opts := newGotmplCtx(t) // BinaryName intentionally empty
	require.Empty(t, opts.BinaryName)

	err := opts.writeOutput(ctx, []FunctionSummary{{Name: "x"}})
	require.NoError(t, err)
	assert.Contains(t, buf.String(), "x")
}
