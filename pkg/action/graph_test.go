// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package action

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/celexp"
	"github.com/oakwood-commons/scafctl/pkg/gotmpl"
	"github.com/oakwood-commons/scafctl/pkg/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// helper to create a CEL expression for graph tests
func graphCelExpr(s string) *celexp.Expression {
	e := celexp.Expression(s)
	return &e
}

// helper to create a resolver reference
func resolverRef(name string) *string {
	return &name
}

// helper to create a ValueRef with literal
func literalRef(v any) *spec.ValueRef {
	return &spec.ValueRef{Literal: v}
}

// helper to create a ValueRef with expression for graph tests
func graphExprRef(e string) *spec.ValueRef {
	return &spec.ValueRef{Expr: graphCelExpr(e)}
}

// helper to create a ValueRef with resolver reference
func rslvrRef(name string) *spec.ValueRef {
	return &spec.ValueRef{Resolver: resolverRef(name)}
}

func TestBuildGraph_NilWorkflow(t *testing.T) {
	ctx := context.Background()
	graph, err := BuildGraph(ctx, nil, nil, nil)
	require.Error(t, err)
	assert.Nil(t, graph)
	assert.Contains(t, err.Error(), "workflow cannot be nil")
}

func TestBuildGraph_EmptyWorkflow(t *testing.T) {
	ctx := context.Background()
	w := &Workflow{}

	graph, err := BuildGraph(ctx, w, nil, nil)
	require.NoError(t, err)
	assert.NotNil(t, graph)
	assert.Empty(t, graph.Actions)
	assert.Nil(t, graph.ExecutionOrder)
	assert.Nil(t, graph.FinallyOrder)
}

func TestBuildGraph_SingleAction(t *testing.T) {
	ctx := context.Background()
	w := &Workflow{
		Actions: map[string]*Action{
			"deploy": {
				Provider: "shell",
				Inputs: map[string]*spec.ValueRef{
					"command": literalRef("echo hello"),
				},
			},
		},
	}

	graph, err := BuildGraph(ctx, w, nil, nil)
	require.NoError(t, err)
	assert.NotNil(t, graph)

	// Should have one action
	assert.Len(t, graph.Actions, 1)
	assert.Contains(t, graph.Actions, "deploy")

	// Should have one phase with one action
	require.Len(t, graph.ExecutionOrder, 1)
	assert.Equal(t, []string{"deploy"}, graph.ExecutionOrder[0])

	// Action should have materialized input
	action := graph.Actions["deploy"]
	assert.Equal(t, "actions", action.Section)
	assert.Nil(t, action.ForEachMetadata)
	assert.Equal(t, "echo hello", action.MaterializedInputs["command"])
	assert.Empty(t, action.DeferredInputs)
	assert.Empty(t, action.Dependencies)
}

func TestBuildGraph_ActionDependencies(t *testing.T) {
	ctx := context.Background()
	w := &Workflow{
		Actions: map[string]*Action{
			"build": {
				Provider: "shell",
				Inputs: map[string]*spec.ValueRef{
					"command": literalRef("go build"),
				},
			},
			"test": {
				Provider:  "shell",
				DependsOn: []string{"build"},
				Inputs: map[string]*spec.ValueRef{
					"command": literalRef("go test"),
				},
			},
			"deploy": {
				Provider:  "shell",
				DependsOn: []string{"test"},
				Inputs: map[string]*spec.ValueRef{
					"command": literalRef("kubectl apply"),
				},
			},
		},
	}

	graph, err := BuildGraph(ctx, w, nil, nil)
	require.NoError(t, err)

	// Should have three phases
	require.Len(t, graph.ExecutionOrder, 3)
	assert.Equal(t, []string{"build"}, graph.ExecutionOrder[0])
	assert.Equal(t, []string{"test"}, graph.ExecutionOrder[1])
	assert.Equal(t, []string{"deploy"}, graph.ExecutionOrder[2])

	// Check dependencies
	assert.Empty(t, graph.Actions["build"].Dependencies)
	assert.Equal(t, []string{"build"}, graph.Actions["test"].Dependencies)
	assert.Equal(t, []string{"test"}, graph.Actions["deploy"].Dependencies)
}

func TestBuildGraph_ParallelActions(t *testing.T) {
	ctx := context.Background()
	w := &Workflow{
		Actions: map[string]*Action{
			"task_a": {Provider: "shell"},
			"task_b": {Provider: "shell"},
			"task_c": {Provider: "shell"},
		},
	}

	graph, err := BuildGraph(ctx, w, nil, nil)
	require.NoError(t, err)

	// All actions should be in one phase (no dependencies)
	require.Len(t, graph.ExecutionOrder, 1)
	assert.Len(t, graph.ExecutionOrder[0], 3)

	// Should be sorted alphabetically
	assert.Equal(t, []string{"task_a", "task_b", "task_c"}, graph.ExecutionOrder[0])
}

func TestBuildGraph_DiamondDependencies(t *testing.T) {
	ctx := context.Background()
	w := &Workflow{
		Actions: map[string]*Action{
			"start": {Provider: "shell"},
			"path_a": {
				Provider:  "shell",
				DependsOn: []string{"start"},
			},
			"path_b": {
				Provider:  "shell",
				DependsOn: []string{"start"},
			},
			"end": {
				Provider:  "shell",
				DependsOn: []string{"path_a", "path_b"},
			},
		},
	}

	graph, err := BuildGraph(ctx, w, nil, nil)
	require.NoError(t, err)

	// Should have three phases
	require.Len(t, graph.ExecutionOrder, 3)
	assert.Equal(t, []string{"start"}, graph.ExecutionOrder[0])
	assert.ElementsMatch(t, []string{"path_a", "path_b"}, graph.ExecutionOrder[1])
	assert.Equal(t, []string{"end"}, graph.ExecutionOrder[2])
}

func TestBuildGraph_WithResolverData(t *testing.T) {
	ctx := context.Background()
	resolverData := map[string]any{
		"environment": "production",
		"regions":     []any{"us-east", "eu-west"},
	}

	w := &Workflow{
		Actions: map[string]*Action{
			"deploy": {
				Provider: "shell",
				Inputs: map[string]*spec.ValueRef{
					"env":     rslvrRef("environment"),
					"message": graphExprRef("'Deploying to ' + _.environment"),
				},
			},
		},
	}

	graph, err := BuildGraph(ctx, w, resolverData, nil)
	require.NoError(t, err)

	action := graph.Actions["deploy"]
	assert.Equal(t, "production", action.MaterializedInputs["env"])
	assert.Equal(t, "Deploying to production", action.MaterializedInputs["message"])
}

func TestBuildGraph_DeferredInputs(t *testing.T) {
	ctx := context.Background()
	w := &Workflow{
		Actions: map[string]*Action{
			"build": {
				Provider: "shell",
				Inputs: map[string]*spec.ValueRef{
					"command": literalRef("go build -o app"),
				},
			},
			"deploy": {
				Provider:  "shell",
				DependsOn: []string{"build"},
				Inputs: map[string]*spec.ValueRef{
					"artifact": graphExprRef("__actions.build.results.artifact"),
					"env":      literalRef("production"),
				},
			},
		},
	}

	graph, err := BuildGraph(ctx, w, nil, nil)
	require.NoError(t, err)

	// build should have only materialized inputs
	buildAction := graph.Actions["build"]
	assert.NotEmpty(t, buildAction.MaterializedInputs)
	assert.Empty(t, buildAction.DeferredInputs)

	// deploy should have one deferred and one materialized input
	deployAction := graph.Actions["deploy"]
	assert.Equal(t, "production", deployAction.MaterializedInputs["env"])

	require.Contains(t, deployAction.DeferredInputs, "artifact")
	deferredArtifact := deployAction.DeferredInputs["artifact"]
	assert.True(t, deferredArtifact.IsDeferred())
	assert.Equal(t, "__actions.build.results.artifact", deferredArtifact.OriginalExpr)

	// Implicit dependency on build should be added
	assert.Contains(t, deployAction.Dependencies, "build")
}

func TestBuildGraph_DeferredInputs_TmplWithIndex(t *testing.T) {
	// Regression test: templates using Go built-in functions (index, len, printf)
	// must be recognised as referencing __actions and deferred, not evaluated
	// immediately which would fail with "map has no entry for key __actions".
	ctx := context.Background()
	tmpl := gotmpl.GoTemplatingContent(`Files written:
{{ range (index .__actions "write-files" "results" "filesStatus") }}  - {{ .path }} ({{ .status }})
{{ end }}`)
	w := &Workflow{
		Actions: map[string]*Action{
			"write-files": {
				Provider: "file",
				Inputs: map[string]*spec.ValueRef{
					"operation": literalRef("write-tree"),
				},
			},
			"show-results": {
				Provider:  "message",
				DependsOn: []string{"write-files"},
				Inputs: map[string]*spec.ValueRef{
					"message": {Tmpl: &tmpl},
				},
			},
		},
	}

	graph, err := BuildGraph(ctx, w, nil, nil)
	require.NoError(t, err)

	// write-files should have only materialized inputs
	writeAction := graph.Actions["write-files"]
	assert.NotEmpty(t, writeAction.MaterializedInputs)
	assert.Empty(t, writeAction.DeferredInputs)

	// show-results should have message deferred (references __actions via index)
	showAction := graph.Actions["show-results"]
	require.Contains(t, showAction.DeferredInputs, "message")
	deferredMsg := showAction.DeferredInputs["message"]
	assert.True(t, deferredMsg.IsDeferred())
	assert.Equal(t, string(tmpl), deferredMsg.OriginalTmpl)
	assert.Empty(t, deferredMsg.OriginalExpr, "should be tmpl-based, not expr")

	// Implicit dependency on write-files
	assert.Contains(t, showAction.Dependencies, "write-files")
}

func TestBuildGraph_ImplicitDependencies(t *testing.T) {
	ctx := context.Background()
	w := &Workflow{
		Actions: map[string]*Action{
			"task_a": {
				Provider: "shell",
			},
			"task_b": {
				Provider: "shell",
				Inputs: map[string]*spec.ValueRef{
					// References task_a but no explicit dependsOn
					"result": graphExprRef("__actions.task_a.results.output"),
				},
			},
		},
	}

	graph, err := BuildGraph(ctx, w, nil, nil)
	require.NoError(t, err)

	// task_b should have implicit dependency on task_a
	taskB := graph.Actions["task_b"]
	assert.Contains(t, taskB.Dependencies, "task_a")

	// Should have two phases
	require.Len(t, graph.ExecutionOrder, 2)
	assert.Equal(t, []string{"task_a"}, graph.ExecutionOrder[0])
	assert.Equal(t, []string{"task_b"}, graph.ExecutionOrder[1])
}

func TestBuildGraph_ImplicitDependencies_WhenCondition(t *testing.T) {
	ctx := context.Background()
	w := &Workflow{
		Actions: map[string]*Action{
			"task_a": {
				Provider: "shell",
			},
			"task_b": {
				Provider: "shell",
				// References task_a in when condition, no explicit dependsOn
				When: &spec.Condition{Expr: graphCelExpr("__actions.task_a.results.status == 'success'")},
			},
		},
	}

	graph, err := BuildGraph(ctx, w, nil, nil)
	require.NoError(t, err)

	// task_b should have implicit dependency on task_a inferred from when condition
	taskB := graph.Actions["task_b"]
	assert.Contains(t, taskB.Dependencies, "task_a")

	// Should have two phases: task_a must run before task_b
	require.Len(t, graph.ExecutionOrder, 2)
	assert.Equal(t, []string{"task_a"}, graph.ExecutionOrder[0])
	assert.Equal(t, []string{"task_b"}, graph.ExecutionOrder[1])
}

func TestBuildGraph_WhenCondition_ForEachDependency(t *testing.T) {
	// When a when condition references a forEach action, the dependency should be
	// rewritten to all iterations of that action.
	ctx := context.Background()
	resolverData := map[string]any{
		"regions": []any{"us-east", "eu-west"},
	}

	w := &Workflow{
		Actions: map[string]*Action{
			"deploy": {
				Provider: "shell",
				ForEach: &spec.ForEachClause{
					Item: "region",
					In:   rslvrRef("regions"),
				},
			},
			"notify": {
				Provider: "shell",
				// when references the forEach base action name
				When: &spec.Condition{Expr: graphCelExpr("__actions.deploy.results.status == 'success'")},
			},
		},
	}

	graph, err := BuildGraph(ctx, w, resolverData, nil)
	require.NoError(t, err)

	// notify should depend on both forEach iterations
	notify := graph.Actions["notify"]
	assert.Contains(t, notify.Dependencies, "deploy[0]")
	assert.Contains(t, notify.Dependencies, "deploy[1]")

	// deploy iterations must run before notify
	require.Len(t, graph.ExecutionOrder, 2)
	assert.ElementsMatch(t, []string{"deploy[0]", "deploy[1]"}, graph.ExecutionOrder[0])
	assert.Equal(t, []string{"notify"}, graph.ExecutionOrder[1])
}

func TestBuildGraph_ForEachExpansion(t *testing.T) {
	ctx := context.Background()
	resolverData := map[string]any{
		"regions": []any{"us-east", "eu-west", "ap-south"},
	}

	w := &Workflow{
		Actions: map[string]*Action{
			"deploy": {
				Provider: "shell",
				ForEach: &spec.ForEachClause{
					Item: "region",
					In:   rslvrRef("regions"),
				},
				Inputs: map[string]*spec.ValueRef{
					"region": graphExprRef("region"),
				},
			},
		},
	}

	graph, err := BuildGraph(ctx, w, resolverData, nil)
	require.NoError(t, err)

	// Should have 3 expanded actions
	assert.Len(t, graph.Actions, 3)
	assert.Contains(t, graph.Actions, "deploy[0]")
	assert.Contains(t, graph.Actions, "deploy[1]")
	assert.Contains(t, graph.Actions, "deploy[2]")

	// All should be in the same phase (no dependencies)
	require.Len(t, graph.ExecutionOrder, 1)
	assert.ElementsMatch(t, []string{"deploy[0]", "deploy[1]", "deploy[2]"}, graph.ExecutionOrder[0])

	// Check metadata
	for i, regionName := range []string{"us-east", "eu-west", "ap-south"} {
		name := "deploy[" + string(rune('0'+i)) + "]"
		action := graph.Actions[name]
		require.NotNil(t, action.ForEachMetadata)
		assert.Equal(t, "deploy", action.ForEachMetadata.ExpandedFrom)
		assert.Equal(t, i, action.ForEachMetadata.Index)
		assert.Equal(t, regionName, action.ForEachMetadata.Item)
		assert.Equal(t, regionName, action.MaterializedInputs["region"])
	}
}

func TestBuildGraph_ForEachWithDependency(t *testing.T) {
	ctx := context.Background()
	resolverData := map[string]any{
		"regions": []any{"us-east", "eu-west"},
	}

	w := &Workflow{
		Actions: map[string]*Action{
			"build": {
				Provider: "shell",
				Inputs: map[string]*spec.ValueRef{
					"command": literalRef("go build"),
				},
			},
			"deploy": {
				Provider:  "shell",
				DependsOn: []string{"build"},
				ForEach: &spec.ForEachClause{
					Item: "region",
					In:   rslvrRef("regions"),
				},
				Inputs: map[string]*spec.ValueRef{
					"region": graphExprRef("region"),
				},
			},
		},
	}

	graph, err := BuildGraph(ctx, w, resolverData, nil)
	require.NoError(t, err)

	// Should have 3 actions: build + 2 deploy iterations
	assert.Len(t, graph.Actions, 3)

	// build should be phase 0, both deploy iterations should be phase 1
	require.Len(t, graph.ExecutionOrder, 2)
	assert.Equal(t, []string{"build"}, graph.ExecutionOrder[0])
	assert.ElementsMatch(t, []string{"deploy[0]", "deploy[1]"}, graph.ExecutionOrder[1])

	// Both deploy iterations should depend on build
	assert.Equal(t, []string{"build"}, graph.Actions["deploy[0]"].Dependencies)
	assert.Equal(t, []string{"build"}, graph.Actions["deploy[1]"].Dependencies)
}

func TestBuildGraph_DependOnForEach(t *testing.T) {
	ctx := context.Background()
	resolverData := map[string]any{
		"regions": []any{"us-east", "eu-west"},
	}

	w := &Workflow{
		Actions: map[string]*Action{
			"deploy": {
				Provider: "shell",
				ForEach: &spec.ForEachClause{
					Item: "region",
					In:   rslvrRef("regions"),
				},
			},
			"notify": {
				Provider:  "shell",
				DependsOn: []string{"deploy"},
				Inputs: map[string]*spec.ValueRef{
					"message": literalRef("All deployments complete"),
				},
			},
		},
	}

	graph, err := BuildGraph(ctx, w, resolverData, nil)
	require.NoError(t, err)

	// notify should depend on all deploy iterations
	assert.ElementsMatch(t, []string{"deploy[0]", "deploy[1]"}, graph.Actions["notify"].Dependencies)

	// deploy iterations should be phase 0, notify should be phase 1
	require.Len(t, graph.ExecutionOrder, 2)
	assert.ElementsMatch(t, []string{"deploy[0]", "deploy[1]"}, graph.ExecutionOrder[0])
	assert.Equal(t, []string{"notify"}, graph.ExecutionOrder[1])
}

func TestBuildGraph_FinallySection(t *testing.T) {
	ctx := context.Background()
	w := &Workflow{
		Actions: map[string]*Action{
			"deploy": {Provider: "shell"},
		},
		Finally: map[string]*Action{
			"cleanup": {Provider: "shell"},
		},
	}

	graph, err := BuildGraph(ctx, w, nil, nil)
	require.NoError(t, err)

	// Should have 2 actions total
	assert.Len(t, graph.Actions, 2)
	assert.Equal(t, "actions", graph.Actions["deploy"].Section)
	assert.Equal(t, "finally", graph.Actions["cleanup"].Section)

	// Execution orders should be separate
	require.Len(t, graph.ExecutionOrder, 1)
	assert.Equal(t, []string{"deploy"}, graph.ExecutionOrder[0])

	require.Len(t, graph.FinallyOrder, 1)
	assert.Equal(t, []string{"cleanup"}, graph.FinallyOrder[0])
}

func TestBuildGraph_FinallyWithDependencies(t *testing.T) {
	ctx := context.Background()
	w := &Workflow{
		Finally: map[string]*Action{
			"cleanup_a": {Provider: "shell"},
			"cleanup_b": {
				Provider:  "shell",
				DependsOn: []string{"cleanup_a"},
			},
		},
	}

	graph, err := BuildGraph(ctx, w, nil, nil)
	require.NoError(t, err)

	require.Len(t, graph.FinallyOrder, 2)
	assert.Equal(t, []string{"cleanup_a"}, graph.FinallyOrder[0])
	assert.Equal(t, []string{"cleanup_b"}, graph.FinallyOrder[1])
}

func TestBuildGraph_SkipInputMaterialization(t *testing.T) {
	ctx := context.Background()
	w := &Workflow{
		Actions: map[string]*Action{
			"deploy": {
				Provider: "shell",
				Inputs: map[string]*spec.ValueRef{
					"command": literalRef("echo hello"),
				},
			},
		},
	}

	opts := &BuildGraphOptions{SkipInputMaterialization: true}
	graph, err := BuildGraph(ctx, w, nil, opts)
	require.NoError(t, err)

	// Inputs should not be materialized
	action := graph.Actions["deploy"]
	assert.Nil(t, action.MaterializedInputs)
	assert.Nil(t, action.DeferredInputs)
}

func TestBuildGraph_ComplexForEach(t *testing.T) {
	ctx := context.Background()
	resolverData := map[string]any{
		"configs": []any{
			map[string]any{"name": "web", "port": 8080},
			map[string]any{"name": "api", "port": 9090},
		},
	}

	w := &Workflow{
		Actions: map[string]*Action{
			"deploy": {
				Provider: "shell",
				ForEach: &spec.ForEachClause{
					Item:  "config",
					Index: "i",
					In:    rslvrRef("configs"),
				},
				Inputs: map[string]*spec.ValueRef{
					"name":  graphExprRef("config.name"),
					"port":  graphExprRef("config.port"),
					"index": graphExprRef("i"),
				},
			},
		},
	}

	graph, err := BuildGraph(ctx, w, resolverData, nil)
	require.NoError(t, err)

	assert.Len(t, graph.Actions, 2)

	// Check first iteration
	deploy0 := graph.Actions["deploy[0]"]
	assert.Equal(t, "web", deploy0.MaterializedInputs["name"])
	assert.Equal(t, int64(8080), deploy0.MaterializedInputs["port"])
	assert.Equal(t, int64(0), deploy0.MaterializedInputs["index"])

	// Check second iteration
	deploy1 := graph.Actions["deploy[1]"]
	assert.Equal(t, "api", deploy1.MaterializedInputs["name"])
	assert.Equal(t, int64(9090), deploy1.MaterializedInputs["port"])
	assert.Equal(t, int64(1), deploy1.MaterializedInputs["index"])
}

func TestBuildGraph_ForEachWithActionsReference(t *testing.T) {
	ctx := context.Background()
	resolverData := map[string]any{
		"regions": []any{"us-east", "eu-west"},
	}

	w := &Workflow{
		Actions: map[string]*Action{
			"build": {
				Provider: "shell",
			},
			"deploy": {
				Provider:  "shell",
				DependsOn: []string{"build"},
				ForEach: &spec.ForEachClause{
					Item: "region",
					In:   rslvrRef("regions"),
				},
				Inputs: map[string]*spec.ValueRef{
					"region":   graphExprRef("region"),
					"artifact": graphExprRef("__actions.build.results.artifact"),
				},
			},
		},
	}

	graph, err := BuildGraph(ctx, w, resolverData, nil)
	require.NoError(t, err)

	// Each deploy iteration should have deferred input for artifact
	for _, name := range []string{"deploy[0]", "deploy[1]"} {
		action := graph.Actions[name]
		assert.Contains(t, action.DeferredInputs, "artifact")
		assert.Contains(t, action.Dependencies, "build")
	}
}

func TestActionGraph_Helpers(t *testing.T) {
	ctx := context.Background()
	resolverData := map[string]any{
		"regions": []any{"us-east", "eu-west"},
	}

	w := &Workflow{
		Actions: map[string]*Action{
			"build": {Provider: "shell"},
			"deploy": {
				Provider: "shell",
				ForEach: &spec.ForEachClause{
					In: rslvrRef("regions"),
				},
			},
		},
		Finally: map[string]*Action{
			"cleanup": {Provider: "shell"},
		},
	}

	graph, err := BuildGraph(ctx, w, resolverData, nil)
	require.NoError(t, err)

	// Test GetAllActionNames
	allNames := graph.GetAllActionNames()
	assert.ElementsMatch(t, []string{"build", "cleanup", "deploy[0]", "deploy[1]"}, allNames)

	// Test GetMainActionNames
	mainNames := graph.GetMainActionNames()
	assert.ElementsMatch(t, []string{"build", "deploy[0]", "deploy[1]"}, mainNames)

	// Test GetFinallyActionNames
	finallyNames := graph.GetFinallyActionNames()
	assert.Equal(t, []string{"cleanup"}, finallyNames)

	// Test GetForEachIterations
	deployIterations := graph.GetForEachIterations("deploy")
	assert.ElementsMatch(t, []string{"deploy[0]", "deploy[1]"}, deployIterations)

	// Test TotalPhases
	assert.Equal(t, 1, graph.TotalPhases())
	assert.Equal(t, 1, graph.TotalFinallyPhases())

	// Test GetActionsByPhase
	phase0 := graph.GetActionsByPhase(0)
	assert.Len(t, phase0, 3)

	// Test out of bounds
	assert.Nil(t, graph.GetActionsByPhase(5))
}

func TestExpandedAction_Helpers(t *testing.T) {
	// Test non-forEach action
	regular := &ExpandedAction{
		Action:       &Action{Name: "deploy"},
		ExpandedName: "deploy",
		MaterializedInputs: map[string]any{
			"env": "production",
		},
	}
	assert.False(t, regular.HasDeferredInputs())
	assert.False(t, regular.IsForEachIteration())
	assert.Equal(t, "deploy", regular.GetOriginalName())
	assert.Equal(t, "deploy", regular.GetExpandedName())

	// Test forEach action
	forEach := &ExpandedAction{
		Action:       &Action{Name: "deploy"},
		ExpandedName: "deploy[0]",
		DeferredInputs: map[string]*DeferredValue{
			"artifact": {OriginalExpr: "__actions.build.results", Deferred: true},
		},
		ForEachMetadata: &ForEachExpansionMetadata{
			ExpandedFrom: "deploy",
			Index:        0,
			Item:         "us-east",
		},
	}
	assert.True(t, forEach.HasDeferredInputs())
	assert.True(t, forEach.IsForEachIteration())
	assert.Equal(t, "deploy", forEach.GetOriginalName())
	assert.Equal(t, "deploy[0]", forEach.GetExpandedName())
}

func TestParseActionsRefsForGraph(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected []string
	}{
		{
			name:     "dot notation",
			input:    "__actions.build.results.artifact",
			expected: []string{"build"},
		},
		{
			name:     "bracket notation double quotes",
			input:    `__actions["deploy"].results`,
			expected: []string{"deploy"},
		},
		{
			name:     "bracket notation single quotes",
			input:    `__actions['test'].results`,
			expected: []string{"test"},
		},
		{
			name:     "forEach expanded name",
			input:    `__actions["deploy[0]"].results`,
			expected: []string{"deploy[0]"},
		},
		{
			name:     "multiple references",
			input:    `__actions.build.results + __actions.test.output`,
			expected: []string{"build", "test"},
		},
		{
			name:     "no match",
			input:    `some random string`,
			expected: []string{},
		},
		{
			name:     "template syntax",
			input:    `{{ .__actions.deploy.results }}`,
			expected: []string{"deploy"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := parseActionsRefsForGraph(tt.input)
			assert.ElementsMatch(t, tt.expected, result)
		})
	}
}

func TestEvaluateForEachArray(t *testing.T) {
	ctx := context.Background()

	tests := []struct {
		name        string
		forEach     *spec.ForEachClause
		data        map[string]any
		expected    []any
		expectError bool
	}{
		{
			name: "string array from resolver",
			forEach: &spec.ForEachClause{
				In: rslvrRef("regions"),
			},
			data: map[string]any{
				"regions": []any{"a", "b", "c"},
			},
			expected: []any{"a", "b", "c"},
		},
		{
			name: "array from expression",
			forEach: &spec.ForEachClause{
				In: graphExprRef("[1, 2, 3]"),
			},
			data:     nil,
			expected: []any{int64(1), int64(2), int64(3)},
		},
		{
			name: "nil in value returns error",
			forEach: &spec.ForEachClause{
				In: literalRef(nil),
			},
			data:        nil,
			expected:    nil,
			expectError: true, // literalRef(nil) creates empty value reference which errors
		},
		{
			name:        "nil forEach",
			forEach:     nil,
			expectError: true,
		},
		{
			name:        "nil In field",
			forEach:     &spec.ForEachClause{},
			expectError: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := evaluateForEachArray(ctx, tt.forEach, tt.data)
			if tt.expectError {
				assert.Error(t, err)
			} else {
				require.NoError(t, err)
				assert.Equal(t, tt.expected, result)
			}
		})
	}
}

func TestBuildGraph_EmptyForEach(t *testing.T) {
	ctx := context.Background()
	resolverData := map[string]any{
		"regions": []any{},
	}

	w := &Workflow{
		Actions: map[string]*Action{
			"deploy": {
				Provider: "shell",
				ForEach: &spec.ForEachClause{
					In: rslvrRef("regions"),
				},
			},
		},
	}

	graph, err := BuildGraph(ctx, w, resolverData, nil)
	require.NoError(t, err)

	// Should have no actions since forEach array is empty
	assert.Empty(t, graph.Actions)
	assert.Nil(t, graph.ExecutionOrder)
}

func TestBuildGraph_MultipleForEachChained(t *testing.T) {
	ctx := context.Background()
	resolverData := map[string]any{
		"apps":    []any{"app1", "app2"},
		"regions": []any{"us", "eu"},
	}

	w := &Workflow{
		Actions: map[string]*Action{
			"build": {
				Provider: "shell",
				ForEach: &spec.ForEachClause{
					Item: "app",
					In:   rslvrRef("apps"),
				},
			},
			"deploy": {
				Provider:  "shell",
				DependsOn: []string{"build"},
				ForEach: &spec.ForEachClause{
					Item: "region",
					In:   rslvrRef("regions"),
				},
			},
		},
	}

	graph, err := BuildGraph(ctx, w, resolverData, nil)
	require.NoError(t, err)

	// Should have 4 actions: 2 build + 2 deploy
	assert.Len(t, graph.Actions, 4)

	// Each deploy should depend on all builds
	for _, deployName := range []string{"deploy[0]", "deploy[1]"} {
		deps := graph.Actions[deployName].Dependencies
		assert.ElementsMatch(t, []string{"build[0]", "build[1]"}, deps)
	}

	// Should have 2 phases
	require.Len(t, graph.ExecutionOrder, 2)
	assert.ElementsMatch(t, []string{"build[0]", "build[1]"}, graph.ExecutionOrder[0])
	assert.ElementsMatch(t, []string{"deploy[0]", "deploy[1]"}, graph.ExecutionOrder[1])
}

func TestExtractActionsRefsFromDeferred(t *testing.T) {
	tests := []struct {
		name     string
		deferred *DeferredValue
		expected []string
	}{
		{
			name:     "nil deferred",
			deferred: nil,
			expected: nil,
		},
		{
			name: "expression with single ref",
			deferred: &DeferredValue{
				OriginalExpr: "__actions.build.results",
				Deferred:     true,
			},
			expected: []string{"build"},
		},
		{
			name: "expression with multiple refs",
			deferred: &DeferredValue{
				OriginalExpr: "__actions.build.results + __actions.test.output",
				Deferred:     true,
			},
			expected: []string{"build", "test"},
		},
		{
			name: "template with ref",
			deferred: &DeferredValue{
				OriginalTmpl: "{{ .__actions.deploy.results.url }}",
				Deferred:     true,
			},
			expected: []string{"deploy"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := extractActionsRefsFromDeferred(tt.deferred)
			assert.ElementsMatch(t, tt.expected, result)
		})
	}
}

func TestGetFinallyActionsByPhase(t *testing.T) {
	t.Run("negative phase returns nil", func(t *testing.T) {
		g := &Graph{}
		assert.Nil(t, g.GetFinallyActionsByPhase(-1))
	})

	t.Run("phase out of range returns nil", func(t *testing.T) {
		g := &Graph{FinallyOrder: [][]string{{"action1"}}}
		assert.Nil(t, g.GetFinallyActionsByPhase(5))
	})

	t.Run("valid phase with known actions", func(t *testing.T) {
		action1 := &ExpandedAction{Action: &Action{Name: "cleanup"}, ExpandedName: "cleanup"}
		g := &Graph{
			FinallyOrder: [][]string{{"cleanup"}},
			Actions:      map[string]*ExpandedAction{"cleanup": action1},
		}
		result := g.GetFinallyActionsByPhase(0)
		assert.Len(t, result, 1)
		assert.Equal(t, action1, result[0])
	})

	t.Run("valid phase with missing action", func(t *testing.T) {
		g := &Graph{
			FinallyOrder: [][]string{{"missing"}},
			Actions:      map[string]*ExpandedAction{},
		}
		result := g.GetFinallyActionsByPhase(0)
		assert.Empty(t, result)
	})
}

func TestEvaluateForEachArray_TypeConversions(t *testing.T) {
	ctx := context.Background()

	t.Run("[]string array", func(t *testing.T) {
		result, err := evaluateForEachArray(ctx, &spec.ForEachClause{
			In: rslvrRef("names"),
		}, map[string]any{"names": []string{"a", "b", "c"}})
		require.NoError(t, err)
		assert.Equal(t, []any{"a", "b", "c"}, result)
	})

	t.Run("[]int array", func(t *testing.T) {
		result, err := evaluateForEachArray(ctx, &spec.ForEachClause{
			In: rslvrRef("counts"),
		}, map[string]any{"counts": []int{1, 2, 3}})
		require.NoError(t, err)
		assert.Equal(t, []any{1, 2, 3}, result)
	})

	t.Run("[]float64 array", func(t *testing.T) {
		result, err := evaluateForEachArray(ctx, &spec.ForEachClause{
			In: rslvrRef("floats"),
		}, map[string]any{"floats": []float64{1.1, 2.2, 3.3}})
		require.NoError(t, err)
		assert.Equal(t, []any{1.1, 2.2, 3.3}, result)
	})

	t.Run("unsupported type returns error", func(t *testing.T) {
		_, err := evaluateForEachArray(ctx, &spec.ForEachClause{
			In: rslvrRef("mapval"),
		}, map[string]any{"mapval": map[string]any{"key": "val"}})
		assert.Error(t, err)
	})
}

// TestBuildGraph_Finally_WhenCondition_AutoDep verifies that a finally action with
// a when condition referencing __actions.<name> from the main section has the
// reference recorded in CrossSectionRefs (not Dependencies), since cross-section
// ordering is guaranteed structurally and does not affect FinallyOrder phase
// computation.
func TestBuildGraph_Finally_WhenCondition_AutoDep(t *testing.T) {
	ctx := context.Background()
	w := &Workflow{
		Actions: map[string]*Action{
			"build": {Provider: "shell"},
		},
		Finally: map[string]*Action{
			"report": {
				Provider: "shell",
				// when references a regular action — dependency is auto-inferred
				When: &spec.Condition{Expr: graphCelExpr("__actions.build.status == 'succeeded'")},
				Inputs: map[string]*spec.ValueRef{
					"message": literalRef("done"),
				},
			},
		},
	}

	graph, err := BuildGraph(ctx, w, nil, nil)
	require.NoError(t, err)

	// report's Dependencies must be empty — "build" is in a different section and
	// cross-section ordering is guaranteed structurally, not via FinallyOrder phases.
	report := graph.Actions["report"]
	require.NotNil(t, report)
	assert.Empty(t, report.Dependencies,
		"finally action Dependencies must not contain cross-section refs")

	// "build" must appear in CrossSectionRefs instead (informational traceability)
	assert.Contains(t, report.CrossSectionRefs, "build",
		"finally action with when referencing __actions.build should record build in CrossSectionRefs")

	// FinallyOrder must still have exactly one phase containing report
	require.Len(t, graph.FinallyOrder, 1)
	assert.Contains(t, graph.FinallyOrder[0], "report")
}

// TestBuildGraph_Finally_WhenCondition_IntraSection verifies that a finally action
// with a when condition referencing another finally action produces correct
// intra-section phase ordering.
func TestBuildGraph_Finally_WhenCondition_IntraSection(t *testing.T) {
	ctx := context.Background()
	w := &Workflow{
		Finally: map[string]*Action{
			"cleanup-a": {Provider: "shell"},
			"cleanup-b": {
				Provider: "shell",
				// when references another finally action — dep must produce phase ordering
				When: &spec.Condition{Expr: graphCelExpr("__actions['cleanup-a'].status == 'succeeded'")},
				Inputs: map[string]*spec.ValueRef{
					"message": literalRef("b done"),
				},
			},
		},
	}

	graph, err := BuildGraph(ctx, w, nil, nil)
	require.NoError(t, err)

	cleanupB := graph.Actions["cleanup-b"]
	require.NotNil(t, cleanupB)
	assert.Contains(t, cleanupB.Dependencies, "cleanup-a",
		"intra-finally when condition dep should be auto-inferred")

	// cleanup-a must be scheduled before cleanup-b
	require.Len(t, graph.FinallyOrder, 2)
	assert.Equal(t, []string{"cleanup-a"}, graph.FinallyOrder[0])
	assert.Equal(t, []string{"cleanup-b"}, graph.FinallyOrder[1])
}

// BenchmarkBuildGraph_AutoDeps measures the cost of auto-dependency inference
// for a workflow with many actions each referencing __actions in their inputs.
func BenchmarkBuildGraph_AutoDeps(b *testing.B) {
	ctx := context.Background()

	// Build a workflow where each action depends on the previous via __actions refs
	// (linear chain of 50 actions).
	const n = 50
	actions := make(map[string]*Action, n)
	for i := 0; i < n; i++ {
		name := fmt.Sprintf("action-%02d", i)
		a := &Action{Provider: "shell"}
		if i > 0 {
			prevName := fmt.Sprintf("action-%02d", i-1)
			a.Inputs = map[string]*spec.ValueRef{
				"prev_result": graphExprRef("__actions." + prevName + ".results.output"),
			}
		} else {
			a.Inputs = map[string]*spec.ValueRef{
				"command": literalRef("echo start"),
			}
		}
		actions[name] = a
	}

	w := &Workflow{Actions: actions}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, err := BuildGraph(ctx, w, nil, nil)
		if err != nil {
			b.Fatal(err)
		}
	}
}

func TestConditionReferencesActions(t *testing.T) {
	tests := []struct {
		name       string
		when       *spec.Condition
		aliases    []string
		wantResult bool
	}{
		{
			name:       "nil condition",
			when:       nil,
			wantResult: false,
		},
		{
			name:       "nil expr",
			when:       &spec.Condition{Expr: nil},
			wantResult: false,
		},
		{
			name:       "resolver-only expression",
			when:       &spec.Condition{Expr: graphCelExpr("_.environment == 'prod'")},
			wantResult: false,
		},
		{
			name:       "references __actions",
			when:       &spec.Condition{Expr: graphCelExpr("__actions.build.results.status == 'success'")},
			wantResult: true,
		},
		{
			name:       "references __cwd",
			when:       &spec.Condition{Expr: graphCelExpr("__cwd == '/tmp'")},
			wantResult: true,
		},
		{
			name:       "references __outputDir",
			when:       &spec.Condition{Expr: graphCelExpr("__outputDir == '/tmp/out'")},
			wantResult: true,
		},
		{
			name:       "references __request",
			when:       &spec.Condition{Expr: graphCelExpr("__request.authenticated == true")},
			wantResult: false,
		},
		{
			name:       "references __execution",
			when:       &spec.Condition{Expr: graphCelExpr("__execution.dryRun == true")},
			wantResult: true,
		},
		{
			name:       "references alias",
			when:       &spec.Condition{Expr: graphCelExpr("myalias.results.status == 'success'")},
			aliases:    []string{"myalias"},
			wantResult: true,
		},
		{
			name:       "alias not in list",
			when:       &spec.Condition{Expr: graphCelExpr("myalias.results.status == 'success'")},
			aliases:    []string{"otheralias"},
			wantResult: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := conditionReferencesActions(tc.when, tc.aliases)
			assert.Equal(t, tc.wantResult, got)
		})
	}
}

func TestBuildGraph_WhenSkipped_ResolverOnlyConditionFalse(t *testing.T) {
	ctx := context.Background()
	w := &Workflow{
		Actions: map[string]*Action{
			"deploy": {
				Provider: "shell",
				When:     &spec.Condition{Expr: graphCelExpr("_.environment == 'prod'")},
				Inputs: map[string]*spec.ValueRef{
					"command": graphExprRef("_.deploy_cmd"),
				},
			},
		},
	}

	// Resolver data where environment != 'prod' → condition is false
	resolverData := map[string]any{
		"environment": "dev",
	}

	graph, err := BuildGraph(ctx, w, resolverData, nil)
	require.NoError(t, err)
	require.Contains(t, graph.Actions, "deploy")

	action := graph.Actions["deploy"]
	assert.True(t, action.WhenSkipped, "action should be pre-skipped when resolver-only condition is false")
	assert.Empty(t, action.MaterializedInputs, "inputs should not be materialized for pre-skipped action")
	assert.Empty(t, action.DeferredInputs)
}

func TestBuildGraph_WhenSkipped_ResolverOnlyConditionTrue(t *testing.T) {
	ctx := context.Background()
	w := &Workflow{
		Actions: map[string]*Action{
			"deploy": {
				Provider: "shell",
				When:     &spec.Condition{Expr: graphCelExpr("_.environment == 'prod'")},
				Inputs: map[string]*spec.ValueRef{
					"command": literalRef("kubectl apply"),
				},
			},
		},
	}

	// Resolver data where environment == 'prod' → condition is true
	resolverData := map[string]any{
		"environment": "prod",
	}

	graph, err := BuildGraph(ctx, w, resolverData, nil)
	require.NoError(t, err)
	require.Contains(t, graph.Actions, "deploy")

	action := graph.Actions["deploy"]
	assert.False(t, action.WhenSkipped, "action should NOT be pre-skipped when condition is true")
	assert.Equal(t, "kubectl apply", action.MaterializedInputs["command"])
}

func TestBuildGraph_WhenSkipped_ActionsRefNotEvaluatedAtBuildTime(t *testing.T) {
	ctx := context.Background()
	w := &Workflow{
		Actions: map[string]*Action{
			"build": {
				Provider: "shell",
				Inputs: map[string]*spec.ValueRef{
					"command": literalRef("go build"),
				},
			},
			"deploy": {
				Provider:  "shell",
				DependsOn: []string{"build"},
				When:      &spec.Condition{Expr: graphCelExpr("__actions.build.results.status == 'success'")},
				Inputs: map[string]*spec.ValueRef{
					"command": literalRef("kubectl apply"),
				},
			},
		},
	}

	graph, err := BuildGraph(ctx, w, nil, nil)
	require.NoError(t, err)
	require.Contains(t, graph.Actions, "deploy")

	action := graph.Actions["deploy"]
	assert.False(t, action.WhenSkipped, "action with __actions ref should NOT be pre-evaluated")
	assert.Equal(t, "kubectl apply", action.MaterializedInputs["command"])
}

func TestBuildGraph_WhenSkipped_MissingResolverKeyFallsThrough(t *testing.T) {
	ctx := context.Background()
	w := &Workflow{
		Actions: map[string]*Action{
			"deploy": {
				Provider: "shell",
				When:     &spec.Condition{Expr: graphCelExpr("_.missing_key == 'prod'")},
				Inputs: map[string]*spec.ValueRef{
					"command": literalRef("echo hello"),
				},
			},
		},
	}

	// Resolver data that doesn't have 'missing_key' — Evaluate will error.
	// Should fall through to normal materialization.
	resolverData := map[string]any{
		"other": "value",
	}

	graph, err := BuildGraph(ctx, w, resolverData, nil)
	require.NoError(t, err)
	require.Contains(t, graph.Actions, "deploy")

	action := graph.Actions["deploy"]
	assert.False(t, action.WhenSkipped, "should fall through when evaluation fails")
	assert.Equal(t, "echo hello", action.MaterializedInputs["command"])
}

func TestBuildGraph_WhenSkipped_PreventsInputMaterializationError(t *testing.T) {
	t.Run("resolver-gated action referencing skipped resolver", func(t *testing.T) {
		// Action has a when condition referencing resolver data, AND inputs that
		// reference resolver data from a resolver that was skipped (so the key doesn't exist).
		// Early when-skip prevents failing with "no such key" during input materialization.
		ctx := context.Background()
		w := &Workflow{
			Actions: map[string]*Action{
				"deploy": {
					Provider: "shell",
					When:     &spec.Condition{Expr: graphCelExpr("_.should_deploy == true")},
					Inputs: map[string]*spec.ValueRef{
						"command": graphExprRef("_.nonexistent_deploy_config"),
					},
				},
			},
		}

		resolverData := map[string]any{
			"should_deploy": false,
		}

		graph, err := BuildGraph(ctx, w, resolverData, nil)
		require.NoError(t, err, "should not error when when-condition is false and inputs reference missing keys")
		require.Contains(t, graph.Actions, "deploy")

		action := graph.Actions["deploy"]
		assert.True(t, action.WhenSkipped)
		assert.Empty(t, action.MaterializedInputs)
	})

	t.Run("request-gated action referencing skipped resolver in CLI mode", func(t *testing.T) {
		w := &Workflow{
			Actions: map[string]*Action{
				"deploy": {
					Provider: "shell",
					When:     &spec.Condition{Expr: graphCelExpr("__request.authenticated")},
					Inputs: map[string]*spec.ValueRef{
						"config": rslvrRef("apiConfig"),
					},
				},
			},
		}

		// CLI mode (default unauthenticated __request): apiConfig resolver was skipped so
		// resolverData omits "apiConfig"; BuildGraph must pre-skip without materializing inputs.
		cliGraph, err := BuildGraph(context.Background(), w, map[string]any{}, nil)
		require.NoError(t, err, "should short-circuit input materialization when __request condition is false")
		require.Contains(t, cliGraph.Actions, "deploy")
		assert.True(t, cliGraph.Actions["deploy"].WhenSkipped)
		assert.Empty(t, cliGraph.Actions["deploy"].MaterializedInputs)

		// Authenticated API mode: condition evaluates true and apiConfig input materializes.
		apiCtx := spec.WithRequestMetadata(context.Background(), map[string]any{
			"authenticated": true,
		})
		apiGraph, err := BuildGraph(apiCtx, w, map[string]any{"apiConfig": "https://api.example.org"}, nil)
		require.NoError(t, err)
		require.Contains(t, apiGraph.Actions, "deploy")
		assert.False(t, apiGraph.Actions["deploy"].WhenSkipped)
		assert.Equal(t, "https://api.example.org", apiGraph.Actions["deploy"].MaterializedInputs["config"])
	})
}

func TestBuildGraph_WhenSkipped_ForEachAction(t *testing.T) {
	ctx := context.Background()
	w := &Workflow{
		Actions: map[string]*Action{
			"deploy": {
				Provider: "shell",
				When:     &spec.Condition{Expr: graphCelExpr("_.enabled == true")},
				ForEach: &spec.ForEachClause{
					In: &spec.ValueRef{Literal: []any{"a", "b", "c"}},
				},
				Inputs: map[string]*spec.ValueRef{
					"command": literalRef("echo deploy"),
				},
			},
		},
	}

	resolverData := map[string]any{
		"enabled": false,
	}

	graph, err := BuildGraph(ctx, w, resolverData, nil)
	require.NoError(t, err)

	// All forEach iterations should be pre-skipped
	for name, action := range graph.Actions {
		assert.True(t, action.WhenSkipped, "forEach iteration %s should be pre-skipped", name)
		assert.Empty(t, action.MaterializedInputs)
	}
}

func TestBuildGraph_WhenNullConditionNotSkipped(t *testing.T) {
	ctx := context.Background()

	// Unmarshalling JSON `null` into a value Condition yields Condition{Expr: nil};
	// passing `&nullCond` exercises the When.Expr != nil guard in createExpandedAction.
	var nullCond spec.Condition
	require.NoError(t, json.Unmarshal([]byte("null"), &nullCond))
	assert.Nil(t, nullCond.Expr)

	w := &Workflow{
		Actions: map[string]*Action{
			"deploy": {
				Provider: "shell",
				When:     &nullCond,
				Inputs: map[string]*spec.ValueRef{
					"command": literalRef("echo deploy"),
				},
			},
		},
	}

	graph, err := BuildGraph(ctx, w, map[string]any{"env": "dev"}, nil)
	require.NoError(t, err)
	require.Contains(t, graph.Actions, "deploy")

	act := graph.Actions["deploy"]
	assert.False(t, act.WhenSkipped, "unset/null condition must not pre-skip action")
	assert.Equal(t, "echo deploy", act.MaterializedInputs["command"])
}

func TestBuildGraph_RetryUntilImplicitDependencies(t *testing.T) {
	ctx := context.Background()
	w := &Workflow{
		Actions: map[string]*Action{
			"gate": {
				Provider: "http",
			},
			"startJob": {
				Provider: "http",
			},
			"waitJob": {
				Provider: "http",
				Retry: &RetryConfig{
					MaxAttempts: 5,
					RetryIf:     graphCelExpr(`__error.statusCode == 429 && __actions.gate.status == "succeeded"`),
					Until:       graphCelExpr(`__result.jobId == __actions.startJob.results.id && __result.status == "done"`),
				},
			},
		},
	}

	graph, err := BuildGraph(ctx, w, nil, nil)
	require.NoError(t, err)
	assert.Equal(t, [][]string{{"gate", "startJob"}, {"waitJob"}}, graph.ExecutionOrder)
	assert.Equal(t, []string{"gate", "startJob"}, graph.Actions["waitJob"].Dependencies)
}

func TestWorkflowStageLabel(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		section     string
		phase       int
		totalPhases int
		want        string
	}{
		{name: "actions phase 1", section: "actions", phase: 1, totalPhases: 1, want: "Action Phase 1"},
		{name: "actions phase 2", section: "actions", phase: 2, totalPhases: 3, want: "Action Phase 2"},
		{name: "empty section defaults to actions", section: "", phase: 0, totalPhases: 0, want: "Action Phase 1"},
		{name: "single finally phase", section: "finally", phase: 1, totalPhases: 1, want: "Finally"},
		{name: "multi finally phase 1", section: "finally", phase: 1, totalPhases: 2, want: "Finally Phase 1"},
		{name: "multi finally phase 2", section: "finally", phase: 2, totalPhases: 2, want: "Finally Phase 2"},
		{name: "finally phase > 1 with zero total still numbers phase", section: "finally", phase: 2, totalPhases: 0, want: "Finally Phase 2"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, WorkflowStageLabel(tc.section, tc.phase, tc.totalPhases))
		})
	}
}

// BenchmarkParseActionsRefsForGraph measures the cost of the string-scanner
// reference extractor on a realistic multi-reference expression.
func BenchmarkParseActionsRefsForGraph(b *testing.B) {
	expr := `__actions.build.results.artifact + " " + __actions.test.results.summary + " " + __actions["deploy"].results.status`
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = parseActionsRefsForGraph(expr)
	}
}
