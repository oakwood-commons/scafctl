// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package execute_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/Masterminds/semver/v3"
	"github.com/oakwood-commons/scafctl/pkg/action"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/execute"
	"github.com/oakwood-commons/scafctl/pkg/spec"
	"github.com/oakwood-commons/scafctl/pkg/state"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestScopeWorkflowAndResolvers(t *testing.T) {
	t.Parallel()

	_, _, err := execute.ScopeWorkflowAndResolvers(nil, nil, nil, nil)
	require.Error(t, err)

	noWf := &solution.Solution{
		Metadata: solution.Metadata{Name: "no-wf"},
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"a": {Name: "a"},
			},
		},
	}
	wf, resolvers, err := execute.ScopeWorkflowAndResolvers(noWf, nil, nil, nil)
	require.NoError(t, err)
	assert.Nil(t, wf)
	assert.Len(t, resolvers, 1)

	_, _, err = execute.ScopeWorkflowAndResolvers(noWf, []string{"deploy"}, nil, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "defines no workflow actions")

	const solYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: scoped
  version: 1.0.0
spec:
  resolvers:
    used:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: hello
    unused:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: world
  workflow:
    actions:
      runUsed:
        provider: message
        inputs:
          message:
            tmpl: "{{ .used }}"
      runEmpty:
        provider: message
        inputs:
          message: "literal"
`
	var sol solution.Solution
	require.NoError(t, sol.FromYAML([]byte(solYAML)))

	wfAll, resAll, err := execute.ScopeWorkflowAndResolvers(&sol, nil, nil, nil)
	require.NoError(t, err)
	require.NotNil(t, wfAll)
	assert.Len(t, resAll, 2)

	wfScoped, resScoped, err := execute.ScopeWorkflowAndResolvers(&sol, []string{"runUsed"}, nil, nil)
	require.NoError(t, err)
	require.NotNil(t, wfScoped)
	require.Len(t, resScoped, 1)
	assert.Equal(t, "used", resScoped[0].Name)

	wfEmpty, resEmpty, err := execute.ScopeWorkflowAndResolvers(&sol, []string{"runEmpty"}, nil, nil)
	require.NoError(t, err)
	require.NotNil(t, wfEmpty)
	require.NotNil(t, resEmpty)
	assert.Empty(t, resEmpty)
}

func TestStateMetadataAndDeferredValidationHelpers(t *testing.T) {
	t.Parallel()

	info := execute.BuildStateCommandInfo("run solution", map[string]any{"env": "prod", "count": 3})
	assert.Equal(t, "run solution", info.Subcommand)
	assert.Equal(t, "prod", info.Parameters["env"])
	assert.Equal(t, "3", info.Parameters["count"])

	assert.Equal(t, state.SolutionMeta{}, execute.BuildStateSolutionMeta(nil))
	sol := &solution.Solution{
		Metadata: solution.Metadata{
			Name:    "demo",
			Version: semver.MustParse("2.1.0"),
		},
	}
	assert.Equal(t, state.SolutionMeta{Name: "demo", Version: "2.1.0"}, execute.BuildStateSolutionMeta(sol))

	assert.Nil(t, execute.DeferredValidationFailures(nil))
	resCtx := resolver.NewContext()
	assert.Nil(t, execute.DeferredValidationFailures(resCtx))
	resCtx.SetDeferredValidation(&resolver.DeferredValidationSummary{
		Results: []resolver.DeferredValidationFailure{
			{ResolverName: "badOne"},
		},
	})
	assert.Equal(t, map[string]bool{"badOne": true}, execute.DeferredValidationFailures(resCtx))
}

func TestLoadState_Lifecycle_LoadVerifyCheckpointSaveAndDryRun(t *testing.T) {
	t.Parallel()

	const stateSolYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: state-lifecycle-test
  version: 1.0.0
state:
  enabled: true
  load:
    provider: file
    inputs:
      path: state.json
  save:
    - extends: load
spec:
  resolvers:
    region:
      type: string
      immutable: true
      resolve:
        with:
          - provider: parameter
            inputs:
              key: region
              default: us-east1
    previousRegion:
      type: string
      resolve:
        with:
          - provider: state
            inputs:
              operation: get
              key: region
              default: none
  workflow:
    actions:
      announce:
        provider: message
        inputs:
          message: "region={{ .region }} prev={{ .previousRegion }}"
`
	var sol solution.Solution
	require.NoError(t, sol.FromYAML([]byte(stateSolYAML)))

	reg, err := builtin.DefaultRegistry(context.Background())
	require.NoError(t, err)

	workDir := t.TempDir()
	statePath := filepath.Join(workDir, "state.json")

	// 1. DryRun load on first run does not create state.json.
	dryCtx, drySession, err := execute.LoadState(context.Background(), &sol, map[string]any{"region": "us-east1"}, reg, execute.StateLoadOptions{
		Subcommand: "get solution",
		WorkingDir: workDir,
		DryRun:     true,
	})
	require.NoError(t, err)
	require.True(t, drySession.Active())
	dryState, hasState := state.FromContext(dryCtx)
	assert.True(t, hasState)
	assert.NotNil(t, dryState)
	_, statErr := os.Stat(statePath)
	assert.True(t, os.IsNotExist(statErr), "dry-run load must not write state file")

	// 2. Real submit: load -> execute resolvers -> verify immutables -> checkpoint -> execute actions -> save.
	submitCtx, session, err := execute.LoadState(context.Background(), &sol, map[string]any{"region": "us-east1"}, reg, execute.StateLoadOptions{
		Subcommand: "run solution",
		WorkingDir: workDir,
	})
	require.NoError(t, err)
	require.True(t, session.Active())

	wf, scoped, err := execute.ScopeWorkflowAndResolvers(&sol, nil, session.Config, reg)
	require.NoError(t, err)
	require.NotNil(t, wf)

	resOut, err := execute.Resolvers(submitCtx, &sol, session.MergedParams, reg, execute.ResolverExecutionConfig{
		Resolvers:     scoped,
		SeededResults: session.Seed,
	})
	require.NoError(t, err)
	assert.Equal(t, "us-east1", resOut.Data["region"])
	assert.Equal(t, "none", resOut.Data["previousRegion"])

	require.NoError(t, session.VerifyImmutables(resOut.Context, scoped))
	skip, err := session.Checkpoint(submitCtx, &sol, resOut.Context, scoped, session.MergedParams, resOut.Data)
	require.NoError(t, err)

	actRes, err := execute.Actions(submitCtx, &sol, resOut.Data, reg, execute.ActionExecutionConfig{
		ResolverContext: resOut.Context,
		Cwd:             workDir,
	})
	require.NoError(t, err)
	assert.Equal(t, action.ExecutionSucceeded, actRes.Result.FinalStatus)

	saveRes, err := session.Save(submitCtx, &sol, resOut.Context, scoped, session.MergedParams, resOut.Data, skip)
	require.NoError(t, err)
	require.NotNil(t, saveRes)

	rawState, err := os.ReadFile(statePath)
	require.NoError(t, err)
	var doc map[string]any
	require.NoError(t, json.Unmarshal(rawState, &doc))
	assert.NotEmpty(t, doc["resolvers"])

	// 3. Second load reads persisted value via state provider and rejects immutable drift.
	driftCtx, driftSession, err := execute.LoadState(context.Background(), &sol, map[string]any{"region": "eu-west1"}, reg, execute.StateLoadOptions{
		Subcommand: "run solution",
		WorkingDir: workDir,
	})
	require.NoError(t, err)
	driftOut, err := execute.Resolvers(driftCtx, &sol, driftSession.MergedParams, reg, execute.ResolverExecutionConfig{
		Resolvers:     scoped,
		SeededResults: driftSession.Seed,
	})
	require.NoError(t, err)
	assert.Equal(t, "us-east1", driftOut.Data["previousRegion"])

	immErr := driftSession.VerifyImmutables(driftOut.Context, scoped)
	require.Error(t, immErr)
	assert.Contains(t, immErr.Error(), "region")
}

func TestStatePhaseAResolvers_AndUnionResolvers(t *testing.T) {
	t.Parallel()

	rBase := &resolver.Resolver{Name: "env"}
	rDerived := &resolver.Resolver{
		Name:      "key",
		DependsOn: []string{"env"},
	}
	rUnrelated := &resolver.Resolver{Name: "other"}
	all := []*resolver.Resolver{rBase, rDerived, rUnrelated}

	sol := &solution.Solution{}
	stateCfg := &state.Config{
		Load: &state.LoadConfig{
			Inputs: map[string]*spec.ValueRef{
				"key": {Resolver: ptrStr("key")},
			},
		},
	}

	assert.Nil(t, execute.StatePhaseAResolvers(nil, stateCfg, all, nil))
	assert.Nil(t, execute.StatePhaseAResolvers(sol, nil, all, nil))

	phaseA := execute.StatePhaseAResolvers(sol, stateCfg, all, nil)
	require.Len(t, phaseA, 2)
	assert.Equal(t, "env", phaseA[0].Name)
	assert.Equal(t, "key", phaseA[1].Name)

	merged := execute.UnionResolvers([]*resolver.Resolver{rUnrelated, nil, rBase}, []*resolver.Resolver{rBase, rDerived, nil})
	require.Len(t, merged, 3)
	assert.Equal(t, "other", merged[0].Name)
	assert.Equal(t, "env", merged[1].Name)
	assert.Equal(t, "key", merged[2].Name)
	assert.Equal(t, []*resolver.Resolver{rUnrelated}, execute.UnionResolvers([]*resolver.Resolver{rUnrelated}, nil))
}

func TestHasBareWorkflowSideEffects(t *testing.T) {
	t.Parallel()

	allExplicitOnly := &action.Workflow{
		Actions: map[string]*action.Action{
			"build": {Name: "build", Explicit: true},
		},
	}
	withFinally := &action.Workflow{
		Actions: map[string]*action.Action{
			"build": {Name: "build", Explicit: true},
		},
		Finally: map[string]*action.Action{
			"cleanup": {Name: "cleanup"},
		},
	}
	withOutputs := &action.Workflow{
		Actions: map[string]*action.Action{
			"build": {Name: "build", Explicit: true},
		},
		Outputs: map[string]*action.WorkflowOutput{
			"summary": {Value: &spec.ValueRef{Literal: "done"}},
		},
	}
	activeSave := &state.Config{
		Save: []state.SaveTarget{{Provider: state.FileProviderName}},
	}
	disabledSave := &state.Config{
		Enabled: &spec.ValueRef{Literal: false},
		Save:    []state.SaveTarget{{Provider: state.FileProviderName}},
	}

	assert.False(t, execute.HasBareWorkflowSideEffects(nil, nil))
	assert.False(t, execute.HasBareWorkflowSideEffects(allExplicitOnly, nil))
	assert.False(t, execute.HasBareWorkflowSideEffects(allExplicitOnly, disabledSave))
	assert.True(t, execute.HasBareWorkflowSideEffects(withFinally, nil))
	assert.True(t, execute.HasBareWorkflowSideEffects(withOutputs, nil))
	assert.True(t, execute.HasBareWorkflowSideEffects(allExplicitOnly, activeSave))
}

func ptrStr(s string) *string { return &s }
