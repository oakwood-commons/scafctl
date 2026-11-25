// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

// Package lint provides the lint command for validating solutions.
// Business logic has been extracted to pkg/lint for reuse across
// CLI, MCP, and future API layers.
package lint

import (
	"context"
	_ "embed"
	"fmt"
	"strings"

	"github.com/MakeNowJust/heredoc/v2"
	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	pkglint "github.com/oakwood-commons/scafctl/pkg/lint"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/load"
	"github.com/oakwood-commons/scafctl/pkg/solution/prepare"
	"github.com/oakwood-commons/scafctl/pkg/solution/source"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/output"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
)

//go:embed lint_schema.json
var lintSchemaJSON []byte

// Type aliases re-exporting from pkg/lint for backward compatibility.
// Callers that import this package continue to work without modification.
type (
	SeverityLevel = pkglint.SeverityLevel
	Finding       = pkglint.Finding
	Result        = pkglint.Result
)

// Severity constant re-exports.
const (
	SeverityError   = pkglint.SeverityError
	SeverityWarning = pkglint.SeverityWarning
	SeverityInfo    = pkglint.SeverityInfo
)

type providerLookup interface {
	DescriptorLookup() provider.DescriptorLookup
	Get(name string) (provider.Provider, bool)
	Has(name string) bool
}

// Solution delegates to pkg/lint.Solution.
func Solution(sol *solution.Solution, filePath string, registry providerLookup, opts ...pkglint.Option) *Result {
	return pkglint.Solution(sol, filePath, registry, opts...)
}

// FilterBySeverity delegates to pkg/lint.FilterBySeverity.
func FilterBySeverity(result *Result, minSeverity string) *Result {
	return pkglint.FilterBySeverity(result, minSeverity)
}

// Options holds command flags and settings.
type Options struct {
	BinaryName     string
	File           string
	Severity       string
	Fix            bool
	FixDryRun      bool
	Diff           bool
	Strict         bool
	KvxOutputFlags flags.KvxOutputFlags
	CliParams      *settings.Run
	IOStreams      *terminal.IOStreams
}

// lintOptions returns the lint options the command flags select.
func (o *Options) lintOptions(ctx context.Context) []pkglint.Option {
	return []pkglint.Option{
		pkglint.WithOfficialFromContext(ctx),
		pkglint.WithStrict(o.Strict),
	}
}

// CommandLint creates the lint command.
func CommandLint(cliParams *settings.Run, ioStreams *terminal.IOStreams, path string) *cobra.Command {
	options := &Options{
		CliParams: cliParams,
		IOStreams: ioStreams,
	}

	bin := settings.CliBinaryName
	if cliParams != nil && cliParams.BinaryName != "" {
		bin = cliParams.BinaryName
	}

	cmd := &cobra.Command{
		Use:     "lint [name[@version]]",
		Aliases: []string{"l", "check"},
		Short:   "Report authoring warnings and best practices (the advisory subset of 'validate')",
		Long: strings.ReplaceAll(heredoc.Docf(`
			Analyze a solution file for potential issues, anti-patterns, and best practices.

			%s

			  Run 'scafctl lint rules' for the full rule list with descriptions,
			  or 'scafctl lint rule <name>' to explain a single rule.

			SOME OUTPUT FORMATS:
			  table   Human-readable bordered table
			  json    JSON output for tooling integration
			  yaml    YAML output
			  quiet   Exit code only (0=clean, 1=issues found)

			  Use -o to select a format, -i for interactive exploration,
			  -e for CEL expression filtering, -w for per-finding filters.
		`, pkglint.RuleSummaryText()), settings.CliBinaryName, bin),
		Example: strings.ReplaceAll(heredoc.Doc(`
			# Lint a solution file
			scafctl lint -f ./solution.yaml

			# Show only errors (skip warnings and info)
			scafctl lint -f ./solution.yaml --severity error

			# Output as JSON for CI integration
			scafctl lint -f ./solution.yaml -o json

			# Auto-fix fixable findings (rename hyphenated resolvers to camelCase)
			scafctl lint -f ./solution.yaml --fix

			# Preview the fixes as a unified diff without writing
			scafctl lint -f ./solution.yaml --fix-dry-run --diff

			# Require official providers to be declared, as 'run --strict' does
			scafctl lint -f ./solution.yaml --strict
		`), settings.CliBinaryName, bin),
		Args:         cobra.MaximumNArgs(1),
		PreRunE:      newLintPreRunE(options, cliParams, ioStreams, "lint"),
		RunE:         newLintRunE(options, cliParams),
		SilenceUsage: true,
	}

	registerLintFlags(cmd, options)

	lintPath := fmt.Sprintf("%s/%s", path, cmd.Name())
	cmd.AddCommand(CommandLintSolution(cliParams, ioStreams, lintPath))
	cmd.AddCommand(CommandRules(cliParams, ioStreams, lintPath))
	cmd.AddCommand(CommandRule(cliParams, ioStreams, lintPath))
	cmd.AddCommand(CommandExplainRuleDeprecated(cliParams, ioStreams, lintPath))

	return cmd
}

// CommandLintSolution creates the 'lint solution' subcommand so 'lint solution'
// works symmetrically alongside bare 'lint'.
func CommandLintSolution(cliParams *settings.Run, ioStreams *terminal.IOStreams, _ string) *cobra.Command {
	options := &Options{
		CliParams: cliParams,
		IOStreams: ioStreams,
	}

	bin := settings.CliBinaryName
	if cliParams != nil && cliParams.BinaryName != "" {
		bin = cliParams.BinaryName
	}

	cmd := &cobra.Command{
		Use:     "solution [name[@version]]",
		Aliases: []string{"sol", "s", "solutions"},
		Short:   fmt.Sprintf("Lint a %s solution for potential issues and best practices", bin),
		Long: strings.ReplaceAll(heredoc.Docf(`
			Analyze a solution file or catalog reference for potential issues, anti-patterns, and best practices.

			%s

			  Run 'scafctl lint rules' for the full rule list with descriptions,
			  or 'scafctl lint rule <name>' to explain a single rule.
		`, pkglint.RuleSummaryText()), settings.CliBinaryName, bin),
		Example: strings.ReplaceAll(heredoc.Doc(`
			# Lint the auto-discovered solution
			scafctl lint solution

			# Lint a local solution file
			scafctl lint solution -f ./solution.yaml

			# Lint a catalog solution by name
			scafctl lint solution my-app@1.0.0
		`), settings.CliBinaryName, bin),
		Args:         cobra.MaximumNArgs(1),
		PreRunE:      newLintPreRunE(options, cliParams, ioStreams, "lint solution"),
		RunE:         newLintRunE(options, cliParams),
		SilenceUsage: true,
	}

	registerLintFlags(cmd, options)
	return cmd
}

func registerLintFlags(cmd *cobra.Command, options *Options) {
	cmd.Flags().StringVarP(&options.File, "file", "f", "", "Solution file path (auto-discovered if not provided, use '-' for stdin)")
	cmd.Flags().StringVar(&options.Severity, "severity", "info", "Minimum severity to report: error, warning, info")
	cmd.Flags().BoolVar(&options.Fix, "fix", false, "Automatically fix fixable findings (e.g. rename hyphenated resolvers to camelCase) and write the result")
	cmd.Flags().BoolVar(&options.FixDryRun, "fix-dry-run", false, "Report which findings would be fixed without writing any changes")
	cmd.Flags().BoolVar(&options.Diff, "diff", false, "With --fix or --fix-dry-run, print a unified diff of the fixes instead of writing (implies no write)")
	cmd.Flags().BoolVar(&options.Strict, "strict", false, "Require official providers to be declared in bundle.plugins, as 'run --strict' does")
	flags.AddKvxOutputFlagsToStruct(cmd, &options.KvxOutputFlags)
}

func newLintPreRunE(options *Options, cliParams *settings.Run, ioStreams *terminal.IOStreams, subcmd string) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, args []string) error {
		fail := func(err error) error {
			var w *writer.Writer
			if cmd != nil && cmd.Context() != nil {
				w = writer.FromContext(cmd.Context())
			}
			if w == nil && ioStreams != nil {
				w = writer.New(ioStreams, cliParams)
			}
			if w != nil {
				w.Errorf("%v", err)
			}
			return exitcode.WithCode(err, exitcode.InvalidInput)
		}
		bin := settings.CliBinaryName
		if cliParams != nil && cliParams.BinaryName != "" {
			bin = cliParams.BinaryName
		}
		cmdUsage := bin + " " + subcmd
		if _, err := source.ValidateFileFlagPositional(options.File, cmdUsage); err != nil {
			return fail(err)
		}
		if len(args) > 0 {
			if _, err := source.ValidatePositionalRef(args[0], options.File, cmdUsage); err != nil {
				return fail(err)
			}
			options.File = args[0]
		}
		return nil
	}
}

func newLintRunE(options *Options, cliParams *settings.Run) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, _ []string) error {
		ctx := settings.IntoContext(cmd.Context(), cliParams)
		lgr := logger.FromContext(cmd.Context())
		ctx = logger.WithLogger(ctx, lgr)

		options.BinaryName = cliParams.BinaryName

		if options.Fix || options.FixDryRun || options.Diff {
			return runLintFix(ctx, options)
		}
		return runLint(ctx, options)
	}
}

// findingsColumnHints returns column display hints for the findings table.
// Fixed columns (severity, rule, location) use static width caps; the
// message column is marked Flex so it absorbs remaining terminal width.
func findingsColumnHints() map[string]tui.ColumnHint {
	return map[string]tui.ColumnHint{
		"severity":   {MaxWidth: 8, DisplayName: "Severity"},
		"ruleName":   {MaxWidth: maxRuleWidth, DisplayName: "Rule"},
		"location":   {MaxWidth: maxLocationWidth, DisplayName: "Location"},
		"message":    {DisplayName: "Message", Flex: true},
		"category":   {Hidden: true},
		"suggestion": {Hidden: true},
		"sourceFile": {Hidden: true},
		"line":       {Hidden: true},
		"column":     {Hidden: true},
	}
}

func runLint(ctx context.Context, opts *Options) error {
	if opts.BinaryName == "" {
		opts.BinaryName = settings.CliBinaryName
	}

	lgr := logger.FromContext(ctx)

	// Source: -f (or positional arg, copied into opts.File) > auto-discover.
	c, err := source.Classify(opts.File)
	if err != nil {
		writeError(opts, fmt.Sprintf("failed to load solution: %v", err))
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}
	load.ReportSource(ctx, c)

	// Lint loads leniently: a structural problem such as an undefined
	// dependsOn target must surface as a finding rather than aborting the load
	// and hiding every other issue behind the first one ("onion peeling").
	routerOpts := []load.RouterOption{load.WithLenient()}
	if opts.IOStreams != nil && opts.IOStreams.In != nil {
		routerOpts = append(routerOpts, load.WithStdin(opts.IOStreams.In))
	}
	ms, err := load.NewRouterFromContext(ctx, *lgr, routerOpts...).Load(ctx, c)
	if err != nil {
		writeError(opts, fmt.Sprintf("failed to load solution: %v", err))
		return exitcode.WithCode(err, prepare.ErrorExitCode(err))
	}
	load.ReportDiscovery(ctx, ms)
	if ms.Discovery != nil {
		// Update opts.File so downstream linting reports the correct path.
		opts.File = ms.Discovery.Path
	}
	sol := ms.Solution

	if w := writer.FromContext(ctx); w != nil && w.VerboseEnabled() {
		w.Verbosef("Solution loaded: %s (version=%s)", sol.Metadata.Name, sol.Metadata.Version)
	}

	lgr.V(1).Info("linting solution", "file", opts.File, "name", sol.Metadata.Name)

	registry := getRegistry(ctx)
	result := pkglint.SolutionWithContext(ctx, sol, opts.File, registry, opts.lintOptions(ctx)...)
	result = pkglint.FilterBySeverity(result, opts.Severity)

	if opts.KvxOutputFlags.Output == "quiet" {
		if result.ErrorCount > 0 {
			return exitcode.WithCode(fmt.Errorf("found %d errors", result.ErrorCount), exitcode.ValidationFailed)
		}
		return nil
	}

	// Render via the shared renderer so 'scafctl lint', 'validate solution',
	// and 'validate resolver's lint gate all produce identical finding output.
	// runLint applies severity filtering (above) before rendering; the gate
	// callers render unfiltered on purpose.
	if renderErr := RenderResult(ctx, result, opts.BinaryName+" lint", opts.IOStreams, opts.KvxOutputFlags, opts.CliParams.NoColor); renderErr != nil {
		writeError(opts, fmt.Sprintf("failed to write output: %v", renderErr))
		return renderErr
	}

	if result.ErrorCount > 0 {
		return exitcode.WithCode(fmt.Errorf("found %d errors", result.ErrorCount), exitcode.ValidationFailed)
	}

	return nil
}

// RenderResult renders a lint result using the same output path as the 'lint'
// command, so callers (e.g. 'validate solution') produce identical findings
// output. It writes findings to the provided IO streams via kvx and returns an
// error only if writing fails -- it does NOT make a pass/fail decision, leaving
// exit-code policy to the caller. The appName is used for kvx display context
// (e.g. "scafctl validate solution").
//
// When the output format is a human-readable (non-structured) table and there
// are no findings, a success message is emitted and nil is returned.
//
// The 'quiet' format renders NOTHING to stdout (its contract is exit-code
// only); all callers get this behavior consistently through this function.
func RenderResult(
	ctx context.Context,
	result *Result,
	appName string,
	ioStreams *terminal.IOStreams,
	outputFlags flags.KvxOutputFlags,
	noColor bool,
) error {
	if result == nil {
		return nil
	}

	// Quiet is exit-code only: emit no output regardless of findings. The
	// caller is responsible for translating findings into an exit code.
	if outputFlags.Output == "quiet" {
		return nil
	}

	kvxOpts := flags.ToKvxOutputOptions(&outputFlags,
		kvx.WithIOStreams(ioStreams),
		kvx.WithOutputContext(ctx),
		kvx.WithOutputNoColor(noColor),
		kvx.WithOutputAppName(appName),
		kvx.WithOutputDisplaySchemaJSON(lintSchemaJSON),
		kvx.WithOutputColumnHints(findingsColumnHints()),
		kvx.WithOutputColumnOrder([]string{"severity", "ruleName", "location", "message"}),
	)

	var outputData any = result
	if !kvx.IsStructuredFormat(kvxOpts.Format) && outputFlags.Expression == "" {
		if len(result.Findings) == 0 {
			if w := writer.FromContext(ctx); w != nil {
				w.Success("No lint issues found.")
			}
			return nil
		}
		if outputFlags.Interactive {
			outputData = result.Findings
		} else {
			outputData = projectFindings(result.Findings)
		}
	}

	if err := kvxOpts.Write(outputData); err != nil {
		return exitcode.WithCode(err, exitcode.GeneralError)
	}

	return nil
}

// projectFindings converts findings to maps with only the four table-visible
// columns. This keeps the column count low so kvx renders a columnar table
// instead of falling back to list view at narrow terminal widths.
// Returns []any so kvx View() recognises the data as a homogeneous array.
func projectFindings(findings []*pkglint.Finding) []any {
	rows := make([]any, len(findings))
	for i, f := range findings {
		rows[i] = map[string]any{
			"severity": string(f.Severity),
			"location": f.Location,
			"message":  f.Message,
			"ruleName": f.RuleName,
		}
	}
	return rows
}

// Column width limits for table rendering. Values are chosen so the four
// visible columns (severity + rule + location + message + separators)
// fit comfortably in an 80-column terminal. The message column fills
// remaining space and is the first to be truncated on narrow terminals.
const (
	maxRuleWidth     = 20
	maxLocationWidth = 20
)

func getRegistry(ctx context.Context) *provider.Registry {
	reg, err := builtin.DefaultRegistry(ctx)
	if err != nil {
		reg = provider.GetGlobalRegistry()
	}
	return reg
}

func writeError(opts *Options, msg string) {
	output.NewWriteMessageOptions(
		opts.IOStreams,
		output.MessageTypeError,
		opts.CliParams.NoColor,
		false,
	).WriteMessage(msg)
}
