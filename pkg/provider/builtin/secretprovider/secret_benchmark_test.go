// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package secretprovider

import (
	"context"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/provider"
)

func BenchmarkSecretProvider_Get(b *testing.B) {
	p := New(WithOps(&MockSecretOps{
		Secrets: map[string]string{
			"api-token": "my-secret-value",
		},
	}))
	inputs := map[string]any{
		FieldOperation: OpGet,
		FieldName:      "api-token",
		FieldRequired:  true,
	}
	ctx := context.Background()

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_, _ = p.Execute(ctx, inputs)
	}
}

func BenchmarkSecretProvider_List(b *testing.B) {
	p := New(WithOps(&MockSecretOps{
		Secrets: map[string]string{
			"secret-a": "value1",
			"secret-b": "value2",
			"secret-c": "value3",
		},
	}))
	inputs := map[string]any{
		FieldOperation: OpList,
	}
	ctx := context.Background()

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_, _ = p.Execute(ctx, inputs)
	}
}

func BenchmarkSecretProvider_DryRun(b *testing.B) {
	p := New()
	ctx := provider.WithDryRun(context.Background(), true)
	inputs := map[string]any{
		FieldOperation: OpGet,
		FieldName:      "api-token",
	}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_, _ = p.Execute(ctx, inputs)
	}
}
