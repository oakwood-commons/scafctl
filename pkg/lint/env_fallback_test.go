// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package lint

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/celexp"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLintEnvFallbackSources(t *testing.T) {
	t.Parallel()

	t.Run("warns when env get precedes another source without when guard", func(t *testing.T) {
		t.Parallel()
		reg := execFallbackTestRegistry(t)
		sol := &solution.Solution{
			Metadata: solution.Metadata{Name: "env-fallback"},
			Spec: solution.Spec{
				Resolvers: map[string]*resolver.Resolver{
					"dbURL": {
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{
								{
									Provider: "env",
									Inputs: map[string]*spec.ValueRef{
										"operation": {Literal: "get"},
										"name":      {Literal: "DATABASE_URL"},
									},
								},
								{
									Provider: "static",
									Inputs:   map[string]*spec.ValueRef{"value": {Literal: "postgres://localhost/dev"}},
								},
							},
						},
					},
				},
			},
		}

		findings := filterFindingsByRule(Solution(sol, "test.yaml", reg), ruleUnreachableEnvFallback)
		require.Len(t, findings, 1)
		assert.Equal(t, SeverityWarning, findings[0].Severity)
		assert.Equal(t, "resolvers.dbURL.resolve.with[0]", findings[0].Location)
		assert.Contains(t, findings[0].Suggestion, "inputs.default")
	})

	t.Run("warns when env omits operation before fallback source", func(t *testing.T) {
		t.Parallel()
		reg := execFallbackTestRegistry(t)
		sol := &solution.Solution{
			Metadata: solution.Metadata{Name: "env-default-op"},
			Spec: solution.Spec{
				Resolvers: map[string]*resolver.Resolver{
					"envName": {
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{
								{
									Provider: "env",
									Inputs:   map[string]*spec.ValueRef{"name": {Literal: "APP_ENV"}},
								},
								{
									Provider: "static",
									Inputs:   map[string]*spec.ValueRef{"value": {Literal: "dev"}},
								},
							},
						},
					},
				},
			},
		}

		findings := filterFindingsByRule(Solution(sol, "test.yaml", reg), ruleUnreachableEnvFallback)
		require.Len(t, findings, 1)
	})

	t.Run("warns when call invokes env get before fallback source", func(t *testing.T) {
		t.Parallel()
		reg := execFallbackTestRegistry(t)
		sol := &solution.Solution{
			Metadata: solution.Metadata{Name: "call-env"},
			Spec: solution.Spec{
				Calls: map[string]*spec.Call{
					"readEnv": {
						Provider: "env",
						Inputs: map[string]*spec.ValueRef{
							"operation": {Literal: "get"},
							"name":      {Literal: "PORT"},
						},
					},
				},
				Resolvers: map[string]*resolver.Resolver{
					"port": {
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{
								{Call: "readEnv"},
								{Provider: "static", Inputs: map[string]*spec.ValueRef{"value": {Literal: "8080"}}},
							},
						},
					},
				},
			},
		}

		findings := filterFindingsByRule(Solution(sol, "test.yaml", reg), ruleUnreachableEnvFallback)
		require.Len(t, findings, 1)
		assert.Contains(t, findings[0].Message, "readEnv")
	})

	t.Run("skips sole or final env source, when-guarded step, and non-get/dynamic operation", func(t *testing.T) {
		t.Parallel()
		reg := execFallbackTestRegistry(t)
		whenExpr := celexp.Expression("_.useEnv")
		dynOpExpr := celexp.Expression("_.envOp")

		sol := &solution.Solution{
			Metadata: solution.Metadata{Name: "env-safe"},
			Spec: solution.Spec{
				Resolvers: map[string]*resolver.Resolver{
					"useEnv": {
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{{Provider: "static", Inputs: map[string]*spec.ValueRef{"value": {Literal: true}}}},
						},
					},
					"envOp": {
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{{Provider: "static", Inputs: map[string]*spec.ValueRef{"value": {Literal: "list"}}}},
						},
					},
					"finalEnv": {
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{
								{Provider: "static", Inputs: map[string]*spec.ValueRef{"value": {Literal: ""}}},
								{Provider: "env", Inputs: map[string]*spec.ValueRef{"name": {Literal: "HOME"}}},
							},
						},
					},
					"guardedEnv": {
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{
								{
									Provider: "env",
									When:     &spec.Condition{Expr: &whenExpr},
									Inputs:   map[string]*spec.ValueRef{"name": {Literal: "APP_ENV"}},
								},
								{Provider: "static", Inputs: map[string]*spec.ValueRef{"value": {Literal: "dev"}}},
							},
						},
					},
					"listEnv": {
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{
								{Provider: "env", Inputs: map[string]*spec.ValueRef{"operation": {Literal: "list"}}},
								{Provider: "static", Inputs: map[string]*spec.ValueRef{"value": {Literal: map[string]any{}}}},
							},
						},
					},
					"dynOpEnv": {
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{
								{Provider: "env", Inputs: map[string]*spec.ValueRef{"operation": {Expr: &dynOpExpr}}},
								{Provider: "static", Inputs: map[string]*spec.ValueRef{"value": {Literal: "fallback"}}},
							},
						},
					},
				},
			},
		}

		findings := filterFindingsByRule(Solution(sol, "test.yaml", reg), ruleUnreachableEnvFallback)
		assert.Empty(t, findings)
	})

	t.Run("detects unreachable env fallback in pipeline tutorial example", func(t *testing.T) {
		t.Parallel()
		reg := execFallbackTestRegistry(t)
		raw, err := os.ReadFile(filepath.Join("..", "..", "examples", "solutions", "tutorials", "files", "core", "resolvers", "pipeline.yaml"))
		require.NoError(t, err)

		var sol solution.Solution
		require.NoError(t, sol.FromYAML(raw))

		findings := filterFindingsByRule(Solution(&sol, "pipeline.yaml", reg), ruleUnreachableEnvFallback)
		require.NotEmpty(t, findings)
		assert.Equal(t, "resolvers.database_url.resolve.with[0]", findings[0].Location)
	})

	t.Run("skips resolver with resolve.until condition", func(t *testing.T) {
		t.Parallel()
		reg := execFallbackTestRegistry(t)
		untilExpr := celexp.Expression(`__self != ""`)
		sol := &solution.Solution{
			Metadata: solution.Metadata{Name: "env-until"},
			Spec: solution.Spec{
				Resolvers: map[string]*resolver.Resolver{
					"token": {
						Resolve: &resolver.ResolvePhase{
							Until: &spec.Condition{Expr: &untilExpr},
							With: []resolver.ProviderSource{
								{Provider: "env", Inputs: map[string]*spec.ValueRef{"name": {Literal: "TOKEN"}}},
								{Provider: "static", Inputs: map[string]*spec.ValueRef{"value": {Literal: "dev-token"}}},
							},
						},
					},
				},
			},
		}

		findings := filterFindingsByRule(Solution(sol, "test.yaml", reg), ruleUnreachableEnvFallback)
		assert.Empty(t, findings)
	})
}

func BenchmarkLintEnvFallbackSources(b *testing.B) {
	sol := &solution.Solution{
		Bundle: solution.Bundle{
			Plugins: []solution.PluginDependency{
				{Name: "env", Kind: solution.PluginKindProvider, Version: "latest"},
			},
		},
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"databaseURL": {
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{
							{
								Provider: "env",
								Inputs: map[string]*spec.ValueRef{
									"operation": {Literal: "get"},
									"name":      {Literal: "DATABASE_URL"},
								},
							},
							{
								Provider: "static",
								Inputs:   map[string]*spec.ValueRef{"value": {Literal: "postgres://localhost/dev"}},
							},
						},
					},
				},
			},
		},
	}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		result := &Result{}
		lintEnvFallbackSources(sol, result)
	}
}
