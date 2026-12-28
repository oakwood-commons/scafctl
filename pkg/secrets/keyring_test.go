// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package secrets

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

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

	t.Run("genuine hard error fails closed even when a lower backend holds a key", func(t *testing.T) {
		kr1 := newMockKeyringForTest()
		kr1.getErr = NewKeyringError("get", errors.New("symlinked keychain path"))
		kr2 := newMockKeyringForTest()
		require.NoError(t, kr2.Set("service", "account", "fallback-value"))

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

	t.Run("returns joined skip errors when every backend is unavailable or read-only", func(t *testing.T) {
		osKr := newMockKeyringForTest()
		osKr.setErr = ErrKeyringUnavailable
		envKr := newEnvKeyring("SCAFCTL_SECRET_KEY_UNSET_FOR_TEST")

		chain := newChainKeyring(
			keyringEntry{keyring: osKr, backend: KeyringBackendOS},
			keyringEntry{keyring: envKr, backend: KeyringBackendEnv},
		)

		err := chain.Set(KeyringService, KeyringMasterKeyAccount, "value")
		require.Error(t, err)
		assert.ErrorIs(t, err, ErrKeyringUnavailable)
		assert.ErrorIs(t, err, ErrKeyringReadOnly)
	})

	t.Run("returns ErrKeyringAccess when chain has no keyrings", func(t *testing.T) {
		chain := newChainKeyring()
		err := chain.Set(KeyringService, KeyringMasterKeyAccount, "value")
		require.Error(t, err)
		assert.ErrorIs(t, err, ErrKeyringAccess)
		assert.Contains(t, err.Error(), "no keyrings configured")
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
			name: "macOS missing default keychain message is unavailable",
			err:  errors.New("security: SecKeychainCopyDomainDefault user: A default keychain could not be found."),
			want: true,
		},
		{
			name: "macOS locked or ACL-denied keychain message is NOT unavailable (fails closed)",
			err:  errors.New("security: SecKeychainItemCopyContent: User interaction is not allowed."),
			want: false,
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

type fakeFileInfo struct {
	mode fs.FileMode
}

func (f fakeFileInfo) Name() string       { return "keychain" }
func (f fakeFileInfo) Size() int64        { return 0 }
func (f fakeFileInfo) Mode() fs.FileMode  { return f.mode }
func (f fakeFileInfo) ModTime() time.Time { return time.Time{} }
func (f fakeFileInfo) IsDir() bool        { return f.mode.IsDir() }
func (f fakeFileInfo) Sys() any           { return nil }

func TestCheckDarwinKeychainAvailable(t *testing.T) {
	t.Parallel()

	const testHome = "/Users/tester"
	loginDBPath := filepath.Join(testHome, "Library", "Keychains", "login.keychain-db")
	loginLegacyPath := filepath.Join(testHome, "Library", "Keychains", "login.keychain")
	customPath := "/tmp/custom-ci/ci.keychain-db"

	tests := []struct {
		name               string
		op                 string
		homeDir            func() (string, error)
		stat               func(string) (fs.FileInfo, error)
		defaultKeychain    func(context.Context) ([]byte, error)
		wantErrIs          error
		wantDefaultCalled  bool
		wantErrMsgContains string
	}{
		{
			name:    "login.keychain-db regular file succeeds for get via fast path with zero subprocesses",
			op:      "get",
			homeDir: func() (string, error) { return testHome, nil },
			stat: func(p string) (fs.FileInfo, error) {
				if p == loginDBPath {
					return fakeFileInfo{mode: 0o600}, nil
				}
				return nil, fs.ErrNotExist
			},
			defaultKeychain: func(context.Context) ([]byte, error) {
				return nil, errors.New("should not invoke security subprocess")
			},
			wantDefaultCalled: false,
		},
		{
			name:    "login.keychain-db regular file succeeds for delete via fast path with zero subprocesses",
			op:      "delete",
			homeDir: func() (string, error) { return testHome, nil },
			stat: func(p string) (fs.FileInfo, error) {
				if p == loginDBPath {
					return fakeFileInfo{mode: 0o600}, nil
				}
				return nil, fs.ErrNotExist
			},
			defaultKeychain: func(context.Context) ([]byte, error) {
				return nil, errors.New("should not invoke security subprocess")
			},
			wantDefaultCalled: false,
		},
		{
			name:    "legacy login.keychain regular file succeeds for get via fast path with zero subprocesses",
			op:      "get",
			homeDir: func() (string, error) { return testHome, nil },
			stat: func(p string) (fs.FileInfo, error) {
				if p == loginLegacyPath {
					return fakeFileInfo{mode: 0o600}, nil
				}
				return nil, fs.ErrNotExist
			},
			defaultKeychain: func(context.Context) ([]byte, error) {
				return nil, errors.New("should not invoke security subprocess")
			},
			wantDefaultCalled: false,
		},
		{
			name:    "set validates default keychain even when login.keychain-db exists as regular file",
			op:      "set",
			homeDir: func() (string, error) { return testHome, nil },
			stat: func(p string) (fs.FileInfo, error) {
				if p == loginDBPath {
					return fakeFileInfo{mode: 0o600}, nil
				}
				return nil, fs.ErrNotExist
			},
			defaultKeychain: func(context.Context) ([]byte, error) {
				return []byte("    \"" + loginDBPath + "\"\n"), nil
			},
			wantDefaultCalled: true,
		},
		{
			name:    "set fails unavailable when login.keychain-db exists but configured custom default keychain is missing",
			op:      "set",
			homeDir: func() (string, error) { return testHome, nil },
			stat: func(p string) (fs.FileInfo, error) {
				if p == loginDBPath {
					return fakeFileInfo{mode: 0o600}, nil
				}
				return nil, fs.ErrNotExist
			},
			defaultKeychain: func(context.Context) ([]byte, error) {
				return []byte("    \"" + customPath + "\"\n"), nil
			},
			wantErrIs:         ErrKeyringUnavailable,
			wantDefaultCalled: true,
		},
		{
			name:    "set fails closed when login.keychain-db exists and configured custom default keychain is a symlink",
			op:      "set",
			homeDir: func() (string, error) { return testHome, nil },
			stat: func(p string) (fs.FileInfo, error) {
				switch p {
				case loginDBPath:
					return fakeFileInfo{mode: 0o600}, nil
				case customPath:
					return fakeFileInfo{mode: fs.ModeSymlink | 0o777}, nil
				default:
					return nil, fs.ErrNotExist
				}
			},
			defaultKeychain: func(context.Context) ([]byte, error) {
				return []byte("    \"" + customPath + "\"\n"), nil
			},
			wantErrIs:          ErrKeyringAccess,
			wantDefaultCalled:  true,
			wantErrMsgContains: "not a regular file",
		},
		{
			name:    "login.keychain-db permission error fails closed without invoking security",
			homeDir: func() (string, error) { return testHome, nil },
			stat: func(p string) (fs.FileInfo, error) {
				if p == loginDBPath {
					return nil, fs.ErrPermission
				}
				return nil, fs.ErrNotExist
			},
			defaultKeychain: func(context.Context) ([]byte, error) {
				return nil, errors.New("should not invoke security subprocess")
			},
			wantErrIs:          ErrKeyringAccess,
			wantDefaultCalled:  false,
			wantErrMsgContains: "login.keychain-db",
		},
		{
			name:    "login.keychain-db directory fails closed",
			homeDir: func() (string, error) { return testHome, nil },
			stat: func(p string) (fs.FileInfo, error) {
				if p == loginDBPath {
					return fakeFileInfo{mode: fs.ModeDir | 0o700}, nil
				}
				return nil, fs.ErrNotExist
			},
			wantErrIs:          ErrKeyringAccess,
			wantDefaultCalled:  false,
			wantErrMsgContains: "not a regular file",
		},
		{
			name:    "login.keychain-db symlink fails closed",
			homeDir: func() (string, error) { return testHome, nil },
			stat: func(p string) (fs.FileInfo, error) {
				if p == loginDBPath {
					return fakeFileInfo{mode: fs.ModeSymlink | 0o777}, nil
				}
				return nil, fs.ErrNotExist
			},
			wantErrIs:          ErrKeyringAccess,
			wantDefaultCalled:  false,
			wantErrMsgContains: "not a regular file",
		},
		{
			name:    "login.keychain-db named pipe fails closed",
			homeDir: func() (string, error) { return testHome, nil },
			stat: func(p string) (fs.FileInfo, error) {
				if p == loginDBPath {
					return fakeFileInfo{mode: fs.ModeNamedPipe | 0o600}, nil
				}
				return nil, fs.ErrNotExist
			},
			wantErrIs:          ErrKeyringAccess,
			wantDefaultCalled:  false,
			wantErrMsgContains: "not a regular file",
		},
		{
			name:    "legacy login.keychain symlink fails closed",
			homeDir: func() (string, error) { return testHome, nil },
			stat: func(p string) (fs.FileInfo, error) {
				if p == loginLegacyPath {
					return fakeFileInfo{mode: fs.ModeSymlink | 0o777}, nil
				}
				return nil, fs.ErrNotExist
			},
			wantErrIs:          ErrKeyringAccess,
			wantDefaultCalled:  false,
			wantErrMsgContains: "not a regular file",
		},
		{
			name:    "legacy login.keychain permission error fails closed",
			homeDir: func() (string, error) { return testHome, nil },
			stat: func(p string) (fs.FileInfo, error) {
				if p == loginLegacyPath {
					return nil, fs.ErrPermission
				}
				return nil, fs.ErrNotExist
			},
			wantErrIs:         ErrKeyringAccess,
			wantDefaultCalled: false,
		},
		{
			name:    "homeDir error returns ErrKeyringUnavailable",
			homeDir: func() (string, error) { return "", errors.New("$HOME is not defined") },
			stat: func(string) (fs.FileInfo, error) {
				return nil, fs.ErrNotExist
			},
			wantErrIs:         ErrKeyringUnavailable,
			wantDefaultCalled: false,
		},
		{
			name:    "empty homeDir returns ErrKeyringUnavailable",
			homeDir: func() (string, error) { return "   ", nil },
			stat: func(string) (fs.FileInfo, error) {
				return nil, fs.ErrNotExist
			},
			wantErrIs:         ErrKeyringUnavailable,
			wantDefaultCalled: false,
		},
		{
			name:    "missing security binary returns ErrKeyringUnavailable",
			homeDir: func() (string, error) { return testHome, nil },
			stat:    func(string) (fs.FileInfo, error) { return nil, fs.ErrNotExist },
			defaultKeychain: func(ctx context.Context) ([]byte, error) {
				_, hasDeadline := ctx.Deadline()
				assert.True(t, hasDeadline)
				return nil, exec.ErrNotFound
			},
			wantErrIs:         ErrKeyringUnavailable,
			wantDefaultCalled: true,
		},
		{
			name:    "missing default keychain message returns ErrKeyringUnavailable",
			homeDir: func() (string, error) { return testHome, nil },
			stat:    func(string) (fs.FileInfo, error) { return nil, fs.ErrNotExist },
			defaultKeychain: func(context.Context) ([]byte, error) {
				return []byte("security: SecKeychainCopyDomainDefault user: A default keychain could not be found.\n"), errors.New("exit status 1")
			},
			wantErrIs:         ErrKeyringUnavailable,
			wantDefaultCalled: true,
		},
		{
			name:    "empty default-keychain output returns ErrKeyringUnavailable",
			homeDir: func() (string, error) { return testHome, nil },
			stat:    func(string) (fs.FileInfo, error) { return nil, fs.ErrNotExist },
			defaultKeychain: func(context.Context) ([]byte, error) {
				return []byte("\n  \n"), nil
			},
			wantErrIs:         ErrKeyringUnavailable,
			wantDefaultCalled: true,
		},
		{
			name:    "default-keychain none output returns ErrKeyringUnavailable",
			homeDir: func() (string, error) { return testHome, nil },
			stat:    func(string) (fs.FileInfo, error) { return nil, fs.ErrNotExist },
			defaultKeychain: func(context.Context) ([]byte, error) {
				return []byte("    \"none\"\n"), nil
			},
			wantErrIs:         ErrKeyringUnavailable,
			wantDefaultCalled: true,
		},
		{
			name:    "default-keychain timeout fails closed with ErrKeyringAccess",
			homeDir: func() (string, error) { return testHome, nil },
			stat:    func(string) (fs.FileInfo, error) { return nil, fs.ErrNotExist },
			defaultKeychain: func(context.Context) ([]byte, error) {
				return nil, context.DeadlineExceeded
			},
			wantErrIs:         ErrKeyringAccess,
			wantDefaultCalled: true,
		},
		{
			name:    "default-keychain permission error fails closed with ErrKeyringAccess",
			homeDir: func() (string, error) { return testHome, nil },
			stat:    func(string) (fs.FileInfo, error) { return nil, fs.ErrNotExist },
			defaultKeychain: func(context.Context) ([]byte, error) {
				return nil, fs.ErrPermission
			},
			wantErrIs:         ErrKeyringAccess,
			wantDefaultCalled: true,
		},
		{
			name:    "unexpected default-keychain failure fails closed with ErrKeyringAccess and includes output",
			homeDir: func() (string, error) { return testHome, nil },
			stat:    func(string) (fs.FileInfo, error) { return nil, fs.ErrNotExist },
			defaultKeychain: func(context.Context) ([]byte, error) {
				return []byte("security: internal error"), errors.New("exit status 2")
			},
			wantErrIs:          ErrKeyringAccess,
			wantDefaultCalled:  true,
			wantErrMsgContains: "security: internal error",
		},
		{
			name:    "custom default keychain regular file succeeds",
			homeDir: func() (string, error) { return testHome, nil },
			stat: func(p string) (fs.FileInfo, error) {
				if p == customPath {
					return fakeFileInfo{mode: 0o600}, nil
				}
				return nil, fs.ErrNotExist
			},
			defaultKeychain: func(context.Context) ([]byte, error) {
				return []byte("    \"" + customPath + "\"\n"), nil
			},
			wantDefaultCalled: true,
		},
		{
			name:    "custom default keychain missing on disk returns ErrKeyringUnavailable",
			homeDir: func() (string, error) { return testHome, nil },
			stat:    func(string) (fs.FileInfo, error) { return nil, fs.ErrNotExist },
			defaultKeychain: func(context.Context) ([]byte, error) {
				return []byte("    \"" + customPath + "\"\n"), nil
			},
			wantErrIs:         ErrKeyringUnavailable,
			wantDefaultCalled: true,
		},
		{
			name:    "custom default keychain permission error fails closed with ErrKeyringAccess",
			homeDir: func() (string, error) { return testHome, nil },
			stat: func(p string) (fs.FileInfo, error) {
				if p == customPath {
					return nil, fs.ErrPermission
				}
				return nil, fs.ErrNotExist
			},
			defaultKeychain: func(context.Context) ([]byte, error) {
				return []byte("    \"" + customPath + "\"\n"), nil
			},
			wantErrIs:         ErrKeyringAccess,
			wantDefaultCalled: true,
		},
		{
			name:    "custom default keychain directory fails closed with ErrKeyringAccess",
			homeDir: func() (string, error) { return testHome, nil },
			stat: func(p string) (fs.FileInfo, error) {
				if p == customPath {
					return fakeFileInfo{mode: fs.ModeDir | 0o700}, nil
				}
				return nil, fs.ErrNotExist
			},
			defaultKeychain: func(context.Context) ([]byte, error) {
				return []byte("    \"" + customPath + "\"\n"), nil
			},
			wantErrIs:          ErrKeyringAccess,
			wantDefaultCalled:  true,
			wantErrMsgContains: "not a regular file",
		},
		{
			name:    "custom default keychain symlink fails closed with ErrKeyringAccess",
			homeDir: func() (string, error) { return testHome, nil },
			stat: func(p string) (fs.FileInfo, error) {
				if p == customPath {
					return fakeFileInfo{mode: fs.ModeSymlink | 0o777}, nil
				}
				return nil, fs.ErrNotExist
			},
			defaultKeychain: func(context.Context) ([]byte, error) {
				return []byte("    \"" + customPath + "\"\n"), nil
			},
			wantErrIs:          ErrKeyringAccess,
			wantDefaultCalled:  true,
			wantErrMsgContains: "not a regular file",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			defaultCalled := false
			ops := darwinKeychainOps{
				homeDir: tt.homeDir,
				stat:    tt.stat,
				defaultKeychain: func(ctx context.Context) ([]byte, error) {
					defaultCalled = true
					if tt.defaultKeychain != nil {
						return tt.defaultKeychain(ctx)
					}
					return nil, nil
				},
			}

			op := tt.op
			if op == "" {
				op = "set"
			}
			err := checkDarwinKeychainAvailable(op, ops)
			assert.Equal(t, tt.wantDefaultCalled, defaultCalled)
			if tt.wantErrIs != nil {
				require.Error(t, err)
				assert.ErrorIs(t, err, tt.wantErrIs)
				if tt.wantErrMsgContains != "" {
					assert.Contains(t, err.Error(), tt.wantErrMsgContains)
				}
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestOSKeyring_WithOps(t *testing.T) {
	t.Run("preflight unavailable skips backend calls and Delete is idempotent", func(t *testing.T) {
		var called bool
		kr := &OSKeyring{
			ops: &osKeyringOps{
				preflight: func(string) error {
					return fmt.Errorf("%w: no default keychain", ErrKeyringUnavailable)
				},
				get: func(string, string) (string, error) {
					called = true
					return "", nil
				},
				set: func(string, string, string) error {
					called = true
					return nil
				},
				delete: func(string, string) error {
					called = true
					return nil
				},
			},
		}

		_, getErr := kr.Get(KeyringService, KeyringMasterKeyAccount)
		assert.ErrorIs(t, getErr, ErrKeyringUnavailable)
		assert.ErrorIs(t, kr.Set(KeyringService, KeyringMasterKeyAccount, "v"), ErrKeyringUnavailable)
		assert.NoError(t, kr.Delete(KeyringService, KeyringMasterKeyAccount))
		assert.False(t, called, "backend ops must not run when preflight reports ErrKeyringUnavailable")
	})

	t.Run("preflight access error fails closed on Get, Set, and Delete", func(t *testing.T) {
		kr := &OSKeyring{
			ops: &osKeyringOps{
				preflight: func(op string) error {
					return NewKeyringError(op, fs.ErrPermission)
				},
			},
		}

		_, getErr := kr.Get(KeyringService, KeyringMasterKeyAccount)
		assert.ErrorIs(t, getErr, ErrKeyringAccess)
		assert.ErrorIs(t, kr.Set(KeyringService, KeyringMasterKeyAccount, "v"), ErrKeyringAccess)
		assert.ErrorIs(t, kr.Delete(KeyringService, KeyringMasterKeyAccount), ErrKeyringAccess)
	})

	t.Run("Delete treats ErrKeyringUnavailable and unavailable markers as idempotent while failing closed on permission errors", func(t *testing.T) {
		krUnavail := &OSKeyring{
			ops: &osKeyringOps{
				preflight: func(string) error { return nil },
				delete: func(string, string) error {
					return errors.New("security: SecKeychainCopyDomainDefault user: A default keychain could not be found.")
				},
			},
		}
		assert.NoError(t, krUnavail.Delete(KeyringService, KeyringMasterKeyAccount))

		krPerm := &OSKeyring{
			ops: &osKeyringOps{
				preflight: func(string) error { return nil },
				delete: func(string, string) error {
					return fs.ErrPermission
				},
			},
		}
		assert.ErrorIs(t, krPerm.Delete(KeyringService, KeyringMasterKeyAccount), ErrKeyringAccess)
	})

	t.Run("chainKeyring preserves os -> env -> file precedence and falls through on unavailable OS", func(t *testing.T) {
		envVar := "TEST_CHAIN_PRECEDENCE_KEY"
		t.Setenv(envVar, "env-key")

		osAvailable := &OSKeyring{
			ops: &osKeyringOps{
				preflight: func(string) error { return nil },
				get:       func(string, string) (string, error) { return "os-key", nil },
				set:       func(string, string, string) error { return nil },
				delete:    func(string, string) error { return nil },
			},
		}
		chainAvail := newChainKeyring(
			keyringEntry{keyring: osAvailable, backend: KeyringBackendOS},
			keyringEntry{keyring: newEnvKeyring(envVar), backend: KeyringBackendEnv},
			keyringEntry{keyring: newFileKeyring(t.TempDir()), backend: KeyringBackendFile},
		)
		got, err := chainAvail.Get(KeyringService, KeyringMasterKeyAccount)
		require.NoError(t, err)
		assert.Equal(t, "os-key", got)
		assert.Equal(t, KeyringBackendOS, chainAvail.Backend())

		osUnavailable := &OSKeyring{
			ops: &osKeyringOps{
				preflight: func(string) error { return ErrKeyringUnavailable },
			},
		}
		fileDir := t.TempDir()
		chainFallback := newChainKeyring(
			keyringEntry{keyring: osUnavailable, backend: KeyringBackendOS},
			keyringEntry{keyring: newEnvKeyring("TEST_UNSET_ENV_KEY_FOR_CHAIN"), backend: KeyringBackendEnv},
			keyringEntry{keyring: newFileKeyring(fileDir), backend: KeyringBackendFile},
		)
		require.NoError(t, chainFallback.Set(KeyringService, KeyringMasterKeyAccount, "file-key"))
		assert.Equal(t, KeyringBackendFile, chainFallback.Backend())
		gotFile, err := chainFallback.Get(KeyringService, KeyringMasterKeyAccount)
		require.NoError(t, err)
		assert.Equal(t, "file-key", gotFile)
	})

	t.Run("post-preflight Get, Set, and Delete map backend errors accurately", func(t *testing.T) {
		krNotFound := &OSKeyring{
			ops: &osKeyringOps{
				preflight: func(string) error { return nil },
				get:       func(string, string) (string, error) { return "", keyring.ErrNotFound },
				delete:    func(string, string) error { return keyring.ErrNotFound },
			},
		}
		_, getErr := krNotFound.Get(KeyringService, KeyringMasterKeyAccount)
		assert.ErrorIs(t, getErr, ErrKeyNotFound)
		assert.NoError(t, krNotFound.Delete(KeyringService, KeyringMasterKeyAccount))

		krUnavailMarker := &OSKeyring{
			ops: &osKeyringOps{
				preflight: func(string) error { return nil },
				get: func(string, string) (string, error) {
					return "", errors.New("security: SecKeychainCopyDomainDefault user: A default keychain could not be found.")
				},
				set: func(string, string, string) error {
					return errors.New("The name org.freedesktop.secrets was not provided by any .service files")
				},
				delete: func(string, string) error {
					return ErrKeyringUnavailable
				},
			},
		}
		_, getUnavailErr := krUnavailMarker.Get(KeyringService, KeyringMasterKeyAccount)
		assert.ErrorIs(t, getUnavailErr, ErrKeyringUnavailable)
		assert.ErrorIs(t, krUnavailMarker.Set(KeyringService, KeyringMasterKeyAccount, "v"), ErrKeyringUnavailable)
		assert.NoError(t, krUnavailMarker.Delete(KeyringService, KeyringMasterKeyAccount))

		krLocked := &OSKeyring{
			ops: &osKeyringOps{
				preflight: func(string) error { return nil },
				get: func(string, string) (string, error) {
					return "", errors.New("security: SecKeychainItemCopyContent: User interaction is not allowed.")
				},
				set: func(string, string, string) error {
					return errors.New("security: SecKeychainItemAdd: User interaction is not allowed.")
				},
				delete: func(string, string) error {
					return errors.New("security: SecKeychainItemDelete: User interaction is not allowed.")
				},
			},
		}
		_, getLockedErr := krLocked.Get(KeyringService, KeyringMasterKeyAccount)
		assert.ErrorIs(t, getLockedErr, ErrKeyringAccess)
		assert.ErrorIs(t, krLocked.Set(KeyringService, KeyringMasterKeyAccount, "v"), ErrKeyringAccess)
		assert.ErrorIs(t, krLocked.Delete(KeyringService, KeyringMasterKeyAccount), ErrKeyringAccess)
	})

	t.Run("nil and zero-value OSKeyring resolve default ops without panicking", func(t *testing.T) {
		keyring.MockInit()
		t.Cleanup(keyring.MockRestore)

		home := t.TempDir()
		t.Setenv("HOME", home)
		kcDir := filepath.Join(home, "Library", "Keychains")
		require.NoError(t, os.MkdirAll(kcDir, 0o700))
		loginDB := filepath.Join(kcDir, "login.keychain-db")
		require.NoError(t, os.WriteFile(loginDB, []byte{}, 0o600))

		var nilKR *OSKeyring
		require.NoError(t, keyring.Set(KeyringService, KeyringMasterKeyAccount, "nil-val"))
		gotNil, err := nilKR.Get(KeyringService, KeyringMasterKeyAccount)
		require.NoError(t, err)
		assert.Equal(t, "nil-val", gotNil)
		assert.NoError(t, nilKR.Delete(KeyringService, KeyringMasterKeyAccount))
		_, err = nilKR.Get(KeyringService, KeyringMasterKeyAccount)
		assert.ErrorIs(t, err, ErrKeyNotFound)

		var zero OSKeyring
		require.NoError(t, keyring.Set(KeyringService, KeyringMasterKeyAccount, "zero-val"))
		got, err := zero.Get(KeyringService, KeyringMasterKeyAccount)
		require.NoError(t, err)
		assert.Equal(t, "zero-val", got)
		require.NoError(t, zero.Delete(KeyringService, KeyringMasterKeyAccount))
		_, err = zero.Get(KeyringService, KeyringMasterKeyAccount)
		assert.ErrorIs(t, err, ErrKeyNotFound)

		t.Setenv("HOME", "")
		if runtime.GOOS == "darwin" {
			assert.ErrorIs(t, nilKR.Set(KeyringService, KeyringMasterKeyAccount, "nil-val"), ErrKeyringUnavailable)
			assert.ErrorIs(t, zero.Set(KeyringService, KeyringMasterKeyAccount, "zero-val"), ErrKeyringUnavailable)
		} else {
			require.NoError(t, nilKR.Set(KeyringService, KeyringMasterKeyAccount, "nil-val"))
			require.NoError(t, zero.Set(KeyringService, KeyringMasterKeyAccount, "zero-val"))
		}

		// Instance-injected Darwin preflight ops exercise Set/Get/Delete with default mock keyring ops.
		injected := &OSKeyring{
			ops: &osKeyringOps{
				preflight: func(op string) error {
					return checkDarwinKeychainAvailable(op, darwinKeychainOps{
						homeDir: func() (string, error) { return home, nil },
						stat:    os.Lstat,
						defaultKeychain: func(context.Context) ([]byte, error) {
							return []byte("    \"" + loginDB + "\"\n"), nil
						},
					})
				},
			},
		}
		require.NoError(t, injected.Set(KeyringService, KeyringMasterKeyAccount, "injected-val"))
		gotInjected, err := injected.Get(KeyringService, KeyringMasterKeyAccount)
		require.NoError(t, err)
		assert.Equal(t, "injected-val", gotInjected)
		require.NoError(t, injected.Delete(KeyringService, KeyringMasterKeyAccount))
	})

	if runtime.GOOS == "darwin" {
		t.Run("darwin real preflight detects missing, symlinked, and present login keychain without GUI prompt", func(t *testing.T) {
			keyring.MockInit()
			t.Cleanup(keyring.MockRestore)

			emptyHome := t.TempDir()
			t.Setenv("HOME", emptyHome)
			err := defaultOSKeyringPreflight("set")
			assert.ErrorIs(t, err, ErrKeyringUnavailable)

			// Symlinked keychain paths (both pointing to a file and dangling) must fail closed with ErrKeyringAccess.
			kcDir := filepath.Join(emptyHome, "Library", "Keychains")
			require.NoError(t, os.MkdirAll(kcDir, 0o700))
			realTarget := filepath.Join(t.TempDir(), "real.keychain-db")
			require.NoError(t, os.WriteFile(realTarget, []byte{}, 0o600))
			loginDB := filepath.Join(kcDir, "login.keychain-db")
			require.NoError(t, os.Symlink(realTarget, loginDB))
			assert.ErrorIs(t, defaultOSKeyringPreflight("set"), ErrKeyringAccess)
			require.NoError(t, os.Remove(loginDB))

			require.NoError(t, os.Symlink(filepath.Join(t.TempDir(), "missing.keychain-db"), loginDB))
			assert.ErrorIs(t, defaultOSKeyringPreflight("set"), ErrKeyringAccess)
			require.NoError(t, os.Remove(loginDB))

			require.NoError(t, os.WriteFile(loginDB, []byte{}, 0o600))
			assert.NoError(t, defaultOSKeyringPreflight("get"))
		})
	}
}

func BenchmarkDarwinKeychainPreflight_FastPath(b *testing.B) {
	home := b.TempDir()
	kcDir := filepath.Join(home, "Library", "Keychains")
	if err := os.MkdirAll(kcDir, 0o700); err != nil {
		b.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(kcDir, "login.keychain-db"), []byte{}, 0o600); err != nil {
		b.Fatal(err)
	}

	ops := darwinKeychainOps{
		homeDir: func() (string, error) { return home, nil },
		stat:    os.Lstat,
		defaultKeychain: func(context.Context) ([]byte, error) {
			return nil, errors.New("unexpected fallback")
		},
	}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if err := checkDarwinKeychainAvailable("get", ops); err != nil {
			b.Fatal(err)
		}
	}
}
