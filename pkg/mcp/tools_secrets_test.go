// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package mcp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/oakwood-commons/scafctl/pkg/secrets"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	zkeyring "github.com/zalando/go-keyring"
)

func newSecretsToolRequest(args map[string]any) mcp.CallToolRequest {
	req := mcp.CallToolRequest{}
	req.Params.Name = "secrets_list"
	req.Params.Arguments = args
	return req
}

func TestSecretsListToolRegistration(t *testing.T) {
	t.Parallel()

	srv, err := NewServer(
		WithServerName("mycli"),
		WithServerVersion("test"),
	)
	require.NoError(t, err)

	tools := srv.mcpServer.ListTools()
	st, ok := tools["secrets_list"]
	require.True(t, ok, "secrets_list tool must be registered")
	assert.Contains(t, st.Tool.Description, "mycli")
	assert.NotContains(t, st.Tool.Description, "scafctl")
	require.NotNil(t, st.Tool.Annotations.ReadOnlyHint)
	assert.True(t, *st.Tool.Annotations.ReadOnlyHint)
	require.NotNil(t, st.Tool.Annotations.DestructiveHint)
	assert.False(t, *st.Tool.Annotations.DestructiveHint)
	require.NotNil(t, st.Tool.Annotations.IdempotentHint)
	assert.True(t, *st.Tool.Annotations.IdempotentHint)
	require.NotNil(t, st.Tool.Annotations.OpenWorldHint)
	assert.False(t, *st.Tool.Annotations.OpenWorldHint)
	require.NotEmpty(t, st.Tool.RawOutputSchema, "secrets_list should advertise an output schema")

	var schemaObj map[string]any
	require.NoError(t, json.Unmarshal(st.Tool.RawOutputSchema, &schemaObj))
	assert.Equal(t, "object", schemaObj["type"])
}

func TestHandleSecretsList(t *testing.T) {
	t.Parallel()

	t.Run("empty store returns object envelope with empty array", func(t *testing.T) {
		t.Parallel()
		srv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)

		mockStore := secrets.NewMockStore()
		ctx := secrets.WithStore(context.Background(), mockStore)

		result, err := srv.handleSecretsList(ctx, newSecretsToolRequest(map[string]any{}))
		require.NoError(t, err)
		require.False(t, result.IsError)

		rawText := extractJSONContent(t, result)
		assert.Contains(t, rawText, `"secrets":[]`)

		var out secretsListOutput
		require.NoError(t, json.Unmarshal([]byte(rawText), &out))
		assert.NotNil(t, out.Secrets)
		assert.Empty(t, out.Secrets)
		assert.Equal(t, 0, out.Count)
		assert.Empty(t, mockStore.GetCalls, "secrets_list must never call store.Get")
	})

	t.Run("returns metadata only without decrypting or exposing secret values", func(t *testing.T) {
		t.Parallel()
		mockStore := secrets.NewMockStore()
		mockStore.Data["zeta-key"] = []byte("SUPER-SENSITIVE-VALUE-1")
		mockStore.Data["alpha-key"] = []byte("SUPER-SENSITIVE-VALUE-2")
		mockStore.Data["mycli.auth.token"] = []byte("SUPER-SENSITIVE-TOKEN-3")
		mockStore.Data["scafctl.auth.token"] = []byte("SUPER-SENSITIVE-TOKEN-4")

		serverCtx := secrets.WithStore(context.Background(), mockStore)
		srv, err := NewServer(
			WithServerName("mycli"),
			WithServerVersion("test"),
			WithServerContext(serverCtx),
		)
		require.NoError(t, err)

		// Default: excludes internal secrets
		resDefault, err := srv.handleSecretsList(context.Background(), newSecretsToolRequest(map[string]any{}))
		require.NoError(t, err)
		require.False(t, resDefault.IsError)

		rawDefault := extractJSONContent(t, resDefault)
		assert.NotContains(t, rawDefault, "SUPER-SENSITIVE")
		var outDefault secretsListOutput
		require.NoError(t, json.Unmarshal([]byte(rawDefault), &outDefault))
		assert.Equal(t, 2, outDefault.Count)
		assert.Equal(t, []secrets.SecretListItem{
			{Name: "alpha-key", Type: "user"},
			{Name: "zeta-key", Type: "user"},
		}, outDefault.Secrets)

		// include_internal: true includes and classifies internal secrets
		resAll, err := srv.handleSecretsList(context.Background(), newSecretsToolRequest(map[string]any{
			"include_internal": true,
		}))
		require.NoError(t, err)
		require.False(t, resAll.IsError)

		rawAll := extractJSONContent(t, resAll)
		assert.NotContains(t, rawAll, "SUPER-SENSITIVE")
		var outAll secretsListOutput
		require.NoError(t, json.Unmarshal([]byte(rawAll), &outAll))
		assert.Equal(t, 4, outAll.Count)
		assert.Equal(t, []secrets.SecretListItem{
			{Name: "alpha-key", Type: "user"},
			{Name: "mycli.auth.token", Type: "internal"},
			{Name: "scafctl.auth.token", Type: "internal"},
			{Name: "zeta-key", Type: "user"},
		}, outAll.Secrets)

		assert.Empty(t, mockStore.GetCalls, "secrets_list must never read or decrypt secret values")
	})

	t.Run("returns structured EXECUTION_FAILED error when store.List fails", func(t *testing.T) {
		t.Parallel()
		srv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)

		mockStore := secrets.NewMockStore()
		mockStore.ListErr = errors.New("disk I/O failure")
		ctx := secrets.WithStore(context.Background(), mockStore)

		res, err := srv.handleSecretsList(ctx, newSecretsToolRequest(map[string]any{}))
		require.NoError(t, err)
		require.True(t, res.IsError)

		var te ToolError
		require.NoError(t, json.Unmarshal([]byte(extractJSONContent(t, res)), &te))
		assert.Equal(t, ErrCodeExecFailed, te.Code)
	})

	t.Run("surfaces metadata, filters by tag, and validates malformed tag filters", func(t *testing.T) {
		t.Parallel()
		srv, err := NewServer(WithServerVersion("test"))
		require.NoError(t, err)

		ts := time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC)
		mockStore := secrets.NewMockStore()
		mockStore.Data["prod-api"] = []byte("SENSITIVE-PROD")
		mockStore.Data["dev-api"] = []byte("SENSITIVE-DEV")
		require.NoError(t, mockStore.SetMetadata(context.Background(), "prod-api", secrets.SecretMetadata{
			Description: "Production API key",
			Tags:        map[string]string{"env": "prod", "team": "platform"},
			CreatedAt:   ts,
			UpdatedAt:   ts,
		}))
		require.NoError(t, mockStore.SetMetadata(context.Background(), "dev-api", secrets.SecretMetadata{
			Description: "Development API key",
			Tags:        map[string]string{"env": "dev", "team": "platform"},
			CreatedAt:   ts,
			UpdatedAt:   ts,
		}))
		ctx := secrets.WithStore(context.Background(), mockStore)

		resFiltered, err := srv.handleSecretsList(ctx, newSecretsToolRequest(map[string]any{
			"tag": []any{"env=prod", "team=platform"},
		}))
		require.NoError(t, err)
		require.False(t, resFiltered.IsError)
		raw := extractJSONContent(t, resFiltered)
		assert.NotContains(t, raw, "SENSITIVE-")

		var out secretsListOutput
		require.NoError(t, json.Unmarshal([]byte(raw), &out))
		assert.Equal(t, 1, out.Count)
		assert.Equal(t, []secrets.SecretListItem{
			{
				Name:        "prod-api",
				Type:        "user",
				Description: "Production API key",
				Tags:        map[string]string{"env": "prod", "team": "platform"},
				CreatedAt:   "2026-04-01T12:00:00Z",
				UpdatedAt:   "2026-04-01T12:00:00Z",
			},
		}, out.Secrets)

		// Invalid tag values, conflicting duplicate tag keys, or non-array/non-string tag inputs return INVALID_INPUT without calling store.List.
		for _, badTagArg := range []any{
			[]any{"not-a-kv-pair"},
			[]any{"env=prod", "env=dev"},
			"env=prod",
			map[string]any{"env": "prod"},
			[]any{123},
		} {
			mockStore.ListCalls = 0
			resBadTag, callErr := srv.handleSecretsList(ctx, newSecretsToolRequest(map[string]any{
				"tag": badTagArg,
			}))
			require.NoError(t, callErr)
			require.True(t, resBadTag.IsError)
			var te ToolError
			require.NoError(t, json.Unmarshal([]byte(extractJSONContent(t, resBadTag)), &te))
			assert.Equal(t, ErrCodeInvalidInput, te.Code)
			assert.Equal(t, "tag", te.Field)
			assert.Zero(t, mockStore.ListCalls)
		}

		// ListMetadataErr returns EXECUTION_FAILED.
		var te ToolError
		mockStore.ListMetadataErr = errors.New("metadata read failed")
		resMetaErr, err := srv.handleSecretsList(ctx, newSecretsToolRequest(map[string]any{}))
		require.NoError(t, err)
		require.True(t, resMetaErr.IsError)
		require.NoError(t, json.Unmarshal([]byte(extractJSONContent(t, resMetaErr)), &te))
		assert.Equal(t, ErrCodeExecFailed, te.Code)
	})
}

func TestHandleSecretsList_ReadOnlyWithoutInjectedStore(t *testing.T) {
	zkeyring.MockInitWithError(zkeyring.ErrUnsupportedPlatform)
	t.Cleanup(zkeyring.MockRestore)

	fakeHome := t.TempDir()
	dataHome := t.TempDir()
	t.Setenv("HOME", fakeHome)
	t.Setenv("USERPROFILE", fakeHome)
	t.Setenv("XDG_DATA_HOME", dataHome)
	t.Setenv("MYCLI_SECRETS_DIR", "")
	t.Setenv("MYCLI_SECRET_KEY", "")
	t.Setenv("MYCLI_REQUIRE_SECURE_KEYRING", "true")

	srv, err := NewServer(
		WithServerName("mycli"),
		WithServerVersion("test"),
	)
	require.NoError(t, err)

	// Missing directory returns an empty list without creating directories or master.key.
	resEmpty, err := srv.handleSecretsList(context.Background(), newSecretsToolRequest(map[string]any{}))
	require.NoError(t, err)
	require.False(t, resEmpty.IsError)

	var outEmpty secretsListOutput
	require.NoError(t, json.Unmarshal([]byte(extractJSONContent(t, resEmpty)), &outEmpty))
	assert.Empty(t, outEmpty.Secrets)
	assert.Equal(t, 0, outEmpty.Count)

	_, statErr := os.Stat(filepath.Join(dataHome, "mycli"))
	assert.True(t, os.IsNotExist(statErr), "secrets_list must not create directories or master.key on disk")

	// Pre-existing encrypted files and sidecar metadata.json are listed without needing a master key.
	secretsDir := filepath.Join(dataHome, "mycli", "secrets")
	require.NoError(t, os.MkdirAll(secretsDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(secretsDir, "db-pass.enc"), []byte("ciphertext-1"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(secretsDir, "mycli.auth.token.enc"), []byte("ciphertext-2"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(secretsDir, "metadata.json"), []byte(`{
  "version": 1,
  "secrets": {
    "db-pass": {
      "description": "Primary database password",
      "tags": {"env": "prod"},
      "createdAt": "2026-04-01T12:00:00Z",
      "updatedAt": "2026-04-01T12:00:00Z"
    }
  }
}`), 0o600))

	resUser, err := srv.handleSecretsList(context.Background(), newSecretsToolRequest(map[string]any{}))
	require.NoError(t, err)
	require.False(t, resUser.IsError)

	var outUser secretsListOutput
	require.NoError(t, json.Unmarshal([]byte(extractJSONContent(t, resUser)), &outUser))
	assert.Equal(t, 1, outUser.Count)
	assert.Equal(t, []secrets.SecretListItem{{
		Name:        "db-pass",
		Type:        "user",
		Description: "Primary database password",
		Tags:        map[string]string{"env": "prod"},
		CreatedAt:   "2026-04-01T12:00:00Z",
		UpdatedAt:   "2026-04-01T12:00:00Z",
	}}, outUser.Secrets)

	resAll, err := srv.handleSecretsList(context.Background(), newSecretsToolRequest(map[string]any{
		"include_internal": true,
	}))
	require.NoError(t, err)
	require.False(t, resAll.IsError)

	var outAll secretsListOutput
	require.NoError(t, json.Unmarshal([]byte(extractJSONContent(t, resAll)), &outAll))
	assert.Equal(t, 2, outAll.Count)
	assert.Equal(t, []secrets.SecretListItem{
		{
			Name:        "db-pass",
			Type:        "user",
			Description: "Primary database password",
			Tags:        map[string]string{"env": "prod"},
			CreatedAt:   "2026-04-01T12:00:00Z",
			UpdatedAt:   "2026-04-01T12:00:00Z",
		},
		{Name: "mycli.auth.token", Type: "internal"},
	}, outAll.Secrets)

	// Explicitly injecting a built-in secrets.New() store without target options via WithSecretStore
	// is preserved even when the MCP server name differs from the default binary scope.
	t.Setenv("SCAFCTL_SECRETS_DIR", filepath.Join(t.TempDir(), "injected-default-secrets"))
	t.Setenv("SCAFCTL_SECRET_KEY", base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef")))
	t.Setenv("SCAFCTL_REQUIRE_SECURE_KEYRING", "false")
	builtInStore, err := secrets.New()
	require.NoError(t, err)
	require.NoError(t, builtInStore.Set(context.Background(), "injected-builtin", []byte("val")))

	srvInjected, err := NewServer(
		WithServerName("mycli"),
		WithServerVersion("test"),
		WithSecretStore(builtInStore),
	)
	require.NoError(t, err)

	resInjected, err := srvInjected.handleSecretsList(context.Background(), newSecretsToolRequest(map[string]any{}))
	require.NoError(t, err)
	require.False(t, resInjected.IsError)
	var outInjected secretsListOutput
	require.NoError(t, json.Unmarshal([]byte(extractJSONContent(t, resInjected)), &outInjected))
	assert.Equal(t, []secrets.SecretListItem{{Name: "injected-builtin", Type: "user"}}, outInjected.Secrets)
}

func TestHandleSecretsList_StoreInitError(t *testing.T) {
	// Not parallel: uses t.Setenv for MYCLI_SECRETS_DIR pointing at a regular file so directory inspection fails deterministically.
	badFile := filepath.Join(t.TempDir(), "not-a-dir")
	require.NoError(t, os.WriteFile(badFile, []byte("x"), 0o600))
	t.Setenv("XDG_DATA_HOME", badFile)
	t.Setenv("MYCLI_SECRETS_DIR", badFile)

	srv, err := NewServer(
		WithServerName("mycli"),
		WithServerVersion("test"),
	)
	require.NoError(t, err)

	res, err := srv.handleSecretsList(context.Background(), newSecretsToolRequest(map[string]any{}))
	require.NoError(t, err)
	require.True(t, res.IsError)

	var te ToolError
	require.NoError(t, json.Unmarshal([]byte(extractJSONContent(t, res)), &te))
	assert.Equal(t, ErrCodeConfigError, te.Code)
	assert.Contains(t, te.Suggestion, "mycli auth diagnose")
}

func TestHandleSecretsList_LazyAutoScopedStorePreservesOrphans(t *testing.T) {
	dataHome := t.TempDir()
	t.Setenv("XDG_DATA_HOME", dataHome)
	t.Setenv("MYCLI_SECRETS_DIR", "")
	t.Setenv("MYCLI_SECRET_KEY", "")
	t.Setenv("MYCLI_REQUIRE_SECURE_KEYRING", "false")

	secretsDir := filepath.Join(dataHome, "mycli", "secrets")
	require.NoError(t, os.MkdirAll(secretsDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(secretsDir, "orphan-api.enc"), []byte("ciphertext"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(secretsDir, "metadata.json"), []byte(`{
  "version": 1,
  "secrets": {
    "orphan-api": {
      "description": "Orphaned token",
      "tags": {"env": "prod"}
    }
  }
}`), 0o600))

	lazyStore := secrets.NewLazy(
		secrets.WithBinaryName("mycli"),
		secrets.WithOrphanCleanup(true),
		secrets.WithAutoScoped(true),
	)
	serverCtx := secrets.WithStore(context.Background(), lazyStore)
	srv, err := NewServer(
		WithServerName("mycli"),
		WithServerVersion("test"),
		WithServerContext(serverCtx),
	)
	require.NoError(t, err)

	res, err := srv.handleSecretsList(context.Background(), newSecretsToolRequest(map[string]any{
		"tag": []any{"env=prod"},
	}))
	require.NoError(t, err)
	require.False(t, res.IsError)

	var out secretsListOutput
	require.NoError(t, json.Unmarshal([]byte(extractJSONContent(t, res)), &out))
	assert.Equal(t, 1, out.Count)
	assert.Equal(t, "orphan-api", out.Secrets[0].Name)
	assert.Equal(t, "Orphaned token", out.Secrets[0].Description)
	assert.FileExists(t, filepath.Join(secretsDir, "orphan-api.enc"))
	assert.FileExists(t, filepath.Join(secretsDir, "metadata.json"))
	assert.NoFileExists(t, filepath.Join(dataHome, "mycli", "master.key"))
}

func BenchmarkHandleSecretsList(b *testing.B) {
	mockStore := secrets.NewMockStore()
	mockStore.Data["zeta-key"] = []byte("v1")
	mockStore.Data["alpha-key"] = []byte("v2")
	mockStore.Data["mycli.auth.token"] = []byte("v3")

	serverCtx := secrets.WithStore(context.Background(), mockStore)
	srv, err := NewServer(
		WithServerName("mycli"),
		WithServerVersion("bench"),
		WithServerContext(serverCtx),
	)
	if err != nil {
		b.Fatal(err)
	}
	req := newSecretsToolRequest(map[string]any{"include_internal": true})
	ctx := context.Background()

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_, _ = srv.handleSecretsList(ctx, req)
	}
}
