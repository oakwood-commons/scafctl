// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package auth

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/oakwood-commons/kvx/pkg/tui"
	authpkg "github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/auth/handlerinfo"
	customoauth2 "github.com/oakwood-commons/scafctl/pkg/auth/oauth2"
	authofficial "github.com/oakwood-commons/scafctl/pkg/auth/official"
	"github.com/oakwood-commons/scafctl/pkg/cmd/scafctl/get/authhandler"
	"github.com/oakwood-commons/scafctl/pkg/cmdinfo"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/secrets"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newHandlersTestEnv(t *testing.T, cliParams *settings.Run) (context.Context, *terminal.IOStreams, *bytes.Buffer, *bytes.Buffer) {
	t.Helper()
	if cliParams == nil {
		cliParams = settings.NewCliParams()
	}
	ioStreams, outBuf, errBuf := terminal.NewTestIOStreams()
	w := writer.New(ioStreams, cliParams)
	ctx := writer.WithWriter(context.Background(), w)
	ctx = logger.WithLogger(ctx, logger.GetNoopLogger())
	return ctx, ioStreams, outBuf, errBuf
}

func TestCommandHandlers_EmbedderBinaryNameIsolation(t *testing.T) {
	xdgRoot := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", filepath.Join(xdgRoot, "cache"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(xdgRoot, "data"))

	const embedder = "mycli-handlers-embedder"
	cacheDir := settings.PluginCacheDirFor(embedder)
	binPath, err := plugin.NewCache(cacheDir).Put("auth-handler-custom-idp", "0.1.0", plugin.CurrentPlatform(), []byte("binary"))
	require.NoError(t, err)

	require.NoError(t, plugin.NewAuthHandlerInfoCacheFor(embedder, 0).PutForBinary("custom-idp", binPath, plugin.AuthHandlerInfo{
		Name:        "custom-idp",
		DisplayName: "Custom IDP",
		Flows:       []authpkg.Flow{authpkg.FlowDeviceCode},
	}))

	// Embedder completion and listing discover custom-idp under "mycli-handlers-embedder"
	// while keeping stdout valid JSON when SetOut(stdout) is configured.
	embedderParams := &settings.Run{BinaryName: embedder, NoColor: true}
	embedderCtx, embedderStreams, embedderOut, embedderErr := newHandlersTestEnv(t, embedderParams)
	embedderCmd := CommandHandlers(embedderParams, embedderStreams, embedder+"/auth")
	embedderCmd.SetContext(embedderCtx)
	embedderCmd.SetOut(embedderOut)

	completions, dir := embedderCmd.ValidArgsFunction(embedderCmd, nil, "")
	assert.Equal(t, cobra.ShellCompDirectiveNoFileComp, dir)
	assert.Contains(t, completions, "custom-idp")

	embedderCmd.SetArgs([]string{"-o", "json"})
	require.NoError(t, embedderCmd.Execute())
	var embedderRows []map[string]any
	require.NoError(t, json.Unmarshal(embedderOut.Bytes(), &embedderRows))
	require.Len(t, embedderRows, 1)
	assert.Equal(t, "custom-idp", embedderRows[0]["name"])
	assert.Equal(t, "plugin", embedderRows[0]["source"])
	assert.NotContains(t, embedderOut.String(), "deprecated")
	assert.Contains(t, embedderErr.String(), `Command "handlers" is deprecated, use 'mycli-handlers-embedder get auth-handler' instead`)
	assert.NotContains(t, embedderErr.String(), "scafctl")

	// Default binary ("scafctl") does not see custom-idp from embedder's cache.
	defaultParams := &settings.Run{BinaryName: "scafctl", NoColor: true}
	defaultCtx, defaultStreams, defaultOut, defaultErr := newHandlersTestEnv(t, defaultParams)
	defaultCmd := CommandHandlers(defaultParams, defaultStreams, "scafctl/auth")
	defaultCmd.SetContext(defaultCtx)
	defaultCmd.SetOut(defaultOut)
	defaultCmd.SetArgs([]string{"-o", "json"})
	require.NoError(t, defaultCmd.Execute())
	var defaultRows []map[string]any
	require.NoError(t, json.Unmarshal(defaultOut.Bytes(), &defaultRows))
	assert.Empty(t, defaultRows)
	assert.Contains(t, defaultErr.String(), `Command "handlers" is deprecated, use 'scafctl get auth-handler' instead`)
}

func TestClassifyHandlerSource_CustomOAuth2AndBuiltInAndLazyPlugin(t *testing.T) {
	cliParams := settings.NewCliParams()
	ctx, ioStreams, outBuf, errBuf := newHandlersTestEnv(t, cliParams)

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

	cmd := CommandHandlers(cliParams, ioStreams, "scafctl/auth")
	cmd.SetContext(ctx)
	cmd.SetOut(outBuf)
	cmd.SetArgs([]string{"-o", "json"})
	require.NoError(t, cmd.Execute())

	var parsed []map[string]any
	require.NoError(t, json.Unmarshal(outBuf.Bytes(), &parsed))
	require.Len(t, parsed, 1)
	assert.Equal(t, "quay", parsed[0]["name"])
	assert.Equal(t, "custom-oauth2", parsed[0]["source"])
	assert.Contains(t, errBuf.String(), `Command "handlers" is deprecated`)

	require.NoError(t, registry.Disable("quay", "server mode"))
	disabledHandler, exists := registry.GetRegistered("quay")
	require.True(t, exists)
	assert.Equal(t, "custom-oauth2", handlerinfo.ClassifyHandlerSource(disabledHandler))

	assert.Empty(t, cmd.Commands(), "auth handlers is read-only inspection without install/remove subcommands")
}

func TestCommandHandlers_ConfigPinnedAndOfficialAndRegistered(t *testing.T) {
	cliParams := settings.NewCliParams()
	ctx, ioStreams, outBuf, errBuf := newHandlersTestEnv(t, cliParams)

	registry := authpkg.NewRegistry()
	mock := authpkg.NewMockHandler("entra")
	mock.DisplayNameValue = "Microsoft Entra ID"
	mock.StatusResult = &authpkg.Status{Authenticated: true}
	require.NoError(t, registry.Register(mock))
	ctx = authpkg.WithRegistry(ctx, registry)

	officialReg := authofficial.NewRegistryFrom([]authofficial.AuthHandler{
		{Name: "entra"},
		{Name: "gcp"},
	})
	ctx = authofficial.WithRegistry(ctx, officialReg)
	ctx = config.WithConfig(ctx, &config.Config{
		Auth: config.GlobalAuthConfig{
			Handlers: map[string]config.HandlerConfig{
				"pinned-vault": {Plugin: &config.HandlerPluginConfig{Ref: "vault"}},
			},
		},
	})

	cmd := CommandHandlers(cliParams, ioStreams, "scafctl/auth")
	cmd.SetContext(ctx)
	cmd.SetOut(outBuf)
	cmd.SetArgs([]string{"-o", "json"})
	require.NoError(t, cmd.Execute())

	var results []map[string]any
	require.NoError(t, json.Unmarshal(outBuf.Bytes(), &results))
	require.Len(t, results, 3)
	assert.Contains(t, errBuf.String(), `Command "handlers" is deprecated`)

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
	cliParams := settings.NewCliParams()
	ctx, ioStreams, outBuf, errBuf := newHandlersTestEnv(t, cliParams)

	registry := authpkg.NewRegistry()
	mock := authpkg.NewMockHandler("github")
	mock.DisplayNameValue = "GitHub"
	mock.StatusResult = &authpkg.Status{Authenticated: true}
	require.NoError(t, registry.Register(mock))
	ctx = authpkg.WithRegistry(ctx, registry)

	cmd := CommandHandlers(cliParams, ioStreams, "scafctl/auth")
	cmd.SetContext(ctx)
	cmd.SetOut(outBuf)
	cmd.SetArgs([]string{})

	require.NoError(t, cmd.Execute())
	output := outBuf.String()
	assert.Contains(t, output, "github")
	assert.Contains(t, output, "installed")
	assert.NotContains(t, output, "deprecated")
	assert.Contains(t, errBuf.String(), `Command "handlers" is deprecated`)
}

func TestCommandHandlers_EmptyRegistries(t *testing.T) {
	cliParams := settings.NewCliParams()
	ctx, ioStreams, outBuf, errBuf := newHandlersTestEnv(t, cliParams)

	cmd := CommandHandlers(cliParams, ioStreams, "scafctl/auth")
	cmd.SetContext(ctx)
	cmd.SetOut(outBuf)
	cmd.SetArgs([]string{})

	require.NoError(t, cmd.Execute())
	output := outBuf.String()
	assert.NotContains(t, output, "installed")
	assert.NotContains(t, output, "available")
	assert.Empty(t, output)
	assert.Contains(t, errBuf.String(), `Command "handlers" is deprecated`)
}

func TestCommandHandlers_JSONOutput(t *testing.T) {
	cliParams := settings.NewCliParams()
	ctx, ioStreams, outBuf, errBuf := newHandlersTestEnv(t, cliParams)

	registry := authpkg.NewRegistry()
	mock := authpkg.NewMockHandler("entra")
	mock.DisplayNameValue = "Microsoft Entra ID"
	mock.StatusResult = &authpkg.Status{Authenticated: false}
	require.NoError(t, registry.Register(mock))
	ctx = authpkg.WithRegistry(ctx, registry)

	cmd := CommandHandlers(cliParams, ioStreams, "scafctl/auth")
	cmd.SetContext(ctx)
	cmd.SetOut(outBuf)
	cmd.SetArgs([]string{"-o", "json"})

	require.NoError(t, cmd.Execute())
	var rows []map[string]any
	require.NoError(t, json.Unmarshal(outBuf.Bytes(), &rows), "stdout must be valid JSON when SetOut is configured")
	require.Len(t, rows, 1)
	assert.Equal(t, "entra", rows[0]["name"])
	assert.NotContains(t, outBuf.String(), "deprecated")
	assert.Contains(t, errBuf.String(), `Command "handlers" is deprecated, use 'scafctl get auth-handler' instead`)
}

func TestCommandHandlers_NonDefaultBinaryName(t *testing.T) {
	cliParams := settings.NewCliParams()
	cliParams.BinaryName = "mycli"
	ctx, ioStreams, outBuf, errBuf := newHandlersTestEnv(t, cliParams)

	registry := authpkg.NewRegistry()
	mock := authpkg.NewMockHandler("github")
	mock.StatusResult = &authpkg.Status{Authenticated: false}
	require.NoError(t, registry.Register(mock))
	ctx = authpkg.WithRegistry(ctx, registry)

	cmd := CommandHandlers(cliParams, ioStreams, "mycli/auth")
	cmd.SetContext(ctx)
	cmd.SetOut(outBuf)
	cmd.SetArgs([]string{})

	require.NoError(t, cmd.Execute())
	assert.Contains(t, outBuf.String(), "mycli catalog list --kind auth-handler")
	assert.NotContains(t, outBuf.String(), "deprecated")
	assert.Contains(t, errBuf.String(), `Command "handlers" is deprecated, use 'mycli get auth-handler' instead`)
	assert.NotContains(t, errBuf.String(), "scafctl")
}

func TestCommandHandlers_Detail_InstalledFormatted(t *testing.T) {
	cliParams := settings.NewCliParams()
	ctx, ioStreams, outBuf, errBuf := newHandlersTestEnv(t, cliParams)

	registry := authpkg.NewRegistry()
	mock := authpkg.NewMockHandler("github")
	mock.DisplayNameValue = "GitHub"
	mock.FlowsValue = []authpkg.Flow{authpkg.FlowDeviceCode, authpkg.FlowInteractive}
	mock.CapabilitiesValue = []authpkg.Capability{authpkg.CapScopesOnLogin}
	mock.StatusResult = &authpkg.Status{Authenticated: true}
	require.NoError(t, registry.Register(mock))
	ctx = authpkg.WithRegistry(ctx, registry)

	cmd := CommandHandlers(cliParams, ioStreams, "scafctl/auth")
	cmd.SetContext(ctx)
	cmd.SetOut(outBuf)
	cmd.SetArgs([]string{"github"})

	require.NoError(t, cmd.Execute())
	output := outBuf.String()
	assert.Contains(t, output, "GitHub")
	assert.Contains(t, output, "device_code")
	assert.Contains(t, output, string(authpkg.CapScopesOnLogin))
	assert.Contains(t, output, "Capabilities")
	assert.NotContains(t, output, "deprecated")
	assert.Contains(t, errBuf.String(), `Command "handlers" is deprecated`)
}

func TestCommandHandlers_Detail_InstalledJSON(t *testing.T) {
	cliParams := settings.NewCliParams()
	cliParams.BinaryName = "mycli"
	ctx, ioStreams, outBuf, errBuf := newHandlersTestEnv(t, cliParams)

	registry := authpkg.NewRegistry()
	mock := authpkg.NewMockHandler("entra")
	mock.DisplayNameValue = "Microsoft Entra ID"
	mock.CapabilitiesValue = []authpkg.Capability{authpkg.CapScopesOnLogin}
	mock.StatusResult = &authpkg.Status{Authenticated: false}
	require.NoError(t, registry.Register(mock))
	ctx = authpkg.WithRegistry(ctx, registry)

	cmd := CommandHandlers(cliParams, ioStreams, "mycli/auth")
	cmd.SetContext(ctx)
	cmd.SetOut(outBuf)
	cmd.SetArgs([]string{"entra", "-o", "json"})

	require.NoError(t, cmd.Execute())
	var detail map[string]any
	require.NoError(t, json.Unmarshal(outBuf.Bytes(), &detail), "detail JSON must remain valid when SetOut is configured")
	assert.Equal(t, "entra", detail["name"])
	assert.Contains(t, detail, "capabilities")
	assert.Contains(t, detail, "status")
	assert.NotContains(t, outBuf.String(), "deprecated")
	assert.Contains(t, errBuf.String(), `Command "handlers" is deprecated, use 'mycli get auth-handler' instead`)
}

func TestCommandHandlers_Detail_AvailableHint(t *testing.T) {
	cliParams := settings.NewCliParams()
	ctx, ioStreams, outBuf, errBuf := newHandlersTestEnv(t, cliParams)

	officialReg := authofficial.NewRegistryFrom([]authofficial.AuthHandler{
		{Name: "gcp"},
	})
	ctx = authofficial.WithRegistry(ctx, officialReg)

	cmd := CommandHandlers(cliParams, ioStreams, "scafctl/auth")
	cmd.SetContext(ctx)
	cmd.SetOut(outBuf)
	cmd.SetArgs([]string{"gcp"})

	require.NoError(t, cmd.Execute())
	output := outBuf.String()
	assert.Contains(t, output, "available")
	assert.Contains(t, output, "plugins install gcp")
	assert.Contains(t, errBuf.String(), `Command "handlers" is deprecated`)
}

func TestCommandHandlers_Detail_AvailableJSON(t *testing.T) {
	cliParams := settings.NewCliParams()
	ctx, ioStreams, outBuf, errBuf := newHandlersTestEnv(t, cliParams)

	officialReg := authofficial.NewRegistryFrom([]authofficial.AuthHandler{
		{Name: "gcp"},
	})
	ctx = authofficial.WithRegistry(ctx, officialReg)

	cmd := CommandHandlers(cliParams, ioStreams, "scafctl/auth")
	cmd.SetContext(ctx)
	cmd.SetOut(outBuf)
	cmd.SetArgs([]string{"gcp", "-o", "json"})

	require.NoError(t, cmd.Execute())
	var detail map[string]any
	require.NoError(t, json.Unmarshal(outBuf.Bytes(), &detail))
	assert.Equal(t, "gcp", detail["name"])
	assert.Equal(t, "available", detail["status"])
	assert.Contains(t, detail, "hint")
	assert.NotContains(t, outBuf.String(), "deprecated")
	assert.Contains(t, errBuf.String(), `Command "handlers" is deprecated`)
}

func TestCommandHandlers_Detail_NotFound(t *testing.T) {
	cliParams := settings.NewCliParams()
	ctx, ioStreams, outBuf, errBuf := newHandlersTestEnv(t, cliParams)

	cmd := CommandHandlers(cliParams, ioStreams, "scafctl/auth")
	cmd.SetContext(ctx)
	cmd.SetOut(outBuf)
	cmd.SetArgs([]string{"does-not-exist"})

	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not found")
	assert.Empty(t, outBuf.String())
	assert.Contains(t, errBuf.String(), `Command "handlers" is deprecated`)
}

func TestCommandHandlers_Detail_NonDefaultBinaryName(t *testing.T) {
	cliParams := settings.NewCliParams()
	cliParams.BinaryName = "mycli"
	ctx, ioStreams, outBuf, errBuf := newHandlersTestEnv(t, cliParams)

	officialReg := authofficial.NewRegistryFrom([]authofficial.AuthHandler{
		{Name: "github"},
	})
	ctx = authofficial.WithRegistry(ctx, officialReg)

	cmd := CommandHandlers(cliParams, ioStreams, "mycli/auth")
	cmd.SetContext(ctx)
	cmd.SetOut(outBuf)
	cmd.SetArgs([]string{"github"})

	require.NoError(t, cmd.Execute())
	output := outBuf.String()
	assert.Contains(t, output, "mycli plugins install github")
	assert.Contains(t, errBuf.String(), `Command "handlers" is deprecated, use 'mycli get auth-handler' instead`)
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

func TestCommandHandlers_HiddenFromAuthHelpAndDeprecated(t *testing.T) {
	t.Parallel()

	cliParams := &settings.Run{BinaryName: "mycli"}
	ioStreams, helpOut, _ := terminal.NewTestIOStreams()

	handlersCmd := CommandHandlers(cliParams, ioStreams, "mycli/auth")
	assert.True(t, handlersCmd.Hidden)
	assert.Empty(t, handlersCmd.Deprecated, "must not set Cobra Deprecated field which writes to OutOrStderr/SetOut")
	assert.Equal(t, "use 'mycli get auth-handler' instead", handlersCmd.Annotations[cmdinfo.DeprecationAnnotationKey])
	assert.NotContains(t, handlersCmd.Annotations[cmdinfo.DeprecationAnnotationKey], "scafctl")

	authCmd := CommandAuth(cliParams, ioStreams, "mycli")
	authCmd.SetOut(helpOut)
	authCmd.SetArgs([]string{"--help"})
	require.NoError(t, authCmd.Execute())

	rendered := helpOut.String()
	assert.Contains(t, rendered, "mycli get auth-handler")
	assert.NotContains(t, rendered, "auth handlers")
	assert.NotContains(t, rendered, "\n  handlers ")
}
