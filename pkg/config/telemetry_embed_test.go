// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func generateTestCAPEM(t *testing.T) string {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)

	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "Test OTLP Root CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	require.NoError(t, err)
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

func TestTelemetryConfig_Validate(t *testing.T) {
	t.Parallel()
	caPEM := generateTestCAPEM(t)

	tests := []struct {
		name    string
		cfg     TelemetryConfig
		wantErr string
	}{
		{
			name: "empty config is valid",
			cfg:  TelemetryConfig{},
		},
		{
			name: "valid http/protobuf with headers, CA, and authProvider",
			cfg: TelemetryConfig{
				Endpoint:        "https://otel.example.com",
				Protocol:        "http/protobuf",
				SamplerType:     "traceidratio",
				SamplerArg:      0.25,
				Headers:         map[string]string{"X-Tenant": "platform"},
				CAFile:          "/etc/ssl/certs/ca.pem",
				CACert:          caPEM,
				AuthProvider:    "entra@work",
				AuthScope:       "api://otel-collector/.default",
				ShutdownTimeout: "1500ms",
			},
		},
		{
			name:    "rejects slash separator in authProvider",
			cfg:     TelemetryConfig{AuthProvider: "entra/work"},
			wantErr: "authProvider:",
		},
		{
			name:    "rejects empty profile after at-sign in authProvider",
			cfg:     TelemetryConfig{AuthProvider: "entra@"},
			wantErr: "authProvider:",
		},
		{
			name:    "rejects unsupported endpoint scheme",
			cfg:     TelemetryConfig{Endpoint: "ftp://otel.example.com"},
			wantErr: "endpoint:",
		},
		{
			name:    "rejects endpoint userinfo without echoing secret",
			cfg:     TelemetryConfig{Endpoint: "https://user:super-secret@otel.example.com"},
			wantErr: "userinfo",
		},
		{
			name:    "rejects C1 control character in header value",
			cfg:     TelemetryConfig{Headers: map[string]string{"X-Test": "bad\u0085val"}},
			wantErr: "control characters",
		},
		{
			name:    "invalid protocol",
			cfg:     TelemetryConfig{Protocol: "http/json"},
			wantErr: "protocol:",
		},
		{
			name:    "invalid samplerType",
			cfg:     TelemetryConfig{SamplerType: "probabilistic"},
			wantErr: "samplerType:",
		},
		{
			name:    "traceidratio out of range",
			cfg:     TelemetryConfig{SamplerType: "traceidratio", SamplerArg: 1.5},
			wantErr: "samplerArg:",
		},
		{
			name:    "invalid shutdownTimeout",
			cfg:     TelemetryConfig{ShutdownTimeout: "not-a-duration"},
			wantErr: "shutdownTimeout:",
		},
		{
			name:    "non-positive shutdownTimeout",
			cfg:     TelemetryConfig{ShutdownTimeout: "0s"},
			wantErr: "shutdownTimeout: must be positive",
		},
		{
			name:    "CRLF header injection rejected",
			cfg:     TelemetryConfig{Headers: map[string]string{"X-Test": "ok\r\nEvil: 1"}},
			wantErr: "must not contain control characters",
		},
		{
			name:    "invalid header name rejected",
			cfg:     TelemetryConfig{Headers: map[string]string{"Bad Header": "v"}},
			wantErr: "invalid HTTP header name",
		},
		{
			name:    "whitespace-only caFile rejected",
			cfg:     TelemetryConfig{CAFile: "   "},
			wantErr: "caFile: must not be whitespace-only",
		},
		{
			name:    "invalid inline caCert PEM rejected",
			cfg:     TelemetryConfig{CACert: "not-a-pem"},
			wantErr: "caCert: failed to parse PEM certificate",
		},
		{
			name:    "authScope without authProvider rejected",
			cfg:     TelemetryConfig{AuthScope: "api://otel/.default"},
			wantErr: "authScope: requires authProvider",
		},
		{
			name:    "authProvider with empty profile suffix rejected",
			cfg:     TelemetryConfig{AuthProvider: "entra/"},
			wantErr: "authProvider:",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := tt.cfg.Validate()
			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
		})
	}
}

func BenchmarkTelemetryConfig_Validate(b *testing.B) {
	cfg := TelemetryConfig{
		Endpoint:        "https://otel.example.com",
		Protocol:        "http/protobuf",
		SamplerType:     "traceidratio",
		SamplerArg:      0.5,
		Headers:         map[string]string{"X-Tenant": "platform"},
		AuthProvider:    "entra@work",
		AuthScope:       "api://otel/.default",
		ShutdownTimeout: "1500ms",
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_ = cfg.Validate()
	}
}

func TestSanitizeConfig_RedactsTelemetryHeaders(t *testing.T) {
	t.Parallel()
	enabled := false
	cfg := &Config{
		Telemetry: TelemetryConfig{
			Enabled:  &enabled,
			Endpoint: "https://otel.example.com",
			Protocol: "http/protobuf",
			Headers: map[string]string{
				"Authorization": "Bearer top-secret",
				"X-API-Key":     "collector-key",
			},
			AuthProvider:    "entra",
			AuthScope:       "api://otel/.default",
			ShutdownTimeout: "1500ms",
		},
	}
	assert.False(t, cfg.Telemetry.IsEnabled())

	sanitized := SanitizeConfig(cfg)
	require.NotNil(t, sanitized.Telemetry.Enabled)
	assert.False(t, *sanitized.Telemetry.Enabled)
	assert.Equal(t, "https://otel.example.com", sanitized.Telemetry.Endpoint)
	assert.Equal(t, "http/protobuf", sanitized.Telemetry.Protocol)
	assert.Equal(t, "entra", sanitized.Telemetry.AuthProvider)
	assert.Equal(t, "api://otel/.default", sanitized.Telemetry.AuthScope)
	assert.Equal(t, "1500ms", sanitized.Telemetry.ShutdownTimeout)
	assert.Equal(t, RedactedValue, sanitized.Telemetry.Headers["Authorization"])
	assert.Equal(t, RedactedValue, sanitized.Telemetry.Headers["X-API-Key"])
	assert.Equal(t, "Bearer top-secret", cfg.Telemetry.Headers["Authorization"], "original config must not be mutated")
	assert.Equal(t, RedactedValue, RedactSensitiveEnv("ACME_TELEMETRY_HEADERS", "Authorization=Bearer s"))
	assert.Equal(t, RedactedValue, RedactSensitiveEnv("OTEL_EXPORTER_OTLP_HEADERS", "Authorization=Bearer s"))
}

func TestManager_AirGappedEmbedderToggles(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(tmpDir, "cfg"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(tmpDir, "data"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(tmpDir, "cache"))

	t.Run("WithDisableOfficialCatalog strips official and selects embedder catalog", func(t *testing.T) {
		baseYAML := []byte(`
catalogs:
  - name: enterprise
    type: oci
    url: oci://registry.example.com/platform
`)
		mgr := NewManager("",
			WithAppName("acme"),
			WithEnvPrefix("ACME"),
			WithDisableOfficialCatalog(true),
			WithDisableEmbeddedAuthDefaults(true),
			WithDisableOfficialProviders(true),
			WithDisableOfficialAuthHandlers(true),
			WithBaseConfig(baseYAML),
		)
		cfg, err := mgr.Load()
		require.NoError(t, err)

		assert.True(t, cfg.Settings.DisableOfficialCatalog)
		assert.True(t, cfg.Settings.DisableEmbeddedAuthDefaults)
		assert.True(t, cfg.Settings.DisableOfficialProviders)
		assert.True(t, cfg.Settings.DisableOfficialAuthHandlers)
		assert.Equal(t, "enterprise", cfg.Settings.DefaultCatalog)
		_, hasOfficial := cfg.GetCatalog(CatalogNameOfficial)
		assert.False(t, hasOfficial, "official catalog must be absent")
		localCat, hasLocal := cfg.GetCatalog(CatalogNameLocal)
		require.True(t, hasLocal)
		assert.Contains(t, localCat.Path, "acme")
		assert.Contains(t, cfg.HTTPClient.CacheDir, "acme")
		assert.Equal(t, "acme:", cfg.HTTPClient.CacheKeyPrefix)
	})

	t.Run("config file setting disableOfficialCatalog strips official even without ManagerOption", func(t *testing.T) {
		cfgPath := filepath.Join(tmpDir, "user-airgap.yaml")
		require.NoError(t, os.WriteFile(cfgPath, []byte(`
settings:
  disableOfficialCatalog: true
`), 0o600))

		mgr := NewManager(cfgPath, WithAppName("acme"))
		cfg, err := mgr.Load()
		require.NoError(t, err)
		_, hasOfficial := cfg.GetCatalog(CatalogNameOfficial)
		assert.False(t, hasOfficial)
		assert.Equal(t, CatalogNameLocal, cfg.Settings.DefaultCatalog)
	})

	t.Run("EnsureDefaultsWithOptions omits official catalog and embedded OAuth client IDs", func(t *testing.T) {
		cfgPath := filepath.Join(tmpDir, "reset", "config.yaml")
		err := EnsureDefaultsWithOptions(cfgPath, nil, EnsureDefaultsOptions{
			DisableOfficialCatalog:      true,
			DisableEmbeddedAuthDefaults: true,
		})
		require.NoError(t, err)

		raw, err := os.ReadFile(cfgPath)
		require.NoError(t, err)
		var doc map[string]any
		require.NoError(t, yaml.Unmarshal(raw, &doc))
		assert.NotContains(t, string(raw), DefaultOfficialCatalogURL)
		assert.Nil(t, doc["auth"], "built-in GitHub and Entra OAuth client IDs must be omitted")

		// Pre-populate an official catalog and verify merge strips it when disabled.
		require.NoError(t, os.WriteFile(cfgPath, []byte(`
catalogs:
  - name: local
    type: filesystem
  - name: official
    type: oci
    url: oci://ghcr.io/oakwood-commons
settings:
  defaultCatalog: official
`), 0o600))
		require.NoError(t, EnsureDefaultsWithOptions(cfgPath, nil, EnsureDefaultsOptions{
			DisableOfficialCatalog:      true,
			DisableEmbeddedAuthDefaults: true,
		}))
		mergedRaw, err := os.ReadFile(cfgPath)
		require.NoError(t, err)
		assert.NotContains(t, string(mergedRaw), DefaultOfficialCatalogURL)
	})

	t.Run("Save prunes unchanged WithBaseConfig secrets and honors DisableOfficialCatalog", func(t *testing.T) {
		cfgPath := filepath.Join(tmpDir, "save-base", "config.yaml")
		baseYAML := []byte(`
catalogs:
  - name: enterprise
    type: oci
    url: oci://registry.example.com/platform
telemetry:
  endpoint: https://otel.example.com
  protocol: http/protobuf
  headers:
    x-collector-key: embedder-base-secret
`)
		mgr := NewManager(cfgPath,
			WithAppName("acme"),
			WithEnvPrefix("ACME"),
			WithDisableOfficialCatalog(true),
			WithBaseConfig(baseYAML),
		)
		_, err := mgr.Load()
		require.NoError(t, err)

		mgr.Set("logging.level", "debug")
		mgr.Set("telemetry.samplerType", "traceidratio")
		mgr.Set("telemetry.samplerArg", "0.25")
		require.NoError(t, mgr.Save())

		persistedBytes, err := os.ReadFile(cfgPath)
		require.NoError(t, err)
		persisted := string(persistedBytes)
		assert.NotContains(t, persisted, DefaultOfficialCatalogURL, "Save must not inject official catalog when DisableOfficialCatalog is true")
		assert.NotContains(t, persisted, "embedder-base-secret", "Save must not bake unchanged WithBaseConfig telemetry headers into user config.yaml")
		assert.Contains(t, persisted, "traceidratio")
	})

	t.Run("Save and SaveAs prune mixed-case inherited headers, replace headers case-insensitively, and preserve zero and false overrides", func(t *testing.T) {
		dir := filepath.Join(tmpDir, "mixed-case-and-zeros")
		cfgPath := filepath.Join(dir, "config.yaml")
		saveAsPath := filepath.Join(dir, "exported.yaml")
		require.NoError(t, os.MkdirAll(filepath.Join(dir, ConfigDirName), 0o700))
		require.NoError(t, os.WriteFile(
			filepath.Join(dir, ConfigDirName, "10-otel.yaml"),
			[]byte("telemetry:\n  headers:\n    X-DropIn-Token: dropin-secret\n    X-Numeric-DropIn: 456\n"),
			0o600,
		))

		baseYAML := []byte(`
telemetry:
  endpoint: https://otel.example.com
  protocol: http/protobuf
  insecure: true
  samplerType: traceidratio
  samplerArg: 0.75
  headers:
    Authorization: Bearer inherited-base-bearer
`)
		opts := []ManagerOption{
			WithAppName("acme"),
			WithEnvPrefix("ACME"),
			WithDisableOfficialCatalog(true),
			WithBaseConfig(baseYAML),
		}
		mgr := NewManager(cfgPath, opts...)
		_, err := mgr.Load()
		require.NoError(t, err)

		// Unrelated edit + explicit zero/false overrides must prune mixed-case
		// inherited Authorization and X-DropIn-Token while persisting insecure: false and samplerArg: 0.
		mgr.Set("logging.level", "info")
		mgr.Set("telemetry.insecure", false)
		mgr.Set("telemetry.samplerArg", "0")
		require.NoError(t, mgr.Save())
		require.NoError(t, mgr.SaveAs(saveAsPath))

		for _, p := range []string{cfgPath, saveAsPath} {
			raw, rErr := os.ReadFile(p)
			require.NoError(t, rErr)
			text := string(raw)
			assert.NotContains(t, text, "inherited-base-bearer", "mixed-case base Authorization must be pruned from %s", p)
			assert.NotContains(t, text, "dropin-secret", "mixed-case config.d header must be pruned from %s", p)
			assert.NotContains(t, text, "456", "numeric config.d header must be pruned from %s", p)
		}

		// Reload both Save and SaveAs outputs to verify explicit zero/false overrides.
		saveAsLoaded, err := NewManager(saveAsPath, opts...).Load()
		require.NoError(t, err)
		assert.False(t, saveAsLoaded.Telemetry.Insecure)
		assert.Equal(t, 0.0, saveAsLoaded.Telemetry.SamplerArg)

		reloadedMgr := NewManager(cfgPath, opts...)
		reloaded, err := reloadedMgr.Load()
		require.NoError(t, err)
		assert.False(t, reloaded.Telemetry.Insecure)
		assert.Equal(t, 0.0, reloaded.Telemetry.SamplerArg)

		// Case-insensitive header replacement + Viper Get traversal + subsequent unrelated Save.
		reloadedMgr.Set("telemetry.headers.Authorization", "Bearer user-override-token")
		reloadedMgr.Set("telemetry.headers.X-Tenant-ID", 123)
		assert.Equal(t, "Bearer user-override-token", reloadedMgr.Get("telemetry.headers.authorization"))
		require.NoError(t, reloadedMgr.Save())

		reloaded2Mgr := NewManager(cfgPath, opts...)
		reloaded2, err := reloaded2Mgr.Load()
		require.NoError(t, err)
		assert.False(t, reloaded2.Telemetry.Insecure)
		assert.Equal(t, 0.0, reloaded2.Telemetry.SamplerArg)
		assert.Equal(t, "Bearer user-override-token", reloaded2.Telemetry.Headers["authorization"])
		assert.Equal(t, "123", reloaded2.Telemetry.Headers["x-tenant-id"])
		assert.Equal(t, "456", reloaded2.Telemetry.Headers["x-numeric-dropin"])
		assert.Len(t, reloaded2.Telemetry.Headers, 4)

		// Case-insensitive Delete ("telemetry.headers.Authorization") removes lowercase "authorization" from disk,
		// and Set(..., nil) clears zero override back to WithBaseConfig's 0.75.
		removed, err := reloaded2Mgr.Delete("telemetry.headers.Authorization")
		require.NoError(t, err)
		assert.True(t, removed)

		reloaded3Mgr := NewManager(cfgPath, opts...)
		_, err = reloaded3Mgr.Load()
		require.NoError(t, err)
		reloaded3Mgr.Set("telemetry.samplerArg", nil)
		require.NoError(t, reloaded3Mgr.Save())

		reloaded4, err := NewManager(cfgPath, opts...).Load()
		require.NoError(t, err)
		assert.Equal(t, "Bearer inherited-base-bearer", reloaded4.Telemetry.Headers["authorization"])
		assert.Equal(t, 0.75, reloaded4.Telemetry.SamplerArg)

		// Standalone Save without dropIn/baseConfig preserves samplerArg: 0 across unrelated Save and clears on nil.
		standalonePath := filepath.Join(tmpDir, "standalone-zero.yaml")
		stMgr := NewManager(standalonePath)
		_, err = stMgr.Load()
		require.NoError(t, err)
		stMgr.Set("telemetry.samplerType", "traceidratio")
		stMgr.Set("telemetry.samplerArg", 0)
		stMgr.Set("telemetry.headers.Authorization", "Bearer standalone-secret")
		require.NoError(t, stMgr.Save())

		stMgr2 := NewManager(standalonePath)
		stReloaded, err := stMgr2.Load()
		require.NoError(t, err)
		assert.Equal(t, 0.0, stReloaded.Telemetry.SamplerArg)
		stMgr2.Set("logging.level", "info")
		require.NoError(t, stMgr2.Save())

		stMgr3 := NewManager(standalonePath)
		stReloaded2, err := stMgr3.Load()
		require.NoError(t, err)
		assert.Equal(t, 0.0, stReloaded2.Telemetry.SamplerArg)
		stMgr3.Set("telemetry.samplerArg", nil)
		stMgr3.Set("telemetry.headers.Authorization", nil)
		require.NoError(t, stMgr3.Save())

		stReloaded3, err := NewManager(standalonePath).Load()
		require.NoError(t, err)
		assert.Equal(t, 1.0, stReloaded3.Telemetry.SamplerArg)
		assert.Empty(t, stReloaded3.Telemetry.Headers)
	})
}

func TestSanitizeConfig_CatalogsAuthProfilesAndZeroValueLookup(t *testing.T) {
	t.Parallel()

	cidrs := []string{"10.0.0.0/8"}
	cfg := &Config{
		Catalogs: []CatalogConfig{
			{
				Name:              "enterprise",
				Type:              CatalogTypeOCI,
				URL:               "oci://registry.example.com/platform",
				AuthProvider:      "entra",
				AuthScope:         "api://catalog/.default",
				DiscoveryStrategy: DiscoveryStrategyIndex,
				HTTPClient: &HTTPClientConfig{
					Timeout:             "45s",
					AllowedPrivateCIDRs: &cidrs,
				},
			},
		},
		Auth: GlobalAuthConfig{
			Entra: &EntraAuthConfig{
				ClientID:      "entra-client",
				TenantID:      "entra-tenant",
				ClientSecret:  "entra-top-secret",
				ActiveProfile: "work",
				Profiles: map[string]*EntraProfileConfig{
					"work": {
						TenantID:       "work-tenant",
						ClientSecret:   "entra-profile-secret",
						FederatedToken: "entra-fed-secret",
					},
				},
			},
			GitHub: &GitHubAuthConfig{
				ClientID:      "gh-client",
				ClientSecret:  "gh-top-secret",
				ActiveProfile: "enterprise",
				Profiles: map[string]*GitHubProfileConfig{
					"enterprise": {
						Hostname:       "ghe.example.com",
						ClientSecret:   "gh-profile-secret",
						PrivateKey:     "-----BEGIN PRIVATE KEY-----",
						PrivateKeyPath: "/etc/keys/gh.pem",
					},
				},
			},
			GCP: &GCPAuthConfig{
				ClientID:              "gcp-client",
				ClientSecret:          "gcp-top-secret",
				ServiceAccountKeyFile: "/etc/keys/sa.json",
				ExternalAccountFile:   "/etc/gcp/wif.json",
				ActiveProfile:         "prod",
				Profiles: map[string]*GCPProfileConfig{
					"prod": {
						Project:               "prod-proj",
						ClientSecret:          "gcp-profile-secret",
						ServiceAccountKeyFile: "/etc/keys/prod-sa.json",
					},
				},
			},
			Handlers: map[string]HandlerConfig{
				"custom": {
					ActiveProfile: "corp",
					Settings:      map[string]any{"apiToken": "opaque-secret"},
				},
			},
		},
		APIServer: APIServerConfig{
			TLS: APITLSConfig{
				Enabled: false,
				Cert:    "/etc/ssl/cert.pem",
				Key:     "/etc/ssl/key.pem",
			},
		},
	}

	sanitized := SanitizeConfig(cfg)
	require.Len(t, sanitized.Catalogs, 1)
	assert.Equal(t, "entra", sanitized.Catalogs[0].AuthProvider)
	assert.Equal(t, "api://catalog/.default", sanitized.Catalogs[0].AuthScope)
	assert.Equal(t, DiscoveryStrategyIndex, sanitized.Catalogs[0].DiscoveryStrategy)
	require.NotNil(t, sanitized.Catalogs[0].HTTPClient)
	assert.Equal(t, "45s", sanitized.Catalogs[0].HTTPClient.Timeout)
	(*sanitized.Catalogs[0].HTTPClient.AllowedPrivateCIDRs)[0] = "mutated"
	assert.Equal(t, "10.0.0.0/8", (*cfg.Catalogs[0].HTTPClient.AllowedPrivateCIDRs)[0])

	require.NotNil(t, sanitized.Auth.Entra)
	assert.Equal(t, "work", sanitized.Auth.Entra.ActiveProfile)
	assert.Equal(t, RedactedValue, sanitized.Auth.Entra.ClientSecret)
	require.Contains(t, sanitized.Auth.Entra.Profiles, "work")
	assert.Equal(t, "work-tenant", sanitized.Auth.Entra.Profiles["work"].TenantID)
	assert.Equal(t, RedactedValue, sanitized.Auth.Entra.Profiles["work"].ClientSecret)
	assert.Equal(t, RedactedValue, sanitized.Auth.Entra.Profiles["work"].FederatedToken)

	require.NotNil(t, sanitized.Auth.GitHub)
	assert.Equal(t, "enterprise", sanitized.Auth.GitHub.ActiveProfile)
	assert.Equal(t, RedactedValue, sanitized.Auth.GitHub.ClientSecret)
	require.Contains(t, sanitized.Auth.GitHub.Profiles, "enterprise")
	assert.Equal(t, "ghe.example.com", sanitized.Auth.GitHub.Profiles["enterprise"].Hostname)
	assert.Equal(t, RedactedValue, sanitized.Auth.GitHub.Profiles["enterprise"].ClientSecret)
	assert.Equal(t, RedactedValue, sanitized.Auth.GitHub.Profiles["enterprise"].PrivateKey)
	assert.Equal(t, RedactedValue, sanitized.Auth.GitHub.Profiles["enterprise"].PrivateKeyPath)

	require.NotNil(t, sanitized.Auth.GCP)
	assert.Equal(t, "prod", sanitized.Auth.GCP.ActiveProfile)
	assert.Equal(t, RedactedValue, sanitized.Auth.GCP.GCPClientCredential)
	assert.Equal(t, RedactedValue, sanitized.Auth.GCP.ServiceAccountKeyFile)
	assert.Equal(t, "/etc/gcp/wif.json", sanitized.Auth.GCP.ExternalAccountFile)
	require.Contains(t, sanitized.Auth.GCP.Profiles, "prod")
	assert.Equal(t, "prod-proj", sanitized.Auth.GCP.Profiles["prod"].Project)
	assert.Equal(t, RedactedValue, sanitized.Auth.GCP.Profiles["prod"].ClientSecret)
	assert.Equal(t, RedactedValue, sanitized.Auth.GCP.Profiles["prod"].ServiceAccountKeyFile)

	// Zero-valued safe fields preserve their exact value instead of falling into redaction.
	tlsEnabled, ok := LookupSanitizedValue(cfg, "apiServer.tls.enabled")
	require.True(t, ok)
	assert.Equal(t, false, tlsEnabled)

	ghActive, ok := LookupSanitizedValue(cfg, "auth.github.activeProfile")
	require.True(t, ok)
	assert.Equal(t, "enterprise", ghActive)

	// Secret and excluded fields never leak through LookupSanitizedValue or RedactConfigValueForKey.
	tlsKey, ok := LookupSanitizedValue(cfg, "apiServer.tls.key")
	require.True(t, ok)
	assert.Equal(t, RedactedValue, tlsKey)

	_, excludedOK := LookupSanitizedValue(cfg, "auth.handlers.custom.apiToken")
	assert.False(t, excludedOK)

	assert.Equal(t, RedactedValue, RedactConfigValueForKey("telemetry.headers.Authorization", "Bearer secret"))
	assert.Equal(t, RedactedValue, RedactConfigValueForKey("telemetry.headers", "Authorization=secret"))
	assert.Equal(t, RedactedValue, RedactConfigValueForKey("auth.github.clientSecret", "secret"))
	assert.Equal(t, false, RedactConfigValueForKey("apiServer.tls.enabled", false))
	assert.Equal(t, "enterprise", RedactConfigValueForKey("auth.github.activeProfile", "enterprise"))
}

func TestWithBaseConfig_PreservesUserZeroValuedSettingsOverrideAcrossSave(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	require.NoError(t, os.WriteFile(cfgPath, []byte("settings:\n  quiet: false\n"), 0o600))

	baseYAML := []byte("settings:\n  quiet: true\n  noColor: true\n")
	mgr := NewManager(cfgPath, WithBaseConfig(baseYAML))
	cfg, err := mgr.Load()
	require.NoError(t, err)
	assert.False(t, cfg.Settings.Quiet)
	assert.True(t, cfg.Settings.NoColor)

	// Editing an unrelated setting must keep settings.quiet: false in config.yaml
	// without baking settings.noColor: true into config.yaml.
	mgr.Set("logging.level", "debug")
	require.NoError(t, mgr.Save())

	reloadedMgr := NewManager(cfgPath, WithBaseConfig(baseYAML))
	reloadedCfg, err := reloadedMgr.Load()
	require.NoError(t, err)
	assert.False(t, reloadedCfg.Settings.Quiet, "explicit false override in config.yaml must survive Save")
	assert.Equal(t, "debug", reloadedCfg.Logging.Level)

	rawSaved, err := os.ReadFile(cfgPath)
	require.NoError(t, err)
	assert.Contains(t, string(rawSaved), "quiet: false")
	assert.NotContains(t, string(rawSaved), "noColor")
}
