// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package execute

import (
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/action"
	"github.com/oakwood-commons/scafctl/pkg/celexp"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/walk"
	"github.com/oakwood-commons/scafctl/pkg/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWorkflowResolverRefs_WorkflowEnvEligibilityPruning(t *testing.T) {
	t.Parallel()

	envRef := "sharedEnv"
	exprStr := celexp.Expression(`_.extraFlag`)
	sol := &solution.Solution{
		Bundle: solution.Bundle{
			Plugins: []solution.PluginDependency{
				{
					Name: "dir-alias",
					Kind: solution.PluginKindProvider,
					Source: &solution.PluginSource{
						Registry: "ghcr.io/oakwood-commons",
						Artifact: "directory",
					},
				},
			},
		},
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"sharedEnv": {Name: "sharedEnv"},
				"extraFlag": {Name: "extraFlag"},
				"dirPath":   {Name: "dirPath"},
			},
			Workflow: &action.Workflow{
				Env: map[string]*spec.ValueRef{
					"SHARED": {Resolver: &envRef},
					"EXTRA":  {Expr: &exprStr},
				},
				Actions: map[string]*action.Action{
					"build": {
						Provider: "exec",
						Inputs:   map[string]*spec.ValueRef{"command": {Literal: "go build"}},
					},
					"clean": {
						Provider: "dir-alias",
						Inputs:   map[string]*spec.ValueRef{"path": {Resolver: strPtr("dirPath")}},
					},
				},
			},
		},
	}

	// Full workflow includes exec, so workflow.env resolvers are included.
	allRefs := WorkflowResolverRefs(sol, sol.Spec.Workflow, nil, nil)
	assert.ElementsMatch(t, []string{"dirPath", "extraFlag", "sharedEnv"}, allRefs)

	// Selecting only build includes workflow.env resolvers.
	buildRefs, err := NamedActionsResolverRefs(sol, []string{"build"}, nil)
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"extraFlag", "sharedEnv"}, buildRefs)

	// Selecting only clean (directory provider) prunes workflow.env resolvers!
	cleanRefs, err := NamedActionsResolverRefs(sol, []string{"clean"}, nil)
	require.NoError(t, err)
	assert.Equal(t, []string{"dirPath"}, cleanRefs)

	singleCleanRefs, err := ActionResolverRefs(sol, "clean", sol.Spec.Workflow.Actions["clean"], nil)
	require.NoError(t, err)
	assert.Equal(t, []string{"dirPath"}, singleCleanRefs)

	// Auth handlers referenced via tkn: in workflow.env are extracted.
	sol.Spec.Workflow.Env["CLOUD_TOKEN"] = &spec.ValueRef{
		Token: &spec.TokenRef{Handler: "gcp"},
	}
	assert.Equal(t, []string{"gcp"}, sol.Spec.ReferencedAuthHandlerNames())

	// Walk visits spec.workflow.env.<KEY>.
	var visitedPaths []string
	require.NoError(t, walk.Walk(sol, &walk.Visitor{
		ValueRef: func(path string, _ *spec.ValueRef) error {
			visitedPaths = append(visitedPaths, path)
			return nil
		},
	}))
	assert.Contains(t, visitedPaths, "spec.workflow.env.SHARED")
	assert.Contains(t, visitedPaths, "spec.workflow.env.EXTRA")
	assert.Contains(t, visitedPaths, "spec.workflow.env.CLOUD_TOKEN")
}

func strPtr(s string) *string {
	return &s
}
