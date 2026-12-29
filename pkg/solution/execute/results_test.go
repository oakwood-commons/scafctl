// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package execute

import (
	"bytes"
	"testing"
	"time"

	"github.com/oakwood-commons/scafctl/pkg/celexp"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResolverProviderName(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		resolver *resolver.Resolver
		expected string
	}{
		{
			name: "with provider",
			resolver: &resolver.Resolver{
				Resolve: &resolver.ResolvePhase{
					With: []resolver.ProviderSource{{Provider: "static"}},
				},
			},
			expected: "static",
		},
		{
			name:     "nil resolve",
			resolver: &resolver.Resolver{},
			expected: "unknown",
		},
		{
			name: "empty with",
			resolver: &resolver.Resolver{
				Resolve: &resolver.ResolvePhase{
					With: []resolver.ProviderSource{},
				},
			},
			expected: "unknown",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.expected, ResolverProviderName(tt.resolver))
		})
	}
}

func TestFilterResolversWithDependencies_Empty(t *testing.T) {
	t.Parallel()

	resolvers := []*resolver.Resolver{
		{Name: "a"},
		{Name: "b"},
	}

	// Empty targetNames returns all
	result := FilterResolversWithDependencies(resolvers, nil, nil)
	assert.Len(t, result, 2)
}

func TestFilterResolversWithDependencies_TargetOnly(t *testing.T) {
	t.Parallel()

	resolvers := []*resolver.Resolver{
		{Name: "a", Resolve: &resolver.ResolvePhase{
			With: []resolver.ProviderSource{{Provider: "static"}},
		}},
		{Name: "b", Resolve: &resolver.ResolvePhase{
			With: []resolver.ProviderSource{{Provider: "static"}},
		}},
		{Name: "c", Resolve: &resolver.ResolvePhase{
			With: []resolver.ProviderSource{{Provider: "static"}},
		}},
	}

	result := FilterResolversWithDependencies(resolvers, []string{"b"}, nil)
	assert.Len(t, result, 1)
	assert.Equal(t, "b", result[0].Name)
}

func TestFilterResolversWithDependencies_ExplicitExcluded(t *testing.T) {
	t.Parallel()

	resolvers := []*resolver.Resolver{
		{Name: "a"},
		{Name: "b"},
		{Name: "debug", Explicit: true},
	}

	// Bare invocation excludes explicit
	result := FilterResolversWithDependencies(resolvers, nil, nil)
	assert.Len(t, result, 2)
	assert.Equal(t, "a", result[0].Name)
	assert.Equal(t, "b", result[1].Name)
}

func TestFilterResolversWithDependencies_ExplicitIncludedWhenNamed(t *testing.T) {
	t.Parallel()

	resolvers := []*resolver.Resolver{
		{Name: "a"},
		{Name: "debug", Explicit: true, Resolve: &resolver.ResolvePhase{
			With: []resolver.ProviderSource{{Provider: "static"}},
		}},
	}

	result := FilterResolversWithDependencies(resolvers, []string{"debug"}, nil)
	assert.Len(t, result, 1)
	assert.Equal(t, "debug", result[0].Name)
}

func TestFilterResolversWithDependencies_NoExplicitUnchanged(t *testing.T) {
	t.Parallel()

	resolvers := []*resolver.Resolver{
		{Name: "a"},
		{Name: "b"},
	}

	// No explicit resolvers — returns original slice
	result := FilterResolversWithDependencies(resolvers, nil, nil)
	assert.Len(t, result, 2)
	assert.Equal(t, resolvers, result, "should return original slice when no explicit resolvers exist")
}

func TestFilterResolversWithDependencies_ExplicitDepPreserved(t *testing.T) {
	t.Parallel()

	resolvers := []*resolver.Resolver{
		{Name: "config", Explicit: true, Resolve: &resolver.ResolvePhase{
			With: []resolver.ProviderSource{{Provider: "static"}},
		}},
		{Name: "app", DependsOn: []string{"config"}, Resolve: &resolver.ResolvePhase{
			With: []resolver.ProviderSource{{Provider: "static"}},
		}},
	}

	// Bare invocation: "app" is non-explicit and depends on "config" (explicit).
	// The dependency closure must preserve "config".
	result := FilterResolversWithDependencies(resolvers, nil, nil)
	assert.Len(t, result, 2)
	assert.Equal(t, "config", result[0].Name, "explicit dep should be preserved")
	assert.Equal(t, "app", result[1].Name)
}

func TestFilterResolversWithDependencies_IncludesCrossResolverValidateDeps(t *testing.T) {
	t.Parallel()

	valExpr := celexp.Expression("__self in _.allowedEnvs")
	srcExpr := celexp.Expression("_.rawRegions")
	resolvers := []*resolver.Resolver{
		{
			Name: "rawRegions",
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{{Provider: "static", Inputs: map[string]*resolver.ValueRef{"value": {Literal: []any{"dev", "prod"}}}}},
			},
		},
		{
			Name: "allowedEnvs",
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{{Provider: "cel", Inputs: map[string]*resolver.ValueRef{"expression": {Expr: &srcExpr}}}},
			},
		},
		{
			Name: "targetEnv",
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{{Provider: "static", Inputs: map[string]*resolver.ValueRef{"value": {Literal: "dev"}}}},
			},
			Validate: &resolver.ValidatePhase{
				With: []resolver.ProviderValidation{{
					Provider: "cel",
					Inputs:   map[string]*resolver.ValueRef{"expression": {Expr: &valExpr}},
				}},
			},
		},
		{
			Name: "unrelated",
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{{Provider: "static", Inputs: map[string]*resolver.ValueRef{"value": {Literal: "skip"}}}},
			},
		},
	}

	result := FilterResolversWithDependencies(resolvers, []string{"targetEnv"}, nil)
	gotNames := make([]string, 0, len(result))
	for _, r := range result {
		gotNames = append(gotNames, r.Name)
	}
	assert.Equal(t, []string{"rawRegions", "allowedEnvs", "targetEnv"}, gotNames)

	// BuildPhases continues to keep targetEnv independent of allowedEnvs during resolution.
	plan, err := resolver.BuildPhases(result, nil)
	require.NoError(t, err)
	require.Len(t, plan.DeferredWork, 1)
	assert.Equal(t, "targetEnv", plan.DeferredWork[0].ResolverName)
	assert.Equal(t, []string{"allowedEnvs"}, plan.DeferredWork[0].DependsOn)

	// When validation is skipped, validate-only dependencies are omitted.
	skippedTargeted := FilterResolversWithDependencies(resolvers, []string{"targetEnv"}, nil, WithSkipValidationDeps(true))
	require.Len(t, skippedTargeted, 1)
	assert.Equal(t, "targetEnv", skippedTargeted[0].Name)

	// Also verify the empty-targetNames branch omits explicit validate-only dependencies when skipped.
	explicitValidateDepResolvers := []*resolver.Resolver{
		{
			Name:     "explicitValDep",
			Explicit: true,
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{{Provider: "static", Inputs: map[string]*resolver.ValueRef{"value": {Literal: []any{"dev"}}}}},
			},
		},
		{
			Name: "mainResolver",
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{{Provider: "static", Inputs: map[string]*resolver.ValueRef{"value": {Literal: "dev"}}}},
			},
			Validate: &resolver.ValidatePhase{
				With: []resolver.ProviderValidation{{
					Provider: "cel",
					Inputs:   map[string]*resolver.ValueRef{"expression": {Expr: func() *celexp.Expression { e := celexp.Expression("__self in _.explicitValDep"); return &e }()}},
				}},
			},
		},
	}
	assert.Len(t, FilterResolversWithDependencies(explicitValidateDepResolvers, nil, nil), 2)
	skippedBare := FilterResolversWithDependencies(explicitValidateDepResolvers, nil, nil, WithSkipValidationDeps(true))
	require.Len(t, skippedBare, 1)
	assert.Equal(t, "mainResolver", skippedBare[0].Name)

	// Whole-namespace validation rule retains all defined resolvers unless validation is skipped.
	wholeValExpr := celexp.Expression("__self == _.expected && size(_) == 3")
	wholeValResolvers := []*resolver.Resolver{
		{Name: "target", Validate: &resolver.ValidatePhase{With: []resolver.ProviderValidation{{Provider: "cel", Inputs: map[string]*resolver.ValueRef{"expression": {Expr: &wholeValExpr}}}}}},
		{Name: "expected"},
		{Name: "extra"},
	}
	assert.Len(t, FilterResolversWithDependencies(wholeValResolvers, []string{"target"}, nil), 3)
	assert.Len(t, FilterResolversWithDependencies(wholeValResolvers, []string{"target"}, nil, WithSkipValidationDeps(true)), 1)
}

func TestBuildExecutionData(t *testing.T) {
	t.Parallel()

	resolverCtx := resolver.NewContext()
	resolverCtx.SetResult("db", &resolver.ExecutionResult{
		Value:             "conn-string",
		Status:            resolver.ExecutionStatusSuccess,
		Phase:             2,
		TotalDuration:     250 * time.Millisecond,
		ProviderCallCount: 1,
		ValueSizeBytes:    42,
		DependencyCount:   1,
		PhaseMetrics: []resolver.PhaseMetrics{
			{Phase: "resolve", Duration: 200 * time.Millisecond},
			{Phase: "validate", Duration: 50 * time.Millisecond},
		},
	})
	resolverCtx.SetResult("env", &resolver.ExecutionResult{
		Value:             "prod",
		Status:            resolver.ExecutionStatusSuccess,
		Phase:             1,
		TotalDuration:     5 * time.Millisecond,
		ProviderCallCount: 1,
		ValueSizeBytes:    4,
		DependencyCount:   0,
	})

	resolvers := []*resolver.Resolver{
		{
			Name: "env",
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{{Provider: "static"}},
			},
		},
		{
			Name: "db",
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{{Provider: "cel"}},
			},
		},
	}

	data := BuildExecutionData(resolverCtx, resolvers, 300*time.Millisecond)

	assert.Contains(t, data, "resolvers")
	assert.Contains(t, data, "summary")

	resolversMeta, ok := data["resolvers"].(map[string]any)
	require.True(t, ok)
	assert.Len(t, resolversMeta, 2)

	envMeta, ok := resolversMeta["env"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, 1, envMeta["phase"])
	assert.Equal(t, "success", envMeta["status"])
	assert.Equal(t, "static", envMeta["provider"])

	dbMeta, ok := resolversMeta["db"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, 2, dbMeta["phase"])
	assert.Equal(t, "cel", dbMeta["provider"])
	assert.Equal(t, "250ms", dbMeta["duration"])

	phaseMetrics, ok := dbMeta["phaseMetrics"].([]map[string]any)
	require.True(t, ok)
	assert.Len(t, phaseMetrics, 2)

	summary, ok := data["summary"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "300ms", summary["totalDuration"])
	assert.Equal(t, 2, summary["resolverCount"])
}

func TestBuildExecutionData_NoDeferredValidation(t *testing.T) {
	t.Parallel()

	resolverCtx := resolver.NewContext()
	resolverCtx.SetResult("env", &resolver.ExecutionResult{
		Value:  "prod",
		Status: resolver.ExecutionStatusSuccess,
		Phase:  1,
	})

	data := BuildExecutionData(resolverCtx, []*resolver.Resolver{{Name: "env"}}, time.Second)

	assert.NotContains(t, data, "deferredValidation",
		"deferredValidation must be omitted when the phase did not run")
}

func TestBuildExecutionData_WithDeferredValidation(t *testing.T) {
	t.Parallel()

	resolverCtx := resolver.NewContext()
	resolverCtx.SetResult("checker", &resolver.ExecutionResult{
		Value:  "check",
		Status: resolver.ExecutionStatusSuccess,
		Phase:  1,
	})
	resolverCtx.SetDeferredValidation(&resolver.DeferredValidationSummary{
		Evaluated:  2,
		Failed:     1,
		Skipped:    1,
		Suppressed: []string{"downstream"},
		Cycles:     [][]string{{"a", "b"}},
		Results: []resolver.DeferredValidationFailure{
			{
				ResolverName: "checker",
				Failures: []resolver.ValidationFailure{
					{Rule: 0, Provider: "assert", Message: "env must differ from region"},
				},
			},
		},
	})

	data := BuildExecutionData(resolverCtx, []*resolver.Resolver{{Name: "checker"}}, time.Second)

	dv, ok := data["deferredValidation"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, 2, dv["evaluated"])
	assert.Equal(t, 1, dv["failed"])
	assert.Equal(t, 1, dv["skipped"])
	assert.Equal(t, []string{"downstream"}, dv["suppressed"])
	assert.Equal(t, [][]string{{"a", "b"}}, dv["cycles"])

	results, ok := dv["results"].([]map[string]any)
	require.True(t, ok)
	require.Len(t, results, 1)
	assert.Equal(t, "checker", results[0]["resolver"])
	assert.Equal(t, []string{"env must differ from region"}, results[0]["messages"])
}

func TestBuildExecutionData_MissingResult(t *testing.T) {
	t.Parallel()

	resolverCtx := resolver.NewContext()
	resolvers := []*resolver.Resolver{
		{
			Name: "missing",
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{{Provider: "http"}},
			},
		},
	}

	data := BuildExecutionData(resolverCtx, resolvers, 100*time.Millisecond)

	resolversMeta := data["resolvers"].(map[string]any)
	missingMeta, ok := resolversMeta["missing"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, 0, missingMeta["phase"])
	assert.Equal(t, "0s", missingMeta["duration"])
	assert.Equal(t, "unknown", missingMeta["status"])
	assert.Equal(t, "http", missingMeta["provider"])
}

func TestBuildExecutionData_SkippedResolver(t *testing.T) {
	t.Parallel()

	resolverCtx := resolver.NewContext()
	resolverCtx.SetResult("environment", &resolver.ExecutionResult{
		Value:             "development",
		Status:            resolver.ExecutionStatusSuccess,
		Phase:             1,
		Provider:          "parameter",
		ProviderCallCount: 1,
		TotalDuration:     2 * time.Millisecond,
	})
	resolverCtx.SetSkippedResult("prod_secrets", &resolver.ExecutionResult{
		Status:        resolver.ExecutionStatusSkipped,
		Phase:         2,
		TotalDuration: 0,
	})
	resolverCtx.SetResult("active_static", &resolver.ExecutionResult{
		Value:             "ok",
		Status:            resolver.ExecutionStatusSuccess,
		Phase:             1,
		Provider:          "static",
		ProviderVersion:   "1.0.0",
		ProviderSource:    "builtin",
		ProviderCallCount: 1,
		TotalDuration:     4 * time.Millisecond,
	})

	resolvers := []*resolver.Resolver{
		{
			Name: "environment",
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{{Provider: "parameter"}},
			},
		},
		{
			Name: "prod_secrets",
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{{Provider: "static"}},
			},
		},
		{
			Name: "active_static",
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{{Provider: "static"}},
			},
		},
	}

	data := BuildExecutionData(resolverCtx, resolvers, 5*time.Millisecond)

	// Skipped resolver must remain absent from the evaluation data map (_).
	assert.NotContains(t, resolverCtx.ToMap(), "prod_secrets")

	resolversMeta := data["resolvers"].(map[string]any)
	skippedMeta, ok := resolversMeta["prod_secrets"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "skipped", skippedMeta["status"])
	assert.Equal(t, 2, skippedMeta["phase"])
	assert.Equal(t, "static", skippedMeta["provider"])

	summary := data["summary"].(map[string]any)
	assert.Equal(t, 2, summary["phaseCount"])

	// Skipped resolvers must not be counted as provider failures or successes.
	provSummary := data["providerSummary"].(map[string]any)
	staticSummary := provSummary["static"].(map[string]any)
	assert.Equal(t, 2, staticSummary["resolverCount"])
	assert.Equal(t, 1, staticSummary["successCount"])
	assert.Equal(t, 0, staticSummary["failedCount"])
	assert.Equal(t, 1, staticSummary["callCount"])
	assert.Equal(t, "1.0.0", staticSummary["version"])
	assert.Equal(t, "builtin", staticSummary["source"])
}

func TestBuildExecutionData_WithFailedAttempts(t *testing.T) {
	t.Parallel()

	resolverCtx := resolver.NewContext()
	resolverCtx.SetResult("fallback", &resolver.ExecutionResult{
		Value:         "final-value",
		Status:        resolver.ExecutionStatusSuccess,
		Phase:         1,
		TotalDuration: 100 * time.Millisecond,
		FailedAttempts: []resolver.ProviderAttempt{
			{
				Provider:   "http",
				Phase:      "resolve",
				Error:      "connection refused",
				Duration:   50 * time.Millisecond,
				OnError:    "continue",
				SourceStep: 0,
			},
		},
	})

	resolvers := []*resolver.Resolver{
		{
			Name: "fallback",
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{{Provider: "static"}},
			},
		},
	}

	data := BuildExecutionData(resolverCtx, resolvers, 100*time.Millisecond)

	resolversMeta := data["resolvers"].(map[string]any)
	fbMeta := resolversMeta["fallback"].(map[string]any)

	attempts, ok := fbMeta["failedAttempts"].([]map[string]any)
	require.True(t, ok)
	assert.Len(t, attempts, 1)
	assert.Equal(t, "http", attempts[0]["provider"])
	assert.Equal(t, "connection refused", attempts[0]["error"])
}

func TestBuildExecutionData_CELDependencies(t *testing.T) {
	t.Parallel()

	resolverCtx := resolver.NewContext()
	resolverCtx.SetResult("env", &resolver.ExecutionResult{
		Status:        resolver.ExecutionStatusSuccess,
		Phase:         1,
		TotalDuration: 5 * time.Millisecond,
	})
	resolverCtx.SetResult("region", &resolver.ExecutionResult{
		Status:        resolver.ExecutionStatusSuccess,
		Phase:         1,
		TotalDuration: 5 * time.Millisecond,
	})

	celExpr := celexp.Expression("'api.' + _.env + '.' + _.region + '.example.com'")
	resolverCtx.SetResult("hostname", &resolver.ExecutionResult{
		Status:          resolver.ExecutionStatusSuccess,
		Phase:           2,
		TotalDuration:   10 * time.Millisecond,
		DependencyCount: 2,
	})

	resolvers := []*resolver.Resolver{
		{
			Name: "env",
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{{Provider: "static"}},
			},
		},
		{
			Name: "region",
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{{Provider: "static"}},
			},
		},
		{
			Name: "hostname",
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{
					{
						Provider: "cel",
						Inputs: map[string]*resolver.ValueRef{
							"expression": {Expr: &celExpr},
						},
					},
				},
			},
		},
	}

	data := BuildExecutionData(resolverCtx, resolvers, 20*time.Millisecond)

	resolversMeta := data["resolvers"].(map[string]any)
	hostnameMeta := resolversMeta["hostname"].(map[string]any)

	deps, ok := hostnameMeta["dependencies"].([]string)
	require.True(t, ok)
	assert.Len(t, deps, 2)
	assert.Contains(t, deps, "env")
	assert.Contains(t, deps, "region")
}

func TestBuildProviderSummary(t *testing.T) {
	t.Parallel()

	resolverCtx := resolver.NewContext()
	resolverCtx.SetResult("a", &resolver.ExecutionResult{
		Status:            resolver.ExecutionStatusSuccess,
		TotalDuration:     100 * time.Millisecond,
		ProviderCallCount: 1,
	})
	resolverCtx.SetResult("b", &resolver.ExecutionResult{
		Status:            resolver.ExecutionStatusSuccess,
		TotalDuration:     200 * time.Millisecond,
		ProviderCallCount: 2,
	})

	resolvers := []*resolver.Resolver{
		{Name: "a", Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "static"}}}},
		{Name: "b", Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "static"}}}},
	}

	summary := BuildProviderSummary(resolverCtx, resolvers)

	staticSummary, ok := summary["static"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, 2, staticSummary["resolverCount"])
	assert.Equal(t, 3, staticSummary["callCount"])
	assert.Equal(t, 2, staticSummary["successCount"])
	assert.Equal(t, 0, staticSummary["failedCount"])
}

func TestBuildExecutionData_ProviderProvenance(t *testing.T) {
	t.Parallel()

	resolverCtx := resolver.NewContext()
	resolverCtx.SetResult("builtinRes", &resolver.ExecutionResult{
		Value:           "ok",
		Status:          resolver.ExecutionStatusSuccess,
		Phase:           1,
		TotalDuration:   5 * time.Millisecond,
		Provider:        "static",
		ProviderVersion: "1.0.0",
		ProviderSource:  "builtin",
	})
	resolverCtx.SetResult("pluginRes", &resolver.ExecutionResult{
		Value:           "fetched",
		Status:          resolver.ExecutionStatusSuccess,
		Phase:           1,
		TotalDuration:   15 * time.Millisecond,
		Provider:        "custom-fetch",
		ProviderVersion: "2.3.1",
		ProviderSource:  "team-catalog",
	})

	resolvers := []*resolver.Resolver{
		{
			Name:    "builtinRes",
			Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "http"}}},
		},
		{
			Name:    "pluginRes",
			Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{}}},
		},
	}

	data := BuildExecutionData(resolverCtx, resolvers, 20*time.Millisecond)
	resolversMeta, ok := data["resolvers"].(map[string]any)
	require.True(t, ok)

	builtinMeta := resolversMeta["builtinRes"].(map[string]any)
	assert.Equal(t, "static", builtinMeta["provider"], "winning executed provider should override static step[0]")
	assert.Equal(t, "1.0.0", builtinMeta["providerVersion"])
	assert.Equal(t, "builtin", builtinMeta["providerSource"])

	pluginMeta := resolversMeta["pluginRes"].(map[string]any)
	assert.Equal(t, "custom-fetch", pluginMeta["provider"])
	assert.Equal(t, "2.3.1", pluginMeta["providerVersion"])
	assert.Equal(t, "team-catalog", pluginMeta["providerSource"])
}

func TestBuildProviderSummary_VersionAndSource(t *testing.T) {
	t.Parallel()

	resolverCtx := resolver.NewContext()
	resolverCtx.SetResult("a", &resolver.ExecutionResult{
		Status:            resolver.ExecutionStatusSuccess,
		TotalDuration:     10 * time.Millisecond,
		ProviderCallCount: 1,
		Provider:          "static",
		ProviderVersion:   "1.0.0",
		ProviderSource:    "builtin",
	})
	resolverCtx.SetResult("b", &resolver.ExecutionResult{
		Status:            resolver.ExecutionStatusSuccess,
		TotalDuration:     25 * time.Millisecond,
		ProviderCallCount: 1,
		Provider:          "ext-plugin",
		ProviderVersion:   "1.4.2",
		ProviderSource:    "local",
	})

	resolvers := []*resolver.Resolver{
		{Name: "a", Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "static"}}}},
		{Name: "b", Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{}}}},
	}

	summary := BuildProviderSummary(resolverCtx, resolvers)

	staticEntry, ok := summary["static"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "1.0.0", staticEntry["version"])
	assert.Equal(t, "builtin", staticEntry["source"])

	extEntry, ok := summary["ext-plugin"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "1.4.2", extEntry["version"])
	assert.Equal(t, "local", extEntry["source"])

	// Mixed versions/sources on one provider key report VersionMultiple.
	resolverCtx.SetResult("c", &resolver.ExecutionResult{
		Status:            resolver.ExecutionStatusSuccess,
		TotalDuration:     15 * time.Millisecond,
		ProviderCallCount: 1,
		Provider:          "ext-plugin",
		ProviderVersion:   "2.0.0",
		ProviderSource:    "remote-cat",
	})
	mixedResolvers := []*resolver.Resolver{
		{Name: "a", Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "static"}}}},
		{Name: "b", Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{}}}},
		{Name: "c", Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{}}}},
	}
	mixedSummary := BuildProviderSummary(resolverCtx, mixedResolvers)
	mixedExt, ok := mixedSummary["ext-plugin"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "multiple", mixedExt["version"])
	assert.Equal(t, "multiple", mixedExt["source"])
}

func BenchmarkBuildExecutionData(b *testing.B) {
	resolverCtx := resolver.NewContext()
	resolverCtx.SetResult("a", &resolver.ExecutionResult{
		Value:             "val",
		Status:            resolver.ExecutionStatusSuccess,
		Phase:             1,
		TotalDuration:     5 * time.Millisecond,
		ProviderCallCount: 1,
		Provider:          "static",
		ProviderVersion:   "1.0.0",
		ProviderSource:    "builtin",
	})
	resolvers := []*resolver.Resolver{
		{Name: "a", Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "static"}}}},
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_ = BuildExecutionData(resolverCtx, resolvers, 5*time.Millisecond)
	}
}

func BenchmarkBuildProviderSummary(b *testing.B) {
	resolverCtx := resolver.NewContext()
	resolverCtx.SetResult("a", &resolver.ExecutionResult{
		Status:            resolver.ExecutionStatusSuccess,
		TotalDuration:     5 * time.Millisecond,
		ProviderCallCount: 1,
		Provider:          "static",
		ProviderVersion:   "1.0.0",
		ProviderSource:    "builtin",
	})
	resolvers := []*resolver.Resolver{
		{Name: "a", Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "static"}}}},
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_ = BuildProviderSummary(resolverCtx, resolvers)
	}
}

func TestRenderGraph_JSON(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	data := map[string]string{"key": "value"}
	err := RenderGraph(&buf, nil, data, "json")
	require.NoError(t, err)
	assert.Contains(t, buf.String(), "key")
}

func TestRenderGraph_UnsupportedFormat(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	err := RenderGraph(&buf, nil, nil, "invalid")
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "unsupported graph format")
}

func TestCalculateValueSize_String(t *testing.T) {
	size := CalculateValueSize("hello")
	assert.Greater(t, size, int64(0))
}

func TestCalculateValueSize_Map(t *testing.T) {
	m := map[string]any{"key": "value", "num": 42}
	size := CalculateValueSize(m)
	assert.Greater(t, size, int64(0))
}

func TestCalculateValueSize_Nil(t *testing.T) {
	size := CalculateValueSize(nil)
	assert.Equal(t, int64(4), size) // "null" = 4 bytes
}

func TestCalculateValueSize_UnmarshalableType(t *testing.T) {
	// channel can't be JSON-marshaled, should return 0
	ch := make(chan int)
	size := CalculateValueSize(ch)
	assert.Equal(t, int64(0), size)
}
