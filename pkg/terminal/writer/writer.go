// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

// Package writer provides a centralized CLI output writer for scafctl.
// It handles message formatting, respects global flags like --quiet and --no-color,
// and provides a consistent interface for all CLI commands to write output.
package writer

import (
	"fmt"
	"io"
	"math"
	"os"
	"sync"

	"golang.org/x/term"

	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/output"
)

// Writer provides a centralized interface for writing CLI output.
// It respects global settings like --quiet and --no-color automatically.
type Writer struct {
	ioStreams *terminal.IOStreams
	cliParams *settings.Run
	exitFunc  func(code int)
	isErrTTY  func() bool

	// humanToStderr routes human-facing messages (success/info/subline/
	// section-header/debug/plain) to stderr instead of stdout. It is set via
	// WithHumanToStderr for commands that emit structured data on stdout
	// (e.g., -o json) and must keep progress noise off that stream.
	// Warning and error messages always write to stderr unconditionally.
	humanToStderr bool
}

// humanOut returns the stream for human-facing (non-error) messages. It is
// stderr when humanToStderr is set, otherwise stdout.
func (w *Writer) humanOut() io.Writer {
	if w.humanToStderr {
		return w.ioStreams.ErrOut
	}
	return w.ioStreams.Out
}

// New creates a new Writer with the given IOStreams and CLI params.
// Functional options can be provided to customize behavior.
func New(ioStreams *terminal.IOStreams, cliParams *settings.Run, opts ...Option) *Writer {
	w := &Writer{
		ioStreams: ioStreams,
		cliParams: cliParams,
	}
	for _, opt := range opts {
		opt(w)
	}
	return w
}

// WithIOStreams returns an Option that replaces the Writer's underlying IOStreams.
// Intended for use with Clone when wrapping streams (for example, synchronizing
// concurrent stderr/stdout writes) while preserving exitFunc and humanToStderr.
func WithIOStreams(ioStreams *terminal.IOStreams) Option {
	return func(w *Writer) {
		w.ioStreams = ioStreams
	}
}

// Clone returns a copy of the writer with the given options applied on top of
// its existing configuration. Unlike New, it preserves the current fields
// (streams, CLI params, exit function, human routing) so a derived writer does
// not silently drop root-level options such as WithExitFunc.
func (w *Writer) Clone(opts ...Option) *Writer {
	clone := *w
	for _, opt := range opts {
		opt(&clone)
	}
	return &clone
}

// Success writes a success message to stdout (or stderr when WithHumanToStderr is set).
// Respects --quiet and --no-color flags.
func (w *Writer) Success(msg string) {
	if w.IsQuiet() {
		return
	}
	fmt.Fprintln(w.humanOut(), output.SuccessMessage(msg, w.NoColor()))
}

// Successf writes a formatted success message to stdout.
// Respects --quiet and --no-color flags.
func (w *Writer) Successf(format string, args ...any) {
	w.Success(fmt.Sprintf(format, args...))
}

// SuccessStderr writes a success message to stderr instead of stdout.
// Use this for status confirmations that must not corrupt structured command
// output (e.g., -o json). Respects --quiet and --no-color flags.
func (w *Writer) SuccessStderr(msg string) {
	if w.IsQuiet() {
		return
	}
	fmt.Fprintln(w.ioStreams.ErrOut, output.SuccessMessage(msg, w.NoColor()))
}

// SuccessStderrf writes a formatted success message to stderr.
// Use this for status confirmations that must not corrupt structured command
// output (e.g., -o json). Respects --quiet and --no-color flags.
func (w *Writer) SuccessStderrf(format string, args ...any) {
	w.SuccessStderr(fmt.Sprintf(format, args...))
}

// Warning writes a warning message to stderr so diagnostic notices never
// corrupt piped or structured stdout output.
// Respects --quiet and --no-color flags.
func (w *Writer) Warning(msg string) {
	if w == nil || w.IsQuiet() || w.ioStreams == nil || w.ioStreams.ErrOut == nil {
		return
	}
	fmt.Fprintln(w.ioStreams.ErrOut, output.WarningMessage(msg, w.NoColor()))
}

// Warningf writes a formatted warning message to stderr.
// Respects --quiet and --no-color flags.
func (w *Writer) Warningf(format string, args ...any) {
	w.Warning(fmt.Sprintf(format, args...))
}

// WarnStderr writes a warning message to stderr instead of stdout.
// Use this for system-level diagnostic warnings that must not corrupt
// structured command output (e.g., -o json).
// Respects --quiet and --no-color flags.
func (w *Writer) WarnStderr(msg string) {
	if w.IsQuiet() {
		return
	}
	fmt.Fprintln(w.ioStreams.ErrOut, output.WarningMessage(msg, w.NoColor()))
}

// WarnStderrf writes a formatted warning message to stderr.
// Use this for system-level diagnostic warnings that must not corrupt
// structured command output (e.g., -o json).
// Respects --quiet and --no-color flags.
func (w *Writer) WarnStderrf(format string, args ...any) {
	w.WarnStderr(fmt.Sprintf(format, args...))
}

// Error writes an error message to stderr.
// Does NOT respect --quiet (errors should always be visible).
// Respects --no-color flag.
func (w *Writer) Error(msg string) {
	fmt.Fprintln(w.ioStreams.ErrOut, output.ErrorMessage(msg, w.NoColor()))
}

// Errorf writes a formatted error message to stderr.
// Does NOT respect --quiet (errors should always be visible).
// Respects --no-color flag.
func (w *Writer) Errorf(format string, args ...any) {
	w.Error(fmt.Sprintf(format, args...))
}

// ErrorWithExit writes an error message and exits with code 1.
// Uses the configured exit function or os.Exit.
func (w *Writer) ErrorWithExit(msg string) {
	w.ErrorWithCode(1, msg)
}

// ErrorWithExitf writes a formatted error message and exits with code 1.
// Uses the configured exit function or os.Exit.
func (w *Writer) ErrorWithExitf(format string, args ...any) {
	w.ErrorWithExit(fmt.Sprintf(format, args...))
}

// ErrorWithCode writes an error message and exits with the specified code.
// Uses the configured exit function or os.Exit.
func (w *Writer) ErrorWithCode(code int, msg string) {
	w.Error(msg)
	if w.exitFunc != nil {
		w.exitFunc(code)
	} else {
		os.Exit(code)
	}
}

// ErrorWithCodef writes a formatted error message and exits with the specified code.
// Uses the configured exit function or os.Exit.
func (w *Writer) ErrorWithCodef(code int, format string, args ...any) {
	w.ErrorWithCode(code, fmt.Sprintf(format, args...))
}

// Info writes an informational message to stdout (or stderr when WithHumanToStderr is set).
// Respects --quiet and --no-color flags.
func (w *Writer) Info(msg string) {
	if w.IsQuiet() {
		return
	}
	fmt.Fprintln(w.humanOut(), output.InfoMessage(msg, w.NoColor()))
}

// Infof writes a formatted informational message to stdout.
// Respects --quiet and --no-color flags.
func (w *Writer) Infof(format string, args ...any) {
	w.Info(fmt.Sprintf(format, args...))
}

// Subline writes an indented secondary detail or remediation line aligned
// beneath a preceding icon-prefixed headline to stdout (or stderr when
// WithHumanToStderr is set). Respects --quiet and --no-color flags.
func (w *Writer) Subline(msg string) {
	if w == nil || w.IsQuiet() || w.ioStreams == nil {
		return
	}
	out := w.humanOut()
	if out == nil {
		return
	}
	fmt.Fprintln(out, output.SublineMessage(msg, w.NoColor()))
}

// Sublinef writes a formatted indented secondary line to stdout (or stderr
// when WithHumanToStderr is set). Respects --quiet and --no-color flags.
func (w *Writer) Sublinef(format string, args ...any) {
	w.Subline(fmt.Sprintf(format, args...))
}

// Step writes a high-signal in-progress execution step to stderr so stdout
// remains clean for primary command output. Respects --quiet and --no-color.
func (w *Writer) Step(msg string) {
	if w == nil || w.IsQuiet() || w.ioStreams == nil || w.ioStreams.ErrOut == nil {
		return
	}
	fmt.Fprintln(w.ioStreams.ErrOut, output.StepMessage(msg, w.NoColor()))
}

// Stepf writes a formatted high-signal execution step to stderr.
// Respects --quiet and --no-color.
func (w *Writer) Stepf(format string, args ...any) {
	w.Step(fmt.Sprintf(format, args...))
}

// TransientStep displays an ephemeral status message on stderr when stderr is
// an interactive color-capable terminal, returning an idempotent cleanup
// function that erases the transient line ("\r\x1b[K") once the operation
// completes. On non-TTY streams, dumb terminals, or --no-color, it stays
// silent unless --verbose is enabled (in which case it delegates to Verbose).
func (w *Writer) TransientStep(msg string) func() {
	noop := func() {}
	if w == nil || w.IsQuiet() || w.ioStreams == nil || w.ioStreams.ErrOut == nil {
		return noop
	}
	if !w.NoColor() && os.Getenv("TERM") != "dumb" && w.errOutIsTTY() {
		errOut := w.ioStreams.ErrOut
		fmt.Fprintf(errOut, "\r%s", output.StepMessage(msg, false))
		var once sync.Once
		return func() {
			once.Do(func() {
				fmt.Fprint(errOut, "\r\x1b[K")
			})
		}
	}
	if w.VerboseEnabled() {
		w.Verbose(msg)
	}
	return noop
}

func (w *Writer) errOutIsTTY() bool {
	if w == nil || w.ioStreams == nil || w.ioStreams.ErrOut == nil {
		return false
	}
	if w.isErrTTY != nil {
		return w.isErrTTY()
	}
	f, ok := w.ioStreams.ErrOut.(*os.File)
	if !ok {
		return false
	}
	fd := f.Fd()
	if fd > uintptr(math.MaxInt) {
		return false
	}
	return term.IsTerminal(int(fd))
}

// SectionHeader writes a bold section header to stdout (or stderr when WithHumanToStderr is set).
// Respects --quiet and --no-color flags.
func (w *Writer) SectionHeader(msg string) {
	if w.IsQuiet() {
		return
	}
	fmt.Fprintln(w.humanOut(), output.SectionHeaderMessage(msg, w.NoColor()))
}

// Debug writes a debug message to stdout (or stderr when WithHumanToStderr is set).
// Respects --quiet and --no-color flags.
// Only writes if log level indicates debug output is enabled (debug, trace, or numeric V-level).
func (w *Writer) Debug(msg string) {
	if w.IsQuiet() || w.cliParams == nil || !logger.IsDebugLevel(w.cliParams.MinLogLevel) {
		return
	}
	fmt.Fprintln(w.humanOut(), output.DebugMessage(msg, w.NoColor()))
}

// Debugf writes a formatted debug message to stdout.
// Respects --quiet and --no-color flags.
// Only writes if log level indicates debug output is enabled (debug, trace, or numeric V-level).
func (w *Writer) Debugf(format string, args ...any) {
	w.Debug(fmt.Sprintf(format, args...))
}

// DebugOut writes a debug output message to stderr.
// This is intended for explicit user debugging (e.g., debug.out CEL function).
// Respects --quiet flag but ignores log level (always prints when not quiet).
// Writes to stderr so it doesn't pollute piped stdout output.
func (w *Writer) DebugOut(msg string) {
	if w.IsQuiet() {
		return
	}
	fmt.Fprintln(w.ioStreams.ErrOut, output.DebugMessage(msg, w.NoColor()))
}

// DebugOutf writes a formatted debug output message to stderr.
// This is intended for explicit user debugging (e.g., debug.out CEL function).
// Respects --quiet flag but ignores log level (always prints when not quiet).
// Writes to stderr so it doesn't pollute piped stdout output.
func (w *Writer) DebugOutf(format string, args ...any) {
	w.DebugOut(fmt.Sprintf(format, args...))
}

// VerboseEnabled returns true if verbose output is active (--verbose is set and --quiet is not).
func (w *Writer) VerboseEnabled() bool {
	return w != nil && w.cliParams != nil && w.cliParams.Verbose && !w.cliParams.IsQuiet
}

// Verbose writes a verbose diagnostic message to stderr.
// Only prints when --verbose is enabled. Respects --quiet.
// Writes to stderr so it doesn't pollute piped stdout output (e.g., -o json).
func (w *Writer) Verbose(msg string) {
	if !w.VerboseEnabled() {
		return
	}
	fmt.Fprintln(w.ioStreams.ErrOut, output.VerboseMessage(msg, w.NoColor()))
}

// Verbosef writes a formatted verbose diagnostic message to stderr.
// Only prints when --verbose is enabled. Respects --quiet.
// Writes to stderr so it doesn't pollute piped stdout output (e.g., -o json).
func (w *Writer) Verbosef(format string, args ...any) {
	w.Verbose(fmt.Sprintf(format, args...))
}

// Plain writes a plain message to stdout (or stderr when WithHumanToStderr is set) without any styling or newline.
// Respects --quiet flag only.
func (w *Writer) Plain(msg string) {
	if w.IsQuiet() {
		return
	}
	fmt.Fprint(w.humanOut(), msg)
}

// Plainf writes a formatted plain message to stdout without any styling or newline.
// Respects --quiet flag only.
func (w *Writer) Plainf(format string, args ...any) {
	w.Plain(fmt.Sprintf(format, args...))
}

// Plainln writes a plain message to stdout (or stderr when WithHumanToStderr is set) with a newline, without any styling.
// Respects --quiet flag only.
func (w *Writer) Plainln(msg string) {
	if w.IsQuiet() {
		return
	}
	fmt.Fprintln(w.humanOut(), msg)
}

// Plainlnf writes a formatted plain message to stdout with a newline, without any styling.
// Respects --quiet flag only.
func (w *Writer) Plainlnf(format string, args ...any) {
	w.Plainln(fmt.Sprintf(format, args...))
}

// PlainStderr writes a plain message to stderr without any styling.
// Use this for diagnostic output that must not corrupt structured stdout
// but also does not warrant warning/error formatting.
// Respects --quiet flag only.
func (w *Writer) PlainStderr(msg string) {
	if w.IsQuiet() {
		return
	}
	fmt.Fprintln(w.ioStreams.ErrOut, msg)
}

// PlainStderrf writes a formatted plain message to stderr without any styling.
// Respects --quiet flag only.
func (w *Writer) PlainStderrf(format string, args ...any) {
	w.PlainStderr(fmt.Sprintf(format, args...))
}

// Stderrln writes an unstyled line to stderr regardless of --quiet.
// Use this for machine-consumed CI error annotations or failure diagnostics
// that must remain visible even when progress output is silenced.
func (w *Writer) Stderrln(msg string) {
	if w == nil || w.ioStreams == nil || w.ioStreams.ErrOut == nil {
		return
	}
	fmt.Fprintln(w.ioStreams.ErrOut, msg)
}

// Stderrlnf writes a formatted unstyled line to stderr regardless of --quiet.
func (w *Writer) Stderrlnf(format string, args ...any) {
	w.Stderrln(fmt.Sprintf(format, args...))
}

type directiveLineWriter interface {
	WriteDirectiveLine(line string) error
}

// PlainStderrDirective writes a CI workflow directive (such as ::group:: or
// ::endgroup::) on its own stderr line when --quiet is not enabled, aligning to
// column 0 if preceding output did not end with a newline.
func (w *Writer) PlainStderrDirective(line string) {
	if line == "" || w.IsQuiet() || w == nil || w.ioStreams == nil || w.ioStreams.ErrOut == nil {
		return
	}
	if dlw, ok := w.ioStreams.ErrOut.(directiveLineWriter); ok {
		_ = dlw.WriteDirectiveLine(line)
		return
	}
	fmt.Fprintln(w.ioStreams.ErrOut, line)
}

// StderrDirective writes a CI workflow directive (such as ::error) on its own
// stderr line regardless of --quiet, aligning to column 0 if preceding output
// did not end with a newline.
func (w *Writer) StderrDirective(line string) {
	if line == "" || w == nil || w.ioStreams == nil || w.ioStreams.ErrOut == nil {
		return
	}
	if dlw, ok := w.ioStreams.ErrOut.(directiveLineWriter); ok {
		_ = dlw.WriteDirectiveLine(line)
		return
	}
	fmt.Fprintln(w.ioStreams.ErrOut, line)
}

// IOStreams returns the underlying IOStreams.
// Useful when you need direct access to the streams for structured output.
func (w *Writer) IOStreams() *terminal.IOStreams {
	return w.ioStreams
}

// CliParams returns the underlying CLI parameters.
// Useful when you need to check flags like NoColor or IsQuiet.
func (w *Writer) CliParams() *settings.Run {
	return w.cliParams
}

// NoColor returns true if color output is disabled.
func (w *Writer) NoColor() bool {
	return w != nil && w.cliParams != nil && w.cliParams.NoColor
}

// IsQuiet returns true if quiet mode is enabled.
func (w *Writer) IsQuiet() bool {
	return w != nil && w.cliParams != nil && w.cliParams.IsQuiet
}

// Data writes machine-consumed payload directly to stdout (ioStreams.Out),
// bypassing WithHumanToStderr routing while still honoring --quiet and nil
// safety.
func (w *Writer) Data(data string) {
	if w == nil || w.IsQuiet() || w.ioStreams == nil || w.ioStreams.Out == nil {
		return
	}
	fmt.Fprint(w.ioStreams.Out, data)
}

// Dataln writes machine-consumed payload followed by a newline directly to
// stdout (ioStreams.Out), bypassing WithHumanToStderr routing while still
// honoring --quiet and nil safety.
func (w *Writer) Dataln(data string) {
	if w == nil || w.IsQuiet() || w.ioStreams == nil || w.ioStreams.Out == nil {
		return
	}
	fmt.Fprintln(w.ioStreams.Out, data)
}
