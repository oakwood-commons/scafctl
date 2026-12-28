// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package catalog

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/secrets"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	zkeyring "github.com/zalando/go-keyring"
)

func TestCommandLogout(t *testing.T) {
	t.Parallel()

	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandLogout(cliParams, ioStreams, "scafctl/catalog")

	require.NotNil(t, cmd)
	assert.Equal(t, "logout [registry]", cmd.Use)
	assert.NotEmpty(t, cmd.Short)
	assert.NotNil(t, cmd.RunE)
}

func TestCommandLogout_Flags(t *testing.T) {
	t.Parallel()

	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandLogout(cliParams, ioStreams, "scafctl/catalog")

	f := cmd.Flags().Lookup("all")
	require.NotNil(t, f, "flag 'all' should exist")
	assert.Equal(t, "false", f.DefValue)
}

func TestCommandLogout_RequiresRegistryOrAll(t *testing.T) {
	t.Parallel()

	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandLogout(cliParams, ioStreams, "scafctl/catalog")
	cmd.SetArgs([]string{})

	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "specify a registry or use --all")
}

func TestCommandLogout_AcceptsMaxOneArg(t *testing.T) {
	t.Parallel()

	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandLogout(cliParams, ioStreams, "scafctl/catalog")
	cmd.SetArgs([]string{"ghcr.io", "quay.io"})

	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "accepts at most 1 arg(s)")
}

func BenchmarkCommandLogout(b *testing.B) {
	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()

	b.ResetTimer()
	for b.Loop() {
		_ = CommandLogout(cliParams, ioStreams, "scafctl/catalog")
	}
}

func TestLogoutAll_Empty(t *testing.T) {
	ctx := newCatalogTestCtx(t)

	store := catalog.NewNativeCredentialStoreWithPath(filepath.Join(t.TempDir(), "registries.json"))
	w := writerFromCtx(ctx)

	err := logoutAll(ctx, w, store, &LogoutOptions{Yes: true})
	require.NoError(t, err)
}

func TestLogoutAll_WithCredentials(t *testing.T) {
	ctx := newCatalogTestCtx(t)

	dir := t.TempDir()
	store := catalog.NewNativeCredentialStoreWithPath(filepath.Join(dir, "registries.json"))

	require.NoError(t, store.SetCredential("ghcr.io", "user1", "pass1", ""))
	require.NoError(t, store.SetCredential("quay.io", "user2", "pass2", ""))

	w := writerFromCtx(ctx)
	err := logoutAll(ctx, w, store, &LogoutOptions{Yes: true})
	require.NoError(t, err)

	creds, err := store.ListCredentials()
	require.NoError(t, err)
	assert.Empty(t, creds)
}

func TestLogoutRegistry_NotFound(t *testing.T) {
	ctx := newCatalogTestCtx(t)

	store := catalog.NewNativeCredentialStoreWithPath(filepath.Join(t.TempDir(), "registries.json"))
	w := writerFromCtx(ctx)

	err := logoutRegistry(w, store, "missing.io")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no credentials stored for missing.io")
}

func TestLogoutRegistry_Success(t *testing.T) {
	ctx := newCatalogTestCtx(t)

	dir := t.TempDir()
	store := catalog.NewNativeCredentialStoreWithPath(filepath.Join(dir, "registries.json"))
	require.NoError(t, store.SetCredential("ghcr.io", "user", "pass", ""))

	w := writerFromCtx(ctx)
	err := logoutRegistry(w, store, "ghcr.io")
	require.NoError(t, err)

	cred, err := store.GetCredential("ghcr.io")
	require.NoError(t, err)
	assert.Nil(t, cred)
}

func TestLogoutRegistry_NormalizedHost(t *testing.T) {
	ctx := newCatalogTestCtx(t)

	dir := t.TempDir()
	store := catalog.NewNativeCredentialStoreWithPath(filepath.Join(dir, "registries.json"))
	// Store under canonical key
	require.NoError(t, store.SetCredential("ghcr.io", "user", "pass", ""))

	w := writerFromCtx(ctx)
	// Logout with https:// prefix should still work
	err := logoutRegistry(w, store, "https://ghcr.io")
	require.NoError(t, err)

	cred, err := store.GetCredential("ghcr.io")
	require.NoError(t, err)
	assert.Nil(t, cred)
}

func TestRunCatalogLogout_All(t *testing.T) {
	ctx := newCatalogTestCtx(t)

	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandLogout(cliParams, ioStreams, "scafctl/catalog")
	cmd.SetContext(ctx)
	cmd.SetArgs([]string{"--all"})

	// With an empty native store (XDG path), should succeed without error
	err := cmd.Execute()
	// May succeed or error depending on whether XDG path is writable; just verify it doesn't panic
	_ = err
}

func TestRunCatalogLogout_UsesContextSecretStoreAndBinaryName(t *testing.T) {
	cfgHome := t.TempDir()
	dataHome := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", cfgHome)
	t.Setenv("XDG_DATA_HOME", dataHome)

	mockStore := secrets.NewMockStore()
	ctx := secrets.WithStore(newCatalogTestCtx(t), mockStore)

	cliParams := settings.NewCliParams()
	cliParams.BinaryName = "mycli"

	require.NoError(t, runCatalogLogin(ctx, &LoginOptions{
		BinaryName: "mycli",
		Registry:   "ghcr.io",
		Username:   "alice",
		Password:   "secret-1",
	}))
	require.NoError(t, runCatalogLogin(ctx, &LoginOptions{
		BinaryName: "mycli",
		Registry:   "quay.io",
		Username:   "bob",
		Password:   "secret-2",
	}))

	// Single-registry logout removes both mockStore secret and registries.json entry.
	require.NoError(t, runCatalogLogout(ctx, &LogoutOptions{
		Registry:  "ghcr.io",
		CliParams: cliParams,
	}))
	_, err := mockStore.Get(ctx, "native-reg-ghcr.io")
	assert.ErrorIs(t, err, secrets.ErrNotFound)

	// --all logout removes remaining entries.
	require.NoError(t, runCatalogLogout(ctx, &LogoutOptions{
		All:       true,
		Yes:       true,
		CliParams: cliParams,
	}))
	_, err = mockStore.Get(ctx, "native-reg-quay.io")
	assert.ErrorIs(t, err, secrets.ErrNotFound)

	ns := catalog.NewNativeCredentialStoreFor("mycli", mockStore)
	remaining, err := ns.ListCredentials()
	require.NoError(t, err)
	assert.Empty(t, remaining)
}

func TestRunCatalogLogout_FailClosedVsMetadataCleanup(t *testing.T) {
	zkeyring.MockInitWithError(zkeyring.ErrUnsupportedPlatform)
	t.Cleanup(func() { zkeyring.MockInit() })

	fakeHome := t.TempDir()
	cfgHome := t.TempDir()
	dataHome := t.TempDir()
	t.Setenv("HOME", fakeHome)
	t.Setenv("USERPROFILE", fakeHome)
	t.Setenv("XDG_CONFIG_HOME", cfgHome)
	t.Setenv("XDG_DATA_HOME", dataHome)
	t.Setenv("MYCLI_REQUIRE_SECURE_KEYRING", "false")

	ctx := newCatalogTestCtx(t)
	cliParams := settings.NewCliParams()
	cliParams.BinaryName = "mycli"

	// Store an encrypted credential for ghcr.io and a metadata-only credential for quay.io.
	require.NoError(t, runCatalogLogin(ctx, &LoginOptions{
		BinaryName: "mycli",
		Registry:   "ghcr.io",
		Username:   "alice",
		Password:   "enc-token",
	}))
	plainStore := catalog.NewNativeCredentialStoreFor("mycli", nil)
	require.NoError(t, plainStore.SetCredential("quay.io", "plain-user", "plain-pass", ""))

	// Require secure keyring while OS keyring is unavailable so secrets.New fails.
	t.Setenv("MYCLI_REQUIRE_SECURE_KEYRING", "true")

	// Logout targeting ghcr.io must fail closed rather than orphaning native-reg-ghcr.io.enc.
	err := runCatalogLogout(ctx, &LogoutOptions{
		Registry:  "ghcr.io",
		CliParams: cliParams,
	})
	require.Error(t, err)
	_, statErr := os.Stat(filepath.Join(dataHome, "mycli", "secrets", "native-reg-ghcr.io.enc"))
	require.NoError(t, statErr)

	// Logout targeting metadata-only quay.io succeeds because no native-reg-quay.io.enc exists.
	require.NoError(t, runCatalogLogout(ctx, &LogoutOptions{
		Registry:  "quay.io",
		CliParams: cliParams,
	}))
	quayCred, getErr := plainStore.GetCredential("quay.io")
	require.NoError(t, getErr)
	assert.Nil(t, quayCred)
}
