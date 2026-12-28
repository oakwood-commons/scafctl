// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package secrets

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	zkeyring "github.com/zalando/go-keyring"
)

// testKeyring is an enhanced mock keyring for store tests that supports error injection.
type testKeyring struct {
	data      map[string]string
	getErr    error
	setErr    error
	deleteErr error
}

func newTestKeyring() *testKeyring {
	return &testKeyring{
		data: make(map[string]string),
	}
}

func (m *testKeyring) Get(service, account string) (string, error) {
	if m.getErr != nil {
		return "", m.getErr
	}
	key := service + ":" + account
	if value, ok := m.data[key]; ok {
		return value, nil
	}
	return "", ErrKeyNotFound
}

func (m *testKeyring) Set(service, account, value string) error {
	if m.setErr != nil {
		return m.setErr
	}
	key := service + ":" + account
	m.data[key] = value
	return nil
}

func (m *testKeyring) Delete(service, account string) error {
	if m.deleteErr != nil {
		return m.deleteErr
	}
	key := service + ":" + account
	delete(m.data, key)
	return nil
}

func TestNew(t *testing.T) {
	t.Run("creates store with default options", func(t *testing.T) {
		tmpDir := t.TempDir()
		keyring := newTestKeyring()

		store, err := New(
			WithSecretsDir(tmpDir),
			WithKeyring(keyring),
		)
		require.NoError(t, err)
		require.NotNil(t, store)

		// Verify master key was created
		_, err = keyring.Get(KeyringService, KeyringMasterKeyAccount)
		require.NoError(t, err)
	})

	t.Run("uses existing master key", func(t *testing.T) {
		tmpDir := t.TempDir()
		keyring := newTestKeyring()

		// Pre-populate master key
		key, err := generateMasterKey()
		require.NoError(t, err)
		err = SetMasterKeyInKeyring(keyring, key)
		require.NoError(t, err)

		store, err := New(
			WithSecretsDir(tmpDir),
			WithKeyring(keyring),
		)
		require.NoError(t, err)
		require.NotNil(t, store)
	})

	t.Run("deletes orphaned secrets when master key is missing", func(t *testing.T) {
		tmpDir := t.TempDir()
		keyring := newTestKeyring()

		// Create an "orphaned" secret file (encrypted with unknown key)
		fakeEncrypted := make([]byte, 50) // Doesn't matter, it will be deleted
		err := writeSecret(tmpDir, "orphaned-secret", fakeEncrypted)
		require.NoError(t, err)

		// Verify orphaned secret exists
		secrets, err := listSecrets(tmpDir)
		require.NoError(t, err)
		require.Len(t, secrets, 1)

		// Create store - should delete orphaned secrets
		store, err := New(
			WithSecretsDir(tmpDir),
			WithKeyring(keyring),
			WithOrphanCleanup(true),
		)
		require.NoError(t, err)
		require.NotNil(t, store)

		// Verify orphaned secrets were deleted
		secrets, err = listSecrets(tmpDir)
		require.NoError(t, err)
		assert.Empty(t, secrets)
	})

	t.Run("returns error for orphaned secrets by default", func(t *testing.T) {
		tmpDir := t.TempDir()
		keyring := newTestKeyring()

		fakeEncrypted := make([]byte, 50)
		err := writeSecret(tmpDir, "orphaned-secret", fakeEncrypted)
		require.NoError(t, err)

		_, err = New(
			WithSecretsDir(tmpDir),
			WithKeyring(keyring),
		)
		require.Error(t, err)
		assert.ErrorIs(t, err, ErrOrphanedSecrets)

		// Verify secrets were NOT deleted
		remaining, listErr := listSecrets(tmpDir)
		require.NoError(t, listErr)
		assert.Len(t, remaining, 1)
	})

	t.Run("returns error if keyring access fails", func(t *testing.T) {
		tmpDir := t.TempDir()
		keyring := newTestKeyring()
		keyring.getErr = errors.New("keyring locked")
		keyring.setErr = errors.New("keyring locked")

		_, err := New(
			WithSecretsDir(tmpDir),
			WithKeyring(keyring),
		)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "keyring")
	})
}

func TestNew_KeyringUnavailableFallsBackToFile(t *testing.T) {
	// Regression for issue 683: when the OS keyring is entirely unavailable
	// (e.g. headless/WSL/CI Linux with no org.freedesktop.secrets), store init
	// must degrade to the file backend, generate+persist a master key there,
	// and report KeyringBackend() == file -- instead of hard-failing.
	tmpDir := t.TempDir()

	unavailable := "The name org.freedesktop.secrets was not provided by any .service files"
	osKr := newTestKeyring()
	osKr.getErr = fmt.Errorf("%w: %s", ErrKeyringUnavailable, unavailable)
	osKr.setErr = fmt.Errorf("%w: %s", ErrKeyringUnavailable, unavailable)

	fileKr := newTestKeyring()

	chain := newChainKeyring(
		keyringEntry{keyring: newUnavailableKeyring(osKr), backend: KeyringBackendOS},
		keyringEntry{keyring: fileKr, backend: KeyringBackendFile},
	)

	store, err := New(
		WithSecretsDir(tmpDir),
		WithKeyring(chain),
	)
	require.NoError(t, err)
	require.NotNil(t, store)
	assert.Equal(t, KeyringBackendFile, store.KeyringBackend())

	// The generated master key landed in the file backend, not the OS one.
	_, err = fileKr.Get(KeyringService, KeyringMasterKeyAccount)
	require.NoError(t, err)

	// Round-trip a secret to confirm the store is fully usable.
	ctx := context.Background()
	require.NoError(t, store.Set(ctx, "token", []byte("value")))
	got, err := store.Get(ctx, "token")
	require.NoError(t, err)
	assert.Equal(t, []byte("value"), got)
}

// unavailableKeyring wraps a testKeyring but maps its configured OS-unavailable
// errors to ErrKeyringUnavailable on Get, faithfully mirroring production
// OSKeyring.Get. Returning ErrKeyringUnavailable (rather than ErrKeyNotFound)
// forces chainKeyring.Get to exercise its explicit skip-on-unavailable branch,
// so the regression test would fail if the chain stopped skipping it.
type unavailableKeyring struct {
	inner *testKeyring
}

func newUnavailableKeyring(inner *testKeyring) *unavailableKeyring {
	return &unavailableKeyring{inner: inner}
}

func (u *unavailableKeyring) Get(service, account string) (string, error) {
	val, err := u.inner.Get(service, account)
	if err != nil && isOSKeyringUnavailable(err) {
		return "", fmt.Errorf("%w: %w", ErrKeyringUnavailable, err)
	}
	return val, err
}

func (u *unavailableKeyring) Set(service, account, value string) error {
	return u.inner.Set(service, account, value)
}

func (u *unavailableKeyring) Delete(service, account string) error {
	return u.inner.Delete(service, account)
}

func TestStore_Get(t *testing.T) {
	setup := func(t *testing.T) (Store, string) {
		tmpDir := t.TempDir()
		keyring := newTestKeyring()

		store, err := New(
			WithSecretsDir(tmpDir),
			WithKeyring(keyring),
		)
		require.NoError(t, err)

		return store, tmpDir
	}

	t.Run("retrieves stored secret", func(t *testing.T) {
		store, _ := setup(t)
		ctx := context.Background()

		// Store a secret
		secretValue := []byte("my-secret-value")
		err := store.Set(ctx, "test-secret", secretValue)
		require.NoError(t, err)

		// Retrieve it
		value, err := store.Get(ctx, "test-secret")
		require.NoError(t, err)
		assert.Equal(t, secretValue, value)
	})

	t.Run("returns ErrNotFound for missing secret", func(t *testing.T) {
		store, _ := setup(t)
		ctx := context.Background()

		_, err := store.Get(ctx, "non-existent")
		assert.ErrorIs(t, err, ErrNotFound)
	})

	t.Run("returns ErrInvalidName for invalid name", func(t *testing.T) {
		store, _ := setup(t)
		ctx := context.Background()

		_, err := store.Get(ctx, ".invalid")
		assert.ErrorIs(t, err, ErrInvalidName)
	})

	t.Run("returns ErrCorrupted for corrupted file", func(t *testing.T) {
		store, tmpDir := setup(t)
		ctx := context.Background()

		// Write garbage to a secret file
		err := writeSecret(tmpDir, "corrupted", []byte("not-valid-encrypted-data"))
		require.NoError(t, err)

		_, err = store.Get(ctx, "corrupted")
		assert.ErrorIs(t, err, ErrCorrupted)

		// Verify corrupted file was deleted
		exists, err := secretExists(tmpDir, "corrupted")
		require.NoError(t, err)
		assert.False(t, exists)
	})

	t.Run("respects context cancellation", func(t *testing.T) {
		store, _ := setup(t)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		_, err := store.Get(ctx, "test-secret")
		assert.ErrorIs(t, err, context.Canceled)
	})
}

func TestStore_Set(t *testing.T) {
	setup := func(t *testing.T) (Store, string) {
		tmpDir := t.TempDir()
		keyring := newTestKeyring()

		store, err := New(
			WithSecretsDir(tmpDir),
			WithKeyring(keyring),
		)
		require.NoError(t, err)

		return store, tmpDir
	}

	t.Run("stores secret successfully", func(t *testing.T) {
		store, tmpDir := setup(t)
		ctx := context.Background()

		err := store.Set(ctx, "test-secret", []byte("secret-value"))
		require.NoError(t, err)

		// Verify file was created
		exists, err := secretExists(tmpDir, "test-secret")
		require.NoError(t, err)
		assert.True(t, exists)
	})

	t.Run("overwrites existing secret", func(t *testing.T) {
		store, _ := setup(t)
		ctx := context.Background()

		// Store original
		err := store.Set(ctx, "test-secret", []byte("original"))
		require.NoError(t, err)

		// Overwrite
		err = store.Set(ctx, "test-secret", []byte("updated"))
		require.NoError(t, err)

		// Verify updated value
		value, err := store.Get(ctx, "test-secret")
		require.NoError(t, err)
		assert.Equal(t, []byte("updated"), value)
	})

	t.Run("returns ErrInvalidName for invalid name", func(t *testing.T) {
		store, _ := setup(t)
		ctx := context.Background()

		err := store.Set(ctx, "-invalid", []byte("value"))
		assert.ErrorIs(t, err, ErrInvalidName)
	})

	t.Run("handles empty value", func(t *testing.T) {
		store, _ := setup(t)
		ctx := context.Background()

		err := store.Set(ctx, "empty-secret", []byte{})
		require.NoError(t, err)

		value, err := store.Get(ctx, "empty-secret")
		require.NoError(t, err)
		assert.Empty(t, value)
	})

	t.Run("handles large value", func(t *testing.T) {
		store, _ := setup(t)
		ctx := context.Background()

		// Create 100KB of data
		largeValue := make([]byte, 100*1024)
		for i := range largeValue {
			largeValue[i] = byte(i % 256)
		}

		err := store.Set(ctx, "large-secret", largeValue)
		require.NoError(t, err)

		value, err := store.Get(ctx, "large-secret")
		require.NoError(t, err)
		assert.Equal(t, largeValue, value)
	})

	t.Run("respects context cancellation", func(t *testing.T) {
		store, _ := setup(t)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		err := store.Set(ctx, "test-secret", []byte("value"))
		assert.ErrorIs(t, err, context.Canceled)
	})
}

func TestStore_Delete(t *testing.T) {
	setup := func(t *testing.T) (Store, string) {
		tmpDir := t.TempDir()
		keyring := newTestKeyring()

		store, err := New(
			WithSecretsDir(tmpDir),
			WithKeyring(keyring),
		)
		require.NoError(t, err)

		return store, tmpDir
	}

	t.Run("deletes existing secret", func(t *testing.T) {
		store, tmpDir := setup(t)
		ctx := context.Background()

		// Create secret
		err := store.Set(ctx, "test-secret", []byte("value"))
		require.NoError(t, err)

		// Delete it
		err = store.Delete(ctx, "test-secret")
		require.NoError(t, err)

		// Verify deleted
		exists, err := secretExists(tmpDir, "test-secret")
		require.NoError(t, err)
		assert.False(t, exists)
	})

	t.Run("succeeds for non-existent secret", func(t *testing.T) {
		store, _ := setup(t)
		ctx := context.Background()

		err := store.Delete(ctx, "non-existent")
		assert.NoError(t, err)
	})

	t.Run("returns ErrInvalidName for invalid name", func(t *testing.T) {
		store, _ := setup(t)
		ctx := context.Background()

		err := store.Delete(ctx, "..invalid")
		assert.ErrorIs(t, err, ErrInvalidName)
	})

	t.Run("respects context cancellation", func(t *testing.T) {
		store, _ := setup(t)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		err := store.Delete(ctx, "test-secret")
		assert.ErrorIs(t, err, context.Canceled)
	})
}

func TestStore_List(t *testing.T) {
	setup := func(t *testing.T) Store {
		tmpDir := t.TempDir()
		keyring := newTestKeyring()

		store, err := New(
			WithSecretsDir(tmpDir),
			WithKeyring(keyring),
		)
		require.NoError(t, err)

		return store
	}

	t.Run("lists all secrets", func(t *testing.T) {
		store := setup(t)
		ctx := context.Background()

		// Create some secrets
		secrets := []string{"secret1", "secret2", "api-key"}
		for _, name := range secrets {
			err := store.Set(ctx, name, []byte("value"))
			require.NoError(t, err)
		}

		// List
		names, err := store.List(ctx)
		require.NoError(t, err)
		assert.Len(t, names, len(secrets))

		// Check all secrets are present (order may vary)
		for _, name := range secrets {
			assert.Contains(t, names, name)
		}
	})

	t.Run("returns empty list when no secrets", func(t *testing.T) {
		store := setup(t)
		ctx := context.Background()

		names, err := store.List(ctx)
		require.NoError(t, err)
		assert.Empty(t, names)
	})

	t.Run("respects context cancellation", func(t *testing.T) {
		store := setup(t)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		_, err := store.List(ctx)
		assert.ErrorIs(t, err, context.Canceled)
	})
}

func TestStore_Exists(t *testing.T) {
	setup := func(t *testing.T) Store {
		tmpDir := t.TempDir()
		keyring := newTestKeyring()

		store, err := New(
			WithSecretsDir(tmpDir),
			WithKeyring(keyring),
		)
		require.NoError(t, err)

		return store
	}

	t.Run("returns true for existing secret", func(t *testing.T) {
		store := setup(t)
		ctx := context.Background()

		err := store.Set(ctx, "test-secret", []byte("value"))
		require.NoError(t, err)

		exists, err := store.Exists(ctx, "test-secret")
		require.NoError(t, err)
		assert.True(t, exists)
	})

	t.Run("returns false for non-existent secret", func(t *testing.T) {
		store := setup(t)
		ctx := context.Background()

		exists, err := store.Exists(ctx, "non-existent")
		require.NoError(t, err)
		assert.False(t, exists)
	})

	t.Run("returns ErrInvalidName for invalid name", func(t *testing.T) {
		store := setup(t)
		ctx := context.Background()

		_, err := store.Exists(ctx, ".invalid")
		assert.ErrorIs(t, err, ErrInvalidName)
	})

	t.Run("respects context cancellation", func(t *testing.T) {
		store := setup(t)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		_, err := store.Exists(ctx, "test-secret")
		assert.ErrorIs(t, err, context.Canceled)
	})
}

func TestStore_ConcurrentAccess(t *testing.T) {
	tmpDir := t.TempDir()
	keyring := newTestKeyring()

	store, err := New(
		WithSecretsDir(tmpDir),
		WithKeyring(keyring),
	)
	require.NoError(t, err)

	ctx := context.Background()
	const numGoroutines = 10
	const numOperations = 50

	// Run concurrent operations
	done := make(chan bool, numGoroutines)

	for i := 0; i < numGoroutines; i++ {
		go func() {
			for j := 0; j < numOperations; j++ {
				name := "secret"
				value := []byte("value")

				// Mix of operations
				switch j % 4 {
				case 0:
					_ = store.Set(ctx, name, value)
				case 1:
					_, _ = store.Get(ctx, name)
				case 2:
					_, _ = store.Exists(ctx, name)
				case 3:
					_, _ = store.List(ctx)
				}
			}
			done <- true
		}()
	}

	// Wait for all goroutines
	for i := 0; i < numGoroutines; i++ {
		<-done
	}

	// Should complete without panic or data race
}

func TestStore_RoundTrip(t *testing.T) {
	t.Run("stores and retrieves binary data correctly", func(t *testing.T) {
		tmpDir := t.TempDir()
		keyring := newTestKeyring()

		store, err := New(
			WithSecretsDir(tmpDir),
			WithKeyring(keyring),
		)
		require.NoError(t, err)

		ctx := context.Background()

		// Test various data types
		testCases := []struct {
			name  string
			value []byte
		}{
			{"text", []byte("hello world")},
			{"empty", []byte{}},
			{"binary", []byte{0x00, 0x01, 0x02, 0xFF, 0xFE}},
			{"unicode", []byte("日本語 🎉 emoji")},
			{"newlines", []byte("line1\nline2\r\nline3")},
			{"large", make([]byte, 100*1024)}, // 100KB
		}

		// Initialize large test case
		for i := range testCases[len(testCases)-1].value {
			testCases[len(testCases)-1].value[i] = byte(i % 256)
		}

		for _, tc := range testCases {
			t.Run(tc.name, func(t *testing.T) {
				err := store.Set(ctx, tc.name, tc.value)
				require.NoError(t, err)

				retrieved, err := store.Get(ctx, tc.name)
				require.NoError(t, err)

				// For empty slice, check length instead of equality
				// because nil and empty slice are semantically equivalent
				if len(tc.value) == 0 {
					assert.Len(t, retrieved, 0)
				} else {
					assert.Equal(t, tc.value, retrieved)
				}
			})
		}
	})

	t.Run("SecretsDir exposes backing directory", func(t *testing.T) {
		dir := t.TempDir()
		s, err := New(WithSecretsDir(dir), WithKeyring(newTestKeyring()))
		require.NoError(t, err)
		dp, ok := s.(interface{ SecretsDir() string })
		require.True(t, ok)
		assert.Equal(t, dir, dp.SecretsDir())
	})
}

func TestStore_EmbedderBinaryNameIsolation(t *testing.T) {
	t.Run("scopes keyring service on init and rotate", func(t *testing.T) {
		tmpDir := t.TempDir()
		kr := newTestKeyring()

		s, err := New(
			WithBinaryName("mycli"),
			WithSecretsDir(tmpDir),
			WithKeyring(kr),
		)
		require.NoError(t, err)

		// Master key is stored under "mycli", not "scafctl".
		_, err = kr.Get("mycli", KeyringMasterKeyAccount)
		require.NoError(t, err)
		_, err = kr.Get(KeyringService, KeyringMasterKeyAccount)
		assert.ErrorIs(t, err, ErrKeyNotFound)

		ctx := context.Background()
		require.NoError(t, s.Set(ctx, "api-key", []byte("val1")))
		require.NoError(t, s.Rotate(ctx))

		got, err := s.Get(ctx, "api-key")
		require.NoError(t, err)
		assert.Equal(t, []byte("val1"), got)
		_, err = kr.Get("mycli", KeyringMasterKeyAccount)
		require.NoError(t, err)
	})

	t.Run("scopes XDG data dir, MYCLI_SECRETS_DIR, MYCLI_SECRET_KEY, and MYCLI_REQUIRE_SECURE_KEYRING", func(t *testing.T) {
		dataHome := t.TempDir()
		scafctlOverrideDir := t.TempDir()
		mycliKey := base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef"))
		scafctlKey := base64.StdEncoding.EncodeToString([]byte("fedcba9876543210fedcba9876543210"))

		t.Setenv("XDG_DATA_HOME", dataHome)
		t.Setenv("SCAFCTL_SECRETS_DIR", scafctlOverrideDir)
		t.Setenv("SCAFCTL_SECRET_KEY", scafctlKey)
		t.Setenv("SCAFCTL_REQUIRE_SECURE_KEYRING", "true")
		t.Setenv("MYCLI_SECRETS_DIR", "")
		t.Setenv("MYCLI_SECRET_KEY", mycliKey)
		t.Setenv("MYCLI_REQUIRE_SECURE_KEYRING", "")

		unavailable := "The name org.freedesktop.secrets was not provided by any .service files"
		osKr := newTestKeyring()
		osKr.getErr = fmt.Errorf("%w: %s", ErrKeyringUnavailable, unavailable)
		osKr.setErr = fmt.Errorf("%w: %s", ErrKeyringUnavailable, unavailable)

		chain := newChainKeyring(
			keyringEntry{keyring: newUnavailableKeyring(osKr), backend: KeyringBackendOS},
			keyringEntry{keyring: newEnvKeyringForService(SecretKeyEnvVar("mycli"), "mycli"), backend: KeyringBackendEnv},
			keyringEntry{keyring: newFileKeyringForService(dataDirFor("mycli"), "mycli"), backend: KeyringBackendFile},
		)

		// SCAFCTL_REQUIRE_SECURE_KEYRING=true does not block mycli when MYCLI_REQUIRE_SECURE_KEYRING is unset.
		s, err := New(
			WithBinaryName("mycli"),
			WithKeyring(chain),
		)
		require.NoError(t, err)
		assert.Equal(t, KeyringBackendEnv, s.KeyringBackend())

		dp, ok := s.(interface{ SecretsDir() string })
		require.True(t, ok)
		assert.Equal(t, filepath.Join(dataHome, "mycli", "secrets"), dp.SecretsDir())

		// Setting MYCLI_SECRETS_DIR overrides the XDG default for mycli.
		customMycliDir := t.TempDir()
		t.Setenv("MYCLI_SECRETS_DIR", customMycliDir)
		s2, err := New(
			WithBinaryName("mycli"),
			WithKeyring(chain),
		)
		require.NoError(t, err)
		dp2 := s2.(interface{ SecretsDir() string })
		assert.Equal(t, customMycliDir, dp2.SecretsDir())

		// Setting MYCLI_REQUIRE_SECURE_KEYRING=true rejects insecure env fallback for mycli.
		t.Setenv("MYCLI_REQUIRE_SECURE_KEYRING", "true")
		_, err = New(
			WithBinaryName("mycli"),
			WithKeyring(chain),
		)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "requireSecureKeyring")
	})

	t.Run("dotted binary name with executable suffix normalizes idempotently", func(t *testing.T) {
		zkeyring.MockInitWithError(zkeyring.ErrUnsupportedPlatform)
		t.Cleanup(zkeyring.MockRestore)

		fakeHome := t.TempDir()
		dataHome := t.TempDir()
		dottedKey := base64.StdEncoding.EncodeToString([]byte("abcdef0123456789abcdef0123456789"))

		t.Setenv("HOME", fakeHome)
		t.Setenv("USERPROFILE", fakeHome)
		t.Setenv("XDG_DATA_HOME", dataHome)
		t.Setenv("MY_TOOL_CLI_SECRET_KEY", dottedKey)
		t.Setenv("MY_TOOL_CLI_SECRETS_DIR", "")
		t.Setenv("MY_TOOL_CLI_REQUIRE_SECURE_KEYRING", "")

		assert.Equal(t, "my.tool.cli", KeyringServiceFor("my.tool.cli.exe"))
		assert.Equal(t, "my.tool.cli", KeyringServiceFor("my.tool.cli"))
		assert.Equal(t, "MY_TOOL_CLI_SECRET_KEY", SecretKeyEnvVar("my.tool.cli.exe"))
		assert.Equal(t, "MY_TOOL_CLI_SECRETS_DIR", DirEnvVar("my.tool.cli.exe"))
		assert.Equal(t, "MY_TOOL_CLI_REQUIRE_SECURE_KEYRING", RequireSecureKeyringEnvVar("my.tool.cli.exe"))

		s, err := New(
			WithBinaryName("my.tool.cli.exe"),
			WithKeyring(NewDefaultKeyringFor("my.tool.cli.exe")),
		)
		require.NoError(t, err)
		assert.Equal(t, KeyringBackendEnv, s.KeyringBackend())

		dp, ok := s.(interface{ SecretsDir() string })
		require.True(t, ok)
		assert.Equal(t, filepath.Join(dataHome, "my.tool.cli", "secrets"), dp.SecretsDir())

		ctx := context.Background()
		require.NoError(t, s.Set(ctx, "dotted-secret", []byte("dotted-val")))
		got, err := s.Get(ctx, "dotted-secret")
		require.NoError(t, err)
		assert.Equal(t, []byte("dotted-val"), got)
	})

	t.Run("ListNamesReadOnly inspects directory without creating files or requiring master key", func(t *testing.T) {
		dataHome := t.TempDir()
		t.Setenv("XDG_DATA_HOME", dataHome)
		t.Setenv("MYCLI_SECRETS_DIR", "")
		t.Setenv("MYCLI_SECRET_KEY", "")
		t.Setenv("MYCLI_REQUIRE_SECURE_KEYRING", "true")

		ctx := context.Background()
		names, err := ListNamesReadOnly(ctx, WithBinaryName("mycli"))
		require.NoError(t, err)
		assert.Empty(t, names)

		_, statErr := os.Stat(filepath.Join(dataHome, "mycli"))
		assert.True(t, os.IsNotExist(statErr), "read-only listing must not create data or secrets directories")

		secretsDir := filepath.Join(dataHome, "mycli", "secrets")
		require.NoError(t, os.MkdirAll(secretsDir, 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(secretsDir, "alpha.enc"), []byte("ciphertext"), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(secretsDir, "mycli.token.enc"), []byte("ciphertext"), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(secretsDir, "ignore.txt"), []byte("note"), 0o600))

		names, err = ListNamesReadOnly(ctx, WithBinaryName("mycli"))
		require.NoError(t, err)
		assert.ElementsMatch(t, []string{"alpha", "mycli.token"}, names)
	})

	t.Run("UsableContextStore preserves explicit stores and rejects mismatched implicit stores", func(t *testing.T) {
		zkeyring.MockInitWithError(zkeyring.ErrUnsupportedPlatform)
		t.Cleanup(zkeyring.MockRestore)

		fakeHome := t.TempDir()
		t.Setenv("HOME", fakeHome)
		t.Setenv("USERPROFILE", fakeHome)

		ctx := context.Background()
		assert.Nil(t, UsableContextStore(ctx, "mycli"))

		mockStore := NewMockStore()
		assert.Same(t, mockStore, UsableContextStore(WithStore(ctx, mockStore), "mycli"))

		explicitStore, err := New(WithSecretsDir(t.TempDir()), WithKeyring(newTestKeyring()))
		require.NoError(t, err)
		assert.Equal(t, explicitStore, UsableContextStore(WithStore(ctx, explicitStore), "mycli"))

		// A built-in store created via New() without WithAutoScoped(true)
		// and supplied explicitly via RootOptions.SecretStore or MCP WithSecretStore is preserved.
		t.Setenv("SCAFCTL_SECRETS_DIR", t.TempDir())
		t.Setenv("SCAFCTL_SECRET_KEY", base64.StdEncoding.EncodeToString([]byte("0123456789abcdef0123456789abcdef")))
		t.Setenv("SCAFCTL_REQUIRE_SECURE_KEYRING", "false")
		defaultConstructedStore, err := New()
		require.NoError(t, err)
		assert.Equal(t, defaultConstructedStore, UsableContextStore(WithStore(ctx, defaultConstructedStore), "mycli"))

		implicitEnvStore := &store{
			binaryName:     "scafctl",
			keyringBackend: KeyringBackendEnv,
			cleanOrphans:   true,
			requireSecure:  false,
			autoScoped:     true,
			explicitTarget: false,
		}
		assert.Nil(t, UsableContextStore(WithStore(ctx, implicitEnvStore), "mycli"))

		t.Setenv("SCAFCTL_REQUIRE_SECURE_KEYRING", "false")
		assert.Equal(t, Store(implicitEnvStore), UsableContextStore(WithStore(ctx, implicitEnvStore), "scafctl"))

		t.Setenv("SCAFCTL_REQUIRE_SECURE_KEYRING", "true")
		assert.Nil(t, UsableContextStore(WithStore(ctx, implicitEnvStore), "scafctl"))

		implicitOSStore := &store{
			binaryName:     "scafctl",
			keyringBackend: KeyringBackendOS,
			cleanOrphans:   true,
			requireSecure:  false,
			autoScoped:     true,
			explicitTarget: false,
		}
		assert.Equal(t, Store(implicitOSStore), UsableContextStore(WithStore(ctx, implicitOSStore), "scafctl"))
	})

	t.Run("WithReadOnly never creates directories or keys and never deletes secrets", func(t *testing.T) {
		dataHome := t.TempDir()
		t.Setenv("XDG_DATA_HOME", dataHome)
		t.Setenv("MYCLI_SECRETS_DIR", "")
		t.Setenv("MYCLI_SECRET_KEY", "")
		t.Setenv("MYCLI_REQUIRE_SECURE_KEYRING", "false")

		emptyKR := newTestKeyring()
		ctx := context.Background()

		roEmpty, err := New(
			WithBinaryName("mycli"),
			WithKeyring(emptyKR),
			WithOrphanCleanup(true),
			WithReadOnly(true),
		)
		require.NoError(t, err)
		_, statErr := os.Stat(filepath.Join(dataHome, "mycli"))
		assert.True(t, os.IsNotExist(statErr), "WithReadOnly must not create XDG data or secrets directories")
		_, krErr := GetMasterKeyFromKeyringFor(emptyKR, "mycli")
		assert.ErrorIs(t, krErr, ErrKeyNotFound, "WithReadOnly must not generate or store a master key")

		_, err = roEmpty.Get(ctx, "missing")
		assert.ErrorIs(t, err, ErrNotFound)
		assert.ErrorIs(t, roEmpty.Set(ctx, "k", []byte("v")), ErrReadOnlyStore)
		assert.ErrorIs(t, roEmpty.Delete(ctx, "k"), ErrReadOnlyStore)
		assert.ErrorIs(t, roEmpty.Rotate(ctx), ErrReadOnlyStore)

		// Seed an orphaned .enc file and ensure WithReadOnly(true) + WithOrphanCleanup(true) preserves it.
		secretsDir := filepath.Join(dataHome, "mycli", "secrets")
		require.NoError(t, os.MkdirAll(secretsDir, 0o700))
		orphanFile := filepath.Join(secretsDir, "token.enc")
		require.NoError(t, os.WriteFile(orphanFile, []byte("corrupted-or-orphaned-ciphertext"), 0o600))

		_, orphanErr := New(
			WithBinaryName("mycli"),
			WithKeyring(emptyKR),
			WithOrphanCleanup(true),
			WithReadOnly(true),
		)
		require.ErrorIs(t, orphanErr, ErrOrphanedSecrets)
		_, statAfter := os.Stat(orphanFile)
		assert.NoError(t, statAfter, "orphaned secret file must be preserved in read-only mode")

		// With a valid master key, decryption failure on corrupted ciphertext also preserves the file.
		keyBytes := []byte("0123456789abcdef0123456789abcdef")
		require.NoError(t, SetMasterKeyInKeyringFor(emptyKR, "mycli", keyBytes))
		roKeyed, err := New(
			WithBinaryName("mycli"),
			WithKeyring(emptyKR),
			WithReadOnly(true),
		)
		require.NoError(t, err)
		_, getErr := roKeyed.Get(ctx, "token")
		require.ErrorIs(t, getErr, ErrCorrupted)
		_, statAfterGet := os.Stat(orphanFile)
		assert.NoError(t, statAfterGet, "corrupted secret file must not be deleted on read-only Get")
	})
}
