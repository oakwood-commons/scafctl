// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package spec

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/oakwood-commons/scafctl/pkg/celexp"
)

const (
	// MaxRequestContextAllowedHeaders is the maximum number of entries in
	// apiServer.requestContext.allowedHeaders.
	MaxRequestContextAllowedHeaders = 100

	// MaxRequestContextHeaderLength is the maximum length of a single header name
	// in apiServer.requestContext.allowedHeaders.
	MaxRequestContextHeaderLength = 256

	// DelegatedTokenHeaderPrefix is the inbound header prefix reserved for
	// delegated downstream credentials and hard-blocked from __request.headers.
	DelegatedTokenHeaderPrefix = "X-Authorization-"
)

// ErrSensitiveRequestHeader is returned when an operator attempts to allowlist
// a credential-bearing HTTP header in apiServer.requestContext.allowedHeaders.
var ErrSensitiveRequestHeader = errors.New("sensitive HTTP header is blocked from __request.headers")

// IsBlockedRequestHeader reports whether header name (case-insensitive) is
// hard-blocked from exposure in __request.headers to prevent leaking bearer
// tokens, proxy credentials, cookies, or delegated X-Authorization-* tokens.
func IsBlockedRequestHeader(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	switch lower {
	case "authorization", "proxy-authorization", "cookie", "set-cookie", "x-authorization":
		return true
	}
	return strings.HasPrefix(lower, strings.ToLower(DelegatedTokenHeaderPrefix))
}

// IsValidHTTPHeaderFieldName reports whether name is a valid RFC 9110 HTTP
// header field-name (1*tchar).
func IsValidHTTPHeaderFieldName(name string) bool {
	if name == "" {
		return false
	}
	for i := range len(name) {
		c := name[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' {
			continue
		}
		switch c {
		case '!', '#', '$', '%', '&', 0x27, '*', '+', '-', '.', '^', '_', '`', '|', '~':
			continue
		default:
			return false
		}
	}
	return true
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
		if !IsValidHTTPHeaderFieldName(trimmed) {
			return fmt.Errorf("[%d]: invalid HTTP header name %q", i, raw)
		}
		if IsBlockedRequestHeader(trimmed) {
			return fmt.Errorf("[%d]: header %q: %w", i, trimmed, ErrSensitiveRequestHeader)
		}
	}
	return nil
}

type requestMetadataKey struct{}

// DefaultCLIRequestMap returns a fresh canonical __request map for CLI and
// unauthenticated/non-HTTP execution contexts. All keys are always present with
// typed zero values and non-nil empty maps so __request.authenticated,
// __request.?authenticated.orValue(false), and Go template
// {{ if .__request.authenticated }} (under missingkey=error) evaluate uniformly.
func DefaultCLIRequestMap() map[string]any {
	return map[string]any{
		"authenticated": false,
		"callerType":    "",
		"method":        "",
		"path":          "",
		"requestId":     "",
		"clientIp":      "",
		"headers":       map[string]string{},
		"claims":        map[string]any{},
	}
}

// WithRequestMetadata returns a new context carrying a deep-copied snapshot of
// sanitized inbound HTTP request metadata for __request evaluation. Passing a
// nil map clears any previously attached metadata on the derived context.
func WithRequestMetadata(ctx context.Context, meta map[string]any) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	if meta == nil {
		return context.WithValue(ctx, requestMetadataKey{}, (map[string]any)(nil))
	}
	return context.WithValue(ctx, requestMetadataKey{}, cloneRequestMetadata(meta))
}

// RequestMetadataFromContext retrieves a deep-copied __request metadata map from
// ctx so concurrent resolvers, transforms, and actions cannot mutate shared state.
// Returns (nil, false) when no request metadata is attached.
func RequestMetadataFromContext(ctx context.Context) (map[string]any, bool) {
	if ctx == nil {
		return nil, false
	}
	meta, ok := ctx.Value(requestMetadataKey{}).(map[string]any)
	if !ok || meta == nil {
		return nil, false
	}
	return cloneRequestMetadata(meta), true
}

// RequestMetadataOrDefault returns a cloned copy of the request metadata stored
// in ctx, falling back to DefaultCLIRequestMap() when none is attached.
func RequestMetadataOrDefault(ctx context.Context) map[string]any {
	if meta, ok := RequestMetadataFromContext(ctx); ok {
		return meta
	}
	return DefaultCLIRequestMap()
}

// CloneRequestMetadata returns a deep-copied __request metadata map with
// normalized non-nil headers and claims maps, or DefaultCLIRequestMap() when
// meta is nil.
func CloneRequestMetadata(meta map[string]any) map[string]any {
	if meta == nil {
		return DefaultCLIRequestMap()
	}
	return cloneRequestMetadata(meta)
}

// ResolveRequestMetadata returns an isolated, deep-copied __request map by
// consulting authoritative context metadata first, falling back to a cloned
// fallback[celexp.VarRequest] map when ctx has none attached, and otherwise
// returning DefaultCLIRequestMap().
func ResolveRequestMetadata(ctx context.Context, fallback map[string]any) map[string]any {
	if meta, ok := RequestMetadataFromContext(ctx); ok {
		return meta
	}
	if fallback != nil {
		if existing, ok := fallback[celexp.VarRequest].(map[string]any); ok && existing != nil {
			return cloneRequestMetadata(existing)
		}
	}
	return DefaultCLIRequestMap()
}

func cloneRequestMetadata(meta map[string]any) map[string]any {
	if meta == nil {
		return nil
	}
	out := make(map[string]any, len(meta))
	for k, v := range meta {
		out[k] = cloneRequestValue(v)
	}
	switch hdrs := out["headers"].(type) {
	case nil:
		out["headers"] = map[string]string{}
	case map[string]string:
		// Already cloned as map[string]string.
	case map[string]any:
		norm := make(map[string]string, len(hdrs))
		for hk, hv := range hdrs {
			if s, ok := hv.(string); ok {
				norm[hk] = s
			}
		}
		out["headers"] = norm
	}
	if _, ok := out["claims"]; !ok {
		out["claims"] = map[string]any{}
	} else if out["claims"] == nil {
		out["claims"] = map[string]any{}
	}
	return out
}

func cloneRequestValue(v any) any {
	switch typed := v.(type) {
	case map[string]string:
		if typed == nil {
			return map[string]string{}
		}
		return maps.Clone(typed)
	case map[string]any:
		if typed == nil {
			return map[string]any{}
		}
		cp := make(map[string]any, len(typed))
		for k, elem := range typed {
			cp[k] = cloneRequestValue(elem)
		}
		return cp
	case []string:
		if typed == nil {
			return []string{}
		}
		return slices.Clone(typed)
	case []any:
		if typed == nil {
			return []any{}
		}
		cp := make([]any, len(typed))
		for i, elem := range typed {
			cp[i] = cloneRequestValue(elem)
		}
		return cp
	default:
		return v
	}
}
