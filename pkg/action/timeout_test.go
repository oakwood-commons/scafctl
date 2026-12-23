// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package action

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/oakwood-commons/scafctl/pkg/duration"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTimeoutError(t *testing.T) {
	t.Parallel()

	err := &timeoutError{timeout: 5 * time.Minute}

	assert.Equal(t, "action timed out after 5m0s", err.Error(), "the message does not mention the deadline sentinel")
	assert.ErrorIs(t, err, context.DeadlineExceeded)
	assert.NotErrorIs(t, err, context.Canceled)
	assert.NotErrorIs(t, err, errors.New("action timed out after 5m0s"))

	var timeout interface{ Timeout() bool }
	require.ErrorAs(t, err, &timeout)
	assert.True(t, timeout.Timeout())

	t.Run("a wrapped timeout is still a timeout", func(t *testing.T) {
		t.Parallel()
		wrapped := fmt.Errorf("action %q: %w", "deploy", err)
		assert.ErrorIs(t, wrapped, context.DeadlineExceeded)
	})

	t.Run("a command that fails because an action timed out exits with the timeout code", func(t *testing.T) {
		t.Parallel()
		cmdErr := exitcode.WithCode(fmt.Errorf("action execution failed: %w", err), exitcode.ActionFailed)
		assert.Equal(t, exitcode.TimeoutError, exitcode.GetCode(cmdErr))
	})
}

// An action that runs past its timeout fails with an error that says so and
// matches context.DeadlineExceeded, however the provider itself reported the
// cut-off; an action that fails for any other reason does not.
func TestExecutor_Execute_TimeoutIsADeadlineError(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		execute     func(ctx context.Context, _ any) (*provider.Output, error)
		wantTimeout bool
	}{
		"the provider returns the context error": {
			execute: func(ctx context.Context, _ any) (*provider.Output, error) {
				<-ctx.Done()
				return nil, ctx.Err()
			},
			wantTimeout: true,
		},
		"the provider reports the cut-off in its own words": {
			execute: func(ctx context.Context, _ any) (*provider.Output, error) {
				<-ctx.Done()
				return nil, errors.New("operation aborted")
			},
			wantTimeout: true,
		},
		"the provider fails for another reason": {
			execute: func(context.Context, any) (*provider.Output, error) {
				return nil, errors.New("connection refused")
			},
			wantTimeout: false,
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			registry := newExecMockRegistry()
			registry.register(&execMockProvider{name: "test-provider", execute: tt.execute})
			timeout := duration.New(100 * time.Millisecond)
			executor := NewExecutor(WithRegistry(registry))
			workflow := &Workflow{Actions: map[string]*Action{
				"slow": {Provider: "test-provider", Timeout: &timeout},
			}}

			result, err := executor.Execute(context.Background(), workflow)

			require.Error(t, err)
			if tt.wantTimeout {
				assert.ErrorIs(t, err, context.DeadlineExceeded)
				assert.Contains(t, err.Error(), "action timed out after 100ms")
				assert.Equal(t, StatusTimeout, result.Actions["slow"].Status)
				assert.Equal(t, exitcode.TimeoutError, exitcode.GetCode(exitcode.WithCode(err, exitcode.ActionFailed)))
				return
			}
			assert.NotErrorIs(t, err, context.DeadlineExceeded)
			assert.Equal(t, StatusFailed, result.Actions["slow"].Status)
			assert.Equal(t, exitcode.ActionFailed, exitcode.GetCode(exitcode.WithCode(err, exitcode.ActionFailed)))
		})
	}
}
