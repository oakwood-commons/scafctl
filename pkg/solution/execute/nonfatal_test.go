// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package execute_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/provider/builtin"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/oakwood-commons/scafctl/pkg/solution/execute"
	"github.com/oakwood-commons/scafctl/pkg/solution/inspect"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// writeSolution writes the given YAML to a temp solution file and returns its path.
func writeSolution(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	solFile := filepath.Join(dir, "solution.yaml")
	require.NoError(t, os.WriteFile(solFile, []byte(content), 0o600))
	return solFile
}

func TestDiagnosticsFromError(t *testing.T) {
	t.Run("nil error returns nil", func(t *testing.T) {
		assert.Nil(t, execute.DiagnosticsFromError(nil))
	})

	t.Run("aggregated execution error maps each failed resolver", func(t *testing.T) {
		aggErr := &resolver.AggregatedExecutionError{
			Errors: []*resolver.FailedResolver{
				{ResolverName: "a", Phase: 1, ErrMessage: "boom a"},
				{ResolverName: "b", Phase: 2, Err: errors.New("boom b")},
				nil, // nil entries are skipped
			},
		}

		diags := execute.DiagnosticsFromError(aggErr)
		require.Len(t, diags, 2)
		assert.Equal(t, "a", diags[0].Resolver)
		assert.Equal(t, 1, diags[0].Phase)
		assert.Equal(t, "boom a", diags[0].Message)
		assert.Equal(t, "b", diags[1].Resolver)
		assert.Equal(t, 2, diags[1].Phase)
		assert.Equal(t, "boom b", diags[1].Message)
	})

	t.Run("generic error falls back to single diagnostic", func(t *testing.T) {
		diags := execute.DiagnosticsFromError(errors.New("something broke"))
		require.Len(t, diags, 1)
		assert.Empty(t, diags[0].Resolver)
		assert.Equal(t, "something broke", diags[0].Message)
	})

	t.Run("aggregated deferred validation error maps each resolver", func(t *testing.T) {
		defErr := &resolver.AggregatedDeferredValidationError{
			Failures: []resolver.DeferredValidationFailure{
				{
					ResolverName: "region",
					Failures:     []resolver.ValidationFailure{{Message: "regions must differ"}},
				},
				{
					ResolverName: "cidr",
					Failures: []resolver.ValidationFailure{
						{Message: "cidr too broad"},
						{Message: "overlaps vpc"},
					},
				},
			},
		}
		diags := execute.DiagnosticsFromError(defErr)
		require.Len(t, diags, 2)
		assert.Equal(t, "region", diags[0].Resolver)
		assert.Equal(t, "regions must differ", diags[0].Message)
		assert.Equal(t, "cidr", diags[1].Resolver)
		assert.Contains(t, diags[1].Message, "cidr too broad")
	})
}

const badValidationSolution = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: badval
  version: 0.0.1
spec:
  resolvers:
    name:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: "Bob"
      validate:
        with:
          - provider: validation
            inputs:
              match: "^Alice$"
              message: "name must be Alice"
`

func TestResolvers_NonFatalValidation(t *testing.T) {
	ctx := context.Background()
	reg, err := builtin.DefaultRegistry(ctx)
	require.NoError(t, err)

	solFile := writeSolution(t, badValidationSolution)
	sol, err := inspect.LoadSolution(ctx, solFile)
	require.NoError(t, err)

	t.Run("non-fatal returns partial values plus diagnostics and no error", func(t *testing.T) {
		cfg := execute.ResolverExecutionConfig{
			Timeout:            execute.ResolverExecutionConfigFromContext(ctx).Timeout,
			PhaseTimeout:       execute.ResolverExecutionConfigFromContext(ctx).PhaseTimeout,
			NonFatalValidation: true,
		}

		result, err := execute.Resolvers(ctx, sol, nil, reg, cfg)
		require.NoError(t, err, "non-fatal mode must not return an error on validation failure")
		require.NotNil(t, result)
		assert.Equal(t, "Bob", result.Data["name"], "partial value must still be returned")
		require.Error(t, result.Diagnostics, "diagnostics must be populated on validation failure")

		diags := execute.DiagnosticsFromError(result.Diagnostics)
		require.NotEmpty(t, diags)
		assert.Equal(t, "name", diags[0].Resolver)
	})

	t.Run("fatal mode returns error on validation failure", func(t *testing.T) {
		cfg := execute.ResolverExecutionConfig{
			Timeout:      execute.ResolverExecutionConfigFromContext(ctx).Timeout,
			PhaseTimeout: execute.ResolverExecutionConfigFromContext(ctx).PhaseTimeout,
		}

		_, err := execute.Resolvers(ctx, sol, nil, reg, cfg)
		require.Error(t, err, "default (fatal) mode must return an error on validation failure")
	})
}

const validationFailureWithDependentSolution = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: valdep
  version: 0.0.1
spec:
  resolvers:
    name:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: "Bob"
      validate:
        with:
          - provider: validation
            inputs:
              match: "^Alice$"
            message: "name must be Alice"
    greeting:
      dependsOn: [name]
      resolve:
        with:
          - provider: static
            inputs:
              value: ignored
      transform:
        with:
          - provider: cel
            inputs:
              expression: '"Hello " + _.name'
`

func TestResolvers_NonFatalValidation_DependentsKeepRunning(t *testing.T) {
	ctx := context.Background()
	reg, err := builtin.DefaultRegistry(ctx)
	require.NoError(t, err)

	solFile := writeSolution(t, validationFailureWithDependentSolution)
	sol, err := inspect.LoadSolution(ctx, solFile)
	require.NoError(t, err)

	cfg := execute.ResolverExecutionConfig{
		Timeout:            execute.ResolverExecutionConfigFromContext(ctx).Timeout,
		PhaseTimeout:       execute.ResolverExecutionConfigFromContext(ctx).PhaseTimeout,
		NonFatalValidation: true,
	}

	result, err := execute.Resolvers(ctx, sol, nil, reg, cfg)
	require.NoError(t, err, "non-fatal mode must not return an error on validation failure")
	require.NotNil(t, result)
	assert.Equal(t, "Bob", result.Data["name"], "partial value must still be returned")
	assert.Equal(t, "Hello Bob", result.Data["greeting"],
		"dependent of a validation-only failure must still resolve using the upstream value")
}

const resolvePhaseFailureSolution = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: resolvefail
  version: 0.0.1
spec:
  resolvers:
    good:
      resolve:
        with:
          - provider: static
            inputs:
              value: "i-resolved"
    bad:
      resolve:
        with:
          - provider: solution
            inputs:
              file: "./nonexistent.yaml"
`

func TestResolvers_NonFatalValidation_ResolvePhasePreservesValues(t *testing.T) {
	ctx := context.Background()
	reg, err := builtin.DefaultRegistry(ctx)
	require.NoError(t, err)

	solFile := writeSolution(t, resolvePhaseFailureSolution)
	sol, err := inspect.LoadSolution(ctx, solFile)
	require.NoError(t, err)

	t.Run("non-fatal preserves successfully-resolved values plus diagnostics", func(t *testing.T) {
		cfg := execute.ResolverExecutionConfig{
			Timeout:            execute.ResolverExecutionConfigFromContext(ctx).Timeout,
			PhaseTimeout:       execute.ResolverExecutionConfigFromContext(ctx).PhaseTimeout,
			NonFatalValidation: true,
		}

		result, err := execute.Resolvers(ctx, sol, nil, reg, cfg)
		require.NoError(t, err, "non-fatal mode must not return a top-level error on a resolve-phase failure")
		require.NotNil(t, result)
		assert.Equal(t, "i-resolved", result.Data["good"],
			"a resolver that resolved successfully must survive a sibling resolve-phase failure")
		assert.NotContains(t, result.Data, "bad",
			"a resolver that failed in the resolve phase produced no value and must be absent")

		require.Error(t, result.Diagnostics, "diagnostics must be populated on a resolve-phase failure")
		assert.False(t, execute.IsValidationOnlyFailure(result.Diagnostics),
			"a resolve-phase failure must not be classified as validation-only")

		diags := execute.DiagnosticsFromError(result.Diagnostics)
		require.NotEmpty(t, diags)
		names := make([]string, 0, len(diags))
		for _, d := range diags {
			names = append(names, d.Resolver)
		}
		assert.Contains(t, names, "bad", "diagnostics must name the failed resolver")
	})

	t.Run("fatal mode discards values and returns an error", func(t *testing.T) {
		cfg := execute.ResolverExecutionConfig{
			Timeout:      execute.ResolverExecutionConfigFromContext(ctx).Timeout,
			PhaseTimeout: execute.ResolverExecutionConfigFromContext(ctx).PhaseTimeout,
		}

		result, err := execute.Resolvers(ctx, sol, nil, reg, cfg)
		require.Error(t, err, "fatal mode must return an error on a resolve-phase failure")
		assert.Nil(t, result, "fatal mode discards partial results")
	})
}

func TestIsValidationOnlyFailure(t *testing.T) {
	t.Run("nil error", func(t *testing.T) {
		assert.False(t, execute.IsValidationOnlyFailure(nil))
	})

	t.Run("aggregated validation error is validation-only", func(t *testing.T) {
		err := &resolver.AggregatedExecutionError{
			Errors: []*resolver.FailedResolver{
				{ResolverName: "a", Phase: 1, Err: &resolver.AggregatedValidationError{ResolverName: "a"}},
			},
		}
		assert.True(t, execute.IsValidationOnlyFailure(err))
	})

	t.Run("validate-phase execution error is validation-only", func(t *testing.T) {
		err := &resolver.AggregatedExecutionError{
			Errors: []*resolver.FailedResolver{
				{ResolverName: "a", Phase: 1, Err: &resolver.ExecutionError{ResolverName: "a", Phase: "validate"}},
			},
		}
		assert.True(t, execute.IsValidationOnlyFailure(err))
	})

	t.Run("resolve-phase execution error is not validation-only", func(t *testing.T) {
		err := &resolver.AggregatedExecutionError{
			Errors: []*resolver.FailedResolver{
				{ResolverName: "a", Phase: 1, Err: &resolver.ExecutionError{ResolverName: "a", Phase: "resolve"}},
			},
		}
		assert.False(t, execute.IsValidationOnlyFailure(err))
	})

	t.Run("mixed failures are not validation-only", func(t *testing.T) {
		err := &resolver.AggregatedExecutionError{
			Errors: []*resolver.FailedResolver{
				{ResolverName: "a", Phase: 1, Err: &resolver.AggregatedValidationError{ResolverName: "a"}},
				{ResolverName: "b", Phase: 1, Err: &resolver.ExecutionError{ResolverName: "b", Phase: "resolve"}},
			},
		}
		assert.False(t, execute.IsValidationOnlyFailure(err))
	})

	t.Run("empty aggregated error is not validation-only", func(t *testing.T) {
		assert.False(t, execute.IsValidationOnlyFailure(&resolver.AggregatedExecutionError{}))
	})

	t.Run("aggregated error with only nil entries is not validation-only", func(t *testing.T) {
		err := &resolver.AggregatedExecutionError{
			Errors: []*resolver.FailedResolver{nil, nil},
		}
		assert.False(t, execute.IsValidationOnlyFailure(err))
	})

	t.Run("aggregated error with nils and one validation failure is validation-only", func(t *testing.T) {
		err := &resolver.AggregatedExecutionError{
			Errors: []*resolver.FailedResolver{
				nil,
				{ResolverName: "a", Phase: 1, Err: &resolver.AggregatedValidationError{ResolverName: "a"}},
			},
		}
		assert.True(t, execute.IsValidationOnlyFailure(err))
	})

	t.Run("bare validation error is validation-only", func(t *testing.T) {
		assert.True(t, execute.IsValidationOnlyFailure(&resolver.AggregatedValidationError{ResolverName: "a"}))
	})

	t.Run("bare deferred validation error is validation-only", func(t *testing.T) {
		assert.True(t, execute.IsValidationOnlyFailure(&resolver.AggregatedDeferredValidationError{
			Failures: []resolver.DeferredValidationFailure{{ResolverName: "a"}},
		}))
	})

	t.Run("bare generic error is not validation-only", func(t *testing.T) {
		assert.False(t, execute.IsValidationOnlyFailure(errors.New("boom")))
	})
}
