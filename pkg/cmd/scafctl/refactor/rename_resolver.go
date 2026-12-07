// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package refactor

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/MakeNowJust/heredoc/v2"
	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/cmd/cmdutil"
	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/fs"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	pkgrefactor "github.com/oakwood-commons/scafctl/pkg/refactor"
	"github.com/oakwood-commons/scafctl/pkg/refindex"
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
	File      string `json:"file,omitempty" yaml:"file,omitempty" doc:"Target file path" maxLength:"1024" example:"./solution.yaml"`
	Line      int    `json:"line" yaml:"line" doc:"1-based start line" maximum:"1000000" example:"12"`
	Column    int    `json:"column" yaml:"column" doc:"1-based start column" maximum:"100000" example:"5"`
	EndLine   int    `json:"endLine" yaml:"endLine" doc:"1-based exclusive end line" maximum:"1000000" example:"12"`
	EndColumn int    `json:"endColumn" yaml:"endColumn" doc:"1-based exclusive end column" maximum:"100000" example:"16"`
	NewText   string `json:"newText" yaml:"newText" doc:"Replacement text" maxLength:"1024" example:"env"`
}

// RenameFileOutput describes the planned or applied edits for a single file.
type RenameFileOutput struct {
	Path        string             `json:"path" yaml:"path" doc:"Target file path" maxLength:"1024" example:"templates/main.tf"`
	Occurrences int                `json:"occurrences" yaml:"occurrences" doc:"Number of occurrences updated in this file" maximum:"100000" example:"2"`
	Edits       []RenameEditOutput `json:"edits" yaml:"edits" doc:"Source edits in this file" maxItems:"100000"`
}

// RenameOutput represents the structured output of a refactor rename operation.
type RenameOutput struct {
	Kind        string             `json:"kind" yaml:"kind" doc:"Symbol kind" maxLength:"32" example:"resolver"`
	File        string             `json:"file" yaml:"file" doc:"Target solution file path" maxLength:"1024" example:"./solution.yaml"`
	OldName     string             `json:"oldName" yaml:"oldName" doc:"Previous symbol name" maxLength:"255" example:"environment"`
	NewName     string             `json:"newName" yaml:"newName" doc:"New symbol name" maxLength:"255" example:"env"`
	Occurrences int                `json:"occurrences" yaml:"occurrences" doc:"Number of occurrences updated" maximum:"100000" example:"3"`
	DryRun      bool               `json:"dryRun,omitempty" yaml:"dryRun,omitempty" doc:"Whether this was a dry run"`
	Incomplete  bool               `json:"incomplete,omitempty" yaml:"incomplete,omitempty" doc:"Whether external template discovery could not statically resolve all inputs"`
	Reasons     []string           `json:"reasons,omitempty" yaml:"reasons,omitempty" doc:"Human-readable discovery caveats or skipped out-of-tree notes" maxItems:"1000"`
	Files       []RenameFileOutput `json:"files,omitempty" yaml:"files,omitempty" doc:"Per-file edit summaries" maxItems:"10000"`
	Edits       []RenameEditOutput `json:"edits" yaml:"edits" doc:"Source edits applied or planned" maxItems:"100000"`
}

// renameOptions holds flags for a `refactor rename <kind>` command.
type renameOptions struct {
	File             string
	DryRun           bool
	IncludeTemplates bool
	CliParams        *settings.Run
	IOStreams        *terminal.IOStreams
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
			"edits":   {Hidden: true},
			"files":   {Hidden: true},
			"reasons": {Hidden: true},
		}),
	)
}

// renameCommandConfig captures the kind-specific pieces of a `refactor rename
// <kind>` subcommand; the wiring is shared by newRenameCommand.
type renameCommandConfig struct {
	use        string // cobra Use line, e.g. "resolver <old-name> <new-name>"
	short      string
	long       string
	example    string // uses settings.CliBinaryName as a placeholder for the binary name
	symbolKind refindex.SymbolKind
}

// newRenameCommand builds a `refactor rename <kind>` subcommand. All rename
// subcommands share identical flag/context wiring and differ only by the
// kind-specific config, so the logic lives here once.
func newRenameCommand(cliParams *settings.Run, ioStreams *terminal.IOStreams, _ string, cfg renameCommandConfig) *cobra.Command {
	binaryName := settings.CliBinaryName
	if cliParams != nil && cliParams.BinaryName != "" {
		binaryName = cliParams.BinaryName
	}
	kindLabel := cfg.symbolKind.String()

	opts := &renameOptions{
		CliParams:      cliParams,
		IOStreams:      ioStreams,
		KvxOutputFlags: flags.KvxOutputFlags{AppName: binaryName + " refactor rename " + kindLabel},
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
			opts.AppName = binaryName + " refactor rename " + kindLabel
			ctx := settings.IntoContext(cmd.Context(), cliParams)
			ctx = logger.WithLogger(ctx, logger.FromContext(cmd.Context()))
			return runRename(ctx, opts, cfg.symbolKind, args[0], args[1])
		},
	}

	cmd.Flags().StringVarP(&opts.File, "file", "f", "", "Solution file path (auto-discovered if not provided)")
	cmd.Flags().BoolVar(&opts.DryRun, "dry-run", false, "Show what would change without modifying any files")
	cmd.Flags().BoolVar(&opts.IncludeTemplates, "include-templates", false, "Also rewrite references in discovered external template files (bundle.include and directory providers)")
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

			By default only the solution YAML file is edited. Pass
			--include-templates to also rewrite byte-exact references inside
			discovered in-tree external template files (bundle.include globs and
			directory provider paths); files outside the solution directory are
			reported and never modified.
		`),
		example: heredoc.Doc(`
			# Rename resolver 'environment' to 'env' in the discovered solution
			scafctl refactor rename resolver environment env

			# Target a specific file and preview the change without writing
			scafctl refactor rename resolver environment env -f ./solution.yaml --dry-run

			# Preview renaming across the solution and discovered external template files
			scafctl refactor rename resolver environment env -f ./solution.yaml --include-templates --dry-run
		`),
		symbolKind: refindex.SymbolResolver,
	})
}

// runRename resolves the target file, computes the rename edits via pkg/refactor,
// and either writes the result or previews it (--dry-run).
func runRename(ctx context.Context, opts *renameOptions, kind refindex.SymbolKind, oldName, newName string) error {
	w := writer.FromContext(ctx)
	kindLabel := kind.String()

	if err := flags.ValidateKvxOutputFormat(opts.Output); err != nil {
		return fail(w, exitcode.InvalidInput, err)
	}

	resolvedPath := opts.File
	if resolvedPath == "" {
		// Rename mutates files, so ambiguous auto-discovery must error (high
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
	// Set the path before unmarshalling so SourceMap/Range positions carry the
	// exact file key required by ApplyMulti / ApplyAll.
	sol.SetPath(resolvedPath)
	if err := sol.UnmarshalFromBytes(raw); err != nil {
		return fail(w, exitcode.FileNotFound, fmt.Errorf("failed to parse %s: %w", resolvedPath, err))
	}

	var renameOpts pkgrefactor.RenameOptions
	if opts.IncludeTemplates {
		absPath, absErr := filepath.Abs(resolvedPath)
		if absErr != nil {
			absPath = resolvedPath
		}
		renameOpts = pkgrefactor.RenameOptions{
			IncludeTemplates: true,
			SolutionDir:      filepath.Dir(absPath),
		}
	}

	result, err := pkgrefactor.RenameSymbolWithTemplates(sol, kind, oldName, newName, renameOpts)
	if err != nil {
		return fail(w, exitcode.ValidationFailed, err)
	}

	rewritten, err := result.ApplyAll()
	if err != nil {
		return fail(w, exitcode.GeneralError, fmt.Errorf("failed to apply rename: %w", err))
	}

	kvxOpts := opts.kvxOptions(ctx, kindLabel)
	shouldKvx := cmdutil.ShouldUseKvx(kvxOpts)

	// Prepare and validate structured output (including -w/--where CEL filters)
	// before mutating disk so an invalid filter fails cleanly without side effects.
	var preparedOut RenameOutput
	if shouldKvx {
		preparedOut = buildRenameOutput(kindLabel, resolvedPath, result, opts.DryRun)
		if kvxOpts.Where != "" {
			filtered, fErr := kvx.FilterSliceWhere(kvxOpts.Where, preparedOut.Edits, nil)
			if fErr != nil {
				return fail(w, exitcode.InvalidInput, fErr)
			}
			preparedOut.Edits = filtered
			kvxOpts.Where = ""
		}
	}

	if opts.DryRun {
		emitDiscoveryWarnings(w, result)
		if shouldKvx {
			if wErr := cmdutil.WriteKvxResult(kvxOpts, preparedOut); wErr != nil {
				return fail(w, exitcode.GeneralError, wErr)
			}
			return nil
		}
		printRenamePreview(w, resolvedPath, kindLabel, result)
		return nil
	}

	targets := make([]fileWriteTarget, 0, len(result.Files))
	for _, fe := range result.Files {
		targets = append(targets, fileWriteTarget{
			path: fe.Path,
			data: rewritten[fe.Path],
		})
	}
	if err := writeFilesChecked(targets, fs.WriteFileAtomic); err != nil {
		return fail(w, exitcode.GeneralError, err)
	}

	emitDiscoveryWarnings(w, result)

	if shouldKvx {
		if wErr := cmdutil.WriteKvxResult(kvxOpts, preparedOut); wErr != nil {
			return fail(w, exitcode.GeneralError, wErr)
		}
		return nil
	}

	if w != nil {
		if len(result.Files) <= 1 {
			w.Successf("Renamed %s %q to %q (%d occurrence(s)) in %s", kindLabel, oldName, newName, len(result.Edits), resolvedPath)
		} else {
			w.Successf("Renamed %s %q to %q (%d occurrence(s)) across %d file(s)", kindLabel, oldName, newName, len(result.Edits), len(result.Files))
			for _, fe := range result.Files {
				w.Sublinef("%s (%d occurrence(s))", fe.Path, len(fe.Edits))
			}
		}
	}
	return nil
}

type fileWriteTarget struct {
	path string
	data []byte
	mode os.FileMode
}

// preflightWriteTargets verifies every target exists as a writable regular file
// and that each target's parent directory accepts temp file creation before any
// file is modified on disk.
func preflightWriteTargets(targets []fileWriteTarget) error {
	checkedDirs := make(map[string]bool, len(targets))
	for i := range targets {
		p := targets[i].path
		fi, err := os.Stat(p)
		if err != nil {
			return fmt.Errorf("preflight check failed for %s: %w (no files were modified)", p, err)
		}
		if !fi.Mode().IsRegular() {
			return fmt.Errorf("preflight check failed for %s: target is not a regular file (no files were modified)", p)
		}
		targets[i].mode = fi.Mode().Perm()

		dir := filepath.Dir(p)
		base := filepath.Base(p)
		dirRoot, rootErr := os.OpenRoot(dir)
		if rootErr != nil {
			return fmt.Errorf("preflight check failed for %s: %w (no files were modified)", p, rootErr)
		}
		f, openErr := dirRoot.OpenFile(base, os.O_WRONLY, 0)
		_ = dirRoot.Close()
		if openErr != nil {
			return fmt.Errorf("preflight check failed for %s: %w (no files were modified)", p, openErr)
		}
		_ = f.Close()

		if !checkedDirs[dir] {
			probe, probeErr := os.CreateTemp(dir, "."+base+".preflight-*")
			if probeErr != nil {
				return fmt.Errorf("preflight check failed for directory %s: %w (no files were modified)", dir, probeErr)
			}
			probeName := probe.Name()
			_ = probe.Close()
			_ = os.Remove(probeName)
			checkedDirs[dir] = true
		}
	}
	return nil
}

// writeFilesChecked runs pre-flight writability checks across all targets, then
// writes each target via writeFn. On a post-preflight failure, it stops and
// returns an exact written/unwritten report.
func writeFilesChecked(targets []fileWriteTarget, writeFn func(path string, data []byte, mode os.FileMode) error) error {
	if err := preflightWriteTargets(targets); err != nil {
		return err
	}
	written := make([]string, 0, len(targets))
	for i, t := range targets {
		if err := writeFn(t.path, t.data, t.mode); err != nil {
			unwritten := make([]string, 0, len(targets)-i)
			for _, rem := range targets[i:] {
				unwritten = append(unwritten, rem.path)
			}
			if len(written) == 0 {
				return fmt.Errorf("failed to write %s: %w (written: none; unwritten: %s)",
					t.path, err, strings.Join(unwritten, ", "))
			}
			return fmt.Errorf("partial multi-file write failure on %s: %w (written (%d): %s; unwritten (%d): %s)",
				t.path, err, len(written), strings.Join(written, ", "), len(unwritten), strings.Join(unwritten, ", "))
		}
		written = append(written, t.path)
	}
	return nil
}

func emitDiscoveryWarnings(w *writer.Writer, res *pkgrefactor.RenameResult) {
	if w == nil || (!res.Incomplete && len(res.Reasons) == 0) {
		return
	}
	if res.Incomplete {
		w.Warningf("External template discovery was incomplete; some runtime-chosen template files may not have been updated:")
		for _, reason := range res.Reasons {
			w.Warningf("  - %s", reason)
		}
		return
	}
	for _, reason := range res.Reasons {
		w.Warningf("%s", reason)
	}
}

func buildRenameOutput(kind, file string, res *pkgrefactor.RenameResult, dryRun bool) RenameOutput {
	edits := make([]RenameEditOutput, 0, len(res.Edits))
	for _, e := range res.Edits {
		edits = append(edits, RenameEditOutput{
			File:      e.Range.Start.File,
			Line:      e.Range.Start.Line,
			Column:    e.Range.Start.Column,
			EndLine:   e.Range.End.Line,
			EndColumn: e.Range.End.Column,
			NewText:   e.NewText,
		})
	}
	files := make([]RenameFileOutput, 0, len(res.Files))
	for _, fe := range res.Files {
		fEdits := make([]RenameEditOutput, 0, len(fe.Edits))
		for _, e := range fe.Edits {
			fEdits = append(fEdits, RenameEditOutput{
				File:      e.Range.Start.File,
				Line:      e.Range.Start.Line,
				Column:    e.Range.Start.Column,
				EndLine:   e.Range.End.Line,
				EndColumn: e.Range.End.Column,
				NewText:   e.NewText,
			})
		}
		files = append(files, RenameFileOutput{
			Path:        fe.Path,
			Occurrences: len(fe.Edits),
			Edits:       fEdits,
		})
	}
	return RenameOutput{
		Kind:        kind,
		File:        file,
		OldName:     res.OldName,
		NewName:     res.NewName,
		Occurrences: len(res.Edits),
		DryRun:      dryRun,
		Incomplete:  res.Incomplete,
		Reasons:     res.Reasons,
		Files:       files,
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

// printRenamePreview lists the planned edits without modifying any files.
func printRenamePreview(w *writer.Writer, path, kind string, res *pkgrefactor.RenameResult) {
	if w == nil {
		return
	}
	if len(res.Files) <= 1 {
		w.Plainlnf("Would rename %s %q to %q (%d occurrence(s)):", kind, res.OldName, res.NewName, len(res.Edits))
		for _, e := range res.Edits {
			f := e.Range.Start.File
			if f == "" {
				f = path
			}
			w.Plainlnf("  %s:%d:%d  %s -> %s", f, e.Range.Start.Line, e.Range.Start.Column, res.OldName, res.NewName)
		}
		return
	}
	w.Plainlnf("Would rename %s %q to %q (%d occurrence(s) across %d file(s)):", kind, res.OldName, res.NewName, len(res.Edits), len(res.Files))
	for _, fe := range res.Files {
		w.Plainlnf("  %s (%d occurrence(s)):", fe.Path, len(fe.Edits))
		for _, e := range fe.Edits {
			w.Plainlnf("    %s:%d:%d  %s -> %s", fe.Path, e.Range.Start.Line, e.Range.Start.Column, res.OldName, res.NewName)
		}
	}
}
