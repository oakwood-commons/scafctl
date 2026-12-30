// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package inspect

import (
	"context"
	"testing"

	"github.com/Masterminds/semver/v3"
	"github.com/oakwood-commons/scafctl/pkg/action"
	"github.com/oakwood-commons/scafctl/pkg/celexp"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/oakwood-commons/scafctl/pkg/schema"
	"github.com/oakwood-commons/scafctl/pkg/shellquote"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBuildRunCommand_WorkflowSolution(t *testing.T) {
	sol := &solution.Solution{}
	sol.Spec.Workflow = &action.Workflow{
		Actions: map[string]*action.Action{
			"deploy": {},
		},
	}

	info, err := BuildRunCommand(sol, "solutions/deploy.yaml", "scafctl")
	require.NoError(t, err)

	assert.Equal(t, "scafctl run solution", info.Subcommand)
	assert.Contains(t, info.Command, "scafctl run solution -f ./solutions/deploy.yaml")
	assert.True(t, info.HasWorkflow)
	assert.Empty(t, info.Parameters)
}

func TestBuildRunCommand_ResolverOnlySolution(t *testing.T) {
	sol := &solution.Solution{}
	sol.Spec.Resolvers = map[string]*resolver.Resolver{
		"env": {
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{{Provider: "parameter"}},
			},
			Description: "Environment name",
			Example:     "prod",
		},
		"region": {
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{{Provider: "parameter"}},
			},
		},
		"config": {
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{{Provider: "cel"}},
			},
		},
	}

	info, err := BuildRunCommand(sol, "/abs/path/solution.yaml", "scafctl")
	require.NoError(t, err)

	assert.Equal(t, "scafctl run resolver", info.Subcommand)
	assert.True(t, info.HasResolvers)
	assert.False(t, info.HasWorkflow)
	// Only parameter-type resolvers listed
	assert.Len(t, info.Parameters, 2)
	// Command includes positional parameter values (resolver-only uses positional syntax)
	assert.Contains(t, info.Command, "env=prod")
	assert.Contains(t, info.Command, "region=<value>")
	// Should NOT use -r flags for resolver-only solutions
	assert.NotContains(t, info.Command, "-r env=")
	assert.NotContains(t, info.Command, "-r region=")
	// Non-parameter resolver not included
	for _, p := range info.Parameters {
		assert.NotEqual(t, "config", p.Name)
	}
}

func TestBuildRunCommand_EmptySolution(t *testing.T) {
	sol := &solution.Solution{}

	info, err := BuildRunCommand(sol, "empty.yaml", "scafctl")

	assert.Nil(t, info)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "neither resolvers nor a workflow")
}

func TestBuildRunCommand_PathPrefixing(t *testing.T) {
	tests := []struct {
		name        string
		path        string
		expectInCmd string
	}{
		{"relative bare", "solution.yaml", "-f ./solution.yaml"},
		{"relative dotslash", "./solution.yaml", "-f ./solution.yaml"},
		{"relative dotdot", "../solution.yaml", "-f ../solution.yaml"},
		{"absolute", "/home/user/solution.yaml", "-f /home/user/solution.yaml"},
		// URLs are passed positionally (run solution accepts a positional ref),
		// not as -f.
		{"url", "https://example.com/sol.yaml", "run resolver https://example.com/sol.yaml"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sol := &solution.Solution{}
			sol.Spec.Resolvers = map[string]*resolver.Resolver{
				"x": {Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "cel"}}}},
			}

			info, err := BuildRunCommand(sol, tt.path, "scafctl")
			require.NoError(t, err)
			assert.Contains(t, info.Command, tt.expectInCmd)
		})
	}
}

func BenchmarkBuildRunCommand(b *testing.B) {
	sol := &solution.Solution{}
	sol.Spec.Resolvers = map[string]*resolver.Resolver{
		"env":    {Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "parameter"}}}},
		"region": {Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "parameter"}}}},
		"config": {Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "cel"}}}},
	}
	sol.Spec.Workflow = &action.Workflow{
		Actions: map[string]*action.Action{"deploy": {}},
	}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		BuildRunCommand(sol, "solution.yaml", "scafctl") //nolint:errcheck
	}
}

// TestBuildRunCommand_SourceArg verifies the generated source argument is
// correct for each load type (regression for PR #646: no bogus `-f ./` or
// `-f ./<catalog-ref>` commands).
func TestBuildRunCommand_SourceArg(t *testing.T) {
	newSol := func(resolvedPath string) *solution.Solution {
		s := &solution.Solution{}
		s.Spec.Resolvers = map[string]*resolver.Resolver{
			"x": {Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "cel"}}}},
		}
		if resolvedPath != "" {
			s.SetPath(resolvedPath)
		}
		return s
	}

	tests := []struct {
		name         string
		resolvedPath string // sol.GetPath()
		rawPath      string // the original -f/positional input
		wantContains string
		wantMissing  string
	}{
		{
			name:         "local file uses -f",
			resolvedPath: "/abs/solution.yaml",
			rawPath:      "./solution.yaml",
			wantContains: "run resolver -f ./solution.yaml",
		},
		{
			name:         "auto-discovery falls back to resolved path (no -f ./)",
			resolvedPath: "scafctl/solution.yaml",
			rawPath:      "",
			wantContains: "run resolver -f ./scafctl/solution.yaml",
			wantMissing:  "run resolver -f ./ ",
		},
		{
			name:         "catalog ref is positional, not -f",
			resolvedPath: "catalog:my-app@1.0.0",
			rawPath:      "my-app@1.0.0",
			wantContains: "run resolver my-app@1.0.0",
			wantMissing:  "-f",
		},
		{
			name:         "catalog ref with catalog name strips prefix",
			resolvedPath: "catalog:official:my-app",
			rawPath:      "",
			wantContains: "run resolver my-app",
			wantMissing:  "-f",
		},
		{
			name:         "remote ref is positional",
			resolvedPath: "remote:ghcr.io/org/app@1.0.0",
			rawPath:      "ghcr.io/org/app@1.0.0",
			wantContains: "run resolver ghcr.io/org/app@1.0.0",
			wantMissing:  "-f",
		},
		{
			name:         "stdin uses -f - without ./ prefix",
			resolvedPath: "-",
			rawPath:      "-",
			wantContains: "run resolver -f -",
			wantMissing:  "-f ./-",
		},
		{
			name:         "local path with spaces is shell-quoted",
			resolvedPath: "/abs/task files/solution.yaml",
			rawPath:      "task files/solution.yaml",
			wantContains: `run resolver -f "./task files/solution.yaml"`,
		},
		{
			name:         "local path with trailing whitespace preserves filename",
			resolvedPath: "/tmp/solution.yaml ",
			rawPath:      "/tmp/solution.yaml ",
			wantContains: `run resolver -f "/tmp/solution.yaml "`,
		},
		{
			name:         "URL with shell metacharacters is shell-quoted",
			resolvedPath: "https://example.com/sol.yaml?a=1&b=2",
			rawPath:      "https://example.com/sol.yaml?a=1&b=2",
			wantContains: `run resolver "https://example.com/sol.yaml?a=1&b=2"`,
			wantMissing:  "-f",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			info, err := BuildRunCommand(newSol(tt.resolvedPath), tt.rawPath, "scafctl")
			require.NoError(t, err)
			assert.Contains(t, info.BaseCommand, tt.wantContains)
			if tt.wantMissing != "" {
				assert.NotContains(t, info.BaseCommand, tt.wantMissing)
			}
		})
	}
}

func TestBuildRunCommand_FallbackDefaultsAndRequiredParams(t *testing.T) {
	t.Parallel()

	condExpr := celexp.Expression("_.useCustom == true")
	dynDefaultExpr := celexp.Expression("'dynamic-val'")
	falseExpr := celexp.Expression("false")
	trueExpr := celexp.Expression("true")

	sol := &solution.Solution{}
	sol.Metadata.Name = "my-service"
	sol.Spec.Resolvers = map[string]*resolver.Resolver{
		"requiredParam": {
			Description: "Must be supplied",
			Example:     "acme",
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{
					{
						Provider: "parameter",
						Inputs: map[string]*resolver.ValueRef{
							"key": {Literal: "project"},
						},
					},
				},
			},
		},
		"inputDefaultLiteral": {
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{
					{
						Provider: "parameter",
						Inputs: map[string]*resolver.ValueRef{
							"key":     {Literal: "env"},
							"default": {Literal: "dev"},
						},
					},
				},
			},
		},
		"inputDefaultDynamic": {
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{
					{
						Provider: "parameter",
						Inputs: map[string]*resolver.ValueRef{
							"key":     {Literal: "tag"},
							"default": {Expr: &dynDefaultExpr},
						},
					},
					{
						Provider: "static",
						Inputs: map[string]*resolver.ValueRef{
							"value": {Literal: "unreachable-static"},
						},
					},
				},
			},
		},
		"dynamicStaticStopsBeforeLaterLiteralStatic": {
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{
					{
						Provider: "parameter",
						Inputs: map[string]*resolver.ValueRef{
							"key": {Literal: "endpoint"},
						},
					},
					{
						Provider: "static",
						Inputs: map[string]*resolver.ValueRef{
							"value": {Expr: &dynDefaultExpr},
						},
					},
					{
						Provider: "static",
						Inputs: map[string]*resolver.ValueRef{
							"value": {Literal: "unreachable-endpoint"},
						},
					},
				},
			},
		},
		"continueOnErrorFalseBlocksFallback": {
			Example: "strict-val",
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{
					{
						Provider:        "parameter",
						ContinueOnError: &resolver.Condition{Expr: &falseExpr},
						Inputs: map[string]*resolver.ValueRef{
							"key": {Literal: "strictKey"},
						},
					},
					{
						Provider: "static",
						Inputs: map[string]*resolver.ValueRef{
							"value": {Literal: "unreachable"},
						},
					},
				},
			},
		},
		"onErrorFailBlocksFallback": {
			Example: "fail-val",
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{
					{
						Provider: "parameter",
						OnError:  resolver.ErrorBehaviorFail,
						Inputs: map[string]*resolver.ValueRef{
							"key": {Literal: "failKey"},
						},
					},
					{
						Provider: "static",
						Inputs: map[string]*resolver.ValueRef{
							"value": {Literal: "unreachable"},
						},
					},
				},
			},
		},
		"continueOnErrorTrueOverridesOnErrorFail": {
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{
					{
						Provider:        "parameter",
						OnError:         resolver.ErrorBehaviorFail,
						ContinueOnError: &resolver.Condition{Expr: &trueExpr},
						Inputs: map[string]*resolver.ValueRef{
							"key": {Literal: "overrideKey"},
						},
					},
					{
						Provider: "static",
						Inputs: map[string]*resolver.ValueRef{
							"value": {Literal: "recovered-default"},
						},
					},
				},
			},
		},
		"staticallyDisabledStepWithOnErrorFailStillFallsThrough": {
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{
					{
						Provider: "parameter",
						Inputs: map[string]*resolver.ValueRef{
							"key": {Literal: "disabledMidKey"},
						},
					},
					{
						Provider:        "parameter",
						When:            &resolver.Condition{Expr: &falseExpr},
						OnError:         resolver.ErrorBehaviorFail,
						ContinueOnError: &resolver.Condition{Expr: &falseExpr},
						Inputs: map[string]*resolver.ValueRef{
							"key": {Literal: "neverRuns"},
						},
					},
					{
						Provider: "static",
						Inputs: map[string]*resolver.ValueRef{
							"value": {Literal: "after-disabled"},
						},
					},
				},
			},
		},
		"leadingDisabledParameterSkippedBeforeStatic": {
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{
					{
						Provider: "parameter",
						When:     &resolver.Condition{Expr: &falseExpr},
						Inputs: map[string]*resolver.ValueRef{
							"key": {Literal: "deadLeadingParam"},
						},
					},
					{
						Provider: "static",
						Inputs: map[string]*resolver.ValueRef{
							"value": {Literal: "fixed"},
						},
					},
				},
			},
		},
		"leadingDisabledStepBeforeActiveDefaultedParameter": {
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{
					{
						Provider: "parameter",
						When:     &resolver.Condition{Expr: &falseExpr},
						Inputs: map[string]*resolver.ValueRef{
							"key": {Literal: "deadOldKey"},
						},
					},
					{
						Provider: "parameter",
						Inputs: map[string]*resolver.ValueRef{
							"key":     {Literal: "activeKey"},
							"default": {Literal: "active-default"},
						},
					},
				},
			},
		},
		"staticFallback": {
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{
					{
						Provider: "parameter",
						Inputs: map[string]*resolver.ValueRef{
							"key": {Literal: "region"},
						},
					},
					{
						Provider: "static",
						Inputs: map[string]*resolver.ValueRef{
							"value": {Literal: "us-east-1"},
						},
					},
				},
			},
		},
		"conditionalThenStaticFallback": {
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{
					{
						Provider: "parameter",
						Inputs: map[string]*resolver.ValueRef{
							"key": {Literal: "tier"},
						},
					},
					{
						Provider: "static",
						When:     &resolver.Condition{Expr: &condExpr},
						Inputs: map[string]*resolver.ValueRef{
							"value": {Literal: "premium"},
						},
					},
					{
						Provider: "static",
						Inputs: map[string]*resolver.ValueRef{
							"value": {Literal: "standard"},
						},
					},
				},
			},
		},
		"celFallback": {
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{
					{
						Provider: "parameter",
						Inputs: map[string]*resolver.ValueRef{
							"key": {Literal: "replicas"},
						},
					},
					{
						Provider: "cel",
						Inputs: map[string]*resolver.ValueRef{
							"expression": {Literal: "3"},
						},
					},
					{
						Provider: "static",
						Inputs: map[string]*resolver.ValueRef{
							"value": {Literal: "unreachable-after-cel"},
						},
					},
				},
			},
		},
		"conditionalOnlyNoGuaranteedFallback": {
			Example: "custom-only",
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{
					{
						Provider: "parameter",
						Inputs: map[string]*resolver.ValueRef{
							"key": {Literal: "mode"},
						},
					},
					{
						Provider: "static",
						When:     &resolver.Condition{Expr: &condExpr},
						Inputs: map[string]*resolver.ValueRef{
							"value": {Literal: "conditional"},
						},
					},
				},
			},
		},
		"parameterAliasWithoutDefault": {
			Example: "v1",
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{
					{
						Provider: "parameter",
						Inputs: map[string]*resolver.ValueRef{
							"key": {Literal: "apiVersion"},
						},
					},
					{
						Provider: "parameter",
						Inputs: map[string]*resolver.ValueRef{
							"key": {Literal: "legacyApiVersion"},
						},
					},
				},
			},
		},
		"mapModeKeys": {
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{
					{
						Provider: "parameter",
						Inputs: map[string]*resolver.ValueRef{
							"keys": {Literal: []any{"labelA", "labelB"}},
							"as":   {Literal: "map"},
						},
					},
				},
			},
		},
		"allParamsMap": {
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{
					{
						Provider: "parameter",
						Inputs: map[string]*resolver.ValueRef{
							"all": {Literal: true},
						},
					},
				},
			},
		},
	}
	sol.Spec.Workflow = &action.Workflow{
		Actions: map[string]*action.Action{
			"deploy": {Description: "Default deploy"},
		},
	}

	info, err := BuildRunCommand(sol, "solution.yaml", "scafctl")
	require.NoError(t, err)

	byResolver := make(map[string]ParamInfo, len(info.Parameters))
	for _, p := range info.Parameters {
		byResolver[p.ResolverName] = p
	}

	assert.True(t, byResolver["requiredParam"].Required)
	assert.Nil(t, byResolver["requiredParam"].Default)

	assert.False(t, byResolver["inputDefaultLiteral"].Required)
	assert.Equal(t, "dev", byResolver["inputDefaultLiteral"].Default)

	assert.False(t, byResolver["inputDefaultDynamic"].Required)
	assert.Nil(t, byResolver["inputDefaultDynamic"].Default)

	assert.False(t, byResolver["dynamicStaticStopsBeforeLaterLiteralStatic"].Required)
	assert.Nil(t, byResolver["dynamicStaticStopsBeforeLaterLiteralStatic"].Default)

	assert.True(t, byResolver["continueOnErrorFalseBlocksFallback"].Required)
	assert.Nil(t, byResolver["continueOnErrorFalseBlocksFallback"].Default)

	assert.True(t, byResolver["onErrorFailBlocksFallback"].Required)
	assert.Nil(t, byResolver["onErrorFailBlocksFallback"].Default)

	assert.False(t, byResolver["continueOnErrorTrueOverridesOnErrorFail"].Required)
	assert.Equal(t, "recovered-default", byResolver["continueOnErrorTrueOverridesOnErrorFail"].Default)

	assert.False(t, byResolver["staticallyDisabledStepWithOnErrorFailStillFallsThrough"].Required)
	assert.Equal(t, "after-disabled", byResolver["staticallyDisabledStepWithOnErrorFailStillFallsThrough"].Default)

	_, hasDeadLeading := byResolver["leadingDisabledParameterSkippedBeforeStatic"]
	assert.False(t, hasDeadLeading, "disabled leading parameter before static is not an active parameter")

	assert.Equal(t, "activeKey", byResolver["leadingDisabledStepBeforeActiveDefaultedParameter"].Name)
	assert.False(t, byResolver["leadingDisabledStepBeforeActiveDefaultedParameter"].Required)
	assert.Equal(t, "active-default", byResolver["leadingDisabledStepBeforeActiveDefaultedParameter"].Default)

	assert.False(t, byResolver["staticFallback"].Required)
	assert.Equal(t, "us-east-1", byResolver["staticFallback"].Default)

	assert.False(t, byResolver["conditionalThenStaticFallback"].Required)
	assert.Equal(t, "standard", byResolver["conditionalThenStaticFallback"].Default)

	assert.False(t, byResolver["celFallback"].Required)
	assert.Nil(t, byResolver["celFallback"].Default)

	assert.True(t, byResolver["conditionalOnlyNoGuaranteedFallback"].Required)
	assert.Nil(t, byResolver["conditionalOnlyNoGuaranteedFallback"].Default)

	assert.True(t, byResolver["parameterAliasWithoutDefault"].Required)
	assert.Nil(t, byResolver["parameterAliasWithoutDefault"].Default)

	var mapKeys []string
	for _, p := range info.Parameters {
		if p.ResolverName == "mapModeKeys" {
			assert.False(t, p.Required)
			assert.Empty(t, p.Type)
			mapKeys = append(mapKeys, p.Name)
		}
	}
	assert.Equal(t, []string{"labelA", "labelB"}, mapKeys)
	_, hasAllParams := byResolver["allParamsMap"]
	assert.False(t, hasAllParams, "all: true parameter resolver does not have a named CLI key")

	// Only required parameters are appended to Command and CatalogCommand (sorted by resolver name).
	assert.Equal(t, "scafctl run solution -f ./solution.yaml -r mode=custom-only -r strictKey=strict-val -r failKey=fail-val -r apiVersion=v1 -r project=acme", info.Command)
	assert.Equal(t, "scafctl run solution my-service -r mode=custom-only -r strictKey=strict-val -r failKey=fail-val -r apiVersion=v1 -r project=acme", info.CatalogCommand)

	// Resolver-only solutions also append positional key=value only for required parameters.
	resOnly := &solution.Solution{}
	resOnly.Spec.Resolvers = sol.Spec.Resolvers
	resInfo, err := BuildRunCommand(resOnly, "resolvers.yaml", "scafctl")
	require.NoError(t, err)
	assert.Equal(t, "scafctl run resolver -f ./resolvers.yaml mode=custom-only strictKey=strict-val failKey=fail-val apiVersion=v1 project=acme", resInfo.Command)
	assert.Empty(t, resInfo.CatalogCommand)
}

func TestBuildRunCommand_CatalogAndExplicitActions_Embedder(t *testing.T) {
	t.Parallel()

	t.Run("mixed default and explicit actions with custom binary name", func(t *testing.T) {
		t.Parallel()
		sol := &solution.Solution{}
		sol.Metadata.Name = "starter-kit"
		sol.Spec.Resolvers = map[string]*resolver.Resolver{
			"appName": {
				Resolve: &resolver.ResolvePhase{
					With: []resolver.ProviderSource{{Provider: "parameter"}},
				},
			},
		}
		sol.Spec.Workflow = &action.Workflow{
			Actions: map[string]*action.Action{
				"scaffold": {
					Description: "Generate starter files",
				},
				"verify": {
					Description: "Run verification suite",
					Explicit:    true,
					Alias:       "v",
				},
				"clean": {
					Description: "Remove generated files",
					Explicit:    true,
				},
			},
		}

		info, err := BuildRunCommand(sol, "solution.yaml", "mycli")
		require.NoError(t, err)

		assert.Equal(t, "mycli run solution", info.Subcommand)
		assert.Equal(t, "mycli run solution -f ./solution.yaml -r appName=<value>", info.Command)
		assert.Equal(t, "mycli run solution starter-kit -r appName=<value>", info.CatalogCommand)

		require.Len(t, info.ExplicitActions, 2)
		assert.Equal(t, ExplicitActionInfo{
			Name:        "clean",
			Description: "Remove generated files",
			Command:     "mycli run solution -f ./solution.yaml --action clean -r appName=<value>",
		}, info.ExplicitActions[0])
		assert.Equal(t, ExplicitActionInfo{
			Name:        "verify",
			Alias:       "v",
			Description: "Run verification suite",
			Command:     "mycli run solution -f ./solution.yaml --action verify -r appName=<value>",
		}, info.ExplicitActions[1])
	})

	t.Run("all actions explicit omits catalogCommand and keeps Subcommand unchanged", func(t *testing.T) {
		t.Parallel()
		sol := &solution.Solution{}
		sol.Metadata.Name = "repo-tasks"
		sol.Spec.Workflow = &action.Workflow{
			Actions: map[string]*action.Action{
				"test": {Explicit: true, Description: "Run tests"},
			},
		}

		info, err := BuildRunCommand(sol, "actions.yaml", "")
		require.NoError(t, err)

		assert.Equal(t, "scafctl run solution", info.Subcommand)
		assert.Empty(t, info.CatalogCommand)
		require.Len(t, info.ExplicitActions, 1)
		assert.Equal(t, "scafctl run solution -f ./actions.yaml --action test", info.ExplicitActions[0].Command)
	})

	t.Run("invalid metadata name omits catalogCommand", func(t *testing.T) {
		t.Parallel()
		sol := &solution.Solution{}
		sol.Metadata.Name = "Invalid Name!"
		sol.Spec.Workflow = &action.Workflow{
			Actions: map[string]*action.Action{
				"deploy": {},
			},
		}

		info, err := BuildRunCommand(sol, "solution.yaml", "scafctl")
		require.NoError(t, err)
		assert.Empty(t, info.CatalogCommand)
	})
}

func TestRunCommandInfo_SchemaGenerationDoesNotPanic(t *testing.T) {
	t.Parallel()
	info, err := schema.IntrospectType(RunCommandInfo{})
	require.NoError(t, err)
	require.NotNil(t, info)
}

func BenchmarkBuildRunCommand_WithExplicitAndFallback(b *testing.B) {
	sol := &solution.Solution{}
	sol.Metadata.Name = "bench-solution"
	sol.Spec.Resolvers = map[string]*resolver.Resolver{
		"project": {
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{{Provider: "parameter"}},
			},
		},
		"region": {
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{
					{Provider: "parameter"},
					{Provider: "static", Inputs: map[string]*resolver.ValueRef{"value": {Literal: "us-east-1"}}},
				},
			},
		},
	}
	sol.Spec.Workflow = &action.Workflow{
		Actions: map[string]*action.Action{
			"deploy":   {Description: "Deploy"},
			"teardown": {Description: "Teardown", Explicit: true, Alias: "td"},
		},
	}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_, _ = BuildRunCommand(sol, "solution.yaml", "mycli")
	}
}

func TestMissingParameters(t *testing.T) {
	t.Parallel()

	falseExpr := celexp.Expression("false")
	dynExpr := celexp.Expression("'computed'")
	condExpr := celexp.Expression("_.useFallback == true")

	t.Run("nil and empty inputs return nil", func(t *testing.T) {
		t.Parallel()
		names, descs := MissingParameters(t.Context(), nil, nil)
		assert.Nil(t, names)
		assert.Nil(t, descs)
	})

	t.Run("skips falsy defaults dynamic defaults map mode disabled resolvers and fallbacks", func(t *testing.T) {
		t.Parallel()

		resolvers := []*resolver.Resolver{
			{
				Name: "zeroDefault",
				Resolve: &resolver.ResolvePhase{
					With: []resolver.ProviderSource{{
						Provider: "parameter",
						Inputs: map[string]*resolver.ValueRef{
							"key":     {Literal: "pr"},
							"default": {Literal: 0},
						},
					}},
				},
			},
			{
				Name: "emptyStringDefault",
				Resolve: &resolver.ResolvePhase{
					With: []resolver.ProviderSource{{
						Provider: "parameter",
						Inputs: map[string]*resolver.ValueRef{
							"key":     {Literal: "prefix"},
							"default": {Literal: ""},
						},
					}},
				},
			},
			{
				Name: "falseBoolDefault",
				Resolve: &resolver.ResolvePhase{
					With: []resolver.ProviderSource{{
						Provider: "parameter",
						Inputs: map[string]*resolver.ValueRef{
							"key":     {Literal: "dryRun"},
							"default": {Literal: false},
						},
					}},
				},
			},
			{
				Name: "dynamicDefault",
				Resolve: &resolver.ResolvePhase{
					With: []resolver.ProviderSource{{
						Provider: "parameter",
						Inputs: map[string]*resolver.ValueRef{
							"key":     {Literal: "tag"},
							"default": {Expr: &dynExpr},
						},
					}},
				},
			},
			{
				Name: "disabledResolver",
				When: &resolver.Condition{Expr: &falseExpr},
				Resolve: &resolver.ResolvePhase{
					With: []resolver.ProviderSource{{
						Provider: "parameter",
						Inputs:   map[string]*resolver.ValueRef{"key": {Literal: "neverRuns"}},
					}},
				},
			},
			{
				Name: "disabledResolvePhase",
				Resolve: &resolver.ResolvePhase{
					When: &resolver.Condition{Expr: &falseExpr},
					With: []resolver.ProviderSource{{
						Provider: "parameter",
						Inputs:   map[string]*resolver.ValueRef{"key": {Literal: "phaseDisabled"}},
					}},
				},
			},
			{
				Name: "leadingDisabledStepBeforeStatic",
				Resolve: &resolver.ResolvePhase{
					With: []resolver.ProviderSource{
						{
							Provider: "parameter",
							When:     &resolver.Condition{Expr: &falseExpr},
							Inputs:   map[string]*resolver.ValueRef{"key": {Literal: "deadKey"}},
						},
						{
							Provider: "static",
							Inputs:   map[string]*resolver.ValueRef{"value": {Literal: "fixed"}},
						},
					},
				},
			},
			{
				Name: "mapAll",
				Resolve: &resolver.ResolvePhase{
					With: []resolver.ProviderSource{{
						Provider: "parameter",
						Inputs:   map[string]*resolver.ValueRef{"all": {Literal: true}},
					}},
				},
			},
			{
				Name: "mapKeys",
				Resolve: &resolver.ResolvePhase{
					With: []resolver.ProviderSource{{
						Provider: "parameter",
						Inputs: map[string]*resolver.ValueRef{
							"keys": {Literal: []string{"a", "b"}},
							"as":   {Literal: "map"},
						},
					}},
				},
			},
			{
				Name: "guaranteedFallback",
				Resolve: &resolver.ResolvePhase{
					With: []resolver.ProviderSource{
						{
							Provider: "parameter",
							Inputs:   map[string]*resolver.ValueRef{"key": {Literal: "region"}},
						},
						{
							Provider: "static",
							Inputs:   map[string]*resolver.ValueRef{"value": {Literal: "us-east-1"}},
						},
					},
				},
			},
		}

		names, descs := MissingParameters(t.Context(), resolvers, nil)
		assert.Nil(t, names)
		assert.Nil(t, descs)
	})

	t.Run("resolves CLI keys aliases fallback chains and deduplicates", func(t *testing.T) {
		t.Parallel()

		resolvers := []*resolver.Resolver{
			{
				Name:        "pr_number",
				Description: "Pull request number",
				Resolve: &resolver.ResolvePhase{
					With: []resolver.ProviderSource{{
						Provider: "parameter",
						Inputs:   map[string]*resolver.ValueRef{"key": {Literal: "pr"}},
					}},
				},
			},
			{
				Name:        "target_env",
				Description: "Target deployment environment",
				Resolve: &resolver.ResolvePhase{
					With: []resolver.ProviderSource{{
						Provider: "parameter",
						Inputs:   map[string]*resolver.ValueRef{"keys": {Literal: []any{"environment", "e", "env"}}},
					}},
				},
			},
			{
				Name: "bare_param",
				Resolve: &resolver.ResolvePhase{
					With: []resolver.ProviderSource{{Provider: "parameter"}},
				},
			},
			{
				Name: "chained_alias",
				Resolve: &resolver.ResolvePhase{
					With: []resolver.ProviderSource{
						{
							Provider: "parameter",
							Inputs:   map[string]*resolver.ValueRef{"key": {Literal: "apiVersion"}},
						},
						{
							Provider: "parameter",
							Inputs:   map[string]*resolver.ValueRef{"key": {Literal: "legacyApiVersion"}},
						},
					},
				},
			},
			{
				Name:        "blocked_fallback",
				Description: "Strict mode key",
				Resolve: &resolver.ResolvePhase{
					With: []resolver.ProviderSource{
						{
							Provider: "parameter",
							OnError:  resolver.ErrorBehaviorFail,
							Inputs:   map[string]*resolver.ValueRef{"key": {Literal: "strictKey"}},
						},
						{
							Provider: "static",
							Inputs:   map[string]*resolver.ValueRef{"value": {Literal: "unreachable"}},
						},
					},
				},
			},
			{
				Name: "conditional_fallback_only",
				Resolve: &resolver.ResolvePhase{
					With: []resolver.ProviderSource{
						{
							Provider: "parameter",
							Inputs:   map[string]*resolver.ValueRef{"key": {Literal: "mode"}},
						},
						{
							Provider: "static",
							When:     &resolver.Condition{Expr: &condExpr},
							Inputs:   map[string]*resolver.ValueRef{"value": {Literal: "conditional"}},
						},
					},
				},
			},
			{
				Name:        "z_duplicate_pr",
				Description: "Ignored later description",
				Resolve: &resolver.ResolvePhase{
					With: []resolver.ProviderSource{{
						Provider: "parameter",
						Inputs:   map[string]*resolver.ValueRef{"key": {Literal: "pr"}},
					}},
				},
			},
		}

		// Providing resolver name "pr_number" instead of CLI key "pr" does not satisfy "pr".
		names, descs := MissingParameters(t.Context(), resolvers, map[string]any{
			"pr_number":        99,
			"env":              "prod",
			"legacyApiVersion": "v1",
		})
		assert.Equal(t, []string{"bare_param", "mode", "pr", "strictKey"}, names)
		assert.Equal(t, map[string]string{
			"pr":        "Pull request number",
			"strictKey": "Strict mode key",
		}, descs)

		// Providing "pr" (including falsy 0) and remaining keys satisfies all resolvers.
		names2, descs2 := MissingParameters(t.Context(), resolvers, map[string]any{
			"pr":         0,
			"env":        "prod",
			"bare_param": "ok",
			"apiVersion": "v2",
			"strictKey":  "yes",
			"mode":       "fast",
		})
		assert.Nil(t, names2)
		assert.Nil(t, descs2)
	})

	t.Run("does not fall back to resolver name on dynamic or empty key selectors", func(t *testing.T) {
		t.Parallel()

		unresolvedExpr := celexp.Expression("_.upstreamResolver")
		dynamicAndEmpty := []*resolver.Resolver{
			{
				Name: "unresolvedDynamicKey",
				Resolve: &resolver.ResolvePhase{
					With: []resolver.ProviderSource{{
						Provider: "parameter",
						Inputs:   map[string]*resolver.ValueRef{"key": {Expr: &unresolvedExpr}},
					}},
				},
			},
			{
				Name: "emptyKey",
				Resolve: &resolver.ResolvePhase{
					With: []resolver.ProviderSource{{
						Provider: "parameter",
						Inputs:   map[string]*resolver.ValueRef{"key": {Literal: ""}},
					}},
				},
			},
			{
				Name: "emptyKeysSlice",
				Resolve: &resolver.ResolvePhase{
					With: []resolver.ProviderSource{{
						Provider: "parameter",
						Inputs:   map[string]*resolver.ValueRef{"keys": {Literal: []any{}}},
					}},
				},
			},
		}
		names, descs := MissingParameters(t.Context(), dynamicAndEmpty, nil)
		assert.Nil(t, names)
		assert.Nil(t, descs)

		chainedDynamicFallback := []*resolver.Resolver{
			{
				Name: "chainedDynamic",
				Resolve: &resolver.ResolvePhase{
					With: []resolver.ProviderSource{
						{
							Provider: "parameter",
							Inputs:   map[string]*resolver.ValueRef{"key": {Literal: "primaryKey"}},
						},
						{
							Provider: "parameter",
							Inputs:   map[string]*resolver.ValueRef{"key": {Expr: &dynExpr}},
						},
					},
				},
			},
		}

		// When no parameters are supplied, elicit the primary static key.
		namesNone, _ := MissingParameters(t.Context(), chainedDynamicFallback, nil)
		assert.Equal(t, []string{"primaryKey"}, namesNone)

		// Unrelated parameters must not suppress elicitation of primaryKey.
		namesUnrelated, _ := MissingParameters(t.Context(), chainedDynamicFallback, map[string]any{"unrelated": "value"})
		assert.Equal(t, []string{"primaryKey"}, namesUnrelated)

		// Matching the evaluated dynamic fallback selector suppresses elicitation.
		namesMatched, _ := MissingParameters(t.Context(), chainedDynamicFallback, map[string]any{"computed": "val"})
		assert.Nil(t, namesMatched)
	})

	t.Run("leaves resolver-dependent selectors unresolved and honors CEL cost limit and cancellation", func(t *testing.T) {
		t.Parallel()

		hasSelectorExpr := celexp.Expression("has(_.selector) ? _.selector : 'primary'")
		directSelectorExpr := celexp.Expression("_.selector")
		expensiveExpr := celexp.Expression("[1, 2, 3, 4, 5].map(x, 'dynKey')[0]")

		resolverDependent := []*resolver.Resolver{
			{
				Name: "selector",
				Resolve: &resolver.ResolvePhase{
					With: []resolver.ProviderSource{{
						Provider: "static",
						Inputs:   map[string]*resolver.ValueRef{"value": {Literal: "actual"}},
					}},
				},
			},
			{
				Name: "conditionalKeyFromResolver",
				Resolve: &resolver.ResolvePhase{
					With: []resolver.ProviderSource{{
						Provider: "parameter",
						Inputs:   map[string]*resolver.ValueRef{"key": {Expr: &hasSelectorExpr}},
					}},
				},
			},
		}

		// Empty request must not elicit "primary" when _.selector comes from a defined resolver.
		namesEmpty, _ := MissingParameters(t.Context(), resolverDependent, nil)
		assert.Nil(t, namesEmpty)

		// Colliding parameter name "selector" must not mislead fallback or direct selector inspection.
		collidingResolvers := []*resolver.Resolver{
			{
				Name: "selector",
				Resolve: &resolver.ResolvePhase{
					With: []resolver.ProviderSource{{
						Provider: "static",
						Inputs:   map[string]*resolver.ValueRef{"value": {Literal: "actual"}},
					}},
				},
			},
			{
				Name: "directFromResolver",
				Resolve: &resolver.ResolvePhase{
					With: []resolver.ProviderSource{{
						Provider: "parameter",
						Inputs:   map[string]*resolver.ValueRef{"key": {Expr: &directSelectorExpr}},
					}},
				},
			},
			{
				Name: "fallbackFromResolver",
				Resolve: &resolver.ResolvePhase{
					With: []resolver.ProviderSource{
						{
							Provider: "parameter",
							Inputs:   map[string]*resolver.ValueRef{"key": {Literal: "primaryKey"}},
						},
						{
							Provider: "parameter",
							Inputs:   map[string]*resolver.ValueRef{"key": {Expr: &directSelectorExpr}},
						},
					},
				},
			},
		}
		namesColliding, _ := MissingParameters(t.Context(), collidingResolvers, map[string]any{
			"selector": "wrongKey",
			"wrongKey": "123",
		})
		assert.Equal(t, []string{"primaryKey"}, namesColliding)

		// Context CEL cost limit and cancellation govern dynamic selector evaluation.
		costResolvers := []*resolver.Resolver{
			{
				Name: "expensiveSelector",
				Resolve: &resolver.ResolvePhase{
					With: []resolver.ProviderSource{{
						Provider: "parameter",
						Inputs:   map[string]*resolver.ValueRef{"key": {Expr: &expensiveExpr}},
					}},
				},
			},
		}
		namesDefaultCost, _ := MissingParameters(t.Context(), costResolvers, nil)
		assert.Equal(t, []string{"dynKey"}, namesDefaultCost)

		lowCostCtx := celexp.ContextWithCostLimit(t.Context(), 1)
		namesLowCost, _ := MissingParameters(lowCostCtx, costResolvers, nil)
		assert.Nil(t, namesLowCost)

		canceledCtx, cancel := context.WithCancel(t.Context())
		cancel()
		namesCanceled, _ := MissingParameters(canceledCtx, costResolvers, nil)
		assert.Nil(t, namesCanceled)
	})
}

func BenchmarkMissingParameters(b *testing.B) {
	ctx := b.Context()
	resolvers := []*resolver.Resolver{
		{
			Name:        "pr_number",
			Description: "Pull request number",
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{{
					Provider: "parameter",
					Inputs:   map[string]*resolver.ValueRef{"key": {Literal: "pr"}},
				}},
			},
		},
		{
			Name: "env",
			Resolve: &resolver.ResolvePhase{
				With: []resolver.ProviderSource{{
					Provider: "parameter",
					Inputs: map[string]*resolver.ValueRef{
						"keys":    {Literal: []any{"environment", "env"}},
						"default": {Literal: "dev"},
					},
				}},
			},
		},
	}
	params := map[string]any{"other": "val"}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_, _ = MissingParameters(ctx, resolvers, params)
	}
}

func TestIsLiteralValueRefAndParameterHelpers(t *testing.T) {
	t.Parallel()

	exprVal := celexp.Expression("'dyn'")
	scrtName := "api-key"

	assert.False(t, IsLiteralValueRef(nil))
	assert.False(t, IsLiteralValueRef(&resolver.ValueRef{}))
	assert.False(t, IsLiteralValueRef(&resolver.ValueRef{Expr: &exprVal}))
	assert.False(t, IsLiteralValueRef(&resolver.ValueRef{Secret: &scrtName}))

	assert.True(t, IsLiteralValueRef(&resolver.ValueRef{Literal: "plain"}))
	assert.True(t, IsLiteralValueRef(&resolver.ValueRef{Literal: map[string]any{
		"host": "localhost",
		"port": 5432,
	}}))
	assert.True(t, IsLiteralValueRef(&resolver.ValueRef{Literal: []any{"a", "b"}}))

	// Nested ValueRef wrappers inside maps or arrays are dynamic, not static literals.
	assert.False(t, IsLiteralValueRef(&resolver.ValueRef{Literal: map[string]any{
		"endpoint": map[string]any{"expr": "_.baseUrl"},
	}}))
	assert.False(t, IsLiteralValueRef(&resolver.ValueRef{Literal: []any{
		map[string]any{"scrt": "token"},
	}}))

	assert.True(t, ParameterStepIsMapMode(resolver.ProviderSource{
		Provider: "parameter",
		Inputs:   map[string]*resolver.ValueRef{"all": {Literal: true}},
	}))
	assert.True(t, ParameterStepIsMapMode(resolver.ProviderSource{
		Provider: "parameter",
		Inputs: map[string]*resolver.ValueRef{
			"keys": {Literal: []any{"a", "b"}},
			"as":   {Literal: "map"},
		},
	}))
	assert.False(t, ParameterStepIsMapMode(resolver.ProviderSource{
		Provider: "parameter",
		Inputs:   map[string]*resolver.ValueRef{"key": {Literal: "a"}},
	}))

	trueExpr := celexp.Expression("true")
	falseExpr := celexp.Expression("false")
	assert.True(t, StepAllowsGuaranteedFallthrough(resolver.ProviderSource{Provider: "parameter"}))
	assert.True(t, StepAllowsGuaranteedFallthrough(resolver.ProviderSource{
		Provider:        "parameter",
		ContinueOnError: &resolver.Condition{Expr: &trueExpr},
	}))
	assert.False(t, StepAllowsGuaranteedFallthrough(resolver.ProviderSource{
		Provider:        "parameter",
		ContinueOnError: &resolver.Condition{Expr: &falseExpr},
	}))
	assert.False(t, StepAllowsGuaranteedFallthrough(resolver.ProviderSource{
		Provider: "parameter",
		OnError:  resolver.ErrorBehaviorFail,
	}))
}

func TestBuildRunCommand_InternalExclusionAndIncludeInternal(t *testing.T) {
	t.Parallel()

	internalParam := paramResolver("internalOverride", "default-val")
	internalParam.Internal = true

	sol := &solution.Solution{
		Metadata: solution.Metadata{Name: "my-sol"},
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"env":              paramResolver("env", "dev"),
				"internalOverride": internalOverrideResolver(internalParam),
			},
			Workflow: &action.Workflow{
				Actions: map[string]*action.Action{
					"deploy":       {Name: "deploy"},
					"clean":        {Name: "clean", Explicit: true, Description: "Clean workspace"},
					"prepareStage": {Name: "prepareStage", Explicit: true, Internal: true, Description: "Internal stage"},
				},
			},
		},
	}

	defaultInfo, err := BuildRunCommand(sol, "solution.yaml", "scafctl")
	require.NoError(t, err)
	require.Len(t, defaultInfo.Parameters, 1)
	assert.Equal(t, "env", defaultInfo.Parameters[0].Name)
	require.Len(t, defaultInfo.ExplicitActions, 1)
	assert.Equal(t, "clean", defaultInfo.ExplicitActions[0].Name)

	allInfo, err := BuildRunCommand(sol, "solution.yaml", "scafctl", WithIncludeInternal(true))
	require.NoError(t, err)
	require.Len(t, allInfo.Parameters, 2)
	assert.Equal(t, "env", allInfo.Parameters[0].Name)
	assert.Equal(t, "internalOverride", allInfo.Parameters[1].Name)
	require.Len(t, allInfo.ExplicitActions, 2)
	assert.Equal(t, "clean", allInfo.ExplicitActions[0].Name)
	assert.Equal(t, "prepareStage", allInfo.ExplicitActions[1].Name)
}

func internalOverrideResolver(r *resolver.Resolver) *resolver.Resolver {
	return r
}

func TestBuildUsageCommand(t *testing.T) {
	t.Parallel()

	catSol := &solution.Solution{
		Metadata: solution.Metadata{
			Name:    "my-app",
			Version: semver.MustParse("1.2.0-beta.1"),
		},
	}
	catSol.SetPath("catalog:corp:my-app")

	assert.Equal(
		t,
		`scafctl get solution --usage --all -f "/tmp/my dir/all-internal.yaml"`,
		BuildUsageCommand(&solution.Solution{}, "/tmp/my dir/all-internal.yaml", "", WithIncludeInternal(true)),
	)
	assert.Equal(
		t,
		"mycli get solution --usage --all my-app@1.2.0-beta.1 --catalog corp",
		BuildUsageCommand(
			catSol,
			"my-app",
			"mycli",
			WithCatalog("corp"),
			WithVersionConstraint("^1.0.0"),
			WithPreRelease(true),
			WithResolvedVersion("1.2.0-beta.1"),
			WithIncludeInternal(true),
		),
	)
	assert.Equal(
		t,
		"scafctl get solution --usage my-app@1.0.0 --catalog corp",
		BuildUsageCommand(catSol, "my-app@1.0.0", "scafctl", WithCatalog("corp"), WithVersionConstraint("^1.0.0")),
	)
	assert.Equal(
		t,
		"scafctl get solution --usage oci://ghcr.io/org/solutions/my-app:1.0.0",
		BuildUsageCommand(&solution.Solution{}, "oci://ghcr.io/org/solutions/my-app:1.0.0", "scafctl", WithPreRelease(true)),
	)
	assert.Equal(
		t,
		"scafctl get solution --usage --all my-app@1.2.0-beta.1 --catalog corp",
		BuildUsageCommand(catSol, "my-app@latest", "scafctl", WithCatalog("corp"), WithPreRelease(true), WithIncludeInternal(true)),
	)
	assert.Equal(
		t,
		"scafctl get solution --usage --all oci://ghcr.io/org/solutions/my-app@1.2.0-beta.1",
		BuildUsageCommand(catSol, "oci://ghcr.io/org/solutions/my-app:latest", "scafctl", WithPreRelease(true), WithIncludeInternal(true)),
	)
}

func TestBuildRunCommand_DisplayNameSensitiveAndEffectiveType(t *testing.T) {
	t.Parallel()

	sol := &solution.Solution{
		Metadata: solution.Metadata{Name: "param-meta"},
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"apiKey": {
					DisplayName: "API Key",
					Sensitive:   true,
					Example:     "secret-example",
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{
							{
								Provider: "parameter",
								Inputs: map[string]*resolver.ValueRef{
									"key": {Literal: "apiKey"},
								},
							},
						},
					},
				},
				"count": {
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{
							{
								Provider: "parameter",
								Inputs: map[string]*resolver.ValueRef{
									"key":     {Literal: "count"},
									"type":    {Literal: "int"},
									"default": {Literal: 3},
								},
							},
						},
					},
				},
			},
		},
	}

	info, err := BuildRunCommand(sol, "solution.yaml", "mycli")
	require.NoError(t, err)
	assert.NotContains(t, info.Command, "secret-example")
	assert.Contains(t, info.Command, "apiKey=<value>")

	byName := make(map[string]ParamInfo, len(info.Parameters))
	for _, p := range info.Parameters {
		byName[p.Name] = p
	}
	assert.Equal(t, "API Key", byName["apiKey"].DisplayName)
	assert.True(t, byName["apiKey"].Sensitive)
	assert.Nil(t, byName["apiKey"].Example)
	assert.Equal(t, "int", byName["count"].Type)
}

func TestBuildRunCommand_WithCwd(t *testing.T) {
	t.Parallel()

	sol := &solution.Solution{
		Metadata: solution.Metadata{Name: "cwd-tasks"},
		Spec: solution.Spec{
			Workflow: &action.Workflow{
				Actions: map[string]*action.Action{
					"build": {Provider: "message"},
					"deploy": {
						Provider: "message",
						Explicit: true,
					},
				},
			},
		},
	}

	info, err := BuildRunCommand(sol, "/repo root/actions.yaml", "scafctl", WithCwd("/repo root"))
	require.NoError(t, err)
	assert.Equal(t, `scafctl run solution -f "/repo root/actions.yaml" --cwd "/repo root"`, info.Command)
	require.Len(t, info.ExplicitActions, 1)
	assert.Equal(t, `scafctl run solution -f "/repo root/actions.yaml" --cwd "/repo root" --action deploy`, info.ExplicitActions[0].Command)

	entries := BuildActionList(t.Context(), sol, "/repo root/actions.yaml", "scafctl", WithCwd("/repo root"))
	require.Len(t, entries, 2)
	assert.Equal(t, `scafctl run solution -f "/repo root/actions.yaml" --cwd "/repo root"`, entries[0].Command)
	assert.Equal(t, `scafctl run action deploy -f "/repo root/actions.yaml" --cwd "/repo root"`, entries[1].Command)

	noSourceInfo, err := BuildRunCommand(sol, "", "scafctl", WithCwd("/repo"))
	require.NoError(t, err)
	assert.Equal(t, "scafctl run solution --cwd /repo", noSourceInfo.Command)
	noSourceEntries := BuildActionList(t.Context(), sol, "", "scafctl", WithCwd("/repo"))
	require.Len(t, noSourceEntries, 2)
	assert.Equal(t, "scafctl run solution --cwd /repo", noSourceEntries[0].Command)
	assert.Equal(t, "scafctl run action deploy --cwd /repo", noSourceEntries[1].Command)
}

func TestBuildRunCommand_QuotedExampleParams(t *testing.T) {
	t.Parallel()

	sol := &solution.Solution{
		Metadata: solution.Metadata{Name: "quoted-params"},
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"greeting": {
					Example: "my world is 'cool'",
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{
							{Provider: "parameter"},
						},
					},
				},
				"plain": {
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{
							{Provider: "parameter"},
						},
					},
				},
			},
			Workflow: &action.Workflow{
				Actions: map[string]*action.Action{
					"deploy": {Provider: "message"},
				},
			},
		},
	}

	wantGreeting := shellquote.QuoteKeyValue("greeting", "my world is 'cool'")
	info, err := BuildRunCommand(sol, "solution.yaml", "scafctl")
	require.NoError(t, err)
	assert.Equal(t, "scafctl run solution -f ./solution.yaml -r "+wantGreeting+" -r plain=<value>", info.Command)
	assert.Equal(t, "scafctl run solution quoted-params -r "+wantGreeting+" -r plain=<value>", info.CatalogCommand)

	resOnly := &solution.Solution{Spec: solution.Spec{Resolvers: sol.Spec.Resolvers}}
	resInfo, err := BuildRunCommand(resOnly, "resolvers.yaml", "scafctl")
	require.NoError(t, err)
	assert.Equal(t, "scafctl run resolver -f ./resolvers.yaml "+wantGreeting+" plain=<value>", resInfo.Command)
}
