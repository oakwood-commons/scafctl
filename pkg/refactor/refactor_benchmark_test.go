// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package refactor

import (
	"fmt"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/sourcepos"
)

func BenchmarkApplyMulti(b *testing.B) {
	const numFiles = 50
	files := make(map[string][]byte, numFiles)
	edits := make([]TextEdit, 0, numFiles*2)
	for i := range numFiles {
		name := fmt.Sprintf("templates/file_%02d.tf", i)
		files[name] = []byte("env = \"{{ ._.environment }}\"\nalt = \"{{ ._.environment }}\"\n")
		edits = append(edits,
			TextEdit{
				Range: sourcepos.Range{
					Start: sourcepos.Position{File: name, Line: 1, Column: 14},
					End:   sourcepos.Position{File: name, Line: 1, Column: 25},
				},
				NewText: "env",
			},
			TextEdit{
				Range: sourcepos.Range{
					Start: sourcepos.Position{File: name, Line: 2, Column: 14},
					End:   sourcepos.Position{File: name, Line: 2, Column: 25},
				},
				NewText: "env",
			},
		)
	}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		out, err := ApplyMulti(files, edits)
		if err != nil {
			b.Fatal(err)
		}
		if len(out) != numFiles {
			b.Fatalf("unexpected file count: %d", len(out))
		}
	}
}
