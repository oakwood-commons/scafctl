// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package render

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/go-logr/logr"
	"github.com/oakwood-commons/scafctl/pkg/action"
	cmdflags "github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/flags"
	"github.com/oakwood-commons/scafctl/pkg/graphview"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/oakwood-commons/scafctl/pkg/runmode"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/effective"
	"github.com/oakwood-commons/scafctl/pkg/solution/execute"
	"github.com/oakwood-commons/scafctl/pkg/solution/load"
	"github.com/oakwood-commons/scafctl/pkg/solution/prepare"
	solrender "github.com/oakwood-commons/scafctl/pkg/solution/render"
	"github.com/oakwood-commons/scafctl/pkg/solution/soltesting"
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

// graphRenderer defines the interface for types that can render as ASCII, DOT, and Mermaid.
type graphRenderer interface {
	RenderASCII(w io.Writer) error
	RenderDOT(w io.Writer) error
	RenderMermaid(w io.Writer) error
}

// ValidOutputTypes defines the supported output formats
var ValidOutputTypes = []string{"json", "yaml", "graph", "test"}

// SolutionOptions holds configuration for the render solution command
type SolutionOptions struct {
	IOStreams       *terminal.IOStreams
	CliParams       *settings.Run
	Output          string
	OutputFile      string
	File            string
	ResolverParams  []string
	ResolverTimeout time.Duration
	PhaseTimeout    time.Duration
	Compact         bool
	NoTimestamp     bool
	NoCache         bool

	// Catalog is the --catalog flag value: the catalog to resolve a solution
	// name from.
	Catalog string

	// NoState disables state loading. render is read-only (it never saves), so
	// this only skips reading persisted state; resolvers that read the state
	// provider fall back to their defaults.
	NoState bool

	// LockMode is the raw --lock-mode flag value controlling how plugin
	// versions are resolved against the lock file (strict, constrained,
	// bestEffort). Empty leaves the source-based default applied by prepare,
	// matching `run`.
	LockMode string

	// Mode flags (mutually exclusive)
	ActionGraph  bool   // --action-graph: Show action dependency graph
	GraphFormat  string // --graph-format: Graph format (ascii, graph, dot, mermaid, json)
	Interactive  bool   // -i/--interactive: Launch interactive TUI graph viewer
	Snapshot     bool   // --snapshot: Save execution snapshot
	SnapshotFile string // --snapshot-file: Snapshot output file
	Redact       bool   // --redact: Redact sensitive values in snapshot

	// Effective mode flags
	Effective bool   // --effective: Emit the effective (post-compose) solution document
	Section   string // --section: Scope the effective output (all, workflow, resolvers)

	// TestName is the desired test name when using -o test output format.
	// When empty, a name is derived from the command and resolver parameters.
	TestName string

	// Track which flags were explicitly set by user
	flagsChanged  map[string]bool
	lastDiscovery *load.Discovery

	// For dependency injection in tests
	loader   load.Loader
	registry *provider.Registry
	writer   *writer.Writer
}

// CommandSolution creates the 'render solution' subcommand
func CommandSolution(cliParams *settings.Run, ioStreams *terminal.IOStreams, path string) *cobra.Command {
	options := &SolutionOptions{}

	binName := settings.CliBinaryName
	if cliParams != nil && cliParams.BinaryName != "" {
		binName = cliParams.BinaryName
	}

	cCmd := &cobra.Command{
		Use:     "solution [name[@version]]",
		Aliases: []string{"sol", "s", "solutions"},
		Short:   "Render a solution's action graph or snapshot",
		Long: strings.ReplaceAll(`Render a solution as an executor-ready action graph or snapshot.

NOTE: Resolver dependency graph visualization has moved to 'scafctl run resolver --graph'.

DEFAULT MODE (action graph):
  Resolves all defined resolvers, then builds the action graph with materialized
  inputs where possible. Expressions referencing __actions are preserved as
  deferred expressions for runtime evaluation.

ACTION GRAPH MODE (--action-graph):
  Visualizes the action dependency graph showing execution phases, parallel actions,
  finally blocks, and dependencies. Useful for understanding action execution order.
  Default/ascii format renders a phased terminal DAG via kvx (combine with -i for
  interactive node browsing). Use --graph-format to emit dot, mermaid, or json for
  external diagram pipelines.

SNAPSHOT MODE (--snapshot):
  Executes resolvers and saves the execution state to a snapshot file for
  debugging, testing, comparison, and audit trails.

OUTPUT FORMATS:
  json    JSON output (default) - uses pretty-print unless --compact is set
  yaml    YAML output - human-readable format
  graph   Phased terminal DAG diagram via kvx (combine with -i for interactive TUI)

Examples:
  # Render action graph to stdout (JSON)
  scafctl render solution -f ./solution.yaml

  # Render action graph as YAML
  scafctl render solution -f ./solution.yaml -o yaml

  # Show action dependency graph (ASCII)
  scafctl render solution -f ./solution.yaml --action-graph

  # Generate action graph as DOT
  scafctl render solution -f ./solution.yaml --action-graph --graph-format=dot | dot -Tpng > actions.png

  # Save execution snapshot
  scafctl render solution -f ./solution.yaml --snapshot --snapshot-file=snapshot.json

  # Save snapshot with sensitive data redacted
  scafctl render solution -f ./solution.yaml --snapshot --snapshot-file=snapshot.json --redact

  # Emit the effective (post-compose) solution document as YAML
  scafctl render solution -f ./solution.yaml --effective -o yaml

  # Emit only the effective workflow actions (for fidelity diffing)
  scafctl render solution -f ./solution.yaml --effective --section workflow -o yaml > golden.yaml

  # Render solution from catalog by name
  scafctl render solution my-app

  # Render with parameters
  scafctl render solution -f ./solution.yaml -r env=prod`, settings.CliBinaryName, binName),
		Args:         cobra.MaximumNArgs(1),
		PreRun:       newSolutionPreRun(options),
		RunE:         newSolutionRunE(options, cliParams, ioStreams, path, "render solution"),
		SilenceUsage: true,
	}

	registerSolutionFlags(cCmd, options)

	return cCmd
}

func newSolutionPreRun(options *SolutionOptions) func(*cobra.Command, []string) {
	return func(cCmd *cobra.Command, _ []string) {
		options.flagsChanged = make(map[string]bool)
		cCmd.Flags().Visit(func(f *pflag.Flag) {
			options.flagsChanged[f.Name] = true
		})
	}
}

func newSolutionRunE(options *SolutionOptions, cliParams *settings.Run, ioStreams *terminal.IOStreams, _, cmdSubpath string) func(*cobra.Command, []string) error {
	return func(cCmd *cobra.Command, args []string) error {
		ctx := settings.IntoContext(cCmd.Context(), cliParams)

		lgr := logger.FromContext(cCmd.Context())
		if lgr != nil {
			ctx = logger.WithLogger(ctx, lgr)
		}

		if appCfg := config.FromContext(cCmd.Context()); appCfg != nil {
			ctx = config.WithConfig(ctx, appCfg)
		}

		if writer.FromContext(ctx) == nil && ioStreams != nil {
			ctx = writer.WithWriter(ctx, writer.New(ioStreams, cliParams))
		}

		runOpts := *options
		opts := &runOpts
		opts.IOStreams = ioStreams
		opts.CliParams = cliParams
		opts.writer = writer.FromContext(ctx)

		bin := settings.CliBinaryName
		if cliParams != nil && cliParams.BinaryName != "" {
			bin = cliParams.BinaryName
		}
		cmdUsage := bin + " " + cmdSubpath
		if _, err := source.ValidateFileFlagPositional(opts.File, cmdUsage); err != nil {
			writeSolutionErr(opts, err)
			return exitcode.WithCode(err, exitcode.InvalidInput)
		}

		if len(args) > 0 {
			if _, err := source.ValidatePositionalRef(args[0], opts.File, cmdUsage); err != nil {
				writeSolutionErr(opts, err)
				return exitcode.WithCode(err, exitcode.InvalidInput)
			}
			opts.File = args[0]
		}

		modeCount := 0
		if opts.ActionGraph {
			modeCount++
		}
		if opts.Snapshot {
			modeCount++
		}
		if opts.Effective {
			modeCount++
		}
		if modeCount > 1 {
			err := fmt.Errorf("--action-graph, --snapshot, and --effective are mutually exclusive")
			writeSolutionErr(opts, err)
			return exitcode.WithCode(err, exitcode.InvalidInput)
		}

		if opts.flagsChanged["section"] && !opts.Effective {
			err := fmt.Errorf("--section is only applicable with --effective")
			writeSolutionErr(opts, err)
			return exitcode.WithCode(err, exitcode.InvalidInput)
		}

		if opts.Snapshot && opts.SnapshotFile == "" {
			err := fmt.Errorf("--snapshot-file is required when using --snapshot")
			writeSolutionErr(opts, err)
			return exitcode.WithCode(err, exitcode.InvalidInput)
		}

		if opts.ActionGraph && opts.flagsChanged["output"] {
			err := fmt.Errorf("--output is not applicable with --action-graph; use --graph-format to control the output format")
			writeSolutionErr(opts, err)
			return exitcode.WithCode(err, exitcode.InvalidInput)
		}
		if opts.ActionGraph && opts.flagsChanged["output-file"] {
			err := fmt.Errorf("--output-file is not applicable with --action-graph; graph output is written directly to stdout")
			writeSolutionErr(opts, err)
			return exitcode.WithCode(err, exitcode.InvalidInput)
		}
		if opts.ActionGraph {
			switch strings.ToLower(strings.TrimSpace(opts.GraphFormat)) {
			case "", "ascii", "graph", "dot", "mermaid", "json":
			default:
				err := fmt.Errorf("unsupported graph format: %s (supported: ascii, graph, dot, mermaid, json)", opts.GraphFormat)
				writeSolutionErr(opts, err)
				return exitcode.WithCode(err, exitcode.ValidationFailed)
			}
		}
		if opts.Output != "" && !opts.ActionGraph {
			err := output.ValidateOutputType(opts.Output, ValidOutputTypes)
			if err != nil {
				writeSolutionErr(opts, err)
				return exitcode.WithCode(err, exitcode.InvalidInput)
			}
		}
		if !opts.ActionGraph && opts.OutputFile != "" && (strings.EqualFold(opts.Output, "graph") || opts.Interactive) {
			err := fmt.Errorf("--output-file is not applicable with -o graph or --interactive")
			writeSolutionErr(opts, err)
			return exitcode.WithCode(err, exitcode.InvalidInput)
		}

		if opts.Interactive {
			if opts.Snapshot || opts.Effective {
				err := fmt.Errorf("--interactive is not applicable with --snapshot or --effective")
				writeSolutionErr(opts, err)
				return exitcode.WithCode(err, exitcode.InvalidInput)
			}
			if opts.ActionGraph {
				gf := strings.ToLower(strings.TrimSpace(opts.GraphFormat))
				if gf != "" && gf != "ascii" && gf != "graph" {
					err := fmt.Errorf("--interactive is not supported with --graph-format=%s; use ascii or graph format", opts.GraphFormat)
					writeSolutionErr(opts, err)
					return exitcode.WithCode(err, exitcode.InvalidInput)
				}
			} else if opts.flagsChanged["output"] && !strings.EqualFold(opts.Output, "graph") {
				err := fmt.Errorf("--interactive requires --action-graph or -o graph")
				writeSolutionErr(opts, err)
				return exitcode.WithCode(err, exitcode.InvalidInput)
			}
			if ioStreams == nil || ioStreams.Out == nil || !kvx.IsTerminal(ioStreams.Out) {
				err := fmt.Errorf("%w; use -o json or -o yaml for piped output", kvx.ErrNonInteractive)
				writeSolutionErr(opts, err)
				return exitcode.WithCode(err, exitcode.InvalidInput)
			}
		}

		if opts.Effective {
			if strings.EqualFold(opts.Output, "test") || strings.EqualFold(opts.Output, "graph") {
				err := fmt.Errorf("--output %s is not applicable with --effective; use json or yaml", opts.Output)
				writeSolutionErr(opts, err)
				return exitcode.WithCode(err, exitcode.InvalidInput)
			}
			if err := output.ValidateOutputType(opts.Section, effective.ValidSections); err != nil {
				err = fmt.Errorf("invalid --section: %w", err)
				writeSolutionErr(opts, err)
				return exitcode.WithCode(err, exitcode.InvalidInput)
			}
		}

		return opts.Run(ctx)
	}
}

func registerSolutionFlags(cCmd *cobra.Command, options *SolutionOptions) {
	// File and output flags
	cCmd.Flags().StringVarP(&options.File, "file", "f", "", "Solution file path (auto-discovered if not provided, use '-' for stdin)")
	cCmd.Flags().StringArrayVarP(&options.ResolverParams, "resolver", "r", nil, "Resolver parameters (key=value, key=@- for raw stdin, @file.yaml, or @- for stdin)")
	cCmd.Flags().StringVarP(&options.Output, "output", "o", "json", fmt.Sprintf("Output format: %s", strings.Join(ValidOutputTypes, ", ")))
	cCmd.Flags().StringVar(&options.OutputFile, "output-file", "", "Write output to file instead of stdout")
	cCmd.Flags().BoolVar(&options.Compact, "compact", false, "Compact output (JSON only, no pretty-printing)")
	cCmd.Flags().BoolVar(&options.NoTimestamp, "no-timestamp", false, "Omit generation timestamp from output")
	cCmd.Flags().DurationVar(&options.ResolverTimeout, "resolver-timeout", settings.DefaultResolverTimeout, "Timeout per resolver")
	cCmd.Flags().DurationVar(&options.PhaseTimeout, "phase-timeout", settings.DefaultPhaseTimeout, "Timeout per phase")
	cCmd.Flags().BoolVar(&options.NoCache, "no-cache", false, "Bypass the artifact cache and fetch directly from the catalog")
	cmdflags.AddCatalogFlag(cCmd, &options.Catalog)
	cCmd.Flags().BoolVar(&options.NoState, "no-state", false, "Skip loading persisted state (for CI/offline runs)")
	cCmd.Flags().StringVar(&options.LockMode, "lock-mode", "", "Plugin version lock mode: strict, constrained, bestEffort (defaults to the same source-based mode as 'run')")

	// Graph mode flags
	cCmd.Flags().BoolVar(&options.ActionGraph, "action-graph", false, "Show action dependency graph (kvx DAG, DOT, Mermaid, JSON)")
	cCmd.Flags().StringVar(&options.GraphFormat, "graph-format", "ascii", "Graph output format: ascii, graph, dot, mermaid, json")
	cCmd.Flags().BoolVarP(&options.Interactive, "interactive", "i", false, "Launch interactive TUI graph viewer (requires terminal)")

	// Snapshot mode flags
	cCmd.Flags().BoolVar(&options.Snapshot, "snapshot", false, "Save execution snapshot instead of rendering")
	cCmd.Flags().StringVar(&options.SnapshotFile, "snapshot-file", "", "Snapshot output file (required with --snapshot)")
	cCmd.Flags().BoolVar(&options.Redact, "redact", false, "Redact sensitive values in snapshot")

	// Effective mode flags
	cCmd.Flags().BoolVar(&options.Effective, "effective", false, "Emit the effective (post-compose) solution document without executing resolvers")
	cCmd.Flags().StringVar(&options.Section, "section", string(effective.SectionAll), fmt.Sprintf("Scope the effective output: %s (only with --effective)", strings.Join(effective.ValidSections, ", ")))

	// Test generation flag
	cCmd.Flags().StringVar(&options.TestName, "test-name", "", "Test name for -o test output (derived from command and args when not set)")
}

// getEffectiveResolverConfig returns resolver config values, using app config
// as defaults when CLI flags weren't explicitly set.
func (o *SolutionOptions) getEffectiveResolverConfig(ctx context.Context) solrender.ResolverConfig {
	return solrender.GetEffectiveResolverConfig(ctx, o.ResolverTimeout, o.PhaseTimeout, o.flagsChanged)
}

// Run executes the render solution command
func (o *SolutionOptions) Run(ctx context.Context) error {
	runOpts := *o
	o = &runOpts
	if w := writer.FromContext(ctx); w != nil {
		o.writer = w
	}
	lgr := logger.FromContext(ctx)

	// Render never touches keyrings or mints live tokens; resolver-side scrt:/tkn:
	// references emit symbolic placeholder strings.
	ctx = spec.WithCredentialResolver(ctx, spec.PlaceholderCredentialResolver())

	// Detect @- / -f - conflict early: stdin can only be consumed once.
	if o.File == "-" && flags.ContainsStdinRef(o.ResolverParams) {
		return o.exitWithCode(
			fmt.Errorf("cannot use both -f - and @-: stdin can only be read once"),
			exitcode.InvalidInput,
		)
	}

	// Validate --lock-mode early so an invalid value fails with InvalidInput
	// before any solution loading. Empty is valid (source-based default).
	if o.LockMode != "" {
		if _, err := prepare.ParseLockMode(o.LockMode); err != nil {
			return o.exitWithCode(err, exitcode.InvalidInput)
		}
	}

	// Validate --output-file incompatibility early for direct Run() callers too.
	if !o.ActionGraph && o.OutputFile != "" && (strings.EqualFold(o.Output, "graph") || o.Interactive) {
		return o.exitWithCode(
			fmt.Errorf("--output-file is not applicable with -o graph or --interactive"),
			exitcode.InvalidInput,
		)
	}

	// Route to appropriate mode
	if o.ActionGraph {
		return o.runActionGraphVisualization(ctx, *lgr)
	}
	if o.Snapshot {
		return o.runSnapshot(ctx, *lgr)
	}
	if o.Effective {
		return o.runEffective(ctx, *lgr)
	}
	return o.runActionGraph(ctx, *lgr)
}

// runEffective emits the effective (post-compose) solution document.
//
// Unlike the other render modes, this performs NO resolver execution and NO
// provider calls. It loads the solution (compose is applied on load) and emits
// the canonical, deterministic document for golden-file fidelity diffing and
// composition debugging.
func (o *SolutionOptions) runEffective(ctx context.Context, lgr logr.Logger) error {
	lgr.V(1).Info("rendering effective solution",
		"file", o.File,
		"output", o.Output,
		"section", o.Section)

	sol, err := o.loadSolution(ctx)
	if err != nil {
		return o.exitWithCode(err, prepare.ErrorExitCode(err))
	}

	// Effective mode defaults to YAML (the golden-file format), independent of
	// the shared -o default of "json". Only switch to JSON when the user
	// explicitly requested it via -o json.
	format := effective.FormatYAML
	if o.flagsChanged["output"] && o.Output == string(effective.FormatJSON) {
		format = effective.FormatJSON
	}

	rendered, err := effective.Render(sol, effective.Options{
		Section: effective.Section(o.Section),
		Format:  format,
		Compact: o.Compact,
	})
	if err != nil {
		return o.exitWithCode(err, exitcode.RenderFailed)
	}

	return o.writeEffectiveOutput(ctx, rendered)
}

// runActionGraph renders the action graph (default mode)
func (o *SolutionOptions) runActionGraph(ctx context.Context, lgr logr.Logger) error {
	lgr.V(1).Info("rendering action graph",
		"file", o.File,
		"output", o.Output,
		"outputFile", o.OutputFile,
		"compact", o.Compact)

	// Build the execution registry the same way `run` does so render previews
	// run faithfully (lock-file honoring, official/third-party plugins resolved).
	ctx, sol, reg, cleanup, err := o.prepareForExecution(ctx)
	if err != nil {
		return o.exitWithCode(err, prepare.ErrorExitCode(err))
	}
	defer cleanup()

	lgr.V(1).Info("loaded solution",
		"name", sol.Metadata.Name,
		"version", sol.Metadata.Version,
		"hasWorkflow", sol.Spec.HasWorkflow())

	// Check if there's a workflow
	if !sol.Spec.HasWorkflow() {
		return o.exitWithCode(fmt.Errorf("solution does not define a workflow"), exitcode.InvalidInput)
	}

	// Validate the workflow
	if err := action.ValidateWorkflow(sol.Spec.Workflow, reg); err != nil {
		return o.exitWithCode(fmt.Errorf("workflow validation failed: %w", err), exitcode.ValidationFailed)
	}
	if execute.ActionExecutionConfigFromContext(ctx).OutputDir == "" {
		if err := execute.ValidateDefaultOutputDir(sol, sol.Spec.Workflow); err != nil {
			return o.exitWithCode(fmt.Errorf("workflow validation failed: %w", err), exitcode.ValidationFailed)
		}
	}

	// Ensure a fresh redaction tracker and placeholder CredentialResolver are
	// active before any state pre-load or resolver execution so render never
	// touches keyrings, mints live tokens, or leaks sensitive resolver values.
	if redact.FromContext(ctx) == nil {
		ctx = redact.WithTracker(ctx, redact.NewTracker())
	}
	ctx = spec.WithCredentialResolver(ctx, spec.PlaceholderCredentialResolver())

	// Resolve resolvers first to get data for action inputs
	resolverData := make(map[string]any)
	var resolverExecCtx *resolver.Context
	if sol.Spec.HasResolvers() {
		lgr.V(1).Info("resolving resolvers for action inputs")

		var stdinReader io.Reader
		if o.IOStreams != nil {
			stdinReader = o.IOStreams.In
		}
		params, err := flags.ParseResolverFlagsWithStdin(o.ResolverParams, stdinReader)
		if err != nil {
			return o.exitWithCode(fmt.Errorf("failed to parse resolver parameters: %w", err), exitcode.ValidationFailed)
		}

		// State lifecycle: load persisted state before resolver execution so
		// the state provider can serve previously saved values (read-only).
		var stateSeed map[string]*resolver.ExecutionResult
		ctx, params, stateSeed, err = o.loadStateIntoContext(ctx, sol, reg, params)
		if err != nil {
			return o.exitWithCode(err, exitcode.GeneralError)
		}

		resolverCfg := o.getEffectiveResolverConfig(ctx)
		resolverData, resolverExecCtx, err = solrender.ExecuteResolversWithContext(ctx, sol, params, reg, resolverCfg, lgr, resolver.WithSeededResults(stateSeed))
		if err != nil {
			return o.exitWithCode(err, exitcode.RenderFailed)
		}
	}

	var outErr error
	ctx, outErr = o.resolveRenderOutputDir(ctx, sol, resolverData, resolverExecCtx)
	if outErr != nil {
		return o.exitWithCode(outErr, exitcode.InvalidInput)
	}

	// Build the action graph and scrub sensitive/credential-backed materialized inputs
	graph, err := action.BuildGraph(ctx, sol.Spec.Workflow, resolverData, &action.BuildGraphOptions{
		Registry:      reg,
		Calls:         sol.Spec.Calls,
		PluginAliases: sol.PluginAliasMap(),
	})
	if err != nil {
		return o.exitWithCode(fmt.Errorf("failed to build action graph: %w", err), exitcode.RenderFailed)
	}
	action.RedactGraphInputs(graph, redact.FromContext(ctx), execute.SensitiveResolverNames(sol, resolverExecCtx))

	if strings.EqualFold(o.Output, "graph") || o.Interactive {
		if o.OutputFile != "" {
			return o.exitWithCode(fmt.Errorf("--output-file is not applicable with -o graph or --interactive"), exitcode.InvalidInput)
		}
		return o.renderActionGraphKvx(ctx, graph)
	}

	// For test generation, render as JSON and then derive assertions.
	renderFormat := o.Output
	if renderFormat == "test" {
		renderFormat = "json"
	}

	// Render the graph
	renderOpts := &action.RenderOptions{
		Format:           renderFormat,
		IncludeTimestamp: !o.NoTimestamp,
		PrettyPrint:      !o.Compact,
	}

	rendered, err := action.Render(graph, renderOpts)
	if err != nil {
		return o.exitWithCode(fmt.Errorf("failed to render graph: %w", err), exitcode.RenderFailed)
	}

	// When -o test: generate a test definition from the command output.
	if o.Output == "test" {
		return o.writeTestOutput(ctx, rendered)
	}

	// Write output
	return o.writeOutput(ctx, rendered)
}

func (o *SolutionOptions) resolveRenderOutputDir(
	ctx context.Context,
	sol *solution.Solution,
	resolverData map[string]any,
	resolverExecCtx *resolver.Context,
) (context.Context, error) {
	if sol == nil || sol.Spec.Workflow == nil || runmode.FromContext(ctx) == runmode.API {
		return ctx, nil
	}
	if outDir, hasOutDir := provider.OutputDirectoryFromContext(ctx); hasOutDir && outDir != "" {
		return ctx, nil
	}
	baseDir := ""
	if invDir, ok := provider.InvokingDirectoryFromContext(ctx); ok && invDir != "" {
		baseDir = invDir
	} else if wd, ok := provider.WorkingDirectoryFromContext(ctx); ok && wd != "" {
		baseDir = wd
	}
	cfgOutDir := execute.ActionExecutionConfigFromContext(ctx).OutputDir
	resolvedOutDir, defErr := execute.ResolveEffectiveOutputDir(
		ctx,
		cfgOutDir,
		sol,
		sol.Spec.Workflow,
		resolverData,
		baseDir,
		true,
		execute.SensitiveResolverNames(sol, resolverExecCtx),
	)
	if defErr != nil {
		return ctx, redact.FromContext(ctx).RedactError(defErr)
	}
	if resolvedOutDir != "" {
		ctx = provider.WithOutputDirectory(ctx, resolvedOutDir)
	}
	return ctx, nil
}

// runActionGraphVisualization renders the action graph visualization (--action-graph mode)
func (o *SolutionOptions) runActionGraphVisualization(ctx context.Context, lgr logr.Logger) error {
	lgr.V(1).Info("rendering action dependency graph",
		"file", o.File,
		"format", o.GraphFormat)

	// Build the execution registry the same way `run` does.
	ctx, sol, reg, cleanup, err := o.prepareForExecution(ctx)
	if err != nil {
		return o.exitWithCode(err, prepare.ErrorExitCode(err))
	}
	defer cleanup()

	if !sol.Spec.HasWorkflow() {
		return o.exitWithCode(fmt.Errorf("solution does not define a workflow"), exitcode.ValidationFailed)
	}

	// Validate the workflow
	if err := action.ValidateWorkflow(sol.Spec.Workflow, reg); err != nil {
		return o.exitWithCode(fmt.Errorf("workflow validation failed: %w", err), exitcode.ValidationFailed)
	}
	if execute.ActionExecutionConfigFromContext(ctx).OutputDir == "" {
		if err := execute.ValidateDefaultOutputDir(sol, sol.Spec.Workflow); err != nil {
			return o.exitWithCode(fmt.Errorf("workflow validation failed: %w", err), exitcode.ValidationFailed)
		}
	}

	if redact.FromContext(ctx) == nil {
		ctx = redact.WithTracker(ctx, redact.NewTracker())
	}
	ctx = spec.WithCredentialResolver(ctx, spec.PlaceholderCredentialResolver())

	// Resolve resolvers first to get data for action inputs (for full graph)
	resolverData := make(map[string]any)
	var resolverExecCtx *resolver.Context
	if sol.Spec.HasResolvers() {
		lgr.V(1).Info("resolving resolvers for action inputs")

		var stdinReader io.Reader
		if o.IOStreams != nil {
			stdinReader = o.IOStreams.In
		}
		params, err := flags.ParseResolverFlagsWithStdin(o.ResolverParams, stdinReader)
		if err != nil {
			return o.exitWithCode(fmt.Errorf("failed to parse resolver parameters: %w", err), exitcode.ValidationFailed)
		}

		// State lifecycle: load persisted state before resolver execution so
		// the state provider can serve previously saved values (read-only).
		var stateSeed map[string]*resolver.ExecutionResult
		ctx, params, stateSeed, err = o.loadStateIntoContext(ctx, sol, reg, params)
		if err != nil {
			return o.exitWithCode(err, exitcode.GeneralError)
		}

		resolverCfg := o.getEffectiveResolverConfig(ctx)
		resolverData, resolverExecCtx, err = solrender.ExecuteResolversWithContext(ctx, sol, params, reg, resolverCfg, lgr, resolver.WithSeededResults(stateSeed))
		if err != nil {
			return o.exitWithCode(err, exitcode.RenderFailed)
		}
	}

	var outErr error
	ctx, outErr = o.resolveRenderOutputDir(ctx, sol, resolverData, resolverExecCtx)
	if outErr != nil {
		return o.exitWithCode(outErr, exitcode.InvalidInput)
	}

	// Build the action graph
	graph, err := action.BuildGraph(ctx, sol.Spec.Workflow, resolverData, &action.BuildGraphOptions{
		Registry:      reg,
		Calls:         sol.Spec.Calls,
		PluginAliases: sol.PluginAliasMap(),
	})
	if err != nil {
		return o.exitWithCode(fmt.Errorf("failed to build action graph: %w", err), exitcode.RenderFailed)
	}
	action.RedactGraphInputs(graph, redact.FromContext(ctx), execute.SensitiveResolverNames(sol, resolverExecCtx))

	lgr.V(1).Info("action graph built successfully",
		"actions", len(graph.Actions),
		"phases", len(graph.ExecutionOrder),
		"finallyPhases", len(graph.FinallyOrder))

	// Build visualization data and render
	format := strings.ToLower(strings.TrimSpace(o.GraphFormat))
	if format == "" || format == "ascii" || format == "graph" {
		return o.renderActionGraphKvx(ctx, graph)
	}
	viz := action.BuildVisualization(graph)
	return o.renderGraph(viz, viz)
}

// renderActionGraphKvx renders the action dependency graph via kvx FormatGraph
// (or interactive x-kvx-graph TUI when Interactive is set).
func (o *SolutionOptions) renderActionGraphKvx(ctx context.Context, graph *action.Graph) error {
	bin := settings.CliBinaryName
	if o.CliParams != nil && o.CliParams.BinaryName != "" {
		bin = o.CliParams.BinaryName
	}
	noColor := o.CliParams != nil && o.CliParams.NoColor
	view := graphview.FromActionGraph(graph)
	kvxOpts := kvx.NewOutputOptions(o.IOStreams)
	kvxOpts.Ctx = ctx
	kvxOpts.Format = kvx.OutputFormatGraph
	kvxOpts.Interactive = o.Interactive
	kvxOpts.NoColor = noColor
	kvxOpts.AppName = bin + " render solution"
	kvxOpts.DisplaySchemaJSON = graphview.SchemaJSON()
	if err := kvxOpts.Write(view); err != nil {
		code := exitcode.RenderFailed
		if o.Interactive && (o.IOStreams == nil || !kvx.IsTerminal(o.IOStreams.Out)) {
			code = exitcode.InvalidInput
		}
		return o.exitWithCode(fmt.Errorf("failed to render action graph: %w", err), code)
	}
	return nil
}

// runSnapshot saves execution snapshot (--snapshot mode)
func (o *SolutionOptions) runSnapshot(ctx context.Context, lgr logr.Logger) error {
	lgr.V(1).Info("saving execution snapshot",
		"file", o.File,
		"snapshotFile", o.SnapshotFile,
		"redact", o.Redact)

	// Build the execution registry the same way `run` does.
	ctx, sol, reg, cleanup, err := o.prepareForExecution(ctx)
	if err != nil {
		return o.exitWithCode(err, prepare.ErrorExitCode(err))
	}
	defer cleanup()

	if !sol.Spec.HasResolvers() {
		return o.exitWithCode(fmt.Errorf("solution does not define any resolvers"), exitcode.ValidationFailed)
	}

	// Parse resolver parameters
	var stdinReader io.Reader
	if o.IOStreams != nil {
		stdinReader = o.IOStreams.In
	}
	params, err := flags.ParseResolverFlagsWithStdin(o.ResolverParams, stdinReader)
	if err != nil {
		return o.exitWithCode(fmt.Errorf("failed to parse resolver parameters: %w", err), exitcode.ValidationFailed)
	}

	// State lifecycle: load persisted state before resolver execution so
	// the state provider can serve previously saved values (read-only).
	var stateSeed map[string]*resolver.ExecutionResult
	ctx, params, stateSeed, err = o.loadStateIntoContext(ctx, sol, reg, params)
	if err != nil {
		return o.exitWithCode(err, exitcode.GeneralError)
	}

	resolvers := sol.Spec.ResolversToSlice()
	lgr.V(1).Info("executing resolvers for snapshot",
		"count", len(resolvers),
		"parameters", len(params))

	// Execute resolvers
	resolverCfg := o.getEffectiveResolverConfig(ctx)
	var extraOpts []resolver.ExecutorOption
	if sol.Spec.HasCalls() {
		extraOpts = append(extraOpts, resolver.WithCalls(sol.Spec.Calls))
	}
	if binder, binderErr := sol.TemplateFuncBinder(); binderErr != nil {
		return fmt.Errorf("compiling spec.functions: %w", binderErr)
	} else if binder != nil {
		extraOpts = append(extraOpts, resolver.WithTemplateFuncBinder(binder))
	}
	if len(stateSeed) > 0 {
		extraOpts = append(extraOpts, resolver.WithSeededResults(stateSeed))
	}
	executor := solrender.NewResolverExecutor(reg, resolverCfg, extraOpts...)

	start := time.Now()
	execCtx, err := executor.Execute(ctx, resolvers, params)
	duration := time.Since(start)

	status := resolver.ExecutionStatusSuccess
	if err != nil {
		lgr.V(1).Info("resolver execution completed with errors", "error", err)
		status = resolver.ExecutionStatusFailed
		// Continue to capture snapshot even with errors
	}

	// Capture snapshot
	lgr.V(1).Info("capturing snapshot")
	versionStr := ""
	if sol.Metadata.Version != nil {
		versionStr = sol.Metadata.Version.String()
	}
	snapshot, err := resolver.CaptureSnapshot(
		execCtx,
		sol.Metadata.Name,
		versionStr,
		settings.VersionInformation.BuildVersion,
		params,
		duration,
		status,
	)
	if err != nil {
		return o.exitWithCode(fmt.Errorf("failed to capture snapshot: %w", err), exitcode.RenderFailed)
	}

	// Redact sensitive values if requested
	if o.Redact {
		lgr.V(1).Info("redacting sensitive values")
		sensitiveMap := make(map[string]bool)
		for name, r := range sol.Spec.Resolvers {
			if r.Sensitive {
				sensitiveMap[name] = true
			}
		}
		for name, sr := range snapshot.Resolvers {
			if sensitiveMap[name] {
				sr.Value = "<redacted>"
				sr.Sensitive = true
			}
		}
	}

	// Save snapshot
	lgr.V(1).Info("saving snapshot", "output", o.SnapshotFile)
	if err := resolver.SaveSnapshot(snapshot, o.SnapshotFile); err != nil {
		return o.exitWithCode(fmt.Errorf("failed to save snapshot: %w", err), exitcode.RenderFailed)
	}

	if w := writer.FromContext(ctx); w != nil {
		w.Successf("Snapshot saved to %s", o.SnapshotFile)
		w.Plainlnf("  Solution: %s (v%s)", snapshot.Metadata.Solution, snapshot.Metadata.Version)
		w.Plainlnf("  Resolvers: %d", len(snapshot.Resolvers))
		w.Plainlnf("  Duration: %s", snapshot.Metadata.TotalDuration)
		w.Plainlnf("  Status: %s", snapshot.Metadata.Status)
	}

	return nil
}

// selectSource picks the solution source (-f or positional ref, else a
// discovered file), scoped by --catalog, and the loader to load it with. A
// discovered path is recorded in o.File so -o test places testdata/ next to
// it. An injected test loader receives the classified -f value as-is.
func (o *SolutionOptions) selectSource(ctx context.Context) (load.Loader, source.Classification, error) {
	o.lastDiscovery = nil
	if o.loader != nil {
		c, err := source.Classify(o.File, source.WithCatalog(o.Catalog))
		return o.loader, c, err
	}

	routerOpts := load.CLIRouterOptions(o.stdin(), o.NoCache, settings.DiscoveryModeResolver)
	if o.File == "" && !load.HasExplicitWorkingDirectory(ctx) {
		routerOpts = append(routerOpts, load.WithDiscoverOptions(load.WithWalkParents(true)))
	}
	router := load.NewRouterFromContext(ctx, *logger.FromContext(ctx), routerOpts...)

	sel, err := router.Select(ctx, o.File, nil, load.ArgsAreNames, source.WithCatalog(o.Catalog))
	if err != nil {
		return nil, source.Classification{}, err
	}
	if len(sel.Discovered) > 0 {
		d := sel.Discovered[0]
		o.lastDiscovery = &d
	}
	// Low risk never fails: the first match wins.
	if path, _ := sel.DiscoveredPath(load.DiscoveryRiskLow); path != "" {
		o.File = path
	}
	return router.SelectionLoader(sel), sel.Source, nil
}

// stdin returns the command's stdin reader, or nil when there is none.
func (o *SolutionOptions) stdin() io.Reader {
	if o.IOStreams == nil || o.IOStreams.In == nil {
		return nil
	}
	return o.IOStreams.In
}

// loadSolution loads the solution from file, stdin, catalog, or
// auto-discovery without preparing it for execution.
func (o *SolutionOptions) loadSolution(ctx context.Context) (*solution.Solution, error) {
	loader, c, err := o.selectSource(ctx)
	if err != nil {
		return nil, err
	}
	load.ReportSource(ctx, c)

	ms, err := loader.Load(ctx, c)
	if err != nil {
		return nil, err
	}
	load.ReportDiscovery(ctx, ms)
	load.ReportDiscoveryNotice(ctx, ms.Discovery)

	sol := ms.Solution
	if w := writer.FromContext(ctx); w != nil && w.VerboseEnabled() {
		w.Verbosef("Solution loaded: %s (version=%s)", sol.Metadata.Name, sol.Metadata.Version)
	}
	return sol, nil
}

// executionRegistry is the consumer-side view of the provider registry that
// the render command needs: provider lookup (Get/DescriptorLookup) plus
// existence checks (Has) for workflow validation. The registry returned by
// prepare.SolutionFromLoader satisfies it structurally, so no adapter is required.
type executionRegistry interface {
	Get(name string) (provider.Provider, bool)
	Has(name string) bool
	DescriptorLookup() provider.DescriptorLookup
}

// prepareForExecution builds the same lock-file-honoring execution registry
// that `run` builds (via prepare.SolutionFromLoader), so the executing render
// modes are a faithful preview of `run`. Callers MUST defer the returned
// cleanup func; the returned context carries per-execution provider settings
// and must be used for subsequent resolver/action execution.
//
// Output/snapshot paths are absolutized first because preparation may chdir
// into an extracted bundle.
func (o *SolutionOptions) prepareForExecution(ctx context.Context) (context.Context, *solution.Solution, executionRegistry, func(), error) {
	noop := func() {}

	// Capture the caller's invoking working directory before bundle extraction
	// may change it so configured/default output directories resolve cleanly,
	// preserving any invoking directory already attached by the caller.
	existingInvDir, hasInvDir := provider.InvokingDirectoryFromContext(ctx)
	var (
		originalCwd string
		wdErr       error
	)
	if !hasInvDir || existingInvDir == "" {
		originalCwd, wdErr = provider.GetWorkingDirectory(ctx)
	}

	// Preparation may chdir into an extracted bundle directory (restored by
	// Cleanup). Absolutize output/snapshot paths now so writes land at the
	// caller's CWD, not inside the temporary bundle dir.
	if err := o.absolutizeOutputPaths(); err != nil {
		return ctx, nil, nil, noop, err
	}

	callerCtx := ctx
	loader, c, err := o.selectSource(ctx)
	if err != nil {
		return ctx, nil, nil, noop, err
	}
	disc := o.lastDiscovery
	if disc != nil && disc.ProjectRoot != "" {
		ctx = provider.WithWorkingDirectory(ctx, disc.ProjectRoot)
		originalCwd = disc.ProjectRoot
	}
	effectiveCwd, effectiveWdErr := provider.GetWorkingDirectory(ctx)

	w := prepare.NewCLIWiring(o.CliParams)
	w.Registry = o.registry
	w.LockMode = o.LockMode
	opts, err := prepare.OptionsFromContext(ctx, w)
	if err != nil {
		return ctx, nil, nil, noop, err
	}

	result, err := prepare.SolutionFromLoader(ctx, loader, c, opts...)
	if err != nil {
		return ctx, nil, nil, noop, err
	}
	load.ReportDiscoveryNotice(callerCtx, disc)

	ctx = result.ProviderCtx(ctx)
	if result.BundleDir != "" {
		ctx = provider.WithWorkingDirectory(ctx, "")
		if result.SolutionDir != "" {
			ctx = provider.WithSolutionDirectory(ctx, result.SolutionDir)
		}
	} else {
		if effectiveWdErr == nil && effectiveCwd != "" {
			if existingWd, ok := provider.WorkingDirectoryFromContext(ctx); !ok || existingWd == "" {
				ctx = provider.WithWorkingDirectory(ctx, effectiveCwd)
			}
		}
		if result.SolutionDir != "" {
			if _, ok := provider.SolutionDirectoryFromContext(ctx); !ok {
				ctx = provider.WithSolutionDirectory(ctx, result.SolutionDir)
			}
		}
	}
	if (!hasInvDir || existingInvDir == "") && wdErr == nil && originalCwd != "" {
		ctx = provider.WithInvokingDirectory(ctx, originalCwd)
	}
	return ctx, result.Solution, result.Registry, result.Cleanup, nil
}

// absolutizeOutputPaths resolves relative --output-file and --snapshot-file
// paths against the current working directory before preparation may
// change it.
func (o *SolutionOptions) absolutizeOutputPaths() error {
	if o.OutputFile != "" {
		abs, err := filepath.Abs(o.OutputFile)
		if err != nil {
			return fmt.Errorf("resolving --output-file path: %w", err)
		}
		o.OutputFile = abs
	}
	if o.SnapshotFile != "" {
		abs, err := filepath.Abs(o.SnapshotFile)
		if err != nil {
			return fmt.Errorf("resolving --snapshot-file path: %w", err)
		}
		o.SnapshotFile = abs
	}
	return nil
}

// writeOutput writes the rendered output to stdout or file
func (o *SolutionOptions) writeOutput(ctx context.Context, data []byte) error {
	if o.OutputFile != "" {
		return o.writeToFile(data)
	}

	writer.FromContext(ctx).Dataln(string(data))
	return nil
}

// writeEffectiveOutput writes the effective solution document verbatim.
//
// Unlike writeOutput, it does NOT append a trailing newline and writes to
// --output-file at the exact path given (no extension munging). This keeps
// stdout byte-identical to both the bytes returned by effective.Render and the
// bytes written via --output-file, which is essential for byte-exact
// golden-file fidelity diffing.
func (o *SolutionOptions) writeEffectiveOutput(ctx context.Context, data []byte) error {
	if o.OutputFile != "" {
		return os.WriteFile(o.OutputFile, data, 0o600)
	}

	writer.FromContext(ctx).Data(string(data))
	return nil
}

// writeTestOutput generates a functional test definition from the rendered JSON output
// and writes the test YAML to stdout. A snapshot golden file is written to
// testdata/ next to the solution file.
func (o *SolutionOptions) writeTestOutput(ctx context.Context, rendered []byte) error {
	// Parse the JSON output for assertion derivation.
	var data any
	if err := json.Unmarshal(rendered, &data); err != nil {
		return o.exitWithCode(fmt.Errorf("failed to parse rendered output for test generation: %w", err), exitcode.RenderFailed)
	}

	// Reconstruct the args that the generated test should use (without -f and -o test).
	testArgs := make([]string, 0, len(o.ResolverParams)*2)
	for _, param := range o.ResolverParams {
		testArgs = append(testArgs, "-r", param)
	}

	// Determine testdata/ directory relative to the solution file.
	snapshotDir := "testdata"
	if o.File != "" && o.File != "-" {
		snapshotDir = filepath.Join(filepath.Dir(o.File), "testdata")
	}

	result, err := soltesting.Generate(&soltesting.GenerateInput{
		Command:     []string{"render", "solution"},
		Args:        testArgs,
		TestName:    o.TestName,
		SnapshotDir: snapshotDir,
		Data:        data,
		RawJSON:     rendered,
	})
	if err != nil {
		return o.exitWithCode(fmt.Errorf("failed to generate test: %w", err), exitcode.RenderFailed)
	}

	yamlData, err := soltesting.GenerateToYAML(result)
	if err != nil {
		return o.exitWithCode(fmt.Errorf("failed to marshal test YAML: %w", err), exitcode.RenderFailed)
	}

	if w := writer.FromContext(ctx); w != nil {
		w.Data(string(yamlData))
		if result.SnapshotWritten {
			w.WarnStderrf("Snapshot written: %s", result.SnapshotPath)
		}
	}
	return nil
}

// writeToFile writes data to the specified file
func (o *SolutionOptions) writeToFile(data []byte) error {
	// Ensure correct extension
	ext := filepath.Ext(o.OutputFile)
	if ext == "" {
		switch o.Output {
		case "yaml":
			o.OutputFile += ".yaml"
		default:
			o.OutputFile += ".json"
		}
	}

	return os.WriteFile(o.OutputFile, data, 0o600)
}

// exitWithCode returns the error with appropriate exit handling
func (o *SolutionOptions) exitWithCode(err error, code int) error {
	writeSolutionErr(o, err)
	return exitcode.WithCode(err, code)
}

func writeSolutionErr(o *SolutionOptions, err error) {
	if o == nil || err == nil {
		return
	}
	w := o.writer
	if w == nil && o.IOStreams != nil {
		w = writer.New(o.IOStreams, o.CliParams)
	}
	if w == nil {
		return
	}
	if o.CliParams != nil && o.CliParams.ExitOnError {
		w.WriteErrorWithExit(err)
		return
	}
	w.WriteError(err)
}

// loadStateIntoContext loads persisted state into the context for read-only
// access by the state provider during resolver execution. State is never saved
// in render mode. Returns the updated context and merged parameters (saved + CLI)
// so the parameter provider can replay previously saved values.
//
// reg is typed as the consumer-side executionRegistry: state.NewManager needs
// Get and the two-phase pre-load needs DescriptorLookup.
func (o *SolutionOptions) loadStateIntoContext(ctx context.Context, sol *solution.Solution, reg executionRegistry, params map[string]any) (context.Context, map[string]any, map[string]*resolver.ExecutionResult, error) {
	if sol.State == nil {
		return ctx, params, nil, nil
	}

	// --no-state skips reading persisted state entirely. render never saves, so
	// this only affects the load side. Emit a one-line stderr notice (respects
	// --quiet) since the solution actually declares a state block.
	if o.NoState {
		if w := writer.FromContext(ctx); w != nil {
			w.WarnStderrf("--no-state: skipping state load for solution %q", sol.Metadata.Name)
		}
		return ctx, params, nil, nil
	}

	// Set the solution directory (when not already set) on the context the
	// resolvers below render with. State paths themselves resolve against the
	// working directory, not the solution directory.
	// Skip pseudo-paths (catalog:, remote:, URLs) — they are not filesystem paths.
	if solPath := sol.GetPath(); solPath != "" && !strings.Contains(solPath, ":") {
		if _, ok := provider.SolutionDirectoryFromContext(ctx); !ok {
			ctx = provider.WithSolutionDirectory(ctx, filepath.Dir(solPath))
		}
	}

	stateMgr := state.NewManager(sol.State, reg, state.RuntimeProvenanceFromContext(ctx))
	cmdInfo := state.CommandInfo{
		Subcommand: "render solution",
		Parameters: formatParams(params),
	}

	// Two-phase load: state.enabled and load inputs may reference
	// state-independent resolvers, which are resolved in a minimal pre-load
	// pass. Their results are returned as a seed so the main render run reuses
	// them instead of re-executing.
	resolverCfg := o.getEffectiveResolverConfig(ctx)
	var lookup resolver.DescriptorLookup
	if reg != nil {
		lookup = reg.DescriptorLookup()
	}
	twoPhaseInput := state.TwoPhaseInput{
		Resolvers: sol.Spec.ResolversToSlice(),
		Lookup:    lookup,
		Calls:     sol.Spec.Calls,
		RunResolvers: func(rctx context.Context, subset []*resolver.Resolver) (*resolver.Context, error) {
			return solrender.ExecuteResolverSubset(rctx, sol, subset, params, reg, resolverCfg)
		},
	}

	loadResult, err := stateMgr.LoadTwoPhase(ctx, params, cmdInfo, twoPhaseInput)
	if err != nil {
		return ctx, params, nil, fmt.Errorf("state load: %w", err)
	}
	// Render never saves, so replaying a lock-less document cannot replace a
	// lock: warn (a real run would refuse without --allow-missing-locks).
	if lockErr := state.CheckMissingLocks(loadResult.LoadResult, twoPhaseInput.Resolvers); lockErr != nil {
		if w := writer.FromContext(ctx); w != nil {
			w.WarnStderrf("state: %v; a real run requires --allow-missing-locks", lockErr)
		}
	}
	if !loadResult.Skipped {
		ctx = loadResult.Ctx
		params = loadResult.MergedParams
	}
	return ctx, params, loadResult.Seed, nil
}

// formatParams converts resolver parameters to string map for state command info.
func formatParams(params map[string]any) map[string]string {
	result := make(map[string]string, len(params))
	for k, v := range params {
		result[k] = fmt.Sprintf("%v", v)
	}
	return result
}

// renderGraph renders a graph in the specified format using the common interface.
func (o *SolutionOptions) renderGraph(graph graphRenderer, data any) error {
	switch strings.ToLower(strings.TrimSpace(o.GraphFormat)) {
	case "ascii":
		if err := graph.RenderASCII(o.IOStreams.Out); err != nil {
			return o.exitWithCode(fmt.Errorf("failed to render ASCII graph: %w", err), exitcode.RenderFailed)
		}

	case "dot":
		if err := graph.RenderDOT(o.IOStreams.Out); err != nil {
			return o.exitWithCode(fmt.Errorf("failed to render DOT graph: %w", err), exitcode.RenderFailed)
		}

	case "mermaid":
		if err := graph.RenderMermaid(o.IOStreams.Out); err != nil {
			return o.exitWithCode(fmt.Errorf("failed to render Mermaid graph: %w", err), exitcode.RenderFailed)
		}

	case "json":
		encoder := json.NewEncoder(o.IOStreams.Out)
		encoder.SetIndent("", "  ")
		if err := encoder.Encode(data); err != nil {
			return o.exitWithCode(fmt.Errorf("failed to encode JSON: %w", err), exitcode.RenderFailed)
		}

	default:
		return o.exitWithCode(fmt.Errorf("unsupported graph format: %s (supported: ascii, graph, dot, mermaid, json)", o.GraphFormat), exitcode.ValidationFailed)
	}
	return nil
}
