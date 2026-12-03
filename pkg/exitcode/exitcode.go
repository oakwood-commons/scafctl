// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

// Package exitcode provides centralized exit codes for CLI commands.
// All commands should import this package to ensure consistent exit codes.
//
// Exit-code table:
//
//	Code  Constant          Meaning
//	----  ----------------  --------------------------------------------------------------------------
//	0     Success           Command completed successfully.
//	1     GeneralError      Runtime execution failure (resolver resolve/transform, provider, or state).
//	2     ValidationFailed  Input, schema, lint, or resolver validation failure.
//	3     InvalidInput      Invalid CLI flags/args, malformed ref, undeclared provider, or bad lock/bundle.
//	4     FileNotFound      Solution, schema, state, or artifact file not found or unreadable.
//	5     RenderFailed      Template or solution rendering failure.
//	6     ActionFailed      Action or workflow execution failure.
//	7     ConfigError       Host configuration or policy error (unconfigured catalog, allowlist, signatures).
//	8     CatalogError      Catalog or plugin acquisition failure (offline, auth rejected, digest/signature).
//	9     TimeoutError      Operation timed out.
//	10    PermissionDenied  Filesystem or OS permission denied (fs.ErrPermission).
//	11    TestFailed        One or more functional tests failed.
//	12    PartialSuccess    Workflow finished with continueOnError failures (--detailed-exit-code only).
//	130   Interrupted       Command interrupted by SIGINT or SIGTERM (128 + SIGINT).
package exitcode

import (
	"context"
	"errors"
	"fmt"
)

// Standard exit codes for CLI commands.
// These follow common Unix conventions where possible.
const (
	// Success indicates successful execution.
	Success = 0

	// GeneralError indicates an unspecified error occurred.
	GeneralError = 1

	// ValidationFailed indicates input validation failed.
	ValidationFailed = 2

	// InvalidInput indicates invalid solution structure (e.g., circular dependency).
	InvalidInput = 3

	// FileNotFound indicates a file was not found or could not be parsed.
	FileNotFound = 4

	// RenderFailed indicates rendering/transformation failed.
	RenderFailed = 5

	// ActionFailed indicates action/workflow execution failed.
	ActionFailed = 6

	// ConfigError indicates a configuration error.
	ConfigError = 7

	// CatalogError indicates a catalog operation failed.
	CatalogError = 8

	// TimeoutError indicates an operation timed out.
	TimeoutError = 9

	// PermissionDenied indicates insufficient permissions.
	PermissionDenied = 10

	// TestFailed indicates one or more functional tests failed.
	TestFailed = 11

	// PartialSuccess indicates the run completed but one or more actions failed
	// while permitted to continue via continueOnError (FinalStatus
	// partial-success). It is only returned by run solution/run action when
	// --detailed-exit-code is set; otherwise partial success exits Success (0).
	PartialSuccess = 12

	// Interrupted indicates execution was canceled by an interrupt or termination
	// signal (128 + SIGINT = 130, per POSIX shell convention).
	Interrupted = 130
)

// Description returns a human-readable description of an exit code.
func Description(code int) string {
	switch code {
	case Success:
		return "success"
	case GeneralError:
		return "general error"
	case ValidationFailed:
		return "validation failed"
	case InvalidInput:
		return "invalid input"
	case FileNotFound:
		return "file not found"
	case RenderFailed:
		return "render failed"
	case ActionFailed:
		return "action failed"
	case ConfigError:
		return "configuration error"
	case CatalogError:
		return "catalog error"
	case TimeoutError:
		return "timeout"
	case PermissionDenied:
		return "permission denied"
	case TestFailed:
		return "one or more tests failed"
	case PartialSuccess:
		return "partial success"
	case Interrupted:
		return "interrupted"
	default:
		return "unknown error"
	}
}

// ExitError wraps an error with an exit code.
// Commands can return this to indicate a specific exit code should be used.
// The error message should already be printed by the command before returning.
type ExitError struct {
	Err  error
	Code int
}

// Error implements the error interface.
func (e *ExitError) Error() string {
	if e.Err == nil {
		return ""
	}
	return e.Err.Error()
}

// Unwrap returns the underlying error for errors.Is/As support.
func (e *ExitError) Unwrap() error {
	return e.Err
}

// WithCode wraps an error with an exit code.
// Use this when a command needs to return a specific exit code.
// The command should print its own error message before calling this.
func WithCode(err error, code int) *ExitError {
	return &ExitError{Err: err, Code: code}
}

// AsError creates an ExitError with GeneralError (1) exit code.
// This is a convenience for commands that just need to signal failure
// after printing their own error message.
func AsError(err error) *ExitError {
	return WithCode(err, GeneralError)
}

// Errorf creates an ExitError with GeneralError (1) exit code from a formatted string.
func Errorf(format string, args ...any) *ExitError {
	return WithCode(fmt.Errorf(format, args...), GeneralError)
}

// GetCode extracts the exit code from an error.
// Returns Interrupted (130) if err wraps context.Canceled without an explicit ExitError.
// Returns GeneralError (1) if the error is not an ExitError.
// Returns Success (0) if err is nil.
func GetCode(err error) int {
	if err == nil {
		return Success
	}
	var exitErr *ExitError
	if errors.As(err, &exitErr) {
		return exitErr.Code
	}
	if errors.Is(err, context.Canceled) {
		return Interrupted
	}
	return GeneralError
}
