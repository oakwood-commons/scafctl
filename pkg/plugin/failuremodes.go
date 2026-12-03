// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"context"
	"errors"
	"fmt"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Failure modes of a plugin call. A plugin that dies mid-call, stops
// responding, sends output the host cannot decode, or ends its output stream
// without a result each produce a distinct, user-facing error. The underlying
// gRPC or decoding error stays in the chain (errors.Is / errors.As reach it)
// so --debug output and callers that inspect status codes keep working.

var (
	// ErrPluginExited matches a call that failed because the plugin process
	// exited (crashed, panicked, or was killed) while the call was in flight.
	ErrPluginExited = errors.New("plugin exited unexpectedly")

	// ErrMalformedOutput matches a call whose output the host could not
	// decode: invalid JSON, JSON of the wrong shape, or output cut off
	// part-way. Empty and literal null output is not malformed; it decodes to
	// an empty successful output.
	ErrMalformedOutput = errors.New("plugin returned undecodable output")

	// ErrStreamEndedWithoutResult is returned when a provider's output stream
	// ends before it delivered a Result chunk. Chunks already forwarded stay
	// forwarded; the call is a failure, never a silent success. A provider
	// that returns no data still succeeds by sending an empty Result chunk
	// before it closes the stream.
	ErrStreamEndedWithoutResult = errors.New("ended its output stream without a result")
)

// callFailureKind says why a plugin call failed.
type callFailureKind int

const (
	// callFailureNone is any failure that does not show the plugin process
	// to be gone or wedged: an application error the provider reported, a
	// cancelled call, a malformed payload.
	callFailureNone callFailureKind = iota

	// callFailureExited means the transport is gone: the plugin process exited
	// while the call was in flight.
	callFailureExited

	// callFailureTimeout means the plugin did not answer before the caller's
	// deadline. The process may still be wedged inside the abandoned call.
	callFailureTimeout
)

// classifyCallFailure reports whether err shows that the plugin process is gone
// (gRPC Unavailable: the connection dropped under the call) or did not answer
// before the caller's deadline (gRPC DeadlineExceeded, or a context deadline).
// A caller cancelling its own call is neither: the plugin may be healthy.
//
// A pool uses this to decide that an entry is no longer worth reusing. The
// exit-code mapping reaches the deadline half through context.DeadlineExceeded.
func classifyCallFailure(err error) callFailureKind {
	if err == nil || errors.Is(err, context.Canceled) {
		return callFailureNone
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return callFailureTimeout
	}
	s, ok := status.FromError(err)
	if !ok {
		return callFailureNone
	}
	if s.Code() == codes.DeadlineExceeded {
		return callFailureTimeout
	}
	if s.Code() == codes.Unavailable {
		return callFailureExited
	}
	return callFailureNone
}

// pluginCallError is a plugin call that failed because the plugin process
// exited or did not answer in time. Its message names the plugin and the
// provider that was running, so wrapProviderError adds no further provider
// prefix in front of it.
type pluginCallError struct {
	kind     callFailureKind
	plugin   string
	provider string
	// limit is how long the caller allowed the call when it began. Zero when
	// the caller's context carried no deadline.
	limit time.Duration
	err   error
}

// Error implements error.
func (e *pluginCallError) Error() string {
	switch e.kind {
	case callFailureTimeout:
		if e.limit > 0 {
			return fmt.Sprintf("plugin %s did not respond within %s while running %s: %v",
				e.plugin, e.limit, e.provider, e.err)
		}
		return fmt.Sprintf("plugin %s did not respond before the deadline while running %s: %v",
			e.plugin, e.provider, e.err)
	case callFailureExited:
		return fmt.Sprintf("plugin %s exited unexpectedly while running %s: %v", e.plugin, e.provider, e.err)
	case callFailureNone:
	}
	return e.err.Error()
}

// Unwrap exposes the underlying gRPC error.
func (e *pluginCallError) Unwrap() error { return e.err }

// Is lets errors.Is match the sentinel for the failure kind, and lets a
// timed-out call match context.DeadlineExceeded even though a gRPC
// DeadlineExceeded status does not wrap it. That is what maps a hung plugin to
// the timeout exit code the same way a resolver or action timeout is mapped.
func (e *pluginCallError) Is(target error) bool {
	switch target {
	case ErrPluginExited:
		return e.kind == callFailureExited
	case context.DeadlineExceeded:
		return e.kind == callFailureTimeout
	default:
		return false
	}
}

// Timeout reports whether the call timed out, matching the net.Error idiom.
func (e *pluginCallError) Timeout() bool { return e.kind == callFailureTimeout }

// callBudget is how long the caller allowed the call that is about to start,
// read from its context. Zero when the context has no deadline or it has
// already passed.
func callBudget(ctx context.Context) time.Duration {
	deadline, ok := ctx.Deadline()
	if !ok {
		return 0
	}
	return roundBudget(time.Until(deadline))
}

// roundBudget rounds a call's remaining time so the message states a limit a
// person would recognize ("30s") rather than the few microseconds already
// spent: to 100ms, or to 50ms below a second. A budget that rounds to nothing is
// reported as none.
func roundBudget(remaining time.Duration) time.Duration {
	if remaining <= 0 {
		return 0
	}
	step := 100 * time.Millisecond
	if remaining < time.Second {
		step = 50 * time.Millisecond
	}
	return remaining.Round(step)
}

// restateLimit makes a timeout error report the allowance the caller had when
// it asked for the call. The transport measures its own allowance when the call
// reaches the plugin, which is smaller when the call first waited for its turn
// on the client, while the caller thinks of the limit it set. Any error that is
// not a transport timeout, or that carries more than the timeout (an outer
// wrapper), is returned unchanged.
func restateLimit(err error, limit time.Duration) error {
	var timeout *pluginCallError
	if limit <= 0 || !errors.As(err, &timeout) {
		return err
	}
	// Identity, not matching: only the outermost error is rewritten, so a
	// wrapper around the timeout is never discarded.
	if error(timeout) != err { //nolint:errorlint // identity check, see above
		return err
	}
	if timeout.kind != callFailureTimeout || timeout.limit == limit {
		return err
	}
	restated := *timeout
	restated.limit = limit
	return &restated
}

// wrapCallFailure gives a failed plugin RPC its user-facing error when it shows
// that the process exited or did not answer in time, keeping err in the chain.
// Any other error is returned unchanged. limit is the caller's allowance when
// the call began, from callBudget. An unknown plugin name falls back to the
// provider name.
func wrapCallFailure(plugin, providerName string, limit time.Duration, err error) error {
	kind := classifyCallFailure(err)
	if kind == callFailureNone {
		return err
	}
	var already *pluginCallError
	if errors.As(err, &already) {
		return err
	}
	if plugin == "" {
		plugin = providerName
	}
	return &pluginCallError{kind: kind, plugin: plugin, provider: providerName, limit: limit, err: err}
}

// malformedError is output a plugin produced that the host could not decode.
type malformedError struct {
	plugin string
	err    error
}

// malformedOutputError builds the error for undecodable plugin output, keeping
// the decoding error in the chain.
func malformedOutputError(plugin string, err error) error {
	return &malformedError{plugin: plugin, err: err}
}

func (e *malformedError) Error() string {
	return fmt.Sprintf("plugin %s returned output that could not be decoded: %v", e.plugin, e.err)
}

func (e *malformedError) Unwrap() error { return e.err }

func (e *malformedError) Is(target error) bool { return target == ErrMalformedOutput }

// streamEndedWithoutResultError names the plugin whose output stream closed
// before it delivered a result.
func streamEndedWithoutResultError(plugin string) error {
	return fmt.Errorf("plugin %s %w", plugin, ErrStreamEndedWithoutResult)
}
