// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package dryrun

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	semver "github.com/Masterminds/semver/v3"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/oakwood-commons/scafctl/pkg/action"
	"github.com/oakwood-commons/scafctl/pkg/celexp"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/fingerprint"
	"github.com/oakwood-commons/scafctl/pkg/gotmpl"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/oakwood-commons/scafctl/pkg/runmode"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/spec"
	"github.com/oakwood-commons/scafctl/pkg/state"
)

// helpers

func minimalSolution(name string) *solution.Solution {
	return &solution.Solution{
		Metadata: solution.Metadata{Name: name},
		Spec:     solution.Spec{},
	}
}

type mockProvider struct {
	desc *provider.Descriptor
}

func (m *mockProvider) Descriptor() *provider.Descriptor { return m.desc }
func (m *mockProvider) Execute(_ context.Context, _ any) (*provider.Output, error) {
	return nil, nil
}

func newMockProvider(name string) *mockProvider {
	return &mockProvider{
		desc: &provider.Descriptor{
			Name:         name,
			APIVersion:   "v1",
			Version:      semver.MustParse("1.0.0"),
			Description:  fmt.Sprintf("Mock %s provider for testing", name),
			Capabilities: []provider.Capability{provider.CapabilityAction},
			Schema: &jsonschema.Schema{
				Type: "object",
				Properties: map[string]*jsonschema.Schema{
					"input": {Type: "string"},
				},
			},
			OutputSchemas: map[provider.Capability]*jsonschema.Schema{
				provider.CapabilityAction: {
					Type: "object",
					Properties: map[string]*jsonschema.Schema{
						"success": {Type: "boolean"},
					},
				},
			},
		},
	}
}

func newMockProviderWithWhatIf(name string, whatIf func(context.Context, any) (string, error)) *mockProvider {
	mp := newMockProvider(name)
	mp.desc.WhatIf = whatIf
	return mp
}

// basic fields

func TestGenerate_BasicFields(t *testing.T) {
	sol := minimalSolution("test-app")
	sol.Metadata.Version = semver.MustParse("2.5.0")

	report, err := Generate(context.Background(), sol, Options{})
	require.NoError(t, err)

	assert.True(t, report.DryRun)
	assert.Equal(t, "test-app", report.Solution)
	assert.Equal(t, "2.5.0", report.Version)
	assert.False(t, report.HasWorkflow)
}

func TestGenerate_NilVersion(t *testing.T) {
	sol := minimalSolution("app")

	report, err := Generate(context.Background(), sol, Options{})
	require.NoError(t, err)
	assert.Equal(t, "", report.Version)
}

// action plan

func TestGenerate_ActionPlanSimple(t *testing.T) {
	sol := minimalSolution("app")
	sol.Spec.Workflow = &action.Workflow{
		Actions: map[string]*action.Action{
			"deploy": {Provider: "shell", Description: "Deploy app"},
		},
	}

	report, err := Generate(context.Background(), sol, Options{})
	require.NoError(t, err)

	assert.True(t, report.HasWorkflow)
	assert.Equal(t, 1, report.TotalActions)
	assert.True(t, report.TotalPhases >= 1)
	require.Len(t, report.ActionPlan, 1)

	act := report.ActionPlan[0]
	assert.Equal(t, "deploy", act.Name)
	assert.Equal(t, "shell", act.Provider)
	assert.Equal(t, "Deploy app", act.Description)
	assert.Equal(t, "actions", act.Section)
	assert.Equal(t, 1, act.Phase)
}

func TestGenerate_ActionPlanSorted(t *testing.T) {
	sol := minimalSolution("app")
	sol.Spec.Workflow = &action.Workflow{
		Actions: map[string]*action.Action{
			"z-action": {Provider: "shell"},
			"a-action": {Provider: "shell"},
			"m-action": {Provider: "shell"},
		},
	}

	report, err := Generate(context.Background(), sol, Options{})
	require.NoError(t, err)
	require.Len(t, report.ActionPlan, 3)

	// All actions are independent (no deps), so they're in the same phase.
	// Within a phase, actions are sorted alphabetically.
	assert.Equal(t, "a-action", report.ActionPlan[0].Name)
	assert.Equal(t, "m-action", report.ActionPlan[1].Name)
	assert.Equal(t, "z-action", report.ActionPlan[2].Name)
}

func TestGenerate_ActionPlanSortedByPhase(t *testing.T) {
	sol := minimalSolution("app")
	sol.Spec.Workflow = &action.Workflow{
		Actions: map[string]*action.Action{
			"z-deploy": {Provider: "shell", DependsOn: []string{"a-build"}},
			"a-build":  {Provider: "shell"},
		},
		Finally: map[string]*action.Action{
			"cleanup": {Provider: "shell"},
		},
	}

	report, err := Generate(context.Background(), sol, Options{})
	require.NoError(t, err)
	require.Len(t, report.ActionPlan, 3)

	// Phase order: a-build (actions, phase 1) -> z-deploy (actions, phase 2) -> cleanup (finally)
	assert.Equal(t, "a-build", report.ActionPlan[0].Name)
	assert.Equal(t, "actions", report.ActionPlan[0].Section)
	assert.Equal(t, 1, report.ActionPlan[0].Phase)

	assert.Equal(t, "z-deploy", report.ActionPlan[1].Name)
	assert.Equal(t, "actions", report.ActionPlan[1].Section)
	assert.Equal(t, 2, report.ActionPlan[1].Phase)

	assert.Equal(t, "cleanup", report.ActionPlan[2].Name)
	assert.Equal(t, "finally", report.ActionPlan[2].Section)
}

func TestGenerate_NoWorkflow(t *testing.T) {
	sol := minimalSolution("app")

	report, err := Generate(context.Background(), sol, Options{})
	require.NoError(t, err)

	assert.False(t, report.HasWorkflow)
	assert.Empty(t, report.ActionPlan)
	assert.Zero(t, report.TotalActions)
}

// whatif messages

func TestGenerate_WhatIfFromProvider(t *testing.T) {
	sol := minimalSolution("app")
	sol.Spec.Workflow = &action.Workflow{
		Actions: map[string]*action.Action{
			"deploy": {Provider: "shell"},
		},
	}

	reg := provider.NewRegistry(provider.WithAllowOverwrite(true))
	require.NoError(t, reg.Register(newMockProvider("shell")))

	report, err := Generate(context.Background(), sol, Options{Registry: reg})
	require.NoError(t, err)
	require.Len(t, report.ActionPlan, 1)
	assert.Equal(t, "Would execute shell provider", report.ActionPlan[0].WhatIf)
}

func TestGenerate_WhatIfUsesWhatIfFunc(t *testing.T) {
	sol := minimalSolution("app")
	sol.Spec.Workflow = &action.Workflow{
		Actions: map[string]*action.Action{
			"deploy": {
				Provider: "shell",
				Inputs:   map[string]*spec.ValueRef{"command": {Literal: "./deploy.sh"}},
			},
		},
	}

	reg := provider.NewRegistry(provider.WithAllowOverwrite(true))
	require.NoError(t, reg.Register(newMockProviderWithWhatIf("shell",
		func(_ context.Context, input any) (string, error) {
			inputs, _ := input.(map[string]any)
			cmd, _ := inputs["command"].(string)
			return fmt.Sprintf("Would execute %s", cmd), nil
		},
	)))

	report, err := Generate(context.Background(), sol, Options{Registry: reg})
	require.NoError(t, err)
	require.Len(t, report.ActionPlan, 1)
	assert.Equal(t, "Would execute ./deploy.sh", report.ActionPlan[0].WhatIf)
}

func TestGenerate_WhatIfFallbackNoRegistry(t *testing.T) {
	sol := minimalSolution("app")
	sol.Spec.Workflow = &action.Workflow{
		Actions: map[string]*action.Action{
			"deploy": {Provider: "shell"},
		},
	}

	report, err := Generate(context.Background(), sol, Options{})
	require.NoError(t, err)
	require.Len(t, report.ActionPlan, 1)
	assert.Equal(t, "Would execute shell provider", report.ActionPlan[0].WhatIf)
}

// resolver references in action inputs

func TestGenerate_ResolverRefInActionInputs(t *testing.T) {
	rslvrName := "environment"
	sol := minimalSolution("app")
	sol.Spec.Workflow = &action.Workflow{
		Actions: map[string]*action.Action{
			"deploy": {
				Provider: "shell",
				Inputs:   map[string]*spec.ValueRef{"target": {Resolver: &rslvrName}},
			},
		},
	}

	resolverData := map[string]any{
		"environment": "production",
	}

	report, err := Generate(context.Background(), sol, Options{
		ResolverData: resolverData,
		Verbose:      true,
	})
	require.NoError(t, err)
	require.Len(t, report.ActionPlan, 1)
	assert.Equal(t, "production", report.ActionPlan[0].MaterializedInputs["target"],
		"rslvr: reference should resolve to the resolver data value")
}

func TestGenerate_ResolverRefMissingData(t *testing.T) {
	rslvrName := "missing"
	sol := minimalSolution("app")
	sol.Spec.Workflow = &action.Workflow{
		Actions: map[string]*action.Action{
			"deploy": {
				Provider: "shell",
				Inputs:   map[string]*spec.ValueRef{"target": {Resolver: &rslvrName}},
			},
		},
	}

	// Empty resolver data — the rslvr: reference cannot resolve
	report, err := Generate(context.Background(), sol, Options{
		ResolverData: map[string]any{},
	})
	// Graph build should fail (materialization error) and surface as a warning
	require.NoError(t, err, "Generate should not fail — graph errors become warnings")
	require.NotNil(t, report, "Generate should return a report when graph errors are downgraded to warnings")
	require.NotEmpty(t, report.Warnings, "missing resolver data should be surfaced as a warning")
}

// verbose mode

func TestGenerate_VerboseIncludesMaterializedInputs(t *testing.T) {
	sol := minimalSolution("app")
	sol.Spec.Workflow = &action.Workflow{
		Actions: map[string]*action.Action{
			"deploy": {
				Provider: "shell",
				Inputs:   map[string]*spec.ValueRef{"command": {Literal: "echo hello"}},
			},
		},
	}

	report, err := Generate(context.Background(), sol, Options{Verbose: true})
	require.NoError(t, err)
	require.Len(t, report.ActionPlan, 1)
	assert.NotEmpty(t, report.ActionPlan[0].MaterializedInputs)
}

func TestGenerate_NonVerboseExcludesMaterializedInputs(t *testing.T) {
	sol := minimalSolution("app")
	sol.Spec.Workflow = &action.Workflow{
		Actions: map[string]*action.Action{
			"deploy": {
				Provider: "shell",
				Inputs:   map[string]*spec.ValueRef{"command": {Literal: "echo hello"}},
			},
		},
	}

	report, err := Generate(context.Background(), sol, Options{Verbose: false})
	require.NoError(t, err)
	require.Len(t, report.ActionPlan, 1)
	assert.Empty(t, report.ActionPlan[0].MaterializedInputs)
}

// warnings

func TestGenerate_GraphBuildFailureWarning(t *testing.T) {
	sol := minimalSolution("app")
	sol.Spec.Workflow = &action.Workflow{
		Actions: map[string]*action.Action{
			"a": {Provider: "shell", DependsOn: []string{"b"}},
			"b": {Provider: "shell", DependsOn: []string{"a"}},
		},
	}

	report, err := Generate(context.Background(), sol, Options{})
	require.NoError(t, err)
	require.NotEmpty(t, report.Warnings)
	assert.Contains(t, report.Warnings[0], "action graph build failed")
}

// describeWhatIf helper

func TestDescribeWhatIf_NilRegistry(t *testing.T) {
	msg := describeWhatIf(context.Background(), nil, "shell", nil)
	assert.Equal(t, "Would execute shell provider", msg)
}

func TestDescribeWhatIf_EmptyProvider(t *testing.T) {
	msg := describeWhatIf(context.Background(), nil, "", nil)
	assert.Equal(t, "Would execute action", msg)
}

func TestDescribeWhatIf_UnknownProvider(t *testing.T) {
	reg := provider.NewRegistry()
	msg := describeWhatIf(context.Background(), reg, "nonexistent", nil)
	assert.Equal(t, "Would execute nonexistent provider", msg)
}

// versionString

func TestVersionString_Nil(t *testing.T) {
	assert.Equal(t, "", versionString(nil))
}

func TestVersionString_NonNil(t *testing.T) {
	v := semver.MustParse("3.2.1")
	assert.Equal(t, "3.2.1", versionString(v))
}

// benchmarks

func BenchmarkGenerate_MinimalSolution(b *testing.B) {
	sol := minimalSolution("bench-app")
	opts := Options{}
	ctx := context.Background()

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, _ = Generate(ctx, sol, opts)
	}
}

func BenchmarkGenerate_WithWorkflow(b *testing.B) {
	sol := minimalSolution("bench-app")
	sol.Spec.Workflow = &action.Workflow{
		Actions: make(map[string]*action.Action, 10),
	}
	for i := 0; i < 10; i++ {
		sol.Spec.Workflow.Actions[fmt.Sprintf("action_%d", i)] = &action.Action{
			Provider:    "shell",
			Description: fmt.Sprintf("Action %d", i),
		}
	}

	opts := Options{}
	ctx := context.Background()

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, _ = Generate(ctx, sol, opts)
	}
}

func BenchmarkGenerate_WithWhatIf(b *testing.B) {
	sol := minimalSolution("bench-app")
	sol.Spec.Workflow = &action.Workflow{
		Actions: make(map[string]*action.Action, 10),
	}
	for i := 0; i < 10; i++ {
		sol.Spec.Workflow.Actions[fmt.Sprintf("action_%d", i)] = &action.Action{
			Provider: "shell",
			Inputs:   map[string]*spec.ValueRef{"command": {Literal: fmt.Sprintf("echo %d", i)}},
		}
	}

	reg := provider.NewRegistry(provider.WithAllowOverwrite(true))
	_ = reg.Register(newMockProviderWithWhatIf("shell",
		func(_ context.Context, input any) (string, error) {
			inputs, _ := input.(map[string]any)
			cmd, _ := inputs["command"].(string)
			return fmt.Sprintf("Would execute %s", cmd), nil
		},
	))

	opts := Options{Registry: reg}
	ctx := context.Background()

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, _ = Generate(ctx, sol, opts)
	}
}

// workflow override

func TestGenerate_WorkflowOverride(t *testing.T) {
	sol := minimalSolution("app")
	sol.Spec.Workflow = &action.Workflow{
		Actions: map[string]*action.Action{
			"build":  {Provider: "shell"},
			"test":   {Provider: "shell", DependsOn: []string{"build"}},
			"deploy": {Provider: "shell", DependsOn: []string{"test"}},
		},
	}

	// Override with a filtered workflow containing only "build"
	filtered := &action.Workflow{
		Actions: map[string]*action.Action{
			"build": {Provider: "shell"},
		},
	}

	report, err := Generate(context.Background(), sol, Options{Workflow: filtered})
	require.NoError(t, err)

	assert.True(t, report.HasWorkflow)
	assert.Equal(t, 1, report.TotalActions)
	require.Len(t, report.ActionPlan, 1)
	assert.Equal(t, "build", report.ActionPlan[0].Name)
}

func TestGenerate_NilWorkflowOverrideFallsBack(t *testing.T) {
	sol := minimalSolution("app")
	sol.Spec.Workflow = &action.Workflow{
		Actions: map[string]*action.Action{
			"deploy": {Provider: "shell"},
		},
	}

	// nil Workflow in Options should fall back to sol.Spec.Workflow
	report, err := Generate(context.Background(), sol, Options{Workflow: nil})
	require.NoError(t, err)

	assert.True(t, report.HasWorkflow)
	require.Len(t, report.ActionPlan, 1)
	assert.Equal(t, "deploy", report.ActionPlan[0].Name)
}

// fingerprint status tests

func TestGenerate_FingerprintStatus_FirstRun(t *testing.T) {
	tmpDir := t.TempDir()
	srcFile := filepath.Join(tmpDir, "main.go")
	require.NoError(t, os.WriteFile(srcFile, []byte("package main"), 0o600))

	sol := minimalSolution("app")
	sol.Spec.Workflow = &action.Workflow{
		Actions: map[string]*action.Action{
			"build": {
				Provider: "shell",
				Sources:  []string{"main.go"},
			},
		},
	}

	sd := state.NewData()
	report, err := Generate(context.Background(), sol, Options{
		StateData: sd,
		Cwd:       tmpDir,
	})
	require.NoError(t, err)
	require.Len(t, report.ActionPlan, 1)
	assert.Equal(t, "stale", report.ActionPlan[0].FingerprintStatus)
	assert.Equal(t, "first run", report.ActionPlan[0].FingerprintReason)
}

// Regression for #522: an action whose source globs all match nothing reports
// the dedicated "no-sources" status in dry-run output rather than "error".
func TestGenerate_FingerprintStatus_AllSourcesMissing(t *testing.T) {
	tmpDir := t.TempDir()

	sol := minimalSolution("app")
	sol.Spec.Workflow = &action.Workflow{
		Actions: map[string]*action.Action{
			"build": {
				Provider: "shell",
				Sources:  []string{"does-not-exist-a.txt", "does-not-exist-b.txt"},
			},
		},
	}

	sd := state.NewData()
	report, err := Generate(context.Background(), sol, Options{
		StateData: sd,
		Cwd:       tmpDir,
	})
	require.NoError(t, err)
	require.Len(t, report.ActionPlan, 1)
	assert.Equal(t, "no-sources", report.ActionPlan[0].FingerprintStatus)
	assert.Contains(t, report.ActionPlan[0].FingerprintReason, "matched no files")
}

func TestGenerate_FingerprintStatus_UpToDate(t *testing.T) {
	tmpDir := t.TempDir()
	srcFile := filepath.Join(tmpDir, "main.go")
	require.NoError(t, os.WriteFile(srcFile, []byte("package main"), 0o600))

	sol := minimalSolution("app")
	sol.Spec.Workflow = &action.Workflow{
		Actions: map[string]*action.Action{
			"build": {
				Provider: "shell",
				Sources:  []string{"main.go"},
			},
		},
	}

	// Pre-populate state with matching hash
	sd := state.NewData()
	hash, err := fingerprint.HashFiles(tmpDir, []string{"main.go"})
	require.NoError(t, err)
	fingerprint.SaveHashes(sd, "build", hash, "", "")

	report, err := Generate(context.Background(), sol, Options{
		StateData: sd,
		Cwd:       tmpDir,
	})
	require.NoError(t, err)
	require.Len(t, report.ActionPlan, 1)
	assert.Equal(t, "up-to-date", report.ActionPlan[0].FingerprintStatus)
	assert.Equal(t, "up-to-date", report.ActionPlan[0].FingerprintReason)
}

func TestGenerate_FingerprintStatus_SourcesChanged(t *testing.T) {
	tmpDir := t.TempDir()
	srcFile := filepath.Join(tmpDir, "main.go")
	require.NoError(t, os.WriteFile(srcFile, []byte("package main"), 0o600))

	sol := minimalSolution("app")
	sol.Spec.Workflow = &action.Workflow{
		Actions: map[string]*action.Action{
			"build": {
				Provider: "shell",
				Sources:  []string{"main.go"},
			},
		},
	}

	// Pre-populate state with a different hash
	sd := state.NewData()
	fingerprint.SaveHashes(sd, "build", "sha256:old-hash", "", "")

	report, err := Generate(context.Background(), sol, Options{
		StateData: sd,
		Cwd:       tmpDir,
	})
	require.NoError(t, err)
	require.Len(t, report.ActionPlan, 1)
	assert.Equal(t, "stale", report.ActionPlan[0].FingerprintStatus)
	assert.Equal(t, "sources changed", report.ActionPlan[0].FingerprintReason)
}

func TestGenerate_FingerprintStatus_NoStateData(t *testing.T) {
	sol := minimalSolution("app")
	sol.Spec.Workflow = &action.Workflow{
		Actions: map[string]*action.Action{
			"build": {
				Provider: "shell",
				Sources:  []string{"main.go"},
			},
		},
	}

	// No StateData -- fingerprint status should be empty
	report, err := Generate(context.Background(), sol, Options{})
	require.NoError(t, err)
	require.Len(t, report.ActionPlan, 1)
	assert.Empty(t, report.ActionPlan[0].FingerprintStatus)
	assert.Empty(t, report.ActionPlan[0].FingerprintReason)
}

func TestGenerate_FingerprintStatus_NoSources(t *testing.T) {
	sol := minimalSolution("app")
	sol.Spec.Workflow = &action.Workflow{
		Actions: map[string]*action.Action{
			"deploy": {Provider: "shell"},
		},
	}

	sd := state.NewData()
	report, err := Generate(context.Background(), sol, Options{
		StateData: sd,
		Cwd:       "/tmp",
	})
	require.NoError(t, err)
	require.Len(t, report.ActionPlan, 1)
	assert.Empty(t, report.ActionPlan[0].FingerprintStatus)
	assert.Empty(t, report.ActionPlan[0].FingerprintReason)
}

func TestGenerate_MasksSensitiveNumericAndShortValuesInWhatIfAndVerboseInputs(t *testing.T) {
	t.Parallel()

	sol := minimalSolution("sensitive-dryrun")
	sol.Spec.Resolvers = map[string]*resolver.Resolver{
		"sensitivePin": {
			Name:      "sensitivePin",
			Sensitive: true,
		},
		"shortCode": {
			Name:      "shortCode",
			Sensitive: true,
		},
		"credDerivedPort": {
			Name: "credDerivedPort",
		},
	}

	pinRef := "sensitivePin"
	shortRef := "shortCode"
	portRef := "credDerivedPort"
	sol.Spec.Workflow = &action.Workflow{
		Actions: map[string]*action.Action{
			"deploy": {
				Provider: "shell",
				Inputs: map[string]*spec.ValueRef{
					"pin":    {Resolver: &pinRef},
					"short":  {Resolver: &shortRef},
					"port":   {Resolver: &portRef},
					"public": {Literal: "keep-visible"},
				},
			},
		},
	}

	reg := provider.NewRegistry(provider.WithAllowOverwrite(true))
	require.NoError(t, reg.Register(newMockProviderWithWhatIf("shell",
		func(_ context.Context, input any) (string, error) {
			inputs, _ := input.(map[string]any)
			return fmt.Sprintf("Would deploy pin=%v short=%v port=%v pub=%v",
				inputs["pin"], inputs["short"], inputs["port"], inputs["public"]), nil
		},
	)))

	rctx := resolver.NewContext()
	rctx.SetResult("credDerivedPort", &resolver.ExecutionResult{
		Value:            8443,
		Status:           resolver.ExecutionStatusSuccess,
		CredentialBacked: true,
	})

	report, err := Generate(context.Background(), sol, Options{
		Registry:        reg,
		Verbose:         true,
		ResolverContext: rctx,
		ResolverData: map[string]any{
			"sensitivePin":    94,
			"shortCode":       "xy",
			"credDerivedPort": 8443,
		},
	})
	require.NoError(t, err)
	require.Len(t, report.ActionPlan, 1)

	act := report.ActionPlan[0]
	assert.Equal(t, "Would deploy pin=[REDACTED] short=[REDACTED] port=[REDACTED] pub=keep-visible", act.WhatIf)
	assert.NotContains(t, act.WhatIf, "94")
	assert.NotContains(t, act.WhatIf, "xy")
	assert.NotContains(t, act.WhatIf, "8443")

	assert.Equal(t, redact.RedactedPlaceholder, act.MaterializedInputs["pin"])
	assert.Equal(t, redact.RedactedPlaceholder, act.MaterializedInputs["short"])
	assert.Equal(t, redact.RedactedPlaceholder, act.MaterializedInputs["port"])
	assert.Equal(t, "keep-visible", act.MaterializedInputs["public"])
}

func TestGenerate_RedactsSensitiveGraphBuildWarnings(t *testing.T) {
	t.Parallel()

	t.Run("sensitive or credential-backed resolver redacts graph build warning", func(t *testing.T) {
		t.Parallel()
		sol := minimalSolution("warn-sensitive")
		sol.Spec.Resolvers = map[string]*resolver.Resolver{
			"shortPin": {Name: "shortPin", Sensitive: true},
		}
		badExpr := celexp.Expression(`matches("a", "[" + _.shortPin)`)
		sol.Spec.Workflow = &action.Workflow{
			Actions: map[string]*action.Action{
				"deploy": {
					Provider: "shell",
					ForEach: &spec.ForEachClause{
						In: &spec.ValueRef{Expr: &badExpr},
					},
				},
			},
		}

		report, err := Generate(context.Background(), sol, Options{
			ResolverData: map[string]any{"shortPin": "xy"},
		})
		require.NoError(t, err)
		require.Equal(t, []string{"action graph build failed: [REDACTED]"}, report.Warnings)
	})

	t.Run("tracker redacts tracked credential substring in non-sensitive warning", func(t *testing.T) {
		t.Parallel()
		tracker := redact.NewTracker()
		ctx := redact.WithTracker(redact.WithSuppressGitHubActionsMasks(context.Background()), tracker)
		tracker.Track("super-secret-token")

		sol := minimalSolution("warn-tracker")
		badExpr := celexp.Expression(`matches("a", "[" + _.publicToken)`)
		sol.Spec.Workflow = &action.Workflow{
			Actions: map[string]*action.Action{
				"deploy": {
					Provider: "shell",
					ForEach: &spec.ForEachClause{
						In: &spec.ValueRef{Expr: &badExpr},
					},
				},
			},
		}

		report, err := Generate(ctx, sol, Options{
			ResolverData: map[string]any{"publicToken": "super-secret-token"},
		})
		require.NoError(t, err)
		require.Len(t, report.Warnings, 1)
		assert.NotContains(t, report.Warnings[0], "super-secret-token")
		assert.Contains(t, report.Warnings[0], redact.RedactedPlaceholder)
	})
}

type mockNestedPlanProvider struct {
	*mockProvider
	nestedFn func(ctx context.Context, inputs map[string]any, opts Options) ([]WhatIfAction, error)
}

func (m *mockNestedPlanProvider) GenerateNestedPlan(ctx context.Context, inputs map[string]any, opts Options) ([]WhatIfAction, error) {
	if m.nestedFn == nil {
		return nil, nil
	}
	return m.nestedFn(ctx, inputs, opts)
}

func TestGenerate_NestedPlanProvider(t *testing.T) {
	t.Parallel()

	t.Run("attaches multi-level children without flattening into parent actionPlan", func(t *testing.T) {
		t.Parallel()

		sol := minimalSolution("parent-app")
		sol.Spec.Workflow = &action.Workflow{
			Actions: map[string]*action.Action{
				"invokeChild": {
					Provider: "composite",
					Inputs: map[string]*spec.ValueRef{
						"source": {Literal: "./child.yaml"},
					},
				},
				"localStep": {
					Provider:  "shell",
					DependsOn: []string{"invokeChild"},
					Inputs: map[string]*spec.ValueRef{
						"command": {Literal: "echo done"},
					},
				},
			},
		}

		reg := provider.NewRegistry(provider.WithAllowOverwrite(true))
		require.NoError(t, reg.Register(newMockProvider("shell")))
		require.NoError(t, reg.Register(&mockNestedPlanProvider{
			mockProvider: newMockProviderWithWhatIf("composite", func(_ context.Context, input any) (string, error) {
				in, _ := input.(map[string]any)
				return fmt.Sprintf("Would execute solution %q", in["source"]), nil
			}),
			nestedFn: func(_ context.Context, inputs map[string]any, opts Options) ([]WhatIfAction, error) {
				assert.Equal(t, "./child.yaml", inputs["source"])
				assert.Nil(t, opts.Workflow, "parent workflow override must not leak into nested plan options")
				return []WhatIfAction{
					{
						Name:     "childStep",
						Provider: "composite",
						WhatIf:   `Would execute solution "./grandchild.yaml"`,
						Phase:    1,
						Section:  "actions",
						Children: []WhatIfAction{
							{
								Name:     "grandchildStep",
								Provider: "shell",
								WhatIf:   "Would execute ./init.sh",
								Phase:    1,
								Section:  "actions",
							},
						},
					},
				}, nil
			},
		}))

		report, err := Generate(context.Background(), sol, Options{
			Registry: reg,
			Workflow: sol.Spec.Workflow,
		})
		require.NoError(t, err)
		assert.Equal(t, 2, report.TotalActions, "TotalActions counts parent workflow actions without flattening children")
		require.Len(t, report.ActionPlan, 2)

		parentAct := report.ActionPlan[0]
		assert.Equal(t, "invokeChild", parentAct.Name)
		assert.Equal(t, `Would execute solution "./child.yaml"`, parentAct.WhatIf)
		require.Len(t, parentAct.Children, 1)
		assert.Equal(t, "childStep", parentAct.Children[0].Name)
		require.Len(t, parentAct.Children[0].Children, 1)
		assert.Equal(t, "grandchildStep", parentAct.Children[0].Children[0].Name)
	})

	t.Run("propagates error when NestedPlanProvider returns error", func(t *testing.T) {
		t.Parallel()

		sol := minimalSolution("parent-fail")
		sol.Spec.Workflow = &action.Workflow{
			Actions: map[string]*action.Action{
				"invokeChild": {
					Provider: "composite",
					Inputs:   map[string]*spec.ValueRef{"source": {Literal: "./missing.yaml"}},
				},
			},
		}

		reg := provider.NewRegistry(provider.WithAllowOverwrite(true))
		require.NoError(t, reg.Register(&mockNestedPlanProvider{
			mockProvider: newMockProvider("composite"),
			nestedFn: func(_ context.Context, _ map[string]any, _ Options) ([]WhatIfAction, error) {
				return nil, fmt.Errorf("solution \"./missing.yaml\": failed to load: file not found")
			},
		}))

		report, err := Generate(context.Background(), sol, Options{Registry: reg})
		require.Error(t, err)
		assert.Nil(t, report)
		assert.Contains(t, err.Error(), "failed to load")
	})

	t.Run("records warning and entry note when nested plan degrades gracefully", func(t *testing.T) {
		t.Parallel()

		sol := minimalSolution("parent-degrade")
		sol.Spec.Workflow = &action.Workflow{
			Actions: map[string]*action.Action{
				"invokeChild": {
					Provider: "composite",
					Inputs:   map[string]*spec.ValueRef{"source": {Literal: "./missing.yaml"}},
				},
				"afterChild": {
					Provider:  "shell",
					DependsOn: []string{"invokeChild"},
				},
			},
		}

		reg := provider.NewRegistry(provider.WithAllowOverwrite(true))
		require.NoError(t, reg.Register(newMockProvider("shell")))
		require.NoError(t, reg.Register(&mockNestedPlanProvider{
			mockProvider: newMockProviderWithWhatIf("composite", func(_ context.Context, _ any) (string, error) {
				return `Would execute solution "./missing.yaml"`, nil
			}),
			nestedFn: func(ctx context.Context, _ map[string]any, _ Options) ([]WhatIfAction, error) {
				RecordNestedEntryNote(ctx, "failed to load: file not found")
				RecordNestedWarning(ctx, `sub-solution "./missing.yaml": failed to load: file not found`)
				return nil, nil
			},
		}))

		report, err := Generate(context.Background(), sol, Options{Registry: reg})
		require.NoError(t, err)
		require.Len(t, report.ActionPlan, 2)
		assert.Equal(t, `Would execute solution "./missing.yaml" (failed to load: file not found)`, report.ActionPlan[0].WhatIf)
		assert.Empty(t, report.ActionPlan[0].Children)
		require.Len(t, report.Warnings, 1)
		assert.Contains(t, report.Warnings[0], "failed to load: file not found")
	})

	t.Run("passes raw inputs with secret metadata to NestedPlanProvider while redacting parent report", func(t *testing.T) {
		t.Parallel()

		srcRef := "secretSource"
		sol := minimalSolution("parent-secret")
		sol.Spec.Resolvers = map[string]*resolver.Resolver{
			"sensitivePin": {Name: "sensitivePin", Sensitive: true},
			"secretSource": {Name: "secretSource", Sensitive: true},
		}
		sol.Spec.Workflow = &action.Workflow{
			Actions: map[string]*action.Action{
				"invokeChild": {
					Provider: "composite",
					Inputs: map[string]*spec.ValueRef{
						"source": {Resolver: &srcRef},
						"inputs": {
							Literal: map[string]any{
								"pin": map[string]any{"rslvr": "sensitivePin"},
								"env": "prod",
							},
						},
					},
				},
			},
		}

		var (
			sawRawSource      any
			sawRawPin         any
			sawSecretProps    map[string]bool
			sawSensitiveInput map[string]bool
		)
		reg := provider.NewRegistry(provider.WithAllowOverwrite(true))
		require.NoError(t, reg.Register(&mockNestedPlanProvider{
			mockProvider: newMockProviderWithWhatIf("composite", func(_ context.Context, input any) (string, error) {
				in, _ := input.(map[string]any)
				return fmt.Sprintf("Would execute solution %v", in["source"]), nil
			}),
			nestedFn: func(ctx context.Context, inputs map[string]any, _ Options) ([]WhatIfAction, error) {
				sawRawSource = inputs["source"]
				subIn, _ := inputs["inputs"].(map[string]any)
				sawRawPin = subIn["pin"]
				sawSecretProps = provider.SecretPropertiesFromContext(ctx)
				sawSensitiveInput = SensitiveInputKeysFromContext(ctx)
				return nil, nil
			},
		}))

		report, err := Generate(context.Background(), sol, Options{
			Registry: reg,
			Verbose:  true,
			ResolverData: map[string]any{
				"sensitivePin": 94,
				"secretSource": "s9",
			},
		})
		require.NoError(t, err)
		assert.Equal(t, "s9", sawRawSource)
		assert.Equal(t, 94, sawRawPin)
		assert.True(t, sawSecretProps["source"])
		assert.True(t, sawSensitiveInput["pin"])
		assert.False(t, sawSensitiveInput["env"])

		require.Len(t, report.ActionPlan, 1)
		act := report.ActionPlan[0]
		assert.Equal(t, "Would execute solution [REDACTED]", act.WhatIf)
		assert.Equal(t, redact.RedactedPlaceholder, act.MaterializedInputs["source"])
		subMat, ok := act.MaterializedInputs["inputs"].(map[string]any)
		require.True(t, ok)
		assert.Equal(t, redact.RedactedPlaceholder, subMat["pin"])
		assert.Equal(t, "prod", subMat["env"])
	})

	t.Run("skips NestedPlanProvider when source is deferred or action is pre-skipped", func(t *testing.T) {
		t.Parallel()

		deferredExpr := celexp.Expression("__actions.prep.results.childPath")
		falseExpr := celexp.Expression("false")
		sol := minimalSolution("parent-skip")
		sol.Spec.Workflow = &action.Workflow{
			Actions: map[string]*action.Action{
				"prep": {Provider: "shell"},
				"deferredChild": {
					Provider:  "composite",
					DependsOn: []string{"prep"},
					Inputs:    map[string]*spec.ValueRef{"source": {Expr: &deferredExpr}},
				},
				"skippedChild": {
					Provider: "composite",
					When:     &spec.Condition{Expr: &falseExpr},
					Inputs:   map[string]*spec.ValueRef{"source": {Literal: "./child.yaml"}},
				},
			},
		}

		called := false
		reg := provider.NewRegistry(provider.WithAllowOverwrite(true))
		require.NoError(t, reg.Register(newMockProvider("shell")))
		require.NoError(t, reg.Register(&mockNestedPlanProvider{
			mockProvider: newMockProvider("composite"),
			nestedFn: func(_ context.Context, _ map[string]any, _ Options) ([]WhatIfAction, error) {
				called = true
				return nil, nil
			},
		}))

		report, err := Generate(context.Background(), sol, Options{Registry: reg})
		require.NoError(t, err)
		assert.False(t, called, "NestedPlanProvider must not be invoked for deferred source or pre-skipped action")
		require.Len(t, report.ActionPlan, 3)
		var skippedEntry *WhatIfAction
		for i := range report.ActionPlan {
			if report.ActionPlan[i].Name == "skippedChild" {
				skippedEntry = &report.ActionPlan[i]
				break
			}
		}
		require.NotNil(t, skippedEntry)
		assert.True(t, skippedEntry.WhenSkipped)
		assert.Contains(t, skippedEntry.WhatIf, "Would be skipped")
		assert.Contains(t, skippedEntry.WhatIf, "false")
	})

	t.Run("leaves runtime-deferred inputs unexpanded while expanding credential-only deferred inputs and sensitive forEach items", func(t *testing.T) {
		t.Parallel()

		deferredActions := celexp.Expression("__actions.prep.results.targets")
		pinsRef := "secretPins"
		sol := minimalSolution("parent-deferred-subinputs")
		sol.Spec.Resolvers = map[string]*resolver.Resolver{
			"secretPins": {Name: "secretPins", Sensitive: true},
			"secretCode": {Name: "secretCode", Sensitive: true},
			"publicEnv":  {Name: "publicEnv", Sensitive: false},
			"lookupKey":  {Name: "lookupKey", Sensitive: false},
		}
		dynDotNoCredTmpl := gotmpl.GoTemplatingContent(`{{$k := "__actions"}}{{if index . $k}}prod{{else}}dev{{end}}`)
		dynDollarNoCredTmpl := gotmpl.GoTemplatingContent(`{{$k := "__actions"}}{{if index $ $k}}./prod.yaml{{else}}./dev.yaml{{end}}`)
		sol.Spec.Workflow = &action.Workflow{
			Actions: map[string]*action.Action{
				"prep": {Provider: "shell", Alias: "build"},
				"deferredTargets": {
					Provider:  "composite",
					DependsOn: []string{"prep"},
					Inputs: map[string]*spec.ValueRef{
						"source":  {Literal: "./child.yaml"},
						"actions": {Expr: &deferredActions},
					},
				},
				"aliasFallbackDeferred": {
					Provider:  "composite",
					DependsOn: []string{"prep"},
					Inputs: map[string]*spec.ValueRef{
						"source": {Literal: "./child.yaml"},
						"inputs": {
							Literal: map[string]any{
								"apiKey":  map[string]any{"scrt": "my-api-key"},
								"enabled": map[string]any{"tmpl": `{{ if index . "build" }}true{{ else }}false{{ end }}`},
							},
						},
					},
				},
				"dynDotRootNoCred": {
					Provider:  "composite",
					DependsOn: []string{"prep"},
					Inputs: map[string]*spec.ValueRef{
						"source": {Literal: "./child.yaml"},
						"inputs": {
							Literal: map[string]any{
								"env": map[string]any{"tmpl": string(dynDotNoCredTmpl)},
							},
						},
					},
				},
				"dynDollarRootNoCred": {
					Provider:  "composite",
					DependsOn: []string{"prep"},
					Inputs: map[string]*spec.ValueRef{
						"source": {Tmpl: &dynDollarNoCredTmpl},
					},
				},
				"runtimeParamDeferred": {
					Provider:  "composite",
					DependsOn: []string{"prep"},
					Inputs: map[string]*spec.ValueRef{
						"source": {Literal: "./child.yaml"},
						"inputs": {
							Literal: map[string]any{
								"env":     "prod",
								"enabled": map[string]any{"expr": "__actions.prep.results.enabled"},
							},
						},
					},
				},
				"tmplFallbackDeferred": {
					Provider:  "composite",
					DependsOn: []string{"prep"},
					Inputs: map[string]*spec.ValueRef{
						"source": {Literal: "./child.yaml"},
						"inputs": {
							Literal: map[string]any{
								"apiKey":  map[string]any{"scrt": "my-api-key"},
								"enabled": map[string]any{"tmpl": `{{ if index (.) "__actions" }}{{ .__actions.prep.results.enabled }}{{ else }}false{{ end }}`},
							},
						},
					},
				},
				"credAndSensitiveForEach": {
					Provider: "composite",
					ForEach: &spec.ForEachClause{
						Item: "pinVal",
						In:   &spec.ValueRef{Resolver: &pinsRef},
					},
					Inputs: map[string]*spec.ValueRef{
						"source": {Literal: "./child.yaml"},
						"inputs": {
							Literal: map[string]any{
								"env":         "production",
								"apiKey":      map[string]any{"scrt": "my-api-key"},
								"pin":         map[string]any{"expr": "__item"},
								"alias":       map[string]any{"expr": "pinVal"},
								"explicitRef": map[string]any{"tmpl": "{{ ._.secretCode }}"},
								"parenRef":    map[string]any{"tmpl": `{{ index ($._) "secretCode" }}`},
								"dynMapRef":   map[string]any{"tmpl": `{{$k := "secretCode"}}{{ index ._ $k }}`},
								"publicIdx1":  map[string]any{"tmpl": `{{ index ._ "publicEnv" }}`},
								"publicIdx2":  map[string]any{"tmpl": `{{ index ($._) "publicEnv" }}`},
								"mixedWhole":  map[string]any{"expr": "_.publicEnv == 'staging' ? _ : {}"},
								"mixedDynKey": map[string]any{"expr": "string(_[_.lookupKey])"},
							},
						},
					},
				},
			},
		}

		var (
			calls          int
			sawPins        []any
			sawTaintedKeys map[string]bool
			sawSecretProps map[string]bool
		)
		reg := provider.NewRegistry(provider.WithAllowOverwrite(true))
		require.NoError(t, reg.Register(newMockProvider("shell")))
		require.NoError(t, reg.Register(&mockNestedPlanProvider{
			mockProvider: newMockProvider("composite"),
			nestedFn: func(ctx context.Context, inputs map[string]any, _ Options) ([]WhatIfAction, error) {
				calls++
				sub, _ := inputs["inputs"].(map[string]any)
				sawPins = append(sawPins, sub["pin"])
				assert.Equal(t, "production", sub["env"])
				assert.Equal(t, "<redacted:scrt:my-api-key>", sub["apiKey"])
				sawTaintedKeys = SensitiveInputKeysFromContext(ctx)
				sawSecretProps = provider.SecretPropertiesFromContext(ctx)
				return nil, nil
			},
		}))

		report, err := Generate(context.Background(), sol, Options{
			Registry: reg,
			ResolverData: map[string]any{
				"secretPins": []any{91, 92},
				"secretCode": "xy",
				"publicEnv":  "staging",
				"lookupKey":  "secretCode",
			},
		})
		require.NoError(t, err)
		assert.Equal(t, 2, calls, "all __actions and dynamic-root actions (including no-credential . and $ lookups) must remain deferred while 2 credAndSensitiveForEach iterations expand")
		assert.Equal(t, []any{int64(91), int64(92)}, sawPins)
		assert.True(t, sawTaintedKeys["apiKey"], "scrt: sub-input must be tainted")
		assert.True(t, sawTaintedKeys["pin"], "__item over sensitive forEach must be tainted")
		assert.True(t, sawTaintedKeys["alias"], "custom forEach alias over sensitive forEach must be tainted")
		assert.True(t, sawTaintedKeys["explicitRef"], "{{ ._.secretCode }} sub-input must be tainted")
		assert.True(t, sawTaintedKeys["parenRef"], "{{ index ($._) \"secretCode\" }} sub-input must be tainted")
		assert.True(t, sawTaintedKeys["dynMapRef"], "dynamic {{ index ._ $k }} sub-input must be tainted conservatively")
		assert.True(t, sawTaintedKeys["mixedWhole"], "mixed static + whole-map CEL expression must be tainted")
		assert.True(t, sawTaintedKeys["mixedDynKey"], "mixed static + dynamic-key CEL expression must be tainted")
		assert.False(t, sawTaintedKeys["env"], "public sibling parameter must not be tainted")
		assert.False(t, sawTaintedKeys["publicIdx1"], "static {{ index ._ \"publicEnv\" }} must not be tainted by unrelated sensitive resolvers")
		assert.False(t, sawTaintedKeys["publicIdx2"], "static {{ index ($._) \"publicEnv\" }} must not be tainted by unrelated sensitive resolvers")
		assert.False(t, sawSecretProps["inputs"], "top-level inputs map must not be marked wholesale secret")
		require.Len(t, report.ActionPlan, 9)
	})

	t.Run("does not set SolutionDirectory for remote catalog refs or API runmode", func(t *testing.T) {
		t.Parallel()

		sol := minimalSolution("remote-parent")
		sol.SetPath("remote:ghcr.io/example/remote-parent@1.0.0")
		sol.Spec.Workflow = &action.Workflow{
			Actions: map[string]*action.Action{
				"invokeChild": {
					Provider: "composite",
					Inputs:   map[string]*spec.ValueRef{"source": {Literal: "./child.yaml"}},
				},
			},
		}

		var sawSolDir bool
		reg := provider.NewRegistry(provider.WithAllowOverwrite(true))
		require.NoError(t, reg.Register(&mockNestedPlanProvider{
			mockProvider: newMockProvider("composite"),
			nestedFn: func(ctx context.Context, _ map[string]any, _ Options) ([]WhatIfAction, error) {
				_, sawSolDir = provider.SolutionDirectoryFromContext(ctx)
				return nil, nil
			},
		}))

		_, err := Generate(context.Background(), sol, Options{Registry: reg})
		require.NoError(t, err)
		assert.False(t, sawSolDir, "remote: solution path must not set SolutionDirectory")
	})
}

func BenchmarkGenerate_NestedPlan(b *testing.B) {
	sol := minimalSolution("bench-nested")
	sol.Spec.Workflow = &action.Workflow{
		Actions: map[string]*action.Action{
			"invokeChild": {
				Provider: "composite",
				Inputs:   map[string]*spec.ValueRef{"source": {Literal: "./child.yaml"}},
			},
		},
	}

	reg := provider.NewRegistry(provider.WithAllowOverwrite(true))
	_ = reg.Register(&mockNestedPlanProvider{
		mockProvider: newMockProvider("composite"),
		nestedFn: func(_ context.Context, _ map[string]any, _ Options) ([]WhatIfAction, error) {
			return []WhatIfAction{
				{Name: "stepA", Provider: "shell", WhatIf: "Would run stepA", Phase: 1, Section: "actions"},
				{Name: "stepB", Provider: "shell", WhatIf: "Would run stepB", Phase: 2, Section: "actions"},
			}, nil
		},
	})

	opts := Options{Registry: reg}
	ctx := context.Background()

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_, _ = Generate(ctx, sol, opts)
	}
}

func TestGenerate_RequestContextDeferredInputsAndForEach(t *testing.T) {
	sol := minimalSolution("request-dryrun")
	forEachIn := celexp.Expression(`__request.claims.groups`)
	cmdExpr := celexp.Expression(`"deploy --caller=" + __request.callerType`)
	whenExpr := celexp.Expression(`__request.authenticated`)
	sol.Spec.Workflow = &action.Workflow{
		Actions: map[string]*action.Action{
			"deploy": {
				Provider: "shell",
				When:     &spec.Condition{Expr: &whenExpr},
				ForEach:  &spec.ForEachClause{In: &spec.ValueRef{Expr: &forEachIn}},
				Inputs: map[string]*spec.ValueRef{
					"command": {Expr: &cmdExpr},
				},
			},
		},
	}

	reg := provider.NewRegistry()
	require.NoError(t, reg.Register(newMockProvider("shell")))

	apiCtx := provider.WithRequestMetadata(context.Background(), map[string]any{
		"authenticated": true,
		"callerType":    "user",
		"claims": map[string]any{
			"groups": []string{"team-a", "team-b"},
		},
	})

	report, err := Generate(apiCtx, sol, Options{Registry: reg, Verbose: true})
	require.NoError(t, err)
	assert.True(t, report.DryRun)
	require.Len(t, report.ActionPlan, 2)
	assert.Equal(t, "deploy[0]", report.ActionPlan[0].Name)
	assert.Equal(t, "deploy[1]", report.ActionPlan[1].Name)
	assert.Contains(t, report.ActionPlan[0].DeferredInputs, "command")
}

func TestGenerate_DefaultOutputDirAndOutputDirVar(t *testing.T) {
	t.Run("evaluates defaultOutputDir without creating dir and resolves __outputDir in inputs", func(t *testing.T) {
		base := t.TempDir()
		msgExpr := celexp.Expression(`"Created in " + __outputDir`)
		whenExpr := celexp.Expression(`__outputDir != ""`)

		sol := minimalSolution("default-out-dryrun")
		sol.Spec.Workflow = &action.Workflow{
			DefaultOutputDir: &spec.ValueRef{Literal: "scafctl-tutorials"},
			Actions: map[string]*action.Action{
				"announce": {
					Provider: "message",
					When:     &spec.Condition{Expr: &whenExpr},
					Inputs:   map[string]*spec.ValueRef{"message": {Expr: &msgExpr}},
				},
			},
		}

		reg := provider.NewRegistry()
		require.NoError(t, reg.Register(newMockProvider("message")))

		report, err := Generate(context.Background(), sol, Options{
			Registry: reg,
			Verbose:  true,
			Cwd:      base,
		})
		require.NoError(t, err)
		expectedDir := filepath.Join(base, "scafctl-tutorials")
		assert.Equal(t, expectedDir, report.OutputDir)
		require.Len(t, report.ActionPlan, 1)
		assert.Equal(t, "Created in "+expectedDir, report.ActionPlan[0].MaterializedInputs["message"])
		assert.Empty(t, report.ActionPlan[0].DeferredInputs)

		_, statErr := os.Stat(expectedDir)
		assert.True(t, os.IsNotExist(statErr), "dry-run must not create defaultOutputDir on disk")
	})

	t.Run("explicit OutputDirectory on context overrides defaultOutputDir and binds __outputDir", func(t *testing.T) {
		base := t.TempDir()
		msgTmpl := gotmpl.GoTemplatingContent(`dir={{ .__outputDir }}`)

		sol := minimalSolution("override-dryrun")
		sol.Spec.Workflow = &action.Workflow{
			DefaultOutputDir: &spec.ValueRef{Literal: "scafctl-tutorials"},
			Actions: map[string]*action.Action{
				"announce": {
					Provider: "message",
					Inputs:   map[string]*spec.ValueRef{"message": {Tmpl: &msgTmpl}},
				},
			},
		}

		reg := provider.NewRegistry()
		require.NoError(t, reg.Register(newMockProvider("message")))

		ctx := provider.WithOutputDirectory(context.Background(), base)
		report, err := Generate(ctx, sol, Options{
			Registry: reg,
			Verbose:  true,
			Cwd:      base,
		})
		require.NoError(t, err)
		assert.Equal(t, base, report.OutputDir)
		require.Len(t, report.ActionPlan, 1)
		assert.Equal(t, "dir="+base, report.ActionPlan[0].MaterializedInputs["message"])
	})

	t.Run("runmode.API keeps OutputDir and __outputDir empty", func(t *testing.T) {
		sandbox := t.TempDir()
		msgExpr := celexp.Expression(`__outputDir`)
		sol := minimalSolution("api-dryrun")
		sol.Spec.Workflow = &action.Workflow{
			Actions: map[string]*action.Action{
				"announce": {
					Provider: "message",
					Inputs:   map[string]*spec.ValueRef{"message": {Expr: &msgExpr}},
				},
			},
		}

		reg := provider.NewRegistry()
		require.NoError(t, reg.Register(newMockProvider("message")))

		apiCtx := runmode.WithMode(provider.WithOutputDirectory(context.Background(), sandbox), runmode.API)
		report, err := Generate(apiCtx, sol, Options{Registry: reg, Verbose: true, Cwd: sandbox})
		require.NoError(t, err)
		assert.Empty(t, report.OutputDir)
		require.Len(t, report.ActionPlan, 1)
		assert.Equal(t, "", report.ActionPlan[0].MaterializedInputs["message"])
	})

	t.Run("when condition evaluating __outputDir false skips action and clears inputs", func(t *testing.T) {
		base := t.TempDir()
		whenFalse := celexp.Expression(`__outputDir == "/nonexistent/target"`)
		msgExpr := celexp.Expression(`"Created in " + __outputDir`)

		sol := minimalSolution("when-false-dryrun")
		sol.Spec.Workflow = &action.Workflow{
			DefaultOutputDir: &spec.ValueRef{Literal: "scafctl-tutorials"},
			Actions: map[string]*action.Action{
				"announce": {
					Provider: "message",
					When:     &spec.Condition{Expr: &whenFalse},
					Inputs:   map[string]*spec.ValueRef{"message": {Expr: &msgExpr}},
				},
			},
		}

		reg := provider.NewRegistry()
		require.NoError(t, reg.Register(newMockProvider("message")))

		report, err := Generate(context.Background(), sol, Options{
			Registry: reg,
			Verbose:  true,
			Cwd:      base,
		})
		require.NoError(t, err)
		require.Len(t, report.ActionPlan, 1)
		assert.True(t, report.ActionPlan[0].WhenSkipped)
		assert.Empty(t, report.ActionPlan[0].MaterializedInputs)
		assert.Empty(t, report.ActionPlan[0].DeferredInputs)
	})

	t.Run("rejects sensitive resolver in defaultOutputDir without leaking secret value", func(t *testing.T) {
		ctx := redact.WithSuppressGitHubActionsMasks(context.Background())
		base := t.TempDir()
		badExpr := celexp.Expression(`"../" + _.secretPart`)

		sol := minimalSolution("bad-default-out-dryrun")
		sol.Spec.Resolvers = map[string]*resolver.Resolver{
			"secretPart": {
				Sensitive: true,
			},
		}
		sol.Spec.Workflow = &action.Workflow{
			DefaultOutputDir: &spec.ValueRef{Expr: &badExpr},
			Actions: map[string]*action.Action{
				"announce": {
					Provider: "message",
					Inputs:   map[string]*spec.ValueRef{"message": {Literal: "hi"}},
				},
			},
		}

		reg := provider.NewRegistry()
		require.NoError(t, reg.Register(newMockProvider("message")))

		report, err := Generate(ctx, sol, Options{
			Registry:     reg,
			Cwd:          base,
			ResolverData: map[string]any{"secretPart": "escaped-token-value"},
		})
		require.NoError(t, err)
		assert.Empty(t, report.OutputDir)
		require.NotEmpty(t, report.Warnings)
		assert.NotContains(t, report.Warnings[0], "escaped-token-value")
		assert.Contains(t, report.Warnings[0], "cannot reference secrets or sensitive resolvers")
	})

	t.Run("keeps workflow.env __outputDir entries deferred instead of materializing env.KEY input", func(t *testing.T) {
		base := t.TempDir()
		envExpr := celexp.Expression(`__outputDir`)

		sol := minimalSolution("workflow-env-outdir")
		sol.Spec.Workflow = &action.Workflow{
			DefaultOutputDir: &spec.ValueRef{Literal: "sub"},
			Env: map[string]*spec.ValueRef{
				"OUT": {Expr: &envExpr},
			},
			Actions: map[string]*action.Action{
				"run": {
					Provider: "exec",
					Inputs:   map[string]*spec.ValueRef{"input": {Literal: "hi"}},
				},
			},
		}

		execMock := newMockProvider("exec")
		execMock.desc.Schema.Properties["env"] = &jsonschema.Schema{Type: "object"}
		reg := provider.NewRegistry()
		require.NoError(t, reg.Register(execMock))

		report, err := Generate(context.Background(), sol, Options{
			Registry: reg,
			Verbose:  true,
			Cwd:      base,
		})
		require.NoError(t, err)
		require.Len(t, report.ActionPlan, 1)
		assert.NotContains(t, report.ActionPlan[0].MaterializedInputs, "env.OUT")
		assert.Contains(t, report.ActionPlan[0].DeferredInputs, "env.OUT")
	})

	t.Run("configured action.outputDir overrides escaping defaultOutputDir in dry-run", func(t *testing.T) {
		base := t.TempDir()
		cfgDir := filepath.Join(base, "cfg-dry")
		msgExpr := celexp.Expression(`"dir=" + __outputDir`)

		sol := minimalSolution("cfg-outdir-override")
		sol.Spec.Workflow = &action.Workflow{
			DefaultOutputDir: &spec.ValueRef{Literal: "../escape"},
			Actions: map[string]*action.Action{
				"say": {
					Provider: "message",
					Inputs:   map[string]*spec.ValueRef{"message": {Expr: &msgExpr}},
				},
			},
		}

		reg := provider.NewRegistry()
		require.NoError(t, reg.Register(newMockProvider("message")))

		ctx := config.WithConfig(context.Background(), &config.Config{
			Action: config.ActionConfig{OutputDir: cfgDir},
		})
		report, err := Generate(ctx, sol, Options{
			Registry: reg,
			Verbose:  true,
			Cwd:      base,
		})
		require.NoError(t, err)
		assert.Empty(t, report.Warnings)
		assert.Equal(t, cfgDir, report.OutputDir)
		require.Len(t, report.ActionPlan, 1)
		assert.Equal(t, "dir="+cfgDir, report.ActionPlan[0].MaterializedInputs["message"])
	})
}
