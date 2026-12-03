// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/api/middleware"
	"github.com/oakwood-commons/scafctl/pkg/paths"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func TestManager_Load_NoFile(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "nonexistent", "config.yaml")

	mgr := NewManager(configPath)
	cfg, err := mgr.Load()

	require.NoError(t, err)
	assert.NotNil(t, cfg)
	// Default catalog should be configured
	assert.Len(t, cfg.Catalogs, 2)
	assert.Equal(t, "local", cfg.Catalogs[0].Name)
	assert.Equal(t, CatalogTypeFilesystem, cfg.Catalogs[0].Type)
	assert.Equal(t, paths.CatalogDir(), cfg.Catalogs[0].Path)
	assert.Equal(t, "official", cfg.Catalogs[1].Name)
	assert.Equal(t, CatalogTypeOCI, cfg.Catalogs[1].Type)
	assert.Equal(t, "none", cfg.Logging.Level)
	assert.Equal(t, "official", cfg.Settings.DefaultCatalog)
	assert.False(t, cfg.Settings.NoColor)
	assert.False(t, cfg.Settings.Quiet)
	assert.Equal(t, settings.DefaultActionCIOutput, cfg.Action.CIOutput)
	assert.Nil(t, cfg.APIServer.TokenPassThrough)
	assert.Equal(t, []string{"Github"}, cfg.APIServer.TokenPassThroughAllowedHeaders())
}

func TestManager_Load_TokenPassThroughAllowedHeaders(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "config.yaml")

	configContent := `
apiServer:
  tokenPassThrough:
    allowedHeaders:
      - " azure-ad "
      - github-enterprise
`
	err := os.WriteFile(configPath, []byte(configContent), 0o600)
	require.NoError(t, err)

	mgr := NewManager(configPath)
	cfg, err := mgr.Load()

	require.NoError(t, err)
	require.NotNil(t, cfg.APIServer.TokenPassThrough)
	assert.Equal(t, []string{" azure-ad ", "github-enterprise"}, cfg.APIServer.TokenPassThrough.AllowedHeaders)
	assert.Equal(t, []string{"Azure-Ad", "Github-Enterprise"}, cfg.APIServer.TokenPassThroughAllowedHeaders())
}

func TestManager_Load_TokenPassThroughExplicitEmptyAllowedHeaders(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "config.yaml")

	configContent := `
apiServer:
  tokenPassThrough:
    allowedHeaders: []
`
	err := os.WriteFile(configPath, []byte(configContent), 0o600)
	require.NoError(t, err)

	mgr := NewManager(configPath)
	cfg, err := mgr.Load()

	require.NoError(t, err)
	require.NotNil(t, cfg.APIServer.TokenPassThrough)
	assert.Empty(t, cfg.APIServer.TokenPassThrough.AllowedHeaders)
	assert.Empty(t, cfg.APIServer.TokenPassThroughAllowedHeaders())
}

func TestManager_Load_TokenPassThroughInvalidAllowedHeaders(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		header  string
		wantErr string
	}{
		{
			name:    "empty",
			header:  `""`,
			wantErr: "allowedHeaders[0]: must not be empty",
		},
		{
			name:    "prefixed",
			header:  fmt.Sprintf("%s%s", middleware.TokenHeaderPrefix, "Github"),
			wantErr: fmt.Sprintf("allowedHeaders[0]: must not include %s prefix", middleware.TokenHeaderPrefix),
		},
		{
			name:    "invalid header field name",
			header:  `"Bad Header"`,
			wantErr: `allowedHeaders[0]: invalid HTTP header suffix "Bad Header"`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			tmpDir := t.TempDir()
			configPath := filepath.Join(tmpDir, "config.yaml")

			configContent := `
apiServer:
  tokenPassThrough:
    allowedHeaders:
      - ` + tt.header + `
`
			err := os.WriteFile(configPath, []byte(configContent), 0o600)
			require.NoError(t, err)

			mgr := NewManager(configPath)
			_, err = mgr.Load()

			require.Error(t, err)
			assert.Contains(t, err.Error(), "invalid config: apiServer: tokenPassThrough")
			assert.Contains(t, err.Error(), tt.wantErr)
		})
	}
}

func TestManager_Load_WithFile(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "config.yaml")

	configContent := `
catalogs:
  - name: test
    type: filesystem
    path: ./test
settings:
  defaultCatalog: test
logging:
  level: warn
`
	err := os.WriteFile(configPath, []byte(configContent), 0o600)
	require.NoError(t, err)

	mgr := NewManager(configPath)
	cfg, err := mgr.Load()

	require.NoError(t, err)
	// User catalog + merged defaults (official, local)
	assert.Len(t, cfg.Catalogs, 3)
	assert.Equal(t, "test", cfg.Catalogs[0].Name)
	assert.Equal(t, "filesystem", cfg.Catalogs[0].Type)
	assert.Equal(t, "./test", cfg.Catalogs[0].Path)
	assert.Equal(t, "local", cfg.Catalogs[1].Name)
	assert.Equal(t, "official", cfg.Catalogs[2].Name)
	assert.Equal(t, "test", cfg.Settings.DefaultCatalog)
	assert.Equal(t, "warn", cfg.Logging.Level)
}

func TestManager_Load_WithFullConfig(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "config.yaml")

	configContent := `
catalogs:
  - name: local
    type: filesystem
    path: ./catalogs
  - name: remote
    type: oci
    url: oci://registry.example.com/catalog
    auth:
      type: token
      tokenEnvVar: REGISTRY_TOKEN
    metadata:
      owner: team-a
settings:
  defaultCatalog: local
  noColor: true
  quiet: false
logging:
  level: debug
`
	err := os.WriteFile(configPath, []byte(configContent), 0o600)
	require.NoError(t, err)

	mgr := NewManager(configPath)
	cfg, err := mgr.Load()

	require.NoError(t, err)
	// User catalogs + merged default (official; local already present)
	assert.Len(t, cfg.Catalogs, 3)

	// Check first catalog
	assert.Equal(t, "local", cfg.Catalogs[0].Name)
	assert.Equal(t, CatalogTypeFilesystem, cfg.Catalogs[0].Type)
	assert.NotEmpty(t, cfg.Catalogs[0].Path, "reserved local catalog path must be enforced from defaults")

	// Check second catalog with auth
	assert.Equal(t, "remote", cfg.Catalogs[1].Name)
	assert.Equal(t, "oci", cfg.Catalogs[1].Type)
	assert.Equal(t, "oci://registry.example.com/catalog", cfg.Catalogs[1].URL)
	assert.NotNil(t, cfg.Catalogs[1].Auth)
	assert.Equal(t, "token", cfg.Catalogs[1].Auth.Type)
	assert.Equal(t, "REGISTRY_TOKEN", cfg.Catalogs[1].Auth.TokenEnvVar)
	assert.Equal(t, "team-a", cfg.Catalogs[1].Metadata["owner"])

	// Check merged official catalog
	assert.Equal(t, "official", cfg.Catalogs[2].Name)
	assert.Equal(t, CatalogTypeOCI, cfg.Catalogs[2].Type)

	// Check settings
	assert.Equal(t, "local", cfg.Settings.DefaultCatalog)
	assert.True(t, cfg.Settings.NoColor)
	assert.False(t, cfg.Settings.Quiet)
	assert.Equal(t, "debug", cfg.Logging.Level)
}

func TestManager_Load_InvalidYAML(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "config.yaml")

	configContent := `
catalogs:
  - name: test
    type: filesystem
    path: ./test
  invalid yaml here
`
	err := os.WriteFile(configPath, []byte(configContent), 0o600)
	require.NoError(t, err)

	mgr := NewManager(configPath)
	_, err = mgr.Load()

	assert.Error(t, err)
}

func TestManager_Save(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "config.yaml")

	mgr := NewManager(configPath)
	cfg, err := mgr.Load()
	require.NoError(t, err)

	// Modify config
	cfg.Catalogs = append(cfg.Catalogs, CatalogConfig{
		Name: "new-catalog",
		Type: CatalogTypeFilesystem,
		Path: "./new",
	})
	cfg.Logging.Level = "error"

	// Save
	err = mgr.Save()
	require.NoError(t, err)

	// Load again and verify
	mgr2 := NewManager(configPath)
	cfg2, err := mgr2.Load()
	require.NoError(t, err)

	// Should have default catalogs + newly added catalog
	assert.Len(t, cfg2.Catalogs, 3)
	assert.Equal(t, "local", cfg2.Catalogs[0].Name)
	assert.Equal(t, "official", cfg2.Catalogs[1].Name)
	assert.Equal(t, "new-catalog", cfg2.Catalogs[2].Name)
	assert.Equal(t, "error", cfg2.Logging.Level)
}

func TestManager_SaveAs(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "config.yaml")
	savePath := filepath.Join(tmpDir, "saved", "config.yaml")

	mgr := NewManager(configPath)
	cfg, err := mgr.Load()
	require.NoError(t, err)

	cfg.Catalogs = append(cfg.Catalogs, CatalogConfig{
		Name: "test",
		Type: CatalogTypeFilesystem,
	})

	err = mgr.SaveAs(savePath)
	require.NoError(t, err)

	// Verify file exists
	_, err = os.Stat(savePath)
	require.NoError(t, err)

	// Load from saved path
	mgr2 := NewManager(savePath)
	cfg2, err := mgr2.Load()
	require.NoError(t, err)

	// Should have default catalogs + newly added catalog
	assert.Len(t, cfg2.Catalogs, 3)
	assert.Equal(t, "local", cfg2.Catalogs[0].Name)
	assert.Equal(t, "official", cfg2.Catalogs[1].Name)
	assert.Equal(t, "test", cfg2.Catalogs[2].Name)
}

// TestManager_Save_PersistsKubeClusters is a regression guard: Save() and
// SaveAs() must sync the kube section to viper. Without it, kube.clusters edits
// (e.g. aliases written by `kube login --save-alias`) are silently dropped.
func TestManager_Save_PersistsKubeClusters(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "config.yaml")

	mgr := NewManager(configPath)
	cfg, err := mgr.Load()
	require.NoError(t, err)
	cfg.Kube.Clusters.Aliases = map[string]ClusterAlias{
		"prod": {
			Server:         "https://api.prod.example.com:6443",
			DefaultHandler: "openshift",
			AuthType:       "oidc",
		},
	}

	// Save() must persist the kube section.
	require.NoError(t, mgr.Save())
	cfg2, err := NewManager(configPath).Load()
	require.NoError(t, err)
	got, ok := cfg2.Kube.Clusters.Aliases["prod"]
	require.True(t, ok, "kube cluster alias must survive Save/Load")
	assert.Equal(t, "https://api.prod.example.com:6443", got.Server)
	assert.Equal(t, "openshift", got.DefaultHandler)
	assert.Equal(t, "oidc", got.AuthType)

	// SaveAs() must persist it too.
	savePath := filepath.Join(tmpDir, "saved", "config.yaml")
	require.NoError(t, mgr.SaveAs(savePath))
	cfg3, err := NewManager(savePath).Load()
	require.NoError(t, err)
	_, ok = cfg3.Kube.Clusters.Aliases["prod"]
	assert.True(t, ok, "kube cluster alias must survive SaveAs/Load")
}

func TestManager_GetSet(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "config.yaml")

	mgr := NewManager(configPath)
	_, err := mgr.Load()
	require.NoError(t, err)

	// Set and get
	mgr.Set("logging.level", "3")
	assert.Equal(t, "3", mgr.Get("logging.level"))

	mgr.Set("settings.noColor", true)
	assert.Equal(t, true, mgr.Get("settings.noColor"))
}

func TestManager_ConfigPath(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "config.yaml")

	mgr := NewManager(configPath)
	_, err := mgr.Load()
	require.NoError(t, err)

	assert.Equal(t, configPath, mgr.ConfigPath())
}

func TestManager_ConfigPath_WithoutLoad(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "my-config.yaml")

	mgr := NewManager(configPath)
	// Don't Load() — ConfigFileUsed() will be empty, so falls back to configPath
	assert.Equal(t, configPath, mgr.ConfigPath())
}

func TestManager_ConfigPath_DefaultXDG(t *testing.T) {
	t.Parallel()

	// Use empty configPath so it falls back to the XDG path
	mgr := NewManager("")
	path := mgr.ConfigPath()
	// Should return a non-empty path (XDG default)
	assert.NotEmpty(t, path)
}

func TestManager_IsSet(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "config.yaml")

	configContent := `
logging:
  level: 1
`
	err := os.WriteFile(configPath, []byte(configContent), 0o600)
	require.NoError(t, err)

	mgr := NewManager(configPath)
	_, err = mgr.Load()
	require.NoError(t, err)

	assert.True(t, mgr.IsSet("logging.level"))
	assert.False(t, mgr.IsSet("nonexistent.key"))
}

func TestConfig_GetCatalog(t *testing.T) {
	t.Parallel()

	cfg := &Config{
		Catalogs: []CatalogConfig{
			{Name: "foo", Type: CatalogTypeFilesystem, Path: "./foo"},
			{Name: "bar", Type: CatalogTypeOCI, URL: "oci://example.com/bar"},
		},
	}

	cat, ok := cfg.GetCatalog("foo")
	assert.True(t, ok)
	assert.Equal(t, "foo", cat.Name)
	assert.Equal(t, CatalogTypeFilesystem, cat.Type)

	cat, ok = cfg.GetCatalog("bar")
	assert.True(t, ok)
	assert.Equal(t, "bar", cat.Name)
	assert.Equal(t, CatalogTypeOCI, cat.Type)

	_, ok = cfg.GetCatalog("nonexistent")
	assert.False(t, ok)
}

func TestConfig_GetDefaultCatalog(t *testing.T) {
	t.Parallel()

	t.Run("returns_default_when_set", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{
			Catalogs: []CatalogConfig{
				{Name: "default", Type: CatalogTypeFilesystem},
			},
			Settings: Settings{
				DefaultCatalog: "default",
			},
		}

		cat, ok := cfg.GetDefaultCatalog()
		assert.True(t, ok)
		assert.Equal(t, "default", cat.Name)
	})

	t.Run("returns_false_when_empty", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{}

		_, ok := cfg.GetDefaultCatalog()
		assert.False(t, ok)
	})

	t.Run("returns_false_when_not_found", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{
			Settings: Settings{
				DefaultCatalog: "nonexistent",
			},
		}

		_, ok := cfg.GetDefaultCatalog()
		assert.False(t, ok)
	})
}

func TestConfig_AddCatalog(t *testing.T) {
	t.Parallel()

	t.Run("adds_new_catalog", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{}

		err := cfg.AddCatalog(CatalogConfig{Name: "new", Type: CatalogTypeFilesystem})
		assert.NoError(t, err)
		assert.Len(t, cfg.Catalogs, 1)
		assert.Equal(t, "new", cfg.Catalogs[0].Name)
	})

	t.Run("errors_on_duplicate", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{
			Catalogs: []CatalogConfig{
				{Name: "existing", Type: CatalogTypeFilesystem},
			},
		}

		err := cfg.AddCatalog(CatalogConfig{Name: "existing", Type: CatalogTypeFilesystem})
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "already exists")
	})
}

func TestConfig_RemoveCatalog(t *testing.T) {
	t.Parallel()

	t.Run("removes_existing_catalog", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{
			Catalogs: []CatalogConfig{
				{Name: "foo", Type: CatalogTypeFilesystem},
				{Name: "bar", Type: CatalogTypeOCI},
			},
		}

		err := cfg.RemoveCatalog("foo")
		assert.NoError(t, err)
		assert.Len(t, cfg.Catalogs, 1)
		assert.Equal(t, "bar", cfg.Catalogs[0].Name)
	})

	t.Run("removes_last_catalog", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{
			Catalogs: []CatalogConfig{
				{Name: "only", Type: CatalogTypeFilesystem},
			},
		}

		err := cfg.RemoveCatalog("only")
		assert.NoError(t, err)
		assert.Empty(t, cfg.Catalogs)
	})

	t.Run("errors_on_nonexistent", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{
			Catalogs: []CatalogConfig{
				{Name: "foo", Type: CatalogTypeFilesystem},
			},
		}

		err := cfg.RemoveCatalog("nonexistent")
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "not found")
	})
}

func TestConfig_SetDefaultCatalog(t *testing.T) {
	t.Parallel()

	t.Run("sets_existing_catalog_as_default", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{
			Catalogs: []CatalogConfig{
				{Name: "foo", Type: CatalogTypeFilesystem},
			},
		}

		err := cfg.SetDefaultCatalog("foo")
		assert.NoError(t, err)
		assert.Equal(t, "foo", cfg.Settings.DefaultCatalog)
	})

	t.Run("clears_default_with_empty_string", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{
			Settings: Settings{
				DefaultCatalog: "foo",
			},
		}

		err := cfg.SetDefaultCatalog("")
		assert.NoError(t, err)
		assert.Empty(t, cfg.Settings.DefaultCatalog)
	})

	t.Run("errors_on_nonexistent_catalog", func(t *testing.T) {
		t.Parallel()

		cfg := &Config{}

		err := cfg.SetDefaultCatalog("nonexistent")
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "not found")
	})
}

func TestValidCatalogTypes(t *testing.T) {
	t.Parallel()

	types := ValidCatalogTypes()
	assert.Len(t, types, 3)
	assert.Contains(t, types, CatalogTypeFilesystem)
	assert.Contains(t, types, CatalogTypeOCI)
	assert.Contains(t, types, CatalogTypeHTTP)
}

func TestIsValidCatalogType(t *testing.T) {
	t.Parallel()

	assert.True(t, IsValidCatalogType(CatalogTypeFilesystem))
	assert.True(t, IsValidCatalogType(CatalogTypeOCI))
	assert.True(t, IsValidCatalogType(CatalogTypeHTTP))
	assert.False(t, IsValidCatalogType("invalid"))
	assert.False(t, IsValidCatalogType(""))
}

func TestDefaultConfigPath(t *testing.T) {
	t.Parallel()

	path, err := DefaultConfigPath()
	require.NoError(t, err)
	assert.Contains(t, path, "scafctl")
	assert.Contains(t, path, DefaultConfigFileName)
	assert.Contains(t, path, "."+DefaultConfigFileType)
}

func TestCatalogTypeConstants(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "filesystem", CatalogTypeFilesystem)
	assert.Equal(t, "oci", CatalogTypeOCI)
	assert.Equal(t, "http", CatalogTypeHTTP)
}

func TestManager_AllSettings(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "config.yaml")

	configContent := `
settings:
  logLevel: 2
  noColor: true
`
	err := os.WriteFile(configPath, []byte(configContent), 0o600)
	require.NoError(t, err)

	mgr := NewManager(configPath)
	_, err = mgr.Load()
	require.NoError(t, err)

	all := mgr.AllSettings()
	assert.NotNil(t, all)
	assert.NotEmpty(t, all)
}

func TestManager_Config(t *testing.T) {
	mgr := NewManager("")
	cfg, err := mgr.Load()
	require.NoError(t, err)
	assert.Equal(t, cfg, mgr.Config())
}

func TestGlobal_And_ResetGlobal(t *testing.T) {
	ResetGlobal()
	cfg, err := Global()
	require.NoError(t, err)
	assert.NotNil(t, cfg)

	// Second call should return cached value
	cfg2, err2 := Global()
	require.NoError(t, err2)
	assert.Equal(t, cfg, cfg2)

	ResetGlobal()
}

func TestWithConfig_And_FromContext(t *testing.T) {
	ctx := t.Context()
	assert.Nil(t, FromContext(ctx))

	cfg := &Config{}
	ctx2 := WithConfig(ctx, cfg)
	assert.Equal(t, cfg, FromContext(ctx2))
}

func TestWithBaseDefaults_And_BaseDefaultsFromContext(t *testing.T) {
	ctx := t.Context()
	assert.Nil(t, BaseDefaultsFromContext(ctx))

	data := []byte("auth:\n  entra:\n    clientId: test\n")
	ctx2 := WithBaseDefaults(ctx, data)
	assert.Equal(t, data, BaseDefaultsFromContext(ctx2))
}

func TestWithManagerOptions_And_ManagerOptionsFromContext(t *testing.T) {
	ctx := t.Context()
	assert.Nil(t, ManagerOptionsFromContext(ctx))

	opts := []ManagerOption{WithEnvPrefix("TEST")}
	ctx2 := WithManagerOptions(ctx, opts)
	got := ManagerOptionsFromContext(ctx2)
	assert.Len(t, got, 1)
}

func TestManager_Set_AllBranches(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "config.yaml")

	mgr := NewManager(configPath)
	_, err := mgr.Load()
	require.NoError(t, err)

	// logging.level with int value
	mgr.Set("logging.level", 2)
	assert.Equal(t, mgr.config.Logging.Level, "2")

	// logging.format
	mgr.Set("logging.format", "json")
	assert.Equal(t, "json", mgr.config.Logging.Format)

	// logging.timestamps
	mgr.Set("logging.timestamps", true)
	assert.True(t, mgr.config.Logging.Timestamps)

	// logging.enableProfiling
	mgr.Set("logging.enableProfiling", true)
	assert.True(t, mgr.config.Logging.EnableProfiling)

	// settings.quiet
	mgr.Set("settings.quiet", true)
	assert.True(t, mgr.config.Settings.Quiet)

	// settings.defaultCatalog
	mgr.Set("settings.defaultCatalog", "my-catalog")
	assert.Equal(t, "my-catalog", mgr.config.Settings.DefaultCatalog)

	// unknown key – should not panic
	mgr.Set("unknown.key", "value")

	// Set with nil config should not panic
	mgr2 := NewManager(configPath)
	mgr2.Set("logging.level", "debug")
}

// TestManager_Set_AddressPolicyKeysPersist proves that `config set` on the
// four destination-address policy keys survives a save and reload.
//
// Viper stores whatever Set is given, but Save overwrites the whole httpClient
// subtree from m.config, so a key Set does not also synchronize into m.config
// is silently dropped: the command reports success and the value is gone the
// next time the file is loaded. These keys are security-sensitive, so the
// persistence must be proven end to end, not just in memory.
func TestManager_Set_AddressPolicyKeysPersist(t *testing.T) {
	newSavedConfig := func(t *testing.T) string {
		path := filepath.Join(t.TempDir(), "config.yaml")
		mgr := NewManager(path)
		_, err := mgr.Load()
		require.NoError(t, err)
		return path
	}

	// setSaveReload runs the full `config set` + save + reload round trip and
	// returns the reloaded configuration.
	setSaveReload := func(t *testing.T, path, key string, value any) *Config {
		mgr := NewManager(path)
		_, err := mgr.Load()
		require.NoError(t, err)

		mgr.Set(key, value)
		require.NoError(t, mgr.Save())

		reloaded, err := NewManager(path).Load()
		require.NoError(t, err)
		return reloaded
	}

	t.Run("trustedProxy survives set, save, reload", func(t *testing.T) {
		path := newSavedConfig(t)
		reloaded := setSaveReload(t, path, "httpClient.trustedProxy", true)
		require.NotNil(t, reloaded.HTTPClient.TrustedProxy)
		assert.True(t, *reloaded.HTTPClient.TrustedProxy)
	})

	t.Run("trustedProxy explicit false stays distinct from unset", func(t *testing.T) {
		path := newSavedConfig(t)
		reloaded := setSaveReload(t, path, "httpClient.trustedProxy", false)
		require.NotNil(t, reloaded.HTTPClient.TrustedProxy,
			"an explicit false must reload as a present pointer, not collapse to unset")
		assert.False(t, *reloaded.HTTPClient.TrustedProxy)
	})

	t.Run("trustProxyResolution survives set, save, reload", func(t *testing.T) {
		path := newSavedConfig(t)
		reloaded := setSaveReload(t, path, "httpClient.trustProxyResolution", true)
		require.NotNil(t, reloaded.HTTPClient.TrustProxyResolution)
		assert.True(t, *reloaded.HTTPClient.TrustProxyResolution)
	})

	t.Run("allowPrivateIPs survives set, save, reload", func(t *testing.T) {
		path := newSavedConfig(t)
		reloaded := setSaveReload(t, path, "httpClient.allowPrivateIPs", true)
		require.NotNil(t, reloaded.HTTPClient.AllowPrivateIPs)
		assert.True(t, *reloaded.HTTPClient.AllowPrivateIPs)
	})

	t.Run("allowPrivateIPs CLI string value is coerced", func(t *testing.T) {
		path := newSavedConfig(t)
		// A CLI `config set` parse failure (or a programmatic caller) hands
		// the raw string through; the sync must coerce it, not skip it.
		reloaded := setSaveReload(t, path, "httpClient.allowPrivateIPs", "true")
		require.NotNil(t, reloaded.HTTPClient.AllowPrivateIPs)
		assert.True(t, *reloaded.HTTPClient.AllowPrivateIPs)
	})

	t.Run("allowedPrivateCIDRs from a CLI comma-separated string", func(t *testing.T) {
		path := newSavedConfig(t)
		reloaded := setSaveReload(t, path, "httpClient.allowedPrivateCIDRs", "10.42.7.0/24, 192.168.0.0/16")
		entries, set := reloaded.HTTPClient.PrivateCIDRs()
		require.True(t, set)
		assert.Equal(t, []string{"10.42.7.0/24", "192.168.0.0/16"}, entries)
	})

	t.Run("allowedPrivateCIDRs empty string clears to absent", func(t *testing.T) {
		path := newSavedConfig(t)
		// Seed a present list first, then clear it the way a CLI user would.
		setSaveReload(t, path, "httpClient.allowedPrivateCIDRs", "10.42.7.0/24")

		mgr := NewManager(path)
		_, err := mgr.Load()
		require.NoError(t, err)
		mgr.Set("httpClient.allowedPrivateCIDRs", "")
		require.NoError(t, mgr.Save())

		reloaded, err := NewManager(path).Load()
		require.NoError(t, err)
		assert.Nil(t, reloaded.HTTPClient.AllowedPrivateCIDRs,
			"clearing via an empty string must omit the field (absent), not store an empty list")
	})

	t.Run("allowedPrivateCIDRs empty list round-trips as present-empty", func(t *testing.T) {
		path := newSavedConfig(t)
		// The deliberate "no exceptions" form: a present but empty list that
		// overrides allowPrivateIPs. It must survive as [] and not collapse
		// to absent, or a blanket allowPrivateIPs: true would silently
		// spring back into force.
		mgr := NewManager(path)
		_, err := mgr.Load()
		require.NoError(t, err)
		mgr.Set("httpClient.allowedPrivateCIDRs", []string{})
		require.NoError(t, mgr.Save())

		reloaded, err := NewManager(path).Load()
		require.NoError(t, err)
		entries, set := reloaded.HTTPClient.PrivateCIDRs()
		require.True(t, set, "an empty list must reload as present, distinct from absent")
		assert.Empty(t, entries)
	})

	t.Run("unrecognized bool value yields unset, not a lost-not-guess", func(t *testing.T) {
		path := newSavedConfig(t)
		mgr := NewManager(path)
		_, err := mgr.Load()
		require.NoError(t, err)
		mgr.Set("httpClient.trustedProxy", 42) // neither bool nor bool-like string
		require.NoError(t, mgr.Save())

		reloaded, err := NewManager(path).Load()
		require.NoError(t, err)
		assert.Nil(t, reloaded.HTTPClient.TrustedProxy,
			"an unrecognizable value must not be guessed into a security setting")
	})
}

// TestManager_Save_RefusesInvalidConfig proves Set cannot persist a value the
// loader would reject. Without the Save-time validation, `config set
// httpClient.allowedPrivateCIDRs nonsense` reports success, writes a file
// every subsequent Load refuses, and leaves the user with an un-bootable
// configuration -- and nothing names the offending value at the moment it was
// set. Save must reject the write instead, leaving the file as it was.
func TestManager_Save_RefusesInvalidConfig(t *testing.T) {
	newSavedConfig := func(t *testing.T) string {
		path := filepath.Join(t.TempDir(), "config.yaml")
		mgr := NewManager(path)
		_, err := mgr.Load()
		require.NoError(t, err)
		require.NoError(t, mgr.Save())
		return path
	}

	t.Run("invalid CIDR entry is rejected before the file is touched", func(t *testing.T) {
		path := newSavedConfig(t)
		before, err := os.ReadFile(path)
		require.NoError(t, err)

		mgr := NewManager(path)
		_, err = mgr.Load()
		require.NoError(t, err)

		mgr.Set("httpClient.allowedPrivateCIDRs", "nonsense")
		saveErr := mgr.Save()
		require.Error(t, saveErr)
		assert.ErrorContains(t, saveErr, "allowedPrivateCIDRs",
			"the rejection must name the key the operator set")
		assert.ErrorContains(t, saveErr, "nonsense",
			"the rejection must name the offending value")

		after, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.Equal(t, string(before), string(after),
			"a refused save must not modify the file on disk")

		// The file still loads, and a valid Set afterwards succeeds.
		reloaded, err := NewManager(path).Load()
		require.NoError(t, err)
		_, set := reloaded.HTTPClient.PrivateCIDRs()
		assert.False(t, set, "the refused value must not have persisted")

		mgr2 := NewManager(path)
		_, err = mgr2.Load()
		require.NoError(t, err)
		mgr2.Set("httpClient.allowedPrivateCIDRs", "10.42.7.0/24")
		require.NoError(t, mgr2.Save())
	})

	t.Run("an over-limit allowlist is also rejected", func(t *testing.T) {
		path := newSavedConfig(t)
		mgr := NewManager(path)
		_, err := mgr.Load()
		require.NoError(t, err)

		entries := make([]string, settings.MaxAllowedPrivateCIDRs+1)
		for i := range entries {
			entries[i] = fmt.Sprintf("10.%d.%d.0/24", i/255%256, i%256)
		}
		mgr.Set("httpClient.allowedPrivateCIDRs", entries)
		saveErr := mgr.Save()
		require.Error(t, saveErr)
		assert.ErrorContains(t, saveErr, "exceed the maximum",
			"the advertised entry cap must hold at the persistence boundary too")

		reloaded, err := NewManager(path).Load()
		require.NoError(t, err)
		_, set := reloaded.HTTPClient.PrivateCIDRs()
		assert.False(t, set)
	})

	t.Run("SaveAs refuses invalid in-memory state too", func(t *testing.T) {
		path := newSavedConfig(t)
		mgr := NewManager(path)
		_, err := mgr.Load()
		require.NoError(t, err)

		mgr.Set("httpClient.allowedPrivateCIDRs", "600.42.7.0/24")
		other := filepath.Join(t.TempDir(), "copy.yaml")
		saveErr := mgr.SaveAs(other)
		require.Error(t, saveErr)

		_, err = os.Stat(other)
		assert.True(t, os.IsNotExist(err),
			"a refused SaveAs must not write the target file")

		reloaded, err := NewManager(path).Load()
		require.NoError(t, err)
		_, set := reloaded.HTTPClient.PrivateCIDRs()
		assert.False(t, set)
	})
}

func TestBuildConfig_IsCacheEnabled(t *testing.T) {
	b := &BuildConfig{}
	assert.True(t, b.IsCacheEnabled()) // default nil = true

	f := false
	b.EnableCache = &f
	assert.False(t, b.IsCacheEnabled())

	tr := true
	b.EnableCache = &tr
	assert.True(t, b.IsCacheEnabled())
}

func TestBuildConfig_IsAutoCacheRemoteArtifacts(t *testing.T) {
	b := &BuildConfig{}
	assert.True(t, b.IsAutoCacheRemoteArtifacts()) // default nil = true

	f := false
	b.AutoCacheRemoteArtifacts = &f
	assert.False(t, b.IsAutoCacheRemoteArtifacts())

	tr := true
	b.AutoCacheRemoteArtifacts = &tr
	assert.True(t, b.IsAutoCacheRemoteArtifacts())
}

func TestManager_Load_WithBaseConfig(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "nonexistent", "config.yaml")

	baseConfig := []byte(`
logging:
  level: info
settings:
  quiet: true
`)

	mgr := NewManager(configPath, WithBaseConfig(baseConfig))
	cfg, err := mgr.Load()

	require.NoError(t, err)
	assert.Equal(t, "info", cfg.Logging.Level)
	assert.True(t, cfg.Settings.Quiet)
	// Built-in defaults should still be present for unset fields
	assert.Equal(t, "official", cfg.Settings.DefaultCatalog)
}

func TestManager_Load_BaseConfig_UserFileOverrides(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "config.yaml")

	baseConfig := []byte(`
logging:
  level: info
settings:
  quiet: true
`)

	userConfig := `
logging:
  level: warn
`
	err := os.WriteFile(configPath, []byte(userConfig), 0o600)
	require.NoError(t, err)

	mgr := NewManager(configPath, WithBaseConfig(baseConfig))
	cfg, err := mgr.Load()

	require.NoError(t, err)
	// User config wins over base config
	assert.Equal(t, "warn", cfg.Logging.Level)
	// Base config value preserved where user didn't override
	assert.True(t, cfg.Settings.Quiet)
}

func TestManager_Load_BaseConfig_InvalidYAML(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "nonexistent", "config.yaml")

	baseConfig := []byte(`{invalid: yaml: [`)

	mgr := NewManager(configPath, WithBaseConfig(baseConfig))
	_, err := mgr.Load()

	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to merge base config")
}

func TestManager_WithEnvPrefix(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "nonexistent", "config.yaml")

	mgr := NewManager(configPath, WithEnvPrefix("MYCLI"))
	cfg, err := mgr.Load()

	require.NoError(t, err)
	assert.NotNil(t, cfg)
}

func TestRestoreAuthProfileEntries_EmptyProfiles(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		yaml    string
		handler string
		profile string
	}{
		{
			name:    "github empty profile roundtrips",
			yaml:    "auth:\n  github:\n    profiles:\n      work: {}\n",
			handler: "github",
			profile: "work",
		},
		{
			name:    "entra empty profile roundtrips",
			yaml:    "auth:\n  entra:\n    profiles:\n      personal: {}\n",
			handler: "entra",
			profile: "personal",
		},
		{
			name:    "gcp empty profile roundtrips",
			yaml:    "auth:\n  gcp:\n    profiles:\n      staging: {}\n",
			handler: "gcp",
			profile: "staging",
		},
		{
			name:    "github multiple empty profiles",
			yaml:    "auth:\n  github:\n    profiles:\n      work: {}\n      personal: {}\n",
			handler: "github",
			profile: "work",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			tmpDir := t.TempDir()
			configPath := filepath.Join(tmpDir, "config.yaml")
			require.NoError(t, os.WriteFile(configPath, []byte(tt.yaml), 0o600))

			mgr := NewManager(configPath)
			cfg, err := mgr.Load()
			require.NoError(t, err)

			switch tt.handler {
			case "github":
				require.NotNil(t, cfg.Auth.GitHub, "Auth.GitHub should not be nil")
				assert.Contains(t, cfg.Auth.GitHub.Profiles, tt.profile)
			case "entra":
				require.NotNil(t, cfg.Auth.Entra, "Auth.Entra should not be nil")
				assert.Contains(t, cfg.Auth.Entra.Profiles, tt.profile)
			case "gcp":
				require.NotNil(t, cfg.Auth.GCP, "Auth.GCP should not be nil")
				assert.Contains(t, cfg.Auth.GCP.Profiles, tt.profile)
			}
		})
	}
}

func TestRestoreAuthProfileEntries_PreservesNonEmpty(t *testing.T) {
	t.Parallel()

	yaml := `auth:
  github:
    clientId: "my-app"
    profiles:
      work:
        clientId: "work-app"
      empty: {}
`
	tmpDir := t.TempDir()
	configPath := filepath.Join(tmpDir, "config.yaml")
	require.NoError(t, os.WriteFile(configPath, []byte(yaml), 0o600))

	mgr := NewManager(configPath)
	cfg, err := mgr.Load()
	require.NoError(t, err)

	require.NotNil(t, cfg.Auth.GitHub)
	assert.Equal(t, "my-app", cfg.Auth.GitHub.ClientID)
	assert.Len(t, cfg.Auth.GitHub.Profiles, 2)
	assert.Equal(t, "work-app", cfg.Auth.GitHub.Profiles["work"].ClientID)
	assert.NotNil(t, cfg.Auth.GitHub.Profiles["empty"])
}

func TestManager_Delete_SimpleKey(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.yaml")

	initial := `logging:
  level: "2"
  format: json
settings:
  noColor: true
`
	require.NoError(t, os.WriteFile(configPath, []byte(initial), 0o600))

	mgr := NewManager(configPath)
	_, err := mgr.Load()
	require.NoError(t, err)

	removed, err := mgr.Delete("logging.level")
	require.NoError(t, err)
	assert.True(t, removed)

	// Verify the key is removed from file.
	data, err := os.ReadFile(configPath)
	require.NoError(t, err)
	assert.NotContains(t, string(data), "level")
	// Other keys remain.
	assert.Contains(t, string(data), "format")
	assert.Contains(t, string(data), "noColor")
}

func TestManager_Delete_NestedArraySection(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.yaml")

	initial := `auth:
  customOAuth2:
    - name: my-handler
      clientId: abc123
      scopes:
        - read
        - write
  github:
    clientId: test-id
settings:
  defaultCatalog: official
`
	require.NoError(t, os.WriteFile(configPath, []byte(initial), 0o600))

	mgr := NewManager(configPath)
	_, err := mgr.Load()
	require.NoError(t, err)

	removed, err := mgr.Delete("auth.customOAuth2")
	require.NoError(t, err)
	assert.True(t, removed)

	// Verify customOAuth2 is removed but other auth keys remain.
	data, err := os.ReadFile(configPath)
	require.NoError(t, err)
	assert.NotContains(t, string(data), "customOAuth2")
	assert.NotContains(t, string(data), "my-handler")
	assert.Contains(t, string(data), "github")
	assert.Contains(t, string(data), "test-id")
}

func TestManager_Delete_TopLevelKey(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.yaml")

	initial := `logging:
  level: "2"
settings:
  noColor: true
`
	require.NoError(t, os.WriteFile(configPath, []byte(initial), 0o600))

	mgr := NewManager(configPath)
	_, err := mgr.Load()
	require.NoError(t, err)

	removed, err := mgr.Delete("logging")
	require.NoError(t, err)
	assert.True(t, removed)

	data, err := os.ReadFile(configPath)
	require.NoError(t, err)
	assert.NotContains(t, string(data), "logging")
	assert.NotContains(t, string(data), "level")
	assert.Contains(t, string(data), "settings")
}

func TestManager_Delete_NonexistentKey(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.yaml")

	initial := `logging:
  level: "2"
`
	require.NoError(t, os.WriteFile(configPath, []byte(initial), 0o600))

	mgr := NewManager(configPath)
	_, err := mgr.Load()
	require.NoError(t, err)

	// Should not error on non-existent key.
	removed, err := mgr.Delete("nonexistent.key")
	require.NoError(t, err)
	assert.False(t, removed)

	// File unchanged.
	data, err := os.ReadFile(configPath)
	require.NoError(t, err)
	assert.Contains(t, string(data), "level")
}

func TestManager_Delete_CleansEmptyParents(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.yaml")

	initial := `auth:
  github:
    clientId: test-id
settings:
  defaultCatalog: official
`
	require.NoError(t, os.WriteFile(configPath, []byte(initial), 0o600))

	mgr := NewManager(configPath)
	_, err := mgr.Load()
	require.NoError(t, err)

	removed, err := mgr.Delete("auth.github.clientId")
	require.NoError(t, err)
	assert.True(t, removed)

	data, err := os.ReadFile(configPath)
	require.NoError(t, err)
	// github section had only clientId, so it should be cleaned up.
	assert.NotContains(t, string(data), "clientId")
	assert.NotContains(t, string(data), "github")
	// auth is now empty, so it should be removed too.
	assert.NotContains(t, string(data), "auth")
	assert.Contains(t, string(data), "settings")
}

func TestManager_Delete_MissingFileIsNoOp(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	configPath := filepath.Join(dir, "nonexistent", "config.yaml")

	mgr := NewManager(configPath)
	// Don't call Load -- simulate fresh install with no config file.

	removed, err := mgr.Delete("logging.level")
	require.NoError(t, err)
	assert.False(t, removed)
}

// The destination-address policy fields carry no SetDefault, because "unset" is
// distinct from false and an unset allowlist is distinct from an empty one.
// Viper's AutomaticEnv only reaches keys it already knows, so without an
// explicit BindEnv these could be set from a config file alone -- which would
// leave no way to relax the policy for local development without editing
// committed configuration.
func TestManager_Load_AddressPolicyFromEnv(t *testing.T) {
	// Cannot use t.Parallel with t.Setenv.
	configPath := filepath.Join(t.TempDir(), "config.yaml")

	t.Run("unset by default", func(t *testing.T) {
		cfg, err := NewManager(filepath.Join(t.TempDir(), "config.yaml")).Load()
		require.NoError(t, err)
		assert.Nil(t, cfg.HTTPClient.AllowPrivateIPs)
		assert.Nil(t, cfg.HTTPClient.AllowedPrivateCIDRs,
			"must stay nil, not an empty slice: an absent allowlist leaves allowPrivateIPs in force, "+
				"while a present-but-empty one overrides it")
		assert.Nil(t, cfg.HTTPClient.TrustProxyResolution)
		assert.Nil(t, cfg.HTTPClient.TrustedProxy)
	})

	t.Run("allowPrivateIPs", func(t *testing.T) {
		t.Setenv("SCAFCTL_HTTPCLIENT_ALLOWPRIVATEIPS", "true")
		cfg, err := NewManager(configPath).Load()
		require.NoError(t, err)
		require.NotNil(t, cfg.HTTPClient.AllowPrivateIPs)
		assert.True(t, *cfg.HTTPClient.AllowPrivateIPs)
	})

	t.Run("allowedPrivateCIDRs", func(t *testing.T) {
		t.Setenv("SCAFCTL_HTTPCLIENT_ALLOWEDPRIVATECIDRS", "127.0.0.0/8")
		cfg, err := NewManager(configPath).Load()
		require.NoError(t, err)
		entries, set := cfg.HTTPClient.PrivateCIDRs()
		assert.True(t, set)
		assert.Equal(t, []string{"127.0.0.0/8"}, entries)
	})

	t.Run("trustProxyResolution", func(t *testing.T) {
		t.Setenv("SCAFCTL_HTTPCLIENT_TRUSTPROXYRESOLUTION", "true")
		cfg, err := NewManager(configPath).Load()
		require.NoError(t, err)
		require.NotNil(t, cfg.HTTPClient.TrustProxyResolution)
		assert.True(t, *cfg.HTTPClient.TrustProxyResolution)
	})

	t.Run("trustedProxy", func(t *testing.T) {
		t.Setenv("SCAFCTL_HTTPCLIENT_TRUSTEDPROXY", "true")
		cfg, err := NewManager(configPath).Load()
		require.NoError(t, err)
		require.NotNil(t, cfg.HTTPClient.TrustedProxy)
		assert.True(t, *cfg.HTTPClient.TrustedProxy)
	})

	t.Run("trustedProxy false stays a present nil-vs-false answer", func(t *testing.T) {
		t.Setenv("SCAFCTL_HTTPCLIENT_TRUSTEDPROXY", "false")
		cfg, err := NewManager(configPath).Load()
		require.NoError(t, err)
		require.NotNil(t, cfg.HTTPClient.TrustedProxy,
			"an explicit false must bind as a present pointer, distinct from unset")
		assert.False(t, *cfg.HTTPClient.TrustedProxy)
	})
}

func TestManager_CustomOAuth2_MergedLayersSynchronizedWithGetAndAllSettings(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.yaml")
	dropInDir := filepath.Join(dir, ConfigDirName)
	require.NoError(t, os.MkdirAll(dropInDir, 0o700))

	baseYAML := []byte(`
auth:
  customOAuth2:
    - name: base-idp
      displayName: Base IDP
      defaultFlow: pat
      token: env://BASE_TOKEN
`)
	dropInYAML := `auth:
  customOAuth2:
    - name: dropin-idp
      displayName: DropIn IDP
      defaultFlow: pat
      token: env://DROPIN_TOKEN
`
	userYAML := `auth:
  browser: chrome
  github:
    clientId: gh-user-client
  customOAuth2:
    - name: user-idp
      displayName: User IDP
      defaultFlow: pat
      token: env://USER_TOKEN
`
	require.NoError(t, os.WriteFile(filepath.Join(dropInDir, "10-auth.yaml"), []byte(dropInYAML), 0o600))
	require.NoError(t, os.WriteFile(configPath, []byte(userYAML), 0o600))

	mgr := NewManager(configPath, WithBaseConfig(baseYAML))
	cfg, err := mgr.Load()
	require.NoError(t, err)
	require.Len(t, cfg.Auth.CustomOAuth2, 2, "config.d overrides base slice before user merge; dropin-idp + user-idp active")

	// Sibling auth.* keys and parent mgr.Get("auth") remain intact after Load().
	assert.Equal(t, "chrome", mgr.Get("auth.browser"))
	assert.Equal(t, "gh-user-client", mgr.Get("auth.github.clientId"))
	authSubtree, ok := mgr.Get("auth").(map[string]any)
	require.True(t, ok, "Manager.Get(auth) must return map[string]any, got %T", mgr.Get("auth"))
	assert.Equal(t, "chrome", authSubtree["browser"])

	gotVal := mgr.Get("auth.customOAuth2")
	gotSlice, ok := gotVal.([]any)
	require.True(t, ok, "Manager.Get(auth.customOAuth2) should return []any, got %T", gotVal)
	require.Len(t, gotSlice, 2, "Manager.Get(auth.customOAuth2) must include merged lower-layer and user handlers")
	firstElem, ok := gotSlice[0].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "DropIn IDP", firstElem["displayname"], "inner slice map keys must be lowercased to match Viper")

	allAuth, ok := mgr.AllSettings()["auth"].(map[string]any)
	require.True(t, ok)
	allCustom, ok := allAuth["customoauth2"].([]any)
	require.True(t, ok)
	require.Len(t, allCustom, 2, "Manager.AllSettings() must also reflect merged customOAuth2 entries")
	assert.Equal(t, "chrome", allAuth["browser"])

	// Saving sibling auth.* and logging edits must NOT bake dropin-idp into
	// config.yaml AND must keep sibling auth.* keys + customOAuth2 synchronized.
	mgr.Set("auth.browser", "firefox")
	mgr.Set("logging.level", "debug")
	require.NoError(t, mgr.Save())

	diskBytes, err := os.ReadFile(configPath)
	require.NoError(t, err)
	assert.Contains(t, string(diskBytes), "user-idp")
	assert.Contains(t, string(diskBytes), "firefox")
	assert.NotContains(t, string(diskBytes), "dropin-idp")

	assert.Equal(t, "firefox", mgr.Get("auth.browser"))
	assert.Equal(t, "gh-user-client", mgr.Get("auth.github.clientId"))
	afterSaveSlice, ok := mgr.Get("auth.customOAuth2").([]any)
	require.True(t, ok)
	assert.Len(t, afterSaveSlice, 2, "Manager.Get(auth.customOAuth2) must stay synchronized after Save()")

	// Removing the last customOAuth2 entry on a user-only manager and calling
	// Save() clears Manager.Get("auth.customOAuth2") to [] while preserving sibling auth keys.
	userOnlyPath := filepath.Join(t.TempDir(), "user-only.yaml")
	require.NoError(t, os.WriteFile(userOnlyPath, []byte(userYAML), 0o600))
	userMgr := NewManager(userOnlyPath)
	userCfg, err := userMgr.Load()
	require.NoError(t, err)
	userCfg.Auth.CustomOAuth2 = nil
	userMgr.UnmarkUserCustomOAuth2("user-idp")
	require.NoError(t, userMgr.Save())

	clearedSlice, ok := userMgr.Get("auth.customOAuth2").([]any)
	require.True(t, ok, "Manager.Get(auth.customOAuth2) after clearing must return []any, got %T", userMgr.Get("auth.customOAuth2"))
	assert.Empty(t, clearedSlice)
	assert.Equal(t, "chrome", userMgr.Get("auth.browser"))
	assert.Equal(t, "gh-user-client", userMgr.Get("auth.github.clientId"))
}

func TestManager_Save_PreservesUserCustomOAuth2IdenticalToSoleDropIn(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.yaml")
	dropInDir := filepath.Join(dir, ConfigDirName)
	require.NoError(t, os.MkdirAll(dropInDir, 0o700))

	dropInYAML := `auth:
  customOAuth2:
    - name: corp-idp
      displayName: Corp DropIn
      defaultFlow: pat
      token: env://CORP_TOKEN
`
	require.NoError(t, os.WriteFile(filepath.Join(dropInDir, "10-auth.yaml"), []byte(dropInYAML), 0o600))

	mgr := NewManager(configPath)
	cfg, err := mgr.Load()
	require.NoError(t, err)
	require.Len(t, cfg.Auth.CustomOAuth2, 1)

	// Explicitly mark the sole drop-in handler as user-owned (simulating --force
	// with an identical entry) and save.
	mgr.MarkUserCustomOAuth2("corp-idp")
	require.NoError(t, mgr.Save())

	diskBytes, err := os.ReadFile(configPath)
	require.NoError(t, err)
	assert.Contains(t, string(diskBytes), "corp-idp", "selected user customOAuth2 slice must survive drop-in pruning even when identical to config.d")

	// Reload and confirm the handler is recognized as user-owned.
	reloadedMgr := NewManager(configPath)
	_, err = reloadedMgr.Load()
	require.NoError(t, err)
	assert.True(t, reloadedMgr.IsUserCustomOAuth2("corp-idp"))

	// Also verify when user config originally used non-canonical casing ("Auth:")
	// and saves an identical user override against config.d.
	casedDir := t.TempDir()
	casedPath := filepath.Join(casedDir, "config.yaml")
	casedDropInDir := filepath.Join(casedDir, ConfigDirName)
	require.NoError(t, os.MkdirAll(casedDropInDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(casedDropInDir, "10-auth.yaml"), []byte(dropInYAML), 0o600))
	require.NoError(t, os.WriteFile(casedPath, []byte("Auth:\n  browser: firefox\n"), 0o600))

	casedMgr := NewManager(casedPath)
	_, err = casedMgr.Load()
	require.NoError(t, err)
	casedMgr.MarkUserCustomOAuth2("corp-idp")
	require.NoError(t, casedMgr.Save())

	casedDisk, err := os.ReadFile(casedPath)
	require.NoError(t, err)
	assert.Contains(t, string(casedDisk), "corp-idp", "user override must survive pruning even when original config.yaml spelled Auth: with uppercase A")
}

func TestManager_Save_SaveAs_Delete_AtomicPrivateReplacement(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX file permissions and inode replacement only")
	}

	dir := t.TempDir()
	configPath := filepath.Join(dir, "config.yaml")
	require.NoError(t, os.WriteFile(configPath, []byte("logging:\n  level: info\n"), 0o600))

	infoBefore, err := os.Stat(configPath)
	require.NoError(t, err)
	openFD, err := os.Open(configPath)
	require.NoError(t, err)
	defer func() { _ = openFD.Close() }()

	mgr := NewManager(configPath)
	cfg, err := mgr.Load()
	require.NoError(t, err)
	cfg.Logging.Level = "error"
	require.NoError(t, mgr.Save())

	infoAfterSave, err := os.Stat(configPath)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), infoAfterSave.Mode().Perm())
	assert.False(t, os.SameFile(infoBefore, infoAfterSave), "Save must atomically replace the config file inode")

	oldContent, err := io.ReadAll(openFD)
	require.NoError(t, err)
	assert.Contains(t, string(oldContent), "info")
	assert.NotContains(t, string(oldContent), "error")

	// Verify SaveAs also atomically replaces an existing file with 0600 permissions.
	saveAsPath := filepath.Join(dir, "save-as.yaml")
	require.NoError(t, os.WriteFile(saveAsPath, []byte("logging:\n  level: debug\n"), 0o600))
	saveAsBefore, err := os.Stat(saveAsPath)
	require.NoError(t, err)
	require.NoError(t, mgr.SaveAs(saveAsPath))
	saveAsAfter, err := os.Stat(saveAsPath)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), saveAsAfter.Mode().Perm())
	assert.False(t, os.SameFile(saveAsBefore, saveAsAfter), "SaveAs must atomically replace the target file inode")

	// Verify Delete also atomically replaces the file with 0600 permissions.
	delBefore, err := os.Stat(configPath)
	require.NoError(t, err)
	removed, err := mgr.Delete("logging.level")
	require.NoError(t, err)
	assert.True(t, removed)
	delAfter, err := os.Stat(configPath)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), delAfter.Mode().Perm())
	assert.False(t, os.SameFile(delBefore, delAfter), "Delete must atomically replace the config file inode")

	// Verify SaveAs and Save on a .json config path preserve JSON format selection.
	jsonSaveAsPath := filepath.Join(dir, "config.json")
	require.NoError(t, mgr.SaveAs(jsonSaveAsPath))
	jsonSaveAsBytes, err := os.ReadFile(jsonSaveAsPath)
	require.NoError(t, err)
	assert.True(t, json.Valid(jsonSaveAsBytes), "SaveAs(config.json) must write valid JSON, got: %s", string(jsonSaveAsBytes))

	jsonMgrPath := filepath.Join(dir, "direct.json")
	jsonMgr := NewManager(jsonMgrPath)
	jsonCfg, err := jsonMgr.Load()
	require.NoError(t, err)
	jsonCfg.Logging.Level = "warn"
	require.NoError(t, jsonMgr.Save())
	jsonDirectBytes, err := os.ReadFile(jsonMgrPath)
	require.NoError(t, err)
	assert.True(t, json.Valid(jsonDirectBytes), "Save() on a .json config path must write valid JSON, got: %s", string(jsonDirectBytes))
}

func TestManager_ActionCIOutput_SetSaveAndEnvOverride(t *testing.T) {
	// Cannot use t.Parallel with t.Setenv.
	t.Run("Set and Save persist action.ciOutput across reload", func(t *testing.T) {
		cfgPath := filepath.Join(t.TempDir(), "config.yaml")
		mgr := NewManager(cfgPath)
		cfg, err := mgr.Load()
		require.NoError(t, err)
		assert.Equal(t, "auto", cfg.Action.CIOutput)

		mgr.Set("action.ciOutput", "none")
		assert.Equal(t, "none", cfg.Action.CIOutput)
		require.NoError(t, mgr.Save())

		reloaded, err := NewManager(cfgPath).Load()
		require.NoError(t, err)
		assert.Equal(t, "none", reloaded.Action.CIOutput)

		vals, err := reloaded.Action.ToActionValues()
		require.NoError(t, err)
		assert.Equal(t, "none", vals.CIOutput)
	})

	t.Run("custom env prefix overrides action.ciOutput", func(t *testing.T) {
		t.Setenv("MYCLI_ACTION_CIOUTPUT", "github-actions")
		cfgPath := filepath.Join(t.TempDir(), "config.yaml")
		mgr := NewManager(cfgPath, WithEnvPrefix("mycli"))
		cfg, err := mgr.Load()
		require.NoError(t, err)
		assert.Equal(t, "github-actions", cfg.Action.CIOutput)
	})

	t.Run("Set coerces bool and int values so Save rejects invalid modes", func(t *testing.T) {
		cfgPath := filepath.Join(t.TempDir(), "config.yaml")
		mgr := NewManager(cfgPath)
		_, err := mgr.Load()
		require.NoError(t, err)

		mgr.Set("action.ciOutput", false)
		assert.Equal(t, "false", mgr.Config().Action.CIOutput)
		require.Error(t, mgr.Save())

		mgr.Set("action.ciOutput", 1)
		assert.Equal(t, "1", mgr.Config().Action.CIOutput)
		require.Error(t, mgr.Save())
	})

	t.Run("Set and Save persist action.ciOutput when config.d drop-in fragments are present", func(t *testing.T) {
		dir := t.TempDir()
		dropInDir := filepath.Join(dir, ConfigDirName)
		require.NoError(t, os.MkdirAll(dropInDir, 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(dropInDir, "10-logging.yaml"), []byte("logging:\n  level: info\n"), 0o600))

		cfgPath := filepath.Join(dir, "config.yaml")
		mgr := NewManager(cfgPath)
		_, err := mgr.Load()
		require.NoError(t, err)

		mgr.Set("action.ciOutput", "none")
		require.NoError(t, mgr.Save())

		reloaded, err := NewManager(cfgPath).Load()
		require.NoError(t, err)
		assert.Equal(t, "none", reloaded.Action.CIOutput)
	})
}

func TestManager_DiscoveryAdditionalFileNames(t *testing.T) {
	// Cannot use t.Parallel with t.Setenv in env subtests.
	t.Run("loads additionalFileNames from YAML and recognizes key schema", func(t *testing.T) {
		cfgPath := filepath.Join(t.TempDir(), "config.yaml")
		yamlContent := "discovery:\n  actionFiles:\n    - deploy.yaml\n  additionalFileNames:\n    - pipeline.yaml\n    - workflow.yaml\n"
		require.NoError(t, os.WriteFile(cfgPath, []byte(yamlContent), 0o600))

		mgr := NewManager(cfgPath)
		cfg, err := mgr.Load()
		require.NoError(t, err)
		assert.Equal(t, []string{"deploy.yaml"}, cfg.Discovery.ActionFiles)
		assert.Equal(t, []string{"pipeline.yaml", "workflow.yaml"}, cfg.Discovery.AdditionalFileNames)
		assert.Empty(t, mgr.GetUnknownKeys())
	})

	t.Run("loads additionalFileNames from WithBaseConfig and config.d drop-in", func(t *testing.T) {
		dir := t.TempDir()
		cfgPath := filepath.Join(dir, "config.yaml")
		dropInDir := filepath.Join(dir, ConfigDirName)
		require.NoError(t, os.MkdirAll(dropInDir, 0o700))
		require.NoError(t, os.WriteFile(
			filepath.Join(dropInDir, "10-discovery.yaml"),
			[]byte("discovery:\n  additionalFileNames:\n    - dropin.yaml\n"),
			0o600,
		))

		base := []byte("discovery:\n  additionalFileNames:\n    - base.yaml\n")
		cfg, err := NewManager(cfgPath, WithBaseConfig(base)).Load()
		require.NoError(t, err)
		assert.Equal(t, []string{"dropin.yaml"}, cfg.Discovery.AdditionalFileNames)
	})

	t.Run("loads additionalFileNames from default and embedder environment variables", func(t *testing.T) {
		t.Setenv("SCAFCTL_DISCOVERY_ADDITIONALFILENAMES", "pipeline.yaml, workflow.yaml")
		cfgPath := filepath.Join(t.TempDir(), "missing.yaml")
		cfg, err := NewManager(cfgPath).Load()
		require.NoError(t, err)
		assert.Equal(t, []string{"pipeline.yaml", "workflow.yaml"}, cfg.Discovery.AdditionalFileNames)

		t.Setenv("MYCLI_DISCOVERY_ADDITIONALFILENAMES", "custom-pipeline.yaml")
		embedCfg, err := NewManager(cfgPath, WithEnvPrefix("mycli")).Load()
		require.NoError(t, err)
		assert.Equal(t, []string{"custom-pipeline.yaml"}, embedCfg.Discovery.AdditionalFileNames)
	})

	t.Run("rejects non-bare file names and over-limit lists", func(t *testing.T) {
		invalidCases := []struct {
			name    string
			yaml    string
			wantErr string
		}{
			{
				name:    "parent traversal slash in additionalFileNames",
				yaml:    "discovery:\n  additionalFileNames:\n    - \"../secret.yaml\"\n",
				wantErr: "discovery: additionalFileNames[0]: must be a bare file name without path separators",
			},
			{
				name:    "parent traversal backslash in additionalFileNames",
				yaml:    "discovery:\n  additionalFileNames:\n    - '..\\secret.yaml'\n",
				wantErr: "discovery: additionalFileNames[0]: must be a bare file name without path separators",
			},
			{
				name:    "subdirectory in additionalFileNames",
				yaml:    "discovery:\n  additionalFileNames:\n    - \"ci/pipeline.yaml\"\n",
				wantErr: "discovery: additionalFileNames[0]: must be a bare file name without path separators",
			},
			{
				name:    "dot-dot bare entry in additionalFileNames",
				yaml:    "discovery:\n  additionalFileNames:\n    - \"..\"\n",
				wantErr: `discovery: additionalFileNames[0]: must be a bare file name, not ".."`,
			},
			{
				name:    "empty entry in additionalFileNames",
				yaml:    "discovery:\n  additionalFileNames:\n    - \"pipeline.yaml\"\n    - \"   \"\n",
				wantErr: "discovery: additionalFileNames[1]: must not be empty",
			},
			{
				name:    "path separator in actionFiles",
				yaml:    "discovery:\n  actionFiles:\n    - \"ci/actions.yaml\"\n",
				wantErr: "discovery: actionFiles[0]: must be a bare file name without path separators",
			},
		}

		for _, tc := range invalidCases {
			t.Run(tc.name, func(t *testing.T) {
				cfgPath := filepath.Join(t.TempDir(), "bad.yaml")
				require.NoError(t, os.WriteFile(cfgPath, []byte(tc.yaml), 0o600))

				_, loadErr := NewManager(cfgPath).Load()
				require.Error(t, loadErr)
				assert.ErrorContains(t, loadErr, tc.wantErr)
			})
		}

		overLimit := make([]string, settings.MaxDiscoveryFileNames+1)
		for i := range overLimit {
			overLimit[i] = fmt.Sprintf("extra-%d.yaml", i)
		}
		err := (&Config{Discovery: DiscoveryConfig{AdditionalFileNames: overLimit}}).Validate()
		require.Error(t, err)
		assert.ErrorContains(t, err, "discovery: additionalFileNames: 21 entries exceed the maximum of 20")

		var nilDiscovery *DiscoveryConfig
		assert.NoError(t, nilDiscovery.Validate())
	})

	t.Run("Set and Save keep discovery in sync and reject invalid entries", func(t *testing.T) {
		dir := t.TempDir()
		cfgPath := filepath.Join(dir, "config.yaml")

		mgr := NewManager(cfgPath)
		_, err := mgr.Load()
		require.NoError(t, err)

		mgr.Set("discovery.additionalFileNames", "pipeline.yaml, workflow.yaml")
		mgr.Set("discovery.actionFiles", []string{"deploy.yaml"})
		require.NoError(t, mgr.Save())

		reloaded, err := NewManager(cfgPath).Load()
		require.NoError(t, err)
		assert.Equal(t, []string{"pipeline.yaml", "workflow.yaml"}, reloaded.Discovery.AdditionalFileNames)
		assert.Equal(t, []string{"deploy.yaml"}, reloaded.Discovery.ActionFiles)

		// Invalid entry via Set must fail Save before writing an unloadable file.
		mgr.Set("discovery.additionalFileNames", "../evil.yaml")
		saveErr := mgr.Save()
		require.Error(t, saveErr)
		assert.ErrorContains(t, saveErr, "refusing to save invalid config")

		// Existing valid file on disk remains intact and loadable.
		stillValid, err := NewManager(cfgPath).Load()
		require.NoError(t, err)
		assert.Equal(t, []string{"pipeline.yaml", "workflow.yaml"}, stillValid.Discovery.AdditionalFileNames)

		// Also verify Set + Save persists user overrides when config.d drop-ins exist.
		dropDir := t.TempDir()
		dropCfgPath := filepath.Join(dropDir, "config.yaml")
		require.NoError(t, os.MkdirAll(filepath.Join(dropDir, ConfigDirName), 0o700))
		require.NoError(t, os.WriteFile(
			filepath.Join(dropDir, ConfigDirName, "10-logging.yaml"),
			[]byte("logging:\n  level: info\n"),
			0o600,
		))
		dropMgr := NewManager(dropCfgPath)
		_, err = dropMgr.Load()
		require.NoError(t, err)
		dropMgr.Set("discovery.additionalFileNames", "custom.yaml")
		require.NoError(t, dropMgr.Save())

		dropReloaded, err := NewManager(dropCfgPath).Load()
		require.NoError(t, err)
		assert.Equal(t, []string{"custom.yaml"}, dropReloaded.Discovery.AdditionalFileNames)
	})

	t.Run("clearing discovery lists via Set persists empty overrides over config.d and base config without unrelated keys", func(t *testing.T) {
		// 1. Clear additionalFileNames inherited from config.d while leaving inherited actionFiles untouched.
		dropDir := t.TempDir()
		dropCfgPath := filepath.Join(dropDir, "config.yaml")
		saveAsPath := filepath.Join(dropDir, "saved-as.yaml")
		require.NoError(t, os.MkdirAll(filepath.Join(dropDir, ConfigDirName), 0o700))
		require.NoError(t, os.WriteFile(
			filepath.Join(dropDir, ConfigDirName, "10-discovery.yaml"),
			[]byte("discovery:\n  actionFiles:\n    - dropin-actions.yaml\n  additionalFileNames:\n    - dropin-pipeline.yaml\n"),
			0o600,
		))

		mgr := NewManager(dropCfgPath)
		loaded, err := mgr.Load()
		require.NoError(t, err)
		assert.Equal(t, []string{"dropin-actions.yaml"}, loaded.Discovery.ActionFiles)
		assert.Equal(t, []string{"dropin-pipeline.yaml"}, loaded.Discovery.AdditionalFileNames)

		mgr.Set("discovery.additionalFileNames", "")
		require.NoError(t, mgr.SaveAs(saveAsPath))
		require.NoError(t, mgr.Save())

		// Verify raw persisted YAML keeps additionalFileNames: [] and omits untouched actionFiles.
		for _, p := range []string{dropCfgPath, saveAsPath} {
			rawBytes, readErr := os.ReadFile(p)
			require.NoError(t, readErr)
			var rawMap map[string]any
			require.NoError(t, yaml.Unmarshal(rawBytes, &rawMap))
			discMap, ok := rawMap["discovery"].(map[string]any)
			require.True(t, ok, "expected discovery section in %s: %s", p, string(rawBytes))
			assert.Equal(t, []any{}, discMap["additionalFileNames"])
			_, hasActionFiles := discMap["actionFiles"]
			assert.False(t, hasActionFiles, "untouched drop-in actionFiles must remain pruned in %s", p)

			reloaded, reloadErr := NewManager(p).Load()
			require.NoError(t, reloadErr)
			assert.Empty(t, reloaded.Discovery.AdditionalFileNames)
			assert.Equal(t, []string{"dropin-actions.yaml"}, reloaded.Discovery.ActionFiles)
		}

		// Subsequent unrelated Save must keep the persisted empty override intact.
		mgr2 := NewManager(dropCfgPath)
		_, err = mgr2.Load()
		require.NoError(t, err)
		mgr2.Set("logging.level", "debug")
		require.NoError(t, mgr2.Save())

		reloadedAfterUnrelated, err := NewManager(dropCfgPath).Load()
		require.NoError(t, err)
		assert.Empty(t, reloadedAfterUnrelated.Discovery.AdditionalFileNames)
		assert.Equal(t, []string{"dropin-actions.yaml"}, reloadedAfterUnrelated.Discovery.ActionFiles)

		// Delete removes the empty override so config.d names apply again.
		removed, err := mgr2.Delete("discovery.additionalFileNames")
		require.NoError(t, err)
		assert.True(t, removed)
		restored, err := NewManager(dropCfgPath).Load()
		require.NoError(t, err)
		assert.Equal(t, []string{"dropin-pipeline.yaml"}, restored.Discovery.AdditionalFileNames)

		// 2. Clear actionFiles inherited from config.d while leaving additionalFileNames untouched.
		mgr3 := NewManager(dropCfgPath)
		_, err = mgr3.Load()
		require.NoError(t, err)
		mgr3.Set("discovery.actionFiles", "")
		require.NoError(t, mgr3.Save())

		rawBytes3, err := os.ReadFile(dropCfgPath)
		require.NoError(t, err)
		var rawMap3 map[string]any
		require.NoError(t, yaml.Unmarshal(rawBytes3, &rawMap3))
		discMap3, ok := rawMap3["discovery"].(map[string]any)
		require.True(t, ok)
		assert.Equal(t, []any{}, discMap3["actionFiles"])
		_, hasAdditional := discMap3["additionalFileNames"]
		assert.False(t, hasAdditional, "untouched drop-in additionalFileNames must remain pruned")

		reloadedActionCleared, err := NewManager(dropCfgPath).Load()
		require.NoError(t, err)
		assert.Empty(t, reloadedActionCleared.Discovery.ActionFiles)
		assert.Equal(t, []string{"dropin-pipeline.yaml"}, reloadedActionCleared.Discovery.AdditionalFileNames)

		// 3. Clear discovery lists inherited from WithBaseConfig (no config.d).
		baseDir := t.TempDir()
		baseCfgPath := filepath.Join(baseDir, "config.yaml")
		baseYAML := []byte("discovery:\n  actionFiles:\n    - base-actions.yaml\n  additionalFileNames:\n    - base-pipeline.yaml\n")
		baseMgr := NewManager(baseCfgPath, WithBaseConfig(baseYAML))
		_, err = baseMgr.Load()
		require.NoError(t, err)
		baseMgr.Set("discovery.actionFiles", "")
		baseMgr.Set("discovery.additionalFileNames", []string{})
		require.NoError(t, baseMgr.Save())
		assert.Empty(t, baseMgr.Get("discovery.actionFiles"))
		assert.Empty(t, baseMgr.Get("discovery.additionalFileNames"))

		baseReloaded, err := NewManager(baseCfgPath, WithBaseConfig(baseYAML)).Load()
		require.NoError(t, err)
		assert.Empty(t, baseReloaded.Discovery.ActionFiles)
		assert.Empty(t, baseReloaded.Discovery.AdditionalFileNames)

		// 4. Saving unrelated keys when discovery is absent writes no discovery section.
		cleanDir := t.TempDir()
		cleanCfgPath := filepath.Join(cleanDir, "config.yaml")
		require.NoError(t, os.MkdirAll(filepath.Join(cleanDir, ConfigDirName), 0o700))
		require.NoError(t, os.WriteFile(
			filepath.Join(cleanDir, ConfigDirName, "10-logging.yaml"),
			[]byte("logging:\n  level: info\n"),
			0o600,
		))
		cleanMgr := NewManager(cleanCfgPath)
		_, err = cleanMgr.Load()
		require.NoError(t, err)
		cleanMgr.Set("settings.quiet", true)
		require.NoError(t, cleanMgr.Save())

		cleanRaw, err := os.ReadFile(cleanCfgPath)
		require.NoError(t, err)
		var cleanMap map[string]any
		require.NoError(t, yaml.Unmarshal(cleanRaw, &cleanMap))
		_, hasDiscovery := cleanMap["discovery"]
		assert.False(t, hasDiscovery, "absent discovery settings must not be written on unrelated save")
	})
}

func TestAPIServerConfig_PluginsAndSandboxValidation(t *testing.T) {
	t.Parallel()

	t.Run("omitted deniedPlugins loads as nil while empty slice loads as non-nil empty", func(t *testing.T) {
		t.Parallel()
		omittedPath := filepath.Join(t.TempDir(), "omitted.yaml")
		require.NoError(t, os.WriteFile(omittedPath, []byte("version: 1\napiServer:\n  port: 8080\n"), 0o600))
		cfgOmitted, err := NewManager(omittedPath).Load()
		require.NoError(t, err)
		assert.Nil(t, cfgOmitted.APIServer.Plugins.DeniedPlugins)
		assert.Equal(t, []string{"exec"}, DefaultAPIDeniedPlugins())

		emptyPath := filepath.Join(t.TempDir(), "empty.yaml")
		require.NoError(t, os.WriteFile(emptyPath, []byte("version: 1\napiServer:\n  plugins:\n    deniedPlugins: []\n"), 0o600))
		cfgEmpty, err := NewManager(emptyPath).Load()
		require.NoError(t, err)
		require.NotNil(t, cfgEmpty.APIServer.Plugins.DeniedPlugins)
		assert.Empty(t, cfgEmpty.APIServer.Plugins.DeniedPlugins)
	})

	t.Run("validates deniedPlugins, allowedEnvPrefixes, and allowedUpstreamHosts", func(t *testing.T) {
		t.Parallel()
		validCfg := APIServerConfig{
			Plugins: APIPluginConfig{
				DeniedPlugins: []string{"exec", "official/exec", "internal/*"},
			},
			Sandbox: APISandboxConfig{
				AllowedEnvPrefixes: []string{settings.SafeEnvPrefix("mycli") + "_", "APP_PUBLIC_"},
				AllowedUpstreamHosts: []string{
					"api.example.com",
					"api.example.com:8443",
					"*.internal.example.com",
					"https://graph.example.com",
					"https://*.corp.example.com:9443",
					"http://127.0.0.1:18080",
					"http://[::1]:18080",
				},
			},
		}
		require.NoError(t, validCfg.Validate())
		assert.True(t, validCfg.Sandbox.IsEnvAllowed("MYCLI_REGION"))
		assert.True(t, validCfg.Sandbox.IsEnvAllowed("APP_PUBLIC_NAME"))
		assert.False(t, validCfg.Sandbox.IsEnvAllowed("AWS_SECRET_ACCESS_KEY"))

		// Verify SanitizeConfig preserves Plugins.DeniedPlugins and Sandbox slices without aliasing.
		sanitized := SanitizeConfig(&Config{APIServer: validCfg})
		assert.Equal(t, validCfg.Plugins.DeniedPlugins, sanitized.APIServer.Plugins.DeniedPlugins)
		assert.Equal(t, validCfg.Sandbox.AllowedEnvPrefixes, sanitized.APIServer.Sandbox.AllowedEnvPrefixes)
		assert.Equal(t, validCfg.Sandbox.AllowedUpstreamHosts, sanitized.APIServer.Sandbox.AllowedUpstreamHosts)
	})

	t.Run("rejects malformed deniedPlugins and sandbox entries", func(t *testing.T) {
		t.Parallel()
		badCases := []struct {
			name string
			cfg  APIServerConfig
		}{
			{
				name: "uppercase denied plugin",
				cfg:  APIServerConfig{Plugins: APIPluginConfig{DeniedPlugins: []string{"Exec"}}},
			},
			{
				name: "wildcard without catalog",
				cfg:  APIServerConfig{Plugins: APIPluginConfig{DeniedPlugins: []string{"*"}}},
			},
			{
				name: "invalid env prefix starting with digit",
				cfg:  APIServerConfig{Sandbox: APISandboxConfig{AllowedEnvPrefixes: []string{"1BAD"}}},
			},
			{
				name: "upstream host with path",
				cfg:  APIServerConfig{Sandbox: APISandboxConfig{AllowedUpstreamHosts: []string{"https://api.example.com/v1"}}},
			},
			{
				name: "upstream host with unsupported scheme",
				cfg:  APIServerConfig{Sandbox: APISandboxConfig{AllowedUpstreamHosts: []string{"ftp://api.example.com"}}},
			},
			{
				name: "upstream host with wildcard IP",
				cfg:  APIServerConfig{Sandbox: APISandboxConfig{AllowedUpstreamHosts: []string{"*.0.0.1"}}},
			},
		}
		for _, tc := range badCases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				require.Error(t, tc.cfg.Validate())
			})
		}
	})

	t.Run("MatchAllowedUpstreamURL enforces scheme, host, wildcard, and port", func(t *testing.T) {
		t.Parallel()
		patterns := []string{
			"https://api.example.com",
			"https://*.sub.example.com:8443",
			"bare.example.com",
			"http://127.0.0.1:18080",
		}
		assert.NoError(t, MatchAllowedUpstreamURL("https://api.example.com/v1/users", patterns))
		assert.NoError(t, MatchAllowedUpstreamURL("https://api.example.com:443/v1/users", patterns))
		assert.Error(t, MatchAllowedUpstreamURL("http://api.example.com/v1/users", patterns), "http downgrade must fail https pattern")
		assert.Error(t, MatchAllowedUpstreamURL("https://api.example.com:8443/v1/users", patterns), "non-default port must fail")
		assert.NoError(t, MatchAllowedUpstreamURL("https://a.b.sub.example.com:8443/ok", patterns))
		assert.Error(t, MatchAllowedUpstreamURL("https://sub.example.com:8443/apex", patterns), "apex must not match *.sub.example.com")
		assert.NoError(t, MatchAllowedUpstreamURL("http://bare.example.com:9090/any", patterns))
		assert.NoError(t, MatchAllowedUpstreamURL("http://127.0.0.1:18080/local", patterns))
		assert.Error(t, MatchAllowedUpstreamURL("http://127.0.0.1:19999/local", patterns))
	})
}

func TestAPIPluginConfig_DeniedPluginsMarshalRoundTripAndBounds(t *testing.T) {
	t.Parallel()

	t.Run("JSON and YAML round-trip distinguish nil vs explicit empty slice", func(t *testing.T) {
		t.Parallel()

		// Nil (omitted) stays nil across JSON and YAML marshal/unmarshal.
		omitted := APIPluginConfig{}
		jsonBytes, err := json.Marshal(omitted)
		require.NoError(t, err)
		assert.Equal(t, "{}", string(jsonBytes))
		var fromJSONOmitted APIPluginConfig
		require.NoError(t, json.Unmarshal(jsonBytes, &fromJSONOmitted))
		assert.Nil(t, fromJSONOmitted.DeniedPlugins)

		yamlBytes, err := yaml.Marshal(omitted)
		require.NoError(t, err)
		var fromYAMLOmitted APIPluginConfig
		require.NoError(t, yaml.Unmarshal(yamlBytes, &fromYAMLOmitted))
		assert.Nil(t, fromYAMLOmitted.DeniedPlugins)

		// Explicit empty slice ([]string{}) emits deniedPlugins: [] and reloads non-nil.
		explicitClear := APIPluginConfig{DeniedPlugins: []string{}}
		jsonClear, err := json.Marshal(explicitClear)
		require.NoError(t, err)
		assert.Contains(t, string(jsonClear), `"deniedPlugins":[]`)
		var fromJSONClear APIPluginConfig
		require.NoError(t, json.Unmarshal(jsonClear, &fromJSONClear))
		require.NotNil(t, fromJSONClear.DeniedPlugins)
		assert.Empty(t, fromJSONClear.DeniedPlugins)

		yamlClear, err := yaml.Marshal(explicitClear)
		require.NoError(t, err)
		assert.Contains(t, string(yamlClear), "deniedPlugins: []")
		var fromYAMLClear APIPluginConfig
		require.NoError(t, yaml.Unmarshal(yamlClear, &fromYAMLClear))
		require.NotNil(t, fromYAMLClear.DeniedPlugins)
		assert.Empty(t, fromYAMLClear.DeniedPlugins)

		// Full Config YAML round-trip must also preserve an explicit empty
		// DeniedPlugins slice despite omitempty on APIServerConfig.Plugins.
		fullWithEmptyDeny := Config{
			APIServer: APIServerConfig{
				Plugins: APIPluginConfig{DeniedPlugins: []string{}},
			},
		}
		fullYAML, err := yaml.Marshal(fullWithEmptyDeny)
		require.NoError(t, err)
		assert.Contains(t, string(fullYAML), "deniedPlugins: []")
		var roundTripCfg Config
		require.NoError(t, yaml.Unmarshal(fullYAML, &roundTripCfg))
		require.NotNil(t, roundTripCfg.APIServer.Plugins.DeniedPlugins)
		assert.Empty(t, roundTripCfg.APIServer.Plugins.DeniedPlugins)

		defaultYAML, err := yaml.Marshal(Config{})
		require.NoError(t, err)
		var roundTripDefault Config
		require.NoError(t, yaml.Unmarshal(defaultYAML, &roundTripDefault))
		assert.Nil(t, roundTripDefault.APIServer.Plugins.DeniedPlugins)
	})

	t.Run("enforces MaxAPI slice and string length bounds and IPv6 syntax", func(t *testing.T) {
		t.Parallel()

		tooManyPlugins := make([]string, MaxAPIPluginListEntries+1)
		for i := range tooManyPlugins {
			tooManyPlugins[i] = fmt.Sprintf("official/p%d", i)
		}
		require.Error(t, (&APIPluginConfig{AllowedPlugins: tooManyPlugins}).Validate())
		require.Error(t, (&APIPluginConfig{DeniedPlugins: tooManyPlugins}).Validate())

		tooManyCats := make([]string, MaxAPIAllowedCatalogs+1)
		for i := range tooManyCats {
			tooManyCats[i] = fmt.Sprintf("cat-%d", i)
		}
		require.Error(t, (&APIPluginConfig{AllowedCatalogs: tooManyCats}).Validate())

		tooManyEnv := make([]string, MaxAPISandboxEnvPrefixes+1)
		for i := range tooManyEnv {
			tooManyEnv[i] = fmt.Sprintf("P%d_", i)
		}
		require.Error(t, (&APISandboxConfig{AllowedEnvPrefixes: tooManyEnv}).Validate())

		tooManyHosts := make([]string, MaxAPISandboxUpstreamHosts+1)
		for i := range tooManyHosts {
			tooManyHosts[i] = fmt.Sprintf("h%d.example.com", i)
		}
		require.Error(t, (&APISandboxConfig{AllowedUpstreamHosts: tooManyHosts}).Validate())

		assert.NoError(t, ValidateAllowedUpstreamHost("[::1]"))
		assert.NoError(t, ValidateAllowedUpstreamHost("[::1]:8443"))
		assert.Error(t, ValidateAllowedUpstreamHost("::1"))
		assert.Error(t, ValidateAllowedUpstreamHost("[not-an-ip]:8443"))
	})
}

func BenchmarkMatchAllowedUpstreamURL(b *testing.B) {
	patterns := []string{
		"https://api.example.com",
		"https://*.internal.example.com",
		"http://127.0.0.1:18080",
	}
	for b.Loop() {
		if err := MatchAllowedUpstreamURL("https://svc.internal.example.com/v1/items", patterns); err != nil {
			b.Fatal(err)
		}
	}
}

<<<<<<< HEAD
func TestManager_APIRequestContext_LoadEnvEmbedderAndSetSave(t *testing.T) {
	t.Run("loads YAML and trims SCAFCTL env overrides", func(t *testing.T) {
		dir := t.TempDir()
		cfgPath := filepath.Join(dir, "config.yaml")
		require.NoError(t, os.WriteFile(cfgPath, []byte(`version: 1
apiServer:
  requestContext:
    allowedHeaders:
      - x-from-yaml
    includePII: false
    trustProxy: false
`), 0o600))

		t.Setenv("SCAFCTL_APISERVER_REQUESTCONTEXT_ALLOWEDHEADERS", "x-tenant-id, x-correlation-id")
		t.Setenv("SCAFCTL_APISERVER_REQUESTCONTEXT_INCLUDEPII", "true")
		t.Setenv("SCAFCTL_APISERVER_REQUESTCONTEXT_TRUSTPROXY", "true")

		mgr := NewManager(cfgPath)
		cfg, err := mgr.Load()
		require.NoError(t, err)
		assert.Equal(t, []string{"x-tenant-id", "x-correlation-id"}, cfg.APIServer.RequestContext.AllowedHeaders)
		assert.True(t, cfg.APIServer.RequestContext.IncludePII)
		assert.True(t, cfg.APIServer.RequestContext.TrustProxy)
	})

	t.Run("supports custom embedder env prefix WithEnvPrefix", func(t *testing.T) {
		dir := t.TempDir()
		cfgPath := filepath.Join(dir, "config.yaml")

		t.Setenv("MYCLI_APISERVER_REQUESTCONTEXT_ALLOWEDHEADERS", "x-embedder-id")
		t.Setenv("MYCLI_APISERVER_REQUESTCONTEXT_INCLUDEPII", "true")

		mgr := NewManager(cfgPath, WithEnvPrefix("MYCLI"))
		cfg, err := mgr.Load()
		require.NoError(t, err)
		assert.Equal(t, []string{"x-embedder-id"}, cfg.APIServer.RequestContext.AllowedHeaders)
		assert.True(t, cfg.APIServer.RequestContext.IncludePII)
	})

	t.Run("Manager.Set and Save reject sensitive headers and persist valid ones", func(t *testing.T) {
		dir := t.TempDir()
		cfgPath := filepath.Join(dir, "config.yaml")

		mgr := NewManager(cfgPath)
		_, err := mgr.Load()
		require.NoError(t, err)

		mgr.Set("apiServer.requestContext.allowedHeaders", "Authorization")
		err = mgr.Save()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "requestContext: allowedHeaders")

		mgr.Set("apiServer.requestContext.allowedHeaders", "x-tenant-id, x-request-source")
		mgr.Set("apiServer.requestContext.includePII", true)
		mgr.Set("apiServer.requestContext.trustProxy", true)
		require.NoError(t, mgr.Save())

		reloadedMgr := NewManager(cfgPath)
		reloaded, err := reloadedMgr.Load()
		require.NoError(t, err)
		assert.Equal(t, []string{"x-tenant-id", "x-request-source"}, reloaded.APIServer.RequestContext.AllowedHeaders)
		assert.True(t, reloaded.APIServer.RequestContext.IncludePII)
		assert.True(t, reloaded.APIServer.RequestContext.TrustProxy)
	})

	t.Run("clearing RequestContext fields on loaded Config persists revoked policy via Save and SaveAs", func(t *testing.T) {
		dir := t.TempDir()
		cfgPath := filepath.Join(dir, "config.yaml")
		saveAsPath := filepath.Join(dir, "saved-copy.yaml")
		require.NoError(t, os.WriteFile(cfgPath, []byte(`version: 1
apiServer:
  requestContext:
    allowedHeaders:
      - x-tenant-id
    includePII: true
    trustProxy: true
`), 0o600))

		mgr := NewManager(cfgPath)
		cfg, err := mgr.Load()
		require.NoError(t, err)
		require.Equal(t, []string{"x-tenant-id"}, cfg.APIServer.RequestContext.AllowedHeaders)
		require.True(t, cfg.APIServer.RequestContext.IncludePII)
		require.True(t, cfg.APIServer.RequestContext.TrustProxy)

		// Revoke all three settings directly on the returned Config struct.
		cfg.APIServer.RequestContext = APIRequestContextConfig{}

		require.NoError(t, mgr.SaveAs(saveAsPath))
		require.NoError(t, mgr.Save())

		for _, path := range []string{cfgPath, saveAsPath} {
			checkMgr := NewManager(path)
			reloaded, loadErr := checkMgr.Load()
			require.NoError(t, loadErr)
			assert.Empty(t, reloaded.APIServer.RequestContext.AllowedHeaders)
			assert.False(t, reloaded.APIServer.RequestContext.IncludePII)
			assert.False(t, reloaded.APIServer.RequestContext.TrustProxy)
		}
	})

	t.Run("config.d drop-in requestContext prunes on unrelated Save and persists explicit revocation", func(t *testing.T) {
		dir := t.TempDir()
		cfgPath := filepath.Join(dir, "config.yaml")
		dropInDir := filepath.Join(dir, "config.d")
		require.NoError(t, os.MkdirAll(dropInDir, 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(dropInDir, "10-api.yaml"), []byte(`apiServer:
  requestContext:
    allowedHeaders:
      - x-tenant-id
    includePII: true
`), 0o600))

		// Unrelated Save must not bake config.d requestContext or unset trustProxy into config.yaml.
		mgr := NewManager(cfgPath)
		cfg, err := mgr.Load()
		require.NoError(t, err)
		require.Equal(t, []string{"x-tenant-id"}, cfg.APIServer.RequestContext.AllowedHeaders)
		require.True(t, cfg.APIServer.RequestContext.IncludePII)
		require.False(t, cfg.APIServer.RequestContext.TrustProxy)

		mgr.Set("logging.level", "debug")
		require.NoError(t, mgr.Save())
		savedUnchanged, err := os.ReadFile(cfgPath)
		require.NoError(t, err)
		assert.NotContains(t, string(savedUnchanged), "requestContext")
		assert.NotContains(t, string(savedUnchanged), "trustProxy")

		// Explicitly revoking RequestContext on Config persists zero overrides over config.d.
		cfg.APIServer.RequestContext = APIRequestContextConfig{}
		require.NoError(t, mgr.Save())

		savedRevoked, err := os.ReadFile(cfgPath)
		require.NoError(t, err)
		assert.NotContains(t, string(savedRevoked), "trustProxy")

		reloadedMgr := NewManager(cfgPath)
		reloaded, err := reloadedMgr.Load()
		require.NoError(t, err)
		assert.Empty(t, reloaded.APIServer.RequestContext.AllowedHeaders)
		assert.False(t, reloaded.APIServer.RequestContext.IncludePII)
		assert.False(t, reloaded.APIServer.RequestContext.TrustProxy)
	})
}

func requireSymlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlinks unavailable on Windows without developer mode: %v", err)
		}
		require.NoError(t, err)
	}
}

func TestWritePrivateConfigFileAtomic(t *testing.T) {
	t.Parallel()

	type setupResult struct {
		target        string
		resolvedPath  string
		expectSymlink bool
		expectedLink  string
		extraLinks    map[string]string
		checkNewInode bool
		inodeBefore   os.FileInfo
	}

	tests := []struct {
		name        string
		setup       func(t *testing.T, root string) setupResult
		wantErrPart string
	}{
		{
			name: "empty target returns error",
			setup: func(_ *testing.T, _ string) setupResult {
				return setupResult{target: ""}
			},
			wantErrPart: "no config file path available",
		},
		{
			name: "new regular file",
			setup: func(_ *testing.T, root string) setupResult {
				p := filepath.Join(root, "config.yaml")
				return setupResult{target: p, resolvedPath: p}
			},
		},
		{
			name: "existing regular file replaced atomically",
			setup: func(t *testing.T, root string) setupResult {
				p := filepath.Join(root, "config.yaml")
				require.NoError(t, os.WriteFile(p, []byte("logging:\n  level: info\n"), 0o600))
				before, err := os.Stat(p)
				require.NoError(t, err)
				return setupResult{
					target:        p,
					resolvedPath:  p,
					checkNewInode: true,
					inodeBefore:   before,
				}
			},
		},
		{
			name: "absolute symlink to existing target file",
			setup: func(t *testing.T, root string) setupResult {
				dotfilesDir := filepath.Join(root, "dotfiles")
				configDir := filepath.Join(root, "config")
				require.NoError(t, os.MkdirAll(dotfilesDir, 0o700))
				require.NoError(t, os.MkdirAll(configDir, 0o700))

				realFile := filepath.Join(dotfilesDir, "config.yaml")
				require.NoError(t, os.WriteFile(realFile, []byte("logging:\n  level: info\n"), 0o600))
				before, err := os.Stat(realFile)
				require.NoError(t, err)

				link := filepath.Join(configDir, "config.yaml")
				requireSymlink(t, realFile, link)

				return setupResult{
					target:        link,
					resolvedPath:  realFile,
					expectSymlink: true,
					expectedLink:  realFile,
					checkNewInode: true,
					inodeBefore:   before,
				}
			},
		},
		{
			name: "relative symlink to existing target file",
			setup: func(t *testing.T, root string) setupResult {
				dotfilesDir := filepath.Join(root, "dotfiles")
				configDir := filepath.Join(root, "config")
				require.NoError(t, os.MkdirAll(dotfilesDir, 0o700))
				require.NoError(t, os.MkdirAll(configDir, 0o700))

				realFile := filepath.Join(dotfilesDir, "config.yaml")
				require.NoError(t, os.WriteFile(realFile, []byte("logging:\n  level: info\n"), 0o600))
				before, err := os.Stat(realFile)
				require.NoError(t, err)

				relTarget := filepath.Join("..", "dotfiles", "config.yaml")
				link := filepath.Join(configDir, "config.yaml")
				requireSymlink(t, relTarget, link)

				return setupResult{
					target:        link,
					resolvedPath:  realFile,
					expectSymlink: true,
					expectedLink:  relTarget,
					checkNewInode: true,
					inodeBefore:   before,
				}
			},
		},
		{
			name: "chained symlinks preserved and final target updated",
			setup: func(t *testing.T, root string) setupResult {
				dotfilesDir := filepath.Join(root, "dotfiles")
				stageDir := filepath.Join(root, "stage")
				configDir := filepath.Join(root, "config")
				require.NoError(t, os.MkdirAll(dotfilesDir, 0o700))
				require.NoError(t, os.MkdirAll(stageDir, 0o700))
				require.NoError(t, os.MkdirAll(configDir, 0o700))

				realFile := filepath.Join(dotfilesDir, "config.yaml")
				require.NoError(t, os.WriteFile(realFile, []byte("logging:\n  level: info\n"), 0o600))
				before, err := os.Stat(realFile)
				require.NoError(t, err)

				midLink := filepath.Join(stageDir, "mid.yaml")
				requireSymlink(t, realFile, midLink)

				relMid := filepath.Join("..", "stage", "mid.yaml")
				topLink := filepath.Join(configDir, "config.yaml")
				requireSymlink(t, relMid, topLink)

				return setupResult{
					target:        topLink,
					resolvedPath:  realFile,
					expectSymlink: true,
					expectedLink:  relMid,
					extraLinks:    map[string]string{midLink: realFile},
					checkNewInode: true,
					inodeBefore:   before,
				}
			},
		},
		{
			name: "broken dangling symlink returns error and stays intact",
			setup: func(t *testing.T, root string) setupResult {
				missing := filepath.Join(root, "dotfiles", "missing.yaml")
				link := filepath.Join(root, "config.yaml")
				requireSymlink(t, missing, link)
				return setupResult{
					target:        link,
					resolvedPath:  missing,
					expectSymlink: true,
					expectedLink:  missing,
				}
			},
			wantErrPart: "resolving symlinked config file",
		},
		{
			name: "cyclic symlink returns error and stays intact",
			setup: func(t *testing.T, root string) setupResult {
				linkA := filepath.Join(root, "a.yaml")
				linkB := filepath.Join(root, "b.yaml")
				requireSymlink(t, linkB, linkA)
				requireSymlink(t, linkA, linkB)
				return setupResult{
					target:        linkA,
					expectSymlink: true,
					expectedLink:  linkB,
					extraLinks:    map[string]string{linkB: linkA},
				}
			},
			wantErrPart: "resolving symlinked config file",
		},
		{
			name: "symlink to directory returns error and stays intact",
			setup: func(t *testing.T, root string) setupResult {
				dirTarget := filepath.Join(root, "target-dir")
				require.NoError(t, os.MkdirAll(dirTarget, 0o700))
				link := filepath.Join(root, "config.yaml")
				requireSymlink(t, dirTarget, link)
				return setupResult{
					target:        link,
					expectSymlink: true,
					expectedLink:  dirTarget,
				}
			},
			wantErrPart: "resolves to a non-regular file",
		},
		{
			name: "symlink to device node returns error and stays intact",
			setup: func(t *testing.T, root string) setupResult {
				if runtime.GOOS == "windows" {
					t.Skip("POSIX /dev/null device node test only")
				}
				link := filepath.Join(root, "config.yaml")
				requireSymlink(t, "/dev/null", link)
				return setupResult{
					target:        link,
					expectSymlink: true,
					expectedLink:  "/dev/null",
				}
			},
			wantErrPart: "resolves to a non-regular file",
		},
		{
			name: "non-not-exist lstat error returns error",
			setup: func(_ *testing.T, root string) setupResult {
				return setupResult{target: filepath.Join(root, "bad\x00config.yaml")}
			},
			wantErrPart: "statting config file",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			s := tt.setup(t, root)

			wantContent := []byte("logging:\n  level: debug\n")
			err := writePrivateConfigFileAtomic(s.target, wantContent)

			if tt.wantErrPart != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErrPart)

				if s.expectSymlink {
					fi, lstatErr := os.Lstat(s.target)
					require.NoError(t, lstatErr)
					assert.NotZero(t, fi.Mode()&os.ModeSymlink, "symlink must remain intact on error")
					gotLink, rlErr := os.Readlink(s.target)
					require.NoError(t, rlErr)
					assert.Equal(t, s.expectedLink, gotLink)
				}
				for linkPath, wantTarget := range s.extraLinks {
					fi, lstatErr := os.Lstat(linkPath)
					require.NoError(t, lstatErr)
					assert.NotZero(t, fi.Mode()&os.ModeSymlink)
					gotLink, rlErr := os.Readlink(linkPath)
					require.NoError(t, rlErr)
					assert.Equal(t, wantTarget, gotLink)
				}
				if s.resolvedPath != "" {
					_, statErr := os.Lstat(s.resolvedPath)
					assert.True(t, os.IsNotExist(statErr), "dangling target must not be created")
				}
				return
			}

			require.NoError(t, err)

			if s.expectSymlink {
				fi, lstatErr := os.Lstat(s.target)
				require.NoError(t, lstatErr)
				assert.NotZero(t, fi.Mode()&os.ModeSymlink, "symlink must be preserved after write")
				gotLink, rlErr := os.Readlink(s.target)
				require.NoError(t, rlErr)
				assert.Equal(t, s.expectedLink, gotLink)
			}
			for linkPath, wantTarget := range s.extraLinks {
				fi, lstatErr := os.Lstat(linkPath)
				require.NoError(t, lstatErr)
				assert.NotZero(t, fi.Mode()&os.ModeSymlink)
				gotLink, rlErr := os.Readlink(linkPath)
				require.NoError(t, rlErr)
				assert.Equal(t, wantTarget, gotLink)
			}

			gotViaTarget, err := os.ReadFile(s.target)
			require.NoError(t, err)
			assert.Equal(t, wantContent, gotViaTarget)

			gotResolved, err := os.ReadFile(s.resolvedPath)
			require.NoError(t, err)
			assert.Equal(t, wantContent, gotResolved)

			if runtime.GOOS != "windows" {
				resolvedInfo, statErr := os.Stat(s.resolvedPath)
				require.NoError(t, statErr)
				assert.Equal(t, os.FileMode(0o600), resolvedInfo.Mode().Perm())
				if s.checkNewInode {
					assert.False(t, os.SameFile(s.inodeBefore, resolvedInfo), "target file must be atomically replaced")
				}
			}
		})
	}
}

func TestManager_SymlinkedConfig_Save_SaveAs_Delete(t *testing.T) {
	t.Parallel()

	t.Run("Save, SaveAs, and Delete preserve symlinked config files", func(t *testing.T) {
		t.Parallel()

		root := t.TempDir()
		dotfilesDir := filepath.Join(root, "dotfiles")
		configDir := filepath.Join(root, "xdg", "mycli")
		require.NoError(t, os.MkdirAll(dotfilesDir, 0o700))
		require.NoError(t, os.MkdirAll(configDir, 0o700))

		realConfig := filepath.Join(dotfilesDir, "config.yaml")
		require.NoError(t, os.WriteFile(realConfig, []byte("logging:\n  level: info\n"), 0o600))

		linkConfig := filepath.Join(configDir, "config.yaml")
		requireSymlink(t, realConfig, linkConfig)

		mgr := NewManager(linkConfig, WithAppName("mycli"))
		cfg, err := mgr.Load()
		require.NoError(t, err)
		assert.Equal(t, "info", cfg.Logging.Level)

		// Save through the direct (no drop-in) writeConfig path.
		mgr.Set("logging.level", "debug")
		require.NoError(t, mgr.Save())

		fi, err := os.Lstat(linkConfig)
		require.NoError(t, err)
		assert.NotZero(t, fi.Mode()&os.ModeSymlink, "Manager.Save must preserve symlink")

		targetData, err := os.ReadFile(realConfig)
		require.NoError(t, err)
		assert.Contains(t, string(targetData), "debug")
		if runtime.GOOS != "windows" {
			targetInfo, statErr := os.Stat(realConfig)
			require.NoError(t, statErr)
			assert.Equal(t, os.FileMode(0o600), targetInfo.Mode().Perm())
		}

		// SaveAs onto another symlinked target.
		realSaveAs := filepath.Join(dotfilesDir, "save-as.yaml")
		require.NoError(t, os.WriteFile(realSaveAs, []byte("logging:\n  level: warn\n"), 0o600))
		linkSaveAs := filepath.Join(configDir, "save-as.yaml")
		requireSymlink(t, realSaveAs, linkSaveAs)

		require.NoError(t, mgr.SaveAs(linkSaveAs))
		saveAsInfo, err := os.Lstat(linkSaveAs)
		require.NoError(t, err)
		assert.NotZero(t, saveAsInfo.Mode()&os.ModeSymlink, "Manager.SaveAs must preserve symlink")
		saveAsData, err := os.ReadFile(realSaveAs)
		require.NoError(t, err)
		assert.Contains(t, string(saveAsData), "debug")

		// Delete through the symlinked config path.
		removed, err := mgr.Delete("logging.level")
		require.NoError(t, err)
		assert.True(t, removed)
		delInfo, err := os.Lstat(linkConfig)
		require.NoError(t, err)
		assert.NotZero(t, delInfo.Mode()&os.ModeSymlink, "Manager.Delete must preserve symlink")
		afterDelete, err := os.ReadFile(realConfig)
		require.NoError(t, err)
		assert.NotContains(t, string(afterDelete), "debug")
	})

	t.Run("Save with config.d drop-ins preserves symlink", func(t *testing.T) {
		t.Parallel()

		root := t.TempDir()
		dotfilesDir := filepath.Join(root, "dotfiles")
		configDir := filepath.Join(root, "config")
		dropInDir := filepath.Join(configDir, ConfigDirName)
		require.NoError(t, os.MkdirAll(dotfilesDir, 0o700))
		require.NoError(t, os.MkdirAll(dropInDir, 0o700))

		require.NoError(t, os.WriteFile(
			filepath.Join(dropInDir, "10-logging.yaml"),
			[]byte("logging:\n  format: json\n"),
			0o600,
		))

		realConfig := filepath.Join(dotfilesDir, "config.yaml")
		require.NoError(t, os.WriteFile(realConfig, []byte("logging:\n  level: info\n"), 0o600))

		linkConfig := filepath.Join(configDir, "config.yaml")
		requireSymlink(t, realConfig, linkConfig)

		mgr := NewManager(linkConfig)
		_, err := mgr.Load()
		require.NoError(t, err)

		mgr.Set("logging.level", "warn")
		require.NoError(t, mgr.Save())

		fi, err := os.Lstat(linkConfig)
		require.NoError(t, err)
		assert.NotZero(t, fi.Mode()&os.ModeSymlink, "Manager.Save with drop-ins must preserve symlink")

		targetData, err := os.ReadFile(realConfig)
		require.NoError(t, err)
		assert.Contains(t, string(targetData), "warn")
		assert.NotContains(t, string(targetData), "json", "drop-in value must not be baked into symlink target")
	})

	t.Run("Save against dangling symlink fails without clobbering link", func(t *testing.T) {
		t.Parallel()

		root := t.TempDir()
		missingTarget := filepath.Join(root, "dotfiles", "missing.yaml")
		linkConfig := filepath.Join(root, "config.yaml")
		requireSymlink(t, missingTarget, linkConfig)

		mgr := NewManager(linkConfig)
		_, err := mgr.Load()
		require.NoError(t, err)

		mgr.Set("logging.level", "debug")
		err = mgr.Save()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "resolving symlinked config file")

		fi, lstatErr := os.Lstat(linkConfig)
		require.NoError(t, lstatErr)
		assert.NotZero(t, fi.Mode()&os.ModeSymlink, "dangling symlink must remain intact")
		gotTarget, rlErr := os.Readlink(linkConfig)
		require.NoError(t, rlErr)
		assert.Equal(t, missingTarget, gotTarget)
	})
}

// TestManager_Set_PluginEnvAllow proves `config set plugins.env.allow` is
// validated before it is persisted, round-trips as a list, and cannot leave a
// configuration the loader would reject.
func TestManager_Set_PluginEnvAllow(t *testing.T) {
	newSavedConfig := func(t *testing.T) string {
		path := filepath.Join(t.TempDir(), "config.yaml")
		mgr := NewManager(path)
		_, err := mgr.Load()
		require.NoError(t, err)
		require.NoError(t, mgr.Save())
		return path
	}

	t.Run("a comma-separated CLI value round-trips as a list", func(t *testing.T) {
		path := newSavedConfig(t)
		mgr := NewManager(path)
		_, err := mgr.Load()
		require.NoError(t, err)

		mgr.Set("plugins.env.allow", "HTTPS_PROXY, MYCORP_*")
		require.NoError(t, mgr.Save())

		reloaded, err := NewManager(path).Load()
		require.NoError(t, err)
		assert.Equal(t, []string{"HTTPS_PROXY", "MYCORP_*"}, reloaded.Plugins.Env.Allow)
	})

	t.Run("a list value is accepted as given", func(t *testing.T) {
		path := newSavedConfig(t)
		mgr := NewManager(path)
		_, err := mgr.Load()
		require.NoError(t, err)

		mgr.Set("plugins.env.allow", []string{"SSL_CERT_FILE"})
		require.NoError(t, mgr.Save())

		reloaded, err := NewManager(path).Load()
		require.NoError(t, err)
		assert.Equal(t, []string{"SSL_CERT_FILE"}, reloaded.Plugins.Env.Allow)
	})

	t.Run("an invalid entry is refused before the file is touched", func(t *testing.T) {
		path := newSavedConfig(t)
		before, err := os.ReadFile(path)
		require.NoError(t, err)

		mgr := NewManager(path)
		_, err = mgr.Load()
		require.NoError(t, err)

		mgr.Set("plugins.env.allow", "GOOD_NAME,bad-name")
		saveErr := mgr.Save()
		require.Error(t, saveErr)
		assert.ErrorContains(t, saveErr, "bad-name", "the rejection must name the offending entry")
		assert.ErrorContains(t, saveErr, "plugins")

		after, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.Equal(t, string(before), string(after), "a refused save must not modify the file")

		_, err = NewManager(path).Load()
		require.NoError(t, err, "the file must still load")
	})

	t.Run("an over-limit list is refused", func(t *testing.T) {
		path := newSavedConfig(t)
		mgr := NewManager(path)
		_, err := mgr.Load()
		require.NoError(t, err)

		entries := make([]string, MaxEnvAllowEntries+1)
		for i := range entries {
			entries[i] = fmt.Sprintf("VAR_%d", i)
		}
		mgr.Set("plugins.env.allow", entries)
		require.Error(t, mgr.Save())
	})
}
