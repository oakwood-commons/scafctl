// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package run

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	stdfilepath "path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/catalog/catalogindex"
	cmdflags "github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	validaterender "github.com/oakwood-commons/scafctl/pkg/cmd/scafctl/validate/render"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/flags"
	"github.com/oakwood-commons/scafctl/pkg/graphview"
	pkglint "github.com/oakwood-commons/scafctl/pkg/lint"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	resolverdetail "github.com/oakwood-commons/scafctl/pkg/resolver/detail"
	"github.com/oakwood-commons/scafctl/pkg/schema/formschema"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/execute"
	"github.com/oakwood-commons/scafctl/pkg/solution/inspect"
	"github.com/oakwood-commons/scafctl/pkg/solution/load"
	"github.com/oakwood-commons/scafctl/pkg/solution/prepare"
	"github.com/oakwood-commons/scafctl/pkg/solution/soltesting"
	"github.com/oakwood-commons/scafctl/pkg/solution/source"
	"github.com/oakwood-commons/scafctl/pkg/state"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// ResolverOptions holds configuration for the run resolver command
type ResolverOptions struct {
	BinaryName string
	sharedResolverOptions

	// Names is the list of resolver names to execute (positional args).
	// If empty, all resolvers are executed.
	Names []string

	// Actions scopes resolver output to one or more actions by name.
	// When set, resolver names are extracted from each action's inputs
	// and the resolver execution is filtered to only those resolvers
	// (plus their transitive dependencies). Multiple values are unioned.
	Actions []string

	// IncludeDeps includes resolved values of transitive dependencies in
	// output when specific positional resolver names are requested.
	IncludeDeps bool

	// SkipTransform skips the transform and validation phases,
	// returning raw resolved values.
	SkipTransform bool

	// Graph renders the resolver dependency graph instead of executing.
	Graph bool

	// GraphFormat controls the graph rendering format (ascii, dot, mermaid, json).
	GraphFormat string

	// Snapshot saves an execution snapshot to a file instead of normal output.
	Snapshot bool

	// SnapshotFile is the path to write the snapshot file.
	SnapshotFile string

	// Redact redacts sensitive values in the snapshot.
	Redact bool

	// ShowExecution includes the __execution metadata in output.
	ShowExecution bool

	// LintAfterValidate, when true, runs lint on the solution after resolver
	// validation passes. It is set by 'validate resolver' so that command acts
	// as a full gate (resolver validation + lint). 'run resolver' leaves it
	// false.
	LintAfterValidate bool

	// DynamicArgs are resolver parameters from positional key=value syntax
	// (e.g. env=prod region=us-east-1, captured from positional args containing '=').
	DynamicArgs []string
}

// CommandResolver creates the 'run resolver' subcommand
func CommandResolver(cliParams *settings.Run, ioStreams *terminal.IOStreams, path string) *cobra.Command {
	// run resolver is an inspection command: validation failures default to the
	// non-fatal "warn" policy so produced values are never withheld. Users can
	// still opt into "error" (abort) or "ignore" via --on-validation-error.
	options := &ResolverOptions{
		sharedResolverOptions: sharedResolverOptions{ValidationPolicyDefault: settings.ValidationWarn},
	}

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
		},
	}

	cCmd := &cobra.Command{
		Use:     "resolver [resolver-name...] [key=value...]",
		Aliases: []string{"res", "resolvers"},
		Short:   "Execute resolvers for debugging and inspection",
		Long: strings.ReplaceAll(`Execute resolvers from a solution without running actions.

This command is designed for debugging and inspecting resolver execution.
It loads a solution file and executes only the resolvers, skipping the
action/workflow phase entirely.

By default, output contains only the resolved values. Pass --show-execution
to include a __execution key with per-resolver metadata: phase numbers,
timing, provider info, dependencies, the resolver dependency graph, provider
usage summary, and an aggregate summary.

SOLUTION SOURCE:
  Solutions can be loaded from:
  - Local file: Use -f/--file flag (e.g., -f ./solution.yaml, or -f - for stdin)
  - Catalog, registry, or URL: Use -s/--solution flag (e.g., -s my-app, -s my-app@1.2.3, -s https://example.com/solution.yaml)
  - Auto-discovery: If no source is specified, searches for solution files first (falling back to actions.yaml when none exist, or preferring actions.yaml and walking up to the repository root when -a/--action is set without --cwd)

RESOLVER SELECTION:
  Pass resolver names as positional arguments to execute only specific
  resolvers and their transitive dependencies. By default, only the
  explicitly requested resolver values are emitted in output; pass
  --include-deps to include transitive dependency values as well. When no
  names are provided, all resolvers in the solution are executed.

  Examples:
    scafctl run resolver                           Execute all resolvers (auto-discovery)
    scafctl run resolver db config                 Execute 'db', 'config' (and deps), emit only db + config
    scafctl run resolver db config --include-deps  Emit 'db', 'config', and their transitive dependencies
    scafctl run resolver db config -s my-app       Execute from catalog, filter to db + config

SKIPPING PHASES:
  Use --on-validation-error ignore to skip the validation phase of all resolvers.
  Use --skip-transform to skip both the transform and validation phases,
  returning only the raw resolved values. This is useful for inspecting
  what providers return before any transformation.

GRAPH MODE:
  Use --graph to visualize the resolver dependency graph without executing
  any providers. Shows execution phases, parallelization opportunities,
  dependencies, and the critical path. Combine with -i/--interactive to browse
  the phased DAG interactively and drill into individual nodes.

  Use -o graph (without --graph) to execute resolvers and render the results
  as a phased execution DAG with status and duration.

  Supported formats (--graph-format):
    ascii   - Phased terminal DAG via kvx FormatGraph (default; alias: graph)
    dot     - Graphviz DOT format (pipe to 'dot' command for PNG/SVG)
    mermaid - Mermaid diagram syntax
    json    - Machine-readable JSON format

SNAPSHOT MODE:
  Use --snapshot to save a full execution snapshot to a file. Snapshots
  capture resolver values, timing, phases, parameters, and metadata for
  debugging, testing, comparison, and audit trails.

VALIDATION POLICY:
  Use --on-validation-error to control how resolver validation failures are
  handled:
    warn    (default) report failures as non-fatal diagnostics on stderr,
            still emit the resolved values, and exit 0
    error   abort and exit non-zero (exit 2) when any resolver fails validation
    ignore  skip the validation phase entirely
  To gate on validation as the primary intent, use the dedicated
  'scafctl validate resolver' command, which defaults to error.

`+ResolverParametersHelp+`

OUTPUT FORMATS:
  table    Bordered table view (default when terminal)
  graph    Phased execution DAG diagram (combine with -i for interactive TUI)
  json     JSON output (for piping/scripting)
  yaml     YAML output (for piping/scripting)
  quiet    Suppress output (exit code only)

FAILURE OUTPUT (json/yaml):
  On a run failure the structured output still emits a parseable document so
  callers piping to jq/yq can detect and inspect the failure programmatically
  instead of receiving empty stdout. The resolved values map gains two reserved
  keys: "__status": "failed" and "__diagnostics" (a list of {resolver, phase,
  message}). Successful runs never include these keys. Human formats
  (table/quiet) keep the prior stderr-only error behavior.

EXIT CODES:
  0   Success
  1   Resolver execution failed
  2   Validation failed
  3   Invalid solution or input (cycle, parse error, undeclared provider, or bad lock/ref)
  4   File not found
  7   Configuration or policy error (unconfigured catalog, allowlist, or signature policy)
  8   Catalog or plugin acquisition failed (offline, auth rejected, or digest/signature failure)
  10  Permission denied

Examples:
  # Run all resolvers (auto-discovery)
  scafctl run resolver

  # Run specific resolvers (executes dependencies, emits only db and config)
  scafctl run resolver db config

  # Run specific resolvers and include transitive dependencies in output
  scafctl run resolver db config --include-deps

  # Run all resolvers from a solution file
  scafctl run resolver -f ./my-solution.yaml

  # Run specific resolvers from catalog
  scafctl run resolver db config -s my-app

  # Run all resolvers from specific catalog version
  scafctl run resolver -s my-app@1.2.3

  # Run with parameters (positional key=value — recommended)
  scafctl run resolver -f ./my-solution.yaml env=prod region=us-east1

  # Run with parameters (explicit flag)
  scafctl run resolver -r env=prod -r region=us-east1

  # Mix positional and flag parameters
  scafctl run resolver -f ./my-solution.yaml -r env=prod region=us-east1

  # Load parameters from a file (positional)
  scafctl run resolver -f ./my-solution.yaml @params.yaml

  # Load parameters from stdin (pipe YAML or JSON)
  echo '{"env": "prod"}' | scafctl run resolver -f ./my-solution.yaml @-

  # Pipe parameters from another command
  cat params.yaml | scafctl run resolver -f ./my-solution.yaml -r @-

  # Pipe raw stdin into a single parameter
  echo hello | scafctl run resolver -f ./my-solution.yaml message=@-

  # Read a file's raw content into a parameter
  scafctl run resolver -f ./my-solution.yaml body=@content.txt

  # JSON output for scripting
  scafctl run resolver -f ./my-solution.yaml -o json | jq .

  # Skip transform and validation phases (raw resolved values)
  scafctl run resolver --skip-transform -f ./my-solution.yaml

  # Show resolver dependency graph (ASCII)
  scafctl run resolver --graph -f ./my-solution.yaml

  # Generate PNG graph using Graphviz
  scafctl run resolver --graph --graph-format=dot -f ./my-solution.yaml | dot -Tpng > graph.png

  # Generate Mermaid diagram
  scafctl run resolver --graph --graph-format=mermaid -f ./my-solution.yaml

  # Save execution snapshot
  scafctl run resolver --snapshot --snapshot-file=snapshot.json -f ./my-solution.yaml

  # Save snapshot with sensitive data redacted
  scafctl run resolver --snapshot --snapshot-file=snapshot.json --redact -f ./my-solution.yaml

  # Explore results interactively
  scafctl run resolver -f ./my-solution.yaml -i

  # Watch live resolver execution as an interactive phased DAG graph
  scafctl run resolver -f ./my-solution.yaml -o graph -i

  # Show execution progress
  scafctl run resolver --progress -f ./my-solution.yaml

  # Show provider metrics
  scafctl run resolver --show-metrics -f ./my-solution.yaml

  # Show only the resolvers consumed by a specific action
  scafctl run resolver --action tag -f ./my-solution.yaml

  # Union resolvers from multiple actions
  scafctl run resolver --action tag --action release -f ./my-solution.yaml

  # Run from catalog without -f (auto-fallback)
  scafctl run resolver my-proxy`, settings.CliBinaryName, cliParams.BinaryName),
		Args: cobra.ArbitraryArgs,
		PreRun: func(cCmd *cobra.Command, args []string) {
			// Track which flags were explicitly set by the user
			options.flagsChanged = make(map[string]bool)
			cCmd.Flags().Visit(func(f *pflag.Flag) {
				options.flagsChanged[f.Name] = true
			})
			parseResolverArgs(args, options)
		},
		RunE:         makeRunEFunc(cfg, "resolver"),
		SilenceUsage: true,
	}

	// Shared resolver flags
	addSharedResolverFlags(cCmd, &options.sharedResolverOptions)
	addSolutionRefFlag(cCmd, &options.sharedResolverOptions)

	// Resolver-specific flags
	cCmd.Flags().BoolVar(&options.IncludeDeps, "include-deps", false, "Include transitive dependency values in output when specific resolvers are requested")
	cCmd.Flags().BoolVar(&options.SkipTransform, "skip-transform", false, "Skip transform and validation phases, returning raw resolved values")
	cCmd.Flags().BoolVar(&options.Graph, "graph", false, "Show resolver dependency graph instead of executing")
	cCmd.Flags().StringVar(&options.GraphFormat, "graph-format", "ascii", "Graph output format: ascii, graph, dot, mermaid, json")
	cCmd.Flags().BoolVar(&options.Snapshot, "snapshot", false, "Save execution snapshot instead of normal output")
	cCmd.Flags().StringVar(&options.SnapshotFile, "snapshot-file", "", "Snapshot output file (required with --snapshot)")
	cCmd.Flags().BoolVar(&options.Redact, "redact", false, "Redact sensitive values in snapshot")
	cCmd.Flags().BoolVar(&options.ShowExecution, "show-execution", false, "Include __execution metadata (phases, timing, dependencies, providers) in output")
	cCmd.Flags().StringArrayVarP(&options.Actions, "action", "a", nil, "Scope resolver output to the resolvers consumed by this action (repeatable)")

	setResolverHelpFunc(cCmd, cliParams, ioStreams)

	return cCmd
}

// CommandValidateResolver creates the 'validate resolver' subcommand. It reuses
// the resolver execution machinery but always treats validation failures as
// fatal (exit code 2), making it a validation gate suitable for CI. Unlike
// 'run resolver', it does not expose graph/snapshot modes — its sole purpose is
// to validate resolver outputs and report failures.
func CommandValidateResolver(cliParams *settings.Run, ioStreams *terminal.IOStreams, path string) *cobra.Command {
	options := &ResolverOptions{
		sharedResolverOptions: sharedResolverOptions{ValidationPolicyDefault: settings.ValidationError},
		LintAfterValidate:     true,
	}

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
		},
	}

	cCmd := &cobra.Command{
		Use:     "resolver [resolver-name...] [key=value...]",
		Aliases: []string{"res", "resolvers"},
		Short:   "Validate resolvers and solution structure, failing when validation does not pass",
		Long: strings.ReplaceAll(`Validate a solution's resolvers and exit non-zero on validation failure.

This command executes the resolvers (resolve, transform, and validate phases)
and reports any validation failures as errors. Unlike 'run resolver', which
treats validation failures as non-fatal diagnostics and exits 0, this command
exits with code 2 when any resolver fails validation. Use it as a validation
gate in CI pipelines or pre-commit checks.

After resolver validation passes, it additionally validates the solution
definition (including JSON Schema conformance and static checks): errors fail,
and warnings are surfaced (or fatal with --strict). Resolver-validation
failures are reported first and are never masked by static findings.

Resolved values are still printed so failures can be inspected (when specific
resolver names are passed positionally, output defaults to those resolvers
unless --include-deps is set). Input parameters and solution sources work
exactly as in 'run resolver'.

`+ResolverParametersHelp+`

EXIT CODES:
  0   All resolvers and solution checks passed
  1   Resolver execution failed
  2   Validation failed (resolver validation, static errors, or --strict warnings)
  3   Invalid solution or input (cycle, parse error, undeclared provider, or bad lock/ref)
  4   File not found
  7   Configuration or policy error (unconfigured catalog, allowlist, or signature policy)
  8   Catalog or plugin acquisition failed (offline, auth rejected, or digest/signature failure)
  10  Permission denied

Examples:
  # Validate all resolvers (auto-discovery)
  scafctl validate resolver

  # Validate resolvers from a solution file
  scafctl validate resolver -f ./my-solution.yaml

  # Validate with parameters
  scafctl validate resolver -f ./my-solution.yaml env=prod region=us-east1

  # Treat warnings as fatal too
  scafctl validate resolver -f ./my-solution.yaml --strict

  # Validate specific resolvers (executes dependencies, emits only db and config)
  scafctl validate resolver db config -f ./my-solution.yaml

  # Validate specific resolvers and include transitive dependencies in output
  scafctl validate resolver db config --include-deps -f ./my-solution.yaml`, settings.CliBinaryName, cliParams.BinaryName),
		Args: cobra.ArbitraryArgs,
		PreRun: func(cCmd *cobra.Command, args []string) {
			options.flagsChanged = make(map[string]bool)
			cCmd.Flags().Visit(func(f *pflag.Flag) {
				options.flagsChanged[f.Name] = true
			})
			parseResolverArgs(args, options)
		},
		RunE:         makeRunEFunc(cfg, "resolver"),
		SilenceUsage: true,
	}

	addSharedResolverFlags(cCmd, &options.sharedResolverOptions)
	addSolutionRefFlag(cCmd, &options.sharedResolverOptions)
	cCmd.Flags().BoolVar(&options.IncludeDeps, "include-deps", false, "Include transitive dependency values in output when specific resolvers are requested")
	cCmd.Flags().BoolVar(&options.ShowExecution, "show-execution", false, "Include __execution metadata (phases, timing, dependencies, providers) in output")
	cCmd.Flags().StringArrayVarP(&options.Actions, "action", "a", nil, "Scope validation to the resolvers consumed by this action (repeatable)")
	// --strict is registered by addSharedResolverFlags (it also disables
	// provider auto-resolution). In the validate gate it additionally makes
	// static warnings fatal; reflect that combined meaning in the help text.
	if f := cCmd.Flags().Lookup("strict"); f != nil {
		f.Usage = "Strict gate: treat warnings as fatal and require explicit bundle.plugins (errors and schema violations are always fatal)"
	}

	setResolverHelpFunc(cCmd, cliParams, ioStreams)

	return cCmd
}

// parseResolverArgs splits positional args into names and dynamic parameters.
// Args containing '=' or starting with '@' are parameters, except URLs; the
// rest are names. Run decides whether the first name is a solution source
// (see load.Router.Select).
func parseResolverArgs(args []string, options *ResolverOptions) {
	options.Names, options.DynamicArgs = splitNamesAndParams(args)
}

// Run executes the resolver-only flow
func (o *ResolverOptions) Run(ctx context.Context) error {
	o.BinaryName = o.resolveBinaryName(ctx, o.BinaryName)
	o.invokingCwd = ""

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

	lgr := logger.FromContext(ctx)

	// Global --verbose implies --show-execution for resolvers
	if o.CliParams != nil && o.CliParams.Verbose {
		o.ShowExecution = true
	}

	// When --action is set, prefer action files just like 'run action'.
	// Otherwise search solution files first and fall back to action files only
	// when no solution file exists, avoiding ambiguity warnings when both exist.
	if len(o.Actions) > 0 {
		o.discoveryMode = settings.DiscoveryModeAction
	} else {
		o.discoveryMode = settings.DiscoveryModeResolver
	}

	lgr.V(1).Info("running resolver",
		"file", o.File,
		"output", o.Output,
		"names", o.Names,
		"includeDeps", o.IncludeDeps,
		"skipTransform", o.SkipTransform,
		"graph", o.Graph,
		"snapshot", o.Snapshot,
		"resolveAll", o.ResolveAll,
		"progress", o.Progress,
		"showMetrics", o.ShowMetrics,
		"showExecution", o.ShowExecution)

	// Validate mutually exclusive modes
	if o.Graph && o.Snapshot {
		return o.exitWithCode(ctx,
			fmt.Errorf("--graph and --snapshot are mutually exclusive"),
			exitcode.InvalidInput)
	}

	// Validate snapshot requirements
	if o.Snapshot && o.SnapshotFile == "" {
		return o.exitWithCode(ctx,
			fmt.Errorf("--snapshot-file is required when using --snapshot"),
			exitcode.InvalidInput)
	}

	// Validate graph flags and interactive TTY upfront before loading solutions/plugins.
	if o.Graph {
		gf := strings.ToLower(strings.TrimSpace(o.GraphFormat))
		switch gf {
		case "", "ascii", "graph":
			if o.Interactive {
				if err := cmdflags.ValidateInteractiveOutputOptions(cmdflags.ToKvxOutputOptions(&o.KvxOutputFlags, kvx.WithOutputFormat(kvx.OutputFormatGraph), kvx.WithIOStreams(o.IOStreams))); err != nil {
					return o.exitWithCode(ctx, err, exitcode.InvalidInput)
				}
			}
		case "dot", "mermaid", "json":
			if o.Interactive {
				return o.exitWithCode(ctx,
					fmt.Errorf("--interactive is not supported with --graph-format=%s; use ascii or graph format", o.GraphFormat),
					exitcode.InvalidInput)
			}
		default:
			return o.exitWithCode(ctx,
				fmt.Errorf("unsupported graph format: %s (supported: ascii, graph, dot, mermaid, json)", o.GraphFormat),
				exitcode.InvalidInput)
		}
	}

	if !o.Graph && !o.Snapshot && o.liveTUIRunner == nil {
		if err := cmdflags.ValidateInteractiveOutputOptions(cmdflags.ToKvxOutputOptions(&o.KvxOutputFlags, kvx.WithIOStreams(o.IOStreams))); err != nil {
			return o.exitWithCode(ctx, err, exitcode.InvalidInput)
		}
	}

	// Detect @- / -f - conflict early: stdin can only be consumed once.
	// Check both -r flags and positional dynamic args before anything reads stdin.
	if o.File == "-" && (flags.ContainsStdinRef(o.ResolverParams) || flags.ContainsStdinRef(o.DynamicArgs)) {
		return o.exitWithCode(ctx,
			fmt.Errorf("cannot use both -f - and @-: stdin can only be read once"),
			exitcode.InvalidInput)
	}
	if strings.EqualFold(o.Output, "test") && (flags.ContainsStdinRef(o.ResolverParams) || flags.ContainsStdinRef(o.DynamicArgs)) {
		return o.exitWithCode(ctx,
			fmt.Errorf("cannot generate test (-o test): stdin parameter references (@- or key=@-) cannot be replayed by functional tests; use @file or key=@file instead"),
			exitcode.InvalidInput)
	}

	subCmd := " run resolver"
	if o.LintAfterValidate {
		subCmd = " validate resolver"
	}
	explicitSource, err := o.resolveExplicitSource(o.BinaryName+subCmd, o.Names)
	if err != nil {
		return o.exitWithCode(ctx, err, exitcode.InvalidInput)
	}

	// Capture the invoking working directory before loading the solution,
	// which may os.Chdir into a bundle extraction directory: relative state
	// paths (declared, --state-file, --state-output) resolve against it.
	invokingCwd, err := provider.GetWorkingDirectory(ctx)
	if err != nil {
		return o.exitWithCode(ctx, fmt.Errorf("failed to get working directory: %w", err), exitcode.GeneralError)
	}
	callerCwd := invokingCwd
	o.invokingCwd = invokingCwd

	// Decide where the solution comes from before loading anything: -f/-s, a
	// solution reference in the first positional arg, a discovered solution
	// file, or else a catalog name in the first positional arg. Whatever the
	// selection does not consume are resolver names.
	loader := o.newSolutionLoader(ctx)
	sel, err := loader.Select(ctx, explicitSource, o.Names, load.ArgsAreNamesOrCatalog, o.sourceOptions()...)
	if err != nil {
		return o.exitWithCode(ctx, err, prepare.ErrorExitCode(err))
	}
	positionalNames := slices.Clone(sel.Args)
	names := sel.Args

	if len(o.Actions) > 0 && len(names) > 0 {
		return o.exitWithCode(ctx,
			fmt.Errorf("--action and positional resolver names are mutually exclusive"),
			exitcode.InvalidInput)
	}

	walkedProjectRoot := sel.DiscoveredProjectRoot()
	if walkedProjectRoot != "" {
		ctx = provider.WithWorkingDirectory(ctx, walkedProjectRoot)
		invokingCwd = walkedProjectRoot
		o.invokingCwd = walkedProjectRoot
		lgr.V(1).Info("anchored working directory to discovered project root",
			"projectRoot", walkedProjectRoot,
			"invokedFrom", callerCwd)
	}

	prepResult, err := o.prepareSolutionFromSource(ctx, loader.SelectionLoader(sel), sel.Source)
	if err != nil {
		return o.exitWithCode(ctx, err, prepare.ErrorExitCode(err))
	}
	sol, reg, solutionDir := prepResult.Solution, prepResult.Registry, prepResult.SolutionDir
	defer prepResult.Cleanup()
	if prepResult.ProviderCtx != nil {
		ctx = prepResult.ProviderCtx(ctx)
	}
	ctx = provider.WithInvokingDirectory(ctx, invokingCwd)

	// Set the solution directory for resolver-phase path resolution.
	// --base-dir takes precedence; otherwise use the solution file's directory.
	//
	// WorkingDirectory is intentionally NOT set for the resolver-phase context
	// when relying on SolutionDirectory. AbsFromContext checks WorkingDirectory
	// before SolutionDirectory, so setting both causes WorkingDirectory to win
	// and SolutionDirectory to be ignored.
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
		absBaseDir, baseDirErr := stdfilepath.Abs(o.BaseDir)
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

	// Parse dynamic positional arguments (key=value and @file.yaml from argv)
	extraParsed, err := flags.ParseDynamicInputArgs(o.DynamicArgs)
	if err != nil {
		return o.exitWithCode(ctx, fmt.Errorf("failed to parse positional parameters: %w", err), exitcode.ValidationFailed)
	}

	// Merge: -r flag values first, then positional args (last-wins on conflict)
	allParams := make([]string, 0, len(o.ResolverParams)+len(extraParsed))
	allParams = append(allParams, o.ResolverParams...)
	allParams = append(allParams, extraParsed...)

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

	// Get all resolvers, then filter by names if specified
	allResolvers := sol.Spec.ResolversToSlice()

	var lookup resolver.DescriptorLookup
	if reg != nil {
		lookup = reg.DescriptorLookup()
	}

	// --action: extract resolver names consumed by the specified action(s)
	if len(o.Actions) > 0 {
		actionNames, actionErr := o.resolveActionResolverNames(sol, lookup)
		if actionErr != nil {
			return o.exitWithCode(ctx, actionErr, exitcode.InvalidInput)
		}
		if !o.ResolveAll {
			names = actionNames
			lgr.V(1).Info("--action resolved to resolver names", "actions", o.Actions, "resolvers", actionNames)
		}
	}

	// Validate parameter keys against parameter provider 'key' inputs (early
	// typo detection), honoring the --on-unknown-resolver policy.
	if err := o.validateResolverParams(ctx, sol, params); err != nil {
		return o.exitWithCode(ctx, err, exitcode.InvalidInput)
	}

	// Wire skip-transform and resolve validation policy before dependency
	// filtering so validation-only dependencies are omitted when validation will
	// not execute (unless --snapshot is set, which forces non-fatal validation).
	if o.SkipTransform {
		o.sharedResolverOptions.SkipTransform = true
	}
	policy, err := o.resolveValidationPolicy(ctx)
	if err != nil {
		return o.exitWithCode(ctx, err, exitcode.InvalidInput)
	}

	var resolvers []*resolver.Resolver
	if o.ResolveAll {
		resolvers = allResolvers
	} else {
		skipValidation := o.SkipTransform || (!o.Snapshot && policy == settings.ValidationIgnore)
		resolvers = execute.FilterResolversWithDependencies(allResolvers, names, lookup, execute.WithSkipValidationDeps(skipValidation))
	}

	// Validate requested names exist
	if len(names) > 0 {
		resolverMap := make(map[string]bool)
		for _, r := range allResolvers {
			resolverMap[r.Name] = true
		}
		var unknown []string
		for _, name := range names {
			if !resolverMap[name] {
				unknown = append(unknown, name)
			}
		}
		if len(unknown) > 0 {
			return o.exitWithCode(ctx,
				fmt.Errorf("unknown resolver(s): %s (available: %s)",
					strings.Join(unknown, ", "),
					resolverNamesString(allResolvers)),
				exitcode.InvalidInput)
		}
	}

	// Graph mode: show dependency graph without executing providers
	if o.Graph {
		return o.showResolverGraph(ctx, resolvers, reg)
	}

	if redact.FromContext(ctx) == nil {
		ctx = redact.WithTracker(ctx, redact.NewTracker())
	}

	// Snapshot mode: execute resolvers and save snapshot
	if o.Snapshot {
		snapSubCmd := "run resolver"
		if o.LintAfterValidate {
			snapSubCmd = "validate resolver"
		}
		params, _, err = o.promptMissingParams(ctx, sol, runParamPromptRequest{
			subcommand:        snapSubCmd,
			source:            sel.Source,
			actionNames:       o.Actions,
			resolverNames:     positionalNames,
			snapshot:          o.Snapshot,
			snapshotFile:      o.SnapshotFile,
			redact:            o.Redact,
			resolveAll:        o.ResolveAll,
			activeResolvers:   resolvers,
			lookup:            lookup,
			allRawParams:      allParams,
			params:            params,
			disableAutoPrompt: o.LintAfterValidate,
		})
		if err != nil {
			return err
		}
		return o.showResolverSnapshot(ctx, sol, resolvers, params, reg)
	}

	// State lifecycle & interactive parameter prompting:
	// Collect missing state-load parameters (or all parameters when no state
	// load block is configured) BEFORE LoadTwoPhase, and rebuild state/seeds if
	// a post-load interactive form edits parameters.
	promptSubCmd := "run resolver"
	if o.LintAfterValidate {
		promptSubCmd = "validate resolver"
	}

	var stateMgr *state.Manager
	var stateData *state.Data
	var stateSeed map[string]*resolver.ExecutionResult
	var lastStateLoad *state.LoadResult
	baseCtx := ctx

	stateCfg, stateCfgErr := o.resolveStateConfig(ctx, sol)
	if stateCfgErr != nil {
		return o.exitWithCode(ctx, stateCfgErr, exitcode.InvalidInput)
	}

	loadState := func(loadParams map[string]any) error {
		ctx = baseCtx
		stateData = nil
		stateSeed = nil
		lastStateLoad = nil
		params = maps.Clone(loadParams)

		stateMgr = state.NewManager(stateCfg, reg, state.RuntimeProvenanceFromContext(ctx), o.stateManagerOptions(invokingCwd)...)
		cmdInfo := buildCommandInfo("run resolver", loadParams)
		loadResult, loadErr := stateMgr.LoadTwoPhase(ctx, loadParams, cmdInfo, o.buildStateTwoPhaseInput(sol, loadParams, reg))
		if loadErr != nil {
			return o.handleStateLoadError(ctx, loadErr)
		}
		// Check every immutable resolver, not just the ones selected to run:
		// the save below rewrites the whole document, so an unselected
		// immutable resolver's missing lock would be dropped all the same.
		if err := o.checkMissingLocks(ctx, loadResult.LoadResult, allResolvers, false); err != nil {
			return err
		}
		stateSeed = loadResult.Seed
		lastStateLoad = loadResult.LoadResult
		if !loadResult.Skipped {
			ctx = loadResult.Ctx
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
				subcommand:          promptSubCmd,
				source:              sel.Source,
				actionNames:         o.Actions,
				resolverNames:       positionalNames,
				resolveAll:          o.ResolveAll,
				activeResolvers:     phaseA,
				lookup:              lookup,
				allRawParams:        allParams,
				params:              params,
				extraRequiredParams: missingLoad,
				disableAutoPrompt:   o.LintAfterValidate,
				loadTimeOnly:        true,
			})
			if promptErr != nil {
				return promptErr
			}
			params = updatedParams
			cliInputParams = maps.Clone(params)
		case stateCfg.Load == nil:
			preResolvers := execute.UnionResolvers(resolvers, execute.StatePhaseAResolvers(sol, stateCfg, allResolvers, lookup))
			updatedParams, _, promptErr := o.promptMissingParams(ctx, sol, runParamPromptRequest{
				subcommand:          promptSubCmd,
				source:              sel.Source,
				actionNames:         o.Actions,
				resolverNames:       positionalNames,
				resolveAll:          o.ResolveAll,
				activeResolvers:     preResolvers,
				lookup:              lookup,
				allRawParams:        allParams,
				params:              params,
				extraRequiredParams: missingLoad,
				disableAutoPrompt:   o.LintAfterValidate,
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

	if !promptedBeforeState {
		for pass := 0; pass < 2; pass++ {
			preFormParams := maps.Clone(params)
			updatedParams, formRan, promptErr := o.promptMissingParams(ctx, sol, runParamPromptRequest{
				subcommand:        promptSubCmd,
				source:            sel.Source,
				actionNames:       o.Actions,
				resolverNames:     positionalNames,
				resolveAll:        o.ResolveAll,
				activeResolvers:   resolvers,
				lookup:            lookup,
				allRawParams:      allParams,
				params:            params,
				disableAutoPrompt: o.LintAfterValidate,
				missingOnly:       pass > 0,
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
		}
	}

	if lastStateLoad != nil {
		if stateData != nil {
			warnSolutionMismatch(ctx, stateData, sol)
		}
		reportStateLoaded(ctx, lastStateLoad)
	}

	// Live interactive graph streaming (-o graph -i): launch kvx immediately
	// and stream resolver DAG progress until completion or early cancel.
	if o.shouldStreamLiveGraph() {
		if err := o.executeResolversLiveInteractive(ctx, resolverLiveExecInput{
			sol:             sol,
			reg:             reg,
			resolvers:       resolvers,
			params:          params,
			lookup:          lookup,
			stateMgr:        stateMgr,
			stateData:       stateData,
			stateSeed:       stateSeed,
			positionalNames: positionalNames,
			policy:          policy,
			appName:         o.BinaryName + subCmd,
		}); err != nil {
			return err
		}
		if o.LintAfterValidate {
			if err := o.runLintGate(ctx, sol, reg); err != nil {
				return err
			}
		}
		return nil
	}

	// Track timing
	start := time.Now()

	// Execute resolvers
	resolverData, resolverCtx, execErr := o.executeResolvers(ctx, sol, resolvers, params, reg, withSeededResults(stateSeed))
	if execErr != nil && resolverCtx == nil {
		// A hard failure occurred before any values could be produced
		// (e.g., phase build error). Emit a structured failure envelope in
		// json/yaml so stdout stays parseable; otherwise abort with a
		// stderr-only error.
		return o.failStructured(ctx, nil, execErr, exitcode.GeneralError)
	}

	elapsed := time.Since(start)

	// State lifecycle: verify immutable values against their locks, then write
	// every save target after successful resolver execution. Skip both when
	// validation failed so invalid values are never persisted.
	if stateMgr != nil && stateData != nil && execErr == nil {
		if err := o.verifyImmutables(ctx, stateMgr, stateData, resolverCtx, resolvers); err != nil {
			return err
		}
		solMeta := buildStateSolutionMeta(sol)
		saveResult, saveErr := stateMgr.Save(ctx, stateData, resolverCtx, resolvers, params, resolverData, solMeta, nil)
		// Report what was written even when a later target failed.
		reportStateSaved(ctx, saveResult)
		if saveErr != nil {
			return o.exitWithCode(ctx, fmt.Errorf("state save: %w", saveErr), exitcode.GeneralError)
		}
	}

	// Build output and write
	results := o.buildScopedResolverOutputMap(ctx, resolverCtx, resolverData, sol, positionalNames)
	if err := o.checkValueSizes(results, *lgr); err != nil {
		return o.failStructured(ctx, results, err, exitcode.ValidationFailed)
	}

	// Include __execution metadata only when --show-execution is set
	if o.ShowExecution {
		executionData := execute.BuildExecutionData(resolverCtx, resolvers, elapsed)

		// Build and embed the resolver dependency graph
		graph, graphErr := resolver.BuildGraph(resolvers, lookup)
		if graphErr == nil {
			if err := graph.RenderDiagrams(); err != nil {
				lgr.V(1).Info("failed to render dependency graph diagrams", "error", err)
			}
			// Convert to map[string]any so CEL expressions can traverse the graph
			graphJSON, err := json.Marshal(graph)
			if err == nil {
				var graphMap map[string]any
				if err := json.Unmarshal(graphJSON, &graphMap); err == nil {
					executionData["dependencyGraph"] = graphMap
				} else {
					lgr.V(1).Info("failed to unmarshal dependency graph", "error", err)
				}
			} else {
				lgr.V(1).Info("failed to marshal dependency graph", "error", err)
			}
		} else {
			lgr.V(1).Info("failed to build dependency graph for __execution", "error", graphErr)
		}

		// Embed provider usage summary
		executionData["providerSummary"] = execute.BuildProviderSummary(resolverCtx, resolvers)

		results["__execution"] = executionData
	}

	// Surface non-fatal diagnostics on stderr so the resolved values
	// (on stdout) remain useful for troubleshooting and machine consumption.
	// When both stdout and stderr are interactive TTYs (outside alt-screen
	// interactive viewers and -o test), render diagnostics after the stdout
	// table so the warning summary reads cleanly below the values.
	var diagnosticsRendered bool
	renderDiagnosticsOnce := func() {
		if execErr != nil && !diagnosticsRendered {
			diagnosticsRendered = true
			o.renderResolverDiagnostics(ctx, execErr)
		}
	}
	deferDiagnostics := execErr != nil && !o.Interactive && !strings.EqualFold(o.Output, "test") && o.hasInteractiveTTYStreams()

	if execErr != nil {
		if !deferDiagnostics {
			renderDiagnosticsOnce()
		}
		// In structured output (json/yaml), also attach the failure envelope
		// (__status/__diagnostics) to the stdout document so machine consumers
		// can detect and inspect the failure programmatically, and still see
		// every successfully-resolved value, not just via exit code + stderr.
		if o.isStructuredOutput() || strings.EqualFold(o.Output, "test") {
			results = execute.InjectResolverFailureEnvelope(results, execErr)
			results[execute.DiagnosticsKey] = execute.RedactDisplayValue(results[execute.DiagnosticsKey], o.credentialValues, redact.FromContext(ctx))
		}
	}

	// When -o test: generate a functional test definition instead of normal output.
	if o.Output == "test" {
		cmdPath := []string{"run", "resolver"}
		if o.LintAfterValidate {
			cmdPath = []string{"validate", "resolver"}
		}
		return o.generateResolverTestOutput(ctx, cmdPath, positionalNames,
			localSolutionFile(sel, invokingCwd), results)
	}

	if strings.EqualFold(o.Output, string(kvx.OutputFormatGraph)) {
		graph, graphErr := resolver.BuildGraph(resolvers, lookup)
		if graphErr != nil {
			renderDiagnosticsOnce()
			return o.exitWithCode(ctx, fmt.Errorf("failed to build dependency graph: %w", graphErr), exitcode.GeneralError)
		}
		sensitiveVals := o.humanDisplaySensitiveValues()
		tracker := redact.FromContext(ctx)
		execOpts := graphview.ExecutionOptions{
			SensitiveNames: execute.SensitiveResolverNames(sol, resolverCtx),
			ShowSensitive:  o.ShowSensitive,
			RedactString: func(s string) string {
				redacted, _ := execute.RedactDisplayValue(s, sensitiveVals, tracker).(string)
				return redacted
			},
		}
		view := graphview.FromResolverExecution(graph, resolverCtx, results, execOpts)
		if err := o.writeGraphView(ctx, view, o.BinaryName+subCmd); err != nil {
			renderDiagnosticsOnce()
			return o.exitWithCode(ctx, err, exitcode.GeneralError)
		}
	} else if err := o.writeResolverOutput(ctx, results, o.BinaryName+subCmd); err != nil {
		renderDiagnosticsOnce()
		return err
	}
	renderDiagnosticsOnce()

	// Choose the exit code by failure kind. The resolved values were already
	// written to stdout above (with the failure envelope in structured mode),
	// so returning a coded error here only sets the process exit status.
	//   - Resolve/transform failures are a HARD failure: a resolver could not
	//     produce a value, so exit non-zero under every validation policy.
	//   - Validation-only failures follow the resolved policy: under "warn"
	//     (the run resolver default) they are a soft gate (exit 0); under
	//     "error" (the validate resolver default) they exit with
	//     ValidationFailed. ("ignore" skips validation, so none surface here.)
	if execErr != nil {
		if !execute.IsValidationOnlyFailure(execErr) {
			return exitcode.WithCode(execErr, exitcode.GeneralError)
		}
		if policy == settings.ValidationError {
			return exitcode.WithCode(execErr, exitcode.ValidationFailed)
		}
	}

	// Gate mode ('validate resolver'): after resolver validation passes, run
	// lint on the solution as an additional gate. Lint errors fail; lint
	// warnings are surfaced and, with --strict, are also fatal. This runs only
	// when resolver validation did not already fail above, so resolver failures
	// are never masked by lint output.
	if o.LintAfterValidate {
		if err := o.runLintGate(ctx, sol, reg); err != nil {
			return err
		}
	}

	return nil
}

// buildScopedResolverOutputMap builds the redacted output map for 'run resolver'
// and 'validate resolver'. Functional test generation (-o test) replays with
// '-o json', so test generation evaluates visibility and sensitivity rules
// under JSON's output policy while retaining tracked-credential scrubbing.
func (o *ResolverOptions) buildScopedResolverOutputMap(
	ctx context.Context,
	resolverCtx *resolver.Context,
	resolverData map[string]any,
	sol *solution.Solution,
	positionalNames []string,
) map[string]any {
	outputData := scopePositionalResolverOutput(resolverData, positionalNames, o.IncludeDeps || o.ResolveAll)
	outputSol := solutionWithVisibleTargets(sol, positionalNames)
	evalOpts := o.sharedResolverOptions
	if strings.EqualFold(o.Output, "test") {
		evalOpts.Output = "json"
	}
	return evalOpts.buildRedactedResolverOutputMap(ctx, resolverCtx, outputData, outputSol)
}

// generateResolverTestOutput generates a functional test case and golden JSON
// snapshot from results. Volatile __execution metadata is excluded from both
// derived assertions and the golden snapshot so '-o test --show-execution' (or
// '--verbose') replays cleanly against '-o json', RawJSON ends with a trailing
// newline matching '-o json' stdout, and CLI arguments containing tracked
// credentials are rejected before writing test artifacts.
func (o *ResolverOptions) generateResolverTestOutput(
	ctx context.Context,
	command, positionalNames []string,
	solutionFile string,
	results map[string]any,
) error {
	tracker := redact.FromContext(ctx)
	credDispTracker := redact.NewDisplayTracker(o.credentialValues)
	credScalars := redact.NewScalarSet(o.credentialValues)
	literalNames := make([]string, 0, len(positionalNames)+len(o.Actions))
	literalNames = append(literalNames, positionalNames...)
	literalNames = append(literalNames, o.Actions...)
	if hasDisallowedTestArgs(o.ResolverParams, o.DynamicArgs, literalNames, o.TestName, credScalars, tracker, credDispTracker) {
		return o.exitWithCode(ctx,
			fmt.Errorf("cannot generate test (-o test): command arguments or test name contain a tracked credential"),
			exitcode.InvalidInput)
	}
	if flags.ContainsStdinRef(o.ResolverParams) || flags.ContainsStdinRef(o.DynamicArgs) {
		return o.exitWithCode(ctx,
			fmt.Errorf("cannot generate test (-o test): stdin parameter references (@- or key=@-) cannot be replayed by functional tests; use @file or key=@file instead"),
			exitcode.InvalidInput)
	}

	extraArgs := o.buildTestExtraArgs(positionalNames)
	normalizedDynamic, err := flags.ParseDynamicInputArgs(o.DynamicArgs)
	if err != nil {
		err = redact.DisplayError(err, o.credentialValues, tracker)
		return o.exitWithCode(ctx, fmt.Errorf("failed to parse positional parameters for test generation: %w", err), exitcode.ValidationFailed)
	}
	if flags.ContainsStdinRef(normalizedDynamic) {
		return o.exitWithCode(ctx,
			fmt.Errorf("cannot generate test (-o test): stdin parameter references (@- or key=@-) cannot be replayed by functional tests; use @file or key=@file instead"),
			exitcode.InvalidInput)
	}
	testArgs := make([]string, 0, len(extraArgs)+(len(o.ResolverParams)+len(normalizedDynamic))*2)
	testArgs = append(testArgs, extraArgs...)
	for _, param := range o.ResolverParams {
		testArgs = append(testArgs, "-r", param)
	}
	for _, param := range normalizedDynamic {
		testArgs = append(testArgs, "-r", param)
	}
	if (tracker != nil && tracker.ContainsTracked(testArgs)) ||
		(credDispTracker != nil && credDispTracker.ContainsTracked(testArgs)) {
		return o.exitWithCode(ctx,
			fmt.Errorf("cannot generate test (-o test): resolved parameter arguments contain a tracked credential"),
			exitcode.InvalidInput)
	}

	snapshotData := make(map[string]any, len(results))
	for k, v := range results {
		if k != "__execution" {
			snapshotData[k] = v
		}
	}

	rawJSON, err := json.MarshalIndent(snapshotData, "", "  ")
	if err != nil {
		return o.exitWithCode(ctx, fmt.Errorf("failed to marshal resolver output for test generation: %w", err), exitcode.GeneralError)
	}
	rawJSON = append(rawJSON, '\n')

	snapshotDir := resolveTestSnapshotDir(ctx, solutionFile, o.invokingCwd)

	result, err := soltesting.Generate(&soltesting.GenerateInput{
		Command:     command,
		Args:        testArgs,
		TestName:    o.TestName,
		SnapshotDir: snapshotDir,
		Data:        snapshotData,
		RawJSON:     rawJSON,
	})
	if err != nil {
		return o.exitWithCode(ctx, fmt.Errorf("failed to generate test: %w", err), exitcode.GeneralError)
	}

	yamlData, err := soltesting.GenerateToYAML(result)
	if err != nil {
		return o.exitWithCode(ctx, fmt.Errorf("failed to marshal test YAML: %w", err), exitcode.GeneralError)
	}

	if w := writer.FromContext(ctx); w != nil {
		w.Data(string(yamlData))
		if result.SnapshotWritten {
			w.WarnStderrf("Snapshot written: %s", result.SnapshotPath)
		}
	}
	return nil
}

// buildTestExtraArgs reconstructs positional arguments and scoping flags for
// '-o test' so the generated test case reproduces the rendered output map.
func (o *ResolverOptions) buildTestExtraArgs(positionalNames []string) []string {
	extra := slices.Clone(positionalNames)
	for _, act := range o.Actions {
		extra = append(extra, "--action", act)
	}
	if o.IncludeDeps {
		extra = append(extra, "--include-deps")
	}
	if o.ResolveAll {
		extra = append(extra, "--resolve-all")
	}
	if o.SkipTransform {
		extra = append(extra, "--skip-transform")
	}
	defaultPolicy := o.ValidationPolicyDefault
	if defaultPolicy == "" {
		defaultPolicy = settings.DefaultValidationErrorPolicy
	}
	if (o.validationPolicy != "" && o.validationPolicy != defaultPolicy) ||
		(o.flagsChanged != nil && o.flagsChanged["on-validation-error"] && o.validationPolicy != "") {
		extra = append(extra, "--on-validation-error", string(o.validationPolicy))
	}
	return extra
}

// scopePositionalResolverOutput restricts the rendered resolver map to
// positionalNames unless includeAll (--include-deps or --resolve-all) is set.
// When positionalNames is empty (for example, bare 'run resolver' or '--action'),
// resolverData is returned unchanged.
func scopePositionalResolverOutput(resolverData map[string]any, positionalNames []string, includeAll bool) map[string]any {
	if len(positionalNames) == 0 || includeAll {
		return resolverData
	}
	scoped := make(map[string]any, len(positionalNames))
	for _, name := range positionalNames {
		if val, ok := resolverData[name]; ok {
			scoped[name] = val
		}
	}
	return scoped
}

// solutionWithVisibleTargets returns a shallow copy of sol in which any
// resolver explicitly named in positionalNames is marked non-internal for
// output rendering, so 'run resolver <internal-name>' displays the requested
// resolver in human-facing formats while preserving Sensitive and credential
// redaction. Returns sol unchanged when no adjustment is needed.
func solutionWithVisibleTargets(sol *solution.Solution, positionalNames []string) *solution.Solution {
	if sol == nil || len(positionalNames) == 0 {
		return sol
	}
	hasInternalTarget := false
	for _, name := range positionalNames {
		if r, ok := sol.Spec.Resolvers[name]; ok && r != nil && r.Internal {
			hasInternalTarget = true
			break
		}
	}
	if !hasInternalTarget {
		return sol
	}

	resolversCopy := maps.Clone(sol.Spec.Resolvers)
	for _, name := range positionalNames {
		if r, ok := resolversCopy[name]; ok && r != nil && r.Internal {
			rCopy := *r
			rCopy.Internal = false
			resolversCopy[name] = &rCopy
		}
	}

	solCopy := *sol
	solCopy.Spec.Resolvers = resolversCopy
	return &solCopy
}

// runLintGate runs static solution validation after resolver validation passes:
// errors always fail; warnings fail only when --strict is set. Findings are
// surfaced on stderr via validaterender.Result so they do not pollute resolver
// output on stdout.
func (o *ResolverOptions) runLintGate(ctx context.Context, sol *solution.Solution, reg providerLookup) error {
	result := pkglint.SolutionWithContext(ctx, sol, sol.GetPath(), reg,
		pkglint.WithOfficialFromContext(ctx), pkglint.WithStrict(o.Strict))

	// Honor -o quiet: exit-code-only, no findings block (header or table). The
	// pass/fail policy below still applies via ErrorCount/WarnCount.
	if len(result.Findings) > 0 && o.Output != "quiet" {
		w := writer.FromContext(ctx)
		if w == nil && o.IOStreams != nil {
			cliParams := o.CliParams
			if cliParams == nil {
				cliParams = &settings.Run{}
			}
			w = writer.New(o.IOStreams, cliParams)
		}
		if w != nil {
			w.WarnStderrf("solution validation reported %d error(s), %d warning(s):", result.ErrorCount, result.WarnCount)
		}

		// Render findings via the shared renderer so the format matches
		// 'validate solution'. Redirect the renderer's stdout to stderr so
		// resolver JSON on stdout stays clean.
		if o.IOStreams != nil {
			errStreams := &terminal.IOStreams{
				In:           o.IOStreams.In,
				Out:          o.IOStreams.ErrOut,
				ErrOut:       o.IOStreams.ErrOut,
				ColorEnabled: o.IOStreams.ColorEnabled,
			}
			appName := o.BinaryName
			if appName == "" {
				appName = settings.CliBinaryName
			}
			noColor := false
			if o.CliParams != nil {
				noColor = o.CliParams.NoColor
			}
			lintFlags := cmdflags.KvxOutputFlags{Output: "table"}
			if renderErr := validaterender.Result(ctx, result, appName+" validate resolver", errStreams, lintFlags, noColor); renderErr != nil {
				return renderErr
			}
		}
	}

	if result.ErrorCount > 0 {
		return exitcode.WithCode(
			fmt.Errorf("validation failed: %d error(s)", result.ErrorCount),
			exitcode.ValidationFailed,
		)
	}
	if o.Strict && result.WarnCount > 0 {
		return exitcode.WithCode(
			fmt.Errorf("validation failed: %d warning(s) (strict mode)", result.WarnCount),
			exitcode.ValidationFailed,
		)
	}

	return nil
}

// failStructured renders a resolver-run failure so that machine-readable output
// formats (json/yaml) still emit a parseable document on stdout instead of an
// empty stdout with a stderr-only error. In structured mode it attaches a
// failure envelope (__status/__diagnostics) to the (possibly nil or partial)
// results map, writes it to stdout, emits a one-line human error to stderr, and
// returns the coded error. For human formats (table/quiet/interactive) it falls
// back to the stderr-only exitWithCode behavior.
func (o *ResolverOptions) failStructured(ctx context.Context, results map[string]any, err error, code int) error {
	redactedErr := redact.DisplayError(err, o.humanDisplaySensitiveValues(), redact.FromContext(ctx))
	if !o.isStructuredOutput() {
		return o.exitWithCode(ctx, redactedErr, code)
	}
	results = execute.InjectResolverFailureEnvelope(results, err)
	results[execute.DiagnosticsKey] = execute.RedactDisplayValue(results[execute.DiagnosticsKey], o.credentialValues, redact.FromContext(ctx))
	if writeErr := o.writeResolverOutput(ctx, results, o.BinaryName+" run resolver"); writeErr != nil {
		// Fall back to the stderr-only path if the structured write itself fails.
		return o.exitWithCode(ctx, redactedErr, code)
	}
	if w := writer.FromContext(ctx); w != nil {
		w.Errorf("%v", redactedErr)
	}
	return exitcode.WithCode(redactedErr, code)
}

type diagnosticEntry struct {
	resolver      string
	phase         int
	message       string
	customMessage string
	failures      []resolver.ValidationFailure
	isValidation  bool
}

func collectDiagnosticEntries(execErr error) []diagnosticEntry {
	if execErr == nil {
		return nil
	}

	var aggExec *resolver.AggregatedExecutionError
	if errors.As(execErr, &aggExec) {
		entries := make([]diagnosticEntry, 0, len(aggExec.Errors))
		for _, fr := range aggExec.Errors {
			if fr == nil {
				continue
			}
			var aggVal *resolver.AggregatedValidationError
			if fr.Err != nil && errors.As(fr.Err, &aggVal) {
				entries = append(entries, diagnosticEntry{
					resolver:      cmp.Or(aggVal.ResolverName, fr.ResolverName),
					phase:         fr.Phase,
					customMessage: aggVal.CustomMessage,
					failures:      aggVal.Failures,
					isValidation:  true,
				})
				continue
			}
			msg := fr.ErrMessage
			if msg == "" && fr.Err != nil {
				msg = fr.Err.Error()
			}
			entries = append(entries, diagnosticEntry{
				resolver: fr.ResolverName,
				phase:    fr.Phase,
				message:  msg,
			})
		}
		slices.SortFunc(entries, func(a, b diagnosticEntry) int {
			return cmp.Or(cmp.Compare(a.phase, b.phase), cmp.Compare(a.resolver, b.resolver), cmp.Compare(a.message, b.message))
		})
		return entries
	}

	var aggVal *resolver.AggregatedValidationError
	if errors.As(execErr, &aggVal) {
		return []diagnosticEntry{{
			resolver:      aggVal.ResolverName,
			customMessage: aggVal.CustomMessage,
			failures:      aggVal.Failures,
			isValidation:  true,
		}}
	}

	var aggDef *resolver.AggregatedDeferredValidationError
	if errors.As(execErr, &aggDef) {
		entries := make([]diagnosticEntry, 0, len(aggDef.Failures))
		for _, rf := range aggDef.Failures {
			entries = append(entries, diagnosticEntry{
				resolver:     rf.ResolverName,
				failures:     rf.Failures,
				isValidation: true,
			})
		}
		return entries
	}

	diags := execute.DiagnosticsFromError(execErr)
	entries := make([]diagnosticEntry, 0, len(diags))
	for _, d := range diags {
		entries = append(entries, diagnosticEntry{
			resolver: d.Resolver,
			phase:    d.Phase,
			message:  d.Message,
		})
	}
	return entries
}

func cleanValidationRuleMessage(f resolver.ValidationFailure) string {
	msg := strings.TrimSpace(f.Error())
	return strings.TrimPrefix(msg, "validation: ")
}

func stripResolverPrefix(msg, resolverName string) string {
	trimmed := strings.TrimSpace(msg)
	if resolverName == "" {
		return trimmed
	}
	prefixes := []string{
		fmt.Sprintf("resolver %q failed: ", resolverName),
		fmt.Sprintf("resolver %q: ", resolverName),
		fmt.Sprintf("resolver %q ", resolverName),
	}
	for {
		matched := false
		for _, prefix := range prefixes {
			if strings.HasPrefix(trimmed, prefix) {
				trimmed = strings.TrimSpace(strings.TrimPrefix(trimmed, prefix))
				matched = true
				break
			}
		}
		if !matched {
			return trimmed
		}
	}
}

func renderDiagnosticEntry(w *writer.Writer, entry diagnosticEntry, scrub func(string) string) {
	if entry.isValidation {
		name := entry.resolver
		switch {
		case entry.customMessage != "":
			msg := scrub(entry.customMessage)
			if name != "" {
				w.Sublinef("- %s: %s", name, msg)
			} else {
				w.Sublinef("- %s", msg)
			}
		case len(entry.failures) == 1:
			msg := scrub(cleanValidationRuleMessage(entry.failures[0]))
			if name != "" {
				w.Sublinef("- %s: %s", name, msg)
			} else {
				w.Sublinef("- %s", msg)
			}
		case len(entry.failures) > 1:
			if name != "" {
				w.Sublinef("- %s:", name)
			}
			for _, f := range entry.failures {
				msg := scrub(cleanValidationRuleMessage(f))
				if name != "" {
					w.Sublinef("  - %s", msg)
				} else {
					w.Sublinef("- %s", msg)
				}
			}
		default:
			if name != "" {
				w.Sublinef("- %s: validation failed", name)
			} else {
				w.Sublinef("- validation failed")
			}
		}
		return
	}

	msg := scrub(stripResolverPrefix(entry.message, entry.resolver))
	if entry.resolver != "" {
		w.Sublinef("- %s: %s", entry.resolver, msg)
	} else {
		w.Sublinef("- %s", msg)
	}
}

// renderResolverDiagnostics writes a human-readable summary of resolver
// failures to stderr. It is used by the non-fatal inspection path so the
// resolved values on stdout are not polluted. It handles both validation-only
// failures (a soft gate) and resolve/transform failures (a hard failure): the
// heading and the --on-validation-error hint adapt to the failure kind so the
// message never claims a hard failure is merely a validation issue.
func (o *sharedResolverOptions) renderResolverDiagnostics(ctx context.Context, execErr error) {
	w := writer.FromContext(ctx)
	if w == nil {
		// Fall back to a writer built from the command's IO streams so
		// diagnostics are still emitted when the caller did not seed a writer
		// into the context (e.g. embedders or direct Run invocations).
		if o.IOStreams == nil {
			return
		}
		cliParams := o.CliParams
		if cliParams == nil {
			// Writer methods dereference cliParams; default it so direct
			// ResolverOptions.Run() calls outside the cobra wiring do not panic.
			cliParams = &settings.Run{}
		}
		w = writer.New(o.IOStreams, cliParams, writer.WithHumanToStderr())
	} else {
		// Ensure Sublinef and Hintf always route to stderr even when the root
		// writer uses stdout for human output (such as table mode).
		w = w.Clone(writer.WithHumanToStderr())
	}

	sensitiveVals := o.humanDisplaySensitiveValues()
	tracker := redact.FromContext(ctx)
	scrub := func(s string) string {
		redacted, _ := execute.RedactDisplayValue(s, sensitiveVals, tracker).(string)
		return redacted
	}

	entries := collectDiagnosticEntries(execErr)
	validationOnly := execute.IsValidationOnlyFailure(execErr)
	if len(entries) == 0 {
		errMsg := scrub(execErr.Error())
		if validationOnly {
			w.WarnStderrf("resolver validation failed: %s", errMsg)
		} else {
			w.WarnStderrf("resolver execution failed: %s", errMsg)
		}
		return
	}

	if validationOnly {
		w.WarnStderrf("%d resolver(s) failed validation:", len(entries))
	} else {
		w.WarnStderrf("%d resolver(s) failed:", len(entries))
	}
	for _, entry := range entries {
		renderDiagnosticEntry(w, entry, scrub)
	}
	// The hint only applies to validation-only failures, which exit 0 under the
	// "warn" policy. Resolve/transform failures always exit non-zero, and under
	// the "error" policy validation failures already exit non-zero, so suppress
	// the hint in those cases to avoid implying the exit code is opt-in.
	if validationOnly && o.validationPolicy != settings.ValidationError {
		binName := o.resolveBinaryName(ctx, "")
		cmdPrefix := settings.CommandPrefixFromContext(ctx)
		if len(cmdPrefix) == 0 && o.CliParams != nil {
			cmdPrefix = o.CliParams.CommandPrefix
		}
		invPrefix := settings.InvocationPrefix(binName, cmdPrefix)
		w.Hintf("run '%s validate resolver' or pass --on-validation-error=error to exit non-zero", invPrefix)
	}
}

// showResolverGraph renders the resolver dependency graph without executing providers
func (o *ResolverOptions) showResolverGraph(ctx context.Context, resolvers []*resolver.Resolver, reg providerLookup) error {
	var lookup resolver.DescriptorLookup
	if reg != nil {
		lookup = reg.DescriptorLookup()
	}

	graph, err := resolver.BuildGraph(resolvers, lookup)
	if err != nil {
		return o.exitWithCode(ctx, fmt.Errorf("failed to build dependency graph: %w", err), exitcode.InvalidInput)
	}

	format := strings.ToLower(strings.TrimSpace(o.GraphFormat))
	switch format {
	case "", "ascii", "graph":
		view := graphview.FromResolverGraph(graph)
		if err := o.writeGraphView(ctx, view, o.BinaryName+" run resolver"); err != nil {
			code := exitcode.GeneralError
			if o.Interactive && (o.IOStreams == nil || !kvx.IsTerminal(o.IOStreams.Out)) {
				code = exitcode.InvalidInput
			}
			return o.exitWithCode(ctx, fmt.Errorf("failed to render graph: %w", err), code)
		}
		return nil
	case "dot", "mermaid", "json":
		if o.Interactive {
			return o.exitWithCode(ctx,
				fmt.Errorf("--interactive is not supported with --graph-format=%s; use ascii or graph format", o.GraphFormat),
				exitcode.InvalidInput)
		}
		if err := execute.RenderGraph(o.IOStreams.Out, graph, graph, format); err != nil {
			return o.exitWithCode(ctx, fmt.Errorf("failed to render graph: %w", err), exitcode.GeneralError)
		}
		return nil
	default:
		return o.exitWithCode(ctx,
			fmt.Errorf("unsupported graph format: %s (supported: ascii, graph, dot, mermaid, json)", o.GraphFormat),
			exitcode.InvalidInput)
	}
}

// writeGraphView renders a graphview.View via kvx FormatGraph (or interactive
// x-kvx-graph TUI when Interactive is set).
func (o *ResolverOptions) writeGraphView(ctx context.Context, view *graphview.View, appName string) error {
	filtered, err := graphview.FilterWhere(view, o.Where)
	if err != nil {
		return err
	}
	noColor := o.CliParams != nil && o.CliParams.NoColor
	flagsCopy := o.KvxOutputFlags
	flagsCopy.Where = ""
	kvxOpts := cmdflags.ToKvxOutputOptions(
		&flagsCopy,
		kvx.WithIOStreams(o.IOStreams),
		kvx.WithOutputContext(ctx),
		kvx.WithOutputFormat(kvx.OutputFormatGraph),
		kvx.WithOutputNoColor(noColor),
		kvx.WithOutputAppName(appName),
		kvx.WithOutputDisplaySchemaJSON(graphview.SchemaJSON()),
	)
	if err := cmdflags.ValidateInteractiveOutputOptions(kvxOpts); err != nil {
		return err
	}
	return kvxOpts.Write(filtered)
}

// showResolverSnapshot executes resolvers and saves the execution state as a snapshot file
func (o *ResolverOptions) showResolverSnapshot(
	ctx context.Context,
	sol *solution.Solution,
	resolvers []*resolver.Resolver,
	params map[string]any,
	reg providerLookup,
) error {
	lgr := logger.FromContext(ctx)

	// Wire skip-transform flag into shared options for executeResolvers
	if o.SkipTransform {
		o.sharedResolverOptions.SkipTransform = true
	}

	// Capture the snapshot even when validation fails: use the non-fatal "warn"
	// policy so executeResolvers keeps the populated resolver context and the
	// snapshot reflects partial values.
	o.validationPolicy = settings.ValidationWarn

	start := time.Now()

	// Execute resolvers
	_, resolverCtx, err := o.executeResolvers(ctx, sol, resolvers, params, reg)
	elapsed := time.Since(start)

	status := resolver.ExecutionStatusSuccess
	if err != nil {
		lgr.V(1).Info("resolver execution completed with errors", "error", err)
		status = resolver.ExecutionStatusFailed
		// Continue to capture snapshot even with errors
	}
	if resolverCtx == nil {
		resolverCtx = resolver.NewContext()
	}

	// Re-inject resolver context into context.Context for CaptureSnapshot
	snapshotCtx := resolver.WithContext(ctx, resolverCtx)

	versionStr := ""
	if sol.Metadata.Version != nil {
		versionStr = sol.Metadata.Version.String()
	}

	snapshot, err := resolver.CaptureSnapshot(
		snapshotCtx,
		sol.Metadata.Name,
		versionStr,
		settings.VersionInformation.BuildVersion,
		params,
		elapsed,
		status,
	)
	if err != nil {
		return o.exitWithCode(ctx, fmt.Errorf("failed to capture snapshot: %w", err), exitcode.GeneralError)
	}

	// Redact sensitive values if requested
	if o.Redact {
		lgr.V(1).Info("redacting sensitive values")
		resolverLikes := make([]resolver.ResolverLike, 0, len(resolvers))
		for _, r := range resolvers {
			resolverLikes = append(resolverLikes, &resolverAdapter{name: r.Name, sensitive: r.Sensitive})
		}
		resolver.RedactSensitiveValues(snapshot, resolverLikes)
	}

	// Save snapshot
	lgr.V(1).Info("saving snapshot", "output", o.SnapshotFile)
	if err := resolver.SaveSnapshot(snapshot, o.SnapshotFile); err != nil {
		return o.exitWithCode(ctx, fmt.Errorf("failed to save snapshot: %w", err), exitcode.GeneralError)
	}

	if w := writer.FromContext(ctx); w != nil {
		w.Successf("Snapshot saved to %s", o.SnapshotFile)
		solutionLine := fmt.Sprintf("  Solution: %s", snapshot.Metadata.Solution)
		if snapshot.Metadata.Version != "" {
			solutionLine += fmt.Sprintf(" (v%s)", snapshot.Metadata.Version)
		}
		w.Plainln(solutionLine)
		w.Plainlnf("  Resolvers: %d", len(snapshot.Resolvers))
		w.Plainlnf("  Duration: %s", snapshot.Metadata.TotalDuration)
		w.Plainlnf("  Status: %s", snapshot.Metadata.Status)
	}

	return nil
}

// resolverNamesString returns a comma-separated string of resolver names
func resolverNamesString(resolvers []*resolver.Resolver) string {
	names := make([]string, len(resolvers))
	for i, r := range resolvers {
		names[i] = r.Name
	}
	return strings.Join(names, ", ")
}

// resolverAdapter adapts a Resolver's fields to the ResolverLike interface
type resolverAdapter struct {
	name      string
	sensitive bool
}

func (a *resolverAdapter) GetName() string    { return a.name }
func (a *resolverAdapter) GetSensitive() bool { return a.sensitive }

type solutionHelpConfig struct {
	commandName    string
	discoveryMode  settings.DiscoveryMode
	argPolicy      load.ArgPolicy
	positionalRef  bool
	includeActions bool
}

var (
	resolverHelpConfig = solutionHelpConfig{
		commandName:   "run resolver",
		discoveryMode: settings.DiscoveryModeResolver,
		argPolicy:     load.ArgsAreNamesOrCatalog,
	}
	solutionRunHelpConfig = solutionHelpConfig{
		commandName:    "run solution",
		discoveryMode:  settings.DiscoveryModeSolution,
		argPolicy:      load.ArgsAreNames,
		positionalRef:  true,
		includeActions: true,
	}
	actionRunHelpConfig = solutionHelpConfig{
		commandName:    "run action",
		discoveryMode:  settings.DiscoveryModeAction,
		argPolicy:      load.ArgsAreNames,
		includeActions: true,
	}
)

// setResolverHelpFunc installs a custom help function that appends dynamic
// resolver input documentation when a solution file is available.
// For example, `scafctl run resolver -f solution.yaml --help` will show the
// standard command help plus the solution's resolver parameter table.
func setResolverHelpFunc(cmd *cobra.Command, cliParams *settings.Run, ioStreams *terminal.IOStreams) {
	setSolutionHelpFunc(cmd, cliParams, ioStreams, resolverHelpConfig)
}

// setSolutionHelpFunc installs a custom help function that appends dynamic
// solution parameter (and optionally action) documentation when a solution
// source is provided or auto-discovered for cmd's discovery mode.
func setSolutionHelpFunc(cmd *cobra.Command, cliParams *settings.Run, ioStreams *terminal.IOStreams, cfg solutionHelpConfig) {
	defaultHelp := cmd.HelpFunc()
	cmd.SetHelpFunc(func(c *cobra.Command, args []string) {
		// Cobra skips PersistentPreRun on --help; seed cliParams, config, and
		// catalog aliases into context when absent so embedder defaults and
		// configured catalogs still govern help-time resolution.
		ctx := c.Context()
		if ctx == nil {
			ctx = context.Background()
		}
		ctx = helpDiscoveryContext(ctx, c, cliParams, args)
		c.SetContext(ctx)

		// Render the default help first
		defaultHelp(c, args)

		// Load the solution (best effort -- don't fail help on errors)
		sol := loadHelpSolutionWithConfig(ctx, c, ioStreams, args, cfg)
		if sol == nil {
			return
		}

		if helpText := resolverdetail.FormatResolverInputHelp(sol); helpText != "" {
			fmt.Fprintln(c.OutOrStdout())
			fmt.Fprint(c.OutOrStdout(), helpText)
		}
		if cfg.includeActions {
			if actionText := formatSolutionActionHelp(sol); actionText != "" {
				fmt.Fprintln(c.OutOrStdout())
				fmt.Fprint(c.OutOrStdout(), actionText)
			}
		}
	})
}

func formatSolutionActionHelp(sol *solution.Solution) string {
	if sol == nil || !sol.Spec.HasWorkflow() || sol.Spec.Workflow == nil || len(sol.Spec.Workflow.Actions) == 0 {
		return ""
	}
	names := slices.Sorted(maps.Keys(sol.Spec.Workflow.Actions))
	actions := make([]inspect.ActionUsage, 0, len(names))
	for _, name := range names {
		act := sol.Spec.Workflow.Actions[name]
		if act == nil || act.Internal {
			continue
		}
		actions = append(actions, inspect.ActionUsage{
			Name:        name,
			Alias:       act.Alias,
			Description: act.Description,
			Default:     !act.Explicit && act.When == nil,
		})
	}
	if len(actions) == 0 {
		return ""
	}
	solutionName := sol.Metadata.Name
	if solutionName == "" {
		solutionName = "unknown"
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "Solution Actions (%s):\n", solutionName)
	for _, line := range inspect.FormatAvailableActions(actions) {
		sb.WriteString(line + "\n")
	}
	return sb.String()
}

// helpDiscoveryContext seeds settings, loaded configuration, and the catalog
// alias index into ctx for --help when PersistentPreRun is skipped.
func helpDiscoveryContext(ctx context.Context, c *cobra.Command, cliParams *settings.Run, helpArgs []string) context.Context {
	effective := *settings.NewCliParams()
	if cliParams != nil {
		effective = *cliParams
	}
	if existing, ok := settings.FromContext(ctx); ok && existing != nil {
		effective = *existing
	}

	cfg := config.FromContext(ctx)
	loadedCfg := false
	if cfg == nil {
		binaryName := effective.BinaryName
		if binaryName == "" {
			binaryName = settings.CliBinaryName
		}
		opts := []config.ManagerOption{config.WithEnvPrefix(settings.SafeEnvPrefix(binaryName))}
		if c != nil && c.Root() != nil {
			if raw := c.Root().Annotations["configDefaults"]; raw != "" {
				opts = append(opts, config.WithBaseConfig([]byte(raw)))
			}
		}
		cfgPath := extractHelpConfigPath(c, helpArgs)
		cfg, _ = config.NewManager(cfgPath, opts...).Load()
		loadedCfg = cfg != nil
	}
	if cfg != nil {
		if len(effective.ActionDiscoveryFileNames) == 0 {
			effective.ActionDiscoveryFileNames = append([]string(nil), cfg.Discovery.ActionFiles...)
		}
		if len(effective.SolutionDiscoveryFileNames) == 0 {
			effective.SolutionDiscoveryFileNames = append([]string(nil), cfg.Discovery.AdditionalFileNames...)
		}
		if loadedCfg {
			ctx = config.WithConfig(ctx, cfg)
			ctx = catalogindex.WithIndex(ctx, catalogindex.FromConfig(cfg))
		}
	}
	ctx, _, _ = resolveHelpCwd(ctx, c, helpArgs)
	return settings.IntoContext(ctx, &effective)
}

func extractHelpCwdPath(c *cobra.Command, helpArgs []string) (string, bool) {
	if c != nil {
		if f := c.Flag("cwd"); f != nil && f.Changed {
			return f.Value.String(), true
		}
	}
	rawArgs := helpArgs
	if len(rawArgs) == 0 {
		rawArgs = os.Args
	}
	for i, arg := range rawArgs {
		if arg == "--" {
			break
		}
		switch {
		case (arg == "-C" || arg == "--cwd") && i+1 < len(rawArgs):
			return rawArgs[i+1], true
		case strings.HasPrefix(arg, "-C="):
			return strings.TrimPrefix(arg, "-C="), true
		case strings.HasPrefix(arg, "--cwd="):
			return strings.TrimPrefix(arg, "--cwd="), true
		}
	}
	return "", false
}

// resolveHelpCwd injects a validated --cwd override into ctx for best-effort
// --help discovery and reports whether an explicit --cwd was supplied and
// whether that directory exists. An explicit CLI flag takes precedence over a
// working directory pre-populated on ctx by an embedder or caller.
func resolveHelpCwd(ctx context.Context, c *cobra.Command, rawArgs []string) (context.Context, bool, bool) {
	cwdPath, set := extractHelpCwdPath(c, rawArgs)
	if set {
		if cwdPath == "" {
			return ctx, true, true
		}
		absCwd, err := provider.ValidateDirectory(cwdPath)
		if err != nil {
			return ctx, true, false
		}
		return provider.WithWorkingDirectory(ctx, absCwd), true, true
	}
	if cwd, ok := provider.WorkingDirectoryFromContext(ctx); ok && cwd != "" {
		return ctx, true, true
	}
	return ctx, false, true
}

func extractHelpConfigPath(c *cobra.Command, helpArgs []string) string {
	var defaultPath string
	if c != nil {
		if f := c.Flag("config"); f != nil {
			if f.Changed {
				return f.Value.String()
			}
			defaultPath = f.Value.String()
		}
	}
	rawArgs := helpArgs
	if len(rawArgs) == 0 {
		rawArgs = os.Args
	}
	for i, arg := range rawArgs {
		if arg == "--" {
			break
		}
		switch {
		case arg == "--config" && i+1 < len(rawArgs):
			return rawArgs[i+1]
		case strings.HasPrefix(arg, "--config="):
			return strings.TrimPrefix(arg, "--config=")
		}
	}
	return defaultPath
}

// resolveActionResolverNames delegates to execute.NamedActionsResolverRefs to
// extract the resolver names referenced by the requested action(s), enforcing
// the CLI zero-reference error unless --resolve-all is set.
func (o *ResolverOptions) resolveActionResolverNames(sol *solution.Solution, lookup resolver.DescriptorLookup) ([]string, error) {
	names, err := execute.NamedActionsResolverRefs(sol, o.Actions, lookup)
	if err != nil {
		return nil, err
	}
	if len(names) == 0 && !o.ResolveAll {
		if len(o.Actions) == 1 {
			return nil, fmt.Errorf("action %q does not reference any resolvers in its inputs or conditions", o.Actions[0])
		}
		return nil, fmt.Errorf("actions %v do not reference any resolvers in their inputs or conditions", o.Actions)
	}
	return names, nil
}

// localSolutionFile returns the local solution file selected by sel: the -f
// path as given, or the discovered file relative to cwd. It is empty for
// sources without a local file (stdin, URL, catalog).
func localSolutionFile(sel load.Selection, cwd string) string {
	if sel.Source.Kind == source.KindLocalFile {
		return sel.Source.Ref
	}
	if len(sel.Discovered) == 0 {
		return ""
	}
	path := sel.Discovered[0].Path
	if rel, err := stdfilepath.Rel(cwd, path); err == nil {
		return rel
	}
	return path
}

type helpSourceSpec struct {
	source     source.Classification
	hasSource  bool
	invalid    bool
	catalog    string
	version    string
	preRelease bool
	noCache    bool
}

// extractSolutionPath determines the solution reference or file path from:
// 1. The -f/--file or -s/--solution flag values
// 2. os.Args as a fallback (scanning for -f/--file or -s/--solution)
// 3. Auto-discovery in the current directory when no explicit source flag was passed
func extractSolutionPath(c *cobra.Command) string {
	return extractSolutionPathWithArgs(c, nil)
}

func extractSolutionPathWithArgs(c *cobra.Command, helpArgs []string) string {
	spec := extractHelpSourceWithArgs(c, helpArgs)
	if spec.invalid {
		return ""
	}
	if spec.hasSource {
		return spec.source.Ref
	}
	if spec.catalog != "" || spec.version != "" {
		return ""
	}

	rawArgs := helpArgs
	if len(rawArgs) == 0 {
		rawArgs = os.Args
	}

	// Final fallback: auto-discover the solution file using the same discovery
	// mode as Run (--action prefers action files; otherwise solution-first with
	// action-file fallback). Help is best effort, so nothing found (or a command
	// run without a context) shows no inputs.
	ctx := c.Context()
	if ctx == nil {
		ctx = context.Background()
	}
	ctx, explicitCwd, validCwd := resolveHelpCwd(ctx, c, rawArgs)
	if !validCwd {
		return ""
	}
	mode := settings.DiscoveryModeResolver
	if hasActionFlag(c, rawArgs) {
		mode = settings.DiscoveryModeAction
	}
	discoverOpts := []load.DiscoverOption{load.WithDiscoveryMode(mode)}
	if mode == settings.DiscoveryModeAction && !explicitCwd {
		discoverOpts = append(discoverOpts, load.WithWalkParents(true))
	}
	path, _ := load.DiscoverPath(ctx, load.DiscoveryRiskLow, discoverOpts...)
	return path
}

func extractHelpSourceWithArgs(c *cobra.Command, helpArgs []string) helpSourceSpec {
	return extractHelpSourceWithConfig(c, helpArgs, resolverHelpConfig)
}

func extractHelpSourceWithConfig(c *cobra.Command, helpArgs []string, cfg solutionHelpConfig) helpSourceSpec {
	var fileVal, solVal, catalogVal, versionVal string
	var preRelease, noCache bool

	if f := c.Flags().Lookup("file"); f != nil && f.Value.String() != "" {
		fileVal = f.Value.String()
	}
	if !cfg.positionalRef {
		if s := c.Flags().Lookup("solution"); s != nil && s.Value.String() != "" {
			solVal = s.Value.String()
		}
	}
	if cat := c.Flags().Lookup("catalog"); cat != nil && cat.Value.String() != "" {
		catalogVal = cat.Value.String()
	}
	if ver := c.Flags().Lookup("version"); ver != nil && ver.Value.String() != "" {
		versionVal = ver.Value.String()
	}
	if pr, err := c.Flags().GetBool("pre-release"); err == nil && pr {
		preRelease = true
	}
	if nc, err := c.Flags().GetBool("no-cache"); err == nil && nc {
		noCache = true
	}

	rawArgs := helpArgs
	if len(rawArgs) == 0 {
		rawArgs = os.Args
	}

	// Scan rawArgs as fallback for flags placed after --help or when flags are unparsed.
	for i, arg := range rawArgs {
		if arg == "--" {
			break
		}
		switch {
		case (arg == "-f" || arg == "--file") && i+1 < len(rawArgs):
			if fileVal == "" {
				fileVal = rawArgs[i+1]
			}
		case strings.HasPrefix(arg, "-f="):
			if fileVal == "" {
				fileVal = strings.TrimPrefix(arg, "-f=")
			}
		case strings.HasPrefix(arg, "--file="):
			if fileVal == "" {
				fileVal = strings.TrimPrefix(arg, "--file=")
			}
		case !cfg.positionalRef && (arg == "-s" || arg == "--solution") && i+1 < len(rawArgs):
			if solVal == "" {
				solVal = rawArgs[i+1]
			}
		case !cfg.positionalRef && strings.HasPrefix(arg, "-s="):
			if solVal == "" {
				solVal = strings.TrimPrefix(arg, "-s=")
			}
		case !cfg.positionalRef && strings.HasPrefix(arg, "--solution="):
			if solVal == "" {
				solVal = strings.TrimPrefix(arg, "--solution=")
			}
		case (arg == "-c" || arg == "--catalog") && i+1 < len(rawArgs):
			if catalogVal == "" {
				catalogVal = rawArgs[i+1]
			}
		case strings.HasPrefix(arg, "-c="):
			if catalogVal == "" {
				catalogVal = strings.TrimPrefix(arg, "-c=")
			}
		case strings.HasPrefix(arg, "--catalog="):
			if catalogVal == "" {
				catalogVal = strings.TrimPrefix(arg, "--catalog=")
			}
		case arg == "--version" && i+1 < len(rawArgs):
			if versionVal == "" {
				versionVal = rawArgs[i+1]
			}
		case strings.HasPrefix(arg, "--version="):
			if versionVal == "" {
				versionVal = strings.TrimPrefix(arg, "--version=")
			}
		case arg == "--pre-release" || arg == "--pre-release=true":
			preRelease = true
		case arg == "--no-cache" || arg == "--no-cache=true":
			noCache = true
		}
	}

	srcOpts := []source.Option{
		source.WithCatalog(catalogVal),
		source.WithVersion(versionVal),
	}
	cmdName := cfg.commandName
	if cmdName == "" {
		cmdName = "run resolver"
	}

	if solVal != "" {
		if _, err := source.ValidateSolutionFlag(solVal, fileVal, cmdName); err != nil {
			return helpSourceSpec{invalid: true}
		}
		cls, err := source.Classify(solVal, srcOpts...)
		if err != nil {
			return helpSourceSpec{invalid: true}
		}
		return helpSourceSpec{
			source:     cls,
			hasSource:  true,
			catalog:    catalogVal,
			version:    versionVal,
			preRelease: preRelease,
			noCache:    noCache,
		}
	}
	if fileVal != "" {
		if cfg.positionalRef {
			if _, err := source.ValidateFileFlagPositional(fileVal, cmdName); err != nil {
				return helpSourceSpec{invalid: true}
			}
		} else {
			if _, err := source.ValidateFileFlagSolution(fileVal, cmdName); err != nil {
				return helpSourceSpec{invalid: true}
			}
		}
		cls, err := source.Classify(fileVal, srcOpts...)
		if err != nil {
			return helpSourceSpec{invalid: true}
		}
		return helpSourceSpec{
			source:     cls,
			hasSource:  true,
			catalog:    catalogVal,
			version:    versionVal,
			preRelease: preRelease,
			noCache:    noCache,
		}
	}
	return helpSourceSpec{
		catalog:    catalogVal,
		version:    versionVal,
		preRelease: preRelease,
		noCache:    noCache,
	}
}

const helpSolutionLoadTimeout = 3 * time.Second

func loadHelpSolutionWithConfig(ctx context.Context, c *cobra.Command, ioStreams *terminal.IOStreams, helpArgs []string, cfg solutionHelpConfig) *solution.Solution {
	if ctx.Err() != nil {
		return nil
	}
	spec := extractHelpSourceWithConfig(c, helpArgs, cfg)
	if spec.invalid {
		return nil
	}
	helpCtx, cancel := context.WithTimeout(ctx, helpSolutionLoadTimeout)
	defer cancel()
	ctx = helpCtx
	if spec.preRelease {
		ctx = catalog.WithIncludePreRelease(ctx)
	}

	rawArgs := helpArgs
	if len(rawArgs) == 0 {
		rawArgs = os.Args
	}
	ctx, explicitCwd, validCwd := resolveHelpCwd(ctx, c, rawArgs)
	if !spec.hasSource && !validCwd {
		return nil
	}
	mode := cfg.discoveryMode
	if mode == settings.DiscoveryModeResolver && hasActionFlag(c, rawArgs) {
		mode = settings.DiscoveryModeAction
	}

	var stdinReader io.Reader
	if spec.hasSource && spec.source.Kind == source.KindStdin {
		rawIn := c.InOrStdin()
		if ioStreams != nil && ioStreams.In != nil {
			rawIn = ioStreams.In
		}
		data, ok := readHelpStdinBounded(ctx, rawIn)
		if !ok {
			return nil
		}
		stdinReader = bytes.NewReader(data)
	}

	lgr := logger.FromContext(ctx)
	routerOpts := load.CLIRouterOptions(stdinReader, spec.noCache, mode)
	if !spec.hasSource && mode == settings.DiscoveryModeAction && !explicitCwd {
		routerOpts = append(routerOpts, load.WithDiscoverOptions(load.WithWalkParents(true)))
	}
	router := load.NewRouterFromContext(ctx, *lgr, routerOpts...)
	if spec.hasSource {
		ms, err := router.Load(ctx, spec.source)
		if err != nil || ms == nil {
			return nil
		}
		return ms.Solution
	}

	positionalNames, _ := splitNamesAndParams(c.Flags().Args())
	var (
		sel load.Selection
		err error
	)
	if cfg.positionalRef {
		if len(positionalNames) >= 2 {
			return nil
		}
		explicitRef := ""
		if len(positionalNames) == 1 {
			cmdName := cfg.commandName
			if cmdName == "" {
				cmdName = "run solution"
			}
			if _, valErr := source.ValidatePositionalRef(positionalNames[0], "", cmdName); valErr != nil {
				return nil
			}
			explicitRef = positionalNames[0]
		}
		sel, err = router.Select(ctx, explicitRef, nil, load.ArgsAreNames,
			source.WithCatalog(spec.catalog),
			source.WithVersion(spec.version),
		)
	} else {
		sel, err = router.Select(ctx, "", positionalNames, cfg.argPolicy,
			source.WithCatalog(spec.catalog),
			source.WithVersion(spec.version),
		)
	}
	if err != nil {
		return nil
	}
	ms, err := router.SelectionLoader(sel).Load(ctx, sel.Source)
	if err != nil || ms == nil {
		return nil
	}
	return ms.Solution
}

// readHelpStdinBounded reads help-time stdin input without blocking past ctx's
// deadline or on interactive terminals and blocking OS streams. It reads
// regular files (e.g., redirected `< solution.yaml`), cancellable
// *io.PipeReader streams, and concrete in-memory readers (including those
// wrapped with io.NopCloser). Terminals, non-regular *os.File streams
// (pipes/FIFOs/sockets), and arbitrary wrappers such as bufio.Reader around an
// open pipe are skipped so best-effort --help never hangs waiting for an open
// producer.
func readHelpStdinBounded(ctx context.Context, r io.Reader) ([]byte, bool) {
	if r == nil || ctx.Err() != nil {
		return nil, false
	}
	r = unwrapNopCloser(r)
	if r == nil {
		return nil, false
	}
	if f, ok := r.(*os.File); ok {
		if kvx.IsTerminal(f) {
			return nil, false
		}
		fi, err := f.Stat()
		if err != nil || !fi.Mode().IsRegular() {
			return nil, false
		}
		data, readErr := io.ReadAll(f)
		return data, readErr == nil
	}
	if pr, ok := r.(*io.PipeReader); ok {
		done := make(chan struct{})
		watcherDone := make(chan struct{})
		go func() {
			defer close(watcherDone)
			select {
			case <-ctx.Done():
				_ = pr.CloseWithError(ctx.Err())
			case <-done:
			}
		}()
		data, err := io.ReadAll(pr)
		close(done)
		<-watcherDone
		if err != nil {
			return nil, false
		}
		return data, true
	}
	// Accept only concrete non-blocking in-memory readers. Unknown wrappers
	// (including arbitrary io.WriterTo types such as *bufio.Reader) are skipped
	// because they may wrap a blocking pipe that ignores context cancellation.
	switch r.(type) {
	case *bytes.Buffer, *bytes.Reader, *strings.Reader:
		data, err := io.ReadAll(r)
		return data, err == nil
	default:
		return nil, false
	}
}

// unwrapNopCloser strips stdlib io.NopCloser wrappers (which embed an exported
// Reader field) so readHelpStdinBounded can inspect the concrete underlying
// reader type rather than treating all io.WriterTo wrappers as non-blocking.
func unwrapNopCloser(r io.Reader) io.Reader {
	for r != nil {
		rv := reflect.ValueOf(r)
		if rv.Kind() != reflect.Struct {
			return r
		}
		rt := rv.Type()
		if rt.PkgPath() != "io" || rt.NumField() != 1 || rt.Field(0).Name != "Reader" {
			return r
		}
		f := rv.Field(0)
		if !f.CanInterface() {
			return r
		}
		inner, ok := f.Interface().(io.Reader)
		if !ok {
			return nil
		}
		r = inner
	}
	return r
}

// hasActionFlag reports whether --action was provided on c or in rawArgs.
func hasActionFlag(c *cobra.Command, rawArgs []string) bool {
	if actions, err := c.Flags().GetStringArray("action"); err == nil && len(actions) > 0 {
		return true
	}
	if actions, err := c.Flags().GetStringSlice("action"); err == nil && len(actions) > 0 {
		return true
	}
	return hasActionFlagInArgs(rawArgs)
}

// hasActionFlagInArgs reports whether args contains a non-empty -a/--action
// flag before any "--" argument terminator.
func hasActionFlagInArgs(args []string) bool {
	for i, arg := range args {
		if arg == "--" {
			break
		}
		if (arg == "--action" || arg == "-a") && i+1 < len(args) && args[i+1] != "" {
			return true
		}
		if strings.HasPrefix(arg, "--action=") && len(arg) > len("--action=") {
			return true
		}
		if strings.HasPrefix(arg, "-a=") && len(arg) > len("-a=") {
			return true
		}
	}
	return false
}
