// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugintestutil

import (
	"context"
	"testing"
	"time"

	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFixture_OneShotActionsMisbehaveOnlyOnce(t *testing.T) {
	tests := map[string]struct {
		action string
		limit  time.Duration
	}{
		"crash once": {action: ActionCrashOnce, limit: callTimeout},
		"hang once":  {action: ActionHangOnce, limit: 300 * time.Millisecond},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			sb := NewSandbox(t, Config{})
			input := map[string]any{"action": tt.action}

			first := startHost(t, sb)
			firstPID := sb.LivePIDs()[0]
			ctx, cancel := context.WithTimeout(context.Background(), tt.limit)
			defer cancel()
			_, err := first.ExecuteProvider(ctx, ProviderName, input)
			require.Error(t, err, "the first request misbehaves")

			// A replacement process started afterwards, in the same sandbox,
			// serves the identical request.
			second := startHost(t, sb)
			data, err := run(t, second, input)
			require.NoError(t, err, "the replacement does not misbehave")
			assert.NotEqualValues(t, firstPID, data["pid"], "it was served by another process")
			assert.Len(t, sb.PIDs(), 2)
		})
	}

	t.Run("tokens name independent one-shots", func(t *testing.T) {
		sb := NewSandbox(t, Config{})

		a := startHost(t, sb)
		_, err := run(t, a, map[string]any{"action": ActionCrashOnce, OnceTokenInput: "a"})
		require.Error(t, err)

		// Another token has not been used, so it still crashes.
		b := startHost(t, sb)
		_, err = run(t, b, map[string]any{"action": ActionCrashOnce, OnceTokenInput: "b"})
		require.Error(t, err)

		// A token already used does not.
		c := startHost(t, sb)
		_, err = run(t, c, map[string]any{"action": ActionCrashOnce, OnceTokenInput: "a"})
		require.NoError(t, err)
	})

	t.Run("a token cannot escape the sandbox", func(t *testing.T) {
		sb := NewSandbox(t, Config{})
		client := startHost(t, sb)
		// Path characters are dropped, leaving the token "etcpasswd".
		_, err := run(t, client, map[string]any{"action": ActionCrashOnce, OnceTokenInput: "../../etc/passwd"})
		require.Error(t, err)
		assert.FileExists(t, sb.Dir+"/"+StateDir+"/once-crash-once-etcpasswd")
	})
}

func TestFixture_StreamFailureActions(t *testing.T) {
	t.Run("stream-error sends a chunk and then a result carrying the error", func(t *testing.T) {
		sb := NewSandbox(t, Config{})
		client := startHost(t, sb)

		var chunks []plugin.StreamChunk
		err := client.ExecuteProviderStream(context.Background(), ProviderName,
			map[string]any{"action": ActionStreamError, "message": "boom", "exitCode": 7},
			func(c plugin.StreamChunk) { chunks = append(chunks, c) })

		require.Error(t, err)
		assert.Contains(t, err.Error(), "boom")
		assert.Equal(t, 7, exitcode.GetCode(err))
		require.NotEmpty(t, chunks)
		assert.Equal(t, "partial\n", string(chunks[0].Stdout), "the chunk sent before the failure was delivered")
		assert.Equal(t, "boom", chunks[len(chunks)-1].Error)
	})

	t.Run("stream-error without a message still fails", func(t *testing.T) {
		sb := NewSandbox(t, Config{})
		client := startHost(t, sb)
		err := client.ExecuteProviderStream(context.Background(), ProviderName,
			map[string]any{"action": ActionStreamError}, func(plugin.StreamChunk) {})
		require.Error(t, err)
		assert.Contains(t, err.Error(), ActionStreamError)
	})

	t.Run("stream-hang sends a chunk and then wedges", func(t *testing.T) {
		sb := NewSandbox(t, Config{})
		client := startHost(t, sb)
		pid := sb.LivePIDs()[0]

		var chunks int
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		defer cancel()
		err := client.ExecuteProviderStream(ctx, ProviderName, map[string]any{"action": ActionStreamHang},
			func(plugin.StreamChunk) { chunks++ })

		require.Error(t, err)
		assert.Equal(t, 1, chunks, "the chunk sent before the hang was delivered")
		assert.Contains(t, sb.LivePIDs(), pid, "the wedged plugin is still running")
		killWithin(t, client.Kill)
		sb.RequireClean(t, cleanTimeout)
	})

	t.Run("a null response is an empty success, unary and streaming", func(t *testing.T) {
		sb := NewSandbox(t, Config{})
		client := startHost(t, sb)
		input := map[string]any{"action": ActionMalformed, "kind": MalformedNull}

		out, err := client.ExecuteProvider(context.Background(), ProviderName, input)
		require.NoError(t, err)
		require.NotNil(t, out)
		assert.Nil(t, out.Data)

		var result *plugin.StreamChunk
		err = client.ExecuteProviderStream(context.Background(), ProviderName, input, func(c plugin.StreamChunk) {
			if c.Result != nil {
				result = &c
			}
		})
		require.NoError(t, err)
		require.NotNil(t, result, "the stream ended with a result")
		assert.Nil(t, result.Result.Data)
	})
}
