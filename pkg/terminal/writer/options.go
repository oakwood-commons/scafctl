// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package writer

import "github.com/oakwood-commons/scafctl/pkg/settings"

// Option is a functional option for configuring a Writer.
type Option func(*Writer)

// WithQuiet returns an Option that suppresses human-facing non-error messages on
// the Writer (equivalent to setting settings.Run.IsQuiet = true on a shallow
// copy of its CLI params) while preserving IOStreams, ExitFunc, and ErrorFormatter.
func WithQuiet() Option {
	return func(w *Writer) {
		var cp settings.Run
		if w.cliParams != nil {
			cp = *w.cliParams
		} else {
			cp = *settings.NewCliParams()
		}
		cp.IsQuiet = true
		w.cliParams = &cp
	}
}

// WithExitFunc sets a custom exit function.
// Useful for testing to capture exit calls instead of actually exiting.
func WithExitFunc(fn func(code int)) Option {
	return func(w *Writer) {
		w.exitFunc = fn
	}
}

// WithHumanToStderr routes human-facing messages (success, info, subline,
// section header, debug, and plain output) to stderr instead of stdout.
//
// Use this for commands that emit structured data on stdout (e.g., -o json/yaml)
// so progress and status noise never corrupts the machine-readable stream.
// Warning and error output always goes to stderr regardless of this option.
func WithHumanToStderr() Option {
	return func(w *Writer) {
		w.humanToStderr = true
	}
}

// WithErrorFormatter configures the ErrorFormatter used by WriteError and
// error-wrapping Errorf calls on this Writer, overriding any default registered
// via SetDefaultErrorFormatter. Passing a nil formatter disables formatting on
// this Writer so raw err.Error() messages are written without hints.
func WithErrorFormatter(fn ErrorFormatter) Option {
	return func(w *Writer) {
		w.errorFormatter = fn
		w.errorFormatterSet = true
	}
}
