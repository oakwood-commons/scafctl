// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package refindex

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/solution"
)

func BenchmarkBuildWithTemplates(b *testing.B) {
	dir := b.TempDir()
	tplDir := filepath.Join(dir, "templates")
	if err := os.MkdirAll(tplDir, 0o750); err != nil {
		b.Fatal(err)
	}

	const numFiles = 50
	for i := range numFiles {
		content := fmt.Sprintf(
			"# template %d\nenv = \"{{ ._.environment }}\"\nregion = \"{{ ._.region }}\"\n",
			i,
		)
		if err := os.WriteFile(filepath.Join(tplDir, fmt.Sprintf("file_%02d.tf", i)), []byte(content), 0o600); err != nil {
			b.Fatal(err)
		}
	}

	solYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: bench-templates
bundle:
  include:
    - "templates/*.tf"
spec:
  resolvers:
    environment:
      resolve:
        with:
          - provider: parameter
            inputs:
              value: prod
    region:
      resolve:
        with:
          - provider: parameter
            inputs:
              value: us-east-1
`
	solPath := filepath.Join(dir, "solution.yaml")
	if err := os.WriteFile(solPath, []byte(solYAML), 0o600); err != nil {
		b.Fatal(err)
	}
	sol := &solution.Solution{}
	sol.SetPath(solPath)
	if err := sol.UnmarshalFromBytes([]byte(solYAML)); err != nil {
		b.Fatal(err)
	}

	opts := BuildOptions{IncludeTemplates: true, SolutionDir: dir}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		idx, _, _, err := BuildWithTemplates(sol, opts)
		if err != nil {
			b.Fatal(err)
		}
		if len(idx.Occurrences(SymbolResolver, "environment")) != numFiles+1 {
			b.Fatalf("unexpected occurrence count: %d", len(idx.Occurrences(SymbolResolver, "environment")))
		}
	}
}
