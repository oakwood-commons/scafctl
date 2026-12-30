// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package run

import (
	"context"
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
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/fingerprint"
	"github.com/oakwood-commons/scafctl/pkg/flags"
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
	"github.com/oakwood-commons/scafctl/pkg/solution/source"
	"github.com/oakwood-commons/scafctl/pkg/spec"
	"github.com/oakwood-commons/scafctl/pkg/state"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/output"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// ActionOptions holds configuration for the run action command.
type ActionOptions struct {
	BinaryName string
	sharedResolverOptions

	// Names is the list of action names to execute (positional args).
	// Only the specified actions and their transitive dependsOn dependencies
	// are executed. Finally actions always run.
	Names []string

	// List prints the available actions in the solution without executing
	// resolvers or actions (-l / --list).
	List bool

	// Action execution options
	ActionTimeout        time.Duration
	MaxActionConcurrency int
	DryRun               bool
	Verbose              bool
	ShowExecution        bool

	// File conflict strategy
	OnConflict string
	Force      bool
	Backup     bool

	// SkipFingerprint disables fingerprint-based up-to-date checks.
	SkipFingerprint bool

	// DetailedExitCode, when true, returns exitcode.PartialSuccess (12) instead
	// of 0 when the run ends in partial success (some continueOnError actions
	// failed, none failed hard). Defaults from settings.Run (embedder/config)
	// and is overridden by the --detailed-exit-code flag. When false, partial
	// success exits 0 (non-breaking).
	DetailedExitCode bool

	// CIOutput controls CI workflow annotations and log grouping ("auto", "none", "github-actions").
	CIOutput string

	// DynamicArgs are resolver parameters from positional key=value syntax.
	DynamicArgs []string

	// validationWarn / validationWarnResolvers carry a non-fatal validation-only
	// failure captured under the "warn" policy so the delegate SolutionOptions
	// can embed its diagnostics and resolved values in the success envelope.
	validationWarn          error
	validationWarnResolvers map[string]any

	// progressPrintedFailure records whether ActionProgressCallback already
	// emitted a failure/timeout line during execution so writeActionOutputDefault
	// does not repeat it.
	progressPrintedFailure bool
	hasProgressCallback    bool
	ciDialect              output.CIDialect

	// selectedNames holds the action target names remaining after source
	// selection strips any leading positional solution reference (e.g. app@1.2.3).
	selectedNames    []string
	hasSelectedNames bool
}

// CommandAction creates the 'run action' subcommand.
func CommandAction(cliParams *settings.Run, ioStreams *terminal.IOStreams, path string) *cobra.Command {
	options := &ActionOptions{}

	cfg := runCommandConfig{
		cliParams: cliParams,
		ioStreams: ioStreams,
		path:      path,
		runner:    options,
		getOutputFn: func() string {
			return options.Output
		},
		setIOStreamFn: func(ios *terminal.IOStreams, cli *settings.Run) {
			options.BinaryName = cli.BinaryName
			options.IOStreams = ios
			options.CliParams = cli
			options.Verbose = cli.Verbose
		},
	}

	cCmd := &cobra.Command{
		Use:     "action [action-name...] [key=value...]",
		Aliases: []string{"act", "a", "actions"},
		Short:   "Run specific actions from a solution by name",
		Long: strings.ReplaceAll(`Execute specific actions from a solution's workflow by name.

This command loads a solution, runs only the resolvers required by the selected
actions (plus finally actions and state configuration), then executes the
selected actions and their transitive dependsOn dependencies. Pass --resolve-all
to execute every resolver regardless of action requirements. Finally actions
always run regardless of the filter.

This is equivalent to 'scafctl run solution --action <name>' but with a more
ergonomic CLI: action names are positional arguments, matching the pattern
used by 'scafctl run resolver'.

SOLUTION SOURCE:
  Solutions can be loaded from:
  - Local file: Use -f/--file flag (e.g., -f ./solution.yaml, or -f - for stdin)
  - Catalog, registry, or URL: Use -s/--solution flag (e.g., -s my-app, -s my-app@1.2.3, -s https://example.com/solution.yaml)
  - Auto-discovery: If no source is specified, searches for actions.yaml or solution.yaml in current directory (walking up to the repository root for actions.yaml when run from a subfolder without --cwd)

ACTION SELECTION:
  Pass action names (or aliases) as positional arguments to execute only those
  actions and their transitive dependsOn dependencies. When no names are
  provided, all non-explicit actions in the workflow are executed (if every
  action is marked explicit: true, available actions are listed on stderr and
  the command exits with code 3). Pass -l/--list to list available actions
  without executing resolvers or actions.

  Finally actions always execute regardless of the filter.

`+ResolverParametersHelp+`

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

EXIT CODES:
  0   Success (also partial success unless --detailed-exit-code is set)
  1   Resolver execution failed
  2   Validation failed
  3   Invalid solution or input (no workflow, no default actions, cycle, parse error, undeclared provider, or bad lock/ref)
  4   File not found
  6   Action/workflow execution failed
  7   Configuration or policy error (unconfigured catalog, allowlist, or signature policy)
  8   Catalog or plugin acquisition failed (offline, auth rejected, or digest/signature failure)
  10  Permission denied
  12  Partial success (only with --detailed-exit-code; some continueOnError actions failed)

Examples:
  # List available actions in the solution
  scafctl run action --list

  # List available actions as JSON
  scafctl run action -l -o json

  # Run the 'lint' action (auto-discovery)
  scafctl run action lint

  # Run multiple actions and their deps
  scafctl run action lint test

  # Run from a specific file
  scafctl run action lint -f ./taskfile.yaml

  # Run from catalog
  scafctl run action lint -s my-app

  # Run with resolver parameters
  scafctl run action build -f ./solution.yaml version=1.0.0

  # Render action results as a tree
  scafctl run action lint -o tree

  # Watch live action execution as an interactive phased DAG graph
  scafctl run action lint -o graph -i

  # Dry run
  scafctl run action lint --dry-run`, settings.CliBinaryName, cliParams.BinaryName),
		Args: cobra.ArbitraryArgs,
		PreRun: func(cCmd *cobra.Command, args []string) {
			options.flagsChanged = make(map[string]bool)
			cCmd.Flags().Visit(func(f *pflag.Flag) {
				options.flagsChanged[f.Name] = true
			})
			parseActionArgs(args, options)
		},
		RunE:         makeRunEFunc(cfg, "action"),
		SilenceUsage: true,
	}

	// Shared resolver flags
	options.outputCompletionFn = func(_ *cobra.Command, _ []string, toComplete string) ([]string, cobra.ShellCompDirective) {
		if options.List {
			listFormats := make([]string, 0, len(ValidOutputTypes))
			for _, f := range ValidOutputTypes {
				if f != string(kvx.OutputFormatTest) {
					listFormats = append(listFormats, f)
				}
			}
			return filterOutputFormatCompletions(listFormats, toComplete)
		}
		return filterOutputFormatCompletions(solutionOutputFormats, toComplete)
	}
	addSharedResolverFlags(cCmd, &options.sharedResolverOptions)
	addSolutionRefFlag(cCmd, &options.sharedResolverOptions)

	// Action discovery / listing flag
	cCmd.Flags().BoolVarP(&options.List, "list", "l", false, "List available actions without executing")

	// Action execution flags
	cCmd.Flags().DurationVar(&options.ActionTimeout, "action-timeout", settings.DefaultActionTimeout, "Default timeout per action")
	cCmd.Flags().IntVar(&options.MaxActionConcurrency, "max-action-concurrency", 0, "Maximum concurrent actions (0=unlimited)")
	cCmd.Flags().BoolVar(&options.DryRun, "dry-run", false, "Validate and show what would be executed without running")
	cCmd.Flags().BoolVar(&options.ShowExecution, "show-execution", false, "Include __execution metadata in output")

	// File conflict strategy flags
	cCmd.Flags().StringVar(&options.OnConflict, "on-conflict", "", "Conflict strategy for file writes (error|overwrite|skip|skip-unchanged|append) (default: error)")
	cCmd.Flags().BoolVar(&options.Force, "force", false, "Skip unchanged files and write only new or modified content (shorthand for --on-conflict skip-unchanged)")
	cCmd.Flags().BoolVar(&options.Backup, "backup", false, "Create .bak backups before mutating existing files")

	// Fingerprint flags
	cCmd.Flags().BoolVar(&options.SkipFingerprint, "skip-fingerprint", false, "Disable fingerprint-based up-to-date checks (re-run all actions)")

	// Detailed exit code: opt-in distinct exit code (12) on partial success.
	// Defaults from cliParams (embedder/config); the flag overrides it.
	cCmd.Flags().BoolVar(&options.DetailedExitCode, "detailed-exit-code", cliParams.DetailedExitCode, "Return a distinct exit code (12) when the run completes with partial success (some continueOnError actions failed); default off (partial success exits 0)")
	cCmd.Flags().StringVar(&options.CIOutput, "ci-output", settings.DefaultActionCIOutput, "CI output format for action banners and annotations (auto|none|github-actions)")

	setSolutionHelpFunc(cCmd, cliParams, ioStreams, actionRunHelpConfig)

	return cCmd
}

// parseActionArgs splits positional args into names and dynamic parameters.
// Args containing '=' or starting with '@' are parameters, except URLs; the
// rest are names. Run decides whether the first name is a solution source
// (see load.Router.Select); bare names like "deploy" are always action names.
func parseActionArgs(args []string, options *ActionOptions) {
	options.Names, options.DynamicArgs = splitNamesAndParams(args)
}

// getEffectiveActionConfig returns action config values, using app config
// as defaults when CLI flags weren't explicitly set.
func (o *ActionOptions) getEffectiveActionConfig(ctx context.Context) config.ActionConfigValues {
	ciOutput := o.CIOutput
	if ciOutput == "" {
		ciOutput = settings.DefaultActionCIOutput
	}
	result := config.ActionConfigValues{
		DefaultTimeout: o.ActionTimeout,
		GracePeriod:    settings.DefaultGracePeriod,
		MaxConcurrency: o.MaxActionConcurrency,
		CIOutput:       ciOutput,
	}

	cfg := config.FromContext(ctx)
	if cfg == nil {
		return result
	}

	configValues, err := cfg.Action.ToActionValues()
	if err != nil {
		lgr := logger.FromContext(ctx)
		lgr.V(1).Info("failed to parse action config, using CLI defaults", "error", err)
		return result
	}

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

	result.GracePeriod = configValues.GracePeriod
	return result
}

// Run executes the selected actions from the solution.
func (o *ActionOptions) Run(ctx context.Context) error {
	o.BinaryName = o.resolveBinaryName(ctx, o.BinaryName)

	// Reset per-run warn state so a previous non-fatal validation run cannot
	// leak diagnostics/resolvers into a later successful run when the same
	// options instance is reused in-process (e.g. an embedder re-executing).
	o.validationWarn = nil
	o.validationWarnResolvers = nil
	o.progressPrintedFailure = false
	o.hasProgressCallback = false
	o.ciDialect = nil
	o.selectedNames = nil
	o.hasSelectedNames = false
	o.selectedLocalFile = ""
	o.hasSelectedSource = false
	o.invokingCwd = ""

	// Include pre-release versions in catalog resolution when --pre-release is set.
	if o.PreRelease {
		ctx = catalog.WithIncludePreRelease(ctx)
	}

	// Prefer action files during auto-discovery.
	o.discoveryMode = settings.DiscoveryModeAction

	if o.List {
		return o.runList(ctx)
	}

	// Reject mutually exclusive state flags before any work begins.
	if err := o.validateStateFlags(); err != nil {
		return o.exitWithCode(ctx, err, exitcode.InvalidInput)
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

	// Apply config default for output-dir
	if o.flagsChanged != nil && !o.flagsChanged["output-dir"] && actionCfg.OutputDir != "" {
		o.OutputDir = actionCfg.OutputDir
	}

	// --force shorthand
	if o.Force {
		o.OnConflict = "skip-unchanged"
	}

	if o.OnConflict != "" {
		if !fileprovider.ConflictStrategy(o.OnConflict).IsValid() {
			return o.exitWithCode(ctx, fmt.Errorf("invalid --on-conflict value %q (valid: error, overwrite, skip, skip-unchanged, append)", o.OnConflict), exitcode.InvalidInput)
		}
	}

	if o.liveTUIRunner == nil {
		if err := cmdflags.ValidateInteractiveOutputOptions(cmdflags.ToKvxOutputOptions(&o.KvxOutputFlags, kvx.WithIOStreams(o.IOStreams))); err != nil {
			return o.exitWithCode(ctx, err, exitcode.InvalidInput)
		}
	}

	lgr.V(1).Info("running action",
		"file", o.File,
		"names", o.Names,
		"resolveAll", o.ResolveAll,
		"dryRun", o.DryRun)

	// Detect @- / -f - conflict early
	if o.File == "-" && (flags.ContainsStdinRef(o.ResolverParams) || flags.ContainsStdinRef(o.DynamicArgs)) {
		return o.exitWithCode(ctx,
			fmt.Errorf("cannot use both -f - and @-: stdin can only be read once"),
			exitcode.InvalidInput)
	}

	explicitSource, err := o.resolveExplicitSource(o.BinaryName+" run action", o.Names)
	if err != nil {
		return o.exitWithCode(ctx, err, exitcode.InvalidInput)
	}

	originalCwd, err := provider.GetWorkingDirectory(ctx)
	if err != nil {
		return o.exitWithCode(ctx, fmt.Errorf("failed to get working directory: %w", err), exitcode.GeneralError)
	}
	callerCwd := originalCwd
	o.invokingCwd = originalCwd

	// Decide where the solution comes from: -f/-s, a solution reference in the
	// first positional arg, or a discovered file. The remaining args are
	// action names.
	loader := o.newSolutionLoader(ctx)
	sel, err := loader.Select(ctx, explicitSource, o.Names, load.ArgsAreNames, o.sourceOptions()...)
	if err != nil {
		return o.exitWithCode(ctx, err, prepare.ErrorExitCode(err))
	}
	walkedProjectRoot := sel.DiscoveredProjectRoot()
	if walkedProjectRoot != "" {
		ctx = provider.WithWorkingDirectory(ctx, walkedProjectRoot)
		originalCwd = walkedProjectRoot
		o.invokingCwd = walkedProjectRoot
		lgr.V(1).Info("anchored working directory to discovered project root",
			"projectRoot", walkedProjectRoot,
			"invokedFrom", callerCwd)
	}
	names := sel.Args
	o.selectedNames = slices.Clone(names)
	o.hasSelectedNames = true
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
	// WorkingDirectory is intentionally NOT set for the resolver-phase context
	// when relying on SolutionDirectory. AbsFromContext checks WorkingDirectory
	// before SolutionDirectory, so setting both causes WorkingDirectory to win
	// and SolutionDirectory to be ignored. The action phase sets
	// WorkingDirectory separately via actionCtx.
	//
	// For bundle runs (prepResult.BundleDir != ""), clear any inherited
	// WorkingDirectory (e.g. from --cwd, already captured in InvokingDirectory
	// for __cwd) and set SolutionDirectory so bundled asset paths resolve against
	// the bundle extraction directory. For unbundled catalog/remote runs,
	// BundleDir and solutionDir are empty and paths fall back to the caller's
	// working directory.
	isBundleRun := prepResult.BundleDir != ""
	switch {
	case o.BaseDir != "":
		absBaseDir, baseDirErr := filepath.Abs(o.BaseDir)
		if baseDirErr != nil {
			return o.exitWithCode(ctx, fmt.Errorf("--base-dir: %w", baseDirErr), exitcode.InvalidInput)
		}
		if walkedProjectRoot != "" {
			ctx = provider.WithWorkingDirectory(ctx, "")
		}
		ctx = provider.WithSolutionDirectory(ctx, absBaseDir)
	case isBundleRun:
		ctx = provider.WithWorkingDirectory(ctx, "")
		ctx = provider.WithSolutionDirectory(ctx, solutionDir)
	case solutionDir != "":
		ctx = provider.WithSolutionDirectory(ctx, solutionDir)
	}

	if !sol.Spec.HasWorkflow() {
		return o.exitWithCode(ctx,
			fmt.Errorf("solution %q has no workflow defined; use '%s run resolver' to execute resolvers without actions", sol.Metadata.Name, o.BinaryName),
			exitcode.InvalidInput)
	}

	if err := action.ValidateWorkflow(sol.Spec.Workflow, reg); err != nil {
		return o.exitWithCode(ctx, fmt.Errorf("workflow validation failed: %w", err), exitcode.ValidationFailed)
	}

	// Apply action filter
	workflow := sol.Spec.Workflow
	{
		filtered, filterErr := action.FilterWorkflowActions(workflow, names)
		if filterErr != nil {
			return o.exitWithCode(ctx, filterErr, exitcode.InvalidInput)
		}
		workflow = filtered
		if len(names) > 0 {
			lgr.V(1).Info("action filter applied", "targets", names, "remaining", len(workflow.Actions))
		}
	}

	if len(names) == 0 && len(sol.Spec.Workflow.Actions) > 0 && len(workflow.Actions) == 0 {
		return o.failNoDefaultActions(ctx, sol, sel.Source)
	}

	absOutputDir, err := o.resolveOutputDir(provider.WithWorkingDirectory(ctx, originalCwd), o.DryRun)
	if err != nil {
		return o.exitWithCode(ctx, err, exitcode.InvalidInput)
	}

	// Parse resolver parameters
	allParams := make([]string, 0, len(o.ResolverParams)+len(o.DynamicArgs))
	allParams = append(allParams, o.ResolverParams...)
	allParams = append(allParams, o.DynamicArgs...)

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
	// action defaults to "error" (validation failures abort the workflow);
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

	// Inject CLI overrides into context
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
	// Ensure actions resolve output paths against the caller's original CWD.
	actionCtx = provider.WithWorkingDirectory(actionCtx, originalCwd)

	// State lifecycle & interactive parameter prompting:
	// Collect missing state-load parameters (or all parameters when no state
	// load block is configured) BEFORE LoadTwoPhase, and rebuild state/seeds if
	// a post-load interactive form edits parameters.
	allResolvers := sol.Spec.ResolversToSlice()
	var lookup resolver.DescriptorLookup
	if reg != nil {
		lookup = reg.DescriptorLookup()
	}
	scopeResolvers := func(cfg *state.Config) []*resolver.Resolver {
		if len(names) > 0 && !o.ResolveAll {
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

	loadState := func(loadParams map[string]any) error {
		ctx = baseCtx
		actionCtx = baseActionCtx
		stateData = nil
		stateSeed = nil
		effectiveStateCfg = nil
		lastStateLoad = nil
		params = maps.Clone(loadParams)

		stateMgr = state.NewManager(stateCfg, reg, state.RuntimeProvenanceFromContext(ctx), o.stateManagerOptions(originalCwd)...)
		cmdInfo := buildCommandInfo("run action", loadParams)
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
			phaseA := execute.StatePhaseAResolvers(sol, stateCfg, allResolvers, lookup)
			updatedParams, _, promptErr := o.promptMissingParams(ctx, sol, runParamPromptRequest{
				subcommand:          "run action",
				source:              sel.Source,
				actionNames:         names,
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
				subcommand:          "run action",
				source:              sel.Source,
				actionNames:         names,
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
				subcommand:      "run action",
				source:          sel.Source,
				actionNames:     names,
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

	if len(names) > 0 && !o.ResolveAll {
		lgr.V(1).Info("resolver execution scoped to selected actions",
			"targets", names,
			"selectedResolvers", len(resolvers),
			"totalResolvers", len(allResolvers))
	}

	fpCacheFile := o.fingerprintCachePath(ctx, stateCfg, workflow, originalCwd)
	if fpCacheFile != "" && stateData == nil {
		stateData = fingerprint.LoadCacheReadOnly(fpCacheFile)
	}

	// Dry run — execute resolvers with ctx (solution-dir aware, no working-dir
	// override) so resolver paths resolve relative to the solution file.
	// Pass actionCtx so WhatIf generation sees CLI overrides (output-dir, etc.).
	if o.DryRun {
		return o.executeDryRun(ctx, actionCtx, sol, reg, params, workflow, resolvers, stateData, originalCwd, stateSeed)
	}

	// Live interactive graph streaming (-o graph -i): launch kvx immediately
	// and stream resolver + action DAG progress until completion or early cancel.
	if o.shouldStreamLiveGraph() {
		actionNames := o.Names
		if o.hasSelectedNames {
			actionNames = o.selectedNames
		}
		s := &SolutionOptions{
			BinaryName:            o.BinaryName,
			sharedResolverOptions: o.sharedResolverOptions,
			ActionNames:           actionNames,
			DynamicArgs:           o.DynamicArgs,
			Verbose:               o.Verbose,
			ShowExecution:         o.ShowExecution,
			DetailedExitCode:      o.DetailedExitCode,
			SkipFingerprint:       o.SkipFingerprint,
			ciDialect:             o.ciDialect,
		}
		s.AppName = o.actionAppName()
		return s.executeWorkflowLiveInteractive(ctx, actionCtx, workflowLiveExecInput{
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
			appName:          o.actionAppName(),
		})
	}

	// Execute resolvers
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
			// resolved values in the failure envelope. Validation-only failures
			// use the dedicated ValidationFailed code.
			code := exitcode.GeneralError
			if validationOnly {
				code = exitcode.ValidationFailed
			}
			return o.failStructured(ctx, o.buildRedactedResolverOutputMap(ctx, resolverCtx, resolverData, sol), err, code)
		}
	}
	resolverElapsed := time.Since(start)

	// State lifecycle: verify immutable values against their locks before any
	// side-effecting action runs, then write the checkpoint save targets
	// (checkpoint: true), if any. Every save target is written after the
	// actions succeed. Resolvers whose deferred validation failed are never
	// locked.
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

	// Build action graph from filtered workflow (structural validation only;
	// Executor.Execute materializes inputs once for execution).
	graph, err := action.BuildGraph(ctx, workflow, resolverData, &action.BuildGraphOptions{
		SkipInputMaterialization: true,
		Registry:                 reg,
		Calls:                    sol.Spec.Calls,
		PluginAliases:            sol.PluginAliasMap(),
	})
	if err != nil {
		if t := redact.FromContext(ctx); t != nil {
			err = t.RedactError(err)
		}
		return o.exitWithCode(ctx, fmt.Errorf("failed to build action graph: %w", err), exitcode.InvalidInput)
	}

	lgr.V(1).Info("action graph built",
		"totalActions", len(graph.Actions),
		"mainPhases", len(graph.ExecutionOrder),
		"finallyPhases", len(graph.FinallyOrder))

	actionStreams := o.getActionIOStreams()
	solRedactHelper := &SolutionOptions{sharedResolverOptions: o.sharedResolverOptions}
	displayTracker := solRedactHelper.displayRedactionTracker()
	var progressCB *ActionProgressCallback
	var actionProgressCallback action.ProgressCallback
	var liveRenderer *output.LiveRenderer
	isQuietFormat := solRedactHelper.isQuietFormatOnly()
	if w := writer.FromContext(ctx); w != nil && !isQuietFormat {
		setup := setupActionProgress(
			w,
			actionStreams,
			o.Progress,
			ciDialect,
			displayTracker,
			len(graph.Actions),
			o.Verbose,
			solRedactHelper.isQuietActionOutput(),
			false,
			solRedactHelper.isProgressSuppressedForActions(),
			func(s string) string {
				return solRedactHelper.redactDisplayString(actionCtx, s)
			},
			func(err error) error {
				return solRedactHelper.redactDisplayError(actionCtx, err)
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

	resolverExecutionData := execute.BuildExecutionData(resolverCtx, resolvers, resolverElapsed)

	funcBinder, err := sol.TemplateFuncBinder()
	if err != nil {
		return fmt.Errorf("compiling spec.functions: %w", err)
	}

	if absOutputDir == "" && workflow.DefaultOutputDir != nil {
		resolvedOutDir, defErr := execute.EvaluateDefaultOutputDir(actionCtx, sol, workflow, resolverData, originalCwd, o.DryRun, execute.SensitiveResolverNames(sol, resolverCtx))
		if defErr != nil {
			return o.exitWithCode(ctx, solRedactHelper.redactDisplayError(actionCtx, defErr), exitcode.InvalidInput)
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
	if err != nil && result != nil && result.FinalStatus != action.ExecutionPartialSuccess {
		wrappedErr := solRedactHelper.redactDisplayError(actionCtx, fmt.Errorf("action execution failed: %w", err))
		redactStr := func(s string) string {
			return solRedactHelper.redactDisplayString(actionCtx, s)
		}
		var executionData map[string]any
		if o.ShowExecution {
			executionData = resolverExecutionData
		}
		alreadyPrinted := o.progressPrintedFailure && result.FinalStatus != action.ExecutionCancelled
		// An action failed hard. In structured output emit the full action
		// envelope (status:"failed", per-action error, failedActions) before
		// returning the non-zero exit so stdout stays parseable.
		if o.isStructuredOutput() {
			if writeErr := o.writeActionOutput(ctx, result, executionData); writeErr == nil {
				if !alreadyPrinted {
					writeSanitizedActionError(writer.FromContext(ctx), wrappedErr, ciDialect, redactStr)
				}
				return exitcode.WithCode(wrappedErr, exitcode.ActionFailed)
			}
		} else if solRedactHelper.shouldRenderActionFailureOutput() {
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

	var executionData map[string]any
	if o.ShowExecution {
		executionData = resolverExecutionData
	}

	// Partial success: some continueOnError actions failed but the run did not
	// fail hard. When --detailed-exit-code is set, emit the full output envelope
	// then return the distinct PartialSuccess code via exitWithCode so the
	// stderr diagnostic is printed (Cobra silences the returned error at the
	// root); otherwise fall through to the normal exit-0 success path
	// (non-breaking default).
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

// exitWithCode logs an error and returns it wrapped with the exit code.
func (o *ActionOptions) exitWithCode(ctx context.Context, err error, code int) error {
	w := writer.FromContext(ctx)
	if w != nil {
		w.WriteError(err)
	}
	return exitcode.WithCode(err, code)
}

// failNoDefaultActions reports the workflow's available actions on stderr and
// returns InvalidInput when bare 'run action' is invoked on a workflow whose
// regular actions are all marked explicit: true.
func (o *ActionOptions) failNoDefaultActions(ctx context.Context, sol *solution.Solution, src source.Classification) error {
	var actions []inspect.ActionUsage
	invPrefix := settings.InvocationPrefix(o.BinaryName, settings.CommandPrefixFromContext(ctx))
	opts := o.usageCommandOptions(src)
	if usage, err := inspect.BuildUsage(ctx, sol, src.Ref, invPrefix, opts...); err == nil {
		actions = usage.Actions
	}
	if len(actions) == 0 {
		fallbackOpts := append(append([]inspect.RunCommandOption(nil), opts...), inspect.WithIncludeInternal(true))
		if usage, err := inspect.BuildUsage(ctx, sol, src.Ref, invPrefix, fallbackOpts...); err == nil {
			actions = usage.Actions
		}
	}

	actionNames := make([]string, 0, len(actions))
	for _, a := range actions {
		actionNames = append(actionNames, a.Name)
	}

	if o.Output != "quiet" {
		if w := writer.FromContext(ctx); w != nil && len(actions) > 0 {
			w.PlainStderr("Available actions:")
			for _, line := range inspect.FormatAvailableActions(actions) {
				w.PlainStderr(line)
			}
		}
	}

	err := fmt.Errorf("no default actions; specify one of: %s", strings.Join(actionNames, ", "))
	return o.failStructured(ctx, nil, err, exitcode.InvalidInput)
}

// actionAppName returns the effective CLI command title for kvx rendering.
func (o *ActionOptions) actionAppName() string {
	if o.AppName != "" {
		return o.AppName
	}
	binName := o.BinaryName
	if binName == "" {
		if o.CliParams != nil && o.CliParams.BinaryName != "" {
			binName = o.CliParams.BinaryName
		} else {
			binName = settings.CliBinaryName
		}
	}
	return binName + " run action"
}

// failStructured delegates to SolutionOptions.failStructured so setup and
// resolver-phase failures emit a parseable {status, diagnostics, resolvers}
// document in json/yaml instead of an empty stdout. resolverOut is an
// already-redacted resolver output map embedded under "resolvers".
func (o *ActionOptions) failStructured(ctx context.Context, resolverOut map[string]any, err error, code int) error {
	s := &SolutionOptions{
		BinaryName:            o.BinaryName,
		sharedResolverOptions: o.sharedResolverOptions,
		Verbose:               o.Verbose,
		ShowExecution:         o.ShowExecution,
	}
	return s.failStructured(ctx, resolverOut, err, code)
}

// executeDryRun delegates to SolutionOptions.executeDryRun which runs
// resolvers (side-effect-free) and produces a structured WhatIf report.
func (o *ActionOptions) executeDryRun(resolverCtx, actionCtx context.Context, sol *solution.Solution, reg providerLookup, params map[string]any, workflow *action.Workflow, resolvers []*resolver.Resolver, stateData *state.Data, cwd string, stateSeed map[string]*resolver.ExecutionResult) error {
	s := &SolutionOptions{
		BinaryName:            o.BinaryName,
		sharedResolverOptions: o.sharedResolverOptions,
		Verbose:               o.Verbose,
		ShowExecution:         o.ShowExecution,
	}
	s.AppName = o.actionAppName()
	return s.executeDryRun(resolverCtx, actionCtx, sol, reg, params, workflow, resolvers, stateData, cwd, stateSeed)
}

// resolveOutputDir validates and creates the output directory.
func (o *ActionOptions) resolveOutputDir(ctx context.Context, dryRun bool) (string, error) {
	// Delegate to SolutionOptions which owns the canonical implementation.
	s := &SolutionOptions{sharedResolverOptions: o.sharedResolverOptions}
	return s.resolveOutputDir(ctx, dryRun)
}

// writeActionOutput writes the action execution results using the shared implementation.
func (o *ActionOptions) writeActionOutput(ctx context.Context, result *action.ExecutionResult, executionData map[string]any) error {
	actionNames := o.Names
	if o.hasSelectedNames {
		actionNames = o.selectedNames
	}
	s := &SolutionOptions{
		BinaryName:              o.BinaryName,
		sharedResolverOptions:   o.sharedResolverOptions,
		ActionNames:             actionNames,
		DynamicArgs:             o.DynamicArgs,
		Verbose:                 o.Verbose,
		ShowExecution:           o.ShowExecution,
		validationWarn:          o.validationWarn,
		validationWarnResolvers: o.validationWarnResolvers,
		progressPrintedFailure:  o.progressPrintedFailure,
		hasProgressCallback:     o.hasProgressCallback,
		ciDialect:               o.ciDialect,
	}
	s.AppName = o.actionAppName()
	return s.writeActionOutput(ctx, result, executionData)
}

// getActionIOStreams returns an IOStreams for the action executor.
// Delegates to SolutionOptions.getActionIOStreams to apply the same
// output-format gating (structured formats suppress streaming).
func (o *ActionOptions) getActionIOStreams() *provider.IOStreams {
	s := &SolutionOptions{sharedResolverOptions: o.sharedResolverOptions}
	return s.getActionIOStreams()
}
