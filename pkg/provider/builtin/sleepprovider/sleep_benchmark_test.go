// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package sleepprovider

import (
	"context"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/provider"
)

func BenchmarkSleepProvider_Execute(b *testing.B) {
	p := New(WithOps(&MockSleepOps{}))
	ctx := context.Background()
	input := map[string]any{"duration": "1s"}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_, _ = p.Execute(ctx, input)
	}
}

func BenchmarkSleepProvider_DryRun(b *testing.B) {
	p := New()
	ctx := provider.WithDryRun(context.Background(), true)
	input := map[string]any{"duration": "1s"}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_, _ = p.Execute(ctx, input)
	}
}
