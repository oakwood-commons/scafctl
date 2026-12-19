// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
)

// RedactedValue is the placeholder inserted for sensitive fields.
const RedactedValue = "***REDACTED***"

// SanitizedConfig mirrors Config but with sensitive fields redacted. It is a
// fail-closed allowlist: every top-level Config section has a corresponding
// entry here, either as a raw copy (when the type has no secret-bearing
// fields) or as a sanitized mirror. New Config fields do NOT flow through
// automatically -- they must be added here explicitly.
type SanitizedConfig struct {
	Version    int                      `json:"version,omitempty" yaml:"version,omitempty" doc:"Config file version" maximum:"10" example:"1"`
	Catalogs   []SanitizedCatalog       `json:"catalogs" yaml:"catalogs" doc:"Configured solution catalogs" maxItems:"50"`
	Settings   Settings                 `json:"settings" yaml:"settings" doc:"General application settings"`
	Logging    LoggingConfig            `json:"logging" yaml:"logging" doc:"Logging configuration"`
	Telemetry  SanitizedTelemetryConfig `json:"telemetry,omitempty" yaml:"telemetry,omitempty" doc:"OpenTelemetry configuration (headers redacted)"`
	HTTPClient HTTPClientConfig         `json:"httpClient" yaml:"httpClient" doc:"HTTP client configuration"`
	CEL        CELConfig                `json:"cel" yaml:"cel" doc:"CEL expression engine configuration"`
	GoTemplate GoTemplateConfig         `json:"goTemplate,omitempty" yaml:"goTemplate,omitempty" doc:"Go template engine configuration"`
	Resolver   ResolverConfig           `json:"resolver" yaml:"resolver" doc:"Resolver execution configuration"`
	Action     ActionConfig             `json:"action" yaml:"action" doc:"Action execution configuration"`
	Auth       SanitizedAuth            `json:"auth" yaml:"auth" doc:"Authentication configuration (redacted)"`
	Build      BuildConfig              `json:"build" yaml:"build" doc:"Build configuration"`
	APIServer  SanitizedAPIServer       `json:"apiServer,omitempty" yaml:"apiServer,omitempty" doc:"REST API server configuration (TLS key path and opaque auth handler map redacted)"`
	Discovery  DiscoveryConfig          `json:"discovery,omitempty" yaml:"discovery,omitempty" doc:"Auto-discovery configuration"`
	Plugins    PluginsConfig            `json:"plugins,omitempty" yaml:"plugins,omitempty" doc:"Plugin management configuration"`
	Providers  ProvidersPolicyConfig    `json:"providers,omitempty" yaml:"providers,omitempty" doc:"Provider execution allowlist and denylist policy"`
	Kube       SanitizedKubeConfig      `json:"kube,omitempty" yaml:"kube,omitempty" doc:"Kubernetes cluster resolution (resolver headers redacted)"`
}

// SanitizedTelemetryConfig mirrors TelemetryConfig with static request header
// values redacted -- they can carry bearer tokens or shared collector API keys.
type SanitizedTelemetryConfig struct {
	Enabled         *bool             `json:"enabled,omitempty" yaml:"enabled,omitempty" doc:"Enable or disable OpenTelemetry export"`
	Endpoint        string            `json:"endpoint,omitempty" yaml:"endpoint,omitempty" doc:"OTLP collector endpoint" maxLength:"2048"`
	Protocol        string            `json:"protocol,omitempty" yaml:"protocol,omitempty" doc:"OTLP transport protocol (grpc or http/protobuf)" enum:"grpc,http/protobuf" maxLength:"32"`
	Insecure        bool              `json:"insecure,omitempty" yaml:"insecure,omitempty" doc:"Disable TLS for OTLP connection"`
	ServiceName     string            `json:"serviceName,omitempty" yaml:"serviceName,omitempty" doc:"OTel resource service.name override" maxLength:"255"`
	SamplerType     string            `json:"samplerType,omitempty" yaml:"samplerType,omitempty" doc:"Trace sampler type" maxLength:"50"`
	SamplerArg      float64           `json:"samplerArg,omitempty" yaml:"samplerArg,omitempty" doc:"Sampler argument"`
	Headers         map[string]string `json:"headers,omitempty" yaml:"headers,omitempty" sensitiveMapValues:"true" doc:"Static request headers sent with OTLP exports (values redacted)"`
	CAFile          string            `json:"caFile,omitempty" yaml:"caFile,omitempty" doc:"Path to PEM-encoded CA certificate bundle" maxLength:"4096"`
	CACert          string            `json:"caCert,omitempty" yaml:"caCert,omitempty" doc:"Inline PEM-encoded CA certificate bundle" maxLength:"65536"`
	AuthProvider    string            `json:"authProvider,omitempty" yaml:"authProvider,omitempty" doc:"Registered auth handler selector for OTLP token injection" maxLength:"129"`
	AuthScope       string            `json:"authScope,omitempty" yaml:"authScope,omitempty" doc:"OAuth scope requested from authProvider" maxLength:"1024"`
	ShutdownTimeout string            `json:"shutdownTimeout,omitempty" yaml:"shutdownTimeout,omitempty" doc:"Maximum duration to wait when flushing telemetry at process exit" maxLength:"20"`
}

// SanitizedCatalog redacts auth tokens from catalog config while preserving
// non-secret catalog connection, discovery, and auth-provider settings.
type SanitizedCatalog struct {
	Name              string            `json:"name" yaml:"name" doc:"Catalog name" maxLength:"256" example:"my-catalog"`
	Type              string            `json:"type" yaml:"type" doc:"Catalog type" maxLength:"64" example:"git"`
	Path              string            `json:"path,omitempty" yaml:"path,omitempty" doc:"Local filesystem path" maxLength:"4096" example:"/path/to/catalog"`
	URL               string            `json:"url,omitempty" yaml:"url,omitempty" doc:"Remote URL" maxLength:"2048" example:"https://github.com/org/catalog"`
	Insecure          bool              `json:"insecure,omitempty" yaml:"insecure,omitempty" doc:"Allow insecure TLS/HTTP for local development and test registries"`
	Auth              *SanitizedCatAuth `json:"auth,omitempty" yaml:"auth,omitempty" doc:"Authentication settings (redacted)"`
	AuthProvider      string            `json:"authProvider,omitempty" yaml:"authProvider,omitempty" doc:"Auth handler name for automatic token injection" maxLength:"64" example:"github"`
	AuthScope         string            `json:"authScope,omitempty" yaml:"authScope,omitempty" doc:"OAuth scope for auth provider token requests" maxLength:"1024" example:"https://management.azure.com/.default"`
	DiscoveryStrategy DiscoveryStrategy `json:"discoveryStrategy,omitempty" yaml:"discoveryStrategy,omitempty" doc:"Artifact discovery strategy" maxLength:"10" example:"auto"`
	ArtifactKinds     []string          `json:"artifactKinds,omitempty" yaml:"artifactKinds,omitempty" doc:"Artifact kinds served by this catalog (solution, provider, auth-handler); empty means all kinds" maxItems:"3"`
	Metadata          map[string]string `json:"metadata,omitempty" yaml:"metadata,omitempty" doc:"Additional metadata"`
	HTTPClient        *HTTPClientConfig `json:"httpClient,omitempty" yaml:"httpClient,omitempty" doc:"Per-catalog HTTP client overrides"`
}

// SanitizedCatAuth contains only non-sensitive catalog auth fields.
type SanitizedCatAuth struct {
	Type        string `json:"type" yaml:"type" doc:"Authentication type" maxLength:"64" example:"token"`
	TokenEnvVar string `json:"tokenEnvVar,omitempty" yaml:"tokenEnvVar,omitempty" doc:"Environment variable name for token" maxLength:"256" example:"CATALOG_TOKEN"`
}

// SanitizedAuth redacts client secrets and tokens from auth config.
type SanitizedAuth struct {
	Browser                    string                          `json:"browser,omitempty" yaml:"browser,omitempty" doc:"Preferred browser for interactive authentication flows (e.g., msedge, chrome, firefox, safari, default, or an executable path)" example:"msedge" maxLength:"256"`
	HTTPClient                 *HTTPClientConfig               `json:"httpClient,omitempty" yaml:"httpClient,omitempty" doc:"HTTP client overrides for auth handlers"`
	Entra                      *SanitizedEntraAuth             `json:"entra,omitempty" yaml:"entra,omitempty" doc:"Entra ID auth configuration (redacted)"`
	GitHub                     *SanitizedGitHubAuth            `json:"github,omitempty" yaml:"github,omitempty" doc:"GitHub auth configuration (redacted)"`
	GCP                        *SanitizedGCPAuth               `json:"gcp,omitempty" yaml:"gcp,omitempty" doc:"GCP auth configuration (redacted)"`
	CustomOAuth2               []SanitizedCustomOAuth2         `json:"customOAuth2,omitempty" yaml:"customOAuth2,omitempty" doc:"User-defined OAuth2 auth handlers (secrets redacted)" maxItems:"20"`
	Git                        *GitAuthConfig                  `json:"git,omitempty" yaml:"git,omitempty" doc:"Git HTTPS credential helper configuration"`
	Handlers                   map[string]SanitizedAuthHandler `json:"handlers,omitempty" yaml:"handlers,omitempty" doc:"Per-handler configuration; opaque plugin settings dropped"`
	TrustedVerificationDomains []string                        `json:"trustedVerificationDomains,omitempty" yaml:"trustedVerificationDomains,omitempty" doc:"Additional trusted domains for device code verification URIs" maxItems:"50"`
}

// SanitizedEntraAuth contains non-sensitive Entra ID fields and redacted credential placeholders.
type SanitizedEntraAuth struct {
	HTTPClient         *HTTPClientConfig                 `json:"httpClient,omitempty" yaml:"httpClient,omitempty" doc:"HTTP client overrides for Entra"`
	ClientID           string                            `json:"clientId,omitempty" yaml:"clientId,omitempty" doc:"Entra ID application client ID" maxLength:"256" example:"00000000-0000-0000-0000-000000000000"`
	TenantID           string                            `json:"tenantId,omitempty" yaml:"tenantId,omitempty" doc:"Entra ID tenant ID" maxLength:"256" example:"00000000-0000-0000-0000-000000000000"`
	Authority          string                            `json:"authority,omitempty" yaml:"authority,omitempty" doc:"Azure AD authority URL" maxLength:"256" example:"https://login.microsoftonline.com"`
	DefaultScopes      []string                          `json:"defaultScopes,omitempty" yaml:"defaultScopes,omitempty" doc:"Default OAuth scopes" maxItems:"20"`
	DefaultFlow        string                            `json:"defaultFlow,omitempty" yaml:"defaultFlow,omitempty" doc:"Default interactive auth flow. Defaults to interactive; set device_code for headless environments." maxLength:"32" example:"interactive"`
	FederatedTokenFile string                            `json:"federatedTokenFile,omitempty" yaml:"federatedTokenFile,omitempty" doc:"Path to workload identity federation token file" maxLength:"1024" example:"/var/run/secrets/tokens/oidc-token"` //nolint:gosec // G101: file path, not a credential
	FederatedToken     string                            `json:"federatedToken,omitempty" yaml:"federatedToken,omitempty" sensitive:"true" doc:"Federated token (redacted)" maxLength:"8192" example:"***REDACTED***"`                                 //nolint:gosec // G101: holds RedactedValue placeholder, never plaintext
	ClientSecret       string                            `json:"clientSecret,omitempty" yaml:"clientSecret,omitempty" sensitive:"true" doc:"Client secret (redacted)" maxLength:"128" example:"***REDACTED***"`                                        //nolint:gosec // G101/G117: holds RedactedValue placeholder, never plaintext
	ActiveProfile      string                            `json:"activeProfile,omitempty" yaml:"activeProfile,omitempty" doc:"Default auth profile" maxLength:"64" example:"work"`
	Profiles           map[string]*SanitizedEntraProfile `json:"profiles,omitempty" yaml:"profiles,omitempty" doc:"Named auth profiles (credentials redacted)"`
}

// SanitizedEntraProfile mirrors EntraProfileConfig with credentials redacted.
type SanitizedEntraProfile struct {
	HTTPClient         *HTTPClientConfig `json:"httpClient,omitempty" yaml:"httpClient,omitempty" doc:"HTTP client overrides for Entra"`
	ClientID           string            `json:"clientId,omitempty" yaml:"clientId,omitempty" doc:"Entra ID application client ID" maxLength:"256" example:"00000000-0000-0000-0000-000000000000"`
	TenantID           string            `json:"tenantId,omitempty" yaml:"tenantId,omitempty" doc:"Entra ID tenant ID" maxLength:"256" example:"00000000-0000-0000-0000-000000000000"`
	Authority          string            `json:"authority,omitempty" yaml:"authority,omitempty" doc:"Azure AD authority URL" maxLength:"256" example:"https://login.microsoftonline.com"`
	DefaultScopes      []string          `json:"defaultScopes,omitempty" yaml:"defaultScopes,omitempty" doc:"Default OAuth scopes" maxItems:"20"`
	DefaultFlow        string            `json:"defaultFlow,omitempty" yaml:"defaultFlow,omitempty" doc:"Default interactive auth flow" maxLength:"32" example:"interactive"`
	FederatedTokenFile string            `json:"federatedTokenFile,omitempty" yaml:"federatedTokenFile,omitempty" doc:"Path to workload identity federation token file" maxLength:"1024" example:"/var/run/secrets/tokens/oidc-token"` //nolint:gosec // G101: file path, not a credential
	FederatedToken     string            `json:"federatedToken,omitempty" yaml:"federatedToken,omitempty" sensitive:"true" doc:"Federated token (redacted)" maxLength:"8192" example:"***REDACTED***"`                                 //nolint:gosec // G101: holds RedactedValue placeholder, never plaintext
	ClientSecret       string            `json:"clientSecret,omitempty" yaml:"clientSecret,omitempty" sensitive:"true" doc:"Client secret (redacted)" maxLength:"128" example:"***REDACTED***"`                                        //nolint:gosec // G101/G117: holds RedactedValue placeholder, never plaintext
}

// SanitizedGitHubAuth contains non-sensitive GitHub auth fields and redacted credential placeholders.
type SanitizedGitHubAuth struct {
	HTTPClient           *HTTPClientConfig                  `json:"httpClient,omitempty" yaml:"httpClient,omitempty" doc:"HTTP client overrides for GitHub"`
	ClientID             string                             `json:"clientId,omitempty" yaml:"clientId,omitempty" doc:"GitHub OAuth app client ID" maxLength:"256" example:"Iv1.abc123"`
	ClientSecret         string                             `json:"clientSecret,omitempty" yaml:"clientSecret,omitempty" sensitive:"true" doc:"GitHub OAuth app client secret (redacted)" maxLength:"64" example:"***REDACTED***"` //nolint:gosec // G117: holds RedactedValue placeholder, never plaintext
	Hostname             string                             `json:"hostname,omitempty" yaml:"hostname,omitempty" doc:"GitHub hostname" maxLength:"256" example:"github.com"`
	DefaultScopes        []string                           `json:"defaultScopes,omitempty" yaml:"defaultScopes,omitempty" doc:"Default OAuth scopes" maxItems:"20"`
	AppID                int64                              `json:"appId,omitempty" yaml:"appId,omitempty" doc:"GitHub App ID" maximum:"1000000000" example:"123456"`
	InstallationID       int64                              `json:"installationId,omitempty" yaml:"installationId,omitempty" doc:"GitHub App installation ID" maximum:"1000000000" example:"78901234"`
	PrivateKeyPath       string                             `json:"privateKeyPath,omitempty" yaml:"privateKeyPath,omitempty" sensitive:"true" doc:"Path to GitHub App private key file (redacted)" maxLength:"1024" example:"***REDACTED***"`
	PrivateKey           string                             `json:"privateKey,omitempty" yaml:"privateKey,omitempty" sensitive:"true" doc:"Inline GitHub App private key (redacted)" maxLength:"8192" example:"***REDACTED***"` //nolint:gosec // G101/G117: holds RedactedValue placeholder, never plaintext
	PrivateKeySecretName string                             `json:"privateKeySecretName,omitempty" yaml:"privateKeySecretName,omitempty" doc:"Secret store key for the GitHub App private key" maxLength:"255" example:"github-app-key"`
	ActiveProfile        string                             `json:"activeProfile,omitempty" yaml:"activeProfile,omitempty" doc:"Default auth profile" maxLength:"64" example:"work"`
	Profiles             map[string]*SanitizedGitHubProfile `json:"profiles,omitempty" yaml:"profiles,omitempty" doc:"Named auth profiles (credentials redacted)"`
}

// SanitizedGitHubProfile mirrors GitHubProfileConfig with credentials redacted.
type SanitizedGitHubProfile struct {
	HTTPClient           *HTTPClientConfig `json:"httpClient,omitempty" yaml:"httpClient,omitempty" doc:"HTTP client overrides for GitHub"`
	ClientID             string            `json:"clientId,omitempty" yaml:"clientId,omitempty" doc:"GitHub OAuth app client ID" maxLength:"256" example:"Iv1.abc123"`
	ClientSecret         string            `json:"clientSecret,omitempty" yaml:"clientSecret,omitempty" sensitive:"true" doc:"GitHub OAuth app client secret (redacted)" maxLength:"64" example:"***REDACTED***"` //nolint:gosec // G117: holds RedactedValue placeholder, never plaintext
	Hostname             string            `json:"hostname,omitempty" yaml:"hostname,omitempty" doc:"GitHub hostname" maxLength:"256" example:"github.com"`
	DefaultScopes        []string          `json:"defaultScopes,omitempty" yaml:"defaultScopes,omitempty" doc:"Default OAuth scopes" maxItems:"20"`
	AppID                int64             `json:"appId,omitempty" yaml:"appId,omitempty" doc:"GitHub App ID" maximum:"1000000000" example:"123456"`
	InstallationID       int64             `json:"installationId,omitempty" yaml:"installationId,omitempty" doc:"GitHub App installation ID" maximum:"1000000000" example:"78901234"`
	PrivateKeyPath       string            `json:"privateKeyPath,omitempty" yaml:"privateKeyPath,omitempty" sensitive:"true" doc:"Path to GitHub App private key file (redacted)" maxLength:"1024" example:"***REDACTED***"`
	PrivateKey           string            `json:"privateKey,omitempty" yaml:"privateKey,omitempty" sensitive:"true" doc:"Inline GitHub App private key (redacted)" maxLength:"8192" example:"***REDACTED***"` //nolint:gosec // G101/G117: holds RedactedValue placeholder, never plaintext
	PrivateKeySecretName string            `json:"privateKeySecretName,omitempty" yaml:"privateKeySecretName,omitempty" doc:"Secret store key for the GitHub App private key" maxLength:"255" example:"github-app-key"`
}

// SanitizedGCPAuth contains non-sensitive GCP auth fields and redacted credential placeholders.
type SanitizedGCPAuth struct {
	HTTPClient                *HTTPClientConfig               `json:"httpClient,omitempty" yaml:"httpClient,omitempty" doc:"HTTP client overrides for GCP"`
	ClientID                  string                          `json:"clientId,omitempty" yaml:"clientId,omitempty" doc:"GCP OAuth client ID" maxLength:"256" example:"123456789.apps.googleusercontent.com"`
	GCPClientCredential       string                          `json:"gcpClientCredential,omitempty" yaml:"gcpClientCredential,omitempty" sensitive:"true" doc:"GCP client credential (redacted)" maxLength:"1024" example:"***REDACTED***"`
	DefaultScopes             []string                        `json:"defaultScopes,omitempty" yaml:"defaultScopes,omitempty" doc:"Default OAuth scopes" maxItems:"20"`
	ImpersonateServiceAccount string                          `json:"impersonateServiceAccount,omitempty" yaml:"impersonateServiceAccount,omitempty" doc:"Service account to impersonate" maxLength:"512" example:"sa@project.iam.gserviceaccount.com"`
	Project                   string                          `json:"project,omitempty" yaml:"project,omitempty" doc:"GCP project ID" maxLength:"256" example:"my-gcp-project"`
	ServiceAccountKeyFile     string                          `json:"serviceAccountKeyFile,omitempty" yaml:"serviceAccountKeyFile,omitempty" sensitive:"true" doc:"Path to GCP service account key JSON file (redacted)" maxLength:"1024" example:"***REDACTED***"`
	ExternalAccountFile       string                          `json:"externalAccountFile,omitempty" yaml:"externalAccountFile,omitempty" doc:"Path to GCP workload identity federation config file" maxLength:"1024" example:"/etc/gcp/wif.json"`
	ActiveProfile             string                          `json:"activeProfile,omitempty" yaml:"activeProfile,omitempty" doc:"Default auth profile" maxLength:"64" example:"work"`
	Profiles                  map[string]*SanitizedGCPProfile `json:"profiles,omitempty" yaml:"profiles,omitempty" doc:"Named auth profiles (credentials redacted)"`
}

// SanitizedGCPProfile mirrors GCPProfileConfig with credentials redacted.
type SanitizedGCPProfile struct {
	HTTPClient                *HTTPClientConfig `json:"httpClient,omitempty" yaml:"httpClient,omitempty" doc:"HTTP client overrides for GCP"`
	ClientID                  string            `json:"clientId,omitempty" yaml:"clientId,omitempty" doc:"GCP OAuth client ID" maxLength:"256" example:"123456789.apps.googleusercontent.com"`
	ClientSecret              string            `json:"clientSecret,omitempty" yaml:"clientSecret,omitempty" sensitive:"true" doc:"OAuth 2.0 client secret (redacted)" maxLength:"255" example:"***REDACTED***"` //nolint:gosec // G117: holds RedactedValue placeholder, never plaintext
	DefaultScopes             []string          `json:"defaultScopes,omitempty" yaml:"defaultScopes,omitempty" doc:"Default OAuth scopes" maxItems:"20"`
	ImpersonateServiceAccount string            `json:"impersonateServiceAccount,omitempty" yaml:"impersonateServiceAccount,omitempty" doc:"Service account to impersonate" maxLength:"512" example:"sa@project.iam.gserviceaccount.com"`
	Project                   string            `json:"project,omitempty" yaml:"project,omitempty" doc:"GCP project ID" maxLength:"256" example:"my-gcp-project"`
	ServiceAccountKeyFile     string            `json:"serviceAccountKeyFile,omitempty" yaml:"serviceAccountKeyFile,omitempty" sensitive:"true" doc:"Path to GCP service account key JSON file (redacted)" maxLength:"1024" example:"***REDACTED***"`
	ExternalAccountFile       string            `json:"externalAccountFile,omitempty" yaml:"externalAccountFile,omitempty" doc:"Path to GCP workload identity federation config file" maxLength:"1024" example:"/etc/gcp/wif.json"`
}

// SanitizedCustomOAuth2 mirrors CustomOAuth2Config with sensitive credential
// fields redacted and the token-exchange request body dropped.
type SanitizedCustomOAuth2 struct {
	Name                      string                              `json:"name" yaml:"name" doc:"Handler name" maxLength:"64" example:"quay"`
	DisplayName               string                              `json:"displayName,omitempty" yaml:"displayName,omitempty" doc:"Human-readable display name" maxLength:"128"`
	AuthorizeURL              string                              `json:"authorizeURL,omitempty" yaml:"authorizeURL,omitempty" doc:"OAuth2 authorization endpoint" maxLength:"2048"`
	TokenURL                  string                              `json:"tokenURL,omitempty" yaml:"tokenURL,omitempty" doc:"OAuth2 token endpoint" maxLength:"2048"`
	DeviceAuthURL             string                              `json:"deviceAuthURL,omitempty" yaml:"deviceAuthURL,omitempty" doc:"OAuth2 device authorization endpoint" maxLength:"2048"`
	ClientID                  string                              `json:"clientID,omitempty" yaml:"clientID,omitempty" doc:"OAuth2 client ID" maxLength:"256" example:"my-app-client-id"`
	ClientSecret              string                              `json:"clientSecret,omitempty" yaml:"clientSecret,omitempty" sensitive:"true" doc:"OAuth2 client secret (redacted)" maxLength:"4096" example:"[REDACTED]"`                           //nolint:gosec // G117: holds RedactedValue placeholder, never plaintext
	FederatedToken            string                              `json:"federatedToken,omitempty" yaml:"federatedToken,omitempty" sensitive:"true" doc:"Federated token reference (redacted)" maxLength:"4096" example:"[REDACTED]"`                  //nolint:gosec // G101: holds RedactedValue placeholder
	FederatedTokenFile        string                              `json:"federatedTokenFile,omitempty" yaml:"federatedTokenFile,omitempty" doc:"Path to projected federated token file" maxLength:"4096" example:"/var/run/secrets/tokens/oidc-token"` //nolint:gosec // G101: file path, not credential
	Audience                  string                              `json:"audience,omitempty" yaml:"audience,omitempty" doc:"Target audience for workload identity" maxLength:"1024" example:"api://my-target-service"`
	WorkloadIdentityGrantType string                              `json:"workloadIdentityGrantType,omitempty" yaml:"workloadIdentityGrantType,omitempty" doc:"Workload identity grant type" maxLength:"32" enum:"client_credentials,token_exchange" example:"client_credentials"`
	SubjectTokenType          string                              `json:"subjectTokenType,omitempty" yaml:"subjectTokenType,omitempty" doc:"RFC 8693 subject token type" maxLength:"256" example:"urn:ietf:params:oauth:token-type:jwt"`
	Token                     string                              `json:"token,omitempty" yaml:"token,omitempty" sensitive:"true" doc:"Static bearer token reference (redacted)" maxLength:"4096" example:"[REDACTED]"` //nolint:gosec // G101: holds RedactedValue placeholder
	Username                  string                              `json:"username,omitempty" yaml:"username,omitempty" doc:"Static/robot username" maxLength:"4096" example:"myorg+ci_robot"`
	Scopes                    []string                            `json:"scopes,omitempty" yaml:"scopes,omitempty" doc:"Default OAuth scopes" maxItems:"20"`
	DefaultFlow               string                              `json:"defaultFlow,omitempty" yaml:"defaultFlow,omitempty" doc:"Default OAuth2 flow" maxLength:"32" enum:"interactive,device_code,client_credentials,workload_identity,pat" example:"interactive"`
	CallbackPort              int                                 `json:"callbackPort,omitempty" yaml:"callbackPort,omitempty" doc:"Local callback port"`
	CallbackPath              string                              `json:"callbackPath,omitempty" yaml:"callbackPath,omitempty" doc:"Callback path" maxLength:"256"`
	CallbackHost              string                              `json:"callbackHost,omitempty" yaml:"callbackHost,omitempty" doc:"Callback host" maxLength:"253"`
	DeviceCodePollInterval    int                                 `json:"deviceCodePollInterval,omitempty" yaml:"deviceCodePollInterval,omitempty" doc:"Device code poll interval"`
	DisablePKCE               bool                                `json:"disablePKCE,omitempty" yaml:"disablePKCE,omitempty" doc:"Disable PKCE"`
	DisableState              bool                                `json:"disableState,omitempty" yaml:"disableState,omitempty" doc:"Disable OAuth2 state validation (implicit grant only)"`
	ResponseType              string                              `json:"responseType,omitempty" yaml:"responseType,omitempty" doc:"OAuth2 response type" maxLength:"16"`
	VerifyURL                 string                              `json:"verifyURL,omitempty" yaml:"verifyURL,omitempty" doc:"Token verification endpoint" maxLength:"2048"`
	IdentityFields            *IdentityFieldMapping               `json:"identityFields,omitempty" yaml:"identityFields,omitempty" doc:"Field mapping from verify response to identity claims"`
	Registry                  string                              `json:"registry,omitempty" yaml:"registry,omitempty" doc:"OCI registry host" maxLength:"253"`
	RegistryUsername          string                              `json:"registryUsername,omitempty" yaml:"registryUsername,omitempty" doc:"Registry username" maxLength:"256"`
	GitHost                   string                              `json:"gitHost,omitempty" yaml:"gitHost,omitempty" doc:"Git HTTPS host" maxLength:"253"`
	GitUsername               string                              `json:"gitUsername,omitempty" yaml:"gitUsername,omitempty" doc:"Git HTTPS username" maxLength:"256"`
	TokenExchange             *SanitizedTokenExchange             `json:"tokenExchange,omitempty" yaml:"tokenExchange,omitempty" doc:"Token exchange configuration (request body redacted)"`
	DynamicClientRegistration *SanitizedDynamicClientRegistration `json:"dynamicClientRegistration,omitempty" yaml:"dynamicClientRegistration,omitempty" doc:"RFC 7591 Dynamic Client Registration configuration (initial access token redacted)"`
}

// SanitizedTokenExchange mirrors TokenExchangeConfig with the request body
// dropped -- it is a Go template that can render credentials into the wire
// request.
type SanitizedTokenExchange struct {
	URL              string `json:"url" yaml:"url" doc:"API endpoint to derive a secondary credential" maxLength:"2048"`
	Method           string `json:"method,omitempty" yaml:"method,omitempty" doc:"HTTP method" maxLength:"10"`
	TokenJSONPath    string `json:"tokenJSONPath" yaml:"tokenJSONPath" doc:"JSON path to the derived token" maxLength:"256"`
	UsernameJSONPath string `json:"usernameJSONPath,omitempty" yaml:"usernameJSONPath,omitempty" doc:"JSON path to username" maxLength:"256"`
}

// SanitizedDynamicClientRegistration mirrors DynamicClientRegistrationConfig
// with the initial access token redacted -- it is a bearer credential used to
// authorize the registration request.
type SanitizedDynamicClientRegistration struct {
	RegistrationEndpoint string         `json:"registrationEndpoint,omitempty" yaml:"registrationEndpoint,omitempty" doc:"RFC 7591 Dynamic Client Registration endpoint" maxLength:"2048" example:"https://idp.example.com/register"`
	InitialAccessToken   string         `json:"initialAccessToken,omitempty" yaml:"initialAccessToken,omitempty" sensitive:"true" doc:"Initial access token (redacted)" maxLength:"4096" example:"[REDACTED]"` //nolint:gosec // G101: holds RedactedValue placeholder
	ClientMetadata       map[string]any `json:"clientMetadata,omitempty" yaml:"clientMetadata,omitempty" doc:"Client metadata for dynamic registration"`
}

// SanitizedAuthHandler mirrors HandlerConfig but drops the opaque plugin
// Settings and Profiles maps (arbitrary shape, could hold secrets) and redacts
// any resolver-source Headers values.
type SanitizedAuthHandler struct {
	Hostname                   *SanitizedHostnameConfig `json:"hostname,omitempty" yaml:"hostname,omitempty" doc:"Host-side hostname alias/endpoint resolution"`
	Plugin                     *HandlerPluginConfig     `json:"plugin,omitempty" yaml:"plugin,omitempty" doc:"Catalog pin for a third-party auth handler plugin"`
	TrustedVerificationDomains []string                 `json:"trustedVerificationDomains,omitempty" yaml:"trustedVerificationDomains,omitempty" doc:"Per-handler trusted device-code verification domains" maxItems:"50"`
	ActiveProfile              string                   `json:"activeProfile,omitempty" yaml:"activeProfile,omitempty" doc:"Default auth profile" maxLength:"64" example:"work" pattern:"^[a-zA-Z0-9][a-zA-Z0-9_-]*$" patternDescription:"ASCII alphanumeric characters, hyphens, or underscores, starting with an alphanumeric character"`
}

// SanitizedHostnameConfig mirrors HostnameConfig with resolver source headers
// redacted.
type SanitizedHostnameConfig struct {
	Aliases  map[string]string                `json:"aliases,omitempty" yaml:"aliases,omitempty" doc:"Static map of hostname selector to concrete endpoint URL"`
	Resolver *SanitizedHostnameResolverConfig `json:"resolver,omitempty" yaml:"resolver,omitempty" doc:"Dynamic hostname inventory resolver"`
}

// SanitizedHostnameResolverConfig mirrors HostnameResolverConfig.
type SanitizedHostnameResolverConfig struct {
	Source    SanitizedHostnameResolverSource `json:"source,omitempty" yaml:"source,omitempty" doc:"Where to fetch the hostname inventory"`
	Transform string                          `json:"transform,omitempty" yaml:"transform,omitempty" doc:"CEL normalization expression" maxLength:"8192"`
	TTL       string                          `json:"ttl,omitempty" yaml:"ttl,omitempty" doc:"Cache duration" maxLength:"32"`
}

// SanitizedHostnameResolverSource mirrors HostnameResolverSource with the
// arbitrary Headers map values redacted -- they can carry bearer tokens.
type SanitizedHostnameResolverSource struct {
	URL          string            `json:"url,omitempty" yaml:"url,omitempty" doc:"Inventory endpoint URL" maxLength:"2048"`
	AuthProvider string            `json:"authProvider,omitempty" yaml:"authProvider,omitempty" doc:"Auth handler name" maxLength:"64"`
	AuthScope    string            `json:"authScope,omitempty" yaml:"authScope,omitempty" doc:"OAuth scope" maxLength:"1024"`
	Headers      map[string]string `json:"headers,omitempty" yaml:"headers,omitempty" sensitiveMapValues:"true" doc:"Additional static request headers (values redacted)"`
}

// SanitizedKubeConfig mirrors KubeConfig.
type SanitizedKubeConfig struct {
	Clusters SanitizedClusterResolutionConfig `json:"clusters,omitempty" yaml:"clusters,omitempty" doc:"Cluster name resolution"`
}

// SanitizedClusterResolutionConfig mirrors ClusterResolutionConfig with the
// dynamic resolver's Headers redacted. Static Aliases are preserved verbatim:
// their fields (Server URL, DefaultHandler, AuthType, OIDCAudience, CAData,
// ConsoleURL, InsecureSkipTLS) are cluster identifiers, not credentials.
type SanitizedClusterResolutionConfig struct {
	Aliases  map[string]ClusterAlias          `json:"aliases,omitempty" yaml:"aliases,omitempty" doc:"Static map of cluster selector to connection details"`
	Resolver *SanitizedHostnameResolverConfig `json:"resolver,omitempty" yaml:"resolver,omitempty" doc:"Dynamic cluster inventory resolver"`
}

// SanitizedAPIServer mirrors APIServerConfig with the TLS private key path
// redacted and the opaque APIAuthConfig.Handlers plugin map redacted.
// Everything else is a raw copy -- no other APIServerConfig field is
// secret-bearing.
type SanitizedAPIServer struct {
	Host             string                  `json:"host,omitempty" yaml:"host,omitempty" doc:"Bind host" maxLength:"253"`
	Port             int                     `json:"port,omitempty" yaml:"port,omitempty" doc:"Listen port"`
	APIVersion       string                  `json:"apiVersion,omitempty" yaml:"apiVersion,omitempty" doc:"API version prefix" maxLength:"10"`
	ShutdownTimeout  string                  `json:"shutdownTimeout,omitempty" yaml:"shutdownTimeout,omitempty" doc:"Graceful shutdown timeout" maxLength:"20"`
	RequestTimeout   string                  `json:"requestTimeout,omitempty" yaml:"requestTimeout,omitempty" doc:"Default request timeout" maxLength:"20"`
	IdleTimeout      string                  `json:"idleTimeout,omitempty" yaml:"idleTimeout,omitempty" doc:"Keep-alive idle connection timeout" maxLength:"20"`
	MaxHeaderBytes   int                     `json:"maxHeaderBytes,omitempty" yaml:"maxHeaderBytes,omitempty" doc:"Maximum size of request headers in bytes"`
	AllowedHosts     []string                `json:"allowedHosts,omitempty" yaml:"allowedHosts,omitempty" doc:"Host header values this server will answer to" maxItems:"50"`
	BodyReadTimeout  string                  `json:"bodyReadTimeout,omitempty" yaml:"bodyReadTimeout,omitempty" doc:"Body read timeout" maxLength:"20"`
	MaxRequestSize   int64                   `json:"maxRequestSize,omitempty" yaml:"maxRequestSize,omitempty" doc:"Max request body size"`
	TLS              SanitizedAPITLSConfig   `json:"tls,omitempty" yaml:"tls,omitempty" doc:"TLS configuration (key path redacted)"`
	CORS             APICORSConfig           `json:"cors,omitempty" yaml:"cors,omitempty" doc:"CORS configuration"`
	RateLimit        APIRateLimitConfig      `json:"rateLimit,omitempty" yaml:"rateLimit,omitempty" doc:"Rate limiting configuration"`
	Auth             SanitizedAPIAuthConfig  `json:"auth,omitempty" yaml:"auth,omitempty" doc:"Authentication configuration (opaque handler settings redacted)"`
	Compression      APICompressionConfig    `json:"compression,omitempty" yaml:"compression,omitempty" doc:"Response compression configuration"`
	OpenAPI          APIOpenAPIConfig        `json:"openAPI,omitempty" yaml:"openAPI,omitempty" doc:"OpenAPI specification configuration"`
	Profiler         APIProfilerConfig       `json:"profiler,omitempty" yaml:"profiler,omitempty" doc:"Profiler configuration"`
	Audit            APIAuditConfig          `json:"audit,omitempty" yaml:"audit,omitempty" doc:"Audit logging configuration"`
	Tracing          APITracingConfig        `json:"tracing,omitempty" yaml:"tracing,omitempty" doc:"Tracing configuration"`
	MaxConcurrent    int                     `json:"maxConcurrent,omitempty" yaml:"maxConcurrent,omitempty" doc:"Max concurrent requests"`
	Plugins          APIPluginConfig         `json:"plugins,omitempty" yaml:"plugins,omitempty" doc:"Plugin security configuration"`
	Sandbox          APISandboxConfig        `json:"sandbox,omitempty" yaml:"sandbox,omitempty" doc:"Execution sandboxing configuration"`
	RequestContext   APIRequestContextConfig `json:"requestContext,omitempty" yaml:"requestContext,omitempty" doc:"Sanitized inbound request metadata (__request) configuration"`
	TokenPassThrough *TokenPassThroughConfig `json:"tokenPassThrough,omitempty" yaml:"tokenPassThrough,omitempty" doc:"Token pass-through configuration"`
}

// SanitizedAPITLSConfig mirrors APITLSConfig with the private key path
// redacted. The cert path is preserved -- it points at a public artifact.
type SanitizedAPITLSConfig struct {
	Enabled bool   `json:"enabled,omitempty" yaml:"enabled,omitempty" doc:"Enable TLS"`
	Cert    string `json:"cert,omitempty" yaml:"cert,omitempty" doc:"Path to TLS certificate file" maxLength:"4096"`
	Key     string `json:"key,omitempty" yaml:"key,omitempty" sensitive:"true" doc:"Path to TLS private key file (redacted)" maxLength:"4096"`
}

// SanitizedAPIAuthConfig mirrors APIAuthConfig with the opaque Handlers plugin
// map values redacted -- shape is defined by third-party plugins and may
// carry credentials.
type SanitizedAPIAuthConfig struct {
	AzureOIDC APIAzureOIDCConfig `json:"azureOIDC,omitempty" yaml:"azureOIDC,omitempty" doc:"Azure AD OIDC configuration"`
	Handlers  map[string]string  `json:"handlers,omitempty" yaml:"handlers,omitempty" sensitiveMapValues:"true" doc:"Auth handler plugin settings keyed by handler name (values redacted)"`
}

// SanitizeConfig creates a sanitized copy of the config with sensitive values
// redacted. It is a fail-closed allowlist: only explicitly-copied fields make
// it into the result. Add a new field to the sanitized types AND to this
// function when extending Config with a new section.
func SanitizeConfig(cfg *Config) SanitizedConfig {
	s := SanitizedConfig{
		Version:    cfg.Version,
		Settings:   cfg.Settings,
		Logging:    cfg.Logging,
		Telemetry:  sanitizeTelemetry(cfg.Telemetry),
		HTTPClient: *cloneHTTPClientConfig(&cfg.HTTPClient),
		CEL:        cfg.CEL,
		GoTemplate: cfg.GoTemplate,
		Resolver:   cfg.Resolver,
		Action:     cfg.Action,
		Build:      cfg.Build,
		APIServer:  sanitizeAPIServer(cfg.APIServer),
		Discovery: DiscoveryConfig{
			ActionFiles:         slices.Clone(cfg.Discovery.ActionFiles),
			AdditionalFileNames: slices.Clone(cfg.Discovery.AdditionalFileNames),
		},
		Plugins: cfg.Plugins,
		Providers: ProvidersPolicyConfig{
			Allowed:         slices.Clone(cfg.Providers.Allowed),
			Denied:          slices.Clone(cfg.Providers.Denied),
			AllowedCatalogs: slices.Clone(cfg.Providers.AllowedCatalogs),
			AllowExternal:   cloneBoolPtr(cfg.Providers.AllowExternal),
		},
		Kube: sanitizeKube(cfg.Kube),
	}

	// Sanitize catalogs
	s.Catalogs = make([]SanitizedCatalog, 0, len(cfg.Catalogs))
	for _, cat := range cfg.Catalogs {
		sc := SanitizedCatalog{
			Name:              cat.Name,
			Type:              cat.Type,
			Path:              cat.Path,
			URL:               cat.URL,
			Insecure:          cat.Insecure,
			AuthProvider:      cat.AuthProvider,
			AuthScope:         cat.AuthScope,
			DiscoveryStrategy: cat.DiscoveryStrategy,
			ArtifactKinds:     slices.Clone(cat.ArtifactKinds),
			Metadata:          maps.Clone(cat.Metadata),
			HTTPClient:        cloneHTTPClientConfig(cat.HTTPClient),
		}
		if cat.Auth != nil {
			sc.Auth = &SanitizedCatAuth{
				Type:        cat.Auth.Type,
				TokenEnvVar: cat.Auth.TokenEnvVar,
			}
		}
		s.Catalogs = append(s.Catalogs, sc)
	}

	// Sanitize auth -- redact secrets
	s.Auth.Browser = cfg.Auth.Browser
	s.Auth.HTTPClient = cloneHTTPClientConfig(cfg.Auth.HTTPClient)
	s.Auth.TrustedVerificationDomains = slices.Clone(cfg.Auth.TrustedVerificationDomains)
	if cfg.Auth.Entra != nil {
		s.Auth.Entra = sanitizeEntraAuth(cfg.Auth.Entra)
	}
	if cfg.Auth.GitHub != nil {
		s.Auth.GitHub = sanitizeGitHubAuth(cfg.Auth.GitHub)
	}
	if cfg.Auth.GCP != nil {
		s.Auth.GCP = sanitizeGCPAuth(cfg.Auth.GCP)
	}
	if len(cfg.Auth.CustomOAuth2) > 0 {
		s.Auth.CustomOAuth2 = make([]SanitizedCustomOAuth2, 0, len(cfg.Auth.CustomOAuth2))
		for _, oc := range cfg.Auth.CustomOAuth2 {
			s.Auth.CustomOAuth2 = append(s.Auth.CustomOAuth2, SanitizeCustomOAuth2(oc))
		}
	}
	if cfg.Auth.Git != nil {
		s.Auth.Git = &GitAuthConfig{
			AllowInsecureHTTP: cfg.Auth.Git.AllowInsecureHTTP,
			Rules:             slices.Clone(cfg.Auth.Git.Rules),
		}
	}
	if len(cfg.Auth.Handlers) > 0 {
		s.Auth.Handlers = make(map[string]SanitizedAuthHandler, len(cfg.Auth.Handlers))
		for name, h := range cfg.Auth.Handlers {
			s.Auth.Handlers[name] = sanitizeAuthHandler(h)
		}
	}

	return s
}

// SanitizeCustomOAuth2 copies non-sensitive fields from a CustomOAuth2Config,
// redacts credential-bearing fields, and drops any templated request body.
func SanitizeCustomOAuth2(oc CustomOAuth2Config) SanitizedCustomOAuth2 {
	out := SanitizedCustomOAuth2{
		Name:                      oc.Name,
		DisplayName:               oc.DisplayName,
		AuthorizeURL:              oc.AuthorizeURL,
		TokenURL:                  oc.TokenURL,
		DeviceAuthURL:             oc.DeviceAuthURL,
		ClientID:                  oc.ClientID,
		FederatedTokenFile:        oc.FederatedTokenFile,
		Audience:                  oc.Audience,
		WorkloadIdentityGrantType: oc.WorkloadIdentityGrantType,
		SubjectTokenType:          oc.SubjectTokenType,
		Username:                  oc.Username,
		Scopes:                    oc.Scopes,
		DefaultFlow:               oc.DefaultFlow,
		CallbackPort:              oc.CallbackPort,
		CallbackPath:              oc.CallbackPath,
		CallbackHost:              oc.CallbackHost,
		DeviceCodePollInterval:    oc.DeviceCodePollInterval,
		DisablePKCE:               oc.DisablePKCE,
		DisableState:              oc.DisableState,
		ResponseType:              oc.ResponseType,
		VerifyURL:                 oc.VerifyURL,
		IdentityFields:            oc.IdentityFields,
		Registry:                  oc.Registry,
		RegistryUsername:          oc.RegistryUsername,
		GitHost:                   oc.GitHost,
		GitUsername:               oc.GitUsername,
	}
	if oc.ClientSecret != "" {
		out.ClientSecret = RedactedValue
	}
	if oc.FederatedToken != "" {
		out.FederatedToken = RedactedValue
	}
	if oc.Token != "" {
		out.Token = RedactedValue
	}
	if IsSecretRef(oc.Username) {
		out.Username = RedactedValue
	}
	if oc.TokenExchange != nil {
		out.TokenExchange = &SanitizedTokenExchange{
			URL:              oc.TokenExchange.URL,
			Method:           oc.TokenExchange.Method,
			TokenJSONPath:    oc.TokenExchange.TokenJSONPath,
			UsernameJSONPath: oc.TokenExchange.UsernameJSONPath,
		}
	}
	if oc.DynamicClientRegistration != nil {
		sdcr := &SanitizedDynamicClientRegistration{
			RegistrationEndpoint: oc.DynamicClientRegistration.RegistrationEndpoint,
			ClientMetadata:       oc.DynamicClientRegistration.ClientMetadata,
		}
		if oc.DynamicClientRegistration.InitialAccessToken != "" {
			sdcr.InitialAccessToken = RedactedValue
		}
		out.DynamicClientRegistration = sdcr
	}
	return out
}

// sanitizeAuthHandler drops the opaque plugin Settings and Profiles maps and
// redacts any resolver-source header values on the host-consumed Hostname block.
func sanitizeAuthHandler(h HandlerConfig) SanitizedAuthHandler {
	out := SanitizedAuthHandler{
		Plugin:                     h.Plugin,
		TrustedVerificationDomains: h.TrustedVerificationDomains,
		ActiveProfile:              h.ActiveProfile,
	}
	if h.Hostname != nil {
		out.Hostname = sanitizeHostnameConfig(h.Hostname)
	}
	return out
}

// sanitizeHostnameConfig preserves the static aliases (endpoints, useful for
// verification) and delegates resolver sanitization.
func sanitizeHostnameConfig(h *HostnameConfig) *SanitizedHostnameConfig {
	out := &SanitizedHostnameConfig{Aliases: h.Aliases}
	if h.Resolver != nil {
		sr := sanitizeHostnameResolverConfig(*h.Resolver)
		out.Resolver = &sr
	}
	return out
}

// sanitizeHostnameResolverConfig redacts the source's Headers map values --
// they can carry Authorization bearer tokens.
func sanitizeHostnameResolverConfig(r HostnameResolverConfig) SanitizedHostnameResolverConfig {
	src := SanitizedHostnameResolverSource{
		URL:          r.Source.URL,
		AuthProvider: r.Source.AuthProvider,
		AuthScope:    r.Source.AuthScope,
	}
	if len(r.Source.Headers) > 0 {
		src.Headers = make(map[string]string, len(r.Source.Headers))
		for k := range r.Source.Headers {
			src.Headers[k] = RedactedValue
		}
	}
	return SanitizedHostnameResolverConfig{
		Source:    src,
		Transform: r.Transform,
		TTL:       r.TTL,
	}
}

// sanitizeKube reuses the hostname-resolver sanitizer for the shared inventory
// contract. Static ClusterAlias entries are preserved verbatim: their fields
// are cluster identifiers (API URL, handler name, audience, CA bundle path,
// console URL, TLS skip flag), not credentials.
func sanitizeKube(k KubeConfig) SanitizedKubeConfig {
	out := SanitizedKubeConfig{
		Clusters: SanitizedClusterResolutionConfig{
			Aliases: k.Clusters.Aliases,
		},
	}
	if k.Clusters.Resolver != nil {
		sr := sanitizeHostnameResolverConfig(*k.Clusters.Resolver)
		out.Clusters.Resolver = &sr
	}
	return out
}

// sanitizeAPIServer fixes a pre-existing raw-copy bug: APIServerConfig was
// previously assigned unchanged into SanitizedConfig, leaking TLS.Key paths
// and the opaque APIAuthConfig.Handlers plugin map. Everything except those
// two fields is a straight copy.
func sanitizeAPIServer(api APIServerConfig) SanitizedAPIServer {
	out := SanitizedAPIServer{
		Host:            api.Host,
		Port:            api.Port,
		APIVersion:      api.APIVersion,
		ShutdownTimeout: api.ShutdownTimeout,
		RequestTimeout:  api.RequestTimeout,
		IdleTimeout:     api.IdleTimeout,
		MaxHeaderBytes:  api.MaxHeaderBytes,
		AllowedHosts:    api.AllowedHosts,
		BodyReadTimeout: api.BodyReadTimeout,
		MaxRequestSize:  api.MaxRequestSize,
		TLS: SanitizedAPITLSConfig{
			Enabled: api.TLS.Enabled,
			Cert:    api.TLS.Cert,
		},
		CORS:      api.CORS,
		RateLimit: api.RateLimit,
		Auth: SanitizedAPIAuthConfig{
			AzureOIDC: api.Auth.AzureOIDC,
		},
		Compression:   api.Compression,
		OpenAPI:       api.OpenAPI,
		Profiler:      api.Profiler,
		Audit:         api.Audit,
		Tracing:       api.Tracing,
		MaxConcurrent: api.MaxConcurrent,
		Plugins: APIPluginConfig{
			AllowExternal:    api.Plugins.AllowExternal,
			AllowedPlugins:   slices.Clone(api.Plugins.AllowedPlugins),
			DeniedPlugins:    slices.Clone(api.Plugins.DeniedPlugins),
			AllowedCatalogs:  slices.Clone(api.Plugins.AllowedCatalogs),
			DisableDiskCache: api.Plugins.DisableDiskCache,
			DiskCacheMaxSize: api.Plugins.DiskCacheMaxSize,
		},
		Sandbox: APISandboxConfig{
			AllowedEnvPrefixes:   slices.Clone(api.Sandbox.AllowedEnvPrefixes),
			AllowedUpstreamHosts: slices.Clone(api.Sandbox.AllowedUpstreamHosts),
		},
		RequestContext: APIRequestContextConfig{
			AllowedHeaders: slices.Clone(api.RequestContext.AllowedHeaders),
			IncludePII:     api.RequestContext.IncludePII,
			TrustProxy:     api.RequestContext.TrustProxy,
		},
		TokenPassThrough: api.TokenPassThrough,
	}
	if api.TLS.Key != "" {
		out.TLS.Key = RedactedValue
	}
	if len(api.Auth.Handlers) > 0 {
		out.Auth.Handlers = make(map[string]string, len(api.Auth.Handlers))
		for name := range api.Auth.Handlers {
			out.Auth.Handlers[name] = RedactedValue
		}
	}
	return out
}

// sanitizeTelemetry preserves all non-sensitive telemetry fields and redacts
// static OTLP header values.
func sanitizeTelemetry(t TelemetryConfig) SanitizedTelemetryConfig {
	var enabled *bool
	if t.Enabled != nil {
		v := *t.Enabled
		enabled = &v
	}
	out := SanitizedTelemetryConfig{
		Enabled:         enabled,
		Endpoint:        t.Endpoint,
		Protocol:        t.Protocol,
		Insecure:        t.Insecure,
		ServiceName:     t.ServiceName,
		SamplerType:     t.SamplerType,
		SamplerArg:      t.SamplerArg,
		CAFile:          t.CAFile,
		CACert:          t.CACert,
		AuthProvider:    t.AuthProvider,
		AuthScope:       t.AuthScope,
		ShutdownTimeout: t.ShutdownTimeout,
	}
	if len(t.Headers) > 0 {
		out.Headers = make(map[string]string, len(t.Headers))
		for k := range t.Headers {
			out.Headers[k] = RedactedValue
		}
	}
	return out
}

func cloneHTTPClientConfig(in *HTTPClientConfig) *HTTPClientConfig {
	if in == nil {
		return nil
	}
	cp := *in
	if in.AllowedPrivateCIDRs != nil {
		cidrs := slices.Clone(*in.AllowedPrivateCIDRs)
		cp.AllowedPrivateCIDRs = &cidrs
	}
	return &cp
}

func cloneBoolPtr(in *bool) *bool {
	if in == nil {
		return nil
	}
	v := *in
	return &v
}

func sanitizeEntraAuth(in *EntraAuthConfig) *SanitizedEntraAuth {
	out := &SanitizedEntraAuth{
		HTTPClient:         cloneHTTPClientConfig(in.HTTPClient),
		ClientID:           in.ClientID,
		TenantID:           in.TenantID,
		Authority:          in.Authority,
		DefaultScopes:      slices.Clone(in.DefaultScopes),
		DefaultFlow:        in.DefaultFlow,
		FederatedTokenFile: in.FederatedTokenFile,
		ActiveProfile:      in.ActiveProfile,
	}
	if in.FederatedToken != "" {
		out.FederatedToken = RedactedValue
	}
	if in.ClientSecret != "" {
		out.ClientSecret = RedactedValue
	}
	if len(in.Profiles) > 0 {
		out.Profiles = make(map[string]*SanitizedEntraProfile, len(in.Profiles))
		for name, p := range in.Profiles {
			if p == nil {
				out.Profiles[name] = &SanitizedEntraProfile{}
				continue
			}
			sp := &SanitizedEntraProfile{
				HTTPClient:         cloneHTTPClientConfig(p.HTTPClient),
				ClientID:           p.ClientID,
				TenantID:           p.TenantID,
				Authority:          p.Authority,
				DefaultScopes:      slices.Clone(p.DefaultScopes),
				DefaultFlow:        p.DefaultFlow,
				FederatedTokenFile: p.FederatedTokenFile,
			}
			if p.FederatedToken != "" {
				sp.FederatedToken = RedactedValue
			}
			if p.ClientSecret != "" {
				sp.ClientSecret = RedactedValue
			}
			out.Profiles[name] = sp
		}
	}
	return out
}

func sanitizeGitHubAuth(in *GitHubAuthConfig) *SanitizedGitHubAuth {
	out := &SanitizedGitHubAuth{
		HTTPClient:           cloneHTTPClientConfig(in.HTTPClient),
		ClientID:             in.ClientID,
		Hostname:             in.Hostname,
		DefaultScopes:        slices.Clone(in.DefaultScopes),
		AppID:                in.AppID,
		InstallationID:       in.InstallationID,
		PrivateKeySecretName: in.PrivateKeySecretName,
		ActiveProfile:        in.ActiveProfile,
	}
	if in.ClientSecret != "" {
		out.ClientSecret = RedactedValue
	}
	if in.PrivateKeyPath != "" {
		out.PrivateKeyPath = RedactedValue
	}
	if in.PrivateKey != "" {
		out.PrivateKey = RedactedValue
	}
	if len(in.Profiles) > 0 {
		out.Profiles = make(map[string]*SanitizedGitHubProfile, len(in.Profiles))
		for name, p := range in.Profiles {
			if p == nil {
				out.Profiles[name] = &SanitizedGitHubProfile{}
				continue
			}
			sp := &SanitizedGitHubProfile{
				HTTPClient:           cloneHTTPClientConfig(p.HTTPClient),
				ClientID:             p.ClientID,
				Hostname:             p.Hostname,
				DefaultScopes:        slices.Clone(p.DefaultScopes),
				AppID:                p.AppID,
				InstallationID:       p.InstallationID,
				PrivateKeySecretName: p.PrivateKeySecretName,
			}
			if p.ClientSecret != "" {
				sp.ClientSecret = RedactedValue
			}
			if p.PrivateKeyPath != "" {
				sp.PrivateKeyPath = RedactedValue
			}
			if p.PrivateKey != "" {
				sp.PrivateKey = RedactedValue
			}
			out.Profiles[name] = sp
		}
	}
	return out
}

func sanitizeGCPAuth(in *GCPAuthConfig) *SanitizedGCPAuth {
	out := &SanitizedGCPAuth{
		HTTPClient:                cloneHTTPClientConfig(in.HTTPClient),
		ClientID:                  in.ClientID,
		DefaultScopes:             slices.Clone(in.DefaultScopes),
		ImpersonateServiceAccount: in.ImpersonateServiceAccount,
		Project:                   in.Project,
		ExternalAccountFile:       in.ExternalAccountFile,
		ActiveProfile:             in.ActiveProfile,
	}
	if in.ClientSecret != "" {
		out.GCPClientCredential = RedactedValue
	}
	if in.ServiceAccountKeyFile != "" {
		out.ServiceAccountKeyFile = RedactedValue
	}
	if len(in.Profiles) > 0 {
		out.Profiles = make(map[string]*SanitizedGCPProfile, len(in.Profiles))
		for name, p := range in.Profiles {
			if p == nil {
				out.Profiles[name] = &SanitizedGCPProfile{}
				continue
			}
			sp := &SanitizedGCPProfile{
				HTTPClient:                cloneHTTPClientConfig(p.HTTPClient),
				ClientID:                  p.ClientID,
				DefaultScopes:             slices.Clone(p.DefaultScopes),
				ImpersonateServiceAccount: p.ImpersonateServiceAccount,
				Project:                   p.Project,
				ExternalAccountFile:       p.ExternalAccountFile,
			}
			if p.ClientSecret != "" {
				sp.ClientSecret = RedactedValue
			}
			if p.ServiceAccountKeyFile != "" {
				sp.ServiceAccountKeyFile = RedactedValue
			}
			out.Profiles[name] = sp
		}
	}
	return out
}

// LookupSanitizedValue resolves dottedKey against the fail-closed SanitizedConfig
// struct graph without JSON round-tripping, preserving zero-valued safe fields
// (such as false booleans, 0 numbers, and empty strings) while returning
// (nil, false) for any field excluded from the sanitized allowlist.
func LookupSanitizedValue(cfg *Config, dottedKey string) (any, bool) {
	if cfg == nil {
		return nil, false
	}
	trimmed := strings.TrimSpace(dottedKey)
	if trimmed == "" {
		return nil, false
	}
	parts := strings.Split(trimmed, ".")
	sanitized := SanitizeConfig(cfg)
	return lookupSanitizedReflect(reflect.ValueOf(sanitized), parts)
}

func lookupSanitizedReflect(v reflect.Value, parts []string) (any, bool) {
	if !v.IsValid() {
		return nil, false
	}
	if len(parts) == 0 {
		for v.Kind() == reflect.Interface {
			if v.IsNil() {
				return nil, false
			}
			v = v.Elem()
		}
		if v.Kind() == reflect.Pointer {
			if v.IsNil() {
				if v.Type().Elem().Kind() == reflect.Struct {
					return reflect.Zero(v.Type().Elem()).Interface(), true
				}
				return nil, false
			}
			return v.Interface(), true
		}
		if v.Kind() == reflect.Map && v.IsNil() {
			return reflect.MakeMap(v.Type()).Interface(), true
		}
		if v.Kind() == reflect.Slice && v.IsNil() {
			return reflect.MakeSlice(v.Type(), 0, 0).Interface(), true
		}
		return v.Interface(), true
	}

	for v.Kind() == reflect.Interface || v.Kind() == reflect.Pointer {
		if v.IsNil() {
			if v.Kind() == reflect.Pointer && v.Type().Elem().Kind() == reflect.Struct {
				v = reflect.Zero(v.Type().Elem())
				break
			}
			return nil, false
		}
		v = v.Elem()
	}

	head, rest := parts[0], parts[1:]
	if v.Kind() == reflect.Struct {
		idx, sf, ok := findSanitizedStructField(v.Type(), head)
		if !ok {
			return nil, false
		}
		if sf.Tag.Get("sensitive") == "true" {
			if len(rest) == 0 {
				return RedactedValue, true
			}
			return nil, false
		}
		if sf.Tag.Get("sensitiveMapValues") == "true" && len(rest) > 0 {
			return RedactedValue, true
		}
		return lookupSanitizedReflect(v.Field(idx), rest)
	}
	if v.Kind() == reflect.Map {
		if v.IsNil() || v.Type().Key().Kind() != reflect.String {
			return nil, false
		}
		mv := v.MapIndex(reflect.ValueOf(head))
		if !mv.IsValid() {
			iter := v.MapRange()
			for iter.Next() {
				if strings.EqualFold(iter.Key().String(), head) {
					mv = iter.Value()
					break
				}
			}
		}
		if !mv.IsValid() {
			return nil, false
		}
		return lookupSanitizedReflect(mv, rest)
	}
	if v.Kind() == reflect.Slice {
		idx, err := strconv.Atoi(head)
		if err != nil || idx < 0 || idx >= v.Len() {
			return nil, false
		}
		return lookupSanitizedReflect(v.Index(idx), rest)
	}
	return nil, false
}

func findSanitizedStructField(t reflect.Type, key string) (int, reflect.StructField, bool) {
	ciIdx := -1
	var ciField reflect.StructField
	for i := range t.NumField() {
		sf := t.Field(i)
		if !sf.IsExported() {
			continue
		}
		name := sanitizedFieldTagName(sf)
		if name == "" || name == "-" {
			continue
		}
		if name == key {
			return i, sf, true
		}
		if ciIdx == -1 && strings.EqualFold(name, key) {
			ciIdx = i
			ciField = sf
		}
	}
	if ciIdx >= 0 {
		return ciIdx, ciField, true
	}
	return -1, reflect.StructField{}, false
}

func sanitizedFieldTagName(sf reflect.StructField) string {
	if jt := sf.Tag.Get("json"); jt != "" {
		name, _, _ := strings.Cut(jt, ",")
		if name != "" && name != "-" {
			return name
		}
	}
	if yt := sf.Tag.Get("yaml"); yt != "" {
		name, _, _ := strings.Cut(yt, ",")
		if name != "" && name != "-" {
			return name
		}
	}
	return sf.Name
}

// IsSensitiveConfigKey reports whether dottedKey targets or traverses a
// credential-bearing or excluded field according to the SanitizedConfig allowlist.
func IsSensitiveConfigKey(dottedKey string) bool {
	trimmed := strings.TrimSpace(dottedKey)
	if trimmed == "" {
		return false
	}
	parts := strings.Split(trimmed, ".")
	t := reflect.TypeFor[SanitizedConfig]()
	for _, part := range parts {
		for t.Kind() == reflect.Pointer {
			t = t.Elem()
		}
		if t.Kind() == reflect.Struct {
			_, sf, ok := findSanitizedStructField(t, part)
			if !ok {
				return true
			}
			if sf.Tag.Get("sensitive") == "true" || sf.Tag.Get("sensitiveMapValues") == "true" {
				return true
			}
			t = sf.Type
			continue
		}
		if t.Kind() == reflect.Map {
			if t.Key().Kind() != reflect.String {
				return true
			}
			t = t.Elem()
			if t.Kind() == reflect.Interface {
				return true
			}
			continue
		}
		if t.Kind() == reflect.Slice {
			if _, err := strconv.Atoi(part); err != nil {
				return true
			}
			t = t.Elem()
			continue
		}
		return false
	}
	return false
}

// RedactConfigValueForKey returns RedactedValue when key targets a sensitive or
// excluded configuration path (such as telemetry.headers.*) or when value is a
// secret reference, and returns value unchanged otherwise.
func RedactConfigValueForKey(key string, value any) any {
	if IsSensitiveConfigKey(key) {
		return RedactedValue
	}
	if s, ok := value.(string); ok && IsSecretRef(s) {
		return RedactedValue
	}
	return value
}
