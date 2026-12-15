// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package action

import (
	"context"
	"fmt"
	"time"
)

// timeoutError is an action that ran past its timeout. Its message is
// "action timed out after <duration>". It also matches context.DeadlineExceeded
// under errors.Is, so a command that fails because an action timed out exits
// with the timeout exit code rather than the generic action-failure one, and a
// retryIf expression sees __error.type == "timeout".
type timeoutError struct {
	timeout time.Duration
}

// Error implements error.
func (e *timeoutError) Error() string {
	return fmt.Sprintf("action timed out after %v", e.timeout)
}

// Is reports a match for context.DeadlineExceeded.
func (e *timeoutError) Is(target error) bool {
	return target == context.DeadlineExceeded
}

// Timeout reports true, matching the net.Error idiom.
func (e *timeoutError) Timeout() bool { return true }
