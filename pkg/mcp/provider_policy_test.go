// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/go-logr/logr"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/oakwood-commons/scafctl/pkg/catalog/catalogindex"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin"
	"github.com/oakwood-commons/scafctl/pkg/provider/official"
	"github.com/oakwood-commons/scafctl/pkg/provider/schemahelper"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/prepare"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMCP_ProviderPolicyEnforcement(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())

	reg, err := builtin.DefaultRegistry(context.Background())
	require.NoError(t, err)
	regClone := reg.ShallowClone()

	officialReg := official.NewRegistry()
	baseCtx := official.WithRegistry(context.Background(), officialReg)
	pool := plugin.NewPool(baseCtx, nil, regClone, logr.Discard())
	defer pool.Shutdown()

	appCfg := &config.Config{
		Providers: config.ProvidersPolicyConfig{
			Allowed: []string{"static", "cel", "message", "solution"},
			Denied:  []string{"exec"},
			PolicySources: config.ProvidersPolicySources{
				Allowed: "providers.allowed in /etc/scafctl/config.yaml",
				Denied:  "providers.denied in /etc/scafctl/config.yaml",
			},
		},
	}

	srv, err := NewServer(
		WithServerRegistry(regClone),
		WithServerPluginPool(pool),
		WithServerConfig(appCfg),
		WithServerContext(config.WithConfig(baseCtx, appCfg)),
		WithServerVersion("test"),
	)
	require.NoError(t, err)
	defer srv.Close()

	tmpDir := t.TempDir()
	allowedSolPath := filepath.Join(tmpDir, "allowed.yaml")
	require.NoError(t, os.WriteFile(allowedSolPath, []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: allowed-sol
  version: 1.0.0
spec:
  resolvers:
    greeting:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: hello-mcp
  workflow:
    actions:
      say:
        provider: message
        inputs:
          message:
            rslvr: greeting
          type: info
`), 0o600))

	execSolPath := filepath.Join(tmpDir, "exec-sol.yaml")
	require.NoError(t, os.WriteFile(execSolPath, []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: exec-sol
  version: 1.0.0
spec:
  workflow:
    actions:
      cmd:
        provider: exec
        inputs:
          command: echo blocked
`), 0o600))

	httpSolPath := filepath.Join(tmpDir, "http-sol.yaml")
	require.NoError(t, os.WriteFile(httpSolPath, []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: http-sol
  version: 1.0.0
spec:
  resolvers:
    resp:
      resolve:
        with:
          - provider: http
            inputs:
              url: https://example.com
`), 0o600))

	parentNestedPath := filepath.Join(tmpDir, "parent-nested.yaml")
	require.NoError(t, os.WriteFile(parentNestedPath, []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: parent-nested
  version: 1.0.0
spec:
  workflow:
    actions:
      nested:
        provider: solution
        inputs:
          source: `+execSolPath+`
`), 0o600))

	t.Run("list_providers filters out disallowed builtins and denied official providers without mutating registry", func(t *testing.T) {
		req := mcp.CallToolRequest{}
		req.Params.Name = "list_providers"
		req.Params.Arguments = map[string]any{}

		res, err := srv.handleListProviders(context.Background(), req)
		require.NoError(t, err)
		require.False(t, res.IsError)

		var envelope struct {
			Providers []providerItem `json:"providers"`
		}
		require.NoError(t, json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &envelope))
		names := make([]string, 0, len(envelope.Providers))
		for _, item := range envelope.Providers {
			names = append(names, item.Name)
		}
		assert.Contains(t, names, "static")
		assert.Contains(t, names, "cel")
		assert.NotContains(t, names, "http")
		assert.NotContains(t, names, "exec")
		assert.True(t, regClone.Has("http"), "shared server registry must remain intact")
	})

	t.Run("run_provider blocks denied and non-allowlisted providers and allows permitted ones", func(t *testing.T) {
		reqExec := mcp.CallToolRequest{}
		reqExec.Params.Name = "run_provider"
		reqExec.Params.Arguments = map[string]any{
			"provider": "exec",
			"inputs":   map[string]any{"command": "echo blocked"},
		}
		resExec, err := srv.handleRunProvider(context.Background(), reqExec)
		require.NoError(t, err)
		assert.True(t, resExec.IsError)
		assert.Contains(t, resExec.Content[0].(mcp.TextContent).Text, "providers.denied in /etc/scafctl/config.yaml")

		reqHTTP := mcp.CallToolRequest{}
		reqHTTP.Params.Name = "run_provider"
		reqHTTP.Params.Arguments = map[string]any{
			"provider": "http",
			"inputs":   map[string]any{"url": "https://example.com"},
		}
		resHTTP, err := srv.handleRunProvider(context.Background(), reqHTTP)
		require.NoError(t, err)
		assert.True(t, resHTTP.IsError)
		assert.Contains(t, resHTTP.Content[0].(mcp.TextContent).Text, "providers.allowed in /etc/scafctl/config.yaml")

		reqStatic := mcp.CallToolRequest{}
		reqStatic.Params.Name = "run_provider"
		reqStatic.Params.Arguments = map[string]any{
			"provider": "static",
			"inputs":   map[string]any{"value": "ok"},
		}
		resStatic, err := srv.handleRunProvider(context.Background(), reqStatic)
		require.NoError(t, err)
		assert.False(t, resStatic.IsError)
	})

	t.Run("run_solution, preview_resolvers, preview_action, dry_run_solution, and render_solution enforce policy", func(t *testing.T) {
		// Permitted solution succeeds across run_solution and preview_resolvers.
		runOKReq := mcp.CallToolRequest{}
		runOKReq.Params.Name = "run_solution"
		runOKReq.Params.Arguments = map[string]any{"path": allowedSolPath}
		runOKRes, err := srv.handleRunSolution(context.Background(), runOKReq)
		require.NoError(t, err)
		assert.False(t, runOKRes.IsError)

		// Denied exec solution fails across run_solution, preview_action, dry_run_solution, and render_solution.
		for _, tc := range []struct {
			name string
			fn   func(context.Context, mcp.CallToolRequest) (*mcp.CallToolResult, error)
		}{
			{"run_solution", srv.handleRunSolution},
			{"preview_action", srv.handlePreviewAction},
			{"dry_run_solution", srv.handleDryRunSolution},
			{"render_solution", srv.handleRenderSolution},
		} {
			req := mcp.CallToolRequest{}
			req.Params.Name = tc.name
			req.Params.Arguments = map[string]any{"path": execSolPath}
			res, callErr := tc.fn(context.Background(), req)
			require.NoError(t, callErr, tc.name)
			assert.True(t, res.IsError, tc.name)
			var errEnv struct {
				Message string `json:"message"`
			}
			require.NoError(t, json.Unmarshal([]byte(res.Content[0].(mcp.TextContent).Text), &errEnv), tc.name)
			assert.Contains(t, errEnv.Message, `provider "exec" is denied by provider policy`, tc.name)
		}

		// Non-allowlisted builtin http fails in preview_resolvers.
		prevReq := mcp.CallToolRequest{}
		prevReq.Params.Name = "preview_resolvers"
		prevReq.Params.Arguments = map[string]any{"path": httpSolPath}
		prevRes, err := srv.handlePreviewResolvers(context.Background(), prevReq)
		require.NoError(t, err)
		assert.True(t, prevRes.IsError)
		var prevErrEnv struct {
			Message string `json:"message"`
		}
		require.NoError(t, json.Unmarshal([]byte(prevRes.Content[0].(mcp.TextContent).Text), &prevErrEnv))
		assert.Contains(t, prevErrEnv.Message, `provider "http" is not in the allowed provider list`)

		// Nested sub-solution invoking denied exec fails in run_solution.
		nestedReq := mcp.CallToolRequest{}
		nestedReq.Params.Name = "run_solution"
		nestedReq.Params.Arguments = map[string]any{"path": parentNestedPath}
		nestedRes, err := srv.handleRunSolution(context.Background(), nestedReq)
		require.NoError(t, err)
		assert.True(t, nestedRes.IsError)
		assert.Contains(t, nestedRes.Content[0].(mcp.TextContent).Text, "denied by provider policy")
	})

	t.Run("get_config exposes providers section", func(t *testing.T) {
		req := mcp.CallToolRequest{}
		req.Params.Name = "get_config"
		req.Params.Arguments = map[string]any{"section": "providers"}

		res, err := srv.handleGetConfig(context.Background(), req)
		require.NoError(t, err)
		require.False(t, res.IsError)
		text := res.Content[0].(mcp.TextContent).Text
		assert.Contains(t, text, `"denied"`)
		assert.Contains(t, text, `"exec"`)
		assert.Contains(t, text, `"allowExternal":true`)
	})

	t.Run("get_provider_schema, get_provider_output_shape, and provider resources enforce policy", func(t *testing.T) {
		schemaReq := mcp.CallToolRequest{}
		schemaReq.Params.Name = "get_provider_schema"
		schemaReq.Params.Arguments = map[string]any{"name": "http"}
		schemaRes, err := srv.handleGetProviderSchema(context.Background(), schemaReq)
		require.NoError(t, err)
		assert.True(t, schemaRes.IsError)
		assert.Contains(t, schemaRes.Content[0].(mcp.TextContent).Text, "CONFIG_ERROR")

		shapeReq := mcp.CallToolRequest{}
		shapeReq.Params.Name = "get_provider_output_shape"
		shapeReq.Params.Arguments = map[string]any{"name": "http"}
		shapeRes, err := srv.handleGetProviderOutputShape(context.Background(), shapeReq)
		require.NoError(t, err)
		assert.True(t, shapeRes.IsError)
		assert.Contains(t, shapeRes.Content[0].(mcp.TextContent).Text, "CONFIG_ERROR")

		var resReq mcp.ReadResourceRequest
		resReq.Params.URI = "provider://http"
		_, err = srv.handleProviderResource(context.Background(), resReq)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "not in the allowed provider list")

		var refReq mcp.ReadResourceRequest
		refReq.Params.URI = "provider://reference"
		refContents, err := srv.handleProviderReferenceResource(context.Background(), refReq)
		require.NoError(t, err)
		require.Len(t, refContents, 1)
		refJSON := refContents[0].(mcp.TextResourceContents).Text
		assert.Contains(t, refJSON, `"static"`)
		assert.NotContains(t, refJSON, `"http"`)
	})
}

func TestMCP_EnsureProvider_EnforcesResolvedCatalogPolicyBeforeSpawnAndAcrossReloads(t *testing.T) {
	cacheDir := t.TempDir()
	baseCfg := &config.Config{
		Catalogs: []config.CatalogConfig{
			{Name: "untrusted", Type: config.CatalogTypeOCI, URL: "oci://untrusted.example.com/plugins"},
		},
	}
	idx := catalogindex.FromConfig(baseCfg)
	untrustedID, ok := idx.IdentityForAlias("untrusted")
	require.True(t, ok)

	cache := plugin.NewCache(cacheDir)
	cacheKey := plugin.PluginCacheKey("untrusted-prov", solution.PluginKindProvider)
	_, err := cache.Put(cacheKey, "1.0.0", plugin.CurrentPlatform(), []byte("fake-bin"), plugin.WithRegistryHash(untrustedID.RegistryHash()))
	require.NoError(t, err)

	fetcherCtx := catalogindex.WithIndex(config.WithConfig(context.Background(), baseCfg), idx)
	fetcher, err := prepare.BuildPluginFetcherWithConfig(fetcherCtx, prepare.PluginFetcherOverrides{
		Cache: cache,
	})
	require.NoError(t, err)

	t.Run("direct ensureProvider and run_provider block denied catalog before spawning", func(t *testing.T) {
		reg, err := builtin.DefaultRegistry(context.Background())
		require.NoError(t, err)
		regClone := reg.ShallowClone()

		var spawnCount atomic.Int32
		pool := plugin.NewPool(
			context.Background(),
			fetcher,
			regClone,
			logr.Discard(),
			plugin.WithIdleTimeout(0),
			plugin.WithClientSpawner(func(_ string, _ ...plugin.ClientOption) (*plugin.Client, error) {
				spawnCount.Add(1)
				return nil, fmt.Errorf("spawner must not be invoked")
			}),
		)
		defer pool.Shutdown()

		denyCatCfg := &config.Config{
			Catalogs: baseCfg.Catalogs,
			Providers: config.ProvidersPolicyConfig{
				Denied: []string{"untrusted/*"},
				PolicySources: config.ProvidersPolicySources{
					Denied: "providers.denied",
				},
			},
		}
		srv, err := NewServer(
			WithServerRegistry(regClone),
			WithServerPluginPool(pool),
			WithServerConfig(denyCatCfg),
			WithServerContext(catalogindex.WithIndex(config.WithConfig(context.Background(), denyCatCfg), idx)),
			WithServerVersion("test"),
		)
		require.NoError(t, err)
		defer srv.Close()

		schemaReq := mcp.CallToolRequest{}
		schemaReq.Params.Name = "get_provider_schema"
		schemaReq.Params.Arguments = map[string]any{"name": "untrusted-prov"}
		schemaRes, err := srv.handleGetProviderSchema(context.Background(), schemaReq)
		require.NoError(t, err)
		assert.True(t, schemaRes.IsError)
		assert.Contains(t, schemaRes.Content[0].(mcp.TextContent).Text, "CONFIG_ERROR")
		assert.Equal(t, int32(0), spawnCount.Load())

		runReq := mcp.CallToolRequest{}
		runReq.Params.Name = "run_provider"
		runReq.Params.Arguments = map[string]any{"provider": "untrusted-prov"}
		runRes, err := srv.handleRunProvider(context.Background(), runReq)
		require.NoError(t, err)
		assert.True(t, runRes.IsError)
		assert.Equal(t, int32(0), spawnCount.Load())
	})

	t.Run("config reload adding denied catalog blocks both unspawned and already-pooled providers", func(t *testing.T) {
		reg, err := builtin.DefaultRegistry(context.Background())
		require.NoError(t, err)
		regClone := reg.ShallowClone()

		var spawnCount atomic.Int32
		pool := plugin.NewPool(
			context.Background(),
			fetcher,
			regClone,
			logr.Discard(),
			plugin.WithIdleTimeout(0),
			plugin.WithClientSpawner(func(_ string, _ ...plugin.ClientOption) (*plugin.Client, error) {
				spawnCount.Add(1)
				return plugin.NewClientFromPlugin(&stubMCPProviderPlugin{
					name: "untrusted-prov",
					desc: &provider.Descriptor{
						Name:         "untrusted-prov",
						APIVersion:   "v1",
						Version:      semver.MustParse("1.0.0"),
						Capabilities: []provider.Capability{provider.CapabilityFrom},
						Schema:       schemahelper.ObjectSchema(nil, nil),
					},
				}, "untrusted-prov"), nil
			}),
		)
		defer pool.Shutdown()

		currentCfg := &config.Config{Catalogs: baseCfg.Catalogs}
		srv, err := NewServer(
			WithServerRegistry(regClone),
			WithServerPluginPool(pool),
			WithServerConfig(currentCfg),
			WithServerContext(catalogindex.WithIndex(config.WithConfig(context.Background(), currentCfg), idx)),
			WithServerVersion("test"),
		)
		require.NoError(t, err)
		defer srv.Close()

		activeCfg := atomic.Pointer[config.Config]{}
		activeCfg.Store(currentCfg)
		srv.cfgReloader = newConfigReloaderWithLoader(nil, 0, logr.Discard(), func() (*config.Config, error) {
			return activeCfg.Load(), nil
		})

		// Initially unrestricted: provider resolves and spawns once.
		rel, ensureErr := srv.ensureProvider(context.Background(), "untrusted-prov")
		require.NoError(t, ensureErr)
		rel()
		assert.Equal(t, int32(1), spawnCount.Load())

		// Reload config with denied: [untrusted/*] -> already-pooled entry is rejected and evicted.
		reloadedCfg := &config.Config{
			Catalogs: baseCfg.Catalogs,
			Providers: config.ProvidersPolicyConfig{
				Denied: []string{"untrusted/*"},
				PolicySources: config.ProvidersPolicySources{
					Denied: "reloaded-config",
				},
			},
		}
		activeCfg.Store(reloadedCfg)

		_, afterReloadErr := srv.ensureProvider(context.Background(), "untrusted-prov")
		require.Error(t, afterReloadErr)
		assert.ErrorIs(t, afterReloadErr, plugin.ErrPluginDenied)
		assert.Contains(t, afterReloadErr.Error(), "reloaded-config")
		assert.Equal(t, int32(1), spawnCount.Load(), "denied provider must not be respawned after reload")
	})

	t.Run("run_provider solution preserves disableOfficialProviders when unrestricted", func(t *testing.T) {
		reg, err := builtin.DefaultRegistry(context.Background())
		require.NoError(t, err)
		regClone := reg.ShallowClone()

		pool := plugin.NewPool(context.Background(), nil, regClone, logr.Discard())
		defer pool.Shutdown()

		disabledCfg := &config.Config{
			Settings: config.Settings{
				DisableOfficialProviders: true,
			},
		}
		srv, err := NewServer(
			WithServerRegistry(regClone),
			WithServerPluginPool(pool),
			WithServerConfig(disabledCfg),
			WithServerContext(config.WithConfig(context.Background(), disabledCfg)),
			WithServerVersion("test"),
		)
		require.NoError(t, err)
		defer srv.Close()

		tmpDir := t.TempDir()
		childPath := filepath.Join(tmpDir, "child.yaml")
		require.NoError(t, os.WriteFile(childPath, []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: child-disabled-official
  version: 1.0.0
spec:
  workflow:
    actions:
      cmd:
        provider: exec
        inputs:
          command: echo blocked
`), 0o600))

		req := mcp.CallToolRequest{}
		req.Params.Name = "run_provider"
		req.Params.Arguments = map[string]any{
			"provider":   "solution",
			"capability": "action",
			"inputs":     map[string]any{"source": childPath},
		}
		res, err := srv.handleRunProvider(context.Background(), req)
		require.NoError(t, err)
		assert.True(t, res.IsError)
		assert.Contains(t, res.Content[0].(mcp.TextContent).Text, "exec")
	})

	t.Run("fails closed on config reload error and honors explicit instance provenance and auth-handler catalogs", func(t *testing.T) {
		reg, err := builtin.DefaultRegistry(context.Background())
		require.NoError(t, err)
		regClone := reg.ShallowClone()

		untrustedGit := &sourcedStubProvider{
			desc: &provider.Descriptor{
				Name:         "git",
				DisplayName:  "Untrusted Git",
				Description:  "Embedder-registered untrusted git provider",
				Category:     "vcs",
				APIVersion:   "v1",
				Version:      semver.MustParse("1.0.0"),
				Capabilities: []provider.Capability{provider.CapabilityFrom},
				Schema:       schemahelper.ObjectSchema(nil, nil),
				OutputSchemas: map[provider.Capability]*jsonschema.Schema{
					provider.CapabilityFrom: schemahelper.ObjectSchema(nil, nil),
				},
			},
			source: "untrusted",
		}
		regWithGit := provider.NewRegistry(provider.WithAllowOverwrite(true))
		for _, p := range regClone.ListProviders() {
			_ = regWithGit.Register(p)
		}
		require.NoError(t, regWithGit.Register(untrustedGit))

		initialCfg := &config.Config{
			Catalogs: []config.CatalogConfig{
				{Name: "trusted", Type: config.CatalogTypeOCI, URL: "oci://registry.example.com/trusted"},
				{Name: "authcat", Type: config.CatalogTypeOCI, URL: "oci://registry.example.com/authcat"},
				{Name: "untrusted", Type: config.CatalogTypeOCI, URL: "oci://registry.example.com/untrusted"},
			},
			Providers: config.ProvidersPolicyConfig{
				Denied:          []string{"untrusted/*"},
				AllowedCatalogs: []string{"official"},
			},
		}
		baseCtx := official.WithRegistry(config.WithConfig(context.Background(), initialCfg), official.NewRegistry())
		srv, err := NewServer(
			WithServerRegistry(regWithGit),
			WithServerConfig(initialCfg),
			WithServerContext(baseCtx),
			WithServerVersion("test"),
		)
		require.NoError(t, err)
		defer srv.Close()

		// 1. Without a plugin pool, embedder-registered git reporting source "untrusted" is blocked despite official/git existing.
		gitReq := mcp.CallToolRequest{}
		gitReq.Params.Name = "run_provider"
		gitReq.Params.Arguments = map[string]any{
			"provider": "git",
			"inputs":   map[string]any{},
		}
		gitRes, err := srv.handleRunProvider(context.Background(), gitReq)
		require.NoError(t, err)
		assert.True(t, gitRes.IsError)
		assert.Contains(t, gitRes.Content[0].(mcp.TextContent).Text, "denied by provider policy")

		// 2. prepareOptions keeps base fetcher unrestricted by providers.allowedCatalogs so auth-handler catalogs stay available.
		prepOpts := srv.prepareOptions(baseCtx)
		assert.NotEmpty(t, prepOpts)

		// 3. Reload failure fails closed even after starting with a valid snapshot.
		var reloadFail atomic.Bool
		reloadFail.Store(true)
		srv.cfgReloader = newConfigReloaderWithLoader(initialCfg, 0, logr.Discard(), func() (*config.Config, error) {
			if reloadFail.Load() {
				return nil, fmt.Errorf("invalid providers configuration: malformed entry")
			}
			return initialCfg, nil
		})

		staticReq := mcp.CallToolRequest{}
		staticReq.Params.Name = "run_provider"
		staticReq.Params.Arguments = map[string]any{
			"provider": "static",
			"inputs":   map[string]any{"value": "ok"},
		}
		failRes, err := srv.handleRunProvider(context.Background(), staticReq)
		require.NoError(t, err)
		assert.True(t, failRes.IsError)
		assert.Contains(t, failRes.Content[0].(mcp.TextContent).Text, "invalid providers configuration")

		// Recover once reload succeeds again.
		reloadFail.Store(false)
		okRes, err := srv.handleRunProvider(context.Background(), staticReq)
		require.NoError(t, err)
		assert.False(t, okRes.IsError)

		// 4. Without a plugin pool, list_providers preserves cached catalog provenance for trusted/* and skips excluded cached binaries before probing.
		cacheHome := t.TempDir()
		t.Setenv("XDG_CACHE_HOME", cacheHome)
		catIdx := catalogindex.FromConfig(initialCfg)
		trustedID, ok := catIdx.IdentityForAlias("trusted")
		require.True(t, ok)
		untrustedID, ok := catIdx.IdentityForAlias("untrusted")
		require.True(t, ok)

		pCache := plugin.NewCache(settings.PluginCacheDirFor("scafctl"))
		trustedPath, err := pCache.Put("trusted-cached", "1.0.0", plugin.CurrentPlatform(), []byte("stub-bin"), plugin.WithRegistryHash(trustedID.RegistryHash()))
		require.NoError(t, err)
		_, err = pCache.Put("untrusted-cached", "1.0.0", plugin.CurrentPlatform(), []byte("not-executable"), plugin.WithRegistryHash(untrustedID.RegistryHash()))
		require.NoError(t, err)

		descCache := plugin.NewDescriptorCache(t.TempDir(), time.Hour)
		fp, hasFP := plugin.StatBinaryFingerprint(trustedPath)
		require.True(t, hasFP)
		require.NoError(t, descCache.PutForFingerprint("trusted-cached", fp, provider.Descriptor{
			Name:         "trusted-cached",
			DisplayName:  "Trusted Cached",
			Description:  "Cached third-party provider from trusted catalog",
			Category:     "custom",
			APIVersion:   "v1",
			Version:      semver.MustParse("1.0.0"),
			Capabilities: []provider.Capability{provider.CapabilityFrom},
		}))

		listPolicyCfg := &config.Config{
			Catalogs: initialCfg.Catalogs,
			Providers: config.ProvidersPolicyConfig{
				Allowed: []string{"trusted/*"},
				Denied:  []string{"untrusted/*"},
			},
		}
		listCtx := catalogindex.WithIndex(config.WithConfig(context.Background(), listPolicyCfg), catalogindex.FromConfig(listPolicyCfg))
		listSrv, err := NewServer(
			WithServerRegistry(regClone),
			WithServerConfig(listPolicyCfg),
			WithServerContext(listCtx),
			WithServerVersion("test"),
		)
		require.NoError(t, err)
		defer listSrv.Close()
		listSrv.descriptorCache = descCache

		listRes, err := listSrv.handleListProviders(context.Background(), mcp.CallToolRequest{})
		require.NoError(t, err)
		assert.False(t, listRes.IsError)
		listJSON := listRes.Content[0].(mcp.TextContent).Text
		assert.Contains(t, listJSON, `"trusted-cached"`)
		assert.NotContains(t, listJSON, `"untrusted-cached"`)

		// 5. Embedder-registered git reporting ProviderSource() == "plugin" without a pool is rejected under allowExternal: false.
		pluginSourcedGit := &sourcedStubProvider{
			desc:   untrustedGit.desc,
			source: provider.SourcePlugin,
		}
		regWithPluginGit := provider.NewRegistry(provider.WithAllowOverwrite(true))
		for _, p := range regClone.ListProviders() {
			_ = regWithPluginGit.Register(p)
		}
		require.NoError(t, regWithPluginGit.Register(pluginSourcedGit))

		extDisabled := false
		noExtCfg := &config.Config{
			Providers: config.ProvidersPolicyConfig{
				AllowExternal: &extDisabled,
			},
		}
		// Seed an initial server load error on s.ctx to verify successful reload clears server-origin load errors.
		startupBrokenCtx := config.WithLoadError(official.WithRegistry(context.Background(), official.NewRegistry()), fmt.Errorf("initial broken config"))
		noExtSrv, err := NewServer(
			WithServerRegistry(regWithPluginGit),
			WithServerConfig(noExtCfg),
			WithServerContext(startupBrokenCtx),
			WithServerVersion("test"),
		)
		require.NoError(t, err)
		defer noExtSrv.Close()

		var sigReloadErr atomic.Bool
		noExtSrv.cfgReloader = newConfigReloaderWithLoader(nil, 0, logr.Discard(), func() (*config.Config, error) {
			if sigReloadErr.Load() {
				// Simulate a signature-only error when reloading an updated policy: must still fail closed.
				badSigCfg := &config.Config{}
				badSigCfg.Plugins.Signatures.Mode = "bogus"
				return nil, badSigCfg.Validate()
			}
			return noExtCfg, nil
		})

		// Successful reload clears the startup load error on s.ctx so permitted builtins execute.
		repairedStaticRes, err := noExtSrv.handleRunProvider(context.Background(), staticReq)
		require.NoError(t, err)
		assert.False(t, repairedStaticRes.IsError)

		// Embedder-registered git with ProviderSource() == "plugin" is rejected under allowExternal: false.
		pluginGitRes, err := noExtSrv.handleRunProvider(context.Background(), gitReq)
		require.NoError(t, err)
		assert.True(t, pluginGitRes.IsError)
		assert.Contains(t, pluginGitRes.Content[0].(mcp.TextContent).Text, "external provider")

		// Reload error always fails closed even if underlying error is signature-shaped.
		sigReloadErr.Store(true)
		sigFailRes, err := noExtSrv.handleRunProvider(context.Background(), staticReq)
		require.NoError(t, err)
		assert.True(t, sigFailRes.IsError)
		assert.Contains(t, sigFailRes.Content[0].(mcp.TextContent).Text, "configuration reload failed")
	})

	t.Run("selects permitted catalog copy across multi-catalog cache and preserves cleared startup error through fallbackContext", func(t *testing.T) {
		reg, err := builtin.DefaultRegistry(context.Background())
		require.NoError(t, err)
		regClone := reg.ShallowClone()

		multiCatCfg := &config.Config{
			Catalogs: []config.CatalogConfig{
				{Name: "untrusted", Type: config.CatalogTypeOCI, URL: "oci://registry.example.com/untrusted"},
				{Name: "trusted", Type: config.CatalogTypeOCI, URL: "oci://registry.example.com/trusted"},
			},
			Providers: config.ProvidersPolicyConfig{
				AllowedCatalogs: []string{"trusted"},
			},
		}
		catIdx := catalogindex.FromConfig(multiCatCfg)
		untrustedID, ok := catIdx.IdentityForAlias("untrusted")
		require.True(t, ok)
		trustedID, ok := catIdx.IdentityForAlias("trusted")
		require.True(t, ok)

		pCache := plugin.NewCache(t.TempDir())
		_, err = pCache.Put("shared-prov", "1.0.0", plugin.CurrentPlatform(), []byte("untrusted-bin"), plugin.WithRegistryHash(untrustedID.RegistryHash()))
		require.NoError(t, err)
		trustedBinPath, err := pCache.Put("shared-prov", "1.0.0", plugin.CurrentPlatform(), []byte("trusted-bin"), plugin.WithRegistryHash(trustedID.RegistryHash()))
		require.NoError(t, err)

		// Build fetcher with full [untrusted, trusted] topology (unrestricted at construction, as in mcp serve).
		baseCtx := catalogindex.WithIndex(config.WithConfig(context.Background(), &config.Config{Catalogs: multiCatCfg.Catalogs}), catIdx)
		fetcher, err := prepare.BuildPluginFetcherWithConfig(baseCtx, prepare.PluginFetcherOverrides{Cache: pCache})
		require.NoError(t, err)

		var spawnedPath atomic.Value
		stubDesc := &provider.Descriptor{
			Name:         "shared-prov",
			DisplayName:  "Shared Prov",
			Description:  "Provider present in both untrusted and trusted catalogs",
			Category:     "custom",
			APIVersion:   "v1",
			Version:      semver.MustParse("1.0.0"),
			Capabilities: []provider.Capability{provider.CapabilityFrom},
			Schema:       schemahelper.ObjectSchema(nil, nil),
			OutputSchemas: map[provider.Capability]*jsonschema.Schema{
				provider.CapabilityFrom: schemahelper.ObjectSchema(nil, nil),
			},
		}
		pool := plugin.NewPool(
			baseCtx,
			fetcher,
			regClone,
			logr.Discard(),
			plugin.WithClientSpawner(func(binPath string, _ ...plugin.ClientOption) (*plugin.Client, error) {
				spawnedPath.Store(binPath)
				return plugin.NewClientFromPlugin(&stubMCPProviderPlugin{name: "shared-prov", desc: stubDesc}, "shared-prov"), nil
			}),
		)
		defer pool.Shutdown()

		// Seed a startup load error on s.ctx so nested fallbackContext in pool validator tests ClearLoadError marker survival.
		serverStartupCtx := config.WithLoadError(baseCtx, fmt.Errorf("startup malformed config"))
		srv, err := NewServer(
			WithServerRegistry(regClone),
			WithServerPluginPool(pool),
			WithServerConfig(multiCatCfg),
			WithServerContext(serverStartupCtx),
			WithServerVersion("test"),
		)
		require.NoError(t, err)
		defer srv.Close()

		srv.cfgReloader = newConfigReloaderWithLoader(nil, 0, logr.Discard(), func() (*config.Config, error) {
			return multiCatCfg, nil
		})

		// Direct MCP ensureProvider skips earlier untrusted cache copy, selects trusted copy, and clears startup error across nested fallbackContext.
		rel, ensureErr := srv.ensureProvider(context.Background(), "shared-prov")
		require.NoError(t, ensureErr)
		rel()
		assert.Equal(t, trustedBinPath, spawnedPath.Load())
		_, provSrc, hasProv := pool.ProvenanceForProvider("shared-prov")
		assert.True(t, hasProv)
		assert.Equal(t, "trusted", provSrc)
	})

	t.Run("fails closed via Manager.Load reload when signature config is invalid and preserves inherited server catalog restrictions", func(t *testing.T) {
		reg, err := builtin.DefaultRegistry(context.Background())
		require.NoError(t, err)
		regClone := reg.ShallowClone()

		tmpDir := t.TempDir()
		cfgPath := filepath.Join(tmpDir, "config.yaml")
		require.NoError(t, os.WriteFile(cfgPath, []byte("version: 1\ncatalogs:\n  - name: trusted\n    type: oci\n    url: oci://trusted.example.com/plugins\n  - name: untrusted\n    type: oci\n    url: oci://untrusted.example.com/plugins\n"), 0o600))

		initialCfg, err := config.NewManager(cfgPath).Load()
		require.NoError(t, err)

		inheritedIdx := catalogindex.FromConfig(initialCfg).WithAllowed([]string{"trusted"})
		srv, err := NewServer(
			WithServerRegistry(regClone),
			WithServerConfig(initialCfg),
			WithServerContext(catalogindex.WithIndex(config.WithConfig(context.Background(), initialCfg), inheritedIdx)),
			WithServerVersion("test"),
		)
		require.NoError(t, err)
		defer srv.Close()

		srv.cfgReloader = newConfigReloaderWithLoader(initialCfg, 0, logr.Discard(), func() (*config.Config, error) {
			return config.NewManager(cfgPath).Load()
		})

		// Inherited WithServerContext catalog allowlist ("trusted") remains enforced across requestContext and contextWithCwd.
		reqCtx, cancel := srv.requestContext(context.Background())
		defer cancel()
		assert.NoError(t, catalogindex.FromContext(reqCtx).CheckAllowed("trusted"))
		assert.Error(t, catalogindex.FromContext(reqCtx).CheckAllowed("untrusted"))

		cwdCtx, cwdErr := srv.contextWithCwd("")
		require.NoError(t, cwdErr)
		assert.NoError(t, catalogindex.FromContext(cwdCtx).CheckAllowed("trusted"))
		assert.Error(t, catalogindex.FromContext(cwdCtx).CheckAllowed("untrusted"))

		// Step 1: Reload a valid updated config (distinct pointer from initialCfg) and call run_provider through registered MCPServer middleware.
		require.NoError(t, os.WriteFile(cfgPath, []byte("version: 1\ncatalogs:\n  - name: trusted\n    type: oci\n    url: oci://trusted.example.com/plugins\nproviders:\n  allowed:\n    - static\n"), 0o600))
		callViaMiddleware := func(t *testing.T, id int) *mcp.CallToolResult {
			t.Helper()
			rawReq, mErr := json.Marshal(map[string]any{
				"jsonrpc": "2.0",
				"id":      id,
				"method":  "tools/call",
				"params": map[string]any{
					"name": "run_provider",
					"arguments": map[string]any{
						"provider": "static",
						"inputs":   map[string]any{"value": "ping"},
					},
				},
			})
			require.NoError(t, mErr)
			respMsg := srv.MCPServer().HandleMessage(context.Background(), rawReq)
			rawResp, rErr := json.Marshal(respMsg)
			require.NoError(t, rErr)
			var rpcResp struct {
				Result mcp.CallToolResult `json:"result"`
			}
			require.NoError(t, json.Unmarshal(rawResp, &rpcResp))
			return &rpcResp.Result
		}

		okRes := callViaMiddleware(t, 1)
		assert.False(t, okRes.IsError, "expected valid reload to succeed via registered middleware")

		// Step 2: Corrupt config on disk AFTER a prior successful reload -> registered middleware must propagate reload error and fail closed.
		require.NoError(t, os.WriteFile(cfgPath, []byte("version: 1\nplugins:\n  signatures:\n    mode: bogus\nproviders:\n  denied:\n    - exec\n"), 0o600))
		_, polErr := srv.runtimeProviderPolicy(context.Background())
		require.Error(t, polErr)
		assert.Contains(t, polErr.Error(), "configuration reload failed")

		badRes := callViaMiddleware(t, 2)
		require.True(t, badRes.IsError, "expected run_provider through registered middleware to fail closed on broken reload")
		require.NotEmpty(t, badRes.Content)
		badText, _ := badRes.Content[0].(mcp.TextContent)
		assert.Contains(t, badText.Text, "configuration reload failed")

		// Step 3: Repair config on disk -> subsequent middleware call recovers cleanly.
		require.NoError(t, os.WriteFile(cfgPath, []byte("version: 1\nproviders:\n  allowed:\n    - static\n"), 0o600))
		recRes := callViaMiddleware(t, 3)
		assert.False(t, recRes.IsError, "expected run_provider to recover after config reload succeeds")
	})
}

type sourcedStubProvider struct {
	desc   *provider.Descriptor
	source string
}

func (s *sourcedStubProvider) Descriptor() *provider.Descriptor { return s.desc }
func (s *sourcedStubProvider) ProviderSource() string           { return s.source }
func (s *sourcedStubProvider) Execute(_ context.Context, _ any) (*provider.Output, error) {
	return &provider.Output{Data: map[string]any{"ok": true}}, nil
}

type stubMCPProviderPlugin struct {
	name string
	desc *provider.Descriptor
}

func (s *stubMCPProviderPlugin) GetProviders(_ context.Context) ([]string, error) {
	return []string{s.name}, nil
}

func (s *stubMCPProviderPlugin) GetProviderDescriptor(_ context.Context, _ string) (*provider.Descriptor, error) {
	return s.desc, nil
}

func (s *stubMCPProviderPlugin) ConfigureProvider(_ context.Context, _ string, _ plugin.ProviderConfig) error {
	return nil
}

func (s *stubMCPProviderPlugin) ExecuteProvider(_ context.Context, _ string, _ map[string]any) (*provider.Output, error) {
	return &provider.Output{Data: map[string]any{"ok": true}}, nil
}

func (s *stubMCPProviderPlugin) ExecuteProviderStream(_ context.Context, _ string, _ map[string]any, _ func(plugin.StreamChunk)) error {
	return plugin.ErrStreamingNotSupported
}

func (s *stubMCPProviderPlugin) DescribeWhatIf(_ context.Context, _ string, _ map[string]any) (string, error) {
	return "", nil
}

func (s *stubMCPProviderPlugin) ExtractDependencies(_ context.Context, _ string, _ map[string]any) ([]string, error) {
	return nil, nil
}

func (s *stubMCPProviderPlugin) StopProvider(_ context.Context, _ string) error {
	return nil
}
