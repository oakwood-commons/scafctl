// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package handlerinfo

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Masterminds/semver/v3"
	"github.com/go-logr/logr"
	"github.com/oakwood-commons/scafctl/pkg/auth"
	customoauth2 "github.com/oakwood-commons/scafctl/pkg/auth/oauth2"
	authofficial "github.com/oakwood-commons/scafctl/pkg/auth/official"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/catalog/catalogindex"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/paths"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/secrets"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	zkeyring "github.com/zalando/go-keyring"
)

func TestListDetails_AllSourcesAndPolicyGuards(t *testing.T) {
	xdgRoot := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", filepath.Join(xdgRoot, "cache"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(xdgRoot, "data"))

	const embedder = "mycli"

	// Seed a cached third-party auth-handler binary under the embedder's cache.
	pluginCache := plugin.NewCache(settings.PluginCacheDirFor(embedder))
	cacheKey := plugin.PluginCacheKey("custom-sso", solution.PluginKindAuthHandler)
	cachedPath, err := pluginCache.Put(cacheKey, "0.3.0", plugin.CurrentPlatform(), []byte("#!/bin/sh\nexit 1\n"))
	require.NoError(t, err)

	// Pre-populate static metadata in AuthHandlerInfoCache so listing never spawns the binary.
	infoCache := plugin.NewAuthHandlerInfoCacheFor(embedder, 0)
	require.NoError(t, infoCache.PutForBinary("custom-sso", cachedPath, plugin.AuthHandlerInfo{
		Name:         "custom-sso",
		DisplayName:  "Custom SSO Plugin",
		Flows:        []auth.Flow{auth.FlowDeviceCode},
		Capabilities: []auth.Capability{auth.CapHostname},
	}))

	// Also seed a cached binary with the same name as a built-in handler ("builtin-idp")
	// to verify third-party cache entries never shadow already-registered handlers.
	shadowKey := plugin.PluginCacheKey("builtin-idp", solution.PluginKindAuthHandler)
	_, err = pluginCache.Put(shadowKey, "9.9.9", plugin.CurrentPlatform(), []byte("#!/bin/sh\nexit 1\n"))
	require.NoError(t, err)

	authReg := auth.NewRegistry()
	builtinMock := auth.NewMockHandler("builtin-idp")
	builtinMock.DisplayNameValue = "Built-in IDP"
	builtinMock.FlowsValue = []auth.Flow{auth.FlowPAT}
	builtinMock.SetAuthenticated(&auth.Claims{Email: "user@example.com"})
	require.NoError(t, authReg.Register(builtinMock))

	customHandler, err := customoauth2.New(config.CustomOAuth2Config{
		Name:         "quay",
		DisplayName:  "Quay OAuth2",
		AuthorizeURL: "https://quay.io/oauth/authorize",
		ClientID:     "cid",
		DefaultFlow:  "interactive",
		ResponseType: "token",
	}, customoauth2.WithSecretStore(secrets.NewMockStore()), customoauth2.WithCustomConfigSource())
	require.NoError(t, err)
	require.NoError(t, authReg.Register(customHandler))

	appCfg := &config.Config{
		Auth: config.GlobalAuthConfig{
			Handlers: map[string]config.HandlerConfig{
				"pinned-vault": {
					Plugin: &config.HandlerPluginConfig{
						Ref:     "vault-auth",
						Version: "^1.0.0",
					},
				},
			},
		},
	}
	officialReg := authofficial.NewRegistryFrom([]authofficial.AuthHandler{
		{Name: "github", DefaultVersion: "latest"},
	})

	ctx := config.WithConfig(context.Background(), appCfg)
	ctx = authofficial.WithRegistry(ctx, officialReg)
	ctx = settings.IntoContext(ctx, &settings.Run{BinaryName: embedder})
	ctx = auth.WithRegistry(ctx, authReg)

	var registeredLazy []*plugin.LazyAuthHandlerWrapper
	discoverFn := NewCachedDiscoveryFunc(CachedDiscoveryConfig{
		Registry:    authReg,
		BaseContext: func() context.Context { return ctx },
		BinaryName:  embedder,
		OnRegister: func(l *plugin.LazyAuthHandlerWrapper) {
			registeredLazy = append(registeredLazy, l)
		},
	})
	authReg.SetDiscoveryFunc(discoverFn)

	// Verify authReg.ListContext discovers cached third-party custom-sso and never shadows builtin-idp.
	assert.Equal(t, []string{"builtin-idp", "custom-sso", "quay"}, authReg.ListContext(ctx))
	require.Len(t, registeredLazy, 1)
	assert.Equal(t, "custom-sso", registeredLazy[0].Name())

	details := ListDetails(ctx, Options{BinaryName: embedder})
	byName := make(map[string]Detail, len(details))
	for _, d := range details {
		byName[d.Name] = d
	}

	require.Len(t, byName, 5)

	// 1. Built-in (not shadowed by cached auth-handler-builtin-idp).
	// Static 0-arg list projections leave LoggedIn nil; single-handler Get populates it.
	assert.Equal(t, SourceBuiltIn, byName["builtin-idp"].Source)
	assert.Equal(t, StatusInstalled, byName["builtin-idp"].Status)
	assert.Nil(t, byName["builtin-idp"].LoggedIn)

	builtinDetail, err := Get(ctx, "builtin-idp", Options{BinaryName: embedder})
	require.NoError(t, err)
	require.NotNil(t, builtinDetail.LoggedIn)
	assert.True(t, *builtinDetail.LoggedIn)

	// 2. Custom OAuth2.
	assert.Equal(t, SourceCustomOAuth2, byName["quay"].Source)
	assert.Equal(t, StatusInstalled, byName["quay"].Status)

	// 3. Cached third-party plugin served from AuthHandlerInfoCache without starting lazy subprocess.
	assert.False(t, registeredLazy[0].IsInitialized(), "listing with warm AuthHandlerInfoCache must not start lazy plugin subprocess")
	assert.Equal(t, SourcePlugin, byName["custom-sso"].Source)
	assert.Equal(t, StatusInstalled, byName["custom-sso"].Status)
	assert.Equal(t, "Custom SSO Plugin", byName["custom-sso"].DisplayName)
	assert.Equal(t, []string{"device_code"}, byName["custom-sso"].Flows)
	assert.Equal(t, []string{"hostname"}, byName["custom-sso"].Capabilities)
	assert.Nil(t, byName["custom-sso"].LoggedIn)

	// 4. Uncached config-pinned handler surfaces as available / config with zero network I/O.
	assert.Equal(t, StatusAvailable, byName["pinned-vault"].Status)
	assert.Equal(t, SourceConfig, byName["pinned-vault"].Source)
	assert.Empty(t, byName["pinned-vault"].Flows)
	assert.Contains(t, byName["pinned-vault"].Hint, "mycli plugins install pinned-vault")

	// 5. Uncached official handler surfaces as available / catalog.
	assert.Equal(t, StatusAvailable, byName["github"].Status)
	assert.Equal(t, SourceCatalog, byName["github"].Source)

	// Isolation: default binary name ("scafctl") does not see mycli's cached plugin.
	scafctlReg := auth.NewRegistry()
	scafctlCtx := authofficial.WithRegistry(context.Background(), officialReg)
	scafctlReg.SetDiscoveryFunc(NewCachedDiscoveryFunc(CachedDiscoveryConfig{
		Registry:    scafctlReg,
		BaseContext: func() context.Context { return scafctlCtx },
		BinaryName:  "scafctl",
	}))
	assert.Empty(t, scafctlReg.ListContext(scafctlCtx))
}

func TestCandidateCachedHandlerNames_DisableSwitchesAndConfigPinPrecedence(t *testing.T) {
	xdgRoot := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", filepath.Join(xdgRoot, "cache"))

	const bin = "mycli"
	pluginCache := plugin.NewCache(settings.PluginCacheDirFor(bin))
	_, err := pluginCache.Put(plugin.PluginCacheKey("github", solution.PluginKindAuthHandler), "0.4.0", plugin.CurrentPlatform(), []byte("#!/bin/sh\nexit 1\n"))
	require.NoError(t, err)
	_, err = pluginCache.Put(plugin.PluginCacheKey("thirdparty", solution.PluginKindAuthHandler), "0.1.0", plugin.CurrentPlatform(), []byte("#!/bin/sh\nexit 1\n"))
	require.NoError(t, err)
	_, err = pluginCache.Put(plugin.PluginCacheKey("aliased-artifact", solution.PluginKindAuthHandler), "0.1.0", plugin.CurrentPlatform(), []byte("#!/bin/sh\nexit 1\n"))
	require.NoError(t, err)

	t.Run("disableThirdPartyAuthHandlers excludes non-official cached and pinned handlers", func(t *testing.T) {
		cfg := &config.Config{
			Settings: config.Settings{DisableThirdPartyAuthHandlers: true},
			Auth: config.GlobalAuthConfig{
				Handlers: map[string]config.HandlerConfig{
					"pinned": {Plugin: &config.HandlerPluginConfig{Ref: "aliased-artifact"}},
				},
			},
		}
		officialReg := authofficial.NewRegistryFrom([]authofficial.AuthHandler{{Name: "github"}})
		ctx := authofficial.WithRegistry(config.WithConfig(context.Background(), cfg), officialReg)
		reg := auth.NewRegistry()

		names := CandidateCachedHandlerNames(ctx, cfg, reg, bin)
		assert.Equal(t, []string{"github"}, names)
	})

	t.Run("mappedArtifactRefs prevents duplicate registration under backing ref name", func(t *testing.T) {
		cfg := &config.Config{
			Auth: config.GlobalAuthConfig{
				Handlers: map[string]config.HandlerConfig{
					"corp-auth": {Plugin: &config.HandlerPluginConfig{Ref: "aliased-artifact"}},
				},
			},
		}
		ctx := config.WithConfig(context.Background(), cfg)
		reg := auth.NewRegistry()
		names := CandidateCachedHandlerNames(ctx, cfg, reg, bin)
		assert.Contains(t, names, "corp-auth")
		assert.NotContains(t, names, "aliased-artifact")
	})

	t.Run("disableOfficialAuthHandlers excludes unpinned official but honors explicit config pin", func(t *testing.T) {
		cfg := &config.Config{
			Settings: config.Settings{DisableOfficialAuthHandlers: true},
		}
		officialReg := authofficial.NewRegistryFrom([]authofficial.AuthHandler{{Name: "github"}})
		ctx := authofficial.WithRegistry(config.WithConfig(context.Background(), cfg), officialReg)
		reg := auth.NewRegistry()
		names := CandidateCachedHandlerNames(ctx, cfg, reg, bin)
		assert.NotContains(t, names, "github")
		assert.Contains(t, names, "thirdparty")

		// Explicit config pin for an official name overrides DisableOfficialAuthHandlers when third-party is allowed.
		pinnedCfg := &config.Config{
			Settings: config.Settings{DisableOfficialAuthHandlers: true},
			Auth: config.GlobalAuthConfig{
				Handlers: map[string]config.HandlerConfig{
					"github": {Plugin: &config.HandlerPluginConfig{Ref: "custom-github"}},
				},
			},
		}
		pinnedCtx := authofficial.WithRegistry(config.WithConfig(context.Background(), pinnedCfg), officialReg)
		pinnedNames := DiscoverNames(pinnedCtx, Options{BinaryName: bin, AuthRegistry: reg})
		assert.Contains(t, pinnedNames, "github")
	})
}

func TestDiscoverNamesGetAndBuildDetailFromHandler(t *testing.T) {
	xdgRoot := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", filepath.Join(xdgRoot, "cache"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(xdgRoot, "data"))

	const bin = "mycli"
	pluginCache := plugin.NewCache(settings.PluginCacheDirFor(bin))
	binPath, err := pluginCache.Put(plugin.PluginCacheKey("cached-only", solution.PluginKindAuthHandler), "0.2.0", plugin.CurrentPlatform(), []byte("#!/bin/sh\nexit 1\n"))
	require.NoError(t, err)

	infoCache := plugin.NewAuthHandlerInfoCacheFor(bin, 0)
	require.NoError(t, infoCache.PutForBinary("cached-only", binPath, plugin.AuthHandlerInfo{
		Name:         "cached-only",
		DisplayName:  "Cached Only",
		Flows:        []auth.Flow{auth.FlowPAT},
		Capabilities: []auth.Capability{auth.CapHostname},
	}))

	// Empty name returns ErrNotFound.
	_, err = Get(nil, "", Options{BinaryName: bin}) //nolint:staticcheck // intentionally testing nil context fallback
	require.ErrorIs(t, err, ErrNotFound)

	// Standalone ScanPluginCache discovers cached-only in DiscoverNames, ListDetails, and Get.
	ctx := settings.IntoContext(context.Background(), &settings.Run{BinaryName: bin})
	officialReg := authofficial.NewRegistryFrom([]authofficial.AuthHandler{{Name: "entra"}})
	appCfg := &config.Config{
		Auth: config.GlobalAuthConfig{
			Handlers: map[string]config.HandlerConfig{
				"pinned-sso": {Plugin: &config.HandlerPluginConfig{Ref: "sso-plugin"}},
			},
		},
	}
	ctx = authofficial.WithRegistry(config.WithConfig(ctx, appCfg), officialReg)

	names := DiscoverNames(ctx, Options{ScanPluginCache: true})
	assert.Equal(t, []string{"cached-only", "entra", "pinned-sso"}, names)

	cachedDetail, err := Get(ctx, "cached-only", Options{ScanPluginCache: true})
	require.NoError(t, err)
	assert.Equal(t, "Cached Only", cachedDetail.DisplayName)
	assert.Equal(t, SourcePlugin, cachedDetail.Source)
	require.NotNil(t, cachedDetail.LoggedIn)
	assert.False(t, *cachedDetail.LoggedIn)

	pinnedDetail, err := Get(ctx, "pinned-sso", Options{})
	require.NoError(t, err)
	assert.Equal(t, SourceConfig, pinnedDetail.Source)
	assert.Equal(t, StatusAvailable, pinnedDetail.Status)
	require.NotNil(t, pinnedDetail.LoggedIn)
	assert.False(t, *pinnedDetail.LoggedIn)

	officialDetail, err := Get(ctx, "entra", Options{})
	require.NoError(t, err)
	assert.Equal(t, SourceCatalog, officialDetail.Source)
	assert.Equal(t, StatusAvailable, officialDetail.Status)
	require.NotNil(t, officialDetail.LoggedIn)
	assert.False(t, *officialDetail.LoggedIn)

	// BuildDetailFromHandler with checkLiveStatus=true vs false, and LazyAuthHandlerWrapper fallback.
	mock := auth.NewMockHandler("corp")
	mock.FlowsValue = []auth.Flow{auth.FlowInteractive}
	mock.SetAuthenticated(&auth.Claims{Email: "a@b.com"})

	dStatic := BuildDetailFromHandler(ctx, mock, false)
	assert.Nil(t, dStatic.LoggedIn)
	dLive := BuildDetailFromHandler(ctx, mock, true)
	require.NotNil(t, dLive.LoggedIn)
	assert.True(t, *dLive.LoggedIn)

	// LazyAuthHandlerWrapper pointing at non-executable stub: Get with checkLiveStatus=true
	// falls back to cached static metadata when Status fails to initialize the plugin.
	reg := auth.NewRegistry()
	lazy := plugin.NewLazyAuthHandlerWrapper(plugin.LazyAuthHandlerConfig{
		Name:    "cached-only",
		BinPath: binPath,
	})
	require.NoError(t, reg.Register(lazy))
	lazyDetail, err := Get(ctx, "cached-only", Options{AuthRegistry: reg, BinaryName: bin, InfoCache: infoCache})
	require.NoError(t, err)
	assert.Equal(t, "Cached Only", lazyDetail.DisplayName)
	assert.Equal(t, []string{"pat"}, lazyDetail.Flows)
	require.NotNil(t, lazyDetail.LoggedIn)
	assert.False(t, *lazyDetail.LoggedIn)
}

func TestGetAndCatalogOptIn_HighestSemverWins(t *testing.T) {
	xdgRoot := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", filepath.Join(xdgRoot, "cache"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(xdgRoot, "data"))

	const bin = "mycli"
	localCatDir := filepath.Join(xdgRoot, "data", bin, paths.CatalogDirName)
	localCat, err := catalog.NewLocalCatalogAt(localCatDir, logr.Discard())
	require.NoError(t, err)

	// Store versions out of semver order (1.0.0, then 1.2.0, then 1.1.0) to verify 1.2.0 wins.
	for _, ver := range []string{"1.0.0", "1.2.0", "1.1.0"} {
		_, err = localCat.Store(
			context.Background(),
			catalog.Reference{
				Kind:    catalog.ArtifactKindAuthHandler,
				Name:    "catalog-oidc",
				Version: semver.MustParse(ver),
			},
			[]byte("artifact-"+ver),
			nil,
			map[string]string{catalog.AnnotationTitle: "Catalog OIDC " + ver},
			false,
		)
		require.NoError(t, err)
	}

	reg := auth.NewRegistry()
	ctx := auth.WithRegistry(context.Background(), reg)

	// Without IncludeCatalog, catalog-oidc is absent.
	assert.Empty(t, List(ctx, Options{BinaryName: bin}))
	_, err = Get(ctx, "catalog-oidc", Options{BinaryName: bin})
	require.ErrorIs(t, err, ErrNotFound)

	// With IncludeCatalog, highest semver (1.2.0) surfaces.
	names := DiscoverNames(ctx, Options{BinaryName: bin, IncludeCatalog: true})
	assert.Equal(t, []string{"catalog-oidc"}, names)

	rows := List(ctx, Options{BinaryName: bin, IncludeCatalog: true})
	require.Len(t, rows, 1)
	assert.Equal(t, "catalog-oidc", rows[0].Name)
	assert.Equal(t, "Catalog OIDC 1.2.0", rows[0].DisplayName)
	assert.Equal(t, StatusAvailable, rows[0].Status)
	assert.Equal(t, SourceCatalog, rows[0].Source)
	assert.Equal(t, "1.2.0", rows[0].Version)

	detail, err := Get(ctx, "catalog-oidc", Options{BinaryName: bin, IncludeCatalog: true})
	require.NoError(t, err)
	assert.Equal(t, "Catalog OIDC 1.2.0", detail.DisplayName)
	assert.Equal(t, "1.2.0", detail.Version)
	assert.Equal(t, StatusAvailable, detail.Status)
	require.NotNil(t, detail.LoggedIn)
	assert.False(t, *detail.LoggedIn)
}

func TestCachedDiscovery_ExplicitBinaryNameWithoutContextSettings(t *testing.T) {
	xdgRoot := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", filepath.Join(xdgRoot, "cache"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(xdgRoot, "data"))

	const embedder = "mycli"

	// Put different versions in default ("scafctl") and embedder ("mycli") caches,
	// plus an embedder-only handler absent from "scafctl".
	defaultCache := plugin.NewCache(settings.PluginCacheDirFor(settings.CliBinaryName))
	_, err := defaultCache.Put(plugin.PluginCacheKey("shared-sso", solution.PluginKindAuthHandler), "9.9.9", plugin.CurrentPlatform(), []byte("wrong-binary"))
	require.NoError(t, err)

	embedderCache := plugin.NewCache(settings.PluginCacheDirFor(embedder))
	sharedPath, err := embedderCache.Put(plugin.PluginCacheKey("shared-sso", solution.PluginKindAuthHandler), "1.2.3", plugin.CurrentPlatform(), []byte("embedder-binary"))
	require.NoError(t, err)
	onlyPath, err := embedderCache.Put(plugin.PluginCacheKey("embedder-only", solution.PluginKindAuthHandler), "0.4.0", plugin.CurrentPlatform(), []byte("embedder-only-binary"))
	require.NoError(t, err)

	// Deliberately omit settings.IntoContext so context defaults to "scafctl".
	baseCtx := context.Background()
	reg := auth.NewRegistry()
	baseCtx = auth.WithRegistry(baseCtx, reg)

	registered := make(map[string]*plugin.LazyAuthHandlerWrapper)
	reg.SetDiscoveryFunc(NewCachedDiscoveryFunc(CachedDiscoveryConfig{
		Registry:    reg,
		BaseContext: func() context.Context { return baseCtx },
		BinaryName:  embedder,
		OnRegister: func(l *plugin.LazyAuthHandlerWrapper) {
			registered[l.Name()] = l
		},
	}))

	assert.Equal(t, []string{"embedder-only", "shared-sso"}, reg.ListContext(baseCtx))
	require.Contains(t, registered, "shared-sso")
	require.Contains(t, registered, "embedder-only")
	assert.Equal(t, sharedPath, registered["shared-sso"].BinPath())
	assert.Equal(t, "1.2.3", registered["shared-sso"].Version())
	assert.Equal(t, onlyPath, registered["embedder-only"].BinPath())
	assert.Equal(t, "0.4.0", registered["embedder-only"].Version())
}

func TestRegisteredHandler_BindsMetadataToWrapperBinaryAcrossCacheUpgrade(t *testing.T) {
	xdgRoot := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", filepath.Join(xdgRoot, "cache"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(xdgRoot, "data"))

	const bin = "mycli"
	pCache := plugin.NewCache(settings.PluginCacheDirFor(bin))
	cacheKey := plugin.PluginCacheKey("corp-sso", solution.PluginKindAuthHandler)

	v1Path, err := pCache.Put(cacheKey, "1.0.0", plugin.CurrentPlatform(), []byte("v1-binary-bytes"))
	require.NoError(t, err)

	infoCache := plugin.NewAuthHandlerInfoCacheFor(bin, 0)
	require.NoError(t, infoCache.PutForBinary("corp-sso", v1Path, plugin.AuthHandlerInfo{
		Name:         "corp-sso",
		DisplayName:  "Corp SSO v1",
		Flows:        []auth.Flow{auth.FlowDeviceCode},
		Capabilities: []auth.Capability{auth.CapHostname},
	}))

	ctx := settings.IntoContext(context.Background(), &settings.Run{BinaryName: bin})
	reg := auth.NewRegistry()
	ctx = auth.WithRegistry(ctx, reg)

	// Register a long-lived lazy wrapper backed by v1.0.0.
	lazyV1 := plugin.NewLazyAuthHandlerWrapper(plugin.LazyAuthHandlerConfig{
		Name:    "corp-sso",
		BinPath: v1Path,
		Version: "1.0.0",
	})
	require.NoError(t, reg.Register(lazyV1))

	// Install v2.0.0 into the on-disk plugin cache while the session still holds v1.
	v2Path, err := pCache.Put(cacheKey, "2.0.0", plugin.CurrentPlatform(), []byte("v2-binary-bytes-different-size"))
	require.NoError(t, err)

	// Listing the session's registered v1 handler still reports 1.0.0 and v1's metadata,
	// without binding v1's metadata to v2Path's fingerprint.
	details := ListDetails(ctx, Options{AuthRegistry: reg, BinaryName: bin, InfoCache: infoCache})
	require.Len(t, details, 1)
	assert.Equal(t, "1.0.0", details[0].Version)
	assert.Equal(t, "Corp SSO v1", details[0].DisplayName)
	assert.Equal(t, []string{"device_code"}, details[0].Flows)

	_, okForV2 := infoCache.GetForBinary("corp-sso", v2Path)
	assert.False(t, okForV2, "v1 wrapper metadata must never be bound to v2 binary fingerprint")

	// Also verify an initialized AuthHandlerWrapper with SetVersion("1.0.0") and nil client
	// never poisons v2Path in AuthHandlerInfoCache.
	regInit := auth.NewRegistry()
	aw := plugin.NewAuthHandlerWrapper(nil, plugin.AuthHandlerInfo{
		Name:        "corp-sso",
		DisplayName: "Corp SSO Active v1",
		Flows:       []auth.Flow{auth.FlowPAT},
	})
	aw.SetVersion("1.0.0")
	require.NoError(t, regInit.Register(aw))

	initDetails := ListDetails(ctx, Options{AuthRegistry: regInit, BinaryName: bin, InfoCache: infoCache})
	require.Len(t, initDetails, 1)
	assert.Equal(t, "1.0.0", initDetails[0].Version)
	assert.Equal(t, "Corp SSO Active v1", initDetails[0].DisplayName)

	_, okForV2AfterInit := infoCache.GetForBinary("corp-sso", v2Path)
	assert.False(t, okForV2AfterInit)
}

func TestCatalogBackedCachedBinary_VerifiesDigestBeforeExecution(t *testing.T) {
	xdgRoot := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", filepath.Join(xdgRoot, "cache"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(xdgRoot, "data"))

	const bin = "mycli"
	localCat, err := catalog.NewLocalCatalog(logr.Discard())
	require.NoError(t, err)

	validPayload := []byte("trusted-local-build-payload")
	_, err = localCat.StoreMultiPlatform(
		context.Background(),
		catalog.Reference{
			Kind:    catalog.ArtifactKindAuthHandler,
			Name:    "verified-idp",
			Version: semver.MustParse("1.0.0"),
		},
		[]catalog.PlatformBinary{{Platform: plugin.CurrentPlatform(), Data: validPayload}},
		nil,
		false,
	)
	require.NoError(t, err)

	localHash := catalogindex.FromCatalogs([]catalog.Catalog{localCat}).All()[0].RegistryHash()
	pCache := plugin.NewCache(settings.PluginCacheDirFor(bin))
	cacheKey := plugin.PluginCacheKey("verified-idp", solution.PluginKindAuthHandler)

	// Place a modified binary in the catalog-indexed cache slot so its SHA-256
	// diverges from the trusted digest recorded in the local catalog.
	tamperedPath, err := pCache.Put(cacheKey, "1.0.0", plugin.CurrentPlatform(), []byte("tampered-payload"), plugin.WithRegistryHash(localHash))
	require.NoError(t, err)

	ctx := settings.IntoContext(context.Background(), &settings.Run{BinaryName: bin})
	reg := auth.NewRegistry()
	ctx = auth.WithRegistry(ctx, reg)

	var lazy *plugin.LazyAuthHandlerWrapper
	reg.SetDiscoveryFunc(NewCachedDiscoveryFunc(CachedDiscoveryConfig{
		Registry:    reg,
		BaseContext: func() context.Context { return ctx },
		BinaryName:  bin,
		OnRegister: func(l *plugin.LazyAuthHandlerWrapper) {
			lazy = l
		},
	}))

	// 1. Offline discovery succeeds without verifying or starting any subprocess.
	assert.Equal(t, []string{"verified-idp"}, reg.ListContext(ctx))
	require.NotNil(t, lazy)
	assert.False(t, lazy.IsInitialized())

	// 2. Cold metadata probe (both via registered lazy wrapper and standalone ScanPluginCache)
	// verifies digest before spawning any subprocess and skips probing the tampered binary.
	emptyInfoCache := plugin.NewAuthHandlerInfoCache(t.TempDir(), 0)
	coldDetails := ListDetails(ctx, Options{AuthRegistry: reg, BinaryName: bin, InfoCache: emptyInfoCache})
	require.Len(t, coldDetails, 1)
	assert.Equal(t, "verified-idp", coldDetails[0].DisplayName)
	assert.Empty(t, coldDetails[0].Flows)

	scanDetails := ListDetails(ctx, Options{AuthRegistry: auth.NewRegistry(), BinaryName: bin, InfoCache: emptyInfoCache, ScanPluginCache: true})
	require.Len(t, scanDetails, 1)
	assert.Empty(t, scanDetails[0].Flows)

	// 3. Lazy initialization rejects the tampered binary with a digest mismatch before starting any subprocess.
	_, statusErr := lazy.Status(ctx)
	require.Error(t, statusErr)
	assert.Contains(t, statusErr.Error(), "digest mismatch")
	assert.False(t, lazy.IsInitialized())

	// 4. Warm metadata read serves cached static metadata without touching catalog digest verification.
	warmInfoCache := plugin.NewAuthHandlerInfoCache(t.TempDir(), 0)
	require.NoError(t, warmInfoCache.PutForBinary("verified-idp", tamperedPath, plugin.AuthHandlerInfo{
		Name:        "verified-idp",
		DisplayName: "Warm Cached IDP",
		Flows:       []auth.Flow{auth.FlowInteractive},
	}))
	warmDetails := ListDetails(ctx, Options{AuthRegistry: reg, BinaryName: bin, InfoCache: warmInfoCache})
	require.Len(t, warmDetails, 1)
	assert.Equal(t, "Warm Cached IDP", warmDetails[0].DisplayName)
	assert.Equal(t, []string{"interactive"}, warmDetails[0].Flows)

	// 5. Restoring the untampered unsigned local-catalog payload satisfies VerifyBinary
	// under the default advisory signature policy for unsigned local builds.
	_, err = pCache.Put(cacheKey, "1.0.0", plugin.CurrentPlatform(), validPayload, plugin.WithRegistryHash(localHash))
	require.NoError(t, err)
	regValid := auth.NewRegistry()
	ctxValid := auth.WithRegistry(ctx, regValid)
	var validLazy *plugin.LazyAuthHandlerWrapper
	regValid.SetDiscoveryFunc(NewCachedDiscoveryFunc(CachedDiscoveryConfig{
		Registry:    regValid,
		BaseContext: func() context.Context { return ctxValid },
		BinaryName:  bin,
		OnRegister: func(l *plugin.LazyAuthHandlerWrapper) {
			validLazy = l
		},
	}))
	assert.Equal(t, []string{"verified-idp"}, regValid.ListContext(ctxValid))
	require.NotNil(t, validLazy)
	require.NoError(t, validLazy.VerifyBinary(ctxValid))

	// 6. Replacing the cached binary after an earlier probe/verification still fails
	// closed when the lazy wrapper later attempts to start the subprocess.
	_, err = pCache.Put(cacheKey, "1.0.0", plugin.CurrentPlatform(), []byte("tampered-after-probe"), plugin.WithRegistryHash(localHash))
	require.NoError(t, err)
	_, postProbeErr := validLazy.Status(ctxValid)
	require.Error(t, postProbeErr)
	assert.Contains(t, postProbeErr.Error(), "digest mismatch")
	assert.False(t, validLazy.IsInitialized())
}

func TestInvalidDottedPluginHandlerKey_RejectedWithoutSuppressingMappedArtifact(t *testing.T) {
	xdgRoot := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", filepath.Join(xdgRoot, "cache"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(xdgRoot, "data"))

	const bin = "mycli"
	pCache := plugin.NewCache(settings.PluginCacheDirFor(bin))
	_, err := pCache.Put(
		plugin.PluginCacheKey("vault-auth", solution.PluginKindAuthHandler),
		"1.0.0",
		plugin.CurrentPlatform(),
		[]byte("cached-vault-auth"),
	)
	require.NoError(t, err)

	// Dotted plugin handler keys violate WithSecretScope's dot-free namespace
	// boundary and must neither appear as config-pinned handlers nor suppress
	// discovery of a valid cached artifact referenced via plugin.ref.
	appCfg := &config.Config{
		Auth: config.GlobalAuthConfig{
			Handlers: map[string]config.HandlerConfig{
				"vault.sso": {
					Plugin: &config.HandlerPluginConfig{Ref: "vault-auth", Version: "^1.0.0"},
				},
			},
		},
	}

	reg := auth.NewRegistry()
	ctx := settings.IntoContext(context.Background(), &settings.Run{BinaryName: bin})
	ctx = config.WithConfig(auth.WithRegistry(ctx, reg), appCfg)
	reg.SetDiscoveryFunc(NewCachedDiscoveryFunc(CachedDiscoveryConfig{
		Registry:    reg,
		BaseContext: func() context.Context { return ctx },
		BinaryName:  bin,
	}))

	assert.Equal(t, []string{"vault-auth"}, DiscoverNames(ctx, Options{AuthRegistry: reg, BinaryName: bin}))
	_, err = Get(ctx, "vault.sso", Options{AuthRegistry: reg, BinaryName: bin})
	require.ErrorIs(t, err, ErrNotFound)
}

func TestRegisteredHandler_SkipsPersistenceWhenSamePathBinaryReplaced(t *testing.T) {
	xdgRoot := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", filepath.Join(xdgRoot, "cache"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(xdgRoot, "data"))

	const bin = "mycli"
	pCache := plugin.NewCache(settings.PluginCacheDirFor(bin))
	cacheKey := plugin.PluginCacheKey("corp-sso", solution.PluginKindAuthHandler)
	binPath, err := pCache.Put(cacheKey, "1.0.0", plugin.CurrentPlatform(), []byte("initial-1.0.0"))
	require.NoError(t, err)

	origFP, ok := plugin.StatBinaryFingerprint(binPath)
	require.True(t, ok)

	// Simulate an initialized wrapper started from initial-1.0.0.
	aw := plugin.NewAuthHandlerWrapper(nil, plugin.AuthHandlerInfo{
		Name:        "corp-sso",
		DisplayName: "Corp SSO Old Build",
		Flows:       []auth.Flow{auth.FlowPAT},
	})
	aw.SetVersion("1.0.0")
	aw.SetBinaryFingerprint(origFP)
	reg := auth.NewRegistry()
	require.NoError(t, reg.Register(aw))

	// Replace the binary at the same path and version while the wrapper remains active.
	replacedPath, err := pCache.Put(cacheKey, "1.0.0", plugin.CurrentPlatform(), []byte("rebuilt-1.0.0-with-new-size"))
	require.NoError(t, err)
	require.Equal(t, binPath, replacedPath)

	infoCache := plugin.NewAuthHandlerInfoCache(t.TempDir(), 0)
	ctx := settings.IntoContext(context.Background(), &settings.Run{BinaryName: bin})
	details := ListDetails(ctx, Options{AuthRegistry: reg, BinaryName: bin, InfoCache: infoCache})
	require.Len(t, details, 1)
	assert.Equal(t, "Corp SSO Old Build", details[0].DisplayName)

	_, warmHit := infoCache.GetForBinary("corp-sso", replacedPath)
	assert.False(t, warmHit, "stale metadata from old initialized wrapper must not be bound to replaced binary fingerprint")
}

func BenchmarkListDetails(b *testing.B) {
	reg := auth.NewRegistry()
	mock := auth.NewMockHandler("entra")
	mock.DisplayNameValue = "Microsoft Entra ID"
	mock.FlowsValue = []auth.Flow{auth.FlowDeviceCode}
	_ = reg.Register(mock)
	officialReg := authofficial.NewRegistry()
	ctx := authofficial.WithRegistry(auth.WithRegistry(context.Background(), reg), officialReg)

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_ = ListDetails(ctx, Options{BinaryName: "scafctl"})
	}
}

func TestAuthHandlerRemoteCatalogs_IncludesNonDefaultConfiguredCatalogsInResolutionOrder(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{
		Catalogs: []config.CatalogConfig{
			{Name: "primary", Type: config.CatalogTypeOCI, URL: "oci://reg.example.com/primary"},
			{Name: "solutions-only", Type: config.CatalogTypeOCI, URL: "oci://reg.example.com/slns", ArtifactKinds: []string{"solution"}},
			{Name: "secondary-auth", Type: config.CatalogTypeOCI, URL: "oci://reg.example.com/auth", ArtifactKinds: []string{"auth-handler"}},
			{Name: config.CatalogNameOfficial, Type: config.CatalogTypeOCI, URL: "oci://ghcr.io/oakwood-commons"},
		},
	}
	cfg.Settings.DefaultCatalog = "primary"

	got := authHandlerRemoteCatalogs(cfg)
	require.Len(t, got, 3)
	assert.Equal(t, "primary", got[0].Name)
	assert.Equal(t, "secondary-auth", got[1].Name)
	assert.Equal(t, config.CatalogNameOfficial, got[2].Name)

	cfg.Settings.DisableOfficialCatalog = true
	gotNoOfficial := authHandlerRemoteCatalogs(cfg)
	require.Len(t, gotNoOfficial, 2)
	assert.Equal(t, "primary", gotNoOfficial[0].Name)
	assert.Equal(t, "secondary-auth", gotNoOfficial[1].Name)
}

func TestIncludeCatalog_ExplicitBinaryNameOverridesContextSettingsForRemoteCredentials(t *testing.T) {
	zkeyring.MockInitWithError(zkeyring.ErrUnsupportedPlatform)
	t.Cleanup(zkeyring.MockRestore)

	xdgRoot := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(xdgRoot, "config"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(xdgRoot, "cache"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(xdgRoot, "data"))
	t.Setenv("DOCKER_CONFIG", filepath.Join(xdgRoot, "empty-docker"))
	t.Setenv("HOME", filepath.Join(xdgRoot, "home"))
	t.Setenv("USERPROFILE", filepath.Join(xdgRoot, "home"))
	t.Setenv("XDG_RUNTIME_DIR", filepath.Join(xdgRoot, "runtime"))
	t.Setenv("SCAFCTL_REGISTRY_USERNAME", "")
	t.Setenv("SCAFCTL_REGISTRY_PASSWORD", "")

	scafctlKey := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{1}, 32))
	mycliKey := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{2}, 32))
	t.Setenv("SCAFCTL_SECRET_KEY", scafctlKey)
	t.Setenv("SCAFCTL_REQUIRE_SECURE_KEYRING", "false")
	t.Setenv("MYCLI_SECRET_KEY", mycliKey)
	t.Setenv("MYCLI_REQUIRE_SECURE_KEYRING", "false")

	var host string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/token" {
			user, pass, ok := r.BasicAuth()
			if !ok || user != "mycli-user" || pass != "mycli-secret" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]string{"token": "valid-mycli-token"})
			return
		}
		if r.Header.Get("Authorization") != "Bearer valid-mycli-token" {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Www-Authenticate", `Bearer realm="https://`+host+`/token",service="registry"`)
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"errors":[{"code":"UNAUTHORIZED","message":"authentication required"}]}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v2/_catalog":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"repositories": []string{"org/auth-handlers/remote-sso"},
			})
		case "/v2/org/auth-handlers/remote-sso/tags/list":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"name": "org/auth-handlers/remote-sso",
				"tags": []string{"1.4.0"},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	host = strings.TrimPrefix(srv.URL, "https://")

	// Seed wrong credentials under "scafctl" (using a root-style auto-scoped store)
	// and valid credentials under "mycli": plaintext registries.json for the
	// ephemeral host:port server and encrypted secrets for a portless registry host.
	scafctlAutoStore, err := secrets.New(
		secrets.WithBinaryName("scafctl"),
		secrets.WithOrphanCleanup(true),
		secrets.WithAutoScoped(true),
	)
	require.NoError(t, err)

	scafctlPlain := catalog.NewNativeCredentialStoreFor("scafctl", nil)
	require.NoError(t, scafctlPlain.SetCredential(host, "scafctl-user", "wrong-secret", ""))

	mycliPlain := catalog.NewNativeCredentialStoreFor("mycli", nil)
	require.NoError(t, mycliPlain.SetCredential(host, "mycli-user", "mycli-secret", ""))

	scafctlEncrypted := catalog.NewNativeCredentialStoreFor("scafctl", scafctlAutoStore)
	require.NoError(t, scafctlEncrypted.SetCredential("reg.example.test", "scafctl-enc-user", "wrong-enc-secret", ""))

	mycliEncrypted, err := catalog.ResolveNativeCredentialStoreForWrite(context.Background(), "mycli")
	require.NoError(t, err)
	require.NoError(t, mycliEncrypted.SetCredential("reg.example.test", "mycli-enc-user", "mycli-enc-secret", ""))

	appCfg := &config.Config{
		Settings: config.Settings{DisableOfficialCatalog: true},
		Catalogs: []config.CatalogConfig{
			{
				Name:          "embedder-remote",
				Type:          config.CatalogTypeOCI,
				URL:           "oci://" + host + "/org",
				Insecure:      true,
				ArtifactKinds: []string{"auth-handler"},
			},
		},
	}

	// Context carries nonempty "scafctl" settings and an auto-scoped "scafctl"
	// secret store while Options.BinaryName explicitly requests "mycli" discovery.
	ctx := settings.IntoContext(context.Background(), &settings.Run{BinaryName: "scafctl"})
	ctx = secrets.WithStore(ctx, scafctlAutoStore)
	ctx = config.WithConfig(ctx, appCfg)

	names := DiscoverNames(ctx, Options{BinaryName: "mycli", IncludeCatalog: true})
	assert.Equal(t, []string{"remote-sso"}, names)

	rows := List(ctx, Options{BinaryName: "mycli", IncludeCatalog: true})
	require.Len(t, rows, 1)
	assert.Equal(t, "remote-sso", rows[0].Name)
	assert.Equal(t, "1.4.0", rows[0].Version)
	assert.Contains(t, rows[0].Hint, "mycli plugins install remote-sso")

	// Verify encrypted secret lookup also resolves "mycli" secrets rather than
	// reading from the auto-scoped "scafctl" store in ctx.
	sCopy := settings.Run{BinaryName: "mycli"}
	credCtx := settings.IntoContext(ctx, &sCopy)
	cs, err := catalog.NewCredentialStoreFromContext(credCtx, logr.Discard())
	require.NoError(t, err)
	encCred, err := cs.Credential(credCtx, "reg.example.test")
	require.NoError(t, err)
	assert.Equal(t, "mycli-enc-user", encCred.Username)
	assert.Equal(t, "mycli-enc-secret", encCred.Password)
}
