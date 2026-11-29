// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAuthHandlerInfoCacheDirFor_EmbedderScoping(t *testing.T) {
	xdgCache := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", xdgCache)

	assert.Equal(t,
		filepath.Join(xdgCache, "scafctl", AuthHandlerSchemaCacheDirName),
		AuthHandlerInfoCacheDirFor(""),
	)
	assert.Equal(t,
		filepath.Join(xdgCache, "mycli", AuthHandlerSchemaCacheDirName),
		AuthHandlerInfoCacheDirFor("mycli"),
	)
}

func TestAuthHandlerInfoCache_RoundTripAndInvalidation(t *testing.T) {
	t.Parallel()

	dir := filepath.Join(t.TempDir(), "schemas")
	cache := NewAuthHandlerInfoCache(dir, 0)
	assert.Equal(t, dir, cache.Dir())

	binPath := filepath.Join(t.TempDir(), "auth-handler-custom")
	require.NoError(t, os.WriteFile(binPath, []byte("v1"), 0o600))

	want := AuthHandlerInfo{
		Name:         "custom",
		DisplayName:  "Custom SSO",
		Flows:        []auth.Flow{auth.FlowDeviceCode, auth.FlowInteractive},
		Capabilities: []auth.Capability{auth.CapScopesOnLogin},
	}

	require.NoError(t, cache.PutForBinary("custom", binPath, want))

	got, ok := cache.GetForBinary("custom", binPath)
	require.True(t, ok)
	assert.Equal(t, &want, got)
	assert.Equal(t, &want, cache.Get("custom"))

	// Verify file permissions are restricted (0600 on Unix).
	if runtime.GOOS != "windows" {
		fi, err := os.Stat(filepath.Join(dir, "custom.json"))
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o600), fi.Mode().Perm())
	}

	// Changing binary size invalidates GetForBinary automatically.
	require.NoError(t, os.WriteFile(binPath, []byte("v2-larger-binary"), 0o600))
	_, ok = cache.GetForBinary("custom", binPath)
	assert.False(t, ok, "updated binary must invalidate stale cached metadata")

	// Unbound entry written via Put must NOT satisfy GetForBinary, and PutForBinary
	// must reject a missing binary path.
	require.NoError(t, cache.Put("unbound", want))
	assert.Equal(t, &want, cache.Get("unbound"))
	_, ok = cache.GetForBinary("unbound", binPath)
	assert.False(t, ok, "unbound cache entry must not satisfy GetForBinary")
	assert.Error(t, cache.PutForBinary("unbound", filepath.Join(dir, "missing-bin"), want))

	// Explicit Invalidate and InvalidateAll remove cached entries.
	require.NoError(t, cache.Put("other", AuthHandlerInfo{Name: "other"}))
	assert.NotNil(t, cache.Get("other"))
	cache.Invalidate("other")
	assert.Nil(t, cache.Get("other"))

	cache.InvalidateAll()
	assert.Nil(t, cache.Get("custom"))
}

func TestAuthHandlerInfoCache_TTLAndTraversalRejections(t *testing.T) {
	t.Parallel()

	cache := NewAuthHandlerInfoCache(t.TempDir(), 50*time.Millisecond)
	require.NoError(t, cache.Put("ephemeral", AuthHandlerInfo{Name: "ephemeral"}))
	assert.NotNil(t, cache.Get("ephemeral"))

	time.Sleep(80 * time.Millisecond)
	assert.Nil(t, cache.Get("ephemeral"), "expired cache entry must return nil")

	for _, bad := range []string{"", ".", "..", "../escape", "a/b", `a\b`} {
		assert.Error(t, cache.Put(bad, AuthHandlerInfo{Name: "x"}))
		assert.Nil(t, cache.Get(bad))
	}

	// Nil receiver guards.
	var nilCache *AuthHandlerInfoCache
	assert.Empty(t, nilCache.Dir())
	assert.Nil(t, nilCache.Get("x"))
	assert.Error(t, nilCache.Put("x", AuthHandlerInfo{Name: "x"}))
	nilCache.Invalidate("x")
	nilCache.InvalidateAll()
}

func TestResolveOrProbeAuthHandlerInfo_RealPluginAndCacheHit(t *testing.T) {
	t.Parallel()

	sharedBin := buildTestAuthHandlerPlugin(t)
	cache := NewAuthHandlerInfoCache(t.TempDir(), 0)

	// Cold cache: probes the compiled plugin binary and persists metadata.
	info, err := ResolveOrProbeAuthHandlerInfo(context.Background(), cache, sharedBin, "test-auth")
	require.NoError(t, err)
	require.NotNil(t, info)
	assert.Equal(t, "test-auth", info.Name)
	assert.Equal(t, "Test Auth Handler", info.DisplayName)
	assert.Empty(t, info.Flows)

	// Warm cache: bind cached metadata to a non-executable stub file so any
	// subprocess spawn attempt would fail, proving ResolveOrProbeAuthHandlerInfo
	// serves directly from disk when path, size, and mtime match.
	stubBin := filepath.Join(t.TempDir(), "non-executable-stub")
	require.NoError(t, os.WriteFile(stubBin, []byte("not-a-valid-binary"), 0o600))
	require.NoError(t, cache.PutForBinary("stub-auth", stubBin, *info))

	cachedInfo, err := ResolveOrProbeAuthHandlerInfo(context.Background(), cache, stubBin, "stub-auth")
	require.NoError(t, err, "warm cache must serve metadata from disk without spawning stub")
	assert.Equal(t, "Test Auth Handler", cachedInfo.DisplayName)

	// Missing binary path returns an error.
	_, err = ProbeAuthHandlerInfo(context.Background(), filepath.Join(t.TempDir(), "missing"), "test-auth")
	require.Error(t, err)
}

func TestAuthHandlerInfoCache_PutForFingerprintSkipsWhenBinaryReplaced(t *testing.T) {
	t.Parallel()

	binPath := filepath.Join(t.TempDir(), "auth-handler-sso")
	require.NoError(t, os.WriteFile(binPath, []byte("initial-v1"), 0o600))
	fp, ok := StatBinaryFingerprint(binPath)
	require.True(t, ok)

	// Replace the binary in place before PutForFingerprint persists metadata.
	require.NoError(t, os.WriteFile(binPath, []byte("replacement-v1-larger-payload"), 0o600))

	cache := NewAuthHandlerInfoCache(t.TempDir(), 0)
	require.NoError(t, cache.PutForFingerprint("sso", fp, AuthHandlerInfo{
		Name:        "sso",
		DisplayName: "Stale SSO",
		Flows:       []auth.Flow{auth.FlowPAT},
	}))

	_, hit := cache.GetForBinary("sso", binPath)
	assert.False(t, hit, "PutForFingerprint must skip persistence when the binary changed on disk")
}

func BenchmarkAuthHandlerInfoCache_Get(b *testing.B) {
	cache := NewAuthHandlerInfoCache(b.TempDir(), 0)
	_ = cache.Put("github", AuthHandlerInfo{
		Name:         "github",
		DisplayName:  "GitHub",
		Flows:        []auth.Flow{auth.FlowDeviceCode, auth.FlowInteractive},
		Capabilities: []auth.Capability{auth.CapScopesOnLogin},
	})

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_ = cache.Get("github")
	}
}
