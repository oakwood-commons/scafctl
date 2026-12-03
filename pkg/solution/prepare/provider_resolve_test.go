// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package prepare

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/go-logr/logr"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/official"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var (
	testProviderPluginOnce  sync.Once
	testProviderPluginBytes []byte
	testProviderPluginErr   error
)

func buildTestProviderBinaryBytes(t *testing.T) []byte {
	t.Helper()
	testProviderPluginOnce.Do(func() {
		binName := "scafctl-test-provider"
		if runtime.GOOS == "windows" {
			binName += ".exe"
		}
		tmpDir, err := os.MkdirTemp("", "scafctl-prepare-prov-*")
		if err != nil {
			testProviderPluginErr = err
			return
		}
		defer os.RemoveAll(tmpDir)
		binPath := filepath.Join(tmpDir, binName)
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, "go", "build", "-o", binPath, ".")
		cmd.Dir = filepath.Join("..", "..", "plugin", "testdata", "provider")
		if out, buildErr := cmd.CombinedOutput(); buildErr != nil {
			testProviderPluginErr = assert.AnError
			t.Logf("go build failed: %v\n%s", buildErr, out)
			return
		}
		testProviderPluginBytes, testProviderPluginErr = os.ReadFile(binPath)
	})
	require.NoError(t, testProviderPluginErr)
	require.NotEmpty(t, testProviderPluginBytes)
	return testProviderPluginBytes
}

func TestResolveProviderDependency(t *testing.T) {
	t.Parallel()

	officialReg := official.NewRegistryFrom([]official.Provider{
		{Name: "exec", DefaultVersion: "latest"},
	})
	ctx := official.WithRegistry(context.Background(), officialReg)

	t.Run("official unversioned uses default version", func(t *testing.T) {
		t.Parallel()
		dep, isOfficial := ResolveProviderDependency(ctx, "exec", "")
		assert.True(t, isOfficial)
		assert.Equal(t, "exec", dep.Name)
		assert.Equal(t, "latest", dep.Version)
		assert.Equal(t, solution.PluginKindProvider, dep.Kind)
	})

	t.Run("official version-pinned overrides default version", func(t *testing.T) {
		t.Parallel()
		dep, isOfficial := ResolveProviderDependency(ctx, "exec", "0.5.0")
		assert.True(t, isOfficial)
		assert.Equal(t, "exec", dep.Name)
		assert.Equal(t, "0.5.0", dep.Version)
	})

	t.Run("non-official preserves name and version", func(t *testing.T) {
		t.Parallel()
		dep, isOfficial := ResolveProviderDependency(ctx, "acme-custom", "1.2.3")
		assert.False(t, isOfficial)
		assert.Equal(t, "acme-custom", dep.Name)
		assert.Equal(t, "1.2.3", dep.Version)
		assert.Equal(t, solution.PluginKindProvider, dep.Kind)
	})

	t.Run("nil official registry treats provider as non-official", func(t *testing.T) {
		t.Parallel()
		dep, isOfficial := ResolveProviderDependency(context.Background(), "exec", "0.5.0")
		assert.False(t, isOfficial)
		assert.Equal(t, "exec", dep.Name)
		assert.Equal(t, "0.5.0", dep.Version)
	})
}

func TestBuildPluginFetcherWithConfig_ExcludeOfficialCatalog(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())

	appCfg := &config.Config{
		Catalogs: []config.CatalogConfig{
			{Name: "corp", Type: config.CatalogTypeOCI, URL: "oci://registry.example.com/plugins"},
			{Name: config.CatalogNameOfficial, Type: config.CatalogTypeOCI, URL: "oci://ghcr.io/oakwood-commons/scafctl"},
		},
	}
	ctx := config.WithConfig(context.Background(), appCfg)

	fetcher, err := BuildPluginFetcherWithConfig(ctx, PluginFetcherOverrides{
		ExcludeOfficialCatalog: true,
	})
	require.NoError(t, err)
	require.False(t, appCfg.Settings.DisableOfficialCatalog, "caller config must not be mutated")

	_, hasCorp := fetcher.CatalogIndex().IdentityForAlias("corp")
	assert.True(t, hasCorp, "user-configured remote catalog must remain active")
	_, hasOfficial := fetcher.CatalogIndex().IdentityForAlias(config.CatalogNameOfficial)
	assert.False(t, hasOfficial, "official catalog must be excluded")

	// Invalid signature policy fails closed with ErrSignaturePolicy even when
	// ExcludeOfficialCatalog + DisallowLocalBuilds leaves zero catalogs.
	badSigCfg := &config.Config{
		Plugins: config.PluginsConfig{
			Signatures: config.PluginSignaturesConfig{Mode: "invalid-mode"},
		},
	}
	_, badErr := BuildPluginFetcherWithConfig(config.WithConfig(context.Background(), badSigCfg), PluginFetcherOverrides{
		ExcludeOfficialCatalog: true,
		DisallowLocalBuilds:    true,
	})
	require.ErrorIs(t, badErr, ErrSignaturePolicy)
}

func TestResolveProviderPlugin_LocalBuildAndPolicyGuardrails(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping provider plugin build test in short mode")
	}
	binBytes := buildTestProviderBinaryBytes(t)

	dataHome := t.TempDir()
	cacheHome := t.TempDir()
	t.Setenv("XDG_DATA_HOME", dataHome)
	t.Setenv("XDG_CACHE_HOME", cacheHome)

	localCat, err := catalog.NewLocalCatalog(logr.Discard())
	require.NoError(t, err)

	ref := catalog.Reference{
		Kind:    catalog.ArtifactKindProvider,
		Name:    "local-dev-prov",
		Version: semver.MustParse("0.2.0"),
	}
	_, err = localCat.StoreMultiPlatform(
		context.Background(),
		ref,
		[]catalog.PlatformBinary{{Platform: plugin.CurrentPlatform(), Data: binBytes}},
		catalog.NewAnnotationBuilder().Build(),
		true,
	)
	require.NoError(t, err)

	t.Run("nil registry returns error", func(t *testing.T) {
		_, err := ResolveProviderPlugin(context.Background(), ResolveProviderRequest{
			Name: "local-dev-prov",
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "provider registry is required")
	})

	t.Run("unsigned local build succeeds under default and warn policies without mutating caller PluginConfig", func(t *testing.T) {
		allowPrivate := true
		for _, mode := range []string{"", "warn"} {
			appCfg := &config.Config{
				Settings: config.Settings{DisableOfficialCatalog: true},
				HTTPClient: config.HTTPClientConfig{
					AllowPrivateIPs: &allowPrivate,
				},
			}
			if mode == "warn" {
				appCfg.Plugins.Signatures = config.PluginSignaturesConfig{
					Mode:              "warn",
					TrustedIssuers:    []string{"https://token.actions.githubusercontent.com"},
					TrustedIdentities: []string{"https://github.com/example/*"},
				}
			}
			ctx := config.WithConfig(context.Background(), appCfg)
			reg := provider.NewRegistry()
			callerCfg := &plugin.ProviderConfig{BinaryName: "mycli"}

			res, err := ResolveProviderPlugin(ctx, ResolveProviderRequest{
				Name:         "local-dev-prov",
				Version:      "0.2.0",
				BinaryName:   "mycli",
				Registry:     reg,
				PluginConfig: callerCfg,
			})
			require.NoError(t, err, "mode=%q", mode)
			t.Cleanup(func() { plugin.KillAll(res.Clients) })

			assert.Nil(t, callerCfg.Settings, "caller PluginConfig must not be mutated")
			assert.Nil(t, res.Fetch.Release, "returned Fetch.Release must be nil after pin release")
			assert.Equal(t, "0.2.0", res.Fetch.Version)
			assert.Contains(t, res.Fetch.Path, filepath.Join("mycli", "plugins"))
			prov, ok := reg.Get("local-dev-prov")
			require.True(t, ok)
			assert.Equal(t, "0.2.0", prov.Descriptor().Version.String())

			// Warm-cache invocation preserves advisory signature handling on unsigned local builds.
			warmReg := provider.NewRegistry()
			warmRes, warmErr := ResolveProviderPlugin(ctx, ResolveProviderRequest{
				Name:         "local-dev-prov",
				Version:      "0.2.0",
				BinaryName:   "mycli",
				Registry:     warmReg,
				PluginConfig: callerCfg,
			})
			require.NoError(t, warmErr, "warm mode=%q", mode)
			t.Cleanup(func() { plugin.KillAll(warmRes.Clients) })
			assert.True(t, warmRes.Fetch.FromCache)
			assert.NotEmpty(t, warmRes.Fetch.Digest)
		}
	})

	t.Run("unsigned local build fails closed under enforce signature policy", func(t *testing.T) {
		appCfg := &config.Config{
			Settings: config.Settings{DisableOfficialCatalog: true},
			Plugins: config.PluginsConfig{
				Signatures: config.PluginSignaturesConfig{
					Mode:              "enforce",
					TrustedIssuers:    []string{"https://token.actions.githubusercontent.com"},
					TrustedIdentities: []string{"https://github.com/example/*"},
				},
			},
		}
		ctx := config.WithConfig(context.Background(), appCfg)
		reg := provider.NewRegistry()

		_, err := ResolveProviderPlugin(ctx, ResolveProviderRequest{
			Name:     "local-dev-prov",
			Version:  "0.2.0",
			Registry: reg,
		})
		require.ErrorIs(t, err, plugin.ErrSignatureUnverifiable)
	})

	t.Run("local build is excluded when DisallowLocalBuilds is set", func(t *testing.T) {
		appCfg := &config.Config{
			Catalogs: []config.CatalogConfig{
				{Name: config.CatalogNameOfficial, Type: config.CatalogTypeOCI, URL: "oci://127.0.0.1:1/scafctl", Insecure: true},
			},
		}
		ctx := config.WithConfig(context.Background(), appCfg)
		reg := provider.NewRegistry()

		_, err := ResolveProviderPlugin(ctx, ResolveProviderRequest{
			Name:     "local-dev-prov",
			Version:  "0.2.0",
			Registry: reg,
			FetcherOverrides: PluginFetcherOverrides{
				DisallowLocalBuilds: true,
			},
		})
		require.ErrorIs(t, err, catalog.ErrArtifactNotFound)
		assert.False(t, reg.Has("local-dev-prov"))
	})
}

func TestPolicyFilteredRegistry(t *testing.T) {
	t.Parallel()

	unrestricted, err := PolicyFilteredRegistry(context.Background())
	require.NoError(t, err)
	assert.True(t, unrestricted.Has("static"))
	assert.True(t, unrestricted.Has("message"))

	deniedCtx := config.WithConfig(context.Background(), &config.Config{
		Providers: config.ProvidersPolicyConfig{
			Denied: []string{"message"},
		},
	})
	filtered, err := PolicyFilteredRegistry(deniedCtx)
	require.NoError(t, err)
	assert.True(t, filtered.Has("static"))
	assert.False(t, filtered.Has("message"))
}

func BenchmarkResolveProviderDependency(b *testing.B) {
	officialReg := official.NewRegistry()
	ctx := official.WithRegistry(context.Background(), officialReg)

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_, _ = ResolveProviderDependency(ctx, "exec", "0.5.0")
	}
}

func TestProviderClientOptions_SanitizesEnvironmentByDefault(t *testing.T) {
	t.Setenv("PATH", "/usr/bin")
	t.Setenv("ISOLATION_SECRET", "hidden")
	t.Setenv("ISOLATION_GRANTED", "visible")
	t.Setenv("ISOLATION_GLOBAL", "global")

	cfg := &config.Config{}
	cfg.Plugins.Env.Allow = []string{"ISOLATION_GLOBAL"}
	ctx := config.WithConfig(context.Background(), cfg)

	t.Run("no caller options: sanitized with global and per-plugin grants", func(t *testing.T) {
		dep := solution.PluginDependency{
			Name: "deployer", Kind: solution.PluginKindProvider, Env: []string{"ISOLATION_GRANTED"},
		}
		env, sanitized := plugin.SpawnEnvironment(providerClientOptions(ctx, nil, dep)...)
		require.True(t, sanitized)
		assert.Contains(t, env, "ISOLATION_GRANTED=visible")
		assert.Contains(t, env, "ISOLATION_GLOBAL=global")
		assert.NotContains(t, env, "ISOLATION_SECRET=hidden")
		assert.Contains(t, env, "PATH=/usr/bin")
	})

	t.Run("caller options without a sanitizer still get one", func(t *testing.T) {
		callerOpts := []plugin.ClientOption{plugin.WithDebugLogging()}
		env, sanitized := plugin.SpawnEnvironment(providerClientOptions(ctx, callerOpts, solution.PluginDependency{
			Name: "bare", Kind: solution.PluginKindProvider,
		})...)
		require.True(t, sanitized, "a caller-supplied option list must not opt a provider out of sanitizing")
		assert.NotContains(t, env, "ISOLATION_SECRET=hidden")
		assert.Contains(t, env, "ISOLATION_GLOBAL=global")
	})

	t.Run("caller options are not mutated", func(t *testing.T) {
		callerOpts := make([]plugin.ClientOption, 1, 8)
		callerOpts[0] = plugin.WithDebugLogging()
		_ = providerClientOptions(ctx, callerOpts, solution.PluginDependency{Name: "bare", Kind: solution.PluginKindProvider})
		assert.Len(t, callerOpts, 1)
		assert.Nil(t, callerOpts[:2][1], "the caller's backing array must not receive appended options")
	})

	t.Run("caller sanitizer is not duplicated", func(t *testing.T) {
		callerOpts := []plugin.ClientOption{plugin.WithSanitizedEnv()}
		opts := providerClientOptions(ctx, callerOpts, solution.PluginDependency{Name: "bare", Kind: solution.PluginKindProvider})
		env, sanitized := plugin.SpawnEnvironment(opts...)
		require.True(t, sanitized)
		assert.NotContains(t, env, "ISOLATION_SECRET=hidden")
	})
}
