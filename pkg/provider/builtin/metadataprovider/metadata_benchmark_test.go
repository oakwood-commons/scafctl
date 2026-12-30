// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package metadataprovider

import (
	"context"
	"testing"
)

func BenchmarkMetadataProvider_Execute(b *testing.B) {
	p := New()
	ctx := context.Background()

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_, _ = p.Execute(ctx, nil)
	}
}

func BenchmarkMetadataProvider_Execute_WithConfig(b *testing.B) {
	p := New(WithHostMetadata(HostMetadata{
		BuildVersion: "1.2.3",
		Commit:       "abc123",
		BuildTime:    "2025-01-01T00:00:00Z",
		Entrypoint:   "cli",
		Command:      "scafctl/run/solution",
		Args:         []string{"scafctl", "run", "solution"},
		Solution: SolutionMeta{
			Name:    "my-solution",
			Version: "1.0.0",
		},
	}))
	ctx := context.Background()

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_, _ = p.Execute(ctx, nil)
	}
}

func BenchmarkMetadataProvider_WhatIf(b *testing.B) {
	whatIf := New().Descriptor().WhatIf
	ctx := context.Background()

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_, _ = whatIf(ctx, nil)
	}
}
