// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package spec

import (
	"context"
	"maps"
	"slices"

	"github.com/oakwood-commons/scafctl/pkg/celexp"
)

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
