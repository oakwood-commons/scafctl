// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

// Package config provides application configuration management using Viper.
// It supports configuration files, environment variables, and CLI flag overrides.
package config

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/oakwood-commons/scafctl/pkg/gotmpl"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/spec"
)

// CurrentConfigVersion is the current config file version.
const CurrentConfigVersion = 1

// Config represents the application configuration.
type Config struct {
	Version    int                   `json:"version,omitempty" yaml:"version,omitempty" mapstructure:"version" doc:"Config file version" example:"1" maximum:"100"`
	Catalogs   []CatalogConfig       `json:"catalogs" yaml:"catalogs" mapstructure:"catalogs" doc:"Configured catalogs" maxItems:"50"`
	Settings   Settings              `json:"settings" yaml:"settings" mapstructure:"settings" doc:"Application settings"`
	Logging    LoggingConfig         `json:"logging,omitempty" yaml:"logging,omitempty" mapstructure:"logging" doc:"Logging configuration"`
	Telemetry  TelemetryConfig       `json:"telemetry,omitempty" yaml:"telemetry,omitempty" mapstructure:"telemetry" doc:"OpenTelemetry configuration"`
	HTTPClient HTTPClientConfig      `json:"httpClient,omitempty" yaml:"httpClient,omitempty" mapstructure:"httpClient" doc:"Global HTTP client configuration"`
	CEL        CELConfig             `json:"cel,omitempty" yaml:"cel,omitempty" mapstructure:"cel" doc:"CEL expression engine configuration"`
	GoTemplate GoTemplateConfig      `json:"goTemplate,omitempty" yaml:"goTemplate,omitempty" mapstructure:"goTemplate" doc:"Go template engine configuration"`
	Resolver   ResolverConfig        `json:"resolver,omitempty" yaml:"resolver,omitempty" mapstructure:"resolver" doc:"Resolver executor configuration"`
	Action     ActionConfig          `json:"action,omitempty" yaml:"action,omitempty" mapstructure:"action" doc:"Action executor configuration"`
	Auth       GlobalAuthConfig      `json:"auth,omitempty" yaml:"auth,omitempty" mapstructure:"auth" doc:"Authentication handler configuration"`
	Build      BuildConfig           `json:"build,omitempty" yaml:"build,omitempty" mapstructure:"build" doc:"Build command configuration"`
	APIServer  APIServerConfig       `json:"apiServer,omitempty" yaml:"apiServer,omitempty" mapstructure:"apiServer" doc:"REST API server configuration"`
	Discovery  DiscoveryConfig       `json:"discovery,omitempty" yaml:"discovery,omitempty" mapstructure:"discovery" doc:"Auto-discovery configuration"`
	Plugins    PluginsConfig         `json:"plugins,omitempty" yaml:"plugins,omitempty" mapstructure:"plugins" doc:"Plugin management configuration"`
	Providers  ProvidersPolicyConfig `json:"providers,omitempty" yaml:"providers,omitempty" mapstructure:"providers" doc:"Provider execution allowlist and denylist policy"`
	Kube       KubeConfig            `json:"kube,omitempty" yaml:"kube,omitempty" mapstructure:"kube" doc:"Kubernetes/OpenShift cluster resolution for kube login"`
}

// DiscoveryStrategy controls how a remote catalog discovers available artifacts.
type DiscoveryStrategy string

// Discovery strategy constants.
const (
	// DiscoveryStrategyAuto tries API enumeration first, falls back to the
	// catalog-index artifact on ErrEnumerationNotSupported. This is the default.
	DiscoveryStrategyAuto DiscoveryStrategy = "auto"

	// DiscoveryStrategyIndex skips API enumeration and fetches the catalog-index
	// artifact directly. Fastest path; works without authentication.
	DiscoveryStrategyIndex DiscoveryStrategy = "index"

	// DiscoveryStrategyAPI always uses API enumeration and never falls back to
	// the catalog-index artifact.
	DiscoveryStrategyAPI DiscoveryStrategy = "api"
)

// ValidDiscoveryStrategies returns the list of valid discovery strategies.
func ValidDiscoveryStrategies() []string {
	return []string{string(DiscoveryStrategyAuto), string(DiscoveryStrategyIndex), string(DiscoveryStrategyAPI)}
}

// IsValidDiscoveryStrategy returns true if the given strategy is valid.
func IsValidDiscoveryStrategy(s string) bool {
	for _, valid := range ValidDiscoveryStrategies() {
		if s == valid {
			return true
		}
	}
	return false
}

// CatalogConfig represents a single catalog configuration.
type CatalogConfig struct {
	Name              string            `json:"name" yaml:"name" mapstructure:"name" doc:"Catalog name" example:"internal" maxLength:"255"`
	Type              string            `json:"type" yaml:"type" mapstructure:"type" doc:"Catalog type" example:"filesystem" maxLength:"50"`
	Path              string            `json:"path,omitempty" yaml:"path,omitempty" mapstructure:"path" doc:"Path for filesystem catalogs" maxLength:"4096" example:"~/.config/scafctl/catalog"`
	URL               string            `json:"url,omitempty" yaml:"url,omitempty" mapstructure:"url" doc:"URL for remote catalogs" maxLength:"2048" example:"https://catalog.example.com"`
	Insecure          bool              `json:"insecure,omitempty" yaml:"insecure,omitempty" mapstructure:"insecure" doc:"Allow insecure TLS/HTTP for local development and test registries"`
	Auth              *AuthConfig       `json:"auth,omitempty" yaml:"auth,omitempty" mapstructure:"auth" doc:"Authentication configuration"`
	AuthProvider      string            `json:"authProvider,omitempty" yaml:"authProvider,omitempty" mapstructure:"authProvider" doc:"Auth handler name for automatic token injection (e.g. github, gcp, entra)" maxLength:"64" example:"github"`
	AuthScope         string            `json:"authScope,omitempty" yaml:"authScope,omitempty" mapstructure:"authScope" doc:"OAuth scope for auth provider token requests" maxLength:"1024" example:"https://management.azure.com/.default"`
	DiscoveryStrategy DiscoveryStrategy `json:"discoveryStrategy,omitempty" yaml:"discoveryStrategy,omitempty" mapstructure:"discoveryStrategy" doc:"How artifacts are discovered: auto (API then index fallback), index (index only), api (API only)" example:"auto" maxLength:"10"`
	ArtifactKinds     []string          `json:"artifactKinds,omitempty" yaml:"artifactKinds,omitempty" mapstructure:"artifactKinds" doc:"Artifact kinds served by this catalog (solution, provider, auth-handler); empty means all kinds" maxItems:"3"`
	Metadata          map[string]string `json:"metadata,omitempty" yaml:"metadata,omitempty" mapstructure:"metadata" doc:"Additional metadata"`
	HTTPClient        *HTTPClientConfig `json:"httpClient,omitempty" yaml:"httpClient,omitempty" mapstructure:"httpClient" doc:"Per-catalog HTTP client overrides (inherits from global)"`
}

// CatalogArtifactKind constants define the artifact kinds a catalog can serve.
// Kept in sync with catalog.ArtifactKind values without introducing an import cycle.
const (
	CatalogArtifactKindSolution    = "solution"
	CatalogArtifactKindProvider    = "provider"
	CatalogArtifactKindAuthHandler = "auth-handler"

	// MaxCatalogArtifactKinds is the maximum number of artifactKinds entries per catalog.
	MaxCatalogArtifactKinds = 3
)

// ValidCatalogArtifactKinds returns the list of valid catalog artifact kinds.
func ValidCatalogArtifactKinds() []string {
	return []string{
		CatalogArtifactKindSolution,
		CatalogArtifactKindProvider,
		CatalogArtifactKindAuthHandler,
	}
}

// IsValidCatalogArtifactKind returns true if the given artifact kind is valid.
func IsValidCatalogArtifactKind(k string) bool {
	for _, valid := range ValidCatalogArtifactKinds() {
		if k == valid {
			return true
		}
	}
	return false
}

// ServesArtifactKind reports whether the catalog serves the given artifact kind.
// An empty ArtifactKinds list means all kinds are served.
func (c CatalogConfig) ServesArtifactKind(kind string) bool {
	if len(c.ArtifactKinds) == 0 {
		return true
	}
	for _, k := range c.ArtifactKinds {
		if k == kind {
			return true
		}
	}
	return false
}

// ServesPluginKinds reports whether the catalog serves at least one plugin
// artifact kind (provider or auth-handler).
func (c CatalogConfig) ServesPluginKinds() bool {
	return c.ServesArtifactKind(CatalogArtifactKindProvider) ||
		c.ServesArtifactKind(CatalogArtifactKindAuthHandler)
}

// NormalizeCatalogArtifactKinds trims whitespace, validates each entry against
// ValidCatalogArtifactKinds, and deduplicates while preserving order. An empty
// input returns nil, nil (meaning all artifact kinds).
func NormalizeCatalogArtifactKinds(raw []string) ([]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	seen := make(map[string]bool, len(raw))
	out := make([]string, 0, len(raw))
	for _, entry := range raw {
		k := strings.TrimSpace(entry)
		if !IsValidCatalogArtifactKind(k) {
			return nil, fmt.Errorf("invalid artifact kind %q, must be one of: %s",
				k, strings.Join(ValidCatalogArtifactKinds(), ", "))
		}
		if !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	return out, nil
}

// AuthConfig holds authentication settings for a catalog.
type AuthConfig struct {
	Type        string `json:"type" yaml:"type" mapstructure:"type" doc:"Auth type" example:"token" maxLength:"50"`
	TokenEnvVar string `json:"tokenEnvVar,omitempty" yaml:"tokenEnvVar,omitempty" mapstructure:"tokenEnvVar" doc:"Environment variable containing token" maxLength:"255" example:"SCAFCTL_TOKEN"`
}

// Settings holds application-wide settings.
type Settings struct {
	DefaultCatalog string              `json:"defaultCatalog,omitempty" yaml:"defaultCatalog,omitempty" mapstructure:"defaultCatalog" doc:"Default catalog name" example:"default" maxLength:"255"`
	NoColor        bool                `json:"noColor,omitempty" yaml:"noColor,omitempty" mapstructure:"noColor" doc:"Disable colored output"`
	Quiet          bool                `json:"quiet,omitempty" yaml:"quiet,omitempty" mapstructure:"quiet" doc:"Suppress non-essential output"`
	VersionCheck   *VersionCheckConfig `json:"versionCheck,omitempty" yaml:"versionCheck,omitempty" mapstructure:"versionCheck" doc:"Version check configuration"`

	// RequireSecureKeyring when true causes scafctl to fail with an error if the
	// OS keyring is unavailable and the secret store would fall back to an insecure
	// file-based or environment-variable-based master key. Enable this in
	// production or shared environments to prevent silent degradation of secret
	// protection.
	RequireSecureKeyring bool `json:"requireSecureKeyring,omitempty" yaml:"requireSecureKeyring,omitempty" mapstructure:"requireSecureKeyring" doc:"Fail if OS keyring is unavailable instead of falling back to insecure storage"`

	// DisableOfficialCatalog prevents the built-in official catalog from being
	// added to the catalog chain. Embedders can set this when their CLI should
	// not fall back to the scafctl community catalog.
	DisableOfficialCatalog bool `json:"disableOfficialCatalog,omitempty" yaml:"disableOfficialCatalog,omitempty" mapstructure:"disableOfficialCatalog" doc:"Disable the built-in official catalog"`

	// DisableEmbeddedAuthDefaults prevents built-in OAuth client defaults
	// (auth.github and auth.entra from defaults.yaml) from being written to or
	// backfilled into on-disk configuration or used as runtime login scope
	// fallbacks. Embedders set this when shipping organization-specific OAuth
	// client registrations via ConfigDefaults.
	DisableEmbeddedAuthDefaults bool `json:"disableEmbeddedAuthDefaults,omitempty" yaml:"disableEmbeddedAuthDefaults,omitempty" mapstructure:"disableEmbeddedAuthDefaults" doc:"Disable built-in GitHub and Entra OAuth client defaults"`

	// DisableOfficialProviders prevents auto-resolution of official first-party
	// providers (published to ghcr.io/oakwood-commons).
	// When true, providers must be either built-in or explicitly declared in
	// bundle.plugins. Embedders can set this when their CLI should not
	// auto-fetch providers from the scafctl community catalog.
	DisableOfficialProviders bool `json:"disableOfficialProviders,omitempty" yaml:"disableOfficialProviders,omitempty" mapstructure:"disableOfficialProviders" doc:"Disable auto-resolution of official first-party providers"`

	// DisableOfficialAuthHandlers prevents auto-resolution of official first-party
	// auth handlers (entra, github, gcp) published to ghcr.io/oakwood-commons.
	// When true, auth handlers must be either built-in or explicitly declared in
	// bundle.plugins. Embedders can set this when their CLI should not
	// auto-fetch auth handler plugins from the scafctl community catalog.
	DisableOfficialAuthHandlers bool `json:"disableOfficialAuthHandlers,omitempty" yaml:"disableOfficialAuthHandlers,omitempty" mapstructure:"disableOfficialAuthHandlers" doc:"Disable auto-resolution of official first-party auth handlers"`

	// DisableThirdPartyAuthHandlers prevents catalog-by-name resolution of
	// non-official auth handlers. When true, only official handlers resolve;
	// every non-official name -- including config-pinned handlers
	// (auth.handlers.<name>.plugin) and bare catalog names -- is rejected even
	// if present in a configured catalog. Locked-down embedders can set this to
	// enforce an official-only auth handler policy.
	DisableThirdPartyAuthHandlers bool `json:"disableThirdPartyAuthHandlers,omitempty" yaml:"disableThirdPartyAuthHandlers,omitempty" mapstructure:"disableThirdPartyAuthHandlers" doc:"Disable catalog-by-name resolution of non-official auth handlers"`
}

// VersionCheckConfig holds version check configuration.
type VersionCheckConfig struct {
	// Timeout overrides the version check HTTP timeout (default: 5s).
	Timeout string `json:"timeout,omitempty" yaml:"timeout,omitempty" mapstructure:"timeout" doc:"Version check timeout" example:"5s" maxLength:"20"`
	// Enabled can disable the automatic version check.
	Enabled *bool `json:"enabled,omitempty" yaml:"enabled,omitempty" mapstructure:"enabled" doc:"Enable version check"`
}

// TelemetryConfig holds OpenTelemetry configuration.
type TelemetryConfig struct {
	// Enabled explicitly enables or disables OpenTelemetry export. When nil,
	// telemetry is active whenever Endpoint (or OTEL_EXPORTER_OTLP_ENDPOINT) is
	// non-empty and no opt-out environment variable is set. Setting Enabled to
	// false disables even an embedder-configured default endpoint.
	Enabled *bool `json:"enabled,omitempty" yaml:"enabled,omitempty" mapstructure:"enabled" doc:"Enable or disable OpenTelemetry export (nil defaults to enabled when an endpoint is configured)"`

	// Endpoint is the OTLP collector endpoint (e.g. localhost:4317 or
	// https://otel.example.com). Equivalent to OTEL_EXPORTER_OTLP_ENDPOINT.
	// When empty, tracing, metrics, and OTel log export use noop providers.
	Endpoint string `json:"endpoint,omitempty" yaml:"endpoint,omitempty" mapstructure:"endpoint" doc:"OTLP collector endpoint (host:port or http(s):// URL)" example:"https://otel.example.com" maxLength:"2048"`

	// Protocol selects the OTLP transport protocol: "grpc" (default) or "http/protobuf".
	// Equivalent to OTEL_EXPORTER_OTLP_PROTOCOL.
	Protocol string `json:"protocol,omitempty" yaml:"protocol,omitempty" mapstructure:"protocol" doc:"OTLP transport protocol (grpc or http/protobuf)" enum:"grpc,http/protobuf" example:"http/protobuf" maxLength:"32"`

	// Insecure disables TLS for the OTLP connection. Useful for local
	// development setups where the collector has no TLS configured.
	Insecure bool `json:"insecure,omitempty" yaml:"insecure,omitempty" mapstructure:"insecure" doc:"Disable TLS for OTLP connection (development only)"`

	// ServiceName overrides the OTel resource service.name attribute.
	// Defaults to the binary name (scafctl).
	ServiceName string `json:"serviceName,omitempty" yaml:"serviceName,omitempty" mapstructure:"serviceName" doc:"OTel resource service.name override" example:"scafctl-ci" maxLength:"255"`

	// SamplerType controls the trace sampler. Supported values: always_on, always_off, traceidratio.
	// Defaults to always_on.
	SamplerType string `json:"samplerType,omitempty" yaml:"samplerType,omitempty" mapstructure:"samplerType" doc:"Trace sampler type (always_on, always_off, traceidratio)" example:"always_on" maxLength:"50"`

	// SamplerArg is the argument passed to the sampler (e.g. ratio for traceidratio).
	SamplerArg float64 `json:"samplerArg,omitempty" yaml:"samplerArg,omitempty" mapstructure:"samplerArg" doc:"Sampler argument (e.g. 0.1 for 10% sampling ratio)" example:"1.0"`

	// Headers holds static request headers sent with OTLP exports. Header values
	// are redacted in sanitized config views. Equivalent to OTEL_EXPORTER_OTLP_HEADERS.
	Headers map[string]string `json:"headers,omitempty" yaml:"headers,omitempty" mapstructure:"headers" doc:"Static request headers sent with OTLP exports (values redacted in config show)"`

	// CAFile is a filesystem path to a PEM-encoded CA certificate bundle appended
	// to the system root pool when verifying the OTLP collector's TLS certificate.
	// Equivalent to OTEL_EXPORTER_OTLP_CERTIFICATE.
	CAFile string `json:"caFile,omitempty" yaml:"caFile,omitempty" mapstructure:"caFile" doc:"Path to PEM-encoded CA certificate bundle for OTLP TLS verification" maxLength:"4096" example:"/etc/ssl/certs/internal-ca.pem"`

	// CACert is an inline PEM-encoded CA certificate bundle appended to the
	// system root pool when verifying the OTLP collector's TLS certificate,
	// allowing embedders to ship an internal root CA inside ConfigDefaults.
	CACert string `json:"caCert,omitempty" yaml:"caCert,omitempty" mapstructure:"caCert" doc:"Inline PEM-encoded CA certificate bundle for OTLP TLS verification" maxLength:"65536" example:"-----BEGIN CERTIFICATE-----\n..."`

	// AuthProvider names a registered auth handler (e.g. entra, entra@work, github,
	// or a customOAuth2 handler) used to inject a non-interactive Authorization
	// Bearer token on OTLP exports when credentials are already cached.
	AuthProvider string `json:"authProvider,omitempty" yaml:"authProvider,omitempty" mapstructure:"authProvider" doc:"Registered auth handler selector (handler or handler@profile) for non-interactive OTLP bearer token injection" maxLength:"129" example:"entra"`

	// AuthScope specifies the OAuth scope requested from AuthProvider for OTLP export.
	AuthScope string `json:"authScope,omitempty" yaml:"authScope,omitempty" mapstructure:"authScope" doc:"OAuth scope requested from authProvider for OTLP export" maxLength:"1024" example:"api://otel-collector/.default"`

	// ShutdownTimeout bounds how long CLI exit waits to flush pending telemetry
	// batches to the collector before giving up silently (default: 1500ms).
	ShutdownTimeout string `json:"shutdownTimeout,omitempty" yaml:"shutdownTimeout,omitempty" mapstructure:"shutdownTimeout" doc:"Maximum duration to wait when flushing telemetry at process exit" maxLength:"20" example:"1500ms"`
}

// IsEnabled reports whether telemetry is enabled in configuration. A nil Enabled
// pointer defaults to true (meaning telemetry activates when an endpoint is set).
func (t *TelemetryConfig) IsEnabled() bool {
	return t == nil || t.Enabled == nil || *t.Enabled
}

// ValidTelemetryProtocols returns the supported OTLP transport protocols.
func ValidTelemetryProtocols() []string {
	return []string{settings.OTelProtocolGRPC, settings.OTelProtocolHTTPProtobuf}
}

// ValidTelemetrySamplerTypes returns the supported OTel trace sampler types.
func ValidTelemetrySamplerTypes() []string {
	return []string{"always_on", "always_off", "traceidratio"}
}

// LoggingConfig holds logging configuration.
type LoggingConfig struct {
	Level           string `json:"level,omitempty" yaml:"level,omitempty" mapstructure:"level" doc:"Log level (none, error, warn, info, debug, trace, or a numeric V-level)" example:"none" maxLength:"10"`
	Format          string `json:"format,omitempty" yaml:"format,omitempty" mapstructure:"format" doc:"Output format (console, json, text)" example:"console" maxLength:"10"`
	Timestamps      bool   `json:"timestamps,omitempty" yaml:"timestamps,omitempty" mapstructure:"timestamps" doc:"Include timestamps in logs"`
	EnableProfiling bool   `json:"enableProfiling,omitempty" yaml:"enableProfiling,omitempty" mapstructure:"enableProfiling" doc:"Enable profiling (unhides --pprof flag)"`
}

// LoggingFormatJSON is the JSON log format.
const LoggingFormatJSON = "json"

// LoggingFormatText is the text log format (alias for console).
const LoggingFormatText = "text"

// LoggingFormatConsole is the human-readable console log format.
const LoggingFormatConsole = "console"

// CatalogType constants define the supported catalog types.
const (
	CatalogTypeFilesystem = "filesystem"
	CatalogTypeOCI        = "oci"
	CatalogTypeHTTP       = "http"
)

// Reserved catalog names. These names are owned by the embedded defaults and
// their configuration values are always enforced at load time. Users cannot
// override fields on reserved catalogs -- if they need custom settings they
// must use a different name.
const (
	// CatalogNameLocal is the local filesystem catalog, always first in the chain.
	CatalogNameLocal = "local"

	// CatalogNameOfficial is the official OCI catalog, always last in the chain.
	CatalogNameOfficial = "official"

	// DefaultOfficialCatalogURL is the OCI URL of the embedded official catalog.
	// It must be kept in sync with the embedded defaults.yaml, which hardcodes
	// the same URL and is the effective runtime source for the official catalog
	// entry. This constant is used only as a fallback when the embedded defaults
	// are unavailable, and to recognize a default catalog that points at the
	// official registry under an alias name.
	DefaultOfficialCatalogURL = "oci://ghcr.io/oakwood-commons"
)

// IsReservedCatalogName reports whether name is a reserved catalog name whose
// configuration is enforced by the embedded defaults.
func IsReservedCatalogName(name string) bool {
	return name == CatalogNameLocal || name == CatalogNameOfficial
}

// GetCatalog returns a catalog configuration by name.
func (c *Config) GetCatalog(name string) (*CatalogConfig, bool) {
	for i := range c.Catalogs {
		if c.Catalogs[i].Name == name {
			return &c.Catalogs[i], true
		}
	}
	return nil, false
}

// GetDefaultCatalog returns the default catalog configuration.
func (c *Config) GetDefaultCatalog() (*CatalogConfig, bool) {
	if c.Settings.DefaultCatalog == "" {
		return nil, false
	}
	return c.GetCatalog(c.Settings.DefaultCatalog)
}

// AddCatalog adds a new catalog configuration.
func (c *Config) AddCatalog(catalog CatalogConfig) error {
	if _, exists := c.GetCatalog(catalog.Name); exists {
		return fmt.Errorf("catalog %q already exists", catalog.Name)
	}
	c.Catalogs = append(c.Catalogs, catalog)
	return nil
}

// RemoveCatalog removes a catalog by name.
func (c *Config) RemoveCatalog(name string) error {
	for i, cat := range c.Catalogs {
		if cat.Name == name {
			c.Catalogs = append(c.Catalogs[:i], c.Catalogs[i+1:]...)
			return nil
		}
	}
	return fmt.Errorf("catalog %q not found", name)
}

// SetDefaultCatalog sets the default catalog by name.
// Returns an error if the catalog doesn't exist.
func (c *Config) SetDefaultCatalog(name string) error {
	if name == "" {
		c.Settings.DefaultCatalog = ""
		return nil
	}
	if _, exists := c.GetCatalog(name); !exists {
		return fmt.Errorf("catalog %q not found", name)
	}
	c.Settings.DefaultCatalog = name
	return nil
}

// ValidCatalogTypes returns the list of valid catalog types.
func ValidCatalogTypes() []string {
	return []string{CatalogTypeFilesystem, CatalogTypeOCI, CatalogTypeHTTP}
}

// IsValidCatalogType returns true if the given type is valid.
func IsValidCatalogType(t string) bool {
	for _, valid := range ValidCatalogTypes() {
		if t == valid {
			return true
		}
	}
	return false
}

// HTTPClientConfig holds HTTP client configuration settings.
// All duration fields use string format (e.g., "30s", "5m", "1h").
type HTTPClientConfig struct {
	// Timeout is the maximum time to wait for a request to complete
	Timeout string `json:"timeout,omitempty" yaml:"timeout,omitempty" mapstructure:"timeout" doc:"HTTP request timeout" example:"30s" maxLength:"20"`

	// Retry settings
	RetryMax     int    `json:"retryMax,omitempty" yaml:"retryMax,omitempty" mapstructure:"retryMax" doc:"Maximum number of retries" example:"3" maximum:"10"`
	RetryWaitMin string `json:"retryWaitMin,omitempty" yaml:"retryWaitMin,omitempty" mapstructure:"retryWaitMin" doc:"Minimum wait time between retries" example:"1s" maxLength:"20"`
	RetryWaitMax string `json:"retryWaitMax,omitempty" yaml:"retryWaitMax,omitempty" mapstructure:"retryWaitMax" doc:"Maximum wait time between retries" example:"30s" maxLength:"20"`

	// Cache settings
	EnableCache      *bool  `json:"enableCache,omitempty" yaml:"enableCache,omitempty" mapstructure:"enableCache" doc:"Enable HTTP response caching"`
	CacheType        string `json:"cacheType,omitempty" yaml:"cacheType,omitempty" mapstructure:"cacheType" doc:"Cache type: memory or filesystem" example:"filesystem" maxLength:"20"`
	CacheDir         string `json:"cacheDir,omitempty" yaml:"cacheDir,omitempty" mapstructure:"cacheDir" doc:"Directory for filesystem cache" example:"~/.scafctl/http-cache" maxLength:"4096"`
	CacheTTL         string `json:"cacheTTL,omitempty" yaml:"cacheTTL,omitempty" mapstructure:"cacheTTL" doc:"Time-to-live for cached responses" example:"10m" maxLength:"20"`
	CacheKeyPrefix   string `json:"cacheKeyPrefix,omitempty" yaml:"cacheKeyPrefix,omitempty" mapstructure:"cacheKeyPrefix" doc:"Prefix for cache keys" example:"scafctl:" maxLength:"50"`
	MaxCacheFileSize int64  `json:"maxCacheFileSize,omitempty" yaml:"maxCacheFileSize,omitempty" mapstructure:"maxCacheFileSize" doc:"Maximum size for a single cached file in bytes" maximum:"1073741824" example:"10485760"`
	MemoryCacheSize  int    `json:"memoryCacheSize,omitempty" yaml:"memoryCacheSize,omitempty" mapstructure:"memoryCacheSize" doc:"Maximum number of entries in memory cache" example:"1000" maximum:"100000"`

	// Circuit breaker settings
	EnableCircuitBreaker              *bool  `json:"enableCircuitBreaker,omitempty" yaml:"enableCircuitBreaker,omitempty" mapstructure:"enableCircuitBreaker" doc:"Enable circuit breaker pattern"`
	CircuitBreakerMaxFailures         int    `json:"circuitBreakerMaxFailures,omitempty" yaml:"circuitBreakerMaxFailures,omitempty" mapstructure:"circuitBreakerMaxFailures" doc:"Failures before opening circuit" example:"5" maximum:"100"`
	CircuitBreakerOpenTimeout         string `json:"circuitBreakerOpenTimeout,omitempty" yaml:"circuitBreakerOpenTimeout,omitempty" mapstructure:"circuitBreakerOpenTimeout" doc:"Wait time before half-open state" example:"30s" maxLength:"20"`
	CircuitBreakerHalfOpenMaxRequests int    `json:"circuitBreakerHalfOpenMaxRequests,omitempty" yaml:"circuitBreakerHalfOpenMaxRequests,omitempty" mapstructure:"circuitBreakerHalfOpenMaxRequests" doc:"Successful requests in half-open before closing" example:"1" maximum:"10"`

	// Compression
	EnableCompression *bool `json:"enableCompression,omitempty" yaml:"enableCompression,omitempty" mapstructure:"enableCompression" doc:"Enable automatic gzip compression"`

	// AllowPrivateIPs controls whether HTTP requests to private, loopback, and
	// link-local addresses are permitted. When false (default), requests to
	// RFC 1918 ranges (10.x, 172.16.x, 192.168.x), loopback (127.x, ::1),
	// link-local (169.254.x), and CGNAT (100.64.x) are blocked.
	//
	// The check runs when the connection is opened, against the address the
	// request actually resolves to, so a hostname pointing into private space
	// is blocked as well.
	//
	// This opens every private range at once. Prefer AllowedPrivateCIDRs, which
	// grants only the ranges you name.
	AllowPrivateIPs *bool `json:"allowPrivateIPs,omitempty" yaml:"allowPrivateIPs,omitempty" mapstructure:"allowPrivateIPs" doc:"Allow HTTP requests to every private/loopback/link-local range at once (default: false). Prefer allowedPrivateCIDRs." example:"false"`

	// AllowedPrivateCIDRs carves specific address ranges out of the private-address
	// blocklist, so an internal endpoint can be reached without opening the whole
	// private network the way AllowPrivateIPs does. Prefer it over AllowPrivateIPs.
	//
	// Entries are CIDR blocks ("10.42.7.0/24") or bare addresses ("10.42.7.9",
	// treated as a single-address range). Both IPv4 and IPv6 are accepted. Every
	// entry must parse, or startup fails -- a silently-dropped entry would appear
	// to grant access it does not.
	//
	// When set, this WINS over AllowPrivateIPs and narrows the client to just
	// these ranges, so adding an allowlist to a legacy AllowPrivateIPs: true
	// configuration tightens it rather than doing nothing. A present but empty
	// list means "no exceptions" and also overrides AllowPrivateIPs; omit the
	// field entirely to leave AllowPrivateIPs in force.
	//
	// It is a POINTER so that "absent" and "present but empty" survive a config
	// round-trip. As a plain slice, omitempty drops an empty list on Save, and
	// the next load reads it as absent -- silently restoring a blanket
	// AllowPrivateIPs: true that the empty list was overriding. A nil pointer is
	// still omitted; a pointer to an empty slice marshals as "[]".
	//
	// Cloud metadata addresses (169.254.169.254 and the provider-specific
	// equivalents) can NOT be re-enabled by this field or by AllowPrivateIPs.
	AllowedPrivateCIDRs *[]string `json:"allowedPrivateCIDRs,omitempty" yaml:"allowedPrivateCIDRs,omitempty" mapstructure:"allowedPrivateCIDRs" doc:"Address ranges exempted from private-IP blocking, as CIDR blocks or bare IPs (e.g. 10.42.7.0/24). Overrides allowPrivateIPs. Cloud metadata addresses can never be exempted." maxItems:"100"`

	// TrustProxyResolution allows a proxied request whose target hostname cannot
	// be resolved locally to proceed, leaving egress policy to the proxy.
	//
	// When a proxy is in use the destination address is not dialed directly, so
	// the target is checked by resolving it here instead. In CLI mode (including
	// local stdio MCP), an unset (nil) value defaults to true so proxy-only
	// environments without direct DNS work out of the box. In server mode
	// (serve, HTTP/SSE MCP) and direct library usage, an unset value defaults to
	// false (fail closed). Setting true or false explicitly overrides either
	// default.
	//
	// This setting can weaken the otherwise unconditional metadata and
	// private-address blocks when a proxy is active, because it hands the
	// address decision to the proxy: a proxy willing to resolve a hostname to a
	// metadata or private address will reach it.
	TrustProxyResolution *bool `json:"trustProxyResolution,omitempty" yaml:"trustProxyResolution,omitempty" mapstructure:"trustProxyResolution" doc:"Allow a proxied request whose target does not resolve locally to proceed, leaving egress policy to the proxy (when unset: true in CLI/stdio MCP mode, false in API/HTTP-SSE MCP server and library modes)." example:"false"`

	// TrustedProxy marks a configured HTTP/HTTPS proxy (HTTP_PROXY, HTTPS_PROXY,
	// or a caller-supplied Transport) as trusted to enforce its own
	// destination-address egress policy.
	//
	// Independent of TrustProxyResolution above: that field only relaxes what
	// happens when a proxied hostname fails to resolve locally. This field
	// addresses a different, always-present gap -- when a request goes
	// through a proxy, the upstream transport dials the PROXY, not the
	// target, so the dial-time IP check never runs for that hop; the target
	// is instead checked once against a LOCAL DNS answer before handing the
	// request to the proxy. If the proxy's own resolution differs (split-
	// horizon DNS, a rebind between check and connect), the proxy can still
	// connect somewhere the local check never saw, even with
	// TrustProxyResolution set to false.
	//
	// When unset (nil), CLI commands (including local stdio MCP) default to true
	// so ambient HTTP_PROXY/HTTPS_PROXY settings work out of the box, while
	// network servers (serve, HTTP/SSE MCP) and direct library usage default to
	// false (fail closed, disabling proxy routing for policy-protected clients).
	// Setting true or false explicitly always overrides the mode default.
	TrustedProxy *bool `json:"trustedProxy,omitempty" yaml:"trustedProxy,omitempty" mapstructure:"trustedProxy" doc:"Trust a configured HTTP/HTTPS proxy to enforce its own egress policy (when unset: true in CLI/stdio MCP mode, false in API/HTTP-SSE MCP server and library modes)." example:"false"`

	// MaxResponseBodySize is the maximum number of bytes the HTTP provider will
	// read from a single response body. Prevents denial-of-service via unbounded
	// responses from malicious or misconfigured servers. Defaults to 100 MB.
	MaxResponseBodySize int64 `json:"maxResponseBodySize,omitempty" yaml:"maxResponseBodySize,omitempty" mapstructure:"maxResponseBodySize" doc:"Maximum HTTP response body size in bytes (default: 104857600)" maximum:"1073741824" example:"104857600"`
}

// PrivateCIDRList builds a value for HTTPClientConfig.AllowedPrivateCIDRs.
//
// The field is a pointer so that an absent list stays distinguishable from a
// deliberately empty one, which makes a struct literal awkward to write. Called
// with no arguments it yields a present-but-empty list, meaning "no exceptions"
// -- to leave the field absent, do not set it at all.
func PrivateCIDRList(entries ...string) *[]string {
	if entries == nil {
		entries = []string{}
	}
	return &entries
}

// PrivateCIDRs reports the configured address allowlist and whether the field
// was set at all.
//
// The second return is the part that matters: an absent list (set == false)
// leaves AllowPrivateIPs in force, while a present but empty one (set == true,
// len(entries) == 0) is a deliberate "no exceptions" that overrides it. Callers
// that collapse the two -- by testing len() alone -- silently widen an empty
// allowlist back to every private range.
//
// When set is true the returned slice is never nil, so a caller can encode it
// without reintroducing the null-versus-[] ambiguity. Every dereference of the
// underlying pointer goes through here rather than being repeated at each call
// site.
func (h *HTTPClientConfig) PrivateCIDRs() (entries []string, set bool) {
	if h == nil || h.AllowedPrivateCIDRs == nil {
		return nil, false
	}
	if *h.AllowedPrivateCIDRs == nil {
		return []string{}, true
	}
	return *h.AllowedPrivateCIDRs, true
}

// HTTPClientCacheType constants define the supported HTTP cache types.
const (
	HTTPClientCacheTypeMemory     = "memory"
	HTTPClientCacheTypeFilesystem = "filesystem"
)

// ValidHTTPClientCacheTypes returns the list of valid HTTP cache types.
func ValidHTTPClientCacheTypes() []string {
	return []string{HTTPClientCacheTypeMemory, HTTPClientCacheTypeFilesystem}
}

// IsValidHTTPClientCacheType returns true if the given cache type is valid.
func IsValidHTTPClientCacheType(t string) bool {
	for _, valid := range ValidHTTPClientCacheTypes() {
		if t == valid {
			return true
		}
	}
	return false
}

// CELConfig holds CEL expression engine configuration.
type CELConfig struct {
	// CacheSize is the maximum number of compiled programs to cache
	CacheSize int `json:"cacheSize,omitempty" yaml:"cacheSize,omitempty" mapstructure:"cacheSize" doc:"CEL program cache size" example:"10000" maximum:"1000000"`

	// CostLimit is the cost limit for expression evaluation (0 = disabled)
	// Prevents runaway expressions from consuming resources
	CostLimit int64 `json:"costLimit,omitempty" yaml:"costLimit,omitempty" mapstructure:"costLimit" doc:"CEL cost limit (0=disabled)" maximum:"100000000" example:"1000000"`

	// UseASTBasedCaching enables AST-based cache key generation for better hit rates
	// Expressions with same structure share cache entries
	UseASTBasedCaching bool `json:"useASTBasedCaching,omitempty" yaml:"useASTBasedCaching,omitempty" mapstructure:"useASTBasedCaching" doc:"Enable AST-based cache keys"`

	// EnableMetrics enables expression metrics collection
	EnableMetrics *bool `json:"enableMetrics,omitempty" yaml:"enableMetrics,omitempty" mapstructure:"enableMetrics" doc:"Enable expression metrics"`
}

// GoTemplateConfig holds Go template engine configuration.
type GoTemplateConfig struct {
	// CacheSize is the maximum number of compiled templates to cache
	CacheSize int `json:"cacheSize,omitempty" yaml:"cacheSize,omitempty" mapstructure:"cacheSize" doc:"Go template cache size" example:"10000" maximum:"1000000"`

	// EnableMetrics enables template metrics collection
	EnableMetrics *bool `json:"enableMetrics,omitempty" yaml:"enableMetrics,omitempty" mapstructure:"enableMetrics" doc:"Enable template metrics"`

	// AllowEnvFunctions enables the sprig 'env' and 'expandenv' template functions.
	// When false (the default), these functions are removed from the template
	// function map to prevent solution files from exfiltrating process secrets
	// (e.g. GITHUB_TOKEN, AWS_SECRET_ACCESS_KEY) via {{ env "SECRET" }}.
	// Set to true only if your solutions explicitly require reading env vars.
	AllowEnvFunctions bool `json:"allowEnvFunctions,omitempty" yaml:"allowEnvFunctions,omitempty" mapstructure:"allowEnvFunctions" doc:"Allow sprig env/expandenv functions in Go templates (default: false). Enable only if solutions require reading env vars."`
}

// ResolverConfig holds resolver executor configuration.
type ResolverConfig struct {
	// Timeout is the default timeout per resolver execution
	Timeout string `json:"timeout,omitempty" yaml:"timeout,omitempty" mapstructure:"timeout" doc:"Default resolver timeout" example:"30s" maxLength:"20"`

	// PhaseTimeout is the maximum time for each resolution phase
	PhaseTimeout string `json:"phaseTimeout,omitempty" yaml:"phaseTimeout,omitempty" mapstructure:"phaseTimeout" doc:"Maximum phase duration" example:"5m" maxLength:"20"`

	// MaxConcurrency is the maximum concurrent resolvers per phase (0 = unlimited)
	MaxConcurrency int `json:"maxConcurrency,omitempty" yaml:"maxConcurrency,omitempty" mapstructure:"maxConcurrency" doc:"Max concurrent resolvers (0=unlimited)" example:"10" maximum:"1000"`

	// WarnValueSize is the warn threshold in bytes (0 = disabled)
	WarnValueSize int64 `json:"warnValueSize,omitempty" yaml:"warnValueSize,omitempty" mapstructure:"warnValueSize" doc:"Warn threshold in bytes" maximum:"1073741824" example:"1048576"`

	// MaxValueSize is the max value size in bytes (0 = disabled)
	MaxValueSize int64 `json:"maxValueSize,omitempty" yaml:"maxValueSize,omitempty" mapstructure:"maxValueSize" doc:"Max value size in bytes" maximum:"1073741824" example:"10485760"`

	// ValidateAll enables collecting all errors instead of stopping at first
	ValidateAll bool `json:"validateAll,omitempty" yaml:"validateAll,omitempty" mapstructure:"validateAll" doc:"Collect all errors vs stop at first"`

	// OnUnknownResolver sets the default policy for -r/--resolver parameters
	// whose key is not consumed by any declared parameter resolver: "error"
	// (default) rejects them, "warn" proceeds with a warning, "ignore" accepts
	// them silently. Overridden by the --on-unknown-resolver CLI flag.
	OnUnknownResolver string `json:"onUnknownResolver,omitempty" yaml:"onUnknownResolver,omitempty" mapstructure:"onUnknownResolver" doc:"Default policy for unknown -r keys (error|warn|ignore)" enum:"error,warn,ignore" example:"error"`

	// OnValidationError sets the default policy for resolver validation
	// failures: "error" aborts the run and exits non-zero (the safe default for
	// execution commands), "warn" reports failures as non-fatal diagnostics and
	// continues (resolved values are preserved), "ignore" skips validation
	// entirely. Overridden by the --on-validation-error CLI flag. Note that
	// run resolver defaults to "warn" regardless of this setting when unset.
	OnValidationError string `json:"onValidationError,omitempty" yaml:"onValidationError,omitempty" mapstructure:"onValidationError" doc:"Default policy for resolver validation failures (error|warn|ignore)" enum:"error,warn,ignore" example:"error"`
}

// ActionConfig holds action executor configuration.
type ActionConfig struct {
	// DefaultTimeout is the default timeout per action execution
	DefaultTimeout string `json:"defaultTimeout,omitempty" yaml:"defaultTimeout,omitempty" mapstructure:"defaultTimeout" doc:"Default action timeout" example:"5m" maxLength:"20"`

	// GracePeriod is the cancellation grace period
	GracePeriod string `json:"gracePeriod,omitempty" yaml:"gracePeriod,omitempty" mapstructure:"gracePeriod" doc:"Cancellation grace period" example:"30s" maxLength:"20"`

	// MaxConcurrency is the max concurrent actions (0 = unlimited)
	MaxConcurrency int `json:"maxConcurrency,omitempty" yaml:"maxConcurrency,omitempty" mapstructure:"maxConcurrency" doc:"Max concurrent actions (0=unlimited)" example:"5" maximum:"100"`

	// OutputDir is the default target directory for action file operations.
	// When set, actions resolve relative paths against this directory instead of CWD.
	// Can be overridden by the --output-dir CLI flag.
	OutputDir string `json:"outputDir,omitempty" yaml:"outputDir,omitempty" mapstructure:"outputDir" doc:"Default target directory for action file operations" maxLength:"4096" example:"/tmp/output"`

	// CIOutput controls CI workflow annotations and log grouping during action execution.
	// Supported values: "auto" (detect GITHUB_ACTIONS=true), "none", "github-actions".
	// Can be overridden by the --ci-output CLI flag or <PREFIX>_ACTION_CIOUTPUT.
	CIOutput string `json:"ciOutput,omitempty" yaml:"ciOutput,omitempty" mapstructure:"ciOutput" doc:"CI output format for action execution (auto|none|github-actions)" enum:"auto,none,github-actions" example:"auto" maxLength:"32"`
}

// MaxAuthBrowserLength is the maximum length in bytes allowed for auth.browser
// and the --browser CLI flag.
const MaxAuthBrowserLength = 256

// GlobalAuthConfig holds authentication handler configuration.
type GlobalAuthConfig struct {
	// Browser sets the preferred web browser for interactive authentication flows
	// (e.g., "msedge", "chrome", "firefox", "safari", "default", or an executable name/path).
	// Overridden by the --browser CLI flag; falls back to $BROWSER and the OS default browser when unset.
	Browser string `json:"browser,omitempty" yaml:"browser,omitempty" mapstructure:"browser" doc:"Preferred browser for interactive authentication flows (e.g., msedge, chrome, firefox, safari, default, or an executable path)" example:"msedge" maxLength:"256"`

	// HTTPClient optionally overrides the global HTTP client settings for all auth handlers.
	// Individual handler configs (Entra, GitHub, GCP) can further override these.
	HTTPClient *HTTPClientConfig `json:"httpClient,omitempty" yaml:"httpClient,omitempty" mapstructure:"httpClient" doc:"HTTP client overrides for auth handlers"`

	// Entra contains Microsoft Entra ID configuration.
	Entra *EntraAuthConfig `json:"entra,omitempty" yaml:"entra,omitempty" mapstructure:"entra" doc:"Microsoft Entra ID configuration"`

	// GitHub contains GitHub authentication configuration.
	GitHub *GitHubAuthConfig `json:"github,omitempty" yaml:"github,omitempty" mapstructure:"github" doc:"GitHub authentication configuration"`

	// GCP contains Google Cloud Platform authentication configuration.
	GCP *GCPAuthConfig `json:"gcp,omitempty" yaml:"gcp,omitempty" mapstructure:"gcp" doc:"Google Cloud Platform authentication configuration"`

	// CustomOAuth2 contains user-defined OAuth2 auth handlers.
	CustomOAuth2 []CustomOAuth2Config `json:"customOAuth2,omitempty" yaml:"customOAuth2,omitempty" mapstructure:"customOAuth2" doc:"User-defined OAuth2 auth handlers for any OAuth2 service" maxItems:"20"`

	// Git contains Git HTTPS credential helper routing configuration.
	Git *GitAuthConfig `json:"git,omitempty" yaml:"git,omitempty" mapstructure:"git" doc:"Git HTTPS credential helper configuration"`

	// Handlers holds per-handler configuration namespaces keyed by handler name
	// (e.g. "openshift"). The host consumes the reserved "hostname" block for
	// alias/endpoint resolution; every other key is delivered opaquely to the
	// handler plugin via its provider Settings. scafctl core is shape-blind to
	// these passthrough settings.
	Handlers map[string]HandlerConfig `json:"handlers,omitempty" yaml:"handlers,omitempty" mapstructure:"handlers" doc:"Per-handler configuration namespaces keyed by handler name; the reserved 'hostname' block is host-consumed, all other keys are forwarded opaquely to the handler plugin"`

	// TrustedVerificationDomains are additional domains trusted for device code
	// verification URIs across all auth handlers. These supplement the hardcoded
	// per-handler domains from the official auth handler registry. Use this for
	// org-specific identity providers (e.g., custom GHES hostnames, corporate IDPs).
	TrustedVerificationDomains []string `json:"trustedVerificationDomains,omitempty" yaml:"trustedVerificationDomains,omitempty" mapstructure:"trustedVerificationDomains" doc:"Additional trusted domains for device code verification URIs" maxItems:"50"`
}

// HandlerConfig is the per-handler configuration namespace under
// auth.handlers.<name>. scafctl core is shape-blind to handler settings: the
// host consumes the reserved Hostname block for alias/endpoint resolution and
// forwards every other key opaquely to the handler plugin via its provider
// Settings.
type HandlerConfig struct {
	// Hostname configures host-side hostname alias and endpoint resolution for
	// this handler. It is consumed by the host and is NOT forwarded to the
	// plugin.
	Hostname *HostnameConfig `json:"hostname,omitempty" yaml:"hostname,omitempty" mapstructure:"hostname" doc:"Host-side hostname alias/endpoint resolution"`

	// Plugin optionally pins the catalog artifact for a third-party auth
	// handler. When set, catalog resolution uses this ref/version instead of
	// resolving the bare handler name. It is host-consumed and NOT forwarded to
	// the plugin.
	Plugin *HandlerPluginConfig `json:"plugin,omitempty" yaml:"plugin,omitempty" mapstructure:"plugin" doc:"Catalog pin for a third-party auth handler plugin"`

	// TrustedVerificationDomains are per-handler trusted device-code
	// verification domains. For non-official handlers this is the primary trust
	// source, since third-party handlers do not inherit the hardcoded official
	// domains. It is host-consumed and NOT forwarded to the plugin.
	TrustedVerificationDomains []string `json:"trustedVerificationDomains,omitempty" yaml:"trustedVerificationDomains,omitempty" mapstructure:"trustedVerificationDomains" doc:"Per-handler trusted device-code verification domains" maxItems:"50"`

	// ActiveProfile is the default profile for this handler.
	// When set, this profile's credentials and settings are used unless overridden.
	ActiveProfile string `json:"activeProfile,omitempty" yaml:"activeProfile,omitempty" mapstructure:"activeProfile" doc:"Default auth profile" maxLength:"64" example:"work" pattern:"^[a-zA-Z0-9][a-zA-Z0-9_-]*$" patternDescription:"ASCII alphanumeric characters, hyphens, or underscores, starting with an alphanumeric character"`

	// Profiles maps profile names to per-profile opaque setting overrides.
	// Profile settings inherit from top-level handler Settings and override matching keys.
	Profiles map[string]map[string]any `json:"-" yaml:"profiles,omitempty" mapstructure:"profiles" doc:"Named auth profiles with per-profile setting overrides"`

	// Settings captures every handler-specific key other than the host-consumed
	// fields ("hostname", "plugin", "trustedVerificationDomains", "activeProfile", "profiles")
	// and is forwarded opaquely to the handler plugin. The host does not interpret it.
	// Note: viper lowercases all keys, so plugins receive lowercased setting
	// names. The yaml `,inline` tag ensures passthrough keys survive a
	// config save round-trip (e.g. when 'auth alias' rewrites the file).
	Settings map[string]any `json:"-" yaml:",inline" mapstructure:",remain"`
}

// IsEmpty reports whether every field on HandlerConfig is unset.
func (h HandlerConfig) IsEmpty() bool {
	return h.Hostname == nil &&
		h.Plugin == nil &&
		len(h.TrustedVerificationDomains) == 0 &&
		h.ActiveProfile == "" &&
		len(h.Profiles) == 0 &&
		len(h.Settings) == 0
}

// HandlerPluginConfig pins the catalog artifact backing a third-party auth
// handler under auth.handlers.<name>.plugin.
type HandlerPluginConfig struct {
	// Ref is the catalog artifact name. Defaults to the handler name when empty.
	Ref string `json:"ref,omitempty" yaml:"ref,omitempty" mapstructure:"ref" doc:"Catalog artifact name (defaults to the handler name)" maxLength:"100"`

	// Version is a semver constraint or "latest". Defaults to "latest" when empty.
	Version string `json:"version,omitempty" yaml:"version,omitempty" mapstructure:"version" doc:"Version constraint or 'latest' (defaults to 'latest')" maxLength:"50"`
}

// HostnameConfig configures host-side resolution of a user-supplied hostname
// selector into a concrete endpoint for an auth handler. Static Aliases take
// precedence over the dynamic Resolver.
type HostnameConfig struct {
	// Aliases maps a short hostname selector (e.g. "cluster-01") to a concrete
	// endpoint URL. Static aliases win over the dynamic resolver.
	Aliases map[string]string `json:"aliases,omitempty" yaml:"aliases,omitempty" mapstructure:"aliases" doc:"Static map of hostname selector to concrete endpoint URL"`

	// Resolver dynamically fetches and normalizes an endpoint inventory at login
	// time. It is overlaid by Aliases (static wins).
	Resolver *HostnameResolverConfig `json:"resolver,omitempty" yaml:"resolver,omitempty" mapstructure:"resolver" doc:"Dynamic hostname inventory resolver"`
}

// HostnameResolverConfig declares where to fetch a hostname inventory and how
// to normalize it into a list of {name, url} entries. The host runs this
// in-process at login time and caches the result for TTL.
type HostnameResolverConfig struct {
	// Source declares where to fetch the inventory.
	Source HostnameResolverSource `json:"source,omitempty" yaml:"source,omitempty" mapstructure:"source" doc:"Where to fetch the hostname inventory"`

	// Transform is a CEL expression that normalizes the fetched body into a list
	// of {name, url} entries. Entries may also carry optional per-cluster OIDC
	// fields (audience, authType, caData, consoleUrl, insecureSkipTls). The
	// fetched JSON is available as `_`.
	Transform string `json:"transform,omitempty" yaml:"transform,omitempty" mapstructure:"transform" doc:"CEL expression normalizing the inventory into a list of {name,url} entries" maxLength:"8192"`

	// TTL caches the resolved inventory for this duration (e.g. "1h"). Empty or
	// "0" disables caching (re-fetch every login).
	TTL string `json:"ttl,omitempty" yaml:"ttl,omitempty" mapstructure:"ttl" doc:"Cache duration for the resolved inventory (e.g. 1h); 0 disables caching" maxLength:"32"`
}

// HostnameResolverSource declares an HTTP endpoint to fetch a hostname
// inventory from, with optional bearer-token injection via an auth handler.
type HostnameResolverSource struct {
	// URL is the inventory endpoint (HTTPS GET returning JSON).
	URL string `json:"url,omitempty" yaml:"url,omitempty" mapstructure:"url" doc:"Inventory endpoint URL (HTTPS GET returning JSON)" maxLength:"2048" example:"https://clusters.example.com"`

	// AuthProvider is the auth handler used to inject a bearer token (e.g.
	// entra, gcp). Empty means the endpoint is unauthenticated.
	AuthProvider string `json:"authProvider,omitempty" yaml:"authProvider,omitempty" mapstructure:"authProvider" doc:"Auth handler name for bearer token injection; empty for unauthenticated endpoints" maxLength:"64" example:"entra"`

	// AuthScope is the OAuth scope requested when AuthProvider is set.
	AuthScope string `json:"authScope,omitempty" yaml:"authScope,omitempty" mapstructure:"authScope" doc:"OAuth scope for the auth provider token request" maxLength:"1024" example:"api://fleet/.default"`

	// Headers are additional static request headers.
	Headers map[string]string `json:"headers,omitempty" yaml:"headers,omitempty" mapstructure:"headers" doc:"Additional static request headers"`
}

// KubeConfig configures Kubernetes / OpenShift cluster resolution for the
// `kube login` command so a cluster can be resolved by name in the stock
// binary (no embedder-provided resolver required).
type KubeConfig struct {
	// Clusters resolves a cluster selector into connection details (server,
	// default handler, auth type, audience) via static aliases and/or a
	// dynamic inventory resolver.
	Clusters ClusterResolutionConfig `json:"clusters,omitempty" yaml:"clusters,omitempty" mapstructure:"clusters" doc:"Cluster name resolution (static aliases and dynamic inventory)"`
}

// ClusterResolutionConfig declares how `kube login <cluster>` resolves a
// cluster selector into connection details. Resolution precedence is: explicit
// --server/--handler flags, then a concrete URL argument, then a static alias,
// then the dynamic inventory resolver. Static aliases win over inventory
// entries of the same name.
type ClusterResolutionConfig struct {
	// Aliases maps a short cluster selector (e.g. "lab") to concrete connection
	// details for one-off clusters that are not part of any inventory. Static
	// aliases win over the dynamic resolver.
	Aliases map[string]ClusterAlias `json:"aliases,omitempty" yaml:"aliases,omitempty" mapstructure:"aliases" doc:"Static map of cluster selector to connection details"`

	// Resolver dynamically fetches and normalizes a cluster inventory at login
	// time. It reuses the hostname inventory contract (source + CEL transform +
	// ttl); the transform yields entries with name, url, and optional
	// defaultHandler/authType/audience/caData fields.
	Resolver *HostnameResolverConfig `json:"resolver,omitempty" yaml:"resolver,omitempty" mapstructure:"resolver" doc:"Dynamic cluster inventory resolver (reuses the hostname inventory contract)"`
}

// ClusterAlias is a static per-cluster entry for kube login. Only Server is
// required; the remaining fields populate the corresponding ClusterInfo so a
// user can run `kube login <alias>` without --server or --handler.
type ClusterAlias struct {
	// Server is the cluster API server URL (https://...).
	Server string `json:"server" yaml:"server" mapstructure:"server" doc:"Cluster API server URL" maxLength:"2048" example:"https://api.lab.example.com:6443"`

	// DefaultHandler is the auth handler used when no explicit --handler is
	// passed.
	DefaultHandler string `json:"defaultHandler,omitempty" yaml:"defaultHandler,omitempty" mapstructure:"defaultHandler" doc:"Auth handler used when no explicit --handler is supplied" maxLength:"253" example:"openshift"`

	// AuthType selects the authentication method: "" (auto), "oauth", or "oidc".
	AuthType string `json:"authType,omitempty" yaml:"authType,omitempty" mapstructure:"authType" doc:"Authentication method: empty (auto), oauth, or oidc" maxLength:"16" example:"oauth"`

	// OIDCAudience is the client ID / audience the minted token must target for
	// OIDC clusters.
	OIDCAudience string `json:"oidcAudience,omitempty" yaml:"oidcAudience,omitempty" mapstructure:"oidcAudience" doc:"Client ID/audience for OIDC clusters" maxLength:"512"`

	// CAData is a PEM-encoded CA bundle for the API server (preferred over
	// InsecureSkipTLS).
	CAData string `json:"caData,omitempty" yaml:"caData,omitempty" mapstructure:"caData" doc:"PEM-encoded cluster CA bundle; preferred over insecureSkipTls" maxLength:"1048576"`

	// ConsoleURL is an optional web console URL (informational).
	ConsoleURL string `json:"consoleUrl,omitempty" yaml:"consoleUrl,omitempty" mapstructure:"consoleUrl" doc:"Optional web console URL (informational)" maxLength:"2048"`

	// InsecureSkipTLS disables API server TLS verification (development only).
	InsecureSkipTLS bool `json:"insecureSkipTls,omitempty" yaml:"insecureSkipTls,omitempty" mapstructure:"insecureSkipTls" doc:"Disable API server TLS verification (development only)"`
}

// EntraAuthConfig contains Entra-specific configuration.
type EntraAuthConfig struct {
	// HTTPClient optionally overrides HTTP settings for Entra auth requests.
	HTTPClient *HTTPClientConfig `json:"httpClient,omitempty" yaml:"httpClient,omitempty" mapstructure:"httpClient" doc:"HTTP client overrides for Entra"`

	// ClientID overrides the default application ID.
	// If not set, uses the default scafctl public client ID.
	ClientID string `json:"clientId,omitempty" yaml:"clientId,omitempty" mapstructure:"clientId" doc:"Azure application ID" maxLength:"36" example:"00000000-0000-0000-0000-000000000000"`

	// TenantID sets the default tenant for authentication.
	// Use "common" for multi-tenant, "organizations" for work/school only,
	// or a specific tenant GUID.
	TenantID string `json:"tenantId,omitempty" yaml:"tenantId,omitempty" mapstructure:"tenantId" doc:"Default Azure tenant ID" example:"common" maxLength:"36"`

	// Authority is the Azure AD authority URL.
	// Defaults to https://login.microsoftonline.com
	Authority string `json:"authority,omitempty" yaml:"authority,omitempty" mapstructure:"authority" doc:"Azure AD authority URL" maxLength:"256" example:"https://login.microsoftonline.com"`

	// DefaultScopes are requested during login if not specified on command line.
	DefaultScopes []string `json:"defaultScopes,omitempty" yaml:"defaultScopes,omitempty" mapstructure:"defaultScopes" doc:"Default OAuth scopes" maxItems:"20"`

	// DefaultFlow is the authentication flow used when no explicit flow is
	// requested and no environment credentials (service principal, workload
	// identity) are detected. Defaults to "interactive"; set "device_code" for
	// headless environments. Valid values: "interactive", "device_code".
	// Embedders can override this via WithBaseConfig to change the default
	// for their CLI.
	DefaultFlow string `json:"defaultFlow,omitempty" yaml:"defaultFlow,omitempty" mapstructure:"defaultFlow" doc:"Default interactive auth flow. Defaults to interactive; set device_code for headless environments." enum:"interactive,device_code" maxLength:"32" example:"interactive"`

	// FederatedTokenFile is the path to the projected service account token file
	// for workload identity federation. Provides a config-based alternative to
	// the AZURE_FEDERATED_TOKEN_FILE environment variable.
	FederatedTokenFile string `json:"federatedTokenFile,omitempty" yaml:"federatedTokenFile,omitempty" mapstructure:"federatedTokenFile" doc:"Path to workload identity federation token file" maxLength:"1024"` //nolint:gosec // G101: config field, not a credential

	// FederatedToken is a raw federated token for workload identity federation.
	// Primarily for testing. Provides a config-based alternative to the
	// AZURE_FEDERATED_TOKEN environment variable.
	FederatedToken string `json:"federatedToken,omitempty" yaml:"federatedToken,omitempty" mapstructure:"federatedToken" doc:"Raw federated token for workload identity (testing)" maxLength:"8192"` //nolint:gosec // G101: config field, not a credential

	// ClientSecret is the client secret for service principal authentication.
	// Provides a config-based alternative to the AZURE_CLIENT_SECRET environment variable.
	ClientSecret string `json:"clientSecret,omitempty" yaml:"clientSecret,omitempty" mapstructure:"clientSecret" doc:"Client secret for service principal auth" maxLength:"128"` //nolint:gosec // G101: config field, not a credential

	// ActiveProfile is the default profile for this handler.
	// When set, this profile's credentials are used unless overridden.
	ActiveProfile string `json:"activeProfile,omitempty" yaml:"activeProfile,omitempty" mapstructure:"activeProfile" doc:"Default auth profile" maxLength:"64"`

	// Profiles maps profile names to per-profile config overrides.
	// Profile configs inherit from the top-level handler config and override specific fields.
	Profiles map[string]*EntraProfileConfig `json:"profiles,omitempty" yaml:"profiles,omitempty" mapstructure:"profiles" doc:"Named auth profiles"`
}

// EntraProfileConfig is a non-recursive profile entry for Entra auth.
// It contains the same fields as EntraAuthConfig minus ActiveProfile and Profiles.
type EntraProfileConfig struct {
	HTTPClient    *HTTPClientConfig `json:"httpClient,omitempty" yaml:"httpClient,omitempty" mapstructure:"httpClient" doc:"HTTP client overrides for Entra"`
	ClientID      string            `json:"clientId,omitempty" yaml:"clientId,omitempty" mapstructure:"clientId" doc:"Azure application ID" maxLength:"36"`
	TenantID      string            `json:"tenantId,omitempty" yaml:"tenantId,omitempty" mapstructure:"tenantId" doc:"Default Azure tenant ID" maxLength:"36"`
	Authority     string            `json:"authority,omitempty" yaml:"authority,omitempty" mapstructure:"authority" doc:"Azure AD authority URL" maxLength:"256"`
	DefaultScopes []string          `json:"defaultScopes,omitempty" yaml:"defaultScopes,omitempty" mapstructure:"defaultScopes" doc:"Default OAuth scopes" maxItems:"20"`
	DefaultFlow   string            `json:"defaultFlow,omitempty" yaml:"defaultFlow,omitempty" mapstructure:"defaultFlow" doc:"Default interactive auth flow. Defaults to interactive; set device_code for headless environments." enum:"interactive,device_code" maxLength:"32" example:"interactive"`

	// FederatedTokenFile is the path to the projected service account token file
	// for workload identity federation. When set in a profile, overrides the
	// AZURE_FEDERATED_TOKEN_FILE environment variable.
	FederatedTokenFile string `json:"federatedTokenFile,omitempty" yaml:"federatedTokenFile,omitempty" mapstructure:"federatedTokenFile" doc:"Path to workload identity federation token file" maxLength:"1024"` //nolint:gosec // G101: config field, not a credential

	// FederatedToken is a raw federated token for workload identity federation.
	// Primarily for testing. When set in a profile, overrides the AZURE_FEDERATED_TOKEN
	// environment variable.
	FederatedToken string `json:"federatedToken,omitempty" yaml:"federatedToken,omitempty" mapstructure:"federatedToken" doc:"Raw federated token for workload identity (testing)" maxLength:"8192"` //nolint:gosec // G101: config field, not a credential

	// ClientSecret is the client secret for service principal authentication.
	// When set in a profile, overrides the AZURE_CLIENT_SECRET environment variable.
	ClientSecret string `json:"clientSecret,omitempty" yaml:"clientSecret,omitempty" mapstructure:"clientSecret" doc:"Client secret for service principal auth" maxLength:"128"` //nolint:gosec // G101: config field, not a credential
}

// GitHubAuthConfig contains GitHub-specific configuration.
type GitHubAuthConfig struct {
	// HTTPClient optionally overrides HTTP settings for GitHub auth requests.
	HTTPClient *HTTPClientConfig `json:"httpClient,omitempty" yaml:"httpClient,omitempty" mapstructure:"httpClient" doc:"HTTP client overrides for GitHub"`

	// ClientID overrides the default GitHub OAuth App client ID.
	// If not set, uses the default scafctl OAuth App client ID.
	ClientID string `json:"clientId,omitempty" yaml:"clientId,omitempty" mapstructure:"clientId" doc:"GitHub OAuth App client ID" maxLength:"40" example:"Iv1.abc123def456"`

	// ClientSecret is the GitHub OAuth App client secret.
	// Required for the interactive (browser authorization code + PKCE) flow.
	// When not set, the interactive flow automatically uses device code with
	// browser auto-open — the same behaviour as 'gh auth login'.
	ClientSecret string `json:"clientSecret,omitempty" yaml:"clientSecret,omitempty" mapstructure:"clientSecret" doc:"GitHub OAuth App client secret (required for browser auth code flow)" maxLength:"64"` //nolint:gosec // G117: config field, not a hardcoded credential

	// Hostname sets the GitHub hostname for enterprise server (GHES).
	// Defaults to "github.com".
	Hostname string `json:"hostname,omitempty" yaml:"hostname,omitempty" mapstructure:"hostname" doc:"GitHub hostname" example:"github.com" maxLength:"253"`

	// DefaultScopes are requested during login if not specified on command line.
	DefaultScopes []string `json:"defaultScopes,omitempty" yaml:"defaultScopes,omitempty" mapstructure:"defaultScopes" doc:"Default OAuth scopes" maxItems:"20"`

	// AppID is the GitHub App ID for the installation token flow.
	AppID int64 `json:"appId,omitempty" yaml:"appId,omitempty" mapstructure:"appId" doc:"GitHub App ID for installation token flow" maximum:"1000000000" example:"123456"`

	// InstallationID is the GitHub App installation ID.
	InstallationID int64 `json:"installationId,omitempty" yaml:"installationId,omitempty" mapstructure:"installationId" doc:"GitHub App installation ID" maximum:"1000000000" example:"78901234"`

	// PrivateKeyPath is the file path to the PEM-encoded private key for the GitHub App.
	PrivateKeyPath string `json:"privateKeyPath,omitempty" yaml:"privateKeyPath,omitempty" mapstructure:"privateKeyPath" doc:"File path to PEM-encoded private key for the GitHub App" example:"/path/to/private-key.pem" maxLength:"1024"`

	// PrivateKey is the inline PEM-encoded private key for the GitHub App.
	PrivateKey string `json:"privateKey,omitempty" yaml:"privateKey,omitempty" mapstructure:"privateKey" doc:"Inline PEM-encoded private key for the GitHub App" maxLength:"8192"` //nolint:gosec // Field name, not a credential

	// PrivateKeySecretName is the name of the secret store entry containing the private key.
	PrivateKeySecretName string `json:"privateKeySecretName,omitempty" yaml:"privateKeySecretName,omitempty" mapstructure:"privateKeySecretName" doc:"Secret store key for the GitHub App private key" maxLength:"255" example:"github-app-key"`

	// ActiveProfile is the default profile for this handler.
	// When set, this profile's credentials are used unless overridden.
	ActiveProfile string `json:"activeProfile,omitempty" yaml:"activeProfile,omitempty" mapstructure:"activeProfile" doc:"Default auth profile" maxLength:"64"`

	// Profiles maps profile names to per-profile config overrides.
	// Profile configs inherit from the top-level handler config and override specific fields.
	Profiles map[string]*GitHubProfileConfig `json:"profiles,omitempty" yaml:"profiles,omitempty" mapstructure:"profiles" doc:"Named auth profiles"`
}

// GitHubProfileConfig is a non-recursive profile entry for GitHub auth.
type GitHubProfileConfig struct {
	HTTPClient           *HTTPClientConfig `json:"httpClient,omitempty" yaml:"httpClient,omitempty" mapstructure:"httpClient" doc:"HTTP client overrides for GitHub"`
	ClientID             string            `json:"clientId,omitempty" yaml:"clientId,omitempty" mapstructure:"clientId" doc:"GitHub OAuth App client ID" maxLength:"40"`
	ClientSecret         string            `json:"clientSecret,omitempty" yaml:"clientSecret,omitempty" mapstructure:"clientSecret" doc:"GitHub OAuth App client secret" maxLength:"64"` //nolint:gosec
	Hostname             string            `json:"hostname,omitempty" yaml:"hostname,omitempty" mapstructure:"hostname" doc:"GitHub hostname" maxLength:"253"`
	DefaultScopes        []string          `json:"defaultScopes,omitempty" yaml:"defaultScopes,omitempty" mapstructure:"defaultScopes" doc:"Default OAuth scopes" maxItems:"20"`
	AppID                int64             `json:"appId,omitempty" yaml:"appId,omitempty" mapstructure:"appId" doc:"GitHub App ID"`
	InstallationID       int64             `json:"installationId,omitempty" yaml:"installationId,omitempty" mapstructure:"installationId" doc:"GitHub App installation ID"`
	PrivateKeyPath       string            `json:"privateKeyPath,omitempty" yaml:"privateKeyPath,omitempty" mapstructure:"privateKeyPath" doc:"File path to PEM-encoded private key" maxLength:"1024"`
	PrivateKey           string            `json:"privateKey,omitempty" yaml:"privateKey,omitempty" mapstructure:"privateKey" doc:"Inline PEM-encoded private key" maxLength:"8192"` //nolint:gosec
	PrivateKeySecretName string            `json:"privateKeySecretName,omitempty" yaml:"privateKeySecretName,omitempty" mapstructure:"privateKeySecretName" doc:"Secret store key for the GitHub App private key" maxLength:"255"`
}

// GCPAuthConfig contains GCP-specific configuration.
type GCPAuthConfig struct {
	// HTTPClient optionally overrides HTTP settings for GCP auth requests.
	HTTPClient *HTTPClientConfig `json:"httpClient,omitempty" yaml:"httpClient,omitempty" mapstructure:"httpClient" doc:"HTTP client overrides for GCP"`

	// ClientID overrides the default OAuth 2.0 client ID.
	ClientID string `json:"clientId,omitempty" yaml:"clientId,omitempty" mapstructure:"clientId" doc:"OAuth 2.0 client ID for interactive authentication" maxLength:"255" example:"123456789.apps.googleusercontent.com"`

	// ClientSecret overrides the default OAuth 2.0 client secret.
	ClientSecret string `json:"clientSecret,omitempty" yaml:"clientSecret,omitempty" mapstructure:"clientSecret" doc:"OAuth 2.0 client secret (not confidential for desktop apps)" maxLength:"255"` //nolint:gosec // G117: not a hardcoded credential, it's a config field

	// DefaultScopes are requested during login if not specified on command line.
	DefaultScopes []string `json:"defaultScopes,omitempty" yaml:"defaultScopes,omitempty" mapstructure:"defaultScopes" doc:"Default OAuth scopes for GCP authentication" maxItems:"20"`

	// ImpersonateServiceAccount is the service account email to impersonate.
	ImpersonateServiceAccount string `json:"impersonateServiceAccount,omitempty" yaml:"impersonateServiceAccount,omitempty" mapstructure:"impersonateServiceAccount" doc:"Service account email to impersonate" example:"deploy@my-project.iam.gserviceaccount.com" maxLength:"255"`

	// Project is the default GCP project ID.
	Project string `json:"project,omitempty" yaml:"project,omitempty" mapstructure:"project" doc:"Default GCP project ID" example:"my-project-123" maxLength:"64"`

	// ServiceAccountKeyFile is the path to a GCP service account key JSON file.
	// Provides a config-based alternative to the GOOGLE_APPLICATION_CREDENTIALS
	// environment variable.
	ServiceAccountKeyFile string `json:"serviceAccountKeyFile,omitempty" yaml:"serviceAccountKeyFile,omitempty" mapstructure:"serviceAccountKeyFile" doc:"Path to GCP service account key JSON file" maxLength:"1024"`

	// ExternalAccountFile is the path to a workload identity federation config file.
	// Provides a config-based alternative to the GOOGLE_EXTERNAL_ACCOUNT
	// environment variable.
	ExternalAccountFile string `json:"externalAccountFile,omitempty" yaml:"externalAccountFile,omitempty" mapstructure:"externalAccountFile" doc:"Path to GCP workload identity federation config file" maxLength:"1024"`

	// ActiveProfile is the default profile for this handler.
	// When set, this profile's credentials are used unless overridden.
	ActiveProfile string `json:"activeProfile,omitempty" yaml:"activeProfile,omitempty" mapstructure:"activeProfile" doc:"Default auth profile" maxLength:"64"`

	// Profiles maps profile names to per-profile config overrides.
	// Profile configs inherit from the top-level handler config and override specific fields.
	Profiles map[string]*GCPProfileConfig `json:"profiles,omitempty" yaml:"profiles,omitempty" mapstructure:"profiles" doc:"Named auth profiles"`
}

// GCPProfileConfig is a non-recursive profile entry for GCP auth.
type GCPProfileConfig struct {
	HTTPClient                *HTTPClientConfig `json:"httpClient,omitempty" yaml:"httpClient,omitempty" mapstructure:"httpClient" doc:"HTTP client overrides for GCP"`
	ClientID                  string            `json:"clientId,omitempty" yaml:"clientId,omitempty" mapstructure:"clientId" doc:"OAuth 2.0 client ID" maxLength:"255"`
	ClientSecret              string            `json:"clientSecret,omitempty" yaml:"clientSecret,omitempty" mapstructure:"clientSecret" doc:"OAuth 2.0 client secret" maxLength:"255"` //nolint:gosec
	DefaultScopes             []string          `json:"defaultScopes,omitempty" yaml:"defaultScopes,omitempty" mapstructure:"defaultScopes" doc:"Default OAuth scopes" maxItems:"20"`
	ImpersonateServiceAccount string            `json:"impersonateServiceAccount,omitempty" yaml:"impersonateServiceAccount,omitempty" mapstructure:"impersonateServiceAccount" doc:"Service account email to impersonate" maxLength:"255"`
	Project                   string            `json:"project,omitempty" yaml:"project,omitempty" mapstructure:"project" doc:"Default GCP project ID" maxLength:"64"`

	// ServiceAccountKeyFile is the path to a GCP service account key JSON file.
	// When set in a profile, overrides the GOOGLE_APPLICATION_CREDENTIALS environment variable.
	ServiceAccountKeyFile string `json:"serviceAccountKeyFile,omitempty" yaml:"serviceAccountKeyFile,omitempty" mapstructure:"serviceAccountKeyFile" doc:"Path to GCP service account key JSON file" maxLength:"1024"`

	// ExternalAccountFile is the path to a workload identity federation config file.
	// When set in a profile, overrides the GOOGLE_EXTERNAL_ACCOUNT environment variable.
	ExternalAccountFile string `json:"externalAccountFile,omitempty" yaml:"externalAccountFile,omitempty" mapstructure:"externalAccountFile" doc:"Path to GCP workload identity federation config file" maxLength:"1024"`
}

// BuildConfig holds build command configuration.
type BuildConfig struct {
	// EnableCache enables build-level caching to skip redundant builds.
	EnableCache *bool `json:"enableCache,omitempty" yaml:"enableCache,omitempty" mapstructure:"enableCache" doc:"Enable build-level caching"`

	// CacheDir is the directory for storing build cache entries.
	CacheDir string `json:"cacheDir,omitempty" yaml:"cacheDir,omitempty" mapstructure:"cacheDir" doc:"Build cache directory" maxLength:"4096" example:"~/.cache/scafctl/build-cache"`

	// AutoCacheRemoteArtifacts automatically caches remote catalog fetches into the local catalog.
	AutoCacheRemoteArtifacts *bool `json:"autoCacheRemoteArtifacts,omitempty" yaml:"autoCacheRemoteArtifacts,omitempty" mapstructure:"autoCacheRemoteArtifacts" doc:"Auto-cache remote catalog fetches locally"`

	// PluginCacheDir is the directory for cached plugin binaries.
	PluginCacheDir string `json:"pluginCacheDir,omitempty" yaml:"pluginCacheDir,omitempty" mapstructure:"pluginCacheDir" doc:"Plugin binary cache directory" maxLength:"4096" example:"~/.cache/scafctl/plugins"`
}

// IsCacheEnabled returns whether build caching is enabled (defaults to true).
func (b *BuildConfig) IsCacheEnabled() bool {
	if b.EnableCache == nil {
		return true
	}
	return *b.EnableCache
}

// IsAutoCacheRemoteArtifacts returns whether remote artifacts are auto-cached (defaults to true).
func (b *BuildConfig) IsAutoCacheRemoteArtifacts() bool {
	if b.AutoCacheRemoteArtifacts == nil {
		return true
	}
	return *b.AutoCacheRemoteArtifacts
}

// PluginsConfig holds plugin management configuration.
type PluginsConfig struct {
	// Signatures controls Sigstore/cosign signature verification for plugin
	// artifacts (providers and auth handlers). When mode is "off" (default),
	// only digest verification is performed.
	Signatures PluginSignaturesConfig `json:"signatures,omitempty" yaml:"signatures,omitempty" mapstructure:"signatures" doc:"Plugin signature verification configuration"`

	// FetchCooldown is the duration to suppress retry attempts after a plugin
	// auto-fetch failure. Prevents repeated timeout penalties during network
	// outages. Use Go duration syntax (e.g., "5m", "30s"). Default: 5m.
	FetchCooldown string `json:"fetchCooldown,omitempty" yaml:"fetchCooldown,omitempty" mapstructure:"fetchCooldown" doc:"Cooldown between failed auto-fetch retries" maxLength:"20" example:"5m"`

	// GRPCMaxMessageSize is the maximum gRPC message size in bytes for plugin
	// communication. Applies to both send and receive directions. Default: 64MB.
	// Increase this if plugin providers handle very large inputs or outputs.
	GRPCMaxMessageSize int `json:"grpcMaxMessageSize,omitempty" yaml:"grpcMaxMessageSize,omitempty" mapstructure:"grpcMaxMessageSize" doc:"Maximum gRPC message size in bytes for plugin communication" minimum:"1048576" example:"67108864"`

	// FetchTimeout bounds a single plugin artifact download from a catalog.
	// Use Go duration syntax (e.g., "2m", "90s"). Empty uses the default (2m).
	FetchTimeout string `json:"fetchTimeout,omitempty" yaml:"fetchTimeout,omitempty" mapstructure:"fetchTimeout" doc:"Timeout for a single plugin artifact download" maxLength:"20" example:"2m"`

	// ResolveTimeout bounds a single plugin version/digest resolution against
	// a catalog. Use Go duration syntax (e.g., "30s"). Empty uses the default (30s).
	ResolveTimeout string `json:"resolveTimeout,omitempty" yaml:"resolveTimeout,omitempty" mapstructure:"resolveTimeout" doc:"Timeout for a single plugin version resolution" maxLength:"20" example:"30s"`

	// FetchConcurrency is the maximum number of plugin artifacts downloaded
	// in parallel. Zero uses the default (4).
	FetchConcurrency int `json:"fetchConcurrency,omitempty" yaml:"fetchConcurrency,omitempty" mapstructure:"fetchConcurrency" doc:"Maximum number of plugin downloads run in parallel (0 uses the default)" minimum:"0" maximum:"64" example:"4"`

	// ResolveConcurrency is the maximum number of plugin version resolutions
	// run in parallel. Zero uses the default (8).
	ResolveConcurrency int `json:"resolveConcurrency,omitempty" yaml:"resolveConcurrency,omitempty" mapstructure:"resolveConcurrency" doc:"Maximum number of plugin version resolutions run in parallel (0 uses the default)" minimum:"0" maximum:"64" example:"8"`
}

// Provider execution policy configuration limits matching struct validation tags.
const (
	// MaxProviderPolicyEntries is the maximum number of entries in providers.allowed or providers.denied.
	MaxProviderPolicyEntries = 200

	// MaxProviderAllowedCatalogs is the maximum number of entries in providers.allowedCatalogs.
	MaxProviderAllowedCatalogs = 50
)

// ProvidersPolicySources tracks the human-readable configuration origin of each
// active provider policy field for actionable error messages and diagnostics.
type ProvidersPolicySources struct {
	Allowed         string
	Denied          string
	AllowedCatalogs string
	AllowExternal   string
}

// ProvidersPolicyConfig holds runtime provider allowlist and denylist policy
// enforced across CLI commands, nested solution provider calls, and MCP tools.
type ProvidersPolicyConfig struct {
	// Allowed is an explicit allowlist of built-in or plugin provider names
	// ("http", "file", "exec") or catalog-qualified entries ("official/exec",
	// "official/*", "internal/my-provider"). Empty (default) permits all
	// providers that are not in Denied.
	Allowed []string `json:"allowed,omitempty" yaml:"allowed,omitempty" mapstructure:"allowed" doc:"Explicit provider allowlist supporting bare names and catalog/name or catalog/* patterns (empty = allow all unless denied)" maxItems:"200"`

	// Denied is an explicit denylist of built-in or plugin provider names
	// ("exec") or catalog-qualified entries ("official/exec", "official/*").
	// Denied entries always take precedence over Allowed.
	Denied []string `json:"denied,omitempty" yaml:"denied,omitempty" mapstructure:"denied" doc:"Explicit provider denylist supporting bare names and catalog/name or catalog/* patterns (always takes precedence over allowed)" maxItems:"200"`

	// AllowedCatalogs restricts which configured catalogs provider plugins may
	// be fetched from. Empty (default) permits all configured catalogs.
	AllowedCatalogs []string `json:"allowedCatalogs,omitempty" yaml:"allowedCatalogs,omitempty" mapstructure:"allowedCatalogs" doc:"Optional catalog name allowlist for provider plugin auto-fetch (empty = allow all configured catalogs)" maxItems:"50"`

	// AllowExternal controls whether non-official external bundle provider
	// plugins may be loaded. Nil or true (default on CLI and MCP) permits
	// external provider plugins; false blocks unconfigured third-party bundle
	// provider plugins.
	AllowExternal *bool `json:"allowExternal,omitempty" yaml:"allowExternal,omitempty" mapstructure:"allowExternal" doc:"Allow loading non-official external bundle provider plugins (default: true; set false to block)"`

	// PolicySources records where each field's effective value originated
	// (config file path, environment variable, CLI flag, or embedder defaults).
	PolicySources ProvidersPolicySources `json:"-" yaml:"-" mapstructure:"-"`
}

// IsZero implements yaml.IsZeroer so empty ProvidersPolicyConfig sections are
// omitted when marshaling unconfigured Config structs.
func (p ProvidersPolicyConfig) IsZero() bool {
	return p.Allowed == nil &&
		p.Denied == nil &&
		p.AllowedCatalogs == nil &&
		p.AllowExternal == nil
}

// IsAllowExternal reports whether external (non-official) bundle provider
// plugins are permitted. Defaults to true when AllowExternal is nil.
func (p ProvidersPolicyConfig) IsAllowExternal() bool {
	return p.AllowExternal == nil || *p.AllowExternal
}

// HasRestrictions reports whether any provider restriction is active.
func (p ProvidersPolicyConfig) HasRestrictions() bool {
	return len(p.Allowed) > 0 ||
		len(p.Denied) > 0 ||
		len(p.AllowedCatalogs) > 0 ||
		!p.IsAllowExternal()
}

// EffectiveAllowedSource returns the human-readable source for providers.allowed.
func (p ProvidersPolicyConfig) EffectiveAllowedSource() string {
	if p.PolicySources.Allowed != "" {
		return p.PolicySources.Allowed
	}
	return "providers.allowed"
}

// EffectiveDeniedSource returns the human-readable source for providers.denied.
func (p ProvidersPolicyConfig) EffectiveDeniedSource() string {
	if p.PolicySources.Denied != "" {
		return p.PolicySources.Denied
	}
	return "providers.denied"
}

// EffectiveAllowedCatalogsSource returns the human-readable source for providers.allowedCatalogs.
func (p ProvidersPolicyConfig) EffectiveAllowedCatalogsSource() string {
	if p.PolicySources.AllowedCatalogs != "" {
		return p.PolicySources.AllowedCatalogs
	}
	return "providers.allowedCatalogs"
}

// EffectiveAllowExternalSource returns the human-readable source for providers.allowExternal.
func (p ProvidersPolicyConfig) EffectiveAllowExternalSource() string {
	if p.PolicySources.AllowExternal != "" {
		return p.PolicySources.AllowExternal
	}
	return "providers.allowExternal"
}

// EffectiveProvidersView represents the resolved provider execution policy
// surfaced by 'config get providers'.
type EffectiveProvidersView struct {
	Allowed         []string `json:"allowed" yaml:"allowed" doc:"Allowed providers (empty = allow all unless denied)" maxItems:"200"`
	Denied          []string `json:"denied" yaml:"denied" doc:"Denied providers (always takes precedence over allowed)" maxItems:"200"`
	AllowedCatalogs []string `json:"allowedCatalogs" yaml:"allowedCatalogs" doc:"Allowed catalogs for provider plugin auto-fetch (empty = all configured catalogs)" maxItems:"50"`
	AllowExternal   bool     `json:"allowExternal" yaml:"allowExternal" doc:"Whether non-official external bundle provider plugins are permitted"`
}

// EffectiveView returns a normalized view of the active provider policy with
// non-nil slices and explicit boolean defaults.
func (p ProvidersPolicyConfig) EffectiveView() EffectiveProvidersView {
	allowed := []string{}
	if len(p.Allowed) > 0 {
		allowed = append(allowed, p.Allowed...)
	}
	denied := []string{}
	if len(p.Denied) > 0 {
		denied = append(denied, p.Denied...)
	}
	allowedCatalogs := []string{}
	if len(p.AllowedCatalogs) > 0 {
		allowedCatalogs = append(allowedCatalogs, p.AllowedCatalogs...)
	}
	return EffectiveProvidersView{
		Allowed:         allowed,
		Denied:          denied,
		AllowedCatalogs: allowedCatalogs,
		AllowExternal:   p.IsAllowExternal(),
	}
}

// LookupProvidersValue resolves "providers" and its direct subkeys against the
// effective provider policy on cfg, returning explicit defaults (empty slices
// and allowExternal: true) even when the providers section is omitted on disk.
func LookupProvidersValue(cfg *Config, dottedKey string) (any, bool) {
	if cfg == nil {
		return nil, false
	}
	trimmed := strings.TrimSpace(dottedKey)
	view := cfg.Providers.EffectiveView()
	switch strings.ToLower(trimmed) {
	case "providers":
		return view, true
	case "providers.allowed":
		return view.Allowed, true
	case "providers.denied":
		return view.Denied, true
	case "providers.allowedcatalogs":
		return view.AllowedCatalogs, true
	case "providers.allowexternal":
		return view.AllowExternal, true
	default:
		return nil, false
	}
}

// Plugin signature configuration limits matching struct validation tags.
const (
	// MaxTrustedIssuers is the maximum number of plugins.signatures.trustedIssuers entries allowed in config.
	MaxTrustedIssuers = 20

	// MaxTrustedIdentities is the maximum number of plugins.signatures.trustedIdentities entries allowed in config.
	MaxTrustedIdentities = 50
)

// PluginSignaturesConfig holds Sigstore/cosign verification settings for plugins.
type PluginSignaturesConfig struct {
	// Mode controls signature verification behavior:
	//   - "off" (default): digest-only verification, no signature check
	//   - "warn": verify signature, log warning on failure but proceed
	//   - "enforce": verify signature, fail on missing or invalid signature
	Mode string `json:"mode,omitempty" yaml:"mode,omitempty" mapstructure:"mode" doc:"Signature verification mode" enum:"off,warn,enforce" maxLength:"10" example:"warn"`

	// TrustedIssuers are OIDC token issuers whose signing certificates are
	// trusted (e.g., GitHub Actions OIDC provider).
	TrustedIssuers []string `json:"trustedIssuers,omitempty" yaml:"trustedIssuers,omitempty" mapstructure:"trustedIssuers" doc:"Trusted OIDC certificate issuers" maxItems:"20"`

	// TrustedIdentities are glob patterns matching certificate subject/identity
	// fields (e.g., "https://github.com/oakwood-commons/*" or
	// "https://github.com/my-org/scafctl-plugin-{name}/.github/workflows/*").
	// Supports optional {name} and {kind} placeholders expanded per artifact.
	TrustedIdentities []string `json:"trustedIdentities,omitempty" yaml:"trustedIdentities,omitempty" mapstructure:"trustedIdentities" doc:"Trusted signing identity patterns (glob, supports {name} and {kind} placeholders)" maxItems:"50"`
}

// DiscoveryConfig holds auto-discovery preferences.
type DiscoveryConfig struct {
	// ActionFiles overrides the action file names searched during auto-discovery
	// in action mode ("run action", "run resolver --action",
	// "validate resolver --action", "get schema --action") and as the fallback in
	// resolver mode ("validate", "test", "render", "plugins install",
	// "get schema", "get solution .", "lock update", "refactor rename", "doctor",
	// "run resolver", "validate resolver").
	// When empty, the built-in defaults ("actions.yaml", "actions.yml") are used.
	ActionFiles []string `json:"actionFiles,omitempty" yaml:"actionFiles,omitempty" mapstructure:"actionFiles" doc:"Action file names for action-mode and resolver-fallback auto-discovery" maxItems:"20"`

	// AdditionalFileNames lists additional solution file names appended (without
	// duplicates) after the built-in solution file names during auto-discovery.
	// Unlike ActionFiles, which replaces the default action file names,
	// AdditionalFileNames extends the built-in list so standard names such as
	// "solution.yaml" continue to work everywhere.
	AdditionalFileNames []string `json:"additionalFileNames,omitempty" yaml:"additionalFileNames,omitempty" mapstructure:"additionalFileNames" doc:"Additional solution file names appended to built-in auto-discovery defaults" maxItems:"20"`
}

// APIServerConfig holds REST API server configuration.
type APIServerConfig struct {
	Host             string                  `json:"host,omitempty" yaml:"host,omitempty" mapstructure:"host" doc:"Host to bind to (defaults to 127.0.0.1; use 0.0.0.0 to expose publicly)" example:"127.0.0.1" maxLength:"253"`
	Port             int                     `json:"port,omitempty" yaml:"port,omitempty" mapstructure:"port" doc:"Port to listen on" example:"8080" minimum:"1" maximum:"65535"`
	APIVersion       string                  `json:"apiVersion,omitempty" yaml:"apiVersion,omitempty" mapstructure:"apiVersion" doc:"API version prefix (e.g. v1, v2)" example:"v1" maxLength:"10" pattern:"^v[0-9]+$" patternDescription:"must be 'v' followed by one or more digits (e.g. v1, v2)"`
	ShutdownTimeout  string                  `json:"shutdownTimeout,omitempty" yaml:"shutdownTimeout,omitempty" mapstructure:"shutdownTimeout" doc:"Graceful shutdown timeout" example:"30s" maxLength:"20"`
	RequestTimeout   string                  `json:"requestTimeout,omitempty" yaml:"requestTimeout,omitempty" mapstructure:"requestTimeout" doc:"Default request timeout" example:"60s" maxLength:"20"`
	IdleTimeout      string                  `json:"idleTimeout,omitempty" yaml:"idleTimeout,omitempty" mapstructure:"idleTimeout" doc:"Keep-alive idle connection timeout (default: 60s)" example:"60s" maxLength:"20"`
	MaxHeaderBytes   int                     `json:"maxHeaderBytes,omitempty" yaml:"maxHeaderBytes,omitempty" mapstructure:"maxHeaderBytes" doc:"Maximum size of request headers in bytes (default: 1048576). Capped at 4MB; raising it increases DoS exposure." maximum:"4194304" example:"1048576"`
	AllowedHosts     []string                `json:"allowedHosts,omitempty" yaml:"allowedHosts,omitempty" mapstructure:"allowedHosts" doc:"Host header values this server will answer to, guarding against DNS rebinding. Empty (default) accepts any Host. Supports '*.example.com' wildcards; '*' accepts all." maxItems:"50"`
	BodyReadTimeout  string                  `json:"bodyReadTimeout,omitempty" yaml:"bodyReadTimeout,omitempty" mapstructure:"bodyReadTimeout" doc:"Default body read timeout for Huma operations" example:"15s" maxLength:"20"`
	MaxRequestSize   int64                   `json:"maxRequestSize,omitempty" yaml:"maxRequestSize,omitempty" mapstructure:"maxRequestSize" doc:"Maximum request body size in bytes" maximum:"1073741824" example:"10485760"`
	TLS              APITLSConfig            `json:"tls,omitempty" yaml:"tls,omitempty" mapstructure:"tls" doc:"TLS configuration"`
	CORS             APICORSConfig           `json:"cors,omitempty" yaml:"cors,omitempty" mapstructure:"cors" doc:"CORS configuration"`
	RateLimit        APIRateLimitConfig      `json:"rateLimit,omitempty" yaml:"rateLimit,omitempty" mapstructure:"rateLimit" doc:"Rate limiting configuration"`
	Auth             APIAuthConfig           `json:"auth,omitempty" yaml:"auth,omitempty" mapstructure:"auth" doc:"Authentication configuration"`
	Compression      APICompressionConfig    `json:"compression,omitempty" yaml:"compression,omitempty" mapstructure:"compression" doc:"Response compression configuration"`
	OpenAPI          APIOpenAPIConfig        `json:"openAPI,omitempty" yaml:"openAPI,omitempty" mapstructure:"openAPI" doc:"OpenAPI specification configuration (Servers field is wired; Title, Description, and other fields are reserved for future use)"`
	Profiler         APIProfilerConfig       `json:"profiler,omitempty" yaml:"profiler,omitempty" mapstructure:"profiler" doc:"Profiler configuration (reserved for future use — not yet wired into server setup)"`
	Audit            APIAuditConfig          `json:"audit,omitempty" yaml:"audit,omitempty" mapstructure:"audit" doc:"Audit logging configuration"`
	Tracing          APITracingConfig        `json:"tracing,omitempty" yaml:"tracing,omitempty" mapstructure:"tracing" doc:"OpenTelemetry tracing configuration"`
	MaxConcurrent    int                     `json:"maxConcurrent,omitempty" yaml:"maxConcurrent,omitempty" mapstructure:"maxConcurrent" doc:"Maximum concurrent in-flight requests (chi Throttle, not TCP connections)" maximum:"100000" example:"1000"`
	Plugins          APIPluginConfig         `json:"plugins,omitempty" yaml:"plugins,omitempty" mapstructure:"plugins" doc:"Plugin security configuration"`
	Sandbox          APISandboxConfig        `json:"sandbox,omitempty" yaml:"sandbox,omitempty" mapstructure:"sandbox" doc:"Execution sandboxing configuration for providers and templates in API server mode"`
	RequestContext   APIRequestContextConfig `json:"requestContext,omitempty" yaml:"requestContext,omitempty" mapstructure:"requestContext" doc:"Sanitized inbound request metadata (__request) exposure policy for CEL expressions and Go templates"`
	TokenPassThrough *TokenPassThroughConfig `json:"tokenPassThrough,omitempty" yaml:"tokenPassThrough,omitempty" mapstructure:"tokenPassThrough" doc:"Token pass-through configuration for delegating tokens to plugin providers"`
}

// API plugin and sandbox configuration limits matching struct validation tags.
const (
	// MaxAPIPluginListEntries is the maximum number of entries in apiServer.plugins.allowedPlugins or deniedPlugins.
	MaxAPIPluginListEntries = 200

	// MaxAPIAllowedCatalogs is the maximum number of entries in apiServer.plugins.allowedCatalogs.
	MaxAPIAllowedCatalogs = 50

	// MaxAPISandboxEnvPrefixes is the maximum number of entries in apiServer.sandbox.allowedEnvPrefixes.
	MaxAPISandboxEnvPrefixes = 100

	// MaxAPISandboxEnvPrefixLength is the maximum length of a single allowedEnvPrefixes entry.
	MaxAPISandboxEnvPrefixLength = 128

	// MaxAPISandboxUpstreamHosts is the maximum number of entries in apiServer.sandbox.allowedUpstreamHosts.
	MaxAPISandboxUpstreamHosts = 200

	// MaxAPISandboxUpstreamHostLength is the maximum length of a single allowedUpstreamHosts pattern.
	MaxAPISandboxUpstreamHostLength = 256

	// MaxAPIRequestContextAllowedHeaders is the maximum number of entries in apiServer.requestContext.allowedHeaders.
	MaxAPIRequestContextAllowedHeaders = spec.MaxRequestContextAllowedHeaders

	// MaxAPIRequestContextHeaderLength is the maximum length of a single allowedHeaders entry in apiServer.requestContext.
	MaxAPIRequestContextHeaderLength = spec.MaxRequestContextHeaderLength
)

// DefaultAPIDeniedPlugins returns a fresh copy of the default plugin denylist
// enforced in API server mode when apiServer.plugins.deniedPlugins is omitted.
func DefaultAPIDeniedPlugins() []string {
	return []string{"exec"}
}

// APIPluginConfig holds security settings for plugin execution in the API server.
type APIPluginConfig struct {
	// AllowExternal enables loading of external (non-official) plugins via
	// API requests. Defaults to false (only pre-loaded official providers).
	AllowExternal bool `json:"allowExternal,omitempty" yaml:"allowExternal,omitempty" mapstructure:"allowExternal" doc:"Allow loading external plugins from solution bundles (default: false for security)"`

	// AllowedPlugins is an explicit allowlist of plugin names that may be
	// loaded. Empty means all plugins are permitted (when AllowExternal is true).
	AllowedPlugins []string `json:"allowedPlugins,omitempty" yaml:"allowedPlugins,omitempty" mapstructure:"allowedPlugins" doc:"Explicit plugin name allowlist (empty = allow all when allowExternal is true)" maxItems:"200"`

	// DeniedPlugins is a denylist of unqualified plugin names ("exec") or
	// catalog-qualified entries ("official/exec", "official/*") blocked from
	// pre-loading and execution in API server mode. When nil (omitted in
	// configuration), defaults to ["exec"] unless an explicit allowedPlugins
	// entry opts that plugin back in. Set an explicit empty slice
	// (deniedPlugins: []) to clear the default denylist. Explicit deniedPlugins
	// entries always take precedence over allowedPlugins.
	DeniedPlugins []string `json:"deniedPlugins,omitempty" yaml:"deniedPlugins,omitempty" mapstructure:"deniedPlugins" doc:"Plugin denylist supporting bare names (exec) and catalog/plugin entries (default when omitted: [exec]; set [] to allow all)" maxItems:"200"`

	// AllowedCatalogs restricts which configured catalogs plugins may be
	// fetched from. Catalog names are matched against catalog config entries.
	// Empty means all configured catalogs are permitted.
	AllowedCatalogs []string `json:"allowedCatalogs,omitempty" yaml:"allowedCatalogs,omitempty" mapstructure:"allowedCatalogs" doc:"Catalog name allowlist for plugin fetches (empty = allow all configured catalogs)" maxItems:"50"`

	DisableDiskCache bool `json:"disableDiskCache,omitempty" yaml:"disableDiskCache,omitempty" mapstructure:"disableDiskCache" doc:"Disable disk caching for plugins loaded via the API (default: false)"`

	// DiskCacheMaxSize is the maximum total size for the managed plugin disk cache.
	// Accepts human-readable byte strings (e.g., "512MB", "1GB").
	// When empty, defaults to settings.DefaultPluginCacheMaxSize (512MB).
	DiskCacheMaxSize string `json:"diskCacheMaxSize,omitempty" yaml:"diskCacheMaxSize,omitempty" mapstructure:"diskCacheMaxSize" doc:"Maximum size for the plugin binary disk cache (e.g., '512MB', '1GB')" example:"512MB" maxLength:"20"`
}

type apiPluginConfigExplicitEmptyDenied struct {
	AllowExternal    bool     `json:"allowExternal,omitempty" yaml:"allowExternal,omitempty"`
	AllowedPlugins   []string `json:"allowedPlugins,omitempty" yaml:"allowedPlugins,omitempty"`
	DeniedPlugins    []string `json:"deniedPlugins" yaml:"deniedPlugins"`
	AllowedCatalogs  []string `json:"allowedCatalogs,omitempty" yaml:"allowedCatalogs,omitempty"`
	DisableDiskCache bool     `json:"disableDiskCache,omitempty" yaml:"disableDiskCache,omitempty"`
	DiskCacheMaxSize string   `json:"diskCacheMaxSize,omitempty" yaml:"diskCacheMaxSize,omitempty"`
}

// MarshalJSON preserves the distinction between a nil DeniedPlugins slice
// (omitted -> implicit default ["exec"]) and an explicit empty slice
// ([]string{} -> marshal "deniedPlugins":[] so reload/sanitization never
// collapses an explicit clear back to nil).
func (a APIPluginConfig) MarshalJSON() ([]byte, error) {
	if a.DeniedPlugins != nil && len(a.DeniedPlugins) == 0 {
		return json.Marshal(apiPluginConfigExplicitEmptyDenied(a))
	}
	type alias APIPluginConfig
	return json.Marshal(alias(a))
}

// IsZero implements yaml.IsZeroer so yaml.v3's omitempty on APIServerConfig.Plugins
// does not omit an explicit empty DeniedPlugins slice ([]string{}) before
// MarshalYAML runs.
func (a APIPluginConfig) IsZero() bool {
	return !a.AllowExternal &&
		len(a.AllowedPlugins) == 0 &&
		a.DeniedPlugins == nil &&
		len(a.AllowedCatalogs) == 0 &&
		!a.DisableDiskCache &&
		a.DiskCacheMaxSize == ""
}

// MarshalYAML preserves an explicit empty DeniedPlugins slice (deniedPlugins: [])
// across YAML serialization while omitting DeniedPlugins when nil.
func (a APIPluginConfig) MarshalYAML() (any, error) {
	if a.DeniedPlugins != nil && len(a.DeniedPlugins) == 0 {
		return apiPluginConfigExplicitEmptyDenied(a), nil
	}
	type alias APIPluginConfig
	return alias(a), nil
}

// APISandboxConfig holds host-state, filesystem, and outbound network sandboxing
// settings enforced when providers and templates execute in API server mode.
type APISandboxConfig struct {
	// AllowedEnvPrefixes lists environment variable name prefixes permitted when
	// reading host environment variables in API server mode. Empty (default)
	// denies all host environment variable reads in API server mode.
	AllowedEnvPrefixes []string `json:"allowedEnvPrefixes,omitempty" yaml:"allowedEnvPrefixes,omitempty" mapstructure:"allowedEnvPrefixes" doc:"Environment variable prefixes allowed in API server mode (empty = deny all)" maxItems:"100"`

	// AllowedUpstreamHosts restricts outbound HTTP requests made by providers
	// in API server mode to matching hosts or scheme://host origins (supports
	// '*.example.com' subdomain wildcards and optional ':port'). Empty (default)
	// permits any upstream host allowed by the HTTP client SSRF policy.
	AllowedUpstreamHosts []string `json:"allowedUpstreamHosts,omitempty" yaml:"allowedUpstreamHosts,omitempty" mapstructure:"allowedUpstreamHosts" doc:"Optional upstream host or scheme://host allowlist for outbound provider HTTP requests in API server mode" maxItems:"200"`
}

// APIRequestContextConfig controls which inbound HTTP headers and verified OIDC
// claims are exposed under __request in CEL expressions and Go templates.
type APIRequestContextConfig struct {
	// AllowedHeaders is an explicit allowlist of inbound HTTP header names to
	// expose in __request.headers (normalized to lowercase). Empty (default)
	// exposes no request headers. Credential-bearing headers (Authorization,
	// Proxy-Authorization, Cookie, Set-Cookie, X-Authorization, and
	// X-Authorization-*) are blocked.
	AllowedHeaders []string `json:"allowedHeaders,omitempty" yaml:"allowedHeaders,omitempty" mapstructure:"allowedHeaders" doc:"Inbound HTTP header names exposed in __request.headers (lowercase; empty = expose none; Authorization, Cookie, Set-Cookie, Proxy-Authorization, X-Authorization, and X-Authorization-* are always blocked)" maxItems:"100"`

	// IncludePII enables exposing verified email and name claims inside
	// __request.claims. Disabled by default so PII is excluded unless explicitly opted in.
	IncludePII bool `json:"includePII,omitempty" yaml:"includePII,omitempty" mapstructure:"includePII" doc:"Include verified PII claims (email, name) in __request.claims (default: false)"`

	// TrustProxy trusts X-Forwarded-For and X-Real-IP headers when populating
	// __request.clientIp. Only enable when behind a trusted sanitizing proxy.
	TrustProxy bool `json:"trustProxy,omitempty" yaml:"trustProxy,omitempty" mapstructure:"trustProxy" doc:"Trust X-Forwarded-For and X-Real-IP proxy headers for __request.clientIp (default: false; only enable behind a trusted reverse proxy)"`
}

// APITLSConfig holds TLS configuration for the API server.
type APITLSConfig struct {
	Enabled bool   `json:"enabled,omitempty" yaml:"enabled,omitempty" mapstructure:"enabled" doc:"Enable TLS"`
	Cert    string `json:"cert,omitempty" yaml:"cert,omitempty" mapstructure:"cert" doc:"Path to TLS certificate file" maxLength:"4096" example:"/etc/ssl/cert.pem"`
	Key     string `json:"key,omitempty" yaml:"key,omitempty" mapstructure:"key" doc:"Path to TLS private key file" maxLength:"4096" example:"/etc/ssl/key.pem"`
}

// APICORSConfig holds CORS configuration for the API server.
type APICORSConfig struct {
	Enabled        bool     `json:"enabled,omitempty" yaml:"enabled,omitempty" mapstructure:"enabled" doc:"Enable CORS"`
	AllowedOrigins []string `json:"allowedOrigins,omitempty" yaml:"allowedOrigins,omitempty" mapstructure:"allowedOrigins" doc:"Allowed origins" maxItems:"50"`
	AllowedMethods []string `json:"allowedMethods,omitempty" yaml:"allowedMethods,omitempty" mapstructure:"allowedMethods" doc:"Allowed HTTP methods" maxItems:"10"`
	AllowedHeaders []string `json:"allowedHeaders,omitempty" yaml:"allowedHeaders,omitempty" mapstructure:"allowedHeaders" doc:"Allowed headers" maxItems:"50"`
	MaxAge         int      `json:"maxAge,omitempty" yaml:"maxAge,omitempty" mapstructure:"maxAge" doc:"Max age for CORS preflight in seconds" maximum:"86400" example:"3600"`
}

// APIRateLimitConfig holds rate limiting configuration.
type APIRateLimitConfig struct {
	Global    *APIRateLimitEntry            `json:"global,omitempty" yaml:"global,omitempty" mapstructure:"global" doc:"Global rate limit. Unset means the built-in default applies, not that rate limiting is off; to run effectively unlimited set a very high maxRequests, since 0 denies every request"`
	Endpoints map[string]*APIRateLimitEntry `json:"endpoints,omitempty" yaml:"endpoints,omitempty" mapstructure:"endpoints" doc:"Per-endpoint rate limits (reserved for future use — not yet applied by the middleware stack)"`
}

// EffectiveGlobal returns the global rate limit to enforce, substituting the
// built-in default when none is configured. It never returns nil.
//
// A nil Global means "unset", not "disabled". Manager.Load installs this same
// default through Viper, so a server started by `scafctl serve` is always rate
// limited; without this method an embedder passing a zero-valued config to
// NewServer or SetupMiddleware would silently get no limiter at all, and the
// "on by default" guarantee would hold only for the CLI.
//
// There is deliberately no off switch. A configured MaxRequests of 0 (or any
// negative value) denies every request rather than disabling the limiter, so
// running effectively unlimited means setting a very high MaxRequests.
//
// The returned entry aliases the configured value rather than copying it, so
// callers must treat it as read-only; normalizing a field in place would mutate
// the caller's own configuration.
func (c APIRateLimitConfig) EffectiveGlobal() *APIRateLimitEntry {
	if c.Global != nil {
		return c.Global
	}
	return &APIRateLimitEntry{
		MaxRequests: settings.DefaultAPIRateLimitMaxRequests,
		Window:      settings.DefaultAPIRateLimitWindow,
	}
}

// APIRateLimitEntry defines a rate limit rule.
type APIRateLimitEntry struct {
	MaxRequests int    `json:"maxRequests" yaml:"maxRequests" mapstructure:"maxRequests" doc:"Maximum requests in window" maximum:"100000" example:"100"`
	Window      string `json:"window" yaml:"window" mapstructure:"window" doc:"Time window for rate limit" example:"1m" maxLength:"20"`
	TrustProxy  bool   `json:"trustProxy,omitempty" yaml:"trustProxy,omitempty" mapstructure:"trustProxy" doc:"Trust X-Forwarded-For and X-Real-IP proxy headers for client IP identification. Only enable when a trusted reverse proxy sanitizes these headers; otherwise clients can spoof their IP to bypass rate limiting."`
}

// APIAuthConfig holds API authentication configuration.
type APIAuthConfig struct {
	AzureOIDC APIAzureOIDCConfig `json:"azureOIDC,omitempty" yaml:"azureOIDC,omitempty" mapstructure:"azureOIDC" doc:"Azure AD OIDC configuration"`
	Handlers  map[string]any     `json:"handlers,omitempty" yaml:"handlers,omitempty" mapstructure:"handlers" doc:"Auth handler plugin server-mode settings keyed by handler name (opaque JSON passed to plugins)"`
}

// APIAzureOIDCConfig holds Azure AD OIDC configuration.
type APIAzureOIDCConfig struct {
	Enabled  bool   `json:"enabled,omitempty" yaml:"enabled,omitempty" mapstructure:"enabled" doc:"Enable Entra OIDC authentication"`
	TenantID string `json:"tenantId,omitempty" yaml:"tenantId,omitempty" mapstructure:"tenantId" doc:"Azure AD tenant ID" maxLength:"36" example:"00000000-0000-0000-0000-000000000000"`
	ClientID string `json:"clientId,omitempty" yaml:"clientId,omitempty" mapstructure:"clientId" doc:"Azure AD client ID" maxLength:"36" example:"00000000-0000-0000-0000-000000000000"`
}

// SecretRef is a URI-style reference to a secret value.
// Supported schemes: env:// (environment variable), file:// (file path), secret:// (secret store entry).
type SecretRef string

// APICompressionConfig holds response compression configuration.
type APICompressionConfig struct {
	Level int `json:"level,omitempty" yaml:"level,omitempty" mapstructure:"level" doc:"Compression level (0-9, 0=disabled)" maximum:"9" example:"6"`
}

// APIOpenAPIConfig holds OpenAPI specification configuration.
type APIOpenAPIConfig struct {
	Servers     []APIOpenAPIServerConfig `json:"servers,omitempty" yaml:"servers,omitempty" mapstructure:"servers" doc:"OpenAPI server entries" maxItems:"10"`
	Title       string                   `json:"title,omitempty" yaml:"title,omitempty" mapstructure:"title" doc:"API title" maxLength:"200" example:"scafctl API"`
	Description string                   `json:"description,omitempty" yaml:"description,omitempty" mapstructure:"description" doc:"API description" maxLength:"2000"`
}

// APIOpenAPIServerConfig holds a single OpenAPI server entry.
type APIOpenAPIServerConfig struct {
	URL         string `json:"url" yaml:"url" mapstructure:"url" doc:"Server URL" maxLength:"2048" example:"https://api.example.com"`
	Description string `json:"description,omitempty" yaml:"description,omitempty" mapstructure:"description" doc:"Server description" maxLength:"500"`
}

// APIProfilerConfig holds profiler configuration for the API server.
type APIProfilerConfig struct {
	Enabled         bool `json:"enabled,omitempty" yaml:"enabled,omitempty" mapstructure:"enabled" doc:"Enable pprof profiler endpoints"`
	AllowUnauthProd bool `json:"allowUnauthProd,omitempty" yaml:"allowUnauthProd,omitempty" mapstructure:"allowUnauthProd" doc:"Allow unauthenticated profiler access in production"`
}

// APIAuditConfig holds audit logging configuration.
type APIAuditConfig struct {
	Enabled    bool `json:"enabled,omitempty" yaml:"enabled,omitempty" mapstructure:"enabled" doc:"Enable audit logging"`
	TrustProxy bool `json:"trustProxy,omitempty" yaml:"trustProxy,omitempty" mapstructure:"trustProxy" doc:"Trust X-Forwarded-For and X-Real-IP proxy headers for client IP in audit logs. Only enable when a trusted reverse proxy sanitizes these headers; otherwise clients can spoof their source IP in audit records."`
}

// APITracingConfig holds OpenTelemetry tracing configuration for the API server.
type APITracingConfig struct {
	Enabled bool `json:"enabled,omitempty" yaml:"enabled,omitempty" mapstructure:"enabled" doc:"Enable OpenTelemetry tracing"`
}

// Git credential helper configuration limits matching struct validation tags.
const (
	// MaxGitCredentialRules is the maximum number of auth.git.rules entries allowed in config.
	MaxGitCredentialRules = 100

	// MaxGitRuleHostLength is the maximum length of a Git host selector.
	MaxGitRuleHostLength = 253

	// MaxGitRulePathPrefixLength is the maximum length of a Git repository path prefix.
	MaxGitRulePathPrefixLength = 512

	// MaxGitRuleScopeLength is the maximum length of a Git rule OAuth scope override.
	MaxGitRuleScopeLength = 1024

	// MaxGitRuleUsernameLength is the maximum length of a Git HTTP Basic username override.
	MaxGitRuleUsernameLength = 256
)

// GitAuthConfig holds Git HTTPS credential helper configuration under auth.git.
type GitAuthConfig struct {
	// AllowInsecureHTTP permits serving credentials over plain http:// to non-loopback hosts.
	// Disabled by default so bearer tokens are never sent in cleartext over the network.
	AllowInsecureHTTP bool `json:"allowInsecureHttp,omitempty" yaml:"allowInsecureHttp,omitempty" mapstructure:"allowInsecureHttp" doc:"Allow serving Git credentials over plain http:// to non-loopback hosts (default: false)"`

	// Rules defines ordered host and path routing rules evaluated before built-in host inference.
	Rules []GitCredentialRule `json:"rules,omitempty" yaml:"rules,omitempty" mapstructure:"rules" doc:"Ordered host and path routing rules for git-credential" maxItems:"100"`
}

// GitCredentialRule maps a Git host (and optional repository path prefix) to an auth handler and profile.
type GitCredentialRule struct {
	Host       string `json:"host" yaml:"host" mapstructure:"host" doc:"Target Git host (case-insensitive exact match, optional host:port)" maxLength:"253" example:"github.com" pattern:"^[a-zA-Z0-9._:\\[\\]-]+$" patternDescription:"hostname or host:port without scheme or path"`
	PathPrefix string `json:"pathPrefix,omitempty" yaml:"pathPrefix,omitempty" mapstructure:"pathPrefix" doc:"Optional repository path prefix matched on '/' segment boundaries (e.g. work-org or work-org/team)" maxLength:"512" example:"work-org"`
	Handler    string `json:"handler" yaml:"handler" mapstructure:"handler" doc:"Auth handler name used to acquire tokens for matching remotes" maxLength:"64" example:"github" pattern:"^[a-zA-Z0-9][a-zA-Z0-9._-]*$" patternDescription:"ASCII alphanumeric characters, dots, hyphens, or underscores, starting with an alphanumeric character"`
	Profile    string `json:"profile,omitempty" yaml:"profile,omitempty" mapstructure:"profile" doc:"Optional auth profile override for matching remotes" maxLength:"64" example:"work" pattern:"^[a-zA-Z0-9][a-zA-Z0-9_-]*$" patternDescription:"ASCII alphanumeric characters, hyphens, or underscores, starting with an alphanumeric character"`
	Scope      string `json:"scope,omitempty" yaml:"scope" mapstructure:"scope" doc:"Optional OAuth scope override for token acquisition" maxLength:"1024" example:"499b84ac-1321-427f-aa17-267ca6975798/.default"`
	Username   string `json:"username,omitempty" yaml:"username,omitempty" mapstructure:"username" doc:"Optional Git HTTP Basic username override" maxLength:"256" example:"x-access-token"`
}

// Custom OAuth2 configuration limits matching struct validation tags.
const (
	// MaxCustomOAuth2Handlers is the maximum number of custom OAuth2 handler entries allowed in config.
	MaxCustomOAuth2Handlers = 20

	// MaxCustomOAuth2NameLength is the maximum length of a custom OAuth2 handler name.
	MaxCustomOAuth2NameLength = 64

	// MaxDeviceCodePollInterval is the maximum polling interval in seconds for device_code flow.
	MaxDeviceCodePollInterval = 30
)

// GetCustomOAuth2 returns a custom OAuth2 handler configuration by name.
func (c *Config) GetCustomOAuth2(name string) (*CustomOAuth2Config, bool) {
	if c == nil {
		return nil, false
	}
	for i := range c.Auth.CustomOAuth2 {
		if c.Auth.CustomOAuth2[i].Name == name {
			return &c.Auth.CustomOAuth2[i], true
		}
	}
	return nil, false
}

// Workload identity grant type constants for CustomOAuth2Config.WorkloadIdentityGrantType.
const (
	// WorkloadIdentityGrantClientCredentials exchanges the federated JWT via
	// RFC 7523 JWT client assertion on grant_type=client_credentials (default).
	WorkloadIdentityGrantClientCredentials = "client_credentials"

	// WorkloadIdentityGrantTokenExchange exchanges the federated JWT via
	// RFC 8693 OAuth 2.0 Token Exchange (grant_type=urn:ietf:params:oauth:grant-type:token-exchange).
	WorkloadIdentityGrantTokenExchange = "token_exchange"

	// DefaultSubjectTokenType is the default RFC 8693 subject_token_type URI
	// used when CustomOAuth2Config.SubjectTokenType is empty.
	DefaultSubjectTokenType = "urn:ietf:params:oauth:token-type:jwt" //nolint:gosec // G101: RFC 8693 token type URI, not a credential
)

// DynamicClientRegistrationConfig holds configuration for RFC 7591 Dynamic Client Registration.
type DynamicClientRegistrationConfig struct {
	RegistrationEndpoint string         `json:"registrationEndpoint,omitempty" yaml:"registrationEndpoint,omitempty" mapstructure:"registrationEndpoint" doc:"RFC 7591 Dynamic Client Registration endpoint" maxLength:"2048" example:"https://auth.example.com/oauth2/register"`
	ClientMetadata       map[string]any `json:"clientMetadata,omitempty" yaml:"clientMetadata,omitempty" mapstructure:"clientMetadata" doc:"Client metadata for dynamic registration"`
	InitialAccessToken   string         `json:"initialAccessToken,omitempty" yaml:"initialAccessToken,omitempty" mapstructure:"initialAccessToken" doc:"Initial access token for dynamic registration (literal string or SecretRef URI: secret://, file://, env://)" maxLength:"4096" example:"secret://dcr-initial-token"` //nolint:gosec // G117: config field, not a hardcoded credential
}

// CustomOAuth2Config defines a user-configurable OAuth2 auth handler.
// Each entry registers as its own named auth.Handler, usable for any OAuth2 service
// (OCI registries, APIs, providers, etc.).
type CustomOAuth2Config struct {
	// Name is the handler identifier, used as: scafctl auth login <name>
	// Must not conflict with a reserved first-party (official) handler name
	// (github, gcp, entra, openshift, ...); such configs are skipped at startup.
	Name        string `json:"name" yaml:"name" mapstructure:"name" doc:"Handler name (used as CLI argument)" maxLength:"64" example:"quay"`
	DisplayName string `json:"displayName,omitempty" yaml:"displayName,omitempty" mapstructure:"displayName" doc:"Human-readable display name" maxLength:"128" example:"Quay.io"`

	// OAuth2 endpoints
	AuthorizeURL  string `json:"authorizeURL,omitempty" yaml:"authorizeURL,omitempty" mapstructure:"authorizeURL" doc:"OAuth2 authorization endpoint (required for interactive flow)" maxLength:"2048" example:"https://quay.io/oauth/authorize"`
	TokenURL      string `json:"tokenURL,omitempty" yaml:"tokenURL,omitempty" mapstructure:"tokenURL" doc:"OAuth2 token endpoint" maxLength:"2048" example:"https://quay.io/oauth/access_token"`
	DeviceAuthURL string `json:"deviceAuthURL,omitempty" yaml:"deviceAuthURL,omitempty" mapstructure:"deviceAuthURL" doc:"OAuth2 device authorization endpoint (required for device_code flow)" maxLength:"2048" example:"https://sso.example.com/device/code"`

	// Client credentials
	ClientID     string `json:"clientID,omitempty" yaml:"clientID,omitempty" mapstructure:"clientID" doc:"OAuth2 client ID" maxLength:"256" example:"my-app-client-id"`
	ClientSecret string `json:"clientSecret,omitempty" yaml:"clientSecret,omitempty" mapstructure:"clientSecret" doc:"OAuth2 client secret (literal string or SecretRef URI: secret://, file://, env://)" maxLength:"4096" example:"secret://my-oauth-client-secret"` //nolint:gosec // G117: config field, not a hardcoded credential

	// Workload Identity Federation (RFC 7523 / RFC 8693)
	FederatedToken            SecretRef `json:"federatedToken,omitempty" yaml:"federatedToken,omitempty" mapstructure:"federatedToken" doc:"SecretRef URI (file://, env://, or secret://) supplying a federated JWT for workload_identity flow; re-resolved on every token acquisition" maxLength:"4096" example:"file:///var/run/secrets/tokens/token"`                           //nolint:gosec // G101: SecretRef config field, not a credential
	FederatedTokenFile        string    `json:"federatedTokenFile,omitempty" yaml:"federatedTokenFile,omitempty" mapstructure:"federatedTokenFile" doc:"Path to a projected federated JWT file for workload_identity flow (convenience alias for federatedToken: file://<path>; mutually exclusive with federatedToken)" maxLength:"4096" example:"/var/run/secrets/tokens/token"` //nolint:gosec // G101: file path config field, not a credential
	Audience                  string    `json:"audience,omitempty" yaml:"audience,omitempty" mapstructure:"audience" doc:"Target audience parameter sent during workload_identity token exchange (optional)" maxLength:"1024" example:"api://AzureADTokenExchange"`
	WorkloadIdentityGrantType string    `json:"workloadIdentityGrantType,omitempty" yaml:"workloadIdentityGrantType,omitempty" mapstructure:"workloadIdentityGrantType" doc:"OAuth2 grant mode for workload_identity flow: client_credentials (RFC 7523 JWT client assertion, default) or token_exchange (RFC 8693)" enum:"client_credentials,token_exchange" maxLength:"32" example:"client_credentials"`
	SubjectTokenType          string    `json:"subjectTokenType,omitempty" yaml:"subjectTokenType,omitempty" mapstructure:"subjectTokenType" doc:"RFC 8693 subject_token_type URI for token_exchange workload identity mode (default: urn:ietf:params:oauth:token-type:jwt)" maxLength:"256" example:"urn:ietf:params:oauth:token-type:jwt"`

	// Static bearer / robot token credentials (pat flow)
	Token    SecretRef `json:"token,omitempty" yaml:"token,omitempty" mapstructure:"token" doc:"SecretRef URI (secret://, file://, or env://) supplying a pre-issued static API or registry robot token for pat flow" maxLength:"4096" example:"secret://quay-robot-token"` //nolint:gosec // G101: SecretRef config field, not a credential
	Username string    `json:"username,omitempty" yaml:"username,omitempty" mapstructure:"username" doc:"Username (literal string or SecretRef URI: secret://, file://, env://) for pat flow; overrides registryUsername for OCI registry robot accounts" maxLength:"4096" example:"myorg+ci_robot"`

	// Flow configuration
	Scopes                 []string `json:"scopes,omitempty" yaml:"scopes,omitempty" mapstructure:"scopes" doc:"Default OAuth scopes" maxItems:"20"`
	DefaultFlow            string   `json:"defaultFlow,omitempty" yaml:"defaultFlow,omitempty" mapstructure:"defaultFlow" doc:"Default OAuth2 flow (interactive, device_code, client_credentials, workload_identity, pat)" enum:"interactive,device_code,client_credentials,workload_identity,pat" maxLength:"32" example:"interactive"`
	CallbackPort           int      `json:"callbackPort,omitempty" yaml:"callbackPort,omitempty" mapstructure:"callbackPort" doc:"Local callback port for interactive flow (0 = random)" minimum:"0" maximum:"65535" example:"8080"`
	CallbackPath           string   `json:"callbackPath,omitempty" yaml:"callbackPath,omitempty" mapstructure:"callbackPath" doc:"Callback path for the redirect URI (default: /)" maxLength:"256" example:"/auth/callback"`
	CallbackHost           string   `json:"callbackHost,omitempty" yaml:"callbackHost,omitempty" mapstructure:"callbackHost" doc:"Callback host for the redirect URI (default: localhost)" enum:"localhost,127.0.0.1,::1" maxLength:"253" example:"127.0.0.1"`
	DeviceCodePollInterval int      `json:"deviceCodePollInterval,omitempty" yaml:"deviceCodePollInterval,omitempty" mapstructure:"deviceCodePollInterval" doc:"Polling interval in seconds for device_code flow (0 = server default)" minimum:"0" maximum:"30" example:"5"`
	DisablePKCE            bool     `json:"disablePKCE,omitempty" yaml:"disablePKCE,omitempty" mapstructure:"disablePKCE" doc:"Disable PKCE for servers that reject code_challenge parameters"`
	// DisableState opts out of OAuth2 state validation for non-compliant
	// implicit-grant servers (e.g., Quay) that omit state in fragment callbacks.
	// Only valid when ResponseType is "token".
	DisableState bool   `json:"disableState,omitempty" yaml:"disableState,omitempty" mapstructure:"disableState" doc:"Disable OAuth2 state validation for non-compliant implicit-grant servers that omit state in redirect fragments (only valid when responseType is token)"`
	ResponseType string `json:"responseType,omitempty" yaml:"responseType,omitempty" mapstructure:"responseType" doc:"OAuth2 response type: code (default) or token (implicit grant)" enum:"code,token" maxLength:"16" example:"token"`

	// Token verification
	VerifyURL      string                `json:"verifyURL,omitempty" yaml:"verifyURL,omitempty" mapstructure:"verifyURL" doc:"Token verification endpoint (optional)" maxLength:"2048" example:"https://quay.io/api/v1/user/"`
	IdentityFields *IdentityFieldMapping `json:"identityFields,omitempty" yaml:"identityFields,omitempty" mapstructure:"identityFields" doc:"Field mapping from verify response to identity claims"`

	// Registry association (optional, only for OCI registry auth)
	Registry         string `json:"registry,omitempty" yaml:"registry,omitempty" mapstructure:"registry" doc:"OCI registry host for auto-detection (optional, registry-only)" maxLength:"253" example:"quay.io"`
	RegistryUsername string `json:"registryUsername,omitempty" yaml:"registryUsername,omitempty" mapstructure:"registryUsername" doc:"Username for registry auth (optional, default: oauth2accesstoken)" maxLength:"256"`

	// Git HTTPS association (optional, for git-credential auto-detection)
	GitHost     string `json:"gitHost,omitempty" yaml:"gitHost,omitempty" mapstructure:"gitHost" doc:"Git HTTPS host for auto-detection by git-credential (optional)" maxLength:"253" example:"gitlab.example.com"`
	GitUsername string `json:"gitUsername,omitempty" yaml:"gitUsername,omitempty" mapstructure:"gitUsername" doc:"Username for Git HTTPS auth (optional, default: oauth2)" maxLength:"256" example:"oauth2"`

	// Token exchange (optional secondary credential derivation)
	TokenExchange *TokenExchangeConfig `json:"tokenExchange,omitempty" yaml:"tokenExchange,omitempty" mapstructure:"tokenExchange" doc:"Optional secondary API call to derive a service-specific credential from the OAuth2 token"`

	// DynamicClientRegistration holds configuration for RFC 7591 Dynamic Client Registration.
	// When set, the handler performs dynamic registration before the authorization flow.
	DynamicClientRegistration *DynamicClientRegistrationConfig `json:"dynamicClientRegistration,omitempty" yaml:"dynamicClientRegistration,omitempty" mapstructure:"dynamicClientRegistration" doc:"RFC 7591 Dynamic Client Registration configuration"`
}

// TokenExchangeConfig defines a secondary API call that the OAuth2 handler executes after
// initial authentication. The primary OAuth2 token is injected as a Bearer token in the
// Authorization header. The response is parsed to extract a derived credential.
//
// This is fully generic — not coupled to registries or any specific service type:
//   - Quay.io: OAuth2 token → POST /api/v1/user/apptoken → app token
//   - API gateway: OAuth2 token → POST /v1/keys/generate → scoped API key
//   - Vault-like: OAuth2 token → POST /v1/auth/jwt/login → dynamic secret
//
// Note: This is a configurable credential derivation step, not an implementation
// of RFC 8693 (OAuth 2.0 Token Exchange).
type TokenExchangeConfig struct {
	// URL is the API endpoint to call to derive a secondary token.
	URL string `json:"url" yaml:"url" mapstructure:"url" doc:"API endpoint to derive a secondary credential" maxLength:"2048" example:"https://quay.io/api/v1/user/apptoken"`
	// Method is the HTTP method (default: POST).
	Method string `json:"method,omitempty" yaml:"method,omitempty" mapstructure:"method" doc:"HTTP method (default: POST)" maxLength:"10" example:"POST"`
	// RequestBody is the JSON body to send. Supports Go template variables: {{.Hostname}}, {{.Username}}.
	RequestBody gotmpl.GoTemplatingContent `json:"requestBody,omitempty" yaml:"requestBody,omitempty" mapstructure:"requestBody" doc:"JSON request body (Go template, optional)" maxLength:"4096"`
	// TokenJSONPath is the dot-notation path to extract the derived token from the JSON response.
	TokenJSONPath string `json:"tokenJSONPath" yaml:"tokenJSONPath" mapstructure:"tokenJSONPath" doc:"JSON path to the derived token in the response" maxLength:"256" example:"token.token"`
	// UsernameJSONPath optionally extracts a username from the response.
	UsernameJSONPath string `json:"usernameJSONPath,omitempty" yaml:"usernameJSONPath,omitempty" mapstructure:"usernameJSONPath" doc:"JSON path to username in response (optional)" maxLength:"256"`
}

// IdentityFieldMapping maps fields in a token verification response to identity claims.
type IdentityFieldMapping struct {
	Username string `json:"username,omitempty" yaml:"username,omitempty" mapstructure:"username" doc:"JSON field for username" maxLength:"128" example:"username"`
	Email    string `json:"email,omitempty" yaml:"email,omitempty" mapstructure:"email" doc:"JSON field for email" maxLength:"128" example:"email"`
	Name     string `json:"name,omitempty" yaml:"name,omitempty" mapstructure:"name" doc:"JSON field for display name" maxLength:"128"`
}

type TokenPassThroughConfig struct {
	AllowedHeaders []string `json:"allowedHeaders,omitempty" yaml:"allowedHeaders,omitempty" mapstructure:"allowedHeaders" doc:"Allowed token header suffixes without the X-Authorization- prefix" maxItems:"50"`
}
