// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"fmt"
	"reflect"
	"strconv"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/api/middleware"
	"github.com/oakwood-commons/scafctl/pkg/plugin/identity"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestHTTPClientConfig_Validate_ValidConfig(t *testing.T) {
	t.Parallel()

	cfg := &HTTPClientConfig{
		Timeout:                           "30s",
		RetryMax:                          3,
		RetryWaitMin:                      "1s",
		RetryWaitMax:                      "30s",
		CacheType:                         "filesystem",
		CacheTTL:                          "10m",
		CircuitBreakerOpenTimeout:         "30s",
		CircuitBreakerMaxFailures:         5,
		CircuitBreakerHalfOpenMaxRequests: 1,
	}

	err := cfg.Validate()
	assert.NoError(t, err)
}

func TestHTTPClientConfig_Validate_EmptyConfig(t *testing.T) {
	t.Parallel()

	cfg := &HTTPClientConfig{}
	err := cfg.Validate()
	assert.NoError(t, err)
}

func TestHTTPClientConfig_Validate_InvalidTimeout(t *testing.T) {
	t.Parallel()

	cfg := &HTTPClientConfig{
		Timeout: "invalid",
	}

	err := cfg.Validate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "timeout")
	assert.Contains(t, err.Error(), "invalid duration")
}

func TestHTTPClientConfig_Validate_InvalidDurationWithoutUnit(t *testing.T) {
	t.Parallel()

	cfg := &HTTPClientConfig{
		Timeout: "30", // missing unit
	}

	err := cfg.Validate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "timeout")
	assert.Contains(t, err.Error(), "missing unit")
}

func TestHTTPClientConfig_Validate_InvalidRetryWaitMin(t *testing.T) {
	t.Parallel()

	cfg := &HTTPClientConfig{
		RetryWaitMin: "abc",
	}

	err := cfg.Validate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "retryWaitMin")
}

func TestHTTPClientConfig_Validate_InvalidCacheType(t *testing.T) {
	t.Parallel()

	cfg := &HTTPClientConfig{
		CacheType: "disk", // invalid, should be "memory" or "filesystem"
	}

	err := cfg.Validate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "cacheType")
	assert.Contains(t, err.Error(), "invalid value")
	assert.Contains(t, err.Error(), "disk")
}

func TestHTTPClientConfig_Validate_ValidCacheTypes(t *testing.T) {
	t.Parallel()

	for _, cacheType := range []string{"memory", "filesystem"} {
		cfg := &HTTPClientConfig{
			CacheType: cacheType,
		}
		err := cfg.Validate()
		assert.NoError(t, err, "cache type %q should be valid", cacheType)
	}
}

func TestHTTPClientConfig_Validate_NegativeRetryMax(t *testing.T) {
	t.Parallel()

	cfg := &HTTPClientConfig{
		RetryMax: -1,
	}

	err := cfg.Validate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "retryMax")
	assert.Contains(t, err.Error(), "non-negative")
}

func TestHTTPClientConfig_Validate_NegativeMemoryCacheSize(t *testing.T) {
	t.Parallel()

	cfg := &HTTPClientConfig{
		MemoryCacheSize: -100,
	}

	err := cfg.Validate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "memoryCacheSize")
}

func TestHTTPClientConfig_Validate_NegativeMaxCacheFileSize(t *testing.T) {
	t.Parallel()

	cfg := &HTTPClientConfig{
		MaxCacheFileSize: -1,
	}

	err := cfg.Validate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "maxCacheFileSize")
}

func TestHTTPClientConfig_Validate_NegativeCircuitBreakerMaxFailures(t *testing.T) {
	t.Parallel()

	cfg := &HTTPClientConfig{
		CircuitBreakerMaxFailures: -5,
	}

	err := cfg.Validate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "circuitBreakerMaxFailures")
}

func TestConfig_Validate_ValidConfig(t *testing.T) {
	t.Parallel()

	cfg := &Config{
		Version:  1,
		Settings: Settings{},
		Logging: LoggingConfig{
			Level: "info",
		},
		HTTPClient: HTTPClientConfig{
			Timeout:   "30s",
			CacheType: "filesystem",
		},
		Catalogs: []CatalogConfig{
			{
				Name: "test",
				Type: "filesystem",
				Path: "./test",
			},
		},
	}

	err := cfg.Validate()
	assert.NoError(t, err)
}

func TestConfig_Validate_InvalidHTTPClient(t *testing.T) {
	t.Parallel()

	cfg := &Config{
		HTTPClient: HTTPClientConfig{
			Timeout: "invalid",
		},
	}

	err := cfg.Validate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "httpClient")
	assert.Contains(t, err.Error(), "timeout")
}

func TestConfig_Validate_InvalidCatalogHTTPClient(t *testing.T) {
	t.Parallel()

	cfg := &Config{
		Catalogs: []CatalogConfig{
			{
				Name: "test",
				Type: "http",
				HTTPClient: &HTTPClientConfig{
					CacheType: "invalid-type",
				},
			},
		},
	}

	err := cfg.Validate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "catalogs[0]")
	assert.Contains(t, err.Error(), "httpClient")
	assert.Contains(t, err.Error(), "cacheType")
}

func TestConfig_Validate_InvalidCatalogType(t *testing.T) {
	t.Parallel()

	cfg := &Config{
		Catalogs: []CatalogConfig{
			{
				Name: "test",
				Type: "invalid-type",
			},
		},
	}

	err := cfg.Validate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "catalogs[0]")
	assert.Contains(t, err.Error(), "type")
}

func TestConfig_Validate_InvalidTokenPassThrough(t *testing.T) {
	t.Parallel()

	cfg := &Config{
		APIServer: APIServerConfig{
			TokenPassThrough: &TokenPassThroughConfig{
				AllowedHeaders: []string{"Bad Header"},
			},
		},
	}

	err := cfg.Validate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "apiServer")
	assert.Contains(t, err.Error(), "tokenPassThrough")
	assert.Contains(t, err.Error(), "invalid HTTP header suffix")
}

func TestTokenPassThroughConfig_Validate(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		cfg     *TokenPassThroughConfig
		wantErr string
	}{
		{
			name: "nil",
			cfg:  nil,
		},
		{
			name: "valid",
			cfg: &TokenPassThroughConfig{
				AllowedHeaders: []string{"Github", "Azure-Ad"},
			},
		},
		{
			name: "explicit empty list",
			cfg: &TokenPassThroughConfig{
				AllowedHeaders: []string{},
			},
		},
		{
			name: "empty suffix",
			cfg: &TokenPassThroughConfig{
				AllowedHeaders: []string{""},
			},
			wantErr: "allowedHeaders[0]: must not be empty",
		},
		{
			name: "prefixed suffix",
			cfg: &TokenPassThroughConfig{
				AllowedHeaders: []string{fmt.Sprintf("%s%s", middleware.TokenHeaderPrefix, "Github")},
			},
			wantErr: fmt.Sprintf("allowedHeaders[0]: must not include %s prefix", middleware.TokenHeaderPrefix),
		},
		{
			name: "invalid suffix",
			cfg: &TokenPassThroughConfig{
				AllowedHeaders: []string{"Bad Header"},
			},
			wantErr: `allowedHeaders[0]: invalid HTTP header suffix "Bad Header"`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := tt.cfg.Validate()
			if tt.wantErr == "" {
				assert.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
		})
	}
}

func TestConfig_CheckVersion_Current(t *testing.T) {
	t.Parallel()

	cfg := &Config{
		Version: CurrentConfigVersion,
	}

	warning := cfg.CheckVersion()
	assert.Empty(t, warning)
}

func TestConfig_CheckVersion_Missing(t *testing.T) {
	t.Parallel()

	cfg := &Config{
		Version: 0,
	}

	warning := cfg.CheckVersion()
	assert.Contains(t, warning, "no version specified")
}

func TestConfig_CheckVersion_Outdated(t *testing.T) {
	t.Parallel()

	cfg := &Config{
		Version: CurrentConfigVersion - 1,
	}

	// Only test if there's a version before current
	if CurrentConfigVersion > 1 {
		warning := cfg.CheckVersion()
		assert.Contains(t, warning, "outdated")
	}
}

func TestConfig_CheckVersion_Future(t *testing.T) {
	t.Parallel()

	cfg := &Config{
		Version: CurrentConfigVersion + 1,
	}

	warning := cfg.CheckVersion()
	assert.Contains(t, warning, "newer than supported")
}

func TestValidHTTPClientCacheTypes(t *testing.T) {
	t.Parallel()

	types := ValidHTTPClientCacheTypes()
	assert.Contains(t, types, "memory")
	assert.Contains(t, types, "filesystem")
	assert.Len(t, types, 2)
}

func TestIsValidHTTPClientCacheType(t *testing.T) {
	t.Parallel()

	assert.True(t, IsValidHTTPClientCacheType("memory"))
	assert.True(t, IsValidHTTPClientCacheType("filesystem"))
	assert.False(t, IsValidHTTPClientCacheType("disk"))
	assert.False(t, IsValidHTTPClientCacheType(""))
	assert.False(t, IsValidHTTPClientCacheType("MEMORY"))
}

func TestValidDiscoveryStrategies(t *testing.T) {
	t.Parallel()

	strategies := ValidDiscoveryStrategies()
	assert.Contains(t, strategies, "auto")
	assert.Contains(t, strategies, "index")
	assert.Contains(t, strategies, "api")
	assert.Len(t, strategies, 3)
}

func TestIsValidDiscoveryStrategy(t *testing.T) {
	t.Parallel()

	assert.True(t, IsValidDiscoveryStrategy("auto"))
	assert.True(t, IsValidDiscoveryStrategy("index"))
	assert.True(t, IsValidDiscoveryStrategy("api"))
	assert.False(t, IsValidDiscoveryStrategy(""))
	assert.False(t, IsValidDiscoveryStrategy("fast"))
	assert.False(t, IsValidDiscoveryStrategy("AUTO"))
}

func TestConfig_Validate_InvalidDiscoveryStrategy(t *testing.T) {
	t.Parallel()

	cfg := &Config{
		Catalogs: []CatalogConfig{
			{
				Name:              "test",
				Type:              "oci",
				DiscoveryStrategy: "invalid",
			},
		},
	}

	err := cfg.Validate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "catalogs[0]")
	assert.Contains(t, err.Error(), "discoveryStrategy")
}

func TestConfig_Validate_ValidDiscoveryStrategy(t *testing.T) {
	t.Parallel()

	for _, strategy := range []DiscoveryStrategy{DiscoveryStrategyAuto, DiscoveryStrategyIndex, DiscoveryStrategyAPI} {
		cfg := &Config{
			Catalogs: []CatalogConfig{
				{
					Name:              "test",
					Type:              "oci",
					DiscoveryStrategy: strategy,
				},
			},
		}

		err := cfg.Validate()
		assert.NoError(t, err, "strategy %q should be valid", strategy)
	}
}

func TestValidCatalogArtifactKinds(t *testing.T) {
	t.Parallel()

	kinds := ValidCatalogArtifactKinds()
	assert.Equal(t, []string{"solution", "provider", "auth-handler"}, kinds)
	assert.True(t, IsValidCatalogArtifactKind("solution"))
	assert.True(t, IsValidCatalogArtifactKind("provider"))
	assert.True(t, IsValidCatalogArtifactKind("auth-handler"))
	assert.False(t, IsValidCatalogArtifactKind(""))
	assert.False(t, IsValidCatalogArtifactKind("plugin"))
	assert.False(t, IsValidCatalogArtifactKind("SOLUTION"))
}

func TestCatalogConfig_Validate_ArtifactKinds(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		kinds   []string
		wantErr string
	}{
		{name: "nil means all kinds", kinds: nil},
		{name: "empty slice means all kinds", kinds: []string{}},
		{name: "solution only", kinds: []string{"solution"}},
		{name: "all three valid kinds", kinds: []string{"solution", "provider", "auth-handler"}},
		{name: "invalid kind rejected", kinds: []string{"solution", "bogus"}, wantErr: `artifactKinds[1]: invalid value "bogus"`},
		{name: "empty string entry rejected", kinds: []string{""}, wantErr: `artifactKinds[0]: invalid value ""`},
		{name: "duplicate kind rejected", kinds: []string{"solution", "solution"}, wantErr: `artifactKinds[1]: duplicate value "solution"`},
		{
			name:    "more than maxItems rejected",
			kinds:   []string{"solution", "provider", "auth-handler", "solution"},
			wantErr: "artifactKinds: 4 entries exceed the maximum of 3",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg := &Config{
				Catalogs: []CatalogConfig{
					{
						Name:          "corp",
						Type:          CatalogTypeOCI,
						URL:           "oci://registry.example.com/catalog",
						ArtifactKinds: tc.kinds,
					},
				},
			}
			err := cfg.Validate()
			if tc.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), "catalogs[0]")
				assert.Contains(t, err.Error(), tc.wantErr)
				return
			}
			require.NoError(t, err)
		})
	}
}

func TestCatalogConfig_ServesArtifactKind(t *testing.T) {
	t.Parallel()

	allKinds := CatalogConfig{Name: "all"}
	assert.True(t, allKinds.ServesArtifactKind(CatalogArtifactKindSolution))
	assert.True(t, allKinds.ServesArtifactKind(CatalogArtifactKindProvider))
	assert.True(t, allKinds.ServesArtifactKind(CatalogArtifactKindAuthHandler))
	assert.True(t, allKinds.ServesPluginKinds())

	solutionsOnly := CatalogConfig{Name: "sols", ArtifactKinds: []string{CatalogArtifactKindSolution}}
	assert.True(t, solutionsOnly.ServesArtifactKind(CatalogArtifactKindSolution))
	assert.False(t, solutionsOnly.ServesArtifactKind(CatalogArtifactKindProvider))
	assert.False(t, solutionsOnly.ServesArtifactKind(CatalogArtifactKindAuthHandler))
	assert.False(t, solutionsOnly.ServesPluginKinds())

	providersOnly := CatalogConfig{Name: "provs", ArtifactKinds: []string{CatalogArtifactKindProvider}}
	assert.False(t, providersOnly.ServesArtifactKind(CatalogArtifactKindSolution))
	assert.True(t, providersOnly.ServesArtifactKind(CatalogArtifactKindProvider))
	assert.False(t, providersOnly.ServesArtifactKind(CatalogArtifactKindAuthHandler))
	assert.True(t, providersOnly.ServesPluginKinds())

	authOnly := CatalogConfig{Name: "auth", ArtifactKinds: []string{CatalogArtifactKindAuthHandler}}
	assert.False(t, authOnly.ServesArtifactKind(CatalogArtifactKindSolution))
	assert.False(t, authOnly.ServesArtifactKind(CatalogArtifactKindProvider))
	assert.True(t, authOnly.ServesArtifactKind(CatalogArtifactKindAuthHandler))
	assert.True(t, authOnly.ServesPluginKinds())
}

func TestLoggingConfig_Validate(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		cfg     LoggingConfig
		wantErr bool
		errMsg  string
	}{
		{
			name: "valid default config",
			cfg: LoggingConfig{
				Level:      "info",
				Format:     LoggingFormatJSON,
				Timestamps: true,
			},
			wantErr: false,
		},
		{
			name: "valid debug level",
			cfg: LoggingConfig{
				Level:  "debug",
				Format: LoggingFormatText,
			},
			wantErr: false,
		},
		{
			name: "valid error level",
			cfg: LoggingConfig{
				Level: "error",
			},
			wantErr: false,
		},
		{
			name: "valid trace level",
			cfg: LoggingConfig{
				Level: "trace",
			},
			wantErr: false,
		},
		{
			name: "valid numeric V-level",
			cfg: LoggingConfig{
				Level: "3",
			},
			wantErr: false,
		},
		{
			name: "valid none level",
			cfg: LoggingConfig{
				Level: "none",
			},
			wantErr: false,
		},
		{
			name: "empty format is valid",
			cfg: LoggingConfig{
				Level:  "info",
				Format: "",
			},
			wantErr: false,
		},
		{
			name: "invalid level string",
			cfg: LoggingConfig{
				Level: "verbose",
			},
			wantErr: true,
			errMsg:  "level: invalid log level",
		},
		{
			name: "valid console format",
			cfg: LoggingConfig{
				Level:  "info",
				Format: LoggingFormatConsole,
			},
			wantErr: false,
		},
		{
			name: "invalid format",
			cfg: LoggingConfig{
				Level:  "info",
				Format: "xml",
			},
			wantErr: true,
			errMsg:  "format: must be",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := tc.cfg.Validate()
			if tc.wantErr {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tc.errMsg)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

// TestAPIServerConfig_Validate_MaxHeaderBytes asserts the advertised 4MB
// ceiling is actually enforced. The `maximum` struct tag documents it for
// schema consumers but the config loader never applies struct tags, so without
// this check an operator could configure an unbounded per-connection header
// buffer despite the documented guarantee.
func TestAPIServerConfig_Validate_MaxHeaderBytes(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		value   int
		wantErr bool
	}{
		{"unset uses the default", 0, false},
		{"below the cap", 1 << 20, false},
		{"exactly at the cap", settings.MaxAPIMaxHeaderBytes, false},
		{"one byte over the cap", settings.MaxAPIMaxHeaderBytes + 1, true},
		{"far over the cap", 1 << 30, true},
		{"negative", -1, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			cfg := &Config{APIServer: APIServerConfig{MaxHeaderBytes: tt.value}}

			err := cfg.Validate()
			if !tt.wantErr {
				assert.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), "apiServer")
			assert.Contains(t, err.Error(), "maxHeaderBytes")
		})
	}
}

// TestAPIServerConfig_Validate_AllowedHosts asserts an allowlist that would be
// configured-but-inert is rejected at startup rather than silently accepting
// every Host, while both documented opt-outs stay valid. The advertised
// entry cap is enforced here too: `maxItems` is schema-only, and the allowlist
// is scanned on every request.
func TestAPIServerConfig_Validate_AllowedHosts(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		hosts   []string
		wantErr bool
	}{
		{"unset", nil, false},
		{"explicit wildcard opt-out", []string{"*"}, false},
		{"usable entries", []string{"api.example.com", "*.internal.example.com"}, false},
		{"only blanks", []string{"", "   "}, true},
		{"only the malformed wildcard", []string{"*."}, true},
		{"exactly at the entry cap", hostList(settings.MaxAPIAllowedHosts), false},
		{"one entry over the cap", hostList(settings.MaxAPIAllowedHosts + 1), true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			cfg := &Config{APIServer: APIServerConfig{AllowedHosts: tt.hosts}}

			err := cfg.Validate()
			if !tt.wantErr {
				assert.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), "apiServer")
			assert.Contains(t, err.Error(), "allowedHosts")
		})
	}
}

// hostList builds n distinct, individually valid allowlist entries so a
// length-boundary case is not conflated with a normalization failure.
func hostList(n int) []string {
	hosts := make([]string, 0, n)
	for i := range n {
		hosts = append(hosts, fmt.Sprintf("host%d.example.com", i))
	}
	return hosts
}

// TestAPIServerConfig_TagsMatchRuntimeLimits pins the struct tags that document
// the apiServer bounds to the constants that actually enforce them. The tags
// are what schema consumers read; the constants are what Validate checks.
// Nothing but this test ties the two together, and a schema that advertises a
// bound the runtime does not apply is exactly the drift these limits exist to
// close.
func TestAPIServerConfig_TagsMatchRuntimeLimits(t *testing.T) {
	t.Parallel()

	tests := []struct {
		field string
		tag   string
		want  int
	}{
		{"MaxHeaderBytes", "maximum", settings.MaxAPIMaxHeaderBytes},
		{"AllowedHosts", "maxItems", settings.MaxAPIAllowedHosts},
	}

	typ := reflect.TypeOf(APIServerConfig{})
	for _, tt := range tests {
		t.Run(tt.field, func(t *testing.T) {
			t.Parallel()

			field, ok := typ.FieldByName(tt.field)
			require.True(t, ok, "APIServerConfig has no field %s", tt.field)

			raw, ok := field.Tag.Lookup(tt.tag)
			require.True(t, ok, "%s is missing its `%s` tag, so the schema no longer advertises the bound", tt.field, tt.tag)

			got, err := strconv.Atoi(raw)
			require.NoError(t, err, "%s `%s` tag is not an integer", tt.field, tt.tag)
			assert.Equal(t, tt.want, got,
				"%s `%s:%q` disagrees with the constant Validate enforces", tt.field, tt.tag, raw)
		})
	}

	rcField, ok := reflect.TypeOf(APIRequestContextConfig{}).FieldByName("AllowedHeaders")
	require.True(t, ok)
	rawMax, ok := rcField.Tag.Lookup("maxItems")
	require.True(t, ok)
	gotMax, err := strconv.Atoi(rawMax)
	require.NoError(t, err)
	assert.Equal(t, MaxAPIRequestContextAllowedHeaders, gotMax)
	assert.Equal(t, spec.MaxRequestContextAllowedHeaders, gotMax)
	assert.Equal(t, spec.MaxRequestContextHeaderLength, MaxAPIRequestContextHeaderLength)
}

func TestAPIServerConfig_Validate_RequestContext(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		rc      APIRequestContextConfig
		wantErr string
	}{
		{
			name: "zero value is valid",
			rc:   APIRequestContextConfig{},
		},
		{
			name: "allowlisted safe headers are valid",
			rc: APIRequestContextConfig{
				AllowedHeaders: []string{"X-Tenant-ID", "x-correlation-id"},
				IncludePII:     true,
				TrustProxy:     true,
			},
		},
		{
			name: "authorization header is rejected",
			rc: APIRequestContextConfig{
				AllowedHeaders: []string{"Authorization"},
			},
			wantErr: "requestContext: allowedHeaders",
		},
		{
			name: "cookie header is rejected",
			rc: APIRequestContextConfig{
				AllowedHeaders: []string{"Cookie"},
			},
			wantErr: "requestContext: allowedHeaders",
		},
		{
			name: "x-authorization prefix is rejected",
			rc: APIRequestContextConfig{
				AllowedHeaders: []string{"X-Authorization-Github"},
			},
			wantErr: "requestContext: allowedHeaders",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg := &Config{APIServer: APIServerConfig{RequestContext: tt.rc}}
			err := cfg.Validate()
			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
		})
	}
}

func TestPluginSignaturesConfig_Validate(t *testing.T) {
	t.Parallel()

	issuerList := func(n int) []string {
		out := make([]string, 0, n)
		for i := range n {
			out = append(out, fmt.Sprintf("https://issuer%d.example.com", i))
		}
		return out
	}
	identityList := func(n int) []string {
		out := make([]string, 0, n)
		for i := range n {
			out = append(out, fmt.Sprintf("https://github.com/my-org/repo-%d/*", i))
		}
		return out
	}

	tests := []struct {
		name      string
		sig       PluginSignaturesConfig
		wantErr   string
		wantErrIs error
	}{
		{name: "empty default valid", sig: PluginSignaturesConfig{}},
		{name: "off mode valid without pairs", sig: PluginSignaturesConfig{Mode: "off"}},
		{
			name: "off mode with valid {name} and {kind} templates",
			sig: PluginSignaturesConfig{
				Mode: "off",
				TrustedIdentities: []string{
					"https://github.com/my-org/sln-{name}/.github/workflows/*",
					"https://github.com/my-org/scafctl-{kind}-{name}/.github/workflows/*",
				},
			},
		},
		{
			name: "off mode still validates malformed placeholder syntax",
			sig: PluginSignaturesConfig{
				Mode:              "off",
				TrustedIdentities: []string{"https://github.com/my-org/{repo}/*"},
			},
			wantErr:   "plugins: signatures: trustedIdentities[0]",
			wantErrIs: identity.ErrInvalidIdentityPattern,
		},
		{
			name: "empty mode still validates unbalanced braces",
			sig: PluginSignaturesConfig{
				TrustedIdentities: []string{"https://github.com/my-org/{name/*"},
			},
			wantErr:   "plugins: signatures: trustedIdentities[0]",
			wantErrIs: identity.ErrInvalidIdentityPattern,
		},
		{
			name: "warn mode valid with pairs",
			sig: PluginSignaturesConfig{
				Mode:              "warn",
				TrustedIssuers:    []string{"https://token.actions.githubusercontent.com"},
				TrustedIdentities: []string{"https://github.com/oakwood-commons/*"},
			},
		},
		{
			name: "enforce mode valid with templates at max caps",
			sig: PluginSignaturesConfig{
				Mode:              "enforce",
				TrustedIssuers:    issuerList(MaxTrustedIssuers),
				TrustedIdentities: identityList(MaxTrustedIdentities),
			},
		},
		{
			name:    "unknown mode rejected",
			sig:     PluginSignaturesConfig{Mode: "strict"},
			wantErr: `plugins: signatures: mode: unknown signature mode "strict"`,
		},
		{
			name: "warn mode missing trustedIssuers rejected",
			sig: PluginSignaturesConfig{
				Mode:              "warn",
				TrustedIdentities: []string{"https://github.com/my-org/*"},
			},
			wantErr: `mode "warn" requires at least one trustedIssuers and one trustedIdentities entry`,
		},
		{
			name: "enforce mode missing trustedIdentities rejected",
			sig: PluginSignaturesConfig{
				Mode:           "enforce",
				TrustedIssuers: []string{"https://token.actions.githubusercontent.com"},
			},
			wantErr: `mode "enforce" requires at least one trustedIssuers and one trustedIdentities entry`,
		},
		{
			name: "blank issuer rejected",
			sig: PluginSignaturesConfig{
				Mode:              "enforce",
				TrustedIssuers:    []string{"   "},
				TrustedIdentities: []string{"https://github.com/my-org/*"},
			},
			wantErr: "trustedIssuers[0]: must not be empty",
		},
		{
			name: "trustedIssuers over cap rejected",
			sig: PluginSignaturesConfig{
				Mode:              "off",
				TrustedIssuers:    issuerList(MaxTrustedIssuers + 1),
				TrustedIdentities: []string{"https://github.com/my-org/*"},
			},
			wantErr: fmt.Sprintf("trustedIssuers: %d entries exceed the maximum of %d", MaxTrustedIssuers+1, MaxTrustedIssuers),
		},
		{
			name: "trustedIdentities over cap rejected",
			sig: PluginSignaturesConfig{
				Mode:              "off",
				TrustedIssuers:    []string{"https://token.actions.githubusercontent.com"},
				TrustedIdentities: identityList(MaxTrustedIdentities + 1),
			},
			wantErr: fmt.Sprintf("trustedIdentities: %d entries exceed the maximum of %d", MaxTrustedIdentities+1, MaxTrustedIdentities),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg := &Config{Plugins: PluginsConfig{Signatures: tt.sig}}
			err := cfg.Validate()
			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
			if tt.wantErrIs != nil {
				assert.ErrorIs(t, err, tt.wantErrIs)
			}
		})
	}

	var nilPlugins *PluginsConfig
	assert.NoError(t, nilPlugins.Validate())
	var nilSigs *PluginSignaturesConfig
	assert.NoError(t, nilSigs.Validate())
}

func TestPluginSignaturesConfig_TagsMatchRuntimeLimits(t *testing.T) {
	t.Parallel()

	tests := []struct {
		field string
		tag   string
		want  int
	}{
		{"TrustedIssuers", "maxItems", MaxTrustedIssuers},
		{"TrustedIdentities", "maxItems", MaxTrustedIdentities},
	}

	typ := reflect.TypeOf(PluginSignaturesConfig{})
	for _, tt := range tests {
		t.Run(tt.field, func(t *testing.T) {
			t.Parallel()

			field, ok := typ.FieldByName(tt.field)
			require.True(t, ok, "PluginSignaturesConfig has no field %s", tt.field)

			raw, ok := field.Tag.Lookup(tt.tag)
			require.True(t, ok, "%s is missing its `%s` tag", tt.field, tt.tag)

			got, err := strconv.Atoi(raw)
			require.NoError(t, err, "%s `%s` tag is not an integer", tt.field, tt.tag)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestPluginsConfig_ValidateFetchTuning(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		config  PluginsConfig
		wantErr string
	}{
		{name: "unset values are valid", config: PluginsConfig{}},
		{
			name: "explicit valid values",
			config: PluginsConfig{
				FetchTimeout:       "3m",
				ResolveTimeout:     "15s",
				FetchConcurrency:   8,
				ResolveConcurrency: 4,
			},
		},
		{name: "invalid fetch timeout", config: PluginsConfig{FetchTimeout: "abc"}, wantErr: "fetchTimeout: invalid duration"},
		{name: "zero resolve timeout", config: PluginsConfig{ResolveTimeout: "0"}, wantErr: "resolveTimeout: must be positive"},
		{name: "negative fetch concurrency", config: PluginsConfig{FetchConcurrency: -2}, wantErr: "fetchConcurrency: must not be negative"},
		{name: "resolve concurrency too high", config: PluginsConfig{ResolveConcurrency: 1000}, wantErr: "resolveConcurrency: must be at most"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := tt.config.Validate()
			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
		})
	}

	t.Run("top-level validation prefixes plugins", func(t *testing.T) {
		t.Parallel()
		cfg := &Config{Plugins: PluginsConfig{FetchTimeout: "nope"}}
		err := cfg.Validate()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "plugins: fetchTimeout: invalid duration")
		assert.False(t, isSignatureOnlyValidationError(fmt.Errorf("invalid config: %w", err)),
			"fetch tuning errors must not be tolerated as signature-only")
	})
}

func TestPluginsConfig_FetchTuningTagsMatchRuntimeLimits(t *testing.T) {
	t.Parallel()

	tests := []struct {
		field string
		tag   string
		want  int
	}{
		{"FetchConcurrency", "maximum", settings.MaxPluginFetchConcurrency},
		{"ResolveConcurrency", "maximum", settings.MaxPluginResolveConcurrency},
	}

	for _, typ := range []reflect.Type{reflect.TypeOf(PluginsConfig{}), reflect.TypeOf(PluginFetchValues{})} {
		for _, tt := range tests {
			t.Run(typ.Name()+"/"+tt.field, func(t *testing.T) {
				t.Parallel()

				field, ok := typ.FieldByName(tt.field)
				require.True(t, ok, "%s has no field %s", typ.Name(), tt.field)

				raw, ok := field.Tag.Lookup(tt.tag)
				require.True(t, ok, "%s is missing its `%s` tag", tt.field, tt.tag)

				got, err := strconv.Atoi(raw)
				require.NoError(t, err, "%s `%s` tag is not an integer", tt.field, tt.tag)
				assert.Equal(t, tt.want, got)
			})
		}
	}
}

func TestNormalizeCIDR(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		entry string
		want  string
		// wantErrContains is checked when the entry must be rejected.
		wantErrContains string
	}{
		{name: "IPv4 CIDR passes through", entry: "10.0.0.0/8", want: "10.0.0.0/8"},
		{name: "IPv6 CIDR passes through", entry: "fd00::/8", want: "fd00::/8"},
		{name: "IPv6 CIDR with a dotted-quad tail is not mapped, passes", entry: "64:ff9b::/96", want: "64:ff9b::/96"},
		{name: "surrounding space is tolerated", entry: "  10.0.0.0/8  ", want: "10.0.0.0/8"},
		{name: "bare IPv4 widens to /32", entry: "10.0.0.5", want: "10.0.0.5/32"},
		{name: "bare IPv6 widens to /128", entry: "fd00::1", want: "fd00::1/128"},
		{name: "bare IPv4-mapped literal narrows to the IPv4 /32", entry: "::ffff:192.168.1.5", want: "192.168.1.5/32"},
		{
			name:            "empty entry is rejected",
			entry:           "",
			wantErrContains: "empty",
		},
		{
			name:            "whitespace-only entry is rejected",
			entry:           "   ",
			wantErrContains: "empty",
		},
		{
			name:            "hostname is rejected",
			entry:           "example.com",
			wantErrContains: "not a valid IP address or CIDR block",
		},
		{
			name:            "out-of-range prefix is rejected",
			entry:           "10.0.0.0/33",
			wantErrContains: "not a valid CIDR block",
		},
		{
			name:            "malformed CIDR is rejected",
			entry:           "10.0.0.0/",
			wantErrContains: "not a valid CIDR block",
		},
		{
			// Go parses "::ffff:127.0.0.1/32" as the IPv6 network ::/32 -- a
			// vast range including ::1 -- rather than the single mapped host
			// the text names. The operator wrote the mapped form meaning one
			// host as an exception; refusing it (and naming the equivalent
			// IPv4 form) is the only reading that fails closed.
			name:            "IPv4-mapped IPv6 CIDR is rejected instead of silently widening",
			entry:           "::ffff:127.0.0.1/32",
			wantErrContains: "write the equivalent IPv4 CIDR",
		},
		{
			name:            "IPv4-mapped IPv6 CIDR with host bits is rejected",
			entry:           "::ffff:10.42.7.9/24",
			wantErrContains: "write the equivalent IPv4 CIDR",
		},
		{
			name:            "hex-form IPv4-mapped CIDR is rejected too",
			entry:           "::ffff:a00:0/120",
			wantErrContains: "write the equivalent IPv4 CIDR",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := NormalizeCIDR(tt.entry)

			if tt.wantErrContains != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErrContains)
				assert.Empty(t, got)
				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestHTTPClientConfig_Validate_AllowedPrivateCIDRs(t *testing.T) {
	t.Parallel()

	t.Run("valid entries are accepted", func(t *testing.T) {
		t.Parallel()
		cfg := &HTTPClientConfig{
			AllowedPrivateCIDRs: PrivateCIDRList("10.0.0.0/8", "192.168.1.5", "fd00::/8"),
		}
		assert.NoError(t, cfg.Validate())
	})

	t.Run("an empty list is accepted", func(t *testing.T) {
		t.Parallel()
		cfg := &HTTPClientConfig{AllowedPrivateCIDRs: PrivateCIDRList()}
		assert.NoError(t, cfg.Validate())
	})

	// A malformed entry must fail loudly at startup rather than being dropped,
	// which would silently narrow the allowlist the operator asked for.
	t.Run("a malformed entry is rejected and located", func(t *testing.T) {
		t.Parallel()
		cfg := &HTTPClientConfig{
			AllowedPrivateCIDRs: PrivateCIDRList("10.0.0.0/8", "nonsense"),
		}
		err := cfg.Validate()

		require.Error(t, err)
		assert.Contains(t, err.Error(), "allowedPrivateCIDRs[1]",
			"the error must say which entry is wrong")
		assert.Contains(t, err.Error(), "nonsense")
	})

	// The runtime check and the advertised `maxItems` schema cap must not
	// drift apart: exactly at the limit must pass, and one over must be
	// rejected with a message naming both the actual and maximum count.
	t.Run("exactly the maximum entries is accepted", func(t *testing.T) {
		t.Parallel()
		entries := make([]string, settings.MaxAllowedPrivateCIDRs)
		for i := range entries {
			entries[i] = fmt.Sprintf("10.%d.0.0/16", i%256)
		}
		cfg := &HTTPClientConfig{AllowedPrivateCIDRs: PrivateCIDRList(entries...)}
		assert.NoError(t, cfg.Validate())
	})

	t.Run("one entry over the maximum is rejected", func(t *testing.T) {
		t.Parallel()
		entries := make([]string, settings.MaxAllowedPrivateCIDRs+1)
		for i := range entries {
			entries[i] = fmt.Sprintf("10.%d.0.0/16", i%256)
		}
		cfg := &HTTPClientConfig{AllowedPrivateCIDRs: PrivateCIDRList(entries...)}
		err := cfg.Validate()

		require.Error(t, err)
		assert.Contains(t, err.Error(), "allowedPrivateCIDRs")
		assert.Contains(t, err.Error(), fmt.Sprintf("%d", settings.MaxAllowedPrivateCIDRs+1))
		assert.Contains(t, err.Error(), fmt.Sprintf("%d", settings.MaxAllowedPrivateCIDRs))
	})
}

func TestActionConfig_Validate_CIOutput(t *testing.T) {
	t.Parallel()

	for _, valid := range []string{"", "auto", "none", "github-actions", "AUTO"} {
		cfg := &ActionConfig{CIOutput: valid}
		assert.NoError(t, cfg.Validate(), "ciOutput %q should be valid", valid)
	}

	invalid := &ActionConfig{CIOutput: "circle-ci"}
	err := invalid.Validate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "ciOutput")
	assert.Contains(t, err.Error(), "valid: auto, none, github-actions")

	_, valErr := invalid.ToActionValues()
	require.Error(t, valErr)
}
