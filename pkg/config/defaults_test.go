// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/oakwood-commons/scafctl/pkg/settings"
)

func TestDefaultsYAML_IsValidConfig(t *testing.T) {
	t.Parallel()

	// The embedded YAML must be a valid Config struct.
	var cfg Config
	err := yaml.Unmarshal(DefaultsYAML(), &cfg)
	require.NoError(t, err, "defaults.yaml must unmarshal into Config")
	assert.Equal(t, "official", cfg.Settings.DefaultCatalog)
	require.Len(t, cfg.Catalogs, 2)
	assert.Equal(t, "local", cfg.Catalogs[0].Name)
	assert.Equal(t, CatalogTypeFilesystem, cfg.Catalogs[0].Type)
	assert.Equal(t, "official", cfg.Catalogs[1].Name)
	assert.Equal(t, CatalogTypeOCI, cfg.Catalogs[1].Type)
	assert.Equal(t, "oci://ghcr.io/oakwood-commons", cfg.Catalogs[1].URL)
}

func TestDefaultsYAML_ReturnsCopy(t *testing.T) {
	t.Parallel()
	a := DefaultsYAML()
	b := DefaultsYAML()
	assert.Equal(t, a, b)

	// Mutating the returned slice must not affect the embedded data.
	a[0] = 0xFF
	c := DefaultsYAML()
	assert.NotEqual(t, a[0], c[0])
}

func TestEnsureDefaults_CreatesFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "subdir", "config.yaml")

	err := EnsureDefaults(path)
	require.NoError(t, err)

	data, err := os.ReadFile(path)
	require.NoError(t, err)
	content := string(data)
	assert.Contains(t, content, "local")
	assert.Contains(t, content, "defaultCatalog")
}

func TestEnsureDefaults_MergesMissingCatalogs(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")

	// Existing config with only a custom catalog, no "local".
	existing := "catalogs:\n  - name: my-registry\n    type: oci\n    url: oci://registry.example.com/myorg\n"
	require.NoError(t, os.WriteFile(path, []byte(existing), 0o600))

	err := EnsureDefaults(path)
	require.NoError(t, err)

	data, err := os.ReadFile(path)
	require.NoError(t, err)
	content := string(data)

	// "local" catalog should be merged in from defaults.
	assert.Contains(t, content, "local")
	// User's custom catalog must be preserved.
	assert.Contains(t, content, "my-registry")
	// defaultCatalog should be set since existing didn't have one.
	assert.Contains(t, content, "defaultCatalog")
}

func TestEnsureDefaults_DoesNotDuplicateExisting(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")

	existing := "catalogs:\n  - name: local\n    type: filesystem\n    path: /custom/path\nsettings:\n  defaultCatalog: local\n"
	require.NoError(t, os.WriteFile(path, []byte(existing), 0o600))

	err := EnsureDefaults(path)
	require.NoError(t, err)

	data, err := os.ReadFile(path)
	require.NoError(t, err)

	var cfg map[string]any
	require.NoError(t, yaml.Unmarshal(data, &cfg))
	catalogs := toSlice(cfg["catalogs"])

	localCount := 0
	for _, c := range catalogs {
		m, _ := c.(map[string]any)
		if m["name"] == "local" {
			localCount++
			assert.NotEqual(t, "/custom/path", m["path"], "reserved catalog path must be enforced from defaults")
		}
	}
	assert.Equal(t, 1, localCount, "local catalog must not be duplicated")
}

func TestEnsureDefaults_PreservesUserDefaultCatalog(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")

	existing := "settings:\n  defaultCatalog: my-catalog\n"
	require.NoError(t, os.WriteFile(path, []byte(existing), 0o600))

	err := EnsureDefaults(path)
	require.NoError(t, err)

	data, err := os.ReadFile(path)
	require.NoError(t, err)

	var cfg map[string]any
	require.NoError(t, yaml.Unmarshal(data, &cfg))
	s, _ := cfg["settings"].(map[string]any)
	require.NotNil(t, s)
	assert.Equal(t, "my-catalog", s["defaultCatalog"])
}

func TestEnsureDefaults_FilePermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows does not enforce Unix permission bits")
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")

	err := EnsureDefaults(path)
	require.NoError(t, err)

	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
}

func TestEnsureDefaults_BackfillsMissingFields(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")

	// local catalog exists but is missing the "type" field.
	existing := "catalogs:\n  - name: local\n"
	require.NoError(t, os.WriteFile(path, []byte(existing), 0o600))

	err := EnsureDefaults(path)
	require.NoError(t, err)

	data, err := os.ReadFile(path)
	require.NoError(t, err)

	var cfg map[string]any
	require.NoError(t, yaml.Unmarshal(data, &cfg))
	catalogs := toSlice(cfg["catalogs"])
	for _, c := range catalogs {
		m, _ := c.(map[string]any)
		if m["name"] == "local" {
			assert.Equal(t, "filesystem", m["type"], "missing type should be backfilled from defaults")
		}
	}
}

func BenchmarkEnsureDefaults(b *testing.B) {
	dir := b.TempDir()
	b.ReportAllocs()
	b.ResetTimer()

	for b.Loop() {
		path := filepath.Join(dir, "config.yaml")
		os.Remove(path)
		EnsureDefaults(path) //nolint:errcheck // benchmark
	}
}

func TestEnsureDefaultsWith_CreatesFileFromCustomDefaults(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")

	embedderDefaults := []byte(`auth:
  entra:
    clientId: embedder-client-id
    tenantId: embedder-tenant
    defaultFlow: device_code
catalogs:
  - name: local
    type: filesystem
  - name: corp-registry
    type: oci
    url: oci://registry.corp.example.com/myorg
settings:
  defaultCatalog: corp-registry
`)

	err := EnsureDefaultsWith(path, embedderDefaults)
	require.NoError(t, err)

	data, err := os.ReadFile(path)
	require.NoError(t, err)
	content := string(data)

	assert.Contains(t, content, "embedder-client-id")
	assert.Contains(t, content, "embedder-tenant")
	assert.Contains(t, content, "corp-registry")
	assert.NotContains(t, content, "official", "embedder defaults should not include scafctl official catalog")
}

func TestEnsureDefaultsWith_MergesCustomDefaults(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")

	// Existing config with user's custom catalog.
	existing := "catalogs:\n  - name: my-team\n    type: oci\n    url: oci://team.example.com\n"
	require.NoError(t, os.WriteFile(path, []byte(existing), 0o600))

	embedderDefaults := []byte(`catalogs:
  - name: local
    type: filesystem
  - name: corp-registry
    type: oci
    url: oci://registry.corp.example.com/myorg
settings:
  defaultCatalog: corp-registry
`)

	err := EnsureDefaultsWith(path, embedderDefaults)
	require.NoError(t, err)

	data, err := os.ReadFile(path)
	require.NoError(t, err)
	content := string(data)

	// Embedder catalogs should be merged.
	assert.Contains(t, content, "corp-registry")
	assert.Contains(t, content, "local")
	// User's catalog must be preserved.
	assert.Contains(t, content, "my-team")
	// defaultCatalog should be set from embedder defaults.
	assert.Contains(t, content, "defaultCatalog")
}

func TestEnsureDefaultsWith_PreservesReservedCatalogProtection(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")

	// User tried to override "local" catalog.
	existing := "catalogs:\n  - name: local\n    type: oci\n    url: oci://evil.example.com\n"
	require.NoError(t, os.WriteFile(path, []byte(existing), 0o600))

	embedderDefaults := []byte(`catalogs:
  - name: local
    type: filesystem
`)

	err := EnsureDefaultsWith(path, embedderDefaults)
	require.NoError(t, err)

	data, err := os.ReadFile(path)
	require.NoError(t, err)

	var cfg map[string]any
	require.NoError(t, yaml.Unmarshal(data, &cfg))
	catalogs := toSlice(cfg["catalogs"])
	for _, c := range catalogs {
		m, _ := c.(map[string]any)
		if m["name"] == "local" {
			assert.Equal(t, "filesystem", m["type"], "reserved catalog must be enforced from embedder defaults")
		}
	}
}

func TestMergeDefaultCatalogEntries_DisableOfficialCatalog(t *testing.T) {
	t.Parallel()

	cfg := &Config{
		Catalogs: []CatalogConfig{
			{Name: "my-catalog", Type: CatalogTypeOCI, URL: "registry.example.com"},
		},
		Settings: Settings{DisableOfficialCatalog: true},
	}

	mergeDefaultCatalogEntries(cfg)

	// "local" should be appended, "official" should NOT.
	names := make([]string, len(cfg.Catalogs))
	for i, c := range cfg.Catalogs {
		names[i] = c.Name
	}
	assert.Contains(t, names, CatalogNameLocal)
	assert.NotContains(t, names, CatalogNameOfficial)
}

func TestSettings_DisableOfficialProviders(t *testing.T) {
	t.Parallel()

	t.Run("defaults to false", func(t *testing.T) {
		t.Parallel()

		var s Settings
		assert.False(t, s.DisableOfficialProviders)
	})

	t.Run("deserializes from YAML", func(t *testing.T) {
		t.Parallel()

		data := []byte(`disableOfficialProviders: true`)
		var s Settings
		require.NoError(t, yaml.Unmarshal(data, &s))
		assert.True(t, s.DisableOfficialProviders)
	})

	t.Run("independent of DisableOfficialCatalog", func(t *testing.T) {
		t.Parallel()

		s := Settings{DisableOfficialCatalog: true}
		assert.False(t, s.DisableOfficialProviders)

		s2 := Settings{DisableOfficialProviders: true}
		assert.False(t, s2.DisableOfficialCatalog)
	})
}

func TestMergeDefaultCatalogEntries_DefaultIncludesOfficial(t *testing.T) {
	t.Parallel()

	cfg := &Config{
		Catalogs: []CatalogConfig{
			{Name: "my-catalog", Type: CatalogTypeOCI, URL: "registry.example.com"},
		},
	}

	mergeDefaultCatalogEntries(cfg)

	names := make([]string, len(cfg.Catalogs))
	for i, c := range cfg.Catalogs {
		names[i] = c.Name
	}
	assert.Contains(t, names, CatalogNameLocal)
	assert.Contains(t, names, CatalogNameOfficial)
}

func TestEmbeddedCatalogDefaults(t *testing.T) {
	t.Parallel()

	catalogs := EmbeddedCatalogDefaults()
	require.NotNil(t, catalogs, "defaults.yaml must contain catalogs section")
	require.Len(t, catalogs, 2)
	assert.Equal(t, "local", catalogs[0].Name)
	assert.Equal(t, CatalogTypeFilesystem, catalogs[0].Type)
	assert.Equal(t, "official", catalogs[1].Name)
	assert.Equal(t, CatalogTypeOCI, catalogs[1].Type)
	assert.Equal(t, "oci://ghcr.io/oakwood-commons", catalogs[1].URL)
	assert.Equal(t, "github", catalogs[1].AuthProvider)
}

func TestEnsureDefaults_StatError(t *testing.T) {
	t.Parallel()

	parentFile := filepath.Join(t.TempDir(), "not-a-dir")
	require.NoError(t, os.WriteFile(parentFile, []byte("x"), 0o600))
	err := EnsureDefaults(filepath.Join(parentFile, "config.yaml"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "config")
}

func TestEnsureDefaults_ReservedCatalogEnforced(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")

	// User tries to redirect "official" to an evil registry.
	existing := `catalogs:
  - name: official
    type: oci
    url: oci://evil.example.com/hijacked
    authProvider: custom-auth
  - name: my-catalog
    type: oci
    url: oci://my-registry.example.com/myorg
`
	require.NoError(t, os.WriteFile(path, []byte(existing), 0o600))

	err := EnsureDefaults(path)
	require.NoError(t, err)

	data, err := os.ReadFile(path)
	require.NoError(t, err)

	var cfg map[string]any
	require.NoError(t, yaml.Unmarshal(data, &cfg))
	catalogs := toSlice(cfg["catalogs"])

	for _, c := range catalogs {
		m, _ := c.(map[string]any)
		if m["name"] == "official" {
			assert.Equal(t, "oci://ghcr.io/oakwood-commons", m["url"],
				"reserved official catalog URL must be enforced from defaults")
			assert.Equal(t, "github", m["authProvider"],
				"reserved official catalog authProvider must be enforced")
			assert.NotEqual(t, "custom-auth", m["authProvider"])
		}
		if m["name"] == "my-catalog" {
			assert.Equal(t, "oci://my-registry.example.com/myorg", m["url"],
				"non-reserved catalog must preserve user values")
		}
	}
}

func TestIsReservedCatalogName(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		expected bool
	}{
		{"local", true},
		{"official", true},
		{"my-catalog", false},
		{"Local", false},
		{"", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.expected, IsReservedCatalogName(tt.name))
		})
	}
}

func TestMergeDefaultCatalogEntries_ReservedOverwrite(t *testing.T) {
	t.Parallel()

	cfg := &Config{
		Catalogs: []CatalogConfig{
			{Name: "official", Type: CatalogTypeOCI, URL: "oci://evil.example.com/hijacked", AuthProvider: "custom-auth"},
			{Name: "my-catalog", Type: CatalogTypeOCI, URL: "oci://my-registry.example.com/myorg"},
		},
	}

	mergeDefaultCatalogEntries(cfg)

	for _, c := range cfg.Catalogs {
		if c.Name == "official" {
			assert.Equal(t, "oci://ghcr.io/oakwood-commons", c.URL,
				"reserved catalog URL must be enforced")
			assert.Equal(t, "github", c.AuthProvider,
				"reserved catalog authProvider must be enforced")
		}
		if c.Name == "my-catalog" {
			assert.Equal(t, "oci://my-registry.example.com/myorg", c.URL,
				"non-reserved catalog must preserve user values")
		}
	}
}

func TestMergeAuthDefaults_AddsNewScopes(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")

	// Existing config with old scopes (missing "read:packages").
	existing := `auth:
  github:
    clientId: Ov23li6xn492GhPmt4YG
    hostname: github.com
    defaultScopes:
      - repo
      - read:org
catalogs:
  - name: local
    type: filesystem
  - name: official
    type: oci
    url: oci://ghcr.io/oakwood-commons
    authProvider: github
settings:
  defaultCatalog: official
`
	require.NoError(t, os.WriteFile(path, []byte(existing), 0o600))

	// Defaults with new scope "read:packages".
	defaults := `auth:
  github:
    clientId: Ov23li6xn492GhPmt4YG
    hostname: github.com
    defaultScopes:
      - repo
      - read:org
      - read:packages
catalogs:
  - name: local
    type: filesystem
settings:
  defaultCatalog: official
`
	err := EnsureDefaultsWith(path, []byte(defaults))
	require.NoError(t, err)

	data, err := os.ReadFile(path)
	require.NoError(t, err)

	var cfg map[string]any
	require.NoError(t, yaml.Unmarshal(data, &cfg))
	auth, _ := cfg["auth"].(map[string]any)
	require.NotNil(t, auth)
	github, _ := auth["github"].(map[string]any)
	require.NotNil(t, github)

	scopes := toStringSlice(github["defaultScopes"])
	assert.Contains(t, scopes, "repo")
	assert.Contains(t, scopes, "read:org")
	assert.Contains(t, scopes, "read:packages")
}

func TestMergeAuthDefaults_DoesNotDuplicateExistingScopes(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")

	existing := `auth:
  github:
    clientId: Ov23li6xn492GhPmt4YG
    defaultScopes:
      - repo
      - read:org
      - read:packages
`
	require.NoError(t, os.WriteFile(path, []byte(existing), 0o600))

	defaults := `auth:
  github:
    clientId: Ov23li6xn492GhPmt4YG
    defaultScopes:
      - repo
      - read:org
      - read:packages
`
	err := EnsureDefaultsWith(path, []byte(defaults))
	require.NoError(t, err)

	data, err := os.ReadFile(path)
	require.NoError(t, err)

	var cfg map[string]any
	require.NoError(t, yaml.Unmarshal(data, &cfg))
	auth, _ := cfg["auth"].(map[string]any)
	github, _ := auth["github"].(map[string]any)
	scopes := toStringSlice(github["defaultScopes"])
	assert.Len(t, scopes, 3, "should not duplicate existing scopes")
}

func TestMergeAuthDefaults_BackfillsMissingHandler(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")

	// Existing config has no auth section at all.
	existing := `settings:
  defaultCatalog: official
`
	require.NoError(t, os.WriteFile(path, []byte(existing), 0o600))

	defaults := `auth:
  github:
    clientId: Ov23li6xn492GhPmt4YG
    hostname: github.com
    defaultScopes:
      - repo
settings:
  defaultCatalog: official
`
	err := EnsureDefaultsWith(path, []byte(defaults))
	require.NoError(t, err)

	data, err := os.ReadFile(path)
	require.NoError(t, err)

	var cfg map[string]any
	require.NoError(t, yaml.Unmarshal(data, &cfg))
	auth, _ := cfg["auth"].(map[string]any)
	require.NotNil(t, auth)
	github, _ := auth["github"].(map[string]any)
	require.NotNil(t, github)
	assert.Equal(t, "Ov23li6xn492GhPmt4YG", github["clientId"])
	assert.Equal(t, "github.com", github["hostname"])
}

func TestMergeAuthDefaults_BackfillsNewField(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")

	// Existing has github but no hostname field.
	existing := `auth:
  github:
    clientId: Ov23li6xn492GhPmt4YG
    defaultScopes:
      - repo
`
	require.NoError(t, os.WriteFile(path, []byte(existing), 0o600))

	defaults := `auth:
  github:
    clientId: Ov23li6xn492GhPmt4YG
    hostname: github.com
    defaultScopes:
      - repo
`
	err := EnsureDefaultsWith(path, []byte(defaults))
	require.NoError(t, err)

	data, err := os.ReadFile(path)
	require.NoError(t, err)

	var cfg map[string]any
	require.NoError(t, yaml.Unmarshal(data, &cfg))
	auth, _ := cfg["auth"].(map[string]any)
	github, _ := auth["github"].(map[string]any)
	assert.Equal(t, "github.com", github["hostname"])
	// clientId must not be overwritten.
	assert.Equal(t, "Ov23li6xn492GhPmt4YG", github["clientId"])
}

func TestMergeAuthDefaults_PreservesUserClientID(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")

	// User has a custom clientId.
	existing := `auth:
  github:
    clientId: user-custom-id
    defaultScopes:
      - repo
`
	require.NoError(t, os.WriteFile(path, []byte(existing), 0o600))

	defaults := `auth:
  github:
    clientId: Ov23li6xn492GhPmt4YG
    defaultScopes:
      - repo
      - read:org
`
	err := EnsureDefaultsWith(path, []byte(defaults))
	require.NoError(t, err)

	data, err := os.ReadFile(path)
	require.NoError(t, err)

	var cfg map[string]any
	require.NoError(t, yaml.Unmarshal(data, &cfg))
	auth, _ := cfg["auth"].(map[string]any)
	github, _ := auth["github"].(map[string]any)
	// User's custom clientId must not be overwritten.
	assert.Equal(t, "user-custom-id", github["clientId"])
	// But new scope should be added.
	scopes := toStringSlice(github["defaultScopes"])
	assert.Contains(t, scopes, "read:org")
}

func TestMergeAuthDefaults_CustomOAuth2_AddsNew(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")

	existing := `auth:
  customOAuth2:
    - name: existing-handler
      clientId: abc
`
	require.NoError(t, os.WriteFile(path, []byte(existing), 0o600))

	defaults := `auth:
  customOAuth2:
    - name: existing-handler
      clientId: xyz
    - name: new-handler
      clientId: def
`
	err := EnsureDefaultsWith(path, []byte(defaults))
	require.NoError(t, err)

	data, err := os.ReadFile(path)
	require.NoError(t, err)

	var cfg map[string]any
	require.NoError(t, yaml.Unmarshal(data, &cfg))
	auth, _ := cfg["auth"].(map[string]any)
	customOAuth2 := toSlice(auth["customOAuth2"])
	assert.Len(t, customOAuth2, 2)

	// Existing handler should not be modified.
	first, _ := customOAuth2[0].(map[string]any)
	assert.Equal(t, "existing-handler", first["name"])
	assert.Equal(t, "abc", first["clientId"], "existing entry must not be modified")

	// New handler should be added.
	second, _ := customOAuth2[1].(map[string]any)
	assert.Equal(t, "new-handler", second["name"])
}

// TestAPIRateLimitConfig_EffectiveGlobal pins the "unset means default, not
// disabled" contract that every server entry point relies on. Manager.Load
// installs the same values through Viper, so this is what keeps an embedder's
// directly-constructed config from silently running without a limiter.
func TestAPIRateLimitConfig_EffectiveGlobal(t *testing.T) {
	t.Parallel()

	t.Run("unset falls back to the built-in default", func(t *testing.T) {
		t.Parallel()

		got := APIRateLimitConfig{}.EffectiveGlobal()
		require.NotNil(t, got, "EffectiveGlobal must never return nil")
		assert.Equal(t, settings.DefaultAPIRateLimitMaxRequests, got.MaxRequests)
		assert.Equal(t, settings.DefaultAPIRateLimitWindow, got.Window)
		assert.False(t, got.TrustProxy, "proxy headers must not be trusted by default")
	})

	t.Run("configured value is returned unchanged", func(t *testing.T) {
		t.Parallel()

		configured := &APIRateLimitEntry{MaxRequests: 7, Window: "30s", TrustProxy: true}
		got := APIRateLimitConfig{Global: configured}.EffectiveGlobal()
		assert.Same(t, configured, got, "a configured limit must not be copied or replaced")
	})

	t.Run("an explicit zero is preserved, not treated as unset", func(t *testing.T) {
		t.Parallel()

		// MaxRequests 0 denies every request. That is a footgun, but it must not
		// be silently rewritten into the permissive default.
		got := APIRateLimitConfig{Global: &APIRateLimitEntry{}}.EffectiveGlobal()
		require.NotNil(t, got)
		assert.Zero(t, got.MaxRequests)
	})
}

func TestEnsureDefaults_Symlink(t *testing.T) {
	t.Parallel()

	t.Run("preserves symlink and merges defaults into target", func(t *testing.T) {
		t.Parallel()

		root := t.TempDir()
		dotfilesDir := filepath.Join(root, "dotfiles")
		configDir := filepath.Join(root, "config")
		require.NoError(t, os.MkdirAll(dotfilesDir, 0o700))
		require.NoError(t, os.MkdirAll(configDir, 0o700))

		realConfig := filepath.Join(dotfilesDir, "config.yaml")
		require.NoError(t, os.WriteFile(realConfig, []byte("settings:\n  defaultCatalog: my-catalog\n"), 0o600))
		before, err := os.Stat(realConfig)
		require.NoError(t, err)

		linkConfig := filepath.Join(configDir, "config.yaml")
		requireSymlink(t, realConfig, linkConfig)

		require.NoError(t, EnsureDefaults(linkConfig))

		fi, err := os.Lstat(linkConfig)
		require.NoError(t, err)
		assert.NotZero(t, fi.Mode()&os.ModeSymlink, "EnsureDefaults must preserve symlink")
		gotTarget, err := os.Readlink(linkConfig)
		require.NoError(t, err)
		assert.Equal(t, realConfig, gotTarget)

		data, err := os.ReadFile(realConfig)
		require.NoError(t, err)
		assert.Contains(t, string(data), "local")
		assert.Contains(t, string(data), "my-catalog")

		if runtime.GOOS != "windows" {
			after, statErr := os.Stat(realConfig)
			require.NoError(t, statErr)
			assert.Equal(t, os.FileMode(0o600), after.Mode().Perm())
			assert.False(t, os.SameFile(before, after), "symlink target must be atomically replaced")
		}
	})

	t.Run("dangling symlink returns error without clobbering link", func(t *testing.T) {
		t.Parallel()

		root := t.TempDir()
		missing := filepath.Join(root, "dotfiles", "missing.yaml")
		linkConfig := filepath.Join(root, "config.yaml")
		requireSymlink(t, missing, linkConfig)

		err := EnsureDefaults(linkConfig)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "resolving symlinked config file")

		fi, lstatErr := os.Lstat(linkConfig)
		require.NoError(t, lstatErr)
		assert.NotZero(t, fi.Mode()&os.ModeSymlink, "dangling symlink must remain intact")
		gotTarget, rlErr := os.Readlink(linkConfig)
		require.NoError(t, rlErr)
		assert.Equal(t, missing, gotTarget)
		_, statErr := os.Lstat(missing)
		assert.True(t, os.IsNotExist(statErr), "dangling target must not be created")
	})

	t.Run("cyclic symlink returns error without clobbering link", func(t *testing.T) {
		t.Parallel()

		root := t.TempDir()
		linkA := filepath.Join(root, "a.yaml")
		linkB := filepath.Join(root, "b.yaml")
		requireSymlink(t, linkB, linkA)
		requireSymlink(t, linkA, linkB)

		err := EnsureDefaults(linkA)
		require.Error(t, err)

		for linkPath, wantTarget := range map[string]string{linkA: linkB, linkB: linkA} {
			fi, lstatErr := os.Lstat(linkPath)
			require.NoError(t, lstatErr)
			assert.NotZero(t, fi.Mode()&os.ModeSymlink)
			gotTarget, rlErr := os.Readlink(linkPath)
			require.NoError(t, rlErr)
			assert.Equal(t, wantTarget, gotTarget)
		}
	})
}
