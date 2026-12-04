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

	t.Setenv("SCAFCTL_REGISTRY_USERNAME", "")
	t.Setenv("SCAFCTL_REGISTRY_PASSWORD", "")
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	t.Setenv("HOME", t.TempDir())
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
