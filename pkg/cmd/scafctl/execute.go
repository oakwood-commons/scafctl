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

	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/profiler"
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

	err := cli.ExecuteContext(sigCtx)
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
			// Unhandled Cobra errors (unknown command, unknown flag, etc.) bypass
			// command handlers and have not been printed yet.
			fmt.Fprintf(errOut, "Error: %v\n", err)
		}
	}
	return code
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
