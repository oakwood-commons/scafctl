// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDescriptorCache_PutAndGet(t *testing.T) {
	dir := t.TempDir()
	cache := NewDescriptorCache(dir, 24*time.Hour)

	ver, _ := semver.NewVersion("2.0.0")
	desc := provider.Descriptor{
		Name:        "test-provider",
		DisplayName: "Test Provider",
		Description: "A test provider for unit tests",
		Version:     ver,
	}

	err := cache.Put("test-provider", desc)
	require.NoError(t, err)

	got := cache.Get("test-provider")
	require.NotNil(t, got)
	assert.Equal(t, "test-provider", got.Name)
	assert.Equal(t, "Test Provider", got.DisplayName)
	assert.Equal(t, "A test provider for unit tests", got.Description)
}

func TestDescriptorCache_GetMissing(t *testing.T) {
	dir := t.TempDir()
	cache := NewDescriptorCache(dir, 24*time.Hour)

	got := cache.Get("nonexistent")
	assert.Nil(t, got)
}

func TestDescriptorCache_TTLExpiry(t *testing.T) {
	dir := t.TempDir()
	// Use a very short TTL
	cache := NewDescriptorCache(dir, 1*time.Millisecond)

	ver, _ := semver.NewVersion("1.0.0")
	desc := provider.Descriptor{Name: "ephemeral", Version: ver}
	err := cache.Put("ephemeral", desc)
	require.NoError(t, err)

	// Wait for TTL to expire
	time.Sleep(5 * time.Millisecond)

	got := cache.Get("ephemeral")
	assert.Nil(t, got, "expected expired entry to return nil")
}

func TestDescriptorCache_ZeroTTL_NeverExpires(t *testing.T) {
	dir := t.TempDir()
	cache := NewDescriptorCache(dir, 0)

	ver, _ := semver.NewVersion("1.0.0")
	desc := provider.Descriptor{Name: "persistent", Version: ver}
	err := cache.Put("persistent", desc)
	require.NoError(t, err)

	got := cache.Get("persistent")
	require.NotNil(t, got)
	assert.Equal(t, "persistent", got.Name)
}

func TestDescriptorCache_Invalidate(t *testing.T) {
	dir := t.TempDir()
	cache := NewDescriptorCache(dir, 24*time.Hour)

	ver, _ := semver.NewVersion("1.0.0")
	desc := provider.Descriptor{Name: "doomed", Version: ver}
	err := cache.Put("doomed", desc)
	require.NoError(t, err)

	cache.Invalidate("doomed")

	got := cache.Get("doomed")
	assert.Nil(t, got, "expected invalidated entry to return nil")
}

func TestDescriptorCache_InvalidateAll(t *testing.T) {
	dir := t.TempDir()
	cache := NewDescriptorCache(dir, 24*time.Hour)

	ver, _ := semver.NewVersion("1.0.0")
	_ = cache.Put("a", provider.Descriptor{Name: "a", Version: ver})
	_ = cache.Put("b", provider.Descriptor{Name: "b", Version: ver})

	cache.InvalidateAll()

	assert.Nil(t, cache.Get("a"))
	assert.Nil(t, cache.Get("b"))
}

func TestDescriptorCache_CorruptFile(t *testing.T) {
	dir := t.TempDir()
	cache := NewDescriptorCache(dir, 24*time.Hour)

	// Write garbage
	err := os.MkdirAll(dir, 0o755)
	require.NoError(t, err)
	err = os.WriteFile(filepath.Join(dir, "corrupt.json"), []byte("not json"), 0o644)
	require.NoError(t, err)

	got := cache.Get("corrupt")
	assert.Nil(t, got, "expected corrupt entry to return nil")
}

func TestDescriptorCache_DefaultDir(t *testing.T) {
	cache := NewDescriptorCache("", 24*time.Hour)
	assert.NotEmpty(t, cache.Dir())
	assert.Contains(t, cache.Dir(), "provider-schemas")
}

func TestDescriptorCache_PathTraversal(t *testing.T) {
	dir := t.TempDir()
	cache := NewDescriptorCache(dir, 24*time.Hour)

	// Names with path separators should be rejected
	tests := []string{
		"../escape",
		"foo/bar",
		"foo\\bar",
		"..",
		"",
	}
	for _, name := range tests {
		err := cache.Put(name, provider.Descriptor{Name: name})
		assert.Error(t, err, "expected error for name %q", name)
		got := cache.Get(name)
		assert.Nil(t, got, "expected nil for name %q", name)
	}
}

func TestDescriptorCache_EmptyNameReturnsNil(t *testing.T) {
	dir := t.TempDir()
	cache := NewDescriptorCache(dir, 24*time.Hour)

	// Manually write a cache entry with empty Name
	entry := `{"cachedAt":"2099-01-01T00:00:00Z","descriptor":{"name":""}}`
	err := os.WriteFile(filepath.Join(dir, "empty-name.json"), []byte(entry), 0o600)
	require.NoError(t, err)

	// Get should reject it because Name is empty
	got := cache.Get("empty-name")
	assert.Nil(t, got, "expected nil for entry with empty descriptor name")
}

func TestDescriptorCache_StaleFingerprintAfterBinaryReplacement(t *testing.T) {
	t.Parallel()

	cache := NewDescriptorCache(t.TempDir(), 24*time.Hour)
	binPath := filepath.Join(t.TempDir(), "my-prov")

	v1 := semver.MustParse("1.0.0")
	v2 := semver.MustParse("2.0.0")
	descV1 := provider.Descriptor{Name: "my-prov", Version: v1}
	descV2 := provider.Descriptor{Name: "my-prov", Version: v2}

	require.NoError(t, os.WriteFile(binPath, []byte("v1-bin"), 0o600))
	fp1, ok := StatBinaryFingerprint(binPath)
	require.True(t, ok)

	require.NoError(t, cache.PutForFingerprint("my-prov", fp1, descV1))
	got, hit := cache.GetForBinary("my-prov", binPath)
	require.True(t, hit)
	require.NotNil(t, got)
	assert.Equal(t, "1.0.0", got.Version.String())

	// Replace binary at the same path with a different byte size.
	require.NoError(t, os.WriteFile(binPath, []byte("v2-binary-larger"), 0o600))
	got, hit = cache.GetForBinary("my-prov", binPath)
	assert.False(t, hit, "expected cache miss after in-place binary size change")
	assert.Nil(t, got)

	cache.Invalidate("my-prov")
	require.NoError(t, cache.PutForFingerprint("my-prov", fp1, descV1))
	assert.Nil(t, cache.Get("my-prov"), "PutForFingerprint must not persist stale size fingerprint")
	_, hit = cache.GetForBinary("my-prov", binPath)
	assert.False(t, hit)

	// Bind fresh fingerprint for the 16-byte binary, then replace in-place with
	// an equal-length binary and bumped modification timestamp.
	fp2, ok := StatBinaryFingerprint(binPath)
	require.True(t, ok)
	require.NoError(t, cache.PutForFingerprint("my-prov", fp2, descV2))
	got, hit = cache.GetForBinary("my-prov", binPath)
	require.True(t, hit)
	require.NotNil(t, got)
	assert.Equal(t, "2.0.0", got.Version.String())

	require.NoError(t, os.WriteFile(binPath, []byte("v2-binary-edited"), 0o600))
	bumpedMod := time.Unix(0, fp2.ModNano).Add(2 * time.Second)
	require.NoError(t, os.Chtimes(binPath, bumpedMod, bumpedMod))

	fp3, ok := StatBinaryFingerprint(binPath)
	require.True(t, ok)
	require.Equal(t, fp2.Size, fp3.Size)
	require.NotEqual(t, fp2.ModNano, fp3.ModNano)

	got, hit = cache.GetForBinary("my-prov", binPath)
	assert.False(t, hit, "expected cache miss after same-size modification-time change")
	assert.Nil(t, got)

	cache.Invalidate("my-prov")
	require.NoError(t, cache.PutForFingerprint("my-prov", fp2, descV2))
	assert.Nil(t, cache.Get("my-prov"), "PutForFingerprint must not persist stale mtime fingerprint")
	_, hit = cache.GetForBinary("my-prov", binPath)
	assert.False(t, hit)
}

func TestDescriptorCache_InvalidateByPluginArtifact_AndAliases(t *testing.T) {
	t.Parallel()

	cacheRoot := t.TempDir()
	descCache := NewDescriptorCache(filepath.Join(cacheRoot, "provider-schemas"), 0)

	bundleBin := filepath.Join(cacheRoot, "provider", "bundle-x", "1.0.0", "bundle-x")
	require.NoError(t, os.MkdirAll(filepath.Dir(bundleBin), 0o700))
	require.NoError(t, os.WriteFile(bundleBin, []byte("bundle-x-bin"), 0o600))

	pluginCacheBundleBin := filepath.Join(cacheRoot, "plugins", "bundle-x", "0123456789abcdef", "1.0.0", "linux-amd64", "bundle-x")
	require.NoError(t, os.MkdirAll(filepath.Dir(pluginCacheBundleBin), 0o700))
	require.NoError(t, os.WriteFile(pluginCacheBundleBin, []byte("bundle-x-hashed-bin"), 0o600))

	otherBin := filepath.Join(cacheRoot, "provider", "other-prov", "1.0.0", "other-prov")
	require.NoError(t, os.MkdirAll(filepath.Dir(otherBin), 0o700))
	require.NoError(t, os.WriteFile(otherBin, []byte("other-prov-bin"), 0o600))

	ver := semver.MustParse("1.0.0")
	require.NoError(t, descCache.PutForBinary("sub-prov-a", bundleBin, provider.Descriptor{Name: "sub-prov-a", Version: ver}))
	require.NoError(t, descCache.PutForBinary("sub-prov-b", pluginCacheBundleBin, provider.Descriptor{Name: "sub-prov-b", Version: ver}))
	require.NoError(t, descCache.Put("legacy-unbound", provider.Descriptor{Name: "legacy-unbound", Version: ver}))
	require.NoError(t, descCache.PutForBinary("other-prov", otherBin, provider.Descriptor{Name: "other-prov", Version: ver}))

	InvalidateProviderDescriptorAliases(t.Context(), descCache, "bundle-x")

	assert.Nil(t, descCache.Get("sub-prov-a"), "provider exported by bundle-x under /provider/bundle-x/ must be evicted")
	assert.Nil(t, descCache.Get("sub-prov-b"), "provider exported by bundle-x under /plugins/bundle-x/ must be evicted")
	assert.Nil(t, descCache.Get("legacy-unbound"), "unbound legacy entry lacking BinaryPath must be evicted")
	assert.NotNil(t, descCache.Get("other-prov"), "descriptor bound to other-prov binary must remain cached")
}
