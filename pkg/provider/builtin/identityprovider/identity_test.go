// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package identityprovider

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/oakwood-commons/scafctl/pkg/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func buildTestJWT(claims map[string]any) string {
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`))
	payload, _ := json.Marshal(claims)
	payloadB64 := base64.RawURLEncoding.EncodeToString(payload)
	sig := base64.RawURLEncoding.EncodeToString([]byte("test-signature"))
	return header + "." + payloadB64 + "." + sig
}

// stubAuthHandler implements auth.Handler for in-process registry tests.
type stubAuthHandler struct {
	name     string
	statusFn func(ctx context.Context) (*auth.Status, error)
	getTokFn func(ctx context.Context, opts auth.TokenOptions) (*auth.Token, error)
	getGrpFn func(ctx context.Context) ([]string, error)
}

func (s *stubAuthHandler) Name() string        { return s.name }
func (s *stubAuthHandler) DisplayName() string { return s.name }
func (s *stubAuthHandler) Login(_ context.Context, _ auth.LoginOptions) (*auth.Result, error) {
	return nil, nil
}
func (s *stubAuthHandler) Logout(_ context.Context) error { return nil }
func (s *stubAuthHandler) Status(ctx context.Context) (*auth.Status, error) {
	if s.statusFn != nil {
		return s.statusFn(ctx)
	}
	return &auth.Status{Authenticated: false}, nil
}

func (s *stubAuthHandler) GetToken(ctx context.Context, opts auth.TokenOptions) (*auth.Token, error) {
	if s.getTokFn != nil {
		return s.getTokFn(ctx, opts)
	}
	return nil, auth.ErrNotAuthenticated
}

func (s *stubAuthHandler) InjectAuth(_ context.Context, _ *http.Request, _ auth.TokenOptions) error {
	return nil
}
func (s *stubAuthHandler) SupportedFlows() []auth.Flow     { return nil }
func (s *stubAuthHandler) Capabilities() []auth.Capability { return nil }

type stubGroupsHandler struct {
	*stubAuthHandler
}

func (s *stubGroupsHandler) GetGroups(ctx context.Context) ([]string, error) {
	if s.getGrpFn != nil {
		return s.getGrpFn(ctx)
	}
	return nil, nil
}

func TestNewIdentityProvider(t *testing.T) {
	t.Parallel()

	p := New()
	require.NotNil(t, p)
	assert.True(t, p.UsesDynamicHostCredentials())

	desc := p.Descriptor()
	require.NotNil(t, desc)
	assert.Equal(t, ProviderName, desc.Name)
	assert.Equal(t, "Identity", desc.DisplayName)
	assert.Equal(t, "v1", desc.APIVersion)
	assert.Equal(t, "security", desc.Category)
	assert.NotNil(t, desc.Version)
	assert.NotNil(t, desc.Schema)
	assert.Contains(t, desc.Capabilities, provider.CapabilityFrom)
	assert.NotNil(t, desc.OutputSchemas[provider.CapabilityFrom])
	assert.GreaterOrEqual(t, len(desc.Examples), 4)
}

func TestExecute_Validation(t *testing.T) {
	t.Parallel()

	p := New()
	ctx := context.Background()

	_, err := p.Execute(ctx, "not-a-map")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "expected map[string]any")

	_, err = p.Execute(ctx, map[string]any{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "operation is required")

	_, err = p.Execute(ctx, map[string]any{"operation": 42})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "operation is required")

	_, err = p.Execute(ctx, map[string]any{"operation": "status"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "auth registry not available")

	pMock := New(WithOps(&MockIdentityOps{}))
	_, err = pMock.Execute(ctx, map[string]any{"operation": "invalid"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unsupported operation")

	_, err = pMock.Execute(ctx, map[string]any{"operation": "groups", "scope": "api://test"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "scope is not supported")

	_, err = pMock.Execute(ctx, map[string]any{"operation": "list", "scope": "api://test"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "scope is not supported")
}

func TestDescribeWhatIf(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		input    any
		contains string
	}{
		{name: "status", input: map[string]any{"operation": "status", "handler": "entra"}, contains: "authentication status"},
		{name: "status with scope", input: map[string]any{"operation": "status", "handler": "entra", "scope": "api://test"}, contains: "scoped token"},
		{name: "claims", input: map[string]any{"operation": "claims", "handler": "entra"}, contains: "identity claims"},
		{name: "claims with scope", input: map[string]any{"operation": "claims", "handler": "entra", "scope": "api://test"}, contains: "parse JWT"},
		{name: "groups", input: map[string]any{"operation": "groups", "handler": "entra"}, contains: "group memberships"},
		{name: "list", input: map[string]any{"operation": "list"}, contains: "auth handlers"},
		{name: "unknown", input: map[string]any{"operation": "unknown"}, contains: "Unknown operation"},
		{name: "empty map", input: map[string]any{}, contains: "Unknown operation"},
		{name: "non-map input", input: "bad", contains: ""},
	}

	p := New()
	desc := p.Descriptor()
	require.NotNil(t, desc.WhatIf)

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := desc.WhatIf(context.Background(), tc.input)
			require.NoError(t, err)
			if tc.contains == "" {
				assert.Empty(t, got)
			} else {
				assert.Contains(t, got, tc.contains)
			}
		})
	}
}

func TestExecute_StatusAndClaims_ViaMockOps(t *testing.T) {
	t.Parallel()

	t.Run("status authenticated", func(t *testing.T) {
		t.Parallel()
		p := New(WithOps(&MockIdentityOps{
			GetIdentityFn: func(_ context.Context, _, _ string) (*Claims, error) {
				return &Claims{
					Name:      "Test User",
					Email:     "test@example.com",
					TenantID:  "tid-123",
					ExpiresAt: time.Unix(9999999999, 0),
				}, nil
			},
		}))
		out, err := p.Execute(context.Background(), map[string]any{"operation": "status", "handler": "entra"})
		require.NoError(t, err)
		data := out.Data.(map[string]any)
		assert.Equal(t, "status", data["operation"])
		assert.Equal(t, "entra", data["handler"])
		assert.Equal(t, true, data["authenticated"])
		assert.Equal(t, "tid-123", data["tenantId"])
		assert.Equal(t, "user", data["identityType"])
		assert.Contains(t, data, "expiresAt")
		assert.Contains(t, data, "expiresIn")
	})

	t.Run("status unauthenticated fallback", func(t *testing.T) {
		t.Parallel()
		p := New(WithOps(&MockIdentityOps{}))
		out, err := p.Execute(context.Background(), map[string]any{"operation": "status", "handler": "entra"})
		require.NoError(t, err)
		data := out.Data.(map[string]any)
		assert.Equal(t, false, data["authenticated"])
		require.NotEmpty(t, out.Warnings)
		assert.Contains(t, out.Warnings[0], "provide a 'scope' input")
	})

	t.Run("status error", func(t *testing.T) {
		t.Parallel()
		p := New(WithOps(&MockIdentityOps{
			GetIdentityFn: func(_ context.Context, _, _ string) (*Claims, error) {
				return nil, fmt.Errorf("auth failed")
			},
		}))
		_, err := p.Execute(context.Background(), map[string]any{"operation": "status", "handler": "entra"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "auth failed")
	})

	t.Run("claims authenticated and service-principal", func(t *testing.T) {
		t.Parallel()
		p := New(WithOps(&MockIdentityOps{
			GetIdentityFn: func(_ context.Context, _, _ string) (*Claims, error) {
				return &Claims{ObjectID: "sp-oid"}, nil
			},
		}))
		out, err := p.Execute(context.Background(), map[string]any{"operation": "claims", "handler": "entra"})
		require.NoError(t, err)
		data := out.Data.(map[string]any)
		assert.Equal(t, "service-principal", data["identityType"])
	})

	t.Run("claims unauthenticated fallback", func(t *testing.T) {
		t.Parallel()
		p := New(WithOps(&MockIdentityOps{}))
		out, err := p.Execute(context.Background(), map[string]any{"operation": "claims", "handler": "entra"})
		require.NoError(t, err)
		data := out.Data.(map[string]any)
		assert.Equal(t, false, data["authenticated"])
		assert.Nil(t, data["claims"])
		require.NotEmpty(t, out.Warnings)
	})
}

func TestExecute_Scoped_ViaMockOps(t *testing.T) {
	t.Parallel()

	t.Run("scoped status JWT", func(t *testing.T) {
		t.Parallel()
		jwt := buildTestJWT(map[string]any{"sub": "u", "name": "Scoped User", "tid": "scoped-tid"})
		p := New(WithOps(&MockIdentityOps{
			GetTokenFn: func(_ context.Context, _, scope string, _ time.Duration, _ bool) (*TokenInfo, error) {
				return &TokenInfo{
					AccessToken: jwt,
					TokenType:   "Bearer",
					ExpiresAt:   time.Unix(9999999999, 0),
					Scope:       scope,
				}, nil
			},
		}))
		out, err := p.Execute(context.Background(), map[string]any{"operation": "status", "handler": "entra", "scope": "api://test"})
		require.NoError(t, err)
		data := out.Data.(map[string]any)
		assert.Equal(t, true, data["scopedToken"])
		assert.Equal(t, "api://test", data["tokenScope"])
		assert.Equal(t, "Bearer", data["tokenType"])
		assert.Equal(t, "scoped-tid", data["tenantId"])
		assert.Equal(t, "user", data["identityType"])
		assert.Empty(t, out.Warnings)
	})

	t.Run("scoped status expired", func(t *testing.T) {
		t.Parallel()
		jwt := buildTestJWT(map[string]any{"sub": "u", "tid": "tid"})
		p := New(WithOps(&MockIdentityOps{
			GetTokenFn: func(_ context.Context, _, scope string, _ time.Duration, _ bool) (*TokenInfo, error) {
				return &TokenInfo{AccessToken: jwt, ExpiresAt: time.Unix(1000000000, 0), Scope: scope}, nil
			},
		}))
		out, err := p.Execute(context.Background(), map[string]any{"operation": "status", "handler": "entra", "scope": "api://test"})
		require.NoError(t, err)
		data := out.Data.(map[string]any)
		assert.Equal(t, "expired", data["expiresIn"])
	})

	t.Run("scoped claims JWT", func(t *testing.T) {
		t.Parallel()
		jwt := buildTestJWT(map[string]any{"sub": "u", "name": "Scoped User", "email": "scoped@example.com"})
		p := New(WithOps(&MockIdentityOps{
			GetTokenFn: func(_ context.Context, _, scope string, _ time.Duration, _ bool) (*TokenInfo, error) {
				return &TokenInfo{AccessToken: jwt, ExpiresAt: time.Unix(9999999999, 0), Scope: scope}, nil
			},
		}))
		out, err := p.Execute(context.Background(), map[string]any{"operation": "claims", "handler": "entra", "scope": "api://test"})
		require.NoError(t, err)
		data := out.Data.(map[string]any)
		claims := data["claims"].(map[string]any)
		assert.Equal(t, "Scoped User", claims["name"])
		assert.Equal(t, "scoped@example.com", claims["email"])
	})

	t.Run("scoped claims opaque token", func(t *testing.T) {
		t.Parallel()
		p := New(WithOps(&MockIdentityOps{
			GetTokenFn: func(_ context.Context, _, scope string, _ time.Duration, _ bool) (*TokenInfo, error) {
				return &TokenInfo{AccessToken: "opaque-token", ExpiresAt: time.Unix(1700003600, 0), Scope: scope}, nil
			},
		}))
		out, err := p.Execute(context.Background(), map[string]any{"operation": "claims", "handler": "entra", "scope": "api://test"})
		require.NoError(t, err)
		data := out.Data.(map[string]any)
		assert.Nil(t, data["claims"])
		assert.Contains(t, data, "expiresAt")
		require.NotEmpty(t, out.Warnings)
		assert.Contains(t, out.Warnings[0], "not a decodable JWT")
	})

	t.Run("scoped token error", func(t *testing.T) {
		t.Parallel()
		p := New(WithOps(&MockIdentityOps{
			GetTokenFn: func(_ context.Context, _, _ string, _ time.Duration, _ bool) (*TokenInfo, error) {
				return nil, fmt.Errorf("mint failed")
			},
		}))
		_, err := p.Execute(context.Background(), map[string]any{"operation": "claims", "handler": "entra", "scope": "api://test"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "mint failed")
	})
}

func TestExecute_GroupsAndList_ViaMockOps(t *testing.T) {
	t.Parallel()

	t.Run("groups success and empty", func(t *testing.T) {
		t.Parallel()
		p := New(WithOps(&MockIdentityOps{
			GetGroupsFn: func(_ context.Context, _ string) ([]string, error) {
				return []string{"g1", "g2"}, nil
			},
		}))
		out, err := p.Execute(context.Background(), map[string]any{"operation": "groups", "handler": "entra"})
		require.NoError(t, err)
		data := out.Data.(map[string]any)
		assert.Equal(t, []string{"g1", "g2"}, data["groups"])
		assert.Equal(t, 2, data["count"])

		pEmpty := New(WithOps(&MockIdentityOps{}))
		outEmpty, err := pEmpty.Execute(context.Background(), map[string]any{"operation": "groups", "handler": "entra"})
		require.NoError(t, err)
		dataEmpty := outEmpty.Data.(map[string]any)
		assert.Equal(t, []string{}, dataEmpty["groups"])
		assert.Equal(t, 0, dataEmpty["count"])
	})

	t.Run("list handlers", func(t *testing.T) {
		t.Parallel()
		p := New(WithOps(&MockIdentityOps{
			ListHandlersFn: func(_ context.Context) ([]string, string, error) {
				return []string{"entra", "github"}, "entra", nil
			},
		}))
		out, err := p.Execute(context.Background(), map[string]any{"operation": "list"})
		require.NoError(t, err)
		data := out.Data.(map[string]any)
		assert.Equal(t, 2, data["count"])
		handlers := data["handlers"].([]map[string]any)
		assert.Equal(t, "entra", handlers[0]["name"])
		assert.Equal(t, true, handlers[0]["default"])
		assert.Equal(t, "github", handlers[1]["name"])
		assert.Equal(t, false, handlers[1]["default"])
	})
}

func TestExecute_DryRun(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		inputs       map[string]any
		wantErr      bool
		errContains  string
		wantWarnings []string
		checkOutput  func(t *testing.T, out map[string]any)
	}{
		{
			name:         "status",
			inputs:       map[string]any{"operation": "status"},
			wantWarnings: []string{unauthenticatedFallbackWarning("")},
			checkOutput: func(t *testing.T, out map[string]any) {
				t.Helper()
				assert.Equal(t, "status", out["operation"])
				assert.Equal(t, false, out["authenticated"])
				assert.Equal(t, "", out["handler"])
			},
		},
		{
			name:   "status with handler",
			inputs: map[string]any{"operation": "status", "handler": "entra"},
			checkOutput: func(t *testing.T, out map[string]any) {
				t.Helper()
				assert.Equal(t, "entra", out["handler"])
			},
		},
		{
			name:         "claims",
			inputs:       map[string]any{"operation": "claims"},
			wantWarnings: []string{unauthenticatedFallbackWarning("")},
			checkOutput: func(t *testing.T, out map[string]any) {
				t.Helper()
				assert.Nil(t, out["claims"])
			},
		},
		{
			name:   "claims with scope",
			inputs: map[string]any{"operation": "claims", "scope": "api://test"},
			checkOutput: func(t *testing.T, out map[string]any) {
				t.Helper()
				assert.Equal(t, true, out["scopedToken"])
				assert.Equal(t, "api://test", out["tokenScope"])
			},
		},
		{
			name:   "groups",
			inputs: map[string]any{"operation": "groups"},
			checkOutput: func(t *testing.T, out map[string]any) {
				t.Helper()
				assert.Equal(t, []string{}, out["groups"])
				assert.Equal(t, 0, out["count"])
			},
		},
		{
			name:   "list",
			inputs: map[string]any{"operation": "list"},
			checkOutput: func(t *testing.T, out map[string]any) {
				t.Helper()
				assert.NotContains(t, out, "handler")
				assert.Equal(t, 0, out["count"])
			},
		},
		{
			name:        "unsupported operation",
			inputs:      map[string]any{"operation": "invalid"},
			wantErr:     true,
			errContains: "unsupported operation",
		},
	}

	p := New()
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := provider.WithDryRun(context.Background(), true)
			out, err := p.Execute(ctx, tc.inputs)
			if tc.wantErr {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tc.errContains)
				return
			}
			require.NoError(t, err)
			data := out.Data.(map[string]any)
			if tc.wantWarnings != nil {
				assert.Equal(t, tc.wantWarnings, out.Warnings)
			}
			tc.checkOutput(t, data)
		})
	}
}

func TestExecute_InProcessAuthRegistry(t *testing.T) {
	t.Parallel()

	t.Run("list, default handler selection, and status/claims", func(t *testing.T) {
		t.Parallel()
		reg := auth.NewRegistry()
		require.NoError(t, reg.Register(&stubAuthHandler{
			name: "entra",
			statusFn: func(_ context.Context) (*auth.Status, error) {
				return &auth.Status{
					Authenticated: true,
					Claims: &auth.Claims{
						Name:      "Alice",
						Email:     "alice@example.com",
						TenantID:  "tid-alice",
						ExpiresAt: time.Now().Add(time.Hour),
					},
				}, nil
			},
		}))
		require.NoError(t, reg.Register(&stubAuthHandler{name: "github"}))

		ctx := auth.WithRegistry(context.Background(), reg)
		p := New()

		listOut, err := p.Execute(ctx, map[string]any{"operation": "list"})
		require.NoError(t, err)
		listData := listOut.Data.(map[string]any)
		assert.Equal(t, 2, listData["count"])
		handlers := listData["handlers"].([]map[string]any)
		assert.Equal(t, "entra", handlers[0]["name"])
		assert.Equal(t, true, handlers[0]["default"])

		// Empty handler selects alphabetically first handler.
		claimsOut, err := p.Execute(ctx, map[string]any{"operation": "claims"})
		require.NoError(t, err)
		claimsData := claimsOut.Data.(map[string]any)
		assert.Equal(t, "", claimsData["handler"])
		assert.Equal(t, true, claimsData["authenticated"])
		claimsMap := claimsData["claims"].(map[string]any)
		assert.Equal(t, "Alice", claimsMap["name"])
		assert.Equal(t, "Alice <alice@example.com>", claimsMap["displayIdentity"])
	})

	t.Run("handler@profile selector and activeProfile fallback", func(t *testing.T) {
		t.Parallel()
		var observedProfile string
		reg := auth.NewRegistry()
		require.NoError(t, reg.Register(&stubAuthHandler{
			name: "entra",
			statusFn: func(ctx context.Context) (*auth.Status, error) {
				observedProfile = auth.ProfileFromContext(ctx)
				return &auth.Status{
					Authenticated: true,
					Claims:        &auth.Claims{Name: "ProfileUser", Email: "p@example.com"},
				}, nil
			},
		}))

		p := New(WithRegistry(reg))
		cfg := &config.Config{}
		cfg.Auth.Entra = &config.EntraAuthConfig{ActiveProfile: "default-prof"}
		ctx := config.WithConfig(context.Background(), cfg)

		// Explicit handler@profile overrides config activeProfile and echoes caller selector.
		out, err := p.Execute(ctx, map[string]any{"operation": "claims", "handler": "entra@Work"})
		require.NoError(t, err)
		assert.Equal(t, "work", observedProfile)
		assert.Equal(t, "entra@Work", out.Data.(map[string]any)["handler"])

		// Bare handler inherits config activeProfile.
		outBare, err := p.Execute(ctx, map[string]any{"operation": "claims", "handler": "entra"})
		require.NoError(t, err)
		assert.Equal(t, "default-prof", observedProfile)
		assert.Equal(t, "entra", outBare.Data.(map[string]any)["handler"])

		// Invalid empty profile selector is rejected.
		_, err = p.Execute(ctx, map[string]any{"operation": "claims", "handler": "entra@"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "profile name must not be empty")

		// Pre-attached "default" profile without WithProfileResolved normalizes to "".
		defaultCtx := auth.WithProfile(context.Background(), auth.DefaultProfileName)
		_, err = p.Execute(defaultCtx, map[string]any{"operation": "claims", "handler": "entra"})
		require.NoError(t, err)
		assert.Equal(t, "", observedProfile)
	})

	t.Run("unauthenticated and empty-claims handlers return errors", func(t *testing.T) {
		t.Parallel()
		reg := auth.NewRegistry()
		require.NoError(t, reg.Register(&stubAuthHandler{
			name: "entra",
			statusFn: func(_ context.Context) (*auth.Status, error) {
				return &auth.Status{Authenticated: false}, nil
			},
		}))
		require.NoError(t, reg.Register(&stubAuthHandler{
			name: "github",
			statusFn: func(_ context.Context) (*auth.Status, error) {
				return &auth.Status{Authenticated: true, Claims: &auth.Claims{}}, nil
			},
		}))

		ctx := auth.WithRegistry(context.Background(), reg)
		p := New()

		_, unauthErr := p.Execute(ctx, map[string]any{"operation": "claims", "handler": "entra"})
		require.Error(t, unauthErr)
		assert.Contains(t, unauthErr.Error(), "not authenticated")

		_, emptyErr := p.Execute(ctx, map[string]any{"operation": "claims", "handler": "github"})
		require.Error(t, emptyErr)
		assert.Contains(t, emptyErr.Error(), "no identity claims available")
	})

	t.Run("scoped token tracks token for redaction and does not expose raw JWT", func(t *testing.T) {
		t.Parallel()
		jwt := buildTestJWT(map[string]any{
			"sub":   "user-sub",
			"name":  "Token User",
			"email": "tok@example.com",
			"tid":   "tok-tid",
		})
		reg := auth.NewRegistry()
		require.NoError(t, reg.Register(&stubAuthHandler{
			name: "entra",
			getTokFn: func(_ context.Context, opts auth.TokenOptions) (*auth.Token, error) {
				return &auth.Token{
					AccessToken: jwt,
					TokenType:   "Bearer",
					ExpiresAt:   time.Now().Add(time.Hour),
					Scope:       opts.Scope,
				}, nil
			},
		}))

		tracker := redact.NewTracker()
		ctx := redact.WithTracker(auth.WithRegistry(context.Background(), reg), tracker)
		p := New()

		out, err := p.Execute(ctx, map[string]any{
			"operation": "claims",
			"handler":   "entra",
			"scope":     "api://app/.default",
		})
		require.NoError(t, err)
		assert.GreaterOrEqual(t, tracker.Count(), 1)
		assert.Contains(t, tracker.RedactString("Bearer "+jwt), "[REDACTED")

		rawJSON, mErr := json.Marshal(out.Data)
		require.NoError(t, mErr)
		assert.NotContains(t, string(rawJSON), jwt)
	})

	t.Run("groups supported vs unsupported", func(t *testing.T) {
		t.Parallel()
		reg := auth.NewRegistry()
		require.NoError(t, reg.Register(&stubGroupsHandler{
			stubAuthHandler: &stubAuthHandler{
				name: "entra",
				getGrpFn: func(_ context.Context) ([]string, error) {
					return []string{"grp-1", "grp-2"}, nil
				},
			},
		}))
		require.NoError(t, reg.Register(&stubAuthHandler{name: "github"}))

		ctx := auth.WithRegistry(context.Background(), reg)
		p := New()

		out, err := p.Execute(ctx, map[string]any{"operation": "groups", "handler": "entra"})
		require.NoError(t, err)
		assert.Equal(t, []string{"grp-1", "grp-2"}, out.Data.(map[string]any)["groups"])

		_, err = p.Execute(ctx, map[string]any{"operation": "groups", "handler": "github"})
		require.Error(t, err)
		assert.True(t, auth.IsGroupsNotSupported(err))
	})

	t.Run("placeholder credential resolver mode avoids live auth lookups", func(t *testing.T) {
		t.Parallel()
		reg := auth.NewRegistry()
		require.NoError(t, reg.Register(&stubAuthHandler{
			name: "entra",
			statusFn: func(_ context.Context) (*auth.Status, error) {
				return nil, fmt.Errorf("should not be called")
			},
		}))

		ctx := spec.WithCredentialResolver(auth.WithRegistry(context.Background(), reg), spec.PlaceholderCredentialResolver())
		p := New()

		out, err := p.Execute(ctx, map[string]any{"operation": "claims", "handler": "entra"})
		require.NoError(t, err)
		assert.Equal(t, false, out.Data.(map[string]any)["authenticated"])

		scopedOut, err := p.Execute(ctx, map[string]any{"operation": "status", "handler": "entra", "scope": "api://app/.default"})
		require.NoError(t, err)
		assert.Equal(t, true, scopedOut.Data.(map[string]any)["scopedToken"])
		assert.NotEmpty(t, scopedOut.Warnings)

		listOut, err := p.Execute(ctx, map[string]any{"operation": "list"})
		require.NoError(t, err)
		assert.Equal(t, 0, listOut.Data.(map[string]any)["count"])
	})
}
