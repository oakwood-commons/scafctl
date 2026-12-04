// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package middleware

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	chimiddleware "github.com/go-chi/chi/v5/middleware"

	"github.com/oakwood-commons/scafctl/pkg/spec"
)

const (
	// MaxRequestContextAllowedHeaders is the maximum number of entries in
	// apiServer.requestContext.allowedHeaders.
	MaxRequestContextAllowedHeaders = 100

	// MaxRequestContextHeaderLength is the maximum length of a single header name
	// in apiServer.requestContext.allowedHeaders.
	MaxRequestContextHeaderLength = 256
)

// RequestContextOptions configures inbound HTTP request metadata extraction for
// exposure as __request in CEL expressions and Go templates.
type RequestContextOptions struct {
	// AllowedHeaders lists inbound HTTP header names to copy into __request.headers
	// (normalized to lowercase). Empty (default) exposes no headers.
	AllowedHeaders []string

	// IncludePII opts in to exposing email and name claims in __request.claims.
	// Disabled by default so PII is excluded unless explicitly enabled.
	IncludePII bool

	// TrustProxy trusts X-Forwarded-For and X-Real-IP headers when computing
	// __request.clientIp. Leave false unless behind a sanitizing reverse proxy.
	TrustProxy bool
}

type allowedHeaderPair struct {
	lower     string
	canonical string
}

// IsBlockedRequestHeader reports whether header name (case-insensitive) is
// hard-blocked from exposure in __request.headers to prevent leaking bearer
// tokens, proxy credentials, cookies, or delegated X-Authorization-* tokens.
func IsBlockedRequestHeader(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	switch lower {
	case "authorization", "proxy-authorization", "cookie", "set-cookie", "x-authorization":
		return true
	}
	return strings.HasPrefix(lower, strings.ToLower(TokenHeaderPrefix))
}

// ValidateRequestContextHeaders validates apiServer.requestContext.allowedHeaders,
// rejecting empty entries, invalid HTTP header field names, oversized names, and
// sensitive credential-bearing headers.
func ValidateRequestContextHeaders(headers []string) error {
	if len(headers) > MaxRequestContextAllowedHeaders {
		return fmt.Errorf("%d entries exceed the maximum of %d", len(headers), MaxRequestContextAllowedHeaders)
	}
	for i, raw := range headers {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			return fmt.Errorf("[%d]: must not be empty", i)
		}
		if len(trimmed) > MaxRequestContextHeaderLength {
			return fmt.Errorf("[%d]: exceeds maximum length of %d characters", i, MaxRequestContextHeaderLength)
		}
		if !validHeaderFieldName(trimmed) {
			return fmt.Errorf("[%d]: invalid HTTP header name %q", i, raw)
		}
		if IsBlockedRequestHeader(trimmed) {
			return fmt.Errorf("[%d]: header %q: %w", i, trimmed, ErrSensitiveRequestHeader)
		}
	}
	return nil
}

func normalizeAllowedRequestHeaders(headers []string) []allowedHeaderPair {
	if len(headers) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(headers))
	pairs := make([]allowedHeaderPair, 0, len(headers))
	for _, raw := range headers {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || len(trimmed) > MaxRequestContextHeaderLength {
			continue
		}
		if !validHeaderFieldName(trimmed) || IsBlockedRequestHeader(trimmed) {
			continue
		}
		lower := strings.ToLower(trimmed)
		if _, exists := seen[lower]; exists {
			continue
		}
		seen[lower] = struct{}{}
		pairs = append(pairs, allowedHeaderPair{
			lower:     lower,
			canonical: http.CanonicalHeaderKey(trimmed),
		})
	}
	return pairs
}

// RequestContext builds sanitized inbound HTTP request metadata and attaches it
// to the request context via spec.WithRequestMetadata. Must be registered
// after chimiddleware.RequestID and authentication middleware so requestId and
// verified AuthClaims are populated.
func RequestContext(opts RequestContextOptions) func(http.Handler) http.Handler {
	allowed := normalizeAllowedRequestHeaders(opts.AllowedHeaders)

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			rctx := r.Context()
			claims := ClaimsFromContext(rctx)

			path := ""
			if r.URL != nil {
				path = r.URL.Path
			}

			meta := map[string]any{
				"authenticated": claims != nil,
				"callerType":    "",
				"method":        r.Method,
				"path":          path,
				"requestId":     chimiddleware.GetReqID(rctx),
				"clientIp":      extractIP(r, opts.TrustProxy),
				"headers":       extractSanitizedHeaders(r.Header, r.Host, allowed),
				"claims":        buildSanitizedClaims(claims, OIDCProviderFromContext(rctx), opts.IncludePII),
			}
			if claims != nil {
				meta["callerType"] = claims.CallerType().String()
			}

			next.ServeHTTP(w, r.WithContext(spec.WithRequestMetadata(rctx, meta)))
		})
	}
}

func extractSanitizedHeaders(hdr http.Header, host string, allowed []allowedHeaderPair) map[string]string {
	out := make(map[string]string)
	trimmedHost := strings.TrimSpace(host)
	if (len(hdr) == 0 && trimmedHost == "") || len(allowed) == 0 {
		return out
	}
	for _, pair := range allowed {
		// Runtime defense-in-depth guard: never emit blocked headers even if
		// RequestContext was constructed with unvalidated options.
		if IsBlockedRequestHeader(pair.lower) {
			continue
		}
		vals := hdr.Values(pair.canonical)
		if len(vals) == 0 {
			vals = headerValuesFold(hdr, pair.lower)
		}
		if len(vals) == 0 {
			// Go net/http removes the inbound Host header from r.Header and places
			// it on r.Host; populate headers["host"] from r.Host when allowlisted.
			if pair.lower == "host" && trimmedHost != "" {
				out["host"] = trimmedHost
			}
			continue
		}
		if len(vals) == 1 {
			out[pair.lower] = vals[0]
		} else {
			out[pair.lower] = strings.Join(vals, ", ")
		}
	}
	return out
}

func headerValuesFold(hdr http.Header, lowerKey string) []string {
	var collected []string
	for k, vals := range hdr {
		if strings.EqualFold(k, lowerKey) && len(vals) > 0 {
			collected = append(collected, vals...)
		}
	}
	return collected
}

func buildSanitizedClaims(claims *AuthClaims, oidcProvider string, includePII bool) map[string]any {
	out := make(map[string]any)
	if claims == nil {
		return out
	}

	if claims.Subject != "" {
		out["sub"] = claims.Subject
	}
	if claims.TenantID != "" {
		out["tid"] = claims.TenantID
	}
	if claims.ObjectID != "" {
		out["oid"] = claims.ObjectID
	}
	if claims.IDType != "" {
		out["idtyp"] = claims.IDType
	}
	if claims.Issuer != "" {
		out["iss"] = claims.Issuer
	}
	if claims.Audience != "" {
		out["aud"] = claims.Audience
	}
	if claims.ExpiresAt != 0 {
		out["exp"] = claims.ExpiresAt
	}
	if oidcProvider != "" {
		out["provider"] = oidcProvider
	}

	groups := []string{}
	if len(claims.Groups) > 0 {
		groups = slices.Clone(claims.Groups)
	}
	out["groups"] = groups

	roles := []string{}
	if len(claims.Roles) > 0 {
		roles = slices.Clone(claims.Roles)
	}
	out["roles"] = roles

	if includePII {
		if claims.Email != "" {
			out["email"] = claims.Email
		}
		if claims.Name != "" {
			out["name"] = claims.Name
		}
	}

	return out
}

// ErrSensitiveRequestHeader is returned when an operator attempts to allowlist
// a credential-bearing HTTP header in apiServer.requestContext.allowedHeaders.
var ErrSensitiveRequestHeader = errors.New("sensitive HTTP header is blocked from __request.headers")
