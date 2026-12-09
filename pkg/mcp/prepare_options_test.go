// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/solutionprovider"
	"github.com/oakwood-commons/scafctl/pkg/solution/load"
	"github.com/oakwood-commons/scafctl/pkg/solution/prepare"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestServer_preparePooled(t *testing.T) {
	srv, err := NewServer(WithServerVersion("test"))
	require.NoError(t, err)

	dir := t.TempDir()
	solFile := filepath.Join(dir, "solution.yaml")
	require.NoError(t, os.WriteFile(solFile, []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: pooled
  version: 1.0.0
spec:
  resolvers:
    greeting:
      resolve:
        with:
          - provider: static
            inputs:
              value: hello
`), 0o600))

	t.Run("rejects stdin", func(t *testing.T) {
		_, _, err := srv.preparePooled(context.Background(), "-")
		require.ErrorIs(t, err, load.ErrSourceNotEnabled)
	})

	t.Run("missing file fails", func(t *testing.T) {
		ctx := provider.WithWorkingDirectory(context.Background(), dir)
		_, _, err := srv.preparePooled(ctx, "missing.yaml")
		require.Error(t, err)
	})

	t.Run("local file anchors solution and invoking directories", func(t *testing.T) {
		ctx := provider.WithWorkingDirectory(context.Background(), dir)
		pooled, execCtx, err := srv.preparePooled(ctx, "solution.yaml")
		require.NoError(t, err)
		t.Cleanup(pooled.Release)

		assert.Equal(t, "pooled", pooled.Staged.Solution.Metadata.Name)
		assert.Empty(t, pooled.Staged.SolutionDir, "local files are never extracted")
		require.NotNil(t, pooled.Registry)
		_, _, _, found := pooled.Registry.GetWithInfo("static")
		assert.True(t, found, "built-in providers resolve through the shared registry")

		solDir, ok := provider.SolutionDirectoryFromContext(execCtx)
		require.True(t, ok)
		assert.Equal(t, dir, solDir)
		invDir, ok := provider.InvokingDirectoryFromContext(execCtx)
		require.True(t, ok)
		assert.Equal(t, dir, invDir)
	})

	t.Run("existing invoking directory is preserved", func(t *testing.T) {
		other := t.TempDir()
		ctx := provider.WithInvokingDirectory(provider.WithWorkingDirectory(context.Background(), dir), other)
		pooled, execCtx, err := srv.preparePooled(ctx, "solution.yaml")
		require.NoError(t, err)
		t.Cleanup(pooled.Release)

		invDir, ok := provider.InvokingDirectoryFromContext(execCtx)
		require.True(t, ok)
		assert.Equal(t, other, invDir)
	})

	t.Run("nested solution provider wiring is attached", func(t *testing.T) {
		ctx := provider.WithWorkingDirectory(context.Background(), dir)
		pooled, execCtx, err := srv.preparePooled(ctx, solFile)
		require.NoError(t, err)
		t.Cleanup(pooled.Release)

		assert.NotNil(t, solutionprovider.LoaderFromContext(execCtx))
	})
}

func TestServer_preparePooled_PolicyDenied(t *testing.T) {
	cfg := &config.Config{
		Providers: config.ProvidersPolicyConfig{Denied: []string{"static"}},
	}
	srv, err := NewServer(
		WithServerVersion("test"),
		WithServerConfig(cfg),
		WithServerContext(config.WithConfig(context.Background(), cfg)),
	)
	require.NoError(t, err)

	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "solution.yaml"), []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: denied
  version: 1.0.0
spec:
  resolvers:
    greeting:
      resolve:
        with:
          - provider: static
            inputs:
              value: hello
`), 0o600))

	ctx, cancel, err := srv.requestContextWithCwd(context.Background(), dir)
	require.NoError(t, err)
	defer cancel()

	_, _, err = srv.preparePooled(ctx, "solution.yaml")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "static")
}

// TestServer_preparePooled_AuthHandlerFetcherFromRequest verifies auth handlers
// are fetched with a fetcher built from the request's config rather than the
// server's startup provider fetcher: an invalid signature mode in the request's
// config makes the signature policy fail closed, and that error must surface.
func TestServer_preparePooled_AuthHandlerFetcherFromRequest(t *testing.T) {
	srv, err := NewServer(WithServerVersion("test"))
	require.NoError(t, err)

	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "solution.yaml"), []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: auth-handler
  version: 1.0.0
bundle:
  plugins:
    - name: my-auth
      kind: auth-handler
      version: 1.0.0
spec:
  resolvers:
    greeting:
      resolve:
        with:
          - provider: static
            inputs:
              value: hello
`), 0o600))

	ctx := provider.WithWorkingDirectory(context.Background(), dir)
	ctx = auth.WithRegistry(ctx, auth.NewRegistry())
	ctx = config.WithConfig(ctx, &config.Config{
		Plugins: config.PluginsConfig{Signatures: config.PluginSignaturesConfig{Mode: "bogus"}},
	})

	_, _, err = srv.preparePooled(ctx, "solution.yaml")
	require.Error(t, err)
	assert.ErrorIs(t, err, prepare.ErrSignaturePolicy)
	assert.Contains(t, err.Error(), "no plugin fetcher is available")
	assert.Contains(t, err.Error(), "bogus")
}

func TestLocalSolution(t *testing.T) {
	dir := t.TempDir()
	solFile := filepath.Join(dir, "solution.yaml")
	require.NoError(t, os.WriteFile(solFile, []byte("kind: Solution\n"), 0o600))

	srv := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(srv.Close)

	ctx := provider.WithWorkingDirectory(context.Background(), dir)

	t.Run("relative path resolves against the working directory", func(t *testing.T) {
		local, errResult := localSolution(ctx, "solution.yaml")
		require.Nil(t, errResult)
		t.Cleanup(func() { _ = local.Close() })
		assert.Equal(t, solFile, local.Path)
		assert.False(t, local.Fetched())
	})

	tests := []struct {
		name string
		ref  string
		code string
	}{
		{name: "missing path", ref: "./missing.yaml", code: ErrCodeNotFound},
		{name: "stdin", ref: "-", code: ErrCodeInvalidInput},
		{name: "fetch failure", ref: srv.URL + "/solution.yaml", code: ErrCodeLoadFailed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			local, errResult := localSolution(ctx, tt.ref)
			assert.Nil(t, local)
			require.NotNil(t, errResult)
			assert.True(t, errResult.IsError)

			var te ToolError
			require.NoError(t, json.Unmarshal([]byte(errResult.Content[0].(mcp.TextContent).Text), &te))
			assert.Equal(t, tt.code, te.Code, te.Message)
			assert.Equal(t, "path", te.Field)
		})
	}
}
