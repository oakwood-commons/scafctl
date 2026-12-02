// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package action

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/oakwood-commons/scafctl/pkg/duration"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func TestBackoffType_IsValid(t *testing.T) {
	tests := []struct {
		name     string
		backoff  BackoffType
		expected bool
	}{
		{"fixed", BackoffFixed, true},
		{"linear", BackoffLinear, true},
		{"exponential", BackoffExponential, true},
		{"empty", "", true},
		{"invalid", "invalid", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.expected, tt.backoff.IsValid())
		})
	}
}

func TestBackoffType_OrDefault(t *testing.T) {
	tests := []struct {
		name     string
		backoff  BackoffType
		expected BackoffType
	}{
		{"fixed returns fixed", BackoffFixed, BackoffFixed},
		{"linear returns linear", BackoffLinear, BackoffLinear},
		{"exponential returns exponential", BackoffExponential, BackoffExponential},
		{"empty returns fixed", "", BackoffFixed},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.expected, tt.backoff.OrDefault())
		})
	}
}

func TestActionStatus_IsTerminal(t *testing.T) {
	tests := []struct {
		name     string
		status   ActionStatus
		expected bool
	}{
		{"pending", StatusPending, false},
		{"running", StatusRunning, false},
		{"succeeded", StatusSucceeded, true},
		{"failed", StatusFailed, true},
		{"skipped", StatusSkipped, true},
		{"timeout", StatusTimeout, true},
		{"cancelled", StatusCancelled, true},
		{"unknown", ActionStatus("unknown"), false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.expected, tt.status.IsTerminal())
		})
	}
}

func TestActionStatus_IsSuccess(t *testing.T) {
	tests := []struct {
		name     string
		status   ActionStatus
		expected bool
	}{
		{"succeeded", StatusSucceeded, true},
		{"pending", StatusPending, false},
		{"running", StatusRunning, false},
		{"failed", StatusFailed, false},
		{"skipped", StatusSkipped, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.expected, tt.status.IsSuccess())
		})
	}
}

func TestActionResult_Duration(t *testing.T) {
	now := time.Now()
	later := now.Add(5 * time.Second)

	tests := []struct {
		name     string
		result   ActionResult
		expected time.Duration
	}{
		{
			name: "with start and end",
			result: ActionResult{
				StartTime: &now,
				EndTime:   &later,
			},
			expected: 5 * time.Second,
		},
		{
			name:     "no start time",
			result:   ActionResult{EndTime: &later},
			expected: 0,
		},
		{
			name:     "no end time",
			result:   ActionResult{StartTime: &now},
			expected: 0,
		},
		{
			name:     "no times",
			result:   ActionResult{},
			expected: 0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.expected, tt.result.Duration())
		})
	}
}

func TestForEachIterationResult_Duration(t *testing.T) {
	now := time.Now()
	later := now.Add(3 * time.Second)

	tests := []struct {
		name     string
		result   ForEachIterationResult
		expected time.Duration
	}{
		{
			name: "with start and end",
			result: ForEachIterationResult{
				StartTime: &now,
				EndTime:   &later,
			},
			expected: 3 * time.Second,
		},
		{
			name:     "no times",
			result:   ForEachIterationResult{},
			expected: 0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.expected, tt.result.Duration())
		})
	}
}

func TestWorkflow_YAMLUnmarshal(t *testing.T) {
	yamlData := `
actions:
  build:
    provider: shell
    inputs:
      command:
        literal: "go build"
  deploy:
    provider: kubernetes
    dependsOn:
      - build
finally:
  cleanup:
    provider: shell
    inputs:
      command:
        literal: "rm -rf tmp"
`
	var w Workflow
	err := yaml.Unmarshal([]byte(yamlData), &w)
	require.NoError(t, err)

	assert.Len(t, w.Actions, 2)
	assert.Len(t, w.Finally, 1)

	assert.Equal(t, "shell", w.Actions["build"].Provider)
	assert.Equal(t, "kubernetes", w.Actions["deploy"].Provider)
	assert.Equal(t, []string{"build"}, w.Actions["deploy"].DependsOn)
	assert.Equal(t, "shell", w.Finally["cleanup"].Provider)
}

func TestAction_YAMLUnmarshal(t *testing.T) {
	yamlData := `
name: test-action
description: Test action description
provider: shell
timeout: 30s
onError: continue
retry:
  maxAttempts: 3
  backoff: exponential
  initialDelay: 1s
  maxDelay: 30s
dependsOn:
  - other-action
`
	var a Action
	err := yaml.Unmarshal([]byte(yamlData), &a)
	require.NoError(t, err)

	assert.Equal(t, "test-action", a.Name)
	assert.Equal(t, "Test action description", a.Description)
	assert.Equal(t, "shell", a.Provider)
	assert.NotNil(t, a.Timeout)
	assert.Equal(t, duration.New(30*time.Second), *a.Timeout)
	assert.Equal(t, "continue", string(a.OnError))
	assert.NotNil(t, a.Retry)
	assert.Equal(t, 3, a.Retry.MaxAttempts)
	assert.Equal(t, BackoffExponential, a.Retry.Backoff)
	assert.Equal(t, []string{"other-action"}, a.DependsOn)
}

func TestRetryConfig_YAMLUnmarshal(t *testing.T) {
	yamlData := `
maxAttempts: 5
backoff: linear
initialDelay: 2s
maxDelay: 1m
retryIf: "__error.statusCode == 429"
until: "__result.status == 'completed'"
`
	var r RetryConfig
	err := yaml.Unmarshal([]byte(yamlData), &r)
	require.NoError(t, err)

	assert.Equal(t, 5, r.MaxAttempts)
	assert.Equal(t, BackoffLinear, r.Backoff)
	assert.NotNil(t, r.InitialDelay)
	assert.Equal(t, duration.New(2*time.Second), *r.InitialDelay)
	assert.NotNil(t, r.MaxDelay)
	assert.Equal(t, duration.New(time.Minute), *r.MaxDelay)
	require.NotNil(t, r.RetryIf)
	assert.Equal(t, "__error.statusCode == 429", string(*r.RetryIf))
	require.NotNil(t, r.Until)
	assert.Equal(t, "__result.status == 'completed'", string(*r.Until))
}

func TestActionResult_JSONRoundTrip(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	later := now.Add(5 * time.Second)

	original := ActionResult{
		Inputs: map[string]any{
			"command": "echo hello",
		},
		Results:   map[string]any{"stdout": "hello"},
		Status:    StatusSucceeded,
		StartTime: &now,
		EndTime:   &later,
	}

	data, err := json.Marshal(original)
	require.NoError(t, err)

	var restored ActionResult
	err = json.Unmarshal(data, &restored)
	require.NoError(t, err)

	assert.Equal(t, original.Status, restored.Status)
	assert.Equal(t, original.Inputs["command"], restored.Inputs["command"])
}

func TestResultSchemaMode_IsValid(t *testing.T) {
	tests := []struct {
		mode     ResultSchemaMode
		expected bool
	}{
		{ResultSchemaModeError, true},
		{ResultSchemaModeWarn, true},
		{ResultSchemaModeIgnore, true},
		{"", true},
		{"invalid", false},
		{"unknown", false},
	}
	for _, tt := range tests {
		t.Run(string(tt.mode), func(t *testing.T) {
			assert.Equal(t, tt.expected, tt.mode.IsValid())
		})
	}
}

func TestResultSchemaMode_OrDefault(t *testing.T) {
	assert.Equal(t, ResultSchemaModeError, ResultSchemaMode("").OrDefault())
	assert.Equal(t, ResultSchemaModeWarn, ResultSchemaModeWarn.OrDefault())
	assert.Equal(t, ResultSchemaModeIgnore, ResultSchemaModeIgnore.OrDefault())
}

func TestFingerprintScope_IsValid(t *testing.T) {
	tests := []struct {
		scope    FingerprintScope
		expected bool
	}{
		{FingerprintScopeAll, true},
		{FingerprintScopeFiles, true},
		{"", true},
		{"invalid", false},
		{"inputs", false},
	}
	for _, tt := range tests {
		t.Run(string(tt.scope), func(t *testing.T) {
			assert.Equal(t, tt.expected, tt.scope.IsValid())
		})
	}
}

func TestFingerprintScope_OrDefault(t *testing.T) {
	assert.Equal(t, FingerprintScopeAll, FingerprintScope("").OrDefault())
	assert.Equal(t, FingerprintScopeAll, FingerprintScopeAll.OrDefault())
	assert.Equal(t, FingerprintScopeFiles, FingerprintScopeFiles.OrDefault())
}

func TestWorkflow_SectionActions(t *testing.T) {
	build := &Action{Name: "build"}
	cleanup := &Action{Name: "cleanup"}
	w := &Workflow{
		Actions: map[string]*Action{"build": build},
		Finally: map[string]*Action{"cleanup": cleanup},
	}

	assert.Equal(t, w.Actions, w.SectionActions(SectionActions), "actions section returns the actions map")
	assert.Equal(t, w.Finally, w.SectionActions(SectionFinally), "finally section returns the finally map")
	assert.Nil(t, w.SectionActions("bogus"), "unknown section yields nil")

	// A dependsOn entry is valid only within its own section.
	_, mainHasCleanup := w.SectionActions(SectionActions)["cleanup"]
	assert.False(t, mainHasCleanup, "a finally action is not a valid main-section dependsOn target")
	_, finallyHasBuild := w.SectionActions(SectionFinally)["build"]
	assert.False(t, finallyHasBuild, "a main action is not a valid finally-section dependsOn target")

	var nilWorkflow *Workflow
	assert.Nil(t, nilWorkflow.SectionActions(SectionActions), "nil workflow is safe")
}

func TestAction_InternalSerialization(t *testing.T) {
	t.Parallel()

	rawYAML := `
name: prepare-stage
explicit: true
internal: true
provider: message
`
	var act Action
	require.NoError(t, yaml.Unmarshal([]byte(rawYAML), &act))
	assert.True(t, act.Explicit)
	assert.True(t, act.Internal)

	encodedJSON, err := json.Marshal(act)
	require.NoError(t, err)
	assert.Contains(t, string(encodedJSON), `"internal":true`)

	// Default false omits internal from JSON and YAML.
	publicAct := Action{Name: "deploy", Provider: "message"}
	pubJSON, err := json.Marshal(publicAct)
	require.NoError(t, err)
	assert.NotContains(t, string(pubJSON), `"internal"`)

	pubYAML, err := yaml.Marshal(publicAct)
	require.NoError(t, err)
	assert.NotContains(t, string(pubYAML), "internal:")
}
