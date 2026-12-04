// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package solutionprovider

import (
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/action"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/spec"
)

func BenchmarkSolutionProvider_From(b *testing.B) {
	reg := provider.NewRegistry()
	_ = reg.Register(&mockProvider{
		name:   "static",
		output: &provider.Output{Data: "bench-val"},
	})

	child := &solution.Solution{
		Metadata: solution.Metadata{Name: "bench-child"},
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"r1": {
					Name: "r1",
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{{Provider: "static"}},
					},
				},
				"r2": {
					Name:      "r2",
					DependsOn: []string{"r1"},
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{{Provider: "static"}},
					},
				},
			},
		},
	}

	p := New()
	ctx := provider.WithExecutionMode(
		scopedContext(b, reg, &mockLoader{solutions: map[string]*solution.Solution{"bench": child}}, "bench"),
		provider.CapabilityFrom,
	)
	input := &Input{Source: "bench"}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_, err := p.Execute(ctx, input)
		if err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkSolutionProvider_Action(b *testing.B) {
	reg := provider.NewRegistry()
	_ = reg.Register(&mockProvider{
		name:   "static",
		output: &provider.Output{Data: map[string]any{"success": true}},
	})

	child := &solution.Solution{
		Metadata: solution.Metadata{Name: "bench-action-child"},
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"cfg": {
					Name: "cfg",
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{{Provider: "static"}},
					},
				},
			},
			Workflow: &action.Workflow{
				Actions: map[string]*action.Action{
					"step1": {Name: "step1", Provider: "static"},
					"step2": {Name: "step2", Provider: "static", DependsOn: []string{"step1"}},
					"opt":   {Name: "opt", Provider: "static", Explicit: true},
				},
			},
		},
	}

	solProv := New()
	_ = reg.Register(solProv)

	parentWorkflow := &action.Workflow{
		Actions: map[string]*action.Action{
			"run-child": {
				Name:     "run-child",
				Provider: ProviderName,
				Inputs: map[string]*spec.ValueRef{
					"source": {Literal: "bench-wf"},
				},
			},
		},
	}

	ctx := scopedContext(b, reg, &mockLoader{solutions: map[string]*solution.Solution{"bench-wf": child}}, "bench-wf")
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		exec := action.NewExecutor(
			action.WithRegistry(reg),
			action.WithProgressCallback(action.NoOpProgressCallback{}),
		)
		if _, err := exec.Execute(ctx, parentWorkflow); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkSolutionProvider_Action_Targeted(b *testing.B) {
	reg := provider.NewRegistry()
	_ = reg.Register(&mockProvider{
		name:   "static",
		output: &provider.Output{Data: map[string]any{"success": true}},
	})

	usedRef := "usedCfg"
	child := &solution.Solution{
		Metadata: solution.Metadata{Name: "bench-targeted-child"},
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"usedCfg": {
					Name: "usedCfg",
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{{Provider: "static"}},
					},
				},
				"unusedCfg": {
					Name: "unusedCfg",
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{{Provider: "static"}},
					},
				},
			},
			Workflow: &action.Workflow{
				Actions: map[string]*action.Action{
					"prep": {
						Name:     "prep",
						Provider: "static",
						Explicit: true,
					},
					"opt": {
						Name:      "opt",
						Provider:  "static",
						Explicit:  true,
						DependsOn: []string{"prep"},
						Inputs: map[string]*spec.ValueRef{
							"cfg": {Resolver: &usedRef},
						},
					},
					"unselected": {
						Name:     "unselected",
						Provider: "static",
					},
				},
				Finally: map[string]*action.Action{
					"cleanup": {Name: "cleanup", Provider: "static"},
				},
			},
		},
	}

	solProv := New()
	_ = reg.Register(solProv)

	parentWorkflow := &action.Workflow{
		Actions: map[string]*action.Action{
			"run-targeted": {
				Name:     "run-targeted",
				Provider: ProviderName,
				Inputs: map[string]*spec.ValueRef{
					"source":  {Literal: "bench-targeted"},
					"actions": {Literal: []any{"opt"}},
				},
			},
		},
	}

	ctx := scopedContext(b, reg, &mockLoader{solutions: map[string]*solution.Solution{"bench-targeted": child}}, "bench-targeted")
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		exec := action.NewExecutor(
			action.WithRegistry(reg),
			action.WithProgressCallback(action.NoOpProgressCallback{}),
		)
		if _, err := exec.Execute(ctx, parentWorkflow); err != nil {
			b.Fatal(err)
		}
	}
}
