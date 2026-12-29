// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package run

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/go-logr/logr"
	"github.com/oakwood-commons/scafctl/pkg/action"
	"github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	pkgfilepath "github.com/oakwood-commons/scafctl/pkg/filepath"
	"github.com/oakwood-commons/scafctl/pkg/fingerprint"
	inputflags "github.com/oakwood-commons/scafctl/pkg/flags"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/execute"
	"github.com/oakwood-commons/scafctl/pkg/solution/load"
	"github.com/oakwood-commons/scafctl/pkg/solution/prepare"
	"github.com/oakwood-commons/scafctl/pkg/solution/soltesting"
	"github.com/oakwood-commons/scafctl/pkg/solution/source"
	"github.com/oakwood-commons/scafctl/pkg/state"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/output"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
)

// runCommandRunner defines the interface for command options that can run
type runCommandRunner interface {
	Run(ctx context.Context) error
}

// runCommandConfig holds common configuration for building run commands
type runCommandConfig struct {
	cliParams     *settings.Run
	ioStreams     *terminal.IOStreams
	path          string
	runner        runCommandRunner
	getOutputFn   func() string
	setIOStreamFn func(ios *terminal.IOStreams, cli *settings.Run)
}

// makeRunEFunc creates a RunE function for run subcommands
func makeRunEFunc(cfg runCommandConfig, _ string) func(*cobra.Command, []string) error {
	_ = cfg.path
	return func(cCmd *cobra.Command, args []string) error {
		ctx := settings.IntoContext(cCmd.Context(), cfg.cliParams)

		lgr := logger.FromContext(cCmd.Context())
		if lgr != nil {
			ctx = logger.WithLogger(ctx, lgr)
		}

		// Transfer config from parent context
		if appCfg := config.FromContext(cCmd.Context()); appCfg != nil {
			ctx = config.WithConfig(ctx, appCfg)
		}

		// Transfer auth registry from parent context
		if authRegistry := auth.RegistryFromContext(cCmd.Context()); authRegistry != nil {
			ctx = auth.WithRegistry(ctx, authRegistry)
		}

		// Get writer from parent context or create new one
		w := writer.FromContext(cCmd.Context())
		if w == nil {
			w = writer.New(cfg.ioStreams, cfg.cliParams)
		}
		ctx = writer.WithWriter(ctx, w)

		cfg.setIOStreamFn(cfg.ioStreams, cfg.cliParams)

		// Only validate that there are no unexpected args if the command doesn't
		// explicitly accept positional arguments (via Args field).
		// Commands with Args: cobra.MaximumNArgs(N) handle arg validation themselves.
		if cCmd.Args == nil {
			if err := output.ValidateCommands(args); err != nil {
				w.WriteError(err)
				return exitcode.WithCode(err, exitcode.InvalidInput)
			}
		}

		if currentOutput := cfg.getOutputFn(); currentOutput != "" && currentOutput != "quiet" {
			if err := output.ValidateOutputType(currentOutput, ValidOutputTypes); err != nil {
				w.WriteError(err)
				return exitcode.WithCode(err, exitcode.InvalidInput)
			}
		}

		return cfg.runner.Run(ctx)
	}
}

// ResolverParametersHelp is the help text block for resolver parameter
// passing conventions including positional args, used by run resolver.
const ResolverParametersHelp = `RESOLVER PARAMETERS:
  Parameters can be passed in two equivalent ways:

  1. Positional key=value (recommended):
       key=value         After resolver names or on its own
       key=@-            Read raw stdin as value for key
       key=@file         Read raw file content as value for key
       @file.yaml        Load parameters from a file (parsed as YAML/JSON)
       @-                Read parameters from stdin (parsed as YAML/JSON)

  2. Explicit -r/--resolver flag:
       -r key=value      Repeatable flag
       -r key=val1,val2  Multiple values become an array
       -r key=@-         Read raw stdin as value for key
       -r key=@file      Read raw file content as value for key
       -r @file.yaml     Load parameters from a YAML file
       -r @file.json     Load parameters from a JSON file
       -r @-             Read parameters from stdin (YAML or JSON)

  Both forms can be mixed. When the same key appears multiple
  times, values are merged into an array rather than replaced.

  Note: @- cannot be combined with -f - (both read from stdin).

  Bare words (without '=') are treated as resolver names (or the solution
  reference if -f/-s is not provided — see SOLUTION SOURCE above).
  Words containing '=' or starting with '@' are treated as parameters.`

// ResolverParametersFlagHelp is the help text block for resolver parameter
// passing on run solution, supporting both positional key=value/@file/@-
// arguments after [name[@version]] and explicit -r/--resolver flags.
const ResolverParametersFlagHelp = `RESOLVER PARAMETERS:
  Parameters can be passed in two equivalent ways:

  1. Positional key=value (recommended):
       key=value         After [name[@version]] or on its own
       key=@-            Read raw stdin as value for key
       key=@file         Read raw file content as value for key
       @file.yaml        Load parameters from a file (parsed as YAML/JSON)
       @-                Read parameters from stdin (parsed as YAML/JSON)

  2. Explicit -r/--resolver flag:
       -r key=value      Repeatable flag
       -r key=val1,val2  Multiple values become an array
       -r key=@-         Read raw stdin as value for key
       -r key=@file      Read raw file content as value for key
       -r @file.yaml     Load parameters from a YAML file
       -r @file.json     Load parameters from a JSON file
       -r @-             Read parameters from stdin (YAML or JSON)

  Both forms can be mixed. When the same key appears multiple
  times, values are merged into an array rather than replaced.

  Note: @- cannot be combined with -f - (both read from stdin).`

// sharedResolverOptions holds the resolver-specific fields shared between
// the run solution and run resolver commands.
type sharedResolverOptions struct {
	IOStreams       *terminal.IOStreams
	CliParams       *settings.Run
	File            string
	Solution        string
	ResolverParams  []string
	ResolveAll      bool
	Progress        string
	ValidateAll     bool
	SkipTransform   bool
	ShowMetrics     bool
	ShowSensitive   bool
	NoCache         bool
	WarnValueSize   int64
	MaxValueSize    int64
	ResolverTimeout time.Duration
	PhaseTimeout    time.Duration

	// VersionConstraint is a semver version constraint (e.g., ^1.0.0, ~2.1).
	// When set, the best matching version from the catalog is resolved before
	// fetching the solution. Mutually exclusive with @version in the name.
	VersionConstraint string

	// Catalog is the --catalog flag value: the catalog to resolve a solution
	// name from.
	Catalog string

	// OutputDir is the target directory for action file operations.
	// When set, actions resolve relative paths against this directory instead of CWD.
	// Resolvers are unaffected and always use CWD.
	OutputDir string

	// BaseDir overrides the base directory for resolver path resolution.
	// When set, resolver-phase relative paths resolve from this directory
	// instead of CWD. Use "." to explicitly set CWD.
	BaseDir string

	// PreRelease includes pre-release versions (e.g. 1.0.0-beta.1) when
	// resolving the latest catalog version. By default, pre-release versions
	// are excluded.
	PreRelease bool

	// Strict disables auto-resolution of official providers. When true,
	// missing official providers produce an error instructing the user to
	// declare them explicitly in bundle.plugins.
	Strict bool

	// NoState disables the entire state lifecycle for the run: state is not
	// loaded before resolvers, immutable values are neither verified nor
	// locked, and no state is saved afterward. Resolvers that read the state
	// provider fall back to their defaults. Intended for CI/offline runs.
	// Mutually exclusive with every other state flag.
	NoState bool

	// StateFile replaces the solution's state.load block with a read of this
	// file (builtin file provider). It only READS: the solution's own save
	// targets still run, and an extends: load target keeps writing to the load
	// location the solution DECLARED -- so the file passed here is never
	// overwritten. It enables state for the run: with no state block the run
	// is a read-only replay; over a declared enabled condition it forces state
	// on, with a stderr notice (the condition may depend on parameters only the
	// file carries, so it is not evaluated first). The file must exist: a
	// missing file is an error, not a first run. A relative path resolves
	// against the invoking working directory. Set via the --state-file flag.
	StateFile string

	// StateOutput replaces every declared save target with a single write of
	// the full state document to this file, enabling state for the run. A
	// relative path resolves against the invoking working directory. Mutually
	// exclusive with NoStateOutput. Set via the --state-output flag.
	StateOutput string

	// NoStateOutput disables every save target for the run. State is still
	// loaded and immutable values are still verified. Set via the
	// --no-state-output flag.
	NoStateOutput bool

	// AllowMissingLocks lets a run replay a state document that has parameters
	// but no immutable locks (typically an intent document) through a solution
	// with immutable resolvers. Without it such a run fails, because those
	// values would be re-derived and any saved locks replaced. Set via the
	// --allow-missing-locks flag.
	AllowMissingLocks bool

	// OnUnknownResolver controls how -r/--resolver parameters whose key is not
	// consumed by any declared parameter resolver are handled: "error"
	// (default) rejects them, "warn" proceeds with a warning, "ignore" accepts
	// them silently. Empty resolves to the config default, then the built-in
	// strict default. Set via the --on-unknown-resolver flag.
	OnUnknownResolver string

	// OnValidationError is the raw --on-validation-error flag value controlling
	// how resolver validation failures are handled: "error" aborts the run,
	// "warn" reports non-fatal diagnostics and continues, "ignore" skips
	// validation entirely. Empty resolves via resolveValidationPolicy to the
	// config default, then ValidationPolicyDefault. Prefer reading the resolved
	// value from the validationPolicy field after Run() has set it.
	OnValidationError string

	// ValidationPolicyDefault is the per-command fallback policy used when
	// neither the --on-validation-error flag nor the config default is set.
	// Execution commands (run solution, run action) and the validate gate leave
	// it empty (resolving to settings.ValidationError); run resolver seeds it
	// with settings.ValidationWarn so validation is non-fatal by default there.
	ValidationPolicyDefault settings.ValidationErrorPolicy

	// validationPolicy is the resolved validation-failure policy. It is
	// populated by resolveValidationPolicy in each command's Run() before
	// resolvers execute, and read by executeResolvers (to configure the
	// executor) and by the callers (to decide fatal vs. continue).
	validationPolicy settings.ValidationErrorPolicy

	// kvx output integration (shared flags)
	flags.KvxOutputFlags

	// TestName is the desired test name when using -o test output format.
	// When empty, a name is derived from the command and resolver parameters.
	TestName string

	// Track which flags were explicitly set by user
	flagsChanged map[string]bool

	// LockMode is the raw --lock-mode flag value controlling how
	// BuildProviderDependency resolves plugin versions against the lock
	// file: strict (pin exact), constrained (use constraint range), or
	// bestEffort (use lock when available, fall back when absent).
	// Empty defaults to bestEffort.
	LockMode string

	// InteractiveParams opens an interactive x-kvx-form to enter or edit
	// solution parameters before execution on an interactive terminal.
	InteractiveParams bool

	// For dependency injection in tests
	registry *provider.Registry

	// discoveryMode controls which file names auto-discovery searches for.
	discoveryMode settings.DiscoveryMode

	// outputCompletionFn optionally overrides the shell completion candidates
	// registered on the -o/--output flag by addSharedResolverFlags.
	outputCompletionFn func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective)

	// sensitiveValues caches resolved outputs of sensitive/credential-backed
	// resolvers for display-only masking in human tree and test output.
	sensitiveValues []any

	// credentialValues caches resolved outputs of credential-backed resolvers
	// so credential redaction holds across all output modes (including --show-sensitive).
	credentialValues []any

	// selectedLocalFile records the local solution file selected by Run (empty
	// for catalog, URL, or stdin sources) when hasSelectedSource is true.
	selectedLocalFile string
	hasSelectedSource bool
	invokingCwd       string

	// liveTUIRunner optionally overrides launching the interactive kvx viewer
	// for both post-run (-i) and live graph (-o graph -i) headless tests. Nil in production.
	liveTUIRunner func(kvxOpts *kvx.OutputOptions, initial any) error

	// isTTYStreamsFn optionally overrides interactive TTY stream detection in tests.
	isTTYStreamsFn func(streams *terminal.IOStreams) bool
}

func (o *sharedResolverOptions) hasInteractiveTTYStreams() bool {
	if o.isTTYStreamsFn != nil {
		return o.isTTYStreamsFn(o.IOStreams)
	}
	return o.IOStreams != nil &&
		output.IsTerminalWriter(o.IOStreams.Out) &&
		output.IsTerminalWriter(o.IOStreams.ErrOut)
}

// getEffectiveResolverConfig returns resolver config values, using app config
// as defaults when CLI flags weren't explicitly set.
func (o *sharedResolverOptions) getEffectiveResolverConfig(ctx context.Context) config.ResolverConfigValues {
	// Start with CLI flag values (which already have settings package defaults)
	result := config.ResolverConfigValues{
		Timeout:        o.ResolverTimeout,
		PhaseTimeout:   o.PhaseTimeout,
		MaxConcurrency: 0, // Not currently a CLI flag, use config if available
		WarnValueSize:  o.WarnValueSize,
		MaxValueSize:   o.MaxValueSize,
		ValidateAll:    o.ValidateAll,
	}

	// If config is available, use its values for non-changed flags
	cfg := config.FromContext(ctx)
	if cfg == nil {
		return result
	}

	// Parse config values
	configValues, err := cfg.Resolver.ToResolverValues()
	if err != nil {
		lgr := logger.FromContext(ctx)
		lgr.V(1).Info("failed to parse resolver config, using CLI defaults", "error", err)
		return result
	}

	// Override with config values for flags that weren't explicitly set.
	// Only apply overrides when flagsChanged is set (i.e., we're in command execution flow).
	// When flagsChanged is nil (e.g., in tests), respect the values set on the options struct.
	if o.flagsChanged != nil {
		if !o.flagsChanged["resolver-timeout"] {
			result.Timeout = configValues.Timeout
		}
		if !o.flagsChanged["phase-timeout"] {
			result.PhaseTimeout = configValues.PhaseTimeout
		}
		if !o.flagsChanged["warn-value-size"] {
			result.WarnValueSize = configValues.WarnValueSize
		}
		if !o.flagsChanged["max-value-size"] {
			result.MaxValueSize = configValues.MaxValueSize
		}
		if !o.flagsChanged["validate-all"] {
			result.ValidateAll = configValues.ValidateAll
		}
	}

	// MaxConcurrency always comes from config (no CLI flag for resolver concurrency)
	result.MaxConcurrency = configValues.MaxConcurrency

	return result
}

// exitWithCode prints the error message and returns an ExitError with the appropriate code
func (o *sharedResolverOptions) exitWithCode(ctx context.Context, err error, code int) error {
	if w := writer.FromContext(ctx); w != nil {
		w.Errorf("%v", err)
	}
	return exitcode.WithCode(err, code)
}

// isStructuredOutput reports whether the selected output format is a
// machine-readable format for which failures should still emit a parseable
// document on stdout rather than an empty stdout with a stderr-only error.
//
// The structured failure contract is deliberately scoped to json and yaml only
// (matching the command help text and MCP docs). It intentionally excludes the
// other "structured" kvx formats (csv/toml/mermaid): the solution/action
// envelope serializer only supports json/yaml, and injecting the resolver
// failure keys into csv/toml/mermaid would change those formats' output shape
// in a way the documented contract does not describe.
func (o *sharedResolverOptions) isStructuredOutput() bool {
	format, ok := kvx.ParseOutputFormat(o.Output)
	if !ok {
		return false
	}
	return format == kvx.OutputFormatJSON || format == kvx.OutputFormatYAML
}

func (o *sharedResolverOptions) validateProgressMode() error {
	_, err := output.ParseProgressMode(o.Progress)
	return err
}

// isInteractiveInlineProgressFormat reports whether an interactive (-i) output
// format runs with inline stderr progress and opens the kvx viewer after
// execution completes (plain -i and visual non-graph formats).
func isInteractiveInlineProgressFormat(raw string) bool {
	trimmed := strings.ToLower(strings.TrimSpace(raw))
	if trimmed == "" || trimmed == string(kvx.OutputFormatAuto) {
		return true
	}
	f, ok := kvx.ParseOutputFormat(trimmed)
	if !ok {
		return false
	}
	return f == kvx.OutputFormatAuto ||
		f == kvx.OutputFormatTable ||
		f == kvx.OutputFormatList ||
		f == kvx.OutputFormatCard ||
		f == kvx.OutputFormatTree
}

func (o *sharedResolverOptions) isProgressSuppressedForResolvers() bool {
	if o.CliParams != nil && o.CliParams.IsQuiet {
		return true
	}
	if o.Interactive {
		return !isInteractiveInlineProgressFormat(o.Output)
	}
	if o.Expression != "" || o.Where != "" {
		return true
	}
	trimmed := strings.ToLower(strings.TrimSpace(o.Output))
	if trimmed == "" || trimmed == string(kvx.OutputFormatAuto) {
		return false
	}
	f, ok := kvx.ParseOutputFormat(trimmed)
	if !ok {
		return false
	}
	if kvx.IsStructuredFormat(f) || kvx.IsQuietFormat(f) {
		return true
	}
	if o.FormatExplicit && (f == kvx.OutputFormatTable || f == kvx.OutputFormatList || f == kvx.OutputFormatText) {
		return true
	}
	return f == kvx.OutputFormatTree || f == kvx.OutputFormatGraph || f == kvx.OutputFormatMermaid || f == kvx.OutputFormatCard || f == kvx.OutputFormatTest
}

// buildResolverOutputMap builds the output map from resolver data with format-aware redaction for sensitive values.
// Sensitive values are redacted in table/interactive output (human-facing) but revealed in structured
// output formats (json, yaml) since those are typically used for machine consumption.
// Use --show-sensitive to reveal values in all formats.
func (o *sharedResolverOptions) buildResolverOutputMap(resolverData map[string]any, sol *solution.Solution) map[string]any {
	results := make(map[string]any)

	// Determine whether to redact: redact in table/interactive (human-facing) output,
	// reveal in structured output (json/yaml) for machine consumption.
	// --show-sensitive overrides to always reveal.
	shouldRedact := o.shouldRedactSensitive()

	// Determine whether to exclude internal resolvers: exclude in table/interactive
	// (human-facing) output, include in structured output for machine consumption.
	excludeInternal := o.shouldExcludeInternal()

	for name, value := range resolverData {
		if r, ok := sol.Spec.Resolvers[name]; ok {
			if excludeInternal && r.Internal {
				continue
			}
			if shouldRedact && r.Sensitive {
				results[name] = "[REDACTED]"
				continue
			}
		}
		results[name] = value
	}

	return results
}

// buildRedactedResolverOutputMap applies format-aware sensitivity masking and
// unconditionally scrubs tracked credentials (from scrt:, tkn:, or HostService
// broker calls) at CLI serialization boundaries across all output formats while
// leaving the raw resolverData map intact for downstream execution.
func (o *sharedResolverOptions) buildRedactedResolverOutputMap(
	ctx context.Context,
	resolverCtx *resolver.Context,
	resolverData map[string]any,
	sol *solution.Solution,
) map[string]any {
	results := o.buildResolverOutputMap(resolverData, sol)
	if resolverCtx != nil {
		for name := range results {
			if res, ok := resolverCtx.GetResult(name); ok && res != nil && res.CredentialBacked {
				results[name] = redact.RedactedPlaceholder
			}
		}
	}
	if tracker := redact.FromContext(ctx); tracker != nil {
		results = tracker.RedactMap(results)
	}
	return results
}

// shouldExcludeInternal determines whether internal resolvers should be excluded
// based on the output format. Structured formats (json, yaml, csv, toml, mermaid)
// include internal resolvers for machine consumption; table/interactive modes exclude them.
func (o *sharedResolverOptions) shouldExcludeInternal() bool {
	format, _ := kvx.ParseOutputFormat(o.Output)
	return !kvx.IsStructuredFormat(format)
}

// shouldRedactSensitive determines whether sensitive values should be redacted based on
// the output format and --show-sensitive flag. Following the Terraform model:
// - Table/interactive output: redacted (human-facing)
// - Structured output (json, yaml, csv, toml, mermaid, quiet): revealed (machine-facing)
// - --show-sensitive: always reveals regardless of format
func (o *sharedResolverOptions) shouldRedactSensitive() bool {
	if o.ShowSensitive {
		return false
	}
	if o.Interactive {
		return true
	}

	format, _ := kvx.ParseOutputFormat(o.Output)
	// Structured formats are for machine consumption — don't redact.
	// Quiet is also non-redacting (suppresses output entirely).
	if kvx.IsStructuredFormat(format) || kvx.IsQuietFormat(format) {
		return false
	}
	return true
}

// checkValueSizes checks if any values exceed size limits
func (o *sharedResolverOptions) checkValueSizes(results map[string]any, lgr logr.Logger) error {
	for name, value := range results {
		size := execute.CalculateValueSize(value)

		if o.MaxValueSize > 0 && size > o.MaxValueSize {
			return fmt.Errorf("resolver %q value exceeds maximum size: %d > %d bytes", name, size, o.MaxValueSize)
		}

		if o.WarnValueSize > 0 && size > o.WarnValueSize {
			lgr.V(0).Info("resolver value exceeds recommended size",
				"resolver", name,
				"size", size,
				"limit", o.WarnValueSize)
		}
	}

	return nil
}

// resolverOutputOptions builds the shared kvx output options for resolver results.
func (o *sharedResolverOptions) resolverOutputOptions(ctx context.Context, appName string) *kvx.OutputOptions {
	noColor := o.CliParams != nil && o.CliParams.NoColor
	return flags.ToKvxOutputOptions(
		&o.KvxOutputFlags,
		kvx.WithIOStreams(o.IOStreams),
		kvx.WithOutputContext(ctx),
		kvx.WithOutputNoColor(noColor),
		kvx.WithOutputAppName(appName),
		kvx.WithOutputAutoDecode(kvx.AutoDecodeLazy),
		kvx.WithOutputHelp(appName, []string{
			"Resolver Results Viewer",
			"",
			"Navigate: ↑↓ arrows | Back: ← | Enter: →",
			"Search: / or F3 | Expression: F6",
			"Copy path: F5 | Quit: q or F10",
		}),
	)
}

// writeResolverOutput writes the resolver results in the specified format using the shared kvx output handler.
func (o *sharedResolverOptions) writeResolverOutput(ctx context.Context, results map[string]any, appName string) error {
	kvxOpts := o.resolverOutputOptions(ctx, appName)
	if o.Interactive && o.liveTUIRunner != nil {
		return o.liveTUIRunner(kvxOpts, results)
	}
	return kvxOpts.Write(results)
}

// generateTestOutput generates a functional test definition from the given resolver results
// and writes test YAML to stdout. It is called by subcommands that detect -o test.
//
// command is the subcommand path (e.g. ["run", "resolver"]).
// extraArgs are positional args specific to the subcommand (e.g. resolver names).
// solutionFile is the local solution file whose testdata/ directory receives the
// snapshot; empty uses ./testdata.
// results is the full output map; __execution is excluded from assertion derivation
// but included in the snapshot for normalization purposes.
func (o *sharedResolverOptions) generateTestOutput(ctx context.Context, command, extraArgs []string, solutionFile string, results map[string]any) error {
	// For assertion derivation, exclude __execution metadata because it contains
	// volatile timing data that would create brittle assertions.
	assertionData := make(map[string]any, len(results))
	for k, v := range results {
		if k != "__execution" {
			assertionData[k] = v
		}
	}

	// Serialize the full results (including __execution) for the snapshot normalizer.
	rawJSON, err := json.MarshalIndent(results, "", "  ")
	if err != nil {
		return o.exitWithCode(ctx, fmt.Errorf("failed to marshal resolver output for test generation: %w", err), exitcode.GeneralError)
	}

	// Reconstruct the args the generated test should use (-r params + any extra positional args).
	testArgs := make([]string, 0, len(extraArgs)+len(o.ResolverParams)*2)
	testArgs = append(testArgs, extraArgs...)
	for _, param := range o.ResolverParams {
		testArgs = append(testArgs, "-r", param)
	}

	// Determine testdata/ directory relative to the solution file.
	snapshotDir := "testdata"
	if solutionFile != "" {
		snapshotDir = filepath.Join(filepath.Dir(solutionFile), "testdata")
	}

	result, err := soltesting.Generate(&soltesting.GenerateInput{
		Command:     command,
		Args:        testArgs,
		TestName:    o.TestName,
		SnapshotDir: snapshotDir,
		Data:        assertionData,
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

// execResolverConfig holds optional overrides for a single executeResolvers call.
type execResolverConfig struct {
	// seed maps resolver names to results produced in an earlier pass (e.g. the
	// state two-phase pre-load). Seeded resolvers are reused instead of being
	// re-executed, avoiding duplicate side effects from http/exec providers.
	seed map[string]*resolver.ExecutionResult

	// progressCB overrides the default LiveRenderer-backed progress callback
	// (used by live interactive -o graph -i streaming to route updates into kvx).
	progressCB resolver.ProgressCallback

	// suppressStreams routes provider stdout/stderr to io.Discard so live
	// interactive alt-screen TUIs are never corrupted by raw provider writes.
	suppressStreams bool
}

// execResolverOption configures a single executeResolvers invocation.
type execResolverOption func(*execResolverConfig)

// withSeededResults reuses previously computed resolver results in this run
// instead of re-executing those resolvers. A nil or empty map is a no-op.
func withSeededResults(seed map[string]*resolver.ExecutionResult) execResolverOption {
	return func(c *execResolverConfig) { c.seed = seed }
}

// withResolverProgressCallback routes resolver lifecycle events to cb instead
// of starting a stderr LiveRenderer.
func withResolverProgressCallback(cb resolver.ProgressCallback) execResolverOption {
	return func(c *execResolverConfig) { c.progressCB = cb }
}

// withSuppressResolverStreams discards provider stdout/stderr during resolver
// execution so raw terminal writes cannot corrupt an active alt-screen TUI.
func withSuppressResolverStreams(suppress bool) execResolverOption {
	return func(c *execResolverConfig) { c.suppressStreams = suppress }
}

type providerLookup interface {
	Get(name string) (provider.Provider, bool)
	Has(name string) bool
	DescriptorLookup() provider.DescriptorLookup
}

// executeResolvers runs the resolver execution pipeline on the given resolvers.
// Returns the resolver data map (name -> value), the resolver context with full
// execution metadata, and any error.
func (o *sharedResolverOptions) executeResolvers(
	ctx context.Context,
	sol *solution.Solution,
	resolvers []*resolver.Resolver,
	params map[string]any,
	reg providerLookup,
	opts ...execResolverOption,
) (map[string]any, *resolver.Context, error) {
	var execCfg execResolverConfig
	for _, opt := range opts {
		opt(&execCfg)
	}

	lgr := logger.FromContext(ctx)
	o.sensitiveValues = nil
	o.credentialValues = nil

	resolverData := make(map[string]any)
	if len(resolvers) == 0 {
		lgr.V(0).Info("no resolvers to execute")
		rctx := resolver.NewContext()
		for name, res := range execCfg.seed {
			if res == nil {
				continue
			}
			if res.Status == resolver.ExecutionStatusSkipped {
				rctx.SetSkippedResult(name, res)
				continue
			}
			rctx.SetResult(name, res)
			if res.Status == resolver.ExecutionStatusSuccess {
				resolverData[name] = res.Value
			} else if res.Value != nil {
				resolverData[name] = res.Value
			}
		}
		o.recordSensitiveResolverValues(sol, rctx, resolverData)
		return resolverData, rctx, nil
	}

	// Set up unified progress reporter for resolver execution unless an
	// external callback (such as the live interactive TUI adapter) owns it.
	var progress *ProgressReporter
	var progressCallback resolver.ProgressCallback
	if execCfg.progressCB != nil {
		progressCallback = execCfg.progressCB
	} else if o.IOStreams != nil && o.IOStreams.ErrOut != nil {
		noColor := o.CliParams != nil && o.CliParams.NoColor
		quiet := o.CliParams != nil && o.CliParams.IsQuiet
		verbose := o.CliParams != nil && o.CliParams.Verbose
		resolvedMode, modeErr := output.ResolveProgressMode(o.Progress, output.ProgressResolveOptions{
			IsTTY:               output.IsTerminalWriter(o.IOStreams.ErrOut),
			IsCI:                os.Getenv("GITHUB_ACTIONS") == "true",
			Quiet:               quiet,
			Interactive:         false,
			StructuredOutput:    o.isProgressSuppressedForResolvers(),
			Verbose:             verbose,
			SilentWhenAutoPlain: true,
		})
		if modeErr == nil && resolvedMode != output.ProgressModeNone {
			commitCompleted := resolvedMode == output.ProgressModePlain
			renderer := output.NewLiveRenderer(o.IOStreams.ErrOut,
				output.WithProgressMode(resolvedMode),
				output.WithNoColor(noColor),
				output.WithVerbose(verbose),
				output.WithQuiet(quiet),
				output.WithTotal(len(resolvers)),
				output.WithLabel("Resolving"),
				output.WithItemNoun("resolver", "resolvers"),
				output.WithCommitCompleted(commitCompleted),
				output.WithShowConditionSkips(true),
			)
			progress = NewProgressReporterWithRenderer(renderer, len(resolvers))
			progressCallback = NewProgressCallback(progress)
			renderer.Start()
			defer progress.Wait()
		}
	}

	// Get effective resolver config (CLI flags override app config)
	resolverCfg := o.getEffectiveResolverConfig(ctx)

	// Create executor with options
	executorOpts := []resolver.ExecutorOption{
		resolver.WithDefaultTimeout(resolverCfg.Timeout),
		resolver.WithPhaseTimeout(resolverCfg.PhaseTimeout),
	}
	if resolverCfg.MaxConcurrency > 0 {
		executorOpts = append(executorOpts, resolver.WithMaxConcurrency(resolverCfg.MaxConcurrency))
	}
	if resolverCfg.WarnValueSize > 0 {
		executorOpts = append(executorOpts, resolver.WithWarnValueSize(resolverCfg.WarnValueSize))
	}
	if resolverCfg.MaxValueSize > 0 {
		executorOpts = append(executorOpts, resolver.WithMaxValueSize(resolverCfg.MaxValueSize))
	}
	if progressCallback != nil {
		executorOpts = append(executorOpts, resolver.WithProgressCallback(progressCallback))
	}
	if resolverCfg.ValidateAll {
		executorOpts = append(executorOpts, resolver.WithValidateAll(true))
	}
	// Resolve the validation-failure policy. It is normally set on
	// o.validationPolicy by the command's Run() via resolveValidationPolicy; a
	// zero value (e.g. direct executeResolvers calls in tests, or the state
	// two-phase pre-load closure) falls back to the safe built-in default.
	policy := o.validationPolicy
	if policy == "" {
		policy = settings.DefaultValidationErrorPolicy
	}
	switch policy {
	case settings.ValidationWarn:
		// warn: continue execution and collect all errors like validate-all,
		// but keep dependents of a validation-only failure running so the data
		// layer stays fully inspectable. The caller decides fatal vs. continue.
		executorOpts = append(executorOpts, resolver.WithNonFatalValidation(true))
	case settings.ValidationIgnore:
		// ignore: skip the validation phase of all resolvers entirely.
		executorOpts = append(executorOpts, resolver.WithSkipValidation(true))
	case settings.ValidationError:
		// error: default hard gate — no extra executor option.
	}
	if o.SkipTransform {
		executorOpts = append(executorOpts, resolver.WithSkipTransform(true))
	}

	// Load mocked resolvers from context or environment (set by test runner).
	mockedResolvers, err := loadMockedResolvers(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("loading mocked resolvers: %w", err)
	}
	if len(mockedResolvers) > 0 {
		executorOpts = append(executorOpts, resolver.WithMockedResolvers(mockedResolvers))
	}

	if sol.Spec.HasCalls() {
		executorOpts = append(executorOpts, resolver.WithCalls(sol.Spec.Calls))
	}

	if binder, binderErr := sol.TemplateFuncBinder(); binderErr != nil {
		return nil, nil, fmt.Errorf("compiling spec.functions: %w", binderErr)
	} else if binder != nil {
		executorOpts = append(executorOpts, resolver.WithTemplateFuncBinder(binder))
	}

	// Seed results from an earlier pass (e.g. the state two-phase pre-load) so
	// those resolvers are reused rather than re-executed.
	if len(execCfg.seed) > 0 {
		executorOpts = append(executorOpts, resolver.WithSeededResults(execCfg.seed))
	}

	executor := resolver.NewExecutor(reg, executorOpts...)

	// Apply solution-level CEL cost limit if configured
	ctx = execute.ApplySolutionCELCostLimit(ctx, sol)

	// Attach solution metadata to the context so providers (e.g., metadata) can access it.
	ctx = provider.WithSolutionMetadata(ctx, solutionMetaFromSolution(sol))

	// Inject IOStreams so streaming providers (message, exec, etc.) can write to the terminal
	// during resolver execution. For formatted envelope modes (json/yaml/tree), route provider
	// stdout to stderr to avoid corrupting the rendered document on stdout.
	// For interactive runs (plain -i and -o graph -i) and explicit stream suppression, discard
	// provider output so sensitive resolver values cannot leak into terminal scrollback and
	// alt-screen TUIs stay uncorrupted; inline progress remains enabled independently.
	if execCfg.suppressStreams || o.Interactive {
		ctx = provider.WithIOStreams(ctx, &provider.IOStreams{
			Out:    io.Discard,
			ErrOut: io.Discard,
		})
	} else if o.IOStreams != nil {
		providerOut := o.IOStreams.Out
		providerErr := o.IOStreams.ErrOut
		switch strings.ToLower(o.Output) {
		case "json", "yaml", "tree", "graph", "csv", "toml", "mermaid":
			providerOut = o.IOStreams.ErrOut
		case "quiet":
			providerOut = io.Discard
			providerErr = io.Discard
		default:
			if o.Expression != "" || o.Where != "" {
				providerOut = o.IOStreams.ErrOut
			}
		}
		if progress != nil {
			providerOut = progress.WrapWriter(providerOut)
			providerErr = progress.WrapWriter(providerErr)
		}
		ctx = provider.WithIOStreams(ctx, &provider.IOStreams{
			Out:    providerOut,
			ErrOut: providerErr,
		})
	}

	// Execute resolvers
	resultCtx, err := executor.Execute(ctx, resolvers, params)

	// Retrieve the resolver context with results. It is populated even on
	// failure, so fetch it before deciding how to handle the error.
	resolverCtx, ctxOK := resolver.FromContext(resultCtx)
	if !ctxOK {
		if progress != nil {
			progress.Wait()
		}
		if err != nil {
			return nil, nil, fmt.Errorf("resolver execution failed: %w", err)
		}
		return nil, nil, fmt.Errorf("failed to retrieve resolver results")
	}

	// Build resolver data map. Partial values captured by resolvers that failed
	// (e.g. validation) are always included so they remain inspectable in the
	// structured output regardless of the validation policy.
	for name := range sol.Spec.Resolvers {
		result, ok := resolverCtx.GetResult(name)
		if !ok {
			continue
		}
		if result.Status == resolver.ExecutionStatusSuccess {
			resolverData[name] = result.Value
		} else if result.Status != resolver.ExecutionStatusSkipped && result.Value != nil {
			resolverData[name] = result.Value
		}
	}

	// Wait for progress bars to complete
	if progress != nil {
		progress.Wait()
	}

	o.recordSensitiveResolverValues(sol, resolverCtx, resolverData)

	if err != nil {
		// Always return the populated values and resolver context alongside the
		// error so callers can render the successfully-resolved values plus
		// diagnostics instead of dropping them. Callers classify the error with
		// execute.IsValidationOnlyFailure and consult the resolved validation
		// policy to decide the outcome: under "warn" a validation-only failure
		// is a soft gate (continue / exit 0), under "error" it aborts, and
		// resolve- and transform-phase failures remain fatal under every policy
		// -- but the partial values stay inspectable in the structured output.
		return resolverData, resolverCtx, fmt.Errorf("resolver execution failed: %w", err)
	}

	lgr.V(1).Info("resolver execution complete", "resolvedCount", len(resolverData))
	return resolverData, resolverCtx, nil
}

// buildStateTwoPhaseInput constructs the input for state's two-phase pre-load,
// wiring the resolver runner to this option set's execution pipeline. The state
// manager uses it to run only the minimal set of resolvers that a load-time
// state field (state.enabled or a load input) transitively depends on, then
// returns their results as a seed so the main run does not re-execute them.
func (o *sharedResolverOptions) buildStateTwoPhaseInput(
	sol *solution.Solution,
	params map[string]any,
	reg providerLookup,
) state.TwoPhaseInput {
	var lookup resolver.DescriptorLookup
	if reg != nil {
		lookup = reg.DescriptorLookup()
	}
	return state.TwoPhaseInput{
		Resolvers: sol.Spec.ResolversToSlice(),
		Lookup:    lookup,
		Calls:     sol.Spec.Calls,
		RunResolvers: func(rctx context.Context, subset []*resolver.Resolver) (*resolver.Context, error) {
			_, rc, rerr := o.executeResolvers(rctx, sol, subset, params, reg)
			return rc, rerr
		},
	}
}

// deferredValidationFailures delegates to execute.DeferredValidationFailures.
func deferredValidationFailures(resolverCtx *resolver.Context) map[string]bool {
	return execute.DeferredValidationFailures(resolverCtx)
}

// sourceOptions scopes a solution source by --catalog and --version.
func (o *sharedResolverOptions) sourceOptions() []source.Option {
	return []source.Option{
		source.WithCatalog(o.Catalog),
		source.WithVersion(o.VersionConstraint),
	}
}

// splitNamesAndParams splits positional args into names and resolver
// parameters. Args containing '=' or starting with '@' are parameters, except
// URLs, which may contain '=' in their query; the rest are names.
func splitNamesAndParams(args []string) (names, params []string) {
	for _, arg := range args {
		if !pkgfilepath.IsURL(arg) && (strings.Contains(arg, "=") || strings.HasPrefix(arg, "@")) {
			params = append(params, arg)
		} else {
			names = append(names, arg)
		}
	}
	return names, params
}

// shouldWalkParentActions reports whether auto-discovery may walk parent
// directories to find an enclosing action file. Walk-up is enabled only in
// DiscoveryModeAction when neither an explicit solution source (-f/-s) nor an
// explicit working directory (--cwd / WithWorkingDirectory) was supplied.
func (o *sharedResolverOptions) shouldWalkParentActions(ctx context.Context) bool {
	if o.discoveryMode != settings.DiscoveryModeAction {
		return false
	}
	if o.File != "" || o.Solution != "" {
		return false
	}
	if o.flagsChanged != nil && (o.flagsChanged["file"] || o.flagsChanged["solution"] || o.flagsChanged["cwd"]) {
		return false
	}
	if cwd, ok := provider.WorkingDirectoryFromContext(ctx); ok && cwd != "" {
		return false
	}
	return true
}

// newSolutionLoader builds a load.Router wired from ctx with stdin, --no-cache,
// and the discovery mode.
func (o *sharedResolverOptions) newSolutionLoader(ctx context.Context) *load.Router {
	routerOpts := load.CLIRouterOptions(o.stdin(), o.NoCache, o.discoveryMode)
	if o.shouldWalkParentActions(ctx) {
		routerOpts = append(routerOpts, load.WithDiscoverOptions(load.WithWalkParents(true)))
	}
	return load.NewRouterFromContext(ctx, *logger.FromContext(ctx), routerOpts...)
}

// stdin returns the command's stdin reader, or nil when there is none.
func (o *sharedResolverOptions) stdin() io.Reader {
	if o.IOStreams == nil || o.IOStreams.In == nil {
		return nil
	}
	return o.IOStreams.In
}

// prepareSolutionFromSource loads c with loader and prepares it for execution
// (registry, bundle extraction, provider context).
func (o *sharedResolverOptions) prepareSolutionFromSource(ctx context.Context, loader load.Loader, c source.Classification) (*prepare.Result, error) {
	opts, err := prepare.OptionsFromContext(ctx, o.cliWiring())
	if err != nil {
		return nil, err
	}

	return prepare.SolutionFromLoader(ctx, loader, c, opts...)
}

// cliWiring maps the run command's options onto the neutral prepare.CLIWiring
// consumed by prepare.OptionsFromContext.
func (o *sharedResolverOptions) cliWiring() prepare.CLIWiring {
	w := prepare.NewCLIWiring(o.CliParams)
	w.Registry = o.registry
	w.Strict = o.Strict
	w.LockMode = o.LockMode
	if o.ShowMetrics && o.IOStreams != nil {
		w.MetricsOut = o.IOStreams.ErrOut
	}
	return w
}

// validateLockMode checks the raw --lock-mode flag value early so an invalid
// value fails fast with a clear InvalidInput error instead of surfacing deep
// inside prepareSolutionFromSource (where it would be mislabeled as a
// FileNotFound). An empty value is valid and selects the source-based default.
// Mirrors the early validation done by 'render solution'.
func (o *sharedResolverOptions) validateLockMode() error {
	if o.LockMode == "" {
		return nil
	}
	_, err := prepare.ParseLockMode(o.LockMode)
	return err
}

// resolveExplicitSource validates -f/--file and -s/--solution for commands
// whose positional arguments name actions or resolvers (run action, run
// resolver, validate resolver) and returns the explicit solution source to pass
// to load.Router.Select.
func (o *sharedResolverOptions) resolveExplicitSource(cmdUsage string, positionalNames []string) (string, error) {
	if o.Solution != "" || (o.flagsChanged != nil && o.flagsChanged["solution"]) {
		if o.flagsChanged != nil && o.flagsChanged["file"] && o.File == "" {
			return "", source.ErrFileAndSolution
		}
		if _, err := source.ValidateSolutionFlag(o.Solution, o.File, cmdUsage); err != nil {
			return "", err
		}
		if len(positionalNames) > 0 {
			c, err := source.Classify(positionalNames[0])
			if err != nil {
				return "", err
			}
			if c.Kind.IsReference() && !c.IsUnversionedName() {
				return "", source.ErrSolutionAndPositional
			}
		}
		return o.Solution, nil
	}
	if _, err := source.ValidateFileFlagSolution(o.File, cmdUsage); err != nil {
		return "", err
	}
	return o.File, nil
}

// addSolutionRefFlag registers -s/--solution on commands whose positional
// arguments name actions or resolvers rather than the solution itself.
func addSolutionRefFlag(cCmd *cobra.Command, o *sharedResolverOptions) {
	cCmd.Flags().StringVarP(&o.Solution, "solution", "s", "", "Catalog solution name[@version], OCI registry reference, or HTTP(S) URL")
}

// filterOutputFormatCompletions filters candidate output format names by prefix for shell completion.
func filterOutputFormatCompletions(formats []string, toComplete string) ([]string, cobra.ShellCompDirective) {
	matches := make([]string, 0, len(formats))
	for _, f := range formats {
		if strings.HasPrefix(f, toComplete) {
			matches = append(matches, f)
		}
	}
	return matches, cobra.ShellCompDirectiveNoFileComp
}

// addSharedResolverFlags adds common resolver flags to a cobra command.
func addSharedResolverFlags(cCmd *cobra.Command, o *sharedResolverOptions) {
	cCmd.Flags().StringVarP(&o.File, "file", "f", "", "Local solution file path (auto-discovered if not provided, use '-' for stdin)")
	cCmd.Flags().StringArrayVarP(&o.ResolverParams, "resolver", "r", nil, "Resolver parameters (key=value, key=@- for raw stdin, @file.yaml, or @- for stdin). Available as __params in state configuration expressions")
	flags.AddKvxOutputFlagsToStruct(cCmd, &o.KvxOutputFlags)
	compFn := o.outputCompletionFn
	if compFn == nil {
		compFn = func(_ *cobra.Command, _ []string, toComplete string) ([]string, cobra.ShellCompDirective) {
			return filterOutputFormatCompletions(ValidOutputTypes, toComplete)
		}
	}
	_ = cCmd.RegisterFlagCompletionFunc("output", compFn)

	cCmd.Flags().BoolVar(&o.ResolveAll, "resolve-all", false, "Execute all resolvers regardless of action requirements")
	cCmd.Flags().StringVar(&o.Progress, "progress", settings.DefaultProgressMode, "Progress display mode (auto|tty|plain|none; bare --progress forces tty, use --progress=<mode> for explicit values)")
	if pf := cCmd.Flags().Lookup("progress"); pf != nil {
		pf.NoOptDefVal = string(output.ProgressModeTTY)
	}
	_ = cCmd.RegisterFlagCompletionFunc("progress", func(_ *cobra.Command, _ []string, toComplete string) ([]string, cobra.ShellCompDirective) {
		return filterOutputFormatCompletions(output.ValidProgressModes(), toComplete)
	})
	cCmd.Flags().BoolVar(&o.ValidateAll, "validate-all", false, "Continue execution and show all validation/resolver errors")
	cCmd.Flags().StringVar(&o.OnValidationError, "on-validation-error", "", "Policy for resolver validation failures: error (abort and exit non-zero), warn (report as non-fatal diagnostics and continue, preserving resolved values), or ignore (skip validation entirely). Defaults to warn for 'run resolver' and error for 'run solution' / 'run action'; overrides resolver.onValidationError config")
	cCmd.Flags().BoolVar(&o.ShowMetrics, "show-metrics", false, "Show provider execution metrics after completion (output to stderr)")
	cCmd.Flags().BoolVar(&o.ShowSensitive, "show-sensitive", false, "Reveal sensitive values in all output formats (by default, sensitive values are redacted in table output but shown in json/yaml)")
	cCmd.Flags().BoolVar(&o.NoCache, "no-cache", false, "Bypass the artifact cache and fetch directly from the catalog")
	cCmd.Flags().Int64Var(&o.WarnValueSize, "warn-value-size", settings.DefaultWarnValueSize, "Warn when value exceeds this size in bytes (default: 1MB)")
	cCmd.Flags().Int64Var(&o.MaxValueSize, "max-value-size", settings.DefaultMaxValueSize, "Fail when value exceeds this size in bytes (default: 10MB)")
	cCmd.Flags().DurationVar(&o.ResolverTimeout, "resolver-timeout", settings.DefaultResolverTimeout, "Timeout per resolver")
	cCmd.Flags().DurationVar(&o.PhaseTimeout, "phase-timeout", settings.DefaultPhaseTimeout, "Timeout per resolver phase")
	cCmd.Flags().StringVar(&o.VersionConstraint, "version", "", "Semver version constraint for catalog resolution (e.g., ^1.0.0, ~2.1, >=1.0 <3.0)")
	flags.AddCatalogFlag(cCmd, &o.Catalog)
	cCmd.Flags().StringVar(&o.TestName, "test-name", "", "Test name for -o test output (derived from command and args when not set)")
	cCmd.Flags().StringVar(&o.OutputDir, "output-dir", "", "Target directory for action file operations (actions resolve relative paths here instead of CWD)")
	cCmd.Flags().StringVar(&o.BaseDir, "base-dir", "", "Override base directory for resolver path resolution (when unset, paths resolve from the solution file's directory when known, otherwise the current directory; use '.' for CWD)")
	cCmd.Flags().BoolVar(&o.PreRelease, "pre-release", false, "Include pre-release versions when resolving latest from catalog")
	cCmd.Flags().BoolVar(&o.Strict, "strict", false, "Disable auto-resolution of official providers; require explicit bundle.plugins declarations")
	cCmd.Flags().BoolVar(&o.NoState, "no-state", false, "Skip the entire state lifecycle: do not load, verify immutables, or save state (for CI/offline runs). Mutually exclusive with the other state flags")
	cCmd.Flags().StringVar(&o.StateFile, "state-file", "", "Read state from this existing file instead of the solution's state.load block, enabling state for the run. Only reads: the solution's save targets still run, and never write to this file unless it is their declared location")
	cCmd.Flags().StringVar(&o.StateOutput, "state-output", "", "Write the full state document to this file instead of the solution's state.save targets")
	cCmd.Flags().BoolVar(&o.NoStateOutput, "no-state-output", false, "Skip every state.save target (state is still loaded and immutable values still verified)")
	cCmd.Flags().BoolVar(&o.AllowMissingLocks, "allow-missing-locks", false, "Allow replaying state that has parameters but no immutable locks (e.g. an intent document); immutable values are re-derived and saved locks replaced")
	cCmd.Flags().StringVar(&o.OnUnknownResolver, "on-unknown-resolver", string(settings.DefaultUnknownResolverPolicy), "Policy for -r keys not consumed by any declared parameter: error (reject), warn (proceed with warning), or ignore (accept silently)")
	cCmd.Flags().StringVar(&o.LockMode, "lock-mode", "", "Lock file resolution mode: strict (pin exact version), constrained (use constraint range), or bestEffort (use lock when available, fall back when absent). Default is source-dependent: strict for catalog/remote solutions carrying an embedded lock layer, bestEffort for local files, stdin, and lock-less artifacts")
	cCmd.Flags().BoolVar(&o.InteractiveParams, "interactive-params", false, "Prompt interactively for solution parameters in a form before execution")
}

// writeMetrics outputs provider execution metrics as a kvx table on stderr.
func writeMetrics(ctx context.Context) {
	w := writer.FromContext(ctx)
	if w == nil || w.IsQuiet() || w.IOStreams() == nil {
		return
	}
	prepare.WriteMetrics(ctx, w.IOStreams().ErrOut)
}

// solutionMetaFromSolution converts a solution's metadata to a provider.SolutionMeta.
func solutionMetaFromSolution(sol *solution.Solution) *provider.SolutionMeta {
	meta := &provider.SolutionMeta{
		Name:        sol.Metadata.Name,
		DisplayName: sol.Metadata.DisplayName,
		Description: sol.Metadata.Description,
		Category:    sol.Metadata.Category,
		Tags:        sol.Metadata.Tags,
		Source:      sol.Provenance(),
	}
	if sol.Metadata.Version != nil {
		meta.Version = sol.Metadata.Version.String()
	}
	return meta
}

// buildCommandInfo delegates to execute.BuildStateCommandInfo.
func buildCommandInfo(subcommand string, params map[string]any) state.CommandInfo {
	return execute.BuildStateCommandInfo(subcommand, params)
}

// buildStateSolutionMeta delegates to execute.BuildStateSolutionMeta.
func buildStateSolutionMeta(sol *solution.Solution) state.SolutionMeta {
	return execute.BuildStateSolutionMeta(sol)
}

// warnStateSkipped emits a one-line stderr notice when --no-state disables the
// state lifecycle for a solution that actually declares a state block. It is a
// no-op when the solution has no state or when no writer is in context. The
// underlying WarnStderrf respects --quiet.
func warnStateSkipped(ctx context.Context, sol *solution.Solution) {
	if sol == nil || sol.State == nil {
		return
	}
	if w := writer.FromContext(ctx); w != nil {
		w.WarnStderrf("--no-state: skipping state load, immutable checks, and save for solution %q", sol.Metadata.Name)
	}
}

// stateOverrides returns the state overrides requested by the run's flags.
func (o *sharedResolverOptions) stateOverrides() state.Overrides {
	return state.Overrides{
		LoadFile:   o.StateFile,
		OutputFile: o.StateOutput,
		NoOutput:   o.NoStateOutput,
	}
}

// resolveStateConfig returns the state configuration a run should use: the
// solution's own state block with the --state-file, --state-output, and
// --no-state-output overrides applied (see state.ApplyOverrides). Each flag
// replaces exactly one half of the configuration -- --state-file the load
// block, --state-output / --no-state-output the save targets -- and each
// replacement of something the solution declared is reported on stderr, so a
// user is never silently switched off a configured load or save.
//
// The returned config is nil when neither source configures state, which
// callers treat as "state is not enabled for this run".
func (o *sharedResolverOptions) resolveStateConfig(ctx context.Context, sol *solution.Solution) (*state.Config, error) {
	var declared *state.Config
	if sol != nil {
		declared = sol.State
	}

	overrides := o.stateOverrides()
	cfg, err := state.ApplyOverrides(declared, overrides)
	if err != nil {
		return nil, err
	}

	w := writer.FromContext(ctx)
	if w == nil {
		return cfg, nil
	}
	info := state.DescribeOverrides(declared, overrides)
	if info.OverridesEnabled {
		// The declared condition is not evaluated: it may depend on
		// parameters that only the state being loaded carries.
		flag := "--state-file"
		if o.StateFile == "" {
			flag = "--state-output"
		}
		w.WarnStderrf("%s: overriding the solution's state.enabled; state is enabled for this run", flag)
	}
	if info.ReplacedLoad {
		w.WarnStderrf("--state-file: reading state from %s instead of the solution's %q load", o.StateFile, info.ReplacedLoadProvider)
	}
	if info.ReplacedSaveTargets > 0 {
		switch {
		case o.StateOutput != "":
			w.WarnStderrf("--state-output: writing full state to %s instead of the solution's %d save target(s)", o.StateOutput, info.ReplacedSaveTargets)
		case o.NoStateOutput:
			w.WarnStderrf("--no-state-output: skipping the solution's %d save target(s)", info.ReplacedSaveTargets)
		}
	}

	return cfg, nil
}

// stateManagerOptions returns the state manager options implied by the run.
// Relative state locations -- declared ones and the --state-file /
// --state-output paths -- resolve against workDir, the invoking working
// directory captured before a bundled solution's extraction directory becomes
// the process directory. An explicitly named --state-file must exist.
func (o *sharedResolverOptions) stateManagerOptions(workDir string) []state.ManagerOption {
	opts := []state.ManagerOption{state.WithWorkingDirectory(workDir)}
	if o.StateFile != "" {
		opts = append(opts, state.WithRequireExisting())
	}
	return opts
}

// checkMissingLocks refuses to replay a lock-less state document (typically an
// intent document) through a solution with immutable resolvers, unless
// --allow-missing-locks was given, in which case the waiver is reported on
// stderr. A dry run only warns: it never saves, so it cannot replace a lock,
// but a real run would still need the flag. It returns an exit-coded error, or
// nil when the run may proceed. See state.CheckMissingLocks.
func (o *sharedResolverOptions) checkMissingLocks(ctx context.Context, lr *state.LoadResult, resolvers []*resolver.Resolver, dryRun bool) error {
	err := state.CheckMissingLocks(lr, resolvers)
	if err == nil {
		return nil
	}
	w := writer.FromContext(ctx)
	switch {
	case o.AllowMissingLocks:
		if w != nil {
			w.WarnStderrf("--allow-missing-locks: %v", err)
		}
		return nil
	case dryRun:
		if w != nil {
			w.WarnStderrf("state: %v; a real run requires --allow-missing-locks", err)
		}
		return nil
	}
	return o.exitWithCode(ctx,
		fmt.Errorf("state load: %w; re-run with --allow-missing-locks if this is intended", err),
		exitcode.InvalidInput)
}

// verifyImmutables checks resolved immutable values against the loaded locks,
// before any action runs or anything is saved. It runs whenever state was
// loaded -- whether or not a save target will write -- so --no-state-output
// and read-only replays still enforce locks. It returns an exit-coded error,
// or nil when the run may proceed.
func (o *sharedResolverOptions) verifyImmutables(ctx context.Context, stateMgr *state.Manager, stateData *state.Data, resolverCtx *resolver.Context, resolvers []*resolver.Resolver) error {
	if stateMgr == nil || stateData == nil {
		return nil
	}
	if err := stateMgr.VerifyImmutables(stateData, resolverCtx, resolvers); err != nil {
		return o.exitWithCode(ctx, fmt.Errorf("state: %w", err), exitcode.GeneralError)
	}
	return nil
}

// validateStateFlags rejects mutually exclusive state flag combinations. It is
// called before any state work so the user gets a clear error instead of a
// silently ignored flag.
func (o *sharedResolverOptions) validateStateFlags() error {
	if o.NoState {
		var set []string
		if o.StateFile != "" {
			set = append(set, "--state-file")
		}
		if o.StateOutput != "" {
			set = append(set, "--state-output")
		}
		if o.NoStateOutput {
			set = append(set, "--no-state-output")
		}
		if o.AllowMissingLocks {
			set = append(set, "--allow-missing-locks")
		}
		if len(set) > 0 {
			return fmt.Errorf("--no-state disables state entirely and cannot be combined with %s", strings.Join(set, ", "))
		}
	}
	if o.StateOutput != "" && o.NoStateOutput {
		return fmt.Errorf("--state-output and --no-state-output are mutually exclusive: one replaces the solution's save targets, the other disables them")
	}
	return nil
}

// fingerprintCachePath returns the automatic XDG fingerprint cache file path
// when the run executes a local solution file without configured state: (or
// --state-file/--state-output), --no-state is unset, and at least one workflow
// action declares sources. Returns "" otherwise.
func (o *sharedResolverOptions) fingerprintCachePath(
	ctx context.Context,
	stateCfg *state.Config,
	workflow *action.Workflow,
	originalCwd string,
) string {
	if o.NoState || stateCfg != nil || o.selectedLocalFile == "" || !action.WorkflowHasSources(workflow) {
		return ""
	}
	binName := settings.CliBinaryName
	if o.CliParams != nil && o.CliParams.BinaryName != "" {
		binName = o.CliParams.BinaryName
	} else if fromCtx := settings.BinaryNameFromContext(ctx); fromCtx != "" {
		binName = fromCtx
	}
	return fingerprint.CacheFilePath(settings.FingerprintCacheDirFor(binName), o.selectedLocalFile, originalCwd)
}

// warnSolutionMismatch emits a one-line stderr notice when a loaded state
// document was written for a different solution or version than the one being
// run. It is advisory only: a mismatch never fails the run, because a state
// document is a legitimate hand-authorable input (an "intent" document) that
// may omit metadata entirely, and because running a newer solution version
// against older state is a normal upgrade path.
//
// Empty recorded values are not a mismatch -- they mean the document simply did
// not record that field.
func warnSolutionMismatch(ctx context.Context, sd *state.Data, sol *solution.Solution) {
	if sd == nil || sol == nil {
		return
	}

	w := writer.FromContext(ctx)
	if w == nil {
		return
	}

	if name := sd.Metadata.Solution; name != "" && name != sol.Metadata.Name {
		w.WarnStderrf("state was written for solution %q but this run is %q; verify the state file matches the solution", name, sol.Metadata.Name)
	}

	// Version is a *semver.Version (optional); guard the nil pointer before
	// String() (a value receiver that panics on a nil pointer). It is normally
	// defaulted during load, but an embedder may construct a solution directly.
	var version string
	if sol.Metadata.Version != nil {
		version = sol.Metadata.Version.String()
	}
	if recorded := sd.Metadata.Version; recorded != "" && version != "" && recorded != version {
		w.WarnStderrf("state was written by solution version %s but this run is %s", recorded, version)
	}
}

// locationOrProvider returns location when set, otherwise a fallback naming
// provider -- used when a provider (e.g. one with no "path" or "url" input,
// such as a custom plugin) has no reportable location.
func locationOrProvider(location, provider string) string {
	if location != "" {
		return location
	}
	return fmt.Sprintf("%s provider", provider)
}

// reportStateLoaded prints a one-line stderr notice describing what state was
// (or was not) found before this run, so state's effect on parameters and
// immutable locks is never silent. It is a no-op when load was skipped (state
// disabled) or no load block is configured (nothing was read), and respects
// --quiet via the writer.
//
// This is informational only (PlainStderr, not a warning): a fresh first-run
// document is the expected, unremarkable steady state for a brand-new location.
func reportStateLoaded(ctx context.Context, lr *state.LoadResult) {
	if lr == nil || lr.Skipped || !lr.Loaded {
		return
	}
	w := writer.FromContext(ctx)
	if w == nil {
		return
	}
	loc := locationOrProvider(lr.Location, lr.Provider)
	if lr.FirstRun {
		w.PlainStderrf("state: no prior state at %s (first run)", loc)
		return
	}
	w.PlainStderrf("state: reusing %d parameter(s) and %d locked value(s) from %s",
		lr.LoadedParams, lr.LoadedResolvers, loc)
}

// reportStateSaved prints a one-line stderr success notice per save target this
// run actually wrote, so a save is never silent. Targets skipped by their
// Enabled condition are not reported -- an explicitly disabled target is not
// news. It is a no-op when sr is nil (state disabled, or no save target
// configured) and respects --quiet via the writer. Checkpoint writes are never
// reported: they are interim writes, not the run's save confirmation.
func reportStateSaved(ctx context.Context, sr *state.SaveResult) {
	if sr == nil {
		return
	}
	w := writer.FromContext(ctx)
	if w == nil {
		return
	}
	for _, target := range sr.Targets {
		if target.Skipped {
			continue
		}
		w.SuccessStderrf("state: saved %s (%s)", locationOrProvider(target.Location, target.Provider), target.Format)
	}
}

// buildParamFlagHint formats missing param names as -r flags for user hints.
func buildParamFlagHint(params []string) string {
	parts := make([]string, 0, len(params))
	for _, p := range params {
		parts = append(parts, fmt.Sprintf("-r %s=<value>", p))
	}
	return strings.Join(parts, " ")
}

// handleStateLoadError checks whether a state load error is caused by missing
// CLI parameters and, if so, prints an actionable hint to stderr before
// returning the exit error. This is called from run resolver, run solution,
// and run action when stateMgr.Load() fails.
func (o *sharedResolverOptions) handleStateLoadError(ctx context.Context, loadErr error) error {
	var missingErr *state.MissingParamsError
	if errors.As(loadErr, &missingErr) {
		paramFlags := buildParamFlagHint(missingErr.Missing)
		err := fmt.Errorf("state load: missing required parameters [%s]. Supply with: %s",
			strings.Join(missingErr.Missing, ", "), paramFlags)
		return o.exitWithCode(ctx, err, exitcode.GeneralError)
	}
	// Only an explicitly named --state-file requires existing state.
	var notFoundErr *state.NotFoundError
	if errors.As(loadErr, &notFoundErr) {
		return o.exitWithCode(ctx, fmt.Errorf("--state-file: %w", loadErr), exitcode.InvalidInput)
	}
	return o.exitWithCode(ctx, fmt.Errorf("state load: %w", loadErr), exitcode.GeneralError)
}

// validateResolverParams enforces the effective unknown-resolver policy for the
// supplied -r/--resolver parameters. It centralizes the typo-detection logic
// shared by run resolver, run solution, and run action.
//
// The policy is resolved from --on-unknown-resolver, falling back to the
// resolver config default and then the strict built-in default. An invalid flag
// or config value is reported as an error regardless of whether any parameters
// were supplied.
//
// When the policy permits (warn/ignore), unknown keys do not fail the command:
// warn emits a stderr warning naming the keys, ignore is silent. The strict
// default (error) returns the validation error unchanged.
func (o *sharedResolverOptions) validateResolverParams(ctx context.Context, sol *solution.Solution, params map[string]any) error {
	policy, err := o.effectiveUnknownResolverPolicy(ctx)
	if err != nil {
		return err
	}

	if len(params) == 0 {
		return nil
	}

	resolvers := sol.Spec.ResolversToSlice()
	// Skip typo detection when a resolver reads every supplied parameter
	// (all: true) -- any -r key is valid in that case.
	if resolversAcceptAllParameters(resolvers) {
		return nil
	}

	paramKeys := extractParameterKeys(resolvers)
	if len(paramKeys) == 0 {
		return nil
	}

	verr := inputflags.ValidateInputKeys(params, paramKeys, "solution")
	if verr == nil {
		return nil
	}

	switch policy {
	case settings.UnknownResolverIgnore:
		return nil
	case settings.UnknownResolverWarn:
		if w := writer.FromContext(ctx); w != nil {
			w.WarnStderrf("%v", verr)
		}
		return nil
	case settings.UnknownResolverError:
		return verr
	}
	// Unreachable: effectiveUnknownResolverPolicy only returns known policies.
	return verr
}

// effectiveUnknownResolverPolicy resolves the unknown-resolver policy honoring
// precedence: the --on-unknown-resolver flag overrides the resolver config
// default, which overrides the strict built-in default. It returns an error if
// the resolved value is not a recognized policy.
func (o *sharedResolverOptions) effectiveUnknownResolverPolicy(ctx context.Context) (settings.UnknownResolverPolicy, error) {
	raw := o.OnUnknownResolver
	// When the flag was not explicitly set, defer to config. flagsChanged is
	// nil outside the command-execution flow (e.g. unit tests), in which case
	// the value on the options struct is authoritative.
	if o.flagsChanged != nil && !o.flagsChanged["on-unknown-resolver"] {
		if cfg := config.FromContext(ctx); cfg != nil && cfg.Resolver.OnUnknownResolver != "" {
			raw = cfg.Resolver.OnUnknownResolver
		}
	}
	return settings.ParseUnknownResolverPolicy(raw)
}

// resolveValidationPolicy resolves the validation-failure policy honoring
// precedence: the --on-validation-error flag overrides the resolver config
// default (resolver.onValidationError), which overrides the per-command
// ValidationPolicyDefault (which itself falls back to the built-in
// settings.DefaultValidationErrorPolicy for an empty value). It returns an error
// if the resolved value is not a recognized policy. The resolved value is also
// stored on o.validationPolicy so executeResolvers and callers can read it.
func (o *sharedResolverOptions) resolveValidationPolicy(ctx context.Context) (settings.ValidationErrorPolicy, error) {
	raw := o.OnValidationError
	// When the flag was not explicitly set, defer to config, then to the
	// per-command default. flagsChanged is nil outside the command-execution
	// flow (e.g. unit tests), in which case the value on the options struct is
	// authoritative.
	if o.flagsChanged == nil || !o.flagsChanged["on-validation-error"] {
		switch {
		case raw != "":
			// Explicitly set on the struct (tests) — honor it.
		default:
			if cfg := config.FromContext(ctx); cfg != nil && cfg.Resolver.OnValidationError != "" {
				raw = cfg.Resolver.OnValidationError
			} else if o.ValidationPolicyDefault != "" {
				raw = string(o.ValidationPolicyDefault)
			}
		}
	}
	policy, err := settings.ParseValidationErrorPolicy(raw)
	if err != nil {
		return "", err
	}
	o.validationPolicy = policy
	return policy, nil
}

// extractParameterKeys collects the CLI parameter keys accepted by a set of resolvers.
// It scans all resolve-phase provider sources for the "parameter" provider and
// extracts the literal "key" input value plus every entry in the "keys" alias
// list, which together are the names the user may pass via -r key=value.
func extractParameterKeys(resolvers []*resolver.Resolver) []string {
	seen := make(map[string]bool)
	var keys []string
	add := func(name string) {
		if name == "" || seen[name] {
			return
		}
		seen[name] = true
		keys = append(keys, name)
	}
	for _, r := range resolvers {
		if r.Resolve == nil {
			continue
		}
		for _, src := range r.Resolve.With {
			if src.Provider != "parameter" {
				continue
			}
			if keyRef, ok := src.Inputs["key"]; ok && keyRef != nil {
				if s, ok := keyRef.Literal.(string); ok {
					add(s)
				}
			}
			if keysRef, ok := src.Inputs["keys"]; ok && keysRef != nil {
				switch list := keysRef.Literal.(type) {
				case []any:
					for _, item := range list {
						if s, ok := item.(string); ok {
							add(s)
						}
					}
				case []string:
					for _, s := range list {
						add(s)
					}
				}
			}
		}
	}
	return keys
}

// resolversAcceptAllParameters reports whether any resolver reads every
// supplied CLI parameter via the parameter provider's "all: true" map mode.
// When true, callers must not typo-check -r keys against a fixed key list --
// any key is valid.
//
// A non-literal "all" input (set via a resolver reference, CEL expression, or
// Go template) cannot be evaluated statically, so it is treated conservatively
// as "could be true": validation is skipped rather than risk falsely rejecting
// valid -r keys when map mode activates at runtime.
func resolversAcceptAllParameters(resolvers []*resolver.Resolver) bool {
	for _, r := range resolvers {
		if r.Resolve == nil {
			continue
		}
		for _, src := range r.Resolve.With {
			if src.Provider != "parameter" {
				continue
			}
			allRef, ok := src.Inputs["all"]
			if !ok || allRef == nil {
				continue
			}
			if b, ok := allRef.Literal.(bool); ok {
				if b {
					return true
				}
				continue
			}
			// Non-literal "all" (rslvr/expr/tmpl/scrt/tkn): could resolve to true at
			// runtime, so fail open and skip typo validation.
			if allRef.Resolver != nil || allRef.Expr != nil || allRef.Tmpl != nil || allRef.Secret != nil || allRef.Token != nil {
				return true
			}
		}
	}
	return false
}

// mockedResolversEnvSuffix is the suffix appended to the binary-name-derived
// env var prefix to form the full environment variable name for mocked resolvers.
// The full name is {SAFE_PREFIX}_MOCKED_RESOLVERS_FILE.
const mockedResolversEnvSuffix = "_MOCKED_RESOLVERS_FILE"

// loadMockedResolvers reads the mocked resolvers JSON file. It first checks
// the context (set by the in-process test runner), then falls back to the
// environment variable (set by the subprocess test runner).
// Returns nil if neither source is set.
func loadMockedResolvers(ctx context.Context) (map[string]any, error) {
	// Prefer context-based path (race-free for in-process execution).
	path, ok := settings.MockedResolversFileFromContext(ctx)
	if !ok {
		// Fall back to env var for subprocess execution.
		envVar := settings.SafeEnvPrefix(settings.BinaryNameFromContext(ctx)) + mockedResolversEnvSuffix
		path = os.Getenv(envVar)
	}
	if path == "" {
		return nil, nil
	}

	data, err := os.ReadFile(path) //nolint:gosec // G304: path comes from test runner context or env var, not user input
	if err != nil {
		return nil, fmt.Errorf("reading mocked resolvers file %q: %w", path, err)
	}

	var mocks map[string]any
	if err := json.Unmarshal(data, &mocks); err != nil {
		return nil, fmt.Errorf("parsing mocked resolvers file: %w", err)
	}

	return mocks, nil
}

// buildPluginFetcher creates a plugin.Fetcher from the context's config and
// auth registry. Delegates to prepare.BuildPluginFetcher.
func buildPluginFetcher(ctx context.Context) (*plugin.Fetcher, error) {
	return prepare.BuildPluginFetcher(ctx)
}

// autoResolveProviderByName resolves, verifies, and registers a provider plugin
// (official or third-party, with or without an explicit version pin) via the
// shared prepare.ResolveProviderPlugin helper.
func autoResolveProviderByName(
	ctx context.Context,
	name, version string,
	reg *provider.Registry,
	pluginCfg *plugin.ProviderConfig,
	clientOpts ...plugin.ClientOption,
) (*prepare.ResolveProviderResult, error) {
	var binName string
	if pluginCfg != nil {
		binName = pluginCfg.BinaryName
	}
	return prepare.ResolveProviderPlugin(ctx, prepare.ResolveProviderRequest{
		Name:         name,
		Version:      version,
		BinaryName:   binName,
		Registry:     reg,
		PluginConfig: pluginCfg,
		ClientOpts:   clientOpts,
	})
}

func (o *sharedResolverOptions) resolveBinaryName(ctx context.Context, explicit string) string {
	if explicit != "" {
		return explicit
	}
	if o.CliParams != nil && o.CliParams.BinaryName != "" {
		return o.CliParams.BinaryName
	}
	return settings.BinaryNameFromContext(ctx)
}

// resolveTestSnapshotDir resolves the snapshot output directory for '-o test'
// against the captured invoking directory (e.g. --cwd) so relative solution
// paths write snapshots alongside the solution rather than the process CWD.
func resolveTestSnapshotDir(ctx context.Context, solFile, invokingCwd string) string {
	baseCwd := invokingCwd
	if baseCwd == "" {
		if dir, ok := provider.InvokingDirectoryFromContext(ctx); ok && dir != "" {
			baseCwd = dir
		} else if dir, ok := provider.WorkingDirectoryFromContext(ctx); ok && dir != "" {
			baseCwd = dir
		}
	}
	if solFile != "" && solFile != "-" {
		if !filepath.IsAbs(solFile) && baseCwd != "" {
			solFile = filepath.Join(baseCwd, solFile)
		}
		return filepath.Join(filepath.Dir(solFile), "testdata")
	}
	if baseCwd != "" {
		return filepath.Join(baseCwd, "testdata")
	}
	return "testdata"
}

// buildWarnResolverOutputMap builds the redacted resolver map attached to
// non-fatal validation warnings in structured action envelopes, keeping
// internal-resolver visibility consistent between '-o test' generation and
// '-o json' functional test replay.
func (o *sharedResolverOptions) buildWarnResolverOutputMap(
	ctx context.Context,
	binaryName string,
	resolverCtx *resolver.Context,
	resolverData map[string]any,
	sol *solution.Solution,
) map[string]any {
	evalOpts := *o
	if strings.EqualFold(o.Output, "test") {
		evalOpts.Output = "json"
	}
	results := evalOpts.buildRedactedResolverOutputMap(ctx, resolverCtx, resolverData, sol)
	if !o.ShowSensitive && (strings.EqualFold(o.Output, "test") || settings.IsFunctionalTestReplayForBinary(ctx, binaryName)) {
		if sol != nil {
			for name, r := range sol.Spec.Resolvers {
				if r != nil && r.Sensitive {
					if _, exists := results[name]; exists {
						results[name] = redact.RedactedPlaceholder
					}
				}
			}
		}
	}
	return results
}

func (o *sharedResolverOptions) recordSensitiveResolverValues(
	sol *solution.Solution,
	resolverCtx *resolver.Context,
	resolverData map[string]any,
) {
	if len(resolverData) == 0 {
		return
	}
	for name := range execute.SensitiveResolverNames(sol, resolverCtx) {
		if val, ok := resolverData[name]; ok && val != nil {
			o.sensitiveValues = append(o.sensitiveValues, val)
		}
	}
	if resolverCtx == nil {
		return
	}
	for name, val := range resolverData {
		if val == nil {
			continue
		}
		if res, ok := resolverCtx.GetResult(name); ok && res != nil && res.CredentialBacked {
			o.credentialValues = append(o.credentialValues, val)
		}
	}
}

func (o *sharedResolverOptions) humanDisplaySensitiveValues() []any {
	if o.ShowSensitive {
		return o.credentialValues
	}
	if len(o.credentialValues) == 0 {
		return o.sensitiveValues
	}
	combined := make([]any, 0, len(o.sensitiveValues)+len(o.credentialValues))
	combined = append(combined, o.sensitiveValues...)
	combined = append(combined, o.credentialValues...)
	return combined
}

// hasDisallowedTestArgs parses inline CLI parameter entries via
// inputflags.ParseResolverFlags (keeping @file and key=@file contents opaque)
// and checks parsed parameters, raw path/malformed tokens, literalNames, and
// testName against scalarSet and trackers.
func hasDisallowedTestArgs(
	resolverParams, dynamicArgs, literalNames []string,
	testName string,
	scalarSet redact.ScalarSet,
	trackers ...*redact.Tracker,
) bool {
	var inlineArgs []string
	var rawTokens []string
	collect := func(arg string) {
		if arg == "" {
			return
		}
		if strings.HasPrefix(arg, "@") {
			rawTokens = append(rawTokens, arg, strings.TrimPrefix(arg, "@"))
			return
		}
		normalized := arg
		if strings.HasPrefix(normalized, "--") && strings.Contains(normalized, "=") {
			normalized = strings.TrimPrefix(normalized, "--")
		} else if strings.HasPrefix(normalized, "-") && strings.Contains(normalized, "=") {
			normalized = strings.TrimPrefix(normalized, "-")
		}
		key, val, hasEq := strings.Cut(normalized, "=")
		if hasEq && key != "" && !strings.ContainsAny(key, " \t\r\n") && strings.HasPrefix(val, "@") && len(val) >= 2 {
			rawTokens = append(rawTokens, key, val, val[1:])
			return
		}
		trimmedKey := strings.TrimSpace(key)
		if !hasEq || trimmedKey == "" || strings.ContainsAny(trimmedKey, " \t\r\n") {
			rawTokens = append(rawTokens, arg, normalized)
			if hasEq {
				rawTokens = append(rawTokens, trimmedKey, val)
			}
			return
		}
		inlineArgs = append(inlineArgs, normalized)
	}
	for _, p := range resolverParams {
		collect(p)
	}
	for _, p := range dynamicArgs {
		collect(p)
	}

	var inlineParams map[string]any
	if len(inlineArgs) > 0 {
		if parsed, err := inputflags.ParseResolverFlags(inlineArgs); err == nil {
			inlineParams = parsed
		} else {
			for _, ia := range inlineArgs {
				rawTokens = append(rawTokens, ia)
				if k, v, ok := strings.Cut(ia, "="); ok {
					rawTokens = append(rawTokens, strings.TrimSpace(k), v)
				}
			}
		}
	}
	return redact.ContainsDisallowedArgs(inlineParams, rawTokens, literalNames, testName, scalarSet, trackers...)
}
