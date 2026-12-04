// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package spec

import (
	"context"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDefaultCLIRequestMap(t *testing.T) {
	m := DefaultCLIRequestMap()
	require.NotNil(t, m)

	assert.Equal(t, false, m["authenticated"])
	assert.Equal(t, "", m["callerType"])
	assert.Equal(t, "", m["method"])
	assert.Equal(t, "", m["path"])
	assert.Equal(t, "", m["requestId"])
	assert.Equal(t, "", m["clientIp"])

	headers, ok := m["headers"].(map[string]string)
	require.True(t, ok, "headers must be a non-nil map[string]string")
	assert.NotNil(t, headers)
	assert.Empty(t, headers)

	claims, ok := m["claims"].(map[string]any)
	require.True(t, ok, "claims must be a non-nil map[string]any")
	assert.NotNil(t, claims)
	assert.Empty(t, claims)

	// Mutating one DefaultCLIRequestMap call must not affect subsequent calls.
	m["authenticated"] = true
	headers["x-test"] = "mutated"
	claims["sub"] = "mutated"

	fresh := DefaultCLIRequestMap()
	assert.Equal(t, false, fresh["authenticated"])
	assert.Empty(t, fresh["headers"])
	assert.Empty(t, fresh["claims"])
}

func TestRequestMetadataContext(t *testing.T) {
	t.Run("nil and empty context handling", func(t *testing.T) {
		got, ok := RequestMetadataFromContext(nil) //nolint:staticcheck // testing nil context guard
		assert.False(t, ok)
		assert.Nil(t, got)

		got, ok = RequestMetadataFromContext(context.Background())
		assert.False(t, ok)
		assert.Nil(t, got)

		fallback := RequestMetadataOrDefault(nil) //nolint:staticcheck // testing nil context guard
		assert.Equal(t, false, fallback["authenticated"])

		fallback = RequestMetadataOrDefault(context.Background())
		assert.Equal(t, false, fallback["authenticated"])
	})

	t.Run("nil map clears metadata and RequestMetadataOrDefault falls back", func(t *testing.T) {
		populated := WithRequestMetadata(context.Background(), map[string]any{"authenticated": true})
		cleared := WithRequestMetadata(populated, nil)
		got, ok := RequestMetadataFromContext(cleared)
		assert.False(t, ok)
		assert.Nil(t, got)

		fallback := RequestMetadataOrDefault(cleared)
		assert.Equal(t, false, fallback["authenticated"])
		assert.NotNil(t, fallback["headers"])
		assert.NotNil(t, fallback["claims"])
	})

	t.Run("deep clones nested maps and slices", func(t *testing.T) {
		groups := []string{"team-a", "team-b"}
		roles := []any{"admin", "reader"}
		headers := map[string]string{"x-tenant": "acme"}
		claims := map[string]any{
			"sub":    "user-123",
			"groups": groups,
			"roles":  roles,
		}
		meta := map[string]any{
			"authenticated": true,
			"callerType":    "user",
			"method":        "POST",
			"path":          "/v1/solutions/run",
			"requestId":     "req-1",
			"clientIp":      "192.0.2.10",
			"headers":       headers,
			"claims":        claims,
		}

		ctx := WithRequestMetadata(context.Background(), meta)

		// Mutate caller inputs after storing in context.
		meta["callerType"] = "tampered"
		headers["x-tenant"] = "tampered"
		groups[0] = "tampered"
		roles[0] = "tampered"
		claims["sub"] = "tampered"

		got, ok := RequestMetadataFromContext(ctx)
		require.True(t, ok)
		assert.Equal(t, "user", got["callerType"])
		assert.Equal(t, "acme", got["headers"].(map[string]string)["x-tenant"])
		gotClaims := got["claims"].(map[string]any)
		assert.Equal(t, "user-123", gotClaims["sub"])
		assert.Equal(t, []string{"team-a", "team-b"}, gotClaims["groups"])
		assert.Equal(t, []any{"admin", "reader"}, gotClaims["roles"])

		// Mutate returned map and verify stored context value stays intact.
		got["callerType"] = "mutated-out"
		got["headers"].(map[string]string)["x-tenant"] = "mutated-out"
		gotClaims["groups"].([]string)[0] = "mutated-out"

		again := RequestMetadataOrDefault(ctx)
		assert.Equal(t, "user", again["callerType"])
		assert.Equal(t, "acme", again["headers"].(map[string]string)["x-tenant"])
		assert.Equal(t, []string{"team-a", "team-b"}, again["claims"].(map[string]any)["groups"])
	})

	t.Run("normalizes map[string]any headers and nil nested maps", func(t *testing.T) {
		ctx := WithRequestMetadata(context.Background(), map[string]any{
			"authenticated": false,
			"headers":       map[string]any{"x-env": "prod", "ignored": 42},
			"claims":        nil,
		})
		got := RequestMetadataOrDefault(ctx)
		assert.Equal(t, map[string]string{"x-env": "prod"}, got["headers"])
		assert.Equal(t, map[string]any{}, got["claims"])
	})

	t.Run("concurrent readers and mutators are race-free", func(t *testing.T) {
		ctx := WithRequestMetadata(context.Background(), map[string]any{
			"authenticated": true,
			"callerType":    "user",
			"headers":       map[string]string{"x-req": "1"},
			"claims": map[string]any{
				"sub":    "u1",
				"groups": []string{"g1"},
			},
		})

		var wg sync.WaitGroup
		for i := 0; i < 16; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				m := RequestMetadataOrDefault(ctx)
				m["callerType"] = "local-edit"
				m["headers"].(map[string]string)["x-req"] = "local-edit"
				m["claims"].(map[string]any)["sub"] = "local-edit"
			}()
		}
		wg.Wait()

		final := RequestMetadataOrDefault(ctx)
		assert.Equal(t, "user", final["callerType"])
	})
}

func BenchmarkWithRequestMetadata(b *testing.B) {
	meta := map[string]any{
		"authenticated": true,
		"callerType":    "user",
		"method":        "POST",
		"path":          "/v1/solutions/run",
		"requestId":     "req-bench",
		"clientIp":      "192.0.2.1",
		"headers":       map[string]string{"x-tenant-id": "acme"},
		"claims": map[string]any{
			"sub":    "sub-1",
			"tid":    "tid-1",
			"groups": []string{"eng", "platform"},
			"roles":  []string{"deployer"},
		},
	}
	ctx := context.Background()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_ = WithRequestMetadata(ctx, meta)
	}
}

func BenchmarkRequestMetadataOrDefault(b *testing.B) {
	ctx := WithRequestMetadata(context.Background(), DefaultCLIRequestMap())
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_ = RequestMetadataOrDefault(ctx)
	}
}
