// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/go-logr/logr"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWithCacheFallback(t *testing.T) {
	t.Parallel()

	unreachable := &catalog.UnreachableError{Catalog: "a", Cause: errors.New("connection refused")}
	notFound := errors.New("not found")
	policyErr := errors.New("catalog not allowed")
	onlineInfo := catalog.ArtifactInfo{Catalog: "online", Reference: catalog.Reference{Version: semver.MustParse("1.0.0")}}
	cachedInfo := catalog.ArtifactInfo{
		Catalog:   "cached",
		Tag:       "1.2.0",
		Reference: catalog.Reference{Kind: catalog.ArtifactKind(solution.PluginKindProvider), Name: "y", Version: semver.MustParse("1.2.0")},
	}
	dep := func(name string) solution.PluginDependency {
		return solution.PluginDependency{Name: name, Kind: solution.PluginKindProvider, Version: "^1.0.0"}
	}
	hit := cacheStub{ok: true, res: FetchResult{Catalog: "cached", Version: "1.2.0"}}

	tests := []struct {
		name          string
		deps          []solution.PluginDependency
		online        map[string]error // per-dep online error; nil resolves to onlineInfo
		onlineCount   int              // results returned by online on success; 0 means 1
		cached        cacheStub
		want          []catalog.ArtifactInfo
		wantErr       bool
		wantErrIs     []error
		wantCacheHits int32
	}{
		{
			name:   "online success never reads the cache",
			deps:   []solution.PluginDependency{dep("x")},
			cached: hit,
			want:   []catalog.ArtifactInfo{onlineInfo},
		},
		{
			name:          "a non-network online error also falls back to the cache",
			deps:          []solution.PluginDependency{dep("y")},
			online:        map[string]error{"y": notFound},
			cached:        hit,
			want:          []catalog.ArtifactInfo{cachedInfo},
			wantCacheHits: 1,
		},
		{
			name:          "a non-network online error with a cache miss returns the online error",
			deps:          []solution.PluginDependency{dep("x")},
			online:        map[string]error{"x": notFound},
			wantErrIs:     []error{notFound},
			wantCacheHits: 1,
		},
		{
			name:          "unreachable falls back to the cache",
			deps:          []solution.PluginDependency{dep("y")},
			online:        map[string]error{"y": unreachable},
			cached:        hit,
			want:          []catalog.ArtifactInfo{cachedInfo},
			wantCacheHits: 1,
		},
		{
			name:          "unreachable with a cache miss returns the online error",
			deps:          []solution.PluginDependency{dep("x")},
			online:        map[string]error{"x": unreachable},
			wantErrIs:     []error{catalog.ErrCatalogUnreachable},
			wantCacheHits: 1,
		},
		{
			name:          "a cached copy with no recorded catalog is a miss",
			deps:          []solution.PluginDependency{dep("x")},
			online:        map[string]error{"x": unreachable},
			cached:        cacheStub{ok: true, res: FetchResult{Version: "1.2.0"}},
			wantErrIs:     []error{catalog.ErrCatalogUnreachable},
			wantCacheHits: 1,
		},
		{
			name:          "unreachable with a cache rejection joins both errors",
			deps:          []solution.PluginDependency{dep("x")},
			online:        map[string]error{"x": unreachable},
			cached:        cacheStub{err: policyErr},
			wantErrIs:     []error{catalog.ErrCatalogUnreachable, policyErr},
			wantCacheHits: 1,
		},
		{
			name:          "an unparsable cached version is an error",
			deps:          []solution.PluginDependency{dep("x")},
			online:        map[string]error{"x": unreachable},
			cached:        cacheStub{ok: true, res: FetchResult{Catalog: "cached", Version: "not-a-version"}},
			wantErrIs:     []error{catalog.ErrCatalogUnreachable},
			wantCacheHits: 1,
		},
		{
			name:          "each dep falls back independently and results stay index-aligned",
			deps:          []solution.PluginDependency{dep("x"), dep("y"), dep("z")},
			online:        map[string]error{"y": unreachable},
			cached:        hit,
			want:          []catalog.ArtifactInfo{onlineInfo, cachedInfo, onlineInfo},
			wantCacheHits: 1,
		},
		{
			name:        "an online result count mismatch is an error",
			deps:        []solution.PluginDependency{dep("x")},
			onlineCount: 2,
			wantErr:     true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var cacheHits, released atomic.Int32
			online := func(_ context.Context, deps []solution.PluginDependency) ([]catalog.ArtifactInfo, error) {
				require.Len(t, deps, 1)
				if err := tt.online[deps[0].Name]; err != nil {
					return nil, err
				}
				out := make([]catalog.ArtifactInfo, max(tt.onlineCount, 1))
				for i := range out {
					out[i] = onlineInfo
				}
				return out, nil
			}
			cached := func(context.Context, solution.PluginDependency) (FetchResult, bool, error) {
				cacheHits.Add(1)
				res := tt.cached.res
				if tt.cached.ok {
					res.Release = func() { released.Add(1) }
				}
				return res, tt.cached.ok, tt.cached.err
			}

			got, err := WithCacheFallback(0, online, cached)(context.Background(), tt.deps)
			assert.Equal(t, tt.wantCacheHits, cacheHits.Load())
			if tt.cached.ok {
				assert.Equal(t, tt.wantCacheHits, released.Load(), "every cache hit must release its pin")
			}
			if tt.wantErr || tt.wantErrIs != nil {
				require.Error(t, err)
				assert.Nil(t, got)
				for _, want := range tt.wantErrIs {
					assert.ErrorIs(t, err, want)
				}
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

// cacheStub is the canned return of a cache-only resolver.
type cacheStub struct {
	res FetchResult
	ok  bool
	err error
}

// trackPeak runs fn with an enter hook that concurrent workers call on entry
// (deferring the returned exit func). Each entrant blocks until want entrants
// are active at once (or a safety timeout elapses), so the returned peak
// equals the effective concurrency limit whenever that limit is at most want.
func trackPeak(t *testing.T, want int, fn func(enter func() func())) int32 {
	t.Helper()
	var active, peak atomic.Int32
	reached := make(chan struct{})
	var once sync.Once
	enter := func() func() {
		n := active.Add(1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		if int(n) >= want {
			once.Do(func() { close(reached) })
		}
		select {
		case <-reached:
		case <-time.After(5 * time.Second):
		}
		return func() { active.Add(-1) }
	}
	fn(enter)
	return peak.Load()
}

func TestWithCacheFallback_EmptyDeps(t *testing.T) {
	t.Parallel()
	fail := func(context.Context, []solution.PluginDependency) ([]catalog.ArtifactInfo, error) {
		return nil, errors.New("must not be called")
	}
	failCached := func(context.Context, solution.PluginDependency) (FetchResult, bool, error) {
		return FetchResult{}, false, errors.New("must not be called")
	}
	got, err := WithCacheFallback(0, fail, failCached)(context.Background(), nil)
	require.NoError(t, err)
	assert.Empty(t, got)
}

func TestWithCacheFallback_ConcurrencyLimit(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		limit    int
		wantPeak int32
	}{
		{name: "explicit limit of one serializes", limit: 1, wantPeak: 1},
		{name: "explicit limit of two", limit: 2, wantPeak: 2},
		{name: "zero uses the default", limit: 0, wantPeak: settings.DefaultResolveConcurrency},
		{name: "negative uses the default", limit: -3, wantPeak: settings.DefaultResolveConcurrency},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			deps := make([]solution.PluginDependency, 2*settings.DefaultResolveConcurrency)
			for i := range deps {
				deps[i] = solution.PluginDependency{Name: fmt.Sprintf("p%d", i), Kind: solution.PluginKindProvider, Version: "^1.0.0"}
			}
			peak := trackPeak(t, int(tt.wantPeak), func(enter func() func()) {
				online := func(context.Context, []solution.PluginDependency) ([]catalog.ArtifactInfo, error) {
					defer enter()()
					return []catalog.ArtifactInfo{{Catalog: "a"}}, nil
				}
				noCache := func(context.Context, solution.PluginDependency) (FetchResult, bool, error) {
					return FetchResult{}, false, nil
				}
				_, err := WithCacheFallback(tt.limit, online, noCache)(context.Background(), deps)
				require.NoError(t, err)
			})
			assert.Equal(t, tt.wantPeak, peak)
		})
	}
}

const fallbackTestPlatform = "linux/amd64"

// newFallbackFetcher builds a real Fetcher over a single remote catalog "a"
// that publishes nothing. Every catalog query returns listErr when set, and
// each version in cached is placed in catalog a's plugin cache for "echo".
func newFallbackFetcher(t *testing.T, listErr error, cached ...string) *Fetcher {
	t.Helper()
	cache := NewCache(t.TempDir())

	m := newMockCatalog()
	m.name = "a"
	m.listFunc = func(context.Context, catalog.ArtifactKind, string) ([]catalog.ArtifactInfo, error) {
		return nil, listErr
	}
	pf, err := catalog.NewPluginFetcherWithOptions(logr.Discard(), nil, []catalog.PluginFetcherOption{
		catalog.WithFetcherChainMode(catalog.ChainModeStrict),
	}, remoteMockPluginSource{mockPluginSource{m}})
	require.NoError(t, err)

	f := NewFetcher(FetcherConfig{
		CatalogFetcher: pf,
		Cache:          cache,
		Platform:       fallbackTestPlatform,
		Logger:         logr.Discard(),
	})

	id, ok := f.CatalogIndex().IdentityForAlias("a")
	require.True(t, ok, "catalog a must be indexed")
	for _, v := range cached {
		_, err := cache.Put(PluginCacheKey("echo", solution.PluginKindProvider), v, fallbackTestPlatform, []byte("cached-"+v), WithRegistryHash(id.RegistryHash()))
		require.NoError(t, err)
	}
	return f
}

// End to end over a real Fetcher and (*Fetcher).ResolveCached.
func TestWithCacheFallback_Fetcher(t *testing.T) {
	t.Parallel()
	dep := solution.PluginDependency{Name: "echo", Kind: solution.PluginKindProvider, Version: "^1.0.0"}

	t.Run("unreachable catalog resolves from the cache", func(t *testing.T) {
		t.Parallel()
		f := newFallbackFetcher(t, catalog.ErrCatalogUnreachable, "1.0.0", "1.2.0")
		resolve := WithCacheFallback(f.ResolveConcurrency(), f.ResolvePlugins, f.ResolveCached)

		got, err := resolve(context.Background(), []solution.PluginDependency{dep})
		require.NoError(t, err)
		require.Len(t, got, 1)
		assert.Equal(t, "a", got[0].Catalog)
		assert.Equal(t, "1.2.0", got[0].Reference.Version.String())
		assert.Equal(t, "1.2.0", got[0].Tag)
		assert.Equal(t, "echo", got[0].Reference.Name)
	})

	t.Run("unreachable catalog with only a flat-layout copy fails", func(t *testing.T) {
		t.Parallel()
		f := newFallbackFetcher(t, catalog.ErrCatalogUnreachable)
		_, err := f.cache.Put(PluginCacheKey("echo", solution.PluginKindProvider), "1.0.0", fallbackTestPlatform, []byte("flat"))
		require.NoError(t, err)
		resolve := WithCacheFallback(f.ResolveConcurrency(), f.ResolvePlugins, f.ResolveCached)

		_, err = resolve(context.Background(), []solution.PluginDependency{dep})
		require.ErrorIs(t, err, catalog.ErrCatalogUnreachable)
	})

	t.Run("not found online falls back to the cache", func(t *testing.T) {
		t.Parallel()
		f := newFallbackFetcher(t, nil, "1.0.0")
		resolve := WithCacheFallback(f.ResolveConcurrency(), f.ResolvePlugins, f.ResolveCached)

		got, err := resolve(context.Background(), []solution.PluginDependency{dep})
		require.NoError(t, err)
		require.Len(t, got, 1)
		assert.Equal(t, "1.0.0", got[0].Reference.Version.String())
	})

	t.Run("not found online with an empty cache fails", func(t *testing.T) {
		t.Parallel()
		f := newFallbackFetcher(t, nil)
		resolve := WithCacheFallback(f.ResolveConcurrency(), f.ResolvePlugins, f.ResolveCached)

		_, err := resolve(context.Background(), []solution.PluginDependency{dep})
		require.Error(t, err)
		assert.NotErrorIs(t, err, catalog.ErrCatalogUnreachable)
	})
}

// newMultiFallbackFetcher builds a real Fetcher over remote catalogs "a" then
// "b", in chain order. listErrs maps a catalog name to the error its catalog
// query returns (nil means the catalog answers with no matching plugin, a
// definitive not found). cached maps a catalog name to the "echo" versions
// placed in that catalog's plugin cache.
func newMultiFallbackFetcher(t *testing.T, listErrs map[string]error, cached map[string][]string) *Fetcher {
	t.Helper()
	cache := NewCache(t.TempDir())

	names := []string{"a", "b"}
	sources := make([]catalog.PluginSource, 0, len(names))
	for _, name := range names {
		m := newMockCatalog()
		m.name = name
		listErr := listErrs[name]
		m.listFunc = func(context.Context, catalog.ArtifactKind, string) ([]catalog.ArtifactInfo, error) {
			return nil, listErr
		}
		sources = append(sources, remoteMockPluginSource{mockPluginSource{m}})
	}
	pf, err := catalog.NewPluginFetcherWithOptions(logr.Discard(), nil, []catalog.PluginFetcherOption{
		catalog.WithFetcherChainMode(catalog.ChainModeStrict),
	}, sources...)
	require.NoError(t, err)

	f := NewFetcher(FetcherConfig{
		CatalogFetcher: pf,
		Cache:          cache,
		Platform:       fallbackTestPlatform,
		Logger:         logr.Discard(),
	})

	for name, versions := range cached {
		id, ok := f.CatalogIndex().IdentityForAlias(name)
		require.Truef(t, ok, "catalog %s must be indexed", name)
		for _, v := range versions {
			_, err := cache.Put(PluginCacheKey("echo", solution.PluginKindProvider), v, fallbackTestPlatform, []byte("cached-"+v), WithRegistryHash(id.RegistryHash()))
			require.NoError(t, err)
		}
	}
	return f
}

// Any online failure (unreachable, not found, auth) falls back to the cache and
// returns its first hit in chain order, even when that copy was recorded under
// a catalog that reported an error or not found.
func TestWithCacheFallback_Fetcher_MultiCatalog(t *testing.T) {
	t.Parallel()
	dep := solution.PluginDependency{Name: "echo", Kind: solution.PluginKindProvider, Version: "^1.0.0"}
	bUnreachable := map[string]error{"b": &catalog.UnreachableError{Catalog: "b", Cause: errors.New("connection refused")}}

	tests := []struct {
		name        string
		listErrs    map[string]error
		cached      map[string][]string
		wantCatalog string
		wantVersion string
		wantErr     bool
		wantUnreach bool
	}{
		{
			name:        "a not found and b unreachable serves a copy cached under b",
			listErrs:    bUnreachable,
			cached:      map[string][]string{"b": {"1.1.0"}},
			wantCatalog: "b",
			wantVersion: "1.1.0",
		},
		{
			name:        "a not found and b unreachable serves a copy cached under a",
			listErrs:    bUnreachable,
			cached:      map[string][]string{"a": {"1.0.0"}},
			wantCatalog: "a",
			wantVersion: "1.0.0",
		},
		{
			name:        "first hit in chain order wins when both catalogs have a copy",
			listErrs:    bUnreachable,
			cached:      map[string][]string{"a": {"1.0.0"}, "b": {"1.2.0"}},
			wantCatalog: "a",
			wantVersion: "1.0.0",
		},
		{
			name:        "indeterminate chain with an empty cache returns the unreachable error",
			listErrs:    bUnreachable,
			wantErr:     true,
			wantUnreach: true,
		},
		{
			name:        "every catalog answered not found still serves the cache",
			cached:      map[string][]string{"a": {"1.0.0"}, "b": {"1.2.0"}},
			wantCatalog: "a",
			wantVersion: "1.0.0",
		},
		{
			name:    "every catalog answered not found with an empty cache fails",
			wantErr: true,
		},
		{
			name: "a rejected credentials and b unreachable serves the cache",
			listErrs: map[string]error{
				"a": errors.New("unauthorized: credentials rejected"),
				"b": &catalog.UnreachableError{Catalog: "b", Cause: errors.New("connection refused")},
			},
			cached:      map[string][]string{"a": {"1.0.0"}, "b": {"1.2.0"}},
			wantCatalog: "a",
			wantVersion: "1.0.0",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := newMultiFallbackFetcher(t, tt.listErrs, tt.cached)
			resolve := WithCacheFallback(f.ResolveConcurrency(), f.ResolvePlugins, f.ResolveCached)

			got, err := resolve(context.Background(), []solution.PluginDependency{dep})
			if tt.wantErr {
				require.Error(t, err)
				assert.Nil(t, got)
				if tt.wantUnreach {
					assert.ErrorIs(t, err, catalog.ErrCatalogUnreachable)
				} else {
					assert.NotErrorIs(t, err, catalog.ErrCatalogUnreachable)
				}
				return
			}
			require.NoError(t, err)
			require.Len(t, got, 1)
			assert.Equal(t, tt.wantCatalog, got[0].Catalog)
			assert.Equal(t, tt.wantVersion, got[0].Reference.Version.String())
		})
	}
}

func BenchmarkWithCacheFallback(b *testing.B) {
	unreachable := &catalog.UnreachableError{Catalog: "a", Cause: errors.New("connection refused")}
	online := func(context.Context, []solution.PluginDependency) ([]catalog.ArtifactInfo, error) {
		return nil, unreachable
	}
	cached := func(context.Context, solution.PluginDependency) (FetchResult, bool, error) {
		return FetchResult{Catalog: "a", Version: "1.2.0"}, true, nil
	}
	resolve := WithCacheFallback(0, online, cached)
	deps := []solution.PluginDependency{{Name: "echo", Kind: solution.PluginKindProvider, Version: "^1.0.0"}}
	ctx := context.Background()

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, err := resolve(ctx, deps); err != nil {
			b.Fatal(err)
		}
	}
}
