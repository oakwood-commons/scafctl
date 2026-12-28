// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package catalog

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/paths"
	"github.com/oakwood-commons/scafctl/pkg/secrets"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	zkeyring "github.com/zalando/go-keyring"
)

func TestNativeCredentialStore_SetAndGet(t *testing.T) {
	store := NewNativeCredentialStoreWithPath(filepath.Join(t.TempDir(), "registries.json"))

	err := store.SetCredential("ghcr.io", "user", "pass", "")
	require.NoError(t, err)

	cred, err := store.GetCredential("ghcr.io")
	require.NoError(t, err)
	require.NotNil(t, cred)
	assert.Equal(t, "user", cred.Username)
	assert.Equal(t, "pass", cred.Password)
	assert.Empty(t, cred.ContainerAuthFile)
}

func TestNativeCredentialStore_SetWithContainerAuth(t *testing.T) {
	store := NewNativeCredentialStoreWithPath(filepath.Join(t.TempDir(), "registries.json"))

	err := store.SetCredential("ghcr.io", "user", "pass", "/home/user/.docker/config.json")
	require.NoError(t, err)

	cred, err := store.GetCredential("ghcr.io")
	require.NoError(t, err)
	require.NotNil(t, cred)
	assert.Equal(t, "/home/user/.docker/config.json", cred.ContainerAuthFile)
}

func TestNativeCredentialStore_GetNotFound(t *testing.T) {
	store := NewNativeCredentialStoreWithPath(filepath.Join(t.TempDir(), "registries.json"))

	cred, err := store.GetCredential("ghcr.io")
	require.NoError(t, err)
	assert.Nil(t, cred)
}

func TestNativeCredentialStore_Delete(t *testing.T) {
	store := NewNativeCredentialStoreWithPath(filepath.Join(t.TempDir(), "registries.json"))

	err := store.SetCredential("ghcr.io", "user", "pass", "")
	require.NoError(t, err)

	err = store.DeleteCredential("ghcr.io")
	require.NoError(t, err)

	cred, err := store.GetCredential("ghcr.io")
	require.NoError(t, err)
	assert.Nil(t, cred)
}

func TestNativeCredentialStore_DeleteNonExistent(t *testing.T) {
	store := NewNativeCredentialStoreWithPath(filepath.Join(t.TempDir(), "registries.json"))

	err := store.DeleteCredential("nonexistent.io")
	require.NoError(t, err)
}

func TestNativeCredentialStore_ListCredentials(t *testing.T) {
	store := NewNativeCredentialStoreWithPath(filepath.Join(t.TempDir(), "registries.json"))

	err := store.SetCredential("ghcr.io", "user1", "pass1", "")
	require.NoError(t, err)

	err = store.SetCredential("quay.io", "user2", "pass2", "")
	require.NoError(t, err)

	creds, err := store.ListCredentials()
	require.NoError(t, err)
	assert.Len(t, creds, 2)
	assert.Equal(t, "user1", creds["ghcr.io"])
	assert.Equal(t, "user2", creds["quay.io"])
}

func TestNativeCredentialStore_ListCredentials_Empty(t *testing.T) {
	store := NewNativeCredentialStoreWithPath(filepath.Join(t.TempDir(), "registries.json"))

	creds, err := store.ListCredentials()
	require.NoError(t, err)
	assert.Empty(t, creds)
}

func TestNativeCredentialStore_DeleteAll(t *testing.T) {
	store := NewNativeCredentialStoreWithPath(filepath.Join(t.TempDir(), "registries.json"))

	err := store.SetCredential("ghcr.io", "user1", "pass1", "")
	require.NoError(t, err)

	err = store.SetCredential("quay.io", "user2", "pass2", "")
	require.NoError(t, err)

	err = store.DeleteAll()
	require.NoError(t, err)

	creds, err := store.ListCredentials()
	require.NoError(t, err)
	assert.Empty(t, creds)
}

func TestNativeCredentialStore_Overwrite(t *testing.T) {
	store := NewNativeCredentialStoreWithPath(filepath.Join(t.TempDir(), "registries.json"))

	err := store.SetCredential("ghcr.io", "user1", "pass1", "")
	require.NoError(t, err)

	err = store.SetCredential("ghcr.io", "user2", "pass2", "/home/user/.docker/config.json")
	require.NoError(t, err)

	cred, err := store.GetCredential("ghcr.io")
	require.NoError(t, err)
	require.NotNil(t, cred)
	assert.Equal(t, "user2", cred.Username)
	assert.Equal(t, "pass2", cred.Password)
	assert.Equal(t, "/home/user/.docker/config.json", cred.ContainerAuthFile)
}

func TestNativeCredentialStore_FilePermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows does not enforce Unix permission bits")
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "registries.json")
	store := NewNativeCredentialStoreWithPath(path)

	err := store.SetCredential("ghcr.io", "user", "pass", "")
	require.NoError(t, err)

	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(nativeCredentialFilePermissions), info.Mode().Perm())
}

func TestNativeCredentialStore_ConcurrentAccess(t *testing.T) {
	store := NewNativeCredentialStoreWithPath(filepath.Join(t.TempDir(), "registries.json"))

	errChan := make(chan error, 20)
	for i := 0; i < 10; i++ {
		go func(idx int) {
			host := "registry" + string(rune('0'+idx)) + ".io"
			if err := store.SetCredential(host, "user", "pass", ""); err != nil {
				errChan <- fmt.Errorf("SetCredential goroutine %d: %w", idx, err)
				return
			}
			if _, err := store.GetCredential(host); err != nil {
				errChan <- fmt.Errorf("GetCredential goroutine %d: %w", idx, err)
				return
			}
			errChan <- nil
		}(i)
	}

	for i := 0; i < 10; i++ {
		require.NoError(t, <-errChan)
	}
}

func TestNativeCredentialStore_Path(t *testing.T) {
	path := "/custom/path/registries.json"
	store := NewNativeCredentialStoreWithPath(path)
	assert.Equal(t, path, store.Path())
}

func TestNativeCredentialStore_InvalidJSON(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "registries.json")
	err := os.WriteFile(path, []byte("not json"), 0o600)
	require.NoError(t, err)

	store := NewNativeCredentialStoreWithPath(path)
	_, err = store.GetCredential("ghcr.io")
	assert.Error(t, err)
}

func TestNativeCredentialStore_MultipleRegistries(t *testing.T) {
	store := NewNativeCredentialStoreWithPath(filepath.Join(t.TempDir(), "registries.json"))

	registries := []struct {
		host     string
		username string
		password string
	}{
		{"ghcr.io", "github-user", "github-token"},
		{"quay.io", "quay-user", "quay-token"},
		{"us-docker.pkg.dev", "oauth2accesstoken", "gcp-token"},
		{"myacr.azurecr.io", "00000000-0000-0000-0000-000000000000", "entra-token"},
	}

	for _, r := range registries {
		err := store.SetCredential(r.host, r.username, r.password, "")
		require.NoError(t, err)
	}

	for _, r := range registries {
		cred, err := store.GetCredential(r.host)
		require.NoError(t, err)
		require.NotNil(t, cred)
		assert.Equal(t, r.username, cred.Username)
		assert.Equal(t, r.password, cred.Password)
	}
}

func TestEncodeBasicAuth(t *testing.T) {
	encoded := encodeBasicAuth("user", "pass")
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	require.NoError(t, err)
	assert.Equal(t, "user:pass", string(decoded))
}

func TestDetectContainerAuthFile(t *testing.T) {
	// When REGISTRY_AUTH_FILE is set, it takes priority
	t.Setenv("REGISTRY_AUTH_FILE", "/custom/auth.json")
	path, err := detectContainerAuthFile()
	require.NoError(t, err)
	assert.Equal(t, "/custom/auth.json", path)
}

func TestWriteContainerAuthEntry(t *testing.T) {
	dir := t.TempDir()
	authFile := filepath.Join(dir, "auth.json")

	err := writeContainerAuthEntry(authFile, "ghcr.io", "user", "pass")
	require.NoError(t, err)

	data, err := os.ReadFile(authFile)
	require.NoError(t, err)

	var cfg map[string]json.RawMessage
	err = json.Unmarshal(data, &cfg)
	require.NoError(t, err)

	var auths map[string]containerAuthEntry
	err = json.Unmarshal(cfg["auths"], &auths)
	require.NoError(t, err)

	entry, ok := auths["ghcr.io"]
	require.True(t, ok)

	decoded, err := base64.StdEncoding.DecodeString(entry.Auth)
	require.NoError(t, err)
	assert.Equal(t, "user:pass", string(decoded))
}

func TestWriteContainerAuthEntry_PreservesExistingFields(t *testing.T) {
	dir := t.TempDir()
	authFile := filepath.Join(dir, "config.json")

	existing := `{"auths":{"quay.io":{"auth":"cXVheTpwYXNz"}},"credsStore":"osxkeychain"}`
	err := os.WriteFile(authFile, []byte(existing), 0o600)
	require.NoError(t, err)

	err = writeContainerAuthEntry(authFile, "ghcr.io", "user", "pass")
	require.NoError(t, err)

	data, err := os.ReadFile(authFile)
	require.NoError(t, err)

	var cfg map[string]json.RawMessage
	err = json.Unmarshal(data, &cfg)
	require.NoError(t, err)

	// credsStore should be preserved
	assert.Contains(t, string(cfg["credsStore"]), "osxkeychain")

	var auths map[string]containerAuthEntry
	err = json.Unmarshal(cfg["auths"], &auths)
	require.NoError(t, err)

	// Both entries should exist
	assert.Contains(t, auths, "ghcr.io")
	assert.Contains(t, auths, "quay.io")
}

func TestDeleteContainerAuthEntry(t *testing.T) {
	dir := t.TempDir()
	authFile := filepath.Join(dir, "auth.json")

	err := writeContainerAuthEntry(authFile, "ghcr.io", "user", "pass")
	require.NoError(t, err)

	err = writeContainerAuthEntry(authFile, "quay.io", "user2", "pass2")
	require.NoError(t, err)

	err = deleteContainerAuthEntry(authFile, "ghcr.io")
	require.NoError(t, err)

	data, err := os.ReadFile(authFile)
	require.NoError(t, err)

	var cfg map[string]json.RawMessage
	err = json.Unmarshal(data, &cfg)
	require.NoError(t, err)

	var auths map[string]json.RawMessage
	err = json.Unmarshal(cfg["auths"], &auths)
	require.NoError(t, err)

	assert.NotContains(t, auths, "ghcr.io")
	assert.Contains(t, auths, "quay.io")
}

func TestDeleteContainerAuthEntry_NonExistentFile(t *testing.T) {
	err := deleteContainerAuthEntry(filepath.Join(t.TempDir(), "nonexistent.json"), "ghcr.io")
	require.NoError(t, err)
}

func TestWriteContainerAuth(t *testing.T) {
	dir := t.TempDir()
	authFile := filepath.Join(dir, "auth.json")
	t.Setenv("REGISTRY_AUTH_FILE", authFile)

	store := NewNativeCredentialStoreWithPath(filepath.Join(dir, "registries.json"))
	writtenPath, err := store.WriteContainerAuth("ghcr.io", "user", "pass")
	require.NoError(t, err)
	assert.Equal(t, authFile, writtenPath)

	data, err := os.ReadFile(authFile)
	require.NoError(t, err)

	var cfg map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(data, &cfg))

	var auths map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(cfg["auths"], &auths))
	assert.Contains(t, auths, "ghcr.io")

	// Verify the auth field is a valid base64-encoded basic auth
	var entry struct {
		Auth string `json:"auth"`
	}
	require.NoError(t, json.Unmarshal(auths["ghcr.io"], &entry))
	decoded, err := base64.StdEncoding.DecodeString(entry.Auth)
	require.NoError(t, err)
	assert.Equal(t, "user:pass", string(decoded))
}

func TestDeleteContainerAuth(t *testing.T) {
	dir := t.TempDir()
	authFile := filepath.Join(dir, "auth.json")
	t.Setenv("REGISTRY_AUTH_FILE", authFile)

	store := NewNativeCredentialStoreWithPath(filepath.Join(dir, "registries.json"))

	// Set and write container auth
	require.NoError(t, store.SetCredential("ghcr.io", "user", "pass", authFile))
	require.NoError(t, writeContainerAuthEntry(authFile, "ghcr.io", "user", "pass"))

	// Verify it exists in the file
	data, err := os.ReadFile(authFile)
	require.NoError(t, err)
	assert.Contains(t, string(data), "ghcr.io")

	// Delete it
	err = store.DeleteContainerAuth("ghcr.io")
	require.NoError(t, err)

	// Verify it's gone from the file
	data, err = os.ReadFile(authFile)
	require.NoError(t, err)
	var cfg map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(data, &cfg))
	if authsRaw, ok := cfg["auths"]; ok {
		var auths map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(authsRaw, &auths))
		assert.NotContains(t, auths, "ghcr.io")
	}
}

func TestDeleteContainerAuth_NoCredential(t *testing.T) {
	store := NewNativeCredentialStoreWithPath(filepath.Join(t.TempDir(), "registries.json"))
	// Deleting unknown host returns nil (not an error)
	err := store.DeleteContainerAuth("nonexistent.io")
	require.NoError(t, err)
}

func TestDeleteContainerAuth_LegacyFallback(t *testing.T) {
	dir := t.TempDir()
	authFile := filepath.Join(dir, "auth.json")
	t.Setenv("REGISTRY_AUTH_FILE", authFile)

	store := NewNativeCredentialStoreWithPath(filepath.Join(dir, "registries.json"))

	// Store credential without containerAuthFile (legacy — no path persisted)
	require.NoError(t, store.SetCredential("ghcr.io", "user", "pass", ""))
	require.NoError(t, writeContainerAuthEntry(authFile, "ghcr.io", "user", "pass"))

	// Should fall back to detectContainerAuthFile
	err := store.DeleteContainerAuth("ghcr.io")
	require.NoError(t, err)
}

func TestDetectContainerAuthFile_EnvVar(t *testing.T) {
	t.Setenv("REGISTRY_AUTH_FILE", filepath.FromSlash("/custom/auth.json"))
	got, err := detectContainerAuthFile()
	require.NoError(t, err)
	assert.Equal(t, filepath.FromSlash("/custom/auth.json"), got)
}

func TestDetectContainerAuthFile_PodmanExists(t *testing.T) {
	dir := t.TempDir()
	podmanPath := filepath.Join(dir, ".config", "containers", "auth.json")
	require.NoError(t, os.MkdirAll(filepath.Dir(podmanPath), 0o755))
	require.NoError(t, os.WriteFile(podmanPath, []byte("{}"), 0o600))

	t.Setenv("REGISTRY_AUTH_FILE", "")
	// Override home so detectContainerAuthFile finds our file
	t.Setenv("HOME", dir)
	t.Setenv("USERPROFILE", dir)
	got, err := detectContainerAuthFile()
	require.NoError(t, err)
	assert.Equal(t, podmanPath, got)
}

func TestNativeCredentialStore_DeleteAll_Empty(t *testing.T) {
	store := NewNativeCredentialStoreWithPath(filepath.Join(t.TempDir(), "registries.json"))
	// DeleteAll on empty store should succeed
	require.NoError(t, store.DeleteAll())
}

func TestNativeCredentialStore_DeleteAll_WithCredentials(t *testing.T) {
	store := NewNativeCredentialStoreWithPath(filepath.Join(t.TempDir(), "registries.json"))
	require.NoError(t, store.SetCredential("ghcr.io", "user1", "pass1", ""))
	require.NoError(t, store.SetCredential("quay.io", "user2", "pass2", ""))

	require.NoError(t, store.DeleteAll())

	creds, err := store.ListCredentials()
	require.NoError(t, err)
	assert.Empty(t, creds)
}

func TestNativeCredentialStore_SetCredential_UpdatesExisting(t *testing.T) {
	store := NewNativeCredentialStoreWithPath(filepath.Join(t.TempDir(), "registries.json"))
	require.NoError(t, store.SetCredential("ghcr.io", "user1", "pass1", ""))
	require.NoError(t, store.SetCredential("ghcr.io", "user2", "pass2", "newpath"))

	cred, err := store.GetCredential("ghcr.io")
	require.NoError(t, err)
	require.NotNil(t, cred)
	assert.Equal(t, "user2", cred.Username)
	assert.Equal(t, "newpath", cred.ContainerAuthFile)
}

func TestNativeCredentialStore_SetCredential_NormalizesDockerHub(t *testing.T) {
	store := NewNativeCredentialStoreWithPath(filepath.Join(t.TempDir(), "registries.json"))
	require.NoError(t, store.SetCredential("https://index.docker.io/v1/", "user", "pass", ""))

	cred, err := store.GetCredential("docker.io")
	require.NoError(t, err)
	assert.NotNil(t, cred)
}

func TestNativeCredentialStore_GetCredential_Normalized(t *testing.T) {
	store := NewNativeCredentialStoreWithPath(filepath.Join(t.TempDir(), "registries.json"))
	require.NoError(t, store.SetCredential("ghcr.io", "user", "pass", ""))

	// Should work with https:// prefix too
	cred, err := store.GetCredential("https://ghcr.io")
	require.NoError(t, err)
	assert.NotNil(t, cred)
	assert.Equal(t, "user", cred.Username)
}

func TestNativeCredentialStore_SaveLoad_InvalidPath(t *testing.T) {
	parentFile := filepath.Join(t.TempDir(), "not-a-dir")
	require.NoError(t, os.WriteFile(parentFile, []byte("x"), 0o600))
	store := NewNativeCredentialStoreWithPath(filepath.Join(parentFile, "registries.json"))
	err := store.SetCredential("ghcr.io", "user", "pass", "")
	assert.Error(t, err)
}

// Benchmarks

func BenchmarkNativeCredentialStore_Get(b *testing.B) {
	store := NewNativeCredentialStoreWithPath(filepath.Join(b.TempDir(), "registries.json"))
	_ = store.SetCredential("ghcr.io", "user", "pass", "")

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, _ = store.GetCredential("ghcr.io")
	}
}

func BenchmarkNativeCredentialStore_Set(b *testing.B) {
	store := NewNativeCredentialStoreWithPath(filepath.Join(b.TempDir(), "registries.json"))

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = store.SetCredential("ghcr.io", "user", "pass", "")
	}
}

func BenchmarkNativeCredentialStore_List(b *testing.B) {
	store := NewNativeCredentialStoreWithPath(filepath.Join(b.TempDir(), "registries.json"))
	for i := 0; i < 10; i++ {
		_ = store.SetCredential("registry"+string(rune('0'+i))+".io", "user", "pass", "")
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, _ = store.ListCredentials()
	}
}

func TestNativeCredentialStore_ListCredentialEntries(t *testing.T) {
	store := NewNativeCredentialStoreWithPath(filepath.Join(t.TempDir(), "registries.json"))
	require.NoError(t, store.SetCredential("ghcr.io", "user1", "pass1", "/tmp/test-auth.json"))
	require.NoError(t, store.SetCredential("quay.io", "user2", "pass2", ""))

	entries, err := store.ListCredentialEntries()
	require.NoError(t, err)
	assert.Len(t, entries, 2)

	ghcr := entries["ghcr.io"]
	assert.Equal(t, "user1", ghcr.Username)
	assert.Equal(t, "pass1", ghcr.Password)
	assert.Equal(t, "/tmp/test-auth.json", ghcr.ContainerAuthFile)

	quay := entries["quay.io"]
	assert.Equal(t, "user2", quay.Username)
	assert.Equal(t, "pass2", quay.Password)
	assert.Empty(t, quay.ContainerAuthFile)
}

func TestNativeCredentialStore_ListCredentialEntries_Empty(t *testing.T) {
	store := NewNativeCredentialStoreWithPath(filepath.Join(t.TempDir(), "registries.json"))

	entries, err := store.ListCredentialEntries()
	require.NoError(t, err)
	assert.Empty(t, entries)
}

func BenchmarkNativeCredentialStore_ListEntries(b *testing.B) {
	store := NewNativeCredentialStoreWithPath(filepath.Join(b.TempDir(), "registries.json"))
	for i := 0; i < 10; i++ {
		_ = store.SetCredential("registry"+string(rune('0'+i))+".io", "user", "pass", "")
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, _ = store.ListCredentialEntries()
	}
}

func TestNativeCredentialStore_SetCredentialWithSource(t *testing.T) {
	store := NewNativeCredentialStoreWithPath(filepath.Join(t.TempDir(), "registries.json"))

	err := store.SetCredentialWithSource("ghcr.io", "user1", "pass1", "", "github", "work")
	require.NoError(t, err)

	cred, err := store.GetCredential("ghcr.io")
	require.NoError(t, err)
	require.NotNil(t, cred)
	assert.Equal(t, "user1", cred.Username)
	assert.Equal(t, "pass1", cred.Password)
	assert.Equal(t, "github", cred.Handler)
	assert.Equal(t, "work", cred.Profile)
}

func TestNativeCredentialStore_SetCredentialWithSource_OverridesMetadata(t *testing.T) {
	store := NewNativeCredentialStoreWithPath(filepath.Join(t.TempDir(), "registries.json"))

	require.NoError(t, store.SetCredentialWithSource("ghcr.io", "user1", "pass1", "", "github", "work"))
	require.NoError(t, store.SetCredentialWithSource("ghcr.io", "user2", "pass2", "", "github", "personal"))

	cred, err := store.GetCredential("ghcr.io")
	require.NoError(t, err)
	require.NotNil(t, cred)
	assert.Equal(t, "user2", cred.Username)
	assert.Equal(t, "github", cred.Handler)
	assert.Equal(t, "personal", cred.Profile)
}

func TestNativeCredentialStore_SetCredentialWithSource_ListEntries(t *testing.T) {
	store := NewNativeCredentialStoreWithPath(filepath.Join(t.TempDir(), "registries.json"))

	require.NoError(t, store.SetCredentialWithSource("ghcr.io", "user1", "pass1", "", "github", "work"))
	require.NoError(t, store.SetCredential("quay.io", "user2", "pass2", ""))

	entries, err := store.ListCredentialEntries()
	require.NoError(t, err)
	assert.Len(t, entries, 2)

	ghcr := entries["ghcr.io"]
	assert.Equal(t, "github", ghcr.Handler)
	assert.Equal(t, "work", ghcr.Profile)

	quay := entries["quay.io"]
	assert.Empty(t, quay.Handler)
	assert.Empty(t, quay.Profile)
}

func TestNativeCredentialStore_GetPreviousUsername(t *testing.T) {
	store := NewNativeCredentialStoreWithPath(filepath.Join(t.TempDir(), "registries.json"))

	// No previous credential.
	assert.Empty(t, store.GetPreviousUsername("ghcr.io"))

	// After storing a credential, GetPreviousUsername returns the stored username.
	require.NoError(t, store.SetCredential("ghcr.io", "user1", "pass1", ""))
	assert.Equal(t, "user1", store.GetPreviousUsername("ghcr.io"))

	// After updating, GetPreviousUsername returns the new username.
	require.NoError(t, store.SetCredential("ghcr.io", "user2", "pass2", ""))
	assert.Equal(t, "user2", store.GetPreviousUsername("ghcr.io"))
}

func TestNativeCredentialStore_GetPreviousUsername_NormalizesHost(t *testing.T) {
	store := NewNativeCredentialStoreWithPath(filepath.Join(t.TempDir(), "registries.json"))

	require.NoError(t, store.SetCredential("ghcr.io", "user1", "pass1", ""))
	assert.Equal(t, "user1", store.GetPreviousUsername("https://ghcr.io"))
}

func TestNewNativeCredentialStoreFor_BinaryNameAndSecretsStore(t *testing.T) {
	cfgHome := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", cfgHome)

	origApp := paths.AppName()
	mockStore := secrets.NewMockStore()

	store := NewNativeCredentialStoreFor("/usr/local/bin/mycli.exe", mockStore)
	assert.Equal(t, filepath.Join(cfgHome, "mycli", "registries.json"), store.Path())
	assert.Equal(t, origApp, paths.AppName(), "programmatic binaryName must not mutate global paths.AppName")

	require.NoError(t, store.SetCredential("ghcr.io", "alice", "s3cr3t", ""))

	// Encrypted secret lives in mockStore; JSON file must not contain plaintext password.
	raw, err := os.ReadFile(store.Path())
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "s3cr3t")

	storedSecret, err := mockStore.Get(context.Background(), "native-reg-ghcr.io")
	require.NoError(t, err)
	assert.Equal(t, "s3cr3t", string(storedSecret))

	cred, err := store.GetCredential("ghcr.io")
	require.NoError(t, err)
	require.NotNil(t, cred)
	assert.Equal(t, "alice", cred.Username)
	assert.Equal(t, "s3cr3t", cred.Password)

	// Delete error from secretsStore propagates without removing metadata entry.
	mockStore.DeleteErr = errors.New("vault unavailable")
	err = store.DeleteCredential("ghcr.io")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "vault unavailable")

	mockStore.DeleteErr = nil
	require.NoError(t, store.DeleteCredential("ghcr.io"))
	_, err = mockStore.Get(context.Background(), "native-reg-ghcr.io")
	assert.ErrorIs(t, err, secrets.ErrNotFound)

	// Empty binaryName falls back to paths.ConfigDir().
	defaultStore := NewNativeCredentialStoreFor("   ", nil)
	assert.Equal(t, filepath.Join(cfgHome, origApp, "registries.json"), defaultStore.Path())
}

func TestNativeCredentialStore_DeleteAll_PropagatesSecretsStoreError(t *testing.T) {
	cfgHome := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", cfgHome)

	mockStore := secrets.NewMockStore()
	store := NewNativeCredentialStoreFor("mycli", mockStore)
	require.NoError(t, store.SetCredential("ghcr.io", "alice", "pass1", ""))

	mockStore.DeleteErr = errors.New("backend failure")
	err := store.DeleteAll()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "backend failure")

	// Entry remains in registries.json because DeleteAll aborted before wiping index.
	entries, listErr := store.ListCredentials()
	require.NoError(t, listErr)
	assert.Contains(t, entries, "ghcr.io")
}

func TestResolveNativeCredentialStoreForWrite(t *testing.T) {
	zkeyring.MockInitWithError(zkeyring.ErrUnsupportedPlatform)
	t.Cleanup(func() { zkeyring.MockInit() })

	fakeHome := t.TempDir()
	cfgHome := t.TempDir()
	dataHome := t.TempDir()
	t.Setenv("HOME", fakeHome)
	t.Setenv("USERPROFILE", fakeHome)
	t.Setenv("XDG_CONFIG_HOME", cfgHome)
	t.Setenv("XDG_DATA_HOME", dataHome)
	t.Setenv("MYCLI_SECRET_KEY", "")
	t.Setenv("MYCLI_SECRETS_DIR", "")
	t.Setenv("MYCLI_REQUIRE_SECURE_KEYRING", "")

	t.Run("reuses custom context secrets.Store even when requireSecureKeyring is true", func(t *testing.T) {
		mockStore := secrets.NewMockStore()
		cfg := &config.Config{}
		cfg.Settings.RequireSecureKeyring = true
		ctx := secrets.WithStore(context.Background(), mockStore)
		ctx = config.WithConfig(ctx, cfg)
		ctx = settings.IntoContext(ctx, &settings.Run{BinaryName: "mycli"})

		ns, err := ResolveNativeCredentialStoreForWrite(ctx, "")
		require.NoError(t, err)
		assert.Equal(t, filepath.Join(cfgHome, "mycli", "registries.json"), ns.Path())
		require.NoError(t, ns.SetCredential("ghcr.io", "bot", "tok-123", ""))

		got, getErr := mockStore.Get(ctx, "native-reg-ghcr.io")
		require.NoError(t, getErr)
		assert.Equal(t, "tok-123", string(got))
	})

	t.Run("fails closed when requireSecureKeyring is true in config and OS keyring is unavailable", func(t *testing.T) {
		freshCfgHome := t.TempDir()
		t.Setenv("XDG_CONFIG_HOME", freshCfgHome)
		t.Setenv("XDG_DATA_HOME", t.TempDir())

		cfg := &config.Config{}
		cfg.Settings.RequireSecureKeyring = true
		ctx := config.WithConfig(context.Background(), cfg)

		ns, err := ResolveNativeCredentialStoreForWrite(ctx, "mycli")
		require.Error(t, err)
		assert.Nil(t, ns)
		assert.Contains(t, err.Error(), "requireSecureKeyring")
		_, statErr := os.Stat(filepath.Join(freshCfgHome, "mycli", "registries.json"))
		assert.True(t, os.IsNotExist(statErr))
	})

	t.Run("fails closed when <BINARY>_REQUIRE_SECURE_KEYRING=true and OS keyring is unavailable", func(t *testing.T) {
		freshCfgHome := t.TempDir()
		t.Setenv("XDG_CONFIG_HOME", freshCfgHome)
		t.Setenv("XDG_DATA_HOME", t.TempDir())
		t.Setenv("MYCLI_REQUIRE_SECURE_KEYRING", "true")

		ns, err := ResolveNativeCredentialStoreForWrite(context.Background(), "mycli")
		require.Error(t, err)
		assert.Nil(t, ns)
		assert.Contains(t, err.Error(), "requireSecureKeyring")
	})

	t.Run("rejects insecure file-backed context store when requireSecureKeyring is true", func(t *testing.T) {
		t.Setenv("MYCLI_REQUIRE_SECURE_KEYRING", "false")
		t.Setenv("XDG_DATA_HOME", t.TempDir())
		insecureStore, initErr := secrets.New(secrets.WithBinaryName("mycli"))
		require.NoError(t, initErr)
		require.Equal(t, secrets.KeyringBackendFile, insecureStore.KeyringBackend())

		t.Setenv("MYCLI_REQUIRE_SECURE_KEYRING", "")
		cfg := &config.Config{}
		cfg.Settings.RequireSecureKeyring = true
		ctx := secrets.WithStore(context.Background(), insecureStore)
		ctx = config.WithConfig(ctx, cfg)

		ns, err := ResolveNativeCredentialStoreForWrite(ctx, "mycli")
		require.Error(t, err)
		assert.Nil(t, ns)
		assert.Contains(t, err.Error(), "requireSecureKeyring")
	})

	t.Run("scopes both registries.json and encrypted secrets to binaryName when fallback allowed", func(t *testing.T) {
		scopedCfgHome := t.TempDir()
		scopedDataHome := t.TempDir()
		t.Setenv("XDG_CONFIG_HOME", scopedCfgHome)
		t.Setenv("XDG_DATA_HOME", scopedDataHome)
		t.Setenv("MYCLI_REQUIRE_SECURE_KEYRING", "false")

		ns, err := ResolveNativeCredentialStoreForWrite(context.Background(), "mycli")
		require.NoError(t, err)
		assert.Equal(t, filepath.Join(scopedCfgHome, "mycli", "registries.json"), ns.Path())
		require.NoError(t, ns.SetCredential("quay.io", "robot", "secret-val", ""))

		_, encStatErr := os.Stat(filepath.Join(scopedDataHome, "mycli", "secrets", "native-reg-quay.io.enc"))
		require.NoError(t, encStatErr)

		raw, readErr := os.ReadFile(ns.Path())
		require.NoError(t, readErr)
		assert.NotContains(t, string(raw), "secret-val")
	})
}

func TestResolveNativeCredentialStoreForLogout(t *testing.T) {
	zkeyring.MockInitWithError(zkeyring.ErrUnsupportedPlatform)
	t.Cleanup(func() { zkeyring.MockInit() })

	fakeHome := t.TempDir()
	t.Setenv("HOME", fakeHome)
	t.Setenv("USERPROFILE", fakeHome)

	t.Run("fails closed when targeted encrypted secret exists on disk and store cannot open", func(t *testing.T) {
		cfgHome := t.TempDir()
		dataHome := t.TempDir()
		t.Setenv("XDG_CONFIG_HOME", cfgHome)
		t.Setenv("XDG_DATA_HOME", dataHome)
		t.Setenv("MYCLI_REQUIRE_SECURE_KEYRING", "false")

		// Write an encrypted credential first.
		writerStore, err := ResolveNativeCredentialStoreForWrite(context.Background(), "mycli")
		require.NoError(t, err)
		require.NoError(t, writerStore.SetCredential("ghcr.io", "alice", "enc-pass", ""))

		// Now enforce secure keyring so secrets.New fails when OS keyring is unavailable.
		t.Setenv("MYCLI_REQUIRE_SECURE_KEYRING", "true")

		// Targeted single-registry logout (including scheme-prefixed form) must fail closed.
		ns, err := ResolveNativeCredentialStoreForLogout(context.Background(), "mycli", "https://ghcr.io", false)
		require.Error(t, err)
		assert.Nil(t, ns)

		// --all logout must also fail closed when any native-reg-* secret exists.
		nsAll, errAll := ResolveNativeCredentialStoreForLogout(context.Background(), "mycli", "", true)
		require.Error(t, errAll)
		assert.Nil(t, nsAll)

		// Unrelated metadata-only host without a native-reg-<host>.enc file can still be cleaned up.
		nsOther, errOther := ResolveNativeCredentialStoreForLogout(context.Background(), "mycli", "quay.io", false)
		require.NoError(t, errOther)
		require.NotNil(t, nsOther)
	})

	t.Run("allows metadata-only registries.json cleanup when no targeted encrypted secret exists", func(t *testing.T) {
		cfgHome := t.TempDir()
		dataHome := t.TempDir()
		t.Setenv("XDG_CONFIG_HOME", cfgHome)
		t.Setenv("XDG_DATA_HOME", dataHome)
		t.Setenv("MYCLI_REQUIRE_SECURE_KEYRING", "true")

		plainStore := NewNativeCredentialStoreFor("mycli", nil)
		require.NoError(t, plainStore.SetCredential("quay.io", "legacy-user", "legacy-pass", ""))

		ns, err := ResolveNativeCredentialStoreForLogout(context.Background(), "mycli", "", true)
		require.NoError(t, err)
		require.NotNil(t, ns)
		require.NoError(t, ns.DeleteAll())

		entries, listErr := plainStore.ListCredentials()
		require.NoError(t, listErr)
		assert.Empty(t, entries)
	})

	t.Run("inspects custom WithSecretsDir context store instead of XDG_DATA_HOME when requireSecureKeyring rejects backend", func(t *testing.T) {
		cfgHome := t.TempDir()
		customSecretsDir := t.TempDir()
		t.Setenv("XDG_CONFIG_HOME", cfgHome)
		t.Setenv("XDG_DATA_HOME", t.TempDir())
		t.Setenv("MYCLI_REQUIRE_SECURE_KEYRING", "false")

		customStore, initErr := secrets.New(
			secrets.WithBinaryName("mycli"),
			secrets.WithSecretsDir(customSecretsDir),
		)
		require.NoError(t, initErr)
		require.NoError(t, customStore.Set(context.Background(), "native-reg-ghcr.io", []byte("enc-val")))

		t.Setenv("MYCLI_REQUIRE_SECURE_KEYRING", "true")
		ctx := secrets.WithStore(context.Background(), customStore)

		ns, logoutErr := ResolveNativeCredentialStoreForLogout(ctx, "mycli", "ghcr.io", false)
		require.Error(t, logoutErr)
		assert.Nil(t, ns)

		nsOther, otherErr := ResolveNativeCredentialStoreForLogout(ctx, "mycli", "quay.io", false)
		require.NoError(t, otherErr)
		require.NotNil(t, nsOther)
	})
}
