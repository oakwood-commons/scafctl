// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package catalog

import (
	"bytes"
	"context"
	"encoding/base64"
	"os"
	"path/filepath"
	"testing"

	"github.com/go-logr/logr"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/paths"
	"github.com/oakwood-commons/scafctl/pkg/secrets"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	zkeyring "github.com/zalando/go-keyring"
)

func TestNewCredentialStore(t *testing.T) {
	store, err := NewCredentialStore(logr.Discard())
	require.NoError(t, err)
	assert.NotNil(t, store)
}

func TestNormalizeRegistryHost_Auth(t *testing.T) {
	tests := []struct {
		input    string
		expected string
	}{
		{"docker.io", "https://index.docker.io/v1/"},
		{"registry-1.docker.io", "https://index.docker.io/v1/"},
		{"index.docker.io", "https://index.docker.io/v1/"},
		{"ghcr.io", "ghcr.io"},
		{"myregistry.example.com", "myregistry.example.com"},
	}
	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			assert.Equal(t, tt.expected, normalizeRegistryHost(tt.input))
		})
	}
}

func TestCredentialFromEnv_Empty(t *testing.T) {
	t.Setenv("SCAFCTL_REGISTRY_USERNAME", "")
	t.Setenv("SCAFCTL_REGISTRY_PASSWORD", "")

	store, err := NewCredentialStore(logr.Discard())
	require.NoError(t, err)

	cred := store.credentialFromEnv()
	assert.Empty(t, cred.Username)
}

func TestCredentialFromEnv_Set(t *testing.T) {
	t.Setenv("SCAFCTL_REGISTRY_USERNAME", "testuser")
	t.Setenv("SCAFCTL_REGISTRY_PASSWORD", "testpass")

	store, err := NewCredentialStore(logr.Discard())
	require.NoError(t, err)

	cred := store.credentialFromEnv()
	assert.Equal(t, "testuser", cred.Username)
	assert.Equal(t, "testpass", cred.Password)
}

func TestCredentialFromAuthEntry_IdentityToken(t *testing.T) {
	store, err := NewCredentialStore(logr.Discard())
	require.NoError(t, err)

	entry := dockerAuthEntry{IdentityToken: "my-token"}
	cred, err := store.credentialFromAuthEntry(entry)
	require.NoError(t, err)
	assert.Equal(t, "my-token", cred.RefreshToken)
}

func TestCredentialFromAuthEntry_ExplicitUsernamePassword(t *testing.T) {
	store, err := NewCredentialStore(logr.Discard())
	require.NoError(t, err)

	entry := dockerAuthEntry{Username: "user", Password: "pass"}
	cred, err := store.credentialFromAuthEntry(entry)
	require.NoError(t, err)
	assert.Equal(t, "user", cred.Username)
	assert.Equal(t, "pass", cred.Password)
}

func TestCredentialFromAuthEntry_Base64Auth(t *testing.T) {
	store, err := NewCredentialStore(logr.Discard())
	require.NoError(t, err)

	encoded := base64.StdEncoding.EncodeToString([]byte("alice:secret"))
	entry := dockerAuthEntry{Auth: encoded}
	cred, err := store.credentialFromAuthEntry(entry)
	require.NoError(t, err)
	assert.Equal(t, "alice", cred.Username)
	assert.Equal(t, "secret", cred.Password)
}

func TestCredentialFromAuthEntry_InvalidBase64(t *testing.T) {
	store, err := NewCredentialStore(logr.Discard())
	require.NoError(t, err)

	entry := dockerAuthEntry{Auth: "!!!not-base64!!!"}
	_, err = store.credentialFromAuthEntry(entry)
	require.Error(t, err)
}

func TestCredentialFromAuthEntry_NoCredentials(t *testing.T) {
	store, err := NewCredentialStore(logr.Discard())
	require.NoError(t, err)

	entry := dockerAuthEntry{}
	_, err = store.credentialFromAuthEntry(entry)
	require.Error(t, err)
}

func TestCredentialStore_Credential_AnonymousWhenNoConfig(t *testing.T) {
	t.Setenv("SCAFCTL_REGISTRY_USERNAME", "")
	t.Setenv("SCAFCTL_REGISTRY_PASSWORD", "")

	// Point DOCKER_CONFIG to an empty temp dir so no real config is loaded
	emptyDir := t.TempDir()
	t.Setenv("DOCKER_CONFIG", emptyDir)

	// Create store directly with no config loaded
	store := &CredentialStore{
		configPath: "",
		config:     nil,
		logger:     logr.Discard(),
	}

	cred, err := store.Credential(context.Background(), "ghcr.io")
	require.NoError(t, err)
	assert.Empty(t, cred.Username)
}

func TestCredentialStore_Credential_FromEnv(t *testing.T) {
	t.Setenv("SCAFCTL_REGISTRY_USERNAME", "envuser")
	t.Setenv("SCAFCTL_REGISTRY_PASSWORD", "envpass")

	store, err := NewCredentialStore(logr.Discard())
	require.NoError(t, err)

	cred, err := store.Credential(context.Background(), "ghcr.io")
	require.NoError(t, err)
	assert.Equal(t, "envuser", cred.Username)
}

func TestCredentialStore_CredentialFunc(t *testing.T) {
	store, err := NewCredentialStore(logr.Discard())
	require.NoError(t, err)

	fn := store.CredentialFunc()
	assert.NotNil(t, fn)
}

func TestCredentialStore_Credential_StaticAuthEntry(t *testing.T) {
	t.Setenv("SCAFCTL_REGISTRY_USERNAME", "")
	t.Setenv("SCAFCTL_REGISTRY_PASSWORD", "")

	store := &CredentialStore{
		logger: logr.Discard(),
		config: &dockerConfig{
			Auths: map[string]dockerAuthEntry{
				"ghcr.io": {Username: "staticuser", Password: "staticpass"},
			},
		},
	}

	cred, err := store.Credential(context.Background(), "ghcr.io")
	require.NoError(t, err)
	assert.Equal(t, "staticuser", cred.Username)
	assert.Equal(t, "staticpass", cred.Password)
}

func TestCredentialStore_Credential_StaticAuthEntry_WithScheme(t *testing.T) {
	t.Setenv("SCAFCTL_REGISTRY_USERNAME", "")
	t.Setenv("SCAFCTL_REGISTRY_PASSWORD", "")

	store := &CredentialStore{
		logger: logr.Discard(),
		config: &dockerConfig{
			Auths: map[string]dockerAuthEntry{
				"https://myregistry.example.com": {Username: "schemeuser", Password: "schemepass"},
			},
		},
	}

	cred, err := store.Credential(context.Background(), "myregistry.example.com")
	require.NoError(t, err)
	assert.Equal(t, "schemeuser", cred.Username)
}

func TestCredentialStore_Credential_NotFound(t *testing.T) {
	t.Setenv("SCAFCTL_REGISTRY_USERNAME", "")
	t.Setenv("SCAFCTL_REGISTRY_PASSWORD", "")

	store := &CredentialStore{
		logger: logr.Discard(),
		config: &dockerConfig{
			Auths: map[string]dockerAuthEntry{},
		},
	}

	cred, err := store.Credential(context.Background(), "notshareable.example.com")
	require.NoError(t, err)
	assert.Empty(t, cred.Username)
}

func TestCredentialStore_Credential_FallbackToNativeStore(t *testing.T) {
	t.Setenv("SCAFCTL_REGISTRY_USERNAME", "")
	t.Setenv("SCAFCTL_REGISTRY_PASSWORD", "")

	// Set up native credential store with a credential
	nativeStore := NewNativeCredentialStoreWithPath(filepath.Join(t.TempDir(), "registries.json"))
	require.NoError(t, nativeStore.SetCredential("ghcr.io", "nativeuser", "nativepass", ""))

	store := &CredentialStore{
		logger:      logr.Discard(),
		nativeStore: nativeStore,
		config: &dockerConfig{
			Auths: map[string]dockerAuthEntry{},
		},
	}

	cred, err := store.Credential(context.Background(), "ghcr.io")
	require.NoError(t, err)
	assert.Equal(t, "nativeuser", cred.Username)
	assert.Equal(t, "nativepass", cred.Password)
}

func TestCredentialStore_Credential_DockerAuthTakesPriority(t *testing.T) {
	t.Setenv("SCAFCTL_REGISTRY_USERNAME", "")
	t.Setenv("SCAFCTL_REGISTRY_PASSWORD", "")

	// Set up native credential store
	nativeStore := NewNativeCredentialStoreWithPath(filepath.Join(t.TempDir(), "registries.json"))
	require.NoError(t, nativeStore.SetCredential("ghcr.io", "nativeuser", "nativepass", ""))

	store := &CredentialStore{
		logger:      logr.Discard(),
		nativeStore: nativeStore,
		config: &dockerConfig{
			Auths: map[string]dockerAuthEntry{
				"ghcr.io": {Username: "dockeruser", Password: "dockerpass"},
			},
		},
	}

	// Docker auth should take priority over native store
	cred, err := store.Credential(context.Background(), "ghcr.io")
	require.NoError(t, err)
	assert.Equal(t, "dockeruser", cred.Username)
	assert.Equal(t, "dockerpass", cred.Password)
}

func TestCredentialStore_Credential_NativeStoreFallbackWhenNoDockerConfig(t *testing.T) {
	t.Setenv("SCAFCTL_REGISTRY_USERNAME", "")
	t.Setenv("SCAFCTL_REGISTRY_PASSWORD", "")

	// Set up native credential store
	nativeStore := NewNativeCredentialStoreWithPath(filepath.Join(t.TempDir(), "registries.json"))
	require.NoError(t, nativeStore.SetCredential("ghcr.io", "nativeuser", "nativepass", ""))

	// No Docker config at all
	store := &CredentialStore{
		logger:      logr.Discard(),
		nativeStore: nativeStore,
		config:      nil,
	}

	cred, err := store.Credential(context.Background(), "ghcr.io")
	require.NoError(t, err)
	assert.Equal(t, "nativeuser", cred.Username)
	assert.Equal(t, "nativepass", cred.Password)
}

func TestFindDockerConfig_DockerConfigEnv(t *testing.T) {
	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "config.json")
	require.NoError(t, os.WriteFile(configPath, []byte(`{}`), 0o600))
	t.Setenv("DOCKER_CONFIG", tmpDir)

	result := findDockerConfig()
	assert.Equal(t, configPath, result)
}

func TestFindDockerConfig_DockerConfigEnv_MissingFile(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("DOCKER_CONFIG", tmpDir)
	// No config.json in the dir, so should fall through to other paths.
	result := findDockerConfig()
	// Result may or may not be empty depending on machine state; just ensure no panic.
	_ = result
}

func TestFindDockerConfig_XDGRuntimeDir(t *testing.T) {
	tmpDir := t.TempDir()
	// Clear DOCKER_CONFIG to ensure we fall through to XDG check
	t.Setenv("DOCKER_CONFIG", "")
	// Create the podman auth file
	podmanDir := tmpDir + "/containers"
	require.NoError(t, os.MkdirAll(podmanDir, 0o700))
	authPath := podmanDir + "/auth.json"
	require.NoError(t, os.WriteFile(authPath, []byte(`{}`), 0o600))
	t.Setenv("XDG_RUNTIME_DIR", tmpDir)

	result := findDockerConfig()
	// The result depends on whether ~/.docker/config.json exists; if it does,
	// that takes precedence. We just verify no panic.
	_ = result
}

func TestCredentialStore_CredentialWithSource(t *testing.T) {
	t.Run("env var source", func(t *testing.T) {
		t.Setenv("SCAFCTL_REGISTRY_USERNAME", "envuser")
		t.Setenv("SCAFCTL_REGISTRY_PASSWORD", "envpass")

		store, err := NewCredentialStore(logr.Discard())
		require.NoError(t, err)

		cred, source, err := store.CredentialWithSource(context.Background(), "ghcr.io")
		require.NoError(t, err)
		assert.Equal(t, "envuser", cred.Username)
		assert.Equal(t, "environment variable", source)
	})

	t.Run("static auth source", func(t *testing.T) {
		t.Setenv("SCAFCTL_REGISTRY_USERNAME", "")
		t.Setenv("SCAFCTL_REGISTRY_PASSWORD", "")

		store := &CredentialStore{
			logger: logr.Discard(),
			config: &dockerConfig{
				Auths: map[string]dockerAuthEntry{
					"ghcr.io": {Username: "staticuser", Password: "staticpass"},
				},
			},
		}

		cred, source, err := store.CredentialWithSource(context.Background(), "ghcr.io")
		require.NoError(t, err)
		assert.Equal(t, "staticuser", cred.Username)
		assert.Equal(t, "docker config static auth", source)
	})

	t.Run("anonymous returns empty source", func(t *testing.T) {
		t.Setenv("SCAFCTL_REGISTRY_USERNAME", "")
		t.Setenv("SCAFCTL_REGISTRY_PASSWORD", "")

		store := &CredentialStore{
			logger: logr.Discard(),
			config: &dockerConfig{
				Auths: map[string]dockerAuthEntry{},
			},
		}

		cred, source, err := store.CredentialWithSource(context.Background(), "unknown.io")
		require.NoError(t, err)
		assert.Empty(t, cred.Username)
		assert.Empty(t, source)
	})
}

func TestNewCredentialStore_BinaryNameAndContext(t *testing.T) {
	zkeyring.MockInit()
	t.Cleanup(func() { zkeyring.MockInit() })

	fakeHome := t.TempDir()
	kcDir := filepath.Join(fakeHome, "Library", "Keychains")
	require.NoError(t, os.MkdirAll(kcDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(kcDir, "login.keychain-db"), []byte{}, 0o600))
	t.Setenv("SCAFCTL_REGISTRY_USERNAME", "")
	t.Setenv("SCAFCTL_REGISTRY_PASSWORD", "")
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	t.Setenv("HOME", fakeHome)
	t.Setenv("USERPROFILE", fakeHome)
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())

	t.Run("NewCredentialStoreFromContext reuses context secrets.Store and binaryName", func(t *testing.T) {
		cfgHome := t.TempDir()
		dataHome := t.TempDir()
		t.Setenv("XDG_CONFIG_HOME", cfgHome)
		t.Setenv("XDG_DATA_HOME", dataHome)

		mockStore := secrets.NewMockStore()
		ctx := secrets.WithStore(context.Background(), mockStore)
		ctx = settings.IntoContext(ctx, &settings.Run{BinaryName: "mycli"})

		ns, err := ResolveNativeCredentialStoreForWrite(ctx, "mycli")
		require.NoError(t, err)
		require.NoError(t, ns.SetCredential("ghcr.io", "embed-user", "embed-token", ""))

		cs, err := NewCredentialStoreFromContext(ctx, logr.Discard())
		require.NoError(t, err)

		cred, source, err := cs.CredentialWithSource(ctx, "ghcr.io")
		require.NoError(t, err)
		assert.Equal(t, "embed-user", cred.Username)
		assert.Equal(t, "embed-token", cred.Password)
		assert.Equal(t, "native credential store", source)
	})

	t.Run("NewCredentialStoreReadOnly scopes registries.json and secrets to binaryName without mutating AppName", func(t *testing.T) {
		cfgHome := t.TempDir()
		dataHome := t.TempDir()
		t.Setenv("XDG_CONFIG_HOME", cfgHome)
		t.Setenv("XDG_DATA_HOME", dataHome)

		origApp := paths.AppName()
		t.Setenv("MYCLI_REQUIRE_SECURE_KEYRING", "false")
		ss, err := secrets.New(secrets.WithBinaryName("mycli"))
		require.NoError(t, err)
		ns := NewNativeCredentialStoreFor("mycli", ss)
		require.NoError(t, ns.SetCredential("quay.io", "ro-user", "ro-pass", ""))

		cs, err := NewCredentialStoreReadOnly(logr.Discard(), "mycli")
		require.NoError(t, err)
		assert.Equal(t, origApp, paths.AppName())

		cred, err := cs.Credential(context.Background(), "quay.io")
		require.NoError(t, err)
		assert.Equal(t, "ro-user", cred.Username)
		assert.Equal(t, "ro-pass", cred.Password)
	})

	t.Run("NewCredentialStoreFromContext fallback opens read-only without creating secrets dir", func(t *testing.T) {
		cfgHome := t.TempDir()
		dataHome := t.TempDir()
		t.Setenv("XDG_CONFIG_HOME", cfgHome)
		t.Setenv("XDG_DATA_HOME", dataHome)

		ctx := paths.WithAppName(context.Background(), "freshcli")
		cs, err := NewCredentialStoreFromContext(ctx, logr.Discard())
		require.NoError(t, err)
		require.NotNil(t, cs)

		_, statErr := os.Stat(filepath.Join(dataHome, "freshcli", "secrets"))
		assert.True(t, os.IsNotExist(statErr), "read-only fallback must not create secrets directory")
	})

	t.Run("ChainBuilder and Select*RemoteCatalogsWithContext wire context secrets.Store and binaryName", func(t *testing.T) {
		cfgHome := t.TempDir()
		dataHome := t.TempDir()
		t.Setenv("XDG_CONFIG_HOME", cfgHome)
		t.Setenv("XDG_DATA_HOME", dataHome)

		mockStore := secrets.NewMockStore()
		ctx := secrets.WithStore(context.Background(), mockStore)
		ctx = settings.IntoContext(ctx, &settings.Run{BinaryName: "mycli"})

		ns, err := ResolveNativeCredentialStoreForWrite(ctx, "mycli")
		require.NoError(t, err)
		require.NoError(t, ns.SetCredential("ghcr.io", "chain-user", "chain-token", ""))

		appCfg := &config.Config{
			Settings: config.Settings{DisableOfficialCatalog: true},
			Catalogs: []config.CatalogConfig{
				{Name: "corp", Type: config.CatalogTypeOCI, URL: "oci://ghcr.io/example/catalog"},
			},
		}

		remotes, err := buildConfiguredRemoteCatalogs(ctx, true, appCfg, nil, logr.Discard(), nil, true, false, "mycli", nil)
		require.NoError(t, err)
		require.Len(t, remotes, 1)
		require.NotNil(t, remotes[0].catalog.client)
		require.NotNil(t, remotes[0].catalog.client.Credential)
		cred, err := remotes[0].catalog.client.Credential(ctx, "ghcr.io")
		require.NoError(t, err)
		assert.Equal(t, "chain-user", cred.Username)
		assert.Equal(t, "chain-token", cred.Password)

		solRemotes := SelectSolutionRemoteCatalogsWithContext(ctx, appCfg, "all", nil, logr.Discard())
		require.Len(t, solRemotes, 1)
		solCred, err := solRemotes[0].client.Credential(ctx, "ghcr.io")
		require.NoError(t, err)
		assert.Equal(t, "chain-token", solCred.Password)

		plugRemotes, excluded := SelectPluginRemoteCatalogsWithContext(ctx, appCfg, "all", nil, logr.Discard())
		assert.False(t, excluded)
		require.Len(t, plugRemotes, 1)
		plugRemoteCat, ok := plugRemotes[0].(*RemoteCatalog)
		require.True(t, ok)
		plugCred, err := plugRemoteCat.client.Credential(ctx, "ghcr.io")
		require.NoError(t, err)
		assert.Equal(t, "chain-token", plugCred.Password)
	})

	t.Run("read-only chain with writable context secrets.Store preserves corrupt encrypted secret file", func(t *testing.T) {
		cfgHome := t.TempDir()
		dataHome := t.TempDir()
		secretsDir := filepath.Join(dataHome, "mycli", "secrets")
		t.Setenv("XDG_CONFIG_HOME", cfgHome)
		t.Setenv("XDG_DATA_HOME", dataHome)
		t.Setenv("MYCLI_SECRET_KEY", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{1}, 32)))
		t.Setenv("MYCLI_REQUIRE_SECURE_KEYRING", "false")

		writableStore, err := secrets.New(
			secrets.WithBinaryName("mycli"),
			secrets.WithSecretsDir(secretsDir),
		)
		require.NoError(t, err)

		ctx := secrets.WithStore(context.Background(), writableStore)
		ctx = settings.IntoContext(ctx, &settings.Run{BinaryName: "mycli"})

		ns, err := ResolveNativeCredentialStoreForWrite(ctx, "mycli")
		require.NoError(t, err)
		require.NoError(t, ns.SetCredential("ghcr.io", "ro-user", "ro-secret", ""))

		corruptPath := filepath.Join(secretsDir, "native-reg-ghcr.io.enc")
		require.NoError(t, os.WriteFile(corruptPath, []byte("corrupt-ciphertext"), 0o600))

		appCfg := &config.Config{
			Settings: config.Settings{DisableOfficialCatalog: true},
			Catalogs: []config.CatalogConfig{
				{Name: "corp", Type: config.CatalogTypeOCI, URL: "oci://ghcr.io/example/catalog"},
			},
		}

		chain, err := BuildCatalogChain(
			appCfg,
			nil,
			logr.Discard(),
			WithChainContext(ctx),
			WithReadOnlyChain("mycli"),
		)
		require.NoError(t, err)
		require.NotNil(t, chain)

		remotes, err := buildConfiguredRemoteCatalogs(ctx, true, appCfg, nil, logr.Discard(), nil, true, true, "mycli", nil)
		require.NoError(t, err)
		require.Len(t, remotes, 1)
		cred, err := remotes[0].catalog.client.Credential(ctx, "ghcr.io")
		require.NoError(t, err)
		assert.Empty(t, cred.Username)
		assert.Empty(t, cred.Password)

		_, statErr := os.Stat(corruptPath)
		assert.NoError(t, statErr, "read-only credential lookup must not delete corrupt encrypted secret file")

		// Direct NewCredentialStoreFromContext also uses a non-mutating view.
		csFromCtx, err := NewCredentialStoreFromContext(ctx, logr.Discard())
		require.NoError(t, err)
		cred2, err := csFromCtx.Credential(ctx, "ghcr.io")
		require.NoError(t, err)
		assert.Empty(t, cred2.Password)
		_, statErrAfter := os.Stat(corruptPath)
		assert.NoError(t, statErrAfter, "NewCredentialStoreFromContext lookup must not delete corrupt encrypted secret file")
	})

	t.Run("WithChainBinaryName ignores mismatched auto-scoped context store and reads target binary secrets", func(t *testing.T) {
		cfgHome := t.TempDir()
		dataHome := t.TempDir()
		t.Setenv("XDG_CONFIG_HOME", cfgHome)
		t.Setenv("XDG_DATA_HOME", dataHome)
		t.Setenv("SCAFCTL_SECRET_KEY", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{1}, 32)))
		t.Setenv("SCAFCTL_REQUIRE_SECURE_KEYRING", "false")
		t.Setenv("MYCLI_SECRET_KEY", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{2}, 32)))
		t.Setenv("MYCLI_REQUIRE_SECURE_KEYRING", "false")

		scafctlAuto, err := secrets.New(
			secrets.WithBinaryName("scafctl"),
			secrets.WithOrphanCleanup(true),
			secrets.WithAutoScoped(true),
		)
		require.NoError(t, err)
		scafctlNS := NewNativeCredentialStoreFor("scafctl", scafctlAuto)
		require.NoError(t, scafctlNS.SetCredential("ghcr.io", "scafctl-user", "wrong-scafctl-secret", ""))

		mycliNS, err := ResolveNativeCredentialStoreForWrite(context.Background(), "mycli")
		require.NoError(t, err)
		require.NoError(t, mycliNS.SetCredential("ghcr.io", "mycli-user", "mycli-encrypted-secret", ""))

		ctx := settings.IntoContext(context.Background(), &settings.Run{BinaryName: "scafctl"})
		ctx = secrets.WithStore(ctx, scafctlAuto)

		appCfg := &config.Config{
			Settings: config.Settings{DisableOfficialCatalog: true},
			Catalogs: []config.CatalogConfig{
				{Name: "corp", Type: config.CatalogTypeOCI, URL: "oci://ghcr.io/example/catalog"},
			},
		}

		remotes, err := buildConfiguredRemoteCatalogs(ctx, true, appCfg, nil, logr.Discard(), nil, true, true, "mycli", nil)
		require.NoError(t, err)
		require.Len(t, remotes, 1)
		cred, err := remotes[0].catalog.client.Credential(ctx, "ghcr.io")
		require.NoError(t, err)
		assert.Equal(t, "mycli-user", cred.Username)
		assert.Equal(t, "mycli-encrypted-secret", cred.Password)
	})
}

func TestListDockerConfigEntries(t *testing.T) {
	t.Run("parses DOCKER_CONFIG auths, identityToken, credHelpers, and deduplicates normalized hosts without leaking secrets", func(t *testing.T) {
		tmpDir := t.TempDir()
		t.Setenv("DOCKER_CONFIG", tmpDir)
		t.Setenv("HOME", t.TempDir())
		t.Setenv("XDG_RUNTIME_DIR", t.TempDir())

		const (
			secretPass   = "super-secret-password-123"
			schemePass   = "scheme-secret-password-456"
			explicitPass = "explicit-secret-password-789"
			idToken      = "eyJhbGciOiJSUzI1NiJ9.secret-identity-token"
		)
		inlineAuth := base64.StdEncoding.EncodeToString([]byte("alice:" + secretPass))
		schemeAuth := base64.StdEncoding.EncodeToString([]byte("bob:" + schemePass))

		configJSON := `{
			"credHelpers": {
				"helper.example.com": "nonexistent-helper-must-not-exec",
				"https://ghcr.io": "ignored-scheme-alias-helper",
				"empty-helper.example.com": ""
			},
			"auths": {
				"ghcr.io": { "auth": "` + inlineAuth + `" },
				"https://ghcr.io": { "auth": "` + schemeAuth + `" },
				"https://scheme-only.example.com": { "auth": "` + schemeAuth + `" },
				"explicit.example.com": { "username": "carol", "password": "` + explicitPass + `" },
				"token.example.com": { "identitytoken": "` + idToken + `" },
				"https://index.docker.io/v1/": { "auth": "` + inlineAuth + `" },
				"helper.example.com": { "auth": "` + inlineAuth + `" }
			}
		}`
		configPath := filepath.Join(tmpDir, "config.json")
		require.NoError(t, os.WriteFile(configPath, []byte(configJSON), 0o600))

		entries, err := ListDockerConfigEntries()
		require.NoError(t, err)

		byHost := make(map[string]DockerCredentialEntry, len(entries))
		for _, e := range entries {
			byHost[e.Host] = e
			assert.Equal(t, configPath, e.SourcePath)
			src := e.FormatSource()
			for _, secret := range []string{secretPass, schemePass, explicitPass, idToken, inlineAuth, schemeAuth} {
				assert.NotContains(t, e.Username, secret)
				assert.NotContains(t, e.HelperName, secret)
				assert.NotContains(t, src, secret)
			}
		}

		// Entries are sorted deterministically by normalized host.
		require.Len(t, entries, 6)
		assert.Equal(t, []string{
			"explicit.example.com",
			"ghcr.io",
			"helper.example.com",
			"https://index.docker.io/v1/",
			"scheme-only.example.com",
			"token.example.com",
		}, []string{
			entries[0].Host,
			entries[1].Host,
			entries[2].Host,
			entries[3].Host,
			entries[4].Host,
			entries[5].Host,
		})

		// Exact normalized key "ghcr.io" wins over "https://ghcr.io" and is NOT
		// shadowed by an unconsulted credHelpers["https://ghcr.io"] alias.
		assert.Equal(t, DockerAuthMechanismAuths, byHost["ghcr.io"].Mechanism)
		assert.Equal(t, "alice", byHost["ghcr.io"].Username)
		assert.Contains(t, byHost["ghcr.io"].FormatSource(), "docker auths")

		// Scheme-prefixed auths entry is normalized to scheme-stripped host.
		assert.Equal(t, DockerAuthMechanismAuths, byHost["scheme-only.example.com"].Mechanism)
		assert.Equal(t, "bob", byHost["scheme-only.example.com"].Username)

		// Explicit username/password decoded without leaking password.
		assert.Equal(t, DockerAuthMechanismAuths, byHost["explicit.example.com"].Mechanism)
		assert.Equal(t, "carol", byHost["explicit.example.com"].Username)

		// IdentityToken reported as auths with no token leaked.
		assert.Equal(t, DockerAuthMechanismAuths, byHost["token.example.com"].Mechanism)
		assert.Empty(t, byHost["token.example.com"].Username)

		// Docker Hub canonical key preserved.
		assert.Equal(t, DockerAuthMechanismAuths, byHost["https://index.docker.io/v1/"].Mechanism)
		assert.Equal(t, "alice", byHost["https://index.docker.io/v1/"].Username)

		// Exact credHelpers entry takes precedence over auths for the same host.
		assert.Equal(t, DockerAuthMechanismCredHelper, byHost["helper.example.com"].Mechanism)
		assert.Equal(t, "nonexistent-helper-must-not-exec", byHost["helper.example.com"].HelperName)
		assert.Contains(t, byHost["helper.example.com"].FormatSource(), "docker credHelper: nonexistent-helper-must-not-exec")

		// CredentialStore methods match package-level helper.
		cs := NewCredentialStoreMetadataOnly(logr.Discard(), "mycli")
		assert.Equal(t, configPath, cs.ConfigPath())
		csEntries, err := cs.ListDockerConfigEntries()
		require.NoError(t, err)
		assert.Equal(t, entries, csEntries)
	})

	t.Run("credsStore applies to empty and inline auths entries matching runtime precedence while credHelpers wins", func(t *testing.T) {
		tmpDir := t.TempDir()
		t.Setenv("DOCKER_CONFIG", tmpDir)
		t.Setenv("HOME", t.TempDir())
		t.Setenv("XDG_RUNTIME_DIR", t.TempDir())

		inlineAuth := base64.StdEncoding.EncodeToString([]byte("alice:inline-secret"))
		configJSON := `{
			"credsStore": "osxkeychain",
			"credHelpers": {
				"helper.example.com": "desktop"
			},
			"auths": {
				"desktop.example.com": {},
				"ghcr.io": { "auth": "` + inlineAuth + `" },
				"https://index.docker.io/v1/": {},
				"helper.example.com": {}
			}
		}`
		require.NoError(t, os.WriteFile(filepath.Join(tmpDir, "config.json"), []byte(configJSON), 0o600))

		entries, err := ListDockerConfigEntries()
		require.NoError(t, err)
		require.Len(t, entries, 4)

		byHost := make(map[string]DockerCredentialEntry, len(entries))
		for _, e := range entries {
			byHost[e.Host] = e
			assert.NotContains(t, e.Username, "inline-secret")
		}

		assert.Equal(t, DockerAuthMechanismCredsStore, byHost["desktop.example.com"].Mechanism)
		assert.Equal(t, "osxkeychain", byHost["desktop.example.com"].HelperName)
		assert.Contains(t, byHost["desktop.example.com"].FormatSource(), "docker credsStore: osxkeychain")

		// credsStore takes precedence over inline auths in CredentialWithSource.
		assert.Equal(t, DockerAuthMechanismCredsStore, byHost["ghcr.io"].Mechanism)
		assert.Equal(t, "osxkeychain", byHost["ghcr.io"].HelperName)
		assert.Empty(t, byHost["ghcr.io"].Username)

		assert.Equal(t, DockerAuthMechanismCredsStore, byHost["https://index.docker.io/v1/"].Mechanism)
		assert.Equal(t, DockerAuthMechanismCredHelper, byHost["helper.example.com"].Mechanism)
		assert.Equal(t, "desktop", byHost["helper.example.com"].HelperName)
	})

	t.Run("skips empty and malformed auths entries when credsStore is absent", func(t *testing.T) {
		tmpDir := t.TempDir()
		t.Setenv("DOCKER_CONFIG", tmpDir)
		t.Setenv("HOME", t.TempDir())
		t.Setenv("XDG_RUNTIME_DIR", t.TempDir())

		noColon := base64.StdEncoding.EncodeToString([]byte("nocolon"))
		configJSON := `{
			"auths": {
				"empty.example.com": {},
				"invalid-b64.example.com": { "auth": "!!!bad!!!" },
				"no-colon.example.com": { "auth": "` + noColon + `" },
				"user-only.example.com": { "username": "onlyuser" }
			}
		}`
		require.NoError(t, os.WriteFile(filepath.Join(tmpDir, "config.json"), []byte(configJSON), 0o600))

		entries, err := ListDockerConfigEntries()
		require.NoError(t, err)
		assert.Empty(t, entries)
	})

	t.Run("accepts base64 colon auth consistently with runtime without falling through to https alias or native store", func(t *testing.T) {
		tmpDir := t.TempDir()
		cfgHome := t.TempDir()
		t.Setenv("DOCKER_CONFIG", tmpDir)
		t.Setenv("HOME", t.TempDir())
		t.Setenv("XDG_CONFIG_HOME", cfgHome)
		t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
		t.Setenv("SCAFCTL_REGISTRY_USERNAME", "")
		t.Setenv("SCAFCTL_REGISTRY_PASSWORD", "")

		emptyColon := base64.StdEncoding.EncodeToString([]byte(":"))
		fallbackAuth := base64.StdEncoding.EncodeToString([]byte("fallbackuser:fallbackpass"))
		configPath := filepath.Join(tmpDir, "config.json")
		require.NoError(t, os.WriteFile(configPath, []byte(`{
			"auths": {
				"ghcr.io": { "auth": "`+emptyColon+`" },
				"https://ghcr.io": { "auth": "`+fallbackAuth+`" }
			}
		}`), 0o600))

		ns := NewNativeCredentialStoreFor("mycli", nil)
		require.NoError(t, ns.SetCredential("ghcr.io", "nativeuser", "nativepass", ""))

		cs := NewCredentialStoreMetadataOnly(logr.Discard(), "mycli")
		assert.Equal(t, "docker auths ("+configPath+")", cs.DescribeCredentialSource("ghcr.io"))

		entries, err := cs.ListDockerConfigEntries()
		require.NoError(t, err)
		require.Len(t, entries, 1)
		assert.Equal(t, "ghcr.io", entries[0].Host)
		assert.Equal(t, DockerAuthMechanismAuths, entries[0].Mechanism)
		assert.Empty(t, entries[0].Username)
	})

	t.Run("discovers Podman auth.json under XDG_RUNTIME_DIR and HOME", func(t *testing.T) {
		fakeHome := t.TempDir()
		runtimeDir := t.TempDir()
		t.Setenv("DOCKER_CONFIG", "")
		t.Setenv("HOME", fakeHome)
		t.Setenv("USERPROFILE", fakeHome)
		t.Setenv("XDG_RUNTIME_DIR", runtimeDir)

		encoded := base64.StdEncoding.EncodeToString([]byte("poduser:podsecret"))
		podmanDir := filepath.Join(runtimeDir, "containers")
		require.NoError(t, os.MkdirAll(podmanDir, 0o700))
		runtimeAuthPath := filepath.Join(podmanDir, "auth.json")
		require.NoError(t, os.WriteFile(runtimeAuthPath, []byte(`{"auths":{"quay.io":{"auth":"`+encoded+`"}}}`), 0o600))

		entries, err := ListDockerConfigEntries()
		require.NoError(t, err)
		require.Len(t, entries, 1)
		assert.Equal(t, "quay.io", entries[0].Host)
		assert.Equal(t, "poduser", entries[0].Username)
		assert.Equal(t, runtimeAuthPath, entries[0].SourcePath)
		assert.Equal(t, "podman auths ("+runtimeAuthPath+")", entries[0].FormatSource())

		// Remove runtime auth.json and verify ~/.config/containers/auth.json with ~ shortening.
		require.NoError(t, os.Remove(runtimeAuthPath))
		homePodmanDir := filepath.Join(fakeHome, ".config", "containers")
		require.NoError(t, os.MkdirAll(homePodmanDir, 0o700))
		homeAuthPath := filepath.Join(homePodmanDir, "auth.json")
		require.NoError(t, os.WriteFile(homeAuthPath, []byte(`{"auths":{"ghcr.io":{"auth":"`+encoded+`"}}}`), 0o600))

		homeEntries, err := ListDockerConfigEntries()
		require.NoError(t, err)
		require.Len(t, homeEntries, 1)
		assert.Equal(t, "ghcr.io", homeEntries[0].Host)
		assert.Equal(t, homeAuthPath, homeEntries[0].SourcePath)
		assert.Equal(t, "podman auths (~"+string(filepath.Separator)+filepath.Join(".config", "containers", "auth.json")+")", homeEntries[0].FormatSource())
	})

	t.Run("returns error for malformed JSON config and nil for nil store", func(t *testing.T) {
		tmpDir := t.TempDir()
		t.Setenv("DOCKER_CONFIG", tmpDir)
		require.NoError(t, os.WriteFile(filepath.Join(tmpDir, "config.json"), []byte(`{invalid-json`), 0o600))

		_, err := ListDockerConfigEntries()
		require.Error(t, err)

		cs := NewCredentialStoreMetadataOnly(logr.Discard(), "mycli")
		_, csErr := cs.ListDockerConfigEntries()
		require.Error(t, csErr)

		var nilStore *CredentialStore
		assert.Empty(t, nilStore.ConfigPath())
		nilEntries, nilErr := nilStore.ListDockerConfigEntries()
		require.NoError(t, nilErr)
		assert.Nil(t, nilEntries)
		assert.Equal(t, "anonymous", nilStore.DescribeCredentialSource("ghcr.io"))

		emptyStore := &CredentialStore{logger: logr.Discard()}
		assert.Empty(t, emptyStore.ConfigPath())
		emptyEntries, emptyErr := emptyStore.ListDockerConfigEntries()
		require.NoError(t, emptyErr)
		assert.Nil(t, emptyEntries)
	})

	t.Run("returns nil without error when no container config file exists", func(t *testing.T) {
		fakeHome := t.TempDir()
		t.Setenv("DOCKER_CONFIG", t.TempDir())
		t.Setenv("HOME", fakeHome)
		t.Setenv("USERPROFILE", fakeHome)
		t.Setenv("XDG_RUNTIME_DIR", t.TempDir())

		if findDockerConfig() != "" {
			t.Skip("host has system-level /run/containers/<uid>/auth.json")
		}
		entries, err := ListDockerConfigEntries()
		require.NoError(t, err)
		assert.Nil(t, entries)

		cs := NewCredentialStoreMetadataOnly(logr.Discard(), "mycli")
		assert.Empty(t, cs.ConfigPath())
		csEntries, csErr := cs.ListDockerConfigEntries()
		require.NoError(t, csErr)
		assert.Nil(t, csEntries)
	})
}

func TestCredentialStore_DescribeCredentialSource_Precedence(t *testing.T) {
	fakeHome := t.TempDir()
	cfgHome := t.TempDir()
	t.Setenv("HOME", fakeHome)
	t.Setenv("USERPROFILE", fakeHome)
	t.Setenv("XDG_CONFIG_HOME", cfgHome)
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	t.Setenv("SCAFCTL_REGISTRY_USERNAME", "")
	t.Setenv("SCAFCTL_REGISTRY_PASSWORD", "")

	// Seed a native credential for ghcr.io under custom binary name "mycli".
	ns := NewNativeCredentialStoreFor("mycli", nil)
	require.NoError(t, ns.SetCredential("ghcr.io", "nativeuser", "native-secret-xyz", ""))

	dockerDir := filepath.Join(fakeHome, ".docker")
	require.NoError(t, os.MkdirAll(dockerDir, 0o700))
	dockerPath := filepath.Join(dockerDir, "config.json")
	t.Setenv("DOCKER_CONFIG", "")

	t.Run("env beats credHelpers, credsStore, auths, and native store", func(t *testing.T) {
		t.Setenv("SCAFCTL_REGISTRY_USERNAME", "envuser")
		t.Setenv("SCAFCTL_REGISTRY_PASSWORD", "env-secret-abc")
		require.NoError(t, os.WriteFile(dockerPath, []byte(`{"credHelpers":{"ghcr.io":"desktop"},"credsStore":"osxkeychain"}`), 0o600))

		cs := NewCredentialStoreMetadataOnly(logr.Discard(), "mycli")
		src := cs.DescribeCredentialSource("ghcr.io")
		assert.Equal(t, "environment variable (SCAFCTL_REGISTRY_*)", src)
		assert.NotContains(t, src, "env-secret-abc")
	})

	t.Run("credHelpers beats credsStore, auths, and native store without executing helper and notes fallback", func(t *testing.T) {
		require.NoError(t, os.WriteFile(dockerPath, []byte(`{"credHelpers":{"ghcr.io":"nonexistent-helper"},"credsStore":"osxkeychain"}`), 0o600))

		shortPath := "~" + string(filepath.Separator) + filepath.Join(".docker", "config.json")
		cs := NewCredentialStoreMetadataOnly(logr.Discard(), "mycli")
		src := cs.DescribeCredentialSource("ghcr.io")
		assert.Equal(t, "docker credHelper: nonexistent-helper ("+shortPath+") (unverified; fallback: docker credsStore: osxkeychain ("+shortPath+"))", src)

		// Without credsStore, credHelpers notes native store fallback.
		require.NoError(t, os.WriteFile(dockerPath, []byte(`{"credHelpers":{"ghcr.io":"nonexistent-helper"}}`), 0o600))
		csNoStore := NewCredentialStoreMetadataOnly(logr.Discard(), "mycli")
		assert.Equal(t, "docker credHelper: nonexistent-helper ("+shortPath+") (unverified; fallback: native store)", csNoStore.DescribeCredentialSource("ghcr.io"))
	})

	t.Run("credsStore applies even when auths and credHelpers are empty and notes static fallback when present", func(t *testing.T) {
		shortPath := "~" + string(filepath.Separator) + filepath.Join(".docker", "config.json")
		require.NoError(t, os.WriteFile(dockerPath, []byte(`{"credsStore":"osxkeychain"}`), 0o600))

		cs := NewCredentialStoreMetadataOnly(logr.Discard(), "mycli")
		assert.Equal(t, "docker credsStore: osxkeychain ("+shortPath+") (unverified)", cs.DescribeCredentialSource("quay.io"))
		assert.Equal(t, "docker credsStore: osxkeychain ("+shortPath+") (unverified; fallback: native store)", cs.DescribeCredentialSource("ghcr.io"))
	})

	t.Run("auths bare host and https-prefixed host beat native store", func(t *testing.T) {
		encoded := base64.StdEncoding.EncodeToString([]byte("u:inline-secret"))
		require.NoError(t, os.WriteFile(dockerPath, []byte(`{"auths":{"ghcr.io":{"auth":"`+encoded+`"},"https://scheme.example.com":{"auth":"`+encoded+`"}}}`), 0o600))

		cs := NewCredentialStoreMetadataOnly(logr.Discard(), "mycli")
		assert.Equal(t, "docker auths (~"+string(filepath.Separator)+filepath.Join(".docker", "config.json")+")", cs.DescribeCredentialSource("ghcr.io"))
		assert.Equal(t, "docker auths (~"+string(filepath.Separator)+filepath.Join(".docker", "config.json")+")", cs.DescribeCredentialSource("scheme.example.com"))
	})

	t.Run("empty auths without credsStore falls back to native store and anonymous", func(t *testing.T) {
		require.NoError(t, os.WriteFile(dockerPath, []byte(`{"auths":{"ghcr.io":{}}}`), 0o600))

		cs := NewCredentialStoreMetadataOnly(logr.Discard(), "mycli")
		assert.Equal(t, "native store", cs.DescribeCredentialSource("ghcr.io"))
		assert.Equal(t, "anonymous", cs.DescribeCredentialSource("unknown.example.com"))

		// Different binary name does not see mycli's native store.
		otherCS := NewCredentialStoreMetadataOnly(logr.Discard(), "othercli")
		assert.Equal(t, "anonymous", otherCS.DescribeCredentialSource("ghcr.io"))
	})
}

func BenchmarkListDockerConfigEntries(b *testing.B) {
	tmpDir := b.TempDir()
	b.Setenv("DOCKER_CONFIG", tmpDir)
	encoded := base64.StdEncoding.EncodeToString([]byte("alice:secret"))
	configJSON := `{"credsStore":"osxkeychain","credHelpers":{"helper.example.com":"desktop"},"auths":{"ghcr.io":{"auth":"` + encoded + `"},"quay.io":{}}}`
	if err := os.WriteFile(filepath.Join(tmpDir, "config.json"), []byte(configJSON), 0o600); err != nil {
		b.Fatal(err)
	}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_, _ = ListDockerConfigEntries()
	}
}
