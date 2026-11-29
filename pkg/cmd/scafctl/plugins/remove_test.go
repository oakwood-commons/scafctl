// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugins

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/Masterminds/semver/v3"
	authpkg "github.com/oakwood-commons/scafctl/pkg/auth"
	customoauth2 "github.com/oakwood-commons/scafctl/pkg/auth/oauth2"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/paths"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/secrets"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func seedRemoveTestPlugin(t *testing.T, cacheDir, cacheKey, version string) string {
	t.Helper()
	binPath, err := plugin.NewCache(cacheDir).Put(cacheKey, version, plugin.CurrentPlatform(), []byte("fake-bin-"+version))
	require.NoError(t, err)
	return binPath
}

func TestCommandRemove_MetadataAndAliases(t *testing.T) {
	t.Parallel()

	cliParams := settings.NewCliParams()
	cliParams.BinaryName = "mycli"
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandRemove(cliParams, ioStreams, "mycli")

	assert.Equal(t, "remove <plugin-name ...>", cmd.Use)
	assert.ElementsMatch(t, []string{"uninstall", "rm", "delete"}, cmd.Aliases)
	assert.Contains(t, cmd.Long, "mycli plugins remove")
	assert.NotNil(t, cmd.Flags().Lookup("kind"))
	assert.NotNil(t, cmd.Flags().Lookup("dry-run"))
	assert.NotNil(t, cmd.Flags().Lookup("cache-dir"))
}

func TestCommandRemove_RequiresAtLeastOneArg(t *testing.T) {
	t.Parallel()

	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandRemove(cliParams, ioStreams, "scafctl")
	cmd.SetArgs([]string{})
	require.Error(t, cmd.Execute())
}

func TestRunRemove_RemovesProviderAndInvalidatesDescriptorCache(t *testing.T) {
	xdgCache := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", xdgCache)

	const bin = "mycli"
	cacheDir := settings.PluginCacheDirFor(bin)
	seedRemoveTestPlugin(t, cacheDir, "exec", "0.5.0")

	descCache := descriptorCacheFor(bin)
	require.NoError(t, descCache.Put("exec", provider.Descriptor{
		Name:         "exec",
		APIVersion:   "v1",
		Version:      semver.MustParse("0.5.0"),
		Capabilities: []provider.Capability{provider.CapabilityAction},
	}))
	require.NotNil(t, descCache.Get("exec"))

	var outBuf bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &outBuf, &outBuf, false)
	cliParams := &settings.Run{BinaryName: bin, NoColor: true}
	ctx := writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams))

	err := runRemove(ctx, &RemoveOptions{CliParams: cliParams, IOStreams: ioStreams}, []string{"exec"})
	require.NoError(t, err)
	assert.Contains(t, outBuf.String(), `Provider plugin "exec" removed from cache`)

	_, statErr := os.Stat(filepath.Join(cacheDir, "exec"))
	assert.True(t, os.IsNotExist(statErr))
	assert.Nil(t, descCache.Get("exec"), "descriptor cache should be invalidated when provider is removed")
}

func TestRunRemove_RemovesAuthHandlerAndInvalidatesInfoCacheWithLogoutHint(t *testing.T) {
	xdgCache := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", xdgCache)

	const bin = "mycli"
	cacheDir := settings.PluginCacheDirFor(bin)
	binPath := seedRemoveTestPlugin(t, cacheDir, "auth-handler-entra", "0.4.0")

	infoCache := authHandlerInfoCacheFor(bin)
	require.NoError(t, infoCache.PutForBinary("entra", binPath, plugin.AuthHandlerInfo{
		Name:        "entra",
		DisplayName: "Microsoft Entra ID",
		Flows:       []authpkg.Flow{authpkg.FlowInteractive},
	}))
	require.NotNil(t, infoCache.Get("entra"))

	// Seed a provider descriptor in mycli's cache to confirm removing an auth-handler leaves provider schemas intact.
	descCache := plugin.NewDescriptorCache(filepath.Join(settings.CacheDirFor(bin), paths.ProviderSchemaCacheDirName), 0)
	require.NoError(t, descCache.Put("exec", provider.Descriptor{
		Name:         "exec",
		APIVersion:   "v1",
		Version:      semver.MustParse("0.5.0"),
		Capabilities: []provider.Capability{provider.CapabilityAction},
	}))

	var outBuf bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &outBuf, &outBuf, false)
	cliParams := &settings.Run{BinaryName: bin, NoColor: true}
	ctx := writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams))

	err := runRemove(ctx, &RemoveOptions{CliParams: cliParams, IOStreams: ioStreams}, []string{"entra"})
	require.NoError(t, err)
	assert.Contains(t, outBuf.String(), `Auth-handler plugin "entra" removed from cache`)
	assert.Contains(t, outBuf.String(), "mycli auth logout entra")
	assert.Nil(t, infoCache.Get("entra"), "auth handler info cache should be invalidated")
	assert.NotNil(t, descCache.Get("exec"), "provider descriptor cache should remain untouched when removing auth-handler only")
}

func TestRunRemove_DualKindSelectiveAndDryRun(t *testing.T) {
	t.Parallel()

	cacheDir := t.TempDir()
	seedRemoveTestPlugin(t, cacheDir, "github", "0.5.0")
	seedRemoveTestPlugin(t, cacheDir, "auth-handler-github", "0.4.0")

	var outBuf bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &outBuf, &outBuf, false)
	cliParams := settings.NewCliParams()
	ctx := writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams))

	// Dry run leaves both directories intact.
	require.NoError(t, runRemove(ctx, &RemoveOptions{
		CliParams: cliParams,
		IOStreams: ioStreams,
		CacheDir:  cacheDir,
		DryRun:    true,
	}, []string{"github"}))
	assert.Contains(t, outBuf.String(), "Dry run: would remove 2 cached plugin(s)")
	_, errProv := os.Stat(filepath.Join(cacheDir, "github"))
	_, errAuth := os.Stat(filepath.Join(cacheDir, "auth-handler-github"))
	assert.NoError(t, errProv)
	assert.NoError(t, errAuth)

	// Selective --kind auth-handler removes only auth-handler-github.
	outBuf.Reset()
	require.NoError(t, runRemove(ctx, &RemoveOptions{
		CliParams: cliParams,
		IOStreams: ioStreams,
		CacheDir:  cacheDir,
		Kind:      "auth-handler",
	}, []string{"github"}))
	_, errProv = os.Stat(filepath.Join(cacheDir, "github"))
	_, errAuth = os.Stat(filepath.Join(cacheDir, "auth-handler-github"))
	assert.NoError(t, errProv, "provider binary must remain when --kind auth-handler is set")
	assert.True(t, os.IsNotExist(errAuth), "auth-handler binary must be removed")
}

func TestRunRemove_GuardrailsAndValidation(t *testing.T) {
	t.Parallel()

	cacheDir := t.TempDir()
	cliParams := &settings.Run{BinaryName: "mycli", NoColor: true}

	run := func(ctx context.Context, opts *RemoveOptions, args ...string) error {
		var buf bytes.Buffer
		ioStreams := terminal.NewIOStreams(nil, &buf, &buf, false)
		w := writer.New(ioStreams, cliParams)
		opts.CliParams = cliParams
		opts.IOStreams = ioStreams
		opts.CacheDir = cacheDir
		return runRemove(writer.WithWriter(ctx, w), opts, args)
	}

	// 1. Built-in provider guardrail.
	err := run(context.Background(), &RemoveOptions{}, "http")
	require.Error(t, err)
	assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))
	assert.Contains(t, err.Error(), "built-in provider")
	assert.Contains(t, err.Error(), "mycli")

	// 2. Built-in auth-handler guardrail.
	builtinHandler, err := customoauth2.New(config.CustomOAuth2Config{
		Name:         "corp-sso",
		DisplayName:  "Corp SSO",
		AuthorizeURL: "https://sso.example.com/authorize",
		ClientID:     "corp-client",
		DefaultFlow:  "interactive",
		ResponseType: "token",
	}, customoauth2.WithSecretStore(secrets.NewMockStore()))
	require.NoError(t, err)
	authReg := authpkg.NewRegistry()
	require.NoError(t, authReg.Register(builtinHandler))
	err = run(authpkg.WithRegistry(context.Background(), authReg), &RemoveOptions{}, "corp-sso")
	require.Error(t, err)
	assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))
	assert.Contains(t, err.Error(), "built-in handler")

	// 3. Custom OAuth2 config guardrail.
	cfgCtx := config.WithConfig(context.Background(), &config.Config{
		Auth: config.GlobalAuthConfig{
			CustomOAuth2: []config.CustomOAuth2Config{{Name: "quay"}},
		},
	})
	err = run(cfgCtx, &RemoveOptions{}, "quay")
	require.Error(t, err)
	assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))
	assert.Contains(t, err.Error(), "mycli auth oauth2 remove quay")

	// 4. Not installed error.
	err = run(context.Background(), &RemoveOptions{}, "nonexistent")
	require.Error(t, err)
	assert.Equal(t, exitcode.FileNotFound, exitcode.GetCode(err))
	assert.Contains(t, err.Error(), "is not installed")

	// 5. Invalid kind error.
	err = run(context.Background(), &RemoveOptions{Kind: "bogus"}, "github")
	require.Error(t, err)
	assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))

	// 6. Path traversal and @version rejection.
	for _, bad := range []string{"../etc", "foo/bar", `foo\bar`, ".", "auth-handler-", "auth-handler-.", "github@0.5.0"} {
		err = run(context.Background(), &RemoveOptions{}, bad)
		require.Error(t, err, "name=%s", bad)
		assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))
		assert.Contains(t, err.Error(), "invalid plugin name")
	}

	// 7. Symlinked cache entries are ignored (never followed).
	symlinkTarget := t.TempDir()
	require.NoError(t, os.Symlink(symlinkTarget, filepath.Join(cacheDir, "symlink-plugin")))
	err = run(context.Background(), &RemoveOptions{}, "symlink-plugin")
	require.Error(t, err)
	assert.Equal(t, exitcode.FileNotFound, exitcode.GetCode(err))
}

func TestRunRemove_RelativeDotCacheDir(t *testing.T) {
	xdgCache := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", xdgCache)
	const bin = "mycli"
	defaultPluginsDir := settings.PluginCacheDirFor(bin)
	seedRemoveTestPlugin(t, defaultPluginsDir, "rel-prov", "0.1.0")

	descCache := descriptorCacheFor(bin)
	require.NoError(t, descCache.Put("rel-prov", provider.Descriptor{
		Name:         "rel-prov",
		APIVersion:   "v1",
		Version:      semver.MustParse("0.1.0"),
		Capabilities: []provider.Capability{provider.CapabilityFrom},
	}))

	t.Chdir(defaultPluginsDir)

	var buf bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &buf, &buf, false)
	cliParams := &settings.Run{BinaryName: bin, NoColor: true}
	ctx := writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams))
	require.NoError(t, runRemove(ctx, &RemoveOptions{
		CliParams: cliParams,
		IOStreams: ioStreams,
		CacheDir:  ".",
	}, []string{"rel-prov"}))
	_, statErr := os.Stat(filepath.Join(defaultPluginsDir, "rel-prov"))
	assert.True(t, os.IsNotExist(statErr))
	assert.Nil(t, descCache.Get("rel-prov"), "relative --cache-dir pointing at default cache must still invalidate DescriptorCache")
}

func TestCommandRemove_ValidArgsFunction(t *testing.T) {
	t.Parallel()

	cacheDir := t.TempDir()
	seedRemoveTestPlugin(t, cacheDir, "exec", "0.5.0")
	seedRemoveTestPlugin(t, cacheDir, "auth-handler-entra", "0.4.0")

	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandRemove(cliParams, ioStreams, "scafctl")
	require.NoError(t, cmd.Flags().Set("cache-dir", cacheDir))

	completions, dir := cmd.ValidArgsFunction(cmd, nil, "")
	assert.Equal(t, cobra.ShellCompDirectiveNoFileComp, dir)
	assert.Equal(t, []string{"entra", "exec"}, completions)

	require.NoError(t, cmd.Flags().Set("kind", "auth-handler"))
	completionsAuth, _ := cmd.ValidArgsFunction(cmd, nil, "")
	assert.Equal(t, []string{"entra"}, completionsAuth)
}
