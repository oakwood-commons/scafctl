// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package scafctl

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"text/template"
	"time"

	"github.com/MakeNowJust/heredoc/v2"
	"github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/auth/handlerdep"
	"github.com/oakwood-commons/scafctl/pkg/auth/handlerinfo"
	customoauth2 "github.com/oakwood-commons/scafctl/pkg/auth/oauth2"
	authofficial "github.com/oakwood-commons/scafctl/pkg/auth/official"
	"github.com/oakwood-commons/scafctl/pkg/authpage"
	"github.com/oakwood-commons/scafctl/pkg/catalog/catalogindex"
	"github.com/oakwood-commons/scafctl/pkg/celexp"
	"github.com/oakwood-commons/scafctl/pkg/cmd/cmdutil"
	authcmd "github.com/oakwood-commons/scafctl/pkg/cmd/scafctl/auth"
	cachecmd "github.com/oakwood-commons/scafctl/pkg/cmd/scafctl/cache"
	catalogcmd "github.com/oakwood-commons/scafctl/pkg/cmd/scafctl/catalog"
	configcmd "github.com/oakwood-commons/scafctl/pkg/cmd/scafctl/config"
	credhelpercmd "github.com/oakwood-commons/scafctl/pkg/cmd/scafctl/credentialhelper"
	diffcmd "github.com/oakwood-commons/scafctl/pkg/cmd/scafctl/diff"
	doctorcmd "github.com/oakwood-commons/scafctl/pkg/cmd/scafctl/doctor"
	"github.com/oakwood-commons/scafctl/pkg/cmd/scafctl/eval"
	"github.com/oakwood-commons/scafctl/pkg/cmd/scafctl/explain"
	extractcmd "github.com/oakwood-commons/scafctl/pkg/cmd/scafctl/extract"
	"github.com/oakwood-commons/scafctl/pkg/cmd/scafctl/get"
	getcommands "github.com/oakwood-commons/scafctl/pkg/cmd/scafctl/get/commands"
	gitcredcmd "github.com/oakwood-commons/scafctl/pkg/cmd/scafctl/gitcredential"
	kubecmd "github.com/oakwood-commons/scafctl/pkg/cmd/scafctl/kube"
	"github.com/oakwood-commons/scafctl/pkg/cmd/scafctl/lint"
	lspcmd "github.com/oakwood-commons/scafctl/pkg/cmd/scafctl/lsp"
	mcpcmd "github.com/oakwood-commons/scafctl/pkg/cmd/scafctl/mcp"
	newcmd "github.com/oakwood-commons/scafctl/pkg/cmd/scafctl/new"
	"github.com/oakwood-commons/scafctl/pkg/cmd/scafctl/options"
	"github.com/oakwood-commons/scafctl/pkg/cmd/scafctl/packagecmd"
	pluginscmd "github.com/oakwood-commons/scafctl/pkg/cmd/scafctl/plugins"
	refactorcmd "github.com/oakwood-commons/scafctl/pkg/cmd/scafctl/refactor"
	"github.com/oakwood-commons/scafctl/pkg/cmd/scafctl/render"
	"github.com/oakwood-commons/scafctl/pkg/cmd/scafctl/run"
	secretscmd "github.com/oakwood-commons/scafctl/pkg/cmd/scafctl/secrets"
	servecmd "github.com/oakwood-commons/scafctl/pkg/cmd/scafctl/serve"
	statecmd "github.com/oakwood-commons/scafctl/pkg/cmd/scafctl/state"
	testcmd "github.com/oakwood-commons/scafctl/pkg/cmd/scafctl/test"
	updatecmd "github.com/oakwood-commons/scafctl/pkg/cmd/scafctl/update"
	validatecmd "github.com/oakwood-commons/scafctl/pkg/cmd/scafctl/validate"
	vendorcmd "github.com/oakwood-commons/scafctl/pkg/cmd/scafctl/vendor"
	"github.com/oakwood-commons/scafctl/pkg/cmd/scafctl/version"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/credentialhelper"
	"github.com/oakwood-commons/scafctl/pkg/credentials"
	"github.com/oakwood-commons/scafctl/pkg/doctor"
	scafpath "github.com/oakwood-commons/scafctl/pkg/filepath"
	"github.com/oakwood-commons/scafctl/pkg/gitcredential"
	"github.com/oakwood-commons/scafctl/pkg/gotmpl"
	"github.com/oakwood-commons/scafctl/pkg/httpc"
	"github.com/oakwood-commons/scafctl/pkg/kube"
	"github.com/oakwood-commons/scafctl/pkg/kube/clusterconfig"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/mcp/initconfig"
	"github.com/oakwood-commons/scafctl/pkg/metrics"
	"github.com/oakwood-commons/scafctl/pkg/paths"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/profiler"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/official"
	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/oakwood-commons/scafctl/pkg/secrets"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	solprepare "github.com/oakwood-commons/scafctl/pkg/solution/prepare"
	"github.com/oakwood-commons/scafctl/pkg/telemetry"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/errfmt"
	"github.com/oakwood-commons/scafctl/pkg/terminal/input"
	skvx "github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/output"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/oakwood-commons/scafctl/pkg/update"
	"github.com/spf13/cobra"
)

// rootUsageTemplate is a custom usage template that hides global (persistent)
// flags from all commands and instead directs users to "scafctl options".
// This is based on Cobra's default usage template with the inherited-flags
// section replaced by a one-line pointer, matching kubectl's UX pattern.
// Local flags (command-specific) are still shown on subcommands.
const rootUsageTemplate = `Usage:{{if .Runnable}}
  {{.UseLine}}{{end}}{{if .HasAvailableSubCommands}}
  {{.CommandPath}} [command]{{end}}{{if gt (len .Aliases) 0}}

Aliases:
  {{.NameAndAliases}}{{end}}{{if .HasExample}}

Examples:
{{.Example}}{{end}}{{if .HasAvailableSubCommands}}{{$cmds := .Commands}}{{if eq (len .Groups) 0}}

Available Commands:{{range $cmds}}{{if (or .IsAvailableCommand (eq .Name "help"))}}
  {{rpad .Name .NamePadding }} {{.Short}}{{end}}{{end}}{{else}}{{range $group := .Groups}}

{{.Title}}{{range $cmds}}{{if (and (eq .GroupID $group.ID) (or .IsAvailableCommand (eq .Name "help")))}}
  {{rpad .Name .NamePadding }} {{.Short}}{{end}}{{end}}{{end}}{{if not .AllChildCommandsHaveGroup}}

Additional Commands:{{range $cmds}}{{if (and (eq .GroupID "") (or .IsAvailableCommand (eq .Name "help")))}}
  {{rpad .Name .NamePadding }} {{.Short}}{{end}}{{end}}{{end}}{{end}}{{end}}{{if .HasParent}}{{if .NonInheritedFlags.HasAvailableFlags}}

Flags:
{{.NonInheritedFlags.FlagUsages | trimTrailingWhitespaces}}{{end}}{{end}}{{if .HasHelpSubCommands}}

Additional help topics:{{range .Commands}}{{if .IsAdditionalHelpTopicCommand}}
  {{rpad .CommandPath .CommandPathPadding}} {{.Short}}{{end}}{{end}}{{end}}{{if and .Annotations (eq (index .Annotations "commandType") "main")}}{{$hasQuickStart := false}}{{range .Commands}}{{if and .IsAvailableCommand (or (eq .Name "explore") (eq .Name "new") (eq .Name "doctor"))}}{{$hasQuickStart = true}}{{end}}{{end}}{{if $hasQuickStart}}

Quick Start:{{range .Commands}}{{if and .IsAvailableCommand (eq .Name "explore")}}
  {{$.CommandPath}} explore        Interactive tour of commands and capabilities{{end}}{{end}}{{range .Commands}}{{if and .IsAvailableCommand (eq .Name "new")}}
  {{$.CommandPath}} new solution   Scaffold a new solution file{{end}}{{end}}{{range .Commands}}{{if and .IsAvailableCommand (eq .Name "doctor")}}
  {{$.CommandPath}} doctor         Check environment, auth, and tool setup{{end}}{{end}}{{end}}{{end}}{{if .HasAvailableSubCommands}}

Use "{{.CommandPath}} [command] --help" for more information about a command.{{end}}
Use "{{if and .Annotations (eq (index .Annotations "commandType") "main")}}{{.CommandPath}}{{else if and .Parent .Parent.Annotations (eq (index .Parent.Annotations "commandType") "main")}}{{.Parent.CommandPath}}{{else if and .Parent .Parent.Parent .Parent.Parent.Annotations (eq (index .Parent.Parent.Annotations "commandType") "main")}}{{.Parent.Parent.CommandPath}}{{else if and .Parent .Parent.Parent .Parent.Parent.Parent .Parent.Parent.Parent.Annotations (eq (index .Parent.Parent.Parent.Annotations "commandType") "main")}}{{.Parent.Parent.Parent.CommandPath}}{{else}}{{.Root.CommandPath}}{{end}} options" for a list of global command-line options (applies to all commands).
`

// Command group IDs for organizing subcommands in help output. Exported so
// embedders adding custom subcommands can place them in standard groups.
const (
	GroupCore     = "core"
	GroupInspect  = "inspect"
	GroupArtifact = "artifact"
	GroupConfig   = "config"
	GroupPlugin   = "plugin"
	GroupServer   = "server"

	groupCore     = GroupCore
	groupInspect  = GroupInspect
	groupArtifact = GroupArtifact
	groupConfig   = GroupConfig
	groupPlugin   = GroupPlugin
	groupServer   = GroupServer
)

// RootOptions configures a Root() invocation. All fields are optional;
// nil values use production defaults. Passing a non-nil RootOptions
// enables fully parallel in-process execution because each call
// to Root() creates its own isolated state.
type RootOptions struct {
	// IOStreams overrides the default os.Stdin/Stdout/Stderr streams.
	// When nil, standard OS streams are used.
	IOStreams *terminal.IOStreams

	// ExitFunc overrides os.Exit. When non-nil it is passed through
	// writer.WithExitFunc so that ErrorWithCode/ErrorWithExit call
	// this function instead of terminating the process. Useful for
	// in-process test execution where panicking or returning an error
	// is preferred over killing the process.
	ExitFunc func(code int)

	// ConfigPath overrides the --config flag default.
	ConfigPath string

	// BinaryName overrides the default CLI binary name used by this command
	// tree: root command Use field (unless Use is explicitly set), subcommand
	// Short descriptions, env var prefix, telemetry service name, and version
	// output. Solution discovery and cache paths are wired through
	// settings.Run.BinaryName.
	// When empty, defaults to settings.CliBinaryName ("scafctl").
	BinaryName string

	// Use overrides the Cobra Use field on the returned command while leaving
	// BinaryName responsible for XDG paths, environment variable prefixes, and
	// telemetry service.name. Set Use when mounting Root() as a subcommand under
	// a parent CLI (e.g. BinaryName: "acme", Use: "platform"). When empty,
	// defaults to the sanitized BinaryName.
	Use string

	// Short overrides the one-line Cobra Short description on the returned
	// command. When empty, the default scafctl Short description is used.
	Short string

	// Long overrides the multi-line Cobra Long description on the returned
	// command. When empty, the default scafctl Long description is used.
	Long string

	// DisabledCommands lists top-level subcommand names (e.g. "serve", "lsp",
	// "vendor") to omit from the returned command tree. Groups with no remaining
	// commands are omitted automatically so help output stays clean.
	DisabledCommands []string

	// DisableOfficialCatalog prevents the built-in "official" catalog
	// (oci://ghcr.io/oakwood-commons) from being added to the catalog chain or
	// written during config reset. Equivalent to setting
	// settings.disableOfficialCatalog: true at the embedder base layer.
	DisableOfficialCatalog bool

	// DisableEmbeddedAuthDefaults omits built-in auth.github and auth.entra
	// OAuth client registrations when bootstrapping/resetting configuration or
	// resolving fallback login scopes. Embedders set this when providing
	// organization-owned OAuth client IDs via ConfigDefaults.
	DisableEmbeddedAuthDefaults bool

	// DisableOfficialProviders disables automatic resolution of first-party
	// providers from ghcr.io/oakwood-commons by default. Equivalent to setting
	// settings.disableOfficialProviders: true at the embedder base layer.
	DisableOfficialProviders bool

	// DisableOfficialAuthHandlers disables automatic resolution of first-party
	// auth handler plugins from ghcr.io/oakwood-commons by default. Equivalent
	// to setting settings.disableOfficialAuthHandlers: true at the embedder base
	// layer.
	DisableOfficialAuthHandlers bool

	// PreRunHook is called within PersistentPreRun after scafctl's standard
	// setup (config, logger, auth, telemetry) is complete but before the
	// command's own RunE executes. The context on cmd is fully initialized.
	// When nil, no additional hook runs.
	PreRunHook func(cmd *cobra.Command, args []string) error

	// VersionExtra is additional version info displayed alongside scafctl's
	// own version. When non-nil, the version command shows both the
	// embedder's and scafctl's versions.
	VersionExtra *settings.VersionInfo

	// ConfigDefaults is an optional YAML byte slice providing embedder-level
	// configuration defaults. These are merged after scafctl's built-in
	// defaults but before the user's config file, environment variables,
	// and CLI flags.
	//
	// Merge precedence (lowest to highest):
	//  1. scafctl built-in defaults (setDefaults)
	//  2. ConfigDefaults (this field)
	//  3. User config file (~/.config/<binary>/config.yaml)
	//  4. Environment variables
	//  5. CLI flags
	ConfigDefaults []byte

	// AuthPluginDirs specifies directories to scan for auth handler plugin
	// binaries. Discovered plugins are registered in the auth.Registry
	// alongside built-in handlers during PersistentPreRunE.
	AuthPluginDirs []string

	// BuiltinAuthHandlers are pre-built auth handler instances that the
	// embedder compiles into the binary. They are registered eagerly at
	// startup before config-based or plugin handlers, and appear in
	// 'get auth-handler' and 'auth handlers' immediately.
	BuiltinAuthHandlers []auth.Handler

	// SecretStore overrides the shared secrets.Store used by auth handlers,
	// credential ValueRefs (scrt:), and provider plugin HostService callbacks.
	// When nil, a default store is initialized via secrets.New using the
	// active configuration.
	SecretStore secrets.Store

	// GoTemplateFuncs are custom Go-template functions the embedder compiles
	// into the binary. They are registered additively at startup (built-ins win
	// on name collision) so they become available to the go-template provider
	// and every other gotmpl consumer, and appear in list_go_template_functions
	// and 'get template functions'. A name that collides with a built-in or a
	// previously-registered function fails startup loudly. To deliberately
	// replace a built-in, call gotmpl.RegisterFuncsOverride directly instead.
	GoTemplateFuncs template.FuncMap

	// goTemplateFuncsRegistered guards GoTemplateFuncs registration so that
	// executing the same command more than once (a REPL, a long-running host,
	// or repeated calls in tests) does not re-register the process-global
	// functions and self-collide. PersistentPreRun runs sequentially, so a
	// plain bool is sufficient.
	goTemplateFuncsRegistered bool

	// ActionDiscoveryFileNames overrides the action file names used by
	// auto-discovery in DiscoveryModeAction ("run action", "run resolver --action",
	// "validate resolver --action", "get schema --action") and as the fallback in
	// DiscoveryModeResolver ("validate", "test", "render", "plugins install",
	// "get schema", "get solution .", "lock update", "refactor rename", "doctor",
	// "run resolver", "validate resolver"). When empty, the defaults
	// ("actions.yaml", "actions.yml") are used.
	ActionDiscoveryFileNames []string

	// SolutionDiscoveryFileNames specifies additional solution file names
	// appended (without duplicates) after the built-in solution file names
	// during auto-discovery across all discovery modes. Unlike
	// ActionDiscoveryFileNames, which replaces default action file names,
	// SolutionDiscoveryFileNames extends the built-in list so standard names
	// such as "solution.yaml" continue to work. When empty, falls back to
	// discovery.additionalFileNames from configuration; when both are empty,
	// only the built-in solution file names are searched.
	SolutionDiscoveryFileNames []string

	// OfficialProviders overrides the default official provider registry used
	// for auto-resolution. When nil and DisableOfficialProviders is false,
	// the default registry (all first-party providers) is used.
	// Embedders can supply a custom registry via official.NewRegistryFrom to
	// extend or replace the default set.
	OfficialProviders *official.Registry

	// OfficialAuthHandlers overrides the default official auth handler registry
	// used for auto-resolution. When nil and DisableOfficialAuthHandlers is
	// false, the default registry (4 extracted first-party auth handlers) is
	// used. Embedders can supply a custom registry via
	// authofficial.NewRegistryFrom to extend or replace the default set.
	OfficialAuthHandlers *authofficial.Registry

	// PluginSignaturePolicy overrides the plugin signature verification policy.
	// When nil, the policy is derived from the app configuration
	// (config.Plugins.Signatures). Embedders can supply a policy directly
	// to enforce stricter verification without relying on user config.
	PluginSignaturePolicy *plugin.SignaturePolicy

	// ClusterResolver resolves Kubernetes/OpenShift cluster names to
	// connection details. When non-nil it is attached to the command context
	// so cluster-aware commands can map a positional cluster name to its API
	// server URL, auth type, and OIDC audience. When nil, those commands fall
	// back to explicit --server flags and auto-detection. scafctl ships no
	// cluster data; embedders with a cluster registry provide the
	// implementation.
	ClusterResolver kube.ClusterResolver

	// DetailedExitCode sets the default for the --detailed-exit-code flag on
	// run solution and run action. When true, a partial-success run (some
	// continueOnError actions failed, none failed hard) exits with
	// exitcode.PartialSuccess (12) instead of 0. When unset (false, the
	// default), partial success exits 0, matching direct scafctl behavior.
	// The per-invocation --detailed-exit-code flag overrides this default.
	DetailedExitCode bool

	// AuthPageRenderer overrides the complete HTML document rendered on the
	// localhost browser callback server for interactive OAuth logins (both
	// custom OAuth2 handlers and auth handler plugins that consume the SDK
	// callback page bundle). When nil, authpage.DefaultRenderer is used:
	// Blueprint with the embedded scafctl logo when BinaryName is unset or
	// "scafctl", and Blueprint with a plain-text brand wordmark when
	// BinaryName is set to a custom CLI name.
	AuthPageRenderer authpage.Renderer

	// MCPSkillSupplement is optional markdown appended to the embedded
	// SKILL.md installed or printed by '<binary> mcp init'. Embedders can
	// supply organization- or platform-specific authoring guidance (such as
	// custom auth handlers, catalogs, or internal conventions) while keeping
	// the built-in authoring skill intact. When empty, only the built-in
	// skill template is emitted.
	MCPSkillSupplement string

	// UpdateConfig configures the built-in '<binary> update' (alias 'upgrade')
	// command and remote latest-version lookups in '<binary> version'.
	//
	// Default behavior when nil:
	//   - When BinaryName is empty or "scafctl" and VersionExtra is nil, defaults
	//     to upstream oakwood-commons/scafctl GitHub Releases with keyless
	//     Sigstore OIDC + Rekor verification.
	//   - When BinaryName is set to a custom CLI name or VersionExtra is non-nil,
	//     self-update and remote version checks are automatically disabled so an
	//     embedder binary can never overwrite itself with upstream scafctl.
	UpdateConfig *update.Config

	// DoctorChecks registers additional environment diagnostic checks executed by
	// '<binary> doctor'. When empty, only the built-in diagnostic categories run.
	DoctorChecks []doctor.Check

	// ErrorFormatter overrides the default CLI error presenter (errfmt.Format)
	// used by writer.Writer and Execute when rendering errors on stderr. When
	// nil, errfmt.Format (registered by RegisterDefaults) is used, deduplicating
	// redundant outer wrapper prefixes unless --debug is active and appending
	// actionable Hint: sublines using the configured BinaryName and Use prefix.
	ErrorFormatter writer.ErrorFormatter

	// NoInput sets the default for the global --no-input flag, disabling all
	// interactive prompts and forms when true. When unset (false, the default),
	// interactive prompts are enabled on TTYs unless suppressed by --no-input,
	// --quiet, structured output, piped stdin, or CI detection.
	NoInput bool
}

// NewRootOptions returns a RootOptions with production defaults
// (nil IOStreams, nil ExitFunc, empty ConfigPath).
func NewRootOptions() *RootOptions {
	return &RootOptions{}
}

// Root creates and returns the root cobra.Command for the scafctl CLI tool.
// It sets up persistent flags, configures logging, handles profiler options,
// validates command arguments, and adds subcommands to declaratively discover
// data, shape configuration, and run portable workflows.
//
// opts may be nil, in which case production defaults are used.
// Each invocation constructs an isolated command tree and updates
// paths.SetAppName(binaryName) as the process default (callers querying
// multiple app names in one process should use paths.*For(appName)).
//
// The returned cleanup function releases auth handler plugins and telemetry
// resources. Callers must defer it after Execute() returns so that resources
// are released even when RunE returns an error (cobra skips PersistentPostRun
// in that case). The function is idempotent and safe to call multiple times.
func Root(opts *RootOptions) (*cobra.Command, func()) {
	RegisterDefaults()
	if opts == nil {
		opts = NewRootOptions()
	}

	// Per-invocation state — no package-level mutable variables.
	cliParams := settings.NewCliParams()
	var (
		configPathVal      = configPathValue{raw: opts.ConfigPath, resolved: opts.ConfigPath}
		cwdFlag            string
		authProfileFlag    string
		allowProvidersFlag []string
		denyProvidersFlag  []string
		debugFlag          bool
		logFormat          = "console"
		logFile            string
		otelInsecure       bool
		telShutdown        func(context.Context) error
		telShutdownTimeout = settings.DefaultOTelShutdownTimeout
		telTokenHolder     *telemetry.TokenHolder
		authPluginClients  []*plugin.AuthHandlerClient
		authLazyHandlers   []*plugin.LazyAuthHandlerWrapper
		authClientsMu      sync.Mutex // guards authPluginClients from concurrent fallback resolvers
	)

	// Resolve binary name: use caller-provided or default to settings.CliBinaryName ("scafctl").
	binaryName := settings.CliBinaryName
	if opts.BinaryName != "" {
		binaryName = settings.SanitizeBinaryName(opts.BinaryName)
	}
	envPrefix := settings.SafeEnvPrefix(binaryName)
	cliParams.BinaryName = binaryName
	paths.SetAppName(binaryName)

	// Seed the embedder-supplied default for --no-input.
	cliParams.NoInput = opts.NoInput

	// Seed the embedder-supplied default for the --detailed-exit-code flag.
	// RootOptions does not thread into the run subcommand tree, so the default
	// is carried on settings.Run, where the run commands read it as the flag
	// default. The per-invocation --detailed-exit-code flag overrides it.
	cliParams.DetailedExitCode = opts.DetailedExitCode

	// Record the embedder's version (if supplied) so state metadata can capture
	// the invoking CLI/frontend provenance distinctly from the engine version.
	if opts.VersionExtra != nil && opts.VersionExtra.BuildVersion != "" {
		cliParams.EmbedderVersion = opts.VersionExtra.BuildVersion
	}

	// Wire embedder-supplied discovery file names into cliParams
	// so they are available via settings.FromContext during command execution.
	if len(opts.ActionDiscoveryFileNames) > 0 {
		cliParams.ActionDiscoveryFileNames = slices.Clone(opts.ActionDiscoveryFileNames)
	}
	if len(opts.SolutionDiscoveryFileNames) > 0 {
		cliParams.SolutionDiscoveryFileNames = slices.Clone(opts.SolutionDiscoveryFileNames)
	}

	// Resolve IOStreams: use caller-provided or default to OS streams.
	ioStreams := opts.IOStreams
	if ioStreams == nil {
		ioStreams = terminal.NewIOStreams(os.Stdin, os.Stdout, os.Stderr, true)
	}

	// Build writer options (e.g. custom exit function for in-process test execution).
	var writerOpts []writer.Option
	if opts.ExitFunc != nil {
		writerOpts = append(writerOpts, writer.WithExitFunc(opts.ExitFunc))
	}
	if opts.ErrorFormatter != nil {
		writerOpts = append(writerOpts, writer.WithErrorFormatter(opts.ErrorFormatter))
	}

	// cleanup is assigned after cCmd to capture per-invocation state.
	// PersistentPostRun calls it on success; the caller defers it for the error path.
	// Initialised to a noop so early-exit paths can call it safely before the
	// real implementation is wired up at the end of Root().
	cleanup := func() {}

	rootUse := binaryName
	if opts.Use != "" {
		rootUse = opts.Use
	}
	rootShort := "Declaratively discover data, shape configuration, and run portable workflows for humans and AI agents"
	if opts.Short != "" {
		rootShort = opts.Short
	}
	rootLong := heredoc.Doc(`
		Declaratively discover data, shape configuration, and run portable workflows for humans and AI agents.

		Define testable Solutions that gather values from APIs, files, Git, and environments, transform data safely with CEL, execute parallel cross-platform action graphs, share versioned bundles via OCI registries, and expose live schemas and dry-run validation to AI assistants over MCP.
	`)
	if opts.Long != "" {
		rootLong = opts.Long
	}

	var cCmd *cobra.Command
	cCmd = &cobra.Command{
		Use:           rootUse,
		Short:         rootShort,
		Long:          rootLong,
		SilenceUsage:  false,
		SilenceErrors: true,
		PersistentPreRun: func(execCmd *cobra.Command, args []string) {
			isDoctorCmd := execCmd.Name() == "doctor"
			isAuthDiagnose := execCmd.Name() == "diagnose" && execCmd.Parent() != nil && execCmd.Parent().Name() == "auth"
			isSecretsList := execCmd.Name() == "list" && execCmd.Parent() != nil && execCmd.Parent().Name() == "secrets"
			isMCPServe := execCmd.Name() == "serve" && execCmd.Parent() != nil && execCmd.Parent().Name() == "mcp"
			liveTokenDiag, _ := execCmd.Flags().GetBool("live-token")
			isReadOnlyDiag := isDoctorCmd || isSecretsList || (isAuthDiagnose && !liveTokenDiag)

			// Opportunistically clean up leftover Windows '<exe>.old.exe' from a
			// prior self-update (no-op on Unix and on hot/read-only diagnostic paths).
			if !isReadOnlyDiag {
				update.CleanupStaleOldExecutable(os.Args)
			}

			// Capture the subcommand path prefix when Root() is mounted underneath a
			// parent CLI (e.g. ["platform"] for "acme platform ...").
			cliParams.CommandPrefix = resolveCommandPrefix(cCmd)

			// Validate --cwd before config and log-file path resolution so explicit
			// relative --config and --log-file paths resolve against the target
			// working directory while default XDG config discovery remains unchanged.
			var absCwd string
			if cwdFlag != "" {
				var cwdErr error
				absCwd, cwdErr = provider.ValidateDirectory(cwdFlag)
				if cwdErr != nil {
					if !execCmd.Flags().Changed("no-color") && settings.IsNoColorEnv() {
						cliParams.NoColor = true
					}
					if cliParams.NoColor {
						ioStreams.ColorEnabled = false
					}
					if debugFlag {
						cliParams.MinLogLevel = logger.LevelDebug
					} else if !execCmd.Flags().Changed("log-level") {
						if envLevel := os.Getenv(envPrefix + "_LOG_LEVEL"); envLevel != "" {
							cliParams.MinLogLevel = envLevel
						} else if envDebug := os.Getenv(envPrefix + "_DEBUG"); envDebug != "" && envDebug != "0" && envDebug != "false" {
							cliParams.MinLogLevel = logger.LevelDebug
						}
					}
					earlyW := writer.New(ioStreams, cliParams, buildRunWriterOpts(writerOpts, opts, execCmd, nil, authProfileFlag, envPrefix)...)
					cleanup()
					earlyW.ErrorWithExitf("--cwd: %v", cwdErr)
					return
				}
			}

			configPathVal.resolve(absCwd)

			// Load configuration first (before logger setup so config can influence log level)
			// Build config manager options from RootOptions.
			configOpts := []config.ManagerOption{
				config.WithAppName(binaryName),
			}
			if opts.DisableOfficialCatalog {
				configOpts = append(configOpts, config.WithDisableOfficialCatalog(true))
			}
			if opts.DisableEmbeddedAuthDefaults {
				configOpts = append(configOpts, config.WithDisableEmbeddedAuthDefaults(true))
			}
			if opts.DisableOfficialProviders {
				configOpts = append(configOpts, config.WithDisableOfficialProviders(true))
			}
			if opts.DisableOfficialAuthHandlers {
				configOpts = append(configOpts, config.WithDisableOfficialAuthHandlers(true))
			}
			if len(opts.ConfigDefaults) > 0 {
				configOpts = append(configOpts, config.WithBaseConfig(opts.ConfigDefaults))
			}
			if envPrefix != config.EnvPrefix {
				configOpts = append(configOpts, config.WithEnvPrefix(envPrefix))
			}
			allowProvidersChanged := execCmd.Flags().Changed("allow-providers") || cCmd.PersistentFlags().Changed("allow-providers")
			denyProvidersChanged := execCmd.Flags().Changed("deny-providers") || cCmd.PersistentFlags().Changed("deny-providers")
			if allowProvidersChanged || denyProvidersChanged {
				configOpts = append(configOpts, config.WithCLIProviderPolicy(
					allowProvidersChanged,
					allowProvidersFlag,
					denyProvidersChanged,
					denyProvidersFlag,
				))
			}
			effectiveConfigPath := configPathVal.String()
			if effectiveConfigPath == "" && isReadOnlyDiag {
				effectiveConfigPath = filepath.Join(paths.ConfigHome(), binaryName, paths.ConfigFileName)
			}
			mgr := config.NewManager(effectiveConfigPath, configOpts...)
			cfg, err := mgr.Load()
			configLoadErr := err
			if configLoadErr != nil {
				if !isDoctorCmd {
					// Use stderr directly since writer isn't set up yet
					_, _ = ioStreams.ErrOut.Write([]byte("Warning: failed to load config: " + configLoadErr.Error() + "\n"))
				}
				// Continue with defaults so config repair/inspection commands stay runnable;
				// commands that require valid configuration check config.LoadErrorFromContext(ctx).
				cfg = &config.Config{
					Settings: config.Settings{
						DisableOfficialCatalog:      opts.DisableOfficialCatalog,
						DisableEmbeddedAuthDefaults: opts.DisableEmbeddedAuthDefaults,
						DisableOfficialProviders:    opts.DisableOfficialProviders,
						DisableOfficialAuthHandlers: opts.DisableOfficialAuthHandlers,
					},
					Providers: mgr.ParsedProviders(),
				}
				if allowProvidersChanged {
					cfg.Providers.Allowed = slices.Clone(allowProvidersFlag)
					cfg.Providers.PolicySources.Allowed = "--allow-providers"
				}
				if denyProvidersChanged {
					cfg.Providers.Denied = slices.Clone(denyProvidersFlag)
					cfg.Providers.PolicySources.Denied = "--deny-providers"
				}
				if lockedErr := config.ApplyLockedProvidersEnv(envPrefix, &cfg.Providers); lockedErr != nil && configLoadErr == nil {
					configLoadErr = lockedErr
				}
			}

			// Apply config settings and NO_COLOR environment variable to cliParams (CLI flags take precedence)
			if !execCmd.Flags().Changed("no-color") {
				cliParams.NoColor = cfg.Settings.NoColor || settings.IsNoColorEnv()
			}
			if cliParams.NoColor {
				ioStreams.ColorEnabled = false
			}
			if !execCmd.Flags().Changed("quiet") {
				cliParams.IsQuiet = cfg.Settings.Quiet
			}
			if !execCmd.Flags().Changed("no-input") {
				if envNoInput, ok := os.LookupEnv(envPrefix + "_NO_INPUT"); ok {
					trimmed := strings.TrimSpace(envNoInput)
					switch {
					case trimmed == "" || trimmed == "0" || strings.EqualFold(trimmed, "false"):
						cliParams.NoInput = false
					default:
						cliParams.NoInput = true
					}
				}
			}

			// Apply discovery config: embedder RootOptions take precedence; otherwise
			// populate from configuration and mark as config-derived so reloaded
			// configs in long-lived servers can supersede startup values.
			if len(opts.ActionDiscoveryFileNames) > 0 {
				cliParams.ActionDiscoveryFileNames = slices.Clone(opts.ActionDiscoveryFileNames)
				cliParams.ActionDiscoveryFromConfig = false
			} else {
				cliParams.ActionDiscoveryFileNames = slices.Clone(cfg.Discovery.ActionFiles)
				cliParams.ActionDiscoveryFromConfig = true
			}
			if len(opts.SolutionDiscoveryFileNames) > 0 {
				cliParams.SolutionDiscoveryFileNames = slices.Clone(opts.SolutionDiscoveryFileNames)
				cliParams.SolutionDiscoveryFromConfig = false
			} else {
				cliParams.SolutionDiscoveryFileNames = slices.Clone(cfg.Discovery.AdditionalFileNames)
				cliParams.SolutionDiscoveryFromConfig = true
			}

			// Resolve log level with precedence: flag > --debug > env > config > default ("none")
			resolvedLogLevel := cliParams.MinLogLevel // flag value or default
			if !execCmd.Flags().Changed("log-level") {
				// Flag not explicitly set — check env vars, then config
				if envLevel := os.Getenv(envPrefix + "_LOG_LEVEL"); envLevel != "" {
					resolvedLogLevel = envLevel
				} else if envDebug := os.Getenv(envPrefix + "_DEBUG"); envDebug != "" && envDebug != "0" && envDebug != "false" {
					resolvedLogLevel = logger.LevelDebug
				} else if cfg.Logging.Level != "" {
					resolvedLogLevel = cfg.Logging.Level
				}
			}
			// --debug flag always wins (it's an explicit override)
			if debugFlag {
				resolvedLogLevel = logger.LevelDebug
			}
			cliParams.MinLogLevel = resolvedLogLevel

			// Resolve log format with precedence: flag > env > config > default ("console")
			resolvedFormat := logFormat // flag value or default
			if !execCmd.Flags().Changed("log-format") {
				if envFormat := os.Getenv(envPrefix + "_LOG_FORMAT"); envFormat != "" {
					resolvedFormat = envFormat
				} else if cfg.Logging.Format != "" {
					resolvedFormat = cfg.Logging.Format
				}
			}

			// Resolve log file with precedence: flag > env > default (empty = stderr)
			execLogFileChanged := execCmd.Flags().Changed("log-file")
			logFileChanged := execLogFileChanged || cCmd.PersistentFlags().Changed("log-file")
			resolvedLogFile := logFile
			if execLogFileChanged {
				if f := execCmd.Flags().Lookup("log-file"); f != nil {
					resolvedLogFile = f.Value.String()
				}
			}
			if !logFileChanged {
				if envPath := os.Getenv(envPrefix + "_LOG_PATH"); envPath != "" {
					resolvedLogFile = envPath
				}
			}
			resolvedLogFile = resolveRelativeToCwd(absCwd, resolvedLogFile)

			// ── OTel setup (must run before logger so otellogr picks up real provider) ──
			// Priority: CLI flag > OTEL_EXPORTER_OTLP_ENDPOINT env var > config file > default (empty)
			otelEndpoint := cfg.Telemetry.Endpoint
			if envEndpoint := os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT"); envEndpoint != "" {
				otelEndpoint = envEndpoint
			}
			if execCmd.Flags().Changed("otel-endpoint") {
				otelEndpoint, _ = execCmd.Flags().GetString("otel-endpoint")
			}
			isOfflineCmd := false
			if offlineFlag := execCmd.Flags().Lookup("offline"); offlineFlag != nil && offlineFlag.Value.String() == "true" && (isDoctorCmd || offlineFlag.Changed) {
				isOfflineCmd = true
				otelEndpoint = ""
			}
			// Priority for insecure: CLI flag > config file > ambient OTEL_EXPORTER_OTLP_INSECURE (bare host:port only) > default (false)
			resolvedOtelInsecure := cfg.Telemetry.Insecure
			otelInsecureSet := configLoadErr == nil && mgr.Sources()["telemetry.insecure"] != config.SourceDefault
			if execCmd.Flags().Changed("otel-insecure") {
				resolvedOtelInsecure = otelInsecure
				otelInsecureSet = true
			}
			// Service name: CLI has no override flag; config file > default (binary name)
			serviceName := binaryName
			if cfg.Telemetry.ServiceName != "" {
				serviceName = cfg.Telemetry.ServiceName
			}
			if cfg.Telemetry.ShutdownTimeout != "" {
				if parsedTimeout, tErr := time.ParseDuration(cfg.Telemetry.ShutdownTimeout); tErr == nil && parsedTimeout > 0 {
					telShutdownTimeout = parsedTimeout
				}
			}
			var tokenHolder *telemetry.TokenHolder
			if cfg.Telemetry.AuthProvider != "" {
				tokenHolder = telemetry.NewTokenHolder()
			}
			telTokenHolder = tokenHolder
			telShutdown, err = telemetry.Setup(context.Background(), telemetry.Options{
				ServiceName:         serviceName,
				ServiceVersion:      settings.EffectiveServiceVersion(opts.VersionExtra),
				EngineVersion:       settings.EngineVersion(),
				ExporterEndpoint:    otelEndpoint,
				DisableExporter:     isOfflineCmd,
				Protocol:            cfg.Telemetry.Protocol,
				ExporterInsecure:    resolvedOtelInsecure,
				ExporterInsecureSet: otelInsecureSet,
				Enabled:             cfg.Telemetry.Enabled,
				EnvPrefix:           envPrefix,
				Headers:             cfg.Telemetry.Headers,
				CAFile:              cfg.Telemetry.CAFile,
				CACert:              cfg.Telemetry.CACert,
				TokenHolder:         tokenHolder,
				SamplerType:         cfg.Telemetry.SamplerType,
				SamplerArg:          cfg.Telemetry.SamplerArg,
				Debug:               logger.IsDebugLevel(resolvedLogLevel),
				ErrorWriter:         ioStreams.ErrOut,
			})
			if err != nil {
				_, _ = ioStreams.ErrOut.Write([]byte("Warning: failed to initialize telemetry: " + err.Error() + "\n"))
			}

			// Initialise OTel metric instruments (must run after telemetry.Setup).
			if initErr := metrics.InitMetrics(context.Background()); initErr != nil {
				_, _ = ioStreams.ErrOut.Write([]byte("Warning: failed to initialize metrics: " + initErr.Error() + "\n"))
			}

			// Parse the resolved log level string to a slog level
			logLevel, parseErr := logger.ParseLogLevel(resolvedLogLevel)
			if parseErr != nil {
				_, _ = ioStreams.ErrOut.Write([]byte("Warning: " + parseErr.Error() + ", defaulting to 'none'\n"))
				logLevel = logger.LogLevelNone
			}

			// Map format string to logger.LogFormat
			var logFmt logger.LogFormat
			switch resolvedFormat {
			case config.LoggingFormatJSON:
				logFmt = logger.FormatJSON
			case config.LoggingFormatText, config.LoggingFormatConsole:
				logFmt = logger.FormatConsole
			default:
				logFmt = logger.FormatConsole
			}

			// Build logger options
			logOpts := logger.Options{
				Level:      logLevel,
				Timestamps: cfg.Logging.Timestamps,
				Format:     logFmt,
				FilePath:   resolvedLogFile,
				AlsoStderr: resolvedLogFile != "" && debugFlag,
			}

			lgr := logger.NewWithOptions(logOpts)

			ctx := execCmd.Context()
			if ctx == nil {
				ctx = context.Background()
			}
			rawAuthProfile := rawAuthProfileOverride(execCmd, authProfileFlag, envPrefix)

			// Create centralized writer and input, then attach to context.
			// Uses the same ioStreams instance passed to subcommand constructors.
			// When the active subcommand emits a structured or machine-consumed
			// document on stdout, route human status lines to stderr so stdout stays pure.
			runWriterOpts := buildRunWriterOpts(writerOpts, opts, execCmd, cfg, authProfileFlag, envPrefix)
			w := writer.New(ioStreams, cliParams, runWriterOpts...)
			in := input.New(ioStreams, cliParams).WithContext(ctx)
			if outFmt := nonInteractiveStdoutFormat(execCmd); outFmt != "" {
				in = in.WithOutputFormat(outFmt)
				if parsedFmt, ok := skvx.ParseOutputFormat(outFmt); ok {
					ctx = skvx.WithPromptOutputFormat(ctx, parsedFmt)
				}
			}
			ctx = paths.WithAppName(ctx, binaryName)
			ctx = settings.IntoContext(ctx, cliParams)
			ctx = logger.WithLogger(ctx, lgr)
			ctx = writer.WithWriter(ctx, w)
			ctx = input.WithInput(ctx, in)
			ctx = config.WithConfig(ctx, cfg)
			if isNetworkServerCommand(execCmd, cCmd) {
				ctx = httpc.WithoutCLIProxyDefaults(ctx)
			} else {
				ctx = httpc.WithCLIProxyDefaults(ctx)
			}
			if configLoadErr != nil {
				ctx = config.WithLoadError(ctx, configLoadErr)
			}
			ctx = catalogindex.WithIndex(ctx, catalogindex.FromConfig(cfg))
			ctx = config.WithManagerOptions(ctx, configOpts)
			ctx = config.WithEnsureDefaultsOptions(ctx, config.EnsureDefaultsOptions{
				DisableOfficialCatalog:      cfg.Settings.DisableOfficialCatalog,
				DisableEmbeddedAuthDefaults: cfg.Settings.DisableEmbeddedAuthDefaults,
			})
			if len(opts.ConfigDefaults) > 0 {
				ctx = config.WithBaseDefaults(ctx, opts.ConfigDefaults)
			}

			// Validate CLI provider policy flags immediately so explicit flag typos
			// exit with an actionable error instead of running with fallback defaults.
			if allowProvidersChanged || denyProvidersChanged {
				cliPolicy := config.ProvidersPolicyConfig{}
				if allowProvidersChanged {
					cliPolicy.Allowed = slices.Clone(allowProvidersFlag)
				}
				if denyProvidersChanged {
					cliPolicy.Denied = slices.Clone(denyProvidersFlag)
				}
				for i := range cliPolicy.Allowed {
					if trimmed := strings.TrimSpace(cliPolicy.Allowed[i]); trimmed != "" {
						cliPolicy.Allowed[i] = trimmed
					}
				}
				for i := range cliPolicy.Denied {
					if trimmed := strings.TrimSpace(cliPolicy.Denied[i]); trimmed != "" {
						cliPolicy.Denied[i] = trimmed
					}
				}
				if cliErr := cliPolicy.Validate(); cliErr != nil {
					cleanup()
					w.ErrorWithExit(fmt.Sprintf("invalid provider policy flag: %v", cliErr))
					return
				}
			}

			// Validate auth profile names in config
			if profileErr := auth.ValidateAuthProfiles(cfg); profileErr != nil {
				w.Warningf("config: %v", profileErr)
			}

			// Inject the validated --cwd directory into context so downstream
			// commands see the logical working directory.
			if absCwd != "" {
				ctx = provider.WithWorkingDirectory(ctx, absCwd)
			}

			// ── Initialize CEL subsystem from config ──
			celValues := cfg.CEL.ToCELValues()
			celexp.InitFromAppConfig(ctx, celexp.CELConfigInput{
				CacheSize:          celValues.CacheSize,
				CostLimit:          celValues.CostLimit,
				UseASTBasedCaching: celValues.UseASTBasedCaching,
				EnableMetrics:      celValues.EnableMetrics,
			})

			// ── Initialize Go template cache from config ──
			gtValues := cfg.GoTemplate.ToGoTemplateValues()
			gotmpl.InitFromAppConfig(ctx, gotmpl.GoTemplateConfigInput{
				CacheSize:         gtValues.CacheSize,
				EnableMetrics:     gtValues.EnableMetrics,
				AllowEnvFunctions: gtValues.AllowEnvFunctions,
			})

			// ── Register embedder-supplied Go template functions ──
			// Registered additively (built-ins win on collision). A collision is
			// an embedder build bug, so fail loudly rather than silently dropping
			// the function. Runs after RegisterDefaults has set the extension
			// factory so built-in collisions are detectable. Guarded so a command
			// executed more than once does not re-register (and self-collide with)
			// the process-global functions.
			if len(opts.GoTemplateFuncs) > 0 && !opts.goTemplateFuncsRegistered {
				if funcErr := gotmpl.RegisterFuncs(opts.GoTemplateFuncs); funcErr != nil {
					w.ErrorWithExitf("register Go template functions: %v", funcErr)
					return
				}
				opts.goTemplateFuncsRegistered = true
			}

			// Initialize shared secrets store with config-aware settings (or use the
			// embedder-provided SecretStore when supplied on RootOptions).
			// Auth handlers that receive this store will not create their own.
			var sharedSecretStore secrets.Store
			var secretErr error
			switch {
			case opts.SecretStore != nil:
				sharedSecretStore = opts.SecretStore
			case isMCPServe:
				sharedSecretStore = secrets.NewLazy(
					secrets.WithBinaryName(binaryName),
					secrets.WithRequireSecureKeyring(secrets.EffectiveRequireSecureKeyring(binaryName, cfg.Settings.RequireSecureKeyring)),
					secrets.WithLogger(*lgr),
					secrets.WithOrphanCleanup(!isReadOnlyDiag),
					secrets.WithReadOnly(isReadOnlyDiag),
					secrets.WithAutoScoped(true),
				)
			case !isSecretsList:
				var defaultStore secrets.Store
				defaultStore, secretErr = secrets.New(
					secrets.WithBinaryName(binaryName),
					secrets.WithRequireSecureKeyring(secrets.EffectiveRequireSecureKeyring(binaryName, cfg.Settings.RequireSecureKeyring)),
					secrets.WithLogger(*lgr),
					secrets.WithOrphanCleanup(!isReadOnlyDiag),
					secrets.WithReadOnly(isReadOnlyDiag),
					secrets.WithAutoScoped(true),
				)
				if secretErr == nil {
					sharedSecretStore = defaultStore
				}
				if secretErr != nil {
					lgr.V(1).Info("shared secrets store unavailable; auth handlers will create their own", "error", secretErr)
				}
			}
			if sharedSecretStore != nil {
				ctx = secrets.WithStore(ctx, sharedSecretStore)
			}
			ctx = credentials.WithResolver(ctx, credentials.NewResolver())
			ctx = redact.WithTracker(ctx, redact.NewTracker())

			// Initialize auth registry
			authRegistry := auth.NewRegistry()

			// Register embedder-provided builtin auth handlers first
			for _, h := range opts.BuiltinAuthHandlers {
				if regErr := authRegistry.Register(h); regErr != nil {
					lgr.V(1).Info("failed to register builtin auth handler", "name", h.Name(), "error", regErr)
				}
			}

			// ── Wire official auth handler registry for auto-resolution ──
			// Same pattern as official providers. When the embedder provides a
			// custom registry, use it. Otherwise, use the default registry
			// unless disabled in config.
			// NOTE: Resolved before custom OAuth2 handlers so their names can be
			// reserved (a customOAuth2 must not shadow an official first-party
			// handler), and before RegisterAuthHandlerPlugins so that
			// configureAndRegisterAuthHandlers can read per-handler
			// TrustedVerificationDomains.
			var officialAuthReg *authofficial.Registry
			if !cfg.Settings.DisableOfficialAuthHandlers {
				officialAuthReg = opts.OfficialAuthHandlers
				if officialAuthReg == nil {
					officialAuthReg = authofficial.NewRegistry()
				}
				source := "default"
				if opts.OfficialAuthHandlers != nil {
					source = "embedder"
				}
				lgr.V(1).Info("official auth handler registry enabled", "count", officialAuthReg.Len(), "source", source)
				ctx = authofficial.WithRegistry(ctx, officialAuthReg)
			} else {
				lgr.V(1).Info("official auth handler registry disabled via config")
			}

			// Register custom OAuth2 handlers from config
			for _, customCfg := range cfg.Auth.CustomOAuth2 {
				if validateErr := customoauth2.ValidateConfigFor(customCfg, binaryName); validateErr != nil {
					lgr.V(1).Info("warning: skipping invalid custom OAuth2 handler", "name", customCfg.Name, "error", validateErr)
					continue
				}
				// Skip names already registered (an embedder builtin) or reserved
				// by an official first-party handler, so user config cannot shadow
				// a first-party handler name (github, gcp, entra, openshift, ...).
				// When official handlers are disabled, officialAuthReg is nil and
				// user configs are free to use those names.
				if authRegistry.Has(customCfg.Name) || (officialAuthReg != nil && officialAuthReg.Has(customCfg.Name)) {
					lgr.V(1).Info("warning: custom OAuth2 handler name conflicts with a reserved first-party handler, skipping", "name", customCfg.Name)
					continue
				}
				var customOpts []customoauth2.Option
				customOpts = append(customOpts,
					customoauth2.WithLogger(*lgr),
					customoauth2.WithBinaryName(binaryName),
					customoauth2.WithAuthPageRenderer(opts.AuthPageRenderer),
					customoauth2.WithCustomConfigSource(),
				)
				if secretErr == nil {
					customOpts = append(customOpts, customoauth2.WithSecretStore(sharedSecretStore))
				} else {
					customOpts = append(customOpts, customoauth2.WithSecretStoreError(secretErr))
				}
				customHandler, err := customoauth2.New(customCfg, customOpts...)
				if err != nil {
					lgr.V(1).Info("warning: failed to initialize custom OAuth2 handler", "name", customCfg.Name, "error", err)
				} else {
					if regErr := authRegistry.Register(customHandler); regErr != nil {
						lgr.V(1).Info("warning: failed to register custom OAuth2 handler", "name", customCfg.Name, "error", regErr)
					}
				}
			}

			// Render the browser OAuth callback page bundle lazily at most once per
			// Root() execution so commands that never configure an auth handler
			// plugin incur zero HTML template work.
			authPluginCfg := sync.OnceValue(func() *plugin.ProviderConfig {
				renderCtx := execCmd.Context()
				if renderCtx == nil {
					renderCtx = ctx
				}
				bundle := authpage.RenderBundle(renderCtx, opts.AuthPageRenderer, binaryName)
				return &plugin.ProviderConfig{
					Quiet:      cliParams.IsQuiet,
					NoColor:    cliParams.NoColor,
					BinaryName: binaryName,
					AuthCallbackPages: &plugin.AuthCallbackPages{
						SuccessHTML: bundle.SuccessHTML,
						FailureHTML: bundle.FailureHTML,
					},
				}
			})

			authHostDeps := plugin.HostDepsFromAuthRegistry(authRegistry)
			if authHostDeps != nil && secretErr == nil {
				authHostDeps.SecretStore = sharedSecretStore
			}
			if authHostDeps != nil {
				authHostDeps.HostConfig = cfg
				authHostDeps.ProfileResolverFunc = func(handlerName string) string {
					return auth.ResolveActiveProfile(execCmd.Context(), handlerName)
				}
			}
			baseAuthClientOpts := buildBaseAuthClientOpts(authHostDeps, resolvedLogLevel)

			// Register auth handler plugins if directories are configured
			if len(opts.AuthPluginDirs) > 0 {
				lgr.V(1).Info("loading auth handler plugins", "dirs", opts.AuthPluginDirs)
				authClients, authPluginErr := plugin.RegisterScopedAuthHandlerPlugins(ctx, authRegistry, opts.AuthPluginDirs, authPluginCfg, baseAuthClientOpts...)
				if authPluginErr != nil {
					w.Warningf("failed to load some auth handler plugins: %v", authPluginErr)
				}
				authPluginClients = authClients
			}

			ctx = auth.WithRegistry(ctx, authRegistry)

			// Attach a cluster resolver so cluster-aware commands can resolve
			// names to connection details. An embedder-provided resolver wins;
			// otherwise a config-driven resolver is built from the kube.clusters
			// config section when it declares any aliases or an inventory.
			switch {
			case opts.ClusterResolver != nil:
				ctx = kube.WithResolver(ctx, opts.ClusterResolver)
			default:
				if cr := clusterconfig.New(cfg.Kube.Clusters); cr.Enabled() {
					ctx = kube.WithResolver(ctx, cr)
				}
			}

			// ── Resolve global auth profile ──
			// Precedence: --auth-profile flag > env var > (per-handler config is resolved later)
			if rawAuthProfile != "" {
				normalized := auth.NormalizeProfileName(rawAuthProfile)
				if normalized != "" {
					if profileErr := auth.ValidateProfileName(normalized); profileErr != nil {
						w.ErrorWithExitf("invalid --auth-profile value: %v", profileErr)
						return
					}
				}
				// Store the raw value so ResolveActiveProfile can detect explicit
				// built-in/default overrides and skip config fallback.
				ctx = auth.WithGlobalProfile(ctx, rawAuthProfile)
			}

			// Wire plugin signature policy unconditionally so all downstream
			// plugin operations (auth handlers, providers, solution prepare)
			// respect the embedder's policy regardless of feature flags.
			if opts.PluginSignaturePolicy != nil {
				ctx = plugin.WithSignaturePolicy(ctx, opts.PluginSignaturePolicy)
			}

			// ── Wire lazy auth handler fallback resolver ──
			// Instead of eagerly fetching all auth handlers at startup, we
			// configure a fallback resolver that fires only when a handler is
			// actually requested via authRegistry.Get(name). This avoids network
			// I/O for commands that never use auth handlers (e.g., local catalog
			// tag, version, help). The resolver handles both official handlers and
			// third-party handlers resolved by name against configured catalogs;
			// per-name policy is enforced by handlerdep.Resolve.
			if !isDoctorCmd && (!cfg.Settings.DisableOfficialAuthHandlers || !cfg.Settings.DisableThirdPartyAuthHandlers) {
				var cooldownDuration time.Duration
				if cfg.Plugins.FetchCooldown != "" {
					if d, parseErr := time.ParseDuration(cfg.Plugins.FetchCooldown); parseErr == nil {
						cooldownDuration = d
					} else {
						lgr.V(1).Info("invalid plugins.fetchCooldown duration, using default", "value", cfg.Plugins.FetchCooldown, "error", parseErr)
					}
				}
				cooldown := plugin.NewFetchCooldown(settings.PluginCacheDirFor(binaryName), cooldownDuration)

				authRegistry.SetFallbackResolver(func(resolverCtx context.Context, name string) (auth.Handler, error) {
					scopedOpts := scopedAuthClientOpts(baseAuthClientOpts, name)
					// Use execCmd.Context() to capture the fully-wired context at
					// call time, not the stale ctx from closure capture time.
					// Values like the official provider registry are added to
					// ctx *after* this closure is defined.
					liveCtx := execCmd.Context()
					if auth.RegistryFromContext(liveCtx) == nil {
						liveCtx = ctx
					}
					effectiveCfg := authHostDeps.EffectiveHostConfig()
					if resolverCtx != nil {
						if reqCfg := config.FromContext(resolverCtx); reqCfg != nil {
							effectiveCfg = reqCfg
						}
					}
					if effectiveCfg != nil && effectiveCfg != config.FromContext(liveCtx) {
						liveCtx = config.WithConfig(liveCtx, effectiveCfg)
						liveCtx = catalogindex.WithIndex(liveCtx, catalogindex.FromConfig(effectiveCfg))
					}

					// Resolve the name to a plugin dependency: config pin > official
					// allowlist > bare catalog name. handlerdep enforces the
					// official/third-party disable switches per name.
					dep, source, resolveErr := handlerdep.Resolve(liveCtx, name)
					if resolveErr != nil {
						return nil, resolveErr
					}

					fetcher, fetcherErr := solprepare.BuildPluginFetcherWithConfig(liveCtx, solprepare.PluginFetcherOverrides{
						ReadOnly: isReadOnlyDiag,
					})
					if fetcherErr != nil {
						if cooldown.OnCooldown(name) {
							return nil, fmt.Errorf("auth handler %q fetch on cooldown", name)
						}
						if !isReadOnlyDiag {
							_ = cooldown.RecordFailure(name)
						}
						return nil, fmt.Errorf("building plugin fetcher: %w", fetcherErr)
					}

					// Check the local plugin cache before consulting the fetch
					// cooldown so an out-of-band login or plugin install
					// satisfies lookups immediately without network I/O.
					results, fetchErr := plugin.ResolveAuthHandlerCachedOrFetch(
						resolverCtx,
						name,
						dep,
						cooldown,
						func(_ context.Context, d solution.PluginDependency) (plugin.FetchResult, bool, error) {
							return fetcher.ResolveCached(liveCtx, d)
						},
						func(fCtx context.Context, d solution.PluginDependency) ([]plugin.FetchResult, error) {
							lgr.V(0).Info("lazy-resolving auth handler", "handler", name, "source", source.String())
							return fetcher.FetchPlugins(fCtx, []solution.PluginDependency{d}, nil)
						},
					)
					if fetchErr != nil {
						return nil, fetchErr
					}
					defer func() {
						for i := range results {
							if results[i].Release != nil {
								results[i].Release()
							}
						}
					}()

					// Register only the requested handler: the client is scoped to
					// its namespace, so extra handlers the binary advertises would
					// be denied their own secrets.
					clients, regErr := plugin.RegisterFetchedAuthHandlerPluginsNamed(liveCtx, authRegistry, results, authPluginCfg(), name, scopedOpts...)
					if regErr != nil {
						if !isReadOnlyDiag {
							_ = cooldown.RecordFailure(name)
						}
						return nil, fmt.Errorf("registering auth handler plugin %q: %w", name, regErr)
					}

					// Track the plugin clients for cleanup in PersistentPostRun.
					authClientsMu.Lock()
					authPluginClients = append(authPluginClients, clients...)
					authClientsMu.Unlock()

					// The handler was registered by RegisterFetchedAuthHandlerPlugins,
					// look it up from the registry (bypassing fallback).
					handler, exists := authRegistry.GetRegistered(name)
					if !exists {
						return nil, fmt.Errorf("auth handler %q not found after registration", name)
					}
					return handler, nil
				})
			}

			// ── Register lazy wrappers for cached auth handler plugins ──
			// Discover official, config-pinned, and third-party auth handlers
			// present in the local plugin cache at startup and on demand before
			// registry read lookups so binaries installed mid-session become
			// visible without spawning subprocesses or performing network I/O.
			discoverCachedAuth := handlerinfo.NewCachedDiscoveryFunc(handlerinfo.CachedDiscoveryConfig{
				Registry: authRegistry,
				BaseContext: func() context.Context {
					liveCtx := execCmd.Context()
					if auth.RegistryFromContext(liveCtx) == nil {
						return ctx
					}
					return liveCtx
				},
				EffectiveConfig: authHostDeps.EffectiveHostConfig,
				BinaryName:      binaryName,
				PluginCfgFn:     authPluginCfg,
				BaseClientOpts:  baseAuthClientOpts,
				ReadOnly:        isReadOnlyDiag,
				OnRegister: func(lazy *plugin.LazyAuthHandlerWrapper) {
					authClientsMu.Lock()
					authLazyHandlers = append(authLazyHandlers, lazy)
					authClientsMu.Unlock()
				},
			})
			_ = discoverCachedAuth(ctx)
			authRegistry.SetDiscoveryFunc(discoverCachedAuth)

			// Bind non-interactive bearer token lookup for telemetry exports now
			// that built-in, custom OAuth2, and locally-cached plugin auth handlers
			// are registered.
			if tokenHolder != nil && cfg.Telemetry.AuthProvider != "" {
				tokenHolder.Set(telemetry.NewAuthRegistryTokenSupplier(
					ctx,
					authRegistry,
					cfg.Telemetry.AuthProvider,
					cfg.Telemetry.AuthScope,
				))
			}

			// ── Wire official provider registry for auto-resolution ──
			// When the embedder provides a custom registry, use it.
			// Otherwise, use the default registry unless disabled in config.
			if !cfg.Settings.DisableOfficialProviders {
				officialReg := opts.OfficialProviders
				if officialReg == nil {
					officialReg = official.NewRegistry()
				}
				source := "default"
				if opts.OfficialProviders != nil {
					source = "embedder"
				}
				lgr.V(1).Info("official provider registry enabled", "count", officialReg.Len(), "source", source)
				ctx = official.WithRegistry(ctx, officialReg)
			} else {
				lgr.V(1).Info("official provider registry disabled via config")
			}

			if opts.MCPSkillSupplement != "" {
				ctx = initconfig.WithSkillSupplement(ctx, opts.MCPSkillSupplement)
			}

			cCmd.SetContext(ctx)
			if execCmd != cCmd {
				execCmd.SetContext(ctx)
			}

			// Only validate args for the root command itself, not subcommands
			if execCmd == cCmd {
				err := output.ValidateCommands(args)
				if err != nil {
					cleanup()
					w.WriteErrorWithExit(err)
					return
				}
			}

			// Unhide pprof flags if profiling is enabled in config
			if cfg.Logging.EnableProfiling {
				if f := cCmd.PersistentFlags().Lookup("pprof"); f != nil {
					f.Hidden = false
				}
				if f := cCmd.PersistentFlags().Lookup("pprof-output-dir"); f != nil {
					f.Hidden = false
				}
			}

			// Call embedder's pre-run hook after all standard setup is complete.
			if opts.PreRunHook != nil {
				if hookErr := opts.PreRunHook(execCmd, args); hookErr != nil {
					cleanup()
					w.WriteErrorWithExit(hookErr)
					return
				}
			}

			if execCmd.Flags().Changed("pprof") {
				profileType, _ := execCmd.Flags().GetString("pprof")
				profilePath, _ := execCmd.Flags().GetString("pprof-output-dir")
				p, err := profiler.GetProfiler(profileType, profilePath, lgr)
				if err != nil {
					cleanup()
					w.ErrorWithExitf("Error starting profiler: %v", err)
					return
				}

				go func() {
					e := p.Start(lgr)
					if e != nil {
						lgr.V(1).Info("Error starting profiler", "error", e)
						w.Errorf("Error starting profiler: %v", e)
						return
					}
				}()
			}
		},
		PersistentPostRun: func(_ *cobra.Command, _ []string) {
			// Happy path: cleanup runs here when RunE succeeds.
			// Error path: caller must defer the returned cleanup func
			// because cobra skips PersistentPostRun when RunE fails.
			cleanup()
		},
		Annotations: buildRootAnnotations(opts),
	}

	cCmd.SetUsageTemplate(rootUsageTemplate)

	cCmd.PersistentFlags().StringVar(&cliParams.MinLogLevel, "log-level", "none", "Set the log level (none, error, warn, info, debug, trace, or a numeric V-level)")
	cCmd.PersistentFlags().BoolVarP(&debugFlag, "debug", "D", false, "Enable debug logging (shorthand for --log-level debug)")
	cCmd.PersistentFlags().StringVar(&logFormat, "log-format", "console", "Set the log output format (console, json)")
	cCmd.PersistentFlags().StringVar(&logFile, "log-file", "", "Write logs to a file instead of stderr")
	cCmd.PersistentFlags().BoolVarP(&cliParams.IsQuiet, "quiet", "q", false, "Do not print additional information")
	cCmd.PersistentFlags().BoolVar(&cliParams.Verbose, "verbose", false, "Enable verbose output across all commands")
	cCmd.PersistentFlags().BoolVar(&cliParams.NoColor, "no-color", false, "Disable color output")
	cCmd.PersistentFlags().BoolVar(&cliParams.NoInput, "no-input", opts.NoInput, "Disable interactive prompts and forms")
	cCmd.PersistentFlags().StringVarP(&cwdFlag, "cwd", "C", "", "Change the working directory before executing the command (similar to git -C)")
	// Use configPathVal (seeded from opts.ConfigPath) as the flag value so an
	// embedder-provided ConfigPath is honored while keeping raw parsed input
	// separate from the --cwd-resolved path across repeated Execute calls.
	cCmd.PersistentFlags().Var(&configPathVal, "config", fmt.Sprintf("Path to config file (default: $XDG_CONFIG_HOME/%s/config.yaml or ~/.config/%s/config.yaml)", binaryName, binaryName))
	cCmd.PersistentFlags().String("pprof", "", "Enable profiling (options: memory, cpu)")
	cCmd.PersistentFlags().String("pprof-output-dir", "./", "directory path to save the profiler.prof file (default: current working directory)")
	cCmd.PersistentFlags().String("otel-endpoint", "", "OpenTelemetry OTLP exporter endpoint (e.g. localhost:4317). Overrides OTEL_EXPORTER_OTLP_ENDPOINT")
	cCmd.PersistentFlags().BoolVar(&otelInsecure, "otel-insecure", false, "Disable TLS for OTLP connection (development only)")
	cCmd.PersistentFlags().StringVar(&authProfileFlag, "auth-profile", "", "Override the auth profile for all auth operations (e.g. work, personal)")
	cCmd.PersistentFlags().StringSliceVar(&allowProvidersFlag, "allow-providers", nil, "Restrict execution to the listed built-in or plugin providers (comma-separated or repeatable; supports bare names and catalog/name patterns)")
	cCmd.PersistentFlags().StringSliceVar(&denyProvidersFlag, "deny-providers", nil, "Block the listed built-in or plugin providers from executing (comma-separated or repeatable; always takes precedence over --allow-providers)")

	if err := cCmd.PersistentFlags().MarkHidden("pprof"); err != nil {
		return nil, func() {}
	}
	if err := cCmd.PersistentFlags().MarkHidden("pprof-output-dir"); err != nil {
		return nil, func() {}
	}

	disabledSet := make(map[string]bool, len(opts.DisabledCommands))
	for _, name := range opts.DisabledCommands {
		if name != "" {
			disabledSet[name] = true
		}
	}

	type groupedSubcommand struct {
		group string
		cmd   *cobra.Command
	}
	var subcommands []groupedSubcommand
	usedGroups := make(map[string]bool, 6)
	addSubcommand := func(group string, sub *cobra.Command) {
		if sub == nil || disabledSet[sub.Name()] {
			return
		}
		if group != "" {
			usedGroups[group] = true
		}
		subcommands = append(subcommands, groupedSubcommand{group: group, cmd: sub})
	}

	// Core Commands — primary workflows
	addSubcommand(groupCore, newcmd.CommandNew(cliParams, ioStreams, binaryName))
	addSubcommand(groupCore, run.CommandRun(cliParams, ioStreams, binaryName))
	addSubcommand(groupCore, render.CommandRender(cliParams, ioStreams, binaryName))
	addSubcommand(groupCore, testcmd.CommandTest(cliParams, ioStreams, binaryName))
	addSubcommand(groupCore, validatecmd.CommandValidate(cliParams, ioStreams, binaryName))
	if !disabledSet["validate"] && !disabledSet["lint"] {
		addSubcommand("", lint.CommandLint(cliParams, ioStreams, binaryName))
	}
	addSubcommand(groupCore, refactorcmd.CommandRefactor(cliParams, ioStreams, binaryName))

	// Inspection Commands — explore and understand solutions
	addSubcommand(groupInspect, get.CommandGet(cliParams, ioStreams, binaryName))
	addSubcommand(groupInspect, getcommands.CommandExplore(cliParams, ioStreams, binaryName))
	addSubcommand(groupInspect, explain.CommandExplain(cliParams, ioStreams, binaryName))
	addSubcommand(groupInspect, eval.CommandEval(cliParams, ioStreams, binaryName))
	addSubcommand(groupInspect, diffcmd.CommandDiff(cliParams, ioStreams, binaryName))

	// Packaging & Distribution Commands — build, store, and distribute artifacts
	addSubcommand(groupArtifact, packagecmd.CommandPackage(cliParams, ioStreams, binaryName))
	addSubcommand(groupArtifact, extractcmd.CommandExtract(cliParams, ioStreams, binaryName))
	if !disabledSet["lock"] && !disabledSet["vendor"] {
		addSubcommand(groupArtifact, vendorcmd.CommandLock(cliParams, ioStreams, binaryName))
		addSubcommand("", vendorcmd.CommandVendor(cliParams, ioStreams, binaryName))
	}
	addSubcommand(groupArtifact, catalogcmd.CommandCatalog(cliParams, ioStreams, binaryName))

	// Configuration & Security Commands
	addSubcommand(groupConfig, configcmd.CommandConfig(cliParams, ioStreams, binaryName))
	addSubcommand(groupConfig, secretscmd.CommandSecrets(cliParams, ioStreams, binaryName))
	addSubcommand(groupConfig, statecmd.CommandState(cliParams, ioStreams, binaryName))
	addSubcommand(groupConfig, authcmd.CommandAuth(cliParams, ioStreams, binaryName))
	addSubcommand(groupConfig, kubecmd.CommandKube(cliParams, ioStreams, binaryName))
	addSubcommand(groupConfig, cachecmd.CommandCache(cliParams, ioStreams, binaryName))
	// credential-helper and git-credential must remain direct children of Root()
	// so docker-credential-<bin> and git-credential-<bin> argv[0] rewriting and
	// ~/.gitconfig credential.helper entries resolve at the top level.
	addSubcommand(groupConfig, credhelpercmd.CommandCredentialHelper(cliParams, ioStreams, binaryName))
	addSubcommand(groupConfig, gitcredcmd.CommandGitCredential(cliParams, ioStreams, binaryName))

	// Plugin Commands
	addSubcommand(groupPlugin, pluginscmd.CommandPlugins(cliParams, ioStreams, binaryName))
	addSubcommand(groupPlugin, mcpcmd.CommandMCP(cliParams, ioStreams, binaryName))

	// Server Commands
	addSubcommand(groupServer, servecmd.CommandServe(cliParams, ioStreams, binaryName))
	addSubcommand(groupServer, lspcmd.CommandLsp(cliParams, ioStreams, binaryName))

	// Other Commands (no group — shown under "Additional Commands:")
	effectiveUpdateCfg, updateEnabled := update.ResolveEffectiveConfig(binaryName, opts.VersionExtra, opts.UpdateConfig)
	var versionOpts []version.Option
	if updateEnabled {
		versionOpts = append(versionOpts,
			version.WithComparedVersion(effectiveUpdateCfg.CurrentVersion),
			version.WithLatestVersionFunc(func(vCtx context.Context) (string, error) {
				return update.LatestVersionNonInteractive(vCtx, effectiveUpdateCfg, update.WithGitHubIOStreams(ioStreams, cliParams))
			}),
		)
	} else {
		versionOpts = append(versionOpts,
			version.WithDefaultOffline(true),
			version.WithLatestVersionFunc(func(context.Context) (string, error) {
				return "skipped", nil
			}),
		)
	}
	addSubcommand("", version.CommandVersion(cliParams, ioStreams, binaryName, opts.VersionExtra, versionOpts...))
	if updateEnabled {
		addSubcommand("", updatecmd.CommandUpdate(cliParams, ioStreams, binaryName, effectiveUpdateCfg))
	}
	var doctorOpts []doctorcmd.Option
	if len(opts.DoctorChecks) > 0 {
		doctorOpts = append(doctorOpts, doctorcmd.WithCustomChecks(opts.DoctorChecks...))
	}
	if updateEnabled {
		doctorOpts = append(doctorOpts, doctorcmd.WithUpdateConfig(effectiveUpdateCfg))
	}
	addSubcommand("", doctorcmd.CommandDoctor(cliParams, ioStreams, binaryName, doctorOpts...))
	addSubcommand("", options.CommandOptions(cliParams, ioStreams, binaryName))

	// Command groups — only register groups that have at least one non-disabled
	// command so help output never renders empty group headers.
	allGroups := []*cobra.Group{
		{ID: groupCore, Title: "Core Commands:"},
		{ID: groupInspect, Title: "Inspection Commands:"},
		{ID: groupArtifact, Title: "Packaging & Distribution Commands:"},
		{ID: groupConfig, Title: "Configuration & Security Commands:"},
		{ID: groupPlugin, Title: "Plugin Commands:"},
		{ID: groupServer, Title: "Server Commands:"},
	}
	for _, g := range allGroups {
		if usedGroups[g.ID] {
			cCmd.AddGroup(g)
		}
	}
	for _, entry := range subcommands {
		if entry.group != "" {
			cCmd.AddCommand(withGroup(entry.group, entry.cmd))
		} else {
			cCmd.AddCommand(entry.cmd)
		}
	}

	if binaryName != settings.CliBinaryName {
		normalizeSubcommandHelpBinaryName(cCmd, binaryName)
	}

	// cleanup flushes pending telemetry within telShutdownTimeout first (while
	// plugin-backed auth handlers remain alive to serve non-interactive tokens)
	// and then terminates auth handler plugin processes.
	var cleanupOnce sync.Once
	cleanup = func() {
		cleanupOnce.Do(func() {
			if telShutdown != nil {
				shutCtx, cancel := context.WithTimeout(context.Background(), telShutdownTimeout)
				defer cancel()
				_ = telShutdown(shutCtx)
			}
			if telTokenHolder != nil {
				telTokenHolder.Set(nil)
			}

			authClientsMu.Lock()
			clients := slices.Clone(authPluginClients)
			lazyHandlers := slices.Clone(authLazyHandlers)
			authClientsMu.Unlock()

			plugin.KillAllAuthHandlers(clients)
			for _, lazy := range lazyHandlers {
				if c := lazy.Client(); c != nil {
					c.Kill()
				}
			}
		})
	}

	// When the binary is invoked under a docker-credential-<name> or
	// git-credential-<name> alias (the symlinks/shims created by
	// `credential-helper install` and `git-credential install`), rewrite os.Args
	// so the protocol verb routes into the top-level `credential-helper` or
	// `git-credential` command tree. Both commands must remain direct children
	// of Root() (never nested under another group) so rewritten[1:] and
	// ~/.gitconfig `credential.helper = <bin> git-credential` entries resolve
	// directly on Root() for scafctl and any embedder CLI. SetArgs expects args
	// without the program name, so pass rewritten[1:].
	if opts.Use == "" || opts.Use == binaryName {
		if rewritten, isAlias := credentialhelper.RewriteAliasArgs(os.Args); isAlias {
			cCmd.SetArgs(rewritten[1:])
		} else if rewrittenGit, isGitAlias := gitcredential.RewriteAliasArgs(os.Args); isGitAlias {
			cCmd.SetArgs(rewrittenGit[1:])
		}
	}

	return cCmd, cleanup
}

// withGroup sets the GroupID on a command and returns it for chaining.
func withGroup(group string, cmd *cobra.Command) *cobra.Command {
	cmd.GroupID = group
	return cmd
}

// normalizeSubcommandHelpBinaryName rewrites any remaining default CLI binary
// references in child command help strings (Short, Long, Example) when an
// embedder supplies a custom BinaryName. The root command itself is untouched
// so caller-supplied RootOptions.Short/Long values are preserved verbatim.
func normalizeSubcommandHelpBinaryName(root *cobra.Command, binaryName string) {
	if root == nil || binaryName == "" || binaryName == settings.CliBinaryName {
		return
	}
	var walk func(cmd *cobra.Command)
	walk = func(cmd *cobra.Command) {
		for _, sub := range cmd.Commands() {
			sub.Short = cmdutil.ReplaceBinaryName(sub.Short, binaryName)
			sub.Long = cmdutil.ReplaceBinaryName(sub.Long, binaryName)
			sub.Example = cmdutil.ReplaceBinaryName(sub.Example, binaryName)
			walk(sub)
		}
	}
	walk(root)
}

// resolveCommandPrefix returns the subcommand path segments between the
// top-level Cobra root and scafctlRoot (empty when scafctlRoot is itself the
// top-level root command).
func resolveCommandPrefix(scafctlRoot *cobra.Command) []string {
	var prefix []string
	for cur := scafctlRoot; cur != nil && cur.HasParent(); cur = cur.Parent() {
		if name := cur.Name(); name != "" {
			prefix = append(prefix, name)
		}
	}
	slices.Reverse(prefix)
	return prefix
}

// buildRootAnnotations constructs the root command annotations that preserve
// embedder configuration defaults and signature policy for pre-execution paths
// (such as dynamic --help) that skip PersistentPreRun.
func buildRootAnnotations(opts *RootOptions) map[string]string {
	ann := map[string]string{
		"commandType":    "main",
		"configDefaults": string(opts.ConfigDefaults),
	}
	if opts != nil && opts.PluginSignaturePolicy != nil {
		raw, err := plugin.MarshalSignaturePolicy(opts.PluginSignaturePolicy)
		if err != nil {
			ann[plugin.SignaturePolicyAnnotationKey] = "{invalid"
		} else if raw != "" {
			ann[plugin.SignaturePolicyAnnotationKey] = raw
		}
	}
	return ann
}

// buildBaseAuthClientOpts constructs the shared client options applied to all
// CLI-managed auth handler plugin clients, enabling plugin debug logging when
// the resolved minimum log level includes debug output.
func buildBaseAuthClientOpts(authHostDeps *plugin.HostServiceDeps, minLogLevel string) []plugin.ClientOption {
	opts := []plugin.ClientOption{plugin.WithHostDeps(authHostDeps)}
	if logger.IsDebugLevel(minLogLevel) {
		opts = append(opts, plugin.WithDebugLogging())
	}
	return opts
}

// scopedAuthClientOpts appends WithSecretScope(name) to base so the auth
// handler plugin can only read, overwrite, or delete secrets in its own
// "scafctl.auth.<name>." namespace, not other handlers' (e.g. refresh tokens).
func scopedAuthClientOpts(base []plugin.ClientOption, name string) []plugin.ClientOption {
	return slices.Concat(base, []plugin.ClientOption{plugin.WithSecretScope(name)})
}

// isNetworkServerCommand reports whether execCmd starts a network-listening
// server (`serve`, or `mcp serve` with a non-stdio transport such as `sse` or
// `http`). Network servers keep fail-closed HTTP proxy defaults unless the
// operator explicitly opts in via config, whereas local CLI commands (including
// stdio `mcp serve`) honor ambient HTTP_PROXY/HTTPS_PROXY by default.
func isNetworkServerCommand(execCmd, rootCmd *cobra.Command) bool {
	if execCmd == nil {
		return false
	}
	if execCmd.Name() == "serve" && execCmd.Parent() == rootCmd {
		return true
	}
	if execCmd.Name() == "serve" && execCmd.Parent() != nil && execCmd.Parent().Name() == "mcp" && execCmd.Parent().Parent() == rootCmd {
		transport, err := execCmd.Flags().GetString("transport")
		if err != nil {
			// Fail closed if the transport flag cannot be read.
			return true
		}
		return !strings.EqualFold(strings.TrimSpace(transport), "stdio")
	}
	return false
}

// cachedAuthHandlerConfig builds the lazy wrapper config for a cached official
// auth handler, with client options scoped to that handler's namespace.
// pluginCfgFn is evaluated lazily only if the handler is actually started.
func cachedAuthHandlerConfig(name, binPath string, pluginCfgFn func() *plugin.ProviderConfig, base []plugin.ClientOption, officialReg *authofficial.Registry) plugin.LazyAuthHandlerConfig {
	return plugin.LazyAuthHandlerConfig{
		Name:             name,
		BinPath:          binPath,
		PluginCfgFn:      pluginCfgFn,
		ClientOpts:       scopedAuthClientOpts(base, name),
		OfficialRegistry: officialReg,
	}
}

// configPathValue tracks raw --config input separately from the --cwd-resolved
// path so repeated Execute calls never mistake an explicit absolute --config
// matching the prior resolved path for the earlier relative input.
type configPathValue struct {
	raw      string
	resolved string
}

func (v *configPathValue) String() string {
	return v.resolved
}

func (v *configPathValue) Set(val string) error {
	v.raw = val
	v.resolved = val
	return nil
}

func (v *configPathValue) Type() string {
	return "string"
}

func (v *configPathValue) resolve(absCwd string) string {
	v.resolved = resolveRelativeToCwd(absCwd, v.raw)
	return v.resolved
}

// resolveRelativeToCwd resolves a non-empty relative path against absCwd.
// Empty paths and paths that are already absolute or carry a drive/root prefix
// are returned unchanged.
func resolveRelativeToCwd(absCwd, p string) string {
	if absCwd == "" || p == "" {
		return p
	}
	if filepath.IsAbs(p) || scafpath.HasWindowsDrivePrefix(p) || strings.HasPrefix(p, "/") || strings.HasPrefix(p, "\\") {
		return p
	}
	return filepath.Join(absCwd, p)
}

func buildRunWriterOpts(baseOpts []writer.Option, opts *RootOptions, execCmd *cobra.Command, cfg *config.Config, authProfileFlag, envPrefix string) []writer.Option {
	runWriterOpts := slices.Clone(baseOpts)
	if opts.ErrorFormatter == nil {
		selectedCat := selectedCatalogFlag(execCmd)
		runWriterOpts = append(runWriterOpts, writer.WithErrorFormatter(func(err error, binaryPrefix string, debug bool) writer.FormattedError {
			hintProfile := effectiveCommandAuthProfile(execCmd.Context(), execCmd, authProfileFlag, envPrefix)
			return errfmt.NewFormatter(
				cfg,
				errfmt.WithSelectedCatalog(selectedCat),
				errfmt.WithAuthProfile(hintProfile),
			)(err, binaryPrefix, debug)
		}))
	}
	if shouldRouteHumanToStderr(execCmd) {
		runWriterOpts = append(runWriterOpts, writer.WithHumanToStderr())
	}
	return runWriterOpts
}
