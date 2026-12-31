// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package docsync

import (
	"errors"
	"testing"
)

func BenchmarkSyncContent(b *testing.B) {
	src := []byte("apiVersion: scafctl.io/v1\nkind: Solution\nmetadata:\n  name: bench\n  version: 1.0.0\n")
	doc := "# Tutorial\n\n<!-- tutorial-file: getting-started/bench.yaml -->\n```yaml\nstale: true\n```\n<!-- /tutorial-file -->\n"
	readSource := func(rel string) ([]byte, error) {
		if rel == "getting-started/bench.yaml" {
			return src, nil
		}
		return nil, errors.New("not found")
	}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_, _, err := SyncContent(doc, "bench.md", readSource)
		if err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkRenderReferencePages(b *testing.B) {
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		pages, err := RenderReferencePages()
		if err != nil {
			b.Fatal(err)
		}
		if len(pages) == 0 {
			b.Fatal("expected generated reference pages")
		}
	}
}

func BenchmarkSyncContent_HighlightSelectors(b *testing.B) {
	src := []byte("line1: alpha\nline2: beta\nline3: gamma\nline4: delta\n")
	doc := "# Selector Bench\n\n<!-- tutorial-file: getting-started/bench-sel.yaml hl=\"line2:\" hl=\"range:line3..line4\" -->\n```yaml\nstale: true\n```\n<!-- /tutorial-file -->\n"
	readSource := func(rel string) ([]byte, error) {
		if rel == "getting-started/bench-sel.yaml" {
			return src, nil
		}
		return nil, errors.New("not found")
	}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_, _, err := SyncContent(doc, "bench.md", readSource)
		if err != nil {
			b.Fatal(err)
		}
	}
}
