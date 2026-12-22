// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package prepare

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/bundler"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestApplyPluginFetchConfig(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		appCfg  *config.Config
		want    plugin.FetcherConfig
		wantErr string
	}{
		{name: "nil app config leaves fetcher config untouched", appCfg: nil},
		{
			name:   "unset values resolve to defaults",
			appCfg: &config.Config{},
			want: plugin.FetcherConfig{
				FetchTimeout:       settings.DefaultPluginFetchTimeout,
				ResolveTimeout:     settings.DefaultPluginResolveTimeout,
				FetchConcurrency:   settings.DefaultFetchConcurrency,
				ResolveConcurrency: settings.DefaultResolveConcurrency,
			},
		},
		{
			name: "custom values applied",
			appCfg: &config.Config{Plugins: config.PluginsConfig{
				FetchTimeout:       "5m",
				ResolveTimeout:     "10s",
				FetchConcurrency:   2,
				ResolveConcurrency: 16,
			}},
			want: plugin.FetcherConfig{
				FetchTimeout:       5 * time.Minute,
				ResolveTimeout:     10 * time.Second,
				FetchConcurrency:   2,
				ResolveConcurrency: 16,
			},
		},
		{
			name:    "invalid value returns prefixed error",
			appCfg:  &config.Config{Plugins: config.PluginsConfig{ResolveTimeout: "bad"}},
			wantErr: "plugins: resolveTimeout",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var got plugin.FetcherConfig
			err := ApplyPluginFetchConfig(tt.appCfg, &got)
			if tt.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}

	t.Run("nil fetcher config is a no-op", func(t *testing.T) {
		t.Parallel()
		assert.NoError(t, ApplyPluginFetchConfig(&config.Config{}, nil))
	})
}

func TestFetchDependencies_ConcurrencyLimit(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		limit int
		want  int
	}{
		{name: "limit one serializes", limit: 1, want: 1},
		{name: "custom limit", limit: 3, want: 3},
		{name: "zero uses default", limit: 0, want: settings.DefaultFetchConcurrency},
		{name: "negative uses default", limit: -1, want: settings.DefaultFetchConcurrency},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			n := tt.want * 3
			deps := make([]solution.PluginDependency, n)
			for i := range deps {
				deps[i] = solution.PluginDependency{Name: fmt.Sprintf("p%d", i)}
			}

			var cur, peak atomic.Int32
			release := make(chan struct{})
			reached := make(chan struct{})
			var reachedOnce atomic.Bool

			fetch := func(ctx context.Context, dep solution.PluginDependency, _ []bundler.LockPlugin) (plugin.FetchResult, error) {
				c := cur.Add(1)
				for {
					p := peak.Load()
					if c <= p || peak.CompareAndSwap(p, c) {
						break
					}
				}
				if int(c) >= tt.want && reachedOnce.CompareAndSwap(false, true) {
					close(reached)
				}
				<-release
				cur.Add(-1)
				return plugin.FetchResult{Name: dep.Name}, ctx.Err()
			}

			done := make(chan error, 1)
			go func() {
				res, err := fetchDependencies(context.Background(), deps, nil, tt.limit, fetch)
				if err == nil && len(res) != n {
					err = fmt.Errorf("got %d results, want %d", len(res), n)
				}
				for i := 0; err == nil && i < len(res); i++ {
					if res[i].Name != deps[i].Name {
						err = fmt.Errorf("result %d is %q, want %q", i, res[i].Name, deps[i].Name)
					}
				}
				done <- err
			}()

			select {
			case <-reached:
			case <-time.After(5 * time.Second):
				t.Fatal("timed out waiting for expected concurrency")
			}
			// Give any over-limit goroutine a chance to start before releasing.
			time.Sleep(20 * time.Millisecond)
			close(release)

			require.NoError(t, <-done)
			assert.Equal(t, int32(tt.want), peak.Load())
		})
	}
}

func TestFetchDependencies_ErrorWrapped(t *testing.T) {
	t.Parallel()

	sentinel := errors.New("boom")
	deps := []solution.PluginDependency{{Name: "broken"}}
	_, err := fetchDependencies(context.Background(), deps, nil, 1,
		func(context.Context, solution.PluginDependency, []bundler.LockPlugin) (plugin.FetchResult, error) {
			return plugin.FetchResult{}, sentinel
		})
	require.ErrorIs(t, err, sentinel)
	assert.Contains(t, err.Error(), "fetching broken")
}
