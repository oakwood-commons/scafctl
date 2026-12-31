// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package serve

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/Masterminds/semver/v3"
	"github.com/go-logr/logr"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/cmdinfo"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/httpc"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin"
	"github.com/oakwood-commons/scafctl/pkg/provider/official"
	"github.com/oakwood-commons/scafctl/pkg/provider/schemahelper"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/bundler"
	"github.com/oakwood-commons/scafctl/pkg/solution/prepare"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestEmitStartupWarnings verifies that startup warnings are written to
// stderr, never stdout, matching the user-visible behavior runServe relies on
// under the default logging level (which discards Info and would otherwise
// swallow a security warning).
func TestEmitStartupWarnings(t *testing.T) {
	outBuf := &bytes.Buffer{}
	errBuf := &bytes.Buffer{}
	io := terminal.NewIOStreams(nil, outBuf, errBuf, false)
	w := writer.New(io, settings.NewCliParams())

	emitStartupWarnings(w, []string{"private IP ranges are allowed", "proxy resolution is trusted"})

	assert.Empty(t, outBuf.String(), "startup warnings must not be written to stdout")
	assert.Contains(t, errBuf.String(), "private IP ranges are allowed")
	assert.Contains(t, errBuf.String(), "proxy resolution is trusted")
}

// TestEmitStartupWarnings_Empty verifies that no warnings produces no output
// on either stream.
func TestEmitStartupWarnings_Empty(t *testing.T) {
	outBuf := &bytes.Buffer{}
	errBuf := &bytes.Buffer{}
	io := terminal.NewIOStreams(nil, outBuf, errBuf, false)
	w := writer.New(io, settings.NewCliParams())

	emitStartupWarnings(w, nil)

	assert.Empty(t, outBuf.String())
	assert.Empty(t, errBuf.String())
}

func TestBuildServerPluginFetcherOverrides_EnforcesStrictAndNoLocalBuilds(t *testing.T) {
	t.Parallel()

	perCat := map[string]catalog.PluginPolicy{
		"corp": {AllowAll: true},
	}
	overrides := buildServerPluginFetcherOverrides([]string{"corp"}, perCat, nil, true)

	assert.True(t, overrides.DisallowLocalBuilds, "server must disallow local plugin builds")
	assert.True(t, overrides.NoCache)
	assert.Equal(t, []string{"corp"}, overrides.AllowedCatalogs)
	assert.Equal(t, []string{"corp"}, overrides.ChainAllowedCatalogs)
	assert.Equal(t, perCat, overrides.PerCatalogArtifacts)
	require.NotNil(t, overrides.ChainMode)
	assert.Equal(t, catalog.ChainModeStrict, *overrides.ChainMode, "server must enforce strict plugin chain mode")
}

func TestCommandServe(t *testing.T) {
	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()

	cmd := CommandServe(cliParams, ioStreams, "scafctl")

	require.NotNil(t, cmd)
	assert.Equal(t, "serve", cmd.Use)
	assert.NotEmpty(t, cmd.Short)
	assert.NotEmpty(t, cmd.Long)
	assert.True(t, cmd.SilenceUsage)
}

// fakeBuildDeps returns a buildPreloadDepsFunc that always yields the given deps.
func fakeBuildDeps(deps []solution.PluginDependency) buildPreloadDepsFunc {
	return func(_ *official.Registry, _ *preLoadOptions, _ *logr.Logger) []solution.PluginDependency {
		return deps
	}
}

func TestPreloadVersionedOfficialProviders_EmptyDepsReturnsNil(t *testing.T) {
	fetchCalled := false
	fetch := func(_ context.Context, _ []solution.PluginDependency, _ []bundler.LockPlugin) ([]plugin.FetchResult, error) {
		fetchCalled = true
		return nil, nil
	}

	clients, err := preloadVersionedOfficialProviders(
		context.Background(),
		provider.NewCompositeRegistry(),
		official.NewRegistry(),
		fetch,
		fakeBuildDeps(nil),
	)

	require.NoError(t, err)
	assert.Nil(t, clients)
	assert.False(t, fetchCalled, "fetchPlugins must not be called when there are no deps")
}

func TestPreloadVersionedOfficialProviders_SetsCatalogOnDeps(t *testing.T) {
	var captured []solution.PluginDependency
	// Return an error to short-circuit before registration (which needs real binaries).
	fetch := func(_ context.Context, plugins []solution.PluginDependency, _ []bundler.LockPlugin) ([]plugin.FetchResult, error) {
		captured = plugins
		return nil, errors.New("stop")
	}
	deps := []solution.PluginDependency{
		{Name: "exec", Kind: solution.PluginKindProvider, Version: "1.0.0"},
		{Name: "git", Kind: solution.PluginKindProvider, Version: "2.0.0"},
	}

	_, err := preloadVersionedOfficialProviders(
		context.Background(),
		provider.NewCompositeRegistry(),
		official.NewRegistry(),
		fetch,
		fakeBuildDeps(deps),
	)

	require.Error(t, err)
	require.Len(t, captured, 2)
	for _, d := range captured {
		assert.Equal(t, official.CatalogName, d.Catalog)
	}
}

func TestPreloadVersionedOfficialProviders_NilFetchReturnsNil(t *testing.T) {
	deps := []solution.PluginDependency{
		{Name: "exec", Kind: solution.PluginKindProvider, Version: "1.0.0"},
	}

	clients, err := preloadVersionedOfficialProviders(
		context.Background(),
		provider.NewCompositeRegistry(),
		official.NewRegistry(),
		nil,
		fakeBuildDeps(deps),
	)

	require.NoError(t, err)
	assert.Nil(t, clients)
}

func TestPreloadVersionedOfficialProviders_FetchErrorWrapped(t *testing.T) {
	sentinel := errors.New("boom")
	fetch := func(_ context.Context, _ []solution.PluginDependency, _ []bundler.LockPlugin) ([]plugin.FetchResult, error) {
		return nil, sentinel
	}
	deps := []solution.PluginDependency{
		{Name: "exec", Kind: solution.PluginKindProvider, Version: "1.0.0"},
	}

	clients, err := preloadVersionedOfficialProviders(
		context.Background(),
		provider.NewCompositeRegistry(),
		official.NewRegistry(),
		fetch,
		fakeBuildDeps(deps),
	)

	require.Error(t, err)
	assert.Nil(t, clients)
	assert.ErrorIs(t, err, sentinel)
	assert.Contains(t, err.Error(), "fetching official providers")
}

func TestPreloadVersionedOfficialProviders_ReleasesPinsOnFetchError(t *testing.T) {
	released := 0
	results := []plugin.FetchResult{
		{Name: "exec", Release: func() { released++ }},
		{Name: "git", Release: func() { released++ }},
		{Name: "nopin"}, // nil Release must be skipped without panicking
	}
	fetch := func(_ context.Context, _ []solution.PluginDependency, _ []bundler.LockPlugin) ([]plugin.FetchResult, error) {
		return results, errors.New("boom")
	}
	deps := []solution.PluginDependency{
		{Name: "exec", Kind: solution.PluginKindProvider, Version: "1.0.0"},
	}

	_, err := preloadVersionedOfficialProviders(
		context.Background(),
		provider.NewCompositeRegistry(),
		official.NewRegistry(),
		fetch,
		fakeBuildDeps(deps),
	)

	require.Error(t, err)
	assert.Equal(t, 2, released, "Release must run for each pinned result even on fetch error")
}

func TestCommandServe_HasOpenAPISubcommand(t *testing.T) {
	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()

	cmd := CommandServe(cliParams, ioStreams, "scafctl")

	subCmds := cmd.Commands()
	require.Len(t, subCmds, 1, "should retain hidden openapi alias")
	assert.Equal(t, "openapi", subCmds[0].Name())
	assert.True(t, subCmds[0].Hidden, "serve openapi should be hidden so serve has no visible subcommands")
	assert.Empty(t, subCmds[0].Deprecated, "must not set Cobra Deprecated field which writes to OutOrStderr/SetOut")
	assert.Contains(t, subCmds[0].Annotations[cmdinfo.DeprecationAnnotationKey], "scafctl get openapi")
}

func TestCommandServe_Flags(t *testing.T) {
	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()

	cmd := CommandServe(cliParams, ioStreams, "scafctl")

	flags := []string{"host", "port", "tls-cert", "tls-key", "enable-tls", "api-version"}
	for _, flagName := range flags {
		f := cmd.Flags().Lookup(flagName)
		assert.NotNilf(t, f, "expected flag %q to be registered", flagName)
	}
}

func TestCommandOpenAPI(t *testing.T) {
	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()

	cmd := CommandOpenAPI(cliParams, ioStreams)

	require.NotNil(t, cmd)
	assert.Equal(t, "openapi", cmd.Use)
	assert.NotEmpty(t, cmd.Short)
	assert.True(t, cmd.SilenceUsage)
}

func TestCommandOpenAPI_Flags(t *testing.T) {
	cliParams := settings.NewCliParams()
	cliParams.BinaryName = "mycli"
	ioStreams, _, _ := terminal.NewTestIOStreams()

	cmd := CommandOpenAPI(cliParams, ioStreams)

	assert.Nil(t, cmd.Flags().Lookup("format"), "--format flag must not exist on serve openapi")

	outputFlag := cmd.Flags().Lookup("output")
	require.NotNil(t, outputFlag)
	assert.Equal(t, "json", outputFlag.DefValue)
	assert.Equal(t, "o", outputFlag.Shorthand)

	outputFileFlag := cmd.Flags().Lookup("output-file")
	require.NotNil(t, outputFileFlag)
	assert.Empty(t, outputFileFlag.DefValue)
	assert.Empty(t, outputFileFlag.Shorthand)

	assert.Contains(t, cmd.Example, "mycli get openapi -o yaml --output-file openapi.yaml")
	assert.True(t, cmd.Hidden)
	assert.Empty(t, cmd.Deprecated)
	assert.Equal(t, "use 'mycli get openapi' instead", cmd.Annotations[cmdinfo.DeprecationAnnotationKey])
}

func TestCommandOpenAPI_Execution(t *testing.T) {
	t.Parallel()

	t.Run("default json to stdout with SetOut preserves valid JSON and warns on stderr", func(t *testing.T) {
		t.Parallel()
		cliParams := settings.NewCliParams()
		cliParams.BinaryName = "mycli"
		ioStreams, out, errOut := terminal.NewTestIOStreams()

		cmd := CommandOpenAPI(cliParams, ioStreams)
		cmd.SetOut(out)
		cmd.SetArgs([]string{"-o", "json"})
		require.NoError(t, cmd.Execute())

		var spec map[string]any
		require.NoError(t, json.Unmarshal(out.Bytes(), &spec), "stdout must remain pure JSON when SetOut(out) is configured")
		assert.Contains(t, spec, "openapi")
		assert.NotContains(t, out.String(), "deprecated")
		assert.Contains(t, errOut.String(), `Command "openapi" is deprecated, use 'mycli get openapi' instead`)
		assert.NotContains(t, errOut.String(), "scafctl")
	})

	t.Run("-o yaml to stdout with SetOut keeps stdout clean and warns on stderr", func(t *testing.T) {
		t.Parallel()
		cliParams := settings.NewCliParams()
		ioStreams, out, errOut := terminal.NewTestIOStreams()

		cmd := CommandOpenAPI(cliParams, ioStreams)
		cmd.SetOut(out)
		cmd.SetErr(errOut)
		cmd.SetArgs([]string{"-o", "yaml"})
		require.NoError(t, cmd.Execute())

		assert.Contains(t, out.String(), "openapi:")
		assert.NotContains(t, out.String(), "deprecated")
		assert.Contains(t, errOut.String(), `Command "openapi" is deprecated, use 'scafctl get openapi' instead`)
	})

	t.Run("-o yaml to file via --output-file", func(t *testing.T) {
		t.Parallel()
		cliParams := settings.NewCliParams()
		ioStreams, out, errOut := terminal.NewTestIOStreams()
		outPath := t.TempDir() + "/openapi.yaml"

		cmd := CommandOpenAPI(cliParams, ioStreams)
		cmd.SetOut(out)
		cmd.SetArgs([]string{"-o", "yaml", "--output-file", outPath})
		require.NoError(t, cmd.Execute())
		assert.Contains(t, out.String(), "OpenAPI spec written to")
		assert.Contains(t, errOut.String(), `Command "openapi" is deprecated`)
	})

	t.Run("nil IOStreams falls back to Cobra ErrOrStderr without contaminating SetOut", func(t *testing.T) {
		t.Parallel()
		cliParams := settings.NewCliParams()
		var stdout, stderr bytes.Buffer

		cmd := CommandOpenAPI(cliParams, nil)
		cmd.SetOut(&stdout)
		cmd.SetErr(&stderr)
		cmd.SetArgs([]string{"-o", "json"})
		err := cmd.Execute()
		require.Error(t, err)
		assert.Empty(t, stdout.String())
		assert.Contains(t, stderr.String(), `Command "openapi" is deprecated, use 'scafctl get openapi' instead`)
	})

	t.Run("invalid -o format errors", func(t *testing.T) {
		t.Parallel()
		cliParams := settings.NewCliParams()
		ioStreams, out, errOut := terminal.NewTestIOStreams()

		cmd := CommandOpenAPI(cliParams, ioStreams)
		cmd.SetOut(out)
		cmd.SetArgs([]string{"-o", "xml"})
		err := cmd.Execute()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "unsupported output format")
		assert.Empty(t, out.String())
		assert.Contains(t, errOut.String(), `Command "openapi" is deprecated`)
	})
}

func BenchmarkCommandServe(b *testing.B) {
	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	for b.Loop() {
		CommandServe(cliParams, ioStreams, "scafctl")
	}
}

func TestPreloadOfficialProviders_SkipsRegistered(t *testing.T) {
	ctx := context.Background()
	reg, err := builtin.DefaultRegistry(ctx)
	require.NoError(t, err)

	// Create an official registry containing "http" which is already a builtin.
	// preloadOfficialProviders should skip it since it's already registered.
	officialReg := official.NewRegistryFrom([]official.Provider{
		{Name: "http", DefaultVersion: "latest"},
	})

	// No plugin fetcher needed -- all providers are already registered
	clients, preloadErr := preloadOfficialProviders(ctx, reg, officialReg, nil)
	assert.NoError(t, preloadErr)
	assert.Empty(t, clients)
}

func TestPreloadOfficialProviders_NilFetcher(t *testing.T) {
	ctx := context.Background()
	reg := provider.NewRegistry()
	officialReg := official.NewRegistry()

	// Without a fetcher, should return nil (not panic)
	clients, preloadErr := preloadOfficialProviders(ctx, reg, officialReg, nil)
	assert.Nil(t, clients)
	assert.Nil(t, preloadErr)
}

func TestBuildPluginPool_AuthWiring(t *testing.T) {
	// When an auth registry is in context, buildPluginPool should wire
	// auth client options into the pool.
	authReg := auth.NewRegistry()
	ctx := auth.WithRegistry(context.Background(), authReg)
	reg := provider.NewRegistry()
	lgr := logr.Discard()
	cfg := &config.Config{
		APIServer: config.APIServerConfig{
			Plugins: config.APIPluginConfig{
				AllowExternal: true,
			},
		},
	}

	pool := buildPluginPool(ctx, cfg, nil, reg, &lgr, nil, nil)
	defer pool.Shutdown()

	// Pool should have been created (non-nil) with auth options forwarded.
	// We can't inspect internal opts directly, but verify pool is functional.
	assert.NotNil(t, pool)
}

func TestBuildPluginPool_SanitizesEnv(t *testing.T) {
	// API server pools should sanitize env by default (the default is true).
	ctx := context.Background()
	reg := provider.NewRegistry()
	lgr := logr.Discard()
	cfg := &config.Config{
		APIServer: config.APIServerConfig{
			Plugins: config.APIPluginConfig{
				AllowExternal: false,
			},
		},
	}

	pool := buildPluginPool(ctx, cfg, nil, reg, &lgr, nil, nil)
	defer pool.Shutdown()

	// API server pools sanitize env by default
	assert.True(t, pool.SanitizeEnv())
}

func TestBuildPluginPool_HostStaticMetadata(t *testing.T) {
	// The API server pool should carry a host-static base config reporting the
	// "api" entrypoint so pooled plugins receive host runtime metadata.
	ctx := context.Background()
	reg := provider.NewRegistry()
	lgr := logr.Discard()
	cfg := &config.Config{
		APIServer: config.APIServerConfig{
			Plugins: config.APIPluginConfig{
				AllowExternal: false,
			},
		},
	}

	pool := buildPluginPool(ctx, cfg, nil, reg, &lgr, nil, nil)
	defer pool.Shutdown()

	base := pool.BaseProviderConfig()
	raw, ok := base.Settings["metadata"]
	require.True(t, ok, "base config should carry host metadata settings")

	var meta map[string]any
	require.NoError(t, json.Unmarshal(raw, &meta))
	assert.Equal(t, prepare.EntrypointAPI, meta["entrypoint"])
	assert.Contains(t, meta, "buildVersion")
}

func TestBuildPluginPool_AllowedPlugins(t *testing.T) {
	ctx := context.Background()
	reg := provider.NewRegistry()
	lgr := logr.Discard()
	cfg := &config.Config{
		APIServer: config.APIServerConfig{
			Plugins: config.APIPluginConfig{
				AllowExternal:  true,
				AllowedPlugins: []string{"foo", "bar"},
			},
		},
	}

	pool := buildPluginPool(ctx, cfg, nil, reg, &lgr, nil, []string{"foo", "bar"})
	defer pool.Shutdown()

	// Verify that a non-allowed plugin is rejected
	_, err := pool.EnsureAndAcquire(ctx, []solution.PluginDependency{
		{Name: "not-allowed", Kind: solution.PluginKindProvider},
	})
	assert.ErrorIs(t, err, plugin.ErrPluginNotAllowed)
}

func TestBuildPluginPool_GRPCMaxMessageSize(t *testing.T) {
	// When cfg.Plugins.GRPCMaxMessageSize is non-zero, buildPluginPool should
	// wire it as a client option so plugin processes use the configured limit.
	ctx := context.Background()
	reg := provider.NewRegistry()
	lgr := logr.Discard()
	cfg := &config.Config{
		APIServer: config.APIServerConfig{
			Plugins: config.APIPluginConfig{AllowExternal: true},
		},
		Plugins: config.PluginsConfig{
			GRPCMaxMessageSize: 128 * 1024 * 1024, // 128 MB
		},
	}

	pool := buildPluginPool(ctx, cfg, nil, reg, &lgr, nil, nil)
	defer pool.Shutdown()

	// Exactly one client option should have been added (the gRPC max message size).
	assert.Equal(t, 1, pool.ClientOptsLen(), "pool should have exactly one client opt for gRPC max message size")
}

func TestBuildPluginPool_GRPCMaxMessageSizeZeroIsNoop(t *testing.T) {
	// When cfg.Plugins.GRPCMaxMessageSize is zero (default), no extra client
	// option should be added -- connectPlugin will use the default internally.
	ctx := context.Background()
	reg := provider.NewRegistry()
	lgr := logr.Discard()
	cfg := &config.Config{
		APIServer: config.APIServerConfig{
			Plugins: config.APIPluginConfig{AllowExternal: true},
		},
	}

	pool := buildPluginPool(ctx, cfg, nil, reg, &lgr, nil, nil)
	defer pool.Shutdown()

	assert.Equal(t, 0, pool.ClientOptsLen(), "zero GRPCMaxMessageSize should not add a client opt")
}

func TestBuildVersionedPluginPool_AuthWiring(t *testing.T) {
	// When an auth registry is in context, buildVersionedPluginPool should wire
	// auth client options into the version pool.
	authReg := auth.NewRegistry()
	ctx := auth.WithRegistry(context.Background(), authReg)
	reg := provider.NewCompositeRegistry()
	lgr := logr.Discard()
	cfg := &config.Config{
		APIServer: config.APIServerConfig{
			Plugins: config.APIPluginConfig{
				AllowExternal: true,
			},
		},
	}

	pool := buildVersionedPluginPool(ctx, cfg, nil, reg, &lgr, nil, nil)
	defer pool.Shutdown()

	// Pool should have been created (non-nil) with auth options forwarded.
	assert.NotNil(t, pool)
}

func TestBuildVersionedPluginPool_SanitizesEnv(t *testing.T) {
	// API server pools should sanitize env by default (the default is true).
	ctx := context.Background()
	reg := provider.NewCompositeRegistry()
	lgr := logr.Discard()
	cfg := &config.Config{
		APIServer: config.APIServerConfig{
			Plugins: config.APIPluginConfig{
				AllowExternal: false,
			},
		},
	}

	pool := buildVersionedPluginPool(ctx, cfg, nil, reg, &lgr, nil, nil)
	defer pool.Shutdown()

	// API server pools sanitize env by default
	assert.True(t, pool.SanitizeEnv())
}

func TestBuildVersionedPluginPool_HostStaticMetadata(t *testing.T) {
	// The API server pool should carry a host-static base config reporting the
	// "api" entrypoint so pooled plugins receive host runtime metadata.
	ctx := context.Background()
	reg := provider.NewCompositeRegistry()
	lgr := logr.Discard()
	cfg := &config.Config{
		APIServer: config.APIServerConfig{
			Plugins: config.APIPluginConfig{
				AllowExternal: false,
			},
		},
	}

	pool := buildVersionedPluginPool(ctx, cfg, nil, reg, &lgr, nil, nil)
	defer pool.Shutdown()

	base := pool.BaseProviderConfig()
	raw, ok := base.Settings["metadata"]
	require.True(t, ok, "base config should carry host metadata settings")

	var meta map[string]any
	require.NoError(t, json.Unmarshal(raw, &meta))
	assert.Equal(t, prepare.EntrypointAPI, meta["entrypoint"])
	assert.Contains(t, meta, "buildVersion")
}

func TestBuildVersionedPluginPool_AllowedPlugins(t *testing.T) {
	ctx := context.Background()
	reg := provider.NewCompositeRegistry()
	lgr := logr.Discard()
	cfg := &config.Config{
		APIServer: config.APIServerConfig{
			Plugins: config.APIPluginConfig{
				AllowExternal:  true,
				AllowedPlugins: []string{"foo", "bar"},
			},
		},
	}

	pool := buildVersionedPluginPool(ctx, cfg, nil, reg, &lgr, nil, map[string]catalog.PluginPolicy{
		"official": {Plugins: []string{"foo", "bar"}},
	})
	defer pool.Shutdown()

	// Verify that a non-allowed plugin is rejected. The dependency is
	// catalog-qualified so it clears the unresolved-catalog guard and reaches
	// the per-catalog allowlist gate.
	_, err := pool.EnsureAndAcquire(ctx, []solution.PluginDependency{
		{Name: "not-allowed", Catalog: "official", Kind: solution.PluginKindProvider},
	})
	assert.ErrorIs(t, err, plugin.ErrPluginNotAllowed)
}

func TestBuildVersionedPluginPool_GRPCMaxMessageSize(t *testing.T) {
	// When cfg.Plugins.GRPCMaxMessageSize is non-zero, buildVersionedPluginPool should
	// wire it as a client option so plugin processes use the configured limit.
	ctx := context.Background()
	reg := provider.NewCompositeRegistry()
	lgr := logr.Discard()
	cfg := &config.Config{
		APIServer: config.APIServerConfig{
			Plugins: config.APIPluginConfig{AllowExternal: true},
		},
		Plugins: config.PluginsConfig{
			GRPCMaxMessageSize: 128 * 1024 * 1024, // 128 MB
		},
	}

	pool := buildVersionedPluginPool(ctx, cfg, nil, reg, &lgr, nil, nil)
	defer pool.Shutdown()

	// Exactly one client option should have been added (the gRPC max message size).
	assert.Equal(t, 1, pool.ClientOptsLen(), "pool should have exactly one client opt for gRPC max message size")
}

func TestBuildVersionedPluginPool_GRPCMaxMessageSizeZeroIsNoop(t *testing.T) {
	// When cfg.Plugins.GRPCMaxMessageSize is zero (default), no extra client
	// option should be added -- connectPlugin will use the default internally.
	ctx := context.Background()
	reg := provider.NewCompositeRegistry()
	lgr := logr.Discard()
	cfg := &config.Config{
		APIServer: config.APIServerConfig{
			Plugins: config.APIPluginConfig{AllowExternal: true},
		},
	}

	pool := buildVersionedPluginPool(ctx, cfg, nil, reg, &lgr, nil, nil)
	defer pool.Shutdown()

	assert.Equal(t, 0, pool.ClientOptsLen(), "zero GRPCMaxMessageSize should not add a client opt")
}

func TestBuildPreloadDeps(t *testing.T) {
	tests := []struct {
		name         string
		providers    []official.Provider
		registered   []string
		allowed      []string // nil means no allowlist (allow all)
		wantDepNames []string
	}{
		{
			name: "allowlist filters to only permitted providers",
			providers: []official.Provider{
				{Name: "exec", DefaultVersion: "1.0.0"},
				{Name: "git", DefaultVersion: "1.0.0"},
				{Name: "directory", DefaultVersion: "1.0.0"},
			},
			allowed:      []string{"exec", "directory"},
			wantDepNames: []string{"exec", "directory"},
		},
		{
			name: "nil allowlist permits all providers",
			providers: []official.Provider{
				{Name: "exec", DefaultVersion: "1.0.0"},
				{Name: "hcl", DefaultVersion: "1.0.0"},
			},
			allowed:      nil,
			wantDepNames: []string{"exec", "hcl"},
		},
		{
			name: "allowlist with no matches produces empty deps",
			providers: []official.Provider{
				{Name: "exec", DefaultVersion: "1.0.0"},
			},
			allowed:      []string{"nonexistent"},
			wantDepNames: nil,
		},
		{
			name: "already-registered providers are skipped",
			providers: []official.Provider{
				{Name: "http", DefaultVersion: "1.0.0"},
				{Name: "hcl", DefaultVersion: "1.0.0"},
			},
			registered:   []string{"http"},
			wantDepNames: []string{"hcl"},
		},
		{
			name: "combined allowlist and already registered",
			providers: []official.Provider{
				{Name: "http", DefaultVersion: "1.0.0"},
				{Name: "hcl", DefaultVersion: "1.0.0"},
				{Name: "directory", DefaultVersion: "1.0.0"},
			},
			registered:   []string{"http"},
			allowed:      []string{"http", "hcl"},
			wantDepNames: []string{"hcl"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			officialReg := official.NewRegistryFrom(tt.providers)

			var reg *provider.Registry
			if len(tt.registered) > 0 {
				reg, _ = builtin.DefaultRegistry(context.Background())
			} else {
				reg = provider.NewRegistry()
			}

			var options preLoadOptions
			if tt.allowed != nil {
				options.allowedPlugins = make(map[string]bool, len(tt.allowed))
				for _, a := range tt.allowed {
					options.allowedPlugins[a] = true
				}
			}

			lgr := logr.Discard()
			deps := buildPreloadDeps(officialReg, reg, &options, &lgr)

			var gotNames []string
			for _, d := range deps {
				gotNames = append(gotNames, d.Name)
			}

			assert.ElementsMatch(t, tt.wantDepNames, gotNames)
		})
	}
}

func TestConfigurePreloadOptions(t *testing.T) {
	tests := []struct {
		name           string
		perCatalog     map[string]catalog.PluginPolicy
		catalogName    string
		wantOptsLen    int
		wantNilAllowed bool
		wantAllowed    map[string]bool
	}{
		{
			name:           "nil perCatalog applies no filter",
			perCatalog:     nil,
			catalogName:    "official",
			wantOptsLen:    0,
			wantNilAllowed: true,
		},
		{
			name:           "wildcard policy applies no filter",
			perCatalog:     map[string]catalog.PluginPolicy{"official": {AllowAll: true}},
			catalogName:    "official",
			wantOptsLen:    0,
			wantNilAllowed: true,
		},
		{
			name:           "catalog absent from map denies all",
			perCatalog:     map[string]catalog.PluginPolicy{"other": {Plugins: []string{"foo"}}},
			catalogName:    "official",
			wantOptsLen:    1,
			wantNilAllowed: false,
			wantAllowed:    map[string]bool{},
		},
		{
			name:           "explicit list filters to named plugins",
			perCatalog:     map[string]catalog.PluginPolicy{"official": {Plugins: []string{"exec", "git"}}},
			catalogName:    "official",
			wantOptsLen:    1,
			wantNilAllowed: false,
			wantAllowed:    map[string]bool{"exec": true, "git": true},
		},
		{
			name:           "empty map with catalog absent denies all",
			perCatalog:     map[string]catalog.PluginPolicy{},
			catalogName:    "official",
			wantOptsLen:    1,
			wantNilAllowed: false,
			wantAllowed:    map[string]bool{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := configurePreloadOptions(tt.perCatalog, nil, tt.catalogName)

			assert.Len(t, opts, tt.wantOptsLen)

			options := &preLoadOptions{}
			for _, opt := range opts {
				opt(options)
			}

			if tt.wantNilAllowed {
				assert.Nil(t, options.allowedPlugins)
			} else {
				require.NotNil(t, options.allowedPlugins)
				assert.Equal(t, tt.wantAllowed, options.allowedPlugins)
			}
		})
	}
}

func TestPluginCacheMaxSize(t *testing.T) {
	tests := []struct {
		name    string
		input   string
		want    int64
		wantErr bool
	}{
		{
			name:  "empty uses default",
			input: "",
			want:  512 * 1024 * 1024,
		},
		{
			name:  "explicit MB",
			input: "256MB",
			want:  256 * 1024 * 1024,
		},
		{
			name:  "explicit GB",
			input: "2GB",
			want:  2 * 1024 * 1024 * 1024,
		},
		{
			name:  "lowercase",
			input: "128mb",
			want:  128 * 1024 * 1024,
		},
		{
			name:    "invalid string",
			input:   "not-a-size",
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &config.Config{}
			cfg.APIServer.Plugins.DiskCacheMaxSize = tt.input

			got, err := pluginCacheMaxSize(cfg)
			if tt.wantErr {
				assert.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

// mockServerModeHandler embeds MockHandler and implements auth.ServerMode.
type mockServerModeHandler struct {
	*auth.MockHandler
	ActivateErr   error
	ActivateCalls []json.RawMessage
}

func newMockServerModeHandler(name string) *mockServerModeHandler {
	return &mockServerModeHandler{
		MockHandler: auth.NewMockHandler(name),
	}
}

func (m *mockServerModeHandler) ActivateServerMode(_ context.Context, settings json.RawMessage) error {
	m.ActivateCalls = append(m.ActivateCalls, settings)
	return m.ActivateErr
}

var _ auth.ServerMode = (*mockServerModeHandler)(nil)

func TestActivateAuthPluginServerMode_EmptyAuthPlugins(t *testing.T) {
	lgr := logr.Discard()
	registry := auth.NewRegistry()
	cfg := &config.Config{}

	err := activateAuthPluginServerMode(context.Background(), registry, cfg, &lgr)

	require.NoError(t, err)
}

func TestActivateAuthPluginServerMode_NilRegistry(t *testing.T) {
	lgr := logr.Discard()
	cfg := &config.Config{}
	cfg.APIServer.Auth.Handlers = map[string]any{
		"entra": map[string]any{"clientId": "abc"},
	}

	err := activateAuthPluginServerMode(context.Background(), nil, cfg, &lgr)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "auth registry not available for server-mode activation")
}

func TestActivateAuthPluginServerMode_HandlerNotFound(t *testing.T) {
	lgr := logr.Discard()
	registry := auth.NewRegistry()
	cfg := &config.Config{}
	cfg.APIServer.Auth.Handlers = map[string]any{
		"missing": map[string]any{"clientId": "abc"},
	}

	err := activateAuthPluginServerMode(context.Background(), registry, cfg, &lgr)

	require.Error(t, err)
	assert.Contains(t, err.Error(), `auth handler "missing" not found in registry`)
}

func TestActivateAuthPluginServerMode_HandlerDoesNotSupportServerMode(t *testing.T) {
	lgr := logr.Discard()
	registry := auth.NewRegistry()
	// MockHandler does NOT implement ServerMode.
	handler := auth.NewMockHandler("basic")
	require.NoError(t, registry.Register(handler))

	cfg := &config.Config{}
	cfg.APIServer.Auth.Handlers = map[string]any{
		"basic": map[string]any{"clientId": "abc"},
	}

	err := activateAuthPluginServerMode(context.Background(), registry, cfg, &lgr)

	require.Error(t, err)
	assert.Contains(t, err.Error(), `auth handler "basic" does not support server mode`)
}

func TestActivateAuthPluginServerMode_NilSettings(t *testing.T) {
	lgr := logr.Discard()
	registry := auth.NewRegistry()
	handler := newMockServerModeHandler("entra")
	require.NoError(t, registry.Register(handler))

	cfg := &config.Config{}
	// Key exists but value is nil.
	cfg.APIServer.Auth.Handlers = map[string]any{
		"entra": nil,
	}

	err := activateAuthPluginServerMode(context.Background(), registry, cfg, &lgr)

	require.Error(t, err)
	assert.Contains(t, err.Error(), `auth handler "entra" has no server mode settings configured`)
}

func TestActivateAuthPluginServerMode_ActivateError(t *testing.T) {
	lgr := logr.Discard()
	registry := auth.NewRegistry()
	handler := newMockServerModeHandler("entra")
	handler.ActivateErr = errors.New("plugin crashed")
	require.NoError(t, registry.Register(handler))

	cfg := &config.Config{}
	cfg.APIServer.Auth.Handlers = map[string]any{
		"entra": map[string]any{"clientId": "abc", "tenantId": "xyz"},
	}

	err := activateAuthPluginServerMode(context.Background(), registry, cfg, &lgr)

	require.Error(t, err)
	assert.Contains(t, err.Error(), `activating server mode on auth handler "entra"`)
	assert.Contains(t, err.Error(), "plugin crashed")
}

func TestActivateAuthPluginServerMode_Success(t *testing.T) {
	lgr := logr.Discard()
	registry := auth.NewRegistry()
	handler := newMockServerModeHandler("entra")
	require.NoError(t, registry.Register(handler))

	cfg := &config.Config{}
	cfg.APIServer.Auth.Handlers = map[string]any{
		"entra": map[string]any{"clientId": "abc", "tenantId": "xyz"},
	}

	err := activateAuthPluginServerMode(context.Background(), registry, cfg, &lgr)

	require.NoError(t, err)
	require.Len(t, handler.ActivateCalls, 1)
	// Verify settings were passed as marshaled JSON.
	var got map[string]any
	require.NoError(t, json.Unmarshal(handler.ActivateCalls[0], &got))
	assert.Equal(t, "abc", got["clientId"])
	assert.Equal(t, "xyz", got["tenantId"])
}

func TestActivateAuthPluginServerMode_MultipleHandlers(t *testing.T) {
	lgr := logr.Discard()
	registry := auth.NewRegistry()
	h1 := newMockServerModeHandler("entra")
	h2 := newMockServerModeHandler("github")
	require.NoError(t, registry.Register(h1))
	require.NoError(t, registry.Register(h2))

	cfg := &config.Config{}
	cfg.APIServer.Auth.Handlers = map[string]any{
		"entra":  map[string]any{"clientId": "abc"},
		"github": map[string]any{"appId": "123"},
	}

	err := activateAuthPluginServerMode(context.Background(), registry, cfg, &lgr)

	require.NoError(t, err)
	assert.Len(t, h1.ActivateCalls, 1)
	assert.Len(t, h2.ActivateCalls, 1)
}

func TestAuthPluginSettings_NotFound(t *testing.T) {
	cfg := &config.Config{}
	cfg.APIServer.Auth.Handlers = map[string]any{}

	data, err := authPluginSettings(cfg, "missing")

	require.NoError(t, err)
	assert.Nil(t, data)
}

func TestAuthPluginSettings_NilValue(t *testing.T) {
	cfg := &config.Config{}
	cfg.APIServer.Auth.Handlers = map[string]any{"entra": nil}

	data, err := authPluginSettings(cfg, "entra")

	require.NoError(t, err)
	assert.Nil(t, data)
}

func TestAuthPluginSettings_Success(t *testing.T) {
	cfg := &config.Config{}
	cfg.APIServer.Auth.Handlers = map[string]any{
		"entra": map[string]any{"clientId": "abc"},
	}

	data, err := authPluginSettings(cfg, "entra")

	require.NoError(t, err)
	var got map[string]any
	require.NoError(t, json.Unmarshal(data, &got))
	assert.Equal(t, "abc", got["clientId"])
}

func TestAuthPluginSettings_UnmarshalableValue(t *testing.T) {
	cfg := &config.Config{}
	// A channel cannot be marshaled to JSON.
	cfg.APIServer.Auth.Handlers = map[string]any{
		"entra": make(chan int),
	}

	_, err := authPluginSettings(cfg, "entra")

	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to marshal auth plugin settings")
}

func TestActivateAuthPluginServerMode_MarshalError(t *testing.T) {
	lgr := logr.Discard()
	registry := auth.NewRegistry()
	handler := newMockServerModeHandler("entra")
	require.NoError(t, registry.Register(handler))

	cfg := &config.Config{}
	// A channel cannot be marshaled — triggers the authPluginSettings error path.
	cfg.APIServer.Auth.Handlers = map[string]any{
		"entra": make(chan int),
	}

	err := activateAuthPluginServerMode(context.Background(), registry, cfg, &lgr)

	require.Error(t, err)
	assert.Contains(t, err.Error(), `auth handler "entra" settings`)
}

func TestDisableNonServerModeHandlers(t *testing.T) {
	lgr := logr.Discard()
	registry := auth.NewRegistry()
	activated := newMockServerModeHandler("entra")
	inactive := auth.NewMockHandler("github")
	require.NoError(t, registry.Register(activated))
	require.NoError(t, registry.Register(inactive))

	cfg := &config.Config{}
	cfg.APIServer.Auth.Handlers = map[string]any{
		"entra": map[string]any{"clientId": "abc"},
	}

	disableNonServerModeHandlers(registry, cfg, &lgr)

	// "entra" should still work (not disabled).
	h, err := registry.Get("entra")
	require.NoError(t, err)
	assert.False(t, auth.IsDisabled(h))

	// "github" should be disabled.
	h2, err := registry.Get("github")
	require.NoError(t, err)
	assert.True(t, auth.IsDisabled(h2))

	_, tokenErr := h2.GetToken(context.Background(), auth.TokenOptions{})
	require.Error(t, tokenErr)
	assert.ErrorIs(t, tokenErr, auth.ErrHandlerDisabled)
	assert.Contains(t, tokenErr.Error(), "not configured for server mode")
}

func TestDisableNonServerModeHandlers_NoAuthHandlers(t *testing.T) {
	lgr := logr.Discard()
	registry := auth.NewRegistry()
	handler := auth.NewMockHandler("github")
	require.NoError(t, registry.Register(handler))

	cfg := &config.Config{}
	// No auth handlers configured — all handlers get disabled.
	cfg.APIServer.Auth.Handlers = nil

	disableNonServerModeHandlers(registry, cfg, &lgr)

	h, err := registry.Get("github")
	require.NoError(t, err)
	assert.True(t, auth.IsDisabled(h))
}

func TestBuildVersionedPreloadDeps_DeniedPluginsAndPrecedence(t *testing.T) {
	t.Parallel()

	officialReg := official.NewRegistryFrom([]official.Provider{
		{Name: "exec", DefaultVersion: "1.0.0"},
		{Name: "git", DefaultVersion: "1.0.0"},
		{Name: "directory", DefaultVersion: "1.0.0"},
	})
	lgr := logr.Discard()

	t.Run("default nil deniedPlugins skips exec during preload", func(t *testing.T) {
		t.Parallel()
		pol, err := plugin.BuildDenyPolicy(nil, nil)
		require.NoError(t, err)
		opts := &preLoadOptions{denyPolicy: pol}

		deps := buildVersionedPreloadDeps(officialReg, opts, &lgr)
		assert.ElementsMatch(t, []string{"git", "directory"}, []string{deps[0].Name, deps[1].Name})
	})

	t.Run("explicit empty deniedPlugins allows exec preload", func(t *testing.T) {
		t.Parallel()
		pol, err := plugin.BuildDenyPolicy([]string{}, nil)
		require.NoError(t, err)
		opts := &preLoadOptions{denyPolicy: pol}

		deps := buildVersionedPreloadDeps(officialReg, opts, &lgr)
		require.Len(t, deps, 3)
	})

	t.Run("explicit allowedPlugins official/exec overrides implicit default deny", func(t *testing.T) {
		t.Parallel()
		rawAllowed := []string{"official/exec"}
		pol, err := plugin.BuildDenyPolicy(nil, rawAllowed)
		require.NoError(t, err)
		opts := &preLoadOptions{
			allowedPlugins: map[string]bool{"exec": true},
			denyPolicy:     pol,
		}

		deps := buildVersionedPreloadDeps(officialReg, opts, &lgr)
		require.Len(t, deps, 1)
		assert.Equal(t, "exec", deps[0].Name)
	})

	t.Run("normalizeServerAllowedPlugins qualifies bare official and builtin provider names", func(t *testing.T) {
		t.Parallel()
		got := normalizeServerAllowedPlugins([]string{"exec", "hcl", "internal/custom", "builtin/exec", "official/exec"}, officialReg)
		assert.Equal(t, []string{"official/exec", "hcl", "internal/custom", "builtin/exec", "official/exec"}, got)

		gotBuiltin := normalizeServerAllowedPlugins([]string{"exec", "hcl", "internal/custom"}, official.NewRegistry())
		assert.Equal(t, []string{"builtin/exec", "official/hcl", "internal/custom"}, gotBuiltin)
	})
}

func TestBuildVersionedPluginPool_DeniedPluginsAndEmbedderBinaryName(t *testing.T) {
	t.Parallel()

	ctx := settings.IntoContext(context.Background(), &settings.Run{BinaryName: "mycli"})
	reg := provider.NewCompositeRegistry()
	lgr := logr.Discard()

	// Default config (DeniedPlugins == nil) rejects exec with ErrPluginDenied.
	cfg := &config.Config{
		APIServer: config.APIServerConfig{
			Plugins: config.APIPluginConfig{
				AllowExternal: true,
			},
		},
	}
	pool := buildVersionedPluginPool(ctx, cfg, nil, reg, &lgr, nil, nil)
	defer pool.Shutdown()

	assert.Equal(t, "mycli", pool.BaseProviderConfig().BinaryName)

	_, err := pool.EnsureAndAcquire(ctx, []solution.PluginDependency{
		{Name: "exec", Catalog: "official", Kind: solution.PluginKindProvider, Version: "1.0.0"},
	})
	require.ErrorIs(t, err, plugin.ErrPluginDenied)
}

func TestAPIBaseProviderConfig_FailClosedAndExplicitSettings(t *testing.T) {
	t.Parallel()

	t.Run("strips inherited CLI proxy marker and stays fail-closed when unset", func(t *testing.T) {
		t.Parallel()
		cliCtx := httpc.WithCLIProxyDefaults(settings.IntoContext(context.Background(), &settings.Run{BinaryName: "mycli"}))
		cfg := &config.Config{}

		base := apiBaseProviderConfig(cliCtx, cfg)
		_, hasHTTP := base.Settings["httpClient"]
		assert.False(t, hasHTTP, "API base provider config must stay fail-closed even if parent ctx carries CLI proxy defaults")

		reg := provider.NewCompositeRegistry()
		lgr := logr.Discard()
		pool := buildVersionedPluginPool(cliCtx, cfg, nil, reg, &lgr, nil, nil)
		defer pool.Shutdown()
		_, poolHasHTTP := pool.BaseProviderConfig().Settings["httpClient"]
		assert.False(t, poolHasHTTP)
	})

	t.Run("propagates explicit httpClient settings to pooled API plugins", func(t *testing.T) {
		t.Parallel()
		trusted := true
		cfg := &config.Config{
			HTTPClient: config.HTTPClientConfig{
				TrustedProxy:         &trusted,
				TrustProxyResolution: &trusted,
				AllowedPrivateCIDRs:  config.PrivateCIDRList("10.0.0.0/8"),
			},
		}
		ctx := settings.IntoContext(context.Background(), &settings.Run{BinaryName: "mycli"})
		reg := provider.NewCompositeRegistry()
		lgr := logr.Discard()
		pool := buildVersionedPluginPool(ctx, cfg, nil, reg, &lgr, nil, nil)
		defer pool.Shutdown()

		raw, ok := pool.BaseProviderConfig().Settings["httpClient"]
		require.True(t, ok, "explicit httpClient config must be propagated to pooled API plugins")
		var got map[string]any
		require.NoError(t, json.Unmarshal(raw, &got))
		assert.Equal(t, true, got["trustedProxy"])
		assert.Equal(t, true, got["trustProxyResolution"])
		assert.Equal(t, []any{"10.0.0.0/8"}, got["allowedPrivateCIDRs"])
	})
}

// stubExternalProvider is a minimal provider to register in a versioned registry.
type stubExternalProvider struct{ name string }

func (p stubExternalProvider) Descriptor() *provider.Descriptor {
	return &provider.Descriptor{
		Name:         p.name,
		APIVersion:   "v1",
		Version:      semver.MustParse("1.0.0"),
		Description:  "stub",
		Capabilities: []provider.Capability{provider.CapabilityFrom},
		OutputSchemas: map[provider.Capability]*jsonschema.Schema{
			provider.CapabilityFrom: schemahelper.ObjectSchema(nil, map[string]*jsonschema.Schema{
				"value": schemahelper.StringProp("value"),
			}),
		},
	}
}

func (p stubExternalProvider) Execute(_ context.Context, _ any) (*provider.Output, error) {
	return &provider.Output{Data: map[string]any{}}, nil
}

// The pre-load registers plugins through the sandbox-wrapping registry, so it
// must be able to take a registration back: a plugin the host refuses fails the
// call, and nothing the call registered may stay behind.
func TestSandboxWrappingExternalRegistry_UnregisterExternalTakesBackARegistration(t *testing.T) {
	t.Parallel()

	inner := provider.NewCompositeRegistry()
	wrapped := sandboxWrappingExternalRegistry{inner: inner}
	version := semver.MustParse("1.0.0")
	catalog := provider.WithCatalogName("cat")

	require.NoError(t, wrapped.RegisterExternal(stubExternalProvider{name: "acme"}, catalog, provider.WithRegistrationVersion(version)))
	require.True(t, inner.HasExternal("acme", catalog))

	require.NoError(t, wrapped.UnregisterExternal("acme", version, catalog))
	assert.False(t, inner.HasExternal("acme", catalog))
}
