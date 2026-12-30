// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package soldiff

import (
	"context"
	"encoding/json"
	"os"
	"testing"
	"time"

	semver "github.com/Masterminds/semver/v3"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/oakwood-commons/scafctl/pkg/action"
	"github.com/oakwood-commons/scafctl/pkg/celexp"
	"github.com/oakwood-commons/scafctl/pkg/duration"
	"github.com/oakwood-commons/scafctl/pkg/gotmpl"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/soltesting"
	"github.com/oakwood-commons/scafctl/pkg/spec"
)

// helper to build a minimal solution.
func makeSolution(name, desc string, version *semver.Version) *solution.Solution {
	return &solution.Solution{
		Metadata: solution.Metadata{
			Name:        name,
			Description: desc,
			Version:     version,
		},
		Spec: solution.Spec{},
	}
}

// ── Compare – metadata ──────────────────────────────────────────────

func TestCompare_IdenticalSolutions(t *testing.T) {
	sol := makeSolution("app", "desc", semver.MustParse("1.0.0"))
	r := Compare(sol, sol)

	assert.Empty(t, r.Changes)
	assert.Equal(t, 0, r.Summary.Total)
}

func TestCompare_MetadataNameChanged(t *testing.T) {
	a := makeSolution("alpha", "desc", nil)
	b := makeSolution("beta", "desc", nil)

	r := Compare(a, b)

	require.Len(t, r.Changes, 1)
	assert.Equal(t, "metadata.name", r.Changes[0].Field)
	assert.Equal(t, "changed", r.Changes[0].Type)
	assert.Equal(t, "alpha", r.Changes[0].OldValue)
	assert.Equal(t, "beta", r.Changes[0].NewValue)
	assert.Equal(t, 1, r.Summary.Changed)
}

func TestCompare_MetadataDescriptionChanged(t *testing.T) {
	a := makeSolution("app", "old", nil)
	b := makeSolution("app", "new", nil)

	r := Compare(a, b)

	require.Len(t, r.Changes, 1)
	assert.Equal(t, "metadata.description", r.Changes[0].Field)
	assert.Equal(t, "changed", r.Changes[0].Type)
}

func TestCompare_MetadataVersionChanged(t *testing.T) {
	a := makeSolution("app", "", semver.MustParse("1.0.0"))
	b := makeSolution("app", "", semver.MustParse("2.0.0"))

	r := Compare(a, b)

	require.Len(t, r.Changes, 1)
	assert.Equal(t, "metadata.version", r.Changes[0].Field)
	assert.Equal(t, "1.0.0", r.Changes[0].OldValue)
	assert.Equal(t, "2.0.0", r.Changes[0].NewValue)
}

func TestCompare_MetadataVersionBothNil(t *testing.T) {
	a := makeSolution("app", "", nil)
	b := makeSolution("app", "", nil)

	r := Compare(a, b)
	assert.Empty(t, r.Changes)
}

func TestCompare_MetadataVersionOneNil(t *testing.T) {
	// When one version is nil, the code only compares when both are non-nil,
	// so no change should be reported.
	a := makeSolution("app", "", semver.MustParse("1.0.0"))
	b := makeSolution("app", "", nil)

	r := Compare(a, b)
	assert.Empty(t, r.Changes)
}

// ── Compare – resolvers ─────────────────────────────────────────────

func TestCompare_ResolverAdded(t *testing.T) {
	a := makeSolution("app", "", nil)
	b := makeSolution("app", "", nil)
	b.Spec.Resolvers = map[string]*resolver.Resolver{
		"newRes": {Description: "new"},
	}

	r := Compare(a, b)

	require.Len(t, r.Changes, 1)
	assert.Equal(t, "spec.resolvers.newRes", r.Changes[0].Field)
	assert.Equal(t, "added", r.Changes[0].Type)
	assert.Equal(t, 1, r.Summary.Added)
}

func TestCompare_ResolverRemoved(t *testing.T) {
	a := makeSolution("app", "", nil)
	a.Spec.Resolvers = map[string]*resolver.Resolver{
		"oldRes": {Description: "old"},
	}
	b := makeSolution("app", "", nil)

	r := Compare(a, b)

	require.Len(t, r.Changes, 1)
	assert.Equal(t, "spec.resolvers.oldRes", r.Changes[0].Field)
	assert.Equal(t, "removed", r.Changes[0].Type)
	assert.Equal(t, 1, r.Summary.Removed)
}

func TestCompare_ResolverTypeChanged(t *testing.T) {
	a := makeSolution("app", "", nil)
	a.Spec.Resolvers = map[string]*resolver.Resolver{
		"res": {Type: "string"},
	}
	b := makeSolution("app", "", nil)
	b.Spec.Resolvers = map[string]*resolver.Resolver{
		"res": {Type: "int"},
	}

	r := Compare(a, b)

	found := false
	for _, c := range r.Changes {
		if c.Field == "spec.resolvers.res.type" {
			found = true
			assert.Equal(t, "changed", c.Type)
			assert.Equal(t, "string", c.OldValue)
			assert.Equal(t, "int", c.NewValue)
		}
	}
	assert.True(t, found, "expected type change")
}

func TestCompare_ResolverDescriptionChanged(t *testing.T) {
	a := makeSolution("app", "", nil)
	a.Spec.Resolvers = map[string]*resolver.Resolver{
		"res": {Description: "old desc"},
	}
	b := makeSolution("app", "", nil)
	b.Spec.Resolvers = map[string]*resolver.Resolver{
		"res": {Description: "new desc"},
	}

	r := Compare(a, b)

	found := false
	for _, c := range r.Changes {
		if c.Field == "spec.resolvers.res.description" {
			found = true
			assert.Equal(t, "changed", c.Type)
		}
	}
	assert.True(t, found, "expected description change")
}

func TestCompare_ResolverProviderChanged(t *testing.T) {
	a := makeSolution("app", "", nil)
	a.Spec.Resolvers = map[string]*resolver.Resolver{
		"res": {
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{{Provider: "parameter"}},
			},
		},
	}
	b := makeSolution("app", "", nil)
	b.Spec.Resolvers = map[string]*resolver.Resolver{
		"res": {
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{{Provider: "http"}},
			},
		},
	}

	r := Compare(a, b)

	found := false
	for _, c := range r.Changes {
		if c.Field == "spec.resolvers.res.provider" {
			found = true
			assert.Equal(t, "changed", c.Type)
			assert.Equal(t, "parameter", c.OldValue)
			assert.Equal(t, "http", c.NewValue)
		}
	}
	assert.True(t, found, "expected provider change")
}

func TestCompare_ResolverProviderNilResolve(t *testing.T) {
	// Both resolvers have nil Resolve — provider comparison should show both as empty
	a := makeSolution("app", "", nil)
	a.Spec.Resolvers = map[string]*resolver.Resolver{
		"res": {},
	}
	b := makeSolution("app", "", nil)
	b.Spec.Resolvers = map[string]*resolver.Resolver{
		"res": {},
	}

	r := Compare(a, b)
	// No provider change when both are empty
	for _, c := range r.Changes {
		assert.NotContains(t, c.Field, "provider")
	}
}

// ── Compare – actions ───────────────────────────────────────────────

func TestCompare_ActionAdded(t *testing.T) {
	a := makeSolution("app", "", nil)
	a.Spec.Workflow = &action.Workflow{
		Actions: map[string]*action.Action{},
	}
	b := makeSolution("app", "", nil)
	b.Spec.Workflow = &action.Workflow{
		Actions: map[string]*action.Action{
			"deploy": {Provider: "shell"},
		},
	}

	r := Compare(a, b)

	found := false
	for _, c := range r.Changes {
		if c.Field == "spec.workflow.actions.deploy" && c.Type == "added" {
			found = true
		}
	}
	assert.True(t, found, "expected deploy action added")
}

func TestCompare_ActionRemoved(t *testing.T) {
	a := makeSolution("app", "", nil)
	a.Spec.Workflow = &action.Workflow{
		Actions: map[string]*action.Action{
			"cleanup": {Provider: "shell"},
		},
	}
	b := makeSolution("app", "", nil)
	b.Spec.Workflow = &action.Workflow{
		Actions: map[string]*action.Action{},
	}

	r := Compare(a, b)

	found := false
	for _, c := range r.Changes {
		if c.Field == "spec.workflow.actions.cleanup" && c.Type == "removed" {
			found = true
		}
	}
	assert.True(t, found, "expected cleanup action removed")
}

func TestCompare_ActionProviderChanged(t *testing.T) {
	a := makeSolution("app", "", nil)
	a.Spec.Workflow = &action.Workflow{
		Actions: map[string]*action.Action{
			"deploy": {Provider: "shell", Description: "d"},
		},
	}
	b := makeSolution("app", "", nil)
	b.Spec.Workflow = &action.Workflow{
		Actions: map[string]*action.Action{
			"deploy": {Provider: "http", Description: "d"},
		},
	}

	r := Compare(a, b)

	found := false
	for _, c := range r.Changes {
		if c.Field == "spec.workflow.actions.deploy.provider" {
			found = true
			assert.Equal(t, "changed", c.Type)
			assert.Equal(t, "shell", c.OldValue)
			assert.Equal(t, "http", c.NewValue)
		}
	}
	assert.True(t, found, "expected provider change")
}

func TestCompare_ActionDescriptionChanged(t *testing.T) {
	a := makeSolution("app", "", nil)
	a.Spec.Workflow = &action.Workflow{
		Actions: map[string]*action.Action{
			"deploy": {Provider: "shell", Description: "old"},
		},
	}
	b := makeSolution("app", "", nil)
	b.Spec.Workflow = &action.Workflow{
		Actions: map[string]*action.Action{
			"deploy": {Provider: "shell", Description: "new"},
		},
	}

	r := Compare(a, b)

	found := false
	for _, c := range r.Changes {
		if c.Field == "spec.workflow.actions.deploy.description" {
			found = true
			assert.Equal(t, "changed", c.Type)
		}
	}
	assert.True(t, found, "expected description change")
}

// ── Compare – finally actions ───────────────────────────────────────

func TestCompare_FinallyAdded(t *testing.T) {
	a := makeSolution("app", "", nil)
	a.Spec.Workflow = &action.Workflow{
		Finally: map[string]*action.Action{},
	}
	b := makeSolution("app", "", nil)
	b.Spec.Workflow = &action.Workflow{
		Finally: map[string]*action.Action{
			"cleanup": {Provider: "shell"},
		},
	}

	r := Compare(a, b)

	found := false
	for _, c := range r.Changes {
		if c.Field == "spec.workflow.finally.cleanup" && c.Type == "added" {
			found = true
		}
	}
	assert.True(t, found, "expected finally action added")
}

func TestCompare_FinallyRemoved(t *testing.T) {
	a := makeSolution("app", "", nil)
	a.Spec.Workflow = &action.Workflow{
		Finally: map[string]*action.Action{
			"notify": {Provider: "shell"},
		},
	}
	b := makeSolution("app", "", nil)
	b.Spec.Workflow = &action.Workflow{
		Finally: map[string]*action.Action{},
	}

	r := Compare(a, b)

	found := false
	for _, c := range r.Changes {
		if c.Field == "spec.workflow.finally.notify" && c.Type == "removed" {
			found = true
		}
	}
	assert.True(t, found, "expected finally action removed")
}

// ── Compare – workflow added / removed ──────────────────────────────

func TestCompare_WorkflowAdded(t *testing.T) {
	a := makeSolution("app", "", nil)
	b := makeSolution("app", "", nil)
	b.Spec.Workflow = &action.Workflow{}

	r := Compare(a, b)

	found := false
	for _, c := range r.Changes {
		if c.Field == "spec.workflow" && c.Type == "added" {
			found = true
		}
	}
	assert.True(t, found, "expected workflow added")
}

func TestCompare_WorkflowRemoved(t *testing.T) {
	a := makeSolution("app", "", nil)
	a.Spec.Workflow = &action.Workflow{}
	b := makeSolution("app", "", nil)

	r := Compare(a, b)

	found := false
	for _, c := range r.Changes {
		if c.Field == "spec.workflow" && c.Type == "removed" {
			found = true
		}
	}
	assert.True(t, found, "expected workflow removed")
}

// ── Compare – testing section ───────────────────────────────────────

func TestCompare_TestCaseAdded(t *testing.T) {
	a := makeSolution("app", "", nil)
	a.Spec.Testing = &soltesting.TestSuite{
		Cases: map[string]*soltesting.TestCase{},
	}
	b := makeSolution("app", "", nil)
	b.Spec.Testing = &soltesting.TestSuite{
		Cases: map[string]*soltesting.TestCase{
			"basic": {},
		},
	}

	r := Compare(a, b)

	found := false
	for _, c := range r.Changes {
		if c.Field == "spec.testing.cases.basic" && c.Type == "added" {
			found = true
		}
	}
	assert.True(t, found, "expected test case added")
}

func TestCompare_TestCaseRemoved(t *testing.T) {
	a := makeSolution("app", "", nil)
	a.Spec.Testing = &soltesting.TestSuite{
		Cases: map[string]*soltesting.TestCase{
			"old": {},
		},
	}
	b := makeSolution("app", "", nil)
	b.Spec.Testing = &soltesting.TestSuite{
		Cases: map[string]*soltesting.TestCase{},
	}

	r := Compare(a, b)

	found := false
	for _, c := range r.Changes {
		if c.Field == "spec.testing.cases.old" && c.Type == "removed" {
			found = true
		}
	}
	assert.True(t, found, "expected test case removed")
}

func TestCompare_TestingAdded(t *testing.T) {
	a := makeSolution("app", "", nil)
	b := makeSolution("app", "", nil)
	b.Spec.Testing = &soltesting.TestSuite{}

	r := Compare(a, b)

	found := false
	for _, c := range r.Changes {
		if c.Field == "spec.testing" && c.Type == "added" {
			found = true
		}
	}
	assert.True(t, found, "expected testing added")
}

func TestCompare_TestingRemoved(t *testing.T) {
	a := makeSolution("app", "", nil)
	a.Spec.Testing = &soltesting.TestSuite{}
	b := makeSolution("app", "", nil)

	r := Compare(a, b)

	found := false
	for _, c := range r.Changes {
		if c.Field == "spec.testing" && c.Type == "removed" {
			found = true
		}
	}
	assert.True(t, found, "expected testing removed")
}

func TestCompare_BothTestingNil(t *testing.T) {
	a := makeSolution("app", "", nil)
	b := makeSolution("app", "", nil)

	r := Compare(a, b)
	assert.Empty(t, r.Changes)
}

// ── Compare – sorting & summary ─────────────────────────────────────

func TestCompare_ChangesSortedByField(t *testing.T) {
	a := makeSolution("app", "old desc", nil)
	a.Spec.Resolvers = map[string]*resolver.Resolver{
		"z_res": {},
	}
	b := makeSolution("app", "new desc", nil)
	b.Spec.Resolvers = map[string]*resolver.Resolver{
		"a_res": {},
	}

	r := Compare(a, b)

	require.True(t, len(r.Changes) >= 2, "expected at least 2 changes")
	for i := 1; i < len(r.Changes); i++ {
		assert.True(t, r.Changes[i-1].Field <= r.Changes[i].Field,
			"changes not sorted: %s > %s", r.Changes[i-1].Field, r.Changes[i].Field)
	}
}

func TestCompare_SummaryCountsCorrect(t *testing.T) {
	a := makeSolution("alpha", "old", nil)
	a.Spec.Resolvers = map[string]*resolver.Resolver{
		"removed": {},
		"common":  {Description: "old"},
	}
	b := makeSolution("beta", "new", nil)
	b.Spec.Resolvers = map[string]*resolver.Resolver{
		"added":  {},
		"common": {Description: "new"},
	}

	r := Compare(a, b)

	// added: spec.resolvers.added
	// removed: spec.resolvers.removed
	// changed: metadata.name, metadata.description, spec.resolvers.common.description
	assert.Equal(t, 1, r.Summary.Added)
	assert.Equal(t, 1, r.Summary.Removed)
	assert.Equal(t, 3, r.Summary.Changed) // name + description + resolver desc
	assert.Equal(t, 5, r.Summary.Total)
}

// ── Compare – complex scenario ──────────────────────────────────────

func TestCompare_ComplexDiff(t *testing.T) {
	a := makeSolution("app", "v1", semver.MustParse("1.0.0"))
	a.Spec.Resolvers = map[string]*resolver.Resolver{
		"name":   {Type: "string", Description: "The name"},
		"region": {Type: "string"},
	}
	a.Spec.Workflow = &action.Workflow{
		Actions: map[string]*action.Action{
			"deploy": {Provider: "shell", Description: "deploy v1"},
			"test":   {Provider: "shell"},
		},
		Finally: map[string]*action.Action{
			"cleanup": {Provider: "shell"},
		},
	}
	a.Spec.Testing = &soltesting.TestSuite{
		Cases: map[string]*soltesting.TestCase{
			"smoke": {},
		},
	}

	b := makeSolution("app", "v2", semver.MustParse("2.0.0"))
	b.Spec.Resolvers = map[string]*resolver.Resolver{
		"name": {Type: "string", Description: "Updated name"},
		"env":  {Type: "string"}, // added
		// region removed
	}
	b.Spec.Workflow = &action.Workflow{
		Actions: map[string]*action.Action{
			"deploy": {Provider: "http", Description: "deploy v2"}, // provider+desc changed
			// test removed
			"validate": {Provider: "shell"}, // added
		},
		Finally: map[string]*action.Action{
			"cleanup": {Provider: "shell"},
			"notify":  {Provider: "http"}, // added
		},
	}
	b.Spec.Testing = &soltesting.TestSuite{
		Cases: map[string]*soltesting.TestCase{
			"smoke":      {},
			"regression": {}, // added
		},
	}

	r := Compare(a, b)

	assert.True(t, r.Summary.Total > 0, "expected changes")
	assert.True(t, r.Summary.Added > 0, "expected additions")
	assert.True(t, r.Summary.Removed > 0, "expected removals")
	assert.True(t, r.Summary.Changed > 0, "expected modifications")

	// Verify sorted
	for i := 1; i < len(r.Changes); i++ {
		assert.True(t, r.Changes[i-1].Field <= r.Changes[i].Field,
			"not sorted: %s > %s", r.Changes[i-1].Field, r.Changes[i].Field)
	}
}

// ── CompareFiles ────────────────────────────────────────────────────

func TestCompareFiles_BadPathA(t *testing.T) {
	_, err := CompareFiles(context.Background(), "/nonexistent/a.yaml", "/nonexistent/b.yaml")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "loading solution A")
}

// ── Benchmarks ──────────────────────────────────────────────────────

func BenchmarkCompare_MinimalSolutions(b *testing.B) {
	a := makeSolution("app", "desc", semver.MustParse("1.0.0"))
	sol := makeSolution("app", "desc", semver.MustParse("1.0.0"))

	b.ReportAllocs()
	for b.Loop() {
		Compare(a, sol)
	}
}

func BenchmarkCompare_ManyResolvers(b *testing.B) {
	a := makeSolution("app", "", nil)
	a.Spec.Resolvers = make(map[string]*resolver.Resolver, 50)
	bSol := makeSolution("app", "", nil)
	bSol.Spec.Resolvers = make(map[string]*resolver.Resolver, 50)

	for i := 0; i < 50; i++ {
		name := "resolver_" + string(rune('A'+i%26)) + string(rune('a'+i/26))
		a.Spec.Resolvers[name] = &resolver.Resolver{
			Type:        "string",
			Description: "desc " + name,
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{{Provider: "parameter"}},
			},
		}
		bSol.Spec.Resolvers[name] = &resolver.Resolver{
			Type:        "int",
			Description: "updated " + name,
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{{Provider: "http"}},
			},
		}
	}

	b.ReportAllocs()
	for b.Loop() {
		Compare(a, bSol)
	}
}

func BenchmarkCompare_ManyActions(b *testing.B) {
	a := makeSolution("app", "", nil)
	a.Spec.Workflow = &action.Workflow{
		Actions: make(map[string]*action.Action, 30),
		Finally: make(map[string]*action.Action, 10),
	}
	bSol := makeSolution("app", "", nil)
	bSol.Spec.Workflow = &action.Workflow{
		Actions: make(map[string]*action.Action, 30),
		Finally: make(map[string]*action.Action, 10),
	}

	for i := 0; i < 30; i++ {
		name := "action_" + string(rune('A'+i%26)) + string(rune('a'+i/26))
		a.Spec.Workflow.Actions[name] = &action.Action{Provider: "shell", Description: "old"}
		bSol.Spec.Workflow.Actions[name] = &action.Action{Provider: "http", Description: "new"}
	}
	for i := 0; i < 10; i++ {
		name := "finally_" + string(rune('A'+i%26))
		a.Spec.Workflow.Finally[name] = &action.Action{Provider: "shell"}
		bSol.Spec.Workflow.Finally[name] = &action.Action{Provider: "http"}
	}

	b.ReportAllocs()
	for b.Loop() {
		Compare(a, bSol)
	}
}

func BenchmarkCompare_DeepNestedSections(b *testing.B) {
	a := makeSolution("app", "v1", semver.MustParse("1.0.0"))
	a.Spec.Resolvers = map[string]*resolver.Resolver{
		"env": {
			Type: resolver.TypeString,
			When: &spec.Condition{Expr: exprPtr("true")},
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{{
					Provider: "cel",
					Inputs:   map[string]*spec.ValueRef{"expression": {Expr: exprPtr("'dev'")}},
				}},
			},
		},
	}
	a.Spec.Calls = map[string]*spec.Call{
		"api": {Provider: "http", Inputs: map[string]*spec.ValueRef{"url": {Literal: "https://a.example.com"}}},
	}
	a.Spec.Functions = map[string]*spec.Function{
		"helper": {Cel: "_.args.x"},
	}
	a.Spec.Workflow = &action.Workflow{
		Actions: map[string]*action.Action{
			"run": {Provider: "exec", Inputs: map[string]*spec.ValueRef{"command": {Literal: "echo a"}}},
		},
		Outputs: map[string]*action.WorkflowOutput{
			"out": {Value: &spec.ValueRef{Expr: exprPtr("_.env")}},
		},
	}
	a.Spec.Testing = &soltesting.TestSuite{
		Config: &soltesting.TestConfig{Env: map[string]string{"MODE": "a"}},
		Cases: map[string]*soltesting.TestCase{
			"smoke": {Command: []string{"run", "resolver"}, Assertions: []soltesting.Assertion{{Contains: "dev"}}},
		},
	}

	bSol := makeSolution("app", "v2", semver.MustParse("2.0.0"))
	bSol.Spec.Resolvers = map[string]*resolver.Resolver{
		"env": {
			Type: resolver.TypeString,
			When: &spec.Condition{Expr: exprPtr("false")},
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{{
					Provider: "cel",
					Inputs:   map[string]*spec.ValueRef{"expression": {Expr: exprPtr("'prod'")}},
				}},
			},
		},
	}
	bSol.Spec.Calls = map[string]*spec.Call{
		"api": {Provider: "http", Inputs: map[string]*spec.ValueRef{"url": {Literal: "https://b.example.com"}}},
	}
	bSol.Spec.Functions = map[string]*spec.Function{
		"helper": {Cel: "_.args.y"},
	}
	bSol.Spec.Workflow = &action.Workflow{
		Actions: map[string]*action.Action{
			"run": {Provider: "exec", Inputs: map[string]*spec.ValueRef{"command": {Literal: "echo b"}}},
		},
		Outputs: map[string]*action.WorkflowOutput{
			"out": {Value: &spec.ValueRef{Expr: exprPtr("_.env + '!'")}},
		},
	}
	bSol.Spec.Testing = &soltesting.TestSuite{
		Config: &soltesting.TestConfig{Env: map[string]string{"MODE": "b"}},
		Cases: map[string]*soltesting.TestCase{
			"smoke": {Command: []string{"run", "solution"}, Assertions: []soltesting.Assertion{{Contains: "prod"}}},
		},
	}

	b.ReportAllocs()
	for b.Loop() {
		Compare(a, bSol)
	}
}

func TestCompareFiles_InvalidPathA(t *testing.T) {
	ctx := context.Background()
	_, err := CompareFiles(ctx, "/nonexistent/pathA.yaml", "/nonexistent/pathB.yaml")
	require.Error(t, err)
}

func TestCompareFiles_InvalidPathB(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	pathA := tmpDir + "/solA.yaml"
	content := []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: sol-a
  version: "1.0.0"
`)
	require.NoError(t, os.WriteFile(pathA, content, 0o600))
	_, err := CompareFiles(ctx, pathA, "/nonexistent/pathB.yaml")
	require.Error(t, err)
}

func TestCompareFiles_Valid(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()

	solContent := []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: my-sol
  version: "1.0.0"
`)
	pathA := tmpDir + "/solA.yaml"
	pathB := tmpDir + "/solB.yaml"
	require.NoError(t, os.WriteFile(pathA, solContent, 0o600))
	require.NoError(t, os.WriteFile(pathB, solContent, 0o600))

	result, err := CompareFiles(ctx, pathA, pathB)
	require.NoError(t, err)
	assert.Equal(t, pathA, result.PathA)
	assert.Equal(t, pathB, result.PathB)
}

func TestCompare_WorkflowOutputs(t *testing.T) {
	a := makeSolution("app", "", nil)
	a.Spec.Workflow = &action.Workflow{
		Outputs: map[string]*action.WorkflowOutput{
			"removed": {Description: "old"},
			"changed": {Description: "before", Sensitive: false},
		},
	}
	b := makeSolution("app", "", nil)
	b.Spec.Workflow = &action.Workflow{
		Outputs: map[string]*action.WorkflowOutput{
			"added":   {Description: "new"},
			"changed": {Description: "after", Sensitive: true},
		},
	}

	r := Compare(a, b)

	byField := make(map[string]Change, len(r.Changes))
	for _, c := range r.Changes {
		byField[c.Field] = c
	}

	assert.Equal(t, "added", byField["spec.workflow.outputs.added"].Type)
	assert.NotNil(t, byField["spec.workflow.outputs.added"].NewValue)
	assert.Equal(t, "removed", byField["spec.workflow.outputs.removed"].Type)
	assert.NotNil(t, byField["spec.workflow.outputs.removed"].OldValue)
	assert.Equal(t, "changed", byField["spec.workflow.outputs.changed.description"].Type)
	assert.Equal(t, "before", byField["spec.workflow.outputs.changed.description"].OldValue)
	assert.Equal(t, "after", byField["spec.workflow.outputs.changed.description"].NewValue)
	assert.Equal(t, "changed", byField["spec.workflow.outputs.changed.sensitive"].Type)
	assert.Equal(t, false, byField["spec.workflow.outputs.changed.sensitive"].OldValue)
	assert.Equal(t, true, byField["spec.workflow.outputs.changed.sensitive"].NewValue)
}

func exprPtr(s string) *celexp.Expression {
	e := celexp.Expression(s)
	return &e
}

func tmplPtr(s string) *gotmpl.GoTemplatingContent {
	t := gotmpl.GoTemplatingContent(s)
	return &t
}

func strPtr(s string) *string {
	return &s
}

func changesByField(r *Result) map[string]Change {
	m := make(map[string]Change, len(r.Changes))
	for _, c := range r.Changes {
		m[c.Field] = c
	}
	return m
}

func TestCompare_NilSolutions(t *testing.T) {
	t.Parallel()
	sol := makeSolution("app", "desc", nil)

	assert.Empty(t, Compare(nil, nil).Changes)

	rAdd := Compare(nil, sol)
	byAdd := changesByField(rAdd)
	assert.Equal(t, "changed", byAdd["metadata.name"].Type)
	assert.Equal(t, "app", byAdd["metadata.name"].NewValue)

	rRem := Compare(sol, nil)
	byRem := changesByField(rRem)
	assert.Equal(t, "changed", byRem["metadata.name"].Type)
	assert.Equal(t, "app", byRem["metadata.name"].OldValue)
}

func TestCompare_AddedAndRemovedPayloadsPopulated(t *testing.T) {
	t.Parallel()
	a := makeSolution("app", "", nil)
	a.Spec.Resolvers = map[string]*resolver.Resolver{
		"oldRes": {
			Type:        resolver.TypeString,
			Description: "old resolver",
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{{Provider: "static", Inputs: map[string]*spec.ValueRef{"value": {Literal: "v1"}}}},
			},
		},
	}
	a.Spec.Calls = map[string]*spec.Call{
		"oldCall": {Provider: "http", Description: "old call"},
	}
	a.Spec.Functions = map[string]*spec.Function{
		"oldFn": {Description: "old fn", Cel: "_.args.x"},
	}
	a.Spec.Workflow = &action.Workflow{
		Actions: map[string]*action.Action{
			"oldAct": {Provider: "exec", Description: "old act"},
		},
		Finally: map[string]*action.Action{
			"oldFin": {Provider: "message", Description: "old fin"},
		},
		Outputs: map[string]*action.WorkflowOutput{
			"oldOut": {Description: "old out", Value: &spec.ValueRef{Literal: "x"}},
		},
	}
	a.Spec.Testing = &soltesting.TestSuite{
		Cases: map[string]*soltesting.TestCase{
			"oldTest": {Description: "old test", Command: []string{"run", "resolver"}},
		},
	}

	b := makeSolution("app", "", nil)
	b.Spec.Resolvers = map[string]*resolver.Resolver{
		"newRes": {
			Type:        resolver.TypeInt,
			Description: "new resolver",
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{{Provider: "static", Inputs: map[string]*spec.ValueRef{"value": {Literal: 42}}}},
			},
		},
	}
	b.Spec.Calls = map[string]*spec.Call{
		"newCall": {Provider: "cel", Description: "new call", Dedup: true},
	}
	b.Spec.Functions = map[string]*spec.Function{
		"newFn": {Description: "new fn", Template: "{{ .args.x }}"},
	}
	b.Spec.Workflow = &action.Workflow{
		Actions: map[string]*action.Action{
			"newAct": {Provider: "exec", Description: "new act"},
		},
		Finally: map[string]*action.Action{
			"newFin": {Provider: "message", Description: "new fin"},
		},
		Outputs: map[string]*action.WorkflowOutput{
			"newOut": {Description: "new out", Value: &spec.ValueRef{Expr: exprPtr("_.newRes")}},
		},
	}
	b.Spec.Testing = &soltesting.TestSuite{
		Cases: map[string]*soltesting.TestCase{
			"newTest": {Description: "new test", Command: []string{"run", "solution"}},
		},
	}

	r := Compare(a, b)
	by := changesByField(r)

	resAdded := by["spec.resolvers.newRes"]
	assert.Equal(t, "added", resAdded.Type)
	resAddedMap, ok := resAdded.NewValue.(map[string]any)
	require.True(t, ok, "added resolver NewValue must be a structured map")
	assert.Equal(t, "new resolver", resAddedMap["description"])
	assert.NotContains(t, resAddedMap, "name")

	resRemoved := by["spec.resolvers.oldRes"]
	assert.Equal(t, "removed", resRemoved.Type)
	resRemovedMap, ok := resRemoved.OldValue.(map[string]any)
	require.True(t, ok, "removed resolver OldValue must be a structured map")
	assert.Equal(t, "old resolver", resRemovedMap["description"])

	callAdded := by["spec.calls.newCall"]
	assert.Equal(t, "added", callAdded.Type)
	assert.Equal(t, "cel", callAdded.NewValue.(map[string]any)["provider"])
	assert.Equal(t, "removed", by["spec.calls.oldCall"].Type)
	assert.Equal(t, "http", by["spec.calls.oldCall"].OldValue.(map[string]any)["provider"])

	fnAdded := by["spec.functions.newFn"]
	assert.Equal(t, "added", fnAdded.Type)
	assert.Equal(t, "{{ .args.x }}", fnAdded.NewValue.(map[string]any)["template"])
	assert.Equal(t, "removed", by["spec.functions.oldFn"].Type)
	assert.Equal(t, "_.args.x", by["spec.functions.oldFn"].OldValue.(map[string]any)["cel"])

	actAdded := by["spec.workflow.actions.newAct"]
	assert.Equal(t, "added", actAdded.Type)
	assert.Equal(t, "exec", actAdded.NewValue.(map[string]any)["provider"])
	assert.Equal(t, "removed", by["spec.workflow.actions.oldAct"].Type)
	assert.Equal(t, "old act", by["spec.workflow.actions.oldAct"].OldValue.(map[string]any)["description"])

	finAdded := by["spec.workflow.finally.newFin"]
	assert.Equal(t, "added", finAdded.Type)
	assert.Equal(t, "message", finAdded.NewValue.(map[string]any)["provider"])
	assert.Equal(t, "removed", by["spec.workflow.finally.oldFin"].Type)
	assert.Equal(t, "old fin", by["spec.workflow.finally.oldFin"].OldValue.(map[string]any)["description"])

	outAdded := by["spec.workflow.outputs.newOut"]
	assert.Equal(t, "added", outAdded.Type)
	assert.Equal(t, "new out", outAdded.NewValue.(map[string]any)["description"])
	assert.Equal(t, "removed", by["spec.workflow.outputs.oldOut"].Type)
	assert.Equal(t, "old out", by["spec.workflow.outputs.oldOut"].OldValue.(map[string]any)["description"])

	tcAdded := by["spec.testing.cases.newTest"]
	assert.Equal(t, "added", tcAdded.Type)
	assert.Equal(t, "new test", tcAdded.NewValue.(map[string]any)["description"])
	assert.NotContains(t, tcAdded.NewValue.(map[string]any), "skip")
	assert.Equal(t, "removed", by["spec.testing.cases.oldTest"].Type)
	assert.Equal(t, "old test", by["spec.testing.cases.oldTest"].OldValue.(map[string]any)["description"])
}

func TestCompare_WholeSectionPayloads(t *testing.T) {
	t.Parallel()
	base := makeSolution("app", "", nil)
	withBoth := makeSolution("app", "", nil)
	withBoth.Spec.Workflow = &action.Workflow{
		Actions: map[string]*action.Action{"deploy": {Provider: "exec"}},
	}
	withBoth.Spec.Testing = &soltesting.TestSuite{
		Config: &soltesting.TestConfig{Env: map[string]string{"FOO": "bar"}},
		Cases:  map[string]*soltesting.TestCase{"smoke": {Command: []string{"run"}}},
	}

	added := changesByField(Compare(base, withBoth))
	wfAdded, ok := added["spec.workflow"].NewValue.(map[string]any)
	require.True(t, ok)
	assert.Contains(t, wfAdded, "actions")

	tsAdded, ok := added["spec.testing"].NewValue.(map[string]any)
	require.True(t, ok)
	assert.Contains(t, tsAdded, "config")
	assert.Contains(t, tsAdded, "cases")

	removed := changesByField(Compare(withBoth, base))
	wfRem, ok := removed["spec.workflow"].OldValue.(map[string]any)
	require.True(t, ok)
	assert.Contains(t, wfRem, "actions")

	tsRem, ok := removed["spec.testing"].OldValue.(map[string]any)
	require.True(t, ok)
	assert.Contains(t, tsRem, "config")
	assert.Contains(t, tsRem, "cases")
}

func TestCompare_ResolverDeepFields(t *testing.T) {
	t.Parallel()
	a := makeSolution("app", "", nil)
	a.Spec.Resolvers = map[string]*resolver.Resolver{
		"res": {
			Type:      resolver.TypeString,
			Sensitive: false,
			DependsOn: []string{"depA"},
			When:      &spec.Condition{Expr: exprPtr("true")},
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{
					{
						Provider: "cel",
						Inputs: map[string]*spec.ValueRef{
							"expression": {Expr: exprPtr("'a'")},
							"template":   {Tmpl: tmplPtr("{{ .a }}")},
						},
						ContinueOnError: &spec.Condition{Expr: exprPtr("false")},
						ForEach:         &spec.ForEachClause{Item: "it", In: &spec.ValueRef{Resolver: strPtr("items")}},
					},
					{
						Provider: "static",
						Inputs:   map[string]*spec.ValueRef{"value": {Literal: "fallback1"}},
					},
				},
			},
			Transform: &resolver.TransformPhase{
				With: []resolver.ProviderTransform{
					{Provider: "cel", Inputs: map[string]*spec.ValueRef{"expression": {Expr: exprPtr("__self")}}},
				},
			},
			Validate: &resolver.ValidatePhase{
				With: []resolver.ProviderValidation{
					{Provider: "validation", Inputs: map[string]*spec.ValueRef{"expression": {Expr: exprPtr("__self != ''")}}},
				},
			},
		},
	}

	b := makeSolution("app", "", nil)
	b.Spec.Resolvers = map[string]*resolver.Resolver{
		"res": {
			Type:      resolver.TypeString,
			Sensitive: true,
			DependsOn: []string{"depA", "depB"},
			When:      &spec.Condition{Expr: exprPtr("_.enabled")},
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{
					{
						Provider: "cel",
						Inputs: map[string]*spec.ValueRef{
							"expression": {Expr: exprPtr("'b'")},
							"template":   {Tmpl: tmplPtr("{{ .b }}")},
						},
						ContinueOnError: &spec.Condition{Expr: exprPtr("true")},
						ForEach:         &spec.ForEachClause{Item: "elem", In: &spec.ValueRef{Resolver: strPtr("items")}},
					},
					{
						Provider: "env",
						Inputs:   map[string]*spec.ValueRef{"name": {Literal: "FALLBACK"}},
					},
				},
			},
			Transform: &resolver.TransformPhase{
				With: []resolver.ProviderTransform{
					{Provider: "cel", Inputs: map[string]*spec.ValueRef{"expression": {Expr: exprPtr("__self.trim()")}}},
				},
			},
			Validate: &resolver.ValidatePhase{
				With: []resolver.ProviderValidation{
					{Provider: "validation", Inputs: map[string]*spec.ValueRef{"expression": {Expr: exprPtr("size(__self) > 1")}}},
				},
			},
		},
	}

	r := Compare(a, b)
	by := changesByField(r)

	assert.Equal(t, Change{Field: "spec.resolvers.res.sensitive", Type: "changed", OldValue: false, NewValue: true}, by["spec.resolvers.res.sensitive"])
	assert.Equal(t, "changed", by["spec.resolvers.res.dependsOn"].Type)
	assert.Equal(t, "_.enabled", by["spec.resolvers.res.when"].NewValue)
	assert.Equal(t, "'b'", by["spec.resolvers.res.resolve.with[0].inputs.expression.expr"].NewValue)
	assert.Equal(t, "{{ .b }}", by["spec.resolvers.res.resolve.with[0].inputs.template.tmpl"].NewValue)
	assert.Equal(t, true, by["spec.resolvers.res.resolve.with[0].continueOnError"].NewValue)
	assert.Equal(t, "elem", by["spec.resolvers.res.resolve.with[0].forEach.item"].NewValue)
	assert.Equal(t, "env", by["spec.resolvers.res.resolve.with[1].provider"].NewValue)
	assert.Equal(t, "__self.trim()", by["spec.resolvers.res.transform.with[0].inputs.expression.expr"].NewValue)
	assert.Equal(t, "size(__self) > 1", by["spec.resolvers.res.validate.with[0].inputs.expression.expr"].NewValue)
	assert.NotContains(t, by, "spec.resolvers.res.resolve.with[0].provider")
}

func TestCompare_ActionFinallyCallsFunctionsOutputsAndTestingDeepFields(t *testing.T) {
	t.Parallel()
	a := makeSolution("app", "", nil)
	a.Spec.Calls = map[string]*spec.Call{
		"fetch": {
			Description: "fetch v1",
			Provider:    "http",
			Dedup:       false,
			Args:        map[string]*spec.ArgDef{"url": {Type: spec.TypeString, Required: true}},
			Inputs:      map[string]*spec.ValueRef{"method": {Literal: "GET"}},
		},
	}
	a.Spec.Functions = map[string]*spec.Function{
		"fmtName": {
			Description: "format v1",
			Params:      []*spec.ParamDef{{Name: "n", Type: spec.TypeString}},
			Cel:         "_.args.n.lowerAscii()",
		},
	}
	a.Spec.Workflow = &action.Workflow{
		Env:              map[string]*spec.ValueRef{"ENV": {Literal: "dev"}},
		ResultSchemaMode: action.ResultSchemaModeWarn,
		Actions: map[string]*action.Action{
			"deploy": {
				Provider:        "exec",
				Sensitive:       false,
				Inputs:          map[string]*spec.ValueRef{"command": {Literal: "echo v1"}},
				When:            &spec.Condition{Expr: exprPtr("true")},
				ContinueOnError: &spec.Condition{Expr: exprPtr("false")},
				ForEach:         &spec.ForEachClause{Concurrency: 2, In: &spec.ValueRef{Resolver: strPtr("targets")}},
				Retry:           &action.RetryConfig{MaxAttempts: 2, Backoff: action.BackoffFixed, InitialDelay: &duration.Duration{Duration: time.Second}},
				ResultSchema:    &jsonschema.Schema{Type: "object"},
			},
		},
		Finally: map[string]*action.Action{
			"cleanup": {
				Provider: "exec",
				Inputs:   map[string]*spec.ValueRef{"command": {Literal: "rm -f tmp1"}},
			},
		},
		Outputs: map[string]*action.WorkflowOutput{
			"url": {Value: &spec.ValueRef{Expr: exprPtr("'https://v1.example.com'")}},
		},
	}
	a.Spec.Testing = &soltesting.TestSuite{
		Config: &soltesting.TestConfig{Env: map[string]string{"MODE": "fast"}},
		Cases: map[string]*soltesting.TestCase{
			"smoke": {
				Command:       []string{"run", "resolver"},
				ExpectFailure: false,
				Assertions:    []soltesting.Assertion{{Contains: "v1"}},
			},
		},
	}

	b := makeSolution("app", "", nil)
	b.Spec.Calls = map[string]*spec.Call{
		"fetch": {
			Description: "fetch v2",
			Provider:    "http",
			Dedup:       true,
			Args:        map[string]*spec.ArgDef{"url": {Type: spec.TypeString, Required: false, Default: "https://example.com"}},
			Inputs:      map[string]*spec.ValueRef{"method": {Literal: "POST"}},
		},
	}
	b.Spec.Functions = map[string]*spec.Function{
		"fmtName": {
			Description: "format v2",
			Params:      []*spec.ParamDef{{Name: "n", Type: spec.TypeString, Required: true}},
			Cel:         "_.args.n.upperAscii()",
		},
	}
	b.Spec.Workflow = &action.Workflow{
		Env:              map[string]*spec.ValueRef{"ENV": {Literal: "prod"}},
		ResultSchemaMode: action.ResultSchemaModeError,
		Actions: map[string]*action.Action{
			"deploy": {
				Provider:        "exec",
				Sensitive:       true,
				Inputs:          map[string]*spec.ValueRef{"command": {Literal: "echo v2"}},
				When:            &spec.Condition{Expr: exprPtr("_.go")},
				ContinueOnError: &spec.Condition{Expr: exprPtr("true")},
				ForEach:         &spec.ForEachClause{Concurrency: 4, In: &spec.ValueRef{Resolver: strPtr("targets")}},
				Retry:           &action.RetryConfig{MaxAttempts: 5, Backoff: action.BackoffExponential, InitialDelay: &duration.Duration{Duration: 2 * time.Second}},
				ResultSchema:    &jsonschema.Schema{Type: "string"},
			},
		},
		Finally: map[string]*action.Action{
			"cleanup": {
				Provider: "exec",
				Inputs:   map[string]*spec.ValueRef{"command": {Literal: "rm -f tmp2"}},
			},
		},
		Outputs: map[string]*action.WorkflowOutput{
			"url": {Value: &spec.ValueRef{Expr: exprPtr("'https://v2.example.com'")}},
		},
	}
	b.Spec.Testing = &soltesting.TestSuite{
		Config: &soltesting.TestConfig{Env: map[string]string{"MODE": "strict"}},
		Cases: map[string]*soltesting.TestCase{
			"smoke": {
				Command:       []string{"run", "solution"},
				ExpectFailure: true,
				Assertions:    []soltesting.Assertion{{Contains: "v2"}},
			},
		},
	}

	r := Compare(a, b)
	by := changesByField(r)

	assert.Equal(t, true, by["spec.calls.fetch.dedup"].NewValue)
	assert.Equal(t, "POST", by["spec.calls.fetch.inputs.method"].NewValue)
	assert.Equal(t, "https://example.com", by["spec.calls.fetch.args.url.default"].NewValue)

	assert.Equal(t, "_.args.n.upperAscii()", by["spec.functions.fmtName.cel"].NewValue)
	assert.Equal(t, true, by["spec.functions.fmtName.params[0].required"].NewValue)

	assert.Equal(t, "prod", by["spec.workflow.env.ENV"].NewValue)
	assert.Equal(t, "error", by["spec.workflow.resultSchemaMode"].NewValue)
	assert.Equal(t, true, by["spec.workflow.actions.deploy.sensitive"].NewValue)
	assert.Equal(t, "echo v2", by["spec.workflow.actions.deploy.inputs.command"].NewValue)
	assert.Equal(t, "_.go", by["spec.workflow.actions.deploy.when"].NewValue)
	assert.Equal(t, true, by["spec.workflow.actions.deploy.continueOnError"].NewValue)
	assert.Equal(t, 4, by["spec.workflow.actions.deploy.forEach.concurrency"].NewValue)
	assert.Equal(t, 5, by["spec.workflow.actions.deploy.retry.maxAttempts"].NewValue)
	assert.Equal(t, "exponential", by["spec.workflow.actions.deploy.retry.backoff"].NewValue)
	assert.Equal(t, "string", by["spec.workflow.actions.deploy.resultSchema.type"].NewValue)

	assert.Equal(t, "rm -f tmp2", by["spec.workflow.finally.cleanup.inputs.command"].NewValue)
	assert.Equal(t, "'https://v2.example.com'", by["spec.workflow.outputs.url.value.expr"].NewValue)

	assert.Equal(t, "strict", by["spec.testing.config.env.MODE"].NewValue)
	assert.Equal(t, "changed", by["spec.testing.cases.smoke.command"].Type)
	assert.Equal(t, true, by["spec.testing.cases.smoke.expectFailure"].NewValue)
	assert.Equal(t, "v2", by["spec.testing.cases.smoke.assertions[0].contains"].NewValue)
}

func TestCompare_ResolverAsymmetricResolveAndSliceLengths(t *testing.T) {
	t.Parallel()

	t.Run("bare with[0] vs added inputs emits leaf field", func(t *testing.T) {
		t.Parallel()
		a := makeSolution("app", "", nil)
		a.Spec.Resolvers = map[string]*resolver.Resolver{
			"param": {
				Type:    resolver.TypeString,
				Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "parameter"}}},
			},
		}
		b := makeSolution("app", "", nil)
		b.Spec.Resolvers = map[string]*resolver.Resolver{
			"param": {
				Type: resolver.TypeString,
				Resolve: &resolver.ResolvePhase{
					With: []resolver.ProviderSource{{
						Provider: "parameter",
						Inputs:   map[string]*spec.ValueRef{"default": {Literal: "abc"}},
					}},
				},
			},
		}

		by := changesByField(Compare(a, b))
		assert.Contains(t, by, "spec.resolvers.param.resolve.with[0].inputs")
		assert.NotContains(t, by, "spec.resolvers.param.resolve")
	})

	t.Run("bare with[0] vs added resolve.when and fallback with[1]", func(t *testing.T) {
		t.Parallel()
		a := makeSolution("app", "", nil)
		a.Spec.Resolvers = map[string]*resolver.Resolver{
			"param": {
				Type:    resolver.TypeString,
				Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "parameter"}}},
			},
		}
		b := makeSolution("app", "", nil)
		b.Spec.Resolvers = map[string]*resolver.Resolver{
			"param": {
				Type: resolver.TypeString,
				Resolve: &resolver.ResolvePhase{
					When: &spec.Condition{Expr: exprPtr("_.enabled")},
					With: []resolver.ProviderSource{
						{Provider: "parameter"},
						{Provider: "static", Inputs: map[string]*spec.ValueRef{"value": {Literal: "fallback"}}},
					},
				},
			},
		}

		by := changesByField(Compare(a, b))
		assert.Contains(t, by, "spec.resolvers.param.resolve.when")
		assert.Contains(t, by, "spec.resolvers.param.resolve.with[1]")
		assert.NotContains(t, by, "spec.resolvers.param.resolve")
	})

	t.Run("nil vs bare provider resolve emits provider change only", func(t *testing.T) {
		t.Parallel()
		a := makeSolution("app", "", nil)
		a.Spec.Resolvers = map[string]*resolver.Resolver{
			"param": {Type: resolver.TypeString},
		}
		b := makeSolution("app", "", nil)
		b.Spec.Resolvers = map[string]*resolver.Resolver{
			"param": {
				Type:    resolver.TypeString,
				Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "parameter"}}},
			},
		}

		r := Compare(a, b)
		require.Len(t, r.Changes, 1)
		assert.Equal(t, Change{
			Field:    "spec.resolvers.param.provider",
			Type:     "changed",
			OldValue: "",
			NewValue: "parameter",
		}, r.Changes[0])
	})
}

func TestCompare_WorkflowSettingsTestConfigNilEntriesAndNumericEquality(t *testing.T) {
	t.Parallel()

	t.Run("defaultOutputDir and testing.config added and removed", func(t *testing.T) {
		t.Parallel()
		a := makeSolution("app", "", nil)
		a.Spec.Workflow = &action.Workflow{Actions: map[string]*action.Action{"step": {Provider: "exec"}}}
		a.Spec.Testing = &soltesting.TestSuite{Cases: map[string]*soltesting.TestCase{}}

		b := makeSolution("app", "", nil)
		b.Spec.Workflow = &action.Workflow{
			DefaultOutputDir: &spec.ValueRef{Literal: "./out"},
			Actions:          map[string]*action.Action{"step": {Provider: "exec"}},
		}
		b.Spec.Testing = &soltesting.TestSuite{
			Config: &soltesting.TestConfig{Env: map[string]string{"CI": "1"}},
			Cases:  map[string]*soltesting.TestCase{},
		}

		addChanges := changesByField(Compare(a, b))
		assert.Equal(t, "added", addChanges["spec.workflow.defaultOutputDir"].Type)
		assert.Equal(t, "./out", addChanges["spec.workflow.defaultOutputDir"].NewValue)
		assert.Equal(t, "added", addChanges["spec.testing.config"].Type)

		remChanges := changesByField(Compare(b, a))
		assert.Equal(t, "removed", remChanges["spec.workflow.defaultOutputDir"].Type)
		assert.Equal(t, "./out", remChanges["spec.workflow.defaultOutputDir"].OldValue)
		assert.Equal(t, "removed", remChanges["spec.testing.config"].Type)

		c := makeSolution("app", "", nil)
		c.Spec.Workflow = &action.Workflow{
			DefaultOutputDir: &spec.ValueRef{Literal: "./build"},
			Actions:          map[string]*action.Action{"step": {Provider: "exec"}},
		}
		chg := changesByField(Compare(b, c))
		assert.Equal(t, Change{
			Field:    "spec.workflow.defaultOutputDir",
			Type:     "changed",
			OldValue: "./out",
			NewValue: "./build",
		}, chg["spec.workflow.defaultOutputDir"])
	})

	t.Run("nil map element pointers do not panic", func(t *testing.T) {
		t.Parallel()
		a := makeSolution("app", "", nil)
		a.Spec.Resolvers = map[string]*resolver.Resolver{"r": nil}
		a.Spec.Calls = map[string]*spec.Call{"c": nil}
		a.Spec.Functions = map[string]*spec.Function{"f": nil}
		a.Spec.Workflow = &action.Workflow{
			Actions: map[string]*action.Action{"a": nil},
			Finally: map[string]*action.Action{"fin": nil},
			Outputs: map[string]*action.WorkflowOutput{"o": nil},
		}
		a.Spec.Testing = &soltesting.TestSuite{
			Cases: map[string]*soltesting.TestCase{"t": nil},
		}

		b := makeSolution("app", "", nil)
		b.Spec.Resolvers = map[string]*resolver.Resolver{"r": {Type: resolver.TypeString}}
		b.Spec.Calls = map[string]*spec.Call{"c": {Provider: "http"}}
		b.Spec.Functions = map[string]*spec.Function{"f": {Cel: "1"}}
		b.Spec.Workflow = &action.Workflow{
			Actions: map[string]*action.Action{"a": {Provider: "exec"}},
			Finally: map[string]*action.Action{"fin": {Provider: "exec"}},
			Outputs: map[string]*action.WorkflowOutput{"o": {Value: &spec.ValueRef{Literal: "ok"}}},
		}
		b.Spec.Testing = &soltesting.TestSuite{
			Cases: map[string]*soltesting.TestCase{"t": {Command: []string{"run"}}},
		}

		r := Compare(a, b)
		assert.NotEmpty(t, r.Changes)
	})

	t.Run("cross numeric int and float64 compare equal", func(t *testing.T) {
		t.Parallel()
		var changes []Change
		compareDeepValue("spec.test", map[string]any{"n": 42}, map[string]any{"n": float64(42)}, &changes)
		assert.Empty(t, changes)
	})

	t.Run("large integers above 2^53 preserve precision", func(t *testing.T) {
		t.Parallel()
		var changes []Change
		compareDeepValue(
			"spec.resolvers.big.resolve.with[0].inputs.value",
			map[string]any{"literal": int64(9007199254740992)},
			map[string]any{"literal": int64(9007199254740993)},
			&changes,
		)
		require.Len(t, changes, 1)
		assert.Equal(t, "changed", changes[0].Type)
		assert.Equal(t, int64(9007199254740992), changes[0].OldValue)
		assert.Equal(t, int64(9007199254740993), changes[0].NewValue)

		var mixedChanges []Change
		compareDeepValue(
			"spec.resolvers.big.resolve.with[0].inputs.value",
			map[string]any{"literal": float64(9007199254740992)},
			map[string]any{"literal": int64(9007199254740993)},
			&mixedChanges,
		)
		require.Len(t, mixedChanges, 1)

		var equalMixedChanges []Change
		compareDeepValue(
			"spec.resolvers.big.resolve.with[0].inputs.value",
			map[string]any{"literal": float64(9007199254740992)},
			map[string]any{"literal": int64(9007199254740992)},
			&equalMixedChanges,
		)
		assert.Empty(t, equalMixedChanges)

		var signedUnsignedChanges []Change
		compareDeepValue(
			"spec.test",
			map[string]any{"n": int64(-1)},
			map[string]any{"n": uint64(18446744073709551615)},
			&signedUnsignedChanges,
		)
		require.Len(t, signedUnsignedChanges, 1)
	})

	t.Run("Compare detects large integer changes in resultSchema enum", func(t *testing.T) {
		t.Parallel()
		a := makeSolution("app", "", nil)
		a.Spec.Workflow = &action.Workflow{
			Actions: map[string]*action.Action{
				"act": {
					Provider: "shell",
					ResultSchema: &jsonschema.Schema{
						Type: "integer",
						Enum: []any{int64(9007199254740992)},
					},
				},
			},
		}
		b := makeSolution("app", "", nil)
		b.Spec.Workflow = &action.Workflow{
			Actions: map[string]*action.Action{
				"act": {
					Provider: "shell",
					ResultSchema: &jsonschema.Schema{
						Type: "integer",
						Enum: []any{int64(9007199254740993)},
					},
				},
			},
		}

		r := Compare(a, b)
		by := changesByField(r)
		ch, ok := by["spec.workflow.actions.act.resultSchema.enum"]
		require.True(t, ok, "expected change on resultSchema.enum, got %+v", r.Changes)
		assert.Equal(t, "changed", ch.Type)
		assert.Equal(t, []any{int64(9007199254740992)}, ch.OldValue)
		assert.Equal(t, []any{int64(9007199254740993)}, ch.NewValue)
	})

	t.Run("Compare preserves exact decimal json.Number precision in resultSchema", func(t *testing.T) {
		t.Parallel()
		a := makeSolution("app", "", nil)
		a.Spec.Workflow = &action.Workflow{
			Actions: map[string]*action.Action{
				"act": {
					Provider: "shell",
					ResultSchema: &jsonschema.Schema{
						Type: "number",
						Enum: []any{json.Number("9007199254740992.0")},
					},
				},
			},
		}
		b := makeSolution("app", "", nil)
		b.Spec.Workflow = &action.Workflow{
			Actions: map[string]*action.Action{
				"act": {
					Provider: "shell",
					ResultSchema: &jsonschema.Schema{
						Type: "number",
						Enum: []any{json.Number("9007199254740993.0")},
					},
				},
			},
		}

		r := Compare(a, b)
		by := changesByField(r)
		ch, ok := by["spec.workflow.actions.act.resultSchema.enum"]
		require.True(t, ok, "expected change on resultSchema.enum, got %+v", r.Changes)
		assert.Equal(t, "changed", ch.Type)

		c := makeSolution("app", "", nil)
		c.Spec.Workflow = &action.Workflow{
			Actions: map[string]*action.Action{
				"act": {
					Provider: "shell",
					ResultSchema: &jsonschema.Schema{
						Type: "number",
						Enum: []any{json.Number("1.50")},
					},
				},
			},
		}
		d := makeSolution("app", "", nil)
		d.Spec.Workflow = &action.Workflow{
			Actions: map[string]*action.Action{
				"act": {
					Provider: "shell",
					ResultSchema: &jsonschema.Schema{
						Type: "number",
						Enum: []any{float64(1.5)},
					},
				},
			},
		}
		assert.Empty(t, Compare(c, d).Changes)
	})
}
