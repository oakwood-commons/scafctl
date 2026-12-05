// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package run

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/catalog/catalogindex"
	catversion "github.com/oakwood-commons/scafctl/pkg/catalog/version"
	cmdflags "github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/flags"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/paths"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/fileprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/solutionprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/detail"
	"github.com/oakwood-commons/scafctl/pkg/provider/official"
	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution/prepare"
	"github.com/oakwood-commons/scafctl/pkg/spec"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
)

// ProviderOptions holds configuration for the run provider command
type ProviderOptions struct {
	BinaryName string
	IOStreams  *terminal.IOStreams
	CliParams  *settings.Run

	// kvx output integration
	cmdflags.KvxOutputFlags

	// ProviderName is the name of the provider to execute (positional arg).
	ProviderName string

	// PluginVersion is the version to pin the plugin provider to.
	// Set via --plugin-version flag or name@version positional syntax.
	PluginVersion string

	// InputParams are the provider input parameters (--input key=value or --input @file.yaml).
	InputParams []string

	// DynamicArgs are provider inputs from positional or dynamic-flag syntax
	// (e.g. key=value or --key=value, captured after the provider name).
	DynamicArgs []string

	// Capability specifies which capability to execute.
	// Defaults to the first capability declared by the provider.
	Capability string

	// DryRun shows what would be executed without running the provider.
	DryRun bool

	// PluginDirs are directories to scan for plugin providers.
	PluginDirs []string

	// ShowMetrics shows provider execution metrics after completion.
	ShowMetrics bool

	// Redact redacts sensitive fields in the output.
	Redact bool

	// OutputDir is the target directory for action file operations.
	// When set and capability is action, providers resolve relative paths
	// against this directory instead of CWD.
	OutputDir string

	// OnConflict is the default conflict strategy for file writes.
	OnConflict string

	// Backup enables .bak backup creation before mutating existing files.
	Backup bool
}

// CommandProvider creates the 'run provider' subcommand
func CommandProvider(cliParams *settings.Run, ioStreams *terminal.IOStreams, path string) *cobra.Command {
	options := &ProviderOptions{}

	cfg := runCommandConfig{
		cliParams: cliParams,
		ioStreams: ioStreams,
		path:      path,
		runner:    options,
		getOutputFn: func() string {
			return options.Output
		},
		setIOStreamFn: func(ios *terminal.IOStreams, cli *settings.Run) {
			options.IOStreams = ios
			options.CliParams = cli
			options.BinaryName = cli.BinaryName
		},
	}

	cCmd := &cobra.Command{
		Use:     "provider <name>",
		Aliases: []string{"prov", "p"},
		Short:   "Execute a single provider directly",
		Long: strings.ReplaceAll(`Execute a provider directly without a solution or resolver file.

This command is useful for testing, debugging, and exploring individual
providers in isolation. It accepts the provider name as a positional
argument and provider inputs via --input flags.

PROVIDER INPUTS:
  Inputs can be passed in two equivalent ways:

  1. Positional key=value (recommended):
       key=value                After the provider name
       @file.yaml               Load inputs from a file

  2. Explicit --input flag:
       --input key=value        Repeatable flag
       --input key=val1,val2    Multiple values become an array
       --input @file.yaml       Load inputs from a YAML file
       --input @file.json       Load inputs from a JSON file

  Both forms can be mixed. When the same key appears multiple
  times, later values override earlier ones (last-wins).

CAPABILITIES:
  Providers declare capabilities (from, transform, validation, action,
  authentication). By default, the first declared capability is used.
  Use --capability to select a specific one.

PLUGIN PROVIDERS:
  Official and configured catalog plugin providers are resolved, verified,
  and cached automatically on demand. Use --plugin-dir to load additional
  plugin providers from local directories (repeatable).

VERSION PINNING:
  Pin a specific plugin version or semver constraint using name@version
  syntax or --plugin-version:
    scafctl run provider exec@0.5.0 command="echo hello"
    scafctl run provider exec --plugin-version "^0.5.0" command="echo hello"

OUTPUT FORMATS:
  json     JSON output (default)
  yaml     YAML output
  table    Table view
  quiet    Suppress output (exit code only)

EXIT CODES:
  0  Success
  1  Provider execution failed
  2  Validation failed (invalid inputs)
  3  Invalid input (unknown provider, version mismatch, or invalid capability)
  7  Configuration or policy error (unconfigured catalog or signature policy)
  8  Catalog or plugin acquisition failed (offline or unreachable registry)

Examples:
  # Positional key=value syntax (recommended)
  scafctl run provider static value=hello
  scafctl run provider http url=https://api.example.com method=GET
  scafctl run provider env name=HOME -o json

  # Explicit --input flag syntax
  scafctl run provider static --input value=hello
  scafctl run provider http --input url=https://api.example.com --input method=GET

  # Mix both forms freely
  scafctl run provider http --input method=GET url=https://example.com timeout=30

  # Load inputs from a YAML file
  scafctl run provider http --input @inputs.yaml
  scafctl run provider http @inputs.yaml

  # Run with a specific capability
  scafctl run provider validation --input value=test --capability validation

  # Dry-run to see what would be executed
  scafctl run provider http url=https://example.com --dry-run

  # Load plugin providers from a directory
  scafctl run provider echo message=hello --plugin-dir ./plugins

  # Pin a specific plugin version
  scafctl run provider exec@0.5.0 command="echo hello"
  scafctl run provider exec --plugin-version 0.5.0 command="echo hello"

  # Show execution metrics
  scafctl run provider http url=https://example.com --show-metrics

  # Explore results interactively
  scafctl run provider http url=https://api.example.com -i`, settings.CliBinaryName, cliParams.BinaryName),
		Args: cobra.MinimumNArgs(1),
		PreRun: func(_ *cobra.Command, args []string) {
			name, version := parseProviderNameVersion(args[0])
			options.ProviderName = name
			if version != "" && options.PluginVersion == "" {
				options.PluginVersion = version
			}
			options.DynamicArgs = args[1:]
		},
		RunE:         makeRunEFunc(cfg, "provider"),
		SilenceUsage: true,
	}

	// Provider input flags
	cCmd.Flags().StringArrayVar(&options.InputParams, "input", nil, "Provider input parameters (key=value or @file.yaml)")
	cCmd.Flags().StringVar(&options.Capability, "capability", "", "Capability to execute (default: first declared capability)")
	cCmd.Flags().BoolVar(&options.DryRun, "dry-run", false, "Show what would be executed without running the provider")
	cCmd.Flags().StringArrayVar(&options.PluginDirs, "plugin-dir", nil, "Directory to scan for plugin providers")
	cCmd.Flags().StringVar(&options.PluginVersion, "plugin-version", "", "Pin plugin provider to a specific version or constraint (e.g. 0.5.0)")
	cCmd.Flags().BoolVar(&options.ShowMetrics, "show-metrics", false, "Show provider execution metrics after completion (output to stderr)")
	cCmd.Flags().BoolVar(&options.Redact, "redact", false, "Redact sensitive fields in output")
	cCmd.Flags().StringVar(&options.OutputDir, "output-dir", "", "Target directory for action file operations (applies when capability=action)")
	cCmd.Flags().StringVar(&options.OnConflict, "on-conflict", "", "Conflict strategy for file writes (error|overwrite|skip|skip-unchanged|append)")
	cCmd.Flags().BoolVar(&options.Backup, "backup", false, "Create .bak backups before mutating existing files")

	// kvx output flags — default to JSON (not table) since provider output is unstructured
	cmdflags.AddKvxOutputFlagsToStructWithDefault(cCmd, &options.KvxOutputFlags, "json")

	setProviderHelpFunc(cCmd, cliParams)

	return cCmd
}

// setProviderHelpFunc installs a custom help function that appends dynamic
// provider input documentation when a provider name is given.
// For example, `scafctl run provider http --help` will show the standard
// command help plus the HTTP provider's input parameters with types and descriptions.
func setProviderHelpFunc(cmd *cobra.Command, cliParams *settings.Run) {
	defaultHelp := cmd.HelpFunc()
	cmd.SetHelpFunc(func(c *cobra.Command, args []string) {
		// Render the default help first
		defaultHelp(c, args)

		// Try to find the provider name from multiple sources.
		// Cobra does not always pass positional args to the help function
		// depending on how flags are parsed, so we check:
		// 1. The remaining non-flag arguments after cobra parsing (most reliable)
		// 2. os.Args as a fallback (scanning after "provider" subcommand)
		rawProviderArg := extractProviderName(c.Flags().Args())
		if rawProviderArg == "" {
			rawProviderArg = extractProviderNameFromOSArgs()
		}
		providerName, parsedVersion := parseProviderNameVersion(rawProviderArg)
		if providerName == "" {
			return
		}
		pluginVersion, _ := c.Flags().GetString("plugin-version")
		if pluginVersion == "" {
			pluginVersion = parsedVersion
		}

		helpCtx := providerHelpContext(c.Context(), c, cliParams, args)
		binaryName := settings.BinaryNameFromContext(helpCtx)

		if official.RegistryFromContext(helpCtx) == nil {
			if appCfg := config.FromContext(helpCtx); appCfg == nil || !appCfg.Settings.DisableOfficialProviders {
				helpCtx = official.WithRegistry(helpCtx, official.NewRegistry())
			}
		}
		helpPolicy, helpPolErr := solutionprovider.ResolveRuntimeProviderPolicy(helpCtx, config.FromContext(helpCtx), official.RegistryFromContext(helpCtx))
		if helpPolErr != nil {
			return
		}

		// Clone the shared builtin registry so per-invocation plugin wrappers
		// terminated on return never poison the process-wide singleton.
		baseReg, err := builtin.DefaultRegistry(helpCtx)
		if err != nil {
			return
		}
		reg := baseReg.ShallowClone()

		prov, ok := reg.Get(providerName)
		if ok && helpPolicy != nil {
			if helpPolicy.CheckProviderInstance(prov) != nil {
				return
			}
		}
		if !ok {
			// Auto-resolve official and third-party plugin providers through the
			// verified plugin fetcher. Because HelpFunc runs before PersistentPreRun,
			// providerHelpContext hydrates application configuration (including any
			// load error) so signature enforcement and catalog policies apply.
			helpPluginCfg := &plugin.ProviderConfig{
				Quiet:      true,
				BinaryName: binaryName,
			}
			res, resolveErr := autoResolveProviderByName(helpCtx, providerName, pluginVersion, reg, helpPluginCfg)
			if resolveErr == nil && res != nil {
				defer plugin.KillAll(res.Clients)
				prov, ok = reg.Get(providerName)
			}
		}
		if !ok {
			return
		}

		helpText := detail.FormatProviderInputHelp(prov.Descriptor())
		if helpText != "" {
			fmt.Fprintln(c.OutOrStdout())
			fmt.Fprint(c.OutOrStdout(), helpText)
		}
	})
}

// providerHelpContext hydrates settings, application config (or load error),
// and catalog index onto ctx when Cobra invokes HelpFunc without running
// PersistentPreRun.
func providerHelpContext(ctx context.Context, c *cobra.Command, cliParams *settings.Run, helpArgs []string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}

	effective := *settings.NewCliParams()
	if cliParams != nil {
		effective = *cliParams
	}
	if existing, ok := settings.FromContext(ctx); ok && existing != nil {
		effective = *existing
	}
	if effective.BinaryName == "" {
		effective.BinaryName = settings.CliBinaryName
	}

	if c != nil && c.Root() != nil {
		if raw := c.Root().Annotations[plugin.SignaturePolicyAnnotationKey]; raw != "" {
			pol, err := plugin.UnmarshalSignaturePolicy(raw)
			if err != nil {
				pol = &plugin.SignaturePolicy{Mode: plugin.SignatureMode("invalid")}
			}
			if pol != nil {
				ctx = plugin.WithSignaturePolicy(ctx, pol)
			}
		}
	}

	if config.FromContext(ctx) == nil && config.LoadErrorFromContext(ctx) == nil {
		opts := []config.ManagerOption{config.WithEnvPrefix(settings.SafeEnvPrefix(effective.BinaryName))}
		if c != nil && c.Root() != nil {
			if raw := c.Root().Annotations["configDefaults"]; raw != "" {
				opts = append(opts, config.WithBaseConfig([]byte(raw)))
			}
		}
		allowSet, allowVals := extractProviderHelpSliceFlag(c, "allow-providers", helpArgs)
		denySet, denyVals := extractProviderHelpSliceFlag(c, "deny-providers", helpArgs)
		if allowSet || denySet {
			opts = append(opts, config.WithCLIProviderPolicy(allowSet, allowVals, denySet, denyVals))
		}
		cfgPath := extractProviderHelpConfigPath(c, helpArgs)
		if cfgPath == "" {
			candidate := filepath.Join(paths.ConfigHome(), settings.SanitizeBinaryName(effective.BinaryName), paths.ConfigFileName)
			if info, statErr := os.Stat(candidate); statErr == nil && !info.IsDir() {
				cfgPath = candidate
			}
		}
		mgr := config.NewManager(cfgPath, opts...)
		cfg, loadErr := mgr.Load()
		switch {
		case loadErr != nil:
			ctx = config.WithLoadError(ctx, loadErr)
			ctx = config.WithConfig(ctx, &config.Config{Providers: mgr.ParsedProviders()})
		case cfg != nil:
			ctx = config.WithConfig(ctx, cfg)
			ctx = catalogindex.WithIndex(ctx, catalogindex.FromConfig(cfg))
		}
	}

	return settings.IntoContext(ctx, &effective)
}

func extractProviderHelpConfigPath(c *cobra.Command, helpArgs []string) string {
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

func extractProviderHelpSliceFlag(c *cobra.Command, flagName string, helpArgs []string) (bool, []string) {
	if c != nil {
		if f := c.Flag(flagName); f != nil && f.Changed {
			if sv, ok := f.Value.(interface{ GetSlice() []string }); ok {
				return true, sv.GetSlice()
			}
		}
	}
	rawArgs := helpArgs
	if len(rawArgs) == 0 {
		rawArgs = os.Args
	}
	longFlag := "--" + flagName
	longEq := longFlag + "="
	var out []string
	found := false
	for i := 0; i < len(rawArgs); i++ {
		arg := rawArgs[i]
		if arg == "--" {
			break
		}
		switch {
		case arg == longFlag && i+1 < len(rawArgs):
			found = true
			out = append(out, strings.Split(rawArgs[i+1], ",")...)
			i++
		case strings.HasPrefix(arg, longEq):
			found = true
			val := strings.TrimPrefix(arg, longEq)
			if val != "" {
				out = append(out, strings.Split(val, ",")...)
			}
		}
	}
	return found, out
}

// extractProviderName finds the provider name from command-line arguments,
// skipping flags and the "help" argument itself.
func extractProviderName(args []string) string {
	for _, arg := range args {
		// Skip flags
		if strings.HasPrefix(arg, "-") {
			continue
		}
		// Skip the "help" argument that cobra sometimes includes
		if arg == "help" {
			continue
		}
		return arg
	}
	return ""
}

// extractProviderNameFromOSArgs scans os.Args for a provider name following
// the "provider" (or alias "prov"/"p") subcommand token. This is used as a
// fallback when cobra's help function doesn't pass positional args.
func extractProviderNameFromOSArgs() string {
	args := os.Args
	found := false
	for _, arg := range args {
		if found {
			// Skip flags after "provider"
			if strings.HasPrefix(arg, "-") {
				continue
			}
			return arg
		}
		if arg == "provider" || arg == "prov" || arg == "p" {
			found = true
		}
	}
	return ""
}

// Run executes a single provider directly
func (o *ProviderOptions) Run(ctx context.Context) error {
	if o.BinaryName == "" {
		if o.CliParams != nil && o.CliParams.BinaryName != "" {
			o.BinaryName = o.CliParams.BinaryName
		} else {
			o.BinaryName = settings.BinaryNameFromContext(ctx)
		}
	}

	lgr := logger.FromContext(ctx)
	lgr.V(1).Info("running provider",
		"name", o.ProviderName,
		"capability", o.Capability,
		"dryRun", o.DryRun,
		"output", o.Output,
		"pluginDirs", o.PluginDirs,
		"showMetrics", o.ShowMetrics)

	w := writer.FromContext(ctx)

	if cmdflags.ShouldUseKvx(&o.KvxOutputFlags) {
		if err := cmdflags.ValidateMutatingOutputOptions(cmdflags.ToKvxOutputOptions(&o.KvxOutputFlags, kvx.WithIOStreams(o.IOStreams))); err != nil {
			if w != nil {
				w.Errorf("%v", err)
			}
			return exitcode.WithCode(err, exitcode.InvalidInput)
		}
	}

	runtimePolicy, policyErr := solutionprovider.ResolveRuntimeProviderPolicy(ctx, config.FromContext(ctx), official.RegistryFromContext(ctx))
	if policyErr != nil {
		w.Errorf("%v", policyErr)
		return exitcode.WithCode(policyErr, exitcode.ConfigError)
	}
	if runtimePolicy != nil && runtimePolicy.HasRestrictions() {
		if len(o.PluginDirs) > 0 {
			if err := runtimePolicy.CheckPluginDirLoading(o.PluginDirs); err != nil {
				w.Errorf("%v", err)
				return exitcode.WithCode(err, exitcode.ConfigError)
			}
		}
		if provider.IsBuiltinProvider(o.ProviderName) {
			if err := runtimePolicy.CheckProvider(o.ProviderName, provider.SourceBuiltin); err != nil {
				w.Errorf("%v", err)
				return exitcode.WithCode(err, exitcode.ConfigError)
			}
		}
	}

	// Enable metrics collection if requested
	if o.ShowMetrics {
		provider.GlobalMetrics.Enable()
	}
	defer func() {
		if o.ShowMetrics {
			writeMetrics(ctx)
		}
	}()

	// Clone the shared builtin registry so per-invocation plugin wrappers
	// terminated on return never poison the process-wide singleton.
	baseReg, err := builtin.DefaultRegistry(ctx)
	if err != nil {
		lgr.V(0).Info("warning: failed to register some providers", "error", err)
		baseReg = provider.GetGlobalRegistry()
	}
	reg := baseReg.ShallowClone()

	// Load plugin providers if requested
	pluginCfg := &plugin.ProviderConfig{
		Quiet:      o.CliParams.IsQuiet,
		NoColor:    o.CliParams.NoColor,
		BinaryName: o.BinaryName,
	}
	var clientOpts []plugin.ClientOption
	if logger.IsDebugLevel(o.CliParams.MinLogLevel) {
		clientOpts = append(clientOpts, plugin.WithDebugLogging())
	}
	if appCfg := config.FromContext(ctx); appCfg != nil && appCfg.Plugins.GRPCMaxMessageSize > 0 {
		clientOpts = append(clientOpts, plugin.WithGRPCMaxMessageSize(appCfg.Plugins.GRPCMaxMessageSize))
	}
	clientOpts = append(clientOpts, plugin.AuthClientOptsFromContext(ctx)...)
	if len(o.PluginDirs) > 0 {
		lgr.V(1).Info("loading plugin providers", "dirs", o.PluginDirs)
		clients, err := plugin.RegisterPluginProviders(ctx, reg, o.PluginDirs, pluginCfg, clientOpts...)
		if err != nil {
			w.Warningf("failed to load some plugins: %v", err)
		}
		defer plugin.KillAll(clients)
	}

	// Look up the provider
	var resolvedVersion, resolvedSource string
	prov, ok := reg.Get(o.ProviderName)
	if ok && runtimePolicy != nil && runtimePolicy.HasRestrictions() {
		if err := runtimePolicy.CheckProviderInstance(prov); err != nil {
			w.Errorf("%v", err)
			return exitcode.WithCode(err, exitcode.ConfigError)
		}
	}
	if ok && o.PluginVersion != "" {
		// Provider is already loaded -- verify its version satisfies the requested pin or constraint.
		desc := prov.Descriptor()
		if desc.Version == nil {
			w.WarnStderrf("--plugin-version does not apply to builtin provider %q (ignoring)", o.ProviderName)
		} else if !loadedProviderSatisfiesVersion(ctx, desc.Version.String(), o.PluginVersion) {
			err := fmt.Errorf("provider %q is loaded at version %s which does not satisfy requested version %s", o.ProviderName, desc.Version, o.PluginVersion)
			w.Errorf("%v", err)
			return exitcode.WithCode(err, exitcode.InvalidInput)
		}
	}
	if !ok {
		// Resolve both official and third-party plugin providers (with or without
		// an explicit version pin) through the canonical plugin fetcher so cache
		// misses auto-install from configured catalogs and cache hits enforce
		// signature, allowlist, and local-build policies.
		res, resolveErr := autoResolveProviderByName(ctx, o.ProviderName, o.PluginVersion, reg, pluginCfg, clientOpts...)
		switch {
		case resolveErr == nil:
			if res != nil {
				defer plugin.KillAll(res.Clients)
				resolvedVersion, resolvedSource = resolvedPluginProvenance(res)
			}
			prov, ok = reg.Get(o.ProviderName)
			if ok && w != nil && res != nil {
				logResolvedProviderVerbose(w, o.ProviderName, res)
			}
		case isProviderNotFoundError(resolveErr):
			if o.PluginVersion != "" || errors.Is(resolveErr, catalog.ErrNoMatchingVersion) {
				w.Errorf("%v", resolveErr)
				return exitcode.WithCode(resolveErr, exitcode.InvalidInput)
			}
		default:
			w.Errorf("%v", resolveErr)
			return exitcode.WithCode(resolveErr, providerFetchExitCode(resolveErr))
		}
	}
	if !ok {
		err := fmt.Errorf("provider %q not found (use '%s get providers' to list available providers)", o.ProviderName, o.BinaryName)
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}

	desc := prov.Descriptor()

	// Emit verbose provider summary
	if w != nil && w.VerboseEnabled() {
		verForLog := desc.Version.String()
		if resolvedVersion != "" {
			verForLog = resolvedVersion
		}
		w.Verbosef("Provider: %s (version=%s, capabilities=%v)", desc.Name, verForLog, desc.Capabilities)
		if desc.Description != "" {
			w.Verbosef("  %s", desc.Description)
		}
	}

	// Parse and validate inputs
	inputs, err := o.parseProviderInputs(ctx, desc)
	if err != nil {
		return err
	}

	// Resolve capability
	capability, err := o.resolveCapability(desc, inputs)
	if err != nil {
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}

	lgr.V(1).Info("using capability", "capability", capability)
	o.logVerboseExecution(w, capability, inputs)

	// Configure execution context (IOStreams, conflict strategy, output dir, redaction tracker)
	ctx, err = o.configureExecutionContext(ctx, capability)
	if err != nil {
		return err
	}
	if resolvedVersion != "" {
		ctx = provider.WithResolvedVersion(ctx, resolvedVersion)
	}
	if desc.Name == solutionprovider.ProviderName {
		filteredReg := runtimePolicy.FilterRegistry(reg)
		if solutionprovider.LoaderFromContext(ctx) == nil {
			ctx = solutionprovider.WithLoaderCtx(ctx, prepare.NewSubSolutionLoaderFromContext(ctx))
		}
		ctx = solutionprovider.WithProviderRegistry(ctx, filteredReg)
		appCfg := config.FromContext(ctx)
		baseOfficial := official.RegistryFromContext(ctx)
		if baseOfficial == nil {
			if appCfg != nil && appCfg.Settings.DisableOfficialProviders {
				baseOfficial = official.NewRegistryFrom(nil)
			} else {
				baseOfficial = official.NewRegistry()
			}
		}
		filteredOfficial := runtimePolicy.FilterOfficialRegistry(baseOfficial)
		ctx = solutionprovider.WithOfficialProvidersCtx(ctx, filteredOfficial)
		var provFetcher *plugin.Fetcher
		fOverrides := prepare.PluginFetcherOverrides{
			ExcludeOfficialCatalog: appCfg != nil && appCfg.Settings.DisableOfficialProviders,
		}
		if runtimePolicy != nil && len(runtimePolicy.AllowedCatalogs()) > 0 {
			fOverrides.AllowedCatalogs = runtimePolicy.AllowedCatalogs()
			fOverrides.ChainAllowedCatalogs = runtimePolicy.AllowedCatalogs()
		}
		if f, fErr := prepare.BuildPluginFetcherWithConfig(ctx, fOverrides); fErr == nil {
			provFetcher = f
			ctx = solutionprovider.WithPluginFetcherCtx(ctx, f)
		}
		ctx = solutionprovider.WithPluginConfigCtx(ctx, pluginCfg)
		if len(clientOpts) > 0 {
			ctx = solutionprovider.WithClientOptionsCtx(ctx, clientOpts)
		}
		childTracker := solutionprovider.NewChildClientTracker()
		ctx = solutionprovider.WithChildClientTracker(ctx, childTracker)
		defer childTracker.Close()
		if runtimePolicy != nil && runtimePolicy.HasRestrictions() {
			var childCleanup func()
			ctx, childCleanup = solutionprovider.AttachRuntimeProviderChildPolicy(
				ctx,
				runtimePolicy,
				filteredReg,
				filteredOfficial,
				provFetcher,
			)
			defer childCleanup()
		}
	}
	tracker := redact.FromContext(ctx)

	// Execute the provider
	start := time.Now()
	result, err := provider.Execute(ctx, prov, inputs)
	elapsed := time.Since(start)

	if err != nil {
		err = tracker.RedactError(err)
		w.Errorf("provider execution failed: %v", err)
		if errors.Is(err, solutionprovider.ErrProviderPolicy) ||
			errors.Is(err, plugin.ErrPluginDenied) ||
			errors.Is(err, plugin.ErrPluginNotAllowed) ||
			errors.Is(err, plugin.ErrExternalDisabled) {
			return exitcode.WithCode(err, exitcode.ConfigError)
		}
		return exitcode.WithCode(err, exitcode.GeneralError)
	}

	if w != nil {
		w.Verbosef("Completed in %s", elapsed.Round(time.Millisecond))
	}

	lgr.V(1).Info("provider executed",
		"duration", elapsed.Round(time.Millisecond),
		"dryRun", result.DryRun,
		"hasWarnings", len(result.Output.Warnings) > 0)

	// Scrub tracked scrt:/tkn: credentials from output data before rendering
	result.Output.Data = tracker.RedactAny(result.Output.Data)

	// Build output
	output := o.buildOutput(result, elapsed, resolvedVersion, resolvedSource)

	// Redact sensitive fields if requested
	if o.Redact && len(desc.SensitiveFields) > 0 {
		o.redactSensitiveFields(output, desc.SensitiveFields)
	}

	return o.writeOutput(ctx, output)
}

func providerFetchExitCode(err error) int {
	code := prepare.ErrorExitCode(err)
	if code == exitcode.FileNotFound {
		return exitcode.CatalogError
	}
	return code
}

func isProviderNotFoundError(err error) bool {
	return errors.Is(err, catalog.ErrArtifactNotFound) &&
		!errors.Is(err, catalog.ErrCatalogUnreachable) &&
		!errors.Is(err, catalog.ErrCredentialsRejected)
}

func loadedProviderSatisfiesVersion(ctx context.Context, loadedVer, requested string) bool {
	trimmed := strings.TrimSpace(requested)
	if trimmed == "" || strings.EqualFold(trimmed, "latest") {
		return true
	}
	ok, err := catversion.CheckConstraint(trimmed, loadedVer, catalog.IncludePreReleaseFromContext(ctx))
	return err == nil && ok
}

func logResolvedProviderVerbose(w *writer.Writer, name string, res *prepare.ResolveProviderResult) {
	switch {
	case res.Fetch.FromCache:
		w.Verbosef("Resolved provider %q (version %s) from local plugin cache", name, res.Fetch.Version)
	case res.IsOfficial:
		w.Verbosef("Resolved provider %q (version %s) from official registry", name, res.Fetch.Version)
	case res.Fetch.Catalog != "":
		w.Verbosef("Resolved provider %q (version %s) from catalog %q", name, res.Fetch.Version, res.Fetch.Catalog)
	default:
		w.Verbosef("Resolved provider %q (version %s)", name, res.Fetch.Version)
	}
}

// resolveCapability determines which capability to use for execution.
// If --capability is specified, validates and uses it.
// Otherwise, defaults to the first declared capability.
func (o *ProviderOptions) resolveCapability(desc *provider.Descriptor, inputs map[string]any) (provider.Capability, error) {
	if o.Capability != "" {
		requested := provider.Capability(o.Capability)
		if !requested.IsValid() {
			return "", fmt.Errorf("invalid capability %q (valid: from, transform, validation, authentication, action)", o.Capability)
		}

		// Check if the provider supports this capability
		for _, c := range desc.Capabilities {
			if c == requested {
				return requested, nil
			}
		}

		capStrs := make([]string, len(desc.Capabilities))
		for i, c := range desc.Capabilities {
			capStrs[i] = string(c)
		}
		return "", fmt.Errorf("provider %q does not support capability %q (supported: %v)", desc.Name, o.Capability, capStrs)
	}

	// Default to first capability
	if len(desc.Capabilities) == 0 {
		return "", fmt.Errorf("provider %q declares no capabilities", desc.Name)
	}

	// Auto-escalate to action capability when the operation is a write operation.
	// This lets `run provider` execute write operations (e.g., create_issue)
	// without requiring an explicit --capability=action flag.
	if operation, _ := inputs["operation"].(string); operation != "" && desc.IsWriteOperation(operation) {
		for _, c := range desc.Capabilities {
			if c == provider.CapabilityAction {
				return provider.CapabilityAction, nil
			}
		}
	}

	return desc.Capabilities[0], nil
}

// parseProviderInputs parses dynamic args, stdin, and --input flags into a
// merged input map. It also validates keys against the provider schema.
func (o *ProviderOptions) parseProviderInputs(ctx context.Context, desc *provider.Descriptor) (map[string]any, error) {
	lgr := logger.FromContext(ctx)
	w := writer.FromContext(ctx)

	extraParsed, err := flags.ParseDynamicInputArgs(o.DynamicArgs)
	if err != nil {
		err := fmt.Errorf("failed to parse input arguments: %w", err)
		w.Errorf("%v", err)
		return nil, exitcode.WithCode(err, exitcode.InvalidInput)
	}

	allParams := make([]string, 0, len(o.InputParams)+len(extraParsed))
	allParams = append(allParams, o.InputParams...)
	allParams = append(allParams, extraParsed...)

	var stdinReader io.Reader
	if o.IOStreams != nil {
		stdinReader = o.IOStreams.In
	}
	inputs, err := flags.ParseResolverFlagsWithStdin(allParams, stdinReader)
	if err != nil {
		err := fmt.Errorf("failed to parse input parameters: %w", err)
		w.Errorf("%v", err)
		return nil, exitcode.WithCode(err, exitcode.InvalidInput)
	}

	lgr.V(1).Info("parsed inputs", "count", len(inputs))

	if desc.Schema != nil && len(desc.Schema.Properties) > 0 {
		validKeys := make([]string, 0, len(desc.Schema.Properties))
		for k := range desc.Schema.Properties {
			validKeys = append(validKeys, k)
		}
		if err := flags.ValidateInputKeys(inputs, validKeys, fmt.Sprintf("provider %q", desc.Name)); err != nil {
			w.Errorf("%v", err)
			return nil, exitcode.WithCode(err, exitcode.InvalidInput)
		}
	}

	return inputs, nil
}

// logVerboseExecution emits verbose-level output summarising the capability,
// input keys, and dry-run state about to be executed.
func (o *ProviderOptions) logVerboseExecution(w *writer.Writer, capability provider.Capability, inputs map[string]any) {
	if w == nil {
		return
	}
	w.Verbosef("Capability: %s", capability)
	if len(inputs) > 0 {
		keys := make([]string, 0, len(inputs))
		for k := range inputs {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		w.Verbosef("Inputs: %v", keys)
	}
	if o.DryRun {
		w.Verbose("Mode: dry-run")
	}
}

// configureExecutionContext sets execution mode, dry-run, IOStreams, conflict
// strategy, backup, and output directory on the context.
func (o *ProviderOptions) configureExecutionContext(ctx context.Context, capability provider.Capability) (context.Context, error) {
	w := writer.FromContext(ctx)

	ctx = provider.WithExecutionMode(ctx, capability)
	ctx = provider.WithDryRun(ctx, o.DryRun)
	if o.DryRun {
		ctx = spec.WithCredentialResolver(ctx, spec.PlaceholderCredentialResolver())
	}
	if redact.FromContext(ctx) == nil {
		ctx = redact.WithTracker(ctx, redact.NewTracker())
	}

	// Inject IOStreams so streaming providers can write to the terminal.
	// For structured, diagram, interactive, or filtered output modes, route
	// provider stdout to stderr so stdout remains clean for kvx rendering.
	// For quiet mode, discard all provider output.
	if o.IOStreams != nil {
		providerOut := o.IOStreams.Out
		providerErr := o.IOStreams.ErrOut
		switch strings.ToLower(strings.TrimSpace(o.Output)) {
		case "json", "yaml", "csv", "toml", "mermaid", "tree":
			providerOut = o.IOStreams.ErrOut
		case "quiet":
			providerOut = io.Discard
			providerErr = io.Discard
		default:
			if o.Interactive || o.Expression != "" || o.Where != "" {
				providerOut = o.IOStreams.ErrOut
			}
		}
		ctx = provider.WithIOStreams(ctx, &provider.IOStreams{
			Out:    providerOut,
			ErrOut: providerErr,
		})
	}

	if o.OnConflict != "" {
		if !fileprovider.ConflictStrategy(o.OnConflict).IsValid() {
			err := fmt.Errorf("invalid --on-conflict value %q (valid: error, overwrite, skip, skip-unchanged, append)", o.OnConflict)
			w.Errorf("%v", err)
			return ctx, exitcode.WithCode(err, exitcode.InvalidInput)
		}
		ctx = provider.WithConflictStrategy(ctx, o.OnConflict)
	}
	if o.Backup {
		ctx = provider.WithBackup(ctx, true)
	}

	if o.OutputDir != "" && capability == provider.CapabilityAction {
		absDir, err := provider.AbsFromContext(ctx, o.OutputDir)
		if err != nil {
			w.Errorf("failed to resolve output directory %q: %v", o.OutputDir, err)
			return ctx, exitcode.WithCode(err, exitcode.InvalidInput)
		}
		if !o.DryRun {
			if err := os.MkdirAll(absDir, 0o755); err != nil {
				w.Errorf("failed to create output directory %q: %v", absDir, err)
				return ctx, exitcode.WithCode(err, exitcode.InvalidInput)
			}
		}
		ctx = provider.WithOutputDirectory(ctx, absDir)
	}

	return ctx, nil
}

func resolvedPluginProvenance(res *prepare.ResolveProviderResult) (version, source string) {
	if res == nil {
		return "", ""
	}
	version = res.Fetch.Version
	switch {
	case res.Fetch.Catalog != "":
		source = res.Fetch.Catalog
	case res.Fetch.Path != "" || res.Fetch.Version != "" || res.Fetch.FromCache:
		source = provider.SourcePlugin
	}
	return version, source
}

// buildOutput constructs the output map from an execution result
func (o *ProviderOptions) buildOutput(result *provider.ExecutionResult, elapsed time.Duration, resolvedVersion, resolvedSource string) map[string]any {
	output := map[string]any{
		"data": result.Output.Data,
	}

	if len(result.Output.Warnings) > 0 {
		output["warnings"] = result.Output.Warnings
	}

	if len(result.Output.Metadata) > 0 {
		output["metadata"] = result.Output.Metadata
	}

	if result.DryRun {
		output["dryRun"] = true
	}

	if o.ShowMetrics {
		provName := result.Provider.Descriptor().Name
		instVer, instSrc := provider.InfoFromInstance(provName, result.Provider)
		if resolvedVersion == "" {
			resolvedVersion = instVer
		}
		if resolvedSource == "" {
			resolvedSource = instSrc
		}
		execMeta := map[string]any{
			"provider": provName,
			"duration": elapsed.Round(time.Millisecond).String(),
			"dryRun":   result.DryRun,
		}
		if resolvedVersion != "" {
			execMeta["providerVersion"] = resolvedVersion
		}
		if resolvedSource != "" {
			execMeta["providerSource"] = resolvedSource
		}
		output["__execution"] = execMeta
	}

	return output
}

// redactSensitiveFields replaces sensitive field values with "[REDACTED]" in the output
func (o *ProviderOptions) redactSensitiveFields(output map[string]any, sensitiveFields []string) {
	data, ok := output["data"]
	if !ok {
		return
	}

	dataMap, ok := data.(map[string]any)
	if !ok {
		return
	}

	for _, field := range sensitiveFields {
		if _, exists := dataMap[field]; exists {
			dataMap[field] = "[REDACTED]"
		}
	}
}

// writeOutput writes provider output using kvx
func (o *ProviderOptions) writeOutput(ctx context.Context, output map[string]any) error {
	noColor := o.CliParams != nil && o.CliParams.NoColor
	kvxOpts := cmdflags.ToKvxOutputOptions(
		&o.KvxOutputFlags,
		kvx.WithIOStreams(o.IOStreams),
		kvx.WithOutputContext(ctx),
		kvx.WithOutputNoColor(noColor),
		kvx.WithOutputAppName(o.BinaryName+" run provider"),
		kvx.WithOutputHelp(o.BinaryName+" run provider", []string{
			"Provider Output Viewer",
			"",
			"Navigate: ↑↓ arrows | Back: ← | Enter: →",
			"Search: / or F3 | Expression: F6",
			"Copy path: F5 | Quit: q or F10",
		}),
	)

	return kvxOpts.Write(output)
}

// parseProviderNameVersion splits a provider argument into name and version
// components using the name@version syntax. If no @ separator is present (or @
// is at position 0), the full input is returned as the name with an empty version.
func parseProviderNameVersion(arg string) (name, version string) {
	if idx := strings.LastIndex(arg, "@"); idx > 0 {
		return arg[:idx], arg[idx+1:]
	}
	return arg, ""
}
