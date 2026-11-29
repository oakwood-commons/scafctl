// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/go-logr/logr"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/catalog/catalogindex"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/official"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type stubPoolProviderPlugin struct {
	name      string
	providers []string
	version   string
	onExec    func(ctx context.Context) (*provider.Output, error)
}

func (p *stubPoolProviderPlugin) GetProviders(_ context.Context) ([]string, error) {
	if len(p.providers) > 0 {
		return p.providers, nil
	}
	return []string{p.name}, nil
}

func (p *stubPoolProviderPlugin) GetProviderDescriptor(_ context.Context, providerName string) (*provider.Descriptor, error) {
	return &provider.Descriptor{
		Name:         providerName,
		DisplayName:  providerName,
		Description:  "Stub pooled provider",
		APIVersion:   "v1",
		Version:      semver.MustParse(p.version),
		Category:     "utility",
		Capabilities: []provider.Capability{provider.CapabilityFrom},
		Schema:       &jsonschema.Schema{Type: "object"},
		OutputSchemas: map[provider.Capability]*jsonschema.Schema{
			provider.CapabilityFrom: {
				Type: "object",
				Properties: map[string]*jsonschema.Schema{
					"version": {Type: "string"},
				},
			},
		},
	}, nil
}

func (p *stubPoolProviderPlugin) ConfigureProvider(_ context.Context, _ string, _ ProviderConfig) error {
	return nil
}

func (p *stubPoolProviderPlugin) ExecuteProvider(ctx context.Context, _ string, _ map[string]any) (*provider.Output, error) {
	if p.onExec != nil {
		return p.onExec(ctx)
	}
	return &provider.Output{Data: map[string]any{"version": p.version}}, nil
}

func (p *stubPoolProviderPlugin) DescribeWhatIf(_ context.Context, _ string, _ map[string]any) (string, error) {
	return "stub what-if", nil
}

func (p *stubPoolProviderPlugin) ExtractDependencies(_ context.Context, _ string, _ map[string]any) ([]string, error) {
	return nil, nil
}

func (p *stubPoolProviderPlugin) ExecuteProviderStream(_ context.Context, _ string, _ map[string]any, _ func(StreamChunk)) error {
	return ErrStreamingNotSupported
}

func (p *stubPoolProviderPlugin) StopProvider(_ context.Context, _ string) error {
	return nil
}

func officialHashForTest(t *testing.T) string {
	t.Helper()
	idx := catalogindex.FromConfig(&config.Config{
		Catalogs: []config.CatalogConfig{{
			Name: config.CatalogNameOfficial,
			Type: config.CatalogTypeOCI,
			URL:  config.DefaultOfficialCatalogURL,
		}},
	})
	id, ok := idx.IdentityForAlias(config.CatalogNameOfficial)
	require.True(t, ok)
	require.NotEmpty(t, id.RegistryHash())
	return id.RegistryHash()
}

func buildEchoPluginBytesForTest(t *testing.T) []byte {
	t.Helper()
	projectRoot, err := filepath.Abs(filepath.Join("..", ".."))
	require.NoError(t, err)

	tmpDir, err := os.MkdirTemp("", "scafctl-pool-echo-*")
	require.NoError(t, err)
	defer os.RemoveAll(tmpDir)

	binName := "scafctl-plugin-echo"
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	binPath := filepath.Join(tmpDir, binName)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	cmd := exec.CommandContext(ctx, "go", "build", "-o", binPath, "./examples/plugins/echo/main.go")
	cmd.Dir = projectRoot
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	out, buildErr := cmd.CombinedOutput()
	require.NoError(t, buildErr, "%s", out)

	root, err := os.OpenRoot(tmpDir)
	require.NoError(t, err)
	defer root.Close()

	f, err := root.Open(binName)
	require.NoError(t, err)
	defer f.Close()

	data, err := io.ReadAll(f)
	require.NoError(t, err)
	require.NotEmpty(t, data)
	return data
}

func TestIsOfficialCatalogCachePath(t *testing.T) {
	t.Parallel()
	hash := officialHashForTest(t)
	assert.False(t, IsOfficialCatalogCachePath(""))
	assert.True(t, IsOfficialCatalogCachePath("/cache/plugins/github/"+hash+"/1.0.0/darwin/arm64/github"))
	assert.True(t, IsOfficialCatalogCachePath(`C:\cache\plugins\github\`+hash+`\1.0.0\windows\amd64\github.exe`))
	assert.False(t, IsOfficialCatalogCachePath("/cache/plugins/echo/1234567890abcdef/1.0.0/darwin/arm64/echo"))
	assert.False(t, IsOfficialCatalogCachePath("/cache/plugins/github/prefix"+hash+"suffix/1.0.0/github"))
}

func TestSelectProviderDependency(t *testing.T) {
	t.Parallel()
	officialReg := official.NewRegistryFrom([]official.Provider{
		{Name: "github", CatalogRef: "github-plugin", DefaultVersion: "latest"},
	})

	depOff, isOff := SelectProviderDependency("github", "1.2.0", nil, officialReg)
	assert.True(t, isOff)
	assert.Equal(t, "github-plugin", depOff.Name)
	assert.Empty(t, depOff.Catalog)
	assert.Equal(t, "1.2.0", depOff.Version)

	depThird, isThirdOff := SelectProviderDependency("acme-custom", "^2.0.0", nil, officialReg)
	assert.False(t, isThirdOff)
	assert.Equal(t, "acme-custom", depThird.Name)
	assert.Empty(t, depThird.Catalog)
	assert.Equal(t, "^2.0.0", depThird.Version)
}

func TestPool_EnsureProvider_CacheOnlyAndPolicies(t *testing.T) {
	t.Parallel()

	t.Run("nil pool returns ErrPoolNotConfigured", func(t *testing.T) {
		t.Parallel()
		var p *Pool
		_, _, err := p.EnsureProvider(context.Background(), PoolProviderOptions{Name: "echo"})
		require.ErrorIs(t, err, ErrPoolNotConfigured)
	})

	t.Run("cache-only pool loads third-party plugin, swaps versions, and enforces policies", func(t *testing.T) {
		t.Parallel()
		cacheDir := t.TempDir()
		cache := NewCache(cacheDir)
		platform := CurrentPlatform()
		p1, err := cache.Put("acme-echo", "1.0.0", platform, []byte("v1"))
		require.NoError(t, err)
		_, err = cache.Put("github", "1.0.0", platform, []byte("off"), WithRegistryHash(officialHashForTest(t)))
		require.NoError(t, err)

		reg := provider.NewRegistry()
		pool := NewPool(context.Background(), nil, reg, logr.Discard(), WithIdleTimeout(0),
			WithClientSpawner(func(binPath string, _ ...ClientOption) (*Client, error) {
				ver := "2.0.0"
				if binPath == p1 {
					ver = "1.0.0"
				}
				return NewClientFromPlugin(&stubPoolProviderPlugin{name: "acme-echo", version: ver}, "acme-echo"), nil
			}),
		)
		defer pool.Shutdown()

		rel1, key, err := pool.EnsureProvider(context.Background(), PoolProviderOptions{
			Name: "acme-echo", CacheDir: cacheDir,
		})
		require.NoError(t, err)
		assert.Equal(t, "acme-echo", key)

		// Install 2.0.0 while 1.0.0 is active: unpinned request preserves active 1.0.0, pinned 2.0.0 fails busy, and once idle unpinned refreshes to 2.0.0.
		_, err = cache.Put("acme-echo", "2.0.0", platform, []byte("v2"))
		require.NoError(t, err)

		relActive, _, err := pool.EnsureProvider(context.Background(), PoolProviderOptions{
			Name: "acme-echo", CacheDir: cacheDir,
		})
		require.NoError(t, err)
		provActive, ok := reg.Get("acme-echo")
		require.True(t, ok)
		assert.Equal(t, "1.0.0", provActive.Descriptor().Version.String())
		relActive()

		_, _, busyErr := pool.EnsureProvider(context.Background(), PoolProviderOptions{
			Name: "acme-echo", Version: "2.0.0", CacheDir: cacheDir,
		})
		require.ErrorIs(t, busyErr, ErrPluginBusyVersionConflict)
		rel1()

		rel2, _, err := pool.EnsureProvider(context.Background(), PoolProviderOptions{
			Name: "acme-echo", CacheDir: cacheDir,
		})
		require.NoError(t, err)
		prov, ok := reg.Get("acme-echo")
		require.True(t, ok)
		assert.Equal(t, "2.0.0", prov.Descriptor().Version.String())
		rel2()

		// ExcludeOfficialCatalog blocks official-hash cache entries.
		_, _, offErr := pool.EnsureProvider(context.Background(), PoolProviderOptions{
			Name: "github", ExcludeOfficialCatalog: true, CacheDir: cacheDir,
		})
		require.Error(t, offErr)

		// Enforce signature mode fails closed on unverified cached binary.
		enforceCtx := config.WithConfig(context.Background(), &config.Config{
			Plugins: config.PluginsConfig{
				Signatures: config.PluginSignaturesConfig{
					Mode:              "enforce",
					TrustedIssuers:    []string{"https://token.actions.githubusercontent.com"},
					TrustedIdentities: []string{"https://github.com/example/*"},
				},
			},
		})
		poolEnf := NewPool(context.Background(), nil, provider.NewRegistry(), logr.Discard(), WithIdleTimeout(0))
		defer poolEnf.Shutdown()
		_, _, enfErr := poolEnf.EnsureProvider(enforceCtx, PoolProviderOptions{Name: "acme-echo", CacheDir: cacheDir})
		require.ErrorIs(t, enfErr, ErrSignatureUnverifiable)
	})
}

func TestPool_EnsureProvider_FetcherBackedLocalCatalog(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())

	localCat, err := catalog.NewLocalCatalog(logr.Discard())
	require.NoError(t, err)
	_, err = localCat.StoreMultiPlatform(
		context.Background(),
		catalog.Reference{Kind: catalog.ArtifactKindProvider, Name: "local-built-prov", Version: semver.MustParse("0.3.0")},
		[]catalog.PlatformBinary{{Platform: CurrentPlatform(), Data: []byte("local-built-bin")}},
		catalog.NewAnnotationBuilder().Build(),
		true,
	)
	require.NoError(t, err)

	catFetcher, err := catalog.BuildPluginFetcher(&config.Config{
		Catalogs: []config.CatalogConfig{{Name: "corp", Type: config.CatalogTypeOCI, URL: "ghcr.io/example/plugins"}},
	}, nil, logr.Discard())
	require.NoError(t, err)

	cache := NewCache(settings.PluginCacheDirFor("mycli"))
	fetcher := NewFetcher(FetcherConfig{CatalogFetcher: catFetcher, Cache: cache, BinaryName: "mycli", Logger: logr.Discard()})

	reg := provider.NewRegistry()
	pool := NewPool(context.Background(), fetcher, reg, logr.Discard(), WithIdleTimeout(0),
		WithClientSpawner(func(_ string, _ ...ClientOption) (*Client, error) {
			return NewClientFromPlugin(&stubPoolProviderPlugin{name: "local-built-prov", version: "0.3.0"}, "local-built-prov"), nil
		}),
	)
	defer pool.Shutdown()

	assert.True(t, pool.HasFetcher())
	assert.Equal(t, cache.Dir(), pool.CacheDir())

	rel, key, err := pool.EnsureProvider(context.Background(), PoolProviderOptions{Name: "local-built-prov", BinaryName: "mycli"})
	require.NoError(t, err)
	defer rel()
	assert.Equal(t, "local-built-prov", key)
	assert.True(t, reg.Has("local-built-prov"))

	// Fetcher catalog index retains injected local catalog identity alongside remote catalogs.
	resolveCfg := pool.cachedResolveConfig(context.Background(), "mycli", "", nil, logr.Discard())
	require.NotNil(t, resolveCfg.CatalogIndex)
	_, hasLocal := resolveCfg.CatalogIndex.IdentityForAlias(catalog.LocalCatalogName)
	assert.True(t, hasLocal)
}

func TestDiscoverCachedProviders_And_ProbeCachedProviderDescriptor(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping plugin binary probe test in short mode")
	}

	echoBytes := buildEchoPluginBytesForTest(t)
	t.Setenv("XDG_CACHE_HOME", t.TempDir())

	cache := NewCache(settings.PluginCacheDirFor("mycli"))
	platform := CurrentPlatform()
	_, err := cache.Put("echo", "1.0.0", platform, echoBytes)
	require.NoError(t, err)
	_, err = cache.Put(PluginCacheKey("corp-sso", solution.PluginKindAuthHandler), "1.0.0", platform, []byte("not-a-provider"))
	require.NoError(t, err)
	_, err = cache.Put("official-cached", "1.0.0", platform, echoBytes, WithRegistryHash(officialHashForTest(t)))
	require.NoError(t, err)

	descCache := NewDescriptorCache(t.TempDir(), time.Hour)
	discovered := DiscoverCachedProviders(context.Background(), CachedProviderProbeConfig{
		BinaryName:             "mycli",
		DescriptorCache:        descCache,
		ExcludeOfficialCatalog: true,
		Logger:                 logr.Discard(),
	}, nil)
	require.Len(t, discovered, 1)
	assert.Equal(t, "echo", discovered[0].Name)
	assert.Equal(t, "utility", discovered[0].Descriptor.Category)
	require.NotNil(t, descCache.Get("echo"))

	probed, err := ProbeCachedProviderDescriptor(context.Background(), "echo", CachedProviderProbeConfig{
		BinaryName: "mycli", DescriptorCache: NewDescriptorCache(t.TempDir(), time.Hour), Logger: logr.Discard(),
	})
	require.NoError(t, err)
	require.NotNil(t, probed)
	assert.Equal(t, "echo", probed.Name)

	disabledPool := NewPool(context.Background(), nil, provider.NewRegistry(), logr.Discard(), WithDisableExternal(true))
	defer disabledPool.Shutdown()
	assert.Empty(t, DiscoverCachedProviders(context.Background(), CachedProviderProbeConfig{Pool: disabledPool, BinaryName: "mycli"}, nil))
	_, extErr := ProbeCachedProviderDescriptor(context.Background(), "echo", CachedProviderProbeConfig{Pool: disabledPool, BinaryName: "mycli"})
	require.ErrorIs(t, extErr, ErrExternalDisabled)
}

func TestPool_EnsureProvider_ConcurrentCacheSpawnDedup(t *testing.T) {
	t.Parallel()
	cacheDir := t.TempDir()
	_, err := NewCache(cacheDir).Put("concurrent-prov", "1.0.0", CurrentPlatform(), []byte("bin"))
	require.NoError(t, err)

	var spawns atomic.Int32
	reg := provider.NewRegistry()
	pool := NewPool(context.Background(), nil, reg, logr.Discard(), WithIdleTimeout(0),
		WithClientSpawner(func(_ string, _ ...ClientOption) (*Client, error) {
			spawns.Add(1)
			time.Sleep(20 * time.Millisecond)
			return NewClientFromPlugin(&stubPoolProviderPlugin{name: "concurrent-prov", version: "1.0.0"}, "concurrent-prov"), nil
		}),
	)
	defer pool.Shutdown()

	const callers = 6
	errs := make(chan error, callers)
	for range callers {
		go func() {
			rel, _, e := pool.EnsureProvider(context.Background(), PoolProviderOptions{Name: "concurrent-prov", CacheDir: cacheDir})
			if e == nil {
				rel()
			}
			errs <- e
		}()
	}
	for range callers {
		require.NoError(t, <-errs)
	}
	assert.Equal(t, int32(1), spawns.Load())
}

func BenchmarkSelectProviderDependency(b *testing.B) {
	officialReg := official.NewRegistry()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_, _ = SelectProviderDependency("acme-custom", "1.0.0", nil, officialReg)
	}
}
