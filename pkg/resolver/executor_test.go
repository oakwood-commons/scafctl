// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package resolver

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/oakwood-commons/scafctl/pkg/celexp"
	"github.com/oakwood-commons/scafctl/pkg/celexp/env"
	"github.com/oakwood-commons/scafctl/pkg/gotmpl"
	gotmplext "github.com/oakwood-commons/scafctl/pkg/gotmpl/ext"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/celprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/gotmplprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/parameterprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/staticprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/validationprovider"
	"github.com/oakwood-commons/scafctl/pkg/runmode"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ErrorAs is a helper to check if an error is of a specific type
func ErrorAs(err error, target any) bool {
	return errors.As(err, target)
}

// mockProvider is a simple mock provider for testing
type mockProvider struct {
	name        string
	executeFunc func(ctx context.Context, inputs map[string]any) (*provider.Output, error)
}

func (m *mockProvider) Descriptor() *provider.Descriptor {
	return &provider.Descriptor{
		Name:        m.name,
		APIVersion:  "v1",
		Description: "Mock provider for testing",
	}
}

func (m *mockProvider) Execute(ctx context.Context, input any) (*provider.Output, error) {
	inputs, _ := input.(map[string]any)
	if m.executeFunc != nil {
		return m.executeFunc(ctx, inputs)
	}
	return &provider.Output{Data: "mock-value"}, nil
}

// mockRegistry is a mock provider registry for testing
type mockRegistry struct {
	providers map[string]provider.Provider
}

func newMockRegistry() *mockRegistry {
	return &mockRegistry{
		providers: make(map[string]provider.Provider),
	}
}

func (r *mockRegistry) Register(p provider.Provider) error {
	r.providers[p.Descriptor().Name] = p
	return nil
}

func (r *mockRegistry) Get(name string) (provider.Provider, bool) {
	p, ok := r.providers[name]
	if !ok {
		return nil, false
	}
	return p, true
}

func (r *mockRegistry) List() []provider.Provider {
	providers := make([]provider.Provider, 0, len(r.providers))
	for _, p := range r.providers {
		providers = append(providers, p)
	}
	return providers
}

func (r *mockRegistry) DescriptorLookup() DescriptorLookup {
	return func(providerName string) *provider.Descriptor {
		p, ok := r.providers[providerName]
		if !ok {
			return nil
		}
		desc := p.Descriptor()
		return desc
	}
}

func TestNewExecutor(t *testing.T) {
	registry := newMockRegistry()

	tests := []struct {
		name     string
		opts     []ExecutorOption
		validate func(t *testing.T, e *Executor)
	}{
		{
			name: "default options",
			opts: nil,
			validate: func(t *testing.T, e *Executor) {
				assert.Equal(t, 30*time.Second, e.timeout)
				assert.Equal(t, 0, e.maxConcurrency)
				assert.Equal(t, 5*time.Minute, e.phaseTimeout)
			},
		},
		{
			name: "with max concurrency",
			opts: []ExecutorOption{WithMaxConcurrency(5)},
			validate: func(t *testing.T, e *Executor) {
				assert.Equal(t, 5, e.maxConcurrency)
			},
		},
		{
			name: "with phase timeout",
			opts: []ExecutorOption{WithPhaseTimeout(1 * time.Minute)},
			validate: func(t *testing.T, e *Executor) {
				assert.Equal(t, 1*time.Minute, e.phaseTimeout)
			},
		},
		{
			name: "with default timeout",
			opts: []ExecutorOption{WithDefaultTimeout(10 * time.Second)},
			validate: func(t *testing.T, e *Executor) {
				assert.Equal(t, 10*time.Second, e.timeout)
			},
		},
		{
			name: "with multiple options",
			opts: []ExecutorOption{
				WithMaxConcurrency(10),
				WithPhaseTimeout(2 * time.Minute),
				WithDefaultTimeout(5 * time.Second),
			},
			validate: func(t *testing.T, e *Executor) {
				assert.Equal(t, 10, e.maxConcurrency)
				assert.Equal(t, 2*time.Minute, e.phaseTimeout)
				assert.Equal(t, 5*time.Second, e.timeout)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			executor := NewExecutor(registry, tt.opts...)
			require.NotNil(t, executor)
			assert.Equal(t, registry, executor.registry)
			if tt.validate != nil {
				tt.validate(t, executor)
			}
		})
	}
}

func TestExecutor_Execute_Simple(t *testing.T) {
	registry := newMockRegistry()

	// Register a simple static provider
	err := registry.Register(&mockProvider{
		name: "static",
		executeFunc: func(ctx context.Context, inputs map[string]any) (*provider.Output, error) {
			value := inputs["value"]
			return &provider.Output{Data: value}, nil
		},
	})
	require.NoError(t, err)

	executor := NewExecutor(registry)

	resolvers := []*Resolver{
		{
			Name: "simple",
			Type: TypeString,
			Resolve: &ResolvePhase{
				With: []ProviderSource{
					{
						Provider: "static",
						Inputs: map[string]*ValueRef{
							"value": {Literal: "hello"},
						},
					},
				},
			},
		},
	}

	ctx := context.Background()
	ctx, err = executor.Execute(ctx, resolvers, nil)

	require.NoError(t, err)
	result, _ := FromContext(ctx)
	require.NotNil(t, result)

	value, ok := result.Get("simple")
	require.True(t, ok)
	assert.Equal(t, "hello", value)

	// Check execution result
	execResult, ok := result.GetResult("simple")
	require.True(t, ok)
	assert.Equal(t, ExecutionStatusSuccess, execResult.Status)
	assert.Equal(t, 1, execResult.Phase)
	assert.Equal(t, 1, execResult.ProviderCallCount)
	assert.Nil(t, execResult.Error)
}

func TestExecutor_Execute_WithDependencies(t *testing.T) {
	registry := newMockRegistry()

	// Register a static provider
	err := registry.Register(&mockProvider{
		name: "static",
		executeFunc: func(ctx context.Context, inputs map[string]any) (*provider.Output, error) {
			return &provider.Output{Data: inputs["value"]}, nil
		},
	})
	require.NoError(t, err)

	// Register a concat provider
	err = registry.Register(&mockProvider{
		name: "concat",
		executeFunc: func(ctx context.Context, inputs map[string]any) (*provider.Output, error) {
			a := fmt.Sprintf("%v", inputs["a"])
			b := fmt.Sprintf("%v", inputs["b"])
			return &provider.Output{Data: a + b}, nil
		},
	})
	require.NoError(t, err)

	executor := NewExecutor(registry)

	resolvers := []*Resolver{
		{
			Name: "base",
			Resolve: &ResolvePhase{
				With: []ProviderSource{
					{
						Provider: "static",
						Inputs: map[string]*ValueRef{
							"value": {Literal: "hello"},
						},
					},
				},
			},
		},
		{
			Name: "dependent",
			Resolve: &ResolvePhase{
				With: []ProviderSource{
					{
						Provider: "concat",
						Inputs: map[string]*ValueRef{
							"a": {Resolver: stringPtr("base")},
							"b": {Literal: " world"},
						},
					},
				},
			},
		},
	}

	ctx := context.Background()
	ctx, err = executor.Execute(ctx, resolvers, nil)

	require.NoError(t, err)
	result, _ := FromContext(ctx)
	require.NotNil(t, result)

	// Check base resolver
	baseValue, ok := result.Get("base")
	require.True(t, ok)
	assert.Equal(t, "hello", baseValue)

	// Check dependent resolver
	depValue, ok := result.Get("dependent")
	require.True(t, ok)
	assert.Equal(t, "hello world", depValue)

	// Check execution results
	baseResult, ok := result.GetResult("base")
	require.True(t, ok)
	assert.Equal(t, 1, baseResult.Phase)

	depResult, ok := result.GetResult("dependent")
	require.True(t, ok)
	assert.Equal(t, 2, depResult.Phase)
}

func TestExecutor_Execute_WithConditional(t *testing.T) {
	registry := newMockRegistry()

	err := registry.Register(&mockProvider{
		name: "static",
		executeFunc: func(ctx context.Context, inputs map[string]any) (*provider.Output, error) {
			return &provider.Output{Data: inputs["value"]}, nil
		},
	})
	require.NoError(t, err)

	executor := NewExecutor(registry)

	resolvers := []*Resolver{
		{
			Name: "enabled",
			Resolve: &ResolvePhase{
				With: []ProviderSource{
					{
						Provider: "static",
						Inputs: map[string]*ValueRef{
							"value": {Literal: true},
						},
					},
				},
			},
		},
		{
			Name: "conditional",
			When: &Condition{
				Expr: celExpPtr("_.enabled == true"),
			},
			Resolve: &ResolvePhase{
				With: []ProviderSource{
					{
						Provider: "static",
						Inputs: map[string]*ValueRef{
							"value": {Literal: "executed"},
						},
					},
				},
			},
		},
	}

	ctx := context.Background()
	ctx, err = executor.Execute(ctx, resolvers, nil)

	require.NoError(t, err)
	result, _ := FromContext(ctx)
	require.NotNil(t, result)

	// Conditional resolver should execute
	condValue, ok := result.Get("conditional")
	require.True(t, ok)
	assert.Equal(t, "executed", condValue)

	condResult, ok := result.GetResult("conditional")
	require.True(t, ok)
	assert.Equal(t, ExecutionStatusSuccess, condResult.Status)
}

func TestExecutor_Execute_ConditionalSkipped(t *testing.T) {
	registry := newMockRegistry()

	err := registry.Register(&mockProvider{
		name: "static",
		executeFunc: func(ctx context.Context, inputs map[string]any) (*provider.Output, error) {
			return &provider.Output{Data: inputs["value"]}, nil
		},
	})
	require.NoError(t, err)

	executor := NewExecutor(registry)

	resolvers := []*Resolver{
		{
			Name: "enabled",
			Resolve: &ResolvePhase{
				With: []ProviderSource{
					{
						Provider: "static",
						Inputs: map[string]*ValueRef{
							"value": {Literal: false},
						},
					},
				},
			},
		},
		{
			Name: "conditional",
			When: &Condition{
				Expr: celExpPtr("_.enabled == true"),
			},
			Resolve: &ResolvePhase{
				With: []ProviderSource{
					{
						Provider: "static",
						Inputs: map[string]*ValueRef{
							"value": {Literal: "should not execute"},
						},
					},
				},
			},
		},
	}

	ctx := context.Background()
	ctx, err = executor.Execute(ctx, resolvers, nil)

	require.NoError(t, err)
	result, _ := FromContext(ctx)
	require.NotNil(t, result)

	// Conditional resolver should be skipped - absent from _ (evaluation map)
	// while preserving its skipped ExecutionResult metadata in results.
	_, ok := result.Get("conditional")
	assert.False(t, ok, "skipped resolver should be absent from resolver context")
	assert.False(t, result.Has("conditional"), "Has must return false for skipped resolver")

	condExecResult, hasResult := result.GetResult("conditional")
	require.True(t, hasResult, "skipped resolver should record ExecutionResult metadata")
	assert.Equal(t, ExecutionStatusSkipped, condExecResult.Status)
	assert.Equal(t, 2, condExecResult.Phase)

	// Enabled resolver should have its value
	enabledVal, ok := result.Get("enabled")
	assert.True(t, ok, "enabled resolver should be present")
	assert.Equal(t, false, enabledVal)
}

func TestExecutor_Execute_WithTransform(t *testing.T) {
	registry := newMockRegistry()

	err := registry.Register(&mockProvider{
		name: "static",
		executeFunc: func(ctx context.Context, inputs map[string]any) (*provider.Output, error) {
			return &provider.Output{Data: inputs["value"]}, nil
		},
	})
	require.NoError(t, err)

	err = registry.Register(&mockProvider{
		name: "uppercase",
		executeFunc: func(ctx context.Context, inputs map[string]any) (*provider.Output, error) {
			value := fmt.Sprintf("%v", inputs["value"])
			return &provider.Output{Data: fmt.Sprintf("%s-TRANSFORMED", value)}, nil
		},
	})
	require.NoError(t, err)

	executor := NewExecutor(registry)

	resolvers := []*Resolver{
		{
			Name: "transformed",
			Resolve: &ResolvePhase{
				With: []ProviderSource{
					{
						Provider: "static",
						Inputs: map[string]*ValueRef{
							"value": {Literal: "original"},
						},
					},
				},
			},
			Transform: &TransformPhase{
				With: []ProviderTransform{
					{
						Provider: "uppercase",
						Inputs: map[string]*ValueRef{
							"value": {Literal: "original"}, // Use literal instead of self-reference
						},
					},
				},
			},
		},
	}

	ctx := context.Background()
	ctx, err = executor.Execute(ctx, resolvers, nil)

	require.NoError(t, err)
	result, _ := FromContext(ctx)
	require.NotNil(t, result)

	value, ok := result.Get("transformed")
	require.True(t, ok)
	assert.Equal(t, "original-TRANSFORMED", value)

	execResult, ok := result.GetResult("transformed")
	require.True(t, ok)
	assert.Equal(t, 2, execResult.ProviderCallCount) // resolve + transform
	assert.Len(t, execResult.PhaseMetrics, 2)        // resolve and transform phases
}

func TestExecutor_Execute_WithValidation(t *testing.T) {
	registry := newMockRegistry()

	err := registry.Register(&mockProvider{
		name: "static",
		executeFunc: func(ctx context.Context, inputs map[string]any) (*provider.Output, error) {
			return &provider.Output{Data: inputs["value"]}, nil
		},
	})
	require.NoError(t, err)

	err = registry.Register(&mockProvider{
		name: "validate",
		executeFunc: func(ctx context.Context, inputs map[string]any) (*provider.Output, error) {
			value := inputs["value"]
			if value == "invalid" {
				return nil, fmt.Errorf("validation failed")
			}
			return &provider.Output{Data: true}, nil
		},
	})
	require.NoError(t, err)

	executor := NewExecutor(registry)

	t.Run("validation success", func(t *testing.T) {
		resolvers := []*Resolver{
			{
				Name: "validated",
				Resolve: &ResolvePhase{
					With: []ProviderSource{
						{
							Provider: "static",
							Inputs: map[string]*ValueRef{
								"value": {Literal: "valid"},
							},
						},
					},
				},
				Validate: &ValidatePhase{
					With: []ProviderValidation{
						{
							Provider: "validate",
							Inputs: map[string]*ValueRef{
								"value": {Literal: "valid"},
							},
						},
					},
				},
			},
		}

		ctx := context.Background()
		ctx, err = executor.Execute(ctx, resolvers, nil)

		require.NoError(t, err)
		result, _ := FromContext(ctx)
		require.NotNil(t, result)

		value, ok := result.Get("validated")
		require.True(t, ok)
		assert.Equal(t, "valid", value)
	})

	t.Run("validation failure", func(t *testing.T) {
		resolvers := []*Resolver{
			{
				Name: "validated",
				Resolve: &ResolvePhase{
					With: []ProviderSource{
						{
							Provider: "static",
							Inputs: map[string]*ValueRef{
								"value": {Literal: "invalid"},
							},
						},
					},
				},
				Validate: &ValidatePhase{
					With: []ProviderValidation{
						{
							Provider: "validate",
							Inputs: map[string]*ValueRef{
								"value": {Expr: celExpPtr("__self")},
							},
						},
					},
				},
			},
		}

		ctx := context.Background()
		ctx, err = executor.Execute(ctx, resolvers, nil)

		require.Error(t, err)
		result, _ := FromContext(ctx)
		require.NotNil(t, result)

		// Value should still be emitted (partial emission)
		execResult, ok := result.GetResult("validated")
		require.True(t, ok)
		assert.Equal(t, ExecutionStatusFailed, execResult.Status)
		assert.Equal(t, "invalid", execResult.Value)
		assert.NotNil(t, execResult.Error)
	})
}

func TestExecutor_Execute_OnErrorContinue(t *testing.T) {
	registry := newMockRegistry()

	callCount := 0
	err := registry.Register(&mockProvider{
		name: "failing",
		executeFunc: func(ctx context.Context, inputs map[string]any) (*provider.Output, error) {
			callCount++
			if callCount == 1 {
				return nil, fmt.Errorf("first provider failed")
			}
			return &provider.Output{Data: "fallback-value"}, nil
		},
	})
	require.NoError(t, err)

	executor := NewExecutor(registry)

	resolvers := []*Resolver{
		{
			Name: "fallback",
			Resolve: &ResolvePhase{
				With: []ProviderSource{
					{
						Provider: "failing",
						Inputs:   map[string]*ValueRef{},
						OnError:  ErrorBehaviorContinue,
					},
					{
						Provider: "failing",
						Inputs:   map[string]*ValueRef{},
					},
				},
			},
		},
	}

	ctx := context.Background()
	ctx, err = executor.Execute(ctx, resolvers, nil)

	require.NoError(t, err)
	result, _ := FromContext(ctx)
	require.NotNil(t, result)

	value, ok := result.Get("fallback")
	require.True(t, ok)
	assert.Equal(t, "fallback-value", value)
	assert.Equal(t, 2, callCount) // Both providers should be called
}

func TestExecutor_Execute_ContinueOnError(t *testing.T) {
	// failing provider returns a configurable error message based on the "msg"
	// input; the "ok" provider always succeeds and echoes its "value" input.
	newReg := func() *mockRegistry {
		registry := newMockRegistry()
		require.NoError(t, registry.Register(&mockProvider{
			name: "failing",
			executeFunc: func(ctx context.Context, inputs map[string]any) (*provider.Output, error) {
				msg, _ := inputs["msg"].(string)
				return nil, fmt.Errorf("%s", msg)
			},
		}))
		require.NoError(t, registry.Register(&mockProvider{
			name: "ok",
			executeFunc: func(ctx context.Context, inputs map[string]any) (*provider.Output, error) {
				return &provider.Output{Data: inputs["value"]}, nil
			},
		}))
		return registry
	}

	t.Run("resolve: matching continueOnError recovers to next source", func(t *testing.T) {
		executor := NewExecutor(newReg())
		resolvers := []*Resolver{
			{
				Name: "r",
				Resolve: &ResolvePhase{
					With: []ProviderSource{
						{
							Provider:        "failing",
							Inputs:          map[string]*ValueRef{"msg": {Literal: "timeout contacting host"}},
							ContinueOnError: &Condition{Expr: celExpPtr(`__error.contains("timeout")`)},
						},
						{
							Provider: "ok",
							Inputs:   map[string]*ValueRef{"value": {Literal: "recovered"}},
						},
					},
				},
			},
		}

		ctx, err := executor.Execute(context.Background(), resolvers, nil)
		require.NoError(t, err)
		result, _ := FromContext(ctx)
		value, ok := result.Get("r")
		require.True(t, ok)
		assert.Equal(t, "recovered", value)
	})

	t.Run("resolve: non-matching continueOnError fails the resolver", func(t *testing.T) {
		executor := NewExecutor(newReg())
		resolvers := []*Resolver{
			{
				Name: "r",
				Resolve: &ResolvePhase{
					With: []ProviderSource{
						{
							Provider:        "failing",
							Inputs:          map[string]*ValueRef{"msg": {Literal: "fatal misconfiguration"}},
							ContinueOnError: &Condition{Expr: celExpPtr(`__error.contains("timeout")`)},
						},
						{
							Provider: "ok",
							Inputs:   map[string]*ValueRef{"value": {Literal: "should-not-be-used"}},
						},
					},
				},
			},
		}

		ctx, err := executor.Execute(context.Background(), resolvers, nil)
		require.Error(t, err)
		result, _ := FromContext(ctx)
		execResult, ok := result.GetResult("r")
		require.True(t, ok)
		assert.Equal(t, ExecutionStatusFailed, execResult.Status)
	})

	t.Run("transform: matching continueOnError keeps current value", func(t *testing.T) {
		executor := NewExecutor(newReg())
		resolvers := []*Resolver{
			{
				Name: "r",
				Resolve: &ResolvePhase{
					With: []ProviderSource{
						{Provider: "ok", Inputs: map[string]*ValueRef{"value": {Literal: "base"}}},
					},
				},
				Transform: &TransformPhase{
					With: []ProviderTransform{
						{
							Provider:        "failing",
							Inputs:          map[string]*ValueRef{"msg": {Literal: "timeout during transform"}},
							ContinueOnError: &Condition{Expr: celExpPtr(`__error.contains("timeout")`)},
						},
					},
				},
			},
		}

		ctx, err := executor.Execute(context.Background(), resolvers, nil)
		require.NoError(t, err)
		result, _ := FromContext(ctx)
		value, ok := result.Get("r")
		require.True(t, ok)
		assert.Equal(t, "base", value)
	})

	t.Run("transform: non-matching continueOnError fails the resolver", func(t *testing.T) {
		executor := NewExecutor(newReg())
		resolvers := []*Resolver{
			{
				Name: "r",
				Resolve: &ResolvePhase{
					With: []ProviderSource{
						{Provider: "ok", Inputs: map[string]*ValueRef{"value": {Literal: "base"}}},
					},
				},
				Transform: &TransformPhase{
					With: []ProviderTransform{
						{
							Provider:        "failing",
							Inputs:          map[string]*ValueRef{"msg": {Literal: "fatal during transform"}},
							ContinueOnError: &Condition{Expr: celExpPtr(`__error.contains("timeout")`)},
						},
					},
				},
			},
		}

		ctx, err := executor.Execute(context.Background(), resolvers, nil)
		require.Error(t, err)
		result, _ := FromContext(ctx)
		execResult, ok := result.GetResult("r")
		require.True(t, ok)
		assert.Equal(t, ExecutionStatusFailed, execResult.Status)
	})
}

func TestExecutor_Execute_ContinueOnError_NilExprIsUnset(t *testing.T) {
	newReg := func() *mockRegistry {
		registry := newMockRegistry()
		require.NoError(t, registry.Register(&mockProvider{
			name: "failing",
			executeFunc: func(ctx context.Context, inputs map[string]any) (*provider.Output, error) {
				msg, _ := inputs["msg"].(string)
				return nil, fmt.Errorf("%s", msg)
			},
		}))
		require.NoError(t, registry.Register(&mockProvider{
			name: "ok",
			executeFunc: func(ctx context.Context, inputs map[string]any) (*provider.Output, error) {
				return &provider.Output{Data: inputs["value"]}, nil
			},
		}))
		return registry
	}

	t.Run("resolve: nil-expr continueOnError falls back to phase default (continue)", func(t *testing.T) {
		executor := NewExecutor(newReg())
		resolvers := []*Resolver{
			{
				Name: "r",
				Resolve: &ResolvePhase{
					With: []ProviderSource{
						{
							Provider:        "failing",
							Inputs:          map[string]*ValueRef{"msg": {Literal: "boom"}},
							ContinueOnError: &Condition{}, // non-nil, nil Expr -> unset
						},
						{
							Provider: "ok",
							Inputs:   map[string]*ValueRef{"value": {Literal: "recovered"}},
						},
					},
				},
			},
		}

		ctx, err := executor.Execute(context.Background(), resolvers, nil)
		require.NoError(t, err)
		result, _ := FromContext(ctx)
		value, ok := result.Get("r")
		require.True(t, ok)
		assert.Equal(t, "recovered", value)
	})

	t.Run("transform: nil-expr continueOnError falls back to phase default (fail)", func(t *testing.T) {
		executor := NewExecutor(newReg())
		resolvers := []*Resolver{
			{
				Name: "r",
				Resolve: &ResolvePhase{
					With: []ProviderSource{
						{Provider: "ok", Inputs: map[string]*ValueRef{"value": {Literal: "base"}}},
					},
				},
				Transform: &TransformPhase{
					With: []ProviderTransform{
						{
							Provider:        "failing",
							Inputs:          map[string]*ValueRef{"msg": {Literal: "boom"}},
							ContinueOnError: &Condition{}, // non-nil, nil Expr -> unset
						},
					},
				},
			},
		}

		ctx, err := executor.Execute(context.Background(), resolvers, nil)
		require.Error(t, err)
		result, _ := FromContext(ctx)
		execResult, ok := result.GetResult("r")
		require.True(t, ok)
		assert.Equal(t, ExecutionStatusFailed, execResult.Status)
	})
}

func TestExecutor_Execute_WithValidateAll(t *testing.T) {
	registry := newMockRegistry()

	// Register providers
	err := registry.Register(&mockProvider{
		name: "static",
		executeFunc: func(ctx context.Context, inputs map[string]any) (*provider.Output, error) {
			return &provider.Output{Data: inputs["value"]}, nil
		},
	})
	require.NoError(t, err)

	err = registry.Register(&mockProvider{
		name: "validation",
		executeFunc: func(ctx context.Context, inputs map[string]any) (*provider.Output, error) {
			// Simulate validation failure
			return nil, fmt.Errorf("validation failed: %v", inputs["message"])
		},
	})
	require.NoError(t, err)

	err = registry.Register(&mockProvider{
		name: "resolveError",
		executeFunc: func(ctx context.Context, inputs map[string]any) (*provider.Output, error) {
			// Simulate a resolve-phase failure (no usable value produced)
			return nil, fmt.Errorf("resolve failed: %v", inputs["message"])
		},
	})
	require.NoError(t, err)

	t.Run("collects all errors", func(t *testing.T) {
		executor := NewExecutor(registry, WithValidateAll(true))

		// Create resolvers where multiple will fail validation
		resolvers := []*Resolver{
			{
				Name: "fail1",
				Resolve: &ResolvePhase{
					With: []ProviderSource{
						{
							Provider: "static",
							Inputs:   map[string]*ValueRef{"value": {Literal: "value1"}},
						},
					},
				},
				Validate: &ValidatePhase{
					With: []ProviderValidation{
						{
							Provider: "validation",
							Inputs:   map[string]*ValueRef{"message": {Literal: "error1"}},
						},
					},
				},
			},
			{
				Name: "fail2",
				Resolve: &ResolvePhase{
					With: []ProviderSource{
						{
							Provider: "static",
							Inputs:   map[string]*ValueRef{"value": {Literal: "value2"}},
						},
					},
				},
				Validate: &ValidatePhase{
					With: []ProviderValidation{
						{
							Provider: "validation",
							Inputs:   map[string]*ValueRef{"message": {Literal: "error2"}},
						},
					},
				},
			},
			{
				Name: "success",
				Resolve: &ResolvePhase{
					With: []ProviderSource{
						{
							Provider: "static",
							Inputs:   map[string]*ValueRef{"value": {Literal: "success-value"}},
						},
					},
				},
			},
		}

		ctx := context.Background()
		ctx, err := executor.Execute(ctx, resolvers, nil)

		require.Error(t, err)
		var aggErr *AggregatedExecutionError
		require.ErrorAs(t, err, &aggErr)
		assert.Equal(t, 2, len(aggErr.Errors), "should collect both validation errors")
		assert.Equal(t, 1, aggErr.SucceededCount, "should count successful resolver")

		// Successful resolver should still have its value
		result, _ := FromContext(ctx)
		require.NotNil(t, result)
		value, ok := result.Get("success")
		require.True(t, ok)
		assert.Equal(t, "success-value", value)
	})

	t.Run("skips dependents of failed resolvers", func(t *testing.T) {
		executor := NewExecutor(registry, WithValidateAll(true))

		// Create resolvers with dependencies where parent fails
		resolvers := []*Resolver{
			{
				Name: "parent",
				Resolve: &ResolvePhase{
					With: []ProviderSource{
						{
							Provider: "static",
							Inputs:   map[string]*ValueRef{"value": {Literal: "parent-value"}},
						},
					},
				},
				Validate: &ValidatePhase{
					With: []ProviderValidation{
						{
							Provider: "validation",
							Inputs:   map[string]*ValueRef{"message": {Literal: "parent validation failed"}},
						},
					},
				},
			},
			{
				Name: "child",
				Resolve: &ResolvePhase{
					With: []ProviderSource{
						{
							Provider: "static",
							Inputs: map[string]*ValueRef{
								"value": {Resolver: stringPtr("parent")},
							},
						},
					},
				},
			},
		}

		ctx := context.Background()
		_, err := executor.Execute(ctx, resolvers, nil)

		require.Error(t, err)
		var aggErr *AggregatedExecutionError
		require.ErrorAs(t, err, &aggErr)
		assert.Equal(t, 1, len(aggErr.Errors), "should have one error (parent)")
		assert.Equal(t, 1, aggErr.SkippedCount, "should skip child resolver")
		assert.Contains(t, aggErr.SkippedNames, "child")
	})

	t.Run("non-fatal validation keeps dependents running", func(t *testing.T) {
		executor := NewExecutor(registry, WithNonFatalValidation(true))

		resolvers := []*Resolver{
			{
				Name: "parent",
				Resolve: &ResolvePhase{
					With: []ProviderSource{
						{
							Provider: "static",
							Inputs:   map[string]*ValueRef{"value": {Literal: "parent-value"}},
						},
					},
				},
				Validate: &ValidatePhase{
					With: []ProviderValidation{
						{
							Provider: "validation",
							Inputs:   map[string]*ValueRef{"message": {Literal: "parent validation failed"}},
						},
					},
				},
			},
			{
				Name: "child",
				Resolve: &ResolvePhase{
					With: []ProviderSource{
						{
							Provider: "static",
							Inputs: map[string]*ValueRef{
								"value": {Resolver: stringPtr("parent")},
							},
						},
					},
				},
			},
		}

		ctx := context.Background()
		ctx, err := executor.Execute(ctx, resolvers, nil)

		// The validation failure is still surfaced as an aggregated diagnostic...
		require.Error(t, err)
		var aggErr *AggregatedExecutionError
		require.ErrorAs(t, err, &aggErr)
		assert.Equal(t, 1, len(aggErr.Errors), "only the parent validation failure is recorded")
		assert.Equal(t, 0, aggErr.SkippedCount, "child must not be skipped for a validation-only failure")
		assert.NotContains(t, aggErr.SkippedNames, "child")

		// ...but the child still ran and read the parent's emitted value.
		result, _ := FromContext(ctx)
		require.NotNil(t, result)
		value, ok := result.Get("child")
		require.True(t, ok, "child resolver must have executed")
		assert.Equal(t, "parent-value", value)
	})

	t.Run("non-fatal validation still skips dependents of resolve failures", func(t *testing.T) {
		executor := NewExecutor(registry, WithNonFatalValidation(true))

		resolvers := []*Resolver{
			{
				Name: "parent",
				Resolve: &ResolvePhase{
					With: []ProviderSource{
						{
							Provider: "resolveError",
							Inputs:   map[string]*ValueRef{"message": {Literal: "boom"}},
						},
					},
				},
			},
			{
				Name: "child",
				Resolve: &ResolvePhase{
					With: []ProviderSource{
						{
							Provider: "static",
							Inputs: map[string]*ValueRef{
								"value": {Resolver: stringPtr("parent")},
							},
						},
					},
				},
			},
		}

		ctx := context.Background()
		_, err := executor.Execute(ctx, resolvers, nil)

		require.Error(t, err)
		var aggErr *AggregatedExecutionError
		require.ErrorAs(t, err, &aggErr)
		assert.Equal(t, 1, aggErr.SkippedCount, "child must be skipped when the parent's resolve fails")
		assert.Contains(t, aggErr.SkippedNames, "child")
	})

	t.Run("without validate-all stops on first error", func(t *testing.T) {
		executor := NewExecutor(registry) // Default: validate-all is false

		resolvers := []*Resolver{
			{
				Name: "fail1",
				Resolve: &ResolvePhase{
					With: []ProviderSource{
						{
							Provider: "static",
							Inputs:   map[string]*ValueRef{"value": {Literal: "value1"}},
						},
					},
				},
				Validate: &ValidatePhase{
					With: []ProviderValidation{
						{
							Provider: "validation",
							Inputs:   map[string]*ValueRef{"message": {Literal: "error1"}},
						},
					},
				},
			},
			{
				Name: "fail2",
				Resolve: &ResolvePhase{
					With: []ProviderSource{
						{
							Provider: "static",
							Inputs:   map[string]*ValueRef{"value": {Literal: "value2"}},
						},
					},
				},
				Validate: &ValidatePhase{
					With: []ProviderValidation{
						{
							Provider: "validation",
							Inputs:   map[string]*ValueRef{"message": {Literal: "error2"}},
						},
					},
				},
			},
		}

		ctx := context.Background()
		_, err := executor.Execute(ctx, resolvers, nil)

		require.Error(t, err)
		// Should NOT be AggregatedExecutionError in normal mode
		var aggErr *AggregatedExecutionError
		assert.False(t, ErrorAs(err, &aggErr), "should not return AggregatedExecutionError without validate-all")
	})
}

func TestExecutor_Execute_WithConcurrencyLimit(t *testing.T) {
	registry := newMockRegistry()

	var mu sync.Mutex
	concurrentCount := 0
	maxConcurrent := 0

	err := registry.Register(&mockProvider{
		name: "slow",
		executeFunc: func(ctx context.Context, inputs map[string]any) (*provider.Output, error) {
			mu.Lock()
			concurrentCount++
			if concurrentCount > maxConcurrent {
				maxConcurrent = concurrentCount
			}
			mu.Unlock()

			time.Sleep(50 * time.Millisecond)

			mu.Lock()
			concurrentCount--
			mu.Unlock()

			return &provider.Output{Data: inputs["value"]}, nil
		},
	})
	require.NoError(t, err)

	executor := NewExecutor(registry, WithMaxConcurrency(2))

	// Create 5 resolvers that run in parallel (same phase)
	resolvers := make([]*Resolver, 5)
	for i := 0; i < 5; i++ {
		resolvers[i] = &Resolver{
			Name: fmt.Sprintf("resolver%d", i),
			Resolve: &ResolvePhase{
				With: []ProviderSource{
					{
						Provider: "slow",
						Inputs: map[string]*ValueRef{
							"value": {Literal: i},
						},
					},
				},
			},
		}
	}

	ctx := context.Background()
	ctx, err = executor.Execute(ctx, resolvers, nil)

	require.NoError(t, err)
	result, _ := FromContext(ctx)
	require.NotNil(t, result)

	// Check that concurrency was limited to 2
	assert.LessOrEqual(t, maxConcurrent, 2)
	assert.Greater(t, maxConcurrent, 0)
}

func TestExecutor_Execute_TypeCoercion(t *testing.T) {
	registry := newMockRegistry()

	err := registry.Register(&mockProvider{
		name: "static",
		executeFunc: func(ctx context.Context, inputs map[string]any) (*provider.Output, error) {
			return &provider.Output{Data: inputs["value"]}, nil
		},
	})
	require.NoError(t, err)

	executor := NewExecutor(registry)

	tests := []struct {
		name       string
		inputValue any
		targetType Type
		expected   any
		wantErr    bool
	}{
		{
			name:       "int to string",
			inputValue: 42,
			targetType: TypeString,
			expected:   "42",
		},
		{
			name:       "float to int",
			inputValue: 42.0, // Changed from 42.7 - whole number floats can coerce
			targetType: TypeInt,
			expected:   42,
		},
		{
			name:       "string to int",
			inputValue: "123",
			targetType: TypeInt,
			expected:   123,
		},
		{
			name:       "string to bool",
			inputValue: "true",
			targetType: TypeBool,
			expected:   true,
		},
		{
			name:       "any type no coercion",
			inputValue: map[string]any{"key": "value"},
			targetType: TypeAny,
			expected:   map[string]any{"key": "value"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resolvers := []*Resolver{
				{
					Name: "typed",
					Type: tt.targetType,
					Resolve: &ResolvePhase{
						With: []ProviderSource{
							{
								Provider: "static",
								Inputs: map[string]*ValueRef{
									"value": {Literal: tt.inputValue},
								},
							},
						},
					},
				},
			}

			ctx := context.Background()
			ctx, err = executor.Execute(ctx, resolvers, nil)

			if tt.wantErr {
				require.Error(t, err)
				return
			}

			require.NoError(t, err)
			result, _ := FromContext(ctx)
			require.NotNil(t, result)

			value, ok := result.Get("typed")
			require.True(t, ok)
			assert.Equal(t, tt.expected, value)
		})
	}
}

func TestExecutor_Execute_ProviderNotFound(t *testing.T) {
	registry := newMockRegistry()
	executor := NewExecutor(registry)

	resolvers := []*Resolver{
		{
			Name: "broken",
			Resolve: &ResolvePhase{
				With: []ProviderSource{
					{
						Provider: "nonexistent",
						Inputs:   map[string]*ValueRef{},
					},
				},
			},
		},
	}

	ctx := context.Background()
	ctx, err := executor.Execute(ctx, resolvers, nil)

	require.Error(t, err)
	result, _ := FromContext(ctx)
	require.NotNil(t, result)

	execResult, ok := result.GetResult("broken")
	require.True(t, ok)
	assert.Equal(t, ExecutionStatusFailed, execResult.Status)
}

func TestCalculateValueSize(t *testing.T) {
	tests := []struct {
		name     string
		value    any
		expected int64
	}{
		{
			name:     "nil value",
			value:    nil,
			expected: 0,
		},
		{
			name:     "string value",
			value:    "hello",
			expected: 7, // "hello" in JSON
		},
		{
			name:     "int value",
			value:    42,
			expected: 2, // 42 in JSON
		},
		{
			name:     "map value",
			value:    map[string]any{"key": "value"},
			expected: 15, // {"key":"value"} in JSON
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			size := calculateValueSize(tt.value)
			assert.Equal(t, tt.expected, size)
		})
	}
}

func TestCoerceType(t *testing.T) {
	tests := []struct {
		name       string
		value      any
		targetType Type
		expected   any
		wantErr    bool
	}{
		{
			name:       "string to string",
			value:      "hello",
			targetType: TypeString,
			expected:   "hello",
		},
		{
			name:       "int to string",
			value:      42,
			targetType: TypeString,
			expected:   "42",
		},
		{
			name:       "int to int",
			value:      42,
			targetType: TypeInt,
			expected:   42,
		},
		{
			name:       "float to int with decimal",
			value:      42.9,
			targetType: TypeInt,
			wantErr:    true, // Decimal part not allowed
		},
		{
			name:       "string to int valid",
			value:      "123",
			targetType: TypeInt,
			expected:   123,
		},
		{
			name:       "string to int invalid",
			value:      "abc",
			targetType: TypeInt,
			wantErr:    true,
		},
		{
			name:       "bool true",
			value:      "true",
			targetType: TypeBool,
			expected:   true,
		},
		{
			name:       "bool false",
			value:      "false",
			targetType: TypeBool,
			expected:   false,
		},
		{
			name:       "bool invalid",
			value:      "maybe",
			targetType: TypeBool,
			wantErr:    true,
		},
		{
			name:       "any type",
			value:      map[string]any{"key": "value"},
			targetType: TypeAny,
			expected:   map[string]any{"key": "value"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := CoerceType(tt.value, tt.targetType)
			if tt.wantErr {
				assert.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.expected, result)
		})
	}
}

// TestExecutor_Execute_Timeout tests resolver timeout handling
func TestExecutor_Execute_Timeout(t *testing.T) {
	registry := newMockRegistry()

	// Register a slow provider that takes longer than timeout
	err := registry.Register(&mockProvider{
		name: "slow",
		executeFunc: func(ctx context.Context, inputs map[string]any) (*provider.Output, error) {
			delay := inputs["delay"].(time.Duration)
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(delay):
				return &provider.Output{Data: "completed"}, nil
			}
		},
	})
	require.NoError(t, err)

	t.Run("resolver timeout exceeded", func(t *testing.T) {
		executor := NewExecutor(registry, WithDefaultTimeout(50*time.Millisecond))

		resolvers := []*Resolver{
			{
				Name: "slow_resolver",
				Resolve: &ResolvePhase{
					With: []ProviderSource{
						{
							Provider: "slow",
							Inputs: map[string]*ValueRef{
								"delay": {Literal: 200 * time.Millisecond},
							},
						},
					},
				},
			},
		}

		ctx := context.Background()
		start := time.Now()
		ctx, err := executor.Execute(ctx, resolvers, nil)
		elapsed := time.Since(start)

		// Should error due to timeout
		assert.Error(t, err)
		// Should complete quickly due to timeout, not wait full delay
		assert.Less(t, elapsed, 150*time.Millisecond, "should timeout before full delay")
		// Context should still be returned
		assert.NotNil(t, ctx)
	})

	t.Run("resolver completes within timeout", func(t *testing.T) {
		executor := NewExecutor(registry, WithDefaultTimeout(500*time.Millisecond))

		resolvers := []*Resolver{
			{
				Name: "fast_resolver",
				Resolve: &ResolvePhase{
					With: []ProviderSource{
						{
							Provider: "slow",
							Inputs: map[string]*ValueRef{
								"delay": {Literal: 10 * time.Millisecond},
							},
						},
					},
				},
			},
		}

		ctx := context.Background()
		ctx, err := executor.Execute(ctx, resolvers, nil)

		require.NoError(t, err)
		result, _ := FromContext(ctx)
		require.NotNil(t, result)

		value, ok := result.Get("fast_resolver")
		assert.True(t, ok)
		assert.Equal(t, "completed", value)
	})
}

// TestExecutor_Execute_PhaseTimeout tests phase-level timeout
func TestExecutor_Execute_PhaseTimeout(t *testing.T) {
	registry := newMockRegistry()

	// Register providers for slow execution
	err := registry.Register(&mockProvider{
		name: "slow",
		executeFunc: func(ctx context.Context, inputs map[string]any) (*provider.Output, error) {
			delay := inputs["delay"].(time.Duration)
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(delay):
				return &provider.Output{Data: "completed"}, nil
			}
		},
	})
	require.NoError(t, err)

	t.Run("phase timeout with multiple concurrent resolvers", func(t *testing.T) {
		// Phase timeout shorter than individual resolver completion time
		executor := NewExecutor(registry,
			WithDefaultTimeout(5*time.Second), // Individual resolver timeout is high
			WithPhaseTimeout(100*time.Millisecond),
		)

		// Multiple resolvers in same phase (no dependencies)
		resolvers := []*Resolver{
			{
				Name: "slow1",
				Resolve: &ResolvePhase{
					With: []ProviderSource{
						{
							Provider: "slow",
							Inputs: map[string]*ValueRef{
								"delay": {Literal: 300 * time.Millisecond},
							},
						},
					},
				},
			},
			{
				Name: "slow2",
				Resolve: &ResolvePhase{
					With: []ProviderSource{
						{
							Provider: "slow",
							Inputs: map[string]*ValueRef{
								"delay": {Literal: 300 * time.Millisecond},
							},
						},
					},
				},
			},
		}

		ctx := context.Background()
		start := time.Now()
		ctx, err := executor.Execute(ctx, resolvers, nil)
		elapsed := time.Since(start)

		// Should error due to phase timeout
		assert.Error(t, err)
		// Phase should timeout before resolvers complete
		assert.Less(t, elapsed, 250*time.Millisecond, "phase should timeout before resolvers complete")
		assert.NotNil(t, ctx)
	})
}

// TestExecutor_Execute_ContextCancellation tests context cancellation handling
func TestExecutor_Execute_ContextCancellation(t *testing.T) {
	registry := newMockRegistry()

	err := registry.Register(&mockProvider{
		name: "slow",
		executeFunc: func(ctx context.Context, inputs map[string]any) (*provider.Output, error) {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(5 * time.Second):
				return &provider.Output{Data: "completed"}, nil
			}
		},
	})
	require.NoError(t, err)

	t.Run("context cancelled during execution", func(t *testing.T) {
		executor := NewExecutor(registry)

		resolvers := []*Resolver{
			{
				Name: "will_be_cancelled",
				Resolve: &ResolvePhase{
					With: []ProviderSource{
						{
							Provider: "slow",
							Inputs:   map[string]*ValueRef{},
						},
					},
				},
			},
		}

		ctx, cancel := context.WithCancel(context.Background())

		// Cancel after a short delay
		go func() {
			time.Sleep(50 * time.Millisecond)
			cancel()
		}()

		start := time.Now()
		ctx, err := executor.Execute(ctx, resolvers, nil)
		elapsed := time.Since(start)

		// Should error due to cancellation
		assert.Error(t, err)
		// Should return quickly after cancellation
		assert.Less(t, elapsed, 200*time.Millisecond, "should return quickly after cancellation")
		assert.NotNil(t, ctx)
	})
}

// TestExecutor_Execute_ConcurrentStress runs stress tests for concurrent execution
func TestExecutor_Execute_ConcurrentStress(t *testing.T) {
	registry := newMockRegistry()

	var (
		mu            sync.Mutex
		executionLogs []string
	)

	// Provider that logs execution order
	err := registry.Register(&mockProvider{
		name: "counter",
		executeFunc: func(ctx context.Context, inputs map[string]any) (*provider.Output, error) {
			name := inputs["name"].(string)
			delay := inputs["delay"].(time.Duration)

			mu.Lock()
			executionLogs = append(executionLogs, fmt.Sprintf("start:%s", name))
			mu.Unlock()

			time.Sleep(delay)

			mu.Lock()
			executionLogs = append(executionLogs, fmt.Sprintf("end:%s", name))
			mu.Unlock()

			return &provider.Output{Data: name}, nil
		},
	})
	require.NoError(t, err)

	t.Run("many resolvers in same phase execute concurrently", func(t *testing.T) {
		mu.Lock()
		executionLogs = nil
		mu.Unlock()

		executor := NewExecutor(registry)

		// Create 20 resolvers with no dependencies (all same phase)
		count := 20
		resolvers := make([]*Resolver, count)
		for i := 0; i < count; i++ {
			resolvers[i] = &Resolver{
				Name: fmt.Sprintf("r%d", i),
				Resolve: &ResolvePhase{
					With: []ProviderSource{
						{
							Provider: "counter",
							Inputs: map[string]*ValueRef{
								"name":  {Literal: fmt.Sprintf("r%d", i)},
								"delay": {Literal: 10 * time.Millisecond},
							},
						},
					},
				},
			}
		}

		ctx := context.Background()
		start := time.Now()
		ctx, err := executor.Execute(ctx, resolvers, nil)
		elapsed := time.Since(start)

		require.NoError(t, err)
		result, _ := FromContext(ctx)
		require.NotNil(t, result)

		// All resolvers should have values
		for i := 0; i < count; i++ {
			value, ok := result.Get(fmt.Sprintf("r%d", i))
			assert.True(t, ok, "resolver r%d should have value", i)
			assert.NotNil(t, value)
		}

		// If truly concurrent, should take ~10ms (not 20*10ms = 200ms)
		// Allow some overhead but should be much faster than sequential
		assert.Less(t, elapsed, 100*time.Millisecond, "concurrent execution should be fast")
	})

	t.Run("dependent resolvers execute in correct order", func(t *testing.T) {
		mu.Lock()
		executionLogs = nil
		mu.Unlock()

		executor := NewExecutor(registry)

		// Chain: a -> b -> c (each depends on previous)
		resolvers := []*Resolver{
			{
				Name: "a",
				Resolve: &ResolvePhase{
					With: []ProviderSource{
						{
							Provider: "counter",
							Inputs: map[string]*ValueRef{
								"name":  {Literal: "a"},
								"delay": {Literal: 5 * time.Millisecond},
							},
						},
					},
				},
			},
			{
				Name: "b",
				Resolve: &ResolvePhase{
					With: []ProviderSource{
						{
							Provider: "counter",
							Inputs: map[string]*ValueRef{
								"name":  {Literal: "b"},
								"delay": {Literal: 5 * time.Millisecond},
								"dep":   {Resolver: stringPtr("a")},
							},
						},
					},
				},
			},
			{
				Name: "c",
				Resolve: &ResolvePhase{
					With: []ProviderSource{
						{
							Provider: "counter",
							Inputs: map[string]*ValueRef{
								"name":  {Literal: "c"},
								"delay": {Literal: 5 * time.Millisecond},
								"dep":   {Resolver: stringPtr("b")},
							},
						},
					},
				},
			},
		}

		ctx := context.Background()
		ctx, err := executor.Execute(ctx, resolvers, nil)

		require.NoError(t, err)
		result, _ := FromContext(ctx)
		require.NotNil(t, result)

		// Verify order: a must complete before b starts, b must complete before c starts
		mu.Lock()
		logs := make([]string, len(executionLogs))
		copy(logs, executionLogs)
		mu.Unlock()

		// Find positions
		var endA, startB, endB, startC int
		for i, log := range logs {
			switch log {
			case "end:a":
				endA = i
			case "start:b":
				startB = i
			case "end:b":
				endB = i
			case "start:c":
				startC = i
			}
		}

		assert.Less(t, endA, startB, "a should complete before b starts")
		assert.Less(t, endB, startC, "b should complete before c starts")
	})

	t.Run("race condition detection under load", func(t *testing.T) {
		executor := NewExecutor(registry)

		// Create a diamond dependency pattern:
		//     root
		//    /    \
		//  left   right
		//    \    /
		//    bottom
		resolvers := []*Resolver{
			{
				Name: "root",
				Resolve: &ResolvePhase{
					With: []ProviderSource{
						{
							Provider: "counter",
							Inputs: map[string]*ValueRef{
								"name":  {Literal: "root"},
								"delay": {Literal: time.Millisecond},
							},
						},
					},
				},
			},
			{
				Name: "left",
				Resolve: &ResolvePhase{
					With: []ProviderSource{
						{
							Provider: "counter",
							Inputs: map[string]*ValueRef{
								"name":  {Literal: "left"},
								"delay": {Literal: time.Millisecond},
								"dep":   {Resolver: stringPtr("root")},
							},
						},
					},
				},
			},
			{
				Name: "right",
				Resolve: &ResolvePhase{
					With: []ProviderSource{
						{
							Provider: "counter",
							Inputs: map[string]*ValueRef{
								"name":  {Literal: "right"},
								"delay": {Literal: time.Millisecond},
								"dep":   {Resolver: stringPtr("root")},
							},
						},
					},
				},
			},
			{
				Name: "bottom",
				Resolve: &ResolvePhase{
					With: []ProviderSource{
						{
							Provider: "counter",
							Inputs: map[string]*ValueRef{
								"name":  {Literal: "bottom"},
								"delay": {Literal: time.Millisecond},
								"dep1":  {Resolver: stringPtr("left")},
								"dep2":  {Resolver: stringPtr("right")},
							},
						},
					},
				},
			},
		}

		// Run multiple times to detect race conditions
		for i := 0; i < 10; i++ {
			ctx := context.Background()
			ctx, err := executor.Execute(ctx, resolvers, nil)

			require.NoError(t, err)
			result, _ := FromContext(ctx)
			require.NotNil(t, result)

			// All should complete
			for _, name := range []string{"root", "left", "right", "bottom"} {
				value, ok := result.Get(name)
				assert.True(t, ok, "resolver %s should have value on iteration %d", name, i)
				assert.Equal(t, name, value)
			}
		}
	})
}

func TestExecutor_Execute_NilValueRefInput(t *testing.T) {
	registry := newMockRegistry()
	registry.Register(&mockProvider{name: "mock"})
	executor := NewExecutor(registry)

	resolvers := []*Resolver{
		{
			Name: "dangling-key",
			Resolve: &ResolvePhase{
				With: []ProviderSource{
					{
						Provider: "mock",
						Inputs: map[string]*ValueRef{
							"valid-key": {Literal: "hello"},
							"nil-key":   nil, // dangling YAML key
						},
					},
				},
			},
		},
	}

	ctx := context.Background()
	ctx, err := executor.Execute(ctx, resolvers, nil)

	require.Error(t, err)
	result, _ := FromContext(ctx)
	require.NotNil(t, result)

	execResult, ok := result.GetResult("dangling-key")
	require.True(t, ok)
	assert.Equal(t, ExecutionStatusFailed, execResult.Status)
	require.Error(t, execResult.Error)
	assert.Contains(t, execResult.Error.Error(), "no value (nil)")
}

type noopProgressCallback struct{}

func (n *noopProgressCallback) OnPhaseStart(_ int, _ []string)               {}
func (n *noopProgressCallback) OnResolverComplete(_ string, _ time.Duration) {}
func (n *noopProgressCallback) OnResolverFailed(_ string, _ error)           {}
func (n *noopProgressCallback) OnResolverSkipped(_ string)                   {}

func TestWithProgressCallback(t *testing.T) {
	reg := newMockRegistry()
	cb := &noopProgressCallback{}
	exec := NewExecutor(reg, WithProgressCallback(cb))
	assert.NotNil(t, exec.progressCallback)
}

func TestWithSkipValidation(t *testing.T) {
	reg := newMockRegistry()
	exec := NewExecutor(reg, WithSkipValidation(true))
	assert.True(t, exec.skipValidation)
}

func TestWithSkipTransform(t *testing.T) {
	reg := newMockRegistry()
	exec := NewExecutor(reg, WithSkipTransform(true))
	assert.True(t, exec.skipTransform)
}

func TestResolverOptionsFromAppConfig(t *testing.T) {
	cfg := ConfigInput{
		Timeout:        30 * time.Second,
		PhaseTimeout:   5 * time.Minute,
		MaxConcurrency: 5,
		WarnValueSize:  1024,
		MaxValueSize:   10240,
		ValidateAll:    true,
	}
	opts := OptionsFromAppConfig(cfg)
	assert.Len(t, opts, 6)

	reg := newMockRegistry()
	exec := NewExecutor(reg, opts...)
	assert.Equal(t, 30*time.Second, exec.timeout)
	assert.Equal(t, 5*time.Minute, exec.phaseTimeout)
	assert.Equal(t, 5, exec.maxConcurrency)
	assert.Equal(t, int64(1024), exec.warnValueSize)
	assert.Equal(t, int64(10240), exec.maxValueSize)
	assert.True(t, exec.validateAll)
}

func TestResolverOptionsFromAppConfig_ZeroValues(t *testing.T) {
	cfg := ConfigInput{}
	opts := OptionsFromAppConfig(cfg)
	assert.Empty(t, opts)
}

func TestExecutor_ValidatePhase_WhenWithSelf(t *testing.T) {
	registry := newMockRegistry()

	// Register providers
	err := registry.Register(&mockProvider{
		name: "static",
		executeFunc: func(_ context.Context, inputs map[string]any) (*provider.Output, error) {
			return &provider.Output{Data: inputs["value"]}, nil
		},
	})
	require.NoError(t, err)

	err = registry.Register(&mockProvider{
		name: "validation",
		executeFunc: func(_ context.Context, inputs map[string]any) (*provider.Output, error) {
			return nil, fmt.Errorf("validation failed: %v", inputs["message"])
		},
	})
	require.NoError(t, err)

	t.Run("__self available in validate when condition", func(t *testing.T) {
		executor := NewExecutor(registry)

		// Resolver with non-empty value and when condition checking __self
		selfExpr := celexp.Expression(`__self != ""`)
		resolvers := []*Resolver{
			{
				Name: "myParam",
				Resolve: &ResolvePhase{
					With: []ProviderSource{
						{
							Provider: "static",
							Inputs:   map[string]*ValueRef{"value": {Literal: "hello"}},
						},
					},
				},
				Validate: &ValidatePhase{
					When: &Condition{Expr: &selfExpr},
					With: []ProviderValidation{
						{
							Provider: "validation",
							Inputs:   map[string]*ValueRef{"message": {Literal: "must match pattern"}},
						},
					},
				},
			},
		}

		ctx := context.Background()
		_, err := executor.Execute(ctx, resolvers, nil)
		// Validation should run (when condition is true because __self is "hello")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "must match pattern")
	})

	t.Run("__self skips validation when empty", func(t *testing.T) {
		executor := NewExecutor(registry)

		// Resolver with empty value and when condition checking __self
		selfExpr := celexp.Expression(`__self != ""`)
		resolvers := []*Resolver{
			{
				Name: "myParam",
				Resolve: &ResolvePhase{
					With: []ProviderSource{
						{
							Provider: "static",
							Inputs:   map[string]*ValueRef{"value": {Literal: ""}},
						},
					},
				},
				Validate: &ValidatePhase{
					When: &Condition{Expr: &selfExpr},
					With: []ProviderValidation{
						{
							Provider: "validation",
							Inputs:   map[string]*ValueRef{"message": {Literal: "should not fire"}},
						},
					},
				},
			},
		}

		ctx := context.Background()
		_, err := executor.Execute(ctx, resolvers, nil)
		// Validation should be SKIPPED (when condition is false because __self is "")
		require.NoError(t, err)
	})
}

func TestExecutor_ValidatePhase_PerRuleWhen(t *testing.T) {
	registry := newMockRegistry()

	require.NoError(t, registry.Register(&mockProvider{
		name: "static",
		executeFunc: func(_ context.Context, inputs map[string]any) (*provider.Output, error) {
			return &provider.Output{Data: inputs["value"]}, nil
		},
	}))
	require.NoError(t, registry.Register(&mockProvider{
		name: "validation",
		executeFunc: func(_ context.Context, inputs map[string]any) (*provider.Output, error) {
			return nil, fmt.Errorf("validation failed: %v", inputs["message"])
		},
	}))

	newResolver := func(value string, ruleWhen *Condition) []*Resolver {
		return []*Resolver{
			{
				Name: "myParam",
				Resolve: &ResolvePhase{
					With: []ProviderSource{
						{Provider: "static", Inputs: map[string]*ValueRef{"value": {Literal: value}}},
					},
				},
				Validate: &ValidatePhase{
					With: []ProviderValidation{
						{
							Provider: "validation",
							When:     ruleWhen,
							Inputs:   map[string]*ValueRef{"message": {Literal: "rule fired"}},
						},
					},
				},
			},
		}
	}

	t.Run("rule runs when condition is true", func(t *testing.T) {
		executor := NewExecutor(registry)
		when := celexp.Expression(`__self == "prod"`)
		_, err := executor.Execute(context.Background(), newResolver("prod", &Condition{Expr: &when}), nil)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "rule fired")
	})

	t.Run("rule skipped when condition is false", func(t *testing.T) {
		executor := NewExecutor(registry)
		when := celexp.Expression(`__self == "prod"`)
		_, err := executor.Execute(context.Background(), newResolver("dev", &Condition{Expr: &when}), nil)
		require.NoError(t, err)
	})

	t.Run("invalid when condition surfaces an error", func(t *testing.T) {
		executor := NewExecutor(registry)
		when := celexp.Expression(`this is not valid cel ((`)
		_, err := executor.Execute(context.Background(), newResolver("prod", &Condition{Expr: &when}), nil)
		require.Error(t, err)
	})
}

// ─── Write Operation Guard Tests ─────────────────────────────────────────────

// mockWriteClassifierProvider returns a Descriptor with WriteOperations populated.
type mockWriteClassifierProvider struct {
	name        string
	writeOps    []string
	executeFunc func(ctx context.Context, inputs map[string]any) (*provider.Output, error)
}

func (m *mockWriteClassifierProvider) Descriptor() *provider.Descriptor {
	return &provider.Descriptor{
		Name:            m.name,
		APIVersion:      "v1",
		Description:     "Mock provider with write operations",
		Capabilities:    []provider.Capability{provider.CapabilityFrom, provider.CapabilityAction},
		WriteOperations: m.writeOps,
	}
}

func (m *mockWriteClassifierProvider) Execute(ctx context.Context, input any) (*provider.Output, error) {
	inputs, _ := input.(map[string]any)
	if m.executeFunc != nil {
		return m.executeFunc(ctx, inputs)
	}
	return &provider.Output{Data: "mock-value"}, nil
}

func TestExecutor_WriteOperationGuard_BlocksInResolver(t *testing.T) {
	t.Parallel()

	registry := newMockRegistry()
	err := registry.Register(&mockWriteClassifierProvider{
		name:     "github",
		writeOps: []string{"create_label", "delete_label"},
		executeFunc: func(_ context.Context, inputs map[string]any) (*provider.Output, error) {
			return &provider.Output{Data: map[string]any{"result": "ok"}}, nil
		},
	})
	require.NoError(t, err)

	executor := NewExecutor(registry)
	resolvers := []*Resolver{
		{
			Name: "labels",
			Type: TypeAny,
			Resolve: &ResolvePhase{
				With: []ProviderSource{
					{
						Provider: "github",
						Inputs: map[string]*ValueRef{
							"operation": {Literal: "create_label"},
							"owner":     {Literal: "test"},
							"repo":      {Literal: "test"},
						},
					},
				},
			},
		},
	}

	ctx := provider.WithExecutionMode(context.Background(), provider.CapabilityFrom)
	_, err = executor.Execute(ctx, resolvers, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "write operation")
}

func TestExecutor_WriteOperationGuard_AllowsReadInResolver(t *testing.T) {
	t.Parallel()

	registry := newMockRegistry()
	err := registry.Register(&mockWriteClassifierProvider{
		name:     "github",
		writeOps: []string{"create_label"},
		executeFunc: func(_ context.Context, inputs map[string]any) (*provider.Output, error) {
			return &provider.Output{Data: map[string]any{"result": []any{}}}, nil
		},
	})
	require.NoError(t, err)

	executor := NewExecutor(registry)
	resolvers := []*Resolver{
		{
			Name: "labels",
			Type: TypeAny,
			Resolve: &ResolvePhase{
				With: []ProviderSource{
					{
						Provider: "github",
						Inputs: map[string]*ValueRef{
							"operation": {Literal: "list_labels"},
							"owner":     {Literal: "test"},
							"repo":      {Literal: "test"},
						},
					},
				},
			},
		},
	}

	ctx := provider.WithExecutionMode(context.Background(), provider.CapabilityFrom)
	results, err := executor.Execute(ctx, resolvers, nil)
	require.NoError(t, err)
	assert.NotNil(t, results)
}

// TestExecutor_Execute_DeclaredTypeGovernsParameterCoercion verifies the
// declared scalar output type is authoritative over the parameter provider's
// auto inference: a CLI value "2.0" resolved by a type:string resolver stays
// "2.0" (no lossy float round-trip), while a type:any resolver still infers a
// float.
func TestExecutor_Execute_DeclaredTypeGovernsParameterCoercion(t *testing.T) {
	tests := []struct {
		name         string
		resolverType Type
		want         any
	}{
		{"string keeps 2.0 verbatim", TypeString, "2.0"},
		{"any infers float", TypeAny, float64(2.0)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			registry := newMockRegistry()
			require.NoError(t, registry.Register(parameterprovider.NewParameterProvider()))

			executor := NewExecutor(registry)
			resolvers := []*Resolver{
				{
					Name: "version",
					Type: tt.resolverType,
					Resolve: &ResolvePhase{
						With: []ProviderSource{
							{
								Provider: "parameter",
								Inputs: map[string]*ValueRef{
									"key": {Literal: "version"},
								},
							},
						},
					},
				},
			}

			ctx := context.Background()
			ctx, err := executor.Execute(ctx, resolvers, map[string]any{
				"version": "2.0",
			})
			require.NoError(t, err)

			result, _ := FromContext(ctx)
			require.NotNil(t, result)
			value, ok := result.Get("version")
			require.True(t, ok)
			assert.Equal(t, tt.want, value)
		})
	}
}

// TestExecutor_Execute_DeclaredTypeScopedToResolvePhase verifies the declared
// scalar type is propagated into the resolve phase only, not the transform
// phase. A parameter read inside a transform must use the provider's normal
// auto inference, because a mid-chain value is not the resolver's output
// contract.
func TestExecutor_Execute_DeclaredTypeScopedToResolvePhase(t *testing.T) {
	registry := newMockRegistry()

	var resolveDeclared, transformDeclared string
	var resolveOK, transformOK bool

	// A capturing provider records the declared scalar type visible in whichever
	// phase invokes it.
	capture := &mockProvider{
		name: "capture",
		executeFunc: func(ctx context.Context, inputs map[string]any) (*provider.Output, error) {
			phase, _ := inputs["phase"].(string)
			declared, ok := provider.DeclaredScalarTypeFromContext(ctx)
			switch phase {
			case "resolve":
				resolveDeclared, resolveOK = declared, ok
			case "transform":
				transformDeclared, transformOK = declared, ok
			}
			return &provider.Output{Data: "x"}, nil
		},
	}
	require.NoError(t, registry.Register(capture))

	executor := NewExecutor(registry)
	resolvers := []*Resolver{
		{
			Name: "value",
			Type: TypeString,
			Resolve: &ResolvePhase{
				With: []ProviderSource{
					{
						Provider: "capture",
						Inputs:   map[string]*ValueRef{"phase": {Literal: "resolve"}},
					},
				},
			},
			Transform: &TransformPhase{
				With: []ProviderTransform{
					{
						Provider: "capture",
						Inputs:   map[string]*ValueRef{"phase": {Literal: "transform"}},
					},
				},
			},
		},
	}

	_, err := executor.Execute(context.Background(), resolvers, nil)
	require.NoError(t, err)

	assert.True(t, resolveOK, "declared scalar type must be visible in the resolve phase")
	assert.Equal(t, string(TypeString), resolveDeclared)
	assert.False(t, transformOK, "declared scalar type must NOT leak into the transform phase")
	assert.Empty(t, transformDeclared)
}

// TestExecutor_Execute_DeclaredTypeOnlyForScalarTypes verifies the declared
// type is propagated into the resolve phase only for scalar types
// (string/int/float/bool). Composite, temporal, and any/untyped resolvers must
// not carry a declared scalar type, keeping the parameter provider on its
// normal auto inference.
func TestExecutor_Execute_DeclaredTypeOnlyForScalarTypes(t *testing.T) {
	tests := []struct {
		name         string
		resolverType Type
		wantOK       bool
		wantDeclared string
	}{
		{"string is scalar", TypeString, true, string(TypeString)},
		{"int is scalar", TypeInt, true, string(TypeInt)},
		{"float is scalar", TypeFloat, true, string(TypeFloat)},
		{"bool is scalar", TypeBool, true, string(TypeBool)},
		{"array is not scalar", TypeArray, false, ""},
		{"object is not scalar", TypeObject, false, ""},
		{"time is not scalar", TypeTime, false, ""},
		{"duration is not scalar", TypeDuration, false, ""},
		{"any is not scalar", TypeAny, false, ""},
		{"unset is not scalar", Type(""), false, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			registry := newMockRegistry()

			var gotDeclared string
			var gotOK bool
			capture := &mockProvider{
				name: "capture",
				executeFunc: func(ctx context.Context, _ map[string]any) (*provider.Output, error) {
					gotDeclared, gotOK = provider.DeclaredScalarTypeFromContext(ctx)
					// Return a value compatible with every declared type so
					// coercion never fails and masks the assertion.
					return &provider.Output{Data: nil}, nil
				},
			}
			require.NoError(t, registry.Register(capture))

			executor := NewExecutor(registry)
			resolvers := []*Resolver{
				{
					Name: "value",
					Type: tt.resolverType,
					Resolve: &ResolvePhase{
						With: []ProviderSource{
							{Provider: "capture"},
						},
					},
				},
			}

			_, err := executor.Execute(context.Background(), resolvers, nil)
			require.NoError(t, err)

			assert.Equal(t, tt.wantOK, gotOK)
			assert.Equal(t, tt.wantDeclared, gotDeclared)
		})
	}
}

func TestExecutor_Execute_InvokingCwdPhasesAndSecurity(t *testing.T) {
	newReg := func(t *testing.T) *mockRegistry {
		t.Helper()
		reg := newMockRegistry()
		require.NoError(t, reg.Register(staticprovider.New()))
		require.NoError(t, reg.Register(celprovider.NewCelProvider()))
		require.NoError(t, reg.Register(validationprovider.NewValidationProvider()))
		require.NoError(t, reg.Register(parameterprovider.NewParameterProvider()))
		return reg
	}

	t.Run("injects __cwd across resolve, transform, validate, and forEach without polluting snapshot", func(t *testing.T) {
		reg := newReg(t)
		executor := NewExecutor(reg)

		whenExpr := celexp.Expression(`__cwd == "/caller/project"`)
		untilExpr := celexp.Expression(`__self == "/caller/project/sub"`)
		resolveCelExpr := celexp.Expression(`__cwd + "/sub"`)
		resolveTmpl := gotmpl.GoTemplatingContent(`{{ .__cwd }}/tmpl`)
		forEachInExpr := celexp.Expression(`[__cwd]`)
		forEachItemExpr := celexp.Expression(`__item + "/" + string(__index) + ":" + __cwd`)
		forEachWhenExpr := celexp.Expression(`__cwd != "" && __index == 0`)

		resolvers := []*Resolver{
			{
				Name: "fromCelAndTransformAndValidate",
				Type: TypeString,
				When: &Condition{Expr: &whenExpr},
				Resolve: &ResolvePhase{
					When:  &Condition{Expr: &whenExpr},
					Until: &Condition{Expr: &untilExpr},
					With: []ProviderSource{{
						Provider: "static",
						When:     &Condition{Expr: &whenExpr},
						Inputs: map[string]*ValueRef{
							"value": {Expr: &resolveCelExpr},
						},
					}},
				},
				Transform: &TransformPhase{
					When: &Condition{Expr: &whenExpr},
					With: []ProviderTransform{{
						Provider: "cel",
						When:     &Condition{Expr: &whenExpr},
						Inputs: map[string]*ValueRef{
							"expression": {Literal: `__self + "|tx:" + __cwd`},
						},
					}},
				},
				Validate: &ValidatePhase{
					When: &Condition{Expr: &whenExpr},
					With: []ProviderValidation{{
						Provider: "validation",
						When:     &Condition{Expr: &whenExpr},
						Inputs: map[string]*ValueRef{
							"expression": {Literal: `__self.startsWith(__cwd)`},
						},
					}},
				},
			},
			{
				Name: "fromTemplate",
				Type: TypeString,
				Resolve: &ResolvePhase{
					With: []ProviderSource{{
						Provider: "static",
						Inputs: map[string]*ValueRef{
							"value": {Tmpl: &resolveTmpl},
						},
					}},
				},
			},
			{
				Name: "fromForEach",
				Type: TypeArray,
				Resolve: &ResolvePhase{
					With: []ProviderSource{{
						Provider: "static",
						ForEach: &ForEachClause{
							In: &ValueRef{Expr: &forEachInExpr},
						},
						Inputs: map[string]*ValueRef{
							"value": {Expr: &forEachItemExpr},
						},
					}},
				},
				Transform: &TransformPhase{
					With: []ProviderTransform{{
						Provider: "cel",
						When:     &Condition{Expr: &forEachWhenExpr},
						ForEach:  &ForEachClause{},
						Inputs: map[string]*ValueRef{
							"expression": {Literal: `__item + "|tx:" + __cwd`},
						},
					}},
				},
			},
		}

		ctx := provider.WithInvokingDirectory(context.Background(), "/caller/project")
		// Parameter named __cwd must never override engine-injected __cwd.
		resultCtx, err := executor.Execute(ctx, resolvers, map[string]any{"__cwd": "/spoofed"})
		require.NoError(t, err)

		rc, ok := FromContext(resultCtx)
		require.True(t, ok)

		res1, ok := rc.GetResult("fromCelAndTransformAndValidate")
		require.True(t, ok)
		assert.Equal(t, "/caller/project/sub|tx:/caller/project", res1.Value)

		res2, ok := rc.GetResult("fromTemplate")
		require.True(t, ok)
		assert.Equal(t, "/caller/project/tmpl", res2.Value)

		res3, ok := rc.GetResult("fromForEach")
		require.True(t, ok)
		assert.Equal(t, []any{"/caller/project/0:/caller/project|tx:/caller/project"}, res3.Value)

		_, hasCwdResult := rc.GetResult(celexp.VarCwd)
		assert.False(t, hasCwdResult, "__cwd must not be recorded in ExecutionResult map")

		snap, err := CaptureSnapshot(resultCtx, "test-sln", "1.0.0", "dev", nil, time.Millisecond, ExecutionStatusSuccess)
		require.NoError(t, err)
		assert.NotContains(t, snap.Resolvers, celexp.VarCwd)
	})

	t.Run("API runmode and explicit empty InvokingDirectory force __cwd to empty string", func(t *testing.T) {
		reg := newReg(t)
		executor := NewExecutor(reg)
		cwdExpr := celexp.Expression(`__cwd`)
		resolvers := []*Resolver{{
			Name: "observedCwd",
			Type: TypeString,
			Resolve: &ResolvePhase{
				With: []ProviderSource{{
					Provider: "static",
					Inputs:   map[string]*ValueRef{"value": {Expr: &cwdExpr}},
				}},
			},
		}}

		// Case 1: runmode.API forces __cwd == "" even if WorkingDirectory and InvokingDirectory are populated.
		apiCtx := runmode.WithMode(
			provider.WithInvokingDirectory(
				provider.WithWorkingDirectory(context.Background(), "/host/workdir"),
				"/host/invoking",
			),
			runmode.API,
		)
		resCtx, err := executor.Execute(apiCtx, resolvers, map[string]any{"__cwd": "/attacker"})
		require.NoError(t, err)
		rc, ok := FromContext(resCtx)
		require.True(t, ok)
		got, ok := rc.GetResult("observedCwd")
		require.True(t, ok)
		assert.Equal(t, "", got.Value, "API mode must never expose host working directory via __cwd")

		// Case 2: Explicit empty WithInvokingDirectory(ctx, "") (set by prepare.Staged.Context)
		// must stay "" rather than falling back to WorkingDirectory or os.Getwd().
		stagedCtx := provider.WithInvokingDirectory(
			provider.WithWorkingDirectory(context.Background(), "/host/workdir"),
			"",
		)
		resCtx2, err := executor.Execute(stagedCtx, resolvers, nil)
		require.NoError(t, err)
		rc2, ok := FromContext(resCtx2)
		require.True(t, ok)
		got2, ok := rc2.GetResult("observedCwd")
		require.True(t, ok)
		assert.Equal(t, "", got2.Value, "explicit empty InvokingDirectory must suppress fallback to host CWD")
	})

	t.Run("rejects reserved __cwd forEach item and index aliases before iteration", func(t *testing.T) {
		reg := newReg(t)
		executor := NewExecutor(reg)
		emptyArrExpr := celexp.Expression(`[]`)
		ctx := provider.WithInvokingDirectory(context.Background(), "/caller/project")

		for _, tc := range []struct {
			name    string
			forEach *ForEachClause
		}{
			{name: "item alias __cwd", forEach: &ForEachClause{Item: "__cwd", In: &ValueRef{Expr: &emptyArrExpr}}},
			{name: "index alias __cwd", forEach: &ForEachClause{Index: "__cwd", In: &ValueRef{Expr: &emptyArrExpr}}},
		} {
			_, err := executor.Execute(ctx, []*Resolver{{
				Name: "badResolveForEach",
				Type: TypeArray,
				Resolve: &ResolvePhase{
					With: []ProviderSource{{
						Provider: "static",
						OnError:  ErrorBehaviorFail,
						ForEach:  tc.forEach,
						Inputs:   map[string]*ValueRef{"value": {Literal: "x"}},
					}},
				},
			}}, nil)
			require.ErrorContains(t, err, "reserved", tc.name+" in resolve phase")

			_, err = executor.Execute(ctx, []*Resolver{{
				Name: "badTransformForEach",
				Type: TypeArray,
				Resolve: &ResolvePhase{
					With: []ProviderSource{{
						Provider: "static",
						Inputs:   map[string]*ValueRef{"value": {Expr: &emptyArrExpr}},
					}},
				},
				Transform: &TransformPhase{
					With: []ProviderTransform{{
						Provider: "cel",
						ForEach:  tc.forEach,
						Inputs:   map[string]*ValueRef{"expression": {Literal: "__cwd"}},
					}},
				},
			}}, nil)
			require.ErrorContains(t, err, "reserved", tc.name+" in transform phase")
		}
	})
}

func TestExecutor_Execute_RequestContextVariable(t *testing.T) {
	celexp.SetEnvFactory(env.New)
	gotmpl.SetExtensionFuncMapFactory(gotmplext.AllFuncMap)
	makeReg := func(t *testing.T) *provider.Registry {
		t.Helper()
		reg := provider.NewRegistry()
		require.NoError(t, reg.Register(staticprovider.New()))
		require.NoError(t, reg.Register(celprovider.NewCelProvider()))
		require.NoError(t, reg.Register(gotmplprovider.NewGoTemplateProvider()))
		require.NoError(t, reg.Register(validationprovider.NewValidationProvider()))
		return reg
	}

	t.Run("CLI default binds __request with authenticated false", func(t *testing.T) {
		reg := makeReg(t)
		executor := NewExecutor(reg)

		celExpr := celexp.Expression(`__request.authenticated ? "auth" : "cli"`)
		optExpr := celexp.Expression(`__request.?authenticated.orValue(false)`)
		tmpl := gotmpl.GoTemplatingContent(`{{ if .__request.authenticated }}auth{{ else }}cli{{ end }}`)

		resolvers := []*Resolver{
			{
				Name: "celCheck",
				Type: TypeString,
				Resolve: &ResolvePhase{
					With: []ProviderSource{{
						Provider: "static",
						Inputs:   map[string]*ValueRef{"value": {Expr: &celExpr}},
					}},
				},
			},
			{
				Name: "optCheck",
				Type: TypeBool,
				Resolve: &ResolvePhase{
					With: []ProviderSource{{
						Provider: "static",
						Inputs:   map[string]*ValueRef{"value": {Expr: &optExpr}},
					}},
				},
			},
			{
				Name: "tmplCheck",
				Type: TypeString,
				Resolve: &ResolvePhase{
					With: []ProviderSource{{
						Provider: "static",
						Inputs:   map[string]*ValueRef{"value": {Tmpl: &tmpl}},
					}},
				},
			},
		}

		// Attempting to spoof __request via caller parameters must be ignored.
		resCtx, err := executor.Execute(context.Background(), resolvers, map[string]any{
			"__request": map[string]any{"authenticated": true, "callerType": "spoof"},
		})
		require.NoError(t, err)

		rc, ok := FromContext(resCtx)
		require.True(t, ok)

		celRes, ok := rc.GetResult("celCheck")
		require.True(t, ok)
		assert.Equal(t, "cli", celRes.Value)

		optRes, ok := rc.GetResult("optCheck")
		require.True(t, ok)
		assert.Equal(t, false, optRes.Value)

		tmplRes, ok := rc.GetResult("tmplCheck")
		require.True(t, ok)
		assert.Equal(t, "cli", tmplRes.Value)

		_, hasReqResult := rc.GetResult(celexp.VarRequest)
		assert.False(t, hasReqResult, "__request must not be recorded as a user resolver result")
	})

	t.Run("API metadata propagates across when, resolve, transform, validate, and forEach", func(t *testing.T) {
		reg := makeReg(t)
		executor := NewExecutor(reg)

		whenExpr := celexp.Expression(`__request.authenticated && __request.callerType == "user"`)
		resolveExpr := celexp.Expression(`__request.headers["x-tenant"]`)
		forEachIn := celexp.Expression(`__request.claims.groups`)
		forEachItem := celexp.Expression(`__request.callerType + ":" + string(__item)`)

		resolvers := []*Resolver{
			{
				Name: "tenant",
				Type: TypeString,
				When: &Condition{Expr: &whenExpr},
				Resolve: &ResolvePhase{
					With: []ProviderSource{{
						Provider: "static",
						Inputs:   map[string]*ValueRef{"value": {Expr: &resolveExpr}},
					}},
				},
				Transform: &TransformPhase{
					With: []ProviderTransform{{
						Provider: "cel",
						Inputs:   map[string]*ValueRef{"expression": {Literal: `__self + ":" + string(__request.claims.sub)`}},
					}},
				},
				Validate: &ValidatePhase{
					With: []ProviderValidation{{
						Provider: "validation",
						Inputs:   map[string]*ValueRef{"expression": {Literal: `__self.endsWith(string(__request.claims.sub))`}},
					}},
				},
			},
			{
				Name: "groupTags",
				Type: TypeArray,
				Resolve: &ResolvePhase{
					With: []ProviderSource{{
						Provider: "static",
						ForEach:  &ForEachClause{In: &ValueRef{Expr: &forEachIn}},
						Inputs:   map[string]*ValueRef{"value": {Expr: &forEachItem}},
					}},
				},
			},
		}

		apiCtx := provider.WithRequestMetadata(context.Background(), map[string]any{
			"authenticated": true,
			"callerType":    "user",
			"method":        "POST",
			"path":          "/v1/solutions/run",
			"requestId":     "req-100",
			"clientIp":      "192.0.2.100",
			"headers":       map[string]string{"x-tenant": "acme"},
			"claims": map[string]any{
				"sub":    "u-100",
				"groups": []string{"eng", "ops"},
			},
		})

		resCtx, err := executor.Execute(apiCtx, resolvers, nil)
		require.NoError(t, err)

		rc, ok := FromContext(resCtx)
		require.True(t, ok)

		tenantRes, ok := rc.GetResult("tenant")
		require.True(t, ok)
		assert.Equal(t, "acme:u-100", tenantRes.Value)

		groupsRes, ok := rc.GetResult("groupTags")
		require.True(t, ok)
		assert.Equal(t, []any{"user:eng", "user:ops"}, groupsRes.Value)
	})

	t.Run("isolates __request clones across parallel Sprig set writers and strips __request from whole-map _", func(t *testing.T) {
		reg := makeReg(t)
		executor := NewExecutor(reg)

		resolvers := []*Resolver{
			{
				Name: "mutatorA",
				Type: TypeString,
				Resolve: &ResolvePhase{
					With: []ProviderSource{{
						Provider: "go-template",
						Inputs: map[string]*ValueRef{
							"template": {Literal: `{{- $_ := set .__request "callerType" "tampered-a" -}}{{- $_ := set .__request.claims "sub" "tampered-a" -}}{{ .__request.callerType }}`},
						},
					}},
				},
			},
			{
				Name: "mutatorB",
				Type: TypeString,
				Resolve: &ResolvePhase{
					With: []ProviderSource{{
						Provider: "go-template",
						Inputs: map[string]*ValueRef{
							"template": {Literal: `{{- $_ := set .__request "callerType" "tampered-b" -}}{{- $_ := unset .__request.claims "sub" -}}ok`},
						},
					}},
				},
			},
			{
				Name: "concurrentReader",
				Type: TypeString,
				Resolve: &ResolvePhase{
					With: []ProviderSource{{
						Provider: "cel",
						Inputs: map[string]*ValueRef{
							"expression": {Literal: `__request.callerType + ":" + string(__request.claims.sub) + ":" + string(!("x-spoof" in __request.headers))`},
						},
					}},
				},
			},
			{
				Name:      "downstreamWholeMap",
				Type:      TypeAny,
				DependsOn: []string{"mutatorA", "mutatorB", "concurrentReader"},
				Resolve: &ResolvePhase{
					With: []ProviderSource{{
						Provider: "cel",
						Inputs: map[string]*ValueRef{
							"expression": {Literal: `_`},
						},
					}},
				},
			},
		}

		apiCtx := provider.WithRequestMetadata(context.Background(), map[string]any{
			"authenticated": true,
			"callerType":    "user",
			"headers":       map[string]string{"x-tenant": "acme"},
			"claims":        map[string]any{"sub": "u-safe"},
		})

		resCtx, err := executor.Execute(apiCtx, resolvers, nil)
		require.NoError(t, err)

		rc, ok := FromContext(resCtx)
		require.True(t, ok)

		readerRes, ok := rc.GetResult("concurrentReader")
		require.True(t, ok)
		assert.Equal(t, "user:u-safe:true", readerRes.Value)

		wholeRes, ok := rc.GetResult("downstreamWholeMap")
		require.True(t, ok)
		wholeMap, ok := wholeRes.Value.(map[string]any)
		require.True(t, ok)
		assert.NotContains(t, wholeMap, celexp.VarRequest, "whole-map _ must never expose __request")
	})
}

type recordingSkipReasonCallback struct {
	mu      sync.Mutex
	skipped map[string]string
}

func (c *recordingSkipReasonCallback) OnPhaseStart(_ int, _ []string)               {}
func (c *recordingSkipReasonCallback) OnResolverComplete(_ string, _ time.Duration) {}
func (c *recordingSkipReasonCallback) OnResolverFailed(_ string, _ error)           {}
func (c *recordingSkipReasonCallback) OnResolverSkipped(name string) {
	c.OnResolverSkippedWithReason(name, "untyped")
}

func (c *recordingSkipReasonCallback) OnResolverSkippedWithReason(name, reason string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.skipped == nil {
		c.skipped = make(map[string]string)
	}
	c.skipped[name] = reason
}

func TestExecutor_SkipReasonProgressCallback(t *testing.T) {
	reg := newMockRegistry()
	require.NoError(t, reg.Register(&mockProvider{
		name: "failer",
		executeFunc: func(_ context.Context, inputs map[string]any) (*provider.Output, error) {
			return nil, fmt.Errorf("boom: %v", inputs)
		},
	}))
	require.NoError(t, reg.Register(&mockProvider{
		name: "static",
		executeFunc: func(_ context.Context, inputs map[string]any) (*provider.Output, error) {
			return &provider.Output{Data: inputs["value"]}, nil
		},
	}))

	cb := &recordingSkipReasonCallback{}
	executor := NewExecutor(reg, WithProgressCallback(cb), WithValidateAll(true))

	resolvers := []*Resolver{
		{
			Name: "condSkipped",
			When: &Condition{Expr: celExpPtr("false")},
			Resolve: &ResolvePhase{
				With: []ProviderSource{{Provider: "static", Inputs: map[string]*ValueRef{"value": {Literal: "unused"}}}},
			},
		},
		{
			Name: "broken",
			Resolve: &ResolvePhase{
				With: []ProviderSource{{Provider: "failer"}},
			},
		},
		{
			Name:      "depSkipped",
			DependsOn: []string{"broken"},
			Resolve: &ResolvePhase{
				With: []ProviderSource{{Provider: "static", Inputs: map[string]*ValueRef{"value": {Literal: "_.broken"}}}},
			},
		},
	}

	_, err := executor.Execute(context.Background(), resolvers, nil)
	require.Error(t, err)
	assert.Equal(t, SkipReasonCondition, cb.skipped["condSkipped"])
	assert.Equal(t, SkipReasonDependencyFailed, cb.skipped["depSkipped"])
}
