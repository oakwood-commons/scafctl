// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugins

import (
	"context"
	"testing"

	"github.com/Masterminds/semver/v3"
	authpkg "github.com/oakwood-commons/scafctl/pkg/auth"
	authofficial "github.com/oakwood-commons/scafctl/pkg/auth/official"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/official"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCommandPlugins(t *testing.T) {
	cliParams := settings.NewCliParams()
	cliParams.BinaryName = "mycli"
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandPlugins(cliParams, ioStreams, "mycli")
	require.NotNil(t, cmd)
	assert.Equal(t, "plugins", cmd.Use)
	assert.Equal(t, []string{"plugin"}, cmd.Aliases)
	assert.Contains(t, cmd.Short, "mycli")
	assert.Contains(t, cmd.Long, "mycli")
	assert.True(t, cmd.SilenceUsage)
	assert.NotNil(t, cmd.RunE, "parent plugins command needs a help-only RunE so NoArgs rejects unknown subcommands")
	subCmds := cmd.Commands()
	require.Len(t, subCmds, 6, "should have 6 subcommands: search, install, remove, list, update, prune")
	cmdNames := make([]string, len(subCmds))
	for i, c := range subCmds {
		cmdNames[i] = c.Name()
	}
	assert.Contains(t, cmdNames, "search")
	assert.Contains(t, cmdNames, "install")
	assert.Contains(t, cmdNames, "remove")
	assert.Contains(t, cmdNames, "list")
	assert.Contains(t, cmdNames, "update")
	assert.Contains(t, cmdNames, "prune")
}

func TestCommandInstall(t *testing.T) {
	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandInstall(cliParams, ioStreams, "scafctl/plugins")
	require.NotNil(t, cmd)
	assert.Equal(t, "install [plugin-name ...]", cmd.Use)
	assert.NotEmpty(t, cmd.Short)
	assert.NotNil(t, cmd.RunE)
}

func TestCommandInstall_Flags(t *testing.T) {
	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandInstall(cliParams, ioStreams, "scafctl/plugins")
	tests := []struct {
		name     string
		flagName string
		defVal   string
	}{
		{"file", "file", ""},
		{"platform", "platform", ""},
		{"cache-dir", "cache-dir", ""},
		{"no-cache", "no-cache", "false"},
		{"kind", "kind", ""},
		{"version", "version", ""},
		{"dry-run", "dry-run", "false"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := cmd.Flags().Lookup(tt.flagName)
			require.NotNil(t, f, "flag %q should exist", tt.flagName)
			assert.Equal(t, tt.defVal, f.DefValue, "flag %q default value", tt.flagName)
		})
	}
}

func TestCommandPluginsList(t *testing.T) {
	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandList(cliParams, ioStreams, "scafctl/plugins")
	require.NotNil(t, cmd)
	assert.Equal(t, "list", cmd.Use)
	assert.Contains(t, cmd.Aliases, "ls")
	assert.NotEmpty(t, cmd.Short)
	assert.NotNil(t, cmd.RunE)
	f := cmd.Flags().Lookup("cache-dir")
	require.NotNil(t, f, "--cache-dir flag should exist")
}

func BenchmarkCommandPlugins(b *testing.B) {
	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		CommandPlugins(cliParams, ioStreams, "scafctl")
	}
}

// TestCommandPlugins_UnknownSubcommandErrors verifies that an unknown
// subcommand errors (non-zero) while a bare invocation shows help and exits 0.
func TestCommandPlugins_UnknownSubcommandErrors(t *testing.T) {
	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()

	cmd := CommandPlugins(cliParams, ioStreams, "scafctl")
	cmd.SetArgs([]string{"bogus-xyz"})
	cmd.SilenceErrors = true
	cmd.SilenceUsage = true
	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unknown command")

	cmd2 := CommandPlugins(cliParams, ioStreams, "scafctl")
	cmd2.SetArgs([]string{})
	cmd2.SilenceErrors = true
	cmd2.SilenceUsage = true
	assert.NoError(t, cmd2.Execute())
}

func TestExpandPluginCacheKeys_AndOfficialAliasInvalidation(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{
		Auth: config.GlobalAuthConfig{
			Handlers: map[string]config.HandlerConfig{
				"sso": {Plugin: &config.HandlerPluginConfig{Ref: "vault-plugin"}},
			},
		},
	}
	ctx := config.WithConfig(context.Background(), cfg)
	ctx = official.WithRegistry(ctx, official.NewRegistryFrom([]official.Provider{
		{Name: "warehouse", CatalogRef: "warehouse-plugin", DefaultVersion: "latest"},
	}))
	ctx = authofficial.WithRegistry(ctx, authofficial.NewRegistryFrom([]authofficial.AuthHandler{
		{Name: "okta", CatalogRef: "okta-handler", DefaultVersion: "latest"},
	}))

	// Handler pin "sso" -> "vault-plugin" expands to auth-handler-vault-plugin, never bare provider "vault-plugin".
	ssoKeys := expandPluginCacheKeys(ctx, "sso", "")
	assert.Contains(t, ssoKeys, "auth-handler-vault-plugin")
	assert.NotContains(t, ssoKeys, "vault-plugin")

	// Official provider "warehouse" -> "warehouse-plugin" expands to provider key, never auth-handler-warehouse-plugin.
	whKeys := expandPluginCacheKeys(ctx, "warehouse", "")
	assert.Contains(t, whKeys, "warehouse-plugin")
	assert.NotContains(t, whKeys, "auth-handler-warehouse-plugin")

	// Reverse-mapping invalidates official provider and auth-handler names from their CatalogRef artifact names.
	descCache := plugin.NewDescriptorCache(t.TempDir(), 0)
	require.NoError(t, descCache.Put("warehouse", provider.Descriptor{
		Name:         "warehouse",
		APIVersion:   "v1",
		Version:      semver.MustParse("1.0.0"),
		Capabilities: []provider.Capability{provider.CapabilityFrom},
	}))
	invalidateProviderDescriptorAliases(ctx, descCache, "warehouse-plugin")
	assert.Nil(t, descCache.Get("warehouse"))

	infoCache := plugin.NewAuthHandlerInfoCache(t.TempDir(), 0)
	require.NoError(t, infoCache.Put("okta", plugin.AuthHandlerInfo{
		Name:  "okta",
		Flows: []authpkg.Flow{authpkg.FlowDeviceCode},
	}))
	invalidateAuthHandlerInfoAliases(ctx, infoCache, "okta-handler")
	assert.Nil(t, infoCache.Get("okta"))

	// Logout hints reverse-map removed artifact names to official and config-pinned handler names.
	assert.Equal(t, []string{"okta"}, resolveAuthHandlerLogoutNames(ctx, "okta-handler"))
	assert.Equal(t, []string{"sso"}, resolveAuthHandlerLogoutNames(ctx, "vault-plugin"))
	assert.Equal(t, []string{"sso"}, resolveAuthHandlerLogoutNames(ctx, "sso", "vault-plugin"))
}
