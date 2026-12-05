// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package refactor

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/MakeNowJust/heredoc/v2"
	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/cmd/cmdutil"
	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/fs"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	pkgrefactor "github.com/oakwood-commons/scafctl/pkg/refactor"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/load"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
)

// RenameEditOutput describes a single source-preserving text edit.
type RenameEditOutput struct {
	Line      int    `json:"line" yaml:"line" doc:"1-based start line" maximum:"1000000" example:"12"`
	Column    int    `json:"column" yaml:"column" doc:"1-based start column" maximum:"100000" example:"5"`
	EndLine   int    `json:"endLine" yaml:"endLine" doc:"1-based exclusive end line" maximum:"1000000" example:"12"`
	EndColumn int    `json:"endColumn" yaml:"endColumn" doc:"1-based exclusive end column" maximum:"100000" example:"16"`
	NewText   string `json:"newText" yaml:"newText" doc:"Replacement text" maxLength:"1024" example:"env"`
}

// RenameOutput represents the structured output of a refactor rename operation.
type RenameOutput struct {
	Kind        string             `json:"kind" yaml:"kind" doc:"Symbol kind" maxLength:"32" example:"resolver"`
	File        string             `json:"file" yaml:"file" doc:"Target solution file path" maxLength:"1024" example:"./solution.yaml"`
	OldName     string             `json:"oldName" yaml:"oldName" doc:"Previous symbol name" maxLength:"255" example:"environment"`
	NewName     string             `json:"newName" yaml:"newName" doc:"New symbol name" maxLength:"255" example:"env"`
	Occurrences int                `json:"occurrences" yaml:"occurrences" doc:"Number of occurrences updated" maximum:"100000" example:"3"`
	DryRun      bool               `json:"dryRun,omitempty" yaml:"dryRun,omitempty" doc:"Whether this was a dry run"`
	Edits       []RenameEditOutput `json:"edits" yaml:"edits" doc:"Source edits applied or planned" maxItems:"100000"`
}

// renameOptions holds flags for a `refactor rename <kind>` command.
type renameOptions struct {
	File      string
	DryRun    bool
	CliParams *settings.Run
	IOStreams *terminal.IOStreams
	flags.KvxOutputFlags
}

func (o *renameOptions) kvxOptions(ctx context.Context, kind string) *kvx.OutputOptions {
	binaryName := settings.CliBinaryName
	if o.CliParams != nil && o.CliParams.BinaryName != "" {
		binaryName = o.CliParams.BinaryName
	}
	appName := o.AppName
	if appName == "" {
		appName = binaryName + " refactor rename " + kind
	}
	noColor := o.CliParams != nil && o.CliParams.NoColor
	return flags.ToKvxOutputOptions(&o.KvxOutputFlags,
		kvx.WithIOStreams(o.IOStreams),
		kvx.WithOutputContext(ctx),
		kvx.WithOutputNoColor(noColor),
		kvx.WithOutputAppName(appName),
		kvx.WithOutputColumnHints(map[string]tui.ColumnHint{
			"edits": {Hidden: true},
		}),
	)
}

// renameCommandConfig captures the kind-specific pieces of a `refactor rename
// <kind>` subcommand; the wiring is shared by newRenameCommand.
type renameCommandConfig struct {
	use     string // cobra Use line, e.g. "resolver <old-name> <new-name>"
	short   string
	long    string
	example string // uses settings.CliBinaryName as a placeholder for the binary name
	kind    string // symbol label used in output ("resolver"/"action")
	rename  renameFunc
}

// newRenameCommand builds a `refactor rename <kind>` subcommand. All rename
// subcommands share identical flag/context wiring and differ only by the
// kind-specific config, so the logic lives here once.
func newRenameCommand(cliParams *settings.Run, ioStreams *terminal.IOStreams, _ string, cfg renameCommandConfig) *cobra.Command {
	binaryName := settings.CliBinaryName
	if cliParams != nil && cliParams.BinaryName != "" {
		binaryName = cliParams.BinaryName
	}

	opts := &renameOptions{
		CliParams:      cliParams,
		IOStreams:      ioStreams,
		KvxOutputFlags: flags.KvxOutputFlags{AppName: binaryName + " refactor rename " + cfg.kind},
	}

	cmd := &cobra.Command{
		Use:          cfg.use,
		Short:        cfg.short,
		Long:         cfg.long,
		Example:      strings.ReplaceAll(cfg.example, settings.CliBinaryName, binaryName),
		Args:         cobra.ExactArgs(2),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			opts.FormatExplicit = cmd.Flags().Changed("output")
			opts.AppName = binaryName + " refactor rename " + cfg.kind
			ctx := settings.IntoContext(cmd.Context(), cliParams)
			ctx = logger.WithLogger(ctx, logger.FromContext(cmd.Context()))
			return runRename(ctx, opts, cfg.kind, cfg.rename, args[0], args[1])
		},
	}

	cmd.Flags().StringVarP(&opts.File, "file", "f", "", "Solution file path (auto-discovered if not provided)")
	cmd.Flags().BoolVar(&opts.DryRun, "dry-run", false, "Show what would change without modifying the file")
	flags.AddKvxOutputFlagsToStruct(cmd, &opts.KvxOutputFlags)

	return cmd
}

// CommandRenameResolver creates the `refactor rename resolver` command.
func CommandRenameResolver(cliParams *settings.Run, ioStreams *terminal.IOStreams, path string) *cobra.Command {
	return newRenameCommand(cliParams, ioStreams, path, renameCommandConfig{
		use:   "resolver <old-name> <new-name>",
		short: "Rename a resolver and update every reference to it",
		long: heredoc.Doc(`
			Rename a resolver and rewrite every reference to it -- dependsOn
			entries, rslvr values, CEL '_.name' uses, explicit template
			'._.name' uses, and the definition itself -- preserving comments,
			key order, and formatting.

			The rename refuses to run when any reference to the target resolver
			cannot be located byte-exact (for example a context-dependent bare
			'{{ .field }}' template reference, a '$'-rooted reference, or an
			inline reference nested inside a literal), so it never performs a
			partial rewrite that would silently break the solution.
		`),
		example: heredoc.Doc(`
			# Rename resolver 'environment' to 'env' in the discovered solution
			scafctl refactor rename resolver environment env

			# Target a specific file and preview the change without writing
			scafctl refactor rename resolver environment env -f ./solution.yaml --dry-run
		`),
		kind:   "resolver",
		rename: pkgrefactor.RenameResolver,
	})
}

// renameFunc computes rename edits for a symbol of a specific kind.
type renameFunc func(sol *solution.Solution, oldName, newName string) (*pkgrefactor.RenameResult, error)

// runRename resolves the target file, computes the rename edits via pkg/refactor,
// and either writes the result or previews it (--dry-run). kind labels the symbol
// ("resolver", "action") in output.
func runRename(ctx context.Context, opts *renameOptions, kind string, rename renameFunc, oldName, newName string) error {
	w := writer.FromContext(ctx)

	if err := flags.ValidateKvxOutputFormat(opts.Output); err != nil {
		return fail(w, exitcode.InvalidInput, err)
	}

	resolvedPath := opts.File
	if resolvedPath == "" {
		// Rename mutates a file, so ambiguous auto-discovery must error (high
		// risk) rather than silently pick one of several matches.
		var err error
		resolvedPath, err = load.DiscoverPath(ctx, load.DiscoveryRiskHigh)
		if err != nil {
			return fail(w, exitcode.FileNotFound, fmt.Errorf("failed to resolve solution: %w", err))
		}
	}
	if resolvedPath == "-" {
		return fail(w, exitcode.ValidationFailed, errors.New("refactor rename requires a file path; stdin ('-') is not supported"))
	}

	raw, err := os.ReadFile(resolvedPath) //nolint:gosec // path resolved from user-provided solution reference
	if err != nil {
		return fail(w, exitcode.FileNotFound, fmt.Errorf("failed to read %s: %w", resolvedPath, err))
	}

	sol := &solution.Solution{}
	if err := sol.UnmarshalFromBytes(raw); err != nil {
		return fail(w, exitcode.FileNotFound, fmt.Errorf("failed to parse %s: %w", resolvedPath, err))
	}

	result, err := rename(sol, oldName, newName)
	if err != nil {
		return fail(w, exitcode.ValidationFailed, err)
	}

	newContent, err := result.Apply(raw)
	if err != nil {
		return fail(w, exitcode.GeneralError, fmt.Errorf("failed to apply rename: %w", err))
	}

	kvxOpts := opts.kvxOptions(ctx, kind)
	shouldKvx := cmdutil.ShouldUseKvx(kvxOpts)

	emitKvxRename := func(dryRun bool) error {
		out := buildRenameOutput(kind, resolvedPath, result, dryRun)
		if kvxOpts.Where != "" {
			filtered, fErr := kvx.FilterSliceWhere(kvxOpts.Where, out.Edits, nil)
			if fErr != nil {
				return fail(w, exitcode.InvalidInput, fErr)
			}
			out.Edits = filtered
			kvxOpts.Where = ""
		}
		if wErr := cmdutil.WriteKvxResult(kvxOpts, out); wErr != nil {
			return fail(w, exitcode.GeneralError, wErr)
		}
		return nil
	}

	if opts.DryRun {
		if shouldKvx {
			return emitKvxRename(true)
		}
		printRenamePreview(w, resolvedPath, kind, result)
		return nil
	}

	mode := os.FileMode(0o644)
	if fi, statErr := os.Stat(resolvedPath); statErr == nil {
		mode = fi.Mode().Perm()
	}
	if err := fs.WriteFileAtomic(resolvedPath, newContent, mode); err != nil {
		return fail(w, exitcode.GeneralError, fmt.Errorf("failed to write %s: %w", resolvedPath, err))
	}

	if shouldKvx {
		return emitKvxRename(false)
	}

	if w != nil {
		w.Successf("Renamed %s %q to %q (%d occurrence(s)) in %s", kind, oldName, newName, len(result.Edits), resolvedPath)
	}
	return nil
}

func buildRenameOutput(kind, file string, res *pkgrefactor.RenameResult, dryRun bool) RenameOutput {
	edits := make([]RenameEditOutput, 0, len(res.Edits))
	for _, e := range res.Edits {
		edits = append(edits, RenameEditOutput{
			Line:      e.Range.Start.Line,
			Column:    e.Range.Start.Column,
			EndLine:   e.Range.End.Line,
			EndColumn: e.Range.End.Column,
			NewText:   e.NewText,
		})
	}
	return RenameOutput{
		Kind:        kind,
		File:        file,
		OldName:     res.OldName,
		NewName:     res.NewName,
		Occurrences: len(res.Edits),
		DryRun:      dryRun,
		Edits:       edits,
	}
}

// fail prints err to stderr (when a writer is present) and returns it wrapped
// with the given exit code. The root command silences returned errors, so
// commands must surface their own messages.
func fail(w *writer.Writer, code int, err error) error {
	if w != nil {
		w.WriteError(err)
	}
	return exitcode.WithCode(err, code)
}

// printRenamePreview lists the planned edits without modifying the file.
func printRenamePreview(w *writer.Writer, path, kind string, res *pkgrefactor.RenameResult) {
	if w == nil {
		return
	}
	w.Plainlnf("Would rename %s %q to %q (%d occurrence(s)):", kind, res.OldName, res.NewName, len(res.Edits))
	for _, e := range res.Edits {
		w.Plainlnf("  %s:%d:%d  %s -> %s", path, e.Range.Start.Line, e.Range.Start.Column, res.OldName, res.NewName)
	}
}
