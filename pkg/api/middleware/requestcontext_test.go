// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package middleware

import (
	"bufio"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	chimiddleware "github.com/go-chi/chi/v5/middleware"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/oakwood-commons/scafctl/pkg/spec"
)

func TestIdentityTypeString(t *testing.T) {
	assert.Equal(t, "", IdentityTypeUnknown.String())
	assert.Equal(t, "user", IdentityTypeUser.String())
	assert.Equal(t, "app", IdentityTypeApp.String())
	assert.Equal(t, "", IdentityType(99).String())
}

func TestIsBlockedRequestHeader(t *testing.T) {
	blocked := []string{
		"Authorization",
		"authorization",
		"  AUTHORIZATION  ",
		"Proxy-Authorization",
		"proxy-authorization",
		"Cookie",
		"cookie",
		"Set-Cookie",
		"set-cookie",
		"X-Authorization",
		"x-authorization",
		"X-Authorization-Github",
		"x-authorization-custom",
	}
	for _, h := range blocked {
		assert.True(t, IsBlockedRequestHeader(h), "expected %q to be blocked", h)
	}

	allowed := []string{
		"X-Tenant-ID",
		"x-correlation-id",
		"X-Request-Source",
		"Accept-Language",
		"User-Agent",
	}
	for _, h := range allowed {
		assert.False(t, IsBlockedRequestHeader(h), "expected %q to be allowed", h)
	}
}

func TestValidateRequestContextHeaders(t *testing.T) {
	t.Run("nil and empty allowlists pass", func(t *testing.T) {
		require.NoError(t, ValidateRequestContextHeaders(nil))
		require.NoError(t, ValidateRequestContextHeaders([]string{}))
	})

	t.Run("valid headers pass", func(t *testing.T) {
		err := ValidateRequestContextHeaders([]string{"X-Tenant-ID", "x-correlation-id", "Accept-Language"})
		require.NoError(t, err)
	})

	t.Run("blocked headers fail with ErrSensitiveRequestHeader", func(t *testing.T) {
		for _, bad := range []string{
			"Authorization",
			"Proxy-Authorization",
			"Cookie",
			"Set-Cookie",
			"X-Authorization",
			"X-Authorization-Github",
		} {
			err := ValidateRequestContextHeaders([]string{bad})
			require.Error(t, err, "expected error for %q", bad)
			assert.ErrorIs(t, err, ErrSensitiveRequestHeader)
		}
	})

	t.Run("invalid syntax and bounds fail", func(t *testing.T) {
		assert.Error(t, ValidateRequestContextHeaders([]string{""}))
		assert.Error(t, ValidateRequestContextHeaders([]string{"   "}))
		assert.Error(t, ValidateRequestContextHeaders([]string{"Bad Header"}))
		assert.Error(t, ValidateRequestContextHeaders([]string{"Bad:Header"}))
		assert.Error(t, ValidateRequestContextHeaders([]string{strings.Repeat("a", MaxRequestContextHeaderLength+1)}))

		tooMany := make([]string, MaxRequestContextAllowedHeaders+1)
		for i := range tooMany {
			tooMany[i] = "x-hdr"
		}
		assert.Error(t, ValidateRequestContextHeaders(tooMany))
	})
}

func TestRequestContextMiddleware_Unauthenticated(t *testing.T) {
	var captured map[string]any
	handler := chimiddleware.RequestID(RequestContext(RequestContextOptions{
		AllowedHeaders: []string{"X-Tenant-ID", "X-Multi"},
		IncludePII:     false,
		TrustProxy:     false,
	})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		meta, ok := spec.RequestMetadataFromContext(r.Context())
		require.True(t, ok)
		captured = meta
		w.WriteHeader(http.StatusOK)
	})))

	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/v1/solutions/run?foo=bar", nil)
	req.RemoteAddr = "198.51.100.42:54321"
	req.Header.Set("X-Tenant-ID", "tenant-alpha")
	req.Header.Add("X-Multi", "one")
	req.Header.Add("X-Multi", "two")
	req.Header.Set("X-Unlisted", "must-not-appear")
	req.Header.Set("Authorization", "Bearer super-secret-token")
	req.Header.Set("Cookie", "session=secret")
	req.Header.Set("X-Forwarded-For", "203.0.113.9")

	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)

	require.Equal(t, http.StatusOK, rr.Code)
	require.NotNil(t, captured)
	assert.Equal(t, false, captured["authenticated"])
	assert.Equal(t, "", captured["callerType"])
	assert.Equal(t, "POST", captured["method"])
	assert.Equal(t, "/v1/solutions/run", captured["path"])
	assert.NotEmpty(t, captured["requestId"])
	// TrustProxy is false, so X-Forwarded-For is ignored in favor of RemoteAddr.
	assert.Equal(t, "198.51.100.42", captured["clientIp"])

	headers, ok := captured["headers"].(map[string]string)
	require.True(t, ok)
	assert.Equal(t, map[string]string{
		"x-tenant-id": "tenant-alpha",
		"x-multi":     "one, two",
	}, headers)

	claims, ok := captured["claims"].(map[string]any)
	require.True(t, ok)
	assert.NotNil(t, claims)
	assert.Empty(t, claims)
}

func TestRequestContextMiddleware_AuthenticatedAndPIIGating(t *testing.T) {
	baseClaims := &AuthClaims{
		Subject:   "sub-001",
		TenantID:  "tid-001",
		ObjectID:  "oid-001",
		Email:     "alice@example.org",
		Name:      "Alice Example",
		Groups:    []string{"grp-1", "grp-2"},
		Roles:     []string{"Solution.Execute"},
		IDType:    "",
		Issuer:    "https://login.example.org/tid-001/v2.0",
		Audience:  "api://scafctl",
		ExpiresAt: 1800000000,
	}

	t.Run("user caller with IncludePII false excludes email and name and raw token", func(t *testing.T) {
		var captured map[string]any
		mw := RequestContext(RequestContextOptions{
			AllowedHeaders: []string{
				// Even if unvalidated options contain blocked headers, runtime filter drops them.
				"Authorization",
				"X-Authorization-Github",
				"Cookie",
				"X-Correlation-ID",
			},
			IncludePII: false,
			TrustProxy: true,
		})

		req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/v1/eval/cel", nil)
		req.RemoteAddr = "10.0.0.5:1234"
		req.Header.Set("X-Forwarded-For", "203.0.113.77, 10.0.0.5")
		req.Header.Set("Authorization", "Bearer raw-jwt-secret-value")
		req.Header.Set("X-Authorization-Github", "ghp_secret_value")
		req.Header.Set("Cookie", "sid=secret")
		req.Header.Set("X-Correlation-ID", "corr-99")

		ctx := WithAuthClaims(req.Context(), baseClaims)
		ctx = WithAccessToken(ctx, "raw-jwt-secret-value")
		ctx = WithOIDCProvider(ctx, "entra")
		req = req.WithContext(ctx)

		rr := httptest.NewRecorder()
		mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			captured = spec.RequestMetadataOrDefault(r.Context())
			w.WriteHeader(http.StatusOK)
		})).ServeHTTP(rr, req)

		require.Equal(t, http.StatusOK, rr.Code)
		assert.Equal(t, true, captured["authenticated"])
		assert.Equal(t, "user", captured["callerType"])
		assert.Equal(t, "203.0.113.77", captured["clientIp"])

		headers := captured["headers"].(map[string]string)
		assert.Equal(t, map[string]string{"x-correlation-id": "corr-99"}, headers)
		assert.NotContains(t, headers, "authorization")
		assert.NotContains(t, headers, "x-authorization-github")
		assert.NotContains(t, headers, "cookie")

		claims := captured["claims"].(map[string]any)
		assert.Equal(t, "sub-001", claims["sub"])
		assert.Equal(t, "tid-001", claims["tid"])
		assert.Equal(t, "oid-001", claims["oid"])
		assert.Equal(t, "https://login.example.org/tid-001/v2.0", claims["iss"])
		assert.Equal(t, "api://scafctl", claims["aud"])
		assert.Equal(t, int64(1800000000), claims["exp"])
		assert.Equal(t, "entra", claims["provider"])
		assert.Equal(t, []string{"grp-1", "grp-2"}, claims["groups"])
		assert.Equal(t, []string{"Solution.Execute"}, claims["roles"])
		assert.NotContains(t, claims, "email")
		assert.NotContains(t, claims, "name")
		assert.NotContains(t, claims, "token")
		assert.NotContains(t, claims, "rawToken")
	})

	t.Run("app caller with IncludePII true includes email and name when set", func(t *testing.T) {
		appClaims := *baseClaims
		appClaims.IDType = "app"
		appClaims.Groups = nil
		appClaims.Roles = nil

		var captured map[string]any
		mw := RequestContext(RequestContextOptions{IncludePII: true})

		req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/v1/solutions/render", nil)
		req = req.WithContext(WithAuthClaims(context.Background(), &appClaims))

		rr := httptest.NewRecorder()
		mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			captured = spec.RequestMetadataOrDefault(r.Context())
			w.WriteHeader(http.StatusOK)
		})).ServeHTTP(rr, req)

		assert.Equal(t, true, captured["authenticated"])
		assert.Equal(t, "app", captured["callerType"])

		claims := captured["claims"].(map[string]any)
		assert.Equal(t, "app", claims["idtyp"])
		assert.Equal(t, "alice@example.org", claims["email"])
		assert.Equal(t, "Alice Example", claims["name"])
		assert.Equal(t, []string{}, claims["groups"])
		assert.Equal(t, []string{}, claims["roles"])
	})

	t.Run("non-canonical header map keys still match case-insensitively", func(t *testing.T) {
		var captured map[string]any
		mw := RequestContext(RequestContextOptions{AllowedHeaders: []string{"X-Custom-Tag"}})

		req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/v1/eval/template", nil)
		req.Header["x-custom-tag"] = []string{"val-lower"}

		rr := httptest.NewRecorder()
		mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			captured = spec.RequestMetadataOrDefault(r.Context())
			w.WriteHeader(http.StatusOK)
		})).ServeHTTP(rr, req)

		assert.Equal(t, map[string]string{"x-custom-tag": "val-lower"}, captured["headers"])
	})
}

func TestRequestContextMiddleware_AllowedHostHeader(t *testing.T) {
	t.Run("exposes r.Host when net/http strips Host from r.Header", func(t *testing.T) {
		rawReq := "GET /v1/solutions/run HTTP/1.1\r\nHost: tenant.example.org:8443\r\n\r\n"
		req, err := http.ReadRequest(bufio.NewReader(strings.NewReader(rawReq)))
		require.NoError(t, err)
		assert.Empty(t, req.Header.Values("Host"), "net/http moves inbound Host header off r.Header")
		assert.Equal(t, "tenant.example.org:8443", req.Host)

		var captured map[string]any
		mw := RequestContext(RequestContextOptions{AllowedHeaders: []string{"host"}})
		rr := httptest.NewRecorder()
		mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			captured = spec.RequestMetadataOrDefault(r.Context())
			w.WriteHeader(http.StatusOK)
		})).ServeHTTP(rr, req)

		require.Equal(t, http.StatusOK, rr.Code)
		assert.Equal(t, map[string]string{"host": "tenant.example.org:8443"}, captured["headers"])
	})

	t.Run("omits host when r.Host is blank and r.Header has no Host", func(t *testing.T) {
		req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/v1/solutions/run", nil)
		req.Host = "   "

		var captured map[string]any
		mw := RequestContext(RequestContextOptions{AllowedHeaders: []string{"Host"}})
		rr := httptest.NewRecorder()
		mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			captured = spec.RequestMetadataOrDefault(r.Context())
			w.WriteHeader(http.StatusOK)
		})).ServeHTTP(rr, req)

		assert.Empty(t, captured["headers"])
	})

	t.Run("prefers explicit r.Header Host entry when present", func(t *testing.T) {
		req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/v1/solutions/run", nil)
		req.Host = "fallback.example.org"
		req.Header.Set("Host", "explicit.example.org")

		var captured map[string]any
		mw := RequestContext(RequestContextOptions{AllowedHeaders: []string{"host"}})
		rr := httptest.NewRecorder()
		mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			captured = spec.RequestMetadataOrDefault(r.Context())
			w.WriteHeader(http.StatusOK)
		})).ServeHTTP(rr, req)

		assert.Equal(t, map[string]string{"host": "explicit.example.org"}, captured["headers"])
	})
}

func BenchmarkRequestContextMiddleware(b *testing.B) {
	claims := &AuthClaims{
		Subject:  "sub-bench",
		TenantID: "tid-bench",
		ObjectID: "oid-bench",
		Groups:   []string{"g1", "g2"},
		Roles:    []string{"r1"},
	}
	mw := RequestContext(RequestContextOptions{
		AllowedHeaders: []string{"X-Tenant-ID", "X-Correlation-ID"},
	})(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/v1/solutions/run", nil)
	req.RemoteAddr = "198.51.100.1:443"
	req.Header.Set("X-Tenant-ID", "acme")
	req.Header.Set("X-Correlation-ID", "corr-1")
	req = req.WithContext(WithAuthClaims(req.Context(), claims))
	rr := httptest.NewRecorder()

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		mw.ServeHTTP(rr, req)
	}
}
