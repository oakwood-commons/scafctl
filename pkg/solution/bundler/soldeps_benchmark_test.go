// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package bundler

import (
	"fmt"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/action"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/spec"
)

func benchmarkSolDepsSolution(n int) *solution.Solution {
	sol := &solution.Solution{
		Spec: solution.Spec{
			Resolvers: make(map[string]*resolver.Resolver, n),
			Workflow:  &action.Workflow{Actions: make(map[string]*action.Action, n)},
		},
	}
	for i := range n {
		alias := fmt.Sprintf("child-%d", i%10)
		provider := "static"
		if i%2 == 0 {
			provider = SolutionProviderName
		}
		name := fmt.Sprintf("r%d", i)
		sol.Spec.Resolvers[name] = &resolver.Resolver{
			Name: name,
			Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{
				Provider: provider,
				Inputs:   map[string]*spec.ValueRef{SolutionSourceInput: {Literal: alias}},
			}}},
		}
		sol.Spec.Workflow.Actions[fmt.Sprintf("a%d", i)] = &action.Action{
			Provider: provider,
			Inputs:   map[string]*spec.ValueRef{SolutionSourceInput: {Literal: alias}},
		}
	}
	for i := range 10 {
		sol.Bundle.Solutions = append(sol.Bundle.Solutions, solution.SubSolution{Name: fmt.Sprintf("child-%d", i)})
	}
	return sol
}

func BenchmarkCollectSolutionRefs(b *testing.B) {
	sol := benchmarkSolDepsSolution(1000)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_ = CollectSolutionRefs(sol)
	}
}

func BenchmarkMatchSolutionDeps(b *testing.B) {
	sol := benchmarkSolDepsSolution(1000)
	refs := CollectSolutionRefs(sol)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_, _ = MatchSolutionDeps(sol, refs)
	}
}
