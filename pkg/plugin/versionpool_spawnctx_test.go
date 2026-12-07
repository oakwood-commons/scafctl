// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"context"
	"testing"
	"time"

	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type spawnCtxKey string

func TestVersionPool_NewSpawnContext(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		spawnTimeout time.Duration
	}{
		{name: "no spawn timeout"},
		{name: "with spawn timeout", spawnTimeout: time.Minute},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			poolCtx, cancelPool := context.WithCancel(context.WithValue(context.Background(), spawnCtxKey("pool-only"), "pool"))
			poolCtx = context.WithValue(poolCtx, spawnCtxKey("shared"), "pool")
			defer cancelPool()

			var opts []Option
			if tt.spawnTimeout > 0 {
				opts = append(opts, WithVersionPoolSpawnTimeout(tt.spawnTimeout))
			}
			vp := NewVersionPool(poolCtx, nil, nil, opts...)
			t.Cleanup(vp.Shutdown)

			reqCtx, cancelReq := context.WithCancel(context.Background())
			reqCtx = context.WithValue(reqCtx, spawnCtxKey("shared"), "request")
			reqCtx = WithFetchedPluginCheck(reqCtx, func(solution.PluginDependency, FetchResult) error { return nil })

			spawnCtx, cancelSpawn := vp.newSpawnContext(reqCtx)
			defer cancelSpawn()

			// Request values win; pool values remain visible as a fallback.
			assert.Equal(t, "request", spawnCtx.Value(spawnCtxKey("shared")))
			assert.Equal(t, "pool", spawnCtx.Value(spawnCtxKey("pool-only")))
			assert.NotNil(t, FetchedPluginCheckFromContext(spawnCtx), "per-request fetched-plugin check must reach the spawn fetch")

			_, hasDeadline := spawnCtx.Deadline()
			assert.Equal(t, tt.spawnTimeout > 0, hasDeadline)

			// Cancelling the request must not abort a shared spawn.
			cancelReq()
			require.NoError(t, spawnCtx.Err())

			// Shutting down the pool does.
			vp.Shutdown()
			select {
			case <-spawnCtx.Done():
			case <-time.After(5 * time.Second):
				t.Fatal("spawn context not cancelled by pool shutdown")
			}
		})
	}
}
