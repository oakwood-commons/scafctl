// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package action

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/oakwood-commons/scafctl/pkg/celexp"
	"github.com/oakwood-commons/scafctl/pkg/duration"
	"github.com/oakwood-commons/scafctl/pkg/fingerprint"
	"github.com/oakwood-commons/scafctl/pkg/gotmpl"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/schemahelper"
	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/oakwood-commons/scafctl/pkg/runmode"
	"github.com/oakwood-commons/scafctl/pkg/spec"
	"github.com/oakwood-commons/scafctl/pkg/state"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func TestNewExecutor(t *testing.T) {
	t.Run("default options", func(t *testing.T) {
		executor := NewExecutor()
		assert.NotNil(t, executor)
		assert.NotNil(t, executor.actionContext)
		assert.Equal(t, 30*time.Second, executor.gracePeriod)
		assert.Equal(t, 5*time.Minute, executor.defaultTimeout)

		cwd, _ := os.Getwd()
		assert.Equal(t, cwd, executor.cwd)
	})

	t.Run("with options", func(t *testing.T) {
		registry := newExecMockRegistry()
		callback := &recordingProgressCallback{}
		resolverData := map[string]any{"key": "value"}

		executor := NewExecutor(
			WithRegistry(registry),
			WithResolverData(resolverData),
			WithProgressCallback(callback),
			WithMaxConcurrency(4),
			WithGracePeriod(10*time.Second),
			WithDefaultTimeout(2*time.Minute),
		)

		assert.Equal(t, registry, executor.registry)
		assert.Equal(t, resolverData, executor.resolverData)
		assert.Equal(t, callback, executor.progressCallback)
		assert.Equal(t, 4, executor.maxConcurrency)
		assert.Equal(t, 10*time.Second, executor.gracePeriod)
		assert.Equal(t, 2*time.Minute, executor.defaultTimeout)
	})

	t.Run("WithCwd overrides default", func(t *testing.T) {
		executor := NewExecutor(WithCwd("/custom/dir"))
		assert.Equal(t, "/custom/dir", executor.cwd)
	})
}

func TestExecutor_BuildAdditionalVars(t *testing.T) {
	t.Run("includes __cwd", func(t *testing.T) {
		executor := NewExecutor(WithCwd("/test/cwd"))
		vars := executor.buildAdditionalVars(nil)

		assert.Equal(t, "/test/cwd", vars["__cwd"])
		assert.Contains(t, vars, "__actions")
	})

	t.Run("includes __cwd alongside aliases", func(t *testing.T) {
		executor := NewExecutor(WithCwd("/project/root"))
		executor.actionContext.MarkSucceeded("step1", map[string]any{"output": "val"})

		aliases := map[string]string{"s1": "step1"}
		vars := executor.buildAdditionalVars(aliases)

		assert.Equal(t, "/project/root", vars["__cwd"])
		assert.Contains(t, vars, "__actions")
		assert.Contains(t, vars, "s1")
	})

	t.Run("__cwd is empty when not set", func(t *testing.T) {
		executor := &Executor{
			actionContext: NewContext(),
		}
		vars := executor.buildAdditionalVars(nil)

		assert.Equal(t, "", vars["__cwd"])
	})
}

func TestExecutor_Execute_NilWorkflow(t *testing.T) {
	executor := NewExecutor()
	result, err := executor.Execute(context.Background(), nil)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "workflow cannot be nil")
	assert.Nil(t, result)
}

func TestExecutor_Execute_EmptyWorkflow(t *testing.T) {
	executor := NewExecutor()
	result, err := executor.Execute(context.Background(), &Workflow{})

	require.NoError(t, err)
	assert.NotNil(t, result)
	assert.Equal(t, ExecutionSucceeded, result.FinalStatus)
	assert.Empty(t, result.FailedActions)
	assert.Empty(t, result.SkippedActions)
}

func TestExecutor_Execute_SingleAction(t *testing.T) {
	registry := newExecMockRegistry()
	registry.register(&execMockProvider{
		name: "test-provider",
		execute: func(_ context.Context, _ any) (*provider.Output, error) {
			return &provider.Output{Data: map[string]any{"result": "success"}}, nil
		},
	})

	executor := NewExecutor(
		WithRegistry(registry),
		WithDefaultTimeout(5*time.Second),
	)

	workflow := &Workflow{
		Actions: map[string]*Action{
			"test-action": {
				Provider: "test-provider",
			},
		},
	}

	result, err := executor.Execute(context.Background(), workflow)

	require.NoError(t, err)
	assert.Equal(t, ExecutionSucceeded, result.FinalStatus)
	assert.Len(t, result.Actions, 1)
	assert.Contains(t, result.Actions, "test-action")
	assert.Equal(t, StatusSucceeded, result.Actions["test-action"].Status)
}

func TestExecutor_Execute_InstallsResolverContext(t *testing.T) {
	var gotResolverCtx map[string]any
	var gotOK bool

	registry := newExecMockRegistry()
	registry.register(&execMockProvider{
		name: "ctx-provider",
		execute: func(ctx context.Context, _ any) (*provider.Output, error) {
			gotResolverCtx, gotOK = provider.ResolverContextFromContext(ctx)
			return &provider.Output{Data: map[string]any{"success": true}}, nil
		},
	})

	executor := NewExecutor(
		WithRegistry(registry),
		WithResolverData(map[string]any{"environment": "prod"}),
		WithDefaultTimeout(5*time.Second),
	)

	workflow := &Workflow{
		Actions: map[string]*Action{
			"ctx-action": {
				Provider: "ctx-provider",
			},
		},
	}

	result, err := executor.Execute(context.Background(), workflow)

	require.NoError(t, err)
	assert.Equal(t, ExecutionSucceeded, result.FinalStatus)
	require.True(t, gotOK, "provider should receive resolver context for a regular action")
	assert.Equal(t, "prod", gotResolverCtx["environment"])
}

func TestExecutor_Execute_ActionChain(t *testing.T) {
	executionOrder := make([]string, 0)
	var mu sync.Mutex

	registry := newExecMockRegistry()
	registry.register(&execMockProvider{
		name: "test-provider",
		execute: func(_ context.Context, input any) (*provider.Output, error) {
			// Extract action name from inputs for tracking
			inputs, ok := input.(map[string]any)
			if ok {
				if name, exists := inputs["name"]; exists {
					mu.Lock()
					executionOrder = append(executionOrder, name.(string))
					mu.Unlock()
				}
			}
			return &provider.Output{Data: map[string]any{"done": true}}, nil
		},
	})

	executor := NewExecutor(
		WithRegistry(registry),
		WithDefaultTimeout(5*time.Second),
	)

	workflow := &Workflow{
		Actions: map[string]*Action{
			"action-a": {
				Provider: "test-provider",
				Inputs: map[string]*spec.ValueRef{
					"name": {Literal: "action-a"},
				},
			},
			"action-b": {
				Provider:  "test-provider",
				DependsOn: []string{"action-a"},
				Inputs: map[string]*spec.ValueRef{
					"name": {Literal: "action-b"},
				},
			},
			"action-c": {
				Provider:  "test-provider",
				DependsOn: []string{"action-b"},
				Inputs: map[string]*spec.ValueRef{
					"name": {Literal: "action-c"},
				},
			},
		},
	}

	result, err := executor.Execute(context.Background(), workflow)

	require.NoError(t, err)
	assert.Equal(t, ExecutionSucceeded, result.FinalStatus)
	assert.Len(t, result.Actions, 3)

	// Verify execution order (a before b before c)
	mu.Lock()
	defer mu.Unlock()
	require.Len(t, executionOrder, 3)
	assert.Equal(t, "action-a", executionOrder[0])
	assert.Equal(t, "action-b", executionOrder[1])
	assert.Equal(t, "action-c", executionOrder[2])
}

func TestExecutor_Execute_ParallelActions(t *testing.T) {
	started := make(chan string, 3)
	done := make(chan struct{})

	registry := newExecMockRegistry()
	registry.register(&execMockProvider{
		name: "test-provider",
		execute: func(_ context.Context, input any) (*provider.Output, error) {
			inputs, ok := input.(map[string]any)
			if ok {
				if name, exists := inputs["name"]; exists {
					started <- name.(string)
				}
			}
			<-done // Wait until test signals completion
			return &provider.Output{Data: map[string]any{"done": true}}, nil
		},
	})

	executor := NewExecutor(
		WithRegistry(registry),
		WithDefaultTimeout(5*time.Second),
	)

	workflow := &Workflow{
		Actions: map[string]*Action{
			"action-a": {
				Provider: "test-provider",
				Inputs: map[string]*spec.ValueRef{
					"name": {Literal: "action-a"},
				},
			},
			"action-b": {
				Provider: "test-provider",
				Inputs: map[string]*spec.ValueRef{
					"name": {Literal: "action-b"},
				},
			},
			"action-c": {
				Provider: "test-provider",
				Inputs: map[string]*spec.ValueRef{
					"name": {Literal: "action-c"},
				},
			},
		},
	}

	// Start execution in goroutine
	resultChan := make(chan *ExecutionResult)
	errChan := make(chan error)
	go func() {
		result, err := executor.Execute(context.Background(), workflow)
		if err != nil {
			errChan <- err
			return
		}
		resultChan <- result
	}()

	// Wait for all actions to start
	startedActions := make(map[string]bool)
	for i := 0; i < 3; i++ {
		select {
		case name := <-started:
			startedActions[name] = true
		case <-time.After(2 * time.Second):
			t.Fatal("timeout waiting for actions to start")
		}
	}

	// Verify all started concurrently
	assert.True(t, startedActions["action-a"])
	assert.True(t, startedActions["action-b"])
	assert.True(t, startedActions["action-c"])

	// Signal completion
	close(done)

	// Wait for result
	select {
	case result := <-resultChan:
		assert.Equal(t, ExecutionSucceeded, result.FinalStatus)
	case err := <-errChan:
		t.Fatalf("unexpected error: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for execution to complete")
	}
}

func TestExecutor_Execute_ActionFailure(t *testing.T) {
	registry := newExecMockRegistry()
	registry.register(&execMockProvider{
		name: "test-provider",
		execute: func(_ context.Context, input any) (*provider.Output, error) {
			inputs, _ := input.(map[string]any)
			if name, ok := inputs["name"]; ok && name == "fail-action" {
				return nil, errors.New("intentional failure")
			}
			return &provider.Output{Data: map[string]any{"done": true}}, nil
		},
	})

	executor := NewExecutor(
		WithRegistry(registry),
		WithDefaultTimeout(5*time.Second),
	)

	workflow := &Workflow{
		Actions: map[string]*Action{
			"fail-action": {
				Provider: "test-provider",
				Inputs: map[string]*spec.ValueRef{
					"name": {Literal: "fail-action"},
				},
			},
		},
	}

	result, err := executor.Execute(context.Background(), workflow)

	require.Error(t, err)
	assert.Equal(t, ExecutionFailed, result.FinalStatus)
	assert.Contains(t, result.FailedActions, "fail-action")
}

func TestExecutor_Execute_OnErrorContinue(t *testing.T) {
	registry := newExecMockRegistry()
	registry.register(&execMockProvider{
		name: "test-provider",
		execute: func(_ context.Context, input any) (*provider.Output, error) {
			inputs, _ := input.(map[string]any)
			if name, ok := inputs["name"]; ok && name == "fail-action" {
				return nil, errors.New("intentional failure")
			}
			return &provider.Output{Data: map[string]any{"done": true}}, nil
		},
	})

	executor := NewExecutor(
		WithRegistry(registry),
		WithDefaultTimeout(5*time.Second),
	)

	workflow := &Workflow{
		Actions: map[string]*Action{
			"fail-action": {
				Provider: "test-provider",
				OnError:  spec.OnErrorContinue,
				Inputs: map[string]*spec.ValueRef{
					"name": {Literal: "fail-action"},
				},
			},
			"success-action": {
				Provider: "test-provider",
				Inputs: map[string]*spec.ValueRef{
					"name": {Literal: "success-action"},
				},
			},
		},
	}

	result, err := executor.Execute(context.Background(), workflow)

	require.NoError(t, err)
	assert.Equal(t, ExecutionPartialSuccess, result.FinalStatus)
	assert.Contains(t, result.FailedActions, "fail-action")
	assert.Equal(t, StatusSucceeded, result.Actions["success-action"].Status)
}

func TestExecutor_Execute_ContinueOnErrorDecisionErrorSurfaced(t *testing.T) {
	registry := newExecMockRegistry()
	registry.register(&execMockProvider{
		name: "test-provider",
		execute: func(_ context.Context, _ any) (*provider.Output, error) {
			return nil, errors.New("intentional failure")
		},
	})

	executor := NewExecutor(
		WithRegistry(registry),
		WithDefaultTimeout(5*time.Second),
	)

	// continueOnError evaluates to a non-boolean, so the decision itself
	// errors. That decision error must be surfaced rather than swallowed.
	badExpr := celexp.Expression(`"not-a-bool"`)

	workflow := &Workflow{
		Actions: map[string]*Action{
			"fail-action": {
				Provider:        "test-provider",
				ContinueOnError: &spec.Condition{Expr: &badExpr},
				Inputs: map[string]*spec.ValueRef{
					"name": {Literal: "fail-action"},
				},
			},
		},
	}

	result, err := executor.Execute(context.Background(), workflow)

	require.Error(t, err)
	assert.Equal(t, ExecutionFailed, result.FinalStatus)
	// The original action error must remain visible...
	assert.ErrorContains(t, err, "intentional failure")
	// ...and the continueOnError decision error must be surfaced too.
	assert.ErrorContains(t, err, "continueOnError condition must evaluate to boolean")
}

// TestExecutor_Execute_ContinueOnErrorSucceededActionNotGated guards against a
// regression where the phase-level continuation check consulted
// continueOnError for actions that did NOT fail. A successful action whose
// continueOnError expression references __error would fail to evaluate (the
// variable is unbound) and wrongly abort subsequent phases. Successful actions
// must be ignored by the continuation check.
func TestExecutor_Execute_ContinueOnErrorSucceededActionNotGated(t *testing.T) {
	registry := newExecMockRegistry()
	registry.register(&execMockProvider{
		name: "test-provider",
		execute: func(ctx context.Context, input any) (*provider.Output, error) {
			inputs, _ := input.(map[string]any)
			name, _ := inputs["name"].(string)
			if name == "slow" {
				// Block until the action times out.
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-time.After(5 * time.Second):
					return &provider.Output{Data: map[string]any{"done": true}}, nil
				}
			}
			return &provider.Output{Data: map[string]any{"done": true}}, nil
		},
	})

	executor := NewExecutor(WithRegistry(registry))

	timeout := duration.New(50 * time.Millisecond)
	// "slow" times out but tolerates it; "fast" succeeds but its
	// continueOnError references __error, which is only valid when the action
	// actually failed.
	tolerate := celexp.Expression("true")
	refError := celexp.Expression(`__error.message != ""`)

	workflow := &Workflow{
		Actions: map[string]*Action{
			"slow": {
				Provider:        "test-provider",
				Timeout:         &timeout,
				ContinueOnError: &spec.Condition{Expr: &tolerate},
				Inputs: map[string]*spec.ValueRef{
					"name": {Literal: "slow"},
				},
			},
			"fast": {
				Provider:        "test-provider",
				ContinueOnError: &spec.Condition{Expr: &refError},
				Inputs: map[string]*spec.ValueRef{
					"name": {Literal: "fast"},
				},
			},
			"downstream": {
				Provider:  "test-provider",
				DependsOn: []string{"fast"},
				Inputs: map[string]*spec.ValueRef{
					"name": {Literal: "downstream"},
				},
			},
		},
	}

	result, err := executor.Execute(context.Background(), workflow)
	require.NoError(t, err)

	// "slow" timed out, "fast" succeeded, and because "fast" did not fail its
	// continueOnError must not be consulted -- so the downstream phase runs.
	assert.Equal(t, StatusTimeout, result.Actions["slow"].Status)
	assert.Equal(t, StatusSucceeded, result.Actions["fast"].Status)
	assert.Equal(t, StatusSucceeded, result.Actions["downstream"].Status)
}

func TestExecutor_Execute_DependencyFailure(t *testing.T) {
	registry := newExecMockRegistry()
	registry.register(&execMockProvider{
		name: "test-provider",
		execute: func(_ context.Context, input any) (*provider.Output, error) {
			inputs, _ := input.(map[string]any)
			if name, ok := inputs["name"]; ok && name == "fail-action" {
				return nil, errors.New("intentional failure")
			}
			return &provider.Output{Data: map[string]any{"done": true}}, nil
		},
	})

	executor := NewExecutor(
		WithRegistry(registry),
		WithDefaultTimeout(5*time.Second),
	)

	workflow := &Workflow{
		Actions: map[string]*Action{
			"fail-action": {
				Provider: "test-provider",
				OnError:  spec.OnErrorContinue, // Allow execution to continue
				Inputs: map[string]*spec.ValueRef{
					"name": {Literal: "fail-action"},
				},
			},
			"dependent-action": {
				Provider:  "test-provider",
				DependsOn: []string{"fail-action"},
				Inputs: map[string]*spec.ValueRef{
					"name": {Literal: "dependent-action"},
				},
			},
		},
	}

	result, err := executor.Execute(context.Background(), workflow)

	require.NoError(t, err)
	assert.Contains(t, result.FailedActions, "fail-action")
	assert.Contains(t, result.SkippedActions, "dependent-action")
	assert.Equal(t, StatusSkipped, result.Actions["dependent-action"].Status)
	assert.Equal(t, SkipReasonDependencyFailed, result.Actions["dependent-action"].SkipReason)
}

func TestExecutor_Execute_Timeout(t *testing.T) {
	registry := newExecMockRegistry()
	registry.register(&execMockProvider{
		name: "test-provider",
		execute: func(ctx context.Context, _ any) (*provider.Output, error) {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(5 * time.Second):
				return &provider.Output{Data: map[string]any{"done": true}}, nil
			}
		},
	})

	timeout := duration.New(100 * time.Millisecond)
	executor := NewExecutor(
		WithRegistry(registry),
	)

	workflow := &Workflow{
		Actions: map[string]*Action{
			"timeout-action": {
				Provider: "test-provider",
				Timeout:  &timeout,
			},
		},
	}

	result, err := executor.Execute(context.Background(), workflow)

	require.Error(t, err)
	assert.Equal(t, ExecutionFailed, result.FinalStatus)
	assert.Equal(t, StatusTimeout, result.Actions["timeout-action"].Status)
}

func TestExecutor_Execute_Cancellation(t *testing.T) {
	started := make(chan struct{})

	registry := newExecMockRegistry()
	registry.register(&execMockProvider{
		name: "test-provider",
		execute: func(ctx context.Context, _ any) (*provider.Output, error) {
			close(started)
			<-ctx.Done()
			return nil, ctx.Err()
		},
	})

	executor := NewExecutor(
		WithRegistry(registry),
		WithDefaultTimeout(30*time.Second),
	)

	workflow := &Workflow{
		Actions: map[string]*Action{
			"long-action": {
				Provider: "test-provider",
			},
		},
	}

	ctx, cancel := context.WithCancel(context.Background())

	// Start execution
	resultChan := make(chan *ExecutionResult)
	errChan := make(chan error)
	go func() {
		result, err := executor.Execute(ctx, workflow)
		if err != nil {
			errChan <- err
		}
		resultChan <- result
	}()

	// Wait for action to start, then cancel
	<-started
	cancel()

	// Wait for result
	select {
	case result := <-resultChan:
		assert.Equal(t, ExecutionCancelled, result.FinalStatus)
	case <-errChan:
		// Error is expected
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for cancellation")
	}
}

func TestExecutor_Execute_Finally(t *testing.T) {
	executionOrder := make([]string, 0)
	var mu sync.Mutex

	registry := newExecMockRegistry()
	registry.register(&execMockProvider{
		name: "test-provider",
		execute: func(_ context.Context, input any) (*provider.Output, error) {
			inputs, ok := input.(map[string]any)
			if ok {
				if name, exists := inputs["name"]; exists {
					mu.Lock()
					executionOrder = append(executionOrder, name.(string))
					mu.Unlock()
				}
			}
			return &provider.Output{Data: map[string]any{"done": true}}, nil
		},
	})

	executor := NewExecutor(
		WithRegistry(registry),
		WithDefaultTimeout(5*time.Second),
	)

	workflow := &Workflow{
		Actions: map[string]*Action{
			"main-action": {
				Provider: "test-provider",
				Inputs: map[string]*spec.ValueRef{
					"name": {Literal: "main-action"},
				},
			},
		},
		Finally: map[string]*Action{
			"cleanup-action": {
				Provider: "test-provider",
				Inputs: map[string]*spec.ValueRef{
					"name": {Literal: "cleanup-action"},
				},
			},
		},
	}

	result, err := executor.Execute(context.Background(), workflow)

	require.NoError(t, err)
	assert.Equal(t, ExecutionSucceeded, result.FinalStatus)

	mu.Lock()
	defer mu.Unlock()
	require.Len(t, executionOrder, 2)
	assert.Equal(t, "main-action", executionOrder[0])
	assert.Equal(t, "cleanup-action", executionOrder[1])
}

func TestExecutor_Execute_FinallyRunsAfterFailure(t *testing.T) {
	finallyExecuted := false

	registry := newExecMockRegistry()
	registry.register(&execMockProvider{
		name: "test-provider",
		execute: func(_ context.Context, input any) (*provider.Output, error) {
			inputs, _ := input.(map[string]any)
			if name, ok := inputs["name"]; ok {
				if name == "cleanup" {
					finallyExecuted = true
				}
				if name == "fail-action" {
					return nil, errors.New("intentional failure")
				}
			}
			return &provider.Output{Data: map[string]any{"done": true}}, nil
		},
	})

	executor := NewExecutor(
		WithRegistry(registry),
		WithDefaultTimeout(5*time.Second),
	)

	workflow := &Workflow{
		Actions: map[string]*Action{
			"fail-action": {
				Provider: "test-provider",
				Inputs: map[string]*spec.ValueRef{
					"name": {Literal: "fail-action"},
				},
			},
		},
		Finally: map[string]*Action{
			"cleanup": {
				Provider: "test-provider",
				Inputs: map[string]*spec.ValueRef{
					"name": {Literal: "cleanup"},
				},
			},
		},
	}

	result, _ := executor.Execute(context.Background(), workflow)

	assert.True(t, finallyExecuted, "finally section should execute after failure")
	assert.Equal(t, ExecutionFailed, result.FinalStatus)
}

func TestExecutor_Execute_ProgressCallback(t *testing.T) {
	registry := newExecMockRegistry()
	registry.register(&execMockProvider{
		name: "test-provider",
		execute: func(_ context.Context, _ any) (*provider.Output, error) {
			return &provider.Output{Data: map[string]any{"done": true}}, nil
		},
	})

	callback := &recordingProgressCallback{}

	executor := NewExecutor(
		WithRegistry(registry),
		WithDefaultTimeout(5*time.Second),
		WithProgressCallback(callback),
	)

	workflow := &Workflow{
		Actions: map[string]*Action{
			"test-action": {
				Provider: "test-provider",
			},
		},
	}

	result, err := executor.Execute(context.Background(), workflow)

	require.NoError(t, err)
	assert.Equal(t, ExecutionSucceeded, result.FinalStatus)

	// Verify callbacks were called
	assert.Contains(t, callback.events, "phase_start:0")
	assert.Contains(t, callback.events, "action_start:test-action")
	assert.Contains(t, callback.events, "action_complete:test-action")
	assert.Contains(t, callback.events, "phase_complete:0")
}

func TestExecutor_Execute_Retry(t *testing.T) {
	attempts := 0
	registry := newExecMockRegistry()
	registry.register(&execMockProvider{
		name: "test-provider",
		execute: func(_ context.Context, _ any) (*provider.Output, error) {
			attempts++
			if attempts < 3 {
				return nil, errors.New("transient error")
			}
			return &provider.Output{Data: map[string]any{"done": true}}, nil
		},
	})

	tenMillis := duration.New(10 * time.Millisecond)
	executor := NewExecutor(
		WithRegistry(registry),
		WithDefaultTimeout(5*time.Second),
	)

	workflow := &Workflow{
		Actions: map[string]*Action{
			"retry-action": {
				Provider: "test-provider",
				Retry: &RetryConfig{
					MaxAttempts:  5,
					Backoff:      BackoffFixed,
					InitialDelay: &tenMillis,
				},
			},
		},
	}

	result, err := executor.Execute(context.Background(), workflow)

	require.NoError(t, err)
	assert.Equal(t, ExecutionSucceeded, result.FinalStatus)
	assert.Equal(t, 3, attempts)
}

func TestExecutor_Execute_MaxConcurrency(t *testing.T) {
	maxConcurrent := 0
	currentConcurrent := 0
	var mu sync.Mutex

	registry := newExecMockRegistry()
	registry.register(&execMockProvider{
		name: "test-provider",
		execute: func(_ context.Context, _ any) (*provider.Output, error) {
			mu.Lock()
			currentConcurrent++
			if currentConcurrent > maxConcurrent {
				maxConcurrent = currentConcurrent
			}
			mu.Unlock()

			time.Sleep(50 * time.Millisecond)

			mu.Lock()
			currentConcurrent--
			mu.Unlock()

			return &provider.Output{Data: map[string]any{"done": true}}, nil
		},
	})

	executor := NewExecutor(
		WithRegistry(registry),
		WithDefaultTimeout(5*time.Second),
		WithMaxConcurrency(2),
	)

	workflow := &Workflow{
		Actions: map[string]*Action{
			"action-a": {Provider: "test-provider"},
			"action-b": {Provider: "test-provider"},
			"action-c": {Provider: "test-provider"},
			"action-d": {Provider: "test-provider"},
		},
	}

	result, err := executor.Execute(context.Background(), workflow)

	require.NoError(t, err)
	assert.Equal(t, ExecutionSucceeded, result.FinalStatus)
	assert.LessOrEqual(t, maxConcurrent, 2, "should not exceed max concurrency")
}

func TestExecutor_Reset(t *testing.T) {
	executor := NewExecutor()

	// Add some state
	executor.actionContext.MarkSucceeded("test", map[string]any{"done": true})
	assert.Equal(t, 1, executor.actionContext.ActionCount())

	// Reset
	executor.Reset()
	assert.Equal(t, 0, executor.actionContext.ActionCount())
}

func TestExecutionResult_Duration(t *testing.T) {
	start := time.Now()
	end := start.Add(5 * time.Second)

	result := &ExecutionResult{
		StartTime: start,
		EndTime:   end,
	}

	assert.Equal(t, 5*time.Second, result.Duration())
}

func TestNoOpProgressCallback(t *testing.T) {
	callback := NoOpProgressCallback{}

	// All methods should be callable without panic
	callback.OnActionStart("test", "")
	callback.OnActionComplete("test", nil)
	callback.OnActionFailed("test", nil)
	callback.OnActionSkipped("test", "reason")
	callback.OnActionTimeout("test", time.Second)
	callback.OnActionCancelled("test")
	callback.OnRetryAttempt("test", 1, 3, nil)
	callback.OnForEachProgress("test", 1, 10)
	callback.OnPhaseStart(0, nil)
	callback.OnPhaseComplete(0)
	callback.OnFinallyStart()
	callback.OnFinallyComplete()
}

// Mock types for testing

type execMockRegistry struct {
	mu        sync.RWMutex
	providers map[string]provider.Provider
}

func newExecMockRegistry() *execMockRegistry {
	return &execMockRegistry{
		providers: make(map[string]provider.Provider),
	}
}

func (r *execMockRegistry) register(p provider.Provider) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.providers[p.Descriptor().Name] = p
}

func (r *execMockRegistry) Get(name string) (provider.Provider, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	p, ok := r.providers[name]
	return p, ok
}

func (r *execMockRegistry) Has(name string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	_, ok := r.providers[name]
	return ok
}

type execMockProvider struct {
	name    string
	execute func(ctx context.Context, input any) (*provider.Output, error)
}

func (p *execMockProvider) Descriptor() *provider.Descriptor {
	return &provider.Descriptor{
		Name:        p.name,
		APIVersion:  "v1",
		Version:     semver.MustParse("1.0.0"),
		Description: "Mock provider for testing",
		Schema: schemahelper.ObjectSchema(nil, map[string]*jsonschema.Schema{
			"name": schemahelper.StringProp("Test input"),
		}),
		OutputSchemas: map[provider.Capability]*jsonschema.Schema{
			provider.CapabilityAction: schemahelper.ObjectSchema([]string{"success"}, map[string]*jsonschema.Schema{
				"success": schemahelper.BoolProp("Whether action succeeded"),
			}),
		},
		Capabilities: []provider.Capability{provider.CapabilityAction},
	}
}

func (p *execMockProvider) Execute(ctx context.Context, input any) (*provider.Output, error) {
	if p.execute != nil {
		return p.execute(ctx, input)
	}
	return &provider.Output{Data: map[string]any{"success": true}}, nil
}

type recordingProgressCallback struct {
	mu     sync.Mutex
	events []string
}

func (c *recordingProgressCallback) OnActionStart(name, _ string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events = append(c.events, "action_start:"+name)
}

func (c *recordingProgressCallback) OnActionComplete(name string, _ any) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events = append(c.events, "action_complete:"+name)
}

func (c *recordingProgressCallback) OnActionFailed(name string, _ error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events = append(c.events, "action_failed:"+name)
}

func (c *recordingProgressCallback) OnActionSkipped(name, reason string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events = append(c.events, "action_skipped:"+name+":"+reason)
}

func (c *recordingProgressCallback) OnActionTimeout(name string, _ time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events = append(c.events, "action_timeout:"+name)
}

func (c *recordingProgressCallback) OnActionCancelled(name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events = append(c.events, "action_cancelled:"+name)
}

func (c *recordingProgressCallback) OnRetryAttempt(name string, attempt, maxAttempts int, _ error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events = append(c.events, "retry:"+name)
	_ = attempt
	_ = maxAttempts
}

func (c *recordingProgressCallback) OnForEachProgress(name string, completed, total int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events = append(c.events, "foreach_progress:"+name)
	_ = completed
	_ = total
}

func (c *recordingProgressCallback) OnPhaseStart(phase int, _ []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events = append(c.events, "phase_start:"+string(rune('0'+phase)))
}

func (c *recordingProgressCallback) OnPhaseComplete(phase int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events = append(c.events, "phase_complete:"+string(rune('0'+phase)))
}

func (c *recordingProgressCallback) OnFinallyStart() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events = append(c.events, "finally_start")
}

func (c *recordingProgressCallback) OnFinallyComplete() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events = append(c.events, "finally_complete")
}

func TestWithIOStreams_ActionExecutor(t *testing.T) {
	streams := &provider.IOStreams{}
	e := NewExecutor(WithIOStreams(streams))
	assert.Equal(t, streams, e.ioStreams)
}

func TestExecutor_IOStreamsInjectedIntoActionContext(t *testing.T) {
	// Verify that IOStreams set on the executor are propagated to actions
	// via the provider context, so streaming providers can write output.
	var receivedStreams *provider.IOStreams
	var outBuf, errBuf bytes.Buffer

	registry := newExecMockRegistry()
	registry.register(&execMockProvider{
		name: "streaming-provider",
		execute: func(ctx context.Context, _ any) (*provider.Output, error) {
			if streams, ok := provider.IOStreamsFromContext(ctx); ok {
				receivedStreams = streams
				_, _ = streams.Out.Write([]byte("hello out"))
				_, _ = streams.ErrOut.Write([]byte("hello err"))
			}
			return &provider.Output{Data: map[string]any{"success": true}}, nil
		},
	})

	streams := &provider.IOStreams{
		Out:    &outBuf,
		ErrOut: &errBuf,
	}
	executor := NewExecutor(
		WithRegistry(registry),
		WithIOStreams(streams),
		WithDefaultTimeout(5*time.Second),
	)

	workflow := &Workflow{
		Actions: map[string]*Action{
			"stream-action": {
				Provider: "streaming-provider",
			},
		},
	}

	result, err := executor.Execute(context.Background(), workflow)
	require.NoError(t, err)
	assert.Equal(t, ExecutionSucceeded, result.FinalStatus)
	require.NotNil(t, receivedStreams, "IOStreams should be injected into action context")
	assert.Equal(t, "hello out", outBuf.String(), "Action writes to Out should reach executor IOStreams.Out")
	assert.Equal(t, "hello err", errBuf.String(), "Action writes to ErrOut should reach executor IOStreams.ErrOut")
}

func TestExecutor_NoIOStreams_NilContext(t *testing.T) {
	// Verify that when no IOStreams are set on the executor,
	// actions do not receive IOStreams in their context.
	var hasStreams bool

	registry := newExecMockRegistry()
	registry.register(&execMockProvider{
		name: "check-provider",
		execute: func(ctx context.Context, _ any) (*provider.Output, error) {
			_, hasStreams = provider.IOStreamsFromContext(ctx)
			return &provider.Output{Data: map[string]any{"success": true}}, nil
		},
	})

	executor := NewExecutor(
		WithRegistry(registry),
		WithDefaultTimeout(5*time.Second),
	)

	workflow := &Workflow{
		Actions: map[string]*Action{
			"check-action": {
				Provider: "check-provider",
			},
		},
	}

	result, err := executor.Execute(context.Background(), workflow)
	require.NoError(t, err)
	assert.Equal(t, ExecutionSucceeded, result.FinalStatus)
	assert.False(t, hasStreams, "IOStreams should not be in context when not set on executor")
}

func TestExecutor_IOStreamsSharedAcrossParallelActions(t *testing.T) {
	// Verify that all parallel actions in a phase share the same IOStreams
	// when set on the executor (no per-action PrefixedWriter).
	var collectedStreams sync.Map

	registry := newExecMockRegistry()
	registry.register(&execMockProvider{
		name: "parallel-provider",
		execute: func(ctx context.Context, input any) (*provider.Output, error) {
			if streams, ok := provider.IOStreamsFromContext(ctx); ok {
				inputs := input.(map[string]any)
				name := inputs["name"].(string)
				collectedStreams.Store(name, streams)
			}
			return &provider.Output{Data: map[string]any{"success": true}}, nil
		},
	})

	streams := &provider.IOStreams{
		Out:    os.Stdout,
		ErrOut: os.Stderr,
	}
	executor := NewExecutor(
		WithRegistry(registry),
		WithIOStreams(streams),
		WithDefaultTimeout(5*time.Second),
	)

	// Two independent actions → both run in parallel in the same phase
	workflow := &Workflow{
		Actions: map[string]*Action{
			"action-1": {
				Provider: "parallel-provider",
				Inputs: map[string]*spec.ValueRef{
					"name": {Literal: "action-1"},
				},
			},
			"action-2": {
				Provider: "parallel-provider",
				Inputs: map[string]*spec.ValueRef{
					"name": {Literal: "action-2"},
				},
			},
		},
	}

	result, err := executor.Execute(context.Background(), workflow)
	require.NoError(t, err)
	assert.Equal(t, ExecutionSucceeded, result.FinalStatus)

	// Both actions should have received the same IOStreams pointer
	s1, ok1 := collectedStreams.Load("action-1")
	s2, ok2 := collectedStreams.Load("action-2")
	assert.True(t, ok1, "action-1 should have received IOStreams")
	assert.True(t, ok2, "action-2 should have received IOStreams")
	if ok1 && ok2 {
		assert.Same(t, s1.(*provider.IOStreams), s2.(*provider.IOStreams),
			"Parallel actions should share the same IOStreams (no PrefixedWriter)")
	}
}

func TestOptionsFromAppConfig(t *testing.T) {
	cfg := ConfigInput{
		DefaultTimeout: 5 * time.Minute,
		GracePeriod:    30 * time.Second,
		MaxConcurrency: 3,
	}
	opts := OptionsFromAppConfig(cfg)
	assert.Len(t, opts, 3)

	// Apply to executor and check
	e := NewExecutor(opts...)
	assert.Equal(t, 5*time.Minute, e.defaultTimeout)
	assert.Equal(t, 30*time.Second, e.gracePeriod)
	assert.Equal(t, 3, e.maxConcurrency)
}

func TestOptionsFromAppConfig_ZeroValues(t *testing.T) {
	cfg := ConfigInput{}
	opts := OptionsFromAppConfig(cfg)
	assert.Empty(t, opts)
}

func TestExecutor_GetContext(t *testing.T) {
	e := NewExecutor()
	ctx := e.GetContext()
	assert.NotNil(t, ctx)
	assert.Equal(t, e.actionContext, ctx)
}

func TestWithExecutionData(t *testing.T) {
	t.Parallel()

	execData := map[string]any{
		"resolvers": map[string]any{
			"myResolver": map[string]any{
				"status":   "success",
				"duration": "1.2s",
				"phase":    float64(1),
			},
		},
	}

	e := NewExecutor(WithExecutionData(execData))
	assert.Equal(t, execData, e.executionData)
}

func TestWithExecutionData_NilSafe(t *testing.T) {
	t.Parallel()

	e := NewExecutor()
	assert.Nil(t, e.executionData)

	// buildAdditionalVars should not include __execution when nil
	vars := e.buildAdditionalVars(nil)
	_, hasExecution := vars["__execution"]
	assert.False(t, hasExecution, "__execution should not be injected when executionData is nil")
}

func TestBuildAdditionalVars_InjectsExecution(t *testing.T) {
	t.Parallel()

	execData := map[string]any{
		"resolvers": map[string]any{
			"build": map[string]any{"status": "success"},
		},
	}

	e := NewExecutor(WithExecutionData(execData))
	vars := e.buildAdditionalVars(nil)

	execution, ok := vars["__execution"]
	assert.True(t, ok, "__execution should be present when executionData is set")
	assert.Equal(t, execData, execution)
}

func TestBuildAdditionalVars_ExecutionDoesNotOverrideActions(t *testing.T) {
	t.Parallel()

	execData := map[string]any{"resolvers": map[string]any{}}

	e := NewExecutor(WithExecutionData(execData))
	vars := e.buildAdditionalVars(nil)

	// both __actions and __execution must coexist
	_, hasActions := vars["__actions"]
	_, hasExecution := vars["__execution"]
	assert.True(t, hasActions)
	assert.True(t, hasExecution)
}

func TestExecutor_Execute_FingerprintSkip(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	require.NoError(t, os.WriteFile(dir+"/main.go", []byte("package main"), 0o644))

	executed := false
	registry := newExecMockRegistry()
	registry.register(&execMockProvider{
		name: "test-provider",
		execute: func(_ context.Context, _ any) (*provider.Output, error) {
			executed = true
			return &provider.Output{Data: map[string]any{"result": "built"}}, nil
		},
	})

	// nil state = first run, always stale → action should execute
	fpChecker := fingerprint.NewChecker(nil)
	executor := NewExecutor(
		WithRegistry(registry),
		WithFingerprintChecker(fpChecker),
		WithCwd(dir),
		WithDefaultTimeout(5*time.Second),
	)

	workflow := &Workflow{
		Actions: map[string]*Action{
			"build": {
				Provider: "test-provider",
				Sources:  []string{"*.go"},
			},
		},
	}

	result, err := executor.Execute(context.Background(), workflow)
	require.NoError(t, err)
	assert.True(t, executed)
	assert.Equal(t, StatusSucceeded, result.Actions["build"].Status)
}

func TestExecutor_Execute_FingerprintUpToDate(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	require.NoError(t, os.WriteFile(dir+"/main.go", []byte("package main"), 0o644))

	execCount := 0
	registry := newExecMockRegistry()
	registry.register(&execMockProvider{
		name: "test-provider",
		execute: func(_ context.Context, _ any) (*provider.Output, error) {
			execCount++
			return &provider.Output{Data: map[string]any{"result": "built"}}, nil
		},
	})

	stateData := state.NewData()
	fpChecker := fingerprint.NewChecker(stateData)

	// First execution: should run (first run)
	executor := NewExecutor(
		WithRegistry(registry),
		WithFingerprintChecker(fpChecker),
		WithCwd(dir),
		WithDefaultTimeout(5*time.Second),
	)

	workflow := &Workflow{
		Actions: map[string]*Action{
			"build": {
				Provider: "test-provider",
				Sources:  []string{"*.go"},
			},
		},
	}

	_, err := executor.Execute(context.Background(), workflow)
	require.NoError(t, err)
	assert.Equal(t, 1, execCount)

	// Second execution: should skip (up-to-date)
	executor2 := NewExecutor(
		WithRegistry(registry),
		WithFingerprintChecker(fpChecker),
		WithCwd(dir),
		WithDefaultTimeout(5*time.Second),
	)

	result, err := executor2.Execute(context.Background(), workflow)
	require.NoError(t, err)
	assert.Equal(t, 1, execCount) // NOT incremented
	assert.Equal(t, StatusSkipped, result.Actions["build"].Status)
	assert.Equal(t, SkipReasonUpToDate, result.Actions["build"].SkipReason)
}

// Regression for #522: an action whose sources include a glob that matches no
// files (e.g. a typo or a not-yet-created file) must still be fingerprinted on
// its remaining sources -- it must NOT re-run on every invocation.
func TestExecutor_Execute_FingerprintPartialMissingSource(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	require.NoError(t, os.WriteFile(dir+"/main.go", []byte("package main"), 0o644))

	execCount := 0
	registry := newExecMockRegistry()
	registry.register(&execMockProvider{
		name: "test-provider",
		execute: func(_ context.Context, _ any) (*provider.Output, error) {
			execCount++
			return &provider.Output{Data: map[string]any{"result": "built"}}, nil
		},
	})

	stateData := state.NewData()
	fpChecker := fingerprint.NewChecker(stateData)

	// One source glob matches (main.go), one references a non-existent file.
	workflow := &Workflow{
		Actions: map[string]*Action{
			"build": {
				Provider: "test-provider",
				Sources:  []string{"*.go", "NonExistentFile.txt"},
			},
		},
	}

	// First execution: runs and records a fingerprint on the matched source.
	executor := NewExecutor(
		WithRegistry(registry),
		WithFingerprintChecker(fpChecker),
		WithCwd(dir),
		WithDefaultTimeout(5*time.Second),
	)
	_, err := executor.Execute(context.Background(), workflow)
	require.NoError(t, err)
	assert.Equal(t, 1, execCount)

	// Second execution: must skip as up-to-date despite the missing source glob.
	executor2 := NewExecutor(
		WithRegistry(registry),
		WithFingerprintChecker(fpChecker),
		WithCwd(dir),
		WithDefaultTimeout(5*time.Second),
	)
	result, err := executor2.Execute(context.Background(), workflow)
	require.NoError(t, err)
	assert.Equal(t, 1, execCount, "action must not re-run when only a non-matching source glob is present")
	assert.Equal(t, StatusSkipped, result.Actions["build"].Status)
	assert.Equal(t, SkipReasonUpToDate, result.Actions["build"].SkipReason)
}

// Regression for #522: an action whose sources ALL match nothing has no
// trackable inputs, so it must re-run on every invocation (never silently
// skipped) rather than being cached on the deterministic empty-set hash.
func TestExecutor_Execute_FingerprintAllMissingSourcesAlwaysRuns(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()

	execCount := 0
	registry := newExecMockRegistry()
	registry.register(&execMockProvider{
		name: "test-provider",
		execute: func(_ context.Context, _ any) (*provider.Output, error) {
			execCount++
			return &provider.Output{Data: map[string]any{"result": "built"}}, nil
		},
	})

	stateData := state.NewData()
	fpChecker := fingerprint.NewChecker(stateData)

	workflow := &Workflow{
		Actions: map[string]*Action{
			"build": {
				Provider: "test-provider",
				Sources:  []string{"does-not-exist-a.txt", "does-not-exist-b.txt"},
			},
		},
	}

	newExec := func() *Executor {
		return NewExecutor(
			WithRegistry(registry),
			WithFingerprintChecker(fpChecker),
			WithCwd(dir),
			WithDefaultTimeout(5*time.Second),
		)
	}

	_, err := newExec().Execute(context.Background(), workflow)
	require.NoError(t, err)
	assert.Equal(t, 1, execCount)

	// Second run: must execute again (no trackable inputs => always stale).
	result, err := newExec().Execute(context.Background(), workflow)
	require.NoError(t, err)
	assert.Equal(t, 2, execCount, "action with no matching sources must re-run every time")
	assert.Equal(t, StatusSucceeded, result.Actions["build"].Status)
}

// A malformed, absolute, or path-traversing sources glob is a user/security
// error and must fail the action hard rather than fail-open into execution
// (PR #642 review: invalid patterns must not be silently ignored).
func TestExecutor_Execute_FingerprintInvalidPatternHardFails(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		pattern string
	}{
		{"absolute path", "/etc/passwd"},
		{"path traversal", "../../../etc/passwd"},
		{"malformed glob", "[invalid"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()

			execCount := 0
			registry := newExecMockRegistry()
			registry.register(&execMockProvider{
				name: "test-provider",
				execute: func(_ context.Context, _ any) (*provider.Output, error) {
					execCount++
					return &provider.Output{Data: map[string]any{"result": "built"}}, nil
				},
			})
			fpChecker := fingerprint.NewChecker(state.NewData())

			workflow := &Workflow{
				Actions: map[string]*Action{
					"build": {
						Provider: "test-provider",
						Sources:  []string{tc.pattern},
					},
				},
			}

			executor := NewExecutor(
				WithRegistry(registry),
				WithFingerprintChecker(fpChecker),
				WithCwd(dir),
				WithDefaultTimeout(5*time.Second),
			)

			result, err := executor.Execute(context.Background(), workflow)
			require.Error(t, err, "invalid pattern must fail the action")
			assert.ErrorIs(t, err, fingerprint.ErrPatternInvalid)
			assert.Equal(t, 0, execCount, "action must NOT execute when its pattern is invalid")
			if result != nil {
				assert.Equal(t, StatusFailed, result.Actions["build"].Status)
			}
		})
	}
}

func TestExecutor_Execute_FingerprintNoCache(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	require.NoError(t, os.WriteFile(dir+"/main.go", []byte("package main"), 0o644))

	execCount := 0
	registry := newExecMockRegistry()
	registry.register(&execMockProvider{
		name: "test-provider",
		execute: func(_ context.Context, _ any) (*provider.Output, error) {
			execCount++
			return &provider.Output{Data: map[string]any{"result": "built"}}, nil
		},
	})

	stateData := state.NewData()
	fpChecker := fingerprint.NewChecker(stateData)

	// First run to populate state
	executor := NewExecutor(
		WithRegistry(registry),
		WithFingerprintChecker(fpChecker),
		WithCwd(dir),
		WithDefaultTimeout(5*time.Second),
	)

	workflow := &Workflow{
		Actions: map[string]*Action{
			"build": {
				Provider: "test-provider",
				Sources:  []string{"*.go"},
			},
		},
	}

	_, err := executor.Execute(context.Background(), workflow)
	require.NoError(t, err)
	assert.Equal(t, 1, execCount)

	// Second run with --no-cache: should execute even though up-to-date
	executor2 := NewExecutor(
		WithRegistry(registry),
		WithFingerprintChecker(fpChecker),
		WithNoCache(true),
		WithCwd(dir),
		WithDefaultTimeout(5*time.Second),
	)

	_, err = executor2.Execute(context.Background(), workflow)
	require.NoError(t, err)
	assert.Equal(t, 2, execCount) // Incremented despite up-to-date
}

func TestExecutor_Execute_FingerprintInputsChanged(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	require.NoError(t, os.WriteFile(dir+"/template.tpl", []byte("hello {{ .env }}"), 0o644))

	execCount := 0
	var lastInputs any
	registry := newExecMockRegistry()
	registry.register(&execMockProvider{
		name: "test-provider",
		execute: func(_ context.Context, inputs any) (*provider.Output, error) {
			execCount++
			lastInputs = inputs
			return &provider.Output{Data: map[string]any{"result": "generated"}}, nil
		},
	})

	stateData := state.NewData()
	fpChecker := fingerprint.NewChecker(stateData)

	// First run with name=staging
	workflow1 := &Workflow{
		Actions: map[string]*Action{
			"generate": {
				Provider: "test-provider",
				Sources:  []string{"*.tpl"},
				Inputs: map[string]*spec.ValueRef{
					"name": {Literal: "staging"},
				},
			},
		},
	}

	executor := NewExecutor(
		WithRegistry(registry),
		WithFingerprintChecker(fpChecker),
		WithCwd(dir),
		WithDefaultTimeout(5*time.Second),
	)

	_, err := executor.Execute(context.Background(), workflow1)
	require.NoError(t, err)
	assert.Equal(t, 1, execCount)

	// Second run: same sources, but different input value (name=production)
	// This simulates a resolver change -- the template file hasn't changed
	// but the data feeding into it has.
	workflow2 := &Workflow{
		Actions: map[string]*Action{
			"generate": {
				Provider: "test-provider",
				Sources:  []string{"*.tpl"},
				Inputs: map[string]*spec.ValueRef{
					"name": {Literal: "production"},
				},
			},
		},
	}

	executor2 := NewExecutor(
		WithRegistry(registry),
		WithFingerprintChecker(fpChecker),
		WithCwd(dir),
		WithDefaultTimeout(5*time.Second),
	)

	_, err = executor2.Execute(context.Background(), workflow2)
	require.NoError(t, err)
	assert.Equal(t, 2, execCount) // Should re-execute due to input change

	// Verify the provider received the new inputs
	inputMap, ok := lastInputs.(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "production", inputMap["name"])

	// Third run: same inputs as second run -- should skip
	executor3 := NewExecutor(
		WithRegistry(registry),
		WithFingerprintChecker(fpChecker),
		WithCwd(dir),
		WithDefaultTimeout(5*time.Second),
	)

	result, err := executor3.Execute(context.Background(), workflow2)
	require.NoError(t, err)
	assert.Equal(t, 2, execCount) // NOT incremented
	assert.Equal(t, StatusSkipped, result.Actions["generate"].Status)
	assert.Equal(t, SkipReasonUpToDate, result.Actions["generate"].SkipReason)
}

func TestExecutor_Execute_FingerprintScopeFiles(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	require.NoError(t, os.WriteFile(dir+"/template.tpl", []byte("hello"), 0o644))

	execCount := 0
	registry := newExecMockRegistry()
	registry.register(&execMockProvider{
		name: "test-provider",
		execute: func(_ context.Context, _ any) (*provider.Output, error) {
			execCount++
			return &provider.Output{Data: map[string]any{"result": "ok"}}, nil
		},
	})

	stateData := state.NewData()
	fpChecker := fingerprint.NewChecker(stateData)

	// First run with scope: files — should execute (first run)
	workflow := &Workflow{
		Actions: map[string]*Action{
			"generate": {
				Provider: "test-provider",
				Sources:  []string{"*.tpl"},
				Fingerprint: &FingerprintConfig{
					Scope: FingerprintScopeFiles,
				},
				Inputs: map[string]*spec.ValueRef{
					"env": {Literal: "staging"},
				},
			},
		},
	}

	executor := NewExecutor(
		WithRegistry(registry),
		WithFingerprintChecker(fpChecker),
		WithCwd(dir),
		WithDefaultTimeout(5*time.Second),
	)

	_, err := executor.Execute(context.Background(), workflow)
	require.NoError(t, err)
	assert.Equal(t, 1, execCount)

	// Second run: same files, different inputs — should SKIP because scope=files
	workflow2 := &Workflow{
		Actions: map[string]*Action{
			"generate": {
				Provider: "test-provider",
				Sources:  []string{"*.tpl"},
				Fingerprint: &FingerprintConfig{
					Scope: FingerprintScopeFiles,
				},
				Inputs: map[string]*spec.ValueRef{
					"env": {Literal: "production"},
				},
			},
		},
	}

	executor2 := NewExecutor(
		WithRegistry(registry),
		WithFingerprintChecker(fpChecker),
		WithCwd(dir),
		WithDefaultTimeout(5*time.Second),
	)

	result, err := executor2.Execute(context.Background(), workflow2)
	require.NoError(t, err)
	assert.Equal(t, 1, execCount) // NOT incremented — inputs ignored
	assert.Equal(t, StatusSkipped, result.Actions["generate"].Status)
	assert.Equal(t, SkipReasonUpToDate, result.Actions["generate"].SkipReason)

	// Verify no inputs hash was stored in state
	inputsHash := fingerprint.LoadInputsHash(stateData, "generate")
	assert.Empty(t, inputsHash, "inputs hash should not be stored when scope=files")
}

func TestExecutor_Execute_FingerprintScopeAll_IsDefault(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	require.NoError(t, os.WriteFile(dir+"/template.tpl", []byte("hello"), 0o644))

	execCount := 0
	registry := newExecMockRegistry()
	registry.register(&execMockProvider{
		name: "test-provider",
		execute: func(_ context.Context, _ any) (*provider.Output, error) {
			execCount++
			return &provider.Output{Data: map[string]any{"result": "ok"}}, nil
		},
	})

	stateData := state.NewData()
	fpChecker := fingerprint.NewChecker(stateData)

	// First run with no fingerprint config (default = scope: all)
	workflow := &Workflow{
		Actions: map[string]*Action{
			"generate": {
				Provider: "test-provider",
				Sources:  []string{"*.tpl"},
				Inputs: map[string]*spec.ValueRef{
					"env": {Literal: "staging"},
				},
			},
		},
	}

	executor := NewExecutor(
		WithRegistry(registry),
		WithFingerprintChecker(fpChecker),
		WithCwd(dir),
		WithDefaultTimeout(5*time.Second),
	)

	_, err := executor.Execute(context.Background(), workflow)
	require.NoError(t, err)
	assert.Equal(t, 1, execCount)

	// Second run: same files, different inputs — should RE-EXECUTE (scope=all checks inputs)
	workflow2 := &Workflow{
		Actions: map[string]*Action{
			"generate": {
				Provider: "test-provider",
				Sources:  []string{"*.tpl"},
				Inputs: map[string]*spec.ValueRef{
					"env": {Literal: "production"},
				},
			},
		},
	}

	executor2 := NewExecutor(
		WithRegistry(registry),
		WithFingerprintChecker(fpChecker),
		WithCwd(dir),
		WithDefaultTimeout(5*time.Second),
	)

	_, err = executor2.Execute(context.Background(), workflow2)
	require.NoError(t, err)
	assert.Equal(t, 2, execCount) // Incremented — inputs changed triggers re-execution
}

func TestExecutor_Execute_FinallyPreservesContextValuesAfterCancellation(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	ctx = provider.WithOutputDirectory(ctx, "/preserved/output/dir")

	var finallyOutDir string
	var finallyHasInherited bool
	var finallyCtxErr error

	registry := newExecMockRegistry()
	registry.register(&execMockProvider{
		name: "cancel-main",
		execute: func(execCtx context.Context, _ any) (*provider.Output, error) {
			cancel()
			return nil, execCtx.Err()
		},
	})
	registry.register(&execMockProvider{
		name: "check-finally",
		execute: func(execCtx context.Context, _ any) (*provider.Output, error) {
			finallyOutDir, _ = provider.OutputDirectoryFromContext(execCtx)
			_, finallyHasInherited = InheritedExecutorConfigFromContext(execCtx)
			finallyCtxErr = execCtx.Err()
			return &provider.Output{Data: map[string]any{"ok": true}}, nil
		},
	})

	workflow := &Workflow{
		Actions: map[string]*Action{
			"main": {Provider: "cancel-main"},
		},
		Finally: map[string]*Action{
			"cleanup": {Provider: "check-finally"},
		},
	}

	executor := NewExecutor(
		WithRegistry(registry),
		WithDefaultTimeout(2*time.Second),
	)

	res, _ := executor.Execute(ctx, workflow)
	require.NotNil(t, res)
	assert.Equal(t, ExecutionCancelled, res.FinalStatus)
	assert.Equal(t, "/preserved/output/dir", finallyOutDir, "finally action must retain parent context values after cancellation")
	assert.True(t, finallyHasInherited, "finally action must retain InheritedExecutorConfig")
	assert.NoError(t, finallyCtxErr, "finally context must not be cancelled")
}

func TestExecutor_Execute_FinallyHardFailureReturnsError(t *testing.T) {
	t.Parallel()

	finallyBoom := errors.New("cleanup exploded")
	registry := newExecMockRegistry()
	registry.register(&execMockProvider{
		name: "ok-main",
		execute: func(_ context.Context, _ any) (*provider.Output, error) {
			return &provider.Output{Data: map[string]any{"ok": true}}, nil
		},
	})
	registry.register(&execMockProvider{
		name: "fail-finally",
		execute: func(_ context.Context, _ any) (*provider.Output, error) {
			return nil, finallyBoom
		},
	})

	workflow := &Workflow{
		Actions: map[string]*Action{
			"main": {Provider: "ok-main"},
		},
		Finally: map[string]*Action{
			"cleanup": {Provider: "fail-finally"},
		},
	}

	executor := NewExecutor(WithRegistry(registry))
	res, err := executor.Execute(context.Background(), workflow)
	require.Error(t, err)
	assert.ErrorIs(t, err, finallyBoom)
	require.NotNil(t, res)
	assert.Equal(t, ExecutionFailed, res.FinalStatus)
	assert.Contains(t, res.FailedActions, "cleanup")

	executor.Reset()
	assert.Nil(t, executor.activeProgress)
}

func TestExecutor_Execute_PreservesAndFlushesBufferedOutputOnFailure(t *testing.T) {
	t.Parallel()

	t.Run("flushes redacted buffered stdout and stderr before OnActionFailed and sets Streamed", func(t *testing.T) {
		t.Parallel()
		var outBuf, errBuf bytes.Buffer
		var stdoutAtFailCallback string

		registry := newExecMockRegistry()
		registry.register(&execMockProvider{
			name: "buffered-exec",
			execute: func(_ context.Context, _ any) (*provider.Output, error) {
				return &provider.Output{
					Data: map[string]any{
						"stdout":   "--- FAIL: TestAuth (token=super-secret)\n",
						"stderr":   "FAIL\tpkg/auth\t0.012s\n",
						"exitCode": 1,
					},
				}, errors.New("buffered-exec: command exited with code 1")
			},
		})

		cb := &orderCheckingCallback{
			onFail: func() {
				stdoutAtFailCallback = outBuf.String()
			},
		}

		executor := NewExecutor(
			WithRegistry(registry),
			WithProgressCallback(cb),
			WithIOStreams(&provider.IOStreams{Out: &outBuf, ErrOut: &errBuf}),
		)

		tracker := redact.NewTracker()
		tracker.Track("super-secret")
		ctx := redact.WithTracker(context.Background(), tracker)

		res, err := executor.Execute(ctx, &Workflow{
			Actions: map[string]*Action{
				"unit-test": {Provider: "buffered-exec"},
			},
		})
		require.Error(t, err)
		require.NotNil(t, res)

		assert.Equal(t, "--- FAIL: TestAuth (token=[REDACTED])\n", stdoutAtFailCallback,
			"buffered stdout must be flushed before OnActionFailed runs")
		assert.Equal(t, "--- FAIL: TestAuth (token=[REDACTED])\n", outBuf.String())
		assert.Equal(t, "FAIL\tpkg/auth\t0.012s\n", errBuf.String())

		ar := res.Actions["unit-test"]
		require.NotNil(t, ar)
		assert.Equal(t, StatusFailed, ar.Status)
		assert.True(t, ar.Streamed, "flushed action must be marked Streamed so CLI default output does not double-print")
		resMap, ok := ar.Results.(map[string]any)
		require.True(t, ok)
		assert.Equal(t, "--- FAIL: TestAuth (token=[REDACTED])\n", resMap["stdout"])
	})

	t.Run("structured mode without IOStreams preserves redacted failed results with Streamed=false", func(t *testing.T) {
		t.Parallel()
		registry := newExecMockRegistry()
		registry.register(&execMockProvider{
			name: "buffered-exec",
			execute: func(_ context.Context, _ any) (*provider.Output, error) {
				return &provider.Output{
					Data: map[string]any{
						"stdout":   "diagnostic line\n",
						"exitCode": 2,
					},
				}, errors.New("exit 2")
			},
		})

		executor := NewExecutor(WithRegistry(registry))
		res, err := executor.Execute(context.Background(), &Workflow{
			Actions: map[string]*Action{
				"check": {Provider: "buffered-exec"},
			},
		})
		require.Error(t, err)
		require.NotNil(t, res)
		ar := res.Actions["check"]
		require.NotNil(t, ar)
		assert.False(t, ar.Streamed)
		assert.Equal(t, map[string]any{"stdout": "diagnostic line\n", "exitCode": 2}, ar.Results)
	})

	t.Run("parallel buffered actions synchronize shared IOStreams under -race", func(t *testing.T) {
		t.Parallel()
		var outBuf, errBuf bytes.Buffer
		registry := newExecMockRegistry()
		registry.register(&execMockProvider{
			name: "parallel-buffered",
			execute: func(_ context.Context, _ any) (*provider.Output, error) {
				return &provider.Output{
					Data: map[string]any{
						"stdout": "out\n",
						"stderr": "err\n",
					},
				}, nil
			},
		})

		actions := make(map[string]*Action, 8)
		for i := range 8 {
			actions["act-"+string(rune('a'+i))] = &Action{Provider: "parallel-buffered"}
		}

		executor := NewExecutor(
			WithRegistry(registry),
			WithIOStreams(&provider.IOStreams{Out: &outBuf, ErrOut: &errBuf}),
		)
		res, err := executor.Execute(context.Background(), &Workflow{Actions: actions})
		require.NoError(t, err)
		assert.Equal(t, ExecutionSucceeded, res.FinalStatus)
		assert.Len(t, outBuf.String(), 8*len("out\n"))
		assert.Len(t, errBuf.String(), 8*len("err\n"))
	})

	t.Run("parallel actions share one mutex when Out and ErrOut use the same writer", func(t *testing.T) {
		t.Parallel()
		var combined bytes.Buffer
		synced := synchronizeIOStreams(&provider.IOStreams{Out: &combined, ErrOut: &combined})
		require.NotNil(t, synced)
		assert.Same(t, synced.Out, synced.ErrOut, "identical Out and ErrOut must reuse a single syncWriter")

		registry := newExecMockRegistry()
		registry.register(&execMockProvider{
			name: "parallel-combined",
			execute: func(ctx context.Context, _ any) (*provider.Output, error) {
				streams, ok := provider.IOStreamsFromContext(ctx)
				if ok && streams != nil {
					_, _ = streams.Out.Write([]byte("s-out\n"))
					_, _ = streams.ErrOut.Write([]byte("s-err\n"))
				}
				return &provider.Output{
					Data: map[string]any{
						"stdout": "b-out\n",
						"stderr": "b-err\n",
					},
				}, nil
			},
		})

		actions := make(map[string]*Action, 8)
		for i := range 8 {
			actions["comb-"+string(rune('a'+i))] = &Action{Provider: "parallel-combined"}
		}

		executor := NewExecutor(
			WithRegistry(registry),
			WithIOStreams(&provider.IOStreams{Out: &combined, ErrOut: &combined}),
		)
		res, err := executor.Execute(context.Background(), &Workflow{Actions: actions})
		require.NoError(t, err)
		assert.Equal(t, ExecutionSucceeded, res.FinalStatus)
		expectedLen := 8 * (len("s-out\n") + len("s-err\n") + len("b-out\n") + len("b-err\n"))
		assert.Len(t, combined.String(), expectedLen)
	})

	t.Run("resultSchema error mode preserves redacted failed results and joins continueOnError decideErr", func(t *testing.T) {
		t.Parallel()
		registry := newExecMockRegistry()
		registry.register(&execMockProvider{
			name: "schema-exec",
			execute: func(_ context.Context, _ any) (*provider.Output, error) {
				return &provider.Output{
					Data: map[string]any{"stdout": "schema failure out schema-secret\n"},
				}, nil
			},
		})

		var reportedErr error
		cb := &orderCheckingCallback{
			onFailErr: func(err error) { reportedErr = err },
		}

		badExpr := celexp.Expression("1 / 0 == 1")
		executor := NewExecutor(
			WithRegistry(registry),
			WithProgressCallback(cb),
		)

		tracker := redact.NewTracker()
		tracker.Track("schema-secret")
		ctx := redact.WithTracker(context.Background(), tracker)

		res, err := executor.Execute(ctx, &Workflow{
			Actions: map[string]*Action{
				"validate-me": {
					Provider:         "schema-exec",
					ResultSchemaMode: ResultSchemaModeError,
					ResultSchema: schemahelper.ObjectSchema(
						[]string{"requiredField"},
						map[string]*jsonschema.Schema{"requiredField": schemahelper.StringProp("req")},
					),
					ContinueOnError: &spec.Condition{Expr: &badExpr},
				},
			},
		})
		require.Error(t, err)
		require.NotNil(t, res)
		ar := res.Actions["validate-me"]
		require.NotNil(t, ar)
		assert.Equal(t, StatusFailed, ar.Status)
		assert.Equal(t, map[string]any{"stdout": "schema failure out [REDACTED]\n"}, ar.Results)
		assert.Contains(t, ar.Error, "continueOnError")
		require.Error(t, reportedErr)
		assert.Contains(t, reportedErr.Error(), "continueOnError")
	})

	t.Run("when condition runtime error scrubs tracked secrets before OnActionFailed", func(t *testing.T) {
		t.Parallel()
		registry := newExecMockRegistry()
		registry.register(&execMockProvider{
			name: "noop",
			execute: func(_ context.Context, _ any) (*provider.Output, error) {
				return &provider.Output{}, nil
			},
		})

		var reportedErr error
		cb := &orderCheckingCallback{
			onFailErr: func(err error) { reportedErr = err },
		}

		// Reference __actions so When is deferred past BuildGraph to executeAction runtime.
		whenExpr := celexp.Expression("__actions.first.status == 'succeeded' && int(_.secretTok) > 0")
		executor := NewExecutor(
			WithRegistry(registry),
			WithResolverData(map[string]any{"secretTok": "top-secret-value"}),
			WithProgressCallback(cb),
		)

		tracker := redact.NewTracker()
		tracker.Track("top-secret-value")
		ctx := redact.WithTracker(context.Background(), tracker)

		res, err := executor.Execute(ctx, &Workflow{
			Actions: map[string]*Action{
				"first":  {Provider: "noop"},
				"second": {Provider: "noop", DependsOn: []string{"first"}, When: &spec.Condition{Expr: &whenExpr}},
			},
		})
		require.Error(t, err)
		assert.NotContains(t, err.Error(), "top-secret-value")
		require.Error(t, reportedErr)
		assert.NotContains(t, reportedErr.Error(), "top-secret-value")
		require.NotNil(t, res)
		assert.NotContains(t, res.Actions["second"].Error, "top-secret-value")
	})

	t.Run("syncWriter keeps ordinary writes byte-preserving and aligns explicit directives", func(t *testing.T) {
		t.Parallel()
		var buf bytes.Buffer
		sw := wrapSyncWriter(&buf)

		// Ordinary writes split across chunks must remain byte-for-byte identical,
		// even when the second chunk begins with "::error::".
		_, err := sw.Write([]byte("prefix"))
		require.NoError(t, err)
		_, err = sw.Write([]byte("::error::literal\n"))
		require.NoError(t, err)
		assert.Equal(t, "prefix::error::literal\n", buf.String())

		// Explicit directive emission aligns onto column 0 after unterminated output.
		_, err = sw.Write([]byte("partial line without newline"))
		require.NoError(t, err)
		dlw, ok := sw.(interface{ WriteDirectiveLine(string) error })
		require.True(t, ok)
		require.NoError(t, dlw.WriteDirectiveLine("::add-mask::masked-secret"))
		assert.Equal(t, "prefix::error::literal\npartial line without newline\n::add-mask::masked-secret\n", buf.String())
	})

	t.Run("strict resultSchema with additionalProperties false succeeds identically in terminal and non-TTY modes", func(t *testing.T) {
		t.Parallel()

		strictSchema := schemahelper.ObjectSchema(
			[]string{"id"},
			map[string]*jsonschema.Schema{
				"id": schemahelper.IntProp("Created resource ID"),
			},
		)
		strictSchema.AdditionalProperties = &jsonschema.Schema{Not: &jsonschema.Schema{}}

		buildStreamingIDProvider := func() *execMockProvider {
			return &execMockProvider{
				name: "strict-plugin",
				execute: func(ctx context.Context, _ any) (*provider.Output, error) {
					rawStreams, hasIO := provider.IOStreamsFromContext(ctx)
					canStream := hasIO && rawStreams != nil && !provider.IsFallbackIOStreams(ctx)
					if canStream {
						_, _ = rawStreams.ErrOut.Write([]byte("provisioning resource...\n"))
						return &provider.Output{
							Data:     map[string]any{"id": 1},
							Streamed: true,
						}, nil
					}
					if sink, ok := provider.CapturedStreamSinkFromContext(ctx); ok {
						sink.Set("", "provisioning resource...\n")
					}
					return &provider.Output{
						Data:     map[string]any{"id": 1},
						Streamed: false,
					}, nil
				},
			}
		}

		// 1. Terminal streaming mode (IOStreams present).
		var termOut, termErr bytes.Buffer
		termRegistry := newExecMockRegistry()
		termRegistry.register(buildStreamingIDProvider())
		termExec := NewExecutor(
			WithRegistry(termRegistry),
			WithIOStreams(&provider.IOStreams{Out: &termOut, ErrOut: &termErr}),
		)
		termRes, err := termExec.Execute(context.Background(), &Workflow{
			Actions: map[string]*Action{
				"create": {
					Provider:         "strict-plugin",
					ResultSchema:     strictSchema,
					ResultSchemaMode: ResultSchemaModeError,
				},
			},
		})
		require.NoError(t, err)
		require.NotNil(t, termRes)
		assert.Equal(t, "provisioning resource...\n", termErr.String())
		assert.Equal(t, map[string]any{"id": 1}, termRes.Actions["create"].Results)

		// 2. Non-TTY / structured output mode (IOStreams nil): validation still
		// succeeds against {id: 1}, and captured stderr is merged into Results afterwards.
		jsonRegistry := newExecMockRegistry()
		jsonRegistry.register(buildStreamingIDProvider())
		jsonExec := NewExecutor(WithRegistry(jsonRegistry))
		jsonRes, err := jsonExec.Execute(context.Background(), &Workflow{
			Actions: map[string]*Action{
				"create": {
					Provider:         "strict-plugin",
					ResultSchema:     strictSchema,
					ResultSchemaMode: ResultSchemaModeError,
				},
			},
		})
		require.NoError(t, err)
		require.NotNil(t, jsonRes)
		assert.Equal(t, map[string]any{
			"id":     1,
			"stderr": "provisioning resource...\n",
		}, jsonRes.Actions["create"].Results)
	})
}

type dynamicCredMockProvider struct {
	execMockProvider
}

func (d *dynamicCredMockProvider) UsesDynamicHostCredentials() bool {
	return true
}

func TestExecutor_LazyGitHubActionsMasks_AlignDynamicAndKeepSilentActionsClean(t *testing.T) {
	t.Setenv("GITHUB_ACTIONS", "true")

	t.Run("silent action with tracked secret emits zero stdout bytes", func(t *testing.T) {
		var outBuf, errBuf bytes.Buffer
		registry := newExecMockRegistry()
		registry.register(&execMockProvider{
			name: "silent-file",
			execute: func(_ context.Context, _ any) (*provider.Output, error) {
				return &provider.Output{Data: map[string]any{"written": true}}, nil
			},
		})
		tracker := redact.NewTracker()
		tracker.Track("silent-secret-token")
		ctx := redact.WithTracker(context.Background(), tracker)

		executor := NewExecutor(
			WithRegistry(registry),
			WithIOStreams(&provider.IOStreams{Out: &outBuf, ErrOut: &errBuf}),
		)
		_, err := executor.Execute(ctx, &Workflow{
			Actions: map[string]*Action{
				"write": {Provider: "silent-file"},
			},
		})
		require.NoError(t, err)
		assert.Empty(t, outBuf.String(), "silent action must not pollute stdout with eager ::add-mask:: lines")
	})

	t.Run("dynamic mid-execution secret aligns ::add-mask:: onto column 0 after unterminated stdout", func(t *testing.T) {
		var outBuf, errBuf bytes.Buffer
		registry := newExecMockRegistry()
		registry.register(&execMockProvider{
			name: "partial-out",
			execute: func(ctx context.Context, _ any) (*provider.Output, error) {
				streams, ok := provider.IOStreamsFromContext(ctx)
				require.True(t, ok)
				_, _ = streams.Out.Write([]byte("unterminated-prefix"))
				return &provider.Output{Streamed: true}, nil
			},
		})
		registry.register(&dynamicCredMockProvider{
			execMockProvider: execMockProvider{
				name: "dyn-secret-stream",
				execute: func(ctx context.Context, _ any) (*provider.Output, error) {
					tracker := redact.FromContext(ctx)
					require.NotNil(t, tracker)
					// Track credential dynamically mid-execution (tracker started empty).
					tracker.Track("dyn-tok-987654")
					streams, ok := provider.IOStreamsFromContext(ctx)
					require.True(t, ok)
					_, _ = streams.Out.Write([]byte("token=dyn-tok-987654\n"))
					return &provider.Output{Streamed: true}, nil
				},
			},
		})

		executor := NewExecutor(
			WithRegistry(registry),
			WithIOStreams(&provider.IOStreams{Out: &outBuf, ErrOut: &errBuf}),
		)
		_, err := executor.Execute(context.Background(), &Workflow{
			Actions: map[string]*Action{
				"first":  {Provider: "partial-out"},
				"second": {Provider: "dyn-secret-stream", DependsOn: []string{"first"}},
			},
		})
		require.NoError(t, err)
		assert.Equal(t, "unterminated-prefix\n::add-mask::dyn-tok-987654\ntoken=[REDACTED]\n", outBuf.String())
	})

	t.Run("dynamic mask emission between split chunks does not flush display redactor prematurely", func(t *testing.T) {
		var outBuf, errBuf bytes.Buffer
		registry := newExecMockRegistry()
		registry.register(&dynamicCredMockProvider{
			execMockProvider: execMockProvider{
				name: "dyn-split-stream",
				execute: func(ctx context.Context, _ any) (*provider.Output, error) {
					streams, ok := provider.IOStreamsFromContext(ctx)
					require.True(t, ok)
					_, _ = streams.Out.Write([]byte("prefix: live-stream-"))

					tracker := redact.FromContext(ctx)
					require.NotNil(t, tracker)
					tracker.Track("dyn-tok-987654")

					_, _ = streams.Out.Write([]byte("secret-xyz token=dyn-tok-987654"))
					return &provider.Output{Streamed: true}, nil
				},
			},
		})

		displayTracker := redact.NewTracker()
		displayTracker.Track("live-stream-secret-xyz")
		ctx := WithDisplayTracker(context.Background(), displayTracker)

		executor := NewExecutor(
			WithRegistry(registry),
			WithIOStreams(&provider.IOStreams{Out: &outBuf, ErrOut: &errBuf}),
		)
		_, err := executor.Execute(ctx, &Workflow{
			Actions: map[string]*Action{
				"stream": {Provider: "dyn-split-stream"},
			},
		})
		require.NoError(t, err)
		assert.Equal(t, "::add-mask::dyn-tok-987654\nprefix: [REDACTED] token=[REDACTED]", outBuf.String())
		assert.NotContains(t, outBuf.String(), "live-stream-")
		assert.NotContains(t, outBuf.String(), "secret-xyz")
	})
}

func TestExecutor_DisplayTracker_RetryUntilPreservesInternalResultsAndRedactsTerminalReplay(t *testing.T) {
	t.Parallel()

	const sensitiveVal = "sensitive-poll-value"

	t.Run("chunk-only provider polling matches unredacted stdout and redacts final terminal replay", func(t *testing.T) {
		t.Parallel()

		var mu sync.Mutex
		attempts := 0
		registry := newExecMockRegistry()
		registry.register(&execMockProvider{
			name: "chunk-poller",
			execute: func(ctx context.Context, _ any) (*provider.Output, error) {
				mu.Lock()
				attempts++
				n := attempts
				mu.Unlock()

				streams, ok := provider.IOStreamsFromContext(ctx)
				require.True(t, ok)
				if n == 1 {
					_, _ = streams.Out.Write([]byte("warming-up\n"))
				} else {
					_, _ = streams.Out.Write([]byte(sensitiveVal + "\n"))
				}
				return &provider.Output{Streamed: true}, nil
			},
		})

		displayTracker := redact.NewTracker()
		displayTracker.Track(sensitiveVal)
		ctx := WithDisplayTracker(redact.WithSuppressGitHubActionsMasks(context.Background()), displayTracker)

		var outBuf, errBuf bytes.Buffer
		executor := NewExecutor(
			WithRegistry(registry),
			WithResolverData(map[string]any{"secret": sensitiveVal}),
			WithIOStreams(&provider.IOStreams{Out: &outBuf, ErrOut: &errBuf}),
		)

		oneMilli := duration.New(time.Millisecond)
		untilExpr := celexp.Expression(`__result.stdout == _.secret + "\n"`)
		res, err := executor.Execute(ctx, &Workflow{
			Actions: map[string]*Action{
				"poll": {
					Provider: "chunk-poller",
					Retry: &RetryConfig{
						MaxAttempts:  3,
						Backoff:      BackoffFixed,
						InitialDelay: &oneMilli,
						Until:        &untilExpr,
					},
				},
			},
		})
		require.NoError(t, err)
		require.NotNil(t, res)
		assert.Equal(t, 2, res.Actions["poll"].Attempts)
		assert.Equal(t, map[string]any{"stdout": sensitiveVal + "\n"}, res.Actions["poll"].Results)
		assert.Equal(t, "[REDACTED]\n", outBuf.String())
	})

	t.Run("inherited child executor inside retry.until suppresses display redaction during capture and redacts replay", func(t *testing.T) {
		t.Parallel()

		var mu sync.Mutex
		attempts := 0
		registry := newExecMockRegistry()
		registry.register(&execMockProvider{
			name: "child-emitter",
			execute: func(ctx context.Context, _ any) (*provider.Output, error) {
				// Even if a nested caller attaches its own DisplayTracker, polling capture must stay raw.
				nestedDT := redact.NewTracker()
				nestedDT.Track(sensitiveVal)
				nestedCtx := WithDisplayTracker(ctx, nestedDT)
				assert.Nil(t, DisplayTrackerFromContext(nestedCtx))

				streams, ok := provider.IOStreamsFromContext(nestedCtx)
				require.True(t, ok)
				_, _ = streams.Out.Write([]byte("child=" + sensitiveVal + "\n"))
				return &provider.Output{Streamed: true}, nil
			},
		})
		registry.register(&execMockProvider{
			name: "parent-wrapper",
			execute: func(ctx context.Context, _ any) (*provider.Output, error) {
				mu.Lock()
				attempts++
				n := attempts
				mu.Unlock()

				var childStreams *provider.IOStreams
				if inherited, ok := InheritedExecutorConfigFromContext(ctx); ok && inherited.IOStreams != nil {
					childStreams = inherited.IOStreams
				}
				childExec := NewExecutor(
					WithRegistry(registry),
					WithIOStreams(childStreams),
				)
				_, childErr := childExec.Execute(ctx, &Workflow{
					Actions: map[string]*Action{
						"emit": {Provider: "child-emitter"},
					},
				})
				if childErr != nil {
					return nil, childErr
				}
				return &provider.Output{Data: map[string]any{"attempt": n}}, nil
			},
		})

		displayTracker := redact.NewTracker()
		displayTracker.Track(sensitiveVal)
		ctx := WithDisplayTracker(redact.WithSuppressGitHubActionsMasks(context.Background()), displayTracker)

		var outBuf, errBuf bytes.Buffer
		executor := NewExecutor(
			WithRegistry(registry),
			WithIOStreams(&provider.IOStreams{Out: &outBuf, ErrOut: &errBuf}),
		)

		oneMilli := duration.New(time.Millisecond)
		untilExpr := celexp.Expression(`__result.attempt == 2`)
		res, err := executor.Execute(ctx, &Workflow{
			Actions: map[string]*Action{
				"parent": {
					Provider: "parent-wrapper",
					Retry: &RetryConfig{
						MaxAttempts:  3,
						Backoff:      BackoffFixed,
						InitialDelay: &oneMilli,
						Until:        &untilExpr,
					},
				},
			},
		})
		require.NoError(t, err)
		require.NotNil(t, res)
		assert.Equal(t, 2, res.Actions["parent"].Attempts)
		assert.Equal(t, "child=[REDACTED]\n", outBuf.String())
	})
}

func TestExecutor_Execute_NullWhenConditionRuns(t *testing.T) {
	t.Parallel()

	t.Run("when null in YAML and JSON runs actions", func(t *testing.T) {
		t.Parallel()

		registry := newExecMockRegistry()
		registry.register(&execMockProvider{
			name: "noop",
			execute: func(_ context.Context, _ any) (*provider.Output, error) {
				return &provider.Output{Data: map[string]any{"ran": true}}, nil
			},
		})

		var yamlWf Workflow
		rawYAML := `
actions:
  yamlNullWhen:
    provider: noop
    when: null
  omittedWhen:
    provider: noop
`
		require.NoError(t, yaml.Unmarshal([]byte(rawYAML), &yamlWf))

		// Unmarshalling JSON `null` into a value Condition yields Condition{Expr: nil};
		// attaching `&nullCond` exercises both BuildGraph and executeAction When.Expr != nil guards.
		var nullCond spec.Condition
		require.NoError(t, json.Unmarshal([]byte("null"), &nullCond))
		assert.Nil(t, nullCond.Expr)

		var jsonWf Workflow
		rawJSON := `{
			"actions": {
				"jsonNullWhen": {"provider": "noop", "when": null}
			}
		}`
		require.NoError(t, json.Unmarshal([]byte(rawJSON), &jsonWf))

		deferredExpr := celexp.Expression("__actions.jsonNullWhen.status")
		yamlWf.Actions["jsonNullWhen"] = jsonWf.Actions["jsonNullWhen"]
		yamlWf.Actions["zeroValueWhen"] = &Action{
			Provider: "noop",
			When:     &nullCond,
		}
		yamlWf.Actions["deferredZeroValueWhen"] = &Action{
			Provider:  "noop",
			DependsOn: []string{"jsonNullWhen"},
			When:      &nullCond,
			Inputs: map[string]*spec.ValueRef{
				"prev": {Expr: &deferredExpr},
			},
		}

		executor := NewExecutor(WithRegistry(registry))
		res, err := executor.Execute(context.Background(), &yamlWf)
		require.NoError(t, err)
		require.NotNil(t, res)
		assert.Equal(t, ExecutionSucceeded, res.FinalStatus)
		for _, name := range []string{"yamlNullWhen", "omittedWhen", "jsonNullWhen", "zeroValueWhen", "deferredZeroValueWhen"} {
			require.Contains(t, res.Actions, name)
			assert.Equal(t, StatusSucceeded, res.Actions[name].Status, "action %s with unset/null condition should run", name)
		}
	})

	t.Run("forEach continueOnError with nil Expr falls back to action continueOnError", func(t *testing.T) {
		t.Parallel()

		registry := newExecMockRegistry()
		registry.register(&execMockProvider{
			name: "failer",
			execute: func(_ context.Context, _ any) (*provider.Output, error) {
				return nil, errors.New("boom")
			},
		})
		registry.register(&execMockProvider{
			name: "noop",
			execute: func(_ context.Context, _ any) (*provider.Output, error) {
				return &provider.Output{}, nil
			},
		})

		var nullCond spec.Condition
		require.NoError(t, json.Unmarshal([]byte("null"), &nullCond))
		trueExpr := celexp.Expression("true")

		wf := Workflow{
			Actions: map[string]*Action{
				"loop": {
					Provider:        "failer",
					ContinueOnError: &spec.Condition{Expr: &trueExpr},
					ForEach: &spec.ForEachClause{
						In:              &spec.ValueRef{Literal: []any{"a", "b"}},
						ContinueOnError: &nullCond,
					},
				},
				"after": {
					Provider:  "noop",
					DependsOn: []string{"loop"},
				},
			},
		}

		executor := NewExecutor(WithRegistry(registry))
		res, err := executor.Execute(context.Background(), &wf)
		require.NoError(t, err)
		require.NotNil(t, res)
		assert.Equal(t, ExecutionPartialSuccess, res.FinalStatus)
	})
}

type orderCheckingCallback struct {
	NoOpProgressCallback
	onFail    func()
	onFailErr func(error)
}

func (c *orderCheckingCallback) OnActionFailed(_ string, err error) {
	if c.onFail != nil {
		c.onFail()
	}
	if c.onFailErr != nil {
		c.onFailErr(err)
	}
}

func BenchmarkFlushBufferedActionOutput(b *testing.B) {
	var outBuf, errBuf bytes.Buffer
	executor := NewExecutor(
		WithIOStreams(&provider.IOStreams{Out: &outBuf, ErrOut: &errBuf}),
	)
	executor.activeIOStreams = synchronizeIOStreams(executor.ioStreams)
	tracker := redact.NewTracker()
	tracker.Track("secret-value")
	out := &provider.Output{
		Data: map[string]any{
			"stdout":   "--- FAIL: TestExample (0.01s)\n",
			"stderr":   "FAIL\texample/pkg\t0.010s\n",
			"exitCode": 1,
		},
	}
	ctx := context.Background()

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		outBuf.Reset()
		errBuf.Reset()
		_, _, _ = executor.flushBufferedActionOutput(ctx, out, provider.CapturedStreamLogs{}, tracker)
	}
}

func TestExecutor_Execute_RequestContextMetadata(t *testing.T) {
	var observed []string
	var mu sync.Mutex

	mockReg := &mockRegistry{
		providers: map[string]provider.Provider{
			"capture": &execMockProvider{
				name: "capture",
				execute: func(_ context.Context, input any) (*provider.Output, error) {
					m, _ := input.(map[string]any)
					val, _ := m["name"].(string)
					mu.Lock()
					observed = append(observed, val)
					mu.Unlock()
					return &provider.Output{Data: map[string]any{"success": true}}, nil
				},
			},
		},
	}

	whenExpr := celexp.Expression(`__request.authenticated && __request.callerType == "user"`)
	forEachIn := celexp.Expression(`"groups" in __request.claims ? __request.claims.groups : []`)
	inputExpr := celexp.Expression(`__request.callerType + ":" + string(__item) + ":" + __request.headers["x-tenant"]`)
	tmplInput := gotmpl.GoTemplatingContent(`{{ .__request.method }}:{{ .__request.path }}`)

	w := &Workflow{
		Actions: map[string]*Action{
			"fanout": {
				Provider: "capture",
				When:     &spec.Condition{Expr: &whenExpr},
				ForEach:  &spec.ForEachClause{In: &spec.ValueRef{Expr: &forEachIn}},
				Inputs: map[string]*spec.ValueRef{
					"name": {Expr: &inputExpr},
				},
			},
			"summary": {
				Provider:  "capture",
				DependsOn: []string{"fanout"},
				Inputs: map[string]*spec.ValueRef{
					"name": {Tmpl: &tmplInput},
				},
			},
		},
	}

	// CLI default context: when condition is false so fanout is skipped, summary sees empty method/path.
	cliExec := NewExecutor(WithRegistry(mockReg))
	cliRes, err := cliExec.Execute(context.Background(), w)
	require.NoError(t, err)
	assert.Equal(t, ExecutionSucceeded, cliRes.FinalStatus)
	assert.Equal(t, []string{":"}, observed)

	// Authenticated API context: fanout expands groups and summary sees POST:/v1/solutions/run.
	observed = nil
	apiCtx := provider.WithRequestMetadata(context.Background(), map[string]any{
		"authenticated": true,
		"callerType":    "user",
		"method":        "POST",
		"path":          "/v1/solutions/run",
		"requestId":     "req-act",
		"clientIp":      "192.0.2.88",
		"headers":       map[string]string{"x-tenant": "acme"},
		"claims": map[string]any{
			"sub":    "u-act",
			"groups": []string{"g1", "g2"},
		},
	})
	apiExec := NewExecutor(WithRegistry(mockReg))
	apiRes, err := apiExec.Execute(apiCtx, w)
	require.NoError(t, err)
	assert.Equal(t, ExecutionSucceeded, apiRes.FinalStatus)
	assert.ElementsMatch(t, []string{"user:g1:acme", "user:g2:acme", "POST:/v1/solutions/run"}, observed)
}

func TestExecutor_OutputDirContextVar(t *testing.T) {
	t.Run("exposes __outputDir in action inputs, when, workflow.env, and workflow.outputs", func(t *testing.T) {
		reg := newExecMockRegistry()
		var captured []string
		reg.register(&execMockProvider{
			name: "capture",
			execute: func(_ context.Context, input any) (*provider.Output, error) {
				m, _ := input.(map[string]any)
				if v, ok := m["name"].(string); ok {
					captured = append(captured, v)
				}
				return &provider.Output{Data: map[string]any{"dir": m["name"]}}, nil
			},
		})

		whenTrue := celexp.Expression(`__outputDir == "/custom/output"`)
		celMsg := celexp.Expression(`"cel:" + __outputDir`)
		tmplMsg := gotmpl.GoTemplatingContent(`tmpl:{{ .__outputDir }}`)
		outExpr := celexp.Expression(`"out:" + __outputDir`)

		w := &Workflow{
			Actions: map[string]*Action{
				"celStep": {
					Provider: "capture",
					When:     &spec.Condition{Expr: &whenTrue},
					Inputs:   map[string]*spec.ValueRef{"name": {Expr: &celMsg}},
				},
				"tmplStep": {
					Provider:  "capture",
					DependsOn: []string{"celStep"},
					Inputs:    map[string]*spec.ValueRef{"name": {Tmpl: &tmplMsg}},
				},
			},
			Outputs: map[string]*WorkflowOutput{
				"target": {Value: &spec.ValueRef{Expr: &outExpr}},
			},
		}

		exec := NewExecutor(
			WithRegistry(reg),
			WithCwd("/caller/cwd"),
			WithOutputDir("/custom/output"),
		)
		res, err := exec.Execute(context.Background(), w)
		require.NoError(t, err)
		assert.Equal(t, ExecutionSucceeded, res.FinalStatus)
		assert.Equal(t, []string{"cel:/custom/output", "tmpl:/custom/output"}, captured)
		assert.Equal(t, "out:/custom/output", res.Outputs["target"].Value)

		// Also verify workflow.env binds __outputDir alongside __cwd.
		envVars := exec.buildWorkflowEnvVars(context.Background())
		assert.Equal(t, "/custom/output", envVars[celexp.VarOutputDir])
		assert.Equal(t, "/caller/cwd", envVars[celexp.VarCwd])
	})

	t.Run("binds __outputDir in workflow.env and continueOnError", func(t *testing.T) {
		reg := newExecMockRegistry()
		var gotEnv any
		reg.register(&execEnvMockProvider{
			name: "captureEnv",
			execute: func(_ context.Context, input any) (*provider.Output, error) {
				m, _ := input.(map[string]any)
				gotEnv = m["env"]
				return nil, errors.New("boom")
			},
		})

		envExpr := celexp.Expression(`__outputDir`)
		contExpr := celexp.Expression(`__outputDir == "/custom/env-out"`)
		w := &Workflow{
			Env: map[string]*spec.ValueRef{
				"TARGET_OUT": {Expr: &envExpr},
			},
			Actions: map[string]*Action{
				"runStep": {
					Provider:        "captureEnv",
					ContinueOnError: &spec.Condition{Expr: &contExpr},
				},
			},
		}

		exec := NewExecutor(
			WithRegistry(reg),
			WithCwd("/caller/cwd"),
			WithOutputDir("/custom/env-out"),
		)
		res, err := exec.Execute(context.Background(), w)
		require.NoError(t, err)
		assert.Equal(t, ExecutionPartialSuccess, res.FinalStatus)
		assert.Equal(t, map[string]any{"TARGET_OUT": "/custom/env-out"}, gotEnv)
	})

	t.Run("__outputDir is empty in runmode.API even when OutputDir is set", func(t *testing.T) {
		reg := newExecMockRegistry()
		outExpr := celexp.Expression(`__outputDir`)
		w := &Workflow{
			Actions: map[string]*Action{
				"noop": {Provider: "capture"},
			},
			Outputs: map[string]*WorkflowOutput{
				"target": {Value: &spec.ValueRef{Expr: &outExpr}},
			},
		}
		reg.register(&execMockProvider{name: "capture"})

		exec := NewExecutor(
			WithRegistry(reg),
			WithCwd("/host/cwd"),
			WithOutputDir("/host/sandbox"),
		)
		apiCtx := runmode.WithMode(context.Background(), runmode.API)
		res, err := exec.Execute(apiCtx, w)
		require.NoError(t, err)
		assert.Equal(t, "", res.Outputs["target"].Value)
	})
}

type execEnvMockProvider struct {
	name    string
	execute func(ctx context.Context, input any) (*provider.Output, error)
}

func (p *execEnvMockProvider) Descriptor() *provider.Descriptor {
	return &provider.Descriptor{
		Name:       p.name,
		APIVersion: "v1",
		Version:    semver.MustParse("1.0.0"),
		Schema: schemahelper.ObjectSchema(nil, map[string]*jsonschema.Schema{
			"env": schemahelper.ObjectProp("Environment variables", nil, nil),
		}),
		OutputSchemas: map[provider.Capability]*jsonschema.Schema{
			provider.CapabilityAction: schemahelper.ObjectSchema(nil, map[string]*jsonschema.Schema{}),
		},
		Capabilities: []provider.Capability{provider.CapabilityAction},
	}
}

func (p *execEnvMockProvider) Execute(ctx context.Context, input any) (*provider.Output, error) {
	return p.execute(ctx, input)
}
