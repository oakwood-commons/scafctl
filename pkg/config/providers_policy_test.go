// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func TestProvidersPolicyConfig_Validate(t *testing.T) {
	t.Parallel()

	boolFalse := false
	tooManyEntries := make([]string, MaxProviderPolicyEntries+1)
	for i := range tooManyEntries {
		tooManyEntries[i] = "http"
	}
	tooManyCats := make([]string, MaxProviderAllowedCatalogs+1)
	for i := range tooManyCats {
		tooManyCats[i] = "official"
	}

	tests := []struct {
		name    string
		cfg     ProvidersPolicyConfig
		wantErr string
	}{
		{
			name: "empty unrestricted config is valid",
			cfg:  ProvidersPolicyConfig{},
		},
		{
			name: "valid bare, qualified, and wildcard entries",
			cfg: ProvidersPolicyConfig{
				Allowed:         []string{"http", "go-template", "official/git", "internal/*"},
				Denied:          []string{"exec", "official/exec", "untrusted/*"},
				AllowedCatalogs: []string{"official", "internal"},
				AllowExternal:   &boolFalse,
			},
		},
		{
			name:    "empty allowed entry rejected",
			cfg:     ProvidersPolicyConfig{Allowed: []string{"http", ""}},
			wantErr: "allowed[1]: must not be empty",
		},
		{
			name:    "uppercase denied entry rejected",
			cfg:     ProvidersPolicyConfig{Denied: []string{"Exec"}},
			wantErr: "denied[0]: invalid provider name",
		},
		{
			name:    "bare wildcard rejected without catalog prefix",
			cfg:     ProvidersPolicyConfig{Allowed: []string{"*"}},
			wantErr: "allowed[0]: invalid provider name",
		},
		{
			name:    "invalid catalog segment rejected",
			cfg:     ProvidersPolicyConfig{Denied: []string{"BAD_CAT/exec"}},
			wantErr: "denied[0]: invalid catalog segment",
		},
		{
			name:    "invalid provider segment rejected",
			cfg:     ProvidersPolicyConfig{Allowed: []string{"official/BAD_PROV"}},
			wantErr: "allowed[0]: invalid provider segment",
		},
		{
			name:    "allowed exceeds max entries",
			cfg:     ProvidersPolicyConfig{Allowed: tooManyEntries},
			wantErr: "allowed: 201 entries exceed the maximum of 200",
		},
		{
			name:    "denied exceeds max entries",
			cfg:     ProvidersPolicyConfig{Denied: tooManyEntries},
			wantErr: "denied: 201 entries exceed the maximum of 200",
		},
		{
			name:    "allowedCatalogs exceeds max entries",
			cfg:     ProvidersPolicyConfig{AllowedCatalogs: tooManyCats},
			wantErr: "allowedCatalogs: 51 entries exceed the maximum of 50",
		},
		{
			name:    "empty allowedCatalogs entry rejected",
			cfg:     ProvidersPolicyConfig{AllowedCatalogs: []string{" "}},
			wantErr: "allowedCatalogs[0]: must not be empty",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := tt.cfg.Validate()
			if tt.wantErr == "" {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
			}
		})
	}
}

func TestManager_ProvidersPolicyLayeringAndSources(t *testing.T) {
	t.Run("defaults are unrestricted and LookupProvidersValue returns explicit defaults", func(t *testing.T) {
		tmpDir := t.TempDir()
		mgr := NewManager(filepath.Join(tmpDir, "missing.yaml"))
		cfg, err := mgr.Load()
		require.NoError(t, err)

		assert.True(t, cfg.Providers.IsZero())
		assert.True(t, cfg.Providers.IsAllowExternal())
		assert.False(t, cfg.Providers.HasRestrictions())

		val, ok := LookupProvidersValue(cfg, "providers")
		require.True(t, ok)
		view, ok := val.(EffectiveProvidersView)
		require.True(t, ok)
		assert.Equal(t, []string{}, view.Allowed)
		assert.Equal(t, []string{}, view.Denied)
		assert.Equal(t, []string{}, view.AllowedCatalogs)
		assert.True(t, view.AllowExternal)

		allowExt, ok := LookupProvidersValue(cfg, "providers.allowExternal")
		require.True(t, ok)
		assert.Equal(t, true, allowExt)

		_, ok = LookupProvidersValue(cfg, "providers.unknown")
		assert.False(t, ok)
	})

	t.Run("precedence flags > env > config.yaml > config.d > WithBaseConfig", func(t *testing.T) {
		tmpDir := t.TempDir()
		cfgPath := filepath.Join(tmpDir, "config.yaml")
		dropInDir := filepath.Join(tmpDir, ConfigDirName)
		require.NoError(t, os.MkdirAll(dropInDir, 0o700))

		baseYAML := []byte("providers:\n  denied:\n    - exec\n  allowExternal: false\n  allowedCatalogs:\n    - official\n")
		require.NoError(t, os.WriteFile(filepath.Join(dropInDir, "10-policy.yaml"), []byte("providers:\n  allowedCatalogs:\n    - internal\n"), 0o600))
		require.NoError(t, os.WriteFile(cfgPath, []byte("version: 1\nproviders:\n  allowed:\n    - http\n    - file\n"), 0o600))

		t.Setenv("MYCLI_PROVIDERS_DENIED", "exec, oci")
		t.Setenv("MYCLI_PROVIDERS_ALLOW_EXTERNAL", "false")

		mgr := NewManager(
			cfgPath,
			WithAppName("mycli"),
			WithEnvPrefix("mycli"),
			WithBaseConfig(baseYAML),
			WithCLIProviderPolicy(true, []string{"http", "cel"}, false, nil),
		)
		cfg, err := mgr.Load()
		require.NoError(t, err)

		assert.Equal(t, []string{"http", "cel"}, cfg.Providers.Allowed)
		assert.Equal(t, []string{"exec", "oci"}, cfg.Providers.Denied)
		assert.Equal(t, []string{"internal"}, cfg.Providers.AllowedCatalogs)
		assert.False(t, cfg.Providers.IsAllowExternal())

		assert.Equal(t, "--allow-providers", cfg.Providers.EffectiveAllowedSource())
		assert.Equal(t, "MYCLI_PROVIDERS_DENIED", cfg.Providers.EffectiveDeniedSource())
		assert.Contains(t, cfg.Providers.EffectiveAllowedCatalogsSource(), ConfigDirName)
		assert.Equal(t, "MYCLI_PROVIDERS_ALLOW_EXTERNAL", cfg.Providers.EffectiveAllowExternalSource())

		sources := mgr.Sources()
		assert.Equal(t, SourceEnv, sources["providers.denied"])
		assert.Equal(t, SourceEnv, sources["providers.allowexternal"])
		assert.Equal(t, SourceDropIn, sources["providers.allowedcatalogs"])

		// Saving an unrelated key must preserve config.yaml's providers.allowed
		// without baking CLI flags, env vars, or drop-ins into config.yaml.
		mgr.Set("logging.level", "debug")
		require.NoError(t, mgr.Save())

		savedBytes, err := os.ReadFile(cfgPath)
		require.NoError(t, err)
		var savedRaw map[string]any
		require.NoError(t, yaml.Unmarshal(savedBytes, &savedRaw))
		savedProviders, ok := savedRaw["providers"].(map[string]any)
		require.True(t, ok, "config.yaml should retain its providers section")
		assert.Equal(t, []any{"http", "file"}, savedProviders["allowed"])
		assert.NotContains(t, savedProviders, "denied")
		assert.NotContains(t, savedProviders, "allowedCatalogs")
		assert.NotContains(t, savedProviders, "allowExternal")

		reloadedClean, err := NewManager(cfgPath).Load()
		require.NoError(t, err)
		assert.Equal(t, []string{"http", "file"}, reloadedClean.Providers.Allowed)
		assert.Empty(t, reloadedClean.Providers.Denied)
		assert.Equal(t, []string{"internal"}, reloadedClean.Providers.AllowedCatalogs)
		assert.Nil(t, reloadedClean.Providers.AllowExternal)
	})

	t.Run("ParsedProviders preserves valid providers policy when an unrelated section fails validation", func(t *testing.T) {
		tmpDir := t.TempDir()
		cfgPath := filepath.Join(tmpDir, "bad-apiserver.yaml")
		require.NoError(t, os.WriteFile(cfgPath, []byte("version: 1\napiServer:\n  maxHeaderBytes: -1\nproviders:\n  denied:\n    - exec\n"), 0o600))

		mgr := NewManager(cfgPath)
		_, err := mgr.Load()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "maxHeaderBytes")

		parsed := mgr.ParsedProviders()
		assert.Equal(t, []string{"exec"}, parsed.Denied)
		assert.True(t, strings.Contains(parsed.EffectiveDeniedSource(), cfgPath))
	})

	t.Run("Set Save and Delete round-trip providers fields cleanly", func(t *testing.T) {
		tmpDir := t.TempDir()
		cfgPath := filepath.Join(tmpDir, "config.yaml")

		mgr := NewManager(cfgPath)
		_, err := mgr.Load()
		require.NoError(t, err)

		mgr.Set("providers.denied", "exec, git")
		mgr.Set("providers.allowed", "http, file")
		mgr.Set("providers.allowedCatalogs", "official")
		mgr.Set("providers.allowExternal", "false")
		require.NoError(t, mgr.Save())

		reloadedMgr := NewManager(cfgPath)
		reloaded, err := reloadedMgr.Load()
		require.NoError(t, err)
		assert.Equal(t, []string{"exec", "git"}, reloaded.Providers.Denied)
		assert.Equal(t, []string{"http", "file"}, reloaded.Providers.Allowed)
		assert.Equal(t, []string{"official"}, reloaded.Providers.AllowedCatalogs)
		assert.False(t, reloaded.Providers.IsAllowExternal())
		assert.True(t, strings.Contains(reloaded.Providers.EffectiveDeniedSource(), cfgPath))

		sanitized := SanitizeConfig(reloaded)
		assert.Equal(t, reloaded.Providers.Denied, sanitized.Providers.Denied)
		assert.Equal(t, reloaded.Providers.Allowed, sanitized.Providers.Allowed)
		assert.Equal(t, reloaded.Providers.AllowedCatalogs, sanitized.Providers.AllowedCatalogs)
		require.NotNil(t, sanitized.Providers.AllowExternal)
		assert.False(t, *sanitized.Providers.AllowExternal)

		deleted, err := reloadedMgr.Delete("providers.denied")
		require.NoError(t, err)
		assert.True(t, deleted)

		afterDel, err := NewManager(cfgPath).Load()
		require.NoError(t, err)
		assert.Empty(t, afterDel.Providers.Denied)
		assert.Equal(t, []string{"http", "file"}, afterDel.Providers.Allowed)
	})

	t.Run("Save and SaveAs omit environment-only provider restrictions when no lower config layer exists", func(t *testing.T) {
		tmpDir := t.TempDir()
		savePath := filepath.Join(tmpDir, "config.yaml")
		saveAsPath := filepath.Join(tmpDir, "exported.yaml")

		t.Setenv("SCAFCTL_PROVIDERS_ALLOWED", "static,http")
		t.Setenv("SCAFCTL_PROVIDERS_DENIED", "exec")
		t.Setenv("SCAFCTL_PROVIDERS_ALLOWED_CATALOGS", "official")
		t.Setenv("SCAFCTL_PROVIDERS_ALLOW_EXTERNAL", "false")

		mgr := NewManager(savePath)
		loaded, err := mgr.Load()
		require.NoError(t, err)
		assert.Equal(t, []string{"static", "http"}, loaded.Providers.Allowed)
		assert.Equal(t, []string{"exec"}, loaded.Providers.Denied)
		assert.Equal(t, []string{"official"}, loaded.Providers.AllowedCatalogs)
		assert.False(t, loaded.Providers.IsAllowExternal())

		mgr.Set("logging.level", "debug")
		require.NoError(t, mgr.Save())
		require.NoError(t, mgr.SaveAs(saveAsPath))

		// Clear transient environment overrides before reloading persisted files.
		t.Setenv("SCAFCTL_PROVIDERS_ALLOWED", "")
		t.Setenv("SCAFCTL_PROVIDERS_DENIED", "")
		t.Setenv("SCAFCTL_PROVIDERS_ALLOWED_CATALOGS", "")
		t.Setenv("SCAFCTL_PROVIDERS_ALLOW_EXTERNAL", "")
		require.NoError(t, os.Unsetenv("SCAFCTL_PROVIDERS_ALLOWED"))
		require.NoError(t, os.Unsetenv("SCAFCTL_PROVIDERS_DENIED"))
		require.NoError(t, os.Unsetenv("SCAFCTL_PROVIDERS_ALLOWED_CATALOGS"))
		require.NoError(t, os.Unsetenv("SCAFCTL_PROVIDERS_ALLOW_EXTERNAL"))

		for _, p := range []string{savePath, saveAsPath} {
			raw, readErr := os.ReadFile(p)
			require.NoError(t, readErr, p)
			assert.NotContains(t, string(raw), "providers:", p)

			reloaded, loadErr := NewManager(p).Load()
			require.NoError(t, loadErr, p)
			assert.Equal(t, "debug", reloaded.Logging.Level, p)
			assert.False(t, reloaded.Providers.HasRestrictions(), p)
			assert.Empty(t, reloaded.Providers.Allowed, p)
			assert.Empty(t, reloaded.Providers.Denied, p)
			assert.Empty(t, reloaded.Providers.AllowedCatalogs, p)
			assert.Nil(t, reloaded.Providers.AllowExternal, p)
		}
	})

	t.Run("ParsedProviders and CheckProviderConfigLoad fail closed when invalid signature mode coexists with invalid allowlist", func(t *testing.T) {
		tmpDir := t.TempDir()
		cfgPath := filepath.Join(tmpDir, "invalid-both.yaml")
		require.NoError(t, os.WriteFile(cfgPath, []byte(`version: 1
plugins:
  signatures:
    mode: bogus
providers:
  allowed:
    - static
    - INVALID!
`), 0o600))

		mgr := NewManager(cfgPath)
		_, loadErr := mgr.Load()
		require.Error(t, loadErr)

		parsed := mgr.ParsedProviders()
		assert.Equal(t, []string{"static", "INVALID!"}, parsed.Allowed)

		ctx := WithLoadError(t.Context(), loadErr)
		fallbackCfg := &Config{Providers: parsed}
		checkErr := CheckProviderConfigLoad(ctx, fallbackCfg)
		require.Error(t, checkErr)
		assert.Contains(t, checkErr.Error(), "invalid providers configuration")
	})

	t.Run("ApplyLockedProvidersEnv prevents child CLI flags from clearing or widening host restrictions", func(t *testing.T) {
		tmpDir := t.TempDir()
		cfgPath := filepath.Join(tmpDir, "child.yaml")
		allowExt := false
		hostPolicy := ProvidersPolicyConfig{
			Allowed:         []string{"static", "official/*"},
			Denied:          []string{"exec"},
			AllowedCatalogs: []string{"official"},
			AllowExternal:   &allowExt,
			PolicySources: ProvidersPolicySources{
				Allowed:         "host-allowed",
				Denied:          "host-denied",
				AllowedCatalogs: "host-catalogs",
				AllowExternal:   "host-allow-ext",
			},
		}
		encoded, err := EncodeLockedProvidersPolicy(hostPolicy)
		require.NoError(t, err)
		t.Setenv("SCAFCTL"+LockedProvidersPolicyEnvSuffix, encoded)

		// Empty --allow-providers= and --deny-providers= cannot clear locked policy.
		mgr := NewManager(cfgPath, WithCLIProviderPolicy(true, nil, true, nil))
		cfg, err := mgr.Load()
		require.NoError(t, err)
		assert.Equal(t, []string{"static", "official/*"}, cfg.Providers.Allowed)
		assert.Equal(t, []string{"exec"}, cfg.Providers.Denied)
		assert.Equal(t, []string{"official"}, cfg.Providers.AllowedCatalogs)
		assert.False(t, cfg.Providers.IsAllowExternal())

		// Disjoint --allow-providers=http cannot authorize http or re-enable static.
		disjointMgr := NewManager(cfgPath, WithCLIProviderPolicy(true, []string{"http"}, false, nil))
		disjointCfg, err := disjointMgr.Load()
		require.NoError(t, err)
		assert.Contains(t, disjointCfg.Providers.Denied, "static")
		assert.NotContains(t, disjointCfg.Providers.Allowed, "http")
	})
}

func BenchmarkProvidersPolicyValidate(b *testing.B) {
	boolFalse := false
	cfg := ProvidersPolicyConfig{
		Allowed:         []string{"http", "file", "cel", "parameter", "validation", "official/git"},
		Denied:          []string{"exec", "official/oci"},
		AllowedCatalogs: []string{"official", "internal"},
		AllowExternal:   &boolFalse,
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_ = cfg.Validate()
	}
}
