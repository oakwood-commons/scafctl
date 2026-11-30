// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/go-logr/logr"
	"github.com/oakwood-commons/scafctl/pkg/catalog/search"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestInspectCacheRoot_AndResolveCachedVersion(t *testing.T) {
	t.Parallel()

	keys, err := InspectCacheRoot(nil)
	require.NoError(t, err)
	assert.Nil(t, keys)

	missingCache := NewCache(filepath.Join(t.TempDir(), "does-not-exist"))
	keys, err = InspectCacheRoot(missingCache)
	require.NoError(t, err)
	assert.Nil(t, keys)

	filePath := filepath.Join(t.TempDir(), "not-a-dir")
	require.NoError(t, os.WriteFile(filePath, []byte("x"), 0o600))
	_, err = InspectCacheRoot(NewCache(filePath))
	require.Error(t, err)

	emptyDir := t.TempDir()
	keys, err = InspectCacheRoot(NewCache(emptyDir))
	require.NoError(t, err)
	assert.Nil(t, keys)

	parentDir := t.TempDir()
	cacheDir := filepath.Join(parentDir, "plugins")
	cache := NewCache(cacheDir)
	plat := CurrentPlatform()
	_, err = cache.Put("github", "1.2.3", plat, []byte("bin"))
	require.NoError(t, err)
	_, err = cache.Put("auth-handler-entra", "0.4.0", plat, []byte("bin"))
	require.NoError(t, err)
	_, err = NewCache(parentDir).Put("outside", "1.0.0", plat, []byte("bin"))
	require.NoError(t, err)

	keys, err = InspectCacheRoot(cache)
	require.NoError(t, err)
	assert.Contains(t, keys, "github")
	assert.Contains(t, keys, "auth-handler-entra")

	ok, ver := ResolveCachedVersion(cache, "github", "v1.2.3", plat, true)
	assert.True(t, ok)
	assert.Equal(t, "1.2.3", ver)

	ok, ver = ResolveCachedVersion(cache, "github", "9.9.9", plat, false)
	assert.True(t, ok)
	assert.Equal(t, "1.2.3", ver)

	ok, ver = ResolveCachedVersion(cache, "../outside", "1.0.0", plat, false)
	assert.False(t, ok)
	assert.Empty(t, ver)

	enriched := EnrichSearchResults([]search.Result{
		{Name: "github", Kind: "provider", Version: "1.2.3", Catalog: "official"},
		{Name: "entra", Kind: "auth-handler", Version: "0.4.0", Catalog: "official"},
		{Name: "../outside", Kind: "provider", Version: "1.0.0", Catalog: "team"},
	}, cache, keys, plat, true)
	require.Len(t, enriched, 3)
	assert.True(t, enriched[0].Installed)
	assert.Equal(t, "1.2.3", enriched[0].InstalledVersion)
	assert.True(t, enriched[1].Installed)
	assert.Equal(t, "0.4.0", enriched[1].InstalledVersion)
	assert.False(t, enriched[2].Installed)
	assert.Nil(t, EnrichSearchResults(nil, cache, keys, plat, false))
}

func TestSearchCatalog_StrictCacheErrorAndEmptyLocal(t *testing.T) {
	xdgDir := t.TempDir()
	t.Setenv("XDG_DATA_HOME", xdgDir)
	t.Setenv("XDG_CACHE_HOME", xdgDir)
	t.Setenv("XDG_CONFIG_HOME", xdgDir)

	filePath := filepath.Join(t.TempDir(), "not-a-dir")
	require.NoError(t, os.WriteFile(filePath, []byte("x"), 0o600))

	_, err := SearchCatalog(context.Background(), logr.Discard(), SearchCatalogOptions{
		Catalog:     "local",
		Cache:       NewCache(filePath),
		StrictCache: true,
	})
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrCacheRead))

	cfg := &config.Config{Settings: config.Settings{DisableOfficialCatalog: true}}
	ctx := config.WithConfig(context.Background(), cfg)
	items, err := SearchCatalog(ctx, logr.Discard(), SearchCatalogOptions{
		Catalog:      "local",
		IncludeLocal: true,
		Cache:        NewCache(filePath),
		StrictCache:  false,
	})
	require.NoError(t, err)
	assert.Empty(t, items)
}
