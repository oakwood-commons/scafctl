// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package validate

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/MakeNowJust/heredoc/v2"
	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/cmd/scafctl/validate/render"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	pkglint "github.com/oakwood-commons/scafctl/pkg/lint"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution/load"
	"github.com/oakwood-commons/scafctl/pkg/solution/prepare"
	"github.com/oakwood-commons/scafctl/pkg/solution/source"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/output"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// SolutionOptions holds flags and runtime dependencies for solution validation
// (shared by bare 'validate', 'validate solution', and the hidden 'lint' shims).
type SolutionOptions struct {
	BinaryName     string
	Subcommand     string
	File           string
	Files          []string
	Exclude        []string
	Severity       string
	Fix            bool
	FixDryRun      bool
	Diff           bool
	Strict         bool
	KvxOutputFlags flags.KvxOutputFlags
	CliParams      *settings.Run
	IOStreams      *terminal.IOStreams
	positionalRef  bool
}

func (o *SolutionOptions) effectiveTargets() []string {
	if len(o.Files) > 0 {
		out := make([]string, 0, len(o.Files))
		if o.File != "" {
			out = append(out, o.File)
		}
		for _, f := range o.Files {
			if f != o.File {
				out = append(out, f)
			}
		}
		return out
	}
	if o.File != "" {
		return []string{o.File}
	}
	return nil
}

func (o *SolutionOptions) lintOptions(ctx context.Context) []pkglint.Option {
	binName := ""
	if o != nil {
		binName = o.BinaryName
		if binName == "" && o.CliParams != nil {
			binName = o.CliParams.BinaryName
		}
	}
	if binName == "" {
		binName = settings.BinaryNameFromContext(ctx)
	}
	return []pkglint.Option{
		pkglint.WithOfficialFromContext(ctx),
		pkglint.WithStrict(o.Strict),
		pkglint.WithDescriptorCache(plugin.OfflineDescriptorConfig{
			BinaryName: binName,
		}),
	}
}

func (o *SolutionOptions) appName() string {
	bin := o.BinaryName
	var cmdPrefix []string
	if o.CliParams != nil {
		if bin == "" && o.CliParams.BinaryName != "" {
			bin = o.CliParams.BinaryName
		}
		cmdPrefix = o.CliParams.CommandPrefix
	}
	if bin == "" {
		bin = settings.CliBinaryName
	}
	sub := o.Subcommand
	if sub == "" {
		sub = "validate"
	}
	return settings.InvocationPrefix(bin, cmdPrefix) + " " + sub
}

func (o *SolutionOptions) fixCommandLabel() string {
	if strings.HasPrefix(o.Subcommand, "lint") {
		return "lint --fix"
	}
	return "validate --fix"
}

func (o *SolutionOptions) isQuietOutput() bool {
	return strings.EqualFold(strings.TrimSpace(o.KvxOutputFlags.Output), "quiet")
}

func (o *SolutionOptions) noColor() bool {
	if o.CliParams != nil {
		return o.CliParams.NoColor
	}
	return false
}

func resetSolutionSliceFlags(cmd *cobra.Command, opts *SolutionOptions) {
	if opts != nil {
		opts.Files = nil
		opts.Exclude = nil
		opts.File = ""
		opts.positionalRef = false
	}
	if cmd == nil {
		return
	}
	for _, name := range []string{"file", "exclude"} {
		if f := cmd.Flags().Lookup(name); f != nil {
			if sv, ok := f.Value.(pflag.SliceValue); ok {
				_ = sv.Replace(nil)
			}
			f.Changed = false
		}
	}
}

func validateSeverityAndStrict(severity string, strict bool) error {
	sev := strings.ToLower(strings.TrimSpace(severity))
	switch sev {
	case "", string(pkglint.SeverityError), string(pkglint.SeverityWarning), string(pkglint.SeverityInfo):
	default:
		return fmt.Errorf("invalid --severity value %q (valid: error, warning, info)", severity)
	}
	if strict && sev == string(pkglint.SeverityError) {
		return errors.New("--strict cannot be combined with --severity error (strict mode treats warnings as fatal)")
	}
	return nil
}

// ValidationRuleSummaryText renders the KnownRules summary under a validation-first header.
func ValidationRuleSummaryText() string {
	return strings.Replace(pkglint.RuleSummaryText(), "LINT RULES (", "VALIDATION RULES (", 1)
}

// CommandValidateSolution creates the 'validate solution' subcommand.
func CommandValidateSolution(cliParams *settings.Run, ioStreams *terminal.IOStreams, _ string) *cobra.Command {
	opts := &SolutionOptions{
		CliParams:  cliParams,
		IOStreams:  ioStreams,
		Subcommand: "validate solution",
	}

	binaryName := settings.CliBinaryName
	var cmdPrefix []string
	if cliParams != nil {
		if cliParams.BinaryName != "" {
			binaryName = cliParams.BinaryName
		}
		cmdPrefix = cliParams.CommandPrefix
	}
	invPrefix := settings.InvocationPrefix(binaryName, cmdPrefix)

	cCmd := &cobra.Command{
		Use:     "solution [name[@version]]",
		Aliases: []string{"sol", "s", "solutions"},
		Short:   fmt.Sprintf("Validate one or more %s solutions", binaryName),
		Long: strings.ReplaceAll(heredoc.Docf(`
			Validate one or more solutions against the JSON Schema, expression/template
			compilers, dependency graph, provider schemas, and authoring rules.

			Errors (including schema violations) always fail. Warnings are surfaced
			by default and become fatal when --strict is passed. --strict also
			requires official providers to be declared in bundle.plugins, matching
			'run --strict'.

			%s

			  Run 'scafctl validate rules' for the full rule list with descriptions,
			  or 'scafctl validate rules <name>' to explain a single rule.

			EXIT CODES:
			  0  Solution is valid (no errors; warnings allowed unless --strict)
			  2  Validation failed (errors, pending preview fixes, or warnings with --strict)
			  3  Invalid input (malformed reference, invalid glob, or conflicting flags)
			  4  Solution file, matched target, or catalog artifact not found
			  7  Configuration error (unknown or unconfigured catalog)
			  8  Catalog error (catalog unreachable or fetch failed)
		`, ValidationRuleSummaryText()), settings.CliBinaryName, invPrefix),
		Example: strings.ReplaceAll(heredoc.Doc(`
			# Validate the auto-discovered solution
			scafctl validate solution

			# Validate a specific solution file
			scafctl validate solution -f ./my-solution.yaml

			# Validate multiple files, directories, and globs while excluding fixtures
			scafctl validate solution -f actions.yaml -f examples/solutions -f "tests/**/*.yaml" --exclude "**/bad-*/**"

			# Treat warnings as fatal and require official providers to be declared
			scafctl validate solution -f ./my-solution.yaml --strict

			# Auto-fix fixable findings (or preview as a unified diff)
			scafctl validate solution -f ./my-solution.yaml --fix
			scafctl validate solution -f ./my-solution.yaml --fix-dry-run --diff

			# Output structured JSON for CI integration
			scafctl validate solution -f ./my-solution.yaml -o json
		`), settings.CliBinaryName, invPrefix),
		Args:         cobra.MaximumNArgs(1),
		PreRunE:      NewSolutionPreRunE(opts, cliParams, ioStreams, "validate solution"),
		RunE:         NewSolutionRunE(opts, cliParams, ioStreams),
		SilenceUsage: true,
	}

	RegisterSolutionFlags(cCmd, opts)

	return cCmd
}

// RegisterSolutionFlags binds the unified solution validation flags onto cmd.
func RegisterSolutionFlags(cmd *cobra.Command, opts *SolutionOptions) {
	cmd.Flags().StringArrayVarP(&opts.Files, "file", "f", nil, "Solution file, directory, or glob path (repeatable; auto-discovered if not provided, use '-' for stdin)")
	cmd.Flags().StringArrayVar(&opts.Exclude, "exclude", nil, "Glob pattern to exclude when expanding targets (repeatable)")
	cmd.Flags().StringVar(&opts.Severity, "severity", "info", "Minimum severity to report: error, warning, info")
	cmd.Flags().BoolVar(&opts.Fix, "fix", false, "Automatically fix fixable findings (e.g. rename hyphenated resolvers to camelCase) and write the result")
	cmd.Flags().BoolVar(&opts.FixDryRun, "fix-dry-run", false, "Report which findings would be fixed without writing any changes")
	cmd.Flags().BoolVar(&opts.Diff, "diff", false, "With --fix or --fix-dry-run, print a unified diff of the fixes instead of writing (implies no write)")
	cmd.Flags().BoolVar(&opts.Strict, "strict", false, "Treat warnings as fatal and require official providers to be declared in bundle.plugins, as 'run --strict' does (errors and schema violations are always fatal)")
	flags.AddKvxOutputFlagsToStruct(cmd, &opts.KvxOutputFlags)
}

// NewSolutionPreRunE validates CLI targets, --exclude combinations, and positional references.
func NewSolutionPreRunE(opts *SolutionOptions, cliParams *settings.Run, ioStreams *terminal.IOStreams, subcmd string) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, args []string) error {
		opts.positionalRef = false
		opts.File = ""
		opts.Subcommand = subcmd

		fail := func(err error) error {
			defer resetSolutionSliceFlags(cmd, opts)
			var w *writer.Writer
			if cmd != nil && cmd.Context() != nil {
				w = writer.FromContext(cmd.Context())
			}
			if w == nil && ioStreams != nil {
				p := cliParams
				if p == nil {
					p = settings.NewCliParams()
				}
				w = writer.New(ioStreams, p)
			}
			if w != nil {
				w.WriteError(err)
			}
			return exitcode.WithCode(err, exitcode.InvalidInput)
		}

		bin := settings.CliBinaryName
		var cmdPrefix []string
		if cliParams != nil {
			if cliParams.BinaryName != "" {
				bin = cliParams.BinaryName
			}
			cmdPrefix = cliParams.CommandPrefix
		}
		cmdUsage := settings.InvocationPrefix(bin, cmdPrefix) + " " + subcmd

		ctx := context.Background()
		if cmd != nil && cmd.Context() != nil {
			ctx = cmd.Context()
		}

		if err := validateSeverityAndStrict(opts.Severity, opts.Strict); err != nil {
			return fail(err)
		}

		targets := opts.effectiveTargets()
		if len(opts.Exclude) > 0 {
			switch {
			case len(args) > 0:
				return fail(fmt.Errorf("--exclude cannot be combined with a positional catalog or remote reference; pass local files, directories, or globs via -f/--file"))
			case len(targets) == 0:
				return fail(fmt.Errorf("--exclude requires at least one -f/--file target (directory, glob, or file list)"))
			case slices.Contains(targets, "-"):
				return fail(fmt.Errorf("--exclude cannot be combined with stdin ('-')"))
			}
		}

		for _, t := range targets {
			if err := pkglint.ValidateLintFileTarget(ctx, t, cmdUsage); err != nil {
				return fail(err)
			}
		}

		if len(args) > 0 {
			firstFileFlag := ""
			if len(targets) > 0 {
				firstFileFlag = targets[0]
			}
			if _, err := source.ValidatePositionalRef(args[0], firstFileFlag, cmdUsage); err != nil {
				return fail(err)
			}
			opts.File = args[0]
			opts.positionalRef = true
		} else if len(targets) == 1 {
			opts.File = targets[0]
		}
		return nil
	}
}

// NewSolutionRunE prepares the command context and executes RunSolution.
func NewSolutionRunE(opts *SolutionOptions, cliParams *settings.Run, ioStreams *terminal.IOStreams) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, _ []string) error {
		defer resetSolutionSliceFlags(cmd, opts)

		baseCtx := context.Background()
		if cmd != nil && cmd.Context() != nil {
			baseCtx = cmd.Context()
		}
		ctx := baseCtx
		if cliParams != nil {
			ctx = settings.IntoContext(ctx, cliParams)
		}
		if lgr := logger.FromContext(baseCtx); lgr != nil {
			ctx = logger.WithLogger(ctx, lgr)
		}
		w := writer.FromContext(baseCtx)
		if w == nil && ioStreams != nil {
			p := cliParams
			if p == nil {
				p = settings.NewCliParams()
			}
			w = writer.New(ioStreams, p)
		}
		if w != nil {
			ctx = writer.WithWriter(ctx, w)
		}

		opts.CliParams = cliParams
		opts.IOStreams = ioStreams
		if cliParams != nil && cliParams.BinaryName != "" {
			opts.BinaryName = cliParams.BinaryName
		}

		return RunSolution(ctx, opts)
	}
}

// RunSolution executes single-file, remote/catalog, stdin, or multi-target batch
// solution validation (including --fix / --fix-dry-run / --diff when enabled).
func RunSolution(ctx context.Context, opts *SolutionOptions) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if opts == nil {
		opts = &SolutionOptions{}
	}
	runOpts := *opts
	opts = &runOpts

	if opts.BinaryName == "" && opts.CliParams != nil && opts.CliParams.BinaryName != "" {
		opts.BinaryName = opts.CliParams.BinaryName
	}
	if opts.BinaryName == "" {
		opts.BinaryName = settings.CliBinaryName
	}
	if opts.Severity == "" {
		opts.Severity = string(pkglint.SeverityInfo)
	}
	if err := validateSeverityAndStrict(opts.Severity, opts.Strict); err != nil {
		writeSolutionError(ctx, opts, err)
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}
	opts.Severity = strings.ToLower(strings.TrimSpace(opts.Severity))

	if opts.Fix || opts.FixDryRun || opts.Diff {
		return RunSolutionFix(ctx, opts)
	}

	lgr := logger.FromContext(ctx)
	if lgr == nil {
		lgr = logger.GetNoopLogger()
	}
	logVal := *lgr

	targets := opts.effectiveTargets()
	if !opts.positionalRef && pkglint.ShouldUseBatchLint(ctx, targets, opts.Exclude) {
		expanded, err := pkglint.ExpandTargets(ctx, targets, opts.Exclude, opts.BinaryName)
		if err != nil {
			code := exitcode.GeneralError
			switch {
			case errors.Is(err, pkglint.ErrInvalidLintTarget):
				code = exitcode.InvalidInput
			case errors.Is(err, pkglint.ErrNoMatchedFiles), errors.Is(err, os.ErrNotExist):
				code = exitcode.FileNotFound
			}
			writeSolutionError(ctx, opts, fmt.Errorf("failed to expand targets: %w", err))
			return exitcode.WithCode(err, code)
		}

		if !expanded.IsBatch && len(expanded.Files) == 1 {
			opts.File = expanded.Files[0]
			opts.Files = nil
		} else {
			registry := defaultRegistry(ctx)
			batch := pkglint.Batch(ctx, expanded, opts.Severity, registry, opts.lintOptions(ctx)...)
			if opts.isQuietOutput() {
				return batchResultFailure(batch, opts.Strict)
			}
			if renderErr := render.BatchResult(ctx, batch, opts.appName(), opts.IOStreams, opts.KvxOutputFlags, opts.noColor()); renderErr != nil {
				writeSolutionError(ctx, opts, fmt.Errorf("failed to write output: %w", renderErr))
				return renderErr
			}
			emitHumanBatchStrictSummary(ctx, batch, opts)
			return batchResultFailure(batch, opts.Strict)
		}
	} else if len(targets) == 1 && opts.File == "" {
		opts.File = targets[0]
	}

	c, err := source.Classify(opts.File)
	if err != nil {
		writeSolutionError(ctx, opts, fmt.Errorf("failed to load solution: %w", err))
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}
	load.ReportSource(ctx, c)

	discoverOpts := []load.DiscoverOption{load.WithDiscoveryMode(settings.DiscoveryModeResolver)}
	if c.Kind == source.KindAutoDiscover && !load.HasExplicitWorkingDirectory(ctx) {
		discoverOpts = append(discoverOpts, load.WithWalkParents(true))
	}
	routerOpts := []load.RouterOption{
		load.WithLenient(),
		load.WithDiscoverOptions(discoverOpts...),
	}
	if opts.IOStreams != nil && opts.IOStreams.In != nil {
		routerOpts = append(routerOpts, load.WithStdin(opts.IOStreams.In))
	}
	ms, err := load.NewRouterFromContext(ctx, logVal, routerOpts...).Load(ctx, c)
	if err != nil {
		writeSolutionError(ctx, opts, fmt.Errorf("failed to load solution: %w", err))
		return exitcode.WithCode(err, prepare.ErrorExitCode(err))
	}
	load.ReportDiscovery(ctx, ms)
	if !opts.isQuietOutput() {
		load.ReportDiscoveryNotice(ctx, ms.Discovery)
	}
	if ms.Discovery != nil {
		opts.File = ms.Discovery.Path
	}
	sol := ms.Solution

	if w := writer.FromContext(ctx); w != nil && w.VerboseEnabled() {
		w.Verbosef("Solution loaded: %s (version=%s)", sol.Metadata.Name, sol.Metadata.Version)
	}

	lgr.V(1).Info("validating solution", "file", opts.File, "name", sol.Metadata.Name)

	registry := defaultRegistry(ctx)
	result := pkglint.SolutionWithContext(ctx, sol, opts.File, registry, opts.lintOptions(ctx)...)
	result = pkglint.FilterBySeverity(result, opts.Severity)

	if opts.isQuietOutput() {
		return singleResultFailure(result, opts.Strict)
	}

	if renderErr := render.Result(ctx, result, opts.appName(), opts.IOStreams, opts.KvxOutputFlags, opts.noColor()); renderErr != nil {
		writeSolutionError(ctx, opts, fmt.Errorf("failed to write output: %w", renderErr))
		return renderErr
	}

	emitHumanSingleSummary(ctx, result, opts)

	return singleResultFailure(result, opts.Strict)
}

func emitHumanBatchStrictSummary(ctx context.Context, batch *pkglint.BatchResult, opts *SolutionOptions) {
	if batch == nil || !opts.Strict || batch.ErrorCount > 0 || batch.WarnCount == 0 {
		return
	}
	if opts.isQuietOutput() || opts.KvxOutputFlags.Interactive || opts.KvxOutputFlags.Expression != "" {
		return
	}
	kvxOpts := flags.ToKvxOutputOptions(&opts.KvxOutputFlags)
	if kvx.IsStructuredFormat(kvxOpts.Format) {
		return
	}
	if w := writer.FromContext(ctx); w != nil {
		w.PlainStderrf("Validation failed: %d warning(s) (strict mode).", batch.WarnCount)
	}
}

func emitHumanSingleSummary(ctx context.Context, result *pkglint.Result, opts *SolutionOptions) {
	if result == nil || len(result.Findings) == 0 {
		return
	}
	if opts.isQuietOutput() || opts.KvxOutputFlags.Interactive || opts.KvxOutputFlags.Expression != "" {
		return
	}
	kvxOpts := flags.ToKvxOutputOptions(&opts.KvxOutputFlags)
	if kvx.IsStructuredFormat(kvxOpts.Format) {
		return
	}
	w := writer.FromContext(ctx)
	if w == nil {
		return
	}

	switch {
	case result.ErrorCount > 0 && result.WarnCount > 0:
		w.PlainStderrf("Validation failed: %d error(s), %d warning(s).", result.ErrorCount, result.WarnCount)
	case result.ErrorCount > 0:
		w.PlainStderrf("Validation failed: %d error(s).", result.ErrorCount)
	case opts.Strict && result.WarnCount > 0:
		w.PlainStderrf("Validation failed: %d warning(s) (strict mode).", result.WarnCount)
	case result.WarnCount > 0:
		w.PlainStderrf("Validation passed with %d warning(s).", result.WarnCount)
	case result.InfoCount > 0:
		w.PlainStderrf("Validation passed (%d info).", result.InfoCount)
	}
}

func singleResultFailure(result *pkglint.Result, strict bool) error {
	if result == nil {
		return nil
	}
	if result.ErrorCount > 0 {
		return exitcode.WithCode(
			fmt.Errorf("validation failed: %d error(s)", result.ErrorCount),
			exitcode.ValidationFailed,
		)
	}
	if strict && result.WarnCount > 0 {
		return exitcode.WithCode(
			fmt.Errorf("validation failed: %d warning(s) (strict mode)", result.WarnCount),
			exitcode.ValidationFailed,
		)
	}
	return nil
}

func batchResultFailure(batch *pkglint.BatchResult, strict bool) error {
	if batch == nil {
		return nil
	}
	if batch.ErrorCount > 0 {
		return exitcode.WithCode(
			fmt.Errorf("validation failed: %d error(s) across %d file(s)", batch.ErrorCount, batch.FilesWithErrors),
			exitcode.ValidationFailed,
		)
	}
	if strict && batch.WarnCount > 0 {
		return exitcode.WithCode(
			fmt.Errorf("validation failed: %d warning(s) (strict mode)", batch.WarnCount),
			exitcode.ValidationFailed,
		)
	}
	return nil
}

// defaultRegistry returns the host built-in provider registry. Cached
// external plugin descriptors are layered per-solution via lintOptions so
// missing-provider classification and bundle.plugins version matching stay exact.
func defaultRegistry(ctx context.Context) *provider.Registry {
	reg, err := builtin.DefaultRegistry(ctx)
	if err != nil {
		return provider.GetGlobalRegistry()
	}
	return reg
}

func writeSolutionError(ctx context.Context, opts *SolutionOptions, err error) {
	if err == nil {
		return
	}
	if w := writer.FromContext(ctx); w != nil {
		w.WriteError(err)
		return
	}
	if opts != nil && opts.IOStreams != nil {
		output.NewWriteMessageOptions(
			opts.IOStreams,
			output.MessageTypeError,
			opts.noColor(),
			false,
		).WriteMessage(err.Error())
	}
}
