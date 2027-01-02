// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package action

import (
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/celexp"
	"github.com/oakwood-commons/scafctl/pkg/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFilterWorkflowActions(t *testing.T) {
	t.Parallel()

	baseWorkflow := &Workflow{
		Actions: map[string]*Action{
			"setup":  {Name: "setup"},
			"build":  {Name: "build", DependsOn: []string{"setup"}},
			"test":   {Name: "test", DependsOn: []string{"build"}},
			"lint":   {Name: "lint", DependsOn: []string{"setup"}},
			"deploy": {Name: "deploy", DependsOn: []string{"test", "lint"}, Alias: "d"},
		},
		Finally: map[string]*Action{
			"cleanup": {Name: "cleanup"},
		},
		ResultSchemaMode: ResultSchemaModeError,
	}

	tests := []struct {
		name        string
		targets     []string
		wantActions []string
		wantFinally []string
		wantErr     string
	}{
		{
			name:        "empty targets returns all",
			targets:     nil,
			wantActions: []string{"setup", "build", "test", "lint", "deploy"},
			wantFinally: []string{"cleanup"},
		},
		{
			name:        "single action no deps",
			targets:     []string{"setup"},
			wantActions: []string{"setup"},
			wantFinally: []string{"cleanup"},
		},
		{
			name:        "single action with transitive deps",
			targets:     []string{"test"},
			wantActions: []string{"setup", "build", "test"},
			wantFinally: []string{"cleanup"},
		},
		{
			name:        "multiple targets merge deps",
			targets:     []string{"test", "lint"},
			wantActions: []string{"setup", "build", "test", "lint"},
			wantFinally: []string{"cleanup"},
		},
		{
			name:        "alias resolves to action",
			targets:     []string{"d"},
			wantActions: []string{"setup", "build", "test", "lint", "deploy"},
			wantFinally: []string{"cleanup"},
		},
		{
			name:    "unknown action errors",
			targets: []string{"nonexistent"},
			wantErr: `action "nonexistent" not found in workflow`,
		},
		{
			name:        "finally always included",
			targets:     []string{"setup"},
			wantActions: []string{"setup"},
			wantFinally: []string{"cleanup"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			result, err := FilterWorkflowActions(baseWorkflow, tt.targets)
			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
				return
			}
			require.NoError(t, err)
			require.NotNil(t, result)

			// Check actions
			gotActions := make([]string, 0, len(result.Actions))
			for name := range result.Actions {
				gotActions = append(gotActions, name)
			}
			assert.ElementsMatch(t, tt.wantActions, gotActions)

			// Check finally always present
			gotFinally := make([]string, 0, len(result.Finally))
			for name := range result.Finally {
				gotFinally = append(gotFinally, name)
			}
			assert.ElementsMatch(t, tt.wantFinally, gotFinally)

			// Check result schema mode preserved
			assert.Equal(t, baseWorkflow.ResultSchemaMode, result.ResultSchemaMode)
		})
	}
}

func TestFilterWorkflowActions_NilWorkflow(t *testing.T) {
	t.Parallel()
	result, err := FilterWorkflowActions(nil, []string{"test"})
	require.NoError(t, err)
	assert.Nil(t, result)
}

func TestFilterWorkflowActions_MissingDependency(t *testing.T) {
	t.Parallel()

	// Action "build" depends on "missing" which doesn't exist in the workflow.
	// collectDeps should skip missing deps without adding nil entries.
	w := &Workflow{
		Actions: map[string]*Action{
			"build": {Name: "build", DependsOn: []string{"missing"}},
		},
	}

	result, err := FilterWorkflowActions(w, []string{"build"})
	require.NoError(t, err)
	require.NotNil(t, result)

	// Should only contain "build", not "missing"
	assert.Len(t, result.Actions, 1)
	assert.NotNil(t, result.Actions["build"])
	assert.Nil(t, result.Actions["missing"], "missing dep should not appear in filtered actions")
}

func TestFilterWorkflowActions_ExplicitExcluded(t *testing.T) {
	t.Parallel()

	w := &Workflow{
		Actions: map[string]*Action{
			"build": {Name: "build"},
			"test":  {Name: "test", DependsOn: []string{"build"}},
			"info":  {Name: "info", Explicit: true},
		},
		Finally: map[string]*Action{
			"cleanup": {Name: "cleanup"},
		},
	}

	// Bare invocation excludes explicit
	result, err := FilterWorkflowActions(w, nil)
	require.NoError(t, err)
	assert.Len(t, result.Actions, 2)
	assert.NotNil(t, result.Actions["build"])
	assert.NotNil(t, result.Actions["test"])
	assert.Nil(t, result.Actions["info"])
	assert.Len(t, result.Finally, 1)

	// Explicit naming includes explicit
	result, err = FilterWorkflowActions(w, []string{"info"})
	require.NoError(t, err)
	assert.Len(t, result.Actions, 1)
	assert.NotNil(t, result.Actions["info"])
}

func TestFilterWorkflowActions_ExplicitAsDepIncluded(t *testing.T) {
	t.Parallel()

	w := &Workflow{
		Actions: map[string]*Action{
			"setup":  {Name: "setup", Explicit: true},
			"deploy": {Name: "deploy", DependsOn: []string{"setup"}},
		},
	}

	// Naming "deploy" pulls in explicit "setup" via deps
	result, err := FilterWorkflowActions(w, []string{"deploy"})
	require.NoError(t, err)
	assert.Len(t, result.Actions, 2)
	assert.NotNil(t, result.Actions["setup"])
	assert.NotNil(t, result.Actions["deploy"])
}

func TestFilterWorkflowActions_AllExplicit(t *testing.T) {
	t.Parallel()

	w := &Workflow{
		Actions: map[string]*Action{
			"info":  {Name: "info", Explicit: true},
			"debug": {Name: "debug", Explicit: true},
		},
	}

	// Bare invocation with all explicit results in empty actions
	result, err := FilterWorkflowActions(w, nil)
	require.NoError(t, err)
	assert.Len(t, result.Actions, 0)
}

func TestFilterWorkflowActions_ExplicitDepPreserved(t *testing.T) {
	t.Parallel()

	w := &Workflow{
		Actions: map[string]*Action{
			"setup":  {Name: "setup", Explicit: true},
			"deploy": {Name: "deploy", DependsOn: []string{"setup"}},
		},
	}

	// Bare invocation: "deploy" is non-explicit and depends on "setup" (explicit).
	// The dependency closure must pull "setup" in so the graph is valid.
	result, err := FilterWorkflowActions(w, nil)
	require.NoError(t, err)
	assert.Len(t, result.Actions, 2)
	assert.NotNil(t, result.Actions["setup"], "explicit dep should be preserved")
	assert.NotNil(t, result.Actions["deploy"])
}

func TestFilterWorkflowActions_NoExplicitUnchanged(t *testing.T) {
	t.Parallel()

	w := &Workflow{
		Actions: map[string]*Action{
			"build": {Name: "build"},
			"test":  {Name: "test"},
		},
	}

	// No explicit actions — returns original workflow
	result, err := FilterWorkflowActions(w, nil)
	require.NoError(t, err)
	assert.Equal(t, w, result, "should return original workflow when no explicit actions exist")
}

func TestFilterWorkflowActions_InferredActionReferences(t *testing.T) {
	t.Parallel()

	artifactExpr := celexp.Expression("__actions.build.results.path")
	prepWhenExpr := celexp.Expression("__actions.prep.results.ready == true")

	w := &Workflow{
		Actions: map[string]*Action{
			"prep": {
				Name:     "prep",
				Explicit: true,
			},
			"build": {
				Name: "build",
				When: &spec.Condition{Expr: &prepWhenExpr},
			},
			"deploy": {
				Name:     "deploy",
				Explicit: true,
				Inputs: map[string]*spec.ValueRef{
					"artifact": {Expr: &artifactExpr},
				},
			},
			"unrelated": {
				Name: "unrelated",
			},
		},
	}

	// Targeting "deploy" pulls in "build" (via __actions.build in inputs) and
	// "prep" (via __actions.prep in build.when), while excluding "unrelated".
	targeted, err := FilterWorkflowActions(w, []string{"deploy"})
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"prep", "build", "deploy"}, func() []string {
		names := make([]string, 0, len(targeted.Actions))
		for k := range targeted.Actions {
			names = append(names, k)
		}
		return names
	}())

	// Bare invocation pulls explicit "prep" because default "build" references
	// __actions.prep, while excluding explicit "deploy".
	bare, err := FilterWorkflowActions(w, nil)
	require.NoError(t, err)
	assert.NotNil(t, bare.Actions["prep"])
	assert.NotNil(t, bare.Actions["build"])
	assert.NotNil(t, bare.Actions["unrelated"])
	assert.Nil(t, bare.Actions["deploy"])
}

func TestFilterWorkflowActions_InferredRetryReferences(t *testing.T) {
	t.Parallel()

	retryIfExpr := celexp.Expression(`__error.statusCode == 429 && __actions.ratePolicy.results.retry == true`)
	untilExpr := celexp.Expression(`__result.jobId == __actions.startJob.results.id && __result.status == "done"`)

	w := &Workflow{
		Actions: map[string]*Action{
			"ratePolicy": {
				Name:     "ratePolicy",
				Explicit: true,
			},
			"startJob": {
				Name:     "startJob",
				Explicit: true,
			},
			"waitJob": {
				Name: "waitJob",
				Retry: &RetryConfig{
					MaxAttempts: 5,
					RetryIf:     &retryIfExpr,
					Until:       &untilExpr,
				},
			},
			"otherExplicit": {
				Name:     "otherExplicit",
				Explicit: true,
			},
		},
	}

	targeted, err := FilterWorkflowActions(w, []string{"waitJob"})
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"ratePolicy", "startJob", "waitJob"}, func() []string {
		names := make([]string, 0, len(targeted.Actions))
		for k := range targeted.Actions {
			names = append(names, k)
		}
		return names
	}())

	bare, err := FilterWorkflowActions(w, nil)
	require.NoError(t, err)
	assert.NotNil(t, bare.Actions["ratePolicy"])
	assert.NotNil(t, bare.Actions["startJob"])
	assert.NotNil(t, bare.Actions["waitJob"])
	assert.Nil(t, bare.Actions["otherExplicit"])
}

func TestFilterWorkflowActions_InternalVisibilityAndHints(t *testing.T) {
	t.Parallel()

	w := &Workflow{
		Actions: map[string]*Action{
			"deploy": {
				Name:      "deploy",
				DependsOn: []string{"prepareStage"},
			},
			"initRepo": {
				Name:      "initRepo",
				Alias:     "init",
				Explicit:  true,
				DependsOn: []string{"fetchMeta"},
			},
			"prepareStage": {
				Name:     "prepareStage",
				Internal: true,
			},
			"fetchMeta": {
				Name:     "fetchMeta",
				Explicit: true,
				Internal: true,
			},
		},
	}

	// Direct execution of an internal action remains allowed for debugging/testing.
	directInternal, err := FilterWorkflowActions(w, []string{"fetchMeta"})
	require.NoError(t, err)
	assert.Contains(t, directInternal.Actions, "fetchMeta")

	// Bare invocation runs default workflow including internal non-explicit steps,
	// and excludes explicit internal steps not needed by default actions.
	bare, err := FilterWorkflowActions(w, nil)
	require.NoError(t, err)
	assert.Contains(t, bare.Actions, "deploy")
	assert.Contains(t, bare.Actions, "prepareStage")
	assert.NotContains(t, bare.Actions, "initRepo")
	assert.NotContains(t, bare.Actions, "fetchMeta")

	// Unknown action error omits internal actions when public actions exist.
	_, err = FilterWorkflowActions(w, []string{"typo"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "available: [deploy initRepo]")
	assert.NotContains(t, err.Error(), "prepareStage")
	assert.NotContains(t, err.Error(), "fetchMeta")

	// VisibleActionNames with includeInternal=true returns all actions.
	assert.Equal(t, []string{"deploy", "fetchMeta", "initRepo", "prepareStage"}, VisibleActionNames(w.Actions, true))

	// When all actions are internal, fallback still lists them instead of an empty list,
	// while nil entries are omitted and rejected as targets.
	allInternal := &Workflow{
		Actions: map[string]*Action{
			"stepB":  {Name: "stepB", Internal: true},
			"stepA":  {Name: "stepA", Internal: true},
			"nilAct": nil,
		},
	}
	_, err = FilterWorkflowActions(allInternal, []string{"nilAct"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "available: [stepA stepB]")
	assert.NotContains(t, err.Error(), "available: [nilAct")
	assert.Empty(t, VisibleActionNames(nil, false))
}

func TestReferencedActionNames(t *testing.T) {
	t.Parallel()

	assert.Empty(t, ReferencedActionNames(nil))
	assert.Empty(t, ReferencedActionNames(&Workflow{}))

	inputExpr := celexp.Expression("__actions.fromInput.results")
	argExpr := celexp.Expression("__actions.fromArg.results")
	whenExpr := celexp.Expression("__actions.fromWhen.results.ready == true")
	retryIfExpr := celexp.Expression("__actions.fromRetryIf.results.retry == true")
	untilExpr := celexp.Expression("__actions.fromUntil.results.done == true")
	finExpr := celexp.Expression("__actions.finallyOnly.status == 'succeeded'")
	selfExpr := celexp.Expression("__actions.orphanSelf.results")

	w := &Workflow{
		Actions: map[string]*Action{
			"byDepChainRoot": {
				Name:      "byDepChainRoot",
				Explicit:  true,
				Internal:  true,
				DependsOn: []string{"byDepChainLeaf"},
			},
			"byDepChainLeaf": {Name: "byDepChainLeaf", Explicit: true, Internal: true},
			"fromInput":      {Name: "fromInput", Explicit: true, Internal: true},
			"fromArg":        {Name: "fromArg", Explicit: true, Internal: true},
			"fromWhen":       {Name: "fromWhen", Explicit: true, Internal: true},
			"fromRetryIf":    {Name: "fromRetryIf", Explicit: true, Internal: true},
			"fromUntil":      {Name: "fromUntil", Explicit: true, Internal: true},
			"finallyOnly":    {Name: "finallyOnly", Explicit: true, Internal: true},
			"deadCycleA": {
				Name:      "deadCycleA",
				Explicit:  true,
				Internal:  true,
				DependsOn: []string{"deadCycleB"},
			},
			"deadCycleB": {
				Name:      "deadCycleB",
				Explicit:  true,
				Internal:  true,
				DependsOn: []string{"deadCycleA"},
			},
			"orphanSelf": {
				Name:     "orphanSelf",
				Explicit: true,
				Internal: true,
				Inputs: map[string]*spec.ValueRef{
					"x": {Expr: &selfExpr},
				},
			},
			"unreferenced": {Name: "unreferenced", Explicit: true, Internal: true},
			"consumer": {
				Name:      "consumer",
				DependsOn: []string{"byDepChainRoot"},
				Inputs: map[string]*spec.ValueRef{
					"in": {Expr: &inputExpr},
				},
				CallRef: spec.CallRef{
					Args: map[string]*spec.ValueRef{
						"arg": {Expr: &argExpr},
					},
				},
				When: &spec.Condition{Expr: &whenExpr},
				Retry: &RetryConfig{
					MaxAttempts: 2,
					RetryIf:     &retryIfExpr,
					Until:       &untilExpr,
				},
			},
		},
		Finally: map[string]*Action{
			"audit": {
				Name: "audit",
				When: &spec.Condition{Expr: &finExpr},
			},
		},
	}

	refs := ReferencedActionNames(w)
	assert.True(t, refs["byDepChainRoot"])
	assert.True(t, refs["byDepChainLeaf"], "transitive internal+explicit dependency must be marked reachable")
	assert.True(t, refs["fromInput"])
	assert.True(t, refs["fromArg"])
	assert.True(t, refs["fromWhen"])
	assert.True(t, refs["fromRetryIf"])
	assert.True(t, refs["fromUntil"])
	assert.False(t, refs["finallyOnly"], "finally-only references never schedule explicit actions")
	assert.False(t, refs["deadCycleA"], "disconnected internal+explicit cycle must not mark actions reachable")
	assert.False(t, refs["deadCycleB"], "disconnected internal+explicit cycle must not mark actions reachable")
	assert.False(t, refs["orphanSelf"], "self-references must not mark an action reachable")
	assert.False(t, refs["unreferenced"])
}

func BenchmarkReferencedActionNames(b *testing.B) {
	inputExpr := celexp.Expression("__actions.helperB.results")
	w := &Workflow{
		Actions: map[string]*Action{
			"entrypoint": {
				Name:      "entrypoint",
				Explicit:  true,
				DependsOn: []string{"helperA"},
				Inputs:    map[string]*spec.ValueRef{"x": {Expr: &inputExpr}},
			},
			"helperA": {Name: "helperA", Explicit: true, Internal: true},
			"helperB": {Name: "helperB", Explicit: true, Internal: true},
			"orphan":  {Name: "orphan", Explicit: true, Internal: true},
		},
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_ = ReferencedActionNames(w)
	}
}

func TestAllActionsExplicit(t *testing.T) {
	t.Parallel()

	whenExpr := celexp.Expression(`_.action == "show"`)
	tests := []struct {
		name     string
		workflow *Workflow
		want     bool
	}{
		{
			name:     "nil workflow",
			workflow: nil,
			want:     false,
		},
		{
			name:     "empty actions",
			workflow: &Workflow{},
			want:     false,
		},
		{
			name: "finally-only workflow",
			workflow: &Workflow{
				Finally: map[string]*Action{
					"cleanup": {Explicit: true},
				},
			},
			want: false,
		},
		{
			name: "only nil action entries",
			workflow: &Workflow{
				Actions: map[string]*Action{
					"ghost": nil,
				},
			},
			want: false,
		},
		{
			name: "mixed explicit and default",
			workflow: &Workflow{
				Actions: map[string]*Action{
					"build":   {Explicit: false},
					"release": {Explicit: true},
				},
			},
			want: false,
		},
		{
			name: "when-gated non-explicit action",
			workflow: &Workflow{
				Actions: map[string]*Action{
					"show":    {When: &spec.Condition{Expr: &whenExpr}},
					"cleanup": {Explicit: true},
				},
			},
			want: false,
		},
		{
			name: "all non-nil actions explicit",
			workflow: &Workflow{
				Actions: map[string]*Action{
					"build": {Explicit: true},
					"lint":  {Explicit: true},
					"nil":   nil,
				},
			},
			want: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, AllActionsExplicit(tc.workflow))
		})
	}
}

func TestHasFinallyActionsAndOutputs(t *testing.T) {
	t.Parallel()

	assert.False(t, HasFinallyActions(nil))
	assert.False(t, HasFinallyActions(&Workflow{}))
	assert.False(t, HasFinallyActions(&Workflow{Finally: map[string]*Action{"nil": nil}}))
	assert.True(t, HasFinallyActions(&Workflow{Finally: map[string]*Action{"cleanup": {Name: "cleanup"}}}))

	assert.False(t, HasWorkflowOutputs(nil))
	assert.False(t, HasWorkflowOutputs(&Workflow{}))
	assert.False(t, HasWorkflowOutputs(&Workflow{Outputs: map[string]*WorkflowOutput{"nil": nil}}))
	assert.True(t, HasWorkflowOutputs(&Workflow{Outputs: map[string]*WorkflowOutput{"summary": {Value: &spec.ValueRef{Literal: "ok"}}}}))
}
