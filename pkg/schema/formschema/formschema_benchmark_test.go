// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package formschema_test

import (
	"context"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/schema/formschema"
)

func BenchmarkFromSolution(b *testing.B) {
	ctx := context.Background()
	sol := sampleFullSolution()

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_, _ = formschema.FromSolution(ctx, sol)
	}
}

func BenchmarkApplyOverrides(b *testing.B) {
	ctx := context.Background()
	sol := sampleFullSolution()
	overrides := map[string]any{
		"ui:order": []any{"serviceName", "environment", "*"},
		"properties": map[string]any{
			"environment": map[string]any{
				"ui:widget": "radio",
				"ui:props":  map[string]any{"inline": true},
			},
		},
	}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		doc, _ := formschema.FromSolution(ctx, sol)
		_ = formschema.ApplyOverrides(doc, overrides)
	}
}
