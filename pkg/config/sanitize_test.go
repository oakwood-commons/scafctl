// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSanitizeConfig(t *testing.T) {
	t.Run("redacts GCP client secret", func(t *testing.T) {
		cfg := &Config{
			Auth: GlobalAuthConfig{
				GCP: &GCPAuthConfig{
					ClientID:     "visible-id",
					ClientSecret: "should-be-hidden",
					Project:      "my-proj",
				},
			},
		}

		sanitized := SanitizeConfig(cfg)
		assert.Equal(t, "visible-id", sanitized.Auth.GCP.ClientID)
		assert.Equal(t, RedactedValue, sanitized.Auth.GCP.GCPClientCredential)
		assert.Equal(t, "my-proj", sanitized.Auth.GCP.Project)
	})

	t.Run("empty secret not redacted", func(t *testing.T) {
		cfg := &Config{
			Auth: GlobalAuthConfig{
				GCP: &GCPAuthConfig{
					ClientID:     "visible-id",
					ClientSecret: "",
				},
			},
		}

		sanitized := SanitizeConfig(cfg)
		assert.Equal(t, "", sanitized.Auth.GCP.GCPClientCredential)
	})

	t.Run("nil auth sections", func(t *testing.T) {
		cfg := &Config{
			Auth: GlobalAuthConfig{},
		}

		sanitized := SanitizeConfig(cfg)
		assert.Nil(t, sanitized.Auth.Entra)
		assert.Nil(t, sanitized.Auth.GitHub)
		assert.Nil(t, sanitized.Auth.GCP)
	})

	t.Run("catalogs with auth", func(t *testing.T) {
		cfg := &Config{
			Catalogs: []CatalogConfig{
				{
					Name:          "remote",
					Type:          "oci",
					URL:           "https://registry.example.com",
					Insecure:      true,
					ArtifactKinds: []string{"solution", "provider"},
					Auth: &AuthConfig{
						Type:        "token",
						TokenEnvVar: "MY_TOKEN",
					},
				},
			},
		}

		sanitized := SanitizeConfig(cfg)
		require.Len(t, sanitized.Catalogs, 1)
		assert.Equal(t, "remote", sanitized.Catalogs[0].Name)
		assert.True(t, sanitized.Catalogs[0].Insecure)
		assert.Equal(t, []string{"solution", "provider"}, sanitized.Catalogs[0].ArtifactKinds)
		sanitized.Catalogs[0].ArtifactKinds[0] = "mutated"
		assert.Equal(t, "solution", cfg.Catalogs[0].ArtifactKinds[0], "sanitized slice must be cloned")
		require.NotNil(t, sanitized.Catalogs[0].Auth)
		assert.Equal(t, "token", sanitized.Catalogs[0].Auth.Type)
		assert.Equal(t, "MY_TOKEN", sanitized.Catalogs[0].Auth.TokenEnvVar)
	})

	t.Run("APIServer TLS key path redacted; cert path preserved", func(t *testing.T) {
		cfg := &Config{
			APIServer: APIServerConfig{
				TLS: APITLSConfig{
					Enabled: true,
					Cert:    "/etc/ssl/cert.pem",
					Key:     "/etc/ssl/key.pem",
				},
			},
		}
		sanitized := SanitizeConfig(cfg)
		assert.Equal(t, "/etc/ssl/cert.pem", sanitized.APIServer.TLS.Cert)
		assert.Equal(t, RedactedValue, sanitized.APIServer.TLS.Key)
	})

	t.Run("APIServer opaque auth Handlers map values redacted; keys preserved", func(t *testing.T) {
		cfg := &Config{
			APIServer: APIServerConfig{
				Auth: APIAuthConfig{
					Handlers: map[string]any{
						"github":    map[string]any{"secret": "s"},
						"openshift": "opaque-token-string",
					},
				},
			},
		}
		sanitized := SanitizeConfig(cfg)
		assert.Contains(t, sanitized.APIServer.Auth.Handlers, "github")
		assert.Contains(t, sanitized.APIServer.Auth.Handlers, "openshift")
		assert.Equal(t, RedactedValue, sanitized.APIServer.Auth.Handlers["github"])
		assert.Equal(t, RedactedValue, sanitized.APIServer.Auth.Handlers["openshift"])
	})

	t.Run("auth handlers opaque Settings map dropped, Hostname preserved", func(t *testing.T) {
		cfg := &Config{
			Auth: GlobalAuthConfig{
				Handlers: map[string]HandlerConfig{
					"gh": {
						Hostname: &HostnameConfig{
							Aliases: map[string]string{"saas": "https://api.github.com/"},
						},
						ActiveProfile: "work",
						Profiles: map[string]map[string]any{
							"work": {"clientSecret": "profile-secret-must-not-appear"},
						},
						Settings: map[string]any{"opaque": "should-not-appear"},
					},
				},
			},
		}
		sanitized := SanitizeConfig(cfg)
		gh, ok := sanitized.Auth.Handlers["gh"]
		require.True(t, ok, "handler must be present")
		assert.Equal(t, "work", gh.ActiveProfile, "activeProfile must be preserved")
		require.NotNil(t, gh.Hostname)
		assert.Equal(t, "https://api.github.com/", gh.Hostname.Aliases["saas"],
			"user-visible aliases must survive")
	})

	t.Run("hostname resolver source Headers values redacted", func(t *testing.T) {
		cfg := &Config{
			Auth: GlobalAuthConfig{
				Handlers: map[string]HandlerConfig{
					"gh": {
						Hostname: &HostnameConfig{
							Resolver: &HostnameResolverConfig{
								Source: HostnameResolverSource{
									URL: "https://inventory.example.com",
									Headers: map[string]string{
										"Authorization": "Bearer super-secret-token",
										"X-API-Key":     "another-secret",
									},
								},
							},
						},
					},
				},
			},
		}
		sanitized := SanitizeConfig(cfg)
		src := sanitized.Auth.Handlers["gh"].Hostname.Resolver.Source
		assert.Equal(t, "https://inventory.example.com", src.URL, "URL preserved for verification")
		assert.Equal(t, RedactedValue, src.Headers["Authorization"])
		assert.Equal(t, RedactedValue, src.Headers["X-API-Key"])
	})

	t.Run("customOAuth2 credentials redacted, non-secret fields preserved", func(t *testing.T) {
		cfg := &Config{
			Auth: GlobalAuthConfig{
				CustomOAuth2: []CustomOAuth2Config{
					{
						Name:                      "quay",
						ClientID:                  "visible-id",
						ClientSecret:              "should-not-appear",
						FederatedToken:            "file:///var/run/secrets/tokens/token",
						Audience:                  "api://quay",
						WorkloadIdentityGrantType: WorkloadIdentityGrantTokenExchange,
						SubjectTokenType:          DefaultSubjectTokenType,
						Token:                     "secret://quay-robot-token",
						Username:                  "myorg+ci_robot",
						DisablePKCE:               true,
						DisableState:              true,
						ResponseType:              "token",
						TokenExchange: &TokenExchangeConfig{
							URL:         "https://quay.io/api/v1/user/apptoken",
							RequestBody: "should-not-appear-either",
						},
						DynamicClientRegistration: &DynamicClientRegistrationConfig{
							RegistrationEndpoint: "https://idp.example.com/register",
							InitialAccessToken:   "secret://dcr-init-token",
						},
					},
					{
						Name:               "wif-file",
						ClientID:           "wif-client",
						FederatedTokenFile: "/var/run/secrets/tokens/sa-token",
						Username:           "secret://robot-username",
					},
				},
			},
		}
		sanitized := SanitizeConfig(cfg)
		require.Len(t, sanitized.Auth.CustomOAuth2, 2)

		oc := sanitized.Auth.CustomOAuth2[0]
		assert.Equal(t, "quay", oc.Name)
		assert.Equal(t, "visible-id", oc.ClientID)
		assert.Equal(t, RedactedValue, oc.ClientSecret)
		assert.Equal(t, RedactedValue, oc.FederatedToken)
		assert.Equal(t, RedactedValue, oc.Token)
		assert.Equal(t, "myorg+ci_robot", oc.Username, "literal username should be preserved")
		assert.True(t, oc.DisablePKCE)
		assert.True(t, oc.DisableState)
		assert.Equal(t, "token", oc.ResponseType)
		assert.Equal(t, "api://quay", oc.Audience)
		assert.Equal(t, WorkloadIdentityGrantTokenExchange, oc.WorkloadIdentityGrantType)
		assert.Equal(t, DefaultSubjectTokenType, oc.SubjectTokenType)
		require.NotNil(t, oc.TokenExchange)
		assert.Equal(t, "https://quay.io/api/v1/user/apptoken", oc.TokenExchange.URL)
		require.NotNil(t, oc.DynamicClientRegistration)
		assert.Equal(t, "https://idp.example.com/register", oc.DynamicClientRegistration.RegistrationEndpoint)
		assert.Equal(t, RedactedValue, oc.DynamicClientRegistration.InitialAccessToken)

		oc2 := sanitized.Auth.CustomOAuth2[1]
		assert.Empty(t, oc2.ClientSecret)
		assert.Empty(t, oc2.FederatedToken)
		assert.Empty(t, oc2.Token)
		assert.Equal(t, "/var/run/secrets/tokens/sa-token", oc2.FederatedTokenFile)
		assert.Equal(t, RedactedValue, oc2.Username, "SecretRef username should be redacted")
	})

	t.Run("kube cluster aliases preserved verbatim", func(t *testing.T) {
		cfg := &Config{
			Kube: KubeConfig{
				Clusters: ClusterResolutionConfig{
					Aliases: map[string]ClusterAlias{
						"lab": {
							Server:         "https://api.lab.example.com:6443",
							DefaultHandler: "openshift",
						},
					},
				},
			},
		}
		sanitized := SanitizeConfig(cfg)
		lab, ok := sanitized.Kube.Clusters.Aliases["lab"]
		require.True(t, ok)
		assert.Equal(t, "https://api.lab.example.com:6443", lab.Server)
		assert.Equal(t, "openshift", lab.DefaultHandler)
	})

	t.Run("kube resolver Headers redacted like auth resolver", func(t *testing.T) {
		cfg := &Config{
			Kube: KubeConfig{
				Clusters: ClusterResolutionConfig{
					Resolver: &HostnameResolverConfig{
						Source: HostnameResolverSource{
							URL: "https://clusters.example.com",
							Headers: map[string]string{
								"Authorization": "Bearer secret",
							},
						},
					},
				},
			},
		}
		sanitized := SanitizeConfig(cfg)
		require.NotNil(t, sanitized.Kube.Clusters.Resolver)
		assert.Equal(t, RedactedValue,
			sanitized.Kube.Clusters.Resolver.Source.Headers["Authorization"])
	})

	t.Run("Telemetry / GoTemplate / Discovery / Plugins pass through unchanged", func(t *testing.T) {
		cfg := &Config{
			Telemetry:  TelemetryConfig{Endpoint: "https://otlp.example.com", ServiceName: "svc"},
			GoTemplate: GoTemplateConfig{CacheSize: 500},
			Discovery: DiscoveryConfig{
				ActionFiles:         []string{"actions.yaml"},
				AdditionalFileNames: []string{"pipeline.yaml", "workflow.yaml"},
			},
			Plugins: PluginsConfig{FetchCooldown: "30s"},
		}
		sanitized := SanitizeConfig(cfg)
		assert.Equal(t, "https://otlp.example.com", sanitized.Telemetry.Endpoint)
		assert.Equal(t, "svc", sanitized.Telemetry.ServiceName)
		assert.Equal(t, 500, sanitized.GoTemplate.CacheSize)
		assert.Equal(t, []string{"actions.yaml"}, sanitized.Discovery.ActionFiles)
		assert.Equal(t, []string{"pipeline.yaml", "workflow.yaml"}, sanitized.Discovery.AdditionalFileNames)
		sanitized.Discovery.ActionFiles[0] = "mutated-action.yaml"
		sanitized.Discovery.AdditionalFileNames[0] = "mutated-sol.yaml"
		assert.Equal(t, "actions.yaml", cfg.Discovery.ActionFiles[0], "sanitized ActionFiles slice must be cloned")
		assert.Equal(t, "pipeline.yaml", cfg.Discovery.AdditionalFileNames[0], "sanitized AdditionalFileNames slice must be cloned")
		assert.Equal(t, "30s", sanitized.Plugins.FetchCooldown)
	})
}

// TestSanitizeAPIServer_PreservesNonSecretFields is a regression guard for the
// sanitized view silently dropping fields. `config view` uses a fail-closed
// allowlist, so every non-secret field must be mirrored explicitly or it
// disappears from the operator's view of their own configuration -- which is
// exactly how the idle/header/host hardening settings went missing.
func TestSanitizeAPIServer_PreservesNonSecretFields(t *testing.T) {
	t.Parallel()

	in := APIServerConfig{
		Host:           "0.0.0.0",
		Port:           9090,
		IdleTimeout:    "45s",
		MaxHeaderBytes: 4096,
		AllowedHosts:   []string{"api.example.com", "*.internal.example.com"},
		RequestContext: APIRequestContextConfig{
			AllowedHeaders: []string{"x-tenant-id"},
			IncludePII:     true,
			TrustProxy:     true,
		},
	}

	out := sanitizeAPIServer(in)

	assert.Equal(t, in.IdleTimeout, out.IdleTimeout, "idleTimeout must survive sanitization")
	assert.Equal(t, in.MaxHeaderBytes, out.MaxHeaderBytes, "maxHeaderBytes must survive sanitization")
	assert.Equal(t, in.AllowedHosts, out.AllowedHosts, "allowedHosts must survive sanitization")
	assert.Equal(t, in.RequestContext, out.RequestContext, "requestContext must survive sanitization")
	out.RequestContext.AllowedHeaders[0] = "mutated"
	assert.Equal(t, "x-tenant-id", in.RequestContext.AllowedHeaders[0], "requestContext.AllowedHeaders must be cloned")
	assert.Equal(t, in.Host, out.Host)
	assert.Equal(t, in.Port, out.Port)
}
