// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package auth

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/oakwood-commons/kvx/pkg/tui"
	authpkg "github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/auth/handlerinfo"
	customoauth2 "github.com/oakwood-commons/scafctl/pkg/auth/oauth2"
	authofficial "github.com/oakwood-commons/scafctl/pkg/auth/official"
	"github.com/oakwood-commons/scafctl/pkg/cmd/scafctl/get/authhandler"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/secrets"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCommandHandlers_EmbedderBinaryNameIsolation(t *testing.T) {
	t.Parallel()

	const embedder = "mycli-handlers-embedder"
	cacheDir := settings.PluginCacheDirFor(embedder)
	binPath, err := plugin.NewCache(cacheDir).Put("auth-handler-custom-idp", "0.1.0", plugin.CurrentPlatform(), []byte("binary"))
	require.NoError(t, err)

	require.NoError(t, plugin.NewAuthHandlerInfoCacheFor(embedder, 0).PutForBinary("custom-idp", binPath, plugin.AuthHandlerInfo{
		Name:        "custom-idp",
		DisplayName: "Custom IDP",
		Flows:       []authpkg.Flow{authpkg.FlowDeviceCode},
	}))

	// Embedder completion and listing discover custom-idp under "mycli-handlers-embedder".
	embedderCtx, embedderBuf := newTestContext(t)
	embedderParams := &settings.Run{BinaryName: embedder, NoColor: true}
	embedderStreams := terminal.NewIOStreams(nil, embedderBuf, embedderBuf, false)
	embedderCmd := CommandHandlers(embedderParams, embedderStreams, embedder+"/auth")
	embedderCmd.SetContext(embedderCtx)

	completions, dir := embedderCmd.ValidArgsFunction(embedderCmd, nil, "")
	assert.Equal(t, cobra.ShellCompDirectiveNoFileComp, dir)
	assert.Contains(t, completions, "custom-idp")

	embedderCmd.SetArgs([]string{"-o", "json"})
	require.NoError(t, embedderCmd.Execute())
	var embedderRows []map[string]any
	require.NoError(t, json.Unmarshal(embedderBuf.Bytes(), &embedderRows))
	require.Len(t, embedderRows, 1)
	assert.Equal(t, "custom-idp", embedderRows[0]["name"])
	assert.Equal(t, "plugin", embedderRows[0]["source"])

	// Default binary ("scafctl") does not see custom-idp from embedder's cache.
	defaultCtx, defaultBuf := newTestContext(t)
	defaultParams := &settings.Run{BinaryName: "scafctl", NoColor: true}
	defaultStreams := terminal.NewIOStreams(nil, defaultBuf, defaultBuf, false)
	defaultCmd := CommandHandlers(defaultParams, defaultStreams, "scafctl/auth")
	defaultCmd.SetContext(defaultCtx)
	defaultCmd.SetArgs([]string{"-o", "json"})
	require.NoError(t, defaultCmd.Execute())
	var defaultRows []map[string]any
	require.NoError(t, json.Unmarshal(defaultBuf.Bytes(), &defaultRows))
	assert.Empty(t, defaultRows)
}

func TestClassifyHandlerSource_CustomOAuth2AndBuiltInAndLazyPlugin(t *testing.T) {
	ctx, buf := newTestContext(t)

	lazy := plugin.NewLazyAuthHandlerWrapper(plugin.LazyAuthHandlerConfig{
		Name:    "github",
		BinPath: "/fake/path",
	})
	assert.Equal(t, "plugin", handlerinfo.ClassifyHandlerSource(lazy))

	customHandler, err := customoauth2.New(config.CustomOAuth2Config{
		Name:         "quay",
		DisplayName:  "Quay.io",
		AuthorizeURL: "https://quay.io/oauth/authorize",
		ClientID:     "quay-client",
		DefaultFlow:  "interactive",
		ResponseType: "token",
	}, customoauth2.WithSecretStore(secrets.NewMockStore()), customoauth2.WithCustomConfigSource())
	require.NoError(t, err)

	embedderBuiltin, err := customoauth2.New(config.CustomOAuth2Config{
		Name:         "corp-sso",
		DisplayName:  "Corp SSO",
		AuthorizeURL: "https://sso.example.com/authorize",
		ClientID:     "corp-client",
		DefaultFlow:  "interactive",
		ResponseType: "token",
	}, customoauth2.WithSecretStore(secrets.NewMockStore()))
	require.NoError(t, err)
	assert.Equal(t, "built-in", handlerinfo.ClassifyHandlerSource(embedderBuiltin))

	registry := authpkg.NewRegistry()
	require.NoError(t, registry.Register(customHandler))
	ctx = authpkg.WithRegistry(ctx, registry)

	cliParams := settings.NewCliParams()
	ioStreams := terminal.NewIOStreams(nil, buf, buf, false)
	cmd := CommandHandlers(cliParams, ioStreams, "scafctl/auth")
	cmd.SetContext(ctx)
	cmd.SetArgs([]string{"-o", "json"})
	require.NoError(t, cmd.Execute())

	var parsed []map[string]any
	require.NoError(t, json.Unmarshal(buf.Bytes(), &parsed))
	require.Len(t, parsed, 1)
	assert.Equal(t, "quay", parsed[0]["name"])
	assert.Equal(t, "custom-oauth2", parsed[0]["source"])

	require.NoError(t, registry.Disable("quay", "server mode"))
	disabledHandler, exists := registry.GetRegistered("quay")
	require.True(t, exists)
	assert.Equal(t, "custom-oauth2", handlerinfo.ClassifyHandlerSource(disabledHandler))

	cfgCtx := config.WithConfig(context.Background(), &config.Config{
		Auth: config.GlobalAuthConfig{
			CustomOAuth2: []config.CustomOAuth2Config{{Name: "quay"}},
		},
	})
	mycliParams := &settings.Run{BinaryName: "mycli"}
	rmErr := removeAuthHandler(cfgCtx, "quay", mycliParams, plugin.NewCache(t.TempDir()))
	require.Error(t, rmErr)
	assert.Contains(t, rmErr.Error(), "mycli auth oauth2 remove quay")
}

func TestCommandHandlers_ConfigPinnedAndOfficialAndRegistered(t *testing.T) {
	ctx, buf := newTestContext(t)

	registry := authpkg.NewRegistry()
	mock := authpkg.NewMockHandler("entra")
	mock.DisplayNameValue = "Microsoft Entra ID"
	mock.StatusResult = &authpkg.Status{Authenticated: true}
	require.NoError(t, registry.Register(mock))
	ctx = authpkg.WithRegistry(ctx, registry)

	officialReg := authofficial.NewRegistryFrom([]authofficial.AuthHandler{
		{Name: "entra", CatalogRef: "auth-entra"},
		{Name: "gcp", CatalogRef: "auth-gcp"},
	})
	ctx = authofficial.WithRegistry(ctx, officialReg)
	ctx = config.WithConfig(ctx, &config.Config{
		Auth: config.GlobalAuthConfig{
			Handlers: map[string]config.HandlerConfig{
				"pinned-vault": {Plugin: &config.HandlerPluginConfig{Ref: "vault"}},
			},
		},
	})

	cliParams := settings.NewCliParams()
	ioStreams := terminal.NewIOStreams(nil, buf, buf, false)
	cmd := CommandHandlers(cliParams, ioStreams, "scafctl/auth")
	cmd.SetContext(ctx)
	cmd.SetArgs([]string{"-o", "json"})
	require.NoError(t, cmd.Execute())

	var results []map[string]any
	require.NoError(t, json.Unmarshal(buf.Bytes(), &results))
	require.Len(t, results, 3)

	assert.Equal(t, "entra", results[0]["name"])
	assert.Equal(t, "installed", results[0]["status"])
	_, hasLoggedInOnList := results[0]["loggedIn"]
	assert.False(t, hasLoggedInOnList, "0-arg list omits loggedIn; 1-arg detail checks live status")

	assert.Equal(t, "gcp", results[1]["name"])
	assert.Equal(t, "available", results[1]["status"])
	assert.Equal(t, "catalog", results[1]["source"])

	assert.Equal(t, "pinned-vault", results[2]["name"])
	assert.Equal(t, "available", results[2]["status"])
	assert.Equal(t, "config", results[2]["source"])
}

func TestCommandHandlers_WithRegisteredHandler(t *testing.T) {
	ctx, buf := newTestContext(t)

	registry := authpkg.NewRegistry()
	mock := authpkg.NewMockHandler("github")
	mock.DisplayNameValue = "GitHub"
	mock.StatusResult = &authpkg.Status{Authenticated: true}
	require.NoError(t, registry.Register(mock))
	ctx = authpkg.WithRegistry(ctx, registry)

	cliParams := settings.NewCliParams()
	ioStreams := terminal.NewIOStreams(nil, buf, buf, false)

	cmd := CommandHandlers(cliParams, ioStreams, "scafctl/auth")
	cmd.SetContext(ctx)
	cmd.SetArgs([]string{})

	require.NoError(t, cmd.Execute())
	output := buf.String()
	assert.Contains(t, output, "github")
	assert.Contains(t, output, "installed")
}

func TestCommandHandlers_EmptyRegistries(t *testing.T) {
	ctx, buf := newTestContext(t)

	cliParams := settings.NewCliParams()
	ioStreams := terminal.NewIOStreams(nil, buf, buf, false)

	cmd := CommandHandlers(cliParams, ioStreams, "scafctl/auth")
	cmd.SetContext(ctx)
	cmd.SetArgs([]string{})

	require.NoError(t, cmd.Execute())
	output := buf.String()
	assert.NotContains(t, output, "installed")
	assert.NotContains(t, output, "available")
}

func TestCommandHandlers_JSONOutput(t *testing.T) {
	ctx, buf := newTestContext(t)

	registry := authpkg.NewRegistry()
	mock := authpkg.NewMockHandler("entra")
	mock.DisplayNameValue = "Microsoft Entra ID"
	mock.StatusResult = &authpkg.Status{Authenticated: false}
	require.NoError(t, registry.Register(mock))
	ctx = authpkg.WithRegistry(ctx, registry)

	cliParams := settings.NewCliParams()
	ioStreams := terminal.NewIOStreams(nil, buf, buf, false)

	cmd := CommandHandlers(cliParams, ioStreams, "scafctl/auth")
	cmd.SetContext(ctx)
	cmd.SetArgs([]string{"-o", "json"})

	require.NoError(t, cmd.Execute())
	output := buf.String()
	assert.Contains(t, output, "\"name\"")
	assert.Contains(t, output, "entra")
}

func TestCommandHandlers_NonDefaultBinaryName(t *testing.T) {
	ctx, buf := newTestContext(t)

	registry := authpkg.NewRegistry()
	mock := authpkg.NewMockHandler("github")
	mock.StatusResult = &authpkg.Status{Authenticated: false}
	require.NoError(t, registry.Register(mock))
	ctx = authpkg.WithRegistry(ctx, registry)

	cliParams := settings.NewCliParams()
	cliParams.BinaryName = "mycli"
	ioStreams := terminal.NewIOStreams(nil, buf, buf, false)

	cmd := CommandHandlers(cliParams, ioStreams, "mycli/auth")
	cmd.SetContext(ctx)
	cmd.SetArgs([]string{})

	require.NoError(t, cmd.Execute())
	assert.Contains(t, buf.String(), "mycli catalog list --kind auth-handler")
}

func TestCommandHandlers_Detail_InstalledFormatted(t *testing.T) {
	ctx, buf := newTestContext(t)

	registry := authpkg.NewRegistry()
	mock := authpkg.NewMockHandler("github")
	mock.DisplayNameValue = "GitHub"
	mock.FlowsValue = []authpkg.Flow{authpkg.FlowDeviceCode, authpkg.FlowInteractive}
	mock.CapabilitiesValue = []authpkg.Capability{authpkg.CapScopesOnLogin}
	mock.StatusResult = &authpkg.Status{Authenticated: true}
	require.NoError(t, registry.Register(mock))
	ctx = authpkg.WithRegistry(ctx, registry)

	cliParams := settings.NewCliParams()
	ioStreams := terminal.NewIOStreams(nil, buf, buf, false)

	cmd := CommandHandlers(cliParams, ioStreams, "scafctl/auth")
	cmd.SetContext(ctx)
	cmd.SetArgs([]string{"github"})

	require.NoError(t, cmd.Execute())
	output := buf.String()
	assert.Contains(t, output, "GitHub")
	assert.Contains(t, output, "device_code")
	assert.Contains(t, output, string(authpkg.CapScopesOnLogin))
	assert.Contains(t, output, "capabilities")
}

func TestCommandHandlers_Detail_InstalledJSON(t *testing.T) {
	ctx, buf := newTestContext(t)

	registry := authpkg.NewRegistry()
	mock := authpkg.NewMockHandler("entra")
	mock.DisplayNameValue = "Microsoft Entra ID"
	mock.CapabilitiesValue = []authpkg.Capability{authpkg.CapScopesOnLogin}
	mock.StatusResult = &authpkg.Status{Authenticated: false}
	require.NoError(t, registry.Register(mock))
	ctx = authpkg.WithRegistry(ctx, registry)

	cliParams := settings.NewCliParams()
	ioStreams := terminal.NewIOStreams(nil, buf, buf, false)

	cmd := CommandHandlers(cliParams, ioStreams, "scafctl/auth")
	cmd.SetContext(ctx)
	cmd.SetArgs([]string{"entra", "-o", "json"})

	require.NoError(t, cmd.Execute())
	output := buf.String()
	assert.Contains(t, output, "\"name\"")
	assert.Contains(t, output, "entra")
	assert.Contains(t, output, "\"capabilities\"")
	assert.Contains(t, output, "\"status\"")
}

func TestCommandHandlers_Detail_AvailableHint(t *testing.T) {
	ctx, buf := newTestContext(t)

	officialReg := authofficial.NewRegistryFrom([]authofficial.AuthHandler{
		{Name: "gcp", CatalogRef: "auth-gcp"},
	})
	ctx = authofficial.WithRegistry(ctx, officialReg)

	cliParams := settings.NewCliParams()
	ioStreams := terminal.NewIOStreams(nil, buf, buf, false)

	cmd := CommandHandlers(cliParams, ioStreams, "scafctl/auth")
	cmd.SetContext(ctx)
	cmd.SetArgs([]string{"gcp"})

	require.NoError(t, cmd.Execute())
	output := buf.String()
	assert.Contains(t, output, "available")
	assert.Contains(t, output, "auth handlers install gcp")
}

func TestCommandHandlers_Detail_AvailableJSON(t *testing.T) {
	ctx, buf := newTestContext(t)

	officialReg := authofficial.NewRegistryFrom([]authofficial.AuthHandler{
		{Name: "gcp", CatalogRef: "auth-gcp"},
	})
	ctx = authofficial.WithRegistry(ctx, officialReg)

	cliParams := settings.NewCliParams()
	ioStreams := terminal.NewIOStreams(nil, buf, buf, false)

	cmd := CommandHandlers(cliParams, ioStreams, "scafctl/auth")
	cmd.SetContext(ctx)
	cmd.SetArgs([]string{"gcp", "-o", "json"})

	require.NoError(t, cmd.Execute())
	output := buf.String()
	assert.Contains(t, output, "\"name\"")
	assert.Contains(t, output, "\"gcp\"")
	assert.Contains(t, output, "\"status\"")
	assert.Contains(t, output, "\"available\"")
	assert.Contains(t, output, "\"hint\"")
}

func TestCommandHandlers_Detail_NotFound(t *testing.T) {
	ctx, buf := newTestContext(t)

	cliParams := settings.NewCliParams()
	ioStreams := terminal.NewIOStreams(nil, buf, buf, false)

	cmd := CommandHandlers(cliParams, ioStreams, "scafctl/auth")
	cmd.SetContext(ctx)
	cmd.SetArgs([]string{"does-not-exist"})

	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not found")
}

func TestCommandHandlers_Detail_NonDefaultBinaryName(t *testing.T) {
	ctx, buf := newTestContext(t)

	officialReg := authofficial.NewRegistryFrom([]authofficial.AuthHandler{
		{Name: "github", CatalogRef: "auth-github"},
	})
	ctx = authofficial.WithRegistry(ctx, officialReg)

	cliParams := settings.NewCliParams()
	cliParams.BinaryName = "mycli"
	ioStreams := terminal.NewIOStreams(nil, buf, buf, false)

	cmd := CommandHandlers(cliParams, ioStreams, "mycli/auth")
	cmd.SetContext(ctx)
	cmd.SetArgs([]string{"github"})

	require.NoError(t, cmd.Execute())
	output := buf.String()
	assert.Contains(t, output, "mycli auth handlers install github")
}

func TestAuthHandlersDisplaySchema_IsValidJSON(t *testing.T) {
	t.Parallel()
	assert.True(t, json.Valid(authhandler.DisplaySchemaJSON()), "display schema must be valid JSON")
}

func TestAuthHandlersDisplaySchema_ParsesWithDisplay(t *testing.T) {
	t.Parallel()
	hints, ds, err := tui.ParseSchemaWithDisplay(authhandler.DisplaySchemaJSON())
	require.NoError(t, err, "display schema must parse without error")
	assert.NotNil(t, hints, "should produce column hints")
	assert.NotNil(t, ds, "should produce display schema")
}

func TestAuthHandlerDetailSchema_IsValidJSON(t *testing.T) {
	t.Parallel()
	assert.True(t, json.Valid(authhandler.DetailSchemaJSON()), "detail schema must be valid JSON")
}

func TestAuthHandlerDetailSchema_ParsesWithDisplay(t *testing.T) {
	t.Parallel()
	hints, ds, err := tui.ParseSchemaWithDisplay(authhandler.DetailSchemaJSON())
	require.NoError(t, err, "detail schema must parse without error")
	assert.NotNil(t, hints, "should produce column hints")
	assert.NotNil(t, ds, "should produce display schema")
}
