// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package authhandler

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/Masterminds/semver/v3"
	"github.com/go-logr/logr"
	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/auth"
	customoauth2 "github.com/oakwood-commons/scafctl/pkg/auth/oauth2"
	authofficial "github.com/oakwood-commons/scafctl/pkg/auth/official"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/secrets"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newTestCmdContext(t *testing.T, binName string) (context.Context, *terminal.IOStreams, *bytes.Buffer, *bytes.Buffer) {
	t.Helper()
	var outBuf, errBuf bytes.Buffer
	cliParams := settings.NewCliParams()
	cliParams.NoColor = true
	if binName != "" {
		cliParams.BinaryName = binName
	}
	ios := terminal.NewIOStreams(nil, &outBuf, &errBuf, false)
	w := writer.New(ios, cliParams)
	ctx := writer.WithWriter(context.Background(), w)
	ctx = logger.WithLogger(ctx, logger.GetNoopLogger())
	ctx = settings.IntoContext(ctx, cliParams)
	return ctx, ios, &outBuf, &errBuf
}

func TestDisplaySchemas_ValidAndParseable(t *testing.T) {
	t.Parallel()

	assert.True(t, json.Valid(authHandlerDisplaySchema))
	hints, ds, err := tui.ParseSchemaWithDisplay(authHandlerDisplaySchema)
	require.NoError(t, err)
	assert.NotNil(t, hints)
	assert.NotNil(t, ds)

	assert.True(t, json.Valid(authHandlerDetailSchema))
	detailHints, detailDS, err := tui.ParseSchemaWithDisplay(authHandlerDetailSchema)
	require.NoError(t, err)
	assert.NotNil(t, detailHints)
	assert.NotNil(t, detailDS)
}

func TestCommandAuthHandler_StructureAndCompletion(t *testing.T) {
	xdgRoot := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", filepath.Join(xdgRoot, "cache"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(xdgRoot, "data"))

	ctx, ios, _, _ := newTestCmdContext(t, "scafctl")
	reg := auth.NewRegistry()
	require.NoError(t, reg.Register(auth.NewMockHandler("github")))
	ctx = auth.WithRegistry(ctx, reg)

	cliParams := settings.NewCliParams()
	cmd := CommandAuthHandler(cliParams, ios, "scafctl/get")
	cmd.SetContext(ctx)

	assert.Equal(t, "auth-handler [name]", cmd.Use)
	assert.ElementsMatch(t, []string{"auth-handlers", "ah"}, cmd.Aliases)
	require.NotNil(t, cmd.Flags().Lookup("catalog"))
	assert.Equal(t, "c", cmd.Flags().Lookup("catalog").Shorthand)
	require.NotNil(t, cmd.Flags().Lookup("output"))
	require.NotNil(t, cmd.Flags().Lookup("interactive"))
	require.NotNil(t, cmd.Flags().Lookup("expression"))
	require.NotNil(t, cmd.Flags().Lookup("where"))

	names, dir := cmd.ValidArgsFunction(cmd, nil, "")
	assert.Equal(t, cobra.ShellCompDirectiveNoFileComp, dir)
	assert.Equal(t, []string{"github"}, names)

	names, dir = cmd.ValidArgsFunction(cmd, []string{"github"}, "")
	assert.Equal(t, cobra.ShellCompDirectiveNoFileComp, dir)
	assert.Empty(t, names)
}

func TestCommandAuthHandler_EmptyOutputs(t *testing.T) {
	xdgRoot := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", filepath.Join(xdgRoot, "cache"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(xdgRoot, "data"))

	t.Run("human mode writes notice to stderr and keeps stdout empty", func(t *testing.T) {
		ctx, ios, outBuf, errBuf := newTestCmdContext(t, "scafctl")
		cliParams := settings.NewCliParams()
		cliParams.NoColor = true
		cmd := CommandAuthHandler(cliParams, ios, "scafctl/get")
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{})

		require.NoError(t, cmd.Execute())
		assert.Empty(t, outBuf.String())
		assert.Contains(t, errBuf.String(), "No auth handlers found.")
	})

	t.Run("json mode emits empty JSON array on stdout", func(t *testing.T) {
		ctx, ios, outBuf, errBuf := newTestCmdContext(t, "scafctl")
		cliParams := settings.NewCliParams()
		cliParams.NoColor = true
		cmd := CommandAuthHandler(cliParams, ios, "scafctl/get")
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"-o", "json"})

		require.NoError(t, cmd.Execute())
		assert.Equal(t, "[]\n", outBuf.String())
		assert.Empty(t, errBuf.String())
	})

	t.Run("quiet mode emits nothing", func(t *testing.T) {
		ctx, ios, outBuf, errBuf := newTestCmdContext(t, "scafctl")
		cliParams := settings.NewCliParams()
		cliParams.NoColor = true
		cmd := CommandAuthHandler(cliParams, ios, "scafctl/get")
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"-o", "quiet"})

		require.NoError(t, cmd.Execute())
		assert.Empty(t, outBuf.String())
		assert.Empty(t, errBuf.String())
	})
}

func TestCommandAuthHandler_AllSourcesFormatsFiltersAndEmbedderIsolation(t *testing.T) {
	xdgRoot := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", filepath.Join(xdgRoot, "cache"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(xdgRoot, "data"))

	const embedder = "mycli"

	// Seed a cached third-party plugin and warm AuthHandlerInfoCache under "mycli".
	pluginCache := plugin.NewCache(settings.PluginCacheDirFor(embedder))
	cacheKey := plugin.PluginCacheKey("custom-sso", solution.PluginKindAuthHandler)
	binPath, err := pluginCache.Put(cacheKey, "0.2.0", plugin.CurrentPlatform(), []byte("#!/bin/sh\nexit 1\n"))
	require.NoError(t, err)

	infoCache := plugin.NewAuthHandlerInfoCacheFor(embedder, 0)
	require.NoError(t, infoCache.PutForBinary("custom-sso", binPath, plugin.AuthHandlerInfo{
		Name:         "custom-sso",
		DisplayName:  "Custom SSO",
		Flows:        []auth.Flow{auth.FlowDeviceCode},
		Capabilities: []auth.Capability{auth.CapHostname},
	}))

	// Seed a local catalog artifact under "mycli" to exercise --catalog.
	localCatDir := filepath.Join(xdgRoot, "data", embedder, "catalog")
	localCat, err := catalog.NewLocalCatalogAt(localCatDir, logr.Discard())
	require.NoError(t, err)
	catVer, err := semver.NewVersion("1.1.0")
	require.NoError(t, err)
	_, err = localCat.Store(context.Background(), catalog.Reference{
		Kind:    catalog.ArtifactKindAuthHandler,
		Name:    "catalog-oidc",
		Version: catVer,
	}, []byte("artifact"), nil, map[string]string{
		catalog.AnnotationDisplayName: "Catalog OIDC",
	}, false)
	require.NoError(t, err)

	reg := auth.NewRegistry()
	builtinMock := auth.NewMockHandler("builtin-idp")
	builtinMock.DisplayNameValue = "Built-in IDP"
	builtinMock.FlowsValue = []auth.Flow{auth.FlowPAT}
	builtinMock.CapabilitiesValue = []auth.Capability{auth.CapScopesOnLogin}
	builtinMock.SetAuthenticated(&auth.Claims{Email: "dev@example.com"})
	require.NoError(t, reg.Register(builtinMock))

	customOAuth, err := customoauth2.New(config.CustomOAuth2Config{
		Name:         "quay",
		DisplayName:  "Quay OAuth2",
		AuthorizeURL: "https://quay.io/oauth/authorize",
		ClientID:     "cid",
		DefaultFlow:  "interactive",
		ResponseType: "token",
	}, customoauth2.WithSecretStore(secrets.NewMockStore()), customoauth2.WithCustomConfigSource())
	require.NoError(t, err)
	require.NoError(t, reg.Register(customOAuth))

	appCfg := &config.Config{
		Auth: config.GlobalAuthConfig{
			Handlers: map[string]config.HandlerConfig{
				"pinned-vault": {
					Plugin: &config.HandlerPluginConfig{Ref: "vault-auth", Version: "^1.0.0"},
				},
			},
		},
	}
	officialReg := authofficial.NewRegistryFrom([]authofficial.AuthHandler{
		{Name: "github", CatalogRef: "github", DefaultVersion: "latest"},
	})

	runWithArgs := func(bin string, useReg *auth.Registry, args ...string) (string, string, error) {
		ctx, ios, outBuf, errBuf := newTestCmdContext(t, bin)
		ctx = config.WithConfig(ctx, appCfg)
		ctx = authofficial.WithRegistry(ctx, officialReg)
		if useReg != nil {
			ctx = auth.WithRegistry(ctx, useReg)
		}
		cliParams := settings.NewCliParams()
		cliParams.NoColor = true
		cliParams.BinaryName = bin
		cmd := CommandAuthHandler(cliParams, ios, bin+"/get")
		cmd.SetContext(ctx)
		cmd.SetArgs(args)
		execErr := cmd.Execute()
		return outBuf.String(), errBuf.String(), execErr
	}

	// 1. Default JSON list (offline: omits catalog-oidc, includes built-in, custom-oauth2, plugin, config, official).
	stdout, _, err := runWithArgs(embedder, reg, "-o", "json")
	require.NoError(t, err)
	var rows []map[string]any
	require.NoError(t, json.Unmarshal([]byte(stdout), &rows))
	require.Len(t, rows, 5)

	byName := make(map[string]map[string]any, len(rows))
	for _, r := range rows {
		byName[r["name"].(string)] = r
	}
	assert.Equal(t, "built-in", byName["builtin-idp"]["source"])
	_, hasLoggedInOnList := byName["builtin-idp"]["loggedIn"]
	assert.False(t, hasLoggedInOnList, "0-arg list rows omit live loggedIn so uninitialized plugins never report false negatives")
	assert.Equal(t, "custom-oauth2", byName["quay"]["source"])
	assert.Equal(t, "plugin", byName["custom-sso"]["source"])
	assert.Equal(t, "0.2.0", byName["custom-sso"]["version"])
	assert.Equal(t, "device_code", byName["custom-sso"]["flows"])
	assert.Equal(t, "config", byName["pinned-vault"]["source"])
	assert.Equal(t, "available", byName["pinned-vault"]["status"])
	assert.Contains(t, byName["pinned-vault"]["hint"], "mycli auth handlers install pinned-vault")
	assert.Equal(t, "catalog", byName["github"]["source"])

	// 2. --catalog includes catalog-oidc.
	stdout, _, err = runWithArgs(embedder, reg, "--catalog", "-o", "json")
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal([]byte(stdout), &rows))
	require.Len(t, rows, 6)

	// 3. -w (--where) filters rows.
	stdout, _, err = runWithArgs(embedder, reg, "-w", `_.source == "config"`, "-o", "json")
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal([]byte(stdout), &rows))
	require.Len(t, rows, 1)
	assert.Equal(t, "pinned-vault", rows[0]["name"])

	// 4. -e (--expression) transforms output.
	stdout, _, err = runWithArgs(embedder, reg, "-e", "_.size()", "-o", "json")
	require.NoError(t, err)
	assert.Equal(t, "5\n", stdout)

	// 5. -o yaml and -o table succeed cleanly.
	stdout, _, err = runWithArgs(embedder, reg, "-o", "yaml")
	require.NoError(t, err)
	assert.Contains(t, stdout, "name: custom-sso")

	stdout, _, err = runWithArgs(embedder, reg, "-o", "table")
	require.NoError(t, err)
	assert.Contains(t, stdout, "custom-sso")
	assert.Contains(t, stdout, "mycli catalog list --kind auth-handler")

	// 6. Single-handler detail: installed, available (human & JSON), interactive + structured fallback, and not-found.
	stdout, _, err = runWithArgs(embedder, reg, "builtin-idp", "-o", "json")
	require.NoError(t, err)
	var detail map[string]any
	require.NoError(t, json.Unmarshal([]byte(stdout), &detail))
	assert.Equal(t, "builtin-idp", detail["name"])
	assert.Equal(t, true, detail["loggedIn"])
	assert.Equal(t, []any{"scopes_on_login"}, detail["capabilities"])

	stdout, _, err = runWithArgs(embedder, reg, "-i", "-o", "json")
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal([]byte(stdout), &rows))
	require.Len(t, rows, 5)

	stdout, _, err = runWithArgs(embedder, reg, "builtin-idp", "-i", "-o", "json")
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal([]byte(stdout), &detail))
	assert.Equal(t, "builtin-idp", detail["name"])

	// Interactive TUI without a structured format requires a TTY.
	_, _, err = runWithArgs(embedder, reg, "-i")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "interactive mode requires a terminal")

	_, _, err = runWithArgs(embedder, reg, "builtin-idp", "-i")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "interactive mode requires a terminal")

	stdout, stderr, err := runWithArgs(embedder, reg, "pinned-vault")
	require.NoError(t, err)
	assert.Contains(t, stdout+stderr, "available (config)")
	assert.Contains(t, stdout+stderr, "mycli auth handlers install pinned-vault")

	stdout, _, err = runWithArgs(embedder, reg, "pinned-vault", "-o", "json")
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal([]byte(stdout), &detail))
	assert.Equal(t, "config", detail["source"])
	assert.Equal(t, "available", detail["status"])

	_, _, err = runWithArgs(embedder, reg, "nonexistent")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not found")

	// 7. Embedder isolation: "scafctl" does not see "custom-sso" or "catalog-oidc" cached under "mycli".
	stdout, _, err = runWithArgs("scafctl", auth.NewRegistry(), "--catalog", "-o", "json")
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal([]byte(stdout), &rows))
	for _, r := range rows {
		assert.NotEqual(t, "custom-sso", r["name"])
		assert.NotEqual(t, "catalog-oidc", r["name"])
	}
}

func BenchmarkCommandAuthHandler_List(b *testing.B) {
	reg := auth.NewRegistry()
	mock := auth.NewMockHandler("github")
	mock.DisplayNameValue = "GitHub"
	mock.FlowsValue = []auth.Flow{auth.FlowDeviceCode}
	_ = reg.Register(mock)

	cliParams := settings.NewCliParams()
	cliParams.NoColor = true

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		var outBuf, errBuf bytes.Buffer
		ios := terminal.NewIOStreams(nil, &outBuf, &errBuf, false)
		w := writer.New(ios, cliParams)
		ctx := writer.WithWriter(context.Background(), w)
		ctx = logger.WithLogger(ctx, logger.GetNoopLogger())
		ctx = auth.WithRegistry(ctx, reg)

		cmd := CommandAuthHandler(cliParams, ios, "scafctl/get")
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"-o", "json"})
		_ = cmd.Execute()
	}
}
