// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package snapshot

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/lipgloss"
	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/graphview"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCommandSnapshot(t *testing.T) {
	t.Parallel()

	cliParams := &settings.Run{BinaryName: "mycli"}
	ioStreams := &terminal.IOStreams{}

	cmd := CommandSnapshot(cliParams, ioStreams, "get")

	require.NotNil(t, cmd)
	assert.Equal(t, "snapshot [snapshot-file]", cmd.Use)
	assert.Equal(t, []string{"snapshots", "snap", "snaps"}, cmd.Aliases)
	assert.Equal(t, "Display snapshot contents", cmd.Short)
	assert.NotEmpty(t, cmd.Long)
	assert.Contains(t, cmd.Example, "mycli get snapshot")

	// --format must be gone; replaced by the kvx -o/--output convention.
	assert.Nil(t, cmd.Flags().Lookup("format"), "format flag must be removed")

	// -o/--output must exist (from flags.AddKvxOutputFlagsToStruct).
	outputFlag := cmd.Flags().Lookup("output")
	require.NotNil(t, outputFlag, "output flag should exist")
	assert.Equal(t, "o", outputFlag.Shorthand, "output must be bound to -o")

	// --detail must exist as a long-only bool flag.
	detailFlag := cmd.Flags().Lookup("detail")
	require.NotNil(t, detailFlag, "detail flag should exist")
	assert.Equal(t, "", detailFlag.Shorthand, "detail must be long-only")
	assert.Equal(t, "false", detailFlag.DefValue)

	// -f must NOT be bound (it means --file elsewhere).
	assert.Nil(t, cmd.Flags().ShorthandLookup("f"), "-f shorthand must not be bound")
}

func TestCommandSnapshot_RequiresExactlyOneArg(t *testing.T) {
	t.Parallel()

	cliParams := &settings.Run{}
	ioStreams := &terminal.IOStreams{}

	cmd := CommandSnapshot(cliParams, ioStreams, "get")
	cmd.SilenceErrors = true
	cmd.SetArgs([]string{})
	assert.Error(t, cmd.Execute())

	cmd2 := CommandSnapshot(cliParams, ioStreams, "get")
	cmd2.SilenceErrors = true
	cmd2.SetArgs([]string{"a", "b"})
	assert.Error(t, cmd2.Execute())
}

func TestRunShow_MissingFile(t *testing.T) {
	t.Parallel()

	ctx := logger.WithLogger(context.Background(), logger.Get(-1))
	opts := &ShowOptions{
		SnapshotFile: "/nonexistent/snapshot.json",
	}
	var stdout, stderr bytes.Buffer
	ioStreams := &terminal.IOStreams{Out: &stdout, ErrOut: &stderr}
	w := writer.New(ioStreams, &settings.Run{})
	testCtx := writer.WithWriter(ctx, w)

	err := runShow(testCtx, opts, ioStreams)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to load snapshot")
}

func TestCommandSnapshot_InvalidOutputFormat(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	snapshotFile := filepath.Join(tmpDir, "snapshot.json")
	snapshot := createTestSnapshot()
	require.NoError(t, resolver.SaveSnapshot(snapshot, snapshotFile))

	cliParams := &settings.Run{}
	ioStreams := &terminal.IOStreams{}
	cmd := CommandSnapshot(cliParams, ioStreams, "get")
	cmd.SilenceErrors = true
	cmd.SetArgs([]string{snapshotFile, "-o", "invalid-format"})

	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid output format")
}

func TestRunShow_Summary(t *testing.T) {
	t.Parallel()

	ctx := logger.WithLogger(context.Background(), logger.Get(-1))

	tmpDir := t.TempDir()
	snapshotFile := filepath.Join(tmpDir, "snapshot.json")
	snapshot := createTestSnapshot()
	require.NoError(t, resolver.SaveSnapshot(snapshot, snapshotFile))

	opts := &ShowOptions{SnapshotFile: snapshotFile, NoColor: true, BinaryName: "mycli"}
	var stdout, stderr bytes.Buffer
	ioStreams := &terminal.IOStreams{Out: &stdout, ErrOut: &stderr}
	w := writer.New(ioStreams, &settings.Run{})
	testCtx := writer.WithWriter(ctx, w)

	require.NoError(t, runShow(testCtx, opts, ioStreams))
	output := stdout.String()
	assert.NotContains(t, output, "================", "summary card uses rounded borders instead of ASCII underline banners")
	assert.Contains(t, output, "Snapshot Summary")
	assert.Contains(t, output, "test-solution")
	assert.Contains(t, output, "1.0.0")
	assert.Contains(t, output, "Resolvers")
	assert.Contains(t, output, "Success")
	assert.Contains(t, output, "Failed")
}

func TestRunShow_SummaryVerbose(t *testing.T) {
	t.Parallel()

	ctx := logger.WithLogger(context.Background(), logger.Get(-1))

	tmpDir := t.TempDir()
	snapshotFile := filepath.Join(tmpDir, "snapshot.json")
	snapshot := createTestSnapshot()
	snapshot.Phases = []resolver.SnapshotPhase{
		{Phase: 1, Duration: "1s", Resolvers: []string{"test_resolver"}},
	}
	snapshot.Parameters = map[string]any{"env": "test", "region": "us-west-2"}
	require.NoError(t, resolver.SaveSnapshot(snapshot, snapshotFile))

	opts := &ShowOptions{SnapshotFile: snapshotFile, Verbose: true, NoColor: true}
	var stdout, stderr bytes.Buffer
	ioStreams := &terminal.IOStreams{Out: &stdout, ErrOut: &stderr}
	w := writer.New(ioStreams, &settings.Run{})
	testCtx := writer.WithWriter(ctx, w)

	require.NoError(t, runShow(testCtx, opts, ioStreams))
	output := stdout.String()
	assert.Contains(t, output, "Phases")
	assert.Contains(t, output, "env")
	assert.Contains(t, output, "region")
}

func TestRunShow_JSON(t *testing.T) {
	t.Parallel()

	ctx := logger.WithLogger(context.Background(), logger.Get(-1))

	tmpDir := t.TempDir()
	snapshotFile := filepath.Join(tmpDir, "snapshot.json")
	snapshot := createTestSnapshot()
	require.NoError(t, resolver.SaveSnapshot(snapshot, snapshotFile))

	var stdout, stderr bytes.Buffer
	ioStreams := &terminal.IOStreams{Out: &stdout, ErrOut: &stderr}
	opts := &ShowOptions{SnapshotFile: snapshotFile, IOStreams: ioStreams}
	opts.Output = "json"
	w := writer.New(ioStreams, &settings.Run{})
	testCtx := writer.WithWriter(ctx, w)

	require.NoError(t, runShow(testCtx, opts, ioStreams))

	var result map[string]any
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &result), "output should be valid JSON")
	assert.Contains(t, result, "metadata")
	assert.Contains(t, result, "resolvers")
}

func TestRunShow_Resolvers(t *testing.T) {
	t.Parallel()

	ctx := logger.WithLogger(context.Background(), logger.Get(-1))

	tmpDir := t.TempDir()
	snapshotFile := filepath.Join(tmpDir, "snapshot.json")
	snapshot := createTestSnapshot()
	require.NoError(t, resolver.SaveSnapshot(snapshot, snapshotFile))

	var stdout, stderr bytes.Buffer
	ioStreams := &terminal.IOStreams{Out: &stdout, ErrOut: &stderr}
	opts := &ShowOptions{SnapshotFile: snapshotFile, Detail: true, NoColor: true, IOStreams: ioStreams}
	w := writer.New(ioStreams, &settings.Run{})
	testCtx := writer.WithWriter(ctx, w)

	require.NoError(t, runShow(testCtx, opts, ioStreams))
	output := stdout.String()
	assert.NotContains(t, output, "=============", "resolver table uses kvx formatting instead of ASCII underline banners")
	assert.Contains(t, output, "test_resolver")
	assert.Contains(t, output, "succeeded")
	assert.Contains(t, output, "100ms")

	t.Run("detail with structured -o json preserves canonical snapshot", func(t *testing.T) {
		t.Parallel()
		var outJSON, errJSON bytes.Buffer
		ios := &terminal.IOStreams{Out: &outJSON, ErrOut: &errJSON}
		jsonOpts := &ShowOptions{SnapshotFile: snapshotFile, Detail: true, IOStreams: ios}
		jsonOpts.Output = "json"
		wJSON := writer.New(ios, &settings.Run{})
		require.NoError(t, runShow(writer.WithWriter(ctx, wJSON), jsonOpts, ios))
		var parsed map[string]any
		require.NoError(t, json.Unmarshal(outJSON.Bytes(), &parsed))
		assert.Contains(t, parsed, "metadata")
		assert.Contains(t, parsed, "resolvers")
	})

	t.Run("detail with -e preserves canonical snapshot expressions", func(t *testing.T) {
		t.Parallel()
		var outExpr, errExpr bytes.Buffer
		ios := &terminal.IOStreams{Out: &outExpr, ErrOut: &errExpr}
		exprOpts := &ShowOptions{SnapshotFile: snapshotFile, Detail: true, IOStreams: ios}
		exprOpts.Expression = "_.metadata.solution"
		wExpr := writer.New(ios, &settings.Run{})
		require.NoError(t, runShow(writer.WithWriter(ctx, wExpr), exprOpts, ios))
		assert.Equal(t, "test-solution\n", outExpr.String())
	})

	t.Run("detail with global --quiet suppresses default table output", func(t *testing.T) {
		t.Parallel()
		var outQuiet, errQuiet bytes.Buffer
		ios := &terminal.IOStreams{Out: &outQuiet, ErrOut: &errQuiet}
		quietOpts := &ShowOptions{SnapshotFile: snapshotFile, Detail: true, IOStreams: ios}
		wQuiet := writer.New(ios, &settings.Run{IsQuiet: true})
		require.NoError(t, runShow(writer.WithWriter(ctx, wQuiet), quietOpts, ios))
		assert.Empty(t, outQuiet.String())
	})
}

func TestRunShow_ResolversVerbose(t *testing.T) {
	t.Parallel()

	ctx := logger.WithLogger(context.Background(), logger.Get(-1))

	tmpDir := t.TempDir()
	snapshotFile := filepath.Join(tmpDir, "snapshot.json")
	snapshot := createTestSnapshot()
	snapshot.Resolvers["test_resolver"].ValueSizeBytes = 1024
	snapshot.Resolvers["test_resolver"].Sensitive = true
	require.NoError(t, resolver.SaveSnapshot(snapshot, snapshotFile))

	var stdout, stderr bytes.Buffer
	ioStreams := &terminal.IOStreams{Out: &stdout, ErrOut: &stderr}
	opts := &ShowOptions{SnapshotFile: snapshotFile, Detail: true, Verbose: true, NoColor: true, IOStreams: ioStreams}
	w := writer.New(ioStreams, &settings.Run{})
	testCtx := writer.WithWriter(ctx, w)

	require.NoError(t, runShow(testCtx, opts, ioStreams))
	output := stdout.String()
	assert.Contains(t, output, "test-value")
	assert.Contains(t, output, "1024")
	assert.Contains(t, output, "true")
}

func TestRunShow_ResolversWithErrors(t *testing.T) {
	t.Parallel()

	ctx := logger.WithLogger(context.Background(), logger.Get(-1))

	tmpDir := t.TempDir()
	snapshotFile := filepath.Join(tmpDir, "snapshot.json")
	snapshot := createTestSnapshot()
	snapshot.Resolvers["failed_resolver"] = &resolver.SnapshotResolver{
		Status:   "failed",
		Phase:    2,
		Duration: "100ms",
		Error:    "provider error: connection timeout",
		FailedAttempts: []resolver.SnapshotFailedAttempt{
			{Provider: "env", Error: "key not found", Duration: "10ms", Timestamp: "2024-01-01T00:00:00Z"},
			{Provider: "ssm", Error: "connection timeout", Duration: "50ms", Timestamp: "2024-01-01T00:00:01Z"},
		},
	}
	require.NoError(t, resolver.SaveSnapshot(snapshot, snapshotFile))

	var stdout, stderr bytes.Buffer
	ioStreams := &terminal.IOStreams{Out: &stdout, ErrOut: &stderr}
	opts := &ShowOptions{SnapshotFile: snapshotFile, Detail: true, Verbose: true, NoColor: true, IOStreams: ioStreams}
	w := writer.New(ioStreams, &settings.Run{})
	testCtx := writer.WithWriter(ctx, w)

	require.NoError(t, runShow(testCtx, opts, ioStreams))
	output := stdout.String()
	assert.Contains(t, output, "failed_resolver")
	assert.Contains(t, output, "failed")
	assert.Contains(t, output, "connection timeout")
}

func TestRunShow_GraphOutputAndInteractive(t *testing.T) {
	t.Parallel()

	ctx := logger.WithLogger(context.Background(), logger.Get(-1))

	tmpDir := t.TempDir()
	snapshotFile := filepath.Join(tmpDir, "snapshot.json")
	snapshot := createMultiPhaseSnapshot()
	require.NoError(t, resolver.SaveSnapshot(snapshot, snapshotFile))

	t.Run("-o graph renders phased DAG", func(t *testing.T) {
		t.Parallel()
		var stdout, stderr bytes.Buffer
		ioStreams := &terminal.IOStreams{Out: &stdout, ErrOut: &stderr}
		opts := &ShowOptions{SnapshotFile: snapshotFile, NoColor: true, IOStreams: ioStreams}
		opts.Output = "graph"
		w := writer.New(ioStreams, &settings.Run{})
		testCtx := writer.WithWriter(ctx, w)

		require.NoError(t, runShow(testCtx, opts, ioStreams))
		out := stdout.String()
		assert.Contains(t, out, "Phase 1")
		assert.Contains(t, out, "Phase 2")
		assert.Contains(t, out, "env")
		assert.Contains(t, out, "endpoint")
		assert.Contains(t, out, "dependsOn: env")
	})

	t.Run("-o graph supports --where node filtering", func(t *testing.T) {
		t.Parallel()
		var stdout, stderr bytes.Buffer
		ioStreams := &terminal.IOStreams{Out: &stdout, ErrOut: &stderr}
		opts := &ShowOptions{SnapshotFile: snapshotFile, NoColor: true, IOStreams: ioStreams}
		opts.Output = "graph"
		opts.Where = `_.status == "failed"`
		w := writer.New(ioStreams, &settings.Run{})
		testCtx := writer.WithWriter(ctx, w)

		require.NoError(t, runShow(testCtx, opts, ioStreams))
		out := stdout.String()
		assert.Contains(t, out, "endpoint")
		assert.NotContains(t, out, "region")
	})

	t.Run("-i without terminal returns clear error", func(t *testing.T) {
		t.Parallel()
		var stdout, stderr bytes.Buffer
		ioStreams := &terminal.IOStreams{Out: &stdout, ErrOut: &stderr}
		opts := &ShowOptions{SnapshotFile: snapshotFile, NoColor: true, IOStreams: ioStreams}
		opts.Interactive = true
		w := writer.New(ioStreams, &settings.Run{})
		testCtx := writer.WithWriter(ctx, w)

		err := runShow(testCtx, opts, ioStreams)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "interactive mode requires a terminal")
	})
}

func TestRunShow_NilWriterFallback(t *testing.T) {
	t.Parallel()

	ctx := logger.WithLogger(context.Background(), logger.Get(-1))

	tmpDir := t.TempDir()
	snapshotFile := filepath.Join(tmpDir, "snapshot.json")
	snapshot := createTestSnapshot()
	require.NoError(t, resolver.SaveSnapshot(snapshot, snapshotFile))

	opts := &ShowOptions{SnapshotFile: snapshotFile, NoColor: true}
	var stdout bytes.Buffer
	// No ErrOut, and no writer in context: exercises the nil-Writer fallback.
	ioStreams := &terminal.IOStreams{Out: &stdout}

	require.NoError(t, runShow(ctx, opts, ioStreams))
	assert.Contains(t, stdout.String(), "Snapshot Summary")
}

func TestShowSummaryCard_StatusCounting(t *testing.T) {
	t.Parallel()

	snapshot := createTestSnapshot()
	snapshot.Resolvers["success1"] = &resolver.SnapshotResolver{Status: "success", Phase: 1, Duration: "10ms"}
	snapshot.Resolvers["success2"] = &resolver.SnapshotResolver{Status: "success", Phase: 1, Duration: "10ms"}
	snapshot.Resolvers["failed1"] = &resolver.SnapshotResolver{Status: "failed", Phase: 1, Duration: "10ms"}
	snapshot.Resolvers["skipped1"] = &resolver.SnapshotResolver{Status: "skipped", Phase: 1, Duration: "10ms"}

	summary := graphview.BuildSnapshotSummary(snapshot, false)
	assert.Equal(t, 5, summary.TotalResolvers)
	assert.Equal(t, 3, summary.Success)
	assert.Equal(t, 1, summary.Failed)
	assert.Equal(t, 1, summary.Skipped)

	var stdout bytes.Buffer
	ioStreams := &terminal.IOStreams{Out: &stdout}
	w := writer.New(ioStreams, &settings.Run{})
	opts := &ShowOptions{BinaryName: "scafctl", NoColor: true}

	require.NoError(t, opts.showSummaryCard(snapshot, w))
	output := stdout.String()
	assert.Contains(t, output, "Snapshot Summary")
	assert.Contains(t, output, "Success")
	assert.Contains(t, output, "Failed")
	assert.Contains(t, output, "Skipped")
}

func TestSnapshotViews_WindowSizeResizeSnapshots(t *testing.T) {
	t.Parallel()

	snap := createMultiPhaseSnapshot()
	sizes := []struct {
		name   string
		width  int
		height int
	}{
		{name: "narrow_60x18", width: 60, height: 18},
		{name: "medium_96x24", width: 96, height: 24},
		{name: "wide_140x32", width: 140, height: 32},
	}

	t.Run("summary card across widths", func(t *testing.T) {
		t.Parallel()
		hints, ds, err := tui.ParseSchemaWithDisplay(snapshotSummarySchemaJSON)
		require.NoError(t, err)
		summary := graphview.BuildSnapshotSummary(snap, true)

		for _, sz := range sizes {
			t.Run(sz.name, func(t *testing.T) {
				t.Parallel()
				card, renderErr := kvx.RenderCard(summary, tui.TableOptions{
					AppName:     "mycli get snapshot",
					Width:       sz.width,
					NoColor:     true,
					Schema:      ds,
					ColumnHints: hints,
				})
				require.NoError(t, renderErr)
				assert.Contains(t, card, "Snapshot Summary")
				assert.Contains(t, card, "multi-phase-app")
				for line := range strings.SplitSeq(card, "\n") {
					assert.LessOrEqual(t, lipgloss.Width(line), sz.width,
						"summary card line exceeds width %d: %q", sz.width, line)
				}
			})
		}
	})

	t.Run("detail resolvers table width thresholds", func(t *testing.T) {
		t.Parallel()
		rows := graphview.BuildSnapshotResolverRows(snap)
		colOrder, colHints := snapshotResolversColumns(false)
		_, ds, err := tui.ParseSchemaWithDisplay(snapshotResolversSchemaJSON)
		require.NoError(t, err)
		for _, width := range []int{90, 100, 120} {
			out, renderErr := kvx.RenderTable(rows, tui.TableOptions{
				AppName:     "mycli get snapshot",
				Bordered:    true,
				Width:       width,
				NoColor:     true,
				ColumnOrder: colOrder,
				ColumnHints: colHints,
				Schema:      ds,
			})
			require.NoError(t, renderErr)
			assert.Contains(t, out, "mycli get snapshot")
			assert.Contains(t, out, "Name")
			assert.Contains(t, out, "endpoint")
			assert.NotContains(t, out, "[0]", "default --detail table should stay columnar at width %d", width)
		}
	})

	t.Run("detail resolvers list TUI across WindowSizeMsg dimensions", func(t *testing.T) {
		t.Parallel()
		rows := graphview.BuildSnapshotResolverRows(snap)
		for _, sz := range sizes {
			t.Run(sz.name, func(t *testing.T) {
				t.Parallel()
				out, err := kvx.Snapshot(rows,
					kvx.WithAppName("mycli get snapshot"),
					kvx.WithDisplaySchemaJSON(snapshotResolversSchemaJSON),
					kvx.WithDimensions(sz.width, sz.height),
					kvx.WithNoColor(true),
				)
				require.NoError(t, err)
				assert.Contains(t, out, "Resolvers")
				assert.Contains(t, out, "env")
				assert.Contains(t, out, "endpoint")
				for line := range strings.SplitSeq(out, "\n") {
					assert.LessOrEqual(t, lipgloss.Width(line), sz.width,
						"resolver list snapshot line exceeds width %d: %q", sz.width, line)
				}
			})
		}
	})

	t.Run("graph DAG interactive tui.Run handles WindowSizeMsg cleanly", func(t *testing.T) {
		t.Parallel()
		view := graphview.FromSnapshot(snap)

		for _, sz := range sizes {
			t.Run(sz.name, func(t *testing.T) {
				t.Parallel()
				inR, inW := io.Pipe()
				defer inR.Close()
				var outBuf bytes.Buffer

				done := make(chan error, 1)
				go func() {
					done <- kvx.RunInteractiveWithProgramOptions(
						view,
						[]tea.ProgramOption{tea.WithWindowSize(sz.width, sz.height)},
						kvx.WithIO(inR, &outBuf),
						kvx.WithAppName("mycli get snapshot"),
						kvx.WithNoColor(true),
						kvx.WithDisplaySchemaJSON(graphview.SchemaJSON()),
					)
				}()

				go func() {
					time.Sleep(30 * time.Millisecond)
					_, _ = inW.Write([]byte("q"))
					_ = inW.Close()
				}()

				select {
				case runErr := <-done:
					require.NoError(t, runErr)
					assert.NotEmpty(t, outBuf.String())
				case <-time.After(5 * time.Second):
					_ = inW.Close()
					_ = inR.Close()
					t.Fatal("tui.Run timed out during WindowSizeMsg verification")
				}
			})
		}
	})
}

func TestCommandSnapshot_InvalidSnapshotJSON(t *testing.T) {
	t.Parallel()

	ctx := logger.WithLogger(context.Background(), logger.Get(-1))

	tmpDir := t.TempDir()
	snapshotFile := filepath.Join(tmpDir, "invalid.json")
	require.NoError(t, os.WriteFile(snapshotFile, []byte("{invalid json content"), 0o600))

	opts := &ShowOptions{SnapshotFile: snapshotFile}
	var stdout, stderr bytes.Buffer
	ioStreams := &terminal.IOStreams{Out: &stdout, ErrOut: &stderr}
	w := writer.New(ioStreams, &settings.Run{})
	testCtx := writer.WithWriter(ctx, w)

	err := runShow(testCtx, opts, ioStreams)
	require.Error(t, err)
	assert.Contains(t, strings.ToLower(err.Error()), "failed to load snapshot")
}

// createTestSnapshot builds a minimal snapshot for tests.
func createTestSnapshot() *resolver.Snapshot {
	return &resolver.Snapshot{
		Metadata: resolver.SnapshotMetadata{
			Solution:      "test-solution",
			Version:       "1.0.0",
			Timestamp:     time.Now(),
			Runtime:       resolver.SnapshotRuntime{Engine: resolver.SnapshotRuntimeComponent{Name: "scafctl", Version: "dev"}, CLI: resolver.SnapshotRuntimeComponent{Name: "scafctl", Version: "dev"}},
			TotalDuration: "1s",
			Status:        "success",
		},
		Resolvers: map[string]*resolver.SnapshotResolver{
			"test_resolver": {
				Status:        "success",
				Value:         "test-value",
				Phase:         1,
				Duration:      "100ms",
				ProviderCalls: 1,
			},
		},
		Phases:     []resolver.SnapshotPhase{},
		Parameters: map[string]any{},
	}
}

func createMultiPhaseSnapshot() *resolver.Snapshot {
	return &resolver.Snapshot{
		Metadata: resolver.SnapshotMetadata{
			Solution:      "multi-phase-app",
			Version:       "2.1.0",
			Timestamp:     time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC),
			Runtime:       resolver.SnapshotRuntime{Engine: resolver.SnapshotRuntimeComponent{Name: "scafctl", Version: "1.0.0"}, CLI: resolver.SnapshotRuntimeComponent{Name: "scafctl", Version: "1.0.0"}},
			TotalDuration: "350ms",
			Status:        "failed",
		},
		Parameters: map[string]any{"env": "prod", "region": "us-east-1"},
		Phases: []resolver.SnapshotPhase{
			{Phase: 1, Duration: "120ms", Resolvers: []string{"env", "region"}},
			{Phase: 2, Duration: "230ms", Resolvers: []string{"endpoint"}},
		},
		Resolvers: map[string]*resolver.SnapshotResolver{
			"env":      {Status: "success", Phase: 1, Duration: "80ms", ProviderCalls: 1, Value: "prod"},
			"region":   {Status: "success", Phase: 1, Duration: "120ms", ProviderCalls: 1, Value: "us-east-1"},
			"endpoint": {Status: "failed", Phase: 2, DependsOn: []string{"env"}, Duration: "230ms", ProviderCalls: 2, Error: "dial tcp timeout"},
		},
	}
}

func BenchmarkCommandSnapshot(b *testing.B) {
	cliParams := &settings.Run{}
	ioStreams := &terminal.IOStreams{}

	b.ResetTimer()
	for b.Loop() {
		CommandSnapshot(cliParams, ioStreams, "get")
	}
}
