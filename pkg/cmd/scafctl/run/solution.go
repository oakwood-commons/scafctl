// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package run

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/oakwood-commons/scafctl/pkg/action"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	cmdflags "github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/dryrun"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/fingerprint"
	"github.com/oakwood-commons/scafctl/pkg/flags"
	"github.com/oakwood-commons/scafctl/pkg/graphview"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/fileprovider"
	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/oakwood-commons/scafctl/pkg/schema/formschema"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/execute"
	"github.com/oakwood-commons/scafctl/pkg/solution/inspect"
	"github.com/oakwood-commons/scafctl/pkg/solution/load"
	"github.com/oakwood-commons/scafctl/pkg/solution/prepare"
	"github.com/oakwood-commons/scafctl/pkg/solution/soltesting"
	"github.com/oakwood-commons/scafctl/pkg/solution/source"
	"github.com/oakwood-commons/scafctl/pkg/spec"
	"github.com/oakwood-commons/scafctl/pkg/state"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/errfmt"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/output"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"gopkg.in/yaml.v3"
)

//go:embed dryrun_graph_schema.json
var dryrunGraphSchemaJSON []byte

// ValidOutputTypes defines the supported output formats
var ValidOutputTypes = kvx.BaseOutputFormats()

// solutionOutputFormats lists the output formats accepted by run solution and
// non-list run action invocations for shell completion.
var solutionOutputFormats = kvx.BaseOutputFormats()

// SolutionOptions holds configuration for the run solution command
type SolutionOptions struct {
	BinaryName string
	sharedResolverOptions

	// Action execution options
	ActionTimeout        time.Duration
	MaxActionConcurrency int
	DryRun               bool

	// Verbose enables additional detail in output. In dry-run mode, includes
	// materialized inputs. In normal execution, shows condition-based skips.
	Verbose bool

	// ShowExecution enables __execution metadata in output
	ShowExecution bool

	// OnConflict is the default conflict strategy for file writes.
	// When set, it is injected into the execution context so file providers
	// use it as their default instead of the built-in "error".
	OnConflict string

	// Force overrides --on-conflict to "skip-unchanged", allowing re-runs of
	// solutions that produce identical files without errors.
	Force bool

	// SkipFingerprint disables fingerprint-based up-to-date checks.
	// When true, all actions execute regardless of whether sources have changed.
	SkipFingerprint bool

	// DetailedExitCode, when true, returns exitcode.PartialSuccess (12) instead
	// of 0 when the run ends in partial success (some continueOnError actions
	// failed, none failed hard). Defaults from settings.Run (embedder/config)
	// and is overridden by the --detailed-exit-code flag. When false, partial
	// success exits 0 (non-breaking).
	DetailedExitCode bool

	// CIOutput controls CI workflow annotations and log grouping ("auto", "none", "github-actions").
	CIOutput string

	// Backup enables .bak backup creation before mutating existing files.
	Backup bool

	// ActionNames is the list of action names to execute selectively.
	// When set, only the specified actions, their transitive dependsOn
	// dependencies, and the resolvers required by the filtered workflow are
	// executed (unless --resolve-all is set). Finally actions always run.
	ActionNames []string

	// DynamicArgs are resolver parameters from positional key=value/@file/@-
	// arguments passed after [name[@version]].
	DynamicArgs []string

	// positionalPathErr is set in PreRun when the user passes invalid
	// -f/--file or positional arguments.
	positionalPathErr error

	// validationWarn holds a non-fatal validation-only failure captured under
	// the "warn" policy. When set, its diagnostics and the resolved values
	// (validationWarnResolvers) are injected into the successful action output
	// envelope so the warning is visible in structured output. Reset per run.
	validationWarn          error
	validationWarnResolvers map[string]any

	// progressPrintedFailure records whether ActionProgressCallback already
	// emitted a failure/timeout line during execution so writeActionOutputDefault
	// does not repeat it.
	progressPrintedFailure bool
	hasProgressCallback    bool
	ciDialect              output.CIDialect
}

// CommandSolution creates the 'run solution' subcommand
func CommandSolution(cliParams *settings.Run, ioStreams *terminal.IOStreams, path string) *cobra.Command {
	options := &SolutionOptions{}
	binName := settings.CliBinaryName
	if cliParams != nil && cliParams.BinaryName != "" {
		binName = cliParams.BinaryName
	}
	detailedDefault := cliParams != nil && cliParams.DetailedExitCode

	cfg := runCommandConfig{
		cliParams: cliParams,
		ioStreams: ioStreams,
		path:      path,
		runner:    options,
		getOutputFn: func() string {
			return options.Output
		},
		setIOStreamFn: func(ios *terminal.IOStreams, cli *settings.Run) {
			options.BinaryName = settings.CliBinaryName
			if cli != nil {
				if cli.BinaryName != "" {
					options.BinaryName = cli.BinaryName
				}
				options.Verbose = cli.Verbose
			}
			options.IOStreams = ios
			options.CliParams = cli
		},
	}

	cCmd := &cobra.Command{
		Use:     "solution [name[@version]] [key=value...]",
		Aliases: []string{"sol", "s", "solutions"},
		Short:   "Run a solution by executing resolvers and actions",
		Long: strings.ReplaceAll(`Execute a solution by running resolvers and then actions in dependency order.

Solutions can be loaded from:
- Local catalog: Use the solution name as a positional argument (e.g., "my-app" or "my-app@1.2.3")
- Local file: Use -f/--file flag (e.g., -f ./solution.yaml)
- Stdin: Use -f - to read from stdin
- URL: Use an HTTP(S) URL as a positional argument
- Auto-discovery: If no source is specified, searches for solution.yaml in current directory

NOTE: Positional arguments accept at most one catalog name, remote registry ref, or URL,
followed by optional key=value / @file / @- resolver parameters.
Local file paths must use -f/--file.

The solution MUST define a workflow with actions. If no workflow is defined,
the command will error and suggest using 'scafctl run resolver' instead. When
invoked without --action and every regular action sets explicit: true, available
actions are listed with a warning on stderr.

The execution proceeds in two phases:
1. RESOLVER PHASE: Resolvers execute in dependency order (concurrent within phases; scoped to the selected actions when --action is set, unless --resolve-all is passed)
2. ACTION PHASE: Actions execute using resolved data

To execute resolvers only without actions (for debugging/inspection), use:
  scafctl run resolver

`+ResolverParametersFlagHelp+`

EXECUTION ORDER:
  1. Parse and validate solution (must have workflow)
  2. Execute resolvers in dependency phases (concurrent within phases)
  3. Build action graph and execute actions
  4. Finally section actions always execute (even if main actions fail)

OUTPUT FORMATS:
  table    Bordered table view (default when terminal)
  tree     ASCII tree structure
  graph    Phased execution DAG diagram (combine with -i for interactive TUI)
  json     JSON output (for piping/scripting)
  yaml     YAML output (for piping/scripting)
  quiet    Suppress output (exit code only)

FAILURE OUTPUT (json/yaml):
  On failure the structured output still emits a parseable document so callers
  piping to jq/yq can detect and inspect the failure programmatically instead of
  receiving empty stdout. Setup and resolver-phase failures emit a
  {status: "failed", diagnostics: [...]} envelope in json/yaml (table/tree/quiet
  keep stderr-only behavior); an action-execution failure emits the full action
  result envelope in json/yaml/tree (status: "failed" with per-action error
  detail). In default human output, buffered stdout/stderr from a failing action
  is flushed before the failure diagnostic on stderr; --quiet suppresses stdout.

INTERACTIVE MODE:
  Use -i/--interactive to launch a TUI for exploring results:
  - Navigate with arrow keys
  - Search across keys and values
  - Filter with CEL expressions
  - Copy values and paths

CEL EXPRESSIONS:
  Use -e/--expression to filter or transform the output:
    -e '_.database'                    Select specific resolver result
    -e '_.items.filter(x, x.enabled)'  Filter arrays
    -e 'size(_.results)'               Compute values

EXIT CODES:
  0   Success (also partial success unless --detailed-exit-code is set)
  1   Resolver execution failed
  2   Validation failed
  3   Invalid solution or input (no workflow, cycle, parse error, undeclared provider, or bad lock/ref)
  4   File not found
  6   Action/workflow execution failed
  7   Configuration or policy error (unconfigured catalog, allowlist, or signature policy)
  8   Catalog or plugin acquisition failed (offline, auth rejected, or digest/signature failure)
  10  Permission denied
  12  Partial success (only with --detailed-exit-code; some continueOnError actions failed)

Examples:
  # Run solution from catalog by name (latest version)
  scafctl run solution my-app

  # Run specific version from catalog
  scafctl run solution my-app@1.2.3

  # Run solution from file
  scafctl run solution -f ./my-solution.yaml

  # Run only specific actions (and their transitive dependencies)
  scafctl run solution -f ./my-solution.yaml -a lint
  scafctl run solution -f ./my-solution.yaml -a lint -a test

  # Run with parameters (positional key=value or -r)
  scafctl run solution my-app env=prod region=us-east1
  scafctl run solution -r env=prod -r region=us-east1

  # Load parameters from a YAML file
  scafctl run solution -f ./my-solution.yaml -r @params.yaml

  # Load parameters from stdin (pipe YAML or JSON)
  echo '{"env": "prod"}' | scafctl run solution -f ./my-solution.yaml -r @-

  # Pipe raw stdin into a single parameter
  echo hello | scafctl run solution -f ./my-solution.yaml -r message=@-

  # Read a file's raw content into a parameter
  scafctl run solution -f ./my-solution.yaml -r body=@content.txt

  # Dry run (validate and show what would execute)
  scafctl run solution -f ./my-solution.yaml --dry-run

  # Explore completed results interactively
  scafctl run solution -f ./my-solution.yaml -i

  # Watch live execution as an interactive phased DAG graph
  scafctl run solution -f ./my-solution.yaml -o graph -i

  # JSON output for piping
  scafctl run solution -f ./my-solution.yaml -o json | jq .

  # Tree output for inspecting nested action results
  scafctl run solution -f ./my-solution.yaml -o tree

  # Limit concurrent actions
  scafctl run solution --max-action-concurrency=2

  # Show progress during execution
  scafctl run solution --progress

  # Include resolver execution metadata in output
  scafctl run solution --show-execution -f ./my-solution.yaml -o json`, settings.CliBinaryName, binName),
		Args: cobra.ArbitraryArgs,
		PreRun: func(cCmd *cobra.Command, args []string) {
			options.positionalPathErr = nil
			options.DynamicArgs = nil
			// Track which flags were explicitly set by the user
			options.flagsChanged = make(map[string]bool)
			cCmd.Flags().Visit(func(f *pflag.Flag) {
				options.flagsChanged[f.Name] = true
			})
			binName := settings.CliBinaryName
			if cliParams != nil && cliParams.BinaryName != "" {
				binName = cliParams.BinaryName
			}
			cmdUsage := binName + " run solution"
			if _, err := source.ValidateFileFlagPositional(options.File, cmdUsage); err != nil {
				options.positionalPathErr = err
				return
			}
			names, params := splitNamesAndParams(args)
			options.DynamicArgs = params
			if len(names) >= 1 {
				if _, err := source.ValidatePositionalRef(names[0], options.File, cmdUsage); err != nil {
					options.positionalPathErr = err
					return
				}
				if len(names) >= 2 {
					options.positionalPathErr = fmt.Errorf(
						"accepts at most 1 solution reference (got %d: %s); to run specific actions use -a/--action (e.g. %s %s -a %s) or pass parameters as key=value",
						len(names), strings.Join(names, ", "), cmdUsage, names[0], names[1],
					)
					return
				}
				options.File = names[0]
			}
		},
		RunE:         makeRunEFunc(cfg, "solution"),
		SilenceUsage: true,
	}

	// Shared resolver flags
	options.outputCompletionFn = func(_ *cobra.Command, _ []string, toComplete string) ([]string, cobra.ShellCompDirective) {
		return filterOutputFormatCompletions(solutionOutputFormats, toComplete)
	}
	addSharedResolverFlags(cCmd, &options.sharedResolverOptions)

	// Action execution flags
	cCmd.Flags().DurationVar(&options.ActionTimeout, "action-timeout", settings.DefaultActionTimeout, "Default timeout per action")
	cCmd.Flags().IntVar(&options.MaxActionConcurrency, "max-action-concurrency", 0, "Maximum concurrent actions (0=unlimited)")
	cCmd.Flags().BoolVar(&options.DryRun, "dry-run", false, "Validate and show what would be executed without running")
	cCmd.Flags().BoolVar(&options.ShowExecution, "show-execution", false, "Include __execution metadata in output (phases, timing, dependencies, providers)")
	cCmd.Flags().StringSliceVarP(&options.ActionNames, "action", "a", nil, "Run only the named action(s), their transitive dependencies, and the resolvers they require (repeatable)")

	// File conflict strategy flags
	cCmd.Flags().StringVar(&options.OnConflict, "on-conflict", "", "Conflict strategy for file writes (error|overwrite|skip|skip-unchanged|append) (default: error)")
	cCmd.Flags().BoolVar(&options.Force, "force", false, "Skip unchanged files and write only new or modified content (shorthand for --on-conflict skip-unchanged)")
	cCmd.Flags().BoolVar(&options.SkipFingerprint, "skip-fingerprint", false, "Disable fingerprint-based up-to-date checks (re-run all actions)")
	cCmd.Flags().BoolVar(&options.Backup, "backup", false, "Create .bak backups before mutating existing files")

	// Detailed exit code: opt-in distinct exit code (12) on partial success.
	// Defaults from cliParams (embedder/config); the flag overrides it.
	cCmd.Flags().BoolVar(&options.DetailedExitCode, "detailed-exit-code", detailedDefault, "Return a distinct exit code (12) when the run completes with partial success (some continueOnError actions failed); default off (partial success exits 0)")
	cCmd.Flags().StringVar(&options.CIOutput, "ci-output", settings.DefaultActionCIOutput, "CI output format for action banners and annotations (auto|none|github-actions)")

	setSolutionHelpFunc(cCmd, cliParams, ioStreams, solutionRunHelpConfig)

	return cCmd
}

// getEffectiveActionConfig returns action config values, using app config
// as defaults when CLI flags weren't explicitly set.
func (o *SolutionOptions) getEffectiveActionConfig(ctx context.Context) config.ActionConfigValues {
	ciOutput := o.CIOutput
	if ciOutput == "" {
		ciOutput = settings.DefaultActionCIOutput
	}
	// Start with CLI flag values
	result := config.ActionConfigValues{
		DefaultTimeout: o.ActionTimeout,
		GracePeriod:    settings.DefaultGracePeriod, // Not a CLI flag
		MaxConcurrency: o.MaxActionConcurrency,
		CIOutput:       ciOutput,
	}

	// If config is available, use its values for non-changed flags
	cfg := config.FromContext(ctx)
	if cfg == nil {
		return result
	}

	// Parse config values
	configValues, err := cfg.Action.ToActionValues()
	if err != nil {
		lgr := logger.FromContext(ctx)
		lgr.V(1).Info("failed to parse action config, using CLI defaults", "error", err)
		return result
	}

	// Override with config values for flags that weren't explicitly set.
	if o.flagsChanged != nil {
		if !o.flagsChanged["action-timeout"] {
			result.DefaultTimeout = configValues.DefaultTimeout
		}
		if !o.flagsChanged["max-action-concurrency"] {
			result.MaxConcurrency = configValues.MaxConcurrency
		}
		if !o.flagsChanged["output-dir"] {
			result.OutputDir = configValues.OutputDir
		}
		if !o.flagsChanged["ci-output"] {
			result.CIOutput = configValues.CIOutput
		}
	} else if o.CIOutput == "" {
		result.CIOutput = configValues.CIOutput
	}

	// GracePeriod always comes from config (no CLI flag)
	result.GracePeriod = configValues.GracePeriod

	return result
}

// effectiveBinaryName returns the binary name configured for this command.
func (o *SolutionOptions) effectiveBinaryName(ctx context.Context) string {
	return o.resolveBinaryName(ctx, o.BinaryName)
}

// warnNoDefaultActions emits a stderr warning and lists available actions when
// bare 'run solution' is invoked on a workflow whose regular actions are all
// marked explicit: true. When the workflow also has no finally steps, no
// workflow.outputs, and no active state.save target, the warning notes that
// bare execution will become an error in a later release.
func (o *SolutionOptions) warnNoDefaultActions(ctx context.Context, sol *solution.Solution, src source.Classification, stateCfg *state.Config) {
	if o.isQuietActionOutput() {
		return
	}
	w := writer.FromContext(ctx)
	if w == nil || w.IsQuiet() {
		return
	}
	actions, actionNames := o.resolveAvailableActions(ctx, o.BinaryName, sol, src)
	futureErr := !execute.HasBareWorkflowSideEffects(sol.Spec.Workflow, stateCfg)
	w.Warning(formatNoDefaultActionsMessage("use --action <name> to run one of", actionNames, futureErr))
	o.writeAvailableActions(ctx, actions)
}

// Run executes the solution
func (o *SolutionOptions) Run(ctx context.Context) error {
	o.BinaryName = o.effectiveBinaryName(ctx)

	// Reset per-run warn state so a previous non-fatal validation run cannot
	// leak diagnostics/resolvers into a later successful run when the same
	// options instance is reused in-process (e.g. an embedder re-executing).
	o.validationWarn = nil
	o.validationWarnResolvers = nil
	o.progressPrintedFailure = false
	o.hasProgressCallback = false
	o.ciDialect = nil
	o.selectedLocalFile = ""
	o.hasSelectedSource = false
	o.invokingCwd = ""

	// Fail early if PreRun detected a local file path as positional arg
	if o.positionalPathErr != nil {
		return o.exitWithCode(ctx, o.positionalPathErr, exitcode.InvalidInput)
	}

	// Reject mutually exclusive state flags before any work begins.
	if err := o.validateStateFlags(); err != nil {
		return o.exitWithCode(ctx, err, exitcode.InvalidInput)
	}

	// Include pre-release versions in catalog resolution when --pre-release is set.
	if o.PreRelease {
		ctx = catalog.WithIncludePreRelease(ctx)
	}

	// Validate --lock-mode early so an invalid value fails with InvalidInput
	// instead of a misleading FileNotFound from prepareSolutionFromSource.
	if err := o.validateLockMode(); err != nil {
		return o.exitWithCode(ctx, err, exitcode.InvalidInput)
	}

	if err := o.validateProgressMode(); err != nil {
		return o.exitWithCode(ctx, err, exitcode.InvalidInput)
	}

	actionCfg := o.getEffectiveActionConfig(ctx)
	ciDialect, err := output.ResolveCIDialect(actionCfg.CIOutput, os.Getenv)
	if err != nil {
		return o.exitWithCode(ctx, err, exitcode.InvalidInput)
	}
	o.ciDialect = ciDialect

	lgr := logger.FromContext(ctx)

	// Apply config default for output-dir when the CLI flag wasn't explicitly set
	if o.flagsChanged != nil && !o.flagsChanged["output-dir"] && actionCfg.OutputDir != "" {
		o.OutputDir = actionCfg.OutputDir
	}

	// --force overrides --on-conflict to skip-unchanged
	if o.Force {
		o.OnConflict = "skip-unchanged"
	}

	// Validate --on-conflict flag value if provided
	if o.OnConflict != "" {
		if !fileprovider.ConflictStrategy(o.OnConflict).IsValid() {
			return o.exitWithCode(ctx, fmt.Errorf("invalid --on-conflict value %q (valid: error, overwrite, skip, skip-unchanged, append)", o.OnConflict), exitcode.InvalidInput)
		}
	}

	lgr.V(1).Info("running solution",
		"file", o.File,
		"output", o.Output,
		"resolveAll", o.ResolveAll,
		"progress", o.Progress,
		"dryRun", o.DryRun,
		"showMetrics", o.ShowMetrics,
		"outputDir", o.OutputDir,
		"onConflict", o.OnConflict,
		"backup", o.Backup)

	// Skip action files during auto-discovery.
	o.discoveryMode = settings.DiscoveryModeSolution

	if o.liveTUIRunner == nil {
		if err := cmdflags.ValidateInteractiveOutputOptions(cmdflags.ToKvxOutputOptions(&o.KvxOutputFlags, kvx.WithIOStreams(o.IOStreams))); err != nil {
			return o.exitWithCode(ctx, err, exitcode.InvalidInput)
		}
	}

	// Capture the original working directory before prepareSolutionFromSource,
	// which may os.Chdir into a bundle extraction directory. This ensures __cwd
	// and relative --output-dir resolve against the user's actual working directory.
	originalCwd, err := provider.GetWorkingDirectory(ctx)
	if err != nil {
		return o.exitWithCode(ctx, fmt.Errorf("failed to get working directory: %w", err), exitcode.GeneralError)
	}
	o.invokingCwd = originalCwd

	// Validate and prepare output directory before execution (fail-fast).
	// In dry-run mode, resolve the path without creating the directory.
	absOutputDir, err := o.resolveOutputDir(provider.WithWorkingDirectory(ctx, originalCwd), o.DryRun)
	if err != nil {
		return o.exitWithCode(ctx, err, exitcode.InvalidInput)
	}

	// Detect @- / -f - conflict early: stdin can only be consumed once.
	if o.File == "-" && (flags.ContainsStdinRef(o.ResolverParams) || flags.ContainsStdinRef(o.DynamicArgs)) {
		return o.exitWithCode(ctx,
			fmt.Errorf("cannot use both -f - and @-: stdin can only be read once"),
			exitcode.InvalidInput)
	}

	// Prepare solution: select the source (-f or the positional ref, else a
	// discovered file), load it, set up the registry, and handle bundles.
	loader := o.newSolutionLoader(ctx)
	sel, err := loader.Select(ctx, o.File, nil, load.ArgsAreNames, o.sourceOptions()...)
	if err != nil {
		return o.exitWithCode(ctx, err, prepare.ErrorExitCode(err))
	}
	o.selectedLocalFile = localSolutionFile(sel, originalCwd)
	o.hasSelectedSource = true
	prepResult, err := o.prepareSolutionFromSource(ctx, loader.SelectionLoader(sel), sel.Source)
	if err != nil {
		return o.exitWithCode(ctx, err, prepare.ErrorExitCode(err))
	}
	sol, reg, solutionDir := prepResult.Solution, prepResult.Registry, prepResult.SolutionDir
	defer prepResult.Cleanup()
	if prepResult.ProviderCtx != nil {
		ctx = prepResult.ProviderCtx(ctx)
	}
	ctx = provider.WithInvokingDirectory(ctx, originalCwd)

	// Set the solution directory for resolver-phase path resolution.
	// --base-dir takes precedence; otherwise use the solution file's directory.
	//
	// WorkingDirectory is intentionally NOT set for the resolver-phase context.
	// AbsFromContext checks WorkingDirectory before SolutionDirectory, so setting
	// both causes WorkingDirectory to win and SolutionDirectory to be ignored.
	// The action phase sets WorkingDirectory separately via actionCtx.
	//
	// For bundle runs (prepResult.BundleDir != ""), clear any inherited
	// WorkingDirectory (e.g. from --cwd, already captured in InvokingDirectory
	// for __cwd) and set SolutionDirectory so resolver-phase bundled paths
	// resolve against the bundle extraction directory.
	//
	// For unbundled catalog/remote runs, BundleDir and solutionDir are empty and
	// paths fall back to the caller's working directory.
	isBundleRun := prepResult.BundleDir != ""
	switch {
	case o.BaseDir != "":
		absBaseDir, baseDirErr := filepath.Abs(o.BaseDir)
		if baseDirErr != nil {
			return o.exitWithCode(ctx, fmt.Errorf("--base-dir: %w", baseDirErr), exitcode.InvalidInput)
		}
		ctx = provider.WithSolutionDirectory(ctx, absBaseDir)
	case isBundleRun:
		ctx = provider.WithWorkingDirectory(ctx, "")
		ctx = provider.WithSolutionDirectory(ctx, solutionDir)
	case solutionDir != "":
		ctx = provider.WithSolutionDirectory(ctx, solutionDir)
	}

	// Require a workflow — run solution is for executing actions.
	// Use 'scafctl run resolver' for resolver-only solutions.
	if !sol.Spec.HasWorkflow() {
		return o.exitWithCode(ctx,
			fmt.Errorf("solution %q has no workflow defined; use '%s run resolver' to execute resolvers without actions", sol.Metadata.Name, o.BinaryName),
			exitcode.InvalidInput)
	}

	// Validate the workflow
	if err := action.ValidateWorkflow(sol.Spec.Workflow, reg); err != nil {
		return o.exitWithCode(ctx, fmt.Errorf("workflow validation failed: %w", err), exitcode.ValidationFailed)
	}

	// Apply --action filter: keep only the specified actions and their transitive deps.
	// Finally actions are always preserved. Filtering happens on the original workflow
	// before graph building so that pruned actions never enter the DAG.
	workflow := sol.Spec.Workflow
	{
		filtered, filterErr := action.FilterWorkflowActions(workflow, o.ActionNames)
		if filterErr != nil {
			return o.exitWithCode(ctx, filterErr, exitcode.InvalidInput)
		}
		workflow = filtered
		if len(o.ActionNames) > 0 {
			lgr.V(1).Info("action filter applied", "targets", o.ActionNames, "remaining", len(workflow.Actions))
		}
	}

	// Parse dynamic positional arguments (key=value and @file.yaml from argv)
	extraParsed, err := flags.ParseDynamicInputArgs(o.DynamicArgs)
	if err != nil {
		return o.exitWithCode(ctx, fmt.Errorf("failed to parse positional parameters: %w", err), exitcode.ValidationFailed)
	}

	allParams := slices.Concat(o.ResolverParams, extraParsed)

	// Parse resolver parameters (pass stdin for @- support)
	var stdinReader io.Reader
	if o.IOStreams != nil {
		stdinReader = o.IOStreams.In
	}
	params, err := flags.ParseResolverFlagsWithStdin(allParams, stdinReader)
	if err != nil {
		return o.exitWithCode(ctx, fmt.Errorf("failed to parse resolver parameters: %w", err), exitcode.ValidationFailed)
	}

	lgr.V(1).Info("parsed parameters", "count", len(params))

	// Validate parameter keys against parameter provider 'key' inputs (early
	// typo detection), honoring the --on-unknown-resolver policy.
	if err := o.validateResolverParams(ctx, sol, params); err != nil {
		return o.exitWithCode(ctx, err, exitcode.InvalidInput)
	}

	// Resolve the validation-failure policy up front so it governs both the
	// state two-phase pre-load and the main resolver execution below. run
	// solution defaults to "error" (validation failures abort the workflow);
	// "warn" continues with diagnostics, "ignore" skips validation.
	validationPolicy, err := o.resolveValidationPolicy(ctx)
	if err != nil {
		return o.exitWithCode(ctx, err, exitcode.InvalidInput)
	}

	if redact.FromContext(ctx) == nil {
		ctx = redact.WithTracker(ctx, redact.NewTracker())
	}
	if o.DryRun {
		ctx = spec.WithCredentialResolver(ctx, spec.PlaceholderCredentialResolver())
	}

	// Inject CLI overrides into context before dry-run or live execution,
	// so both paths honour --output-dir, --on-conflict, and --backup.
	actionCtx := ctx
	if absOutputDir != "" {
		actionCtx = provider.WithOutputDirectory(actionCtx, absOutputDir)
	}
	if o.OnConflict != "" {
		actionCtx = provider.WithConflictStrategy(actionCtx, o.OnConflict)
	}
	if o.Backup {
		actionCtx = provider.WithBackup(actionCtx, true)
	}

	// Ensure actions resolve output paths against the caller's original working
	// directory rather than the process CWD, which may have been changed to a
	// temporary bundle extraction directory for catalog solutions. This aligns
	// catalog runs with local -f behaviour: files land in the caller's CWD unless
	// --output-dir is explicitly specified (which takes precedence in ResolvePath).
	actionCtx = provider.WithWorkingDirectory(actionCtx, originalCwd)

	// State lifecycle & interactive parameter prompting:
	// Collect any missing state-load parameters (or all parameters when no state
	// load block is configured) BEFORE LoadTwoPhase so load-time inputs never
	// fail before prompting. When state loads first (supplying saved params) and
	// the interactive form subsequently edits parameters, rebuild state and
	// Phase-A seeds from the updated inputs.
	allResolvers := sol.Spec.ResolversToSlice()
	var lookup resolver.DescriptorLookup
	if reg != nil {
		lookup = reg.DescriptorLookup()
	}
	scopeResolvers := func(cfg *state.Config) []*resolver.Resolver {
		if len(o.ActionNames) > 0 && !o.ResolveAll {
			skipValidation := validationPolicy == settings.ValidationIgnore || o.SkipTransform
			return execute.ResolversForWorkflow(sol, workflow, cfg, lookup, execute.WithSkipValidationDeps(skipValidation))
		}
		return allResolvers
	}

	var stateMgr *state.Manager
	var stateData *state.Data
	var stateSeed map[string]*resolver.ExecutionResult
	var effectiveStateCfg *state.Config
	var lastStateLoad *state.LoadResult
	baseCtx := ctx
	baseActionCtx := actionCtx

	stateCfg, stateCfgErr := o.resolveStateConfig(ctx, sol)
	if stateCfgErr != nil {
		return o.exitWithCode(ctx, stateCfgErr, exitcode.InvalidInput)
	}

	if len(o.ActionNames) == 0 && action.AllActionsExplicit(sol.Spec.Workflow) {
		var activeStateCfg *state.Config
		if !o.NoState {
			activeStateCfg = stateCfg
		}
		o.warnNoDefaultActions(ctx, sol, sel.Source, activeStateCfg)
	}

	loadState := func(loadParams map[string]any) error {
		ctx = baseCtx
		actionCtx = baseActionCtx
		stateData = nil
		stateSeed = nil
		effectiveStateCfg = nil
		lastStateLoad = nil
		params = maps.Clone(loadParams)

		stateMgr = state.NewManager(stateCfg, reg, state.RuntimeProvenanceFromContext(ctx), o.stateManagerOptions(originalCwd)...)
		cmdInfo := buildCommandInfo("run solution", loadParams)
		loadResult, loadErr := stateMgr.LoadTwoPhase(ctx, loadParams, cmdInfo, o.buildStateTwoPhaseInput(sol, loadParams, reg))
		if loadErr != nil {
			return o.handleStateLoadError(ctx, loadErr)
		}
		if err := o.checkMissingLocks(ctx, loadResult.LoadResult, allResolvers, o.DryRun); err != nil {
			return err
		}
		stateSeed = loadResult.Seed
		lastStateLoad = loadResult.LoadResult
		if !loadResult.Skipped {
			effectiveStateCfg = stateCfg
			ctx = loadResult.Ctx
			actionCtx = state.WithState(actionCtx, loadResult.Data)
			stateData = loadResult.Data
			params = loadResult.MergedParams
		}
		return nil
	}

	cliInputParams := maps.Clone(params)
	promptedBeforeState := false
	if o.NoState {
		warnStateSkipped(ctx, sol)
	} else if stateCfg != nil {
		missingLoad := inspect.MissingStateLoadParams(ctx, sol, stateCfg, allResolvers, lookup, params)
		switch {
		case stateCfg.Load != nil && len(missingLoad) > 0:
			// Collect ONLY missing load-time inputs before loading existing state
			// so untouched defaults of other parameters cannot override saved state.
			phaseA := execute.StatePhaseAResolvers(sol, stateCfg, allResolvers, lookup)
			updatedParams, _, promptErr := o.promptMissingParams(ctx, sol, runParamPromptRequest{
				subcommand:          "run solution",
				source:              sel.Source,
				actionNames:         o.ActionNames,
				dryRun:              o.DryRun,
				resolveAll:          o.ResolveAll,
				activeResolvers:     phaseA,
				lookup:              lookup,
				allRawParams:        allParams,
				params:              params,
				extraRequiredParams: missingLoad,
				loadTimeOnly:        true,
			})
			if promptErr != nil {
				return promptErr
			}
			params = updatedParams
			cliInputParams = maps.Clone(params)
		case stateCfg.Load == nil:
			preResolvers := execute.UnionResolvers(scopeResolvers(stateCfg), execute.StatePhaseAResolvers(sol, stateCfg, allResolvers, lookup))
			updatedParams, _, promptErr := o.promptMissingParams(ctx, sol, runParamPromptRequest{
				subcommand:          "run solution",
				source:              sel.Source,
				actionNames:         o.ActionNames,
				dryRun:              o.DryRun,
				resolveAll:          o.ResolveAll,
				activeResolvers:     preResolvers,
				lookup:              lookup,
				allRawParams:        allParams,
				params:              params,
				extraRequiredParams: missingLoad,
			})
			if promptErr != nil {
				return promptErr
			}
			params = updatedParams
			cliInputParams = maps.Clone(params)
			promptedBeforeState = true
		}
		if err := loadState(cliInputParams); err != nil {
			return err
		}
	}

	resolvers := scopeResolvers(effectiveStateCfg)

	if !promptedBeforeState {
		for pass := 0; pass < 2; pass++ {
			preFormParams := maps.Clone(params)
			updatedParams, formRan, promptErr := o.promptMissingParams(ctx, sol, runParamPromptRequest{
				subcommand:      "run solution",
				source:          sel.Source,
				actionNames:     o.ActionNames,
				dryRun:          o.DryRun,
				resolveAll:      o.ResolveAll,
				activeResolvers: resolvers,
				lookup:          lookup,
				allRawParams:    allParams,
				params:          params,
				missingOnly:     pass > 0,
			})
			if promptErr != nil {
				return promptErr
			}
			params = updatedParams
			if !formRan || o.NoState || stateCfg == nil || reflect.DeepEqual(preFormParams, params) {
				break
			}
			cliInputParams = formschema.ApplyFormParamDiff(cliInputParams, preFormParams, params)
			if err := loadState(cliInputParams); err != nil {
				return err
			}
			resolvers = scopeResolvers(effectiveStateCfg)
		}
	}

	if lastStateLoad != nil {
		if stateData != nil {
			warnSolutionMismatch(ctx, stateData, sol)
		}
		reportStateLoaded(ctx, lastStateLoad)
	}

	if len(o.ActionNames) > 0 && !o.ResolveAll {
		lgr.V(1).Info("resolver execution scoped to selected actions",
			"targets", o.ActionNames,
			"selectedResolvers", len(resolvers),
			"totalResolvers", len(allResolvers))
	}

	fpCacheFile := o.fingerprintCachePath(ctx, stateCfg, workflow, originalCwd)
	if fpCacheFile != "" && stateData == nil {
		stateData = fingerprint.LoadCacheReadOnly(fpCacheFile)
	}

	// Dry run — execute resolvers with ctx (CWD by default, or base-dir when
	// --base-dir is explicitly set) so resolver paths resolve accordingly. The
	// action-phase WhatIf report uses actionCtx which has the working-dir
	// override for accurate output-dir resolution.
	if o.DryRun {
		return o.executeDryRun(ctx, actionCtx, sol, reg, params, workflow, resolvers, stateData, originalCwd, stateSeed)
	}

	// Live interactive graph streaming (-o graph -i): launch kvx immediately
	// and stream resolver + action DAG progress until completion or early cancel.
	if o.shouldStreamLiveGraph() {
		return o.executeWorkflowLiveInteractive(ctx, actionCtx, workflowLiveExecInput{
			sol:              sol,
			reg:              reg,
			workflow:         workflow,
			resolvers:        resolvers,
			params:           params,
			lookup:           lookup,
			stateMgr:         stateMgr,
			stateData:        stateData,
			stateSeed:        stateSeed,
			fpCacheFile:      fpCacheFile,
			originalCwd:      originalCwd,
			validationPolicy: validationPolicy,
			actionCfg:        actionCfg,
			ciDialect:        ciDialect,
			appName:          o.AppName,
		})
	}

	// Track timing for execution metadata
	start := time.Now()

	resolverData, resolverCtx, err := o.executeResolvers(ctx, sol, resolvers, params, reg, withSeededResults(stateSeed))
	if err != nil {
		validationOnly := execute.IsValidationOnlyFailure(err)
		if validationPolicy == settings.ValidationWarn && validationOnly {
			// warn: surface diagnostics on stderr and continue to the workflow
			// with the partially-resolved values. The failure is embedded in
			// the final success envelope (via o.validationWarn*), not treated
			// as fatal.
			o.renderResolverDiagnostics(ctx, err)
			o.validationWarn = err
			o.validationWarnResolvers = o.buildWarnResolverOutputMap(ctx, o.BinaryName, resolverCtx, resolverData, sol)
		} else {
			// Fatal: resolve/transform failures under any policy, and
			// validation failures under the "error" policy. Preserve the
			// resolved values in the failure envelope instead of dropping them.
			// Validation-only failures use the dedicated ValidationFailed code.
			code := exitcode.GeneralError
			if validationOnly {
				code = exitcode.ValidationFailed
			}
			return o.failStructured(ctx, o.buildRedactedResolverOutputMap(ctx, resolverCtx, resolverData, sol), err, code)
		}
	}

	resolverElapsed := time.Since(start)

	// State lifecycle: verify immutable values against their locks after
	// resolvers and deferred validation, but before any side-effecting action
	// runs. Then write the checkpoint save targets (checkpoint: true), if any, so
	// immutable values locked now survive a later action failure -- without a
	// checkpoint target, state is written only after the workflow succeeds.
	// Resolvers whose deferred validation failed are never locked.
	var stateSkip map[string]bool
	if stateMgr != nil && stateData != nil {
		if err := o.verifyImmutables(ctx, stateMgr, stateData, resolverCtx, resolvers); err != nil {
			return err
		}
		stateSkip = deferredValidationFailures(resolverCtx)
		if cpErr := stateMgr.Checkpoint(ctx, stateData, resolverCtx, resolvers, params, resolverData, buildStateSolutionMeta(sol), stateSkip); cpErr != nil {
			return o.exitWithCode(ctx, fmt.Errorf("state checkpoint: %w", cpErr), exitcode.GeneralError)
		}
	}

	// Build action graph (structural validation only; Executor.Execute
	// materializes inputs once for execution).
	graph, err := action.BuildGraph(ctx, workflow, resolverData, &action.BuildGraphOptions{
		SkipInputMaterialization: true,
		Registry:                 reg,
		Calls:                    sol.Spec.Calls,
		PluginAliases:            sol.PluginAliasMap(),
	})
	if err != nil {
		return o.exitWithCode(ctx, o.redactDisplayError(ctx, fmt.Errorf("failed to build action graph: %w", err)), exitcode.InvalidInput)
	}

	lgr.V(1).Info("action graph built",
		"totalActions", len(graph.Actions),
		"mainPhases", len(graph.ExecutionOrder),
		"finallyPhases", len(graph.FinallyOrder))

	actionStreams := o.getActionIOStreams()
	displayTracker := o.displayRedactionTracker()
	var progressCB *ActionProgressCallback
	var actionProgressCallback action.ProgressCallback
	var liveRenderer *output.LiveRenderer
	if w := writer.FromContext(ctx); w != nil && !o.isQuietFormatOnly() {
		setup := setupActionProgress(
			w,
			actionStreams,
			o.Progress,
			ciDialect,
			displayTracker,
			len(graph.Actions),
			o.Verbose,
			o.isQuietActionOutput(),
			false,
			o.isProgressSuppressedForActions(),
			func(s string) string {
				return o.redactDisplayString(actionCtx, s)
			},
			func(err error) error {
				return o.redactDisplayError(actionCtx, err)
			},
		)
		actionStreams = setup.actionStreams
		actionCtx = writer.WithWriter(actionCtx, setup.writer)
		progressCB = setup.callback
		actionProgressCallback = setup.progressCB
		liveRenderer = setup.renderer
		liveRenderer.Start()
		defer liveRenderer.Stop()
	}
	actionCtx = action.WithDisplayTracker(actionCtx, displayTracker)
	actionCtx = action.WithDisplayValues(actionCtx, o.humanDisplaySensitiveValues())

	// Build execution metadata before constructing the action executor so it can be
	// injected as __execution into action when conditions and provider inputs,
	// regardless of whether --show-execution is set for resolver output display.
	resolverExecutionData := execute.BuildExecutionData(resolverCtx, resolvers, resolverElapsed)

	funcBinder, funcBinderErr := sol.TemplateFuncBinder()
	if funcBinderErr != nil {
		return fmt.Errorf("compiling spec.functions: %w", funcBinderErr)
	}

	if absOutputDir == "" && workflow.DefaultOutputDir != nil {
		resolvedOutDir, defErr := execute.EvaluateDefaultOutputDir(actionCtx, sol, workflow, resolverData, originalCwd, o.DryRun, execute.SensitiveResolverNames(sol, resolverCtx))
		if defErr != nil {
			return o.exitWithCode(ctx, o.redactDisplayError(actionCtx, defErr), exitcode.InvalidInput)
		}
		absOutputDir = resolvedOutDir
		if absOutputDir != "" {
			actionCtx = provider.WithOutputDirectory(actionCtx, absOutputDir)
		}
	}

	perActionStreamOpt, flushActionStreams := wrapPerActionLineBuffers(actionStreams)
	defer func() {
		_ = flushActionStreams()
	}()

	fpChecker := fingerprint.NewChecker(stateData)
	executorOpts := []action.ExecutorOption{
		action.WithRegistry(reg),
		action.WithPluginAliases(sol.PluginAliasMap()),
		action.WithResolverData(resolverData),
		action.WithSensitiveResolvers(execute.SensitiveResolverNames(sol, resolverCtx)),
		action.WithExecutionData(resolverExecutionData),
		action.WithProgressCallback(actionProgressCallback),
		action.WithDefaultTimeout(actionCfg.DefaultTimeout),
		action.WithGracePeriod(actionCfg.GracePeriod),
		action.WithMaxConcurrency(actionCfg.MaxConcurrency),
		action.WithIOStreams(actionStreams),
		action.WithCwd(originalCwd),
		action.WithOutputDir(absOutputDir),
		action.WithFingerprintChecker(fpChecker),
		action.WithNoCache(o.SkipFingerprint),
		action.WithCalls(sol.Spec.Calls),
	}
	if perActionStreamOpt != nil {
		executorOpts = append(executorOpts, perActionStreamOpt)
	}
	if funcBinder != nil {
		executorOpts = append(executorOpts, action.WithTemplateFuncBinder(funcBinder))
	}
	actionExecutor := action.NewExecutor(executorOpts...)

	result, err := actionExecutor.Execute(actionCtx, workflow)
	if flushErr := flushActionStreams(); flushErr != nil {
		err = errors.Join(err, fmt.Errorf("flushing action output: %w", flushErr))
		if result != nil && result.FinalStatus != action.ExecutionCancelled {
			result.FinalStatus = action.ExecutionFailed
		}
	}
	if liveRenderer != nil {
		liveRenderer.Stop()
	}
	if fpCacheFile != "" && !o.NoStateOutput {
		if saveErr := fingerprint.SaveCache(fpCacheFile, fpChecker, sol.Metadata.Name); saveErr != nil {
			lgr.V(1).Info("failed to save fingerprint cache", "path", fpCacheFile, "error", saveErr.Error())
		}
	}
	if progressCB != nil {
		o.hasProgressCallback = true
		o.progressPrintedFailure = progressCB.PrintedFailure()
	}
	if err != nil && (result == nil || result.FinalStatus != action.ExecutionPartialSuccess) {
		wrappedErr := o.redactDisplayError(ctx, fmt.Errorf("action execution failed: %w", err))
		if result == nil {
			return o.failStructured(ctx, nil, wrappedErr, exitcode.ActionFailed)
		}
		var executionData map[string]any
		if o.ShowExecution {
			executionData = resolverExecutionData
		}
		alreadyPrinted := o.progressPrintedFailure && result.FinalStatus != action.ExecutionCancelled
		redactStr := func(s string) string {
			return o.redactDisplayString(actionCtx, s)
		}
		// An action failed hard. In structured output the full action envelope
		// (status:"failed", per-action error, failedActions) is far more useful
		// than an empty stdout, so emit it before returning the non-zero exit.
		if o.isStructuredOutput() {
			if writeErr := o.writeActionOutput(ctx, result, executionData); writeErr == nil {
				if !alreadyPrinted {
					writeSanitizedActionError(writer.FromContext(ctx), wrappedErr, ciDialect, redactStr)
				}
				return exitcode.WithCode(wrappedErr, exitcode.ActionFailed)
			}
		} else if o.shouldRenderActionFailureOutput() {
			_ = o.writeActionOutput(ctx, result, executionData)
		}
		if alreadyPrinted {
			return exitcode.WithCode(wrappedErr, exitcode.ActionFailed)
		}
		writeSanitizedActionError(writer.FromContext(ctx), wrappedErr, ciDialect, redactStr)
		return exitcode.WithCode(wrappedErr, exitcode.ActionFailed)
	}

	// State lifecycle: write every save target after successful action
	// execution -- the merged parameters plus immutable and persisted values.
	if stateMgr != nil && stateData != nil {
		saveResult, saveErr := stateMgr.Save(ctx, stateData, resolverCtx, resolvers, params, resolverData, buildStateSolutionMeta(sol), stateSkip)
		// Report what was written even when a later target failed.
		reportStateSaved(ctx, saveResult)
		if saveErr != nil {
			return o.exitWithCode(ctx, fmt.Errorf("state save: %w", saveErr), exitcode.GeneralError)
		}
	}

	// Build and write output — only include __execution in output when --show-execution is set
	var executionData map[string]any
	if o.ShowExecution {
		executionData = resolverExecutionData
	}

	// Partial success: some continueOnError actions failed but the run did not
	// fail hard. When --detailed-exit-code is set, emit the full output envelope
	// (so json/yaml/table still show per-action detail) and then return the
	// distinct PartialSuccess code via exitWithCode so the stderr diagnostic is
	// printed (Cobra silences the returned error at the root). When the flag is
	// off, fall through to the normal exit-0 success path (non-breaking default).
	if result != nil && result.FinalStatus == action.ExecutionPartialSuccess && o.DetailedExitCode {
		if writeErr := o.writeActionOutput(ctx, result, executionData); writeErr != nil {
			return writeErr
		}
		return o.exitWithCode(ctx,
			fmt.Errorf("run completed with partial success: %d action(s) failed with continueOnError", len(result.FailedActions)),
			exitcode.PartialSuccess,
		)
	}

	return o.writeActionOutput(ctx, result, executionData)
}

// executeDryRun executes resolvers normally (they are side-effect-free) and
// produces a structured WhatIf report showing what actions would do.
//
// resolverCtx is used for resolver execution (solution-dir aware, no working-dir
// override) so resolver paths resolve relative to the solution file.
// actionCtx carries CLI overrides (output-dir, on-conflict, backup, working-dir)
// so that dryrun.Generate / WhatIf sees the same context as real execution.
func (o *SolutionOptions) executeDryRun(resolverCtx, actionCtx context.Context, sol *solution.Solution, reg providerLookup, params map[string]any, workflow *action.Workflow, resolvers []*resolver.Resolver, stateData *state.Data, cwd string, stateSeed map[string]*resolver.ExecutionResult) error {
	// Never touch keyrings or mint live tokens during --dry-run.
	resolverCtx = spec.WithCredentialResolver(resolverCtx, spec.PlaceholderCredentialResolver())
	actionCtx = spec.WithCredentialResolver(actionCtx, spec.PlaceholderCredentialResolver())
	// Execute resolvers via the shared method so that IOStreams, progress
	// callbacks, and CLI-flag-driven config are wired identically to the
	// live execution path. Resolver providers are side-effect-free, so we
	// get real data for WhatIf message generation safely.
	if resolvers == nil {
		resolvers = sol.Spec.ResolversToSlice()
	}
	resolverData, resExecCtx, err := o.executeResolvers(resolverCtx, sol, resolvers, params, reg, withSeededResults(stateSeed))
	if err != nil {
		// Non-fatal — report will include warnings about missing resolver data.
		resolverData = make(map[string]any)
	}

	report, err := dryrun.Generate(actionCtx, sol, dryrun.Options{
		Registry:        reg,
		ResolverData:    resolverData,
		ResolverContext: resExecCtx,
		Verbose:         o.Verbose,
		Workflow:        workflow,
		StateData:       stateData,
		Cwd:             cwd,
	})
	if err != nil {
		return o.exitWithCode(resolverCtx, fmt.Errorf("dry-run failed: %w", err), exitcode.GeneralError)
	}

	return o.writeDryRunOutput(resolverCtx, report)
}

//go:embed dryrun_plan_schema.json
var dryRunPlanSchemaJSON []byte

// writeDryRunOutput renders a dry-run report in the requested output format.
func (o *SolutionOptions) writeDryRunOutput(ctx context.Context, report *dryrun.Report) error {
	if report == nil || o.isQuietActionOutput() {
		return nil
	}
	if o.isHumanActionOutput() {
		return o.writeDryRunTable(ctx, report)
	}
	trimmed := strings.TrimSpace(o.Output)
	format, ok := kvx.ParseOutputFormat(strings.ToLower(trimmed))
	if !ok {
		return fmt.Errorf("unsupported output format: %s", o.Output)
	}
	if format == kvx.OutputFormatQuiet {
		return nil
	}
	hasFilterOrInteractive := o.Interactive || o.Expression != "" || o.Where != ""
	w := writer.FromContext(ctx)
	if !hasFilterOrInteractive && w != nil {
		switch format { //nolint:exhaustive // non-json/yaml formats route through writeKvxData below
		case kvx.OutputFormatJSON:
			data, err := json.MarshalIndent(report, "", "  ")
			if err != nil {
				return fmt.Errorf("failed to marshal dry-run report: %w", err)
			}
			w.Dataln(string(data))
			return nil
		case kvx.OutputFormatYAML:
			data, err := yaml.Marshal(report)
			if err != nil {
				return fmt.Errorf("failed to marshal dry-run report: %w", err)
			}
			w.Data(string(data))
			return nil
		}
	}
	if o.Interactive && o.Expression == "" && o.Where == "" && format != kvx.OutputFormatGraph {
		planView := buildDryRunPlanView(report)
		return o.writeKvxData(ctx, planView, format,
			kvx.WithOutputDisplaySchemaJSON(dryRunPlanSchemaJSON),
			kvx.WithOutputSummaryFooter(formatDryRunSummary(report)),
		)
	}
	var target any = report
	var extraOpts []kvx.OutputOption
	if format == kvx.OutputFormatGraph {
		if report != nil && len(report.Warnings) > 0 {
			for _, wn := range report.Warnings {
				if w != nil {
					w.Warning(wn)
				} else if o.IOStreams != nil && o.IOStreams.ErrOut != nil {
					fmt.Fprintf(o.IOStreams.ErrOut, "Warning: %s\n", wn)
				}
			}
		}
		if report != nil && len(report.ActionPlan) == 0 && !o.Interactive && o.Expression == "" && o.Where == "" && w != nil {
			if len(report.Warnings) == 0 {
				w.PlainStderr("No workflow actions defined.")
			}
			return nil
		}
		target = dryrun.BuildGraphView(report)
		extraOpts = append(extraOpts, kvx.WithOutputDisplaySchemaJSON(dryrunGraphSchemaJSON))
	}
	reportMap, err := kvx.StructToMap(target)
	if err != nil {
		return fmt.Errorf("failed to normalize dry-run report: %w", err)
	}
	return o.writeKvxData(ctx, reportMap, format, extraOpts...)
}

// writeDryRunTable renders a WhatIf dry-run report via kvx's x-kvx-plan view.
func (o *SolutionOptions) writeDryRunTable(ctx context.Context, report *dryrun.Report) error {
	w := writer.FromContext(ctx)
	if w == nil && (o.IOStreams == nil || o.IOStreams.Out == nil) {
		return nil
	}
	if report == nil {
		return nil
	}

	if len(report.ActionPlan) == 0 && len(report.Warnings) == 0 {
		if w != nil {
			if !report.HasWorkflow {
				w.Plainlnf("Dry run: %s -- No workflow defined.", formatDryRunSolutionLabel(report))
			} else {
				w.Plainlnf("Dry run: %s -- 0 action(s) planned.", formatDryRunSolutionLabel(report))
			}
		}
		return nil
	}

	planView := buildDryRunPlanView(report)
	return o.writeKvxData(ctx, planView, kvx.OutputFormatAuto,
		kvx.WithOutputDisplaySchemaJSON(dryRunPlanSchemaJSON),
		kvx.WithOutputSummaryFooter(formatDryRunSummary(report)),
	)
}

func formatDryRunSolutionLabel(report *dryrun.Report) string {
	if report == nil {
		return ""
	}
	if report.Version != "" {
		return fmt.Sprintf("%s (v%s)", report.Solution, report.Version)
	}
	return report.Solution
}

func formatDryRunSummary(report *dryrun.Report) string {
	if report == nil {
		return ""
	}
	label := formatDryRunSolutionLabel(report)
	var parts []string
	if label != "" {
		parts = append(parts, "Dry run: "+label)
	}
	actionCount := report.TotalActions
	if actionCount == 0 {
		actionCount = len(report.ActionPlan)
	}
	switch {
	case actionCount > 0:
		phaseCount := countDryRunPlanPhases(report)
		parts = append(parts, fmt.Sprintf("%d action(s) across %d phase(s)", actionCount, phaseCount))
	case !report.HasWorkflow:
		parts = append(parts, "no workflow defined")
	default:
		parts = append(parts, "0 action(s) planned")
	}
	if report.OutputDir != "" {
		parts = append(parts, "output: "+report.OutputDir)
	}
	if len(report.Warnings) > 0 {
		parts = append(parts, fmt.Sprintf("%d warning(s)", len(report.Warnings)))
	}
	return strings.Join(parts, " -- ")
}

// countDryRunPlanPhases returns the total number of distinct rendered phases
// across both main and finally sections, matching buildDryRunPlanActions so the
// summary footer always agrees with the Phase N headings displayed above it.
func countDryRunPlanPhases(report *dryrun.Report) int {
	if report == nil {
		return 0
	}
	if len(report.ActionPlan) == 0 {
		return report.TotalPhases
	}
	maxMainPhase := 0
	for _, act := range report.ActionPlan {
		if act.Section != "finally" && act.Phase > maxMainPhase {
			maxMainPhase = act.Phase
		}
	}
	phases := make(map[int]struct{})
	for _, act := range report.ActionPlan {
		phase := act.Phase
		if act.Section == "finally" {
			if phase < 1 {
				phase = 1
			}
			phase += maxMainPhase
		}
		phases[phase] = struct{}{}
	}
	if len(phases) > 0 {
		return len(phases)
	}
	return report.TotalPhases
}

// buildDryRunPlanView projects a dryrun.Report into a map aligned with
// dryrun_plan_schema.json (x-kvx-plan) for human and interactive rendering.
func buildDryRunPlanView(report *dryrun.Report) map[string]any {
	out := map[string]any{
		"solution": report.Solution,
	}
	if report.Version != "" {
		out["version"] = report.Version
	}
	if len(report.ActionPlan) > 0 {
		out["actionPlan"] = buildDryRunPlanActions(report.ActionPlan)
	} else if report.HasWorkflow {
		out["actionPlan"] = []any{}
	}
	if len(report.Warnings) > 0 {
		warnings := make([]any, len(report.Warnings))
		for i, wn := range report.Warnings {
			warnings[i] = wn
		}
		out["warnings"] = warnings
	}
	return out
}

// buildDryRunPlanActions projects a workflow's planned actions into x-kvx-plan
// entries while preserving the section boundary between main actions and
// finally actions (whose phase numbers restart at 1).
func buildDryRunPlanActions(actions []dryrun.WhatIfAction) []any {
	maxMainPhase := 0
	for _, act := range actions {
		if act.Section != "finally" && act.Phase > maxMainPhase {
			maxMainPhase = act.Phase
		}
	}
	out := make([]any, 0, len(actions))
	for _, act := range actions {
		phase := act.Phase
		if act.Section == "finally" {
			if phase < 1 {
				phase = 1
			}
			phase += maxMainPhase
		}
		out = append(out, buildDryRunPlanAction(act, phase))
	}
	return out
}

func buildDryRunPlanAction(act dryrun.WhatIfAction, displayPhase int) map[string]any {
	status := "run"
	if act.WhenSkipped {
		status = "skip"
	} else {
		switch strings.ToLower(strings.TrimSpace(act.FingerprintStatus)) {
		case "up-to-date":
			status = "skip"
		case "error":
			status = "error"
		}
	}

	label := act.Name
	if act.Section == "finally" {
		label = act.Name + " (finally)"
	}

	m := map[string]any{
		"name":    act.Name,
		"label":   label,
		"status":  status,
		"wouldDo": act.WhatIf,
		"phase":   displayPhase,
	}
	if act.Provider != "" {
		m["provider"] = act.Provider
	}
	if act.When != "" {
		m["when"] = act.When
	}

	deps := make([]any, 0, len(act.Dependencies))
	for _, d := range act.Dependencies {
		deps = append(deps, d)
	}
	for _, ref := range act.CrossSectionRefs {
		deps = append(deps, ref)
	}
	if len(deps) > 0 {
		m["dependencies"] = deps
	}

	if len(act.DeferredInputs) > 0 {
		parts := make([]string, 0, len(act.DeferredInputs))
		for _, k := range slices.Sorted(maps.Keys(act.DeferredInputs)) {
			parts = append(parts, fmt.Sprintf("%s = %s", k, act.DeferredInputs[k]))
		}
		m["deferred"] = strings.Join(parts, ", ")
	}

	if act.FingerprintStatus != "" {
		if act.FingerprintReason != "" {
			m["fingerprint"] = fmt.Sprintf("%s -- %s", act.FingerprintStatus, act.FingerprintReason)
		} else {
			m["fingerprint"] = act.FingerprintStatus
		}
	}

	if len(act.MaterializedInputs) > 0 {
		m["materializedInputs"] = act.MaterializedInputs
	}

	if len(act.Children) > 0 {
		m["children"] = buildDryRunPlanActions(act.Children)
	}
	return m
}

func (o *SolutionOptions) isQuietFormatOnly() bool {
	f, ok := kvx.ParseOutputFormat(strings.ToLower(strings.TrimSpace(o.Output)))
	return ok && kvx.IsQuietFormat(f)
}

func (o *SolutionOptions) isQuietActionOutput() bool {
	return o.isQuietFormatOnly() || (o.CliParams != nil && o.CliParams.IsQuiet)
}

func (o *SolutionOptions) isHumanActionOutput() bool {
	if o.isQuietActionOutput() || o.Interactive || o.Expression != "" || o.Where != "" {
		return false
	}
	if strings.TrimSpace(o.Output) == "" {
		return true
	}
	f, ok := kvx.ParseOutputFormat(strings.ToLower(strings.TrimSpace(o.Output)))
	if !ok {
		return false
	}
	if o.FormatExplicit && (f == kvx.OutputFormatTable || f == kvx.OutputFormatList || f == kvx.OutputFormatText) {
		return false
	}
	return !kvx.IsStructuredFormat(f) && !kvx.IsQuietFormat(f) && f != kvx.OutputFormatTree && f != kvx.OutputFormatGraph && f != kvx.OutputFormatCard && f != kvx.OutputFormatTest
}

func (o *SolutionOptions) isProgressSuppressedForActions() bool {
	if o.isQuietActionOutput() {
		return true
	}
	if o.Interactive {
		return !isInteractiveInlineProgressFormat(o.Output)
	}
	return !o.isHumanActionOutput()
}

func (o *SolutionOptions) shouldRenderActionFailureOutput() bool {
	if o.isQuietActionOutput() || o.isStructuredOutput() {
		return false
	}
	trimmed := strings.TrimSpace(o.Output)
	if o.Interactive && !strings.EqualFold(trimmed, string(kvx.OutputFormatGraph)) {
		return false
	}
	if trimmed == "" {
		return true
	}
	_, ok := kvx.ParseOutputFormat(strings.ToLower(trimmed))
	return ok
}

// getActionIOStreams returns the provider IO streams for action execution.
// For human output formats (when --quiet is unset), IO streams are provided so
// providers can stream output directly to the terminal. For structured/envelope
// modes and --quiet, nil is returned so stdout stays clean.
func (o *SolutionOptions) getActionIOStreams() *provider.IOStreams {
	if o.IOStreams == nil || !o.isHumanActionOutput() {
		return nil
	}
	return &provider.IOStreams{Out: o.IOStreams.Out, ErrOut: o.IOStreams.ErrOut}
}

// resolveOutputDir validates and prepares the output directory.
// Returns the absolute path if --output-dir was set, or empty string if not.
// When dryRun is false, creates the directory if it doesn't exist.
// When dryRun is true, only resolves to an absolute path without creating it.
func (o *SolutionOptions) resolveOutputDir(ctx context.Context, dryRun bool) (string, error) {
	if o.invokingCwd != "" {
		ctx = provider.WithWorkingDirectory(ctx, o.invokingCwd)
	}
	return execute.ResolveUserOutputDir(ctx, o.OutputDir, dryRun)
}

// writeActionOutput writes the action execution results.
// For the default/table output format, output is minimal since providers that support
// streaming (e.g., exec) already wrote their output directly to the terminal.
// For json/yaml/tree, the full execution envelope is rendered.
func (o *SolutionOptions) writeActionOutput(ctx context.Context, result *action.ExecutionResult, executionData map[string]any) error {
	if result == nil || o.isQuietActionOutput() {
		return nil
	}
	if o.isHumanActionOutput() {
		return o.writeActionOutputDefault(ctx, result)
	}
	trimmed := strings.TrimSpace(o.Output)
	format, ok := kvx.ParseOutputFormat(strings.ToLower(trimmed))
	if !ok {
		return fmt.Errorf("unsupported output format: %s", o.Output)
	}
	hasFilterOrInteractive := o.Interactive || o.Expression != "" || o.Where != ""
	switch format {
	case kvx.OutputFormatQuiet:
		return nil
	case kvx.OutputFormatTest:
		return o.writeActionTestOutput(ctx, result, executionData)
	case kvx.OutputFormatJSON:
		if !hasFilterOrInteractive {
			return o.writeActionOutputStructured(ctx, result, executionData, "json")
		}
		return o.writeKvxData(ctx, o.buildStructuredActionOutput(ctx, result, executionData), format)
	case kvx.OutputFormatYAML:
		if !hasFilterOrInteractive {
			return o.writeActionOutputStructured(ctx, result, executionData, "yaml")
		}
		return o.writeKvxData(ctx, o.buildStructuredActionOutput(ctx, result, executionData), format)
	case kvx.OutputFormatGraph:
		view := graphview.FromActionExecution(result.Graph, result, func(s string) string {
			return o.redactDisplayString(ctx, s)
		})
		return o.writeKvxGraphView(ctx, view)
	case kvx.OutputFormatAuto, kvx.OutputFormatTable, kvx.OutputFormatList, kvx.OutputFormatCard, kvx.OutputFormatText, kvx.OutputFormatTree, kvx.OutputFormatMermaid, kvx.OutputFormatCSV, kvx.OutputFormatTOML:
		return o.writeKvxData(ctx, o.buildStructuredActionOutput(ctx, result, executionData), format)
	default:
		return fmt.Errorf("unsupported output format: %s", o.Output)
	}
}

func (o *SolutionOptions) effectiveCIDialect() output.CIDialect {
	if o.ciDialect != nil {
		return o.ciDialect
	}
	return output.PlainCIDialect()
}

func (o *SolutionOptions) displayRedactionTracker() *redact.Tracker {
	return redact.NewDisplayTracker(o.humanDisplaySensitiveValues())
}

func (o *SolutionOptions) redactDisplayString(ctx context.Context, s string) string {
	out, _ := redact.DisplayAny(s, o.humanDisplaySensitiveValues(), redact.FromContext(ctx)).(string)
	return out
}

func (o *SolutionOptions) redactDisplayError(ctx context.Context, err error) error {
	return redact.DisplayError(err, o.humanDisplaySensitiveValues(), redact.FromContext(ctx))
}

func extractActionResultStreams(raw any) (stdout, stderr string) {
	switch r := raw.(type) {
	case map[string]any:
		stdout, _ = r["stdout"].(string)
		stderr, _ = r["stderr"].(string)
	case map[string]string:
		stdout, stderr = r["stdout"], r["stderr"]
	case []any:
		for _, elem := range r {
			o, e := extractActionResultStreams(elem)
			stdout += o
			stderr += e
		}
	}
	return stdout, stderr
}

// writeActionOutputDefault writes the default/table output for action execution.
// Actions that already streamed to the terminal are skipped. For non-streamed actions,
// any stdout/stderr from the results is printed with secret redaction applied.
// Failed/skipped actions show a status line. When verbose is enabled, a status line
// for every action is written to stderr.
func (o *SolutionOptions) writeActionOutputDefault(ctx context.Context, result *action.ExecutionResult) error {
	w := writer.FromContext(ctx)
	if w == nil || result == nil || w.IsQuiet() || o.isQuietActionOutput() {
		return nil
	}
	dialect := o.effectiveCIDialect()
	names := slices.Sorted(maps.Keys(result.Actions))
	for _, name := range names {
		ar := result.Actions[name]
		if ar == nil {
			continue
		}
		safeName := dialect.SanitizeInline(name)
		// Verbose: show a status line for every action on stderr, skipping
		// failed/timed-out entries when ActionProgressCallback already reported
		// the failure during live execution.
		isActionFailure := ar.Status == action.StatusFailed || ar.Status == action.StatusTimeout
		if o.Verbose && (!isActionFailure || !o.progressPrintedFailure) {
			o.writeVerboseActionStatus(w, name, ar, o.redactDisplayString(ctx, ar.Error))
		}

		// Skip actions that already streamed or flushed their output to the terminal
		if ar.Streamed {
			if (ar.Status == action.StatusFailed || ar.Status == action.StatusTimeout) && !o.progressPrintedFailure {
				w.Errorf("Error [%s]: %s", safeName, dialect.SanitizeMultiline(o.redactDisplayString(ctx, ar.Error)))
			}
			continue
		}

		// For non-streamed actions, show results based on status
		stdout, stderr := extractActionResultStreams(ar.Results)
		switch ar.Status {
		case action.StatusSucceeded, action.StatusFailed, action.StatusTimeout:
			if stdout != "" {
				w.Plain(o.redactDisplayString(ctx, stdout))
			}
			if stderr != "" {
				w.WarnStderrf("%s", dialect.SanitizeMultiline(o.redactDisplayString(ctx, stderr)))
			}
			if (ar.Status == action.StatusFailed || ar.Status == action.StatusTimeout) && !o.progressPrintedFailure {
				w.Errorf("Error [%s]: %s", safeName, dialect.SanitizeMultiline(o.redactDisplayString(ctx, ar.Error)))
			}
		case action.StatusSkipped:
			// Verbose mode already shows skip status via writeVerboseActionStatus, and
			// ActionProgressCallback.OnActionSkipped already reported skips during live runs.
			if !o.Verbose && !o.hasProgressCallback && ar.SkipReason != action.SkipReasonCondition {
				w.WarnStderrf("Skipped [%s]: %s", safeName, dialect.SanitizeInline(string(ar.SkipReason)))
			}
		case action.StatusPending, action.StatusRunning, action.StatusCancelled:
			// These statuses should not appear in final results; ignore.
		}
	}

	if len(result.Outputs) > 0 {
		o.writeWorkflowOutputsDefault(ctx, w, dialect, result.Outputs)
	}

	return nil
}

// writeWorkflowOutputsDefault emits any workflow output warnings to stderr and
// prints a Terraform-style Outputs section to stdout, masking sensitive outputs.
func (o *SolutionOptions) writeWorkflowOutputsDefault(
	ctx context.Context,
	w *writer.Writer,
	dialect output.CIDialect,
	outputs map[string]action.OutputResult,
) {
	outNames := slices.Sorted(maps.Keys(outputs))
	for _, name := range outNames {
		out := outputs[name]
		if out.Warning != "" {
			w.Warning(dialect.SanitizeMultiline(o.redactDisplayString(ctx, out.Warning)))
		}
	}

	w.Plainln("Outputs:")
	for _, name := range outNames {
		out := outputs[name]
		safeName := dialect.SanitizeInline(name)
		var displayVal string
		switch {
		case out.Sensitive && out.Value != nil:
			displayVal = "<sensitive>"
		case out.Value == nil:
			displayVal = "null"
		default:
			displayVal = dialect.SanitizeMultiline(o.formatWorkflowOutputValue(ctx, out.Value))
		}
		w.Plainlnf("  %s = %s", safeName, displayVal)
	}
}

func (o *SolutionOptions) formatWorkflowOutputValue(ctx context.Context, v any) string {
	switch typed := v.(type) {
	case string:
		return o.redactDisplayString(ctx, typed)
	case bool, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64:
		return o.redactDisplayString(ctx, fmt.Sprintf("%v", typed))
	default:
		if b, err := json.Marshal(typed); err == nil {
			return o.redactDisplayString(ctx, string(b))
		}
		return o.redactDisplayString(ctx, fmt.Sprintf("%v", typed))
	}
}

// writeVerboseActionStatus writes a single action status line to stderr.
func (o *SolutionOptions) writeVerboseActionStatus(w *writer.Writer, name string, ar *action.ActionResult, errText ...string) {
	dur := ar.Duration()
	noColor := w.NoColor()
	dialect := o.effectiveCIDialect()
	safeName := dialect.SanitizeInline(name)
	safeSkip := dialect.SanitizeInline(string(ar.SkipReason))
	rawErr := ar.Error
	if len(errText) > 0 {
		rawErr = errText[0]
	}
	safeErr := dialect.SanitizeMultiline(rawErr)
	switch ar.Status {
	case action.StatusSucceeded:
		if noColor {
			w.PlainStderrf("  [ok] %s (%s)", safeName, dur)
		} else {
			w.PlainStderrf("  ✓ %s (%s)", safeName, dur)
		}
	case action.StatusSkipped:
		if noColor {
			w.PlainStderrf("  [skip] %s (skipped: %s)", safeName, safeSkip)
		} else {
			w.PlainStderrf("  ○ %s (skipped: %s)", safeName, safeSkip)
		}
	case action.StatusFailed:
		if noColor {
			w.PlainStderrf("  [fail] %s (failed: %s)", safeName, safeErr)
		} else {
			w.PlainStderrf("  ✗ %s (failed: %s)", safeName, safeErr)
		}
	case action.StatusTimeout:
		if noColor {
			w.PlainStderrf("  [fail] %s (timeout)", safeName)
		} else {
			w.PlainStderrf("  ✗ %s (timeout)", safeName)
		}
	case action.StatusCancelled:
		if noColor {
			w.PlainStderrf("  [cancel] %s (cancelled)", safeName)
		} else {
			w.PlainStderrf("  ○ %s (cancelled)", safeName)
		}
	case action.StatusPending, action.StatusRunning:
		// Should not appear in final results; ignore.
	}
}

func (o *SolutionOptions) isFunctionalTestReplay(ctx context.Context) bool {
	return settings.IsFunctionalTestReplayForBinary(ctx, o.effectiveBinaryName(ctx))
}

func (o *SolutionOptions) redactCredentialData(ctx context.Context, data map[string]any) map[string]any {
	if data == nil {
		return nil
	}
	if redacted, ok := execute.RedactDisplayValue(data, o.credentialValues, redact.FromContext(ctx)).(map[string]any); ok {
		return redacted
	}
	return data
}

// buildStructuredActionOutput builds the action execution output map, embedding
// non-fatal validation diagnostics and resolved values when present. During
// functional test replay (-o json without --show-sensitive), display-sensitive
// resolver values are redacted identically to writeActionTestOutput so generated
// snapshots and assertions replay without plaintext secrets.
func (o *SolutionOptions) buildStructuredActionOutput(ctx context.Context, result *action.ExecutionResult, executionData map[string]any) map[string]any {
	outputData := action.BuildOutputData(result, executionData)
	// Under the "warn" validation policy a validation-only failure did not abort
	// the run: embed its diagnostics and the resolved values so the warning is
	// visible alongside the successful action results.
	if o.validationWarn != nil {
		outputData = execute.InjectSolutionDiagnostics(outputData, o.validationWarn, o.validationWarnResolvers)
	}
	if o.isFunctionalTestReplay(ctx) && !o.ShowSensitive {
		if redacted, ok := o.redactTreeDisplayData(ctx, outputData).(map[string]any); ok {
			outputData = redacted
		}
	} else {
		outputData = o.redactCredentialData(ctx, outputData)
	}
	if sensVals := collectSensitiveOutputValues(result); len(sensVals) > 0 {
		if redacted, ok := execute.RedactDisplayValue(outputData, sensVals, redact.FromContext(ctx)).(map[string]any); ok {
			outputData = redacted
		}
	}
	return outputData
}

func collectSensitiveOutputValues(result *action.ExecutionResult) []any {
	if result == nil || len(result.Outputs) == 0 {
		return nil
	}
	var vals []any
	for _, out := range result.Outputs {
		if out.Sensitive && out.Value != nil {
			vals = append(vals, out.Value)
		}
	}
	return vals
}

// writeActionOutputStructured writes action results as JSON or YAML (the full execution envelope).
func (o *SolutionOptions) writeActionOutputStructured(ctx context.Context, result *action.ExecutionResult, executionData map[string]any, format string) error {
	return o.writeStructuredData(ctx, o.buildStructuredActionOutput(ctx, result, executionData), format)
}

// writeKvxData renders structured data in the requested kvx format, honoring
// --no-color, -i/--interactive, -e/--expression, -w/--where, and the configured
// binary name.
func (o *SolutionOptions) writeKvxData(ctx context.Context, data any, format kvx.OutputFormat, extraOpts ...kvx.OutputOption) error {
	w := writer.FromContext(ctx)
	if w != nil && w.IsQuiet() {
		return nil
	}
	if o.shouldRedactSensitive() {
		data = o.redactTreeDisplayData(ctx, data)
	}
	ioStreams := o.IOStreams
	if ioStreams == nil && w != nil {
		ioStreams = w.IOStreams()
	}
	if ioStreams == nil || ioStreams.Out == nil {
		return nil
	}

	noColor := (o.CliParams != nil && o.CliParams.NoColor) || (w != nil && w.NoColor())
	binName := o.effectiveBinaryName(ctx)
	appName := o.AppName
	if appName == "" {
		appName = binName + " run solution"
	}

	kvxOpts := cmdflags.ToKvxOutputOptions(&o.KvxOutputFlags,
		kvx.WithIOStreams(ioStreams),
		kvx.WithOutputContext(ctx),
		kvx.WithOutputFormat(format),
		kvx.WithOutputNoColor(noColor),
		kvx.WithOutputAppName(appName),
	)
	for _, opt := range extraOpts {
		if opt != nil {
			opt(kvxOpts)
		}
	}
	if o.Interactive && o.liveTUIRunner != nil {
		return o.liveTUIRunner(kvxOpts, data)
	}
	return kvxOpts.Write(data)
}

// writeTreeData renders structured data as an ASCII tree through kvx.
func (o *SolutionOptions) writeTreeData(ctx context.Context, data any) error {
	return o.writeKvxData(ctx, data, kvx.OutputFormatTree)
}

// writeKvxGraphView renders a graphview.View via kvx FormatGraph with the
// shared x-kvx-graph display schema, pre-filtering nodes when --where is set.
func (o *SolutionOptions) writeKvxGraphView(ctx context.Context, view *graphview.View) error {
	w := writer.FromContext(ctx)
	if w != nil && w.IsQuiet() {
		return nil
	}
	filtered, err := graphview.FilterWhere(view, o.Where)
	if err != nil {
		return err
	}
	ioStreams := o.IOStreams
	if ioStreams == nil && w != nil {
		ioStreams = w.IOStreams()
	}
	if ioStreams == nil || ioStreams.Out == nil {
		return nil
	}
	noColor := (o.CliParams != nil && o.CliParams.NoColor) || (w != nil && w.NoColor())
	binName := o.effectiveBinaryName(ctx)
	appName := o.AppName
	if appName == "" {
		appName = binName + " run solution"
	}
	flagsCopy := o.KvxOutputFlags
	flagsCopy.Where = ""
	kvxOpts := cmdflags.ToKvxOutputOptions(
		&flagsCopy,
		kvx.WithIOStreams(ioStreams),
		kvx.WithOutputContext(ctx),
		kvx.WithOutputFormat(kvx.OutputFormatGraph),
		kvx.WithOutputNoColor(noColor),
		kvx.WithOutputAppName(appName),
		kvx.WithOutputDisplaySchemaJSON(graphview.SchemaJSON()),
	)
	return kvxOpts.Write(filtered)
}

// writeStructuredData marshals a structured map to JSON or YAML and writes it to
// stdout. It is the shared serialization path for both the success envelope and
// the failure envelope, so both honour the same format handling. Only json and
// yaml are supported (matching writeActionOutput's dispatch); any other format
// returns an error so callers can fall back rather than emit an empty document.
func (o *SolutionOptions) writeStructuredData(ctx context.Context, outputData map[string]any, format string) error {
	var data []byte
	var marshalErr error

	switch format {
	case "yaml":
		data, marshalErr = yaml.Marshal(outputData)
	case "json":
		data, marshalErr = json.MarshalIndent(outputData, "", "  ")
	default:
		return fmt.Errorf("unsupported output format: %s", format)
	}

	if marshalErr != nil {
		return fmt.Errorf("failed to marshal output: %w", marshalErr)
	}

	writer.FromContext(ctx).Dataln(string(data))
	return nil
}

// failStructured renders a solution/action failure so that machine-readable
// output formats (json/yaml) still emit a parseable {status, diagnostics,
// resolvers} document on stdout instead of an empty stdout with a stderr-only
// error. It is used for setup and resolver-phase failures that occur before an
// action ExecutionResult exists; action-execution failures instead emit the
// full action envelope via writeActionOutput. When resolverOut (an
// already-redacted resolver output map) is non-empty its values are embedded
// under "resolvers" so successfully-resolved values are never dropped. For human
// formats (table/tree/quiet) it falls back to the stderr-only exitWithCode behavior.
func (o *SolutionOptions) failStructured(ctx context.Context, resolverOut map[string]any, err error, code int) error {
	redactedErr := o.redactDisplayError(ctx, err)
	if !o.isStructuredOutput() {
		return o.exitWithCode(ctx, redactedErr, code)
	}
	envelope := execute.BuildFailureEnvelope(err, resolverOut)
	if o.isFunctionalTestReplay(ctx) && !o.ShowSensitive {
		if redacted, ok := o.redactTreeDisplayData(ctx, envelope).(map[string]any); ok {
			envelope = redacted
		}
	} else {
		envelope = o.redactCredentialData(ctx, envelope)
	}
	if writeErr := o.writeStructuredData(ctx, envelope, o.Output); writeErr != nil {
		return o.exitWithCode(ctx, redactedErr, code)
	}
	if w := writer.FromContext(ctx); w != nil {
		w.Errorf("%v", redactedErr)
	}
	return exitcode.WithCode(redactedErr, code)
}

// writeActionTestOutput generates a functional test definition from the action execution
// result and writes test YAML to stdout. A snapshot golden file is written to testdata/.
// Sensitive resolver outputs are redacted unless --show-sensitive is set; tracked
// credentials in context are always redacted before writing snapshots or assertions.
func (o *SolutionOptions) writeActionTestOutput(ctx context.Context, result *action.ExecutionResult, _ map[string]any) error {
	ctxTracker := redact.FromContext(ctx)
	dispTracker := o.displayRedactionTracker()
	var disallowedValueLists [][]any
	if len(o.credentialValues) > 0 {
		disallowedValueLists = append(disallowedValueLists, o.credentialValues)
	}
	if !o.ShowSensitive && len(o.sensitiveValues) > 0 {
		disallowedValueLists = append(disallowedValueLists, o.sensitiveValues)
	}
	disallowedScalars := redact.NewScalarSet(disallowedValueLists...)

	if hasDisallowedTestArgs(o.ResolverParams, o.DynamicArgs, o.ActionNames, o.TestName, disallowedScalars, ctxTracker, dispTracker) {
		return o.exitWithCode(ctx,
			fmt.Errorf("cannot generate test (-o test): command arguments or test name contain a sensitive or tracked secret"),
			exitcode.InvalidInput)
	}
	if flags.ContainsStdinRef(o.ResolverParams) || flags.ContainsStdinRef(o.DynamicArgs) {
		return o.exitWithCode(ctx,
			fmt.Errorf("cannot generate test (-o test): stdin parameter references (@- or key=@-) cannot be replayed by functional tests; use @file or key=@file instead"),
			exitcode.InvalidInput)
	}

	normalizedDynamic, err := flags.ParseDynamicInputArgs(o.DynamicArgs)
	if err != nil {
		err = o.redactDisplayError(ctx, err)
		return o.exitWithCode(ctx, fmt.Errorf("failed to parse positional parameters for test generation: %w", err), exitcode.ValidationFailed)
	}
	if flags.ContainsStdinRef(normalizedDynamic) {
		return o.exitWithCode(ctx,
			fmt.Errorf("cannot generate test (-o test): stdin parameter references (@- or key=@-) cannot be replayed by functional tests; use @file or key=@file instead"),
			exitcode.InvalidInput)
	}

	command := []string{"run", "solution"}
	var testArgs []string
	if strings.HasSuffix(o.AppName, " run action") {
		command = []string{"run", "action"}
		testArgs = append(testArgs, o.ActionNames...)
	} else {
		for _, name := range o.ActionNames {
			testArgs = append(testArgs, "-a", name)
		}
	}
	for _, param := range o.ResolverParams {
		testArgs = append(testArgs, "-r", param)
	}
	for _, param := range normalizedDynamic {
		testArgs = append(testArgs, "-r", param)
	}
	if o.ResolveAll {
		testArgs = append(testArgs, "--resolve-all")
	}
	if o.SkipTransform {
		testArgs = append(testArgs, "--skip-transform")
	}
	if o.ShowSensitive {
		testArgs = append(testArgs, "--show-sensitive")
	}
	effectiveValidationPolicy := o.validationPolicy
	if effectiveValidationPolicy == "" && o.OnValidationError != "" {
		if parsed, parseErr := settings.ParseValidationErrorPolicy(o.OnValidationError); parseErr == nil {
			effectiveValidationPolicy = parsed
		}
	}
	if (effectiveValidationPolicy != "" && effectiveValidationPolicy != settings.ValidationError) ||
		(o.flagsChanged != nil && o.flagsChanged["on-validation-error"] && effectiveValidationPolicy != "") {
		testArgs = append(testArgs, "--on-validation-error", string(effectiveValidationPolicy))
	}
	if (ctxTracker != nil && ctxTracker.ContainsTracked(testArgs)) ||
		(dispTracker != nil && dispTracker.ContainsTracked(testArgs)) {
		return o.exitWithCode(ctx,
			fmt.Errorf("cannot generate test (-o test): resolved parameter arguments contain a sensitive or tracked secret"),
			exitcode.InvalidInput)
	}

	// Exclude volatile __execution metadata from both snapshot and derived
	// assertions so generated tests replay cleanly against '-o json'.
	rawOutput := action.BuildOutputData(result, nil)
	if o.validationWarn != nil {
		rawOutput = execute.InjectSolutionDiagnostics(rawOutput, o.validationWarn, o.validationWarnResolvers)
	}
	redactedData := o.redactActionTestData(ctx, rawOutput)

	rawJSON, err := json.MarshalIndent(redactedData, "", "  ")
	if err != nil {
		return o.exitWithCode(ctx, fmt.Errorf("failed to marshal output for test generation: %w", err), exitcode.GeneralError)
	}
	rawJSON = append(rawJSON, '\n')

	solFile := o.File
	if o.hasSelectedSource {
		solFile = o.selectedLocalFile
	}
	snapshotDir := resolveTestSnapshotDir(ctx, solFile, o.invokingCwd)

	genResult, err := soltesting.Generate(&soltesting.GenerateInput{
		Command:     command,
		Args:        testArgs,
		TestName:    o.TestName,
		SnapshotDir: snapshotDir,
		Data:        redactedData,
		RawJSON:     rawJSON,
		Masks: []soltesting.Mask{
			{
				Name:        "duration",
				Pattern:     `(?m)^  "duration":\s*"[^"]*"`,
				Placeholder: `  "duration": "` + soltesting.DurationPlaceholder + `"`,
			},
		},
		VolatileKeys: map[string]bool{
			"duration":  true,
			"endTime":   true,
			"startTime": true,
		},
	})
	if err != nil {
		return fmt.Errorf("failed to generate test: %w", err)
	}

	yamlData, err := soltesting.GenerateToYAML(genResult)
	if err != nil {
		return fmt.Errorf("failed to marshal test YAML: %w", err)
	}

	if w := writer.FromContext(ctx); w != nil {
		w.Data(string(yamlData))
		if genResult.SnapshotWritten {
			w.WarnStderrf("Snapshot written: %s", genResult.SnapshotPath)
		}
	}
	return nil
}

func synchronizeActionStreams(w *writer.Writer, actionStreams *provider.IOStreams) (*writer.Writer, *provider.IOStreams) {
	if w == nil || w.IOStreams() == nil {
		return w, actionStreams
	}
	renderer := output.NewLiveRenderer(w.IOStreams().ErrOut,
		output.WithProgressMode(output.ProgressModePlain),
		output.WithNoColor(w.NoColor()),
		output.WithVerbose(w.VerboseEnabled()),
		output.WithQuiet(w.IsQuiet()),
	)
	return synchronizeActionStreamsWithRenderer(w, actionStreams, renderer)
}

func synchronizeActionStreamsWithRenderer(w *writer.Writer, actionStreams *provider.IOStreams, renderer *output.LiveRenderer) (*writer.Writer, *provider.IOStreams) {
	if w == nil || w.IOStreams() == nil || renderer == nil {
		return w, actionStreams
	}
	base := w.IOStreams()
	syncOut := renderer.WrapWriter(base.Out)
	var syncErr io.Writer
	if output.SameUnderlyingWriter(base.Out, base.ErrOut) {
		syncErr = syncOut
	} else {
		syncErr = renderer.WrapWriter(base.ErrOut)
	}
	termStreams := &terminal.IOStreams{
		In:           base.In,
		Out:          syncOut,
		ErrOut:       syncErr,
		ColorEnabled: base.ColorEnabled,
	}
	clonedWriter := w.Clone(writer.WithIOStreams(termStreams))
	if actionStreams == nil {
		return clonedWriter, nil
	}

	actOut := syncOut
	if !output.SameUnderlyingWriter(actionStreams.Out, base.Out) {
		if output.SameUnderlyingWriter(actionStreams.Out, base.ErrOut) {
			actOut = syncErr
		} else {
			actOut = renderer.WrapWriter(actionStreams.Out)
		}
	}
	actErr := syncErr
	if !output.SameUnderlyingWriter(actionStreams.ErrOut, base.ErrOut) {
		switch {
		case output.SameUnderlyingWriter(actionStreams.ErrOut, base.Out):
			actErr = syncOut
		case output.SameUnderlyingWriter(actionStreams.ErrOut, actionStreams.Out):
			actErr = actOut
		default:
			actErr = renderer.WrapWriter(actionStreams.ErrOut)
		}
	}
	return clonedWriter, &provider.IOStreams{
		Out:    actOut,
		ErrOut: actErr,
	}
}

// ActionProgressCallback adapts action.ProgressCallback events onto the unified
// output.LiveRenderer while applying secret redaction and errfmt error formatting.
type ActionProgressCallback struct {
	w              *writer.Writer
	renderer       *output.LiveRenderer
	dialect        output.CIDialect
	tracker        *redact.Tracker
	redactStringFn func(string) string
	redactErrorFn  func(error) error
}

// NewActionProgressCallback creates a new action progress callback with plain formatting.
func NewActionProgressCallback(w *writer.Writer) *ActionProgressCallback {
	return NewActionProgressCallbackWithDialect(w, output.PlainCIDialect())
}

// NewActionProgressCallbackWithDialect creates a new action progress callback configured with a CIDialect.
func NewActionProgressCallbackWithDialect(w *writer.Writer, dialect output.CIDialect) *ActionProgressCallback {
	if dialect == nil {
		dialect = output.PlainCIDialect()
	}
	var errOut io.Writer
	if w != nil && w.IOStreams() != nil {
		errOut = w.IOStreams().ErrOut
	}
	renderer := output.NewLiveRenderer(errOut,
		output.WithProgressMode(output.ProgressModePlain),
		output.WithCIDialect(dialect),
		output.WithNoColor(w != nil && w.NoColor()),
		output.WithVerbose(w != nil && w.VerboseEnabled()),
		output.WithQuiet(w != nil && w.IsQuiet()),
	)
	return NewActionProgressCallbackWithRenderer(w, renderer, dialect)
}

// NewActionProgressCallbackWithRenderer creates an ActionProgressCallback backed
// by an existing LiveRenderer.
func NewActionProgressCallbackWithRenderer(w *writer.Writer, renderer *output.LiveRenderer, dialect output.CIDialect) *ActionProgressCallback {
	if dialect == nil {
		dialect = output.PlainCIDialect()
	}
	if renderer == nil {
		renderer = output.NewLiveRenderer(io.Discard, output.WithProgressMode(output.ProgressModeNone))
	}
	return &ActionProgressCallback{
		w:        w,
		renderer: renderer,
		dialect:  dialect,
	}
}

// PrintedFailure reports whether this callback emitted a failure or timeout diagnostic.
func (a *ActionProgressCallback) PrintedFailure() bool {
	return a.renderer.PrintedFailure()
}

// Stop flushes and terminates the underlying LiveRenderer.
func (a *ActionProgressCallback) Stop() time.Duration {
	return a.renderer.Stop()
}

func (a *ActionProgressCallback) OnActionStart(actionName, description string) {
	a.renderer.Emit(output.ProgressEvent{
		Kind:        output.ProgressEventItemStart,
		Name:        actionName,
		Description: a.redactString(description),
	})
}

func (a *ActionProgressCallback) OnActionComplete(actionName string, _ any) {
	a.renderer.Emit(output.ProgressEvent{
		Kind: output.ProgressEventItemComplete,
		Name: actionName,
	})
}

func formatActionError(w *writer.Writer, err error) writer.FormattedError {
	if err == nil {
		return writer.FormattedError{}
	}
	return w.FormatErrorWithFallback(err, errfmt.Format)
}

func writeSanitizedActionError(w *writer.Writer, err error, dialect output.CIDialect, redactStr func(string) string) {
	if w == nil || err == nil {
		return
	}
	if dialect == nil {
		dialect = output.PlainCIDialect()
	}
	fe := formatActionError(w, err)
	msg := fe.Message
	if msg == "" {
		msg = err.Error()
	}
	if redactStr != nil {
		msg = redactStr(msg)
	}
	w.Error(dialect.SanitizeMultiline(msg))
	for _, h := range fe.Hints {
		if redactStr != nil {
			h = redactStr(h)
		}
		if trimmed := strings.TrimSpace(h); trimmed != "" {
			w.Hint(dialect.SanitizeMultiline(trimmed))
		}
	}
}

func (a *ActionProgressCallback) redactString(s string) string {
	if a.redactStringFn != nil {
		s = a.redactStringFn(s)
	}
	return a.tracker.RedactString(s)
}

func (a *ActionProgressCallback) redactError(err error) error {
	if err == nil {
		return nil
	}
	if a.redactErrorFn != nil {
		err = a.redactErrorFn(err)
	}
	return a.tracker.RedactError(err)
}

func (a *ActionProgressCallback) OnActionFailed(actionName string, err error) {
	var (
		redactedErr error
		errText     string
		hints       []string
	)
	if err != nil {
		redactedErr = a.redactError(err)
		fe := formatActionError(a.w, redactedErr)
		errText = fe.Message
		if errText == "" {
			errText = redactedErr.Error()
		}
		errText = a.redactString(errText)
		for _, h := range fe.Hints {
			if cleaned := strings.TrimSpace(a.redactString(h)); cleaned != "" {
				hints = append(hints, cleaned)
			}
		}
	}
	a.renderer.Emit(output.ProgressEvent{
		Kind:    output.ProgressEventItemFailed,
		Name:    actionName,
		Err:     redactedErr,
		ErrText: errText,
		Hints:   hints,
	})
}

func (a *ActionProgressCallback) OnActionSkipped(actionName, reason string) {
	a.renderer.Emit(output.ProgressEvent{
		Kind:   output.ProgressEventItemSkipped,
		Name:   actionName,
		Reason: reason,
	})
}

func (a *ActionProgressCallback) OnActionTimeout(actionName string, timeout time.Duration) {
	a.renderer.Emit(output.ProgressEvent{
		Kind:    output.ProgressEventItemTimeout,
		Name:    actionName,
		Timeout: timeout,
	})
}

func (a *ActionProgressCallback) OnActionCancelled(actionName string) {
	a.renderer.Emit(output.ProgressEvent{
		Kind: output.ProgressEventItemCancelled,
		Name: actionName,
	})
}

func (a *ActionProgressCallback) OnRetryAttempt(actionName string, attempt, maxAttempts int, err error) {
	var redactedErr error
	errText := ""
	if err != nil {
		redactedErr = a.redactError(err)
		errText = a.redactString(redactedErr.Error())
	}
	a.renderer.Emit(output.ProgressEvent{
		Kind:        output.ProgressEventItemRetry,
		Name:        actionName,
		Attempt:     attempt,
		MaxAttempts: maxAttempts,
		Err:         redactedErr,
		ErrText:     errText,
	})
}

func (a *ActionProgressCallback) OnForEachProgress(actionName string, completed, total int) {
	a.renderer.Emit(output.ProgressEvent{
		Kind:      output.ProgressEventForEachUpdate,
		Name:      actionName,
		Completed: completed,
		Total:     total,
	})
}

func (a *ActionProgressCallback) OnPhaseStart(phase int, actionNames []string) {
	a.renderer.Emit(output.ProgressEvent{
		Kind:      output.ProgressEventPhaseStart,
		Phase:     phase,
		ItemNames: actionNames,
	})
}

func (a *ActionProgressCallback) OnPhaseComplete(phase int) {
	a.renderer.Emit(output.ProgressEvent{
		Kind:  output.ProgressEventPhaseComplete,
		Phase: phase,
	})
}

func (a *ActionProgressCallback) OnFinallyStart() {
	a.renderer.Emit(output.ProgressEvent{
		Kind: output.ProgressEventFinallyStart,
	})
}

func (a *ActionProgressCallback) OnFinallyComplete() {
	a.renderer.Emit(output.ProgressEvent{
		Kind: output.ProgressEventFinallyComplete,
	})
}

// redactActionTestData returns a redacted copy of action output data before test
// generation serializes snapshots to disk or derives YAML assertions.
func (o *SolutionOptions) redactActionTestData(ctx context.Context, data map[string]any) map[string]any {
	if data == nil {
		return nil
	}
	if o.shouldRedactSensitive() {
		if redacted, ok := o.redactTreeDisplayData(ctx, data).(map[string]any); ok {
			return redacted
		}
	}
	return o.redactCredentialData(ctx, data)
}

// redactTreeDisplayData returns a display-only copy of data with tracked
// credentials and sensitive resolver outputs masked by redact.RedactedPlaceholder.
func (o *SolutionOptions) redactTreeDisplayData(ctx context.Context, data any) any {
	combined := slices.Concat(o.sensitiveValues, o.credentialValues)
	return execute.RedactDisplayValue(data, combined, redact.FromContext(ctx))
}
