// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package kube

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	kubeapi "github.com/oakwood-commons/scafctl/pkg/kube"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	skvx "github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type staticTestClusterResolver struct {
	clusters []kubeapi.ClusterInfo
}

func (r *staticTestClusterResolver) Resolve(_ context.Context, name string) (*kubeapi.ClusterInfo, error) {
	for i := range r.clusters {
		if r.clusters[i].Name == name {
			cp := r.clusters[i]
			return &cp, nil
		}
	}
	return nil, os.ErrNotExist
}

func (r *staticTestClusterResolver) List(_ context.Context) ([]kubeapi.ClusterInfo, error) {
	return r.clusters, nil
}

func TestCommandLogout_AllConfirmationSafety(t *testing.T) {
	t.Parallel()

	t.Run("--all without --yes fails on non-TTY and keeps kubeconfig intact", func(t *testing.T) {
		t.Parallel()
		ctx, buf := newTestContext(t)
		path := writeLogoutAllKubeconfig(t, "mycli")

		cmd := CommandLogout(embedderParams(), terminal.NewIOStreams(nil, buf, buf, false), "mycli")
		err := runCmd(t, cmd, ctx, "--all", "--kubeconfig", path)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "pass --yes (-y) to confirm")

		data, readErr := os.ReadFile(path) //nolint:gosec // test path
		require.NoError(t, readErr)
		assert.Contains(t, string(data), "api.prod.example.com")
	})

	t.Run("--all interactive no cancels cleanly", func(t *testing.T) {
		t.Parallel()
		ctx, buf := newTestContext(t)
		ctx = skvx.WithPromptHooks(ctx, &skvx.PromptHooks{
			BypassTTY: true,
			Confirm: func(_ context.Context, _ string, _ ...tui.PromptOption) (bool, error) {
				return false, nil
			},
		})
		path := writeLogoutAllKubeconfig(t, "mycli")

		cmd := CommandLogout(embedderParams(), terminal.NewIOStreams(nil, buf, buf, false), "mycli")
		require.NoError(t, runCmd(t, cmd, ctx, "--all", "--kubeconfig", path))
		assert.Contains(t, buf.String(), "Logout cancelled")

		data, readErr := os.ReadFile(path) //nolint:gosec // test path
		require.NoError(t, readErr)
		assert.Contains(t, string(data), "api.prod.example.com")
	})

	t.Run("--all interactive yes removes managed entries", func(t *testing.T) {
		t.Parallel()
		ctx, buf := newTestContext(t)
		ctx = skvx.WithPromptHooks(ctx, &skvx.PromptHooks{
			BypassTTY: true,
			Confirm: func(_ context.Context, _ string, _ ...tui.PromptOption) (bool, error) {
				return true, nil
			},
		})
		path := writeLogoutAllKubeconfig(t, "mycli")

		cmd := CommandLogout(embedderParams(), terminal.NewIOStreams(nil, buf, buf, false), "mycli")
		require.NoError(t, runCmd(t, cmd, ctx, "--all", "--kubeconfig", path))
		assert.Contains(t, buf.String(), "Removed 1 mycli-managed")

		data, readErr := os.ReadFile(path) //nolint:gosec // test path
		require.NoError(t, readErr)
		assert.NotContains(t, string(data), "api.prod.example.com")
	})
}

func TestCommandLogin_ZeroArgClusterPicker(t *testing.T) {
	t.Parallel()

	resolver := &staticTestClusterResolver{
		clusters: []kubeapi.ClusterInfo{
			{
				Name:           "dev-east",
				APIServerURL:   "https://api.dev-east.example.com:6443",
				AuthType:       kubeapi.AuthTypeOIDC,
				OIDCAudience:   "api://dev-east",
				DefaultHandler: mockHandlerName,
			},
			{
				Name:           "prod-west",
				APIServerURL:   "https://api.prod-west.example.com:6443",
				AuthType:       kubeapi.AuthTypeOIDC,
				OIDCAudience:   "api://prod-west",
				DefaultHandler: mockHandlerName,
			},
		},
	}

	t.Run("picks cluster on TTY when no positional arg or --server is given", func(t *testing.T) {
		t.Parallel()
		ctx, buf := newTestContext(t)
		ctx, mock := withMockHandler(t, ctx)
		ctx = kubeapi.WithResolver(ctx, resolver)

		var seenOpts []tui.SelectOption
		ctx = skvx.WithPromptHooks(ctx, &skvx.PromptHooks{
			BypassTTY: true,
			SelectOne: func(_ context.Context, _ string, options []tui.SelectOption, _ ...tui.PromptOption) (string, error) {
				seenOpts = options
				return "prod-west", nil
			},
		})

		kubeconfig := filepath.Join(t.TempDir(), "config")
		cmd := CommandLogin(embedderParams(), terminal.NewIOStreams(nil, buf, buf, false), "mycli")
		require.NoError(t, runCmd(t, cmd, ctx, "--kubeconfig", kubeconfig))

		require.Len(t, seenOpts, 2)
		assert.Equal(t, "dev-east", seenOpts[0].Value)
		assert.Equal(t, "prod-west", seenOpts[1].Value)
		assert.Len(t, mock.LoginCalls, 1)
		assert.Contains(t, buf.String(), `Logged in to "prod-west"`)
	})

	t.Run("cancel on picker returns Interrupted", func(t *testing.T) {
		t.Parallel()
		ctx, buf := newTestContext(t)
		ctx, _ = withMockHandler(t, ctx)
		ctx = kubeapi.WithResolver(ctx, resolver)
		ctx = skvx.WithPromptHooks(ctx, &skvx.PromptHooks{
			BypassTTY: true,
			SelectOne: func(_ context.Context, _ string, _ []tui.SelectOption, _ ...tui.PromptOption) (string, error) {
				return "", skvx.ErrCancelled
			},
		})

		cmd := CommandLogin(embedderParams(), terminal.NewIOStreams(nil, buf, buf, false), "mycli")
		err := runCmd(t, cmd, ctx)
		require.Error(t, err)
		assert.Equal(t, exitcode.Interrupted, exitcode.GetCode(err))
	})

	t.Run("skips picker under --no-input or -o json", func(t *testing.T) {
		t.Parallel()
		ctx, buf := newTestContext(t)
		ctx, _ = withMockHandler(t, ctx)
		ctx = kubeapi.WithResolver(ctx, resolver)

		prompted := false
		ctx = skvx.WithPromptHooks(ctx, &skvx.PromptHooks{
			BypassTTY: true,
			SelectOne: func(_ context.Context, _ string, _ []tui.SelectOption, _ ...tui.PromptOption) (string, error) {
				prompted = true
				return "dev-east", nil
			},
		})

		params := embedderParams()
		params.NoInput = true
		cmd := CommandLogin(params, terminal.NewIOStreams(nil, buf, buf, false), "mycli")
		err := runCmd(t, cmd, ctx)
		require.Error(t, err)
		assert.False(t, prompted)
	})
}
