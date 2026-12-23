// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package resolver

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAggregatedExecutionError_Is(t *testing.T) {
	t.Parallel()

	policy := errors.New("signature policy rejected the plugin")
	aggregate := func(errs ...error) *AggregatedExecutionError {
		agg := &AggregatedExecutionError{}
		for i, err := range errs {
			agg.Add(fmt.Sprintf("r%d", i), 1, err)
		}
		return agg
	}

	tests := map[string]struct {
		agg            *AggregatedExecutionError
		wantDeadline   bool
		wantCanceled   bool
		wantOtherMatch bool
	}{
		"no failures":                      {agg: aggregate()},
		"a resolver that timed out":        {agg: aggregate(context.DeadlineExceeded), wantDeadline: true},
		"a timeout wrapped by the failure": {agg: aggregate(fmt.Errorf("provider execution failed: %w", context.DeadlineExceeded)), wantDeadline: true},
		"one timeout among other failures": {agg: aggregate(errors.New("boom"), context.DeadlineExceeded, errors.New("bang")), wantDeadline: true},
		"failures that are not timeouts":   {agg: aggregate(errors.New("boom"), errors.New("bang"))},
		"a cancelled resolver":             {agg: aggregate(context.Canceled), wantCanceled: true},
		"a cancellation wrapped by the failure": {
			agg:          aggregate(fmt.Errorf("resolver r: %w", context.Canceled)),
			wantCanceled: true,
		},
		"a timeout and a cancellation": {
			agg:          aggregate(context.DeadlineExceeded, context.Canceled),
			wantCanceled: true,
		},
		"a cancellation and a timeout": {
			agg:          aggregate(context.Canceled, context.DeadlineExceeded),
			wantCanceled: true,
		},
		"a cancellation outranks a timeout among other failures": {
			agg:          aggregate(errors.New("boom"), context.DeadlineExceeded, fmt.Errorf("resolver r: %w", context.Canceled), policy),
			wantCanceled: true,
		},
		"a policy rejection":               {agg: aggregate(policy)},
		"a missing error entry is ignored": {agg: &AggregatedExecutionError{Errors: []*FailedResolver{nil, {ResolverName: "r", Err: context.DeadlineExceeded}}}, wantDeadline: true},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.wantDeadline, errors.Is(tt.agg, context.DeadlineExceeded))
			assert.Equal(t, tt.wantCanceled, errors.Is(tt.agg, context.Canceled))
			// One resolver's failure is attributed to the run for the two
			// context sentinels only, never for another.
			assert.Equal(t, tt.wantOtherMatch, errors.Is(tt.agg, policy))
		})
	}

	t.Run("errors.As and Unwrap are unchanged", func(t *testing.T) {
		t.Parallel()
		agg := aggregate(context.DeadlineExceeded)
		wrapped := fmt.Errorf("phase 1 failed: %w", agg)

		var found *AggregatedExecutionError
		require.ErrorAs(t, wrapped, &found)
		assert.Same(t, agg, found)
		assert.Nil(t, errors.Unwrap(agg), "the aggregate has no single cause")
		var failed *FailedResolver
		assert.False(t, errors.As(agg, &failed), "errors.As does not reach into the aggregate")
	})

	t.Run("a nil target matches nothing", func(t *testing.T) {
		t.Parallel()
		assert.False(t, aggregate(context.DeadlineExceeded).Is(nil))
	})
}

// Cancellation outranks a deadline: a run in which a resolver was cancelled is
// interrupted however many others timed out, and a run is a timeout only when no
// resolver was cancelled.
func TestAggregatedExecutionError_CancellationOutranksTimeoutInTheExitCode(t *testing.T) {
	t.Parallel()

	timeout := fmt.Errorf("provider execution failed: %w", context.DeadlineExceeded)
	cancelled := fmt.Errorf("provider execution failed: %w", context.Canceled)
	boom := errors.New("boom")

	tests := map[string]struct {
		errs []error
		want int
	}{
		"a resolver timed out":                       {errs: []error{timeout}, want: exitcode.TimeoutError},
		"a timeout among other failures":             {errs: []error{boom, timeout, boom}, want: exitcode.TimeoutError},
		"a resolver was cancelled":                   {errs: []error{cancelled}, want: exitcode.Interrupted},
		"a cancellation among other failures":        {errs: []error{boom, cancelled, boom}, want: exitcode.Interrupted},
		"one timed out and one was cancelled":        {errs: []error{timeout, cancelled}, want: exitcode.Interrupted},
		"one was cancelled and one timed out":        {errs: []error{cancelled, timeout}, want: exitcode.Interrupted},
		"a bare timeout and a bare cancellation":     {errs: []error{context.DeadlineExceeded, context.Canceled}, want: exitcode.Interrupted},
		"neither timed out nor was cancelled":        {errs: []error{boom}, want: exitcode.GeneralError},
		"a timeout and a cancellation and a failure": {errs: []error{timeout, boom, cancelled}, want: exitcode.Interrupted},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			agg := &AggregatedExecutionError{}
			for i, err := range tt.errs {
				agg.Add(fmt.Sprintf("r%d", i), 1, err)
			}

			assert.Equal(t, tt.want, exitcode.GetCode(agg))
			assert.Equal(t, tt.want == exitcode.TimeoutError, exitcode.IsTimeout(agg))
			// A command that reports the failure with the general failure code
			// reports a timeout only when no resolver was cancelled.
			reported := exitcode.GetCode(exitcode.WithCode(agg, exitcode.GeneralError))
			assert.Equal(t, tt.want == exitcode.TimeoutError, reported == exitcode.TimeoutError, "exit code %d", reported)
		})
	}
}

// A resolver that outlives its timeout fails with an error that matches
// context.DeadlineExceeded, in the default mode that stops at the first failure
// and in the collect-errors modes that wrap every failure in an aggregate, so
// the command exits with the timeout code either way.
func TestExecutor_Execute_ResolverTimeoutIsADeadlineError(t *testing.T) {
	t.Parallel()

	newRegistry := func(t *testing.T) *mockRegistry {
		t.Helper()
		registry := newMockRegistry()
		require.NoError(t, registry.Register(&mockProvider{
			name: "slow",
			executeFunc: func(ctx context.Context, _ map[string]any) (*provider.Output, error) {
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-time.After(5 * time.Second):
					return &provider.Output{Data: "late"}, nil
				}
			},
		}))
		require.NoError(t, registry.Register(&mockProvider{
			name: "broken",
			executeFunc: func(context.Context, map[string]any) (*provider.Output, error) {
				return nil, errors.New("connection refused")
			},
		}))
		require.NoError(t, registry.Register(&mockProvider{
			name: "interrupted",
			executeFunc: func(context.Context, map[string]any) (*provider.Output, error) {
				return nil, context.Canceled
			},
		}))
		return registry
	}
	resolverUsing := func(name, providerName string) *Resolver {
		return &Resolver{
			Name:    name,
			Resolve: &ResolvePhase{With: []ProviderSource{{Provider: providerName}}},
		}
	}

	modes := map[string][]ExecutorOption{
		"stop at the first failure":      nil,
		"collect failures, non-fatal":    {WithNonFatalValidation(true)},
		"collect failures, validate all": {WithValidateAll(true)},
	}
	for modeName, modeOpts := range modes {
		opts := append([]ExecutorOption{WithDefaultTimeout(50 * time.Millisecond)}, modeOpts...)

		t.Run(modeName+"/a resolver times out", func(t *testing.T) {
			t.Parallel()
			executor := NewExecutor(newRegistry(t), opts...)

			_, err := executor.Execute(context.Background(), []*Resolver{resolverUsing("slow-one", "slow")}, nil)

			require.Error(t, err)
			assert.ErrorIs(t, err, context.DeadlineExceeded)
			assert.Equal(t, exitcode.TimeoutError, exitcode.GetCode(exitcode.WithCode(err, exitcode.GeneralError)))
			if modeOpts != nil {
				assert.True(t, IsAggregatedExecutionError(err), "the failure is wrapped in an aggregate")
			}
		})

		t.Run(modeName+"/a resolver fails for another reason", func(t *testing.T) {
			t.Parallel()
			executor := NewExecutor(newRegistry(t), opts...)

			_, err := executor.Execute(context.Background(), []*Resolver{resolverUsing("broken-one", "broken")}, nil)

			require.Error(t, err)
			assert.NotErrorIs(t, err, context.DeadlineExceeded)
			assert.Equal(t, exitcode.GeneralError, exitcode.GetCode(exitcode.WithCode(err, exitcode.GeneralError)))
		})
	}

	// A run that collects a timeout and an unrelated failure is a timeout.
	t.Run("collected failures include a timeout and another failure", func(t *testing.T) {
		t.Parallel()
		executor := NewExecutor(newRegistry(t), WithDefaultTimeout(50*time.Millisecond), WithNonFatalValidation(true))

		_, err := executor.Execute(context.Background(), []*Resolver{
			resolverUsing("slow-one", "slow"),
			resolverUsing("broken-one", "broken"),
		}, nil)

		require.Error(t, err)
		var agg *AggregatedExecutionError
		require.ErrorAs(t, err, &agg)
		assert.Len(t, agg.Errors, 2, "both failures were collected")
		assert.ErrorIs(t, err, context.DeadlineExceeded)
		assert.Equal(t, exitcode.TimeoutError, exitcode.GetCode(exitcode.WithCode(err, exitcode.GeneralError)))
	})

	// A run that collects a timeout and a cancellation is interrupted, not a
	// timeout: cancellation outranks a deadline.
	t.Run("collected failures include a timeout and a cancellation", func(t *testing.T) {
		t.Parallel()
		executor := NewExecutor(newRegistry(t), WithDefaultTimeout(50*time.Millisecond), WithNonFatalValidation(true))

		_, err := executor.Execute(context.Background(), []*Resolver{
			resolverUsing("slow-one", "slow"),
			resolverUsing("interrupted-one", "interrupted"),
		}, nil)

		require.Error(t, err)
		var agg *AggregatedExecutionError
		require.ErrorAs(t, err, &agg)
		assert.Len(t, agg.Errors, 2, "both failures were collected")
		assert.ErrorIs(t, err, context.Canceled)
		assert.NotErrorIs(t, err, context.DeadlineExceeded)
		assert.Equal(t, exitcode.Interrupted, exitcode.GetCode(err))
		assert.NotEqual(t, exitcode.TimeoutError, exitcode.GetCode(exitcode.WithCode(err, exitcode.GeneralError)))
	})
}
