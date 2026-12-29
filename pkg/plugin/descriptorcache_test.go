// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/adrg/xdg"
	"github.com/oakwood-commons/scafctl/pkg/catalog/catalogindex"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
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

func TestDescriptorCacheDirFor_AndNewDescriptorCacheFor(t *testing.T) {
	tmpCache := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", tmpCache)
	xdg.Reload()
	t.Cleanup(xdg.Reload)

	dir := DescriptorCacheDirFor("mycli")
	assert.Equal(t, filepath.Join(tmpCache, "mycli", "provider-schemas"), dir)

	cache := NewDescriptorCacheFor("mycli", 0)
	require.NotNil(t, cache)
	assert.Equal(t, dir, cache.Dir())
}

func TestResolveOfflineDescriptor(t *testing.T) {
	t.Run("builtins and empty names return nil", func(t *testing.T) {
		assert.Nil(t, ResolveOfflineDescriptor(context.Background(), solution.PluginDependency{Name: "file"}, OfflineDescriptorConfig{}))
		assert.Nil(t, ResolveOfflineDescriptor(context.Background(), solution.PluginDependency{Name: ""}, OfflineDescriptorConfig{}))
		assert.Nil(t, ResolveOfflineDescriptor(context.Background(), solution.PluginDependency{Name: "custom", Kind: solution.PluginKindAuthHandler}, OfflineDescriptorConfig{}))
	})

	t.Run("binary-bound hit respects version constraints, fingerprints, and catalog hashes", func(t *testing.T) {
		tmpRoot := t.TempDir()
		t.Setenv("XDG_CACHE_HOME", filepath.Join(tmpRoot, "xdg-cache"))
		t.Setenv("XDG_CONFIG_HOME", filepath.Join(tmpRoot, "xdg-config"))
		xdg.Reload()
		t.Cleanup(xdg.Reload)

		const bin = "mycli"
		cache := NewCache(settings.PluginCacheDirFor(bin))
		descCache := NewDescriptorCacheFor(bin, time.Hour)

		bin12, err := cache.Put("acme-prov", "1.2.0", CurrentPlatform(), []byte("stub-1.2.0"))
		require.NoError(t, err)
		bin20, err := cache.Put("acme-prov", "2.0.0", CurrentPlatform(), []byte("stub-2.0.0-larger"))
		require.NoError(t, err)

		require.NoError(t, descCache.PutForBinary("acme-prov", bin20, provider.Descriptor{
			Name:            "acme-prov",
			APIVersion:      "v1",
			Version:         semver.MustParse("2.0.0"),
			Description:     "Acme provider v2",
			Capabilities:    []provider.Capability{provider.CapabilityFrom, provider.CapabilityAction},
			WriteOperations: []string{"create"},
		}))

		// ^2.0.0 matches cached 2.0.0 binary bound to descriptor.
		got := ResolveOfflineDescriptor(context.Background(), solution.PluginDependency{
			Name:    "acme-prov",
			Kind:    solution.PluginKindProvider,
			Version: "^2.0.0",
		}, OfflineDescriptorConfig{BinaryName: bin})
		require.NotNil(t, got)
		assert.Equal(t, "2.0.0", got.Version.String())
		assert.True(t, got.IsWriteOperation("create"))

		// ^1.0.0 resolves cached 1.2.0 binary, which does not match descriptor bound to 2.0.0.
		missVer := ResolveOfflineDescriptor(context.Background(), solution.PluginDependency{
			Name:    "acme-prov",
			Kind:    solution.PluginKindProvider,
			Version: "^1.0.0",
		}, OfflineDescriptorConfig{BinaryName: bin})
		assert.Nil(t, missVer)
		_ = bin12

		// Enforce signature policy disables descriptor-cache fallback.
		enforceCtx := WithSignaturePolicy(context.Background(), &SignaturePolicy{Mode: SignatureModeEnforce})
		assert.Nil(t, ResolveOfflineDescriptor(enforceCtx, solution.PluginDependency{
			Name:    "acme-prov",
			Kind:    solution.PluginKindProvider,
			Version: "^2.0.0",
		}, OfflineDescriptorConfig{BinaryName: bin}))

		// Corrupt config fails closed.
		cfgDir := filepath.Join(tmpRoot, "xdg-config", bin)
		require.NoError(t, os.MkdirAll(cfgDir, 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte(":\n  :\n    bad: ["), 0o600))
		assert.Nil(t, ResolveOfflineDescriptor(context.Background(), solution.PluginDependency{
			Name:    "acme-prov",
			Kind:    solution.PluginKindProvider,
			Version: "^2.0.0",
		}, OfflineDescriptorConfig{BinaryName: bin}))

		// Mutating binary size invalidates the bound descriptor entry.
		require.NoError(t, os.RemoveAll(cfgDir))
		require.NoError(t, os.WriteFile(bin20, []byte("mutated-size"), 0o600))
		assert.Nil(t, ResolveOfflineDescriptor(context.Background(), solution.PluginDependency{
			Name:    "acme-prov",
			Kind:    solution.PluginKindProvider,
			Version: "^2.0.0",
		}, OfflineDescriptorConfig{BinaryName: bin}))
	})

	t.Run("cross-catalog hash isolation", func(t *testing.T) {
		tmpRoot := t.TempDir()
		t.Setenv("XDG_CACHE_HOME", filepath.Join(tmpRoot, "xdg-cache"))
		t.Setenv("XDG_CONFIG_HOME", filepath.Join(tmpRoot, "xdg-config"))
		xdg.Reload()
		t.Cleanup(xdg.Reload)

		catA := config.CatalogConfig{Name: "cat-a", Type: config.CatalogTypeOCI, URL: "https://cat-a.example.com/plugins"}
		catB := config.CatalogConfig{Name: "cat-b", Type: config.CatalogTypeOCI, URL: "https://cat-b.example.com/plugins"}
		idx := catalogindex.FromConfig(&config.Config{Catalogs: []config.CatalogConfig{catA, catB}})
		hashA, okA := idx.IdentityForAlias("cat-a")
		require.True(t, okA)
		hashB, okB := idx.IdentityForAlias("cat-b")
		require.True(t, okB)

		const bin = "mycli"
		cache := NewCache(settings.PluginCacheDirFor(bin))
		descCache := NewDescriptorCacheFor(bin, time.Hour)

		binA, err := cache.Put("shared-prov", "1.0.0", CurrentPlatform(), []byte("bin-a"), WithRegistryHash(hashA.RegistryHash()))
		require.NoError(t, err)
		_, err = cache.Put("shared-prov", "1.0.0", CurrentPlatform(), []byte("bin-b"), WithRegistryHash(hashB.RegistryHash()))
		require.NoError(t, err)

		require.NoError(t, descCache.PutForBinary("shared-prov", binA, provider.Descriptor{
			Name:    "shared-prov",
			Version: semver.MustParse("1.0.0"),
		}))

		ctx := catalogindex.WithIndex(config.WithConfig(context.Background(), &config.Config{Catalogs: []config.CatalogConfig{catA, catB}}), idx)

		// Requesting from cat-a matches binA.
		hit := ResolveOfflineDescriptor(ctx, solution.PluginDependency{
			Name:    "shared-prov",
			Kind:    solution.PluginKindProvider,
			Version: "1.0.0",
			Catalog: "cat-a",
		}, OfflineDescriptorConfig{BinaryName: bin})
		require.NotNil(t, hit)

		// Requesting from cat-b must NOT reuse descriptor bound to cat-a's binary.
		miss := ResolveOfflineDescriptor(ctx, solution.PluginDependency{
			Name:    "shared-prov",
			Kind:    solution.PluginKindProvider,
			Version: "1.0.0",
			Catalog: "cat-b",
		}, OfflineDescriptorConfig{BinaryName: bin})
		assert.Nil(t, miss)
	})

	t.Run("unbound entries honor version constraints and reject catalog pins", func(t *testing.T) {
		descCache := NewDescriptorCache(t.TempDir(), time.Hour)
		require.NoError(t, descCache.Put("unbound-prov", provider.Descriptor{
			Name:    "unbound-prov",
			Version: semver.MustParse("1.5.0"),
		}))

		// Prevent reading user config from home directory.
		ctx := config.WithConfig(context.Background(), &config.Config{})

		hit := ResolveOfflineDescriptor(ctx, solution.PluginDependency{
			Name:    "unbound-prov",
			Kind:    solution.PluginKindProvider,
			Version: "^1.0.0",
		}, OfflineDescriptorConfig{DescriptorCache: descCache})
		require.NotNil(t, hit)

		missVer := ResolveOfflineDescriptor(ctx, solution.PluginDependency{
			Name:    "unbound-prov",
			Kind:    solution.PluginKindProvider,
			Version: "^2.0.0",
		}, OfflineDescriptorConfig{DescriptorCache: descCache})
		assert.Nil(t, missVer)

		missCat := ResolveOfflineDescriptor(ctx, solution.PluginDependency{
			Name:    "unbound-prov",
			Kind:    solution.PluginKindProvider,
			Catalog: "corp",
		}, OfflineDescriptorConfig{DescriptorCache: descCache})
		assert.Nil(t, missCat)
	})

	t.Run("enforces binary-bound provider policies and name matching", func(t *testing.T) {
		tmpRoot := t.TempDir()
		t.Setenv("XDG_CACHE_HOME", filepath.Join(tmpRoot, "xdg-cache"))
		t.Setenv("XDG_CONFIG_HOME", filepath.Join(tmpRoot, "xdg-config"))
		xdg.Reload()
		t.Cleanup(xdg.Reload)

		const bin = "mycli"
		cache := NewCache(settings.PluginCacheDirFor(bin))
		descCache := NewDescriptorCacheFor(bin, time.Hour)

		catCfg := config.CatalogConfig{Name: "cat-a", Type: config.CatalogTypeOCI, URL: "https://cat-a.example.com/plugins"}
		catIdx := catalogindex.FromConfig(&config.Config{Catalogs: []config.CatalogConfig{catCfg}})
		catHash, okHash := catIdx.IdentityForAlias("cat-a")
		require.True(t, okHash)

		aliasBin, err := cache.Put("alias-target", "1.0.0", CurrentPlatform(), []byte("bin-alias"), WithRegistryHash(catHash.RegistryHash()))
		require.NoError(t, err)
		require.NoError(t, descCache.PutForBinary("alias-target", aliasBin, provider.Descriptor{
			Name:    "alias-target",
			Version: semver.MustParse("1.0.0"),
		}))

		// ArtifactName fallback resolves sourced aliased bundle plugin.
		ctxOpen := catalogindex.WithIndex(config.WithConfig(context.Background(), &config.Config{Catalogs: []config.CatalogConfig{catCfg}}), catIdx)
		hitAlias := ResolveOfflineDescriptor(ctxOpen, solution.PluginDependency{
			Name:    "local-alias",
			Kind:    solution.PluginKindProvider,
			Version: "1.0.0",
			Source: &solution.PluginSource{
				Registry: "cat-a.example.com/plugins",
				Artifact: "alias-target",
			},
		}, OfflineDescriptorConfig{BinaryName: bin})
		require.NotNil(t, hitAlias)
		assert.Equal(t, "alias-target", hitAlias.Name)

		plainBin, err := cache.Put("plain-ext", "1.0.0", CurrentPlatform(), []byte("bin-plain"))
		require.NoError(t, err)
		require.NoError(t, descCache.PutForBinary("plain-ext", plainBin, provider.Descriptor{
			Name:    "plain-ext",
			Version: semver.MustParse("1.0.0"),
		}))

		// Mismatched descriptor.Name inside cached JSON is rejected.
		poisonBin, err := cache.Put("poison-prov", "1.0.0", CurrentPlatform(), []byte("bin-poison"))
		require.NoError(t, err)
		require.NoError(t, descCache.PutForBinary("poison-prov", poisonBin, provider.Descriptor{
			Name:    "other-prov",
			Version: semver.MustParse("1.0.0"),
		}))
		assert.Nil(t, ResolveOfflineDescriptor(ctxOpen, solution.PluginDependency{
			Name:    "poison-prov",
			Kind:    solution.PluginKindProvider,
			Version: "1.0.0",
		}, OfflineDescriptorConfig{BinaryName: bin}))

		// AllowExternal=false blocks non-official cached plugin.
		boolFalse := false
		ctxNoExt := config.WithConfig(context.Background(), &config.Config{
			Providers: config.ProvidersPolicyConfig{AllowExternal: &boolFalse},
		})
		assert.Nil(t, ResolveOfflineDescriptor(ctxNoExt, solution.PluginDependency{
			Name:    "plain-ext",
			Kind:    solution.PluginKindProvider,
			Version: "1.0.0",
		}, OfflineDescriptorConfig{BinaryName: bin}))

		// Denied list blocks cached plugin.
		ctxDenied := config.WithConfig(context.Background(), &config.Config{
			Providers: config.ProvidersPolicyConfig{Denied: []string{"plain-ext"}},
		})
		assert.Nil(t, ResolveOfflineDescriptor(ctxDenied, solution.PluginDependency{
			Name:    "plain-ext",
			Kind:    solution.PluginKindProvider,
			Version: "1.0.0",
		}, OfflineDescriptorConfig{BinaryName: bin}))

		// Allowed list excluding plugin blocks cached plugin.
		ctxAllowedOther := config.WithConfig(context.Background(), &config.Config{
			Providers: config.ProvidersPolicyConfig{Allowed: []string{"other-prov"}},
		})
		assert.Nil(t, ResolveOfflineDescriptor(ctxAllowedOther, solution.PluginDependency{
			Name:    "plain-ext",
			Kind:    solution.PluginKindProvider,
			Version: "1.0.0",
		}, OfflineDescriptorConfig{BinaryName: bin}))

		// Fetcher custom Cache is preserved when cfg.Cache is nil.
		customCacheDir := filepath.Join(t.TempDir(), "custom-plugin-cache")
		customCache := NewCache(customCacheDir)
		customBin, err := customCache.Put("custom-cache-prov", "1.0.0", CurrentPlatform(), []byte("custom-bin"))
		require.NoError(t, err)
		customDescCache := NewDescriptorCache(t.TempDir(), time.Hour)
		require.NoError(t, customDescCache.PutForBinary("custom-cache-prov", customBin, provider.Descriptor{
			Name:    "custom-cache-prov",
			Version: semver.MustParse("1.0.0"),
		}))
		hitCustom := ResolveOfflineDescriptor(ctxOpen, solution.PluginDependency{
			Name:    "custom-cache-prov",
			Kind:    solution.PluginKindProvider,
			Version: "1.0.0",
		}, OfflineDescriptorConfig{
			Fetcher:         &Fetcher{cache: customCache, binaryName: bin},
			DescriptorCache: customDescCache,
		})
		require.NotNil(t, hitCustom)
		assert.Equal(t, "custom-cache-prov", hitCustom.Name)
	})
}

func TestPersistDefaultPluginDescriptor(t *testing.T) {
	tmpRoot := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", filepath.Join(tmpRoot, "xdg-cache"))
	xdg.Reload()
	t.Cleanup(xdg.Reload)

	const bin = "mycli"
	cache := NewCache(settings.PluginCacheDirFor(bin))
	cachedBin, err := cache.Put("warm-prov", "1.0.0", CurrentPlatform(), []byte("plugin-bin"))
	require.NoError(t, err)

	otherBin := filepath.Join(t.TempDir(), "warm-prov")
	require.NoError(t, os.WriteFile(otherBin, []byte("outside-cache"), 0o600))

	desc := &provider.Descriptor{
		Name:         "warm-prov",
		APIVersion:   "v1",
		Version:      semver.MustParse("1.0.0"),
		Capabilities: []provider.Capability{provider.CapabilityFrom},
	}

	// Binary outside the default plugin cache dir is ignored.
	persistDefaultPluginDescriptor(context.Background(), nil, bin, otherBin, "warm-prov", desc)
	assert.Nil(t, NewDescriptorCacheFor(bin, 0).Get("warm-prov"))

	// Fetcher with noCache or SignatureModeEnforce skips persistence.
	persistDefaultPluginDescriptor(context.Background(), &Fetcher{noCache: true, binaryName: bin}, bin, cachedBin, "warm-prov", desc)
	assert.Nil(t, NewDescriptorCacheFor(bin, 0).Get("warm-prov"))

	persistDefaultPluginDescriptor(context.Background(), &Fetcher{
		binaryName: bin,
		sigPolicy:  &SignaturePolicy{Mode: SignatureModeEnforce},
	}, bin, cachedBin, "warm-prov", desc)
	assert.Nil(t, NewDescriptorCacheFor(bin, 0).Get("warm-prov"))

	// Nil context is guarded and binary inside the default plugin cache dir is persisted.
	//nolint:staticcheck // SA1012: intentionally verifying nil context safety
	persistDefaultPluginDescriptor(nil, nil, bin, cachedBin, "warm-prov", desc)
	descCache := NewDescriptorCacheFor(bin, 0)
	got, ok := descCache.GetForBinary("warm-prov", cachedBin)
	require.True(t, ok)
	require.NotNil(t, got)
	assert.Equal(t, "1.0.0", got.Version.String())

	dirInfo, statErr := os.Stat(descCache.Dir())
	require.NoError(t, statErr)
	assert.Equal(t, os.FileMode(0o700), dirInfo.Mode().Perm())

	fileInfo, statErr := os.Stat(filepath.Join(descCache.Dir(), "warm-prov.json"))
	require.NoError(t, statErr)
	assert.Equal(t, os.FileMode(0o600), fileInfo.Mode().Perm())

	_, dotErr := descCache.safePath(".")
	assert.Error(t, dotErr)
}

func TestDescriptorCache_ConcurrentAccess(t *testing.T) {
	dir := t.TempDir()
	cache := NewDescriptorCache(dir, time.Hour)
	binPath := filepath.Join(t.TempDir(), "race-prov")
	require.NoError(t, os.WriteFile(binPath, []byte("binary"), 0o600))

	desc := provider.Descriptor{
		Name:    "race-prov",
		Version: semver.MustParse("1.0.0"),
	}

	var wg sync.WaitGroup
	for g := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 20 {
				if (id+i)%5 == 0 {
					cache.InvalidateByPluginArtifact("race-prov")
					continue
				}
				_ = cache.PutForBinary("race-prov", binPath, desc)
				_, _ = cache.GetForBinary("race-prov", binPath)
			}
		}(g)
	}
	wg.Wait()
}
