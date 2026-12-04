// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package prepare

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"

	"github.com/Masterminds/semver/v3"
	"github.com/go-logr/logr"
	"github.com/oakwood-commons/scafctl/pkg/action"
	"github.com/oakwood-commons/scafctl/pkg/catalog/catalogindex"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/solutionprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/official"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestErrorExitCode_ProviderPolicyErrorsMapToConfigError(t *testing.T) {
	t.Parallel()

	assert.Equal(t, exitcode.ConfigError, ErrorExitCode(fmt.Errorf("wrapped: %w", solutionprovider.ErrProviderPolicy)))
	assert.Equal(t, exitcode.ConfigError, ErrorExitCode(fmt.Errorf("wrapped: %w", plugin.ErrPluginDenied)))
}

func TestSolutionFromLoader_RuntimeProviderPolicy(t *testing.T) {
	t.Parallel()

	solutionUsing := func(provName string) *solution.Solution {
		return &solution.Solution{
			Metadata: solution.Metadata{
				Name:    "policy-test",
				Version: semver.MustParse("1.0.0"),
			},
			Spec: solution.Spec{
				Resolvers: map[string]*resolver.Resolver{
					"out": {
						Name: "out",
						Resolve: &resolver.ResolvePhase{
							With: []resolver.ProviderSource{
								{
									Provider: provName,
									Inputs: map[string]*spec.ValueRef{
										"value": {Literal: "ok"},
									},
								},
							},
						},
					},
				},
			},
		}
	}

	t.Run("blocks denied official provider before fetch and names source", func(t *testing.T) {
		t.Parallel()
		cfg := &config.Config{
			Providers: config.ProvidersPolicyConfig{
				Denied: []string{"exec"},
				PolicySources: config.ProvidersPolicySources{
					Denied: "SCAFCTL_PROVIDERS_DENIED",
				},
			},
		}
		ctx := config.WithConfig(context.Background(), cfg)
		execSol := &solution.Solution{
			Metadata: solution.Metadata{Name: "exec-sol", Version: semver.MustParse("1.0.0")},
			Spec: solution.Spec{
				Workflow: &action.Workflow{
					Actions: map[string]*action.Action{
						"cmd": {Provider: "exec"},
					},
				},
			},
		}

		_, err := SolutionFromLoader(ctx, &fakeLoader{sol: execSol}, localFile("solution.yaml"))
		require.Error(t, err)
		assert.ErrorIs(t, err, solutionprovider.ErrProviderPolicy)
		assert.ErrorIs(t, err, plugin.ErrPluginDenied)
		assert.Contains(t, err.Error(), `provider "exec" is denied by provider policy (SCAFCTL_PROVIDERS_DENIED)`)
		assert.Equal(t, exitcode.ConfigError, ErrorExitCode(err))
	})

	t.Run("blocks non-allowlisted builtin without mutating shared registry", func(t *testing.T) {
		t.Parallel()
		sharedReg, err := builtin.DefaultRegistry(context.Background())
		require.NoError(t, err)
		sharedClone := sharedReg.ShallowClone()

		cfg := &config.Config{
			Providers: config.ProvidersPolicyConfig{
				Allowed: []string{"static", "solution"},
				PolicySources: config.ProvidersPolicySources{
					Allowed: "--allow-providers",
				},
			},
		}
		ctx := config.WithConfig(context.Background(), cfg)

		// Allowed builtin succeeds and strips non-allowed builtins from result.Registry only.
		res, err := SolutionFromLoader(ctx, &fakeLoader{sol: solutionUsing("static")}, localFile("ok.yaml"), WithRegistry(sharedClone))
		require.NoError(t, err)
		defer res.Cleanup()
		assert.True(t, res.Registry.Has("static"))
		assert.False(t, res.Registry.Has("http"))
		assert.True(t, sharedClone.Has("http"), "shared registry must not be mutated")

		// Non-allowlisted builtin fails with policy source.
		_, err = SolutionFromLoader(ctx, &fakeLoader{sol: solutionUsing("http")}, localFile("blocked.yaml"), WithRegistry(sharedClone))
		require.Error(t, err)
		assert.ErrorIs(t, err, plugin.ErrPluginNotAllowed)
		assert.Contains(t, err.Error(), `provider "http" is not in the allowed provider list (--allow-providers)`)
	})

	t.Run("rejects catalogless dependency resolving from denied catalog inside pool before spawning", func(t *testing.T) {
		t.Parallel()
		appCfg := &config.Config{
			Catalogs: []config.CatalogConfig{
				{Name: "untrusted", Type: config.CatalogTypeOCI, URL: "oci://untrusted.example.com/plugins"},
			},
			Providers: config.ProvidersPolicyConfig{
				Denied: []string{"untrusted/*"},
				PolicySources: config.ProvidersPolicySources{
					Denied: "providers.denied",
				},
			},
		}
		idx := catalogindex.FromConfig(appCfg)
		untrustedID, ok := idx.IdentityForAlias("untrusted")
		require.True(t, ok)

		cacheDir := t.TempDir()
		cache := plugin.NewCache(cacheDir)
		cacheKey := plugin.PluginCacheKey("custom-prov", solution.PluginKindProvider)
		_, err := cache.Put(cacheKey, "1.0.0", plugin.CurrentPlatform(), []byte("fake-bin"), plugin.WithRegistryHash(untrustedID.RegistryHash()))
		require.NoError(t, err)

		ctx := catalogindex.WithIndex(config.WithConfig(context.Background(), appCfg), idx)
		fetcher, err := BuildPluginFetcherWithConfig(ctx, PluginFetcherOverrides{
			Cache: cache,
		})
		require.NoError(t, err)

		var spawnCount atomic.Int32
		reg := provider.NewRegistry()
		pool := plugin.NewPool(
			context.Background(),
			fetcher,
			reg,
			logr.Discard(),
			plugin.WithIdleTimeout(0),
			plugin.WithClientSpawner(func(_ string, _ ...plugin.ClientOption) (*plugin.Client, error) {
				spawnCount.Add(1)
				return nil, fmt.Errorf("spawner must not be invoked for denied catalog")
			}),
		)
		defer pool.Shutdown()

		solWithCataloglessDep := &solution.Solution{
			Metadata: solution.Metadata{Name: "pool-deny-cat", Version: semver.MustParse("1.0.0")},
			Bundle: solution.Bundle{
				Plugins: []solution.PluginDependency{
					{
						Name:    "custom-prov",
						Kind:    solution.PluginKindProvider,
						Version: "1.0.0",
					},
				},
			},
			Spec: solution.Spec{
				Workflow: &action.Workflow{
					Actions: map[string]*action.Action{
						"step": {Provider: "custom-prov"},
					},
				},
			},
		}

		_, prepErr := SolutionFromLoader(
			ctx,
			&fakeLoader{sol: solWithCataloglessDep},
			localFile("solution.yaml"),
			WithRegistry(reg),
			WithPluginPool(pool),
			WithPluginFetcher(fetcher),
		)
		require.Error(t, prepErr)
		assert.ErrorIs(t, prepErr, plugin.ErrPluginDenied)
		assert.Equal(t, int32(0), spawnCount.Load(), "plugin binary from denied catalog must not be started")
	})

	t.Run("attaches explicit empty official registry on providerCtx when disableOfficialProviders is true", func(t *testing.T) {
		t.Parallel()
		sharedReg, err := builtin.DefaultRegistry(context.Background())
		require.NoError(t, err)
		cfg := &config.Config{
			Settings: config.Settings{
				DisableOfficialProviders: true,
			},
		}
		ctx := config.WithConfig(context.Background(), cfg)
		res, err := SolutionFromLoader(ctx, &fakeLoader{sol: solutionUsing("static")}, localFile("ok.yaml"), WithRegistry(sharedReg.ShallowClone()))
		require.NoError(t, err)
		defer res.Cleanup()

		enriched := res.ProviderCtx(ctx)
		offReg := solutionprovider.OfficialProvidersFromContext(enriched)
		require.NotNil(t, offReg)
		assert.Equal(t, 0, offReg.Len())
	})
}

func TestResolveProviderPlugin_EnforcesRuntimeProviderPolicyBeforeFetch(t *testing.T) {
	t.Parallel()

	allowExt := false
	cfg := &config.Config{
		Providers: config.ProvidersPolicyConfig{
			Denied:        []string{"exec"},
			AllowExternal: &allowExt,
			PolicySources: config.ProvidersPolicySources{
				Denied:        "providers.denied in /tmp/config.yaml",
				AllowExternal: "SCAFCTL_PROVIDERS_ALLOW_EXTERNAL",
			},
		},
	}
	ctx := config.WithConfig(context.Background(), cfg)
	ctx = official.WithRegistry(ctx, official.NewRegistry())

	reg := provider.NewRegistry()
	_, err := ResolveProviderPlugin(ctx, ResolveProviderRequest{
		Name:     "exec",
		Registry: reg,
	})
	require.Error(t, err)
	assert.ErrorIs(t, err, plugin.ErrPluginDenied)
	assert.Contains(t, err.Error(), "providers.denied in /tmp/config.yaml")

	_, err = ResolveProviderPlugin(ctx, ResolveProviderRequest{
		Name:     "custom-third-party",
		Registry: reg,
	})
	require.Error(t, err)
	assert.ErrorIs(t, err, plugin.ErrExternalDisabled)
	assert.Contains(t, err.Error(), "SCAFCTL_PROVIDERS_ALLOW_EXTERNAL")
}

func TestFetchAndRegisterIntoComposite_SkipsDeniedCachedCatalogForPermittedCopy(t *testing.T) {
	t.Parallel()

	appCfg := &config.Config{
		Catalogs: []config.CatalogConfig{
			{Name: "untrusted", Type: config.CatalogTypeOCI, URL: "oci://untrusted.example.com/plugins"},
			{Name: "trusted", Type: config.CatalogTypeOCI, URL: "oci://trusted.example.com/plugins"},
		},
		Providers: config.ProvidersPolicyConfig{
			Denied: []string{"untrusted/*"},
			PolicySources: config.ProvidersPolicySources{
				Denied: "providers.denied",
			},
		},
	}
	idx := catalogindex.FromConfig(appCfg)
	untrustedID, ok := idx.IdentityForAlias("untrusted")
	require.True(t, ok)
	trustedID, ok := idx.IdentityForAlias("trusted")
	require.True(t, ok)

	cache := plugin.NewCache(t.TempDir())
	cacheKey := plugin.PluginCacheKey("custom-prov", solution.PluginKindProvider)
	_, err := cache.Put(cacheKey, "1.0.0", plugin.CurrentPlatform(), []byte("untrusted-bin"), plugin.WithRegistryHash(untrustedID.RegistryHash()))
	require.NoError(t, err)
	_, err = cache.Put(cacheKey, "1.0.0", plugin.CurrentPlatform(), []byte("trusted-bin"), plugin.WithRegistryHash(trustedID.RegistryHash()))
	require.NoError(t, err)

	ctx := catalogindex.WithIndex(config.WithConfig(context.Background(), appCfg), idx)
	fetcher, err := BuildPluginFetcherWithConfig(ctx, PluginFetcherOverrides{
		Cache: cache,
	})
	require.NoError(t, err)

	composite := provider.NewCompositeRegistry()
	deps := []solution.PluginDependency{{Name: "custom-prov", Kind: solution.PluginKindProvider, Version: "1.0.0"}}
	_, _, fetchErr := fetchAndRegisterIntoComposite(ctx, composite, deps, nil, &prepareConfig{
		pluginFetcher:     fetcher,
		officialProviders: official.NewRegistry(),
	})
	// Candidate selection skips the higher-priority untrusted cache entry and selects
	// the permitted trusted entry (which then fails only when starting the dummy bytes).
	require.Error(t, fetchErr)
	assert.NotErrorIs(t, fetchErr, plugin.ErrPluginDenied)
	assert.Contains(t, fetchErr.Error(), "registering fetched plugins")
	assert.Equal(t, "trusted", deps[0].Catalog)
}

func TestSolutionFromLoader_RetainsInjectedFetcherCatalogRestrictions(t *testing.T) {
	t.Parallel()

	appCfg := &config.Config{
		Catalogs: []config.CatalogConfig{
			{Name: "untrusted", Type: config.CatalogTypeOCI, URL: "oci://untrusted.example.com/plugins"},
			{Name: "trusted", Type: config.CatalogTypeOCI, URL: "oci://trusted.example.com/plugins"},
		},
		Providers: config.ProvidersPolicyConfig{
			AllowedCatalogs: []string{"trusted", "untrusted"},
		},
	}
	idx := catalogindex.FromConfig(appCfg)
	untrustedID, ok := idx.IdentityForAlias("untrusted")
	require.True(t, ok)

	cache := plugin.NewCache(t.TempDir())
	cacheKey := plugin.PluginCacheKey("custom-prov", solution.PluginKindProvider)
	_, err := cache.Put(cacheKey, "1.0.0", plugin.CurrentPlatform(), []byte("untrusted-bin"), plugin.WithRegistryHash(untrustedID.RegistryHash()))
	require.NoError(t, err)

	ctx := catalogindex.WithIndex(config.WithConfig(context.Background(), appCfg), idx)
	restrictedFetcher, err := BuildPluginFetcherWithConfig(ctx, PluginFetcherOverrides{
		Cache:           cache,
		AllowedCatalogs: []string{"trusted"},
	})
	require.NoError(t, err)

	sol := &solution.Solution{
		Metadata: solution.Metadata{Name: "preserve-fetcher-policy", Version: semver.MustParse("1.0.0")},
		Bundle: solution.Bundle{
			Plugins: []solution.PluginDependency{{Name: "custom-prov", Kind: solution.PluginKindProvider, Version: "1.0.0"}},
		},
		Spec: solution.Spec{
			Workflow: &action.Workflow{
				Actions: map[string]*action.Action{"step": {Provider: "custom-prov"}},
			},
		},
	}

	_, prepErr := SolutionFromLoader(
		ctx,
		&fakeLoader{sol: sol},
		localFile("solution.yaml"),
		WithRegistry(provider.NewRegistry()),
		WithPluginFetcher(restrictedFetcher),
	)
	// Injected fetcher's AllowedCatalogs: [trusted] must remain enforced and reject cached untrusted binary before startup.
	require.Error(t, prepErr)
	assert.NotContains(t, prepErr.Error(), "registering fetched plugins")
}
