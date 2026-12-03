// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/oakwood-commons/scafctl/pkg/provider"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// The failure handling adds work to every plugin call: reading the caller's
// budget before the call and checking the result for a failure afterwards. These
// benchmarks keep that cost visible.

func BenchmarkClassifyCallFailure(b *testing.B) {
	cases := map[string]error{
		"no error":          nil,
		"application error": errors.New("boom"),
		"process gone":      status.Error(codes.Unavailable, "error reading from server: EOF"),
		"deadline":          status.Error(codes.DeadlineExceeded, "context deadline exceeded"),
	}
	for name, err := range cases {
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				_ = classifyCallFailure(err)
			}
		})
	}
}

func BenchmarkCallBudget(b *testing.B) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	b.Run("with a deadline", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			_ = callBudget(ctx)
		}
	})
	b.Run("without a deadline", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			_ = callBudget(context.Background())
		}
	})
}

func BenchmarkClient_ExecuteProvider(b *testing.B) {
	b.Run("healthy call, pool hook set", func(b *testing.B) {
		client := NewClientFromPlugin(&MockProviderPlugin{
			execFunc: func(context.Context, string, map[string]any) (*provider.Output, error) {
				return &provider.Output{}, nil
			},
		}, "bench")
		client.setFailureHook(func(error) {})
		ctx := context.Background()
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			_, _ = client.ExecuteProvider(ctx, "p", nil)
		}
	})
	b.Run("failed call reaching the hook", func(b *testing.B) {
		gone := status.Error(codes.Unavailable, "gone")
		client := NewClientFromPlugin(&failingPlugin{MockProviderPlugin: &MockProviderPlugin{}, err: gone}, "bench")
		client.setFailureHook(func(error) {})
		ctx := context.Background()
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			_, _ = client.ExecuteProvider(ctx, "p", nil)
		}
	})
}

func BenchmarkWrapCallFailure(b *testing.B) {
	gone := status.Error(codes.Unavailable, "gone")
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_ = wrapCallFailure("exec", "shell", 30*time.Second, gone)
	}
}
