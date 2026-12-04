// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/go-logr/logr"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/catalog/catalogindex"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/bundler"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var (
	cachedTestProvOnce sync.Once
	cachedTestProvData []byte
	cachedTestProvErr  error
)

func buildCachedTestProviderBytes(t *testing.T) []byte {
	t.Helper()
	cachedTestProvOnce.Do(func() {
		binName := "scafctl-plugin-test-prov"
		if runtime.GOOS == "windows" {
			binName += ".exe"
		}
		tmpDir, err := os.MkdirTemp("", "scafctl-cached-prov-*")
		if err != nil {
			cachedTestProvErr = err
			return
		}
		defer os.RemoveAll(tmpDir)
		binPath := filepath.Join(tmpDir, binName)
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, "go", "build", "-o", binPath, ".")
		cmd.Dir = filepath.Join("testdata", "provider")
		if out, buildErr := cmd.CombinedOutput(); buildErr != nil {
			cachedTestProvErr = buildErr
			t.Logf("building testdata/provider failed: %v\n%s", buildErr, out)
			return
		}
		cachedTestProvData, cachedTestProvErr = os.ReadFile(binPath)
	})
	require.NoError(t, cachedTestProvErr)
	require.NotEmpty(t, cachedTestProvData)
	return cachedTestProvData
}

func TestResolveCachedPlugin_PoliciesAndModes(t *testing.T) {
	t.Parallel()

	const platform = "linux/amd64"

	newIndexedConfig := func(t *testing.T) (*Cache, *catalogindex.Index, string) {
		t.Helper()
		cfg := &config.Config{
			Catalogs: []config.CatalogConfig{
				{Name: "corp", Type: config.CatalogTypeOCI, URL: "oci://registry.example.com/plugins"},
				{Name: "official", Type: config.CatalogTypeOCI, URL: "oci://ghcr.io/oakwood-commons/scafctl"},
			},
		}
		idx := catalogindex.FromConfig(cfg)
		corpID, ok := idx.IdentityForAlias("corp")
		require.True(t, ok)
		return NewCache(t.TempDir()), idx, corpID.RegistryHash()
	}

	t.Run("rejects builtin provider", func(t *testing.T) {
		t.Parallel()
		_, ok, err := ResolveCachedPlugin(context.Background(), solution.PluginDependency{
			Name: "static",
			Kind: solution.PluginKindProvider,
		}, CachedResolveConfig{CacheDir: t.TempDir()})
		require.ErrorIs(t, err, ErrBuiltinProvider)
		assert.False(t, ok)
	})

	t.Run("noCache returns miss without error", func(t *testing.T) {
		t.Parallel()
		cache := NewCache(t.TempDir())
		_, err := cache.Put("acme-prov", "1.0.0", platform, []byte("#!/bin/sh\nexit 0"))
		require.NoError(t, err)

		_, ok, err := ResolveCachedPlugin(context.Background(), solution.PluginDependency{
			Name: "acme-prov",
			Kind: solution.PluginKindProvider,
		}, CachedResolveConfig{
			Cache:    cache,
			Platform: platform,
			NoCache:  true,
		})
		require.NoError(t, err)
		assert.False(t, ok)
	})

	t.Run("invalid signature policy or config load error fails closed", func(t *testing.T) {
		t.Parallel()
		_, ok, err := ResolveCachedPlugin(context.Background(), solution.PluginDependency{
			Name: "acme-prov",
		}, CachedResolveConfig{
			CacheDir: t.TempDir(),
			SignaturePolicy: &SignaturePolicy{
				Mode: "not-a-mode",
			},
		})
		require.Error(t, err)
		assert.False(t, ok)

		// Config load error on ctx fails closed even when SignaturePolicy is nil.
		errCtx := config.WithLoadError(context.Background(), errors.New("corrupt config.yaml"))
		_, ok, err = ResolveCachedPlugin(errCtx, solution.PluginDependency{
			Name: "acme-prov",
		}, CachedResolveConfig{CacheDir: t.TempDir()})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "configuration failed to load")
		assert.False(t, ok)
	})

	t.Run("enforce signature policy from context or config.FromContext fails closed", func(t *testing.T) {
		t.Parallel()
		cache, idx, corpHash := newIndexedConfig(t)
		_, err := cache.Put("acme-prov", "1.2.0", platform, []byte("#!/bin/sh\nexit 0"), WithRegistryHash(corpHash))
		require.NoError(t, err)

		enforcePolicy := &SignaturePolicy{
			Mode:              SignatureModeEnforce,
			TrustedIssuers:    []string{"https://token.actions.githubusercontent.com"},
			TrustedIdentities: []string{"https://github.com/example/*"},
		}

		ctx := WithSignaturePolicy(context.Background(), enforcePolicy)
		_, ok, err := ResolveCachedPlugin(ctx, solution.PluginDependency{
			Name: "acme-prov",
		}, CachedResolveConfig{
			Cache:        cache,
			Platform:     platform,
			CatalogIndex: idx,
		})
		require.ErrorIs(t, err, ErrSignatureUnverifiable)
		stage, hasStage := ErrorStage(err)
		assert.True(t, hasStage)
		assert.Equal(t, StageSignature, stage)
		assert.False(t, ok)

		// Operator config.yaml plugins.signatures.mode: enforce on ctx (without WithSignaturePolicy) also fails closed!
		cfgCtx := config.WithConfig(context.Background(), &config.Config{
			Catalogs: []config.CatalogConfig{
				{Name: "corp", Type: config.CatalogTypeOCI, URL: "oci://registry.example.com/plugins"},
			},
			Plugins: config.PluginsConfig{
				Signatures: config.PluginSignaturesConfig{
					Mode:              "enforce",
					TrustedIssuers:    []string{"https://token.actions.githubusercontent.com"},
					TrustedIdentities: []string{"https://github.com/example/*"},
				},
			},
		})
		_, cfgOK, cfgErr := ResolveCachedPlugin(cfgCtx, solution.PluginDependency{
			Name: "acme-prov",
		}, CachedResolveConfig{
			Cache:    cache,
			Platform: platform,
		})
		require.ErrorIs(t, cfgErr, ErrSignatureUnverifiable)
		assert.False(t, cfgOK)

		// RegisterCachedPlugin and RegisterCachedPluginVersion also honor context/config enforce policy.
		_, regErr := RegisterCachedPlugin(cfgCtx, "acme-prov", provider.NewRegistry(), nil, cache.Dir())
		require.ErrorIs(t, regErr, ErrSignatureUnverifiable)

		_, regVerErr := RegisterCachedPluginVersion(ctx, "acme-prov", "1.2.0", provider.NewRegistry(), nil, cache.Dir())
		require.ErrorIs(t, regVerErr, ErrSignatureUnverifiable)
	})

	t.Run("warn and default signature policies allow indexed, context-indexed, local-catalog, and auth-handler cache hits", func(t *testing.T) {
		t.Parallel()
		localPath := t.TempDir()
		cfg := &config.Config{
			Catalogs: []config.CatalogConfig{
				{Name: catalog.LocalCatalogName, Type: config.CatalogTypeFilesystem, Path: localPath},
				{Name: "corp", Type: config.CatalogTypeOCI, URL: "oci://registry.example.com/plugins"},
			},
		}
		idx := catalogindex.FromConfig(cfg)
		localID, ok := idx.IdentityForAlias(catalog.LocalCatalogName)
		require.True(t, ok)
		corpID, ok := idx.IdentityForAlias("corp")
		require.True(t, ok)

		cache := NewCache(t.TempDir())
		_, err := cache.Put("local-built-prov", "0.3.0", platform, []byte("#!/bin/sh\nexit 0"), WithRegistryHash(localID.RegistryHash()))
		require.NoError(t, err)
		_, err = cache.Put("acme-prov", "1.2.0", platform, []byte("#!/bin/sh\nexit 0"), WithRegistryHash(corpID.RegistryHash()))
		require.NoError(t, err)
		_, err = cache.Put("auth-handler-custom", "0.4.0", platform, []byte("#!/bin/sh\nexit 0"), WithRegistryHash(corpID.RegistryHash()))
		require.NoError(t, err)

		// Locally-built plugin cached under local catalog registryHash hits cache!
		localRes, localOK, localErr := ResolveCachedPlugin(context.Background(), solution.PluginDependency{
			Name: "local-built-prov",
		}, CachedResolveConfig{
			Cache:        cache,
			Platform:     platform,
			CatalogIndex: idx,
		})
		require.NoError(t, localErr)
		require.True(t, localOK)
		if localRes.Release != nil {
			defer localRes.Release()
		}
		assert.Equal(t, "0.3.0", localRes.Version)
		assert.Equal(t, catalog.LocalCatalogName, localRes.Catalog)

		// Context CatalogIndex fallback works when cfg.CatalogIndex is nil.
		ctxWithIdx := catalogindex.WithIndex(context.Background(), idx)
		res, ok, err := ResolveCachedPlugin(ctxWithIdx, solution.PluginDependency{
			Name: "acme-prov",
			Kind: solution.PluginKindProvider,
		}, CachedResolveConfig{
			Cache:    cache,
			Platform: platform,
			SignaturePolicy: &SignaturePolicy{
				Mode:              SignatureModeWarn,
				TrustedIssuers:    []string{"https://token.actions.githubusercontent.com"},
				TrustedIdentities: []string{"https://github.com/example/*"},
			},
			Logger: logr.Discard(),
		})
		require.NoError(t, err)
		require.True(t, ok)
		if res.Release != nil {
			defer res.Release()
		}
		assert.Equal(t, "1.2.0", res.Version)
		assert.Equal(t, "corp", res.Catalog)
		assert.True(t, res.FromCache)

		authRes, authOK, authErr := ResolveCachedPlugin(ctxWithIdx, solution.PluginDependency{
			Name: "custom",
			Kind: solution.PluginKindAuthHandler,
		}, CachedResolveConfig{
			Cache:    cache,
			Platform: platform,
		})
		require.NoError(t, authErr)
		require.True(t, authOK)
		if authRes.Release != nil {
			defer authRes.Release()
		}
		assert.Equal(t, "custom", authRes.Name)
		assert.Equal(t, solution.PluginKindAuthHandler, authRes.Kind)
		assert.Equal(t, "0.4.0", authRes.Version)
		assert.Equal(t, "corp", authRes.Catalog)
	})

	t.Run("AllowedPlugins gates strictly on ArtifactName and empty non-nil slice denies all", func(t *testing.T) {
		t.Parallel()
		cache := NewCache(t.TempDir())
		_, err := cache.Put("unlisted-artifact", "1.0.0", platform, []byte("#!/bin/sh\nexit 0"))
		require.NoError(t, err)

		// LocalName (Name) matching AllowedPlugins MUST NOT bypass unlisted ArtifactName.
		_, ok, err := ResolveCachedPlugin(context.Background(), solution.PluginDependency{
			Name: "allowed-alias",
			Source: &solution.PluginSource{
				Artifact: "unlisted-artifact",
			},
		}, CachedResolveConfig{
			Cache:          cache,
			Platform:       platform,
			AllowedPlugins: []string{"allowed-alias"},
		})
		require.ErrorIs(t, err, ErrPluginNotAllowed)
		assert.False(t, ok)

		// Explicit empty slice []string{} denies all plugins.
		_, ok, err = ResolveCachedPlugin(context.Background(), solution.PluginDependency{
			Name: "unlisted-artifact",
		}, CachedResolveConfig{
			Cache:          cache,
			Platform:       platform,
			AllowedPlugins: []string{},
		})
		require.ErrorIs(t, err, ErrPluginNotAllowed)
		assert.False(t, ok)
	})

	t.Run("DisallowLocalBuilds rejects local catalog, flat layout, and unindexed cache while allowing indexed remote", func(t *testing.T) {
		t.Parallel()
		localPath := t.TempDir()
		cfg := &config.Config{
			Catalogs: []config.CatalogConfig{
				{Name: catalog.LocalCatalogName, Type: config.CatalogTypeFilesystem, Path: localPath},
				{Name: "corp", Type: config.CatalogTypeOCI, URL: "oci://registry.example.com/plugins"},
			},
		}
		idx := catalogindex.FromConfig(cfg)
		localID, _ := idx.IdentityForAlias(catalog.LocalCatalogName)
		corpID, _ := idx.IdentityForAlias("corp")

		cache := NewCache(t.TempDir())
		_, err := cache.Put("flat-only", "1.0.0", platform, []byte("#!/bin/sh\nexit 0"))
		require.NoError(t, err)
		_, err = cache.Put("local-only", "1.0.0", platform, []byte("#!/bin/sh\nexit 0"), WithRegistryHash(localID.RegistryHash()))
		require.NoError(t, err)
		_, err = cache.Put("remote-ok", "1.0.0", platform, []byte("#!/bin/sh\nexit 0"), WithRegistryHash(corpID.RegistryHash()))
		require.NoError(t, err)

		_, ok, err := ResolveCachedPlugin(context.Background(), solution.PluginDependency{
			Name: "flat-only",
		}, CachedResolveConfig{
			Cache:               cache,
			Platform:            platform,
			CatalogIndex:        idx,
			DisallowLocalBuilds: true,
		})
		require.ErrorIs(t, err, ErrLocalBuildNotAllowed)
		assert.False(t, ok)

		_, ok, err = ResolveCachedPlugin(context.Background(), solution.PluginDependency{
			Name: "local-only",
		}, CachedResolveConfig{
			Cache:               cache,
			Platform:            platform,
			CatalogIndex:        idx,
			DisallowLocalBuilds: true,
		})
		require.ErrorIs(t, err, ErrLocalBuildNotAllowed)
		assert.False(t, ok)

		res, ok, err := ResolveCachedPlugin(context.Background(), solution.PluginDependency{
			Name: "remote-ok",
		}, CachedResolveConfig{
			Cache:               cache,
			Platform:            platform,
			CatalogIndex:        idx,
			DisallowLocalBuilds: true,
		})
		require.NoError(t, err)
		require.True(t, ok)
		if res.Release != nil {
			defer res.Release()
		}
		assert.Equal(t, "corp", res.Catalog)

		// Unindexed DisallowLocalBuilds also fails closed.
		_, ok, err = ResolveCachedPlugin(context.Background(), solution.PluginDependency{
			Name: "remote-ok",
		}, CachedResolveConfig{
			Cache:               cache,
			Platform:            platform,
			DisallowLocalBuilds: true,
		})
		require.ErrorIs(t, err, ErrLocalBuildNotAllowed)
		assert.False(t, ok)
	})

	t.Run("unindexed lookup rejects source.built and catalog-scoped deps, normalizes v-prefixed versions, and pins managed cache", func(t *testing.T) {
		t.Parallel()
		cache := NewCache(t.TempDir())
		_, err := cache.Put("v-prov", "1.2.3", platform, []byte("#!/bin/sh\nexit 0"))
		require.NoError(t, err)

		// v-prefixed exact version matches canonical 1.2.3 directory.
		res, ok, err := ResolveCachedPlugin(context.Background(), solution.PluginDependency{
			Name:    "v-prov",
			Version: "v1.2.3",
		}, CachedResolveConfig{
			Cache:    cache,
			Platform: platform,
		})
		require.NoError(t, err)
		require.True(t, ok)
		assert.Equal(t, "1.2.3", res.Version)

		// Managed cache holds a real pin on exact version lookup.
		mc, err := NewManagedCache(t.TempDir(), 10*1024*1024)
		require.NoError(t, err)
		_, err = mc.Put("managed-prov", "2.0.0", platform, []byte("#!/bin/sh\nexit 0"))
		require.NoError(t, err)

		mRes, mOK, mErr := ResolveCachedPlugin(context.Background(), solution.PluginDependency{
			Name:    "managed-prov",
			Version: "v2.0.0",
		}, CachedResolveConfig{
			Cache:    mc,
			Platform: platform,
		})
		require.NoError(t, mErr)
		require.True(t, mOK)
		require.NotNil(t, mRes.Release)
		mRes.Release()

		// source.built without CatalogIndex fails closed with StageBind.
		_, ok, err = ResolveCachedPlugin(context.Background(), solution.PluginDependency{
			Name: "v-prov",
			Source: &solution.PluginSource{
				Built: true,
			},
		}, CachedResolveConfig{
			Cache:    cache,
			Platform: platform,
		})
		require.ErrorIs(t, err, ErrUnconfiguredRegistry)
		assert.False(t, ok)

		// Explicit Catalog without CatalogIndex fails closed with StageBind.
		_, ok, err = ResolveCachedPlugin(context.Background(), solution.PluginDependency{
			Name:    "v-prov",
			Catalog: "corp",
		}, CachedResolveConfig{
			Cache:    cache,
			Platform: platform,
		})
		require.ErrorIs(t, err, ErrUnconfiguredRegistry)
		assert.False(t, ok)
	})

	t.Run("PerCatalogArtifacts and AllowedCatalogs enforce catalog policy on cache hits", func(t *testing.T) {
		t.Parallel()
		cache, idx, corpHash := newIndexedConfig(t)
		_, err := cache.Put("secret-prov", "1.0.0", platform, []byte("#!/bin/sh\nexit 0"), WithRegistryHash(corpHash))
		require.NoError(t, err)
		_, err = cache.Put("flat-prov", "1.0.0", platform, []byte("#!/bin/sh\nexit 0"))
		require.NoError(t, err)

		_, ok, err := ResolveCachedPlugin(context.Background(), solution.PluginDependency{
			Name: "secret-prov",
		}, CachedResolveConfig{
			Cache:        cache,
			Platform:     platform,
			CatalogIndex: idx,
			PerCatalogArtifacts: map[string]catalog.PluginPolicy{
				"corp": {Plugins: []string{"other-prov"}},
			},
		})
		require.ErrorIs(t, err, catalog.ErrCatalogPolicyDenied)
		assert.False(t, ok)

		_, ok, err = ResolveCachedPlugin(context.Background(), solution.PluginDependency{
			Name: "flat-prov",
		}, CachedResolveConfig{
			Cache:           cache,
			Platform:        platform,
			CatalogIndex:    idx,
			AllowedCatalogs: []string{"corp"},
		})
		require.ErrorIs(t, err, catalog.ErrCatalogPolicyDenied)
		assert.False(t, ok)

		_, ok, err = ResolveCachedPlugin(context.Background(), solution.PluginDependency{
			Name: "flat-prov",
		}, CachedResolveConfig{
			Cache:    cache,
			Platform: platform,
			PerCatalogArtifacts: map[string]catalog.PluginPolicy{
				"corp": {AllowAll: true},
			},
		})
		require.ErrorIs(t, err, catalog.ErrCatalogPolicyDenied)
		assert.False(t, ok)
	})

	t.Run("Fetcher.ResolveCached mirrors Fetcher policy without network I/O", func(t *testing.T) {
		t.Parallel()
		remoteCat, err := catalog.NewRemoteCatalog(catalog.RemoteCatalogConfig{
			Name:       "corp",
			Registry:   "127.0.0.1:1",
			Repository: "plugins",
			Insecure:   true,
			Logger:     logr.Discard(),
		})
		require.NoError(t, err)
		pf, err := catalog.NewPluginFetcher(logr.Discard(), nil, remoteCat)
		require.NoError(t, err)

		regHash := catalogindex.FromCatalogs([]catalog.Catalog{remoteCat}).All()[0].RegistryHash()
		cache := NewCache(t.TempDir())
		_, err = cache.Put("corp-prov", "2.1.0", platform, []byte("#!/bin/sh\nexit 0"), WithRegistryHash(regHash))
		require.NoError(t, err)

		f := NewFetcher(FetcherConfig{
			CatalogFetcher: pf,
			Cache:          cache,
			Platform:       platform,
			Logger:         logr.Discard(),
		})

		res, ok, err := f.ResolveCached(context.Background(), solution.PluginDependency{
			Name:    "corp-prov",
			Kind:    solution.PluginKindProvider,
			Version: "^2.0.0",
		})
		require.NoError(t, err)
		require.True(t, ok)
		if res.Release != nil {
			defer res.Release()
		}
		assert.Equal(t, "2.1.0", res.Version)
		assert.Equal(t, "corp", res.Catalog)

		_, missOK, missErr := f.ResolveCached(context.Background(), solution.PluginDependency{
			Name: "absent-prov",
		})
		require.NoError(t, missErr)
		assert.False(t, missOK)

		fEnforce := NewFetcher(FetcherConfig{
			CatalogFetcher: pf,
			Cache:          cache,
			Platform:       platform,
			SignaturePolicy: &SignaturePolicy{
				Mode:              SignatureModeEnforce,
				TrustedIssuers:    []string{"https://token.actions.githubusercontent.com"},
				TrustedIdentities: []string{"https://github.com/example/*"},
			},
			Logger: logr.Discard(),
		})
		_, enfOK, enfErr := fEnforce.ResolveCached(context.Background(), solution.PluginDependency{
			Name: "corp-prov",
		})
		require.ErrorIs(t, enfErr, ErrSignatureUnverifiable)
		assert.False(t, enfOK)
	})
}

func TestRegisterCachedPluginWithConfig_RegistersCompiledProvider(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping compiled plugin registration test in short mode")
	}
	binData := buildCachedTestProviderBytes(t)

	cacheDir := t.TempDir()
	cache := NewCache(cacheDir)
	_, err := cache.Put("cached-echo", "1.3.0", CurrentPlatform(), binData)
	require.NoError(t, err)

	reg := provider.NewRegistry()
	clients, err := RegisterCachedPluginWithConfig(
		context.Background(),
		solution.PluginDependency{
			Name:    "cached-echo",
			Kind:    solution.PluginKindProvider,
			Version: "1.3.0",
		},
		reg,
		&ProviderConfig{BinaryName: "mycli"},
		CachedResolveConfig{Cache: cache},
	)
	require.NoError(t, err)
	t.Cleanup(func() { KillAll(clients) })

	prov, ok := reg.Get("cached-echo")
	require.True(t, ok)
	assert.Equal(t, "1.3.0", prov.Descriptor().Version.String())
}

func TestEmbedderBinaryNameCacheIsolation(t *testing.T) {
	cacheRoot := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cacheRoot)

	mycliCache := NewCache(filepath.Join(cacheRoot, "mycli", "plugins"))
	_, err := mycliCache.Put("embedder-prov", "1.4.0", CurrentPlatform(), []byte("#!/bin/sh\nexit 0"))
	require.NoError(t, err)

	_, scafctlOK, err := ResolveCachedPlugin(context.Background(), solution.PluginDependency{
		Name: "embedder-prov",
	}, CachedResolveConfig{BinaryName: settings.CliBinaryName})
	require.NoError(t, err)
	assert.False(t, scafctlOK)

	res, mycliOK, err := ResolveCachedPlugin(context.Background(), solution.PluginDependency{
		Name: "embedder-prov",
	}, CachedResolveConfig{BinaryName: "mycli"})
	require.NoError(t, err)
	require.True(t, mycliOK)
	if res.Release != nil {
		defer res.Release()
	}
	assert.Equal(t, "1.4.0", res.Version)
	assert.Contains(t, res.Path, filepath.Join("mycli", "plugins"))

	f := NewFetcher(FetcherConfig{
		BinaryName: "mycli",
		Logger:     logr.Discard(),
	})
	fRes, fOK, err := f.ResolveCached(context.Background(), solution.PluginDependency{
		Name: "embedder-prov",
	})
	require.NoError(t, err)
	require.True(t, fOK)
	if fRes.Release != nil {
		defer fRes.Release()
	}
	assert.Equal(t, "1.4.0", fRes.Version)
}

func TestResolveCachedPlugin_PreservesCatalogRestrictionsAndAbbreviatedRanges(t *testing.T) {
	t.Parallel()

	t.Run("omitted overrides preserve allowlist and plugin policies on supplied CatalogIndex", func(t *testing.T) {
		t.Parallel()
		cache := NewCache(t.TempDir())

		corpCat, err := catalog.NewRemoteCatalog(catalog.RemoteCatalogConfig{
			Name:       "corp",
			Registry:   "registry.example.com",
			Repository: "corp",
			Logger:     logr.Discard(),
		})
		require.NoError(t, err)
		untrustedCat, err := catalog.NewRemoteCatalog(catalog.RemoteCatalogConfig{
			Name:       "untrusted",
			Registry:   "registry.example.com",
			Repository: "untrusted",
			Logger:     logr.Discard(),
		})
		require.NoError(t, err)
		pf, err := catalog.NewPluginFetcher(logr.Discard(), nil, corpCat, untrustedCat)
		require.NoError(t, err)

		restrictedFetcher := NewFetcher(FetcherConfig{
			CatalogFetcher:  pf,
			Cache:           cache,
			Platform:        "linux/amd64",
			AllowedCatalogs: []string{"corp"},
			PerCatalogArtifacts: map[string]catalog.PluginPolicy{
				"corp": {Plugins: []string{"allowed-prov"}},
			},
			Logger: logr.Discard(),
		})

		corpID, ok := restrictedFetcher.CatalogIndex().IdentityForAlias("corp")
		require.True(t, ok)
		untrustedID, ok := restrictedFetcher.CatalogIndex().IdentityForAlias("untrusted")
		require.True(t, ok)

		_, err = cache.Put("untrusted-prov", "1.0.0", "linux/amd64", []byte("#!/bin/sh\n"), WithRegistryHash(untrustedID.RegistryHash()))
		require.NoError(t, err)
		_, err = cache.Put("forbidden-prov", "1.0.0", "linux/amd64", []byte("#!/bin/sh\n"), WithRegistryHash(corpID.RegistryHash()))
		require.NoError(t, err)
		_, err = cache.Put("allowed-prov", "1.0.0", "linux/amd64", []byte("#!/bin/sh\n"), WithRegistryHash(corpID.RegistryHash()))
		require.NoError(t, err)

		var polErr *catalog.PolicyError
		_, hit, err := ResolveCachedPlugin(context.Background(), solution.PluginDependency{
			Name: "untrusted-prov",
		}, CachedResolveConfig{
			Cache:        cache,
			Platform:     "linux/amd64",
			CatalogIndex: restrictedFetcher.CatalogIndex(),
		})
		require.ErrorAs(t, err, &polErr)
		assert.False(t, hit)

		polErr = nil
		_, hit, err = ResolveCachedPlugin(context.Background(), solution.PluginDependency{
			Name: "forbidden-prov",
		}, CachedResolveConfig{
			Cache:        cache,
			Platform:     "linux/amd64",
			CatalogIndex: restrictedFetcher.CatalogIndex(),
		})
		require.ErrorAs(t, err, &polErr)
		assert.False(t, hit)

		res, hit, err := ResolveCachedPlugin(context.Background(), solution.PluginDependency{
			Name: "allowed-prov",
		}, CachedResolveConfig{
			Cache:        cache,
			Platform:     "linux/amd64",
			CatalogIndex: restrictedFetcher.CatalogIndex(),
		})
		require.NoError(t, err)
		require.True(t, hit)
		if res.Release != nil {
			res.Release()
		}
		assert.Equal(t, "corp", res.Catalog)
	})

	t.Run("policy-only context index with empty topology blocks unattributed cache entries", func(t *testing.T) {
		t.Parallel()
		cache := NewCache(t.TempDir())
		_, err := cache.Put("flat-prov", "1.0.0", "linux/amd64", []byte("#!/bin/sh\n"))
		require.NoError(t, err)

		allowIdx := catalogindex.FromConfig(nil).WithAllowed([]string{"corp"})
		ctx := catalogindex.WithIndex(context.Background(), allowIdx)
		var polErr *catalog.PolicyError
		_, hit, err := ResolveCachedPlugin(ctx, solution.PluginDependency{
			Name: "flat-prov",
		}, CachedResolveConfig{
			Cache:    cache,
			Platform: "linux/amd64",
		})
		require.ErrorAs(t, err, &polErr)
		assert.False(t, hit)

		pluginPolIdx := catalogindex.FromConfig(nil).WithPluginPolicies(map[string]catalog.PluginPolicy{
			"corp": {AllowAll: true},
		})
		ctxPol := catalogindex.WithIndex(context.Background(), pluginPolIdx)
		polErr = nil
		_, hit, err = ResolveCachedPlugin(ctxPol, solution.PluginDependency{
			Name: "flat-prov",
		}, CachedResolveConfig{
			Cache:    cache,
			Platform: "linux/amd64",
		})
		require.ErrorAs(t, err, &polErr)
		assert.False(t, hit)
	})

	t.Run("abbreviated semver selectors act as ranges in unindexed caches", func(t *testing.T) {
		t.Parallel()
		cache := NewCache(t.TempDir())
		_, err := cache.Put("abbr-prov", "2.1.1", "linux/amd64", []byte("#!/bin/sh\n"))
		require.NoError(t, err)

		for _, sel := range []string{"2.1", "v2.1", "2"} {
			res, hit, resolveErr := ResolveCachedPlugin(context.Background(), solution.PluginDependency{
				Name:    "abbr-prov",
				Version: sel,
			}, CachedResolveConfig{
				Cache:    cache,
				Platform: "linux/amd64",
			})
			require.NoError(t, resolveErr, "selector=%q", sel)
			require.True(t, hit, "selector=%q should match cached 2.1.1", sel)
			if res.Release != nil {
				res.Release()
			}
			assert.Equal(t, "2.1.1", res.Version)
		}
	})

	t.Run("signature policy annotation round-trip", func(t *testing.T) {
		t.Parallel()
		empty, err := MarshalSignaturePolicy(nil)
		require.NoError(t, err)
		assert.Empty(t, empty)
		parsedNil, err := UnmarshalSignaturePolicy("")
		require.NoError(t, err)
		assert.Nil(t, parsedNil)

		pol := &SignaturePolicy{
			Mode:              SignatureModeEnforce,
			TrustedIssuers:    []string{"https://token.actions.githubusercontent.com"},
			TrustedIdentities: []string{"https://github.com/example/*"},
		}
		raw, err := MarshalSignaturePolicy(pol)
		require.NoError(t, err)
		roundTripped, err := UnmarshalSignaturePolicy(raw)
		require.NoError(t, err)
		require.NotNil(t, roundTripped)
		assert.Equal(t, *pol, *roundTripped)

		_, badErr := UnmarshalSignaturePolicy("{not-json")
		require.Error(t, badErr)
	})

	t.Run("ResolveCachedWithLock and InstallSolutionPlugins enforce digest, staleness, and builtin skip", func(t *testing.T) {
		t.Parallel()
		cache := NewCache(t.TempDir())
		corpCat, err := catalog.NewRemoteCatalog(catalog.RemoteCatalogConfig{
			Name:       "corp",
			Registry:   "registry.example.com",
			Repository: "scafctl",
			Logger:     logr.Discard(),
		})
		require.NoError(t, err)
		pf, err := catalog.NewPluginFetcher(logr.Discard(), nil, corpCat)
		require.NoError(t, err)

		f := NewFetcher(FetcherConfig{
			CatalogFetcher: pf,
			Cache:          cache,
			Platform:       "linux/amd64",
			Logger:         logr.Discard(),
		})
		corpID, ok := f.CatalogIndex().IdentityForAlias("corp")
		require.True(t, ok)

		binBytes := []byte("verified-binary-payload")
		sum := sha256.Sum256(binBytes)
		goodDigest := "sha256:" + hex.EncodeToString(sum[:])

		_, err = cache.Put(PluginCacheKey("exec", solution.PluginKindProvider), "1.2.3", "linux/amd64", binBytes, WithRegistryHash(corpID.RegistryHash()))
		require.NoError(t, err)

		// 1. Exact digest match hits offline cache.
		lockGood := &bundler.LockPlugin{
			Name:         "exec",
			Kind:         string(solution.PluginKindProvider),
			Version:      "1.2.3",
			Constraint:   "^1.0.0",
			ResolvedFrom: corpID.Canonical,
			Digests:      map[string]string{"linux/amd64": goodDigest},
		}
		res, hit, err := f.ResolveCachedWithLock(context.Background(), solution.PluginDependency{
			Name:    "exec",
			Kind:    solution.PluginKindProvider,
			Version: "1.2.3",
		}, lockGood)
		require.NoError(t, err)
		require.True(t, hit)
		if res.Release != nil {
			res.Release()
		}
		assert.Equal(t, goodDigest, res.Digest)

		// 2. Digest mismatch misses cache cleanly.
		lockWrongDigest := *lockGood
		lockWrongDigest.Digests = map[string]string{"linux/amd64": "sha256:0000000000000000000000000000000000000000000000000000000000000000"}
		_, hitBad, errBad := f.ResolveCachedWithLock(context.Background(), solution.PluginDependency{
			Name:    "exec",
			Kind:    solution.PluginKindProvider,
			Version: "1.2.3",
		}, &lockWrongDigest)
		require.NoError(t, errBad)
		assert.False(t, hitBad)

		// 3. Stale lock constraint returns StageLock ErrLockStale through InstallSolutionPlugins.
		_, staleErr := InstallSolutionPlugins(context.Background(), SolutionInstallConfig{
			Fetcher: f,
			Dependencies: []solution.PluginDependency{
				{Name: "file", Kind: solution.PluginKindProvider, Version: "^1.0.0"}, // built-in skipped
				{Name: "exec", Kind: solution.PluginKindProvider, Version: "^2.0.0"}, // mismatched vs ^1.0.0 lock
			},
			LockPlugins: []bundler.LockPlugin{*lockGood},
			IfMissing:   true,
		})
		require.ErrorIs(t, staleErr, ErrLockStale)
		var stageErr *StageError
		require.ErrorAs(t, staleErr, &stageErr)
		assert.Equal(t, StageLock, stageErr.Stage)

		// 4. Built-in-only solution succeeds as a no-op with --if-missing.
		installedBuiltins, builtinErr := InstallSolutionPlugins(context.Background(), SolutionInstallConfig{
			Fetcher: f,
			Dependencies: []solution.PluginDependency{
				{Name: "file", Kind: solution.PluginKindProvider, Version: "^1.0.0"},
			},
			IfMissing: true,
		})
		require.NoError(t, builtinErr)
		assert.Empty(t, installedBuiltins)

		// 5. Lock entry without any digest (empty Digest and empty Digests map) is
		// treated as a cache miss rather than serving an unverified binary.
		lockWithoutDigest := &bundler.LockPlugin{
			Name:              "exec",
			Kind:              string(solution.PluginKindProvider),
			Version:           "1.2.0",
			Constraint:        "^1.0.0",
			ResolvedFrom:      "corp",
			ResolvedCanonical: corpID.Canonical,
		}
		_, hitNoDigest, noDigestErr := f.ResolveCachedWithLock(context.Background(), solution.PluginDependency{
			Name:    "exec",
			Kind:    solution.PluginKindProvider,
			Version: "1.2.0",
		}, lockWithoutDigest)
		require.NoError(t, noDigestErr)
		assert.False(t, hitNoDigest, "lock entry lacking an expected digest must be treated as a cache miss")
	})
}

func TestInstallPlugins_IfMissing_EnforceModeFallsBackToSignedFetch(t *testing.T) {
	t.Parallel()

	enforce := &SignaturePolicy{
		Mode:              SignatureModeEnforce,
		TrustedIssuers:    []string{"https://token.actions.githubusercontent.com"},
		TrustedIdentities: []string{"https://github.com/org/*"},
	}
	platform := "linux/amd64"

	newSignedFetcher := func(t *testing.T, cat *mockCatalog, verifier *mockVerifier) *Fetcher {
		t.Helper()
		return NewFetcher(FetcherConfig{
			CatalogFetcher:    cat,
			Cache:             NewCache(t.TempDir()),
			Platform:          platform,
			Logger:            logr.Discard(),
			SignaturePolicy:   enforce,
			SignatureVerifier: verifier,
		})
	}

	addSignedProvider := func(cat *mockCatalog, name, ver, imageRef string) {
		ref := testRef(name, ver)
		cat.addArtifact(ref, []byte("signed-prov-"+name))
		entry := cat.artifacts[ref.String()]
		entry.info.ImageRef = imageRef
		cat.artifacts[ref.String()] = entry
	}

	addSignedAuthHandler := func(cat *mockCatalog, name, ver, imageRef string) {
		ref := catalog.Reference{
			Kind:    catalog.ArtifactKindAuthHandler,
			Name:    name,
			Version: semver.MustParse(ver),
		}
		cat.addArtifact(ref, []byte("signed-auth-"+name))
		entry := cat.artifacts[ref.String()]
		entry.info.ImageRef = imageRef
		cat.artifacts[ref.String()] = entry
	}

	t.Run("standalone single, dual, and unknown-fallback modes fetch and verify signatures", func(t *testing.T) {
		t.Parallel()
		provCat := newMockCatalog()
		authCat := newMockCatalog()
		addSignedProvider(provCat, "exec", "1.0.0", "ghcr.io/org/providers/exec@sha256:111")
		addSignedProvider(provCat, "github", "1.0.0", "ghcr.io/org/providers/github@sha256:222")
		addSignedAuthHandler(authCat, "github", "1.0.0", "ghcr.io/org/auth-handlers/github@sha256:333")
		addSignedAuthHandler(authCat, "custom-auth", "1.0.0", "ghcr.io/org/auth-handlers/custom-auth@sha256:444")

		verifier := &mockVerifier{result: &SignatureResult{Verified: true}}
		fProv := newSignedFetcher(t, provCat, verifier)
		fAuth := newSignedFetcher(t, authCat, verifier)

		companionGH := &solution.PluginDependency{Name: "github", Kind: solution.PluginKindAuthHandler, Version: "1.0.0"}
		companionCustom := &solution.PluginDependency{Name: "custom-auth", Kind: solution.PluginKindAuthHandler, Version: "1.0.0"}

		plans := []StandaloneInstallPlan{
			{
				Mode:         StandaloneInstallSingle,
				Dependency:   solution.PluginDependency{Name: "exec", Kind: solution.PluginKindProvider, Version: "1.0.0"},
				ProviderName: "exec",
			},
			{
				Mode:         StandaloneInstallDualBoth,
				Dependency:   solution.PluginDependency{Name: "github", Kind: solution.PluginKindProvider, Version: "1.0.0"},
				Companion:    companionGH,
				ProviderName: "github",
				HandlerName:  "github",
			},
			{
				Mode:         StandaloneInstallUnknownFallback,
				Dependency:   solution.PluginDependency{Name: "custom-auth", Kind: solution.PluginKindProvider, Version: "1.0.0"},
				Companion:    companionCustom,
				ProviderName: "custom-auth",
				HandlerName:  "custom-auth",
			},
		}

		installed, err := InstallStandalonePlans(context.Background(), plans, StandaloneInstallConfig{
			DefaultFetcher:  fAuth,
			ProviderFetcher: fProv,
			IfMissing:       true,
		})
		require.NoError(t, err)
		defer ReleaseStandaloneFetchedPlugins(installed)
		require.Len(t, installed, 4)
		for _, item := range installed {
			assert.False(t, item.PreCached, "enforce mode must treat unverifiable offline cache lookup as a miss and verify via FetchPlugins")
		}
		assert.Len(t, verifier.imageRefs, 4)
	})

	t.Run("solution mode fetches signed plugin and still rejects stale lock", func(t *testing.T) {
		t.Parallel()
		cat := newMockCatalog()
		addSignedProvider(cat, "exec", "1.2.0", "ghcr.io/org/providers/exec@sha256:555")
		verifier := &mockVerifier{result: &SignatureResult{Verified: true}}
		f := newSignedFetcher(t, cat, verifier)

		installed, err := InstallSolutionPlugins(context.Background(), SolutionInstallConfig{
			Fetcher: f,
			Dependencies: []solution.PluginDependency{
				{Name: "exec", Kind: solution.PluginKindProvider, Version: "^1.0.0"},
			},
			IfMissing: true,
		})
		require.NoError(t, err)
		defer ReleaseStandaloneFetchedPlugins(installed)
		require.Len(t, installed, 1)
		assert.False(t, installed[0].PreCached)
		assert.Equal(t, []string{"ghcr.io/org/providers/exec@sha256:555"}, verifier.imageRefs)

		// Stale lock must still fail closed with ErrLockStale even under SignatureModeEnforce.
		staleLock := bundler.LockPlugin{
			Name:       "exec",
			Kind:       string(solution.PluginKindProvider),
			Version:    "1.2.0",
			Constraint: "^1.0.0",
			Digests:    map[string]string{platform: "sha256:9999999999999999999999999999999999999999999999999999999999999999"},
		}
		_, staleErr := InstallSolutionPlugins(context.Background(), SolutionInstallConfig{
			Fetcher: f,
			Dependencies: []solution.PluginDependency{
				{Name: "exec", Kind: solution.PluginKindProvider, Version: "^2.0.0"},
			},
			LockPlugins: []bundler.LockPlugin{staleLock},
			IfMissing:   true,
		})
		require.ErrorIs(t, staleErr, ErrLockStale)
	})
}

func BenchmarkResolveCachedPlugin(b *testing.B) {
	cache := NewCache(b.TempDir())
	_, err := cache.Put("bench-prov", "1.0.0", "linux/amd64", []byte("#!/bin/sh\nexit 0"))
	if err != nil {
		b.Fatal(err)
	}
	dep := solution.PluginDependency{
		Name: "bench-prov",
		Kind: solution.PluginKindProvider,
	}
	cfg := CachedResolveConfig{
		Cache:    cache,
		Platform: "linux/amd64",
	}
	ctx := context.Background()

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		res, _, _ := ResolveCachedPlugin(ctx, dep, cfg)
		if res.Release != nil {
			res.Release()
		}
	}
}
