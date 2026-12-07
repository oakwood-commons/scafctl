// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

// Package snapshot provides the `get snapshot` subcommand, which loads and
// displays the contents of a resolver execution snapshot file.
package snapshot

import (
	"context"
	_ "embed"
	"fmt"
	"strings"

	"github.com/MakeNowJust/heredoc/v2"
	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/graphview"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
)

//go:embed snapshot_summary_schema.json
var snapshotSummarySchemaJSON []byte

//go:embed snapshot_resolvers_schema.json
var snapshotResolversSchemaJSON []byte

// ShowOptions holds options for the get snapshot command.
type ShowOptions struct {
	BinaryName   string
	SnapshotFile string
	Verbose      bool
	NoColor      bool
	IOStreams    *terminal.IOStreams

	// Detail switches the default summary card to the per-resolver kvx table/list.
	Detail bool

	// kvx output integration (-o/--output, -i/--interactive, -e/--expression, -w/--where)
	flags.KvxOutputFlags
}

// CommandSnapshot creates the `get snapshot` subcommand.
func CommandSnapshot(cliParams *settings.Run, ioStreams *terminal.IOStreams, _ string) *cobra.Command {
	opts := &ShowOptions{}
	binaryName := cliParams.BinaryName
	if binaryName == "" {
		binaryName = settings.CliBinaryName
	}

	cmd := &cobra.Command{
		Use:          "snapshot [snapshot-file]",
		Aliases:      []string{"snapshots", "snap", "snaps"},
		Short:        "Display snapshot contents",
		SilenceUsage: true,
		Long: heredoc.Doc(`
			Load and display the contents of a snapshot file.

			By default, a kvx detail card summary is shown (metadata, resolver counts,
			and phases). Use --detail to inspect every resolver in a kvx table/card
			view, -o graph to render the recorded execution phases as a DAG, -i to
			browse the snapshot DAG interactively, or -o/--output to emit structured
			data (json, yaml, table, etc.).
		`),
		Example: heredoc.Docf(`
			# Show snapshot summary card (default)
			$ %s get snapshot snapshot.json

			# Render recorded execution phases as a terminal DAG
			$ %s get snapshot snapshot.json -o graph

			# Browse snapshot phases interactively in the DAG TUI
			$ %s get snapshot snapshot.json -i

			# Emit the full snapshot as JSON
			$ %s get snapshot snapshot.json -o json

			# List all resolvers in a kvx table (with values via --verbose)
			$ %s get snapshot snapshot.json --detail --verbose
		`, binaryName, binaryName, binaryName, binaryName, binaryName),
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			opts.SnapshotFile = args[0]
			opts.BinaryName = cliParams.BinaryName
			opts.Verbose = cliParams.Verbose
			opts.NoColor = cliParams.NoColor
			opts.IOStreams = ioStreams
			return runShow(cmd.Context(), opts, ioStreams)
		},
	}

	// Add kvx output flags (-o, -i, -e, -w).
	flags.AddKvxOutputFlagsToStruct(cmd, &opts.KvxOutputFlags)

	// --detail switches the default view to the per-resolver kvx table/list.
	cmd.Flags().BoolVar(&opts.Detail, "detail", false, "List every resolver with its status")

	return cmd
}

func runShow(ctx context.Context, opts *ShowOptions, ioStreams *terminal.IOStreams) error {
	if opts.BinaryName == "" {
		opts.BinaryName = settings.CliBinaryName
	}
	if opts.IOStreams == nil {
		opts.IOStreams = ioStreams
	}

	lgr := logger.FromContext(ctx)
	w := writer.FromContext(ctx)

	// Create a fallback Writer if one isn't in context (e.g., in tests)
	if w == nil {
		// Copy into a local so the ErrOut fixup below never mutates the
		// caller's shared IOStreams (ioStreams is a pointer).
		var streams terminal.IOStreams
		if ioStreams != nil {
			streams = *ioStreams
		}
		// Ensure ErrOut is non-nil to avoid panics in error paths.
		if streams.ErrOut == nil {
			streams.ErrOut = streams.Out
		}
		w = writer.New(&streams, settings.NewCliParams())
	}

	writeErr := func(err error) {
		w.Errorf("%v", err)
	}

	// Load snapshot
	lgr.V(-1).Info("loading snapshot", "file", opts.SnapshotFile)
	snapshot, err := resolver.LoadSnapshot(opts.SnapshotFile)
	if err != nil {
		err = fmt.Errorf("failed to load snapshot: %w", err)
		writeErr(err)
		return exitcode.WithCode(err, exitcode.FileNotFound)
	}

	// Graph format (-o graph) or bare interactive mode (-i without --detail / -o / -e / -w)
	// renders the recorded snapshot phases as a phased DAG via kvx x-kvx-graph.
	isGraphOutput := strings.EqualFold(opts.Output, string(kvx.OutputFormatGraph))
	isBareInteractive := opts.Interactive && !opts.Detail && !opts.FormatExplicit && opts.Expression == "" && opts.Where == ""
	if isGraphOutput || isBareInteractive {
		if err := opts.writeGraphOutput(ctx, snapshot); err != nil {
			code := exitcode.GeneralError
			if opts.Interactive && (opts.IOStreams == nil || !kvx.IsTerminal(opts.IOStreams.Out)) {
				code = exitcode.InvalidInput
			}
			err = fmt.Errorf("failed to write graph output: %w", err)
			writeErr(err)
			return exitcode.WithCode(err, code)
		}
		return nil
	}

	// Per-resolver detail table / interactive card-list view.
	// Explicit structured formats or CEL filters (-o json/yaml, -e, -w) fall
	// through to writeOutput below so canonical snapshot scripting queries
	// (e.g. --detail -o json or -e _.metadata.solution) remain intact.
	isDetailInteractive := opts.Detail && opts.Interactive && !opts.FormatExplicit && opts.Expression == "" && opts.Where == ""
	if opts.Detail && (!flags.ShouldUseKvx(&opts.KvxOutputFlags) || isDetailInteractive) {
		if !flags.ShouldUseKvx(&opts.KvxOutputFlags) && w.IsQuiet() {
			return nil
		}
		if err := opts.writeResolversOutput(ctx, snapshot); err != nil {
			code := exitcode.GeneralError
			if opts.Interactive && (opts.IOStreams == nil || opts.IOStreams.Out == nil || !kvx.IsTerminal(opts.IOStreams.Out)) {
				code = exitcode.InvalidInput
			}
			err = fmt.Errorf("failed to write resolver output: %w", err)
			writeErr(err)
			return exitcode.WithCode(err, code)
		}
		return nil
	}

	// Structured or filtered output requested via -o, -i, -e, or -w: emit raw
	// snapshot through kvx so scripting queries (-e _.metadata.solution, -o json)
	// keep the canonical snapshot schema.
	if flags.ShouldUseKvx(&opts.KvxOutputFlags) {
		if err := opts.writeOutput(ctx, snapshot); err != nil {
			code := exitcode.GeneralError
			if opts.Interactive && (opts.IOStreams == nil || opts.IOStreams.Out == nil || !kvx.IsTerminal(opts.IOStreams.Out)) {
				code = exitcode.InvalidInput
			}
			err = fmt.Errorf("failed to write output: %w", err)
			writeErr(err)
			return exitcode.WithCode(err, code)
		}
		return nil
	}

	// Default human-readable view: kvx detail card summary.
	if err := opts.showSummaryCard(snapshot, w); err != nil {
		err = fmt.Errorf("failed to render snapshot summary: %w", err)
		writeErr(err)
		return exitcode.WithCode(err, exitcode.GeneralError)
	}
	return nil
}

// writeOutput writes the raw structured snapshot using the shared kvx pipeline.
func (o *ShowOptions) writeOutput(ctx context.Context, snapshot *resolver.Snapshot) error {
	kvxOpts := flags.ToKvxOutputOptions(&o.KvxOutputFlags,
		kvx.WithOutputContext(ctx),
		kvx.WithOutputNoColor(o.NoColor),
		kvx.WithOutputAppName(o.BinaryName+" get snapshot"),
		kvx.WithIOStreams(o.IOStreams),
	)
	if err := flags.ValidateInteractiveOutputOptions(kvxOpts); err != nil {
		return err
	}

	return kvxOpts.Write(snapshot)
}

// writeGraphOutput renders the snapshot phases and resolvers as a phased DAG
// via kvx FormatGraph (or interactive x-kvx-graph TUI when -i is set).
func (o *ShowOptions) writeGraphOutput(ctx context.Context, snapshot *resolver.Snapshot) error {
	view, err := graphview.FilterWhere(graphview.FromSnapshot(snapshot), o.Where)
	if err != nil {
		return err
	}
	flagsCopy := o.KvxOutputFlags
	flagsCopy.Where = ""
	kvxOpts := flags.ToKvxOutputOptions(&flagsCopy,
		kvx.WithOutputContext(ctx),
		kvx.WithOutputFormat(kvx.OutputFormatGraph),
		kvx.WithOutputNoColor(o.NoColor),
		kvx.WithOutputAppName(o.BinaryName+" get snapshot"),
		kvx.WithOutputDisplaySchemaJSON(graphview.SchemaJSON()),
		kvx.WithIOStreams(o.IOStreams),
	)
	if err := flags.ValidateInteractiveOutputOptions(kvxOpts); err != nil {
		return err
	}
	return kvxOpts.Write(view)
}

// writeResolversOutput renders the per-resolver rows using kvx table/card-list
// output with column width caps and interactive detail drill-down.
func (o *ShowOptions) writeResolversOutput(ctx context.Context, snapshot *resolver.Snapshot) error {
	rows := graphview.BuildSnapshotResolverRows(snapshot)
	colOrder, colHints := snapshotResolversColumns(o.Verbose)
	kvxOpts := flags.ToKvxOutputOptions(&o.KvxOutputFlags,
		kvx.WithOutputContext(ctx),
		kvx.WithOutputNoColor(o.NoColor),
		kvx.WithOutputAppName(o.BinaryName+" get snapshot"),
		kvx.WithOutputDisplaySchemaJSON(snapshotResolversSchemaJSON),
		kvx.WithOutputColumnOrder(colOrder),
		kvx.WithOutputColumnHints(colHints),
		kvx.WithIOStreams(o.IOStreams),
	)
	if err := flags.ValidateInteractiveOutputOptions(kvxOpts); err != nil {
		return err
	}
	if len(rows) == 0 &&
		!kvx.IsStructuredFormat(kvxOpts.Format) &&
		!kvx.IsQuietFormat(kvxOpts.Format) &&
		kvxOpts.Format != kvx.OutputFormatTest &&
		!kvxOpts.Interactive {
		if w := writer.FromContext(ctx); w != nil {
			w.EmptyState("No resolvers recorded in snapshot.", "")
		}
		return nil
	}
	return kvxOpts.Write(rows)
}

// showSummaryCard renders the snapshot overview as an unclipped kvx detail card.
func (o *ShowOptions) showSummaryCard(snapshot *resolver.Snapshot, w *writer.Writer) error {
	if w == nil {
		return nil
	}
	hints, ds, err := tui.ParseSchemaWithDisplay(snapshotSummarySchemaJSON)
	if err != nil {
		return fmt.Errorf("parsing snapshot summary schema: %w", err)
	}
	noColor := o.NoColor || (o.IOStreams != nil && !kvx.IsTerminal(o.IOStreams.Out))
	summary := graphview.BuildSnapshotSummary(snapshot, o.Verbose)
	card, err := kvx.RenderCard(summary, tui.TableOptions{
		AppName:     o.BinaryName + " get snapshot",
		NoColor:     noColor,
		Schema:      ds,
		ColumnHints: hints,
	})
	if err != nil {
		return err
	}
	w.Plain(card)
	return nil
}

// snapshotResolversColumns returns the display column order and bounded width
// hints for the --detail per-resolver table.
func snapshotResolversColumns(verbose bool) ([]string, map[string]tui.ColumnHint) {
	if verbose {
		return []string{"name", "status", "phase", "duration", "providerCalls", "value", "valueSizeBytes", "sensitive", "error"},
			map[string]tui.ColumnHint{
				"name":           {DisplayName: "Name", MaxWidth: 20, Priority: 1},
				"status":         {DisplayName: "Status", MaxWidth: 10, Format: "status", Priority: 1},
				"phase":          {DisplayName: "Phase", MaxWidth: 5, Priority: 2},
				"duration":       {DisplayName: "Duration", MaxWidth: 10, Format: "duration", Priority: 2},
				"providerCalls":  {DisplayName: "Calls", MaxWidth: 5, Priority: 4},
				"value":          {DisplayName: "Value", MaxWidth: 16, Flex: true, Priority: 2},
				"valueSizeBytes": {DisplayName: "Size", MaxWidth: 6, Priority: 5},
				"sensitive":      {DisplayName: "Sensitive", MaxWidth: 9, Priority: 5},
				"error":          {DisplayName: "Error", MaxWidth: 22, Priority: 3},
				"failedAttempts": {Hidden: true},
			}
	}
	return []string{"name", "status", "phase", "duration", "providerCalls", "error"},
		map[string]tui.ColumnHint{
			"name":           {DisplayName: "Name", MaxWidth: 22, Priority: 1},
			"status":         {DisplayName: "Status", MaxWidth: 10, Format: "status", Priority: 1},
			"phase":          {DisplayName: "Phase", MaxWidth: 5, Priority: 2},
			"duration":       {DisplayName: "Duration", MaxWidth: 10, Format: "duration", Priority: 2},
			"providerCalls":  {DisplayName: "Calls", MaxWidth: 5, Priority: 3},
			"error":          {DisplayName: "Error", MaxWidth: 22, Flex: true, Priority: 3},
			"value":          {Hidden: true},
			"valueSizeBytes": {Hidden: true},
			"sensitive":      {Hidden: true},
			"failedAttempts": {Hidden: true},
		}
}
