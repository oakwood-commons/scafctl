// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package kvx

import (
	"bytes"
	"io"
	"sync/atomic"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testCardSchemaJSON = `{
	"$schema": "https://json-schema.org/draft/2020-12/schema",
	"type": "object",
	"x-kvx-detail": {
		"titleField": "title",
		"sections": [
			{ "title": "", "fields": ["name", "version"], "layout": "inline" },
			{ "title": "Synopsis", "fields": ["synopsis"], "layout": "paragraph" },
			{ "title": "Tags", "fields": ["tags"], "layout": "tags" },
			{ "title": "Run", "fields": ["run"], "layout": "code" }
		]
	},
	"properties": {
		"title": { "type": "string" },
		"name": { "type": "string" },
		"version": { "type": "string" },
		"synopsis": { "type": "string" },
		"tags": { "type": "array", "items": { "type": "string" } },
		"run": { "type": "string" }
	}
}`

const testGraphSchemaJSON = `{
	"$schema": "https://json-schema.org/draft/2020-12/schema",
	"type": "object",
	"x-kvx-graph": {
		"title": "Plan",
		"nodesField": "actionPlan",
		"idField": "name",
		"labelField": "name",
		"dependsOnField": "dependencies",
		"phaseField": "phase",
		"subtitleField": "provider",
		"splitPreview": "auto"
	}
}`

const testFormSchemaJSON = `{
	"$schema": "https://json-schema.org/draft/2020-12/schema",
	"type": "object",
	"required": ["env"],
	"x-kvx-form": {
		"title": "Deploy App",
		"target": "deploy",
		"commandPrefix": "mycli run action deploy",
		"argStyle": "positional-kv",
		"actionLabel": "run",
		"fieldOrder": ["env", "token"]
	},
	"properties": {
		"env": { "type": "string", "title": "Environment", "default": "dev" },
		"token": { "type": "string", "title": "API Token", "format": "password", "writeOnly": true }
	}
}`

func TestFormatCardAndGraphConstants(t *testing.T) {
	assert.Equal(t, OutputFormat("card"), FormatCard)
	assert.Equal(t, OutputFormat("graph"), FormatGraph)
	assert.Equal(t, tui.DisplayLayoutCode, DisplayLayoutCode)

	f, ok := ParseOutputFormat("card")
	require.True(t, ok)
	assert.Equal(t, OutputFormatCard, f)
	assert.True(t, IsKvxFormat(f))

	f, ok = ParseOutputFormat("graph")
	require.True(t, ok)
	assert.Equal(t, OutputFormatGraph, f)
	assert.True(t, IsKvxFormat(f))
}

func TestRenderCardAndOutputOptionsFormatCard(t *testing.T) {
	data := map[string]any{
		"title":    "Demo Solution (1.2.0)",
		"name":     "demo",
		"version":  "1.2.0",
		"synopsis": "Build and ship artifacts cleanly",
		"tags":     []string{"ci", "deploy"},
		"run":      "mycli run solution -f solution.yaml",
	}

	_, ds, err := tui.ParseSchemaWithDisplay([]byte(testCardSchemaJSON))
	require.NoError(t, err)

	rendered, err := RenderCard(data, tui.TableOptions{
		Width:    100,
		NoColor:  true,
		Bordered: true,
		Schema:   ds,
	})
	require.NoError(t, err)
	assert.Contains(t, rendered, "Demo Solution (1.2.0)")
	assert.Contains(t, rendered, "Build and ship artifacts cleanly")
	assert.Contains(t, rendered, "mycli run solution -f solution.yaml")

	var out bytes.Buffer
	opts := NewOutputOptions(&terminal.IOStreams{Out: &out, ErrOut: &bytes.Buffer{}})
	opts.Format = FormatCard
	opts.NoColor = true
	opts.Width = 100
	opts.DisplaySchemaJSON = []byte(testCardSchemaJSON)

	require.NoError(t, opts.Write(data))
	assert.Contains(t, out.String(), "Demo Solution (1.2.0)")
	assert.Contains(t, out.String(), "mycli run solution -f solution.yaml")
}

func TestRenderGraphAndOutputOptionsFormatGraph(t *testing.T) {
	plan := map[string]any{
		"actionPlan": []any{
			map[string]any{"name": "lint", "provider": "exec", "phase": 1},
			map[string]any{"name": "test", "provider": "exec", "phase": 1},
			map[string]any{"name": "build", "provider": "exec", "phase": 2, "dependencies": []any{"lint", "test"}},
		},
	}

	_, ds, err := tui.ParseSchemaWithDisplay([]byte(testGraphSchemaJSON))
	require.NoError(t, err)

	rendered, err := RenderGraph(plan, tui.GraphOptions{
		Width:   100,
		NoColor: true,
		Config:  ds.Graph,
	})
	require.NoError(t, err)
	assert.Contains(t, rendered, "Phase 1")
	assert.Contains(t, rendered, "Phase 2")
	assert.Contains(t, rendered, "lint")
	assert.Contains(t, rendered, "build")

	var out bytes.Buffer
	opts := NewOutputOptions(&terminal.IOStreams{Out: &out, ErrOut: &bytes.Buffer{}})
	opts.Format = FormatGraph
	opts.NoColor = true
	opts.Width = 100
	opts.DisplaySchemaJSON = []byte(testGraphSchemaJSON)

	require.NoError(t, opts.Write(plan))
	assert.Contains(t, out.String(), "Phase 1")
	assert.Contains(t, out.String(), "Phase 2")
	assert.Contains(t, out.String(), "build")
}

func TestRunFormAndFormSnapshot_WithWindowSizeResize(t *testing.T) {
	// Non-TTY without custom ProgramOptions returns terminal error.
	_, err := RunForm(nil, []byte(testFormSchemaJSON), WithIO(bytes.NewReader(nil), &bytes.Buffer{}))
	require.Error(t, err)
	require.ErrorIs(t, err, ErrNonInteractive)
	assert.Contains(t, err.Error(), "interactive mode requires a terminal")

	// Headless RunForm with preview, submit, and WindowSizeMsg delivery.
	var sawResize atomic.Bool
	var previewCalled atomic.Bool
	res, err := RunForm(
		map[string]any{"token": "s3cr3t"},
		[]byte(testFormSchemaJSON),
		WithNoColor(true),
		WithDimensions(110, 28),
		WithStartKeys([]string{"<Alt+d><Esc><Ctrl+s>"}),
		WithOnFormPreview(func(values map[string]any) (any, error) {
			previewCalled.Store(true)
			_, ds, _ := tui.ParseSchemaWithDisplay([]byte(testFormSchemaJSON))
			return RedactFormSecrets(ds.Form, values), nil
		}),
		WithProgramOptions(
			tea.WithoutRenderer(),
			tea.WithInput(bytes.NewReader(nil)),
			tea.WithWindowSize(110, 28),
			tea.WithFilter(func(_ tea.Model, msg tea.Msg) tea.Msg {
				if _, ok := msg.(tea.WindowSizeMsg); ok {
					sawResize.Store(true)
				}
				return msg
			}),
		),
	)
	require.NoError(t, err)
	require.NotNil(t, res)
	assert.True(t, res.Submitted)
	assert.True(t, previewCalled.Load())
	assert.True(t, sawResize.Load(), "expected WindowSizeMsg to be processed by RunForm")
	assert.Equal(t, "dev", res.Values["env"])

	// Narrow resize run (cancel via Esc).
	var sawNarrowResize atomic.Bool
	prNarrow, pwNarrow := io.Pipe()
	defer prNarrow.Close()
	defer pwNarrow.Close()
	cancelRes, err := RunForm(
		nil,
		[]byte(testFormSchemaJSON),
		WithNoColor(true),
		WithDimensions(60, 20),
		WithProgramOptions(
			tea.WithoutRenderer(),
			tea.WithInput(prNarrow),
			tea.WithWindowSize(60, 20),
			tea.WithFilter(func(_ tea.Model, msg tea.Msg) tea.Msg {
				if ws, ok := msg.(tea.WindowSizeMsg); ok && ws.Width == 60 && sawNarrowResize.CompareAndSwap(false, true) {
					go func() {
						_, _ = pwNarrow.Write([]byte{0x1b})
						_ = pwNarrow.Close()
					}()
				}
				return msg
			}),
		),
	)
	require.NoError(t, err)
	require.NotNil(t, cancelRes)
	assert.False(t, cancelRes.Submitted)
	assert.True(t, sawNarrowResize.Load())

	// FormSnapshot renders at wide and narrow dimensions.
	wideSnap, err := FormSnapshot(nil, []byte(testFormSchemaJSON), WithDimensions(120, 28), WithNoColor(true))
	require.NoError(t, err)
	assert.Contains(t, wideSnap, "Deploy App")
	assert.Contains(t, wideSnap, "Environment")

	narrowSnap, err := FormSnapshot(nil, []byte(testFormSchemaJSON), WithDimensions(64, 20), WithNoColor(true))
	require.NoError(t, err)
	assert.Contains(t, narrowSnap, "Deploy App")

	// Missing x-kvx-form errors cleanly.
	_, err = FormSnapshot(nil, []byte(`{"type":"object","properties":{"a":{"type":"string"}}}`))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "x-kvx-form")

	// ShellDialect option flows through RunForm and quotes values for POSIX vs PowerShell.
	for _, tc := range []struct {
		name    string
		dialect ShellDialect
		wantCmd string
	}{
		{
			name:    "posix",
			dialect: ShellDialectPOSIX,
			wantCmd: `mycli run action deploy env='it'\''s $HOME' token='********'`,
		},
		{
			name:    "powershell",
			dialect: ShellDialectPowerShell,
			wantCmd: `mycli run action deploy 'env=it''s $HOME' token='********'`,
		},
	} {
		t.Run("dialect_"+tc.name, func(t *testing.T) {
			dRes, dErr := RunForm(
				map[string]any{"env": "it's $HOME", "token": "s3cr3t"},
				[]byte(testFormSchemaJSON),
				WithNoColor(true),
				WithDimensions(100, 28),
				WithShellDialect(tc.dialect),
				WithStartKeys([]string{"<Ctrl+s>"}),
				WithProgramOptions(
					tea.WithoutRenderer(),
					tea.WithInput(bytes.NewReader(nil)),
					tea.WithWindowSize(100, 28),
				),
			)
			require.NoError(t, dErr)
			require.NotNil(t, dRes)
			assert.Equal(t, tc.wantCmd, dRes.Command)
		})
	}
}

func TestDiffHelpersAndInteractiveWindowSizeResize(t *testing.T) {
	compared := CompareDiff(
		map[string]any{"name": "app", "replicas": 1},
		map[string]any{"name": "app", "replicas": 3, "tier": "prod"},
	)
	require.NotNil(t, compared)
	assert.True(t, compared.HasChanges())
	assert.Equal(t, `"hello"`, FormatDiffInlineValue("hello"))

	report := NewDiffReport("solution", "v1.yaml", "v2.yaml")
	report.Add(DiffEntry{Path: "metadata.version", Kind: DiffChangeModified, Before: "1.0.0", After: "2.0.0"})
	report.Add(DiffEntry{Group: "resolvers", Path: "region", Kind: DiffChangeAdded, After: "us-east"})

	staticOut := RenderDiff(report, DiffRenderOptions{NoColor: true})
	assert.Contains(t, staticOut, "Diff (solution): v1.yaml -> v2.yaml")
	assert.Contains(t, staticOut, "metadata.version")
	assert.Contains(t, staticOut, "Summary:")

	// Wide side-by-side vs narrow stacked snapshot.
	wideSnap, err := DiffSnapshot(report, WithDimensions(120, 28), WithNoColor(true))
	require.NoError(t, err)
	assert.Contains(t, wideSnap, "metadata.version")
	assert.Contains(t, wideSnap, "1.0.0")
	assert.Contains(t, wideSnap, "2.0.0")

	narrowSnap, err := DiffSnapshot(report, WithDimensions(68, 24), WithNoColor(true))
	require.NoError(t, err)
	assert.Contains(t, narrowSnap, "metadata.version")

	// Headless ViewDiff exercising live WindowSizeMsg resize handling.
	var sawDiffResize atomic.Bool
	prDiff, pwDiff := io.Pipe()
	defer prDiff.Close()
	defer pwDiff.Close()
	err = ViewDiff(report,
		WithNoColor(true),
		WithDimensions(72, 22),
		WithProgramOptions(
			tea.WithoutRenderer(),
			tea.WithInput(prDiff),
			tea.WithWindowSize(72, 22),
			tea.WithFilter(func(_ tea.Model, msg tea.Msg) tea.Msg {
				if ws, ok := msg.(tea.WindowSizeMsg); ok && ws.Width == 72 && sawDiffResize.CompareAndSwap(false, true) {
					go func() {
						_, _ = pwDiff.Write([]byte("q"))
						_ = pwDiff.Close()
					}()
				}
				return msg
			}),
		),
	)
	require.NoError(t, err)
	assert.True(t, sawDiffResize.Load(), "expected WindowSizeMsg to be processed by ViewDiff")
}

func TestViewerAndOutputOptions_SplitUpdatesAndSubmitOptions(t *testing.T) {
	ch := make(chan any, 1)
	close(ch)
	var submitCalled atomic.Bool

	opts := DefaultViewerOptions()
	WithSplitPreview(tui.SplitPreviewAuto)(opts)
	WithSplitRatio(0.45)(opts)
	WithOnFormSubmit(func(_ FormResult) error {
		submitCalled.Store(true)
		return nil
	})(opts)
	WithUpdates(ch)(opts)

	assert.Equal(t, tui.SplitPreviewAuto, opts.SplitPreview)
	assert.InDelta(t, 0.45, opts.SplitRatio, 0.001)
	require.NotNil(t, opts.OnFormSubmit)
	require.NoError(t, opts.OnFormSubmit(FormResult{}))
	assert.True(t, submitCalled.Load())
	assert.Equal(t, (<-chan any)(ch), opts.Updates)

	cfg, err := buildTUIConfig(opts)
	require.NoError(t, err)
	assert.Equal(t, tui.SplitPreviewAuto, cfg.SplitPreview)
	assert.InDelta(t, 0.45, cfg.SplitRatio, 0.001)
	assert.NotNil(t, cfg.OnFormSubmit)
	assert.Equal(t, (<-chan any)(ch), cfg.Updates)

	// Piped text output honors programmatic WithOutputDisplaySchema.
	var out bytes.Buffer
	outOpts := NewOutputOptions(&terminal.IOStreams{Out: &out, ErrOut: &bytes.Buffer{}})
	outOpts.Format = OutputFormatText
	outOpts.NoColor = true
	WithOutputDisplaySchema(&tui.DisplaySchema{Version: "v1"})(outOpts)
	WithOutputSplitPreview(tui.SplitPreviewAuto)(outOpts)
	WithOutputSplitRatio(0.4)(outOpts)
	WithOutputUpdates(ch)(outOpts)
	WithOutputOnFormPreview(func(v map[string]any) (any, error) { return v, nil })(outOpts)
	WithOutputStartKeys([]string{"q"})(outOpts)
	WithOutputDimensions(100, 24)(outOpts)
	require.NoError(t, outOpts.Write([]map[string]any{{"name": "alpha", "status": "ok"}}))
	assert.Contains(t, out.String(), "alpha")
}
