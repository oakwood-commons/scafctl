// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package scafctl

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/profiler"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal/errfmt"
	"github.com/oakwood-commons/scafctl/pkg/terminal/output"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
)

// Execute builds and executes the scafctl CLI command tree with OS signal
// cancellation (SIGINT and SIGTERM), guaranteed plugin/telemetry/profiler
// cleanup, and standardized exit-code mapping.
//
// Embedders that delegate process execution to scafctl should call Execute
// instead of wiring Root(), RegisterDefaults(), signal.NotifyContext, cleanup,
// and exitcode.GetCode manually. Returns the process exit code (0 on success,
// 130 on interrupt, or a typed exitcode constant).
func Execute(ctx context.Context, opts *RootOptions) int {
	if ctx == nil {
		ctx = context.Background()
	}

	errOut := io.Writer(os.Stderr)
	if opts != nil && opts.IOStreams != nil && opts.IOStreams.ErrOut != nil {
		errOut = opts.IOStreams.ErrOut
	}

	sigCtx, cancelSig := context.WithCancel(ctx)
	defer cancelSig()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(sigCh)
	go func() {
		select {
		case <-sigCh:
			// Unregister immediately on the first signal so a second interrupt
			// restores the OS default handler while cooperative shutdown runs.
			signal.Stop(sigCh)
			cancelSig()
		case <-sigCtx.Done():
			signal.Stop(sigCh)
		}
	}()

	RegisterDefaults()

	cli, cleanup := Root(opts)
	if cleanup != nil {
		defer cleanup()
	}
	defer func() {
		if err := profiler.StopProfiler(); err != nil {
			fmt.Fprintf(errOut, "profiler stop error: %v\n", err)
		}
	}()

	if cli == nil {
		fmt.Fprintln(errOut, "Error: failed to initialize CLI: scafctl.Root() returned nil")
		return exitcode.GeneralError
	}

	execCmd, err := cli.ExecuteContextC(sigCtx)
	if execCmd == nil {
		execCmd = cli
	}
	sigErr := sigCtx.Err()
	signal.Stop(sigCh)
	cancelSig()
	if errors.Is(sigErr, context.Canceled) {
		return exitcode.Interrupted
	}
	if err == nil {
		return exitcode.Success
	}

	code := exitcode.GetCode(err)
	if code == exitcode.GeneralError {
		var exitErr *exitcode.ExitError
		if !errors.As(err, &exitErr) {
			// Unhandled Cobra or custom-subcommand errors bypass leaf handlers and
			// have not been printed yet; format them through the configured CLI
			// error presenter before writing to stderr.
			writeUnhandledCLIError(execCmd, opts, errOut, err)
		}
	}
	return code
}

func writeUnhandledCLIError(targetCmd *cobra.Command, opts *RootOptions, errOut io.Writer, err error) {
	var cmdCtx context.Context
	if targetCmd != nil {
		cmdCtx = targetCmd.Context()
	}

	bin := settings.CliBinaryName
	if opts != nil && opts.BinaryName != "" {
		bin = settings.SanitizeBinaryName(opts.BinaryName)
	}
	if w := writer.FromContext(cmdCtx); w != nil {
		if p := w.CliParams(); p != nil && p.BinaryName != "" {
			bin = settings.SanitizeBinaryName(p.BinaryName)
		}
	}

	formatter := errfmt.NewFormatter(
		config.FromContext(cmdCtx),
		errfmt.WithSelectedCatalog(selectedCatalogFlag(targetCmd)),
		errfmt.WithAuthProfile(unhandledAuthProfile(cmdCtx, targetCmd, bin)),
	)
	if opts != nil && opts.ErrorFormatter != nil {
		formatter = opts.ErrorFormatter
	}

	var (
		binaryPrefix string
		debug        bool
		quiet        bool
		noColor      bool
	)
	if w := writer.FromContext(cmdCtx); w != nil {
		quiet = w.IsQuiet()
		noColor = w.NoColor()
		if p := w.CliParams(); p != nil {
			binaryPrefix = settings.InvocationPrefix(p.BinaryName, p.CommandPrefix)
			debug = logger.IsDebugLevel(p.MinLogLevel)
		}
	} else {
		bin := settings.CliBinaryName
		if opts != nil && opts.BinaryName != "" {
			bin = settings.SanitizeBinaryName(opts.BinaryName)
		}
		binaryPrefix = settings.InvocationPrefix(bin, resolveCommandPrefix(targetCmd))
		debug = unhandledDebugEnabled(targetCmd, bin)
		quiet = unhandledBoolFlag(targetCmd, "quiet")
		noColor = settings.IsNoColorEnv() || unhandledBoolFlag(targetCmd, "no-color")
	}

	fe := formatter(err, binaryPrefix, debug)
	if fe.Message == "" {
		fe.Message = err.Error()
	}
	fmt.Fprintln(errOut, output.ErrorMessage(fe.Message, noColor))
	if quiet {
		return
	}
	for _, h := range fe.Hints {
		trimmed := strings.TrimSpace(h)
		if trimmed == "" {
			continue
		}
		if !strings.HasPrefix(trimmed, "Hint:") {
			trimmed = "Hint: " + trimmed
		}
		fmt.Fprintln(errOut, output.SublineMessage(trimmed, noColor))
	}
}

func unhandledBoolFlag(cli *cobra.Command, name string) bool {
	if cli == nil {
		return false
	}
	if f := cli.Flags().Lookup(name); f != nil && f.Value.String() == "true" {
		return true
	}
	if f := cli.PersistentFlags().Lookup(name); f != nil && f.Value.String() == "true" {
		return true
	}
	return false
}

func unhandledDebugEnabled(cli *cobra.Command, binaryName string) bool {
	if unhandledBoolFlag(cli, "debug") {
		return true
	}
	if cli != nil {
		if f := cli.PersistentFlags().Lookup("log-level"); f != nil && f.Changed {
			return logger.IsDebugLevel(f.Value.String())
		}
	}
	envPrefix := settings.SafeEnvPrefix(binaryName)
	if lvl := os.Getenv(envPrefix + "_LOG_LEVEL"); lvl != "" {
		return logger.IsDebugLevel(lvl)
	}
	if dbg := os.Getenv(envPrefix + "_DEBUG"); dbg != "" && dbg != "0" && dbg != "false" {
		return true
	}
	return false
}

// selectedCatalogFlag extracts an explicitly supplied --catalog flag value
// from cmd (when present and changed) so auth error hints disambiguate
// shared-host catalogs with distinct auth profiles.
func selectedCatalogFlag(cmd *cobra.Command) string {
	if cmd == nil {
		return ""
	}
	if f := cmd.Flag("catalog"); f != nil && f.Changed {
		return strings.TrimSpace(f.Value.String())
	}
	return ""
}

// rawAuthProfileOverride resolves the raw request-level auth profile override
// from --auth-profile (when explicitly changed) or <envPrefix>_AUTH_PROFILE.
func rawAuthProfileOverride(cmd *cobra.Command, authProfileFlag, envPrefix string) string {
	if cmd != nil {
		if f := cmd.Flag("auth-profile"); f != nil && f.Changed {
			if authProfileFlag != "" {
				return authProfileFlag
			}
			return f.Value.String()
		}
	}
	if envProfile := os.Getenv(envPrefix + "_AUTH_PROFILE"); envProfile != "" {
		return envProfile
	}
	return authProfileFlag
}

// effectiveCommandAuthProfile resolves the request-scoped auth profile for
// CLI error hints, matching command execution precedence:
//  1. per-command string --profile flag when explicitly changed (non-empty
//     values always win; an explicit empty value selects the built-in profile
//     on 'auth' subcommands while falling through on other commands);
//  2. on 'auth' subcommands, global --auth-profile / <envPrefix>_AUTH_PROFILE /
//     GlobalProfileFromContext (matching resolveCommandProfile, which replaces
//     any inherited ProfileFromContext when a global profile is active);
//  3. explicit per-call context profile (ProfileFromContext / IsProfileResolved);
//  4. global --auth-profile flag when explicitly changed (empty string clears
//     the environment fallback without forcing built-in), followed by
//     <envPrefix>_AUTH_PROFILE and ambient GlobalProfileFromContext.
func effectiveCommandAuthProfile(cmdCtx context.Context, cmd *cobra.Command, authProfileFlag, envPrefix string) string {
	if cmd != nil {
		if f := cmd.Flag("profile"); f != nil && f.Changed && f.Value.Type() == "string" {
			val := strings.TrimSpace(f.Value.String())
			if val != "" {
				return val
			}
			if isAuthSubcommand(cmd) {
				return auth.DefaultProfileName
			}
		}
	}
	if isAuthSubcommand(cmd) {
		if global := resolveGlobalAuthProfile(cmdCtx, cmd, authProfileFlag, envPrefix); global != "" {
			return global
		}
	}
	if cmdCtx != nil {
		if p := auth.ProfileFromContext(cmdCtx); p != "" {
			return p
		}
		if auth.IsProfileResolved(cmdCtx) {
			return auth.DefaultProfileName
		}
	}
	return resolveGlobalAuthProfile(cmdCtx, cmd, authProfileFlag, envPrefix)
}

func resolveGlobalAuthProfile(cmdCtx context.Context, cmd *cobra.Command, authProfileFlag, envPrefix string) string {
	if raw := rawAuthProfileOverride(cmd, authProfileFlag, envPrefix); raw != "" {
		return raw
	}
	if cmdCtx != nil {
		return auth.GlobalProfileFromContext(cmdCtx)
	}
	return ""
}

func isAuthSubcommand(cmd *cobra.Command) bool {
	for cur := cmd; cur != nil; cur = cur.Parent() {
		if cur.Name() == "auth" && cur.Parent() != nil {
			return true
		}
	}
	return false
}

func unhandledAuthProfile(cmdCtx context.Context, cmd *cobra.Command, binaryName string) string {
	var flagVal string
	if cmd != nil {
		if f := cmd.Flag("auth-profile"); f != nil && f.Changed {
			flagVal = f.Value.String()
		}
	}
	return effectiveCommandAuthProfile(cmdCtx, cmd, flagVal, settings.SafeEnvPrefix(binaryName))
}

// shouldRouteHumanToStderr reports whether execCmd emits a machine-consumed
// document on stdout, requiring human status messages on the shared Writer to
// route to stderr instead of stdout. When the primary output is redirected to
// a file (--output-file or --snapshot), stdout is not carrying a machine document.
func shouldRouteHumanToStderr(execCmd *cobra.Command) bool {
	if execCmd == nil {
		return false
	}
	if f := execCmd.Flag("output-file"); f != nil && f.Value.String() != "" {
		return false
	}
	if f := execCmd.Flag("snapshot"); f != nil && f.Value.String() == "true" {
		return false
	}
	outFlag := execCmd.Flag("output")
	if outFlag == nil {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(outFlag.Value.String())) {
	case "json", "yaml", "csv", "toml", "quiet", "test", "mermaid", "raw":
		return true
	default:
		return false
	}
}

// nonInteractiveStdoutFormat returns the active stdout output format when it
// represents structured or non-interactive output that must suppress prompts.
// Commands writing formatted content to --output-file or --snapshot retain
// interactive prompt eligibility on stdout.
func nonInteractiveStdoutFormat(execCmd *cobra.Command) string {
	if execCmd == nil {
		return ""
	}
	if f := execCmd.Flag("output-file"); f != nil && f.Value.String() != "" {
		return ""
	}
	if f := execCmd.Flag("snapshot"); f != nil && f.Value.String() == "true" {
		return ""
	}
	outFlag := execCmd.Flag("output")
	if outFlag == nil {
		return ""
	}
	fmtVal := strings.ToLower(strings.TrimSpace(outFlag.Value.String()))
	switch fmtVal {
	case "json", "yaml", "yml", "csv", "toml", "quiet", "text", "tree", "test", "mermaid", "raw":
		return fmtVal
	default:
		return ""
	}
}
