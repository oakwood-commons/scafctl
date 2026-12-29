// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package lint

import (
	"context"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/provider/builtin"
)

func BenchmarkLintResolverMutations(b *testing.B) {
	reg, err := builtin.DefaultRegistry(context.Background())
	if err != nil {
		b.Fatal(err)
	}
	const sample = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: bench-mutations
spec:
  resolvers:
    viewer:
      description: GraphQL query
      resolve:
        with:
          - provider: http
            inputs:
              url: https://api.example.com/graphql
              method: POST
              body: '{"query":"{ viewer { login } }"}'
    deleteFile:
      description: write op in resolver
      resolve:
        with:
          - provider: file
            inputs:
              operation: delete
              path: ./tmp.txt
`
	sol, err := LoadComposedFromBytes([]byte(sample), "solution.yaml")
	if err != nil {
		b.Fatal(err)
	}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		res := &Result{File: "solution.yaml", Findings: make([]*Finding, 0)}
		lintResolverMutations(sol, res, reg)
	}
}
