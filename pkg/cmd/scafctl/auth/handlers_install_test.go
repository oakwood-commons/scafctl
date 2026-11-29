// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package auth

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/Masterminds/semver/v3"
	"github.com/go-logr/logr"
	authpkg "github.com/oakwood-commons/scafctl/pkg/auth"
	authofficial "github.com/oakwood-commons/scafctl/pkg/auth/official"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/catalog/catalogindex"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCommandHandlersInstall_ThirdPartyDisabledNoOfficial(t *testing.T) {
	ctx, buf := newTestContext(t)
	// Third-party catalog resolution disabled: a non-official (bare) name
	// cannot be resolved and install is rejected by policy.
	ctx = config.WithConfig(ctx, &config.Config{
		Settings: config.Settings{DisableThirdPartyAuthHandlers: true},
	})

	cliParams := settings.NewCliParams()
	ioStreams := terminal.NewIOStreams(nil, buf, buf, false)

	cmd := commandHandlersInstall(cliParams, ioStreams)
	cmd.SetContext(ctx)
	cmd.SetArgs([]string{"notarealhandler"})

	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "notarealhandler")
	assert.Contains(t, err.Error(), "disabled")
}

func TestCommandHandlersInstall_UnknownHandler(t *testing.T) {
	ctx, buf := newTestContext(t)

	officialReg := authofficial.NewRegistryFrom([]authofficial.AuthHandler{
		{Name: "github", CatalogRef: "github"},
	})
	ctx = authofficial.WithRegistry(ctx, officialReg)
	// With third-party resolution disabled, a non-official name is rejected
	// before any catalog fetch.
	ctx = config.WithConfig(ctx, &config.Config{
		Settings: config.Settings{DisableThirdPartyAuthHandlers: true},
	})

	cliParams := settings.NewCliParams()
	ioStreams := terminal.NewIOStreams(nil, buf, buf, false)

	cmd := commandHandlersInstall(cliParams, ioStreams)
	cmd.SetContext(ctx)
	cmd.SetArgs([]string{"nonexistent"})

	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "nonexistent")
	assert.Contains(t, err.Error(), "disabled")
}

func TestCommandHandlersInstall_AlreadyCached(t *testing.T) {
	ctx, buf := newTestContext(t)

	officialReg := authofficial.NewRegistryFrom([]authofficial.AuthHandler{
		{Name: "github", CatalogRef: "github"},
	})
	ctx = authofficial.WithRegistry(ctx, officialReg)

	xdgCache := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", xdgCache)

	cliParams := settings.NewCliParams()
	cliParams.BinaryName = "testcli"

	// Create the binary at the exact path the cache will look for:
	// $XDG_CACHE_HOME/testcli/plugins/<cacheName>/<version>/<platformCacheKey>/<cacheName>
	cacheName := plugin.PluginCacheKey("github", solution.PluginKindAuthHandler)
	platform := plugin.CurrentPlatform()
	binDir := filepath.Join(xdgCache, "testcli", "plugins", cacheName, "1.0.0", plugin.PlatformCacheKey(platform))
	require.NoError(t, os.MkdirAll(binDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(binDir, cacheName), []byte("fake"), 0o755))

	ioStreams := terminal.NewIOStreams(nil, buf, buf, false)

	cmd := commandHandlersInstall(cliParams, ioStreams)
	cmd.SetContext(ctx)
	cmd.SetArgs([]string{"github"})

	err := cmd.Execute()
	require.NoError(t, err)
	assert.Contains(t, buf.String(), "already cached")
}

func TestCommandHandlersInstall_RequiresExactlyOneArg(t *testing.T) {
	ctx, buf := newTestContext(t)

	cliParams := settings.NewCliParams()
	ioStreams := terminal.NewIOStreams(nil, buf, buf, false)

	cmd := commandHandlersInstall(cliParams, ioStreams)
	cmd.SetContext(ctx)
	cmd.SetArgs([]string{})

	err := cmd.Execute()
	require.Error(t, err)
}

func TestCommandHandlersInstall_ForceBypassesCache(t *testing.T) {
	ctx, buf := newTestContext(t)

	officialReg := authofficial.NewRegistryFrom([]authofficial.AuthHandler{
		{Name: "github", CatalogRef: "github"},
	})
	ctx = authofficial.WithRegistry(ctx, officialReg)

	// Set up a cached binary.
	xdgCache := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", xdgCache)

	cliParams := settings.NewCliParams()
	cliParams.BinaryName = "testcli"

	cacheName := plugin.PluginCacheKey("github", solution.PluginKindAuthHandler)
	platform := plugin.CurrentPlatform()
	binDir := filepath.Join(xdgCache, "testcli", "plugins", cacheName, "1.0.0", plugin.PlatformCacheKey(platform))
	require.NoError(t, os.MkdirAll(binDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(binDir, cacheName), []byte("fake"), 0o755))

	ioStreams := terminal.NewIOStreams(nil, buf, buf, false)

	cmd := commandHandlersInstall(cliParams, ioStreams)
	cmd.SetContext(ctx)
	cmd.SetArgs([]string{"github", "--force"})

	// --force bypasses cache and attempts to download, which fails without
	// a real catalog, but we verify it doesn't short-circuit at cache check.
	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "downloading auth handler")
	assert.Contains(t, buf.String(), "Fetching latest")
}

func TestCommandHandlersInstall_ValidArgsFunction(t *testing.T) {
	ctx, buf := newTestContext(t)

	officialReg := authofficial.NewRegistryFrom([]authofficial.AuthHandler{
		{Name: "github", CatalogRef: "github"},
		{Name: "entra", CatalogRef: "entra"},
	})
	ctx = authofficial.WithRegistry(ctx, officialReg)

	cliParams := settings.NewCliParams()
	ioStreams := terminal.NewIOStreams(nil, buf, buf, false)

	cmd := commandHandlersInstall(cliParams, ioStreams)
	cmd.SetContext(ctx)

	// ValidArgsFunction should return available handler names.
	completions, directive := cmd.ValidArgsFunction(cmd, []string{}, "")
	assert.Contains(t, completions, "github")
	assert.Contains(t, completions, "entra")
	assert.Equal(t, cobra.ShellCompDirectiveNoFileComp, directive)

	// After arg is provided, no further completions should be offered.
	completions, directive = cmd.ValidArgsFunction(cmd, []string{"github"}, "")
	assert.Nil(t, completions)
	assert.Equal(t, cobra.ShellCompDirectiveNoFileComp, directive)
}

func TestRemoveAuthHandler_NotCached(t *testing.T) {
	ctx, _ := newTestContext(t)

	cliParams := settings.NewCliParams()
	cache := plugin.NewCache(t.TempDir())

	err := removeAuthHandler(ctx, "github", cliParams, cache)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not installed")
}

func TestRemoveAuthHandler_RemovesCachedHandler(t *testing.T) {
	ctx, buf := newTestContext(t)

	cacheDir := t.TempDir()
	cache := plugin.NewCache(cacheDir)

	// Create the expected directory structure for an auth handler.
	handlerDir := filepath.Join(cacheDir, "auth-handler-github", "1.0.0", "darwin-arm64")
	require.NoError(t, os.MkdirAll(handlerDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(handlerDir, "auth-handler-github"), []byte("fake-binary"), 0o755))

	cliParams := settings.NewCliParams()

	err := removeAuthHandler(ctx, "github", cliParams, cache)
	require.NoError(t, err)
	assert.Contains(t, buf.String(), "removed from cache")

	// Verify the directory was actually removed.
	_, err = os.Stat(filepath.Join(cacheDir, "auth-handler-github"))
	assert.True(t, os.IsNotExist(err))
}

func TestRemoveAuthHandler_RequiresExactlyOneArg(t *testing.T) {
	ctx, buf := newTestContext(t)

	cliParams := settings.NewCliParams()
	ioStreams := terminal.NewIOStreams(nil, buf, buf, false)

	cmd := commandHandlersRemove(cliParams, ioStreams)
	cmd.SetContext(ctx)
	cmd.SetArgs([]string{})

	err := cmd.Execute()
	require.Error(t, err)
}

func TestRemoveAuthHandler_ValidArgsFunction(t *testing.T) {
	ctx, buf := newTestContext(t)

	officialReg := authofficial.NewRegistryFrom([]authofficial.AuthHandler{
		{Name: "github", CatalogRef: "github"},
	})
	ctx = authofficial.WithRegistry(ctx, officialReg)

	cliParams := settings.NewCliParams()
	ioStreams := terminal.NewIOStreams(nil, buf, buf, false)

	cmd := commandHandlersRemove(cliParams, ioStreams)
	cmd.SetContext(ctx)

	// No args yet — should offer completions.
	completions, directive := cmd.ValidArgsFunction(cmd, []string{}, "")
	assert.Contains(t, completions, "github")
	assert.Equal(t, cobra.ShellCompDirectiveNoFileComp, directive)

	// After arg provided — no further completions.
	completions, directive = cmd.ValidArgsFunction(cmd, []string{"github"}, "")
	assert.Nil(t, completions)
	assert.Equal(t, cobra.ShellCompDirectiveNoFileComp, directive)
}

func TestRemoveAuthHandler_ShowsLogoutHint(t *testing.T) {
	ctx, buf := newTestContext(t)

	cacheDir := t.TempDir()
	cache := plugin.NewCache(cacheDir)

	handlerDir := filepath.Join(cacheDir, "auth-handler-entra", "2.0.0", "darwin-arm64")
	require.NoError(t, os.MkdirAll(handlerDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(handlerDir, "auth-handler-entra"), []byte("fake"), 0o755))

	cliParams := settings.NewCliParams()

	err := removeAuthHandler(ctx, "entra", cliParams, cache)
	require.NoError(t, err)

	output := buf.String()
	assert.Contains(t, output, "removed from cache")
	assert.Contains(t, output, "auth logout entra")
}

func TestRemoveAuthHandler_PathTraversal(t *testing.T) {
	ctx, _ := newTestContext(t)
	cliParams := settings.NewCliParams()
	cache := plugin.NewCache(t.TempDir())

	tests := []struct {
		name    string
		handler string
	}{
		{name: "dot-dot", handler: "../../../etc"},
		{name: "slash", handler: "foo/bar"},
		{name: "backslash", handler: `foo\bar`},
		{name: "single-dot", handler: "."},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := removeAuthHandler(ctx, tt.handler, cliParams, cache)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "invalid auth handler name")
		})
	}
}

func TestAuthInstallClientOpts(t *testing.T) {
	t.Parallel()

	assert.False(t, plugin.DebugLoggingEnabled(authInstallClientOpts(nil)...))

	tests := []struct {
		level     string
		wantDebug bool
	}{
		{level: "none", wantDebug: false},
		{level: "info", wantDebug: false},
		{level: "0", wantDebug: false},
		{level: "debug", wantDebug: true},
		{level: "trace", wantDebug: true},
		{level: "1", wantDebug: true},
	}
	for _, tc := range tests {
		t.Run(tc.level, func(t *testing.T) {
			t.Parallel()
			params := settings.NewCliParams()
			params.MinLogLevel = tc.level
			assert.Equal(t, tc.wantDebug, plugin.DebugLoggingEnabled(authInstallClientOpts(params)...))
		})
	}
}

func TestCommandHandlersInstall_ForceUpgradeProbesFetchedBinaryDirectly(t *testing.T) {
	xdgRoot := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", filepath.Join(xdgRoot, "cache"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(xdgRoot, "data"))

	const bin = "testcli"
	localCat, err := catalog.NewLocalCatalog(logr.Discard())
	require.NoError(t, err)

	v2Payload := []byte("fetched-v2-binary-payload")
	_, err = localCat.StoreMultiPlatform(
		context.Background(),
		catalog.Reference{
			Kind:    catalog.ArtifactKindAuthHandler,
			Name:    "github",
			Version: semver.MustParse("2.0.0"),
		},
		[]catalog.PlatformBinary{{Platform: plugin.CurrentPlatform(), Data: v2Payload}},
		nil,
		false,
	)
	require.NoError(t, err)

	// Seed v1 in cache AND register an old v1 handler in authReg to simulate a
	// startup-registered lazy wrapper present during `auth handlers install github --force`.
	pCache := plugin.NewCache(settings.PluginCacheDirFor(bin))
	_, err = pCache.Put(plugin.PluginCacheKey("github", solution.PluginKindAuthHandler), "1.0.0", plugin.CurrentPlatform(), []byte("old-v1"))
	require.NoError(t, err)

	oldWrapper := authpkg.NewMockHandler("github")
	oldWrapper.DisplayNameValue = "Stale GitHub v1"
	oldWrapper.FlowsValue = []authpkg.Flow{authpkg.FlowPAT}
	authReg := authpkg.NewRegistry()
	require.NoError(t, authReg.Register(oldWrapper))

	var probedPath string
	origProbe := probeInstalledAuthHandlerInfo
	probeInstalledAuthHandlerInfo = func(_ context.Context, binaryPath, handlerName string, _ ...plugin.ClientOption) (*plugin.AuthHandlerInfo, error) {
		probedPath = binaryPath
		return &plugin.AuthHandlerInfo{
			Name:         handlerName,
			DisplayName:  "GitHub v2 OAuth",
			Flows:        []authpkg.Flow{authpkg.FlowDeviceCode, authpkg.FlowInteractive},
			Capabilities: []authpkg.Capability{authpkg.CapHostname, authpkg.CapScopesOnLogin},
		}, nil
	}
	t.Cleanup(func() { probeInstalledAuthHandlerInfo = origProbe })

	ctx, buf := newTestContext(t)
	officialReg := authofficial.NewRegistryFrom([]authofficial.AuthHandler{{Name: "github", CatalogRef: "github"}})
	ctx = authofficial.WithRegistry(authpkg.WithRegistry(ctx, authReg), officialReg)
	ctx = config.WithConfig(ctx, &config.Config{
		Settings: config.Settings{DisableOfficialCatalog: true},
	})

	cliParams := settings.NewCliParams()
	cliParams.BinaryName = bin
	ioStreams := terminal.NewIOStreams(nil, buf, buf, false)

	cmd := commandHandlersInstall(cliParams, ioStreams)
	cmd.SetContext(ctx)
	cmd.SetArgs([]string{"github", "--force"})
	require.NoError(t, cmd.Execute())

	require.NotEmpty(t, probedPath)
	assert.Contains(t, probedPath, "2.0.0")

	cachedInfo, ok := plugin.NewAuthHandlerInfoCacheFor(bin, 0).GetForBinary("github", probedPath)
	require.True(t, ok)
	assert.Equal(t, "GitHub v2 OAuth", cachedInfo.DisplayName)
	assert.Equal(t, []authpkg.Flow{authpkg.FlowDeviceCode, authpkg.FlowInteractive}, cachedInfo.Flows)
	assert.Equal(t, []authpkg.Capability{authpkg.CapHostname, authpkg.CapScopesOnLogin}, cachedInfo.Capabilities)
}

func TestCommandHandlersInstall_VerifiesCatalogBackedCacheHitBeforeProbing(t *testing.T) {
	xdgRoot := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", filepath.Join(xdgRoot, "cache"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(xdgRoot, "data"))

	const bin = "testcli"
	appCfg := &config.Config{
		Settings: config.Settings{DisableOfficialCatalog: true},
		Catalogs: []config.CatalogConfig{
			{
				Name: "corp-remote",
				Type: "oci",
				URL:  "oci://127.0.0.1:1/scafctl",
			},
		},
		Auth: config.GlobalAuthConfig{
			Handlers: map[string]config.HandlerConfig{
				"corp-vault": {
					Plugin: &config.HandlerPluginConfig{Ref: "vault-auth", Version: "^1.0.0"},
				},
			},
		},
	}

	// Cache an unverified binary under the remote catalog's registry hash and the
	// artifact's cache key ("auth-handler-vault-auth") while installing via
	// config-pinned handler name "corp-vault" so FetchPlugins returns a
	// catalog-backed cache hit with an empty Digest.
	remoteHash := catalogindex.FromConfig(appCfg).All()[0].RegistryHash()
	pCache := plugin.NewCache(settings.PluginCacheDirFor(bin))
	_, err := pCache.Put(
		plugin.PluginCacheKey("vault-auth", solution.PluginKindAuthHandler),
		"1.0.0",
		plugin.CurrentPlatform(),
		[]byte("unverified-cached-vault-binary"),
		plugin.WithRegistryHash(remoteHash),
	)
	require.NoError(t, err)

	probeCalled := false
	origProbe := probeInstalledAuthHandlerInfo
	probeInstalledAuthHandlerInfo = func(_ context.Context, _, _ string, _ ...plugin.ClientOption) (*plugin.AuthHandlerInfo, error) {
		probeCalled = true
		return nil, nil
	}
	t.Cleanup(func() { probeInstalledAuthHandlerInfo = origProbe })

	ctx, buf := newTestContext(t)
	ctx = config.WithConfig(ctx, appCfg)

	cliParams := settings.NewCliParams()
	cliParams.BinaryName = bin
	ioStreams := terminal.NewIOStreams(nil, buf, buf, false)

	cmd := commandHandlersInstall(cliParams, ioStreams)
	cmd.SetContext(ctx)
	cmd.SetArgs([]string{"corp-vault"})

	execErr := cmd.Execute()
	require.Error(t, execErr)
	assert.Contains(t, execErr.Error(), "verifying cached auth handler")
	assert.False(t, probeCalled, "unverified catalog-backed cache hit must never be executed by metadata probe")
}
