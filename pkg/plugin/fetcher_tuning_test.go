// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"context"
	"errors"
	"fmt"
	"strings"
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

// hookCatalogFetcher is a CatalogFetcher whose resolve and fetch behavior is
// supplied per test. A nil hook returns errHookUnset.
type hookCatalogFetcher struct {
	resolve func(ctx context.Context, name string) (catalog.ArtifactInfo, error)
	digest  func(ctx context.Context, name string) (catalog.ContentDigestInfo, error)
	fetch   func(ctx context.Context, name string) ([]byte, catalog.ArtifactInfo, error)
}

var errHookUnset = errors.New("hook not set")

func (h *hookCatalogFetcher) ResolvePlugin(ctx context.Context, name string, _ catalog.ArtifactKind, _ string, _ ...catalog.Option) (catalog.ArtifactInfo, error) {
	if h.resolve == nil {
		return catalog.ArtifactInfo{}, errHookUnset
	}
	return h.resolve(ctx, name)
}

func (h *hookCatalogFetcher) FetchPlugin(ctx context.Context, name string, _ catalog.ArtifactKind, _, _ string, _ ...catalog.Option) ([]byte, catalog.ArtifactInfo, error) {
	if h.fetch == nil {
		return nil, catalog.ArtifactInfo{}, errHookUnset
	}
	return h.fetch(ctx, name)
}

func (h *hookCatalogFetcher) ResolveContentDigest(ctx context.Context, name string, _ catalog.ArtifactKind, _, _, _ string, _ ...catalog.Option) (catalog.ContentDigestInfo, error) {
	if h.digest == nil {
		return catalog.ContentDigestInfo{}, errHookUnset
	}
	return h.digest(ctx, name)
}

func newTuningFetcher(t *testing.T, cf CatalogFetcher, cfg FetcherConfig) *Fetcher {
	t.Helper()
	cfg.CatalogFetcher = cf
	cfg.Cache = NewCache(t.TempDir())
	cfg.Platform = "linux/amd64"
	cfg.NoCache = true
	cfg.Logger = logr.Discard()
	return NewFetcher(cfg)
}

func tuningDeps(n int) []solution.PluginDependency {
	deps := make([]solution.PluginDependency, n)
	for i := range deps {
		deps[i] = solution.PluginDependency{Name: fmt.Sprintf("tune-%d", i), Kind: solution.PluginKindProvider, Version: "1.0.0"}
	}
	return deps
}

func TestFetcher_TuningGetters(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name            string
		fetcher         *Fetcher
		wantFetchTO     time.Duration
		wantResolveTO   time.Duration
		wantFetchConc   int
		wantResolveConc int
	}{
		{
			name:            "unset config uses settings defaults",
			fetcher:         NewFetcher(FetcherConfig{Cache: NewCache(t.TempDir())}),
			wantFetchTO:     settings.DefaultPluginFetchTimeout,
			wantResolveTO:   settings.DefaultPluginResolveTimeout,
			wantFetchConc:   settings.DefaultFetchConcurrency,
			wantResolveConc: settings.DefaultResolveConcurrency,
		},
		{
			name: "explicit config values are kept",
			fetcher: NewFetcher(FetcherConfig{
				Cache:              NewCache(t.TempDir()),
				FetchTimeout:       45 * time.Second,
				ResolveTimeout:     5 * time.Second,
				FetchConcurrency:   2,
				ResolveConcurrency: 16,
			}),
			wantFetchTO:     45 * time.Second,
			wantResolveTO:   5 * time.Second,
			wantFetchConc:   2,
			wantResolveConc: 16,
		},
		{
			name: "negative config values use settings defaults",
			fetcher: NewFetcher(FetcherConfig{
				Cache:              NewCache(t.TempDir()),
				FetchTimeout:       -time.Second,
				ResolveTimeout:     -time.Second,
				FetchConcurrency:   -1,
				ResolveConcurrency: -1,
			}),
			wantFetchTO:     settings.DefaultPluginFetchTimeout,
			wantResolveTO:   settings.DefaultPluginResolveTimeout,
			wantFetchConc:   settings.DefaultFetchConcurrency,
			wantResolveConc: settings.DefaultResolveConcurrency,
		},
		{
			name:            "zero-value fetcher uses settings defaults",
			fetcher:         &Fetcher{},
			wantFetchTO:     settings.DefaultPluginFetchTimeout,
			wantResolveTO:   settings.DefaultPluginResolveTimeout,
			wantFetchConc:   settings.DefaultFetchConcurrency,
			wantResolveConc: settings.DefaultResolveConcurrency,
		},
		{
			name:            "nil fetcher uses settings defaults",
			fetcher:         nil,
			wantFetchTO:     settings.DefaultPluginFetchTimeout,
			wantResolveTO:   settings.DefaultPluginResolveTimeout,
			wantFetchConc:   settings.DefaultFetchConcurrency,
			wantResolveConc: settings.DefaultResolveConcurrency,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.wantFetchTO, tt.fetcher.FetchTimeout())
			assert.Equal(t, tt.wantResolveTO, tt.fetcher.ResolveTimeout())
			assert.Equal(t, tt.wantFetchConc, tt.fetcher.FetchConcurrency())
			assert.Equal(t, tt.wantResolveConc, tt.fetcher.ResolveConcurrency())
		})
	}
}

func TestFetcher_ResolveTimeoutApplied(t *testing.T) {
	t.Parallel()

	cf := &hookCatalogFetcher{
		resolve: func(ctx context.Context, _ string) (catalog.ArtifactInfo, error) {
			<-ctx.Done()
			return catalog.ArtifactInfo{}, ctx.Err()
		},
	}
	f := newTuningFetcher(t, cf, FetcherConfig{ResolveTimeout: 50 * time.Millisecond})

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	start := time.Now()
	_, err := f.ResolvePlugins(ctx, tuningDeps(1))
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrDedupTimeout)
	assert.Less(t, time.Since(start), 5*time.Second, "configured resolve timeout must win over the default")
}

func TestFetcher_FetchTimeoutApplied(t *testing.T) {
	t.Parallel()

	artifact := func(name string) catalog.ArtifactInfo {
		return catalog.ArtifactInfo{
			Reference: catalog.Reference{
				Kind:    catalog.ArtifactKind(solution.PluginKindProvider),
				Name:    name,
				Version: semver.MustParse("1.0.0"),
			},
		}
	}
	cf := &hookCatalogFetcher{
		resolve: func(_ context.Context, name string) (catalog.ArtifactInfo, error) {
			return artifact(name), nil
		},
		digest: func(_ context.Context, name string) (catalog.ContentDigestInfo, error) {
			return catalog.ContentDigestInfo{
				ArtifactInfo:  artifact(name),
				ContentDigest: "sha256:" + strings.Repeat("0", 64),
			}, nil
		},
		fetch: func(ctx context.Context, _ string) ([]byte, catalog.ArtifactInfo, error) {
			<-ctx.Done()
			return nil, catalog.ArtifactInfo{}, ctx.Err()
		},
	}
	f := newTuningFetcher(t, cf, FetcherConfig{FetchTimeout: 50 * time.Millisecond})

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	start := time.Now()
	_, err := f.FetchPlugin(ctx, tuningDeps(1)[0], nil)
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrDedupTimeout)
	assert.Less(t, time.Since(start), 5*time.Second, "configured fetch timeout must win over the default")
}

func TestFetcher_ConcurrencyApplied(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		cfg      FetcherConfig
		run      func(ctx context.Context, f *Fetcher, deps []solution.PluginDependency) error
		wantPeak int
	}{
		{
			name: "resolve concurrency of one serializes",
			cfg:  FetcherConfig{ResolveConcurrency: 1},
			run: func(ctx context.Context, f *Fetcher, deps []solution.PluginDependency) error {
				_, err := f.ResolvePlugins(ctx, deps)
				return err
			},
			wantPeak: 1,
		},
		{
			name: "resolve concurrency of three",
			cfg:  FetcherConfig{ResolveConcurrency: 3},
			run: func(ctx context.Context, f *Fetcher, deps []solution.PluginDependency) error {
				_, err := f.ResolvePlugins(ctx, deps)
				return err
			},
			wantPeak: 3,
		},
		{
			name: "unset resolve concurrency uses the default",
			run: func(ctx context.Context, f *Fetcher, deps []solution.PluginDependency) error {
				_, err := f.ResolvePlugins(ctx, deps)
				return err
			},
			wantPeak: settings.DefaultResolveConcurrency,
		},
		{
			name: "fetch concurrency of one serializes",
			cfg:  FetcherConfig{FetchConcurrency: 1},
			run: func(ctx context.Context, f *Fetcher, deps []solution.PluginDependency) error {
				_, err := f.FetchPlugins(ctx, deps, nil)
				return err
			},
			wantPeak: 1,
		},
		{
			name: "fetch concurrency of six",
			cfg:  FetcherConfig{FetchConcurrency: 6},
			run: func(ctx context.Context, f *Fetcher, deps []solution.PluginDependency) error {
				_, err := f.FetchPlugins(ctx, deps, nil)
				return err
			},
			wantPeak: 6,
		},
		{
			name: "unset fetch concurrency uses the default",
			run: func(ctx context.Context, f *Fetcher, deps []solution.PluginDependency) error {
				_, err := f.FetchPlugins(ctx, deps, nil)
				return err
			},
			wantPeak: settings.DefaultFetchConcurrency,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			peak := trackPeak(t, tt.wantPeak, func(enter func() func()) {
				cf := &hookCatalogFetcher{
					resolve: func(context.Context, string) (catalog.ArtifactInfo, error) {
						defer enter()()
						return catalog.ArtifactInfo{}, errHookUnset
					},
				}
				f := newTuningFetcher(t, cf, tt.cfg)
				err := tt.run(ctx, f, tuningDeps(2*tt.wantPeak))
				require.ErrorIs(t, err, errHookUnset)
			})
			assert.Equal(t, int32(tt.wantPeak), peak) //nolint:gosec // test peaks are small
		})
	}
}
