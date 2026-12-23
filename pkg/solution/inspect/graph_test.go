// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package inspect

import (
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/action"
	"github.com/oakwood-commons/scafctl/pkg/celexp"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBuildWorkflowGraph_EffectiveDepsAndFinallyOffset(t *testing.T) {
	t.Parallel()

	t.Run("infers __actions dependencies and offsets finally phases with barrier", func(t *testing.T) {
		t.Parallel()
		exprBuild := celexp.Expression(`__actions.build.results.image`)
		exprDeployRef := celexp.Expression(`__actions.deploy.results.id`)

		sol := &solution.Solution{
			Metadata: solution.Metadata{Name: "release-app"},
			Spec: solution.Spec{
				Workflow: &action.Workflow{
					Actions: map[string]*action.Action{
						"build": {
							Provider: "exec",
						},
						"deploy": {
							Provider: "exec",
							// No authored dependsOn: dependency is inferred from __actions.build.
							Inputs: map[string]*spec.ValueRef{
								"image": {Expr: &exprBuild},
							},
						},
					},
					Finally: map[string]*action.Action{
						"notify": {
							Provider: "http",
							Inputs: map[string]*spec.ValueRef{
								"deployId": {Expr: &exprDeployRef},
							},
						},
						"archive": {
							Provider:  "exec",
							DependsOn: []string{"notify"},
						},
					},
				},
			},
		}

		g := BuildWorkflowGraph(sol)
		require.Equal(t, "release-app", g.Solution)
		require.Len(t, g.Actions, 4)

		byName := make(map[string]WorkflowGraphNode, len(g.Actions))
		for _, n := range g.Actions {
			byName[n.Name] = n
		}

		assert.Equal(t, 1, byName["build"].Phase)
		assert.Equal(t, "Action Phase 1", byName["build"].Stage)
		assert.Equal(t, "actions", byName["build"].Section)
		assert.Empty(t, byName["build"].DependsOn)

		assert.Equal(t, 2, byName["deploy"].Phase)
		assert.Equal(t, "Action Phase 2", byName["deploy"].Stage)
		assert.Equal(t, "actions", byName["deploy"].Section)
		assert.Equal(t, []string{"build"}, byName["deploy"].DependsOn)

		assert.Equal(t, 3, byName["notify"].Phase)
		assert.Equal(t, "Finally Phase 1", byName["notify"].Stage)
		assert.Equal(t, "finally", byName["notify"].Section)
		assert.Equal(t, []string{"deploy"}, byName["notify"].DependsOn)
		assert.Empty(t, byName["notify"].SameSectionDeps)
		assert.Equal(t, []string{"deploy"}, byName["notify"].CrossSectionRefs)

		assert.Equal(t, 4, byName["archive"].Phase)
		assert.Equal(t, "Finally Phase 2", byName["archive"].Stage)
		assert.Equal(t, "finally", byName["archive"].Section)
		assert.Equal(t, []string{"notify"}, byName["archive"].DependsOn)
		assert.Equal(t, []string{"notify"}, byName["archive"].SameSectionDeps)
	})

	t.Run("BuildWorkflowGraphFromWorkflow exposes Conditional, Call label, and SameSectionDeps without barrier edges", func(t *testing.T) {
		t.Parallel()
		condExpr := celexp.Expression(`true`)
		wf := &action.Workflow{
			Actions: map[string]*action.Action{
				"build": {
					Call: "ci/build",
				},
				"deploy": {
					Provider:  "exec",
					DependsOn: []string{"build"},
					When:      &spec.Condition{Expr: &condExpr},
				},
			},
			Finally: map[string]*action.Action{
				"cleanup": {
					Provider: "exec",
				},
			},
		}

		g := BuildWorkflowGraphFromWorkflow(wf)
		require.Empty(t, g.Solution)
		require.Len(t, g.Actions, 3)

		byName := make(map[string]WorkflowGraphNode, len(g.Actions))
		for _, n := range g.Actions {
			byName[n.Name] = n
		}

		assert.Equal(t, "call:ci/build", byName["build"].Provider)
		assert.False(t, byName["build"].Conditional)
		assert.Empty(t, byName["build"].SameSectionDeps)

		assert.True(t, byName["deploy"].Conditional)
		assert.Equal(t, []string{"build"}, byName["deploy"].SameSectionDeps)
		assert.Equal(t, []string{"build"}, byName["deploy"].DependsOn)

		assert.Equal(t, "Action Phase 1", byName["build"].Stage)
		assert.Equal(t, "Action Phase 2", byName["deploy"].Stage)
		assert.Equal(t, 3, byName["cleanup"].Phase)
		assert.Equal(t, "Finally", byName["cleanup"].Stage)
		assert.Equal(t, []string{"deploy"}, byName["cleanup"].DependsOn)
		assert.Empty(t, byName["cleanup"].SameSectionDeps)
	})

	t.Run("finally-only workflow produces nodes starting at phase 1", func(t *testing.T) {
		t.Parallel()
		sol := &solution.Solution{
			Metadata: solution.Metadata{Name: "cleanup-only"},
			Spec: solution.Spec{
				Workflow: &action.Workflow{
					Finally: map[string]*action.Action{
						"cleanup": {Provider: "exec"},
					},
				},
			},
		}

		g := BuildWorkflowGraph(sol)
		require.Len(t, g.Actions, 1)
		assert.Equal(t, "cleanup", g.Actions[0].Name)
		assert.Equal(t, "finally", g.Actions[0].Section)
		assert.Equal(t, 1, g.Actions[0].Phase)
		assert.Equal(t, "Finally", g.Actions[0].Stage)
		assert.Empty(t, g.Actions[0].DependsOn)
	})

	t.Run("splits parallel phases around exclusive actions in both sections", func(t *testing.T) {
		t.Parallel()
		sol := &solution.Solution{
			Metadata: solution.Metadata{Name: "exclusive-demo"},
			Spec: solution.Spec{
				Workflow: &action.Workflow{
					Actions: map[string]*action.Action{
						"migrate":  {Provider: "exec"},
						"updateDB": {Provider: "exec", Exclusive: []string{"migrate"}},
					},
					Finally: map[string]*action.Action{
						"cleanupA": {Provider: "exec"},
						"cleanupB": {Provider: "exec", Exclusive: []string{"cleanupA"}},
					},
				},
			},
		}

		g := BuildWorkflowGraph(sol)
		require.Len(t, g.Actions, 4)

		byName := make(map[string]WorkflowGraphNode, len(g.Actions))
		for _, n := range g.Actions {
			byName[n.Name] = n
		}

		assert.Equal(t, 1, byName["migrate"].Phase)
		assert.Equal(t, "Action Phase 1", byName["migrate"].Stage)
		assert.Equal(t, 2, byName["updateDB"].Phase)
		assert.Equal(t, "Action Phase 2", byName["updateDB"].Stage)
		assert.Equal(t, 3, byName["cleanupA"].Phase)
		assert.Equal(t, "Finally Phase 1", byName["cleanupA"].Stage)
		assert.Equal(t, 4, byName["cleanupB"].Phase)
		assert.Equal(t, "Finally Phase 2", byName["cleanupB"].Stage)
	})

	t.Run("nil or workflow-less solution returns empty slice", func(t *testing.T) {
		t.Parallel()
		assert.Empty(t, BuildWorkflowGraph(nil).Actions)
		assert.Empty(t, BuildWorkflowGraph(&solution.Solution{}).Actions)
		assert.Empty(t, BuildWorkflowGraphFromWorkflow(nil).Actions)
	})
}
