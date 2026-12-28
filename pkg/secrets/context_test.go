// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package secrets

import (
	"bytes"
	"context"
	"encoding/base64"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	zkeyring "github.com/zalando/go-keyring"
)

func TestStoreContext(t *testing.T) {
	assert.Nil(t, FromContext(nil)) //nolint:staticcheck // intentional nil ctx check
	assert.Nil(t, FromContext(context.Background()))
	assert.Equal(t, context.Background(), WithStore(context.Background(), nil))

	var typedNilStore *store
	var typedNilRO *readOnlyStore
	assert.Equal(t, context.Background(), WithStore(context.Background(), typedNilStore))
	assert.Equal(t, context.Background(), WithStore(context.Background(), typedNilRO))

	mock := NewMockStore()
	ctx := WithStore(context.Background(), mock)
	got := FromContext(ctx)
	require.NotNil(t, got)
	assert.Same(t, mock, got)
}

func TestReadOnlyView(t *testing.T) {
	t.Run("nil and idempotency", func(t *testing.T) {
		assert.Nil(t, ReadOnlyView(nil))
		var typedNilStore *store
		var typedNilRO *readOnlyStore
		assert.Nil(t, ReadOnlyView(typedNilStore))
		assert.Nil(t, ReadOnlyView(typedNilRO))
		assert.False(t, IsReadOnly(typedNilRO))

		mock := NewMockStore()
		roMock := ReadOnlyView(mock)
		require.NotNil(t, roMock)
		assert.Same(t, roMock, ReadOnlyView(roMock))
	})

	t.Run("built-in writable store preserves target and suppresses corrupt secret deletion", func(t *testing.T) {
		secretsDir := t.TempDir()
		kr := newTestKeyring()
		keyBytes := bytes.Repeat([]byte{1}, 32)
		require.NoError(t, SetMasterKeyInKeyringFor(kr, "mycli", keyBytes))

		writable, err := New(
			WithBinaryName("mycli"),
			WithSecretsDir(secretsDir),
			WithKeyring(kr),
		)
		require.NoError(t, err)
		ctx := context.Background()
		require.NoError(t, writable.Set(ctx, "valid-key", []byte("secret-val")))

		corruptPath := filepath.Join(secretsDir, "corrupt-key.enc")
		require.NoError(t, os.WriteFile(corruptPath, []byte("not-valid-ciphertext"), 0o600))

		roView := ReadOnlyView(writable)
		require.NotNil(t, roView)
		assert.False(t, IsReadOnly(writable))
		assert.True(t, IsReadOnly(roView))

		dp, ok := roView.(interface{ SecretsDir() string })
		require.True(t, ok)
		assert.Equal(t, secretsDir, dp.SecretsDir())
		assert.Equal(t, writable.KeyringBackend(), roView.KeyringBackend())

		got, err := roView.Get(ctx, "valid-key")
		require.NoError(t, err)
		assert.Equal(t, "secret-val", string(got))

		names, err := roView.List(ctx)
		require.NoError(t, err)
		assert.ElementsMatch(t, []string{"valid-key", "corrupt-key"}, names)

		exists, err := roView.Exists(ctx, "valid-key")
		require.NoError(t, err)
		assert.True(t, exists)

		// Corrupt read via ReadOnlyView fails without deleting the underlying file.
		_, err = roView.Get(ctx, "corrupt-key")
		require.ErrorIs(t, err, ErrCorrupted)
		_, statErr := os.Stat(corruptPath)
		assert.NoError(t, statErr, "ReadOnlyView must not delete corrupted secret file on Get")

		// Mutating methods fail with ErrReadOnlyStore.
		assert.ErrorIs(t, roView.Set(ctx, "other", []byte("v")), ErrReadOnlyStore)
		assert.ErrorIs(t, roView.Delete(ctx, "valid-key"), ErrReadOnlyStore)
		assert.ErrorIs(t, roView.Rotate(ctx), ErrReadOnlyStore)

		// Already-read-only built-in store is returned directly.
		roDirect, err := New(
			WithBinaryName("mycli"),
			WithSecretsDir(secretsDir),
			WithKeyring(kr),
			WithReadOnly(true),
		)
		require.NoError(t, err)
		assert.Same(t, roDirect, ReadOnlyView(roDirect))

		// UsableContextStore preserves ReadOnlyView for explicit target stores and checks scope on binary-scoped stores.
		assert.Same(t, roView, UsableContextStore(WithStore(ctx, roView), "othercli"))
	})

	t.Run("external Store implementation enforces read-only mutations", func(t *testing.T) {
		ctx := context.Background()
		ext := &externalDirStore{
			MockStore: NewMockStore(),
			dir:       "/custom/secrets",
			backend:   KeyringBackendOS,
		}
		require.NoError(t, ext.Set(ctx, "k", []byte("v")))

		ro := ReadOnlyView(ext)
		assert.True(t, IsReadOnly(ro))
		got, err := ro.Get(ctx, "k")
		require.NoError(t, err)
		assert.Equal(t, "v", string(got))
		assert.Equal(t, KeyringBackendOS, ro.KeyringBackend())
		dp, ok := ro.(interface{ SecretsDir() string })
		require.True(t, ok)
		assert.Equal(t, "/custom/secrets", dp.SecretsDir())

		exists, err := ro.Exists(ctx, "k")
		require.NoError(t, err)
		assert.True(t, exists)

		names, err := ro.List(ctx)
		require.NoError(t, err)
		assert.Equal(t, []string{"k"}, names)

		assert.ErrorIs(t, ro.Set(ctx, "k2", []byte("v2")), ErrReadOnlyStore)
		assert.ErrorIs(t, ro.Delete(ctx, "k"), ErrReadOnlyStore)
		assert.ErrorIs(t, ro.Rotate(ctx), ErrReadOnlyStore)

		cancelCtx, cancel := context.WithCancel(ctx)
		cancel()
		assert.ErrorIs(t, ro.Set(cancelCtx, "k2", []byte("v2")), context.Canceled)
		assert.ErrorIs(t, ro.Delete(cancelCtx, "k"), context.Canceled)
		assert.ErrorIs(t, ro.Rotate(cancelCtx), context.Canceled)
	})

	t.Run("UsableContextStore unwraps ReadOnlyView over implicit and auto-scoped built-in stores", func(t *testing.T) {
		zkeyring.MockInitWithError(zkeyring.ErrUnsupportedPlatform)
		t.Cleanup(zkeyring.MockRestore)

		fakeHome := t.TempDir()
		dataHome := t.TempDir()
		t.Setenv("HOME", fakeHome)
		t.Setenv("USERPROFILE", fakeHome)
		t.Setenv("XDG_DATA_HOME", dataHome)
		t.Setenv("SCAFCTL_SECRETS_DIR", "")
		t.Setenv("SCAFCTL_SECRET_KEY", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{1}, 32)))
		t.Setenv("SCAFCTL_REQUIRE_SECURE_KEYRING", "false")

		// Auto-scoped root store created with WithBinaryName + WithOrphanCleanup(true) + WithAutoScoped(true)
		autoRW, err := New(WithBinaryName("scafctl"), WithOrphanCleanup(true), WithAutoScoped(true))
		require.NoError(t, err)
		assert.Same(t, autoRW, UsableContextStore(WithStore(context.Background(), autoRW), "scafctl"))
		assert.Nil(t, UsableContextStore(WithStore(context.Background(), autoRW), "mycli"))

		roAutoRW := ReadOnlyView(autoRW)
		assert.Same(t, roAutoRW, UsableContextStore(WithStore(context.Background(), roAutoRW), "scafctl"))
		assert.Nil(t, UsableContextStore(WithStore(context.Background(), roAutoRW), "mycli"))

		// Auto-scoped read-only diagnostic store (cleanOrphans=false, readOnly=true, autoScoped=true)
		autoRO, err := New(WithBinaryName("scafctl"), WithReadOnly(true), WithAutoScoped(true))
		require.NoError(t, err)
		assert.Same(t, autoRO, UsableContextStore(WithStore(context.Background(), autoRO), "scafctl"))
		assert.Nil(t, UsableContextStore(WithStore(context.Background(), autoRO), "mycli"))

		// Explicit directory target overrides autoScoped and matches any binaryName.
		explicitDirStore, err := New(WithBinaryName("scafctl"), WithSecretsDir(t.TempDir()), WithAutoScoped(true))
		require.NoError(t, err)
		assert.Same(t, explicitDirStore, UsableContextStore(WithStore(context.Background(), explicitDirStore), "mycli"))
		roExplicit := ReadOnlyView(explicitDirStore)
		assert.Same(t, roExplicit, UsableContextStore(WithStore(context.Background(), roExplicit), "mycli"))

		// Caller-injected store created with WithBinaryName + WithOrphanCleanup(true)
		// (without WithAutoScoped) remains usable across different binary names.
		t.Setenv("SHAREDCLI_SECRETS_DIR", "")
		t.Setenv("SHAREDCLI_SECRET_KEY", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{2}, 32)))
		t.Setenv("SHAREDCLI_REQUIRE_SECURE_KEYRING", "false")
		injectedOrphanCleanup, err := New(WithBinaryName("sharedcli"), WithOrphanCleanup(true))
		require.NoError(t, err)
		assert.Same(t, injectedOrphanCleanup, UsableContextStore(WithStore(context.Background(), injectedOrphanCleanup), "mycli"))
		roInjected := ReadOnlyView(injectedOrphanCleanup)
		assert.Same(t, roInjected, UsableContextStore(WithStore(context.Background(), roInjected), "mycli"))
	})
}

type externalDirStore struct {
	*MockStore
	dir     string
	backend string
}

func (e *externalDirStore) SecretsDir() string     { return e.dir }
func (e *externalDirStore) KeyringBackend() string { return e.backend }
