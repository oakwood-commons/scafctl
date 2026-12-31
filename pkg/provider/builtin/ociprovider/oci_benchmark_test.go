// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package ociprovider

import (
	"context"
	"fmt"
	"net/http/httptest"
	"testing"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	"github.com/google/go-containerregistry/pkg/v1/random"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/stretchr/testify/require"
)

func BenchmarkExecuteDigest(b *testing.B) {
	reg := registry.New()
	srv := httptest.NewServer(reg)
	b.Cleanup(srv.Close)

	p := New()
	ref, err := name.ParseReference(fmt.Sprintf("%s/bench/app:v1", srv.Listener.Addr().String()))
	require.NoError(b, err)
	img, err := random.Image(256, 1)
	require.NoError(b, err)
	require.NoError(b, remote.Write(ref, img))

	ctx := context.Background()
	input := map[string]any{
		"operation": OpDigest,
		"ref":       fmt.Sprintf("%s/bench/app:v1", srv.Listener.Addr().String()),
	}

	b.ReportAllocs()
	b.ResetTimer()

	for b.Loop() {
		_, err := p.Execute(ctx, input)
		require.NoError(b, err)
	}
}

func BenchmarkDescribeWhatIf(b *testing.B) {
	p := New()
	ctx := context.Background()
	input := map[string]any{
		"operation": OpCopy,
		"src":       "ghcr.io/myorg/app:v1",
		"dst":       "registry.example.com/myorg/app:v1",
		"platform":  "linux/amd64",
	}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_, _ = p.DescribeWhatIf(ctx, input)
	}
}

func BenchmarkSanitizeBinaryName(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		_ = sanitizeBinaryName("mycli")
	}
}
