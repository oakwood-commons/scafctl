// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package mcp

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/prepare"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func invalidSignatureConfig() *config.Config {
	return &config.Config{
		Plugins: config.PluginsConfig{Signatures: config.PluginSignaturesConfig{Mode: "bogus"}},
	}
}

func TestServer_requestPool(t *testing.T) {
	t.Run("no pool", func(t *testing.T) {
		assert.Nil(t, (&Server{}).requestPool(context.Background()))
	})

	t.Run("valid request config uses the server pool", func(t *testing.T) {
		pool, opts := newFakePoolServerOpts(t, provider.NewRegistry(), "acme", "1.0.0")
		srv, err := NewServer(opts...)
		require.NoError(t, err)

		assert.Same(t, pool, srv.requestPool(context.Background()))
	})

	t.Run("invalid signature mode fails external acquisition closed", func(t *testing.T) {
		pool, opts := newFakePoolServerOpts(t, provider.NewRegistry(), "acme", "1.0.0")
		srv, err := NewServer(opts...)
		require.NoError(t, err)

		ctx := config.WithConfig(context.Background(), invalidSignatureConfig())
		got := srv.requestPool(ctx)
		require.NotNil(t, got)
		_, isServerPool := got.(*fakePluginPool)
		assert.False(t, isServerPool)

		_, err = got.EnsureAndAcquire(ctx, []solution.PluginDependency{{Name: "third-party", Kind: solution.PluginKindProvider}})
		require.ErrorIs(t, err, prepare.ErrSignaturePolicy)
		assert.Empty(t, pool.acquired, "the server pool must not be reached")
	})
}

// A request whose config carries an invalid signature mode must not run
// external providers through the startup pool, while a solution that only uses
// built-in providers keeps working.
func TestServer_preparePooled_InvalidRequestSignaturePolicy(t *testing.T) {
	newSolution := func(t *testing.T, providerName string) string {
		t.Helper()
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "solution.yaml"), []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: sig-check
  version: 1.0.0
bundle:
  plugins:
    - name: third-party
      kind: provider
      version: 1.0.0
spec:
  resolvers:
    greeting:
      resolve:
        with:
          - provider: `+providerName+`
            inputs:
              value: hello
`), 0o600))
		return dir
	}

	newServer := func(t *testing.T) (*Server, *fakePluginPool) {
		t.Helper()
		reg := provider.NewRegistry()
		require.NoError(t, reg.Register(&provider.MockProvider{Name: "static"}))
		pool, opts := newFakePoolServerOpts(t, reg, "acme", "1.0.0")
		srv, err := NewServer(append(opts, WithServerVersion("test"))...)
		require.NoError(t, err)
		pool.attach(t, srv)
		return srv, pool
	}

	t.Run("external provider is refused", func(t *testing.T) {
		srv, pool := newServer(t)
		dir := newSolution(t, "third-party")
		ctx := config.WithConfig(provider.WithWorkingDirectory(context.Background(), dir), invalidSignatureConfig())

		_, _, err := srv.preparePooled(ctx, "solution.yaml")
		require.ErrorIs(t, err, prepare.ErrSignaturePolicy)
		assert.Empty(t, pool.acquired, "no external plugin may be acquired")
	})

	t.Run("built-in provider still prepares", func(t *testing.T) {
		srv, pool := newServer(t)
		dir := newSolution(t, "static")
		ctx := config.WithConfig(provider.WithWorkingDirectory(context.Background(), dir), invalidSignatureConfig())

		pooled, _, err := srv.preparePooled(ctx, "solution.yaml")
		require.NoError(t, err)
		t.Cleanup(pooled.Release)
		assert.Empty(t, pool.acquired)
	})
}
