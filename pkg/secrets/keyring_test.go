// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package secrets

import (
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/zalando/go-keyring"
)

// mockKeyringForTest is an in-memory keyring implementation for testing.
type mockKeyringForTest struct {
	data      map[string]string
	getErr    error
	setErr    error
	deleteErr error
}

func newMockKeyringForTest() *mockKeyringForTest {
	return &mockKeyringForTest{
		data: make(map[string]string),
	}
}

func (m *mockKeyringForTest) Get(service, account string) (string, error) {
	if m.getErr != nil {
		return "", m.getErr
	}
	key := service + ":" + account
	val, ok := m.data[key]
	if !ok {
		return "", ErrKeyNotFound
	}
	return val, nil
}

func (m *mockKeyringForTest) Set(service, account, value string) error {
	if m.setErr != nil {
		return m.setErr
	}
	key := service + ":" + account
	m.data[key] = value
	return nil
}

func (m *mockKeyringForTest) Delete(service, account string) error {
	if m.deleteErr != nil {
		return m.deleteErr
	}
	key := service + ":" + account
	delete(m.data, key)
	return nil
}

func TestMockKeyring_CRUD(t *testing.T) {
	kr := newMockKeyringForTest()

	// Test Get on non-existent key
	_, err := kr.Get("service", "account")
	assert.ErrorIs(t, err, ErrKeyNotFound)

	// Test Set
	err = kr.Set("service", "account", "secret-value")
	require.NoError(t, err)

	// Test Get after Set
	val, err := kr.Get("service", "account")
	require.NoError(t, err)
	assert.Equal(t, "secret-value", val)

	// Test overwrite
	err = kr.Set("service", "account", "new-value")
	require.NoError(t, err)

	val, err = kr.Get("service", "account")
	require.NoError(t, err)
	assert.Equal(t, "new-value", val)

	// Test Delete
	err = kr.Delete("service", "account")
	require.NoError(t, err)

	// Test Get after Delete
	_, err = kr.Get("service", "account")
	assert.ErrorIs(t, err, ErrKeyNotFound)

	// Test Delete non-existent (should not error in mock)
	err = kr.Delete("service", "nonexistent")
	require.NoError(t, err)
}

func TestEnvKeyring_Get(t *testing.T) {
	tests := []struct {
		name     string
		envValue string
		service  string
		account  string
		wantVal  string
		wantErr  error
	}{
		{
			name:     "master key found",
			envValue: "base64-encoded-key",
			service:  KeyringService,
			account:  KeyringMasterKeyAccount,
			wantVal:  "base64-encoded-key",
			wantErr:  nil,
		},
		{
			name:     "master key not set",
			envValue: "",
			service:  KeyringService,
			account:  KeyringMasterKeyAccount,
			wantVal:  "",
			wantErr:  ErrKeyNotFound,
		},
		{
			name:     "wrong service",
			envValue: "base64-encoded-key",
			service:  "other-service",
			account:  KeyringMasterKeyAccount,
			wantVal:  "",
			wantErr:  ErrKeyNotFound,
		},
		{
			name:     "wrong account",
			envValue: "base64-encoded-key",
			service:  KeyringService,
			account:  "other-account",
			wantVal:  "",
			wantErr:  ErrKeyNotFound,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Use a unique env var for each test
			envKey := "TEST_SECRET_KEY_" + tt.name
			if tt.envValue != "" {
				t.Setenv(envKey, tt.envValue)
			}

			kr := newEnvKeyring(envKey)
			val, err := kr.Get(tt.service, tt.account)

			if tt.wantErr != nil {
				assert.ErrorIs(t, err, tt.wantErr)
			} else {
				require.NoError(t, err)
				assert.Equal(t, tt.wantVal, val)
			}
		})
	}
}

func TestEnvKeyring_SetAndDelete(t *testing.T) {
	kr := newEnvKeyring("TEST_ENV_KEY")

	// Set should return a read-only error so the chain skips to a writable backend
	err := kr.Set("service", "account", "value")
	assert.Error(t, err)
	assert.True(t, errors.Is(err, ErrKeyringReadOnly))

	// Delete should return a read-only error
	err = kr.Delete("service", "account")
	assert.Error(t, err)
	assert.True(t, errors.Is(err, ErrKeyringReadOnly))
}

func TestGetMasterKeyFromKeyring(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		kr := newMockKeyringForTest()
		originalKey := make([]byte, masterKeySize)
		for i := range originalKey {
			originalKey[i] = byte(i)
		}
		encoded := base64.StdEncoding.EncodeToString(originalKey)
		_ = kr.Set(KeyringService, KeyringMasterKeyAccount, encoded)

		key, err := GetMasterKeyFromKeyring(kr)
		require.NoError(t, err)
		assert.Equal(t, originalKey, key)
	})

	t.Run("key not found", func(t *testing.T) {
		kr := newMockKeyringForTest()

		_, err := GetMasterKeyFromKeyring(kr)
		assert.ErrorIs(t, err, ErrKeyNotFound)
	})

	t.Run("invalid base64", func(t *testing.T) {
		kr := newMockKeyringForTest()
		_ = kr.Set(KeyringService, KeyringMasterKeyAccount, "not-valid-base64!!!")

		_, err := GetMasterKeyFromKeyring(kr)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "failed to decode master key")
	})

	t.Run("wrong key size", func(t *testing.T) {
		kr := newMockKeyringForTest()
		shortKey := make([]byte, 16) // Wrong size
		encoded := base64.StdEncoding.EncodeToString(shortKey)
		_ = kr.Set(KeyringService, KeyringMasterKeyAccount, encoded)

		_, err := GetMasterKeyFromKeyring(kr)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "invalid master key size")
	})
}

func TestSetMasterKeyInKeyring(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		kr := newMockKeyringForTest()
		key := make([]byte, masterKeySize)
		for i := range key {
			key[i] = byte(i)
		}

		err := SetMasterKeyInKeyring(kr, key)
		require.NoError(t, err)

		// Verify it can be retrieved
		retrieved, err := GetMasterKeyFromKeyring(kr)
		require.NoError(t, err)
		assert.Equal(t, key, retrieved)
	})

	t.Run("wrong key size", func(t *testing.T) {
		kr := newMockKeyringForTest()
		shortKey := make([]byte, 16)

		err := SetMasterKeyInKeyring(kr, shortKey)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "invalid master key size")
	})

	t.Run("keyring error", func(t *testing.T) {
		kr := newMockKeyringForTest()
		kr.setErr = NewKeyringError("set", errors.New("keyring error"))
		key := make([]byte, masterKeySize)

		err := SetMasterKeyInKeyring(kr, key)
		assert.Error(t, err)
	})
}

func TestDeleteMasterKeyFromKeyring(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		kr := newMockKeyringForTest()
		key := make([]byte, masterKeySize)
		_ = SetMasterKeyInKeyring(kr, key)

		err := DeleteMasterKeyFromKeyring(kr)
		require.NoError(t, err)

		// Verify it's deleted
		_, err = GetMasterKeyFromKeyring(kr)
		assert.ErrorIs(t, err, ErrKeyNotFound)
	})

	t.Run("non-existent key", func(t *testing.T) {
		kr := newMockKeyringForTest()

		// Should not error on non-existent
		err := DeleteMasterKeyFromKeyring(kr)
		require.NoError(t, err)
	})
}

func TestKeyringConstants(t *testing.T) {
	assert.Equal(t, "scafctl", KeyringService)
	assert.Equal(t, "master-key", KeyringMasterKeyAccount)
	assert.Equal(t, "SCAFCTL_SECRET_KEY", EnvSecretKey)
}

func TestFileKeyring_Get(t *testing.T) {
	t.Run("returns key from file", func(t *testing.T) {
		dir := t.TempDir()
		kr := newFileKeyring(dir)

		// Write a key file
		err := os.WriteFile(filepath.Join(dir, masterKeyFileName), []byte("my-secret-key"), 0o600)
		require.NoError(t, err)

		val, err := kr.Get(KeyringService, KeyringMasterKeyAccount)
		require.NoError(t, err)
		assert.Equal(t, "my-secret-key", val)
	})

	t.Run("returns ErrKeyNotFound when file missing", func(t *testing.T) {
		dir := t.TempDir()
		kr := newFileKeyring(dir)

		_, err := kr.Get(KeyringService, KeyringMasterKeyAccount)
		assert.ErrorIs(t, err, ErrKeyNotFound)
	})

	t.Run("returns ErrKeyNotFound for wrong service", func(t *testing.T) {
		dir := t.TempDir()
		kr := newFileKeyring(dir)

		_, err := kr.Get("other-service", KeyringMasterKeyAccount)
		assert.ErrorIs(t, err, ErrKeyNotFound)
	})

	t.Run("returns ErrKeyNotFound for wrong account", func(t *testing.T) {
		dir := t.TempDir()
		kr := newFileKeyring(dir)

		_, err := kr.Get(KeyringService, "other-account")
		assert.ErrorIs(t, err, ErrKeyNotFound)
	})

	t.Run("returns ErrKeyNotFound for empty file", func(t *testing.T) {
		dir := t.TempDir()
		kr := newFileKeyring(dir)

		err := os.WriteFile(filepath.Join(dir, masterKeyFileName), []byte(""), 0o600)
		require.NoError(t, err)

		_, err = kr.Get(KeyringService, KeyringMasterKeyAccount)
		assert.ErrorIs(t, err, ErrKeyNotFound)
	})
}

func TestFileKeyring_Set(t *testing.T) {
	t.Run("writes key to file with correct permissions", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("Windows does not enforce Unix permission bits")
		}

		dir := t.TempDir()
		kr := newFileKeyring(dir)

		err := kr.Set(KeyringService, KeyringMasterKeyAccount, "my-secret-value")
		require.NoError(t, err)

		// Verify file contents
		data, err := os.ReadFile(filepath.Join(dir, masterKeyFileName))
		require.NoError(t, err)
		assert.Equal(t, "my-secret-value", string(data))

		// Verify permissions
		info, err := os.Stat(filepath.Join(dir, masterKeyFileName))
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	})

	t.Run("creates directory if missing", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "nested", "dir")
		kr := newFileKeyring(dir)

		err := kr.Set(KeyringService, KeyringMasterKeyAccount, "my-secret-value")
		require.NoError(t, err)

		data, err := os.ReadFile(filepath.Join(dir, masterKeyFileName))
		require.NoError(t, err)
		assert.Equal(t, "my-secret-value", string(data))
	})

	t.Run("rejects non-master-key accounts", func(t *testing.T) {
		dir := t.TempDir()
		kr := newFileKeyring(dir)

		err := kr.Set("other-service", "other-account", "value")
		assert.Error(t, err)
		assert.True(t, errors.Is(err, ErrKeyringAccess))
	})

	t.Run("overwrites existing key", func(t *testing.T) {
		dir := t.TempDir()
		kr := newFileKeyring(dir)

		err := kr.Set(KeyringService, KeyringMasterKeyAccount, "first-value")
		require.NoError(t, err)

		err = kr.Set(KeyringService, KeyringMasterKeyAccount, "second-value")
		require.NoError(t, err)

		data, err := os.ReadFile(filepath.Join(dir, masterKeyFileName))
		require.NoError(t, err)
		assert.Equal(t, "second-value", string(data))
	})
}

func TestFileKeyring_Delete(t *testing.T) {
	t.Run("removes key file", func(t *testing.T) {
		dir := t.TempDir()
		kr := newFileKeyring(dir)

		err := os.WriteFile(filepath.Join(dir, masterKeyFileName), []byte("value"), 0o600)
		require.NoError(t, err)

		err = kr.Delete(KeyringService, KeyringMasterKeyAccount)
		require.NoError(t, err)

		_, err = os.Stat(filepath.Join(dir, masterKeyFileName))
		assert.True(t, os.IsNotExist(err))
	})

	t.Run("idempotent delete", func(t *testing.T) {
		dir := t.TempDir()
		kr := newFileKeyring(dir)

		err := kr.Delete(KeyringService, KeyringMasterKeyAccount)
		require.NoError(t, err)
	})
}

func TestFileKeyring_RoundTrip(t *testing.T) {
	dir := t.TempDir()
	kr := newFileKeyring(dir)

	// Set
	err := kr.Set(KeyringService, KeyringMasterKeyAccount, "round-trip-value")
	require.NoError(t, err)

	// Get
	val, err := kr.Get(KeyringService, KeyringMasterKeyAccount)
	require.NoError(t, err)
	assert.Equal(t, "round-trip-value", val)

	// Delete
	err = kr.Delete(KeyringService, KeyringMasterKeyAccount)
	require.NoError(t, err)

	// Get after delete
	_, err = kr.Get(KeyringService, KeyringMasterKeyAccount)
	assert.ErrorIs(t, err, ErrKeyNotFound)
}

func TestChainKeyring_Get(t *testing.T) {
	t.Run("returns from first keyring that succeeds", func(t *testing.T) {
		kr1 := newMockKeyringForTest()
		kr2 := newMockKeyringForTest()
		kr3 := newMockKeyringForTest()

		_ = kr2.Set("service", "account", "from-second")
		_ = kr3.Set("service", "account", "from-third")

		chain := newChainKeyring(
			keyringEntry{keyring: kr1, backend: "first"},
			keyringEntry{keyring: kr2, backend: "second"},
			keyringEntry{keyring: kr3, backend: "third"},
		)

		val, err := chain.Get("service", "account")
		require.NoError(t, err)
		assert.Equal(t, "from-second", val)
		assert.Equal(t, "second", chain.Backend())
	})

	t.Run("returns from primary when available", func(t *testing.T) {
		kr1 := newMockKeyringForTest()
		kr2 := newMockKeyringForTest()

		_ = kr1.Set("service", "account", "primary-value")
		_ = kr2.Set("service", "account", "fallback-value")

		chain := newChainKeyring(
			keyringEntry{keyring: kr1, backend: KeyringBackendOS},
			keyringEntry{keyring: kr2, backend: KeyringBackendEnv},
		)

		val, err := chain.Get("service", "account")
		require.NoError(t, err)
		assert.Equal(t, "primary-value", val)
		assert.Equal(t, KeyringBackendOS, chain.Backend())
	})

	t.Run("surfaces the first hard error when every backend fails hard", func(t *testing.T) {
		// Both backends fail with hard (non-not-found) errors: the chain has no
		// clean "key absent" signal, so it surfaces the first hard error.
		kr1 := newMockKeyringForTest()
		kr1.getErr = NewKeyringError("get", errors.New("os keyring error"))
		kr2 := newMockKeyringForTest()
		kr2.getErr = NewKeyringError("get", errors.New("env keyring error"))

		chain := newChainKeyring(
			keyringEntry{keyring: kr1, backend: KeyringBackendOS},
			keyringEntry{keyring: kr2, backend: KeyringBackendEnv},
		)

		_, err := chain.Get("service", "account")
		assert.Error(t, err)
		assert.True(t, errors.Is(err, ErrKeyringAccess))
	})

	t.Run("genuine hard error surfaces even when a lower backend reports not-found", func(t *testing.T) {
		// Regression for PR #686: a genuine hard OS error (e.g. permission
		// denied) must NOT be masked by a downstream clean ErrKeyNotFound.
		// Masking it would trigger destructive fallback key generation and
		// orphan cleanup even though the OS keyring is present and failing.
		kr1 := newMockKeyringForTest()
		kr1.getErr = NewKeyringError("get", errors.New("permission denied"))
		kr2 := newMockKeyringForTest() // returns ErrKeyNotFound (empty)

		chain := newChainKeyring(
			keyringEntry{keyring: kr1, backend: KeyringBackendOS},
			keyringEntry{keyring: kr2, backend: KeyringBackendFile},
		)

		_, err := chain.Get("service", "account")
		assert.ErrorIs(t, err, ErrKeyringAccess)
	})

	t.Run("unavailable backend falls through to a lower backend's not-found", func(t *testing.T) {
		// Regression for issue 683: an UNAVAILABLE OS keyring (missing Secret
		// Service) must fall through so a lower backend's clean ErrKeyNotFound
		// wins, letting first-run key generation proceed on headless/WSL/CI.
		kr1 := newMockKeyringForTest()
		kr1.getErr = fmt.Errorf("%w: %s", ErrKeyringUnavailable,
			"The name org.freedesktop.secrets was not provided by any .service files")
		kr2 := newMockKeyringForTest() // returns ErrKeyNotFound (empty)

		chain := newChainKeyring(
			keyringEntry{keyring: kr1, backend: KeyringBackendOS},
			keyringEntry{keyring: kr2, backend: KeyringBackendFile},
		)

		_, err := chain.Get("service", "account")
		assert.ErrorIs(t, err, ErrKeyNotFound)
	})

	t.Run("tracks backend correctly", func(t *testing.T) {
		kr1 := newMockKeyringForTest()
		kr1.getErr = fmt.Errorf("%w: %s", ErrKeyringUnavailable,
			"The name org.freedesktop.secrets was not provided by any .service files")
		kr2 := newMockKeyringForTest()
		kr3 := newMockKeyringForTest()

		_ = kr3.Set("service", "account", "file-value")

		chain := newChainKeyring(
			keyringEntry{keyring: kr1, backend: KeyringBackendOS},
			keyringEntry{keyring: kr2, backend: KeyringBackendEnv},
			keyringEntry{keyring: kr3, backend: KeyringBackendFile},
		)

		val, err := chain.Get("service", "account")
		require.NoError(t, err)
		assert.Equal(t, "file-value", val)
		assert.Equal(t, KeyringBackendFile, chain.Backend())
	})

	t.Run("empty backend before Get", func(t *testing.T) {
		chain := newChainKeyring()
		assert.Equal(t, "", chain.Backend())
	})
}

func TestChainKeyring_Set(t *testing.T) {
	t.Run("sets in first keyring that accepts", func(t *testing.T) {
		kr1 := newMockKeyringForTest()
		kr2 := newMockKeyringForTest()

		chain := newChainKeyring(
			keyringEntry{keyring: kr1, backend: KeyringBackendOS},
			keyringEntry{keyring: kr2, backend: KeyringBackendEnv},
		)

		err := chain.Set("service", "account", "value")
		require.NoError(t, err)

		val, err := kr1.Get("service", "account")
		require.NoError(t, err)
		assert.Equal(t, "value", val)
	})

	t.Run("skips backend reporting unavailable and records the accepting backend", func(t *testing.T) {
		// Regression for issue 683: when the OS keyring is unavailable, Set must
		// fall through to a writable backend (file) rather than hard-failing,
		// and Backend() must report the backend that actually accepted the write.
		osKr := newMockKeyringForTest()
		osKr.setErr = fmt.Errorf("%w: %s", ErrKeyringUnavailable,
			"The name org.freedesktop.secrets was not provided by any .service files")
		fileKr := newMockKeyringForTest()

		chain := newChainKeyring(
			keyringEntry{keyring: osKr, backend: KeyringBackendOS},
			keyringEntry{keyring: fileKr, backend: KeyringBackendFile},
		)

		err := chain.Set("service", "account", "value")
		require.NoError(t, err)
		assert.Equal(t, KeyringBackendFile, chain.Backend())

		val, err := fileKr.Get("service", "account")
		require.NoError(t, err)
		assert.Equal(t, "value", val)
	})

	t.Run("skips read-only backend and records the accepting backend", func(t *testing.T) {
		// The env backend is read-only (ErrKeyringReadOnly); Set must skip it
		// and persist to the next writable backend (file).
		envKr := newEnvKeyring("SCAFCTL_SECRET_KEY_UNSET_FOR_TEST")
		fileKr := newMockKeyringForTest()

		chain := newChainKeyring(
			keyringEntry{keyring: envKr, backend: KeyringBackendEnv},
			keyringEntry{keyring: fileKr, backend: KeyringBackendFile},
		)

		err := chain.Set(KeyringService, KeyringMasterKeyAccount, "value")
		require.NoError(t, err)
		assert.Equal(t, KeyringBackendFile, chain.Backend())
	})

	t.Run("propagates a genuine hard error without falling through", func(t *testing.T) {
		// Regression for PR #686 (Fix B): a genuine hard write failure on a
		// present, writable backend must NOT be silently downgraded to a
		// less-secure backend. It surfaces immediately.
		osKr := newMockKeyringForTest()
		osKr.setErr = NewKeyringError("set", errors.New("permission denied"))
		fileKr := newMockKeyringForTest()

		chain := newChainKeyring(
			keyringEntry{keyring: osKr, backend: KeyringBackendOS},
			keyringEntry{keyring: fileKr, backend: KeyringBackendFile},
		)

		err := chain.Set("service", "account", "value")
		assert.ErrorIs(t, err, ErrKeyringAccess)
		// file backend must NOT have been written to.
		_, getErr := fileKr.Get("service", "account")
		assert.ErrorIs(t, getErr, ErrKeyNotFound)
	})
}

func TestIsOSKeyringUnavailable(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{
			name: "nil error is available",
			err:  nil,
			want: false,
		},
		{
			name: "unrelated error is available",
			err:  errors.New("some other failure"),
			want: false,
		},
		{
			name: "ErrKeyNotFound is available",
			err:  ErrKeyNotFound,
			want: false,
		},
		{
			name: "unsupported platform is unavailable",
			err:  keyring.ErrUnsupportedPlatform,
			want: true,
		},
		{
			name: "dbus service-not-provided message is unavailable",
			err:  errors.New("The name org.freedesktop.secrets was not provided by any .service files"),
			want: true,
		},
		{
			name: "wrapped dbus message is unavailable",
			err:  fmt.Errorf("get: %w", errors.New("org.freedesktop.secrets was not provided by any .service files")),
			want: true,
		},
		{
			name: "dbus session bus dial failure is unavailable",
			err:  errors.New("dial unix /run/user/1000/bus: connect: no such file or directory"),
			want: true,
		},
		{
			name: "dbus connection refused is unavailable",
			err:  errors.New("dial unix /run/user/1000/bus: connect: connection refused"),
			want: true,
		},
		{
			name: "permission denied is NOT unavailable (genuine hard failure)",
			err:  errors.New("org.freedesktop.DBus.Error.AccessDenied: not authorized to access org.freedesktop.secrets"),
			want: false,
		},
		{
			// A dial-unix error whose suffix is permission denied is a genuine
			// access failure, not an unreachable session bus. It must remain a
			// hard error so it is not silently downgraded to the file backend.
			name: "dbus dial permission denied is NOT unavailable (genuine hard failure)",
			err:  errors.New("dial unix /run/user/1000/bus: connect: permission denied"),
			want: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, isOSKeyringUnavailable(tt.err))
		})
	}
}

func TestChainKeyring_Delete(t *testing.T) {
	t.Run("deletes from all keyrings", func(t *testing.T) {
		kr1 := newMockKeyringForTest()
		kr2 := newMockKeyringForTest()

		_ = kr1.Set("service", "account", "val1")
		_ = kr2.Set("service", "account", "val2")

		chain := newChainKeyring(
			keyringEntry{keyring: kr1, backend: KeyringBackendOS},
			keyringEntry{keyring: kr2, backend: KeyringBackendEnv},
		)

		err := chain.Delete("service", "account")
		require.NoError(t, err)

		_, err = kr1.Get("service", "account")
		assert.ErrorIs(t, err, ErrKeyNotFound)

		_, err = kr2.Get("service", "account")
		assert.ErrorIs(t, err, ErrKeyNotFound)
	})
}

func TestNewDefaultKeyring(t *testing.T) {
	t.Run("returns a chainKeyring", func(t *testing.T) {
		kr := NewDefaultKeyring()
		_, ok := kr.(*chainKeyring)
		assert.True(t, ok, "NewDefaultKeyring should return a *chainKeyring")
	})

	t.Run("NewDefaultKeyringFor scopes env and file backends to custom binary service", func(t *testing.T) {
		dataHome := t.TempDir()
		t.Setenv("XDG_DATA_HOME", dataHome)
		t.Setenv("MYCLI_SECRET_KEY", "")

		kr := NewDefaultKeyringFor("mycli")
		_, ok := kr.(*chainKeyring)
		require.True(t, ok)

		// Exercise custom-service file keyring directly to avoid touching OS keychain.
		fileKr := newFileKeyringForService(filepath.Join(dataHome, "mycli"), "mycli")
		key := make([]byte, masterKeySize)
		for i := range key {
			key[i] = byte(i + 1)
		}

		require.NoError(t, SetMasterKeyInKeyringFor(fileKr, "mycli", key))
		_, err := fileKr.Get(KeyringService, KeyringMasterKeyAccount)
		assert.ErrorIs(t, err, ErrKeyNotFound)
		assert.Error(t, fileKr.Set(KeyringService, KeyringMasterKeyAccount, "x"))
		require.NoError(t, fileKr.Delete(KeyringService, KeyringMasterKeyAccount))

		got, err := GetMasterKeyFromKeyringFor(fileKr, "mycli")
		require.NoError(t, err)
		assert.Equal(t, key, got)

		require.NoError(t, DeleteMasterKeyFromKeyringFor(fileKr, "mycli"))
		_, err = GetMasterKeyFromKeyringFor(fileKr, "mycli")
		assert.ErrorIs(t, err, ErrKeyNotFound)

		// Empty service falls back to KeyringServiceFor("") matching NewDefaultKeyring().
		defaultSvc := KeyringServiceFor("")
		mockKr := newMockKeyringForTest()
		require.NoError(t, SetMasterKeyInKeyring(mockKr, key))
		_, rawErr := mockKr.Get(defaultSvc, KeyringMasterKeyAccount)
		require.NoError(t, rawErr)
		gotDefault, err := GetMasterKeyFromKeyring(mockKr)
		require.NoError(t, err)
		assert.Equal(t, key, gotDefault)
		require.NoError(t, DeleteMasterKeyFromKeyring(mockKr))
		_, rawErr = mockKr.Get(defaultSvc, KeyringMasterKeyAccount)
		assert.ErrorIs(t, rawErr, ErrKeyNotFound)
	})
}

func TestKeyringError_Error_And_Unwrap(t *testing.T) {
	cause := errors.New("underlying error")
	ke := NewKeyringError("list", cause)
	assert.Contains(t, ke.Error(), "keyring")
	assert.Contains(t, ke.Error(), "list")
	assert.Equal(t, cause, ke.Unwrap())
}

func TestCorruptedSecretError_Error_And_Unwrap(t *testing.T) {
	cause := errors.New("parse error")
	cs := NewCorruptedSecretError("mysecret", "json", cause)
	assert.Contains(t, cs.Error(), "mysecret")
	assert.Equal(t, cause, cs.Unwrap())
}
