// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Masterminds/semver/v3"
	authpkg "github.com/oakwood-commons/scafctl/pkg/auth"
	authofficial "github.com/oakwood-commons/scafctl/pkg/auth/official"
	"github.com/oakwood-commons/scafctl/pkg/cache/diskcache"
	"github.com/oakwood-commons/scafctl/pkg/cache/versionedcache"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/paths"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/official"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCache_Remove_ProviderAuthAliasesAndMetadataInvalidation(t *testing.T) {
	xdgCache := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", xdgCache)

	const bin = "mycli"
	cacheDir := settings.PluginCacheDirFor(bin)
	cache := NewCache(cacheDir)

	_, err := cache.Put("warehouse-plugin", "1.0.0", CurrentPlatform(), []byte("prov-bin"))
	require.NoError(t, err)
	authBinPath, err := cache.Put("auth-handler-okta-handler", "0.4.0", CurrentPlatform(), []byte("auth-bin"))
	require.NoError(t, err)

	descCache := NewDescriptorCache(filepath.Join(settings.CacheDirFor(bin), paths.ProviderSchemaCacheDirName), 0)
	require.NoError(t, descCache.Put("warehouse", provider.Descriptor{
		Name:         "warehouse",
		APIVersion:   "v1",
		Version:      semver.MustParse("1.0.0"),
		Capabilities: []provider.Capability{provider.CapabilityFrom},
	}))

	infoCache := NewAuthHandlerInfoCacheFor(bin, 0)
	require.NoError(t, infoCache.PutForBinary("okta", authBinPath, AuthHandlerInfo{
		Name:        "okta",
		DisplayName: "Okta",
		Flows:       []authpkg.Flow{authpkg.FlowInteractive},
	}))

	ctx := official.WithRegistry(context.Background(), official.NewRegistryFrom([]official.Provider{
		{Name: "warehouse", CatalogRef: "warehouse-plugin", DefaultVersion: "latest"},
	}))
	ctx = authofficial.WithRegistry(ctx, authofficial.NewRegistryFrom([]authofficial.AuthHandler{
		{Name: "okta", CatalogRef: "okta-handler", DefaultVersion: "latest"},
	}))

	// DryRun reports matched targets without deleting files or invalidating metadata.
	drySummary, err := cache.RemovePlugins(ctx, RemoveOptions{
		Names:      []string{"warehouse", "auth-handler-okta-handler"},
		DryRun:     true,
		BinaryName: bin,
	})
	require.NoError(t, err)
	require.Len(t, drySummary.Targets, 2)
	assert.NotNil(t, descCache.Get("warehouse"))
	assert.NotNil(t, infoCache.Get("okta"))

	// Actual removal deletes directories, invalidates alias metadata, and maps logout handler name.
	summary, err := cache.RemovePlugins(ctx, RemoveOptions{
		Names:      []string{"warehouse", "auth-handler-okta-handler"},
		BinaryName: bin,
	})
	require.NoError(t, err)
	require.Len(t, summary.Targets, 2)
	assert.Equal(t, []string{"okta"}, summary.LogoutHandlers)
	assert.Nil(t, descCache.Get("warehouse"))
	assert.Nil(t, infoCache.Get("okta"))
	_, provStatErr := os.Stat(filepath.Join(cacheDir, "warehouse-plugin"))
	assert.True(t, os.IsNotExist(provStatErr))
	_, authStatErr := os.Stat(filepath.Join(cacheDir, "auth-handler-okta-handler"))
	assert.True(t, os.IsNotExist(authStatErr))
}

func TestCache_Remove_ConfigPinnedAliasAndGuardrails(t *testing.T) {
	t.Parallel()

	cacheDir := t.TempDir()
	cache := NewCache(cacheDir)

	_, err := cache.Put("auth-handler-vault-plugin", "0.2.0", CurrentPlatform(), []byte("vault-bin"))
	require.NoError(t, err)

	cfg := &config.Config{
		Auth: config.GlobalAuthConfig{
			Handlers: map[string]config.HandlerConfig{
				"sso": {Plugin: &config.HandlerPluginConfig{Ref: "vault-plugin"}},
			},
			CustomOAuth2: []config.CustomOAuth2Config{{Name: "corp-oauth"}},
		},
	}
	ctx := config.WithConfig(context.Background(), cfg)

	summary, err := cache.RemovePlugins(ctx, RemoveOptions{
		Names:      []string{"sso"},
		Kind:       string(solution.PluginKindAuthHandler),
		BinaryName: "mycli",
	})
	require.NoError(t, err)
	require.Len(t, summary.Targets, 1)
	assert.Equal(t, []string{"sso"}, summary.LogoutHandlers)

	// Built-in provider guardrail.
	_, err = cache.RemovePlugins(ctx, RemoveOptions{Names: []string{"http"}, BinaryName: "mycli"})
	require.Error(t, err)
	assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))
	assert.Contains(t, err.Error(), "mycli")

	// Built-in auth handler guardrail.
	authReg := authpkg.NewRegistry()
	require.NoError(t, authReg.Register(authpkg.NewMockHandler("builtin-sso")))
	_, err = cache.RemovePlugins(authpkg.WithRegistry(ctx, authReg), RemoveOptions{Names: []string{"builtin-sso"}, BinaryName: "mycli"})
	require.Error(t, err)
	assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))
	assert.Contains(t, err.Error(), "built-in handler")

	// Custom OAuth2 guardrail.
	_, err = cache.RemovePlugins(ctx, RemoveOptions{Names: []string{"corp-oauth"}, BinaryName: "mycli"})
	require.Error(t, err)
	assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))
	assert.Contains(t, err.Error(), "mycli auth oauth2 remove corp-oauth")

	// Symlinked directory is ignored rather than deleted.
	symlinkTarget := t.TempDir()
	require.NoError(t, os.Symlink(symlinkTarget, filepath.Join(cacheDir, "symlink-prov")))
	_, err = cache.RemovePlugins(ctx, RemoveOptions{Names: []string{"symlink-prov"}, BinaryName: "mycli"})
	require.Error(t, err)
	assert.Equal(t, exitcode.FileNotFound, exitcode.GetCode(err))

	// Empty names, invalid kind, and path traversal / @version names fail with InvalidInput.
	_, err = cache.RemovePlugins(ctx, RemoveOptions{})
	require.Error(t, err)
	assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))

	_, err = cache.RemovePlugins(ctx, RemoveOptions{Names: []string{"exec"}, Kind: "invalid"})
	require.Error(t, err)
	assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))

	for _, bad := range []string{"../etc", "a/b", "exec@1.0.0", "auth-handler-"} {
		_, err = cache.RemovePlugins(ctx, RemoveOptions{Names: []string{bad}})
		require.Error(t, err)
		assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))
	}
}

func TestCache_RemovePlugins_ManagedCacheRespectsPinTracking(t *testing.T) {
	t.Parallel()

	cacheDir := t.TempDir()
	cache, err := NewManagedCache(cacheDir, 10*1024*1024)
	require.NoError(t, err)

	platform := CurrentPlatform()
	const regHash = "0123456789abcdef"

	pinnedPath, err := cache.Put("pinned-prov", "1.0.0", platform, []byte("pinned-v1"), WithRegistryHash(regHash))
	require.NoError(t, err)
	unpinnedPath, err := cache.Put("pinned-prov", "2.0.0", platform, []byte("unpinned-v2"), WithRegistryHash(regHash))
	require.NoError(t, err)

	gotPath, release, ok := cache.Pin("pinned-prov", "1.0.0", platform, WithRegistryHash(regHash))
	require.True(t, ok)
	assert.Equal(t, pinnedPath, gotPath)

	summary, err := cache.RemovePlugins(context.Background(), RemoveOptions{Names: []string{"pinned-prov"}})
	require.NoError(t, err)
	require.Len(t, summary.Targets, 1)

	// Unpinned version is removed from disk and index immediately; pinned version remains on disk while held.
	_, statUnpinned := os.Stat(unpinnedPath)
	assert.True(t, os.IsNotExist(statUnpinned), "unpinned binary should be deleted immediately")
	_, _, unpinnedPinOK := cache.Pin("pinned-prov", "2.0.0", platform, WithRegistryHash(regHash))
	assert.False(t, unpinnedPinOK, "unpinned removed version must not return ok=true from Pin")

	_, statPinned := os.Stat(pinnedPath)
	assert.NoError(t, statPinned, "pinned binary must remain on disk while pinned")

	release()
	_, statAfterRelease := os.Stat(pinnedPath)
	assert.True(t, os.IsNotExist(statAfterRelease), "pinned binary should be deleted once released")
	_, _, repinned := cache.Pin("pinned-prov", "1.0.0", platform, WithRegistryHash(regHash))
	assert.False(t, repinned, "released entry must be evicted from managed index")

	// Externally populated binaries not yet indexed in the managed cache are adopted via WarmUp
	// and deleted while preserving active pins on other versions.
	activePinPath, err := cache.Put("ext-prov", "1.0.0", platform, []byte("managed-pinned"), WithRegistryHash(regHash))
	require.NoError(t, err)
	_, releaseActive, pinnedActive := cache.Pin("ext-prov", "1.0.0", platform, WithRegistryHash(regHash))
	require.True(t, pinnedActive)

	unmanagedWriter := NewCache(cacheDir)
	externalPath, err := unmanagedWriter.Put("ext-prov", "2.0.0", platform, []byte("external-unindexed"), WithRegistryHash(regHash))
	require.NoError(t, err)

	extSummary, err := cache.RemovePlugins(context.Background(), RemoveOptions{Names: []string{"ext-prov"}})
	require.NoError(t, err)
	require.Len(t, extSummary.Targets, 1)

	_, statExt := os.Stat(externalPath)
	assert.True(t, os.IsNotExist(statExt), "externally populated unindexed binary must be deleted by RemovePlugins")
	_, _, extPinOK := cache.Pin("ext-prov", "2.0.0", platform, WithRegistryHash(regHash))
	assert.False(t, extPinOK)

	_, statActive := os.Stat(activePinPath)
	assert.NoError(t, statActive, "existing active pin must survive WarmUp and RemovePlugins until released")
	releaseActive()
	_, statActiveAfter := os.Stat(activePinPath)
	assert.True(t, os.IsNotExist(statActiveAfter))
}

func TestCache_RemovePlugins_PropagatesCacheDirReadErrors(t *testing.T) {
	t.Parallel()

	notADir := filepath.Join(t.TempDir(), "regular-file")
	require.NoError(t, os.WriteFile(notADir, []byte("not-a-dir"), 0o600))

	_, err := NewCache(notADir).RemovePlugins(context.Background(), RemoveOptions{Names: []string{"exec"}})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not a directory")
	assert.NotContains(t, err.Error(), "is not installed")
}

func TestCache_RemovePlugins_ManagedCachePropagatesUnlinkPermissionError(t *testing.T) {
	xdgCache := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", xdgCache)

	const (
		bin     = "mycli"
		regHash = "0123456789abcdef"
	)
	cacheDir := settings.PluginCacheDirFor(bin)
	platform := CurrentPlatform()

	var cache *Cache
	var concurrentInstalledPath string

	vc, err := versionedcache.New(cacheDir, 10*1024*1024,
		diskcache.WithRemoveFunc(func(p string) error {
			normalized := filepath.ToSlash(p)
			if strings.Contains(normalized, "/ro-prov/") && strings.Contains(normalized, "/2.0.0/") {
				return &os.PathError{Op: "remove", Path: p, Err: os.ErrPermission}
			}
			if strings.Contains(normalized, "/race-prov/") && strings.Contains(normalized, "/1.0.0/") {
				if errRm := os.Remove(p); errRm != nil {
					return errRm
				}
				// Simulate a new version written after cachedByKey and WarmUp completed.
				var putErr error
				concurrentInstalledPath, putErr = NewCache(cacheDir).Put("race-prov", "3.0.0", platform, []byte("concurrent-v3"), WithRegistryHash(regHash))
				return putErr
			}
			return os.Remove(p)
		}),
	)
	require.NoError(t, err)
	cache = &Cache{dir: cacheDir, managed: vc}

	// 1. Mixed partial removal failure (1.0.0 deleted, 2.0.0 denied) still invalidates warm metadata.
	v1Path, err := cache.Put("ro-prov", "1.0.0", platform, []byte("ro-v1"), WithRegistryHash(regHash))
	require.NoError(t, err)
	v2Path, err := cache.Put("ro-prov", "2.0.0", platform, []byte("ro-v2"), WithRegistryHash(regHash))
	require.NoError(t, err)

	descCache := NewDescriptorCache(filepath.Join(settings.CacheDirFor(bin), paths.ProviderSchemaCacheDirName), 0)
	require.NoError(t, descCache.Put("ro-prov", provider.Descriptor{
		Name:         "ro-prov",
		APIVersion:   "v1",
		Version:      semver.MustParse("1.0.0"),
		Capabilities: []provider.Capability{provider.CapabilityFrom},
	}))

	_, rmErr := cache.RemovePlugins(context.Background(), RemoveOptions{Names: []string{"ro-prov"}, BinaryName: bin})
	require.Error(t, rmErr, "RemovePlugins must return an error when unlinking an unpinned managed binary fails")
	assert.ErrorIs(t, rmErr, os.ErrPermission)

	_, statV1 := os.Stat(v1Path)
	assert.True(t, os.IsNotExist(statV1), "first version was removed before unlink failure on second version")
	_, statV2 := os.Stat(v2Path)
	assert.NoError(t, statV2, "second version remains on disk when unlink is denied")
	assert.Nil(t, descCache.Get("ro-prov"), "warm descriptor metadata must be invalidated even on partial removal failure")

	// 2. Concurrent version written after snapshot is preserved on disk rather than wiped by recursive directory removal.
	raceV1Path, err := cache.Put("race-prov", "1.0.0", platform, []byte("race-v1"), WithRegistryHash(regHash))
	require.NoError(t, err)

	_, err = cache.RemovePlugins(context.Background(), RemoveOptions{Names: []string{"race-prov"}, BinaryName: bin})
	require.NoError(t, err)

	_, statRaceV1 := os.Stat(raceV1Path)
	assert.True(t, os.IsNotExist(statRaceV1))
	require.NotEmpty(t, concurrentInstalledPath)
	_, statConcurrent := os.Stat(concurrentInstalledPath)
	assert.NoError(t, statConcurrent, "concurrently installed binary must remain on disk")

	// 3. Nested unreadable directory during managed target scan returns an error instead of silently skipping binaries.
	nestedBinPath, err := cache.Put("nested-denied", "1.0.0", platform, []byte("nested-v1"), WithRegistryHash(regHash))
	require.NoError(t, err)

	_, nestedErr := cache.RemovePlugins(context.Background(), RemoveOptions{
		Names:      []string{"nested-denied"},
		BinaryName: bin,
		readDir: func(p string) ([]os.DirEntry, error) {
			if strings.Contains(filepath.ToSlash(p), "/nested-denied/"+regHash) {
				return nil, &os.PathError{Op: "readdir", Path: p, Err: os.ErrPermission}
			}
			return os.ReadDir(p)
		},
	})
	require.Error(t, nestedErr)
	assert.ErrorIs(t, nestedErr, os.ErrPermission)
	_, statNested := os.Stat(nestedBinPath)
	assert.NoError(t, statNested, "binary inside unreadable nested directory remains untouched")

	// 4. Warmed Windows (.exe) binaries with and without a registry hash are removed completely.
	unmanaged := NewCache(cacheDir)
	winFlatPath, err := unmanaged.Put("win-flat", "1.0.0", "windows/amd64", []byte("pe-flat"))
	require.NoError(t, err)
	winHashedPath, err := unmanaged.Put("win-hashed", "1.0.0", "windows/amd64", []byte("pe-hashed"), WithRegistryHash(regHash))
	require.NoError(t, err)
	assert.True(t, strings.HasSuffix(winFlatPath, "win-flat.exe"))
	assert.True(t, strings.HasSuffix(winHashedPath, "win-hashed.exe"))

	_, err = cache.RemovePlugins(context.Background(), RemoveOptions{
		Names:      []string{"win-flat", "win-hashed"},
		BinaryName: bin,
	})
	require.NoError(t, err)
	_, statWinFlat := os.Stat(winFlatPath)
	assert.True(t, os.IsNotExist(statWinFlat), "warmed flat Windows .exe binary must be deleted")
	_, statWinHashed := os.Stat(winHashedPath)
	assert.True(t, os.IsNotExist(statWinHashed), "warmed hashed Windows .exe binary must be deleted")

	// 5. Legacy suffixless Windows binaries in flat and hashed layouts are not indexed under missing .exe paths and are removed cleanly.
	legacyFlatPath := unmanaged.legacyBinaryPath("win-legacy-flat", "1.0.0", "windows/amd64", "")
	legacyHashedPath := unmanaged.legacyBinaryPath("win-legacy-hash", "1.0.0", "windows/amd64", regHash)
	require.NoError(t, os.MkdirAll(filepath.Dir(legacyFlatPath), 0o700))
	require.NoError(t, os.WriteFile(legacyFlatPath, []byte("legacy-flat"), 0o600))
	require.NoError(t, os.MkdirAll(filepath.Dir(legacyHashedPath), 0o700))
	require.NoError(t, os.WriteFile(legacyHashedPath, []byte("legacy-hashed"), 0o600))

	require.NoError(t, cache.WarmUp())
	_, _, legacyPinFlat := cache.Pin("win-legacy-flat", "1.0.0", "windows/amd64")
	assert.False(t, legacyPinFlat)
	_, _, legacyPinHash := cache.Pin("win-legacy-hash", "1.0.0", "windows/amd64", WithRegistryHash(regHash))
	assert.False(t, legacyPinHash)

	_, err = cache.RemovePlugins(context.Background(), RemoveOptions{
		Names:      []string{"win-legacy-flat", "win-legacy-hash"},
		BinaryName: bin,
	})
	require.NoError(t, err)
	_, statLegacyFlat := os.Stat(legacyFlatPath)
	assert.True(t, os.IsNotExist(statLegacyFlat))
	_, statLegacyHash := os.Stat(legacyHashedPath)
	assert.True(t, os.IsNotExist(statLegacyHash))
}
