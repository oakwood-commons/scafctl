// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

// Package auth provides CLI commands for authentication management.
package auth

import (
	"context"
	"fmt"
	"sort"

	"github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/auth/handlerdep"
	"github.com/oakwood-commons/scafctl/pkg/auth/handlerinfo"
	authofficial "github.com/oakwood-commons/scafctl/pkg/auth/official"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/settings"
)

// handlerContextKey is used for test injection of handlers.
// This is package-private and only used for testing.
type handlerContextKey struct{}

// withTestHandler injects a handler into context for testing.
// This is not exported and should only be used in tests.
func withTestHandler(ctx context.Context, h auth.Handler) context.Context {
	return context.WithValue(ctx, handlerContextKey{}, h)
}

// handlerFromContext retrieves a test-injected handler from context.
// Returns nil if no handler was injected.
func handlerFromContext(ctx context.Context) auth.Handler {
	if h, ok := ctx.Value(handlerContextKey{}).(auth.Handler); ok {
		return h
	}
	return nil
}

// getHandler retrieves an auth handler from the registry or test context.
// For production use, it looks up the handler by name from the auth registry.
// For tests, it returns the test-injected handler.
func getHandler(ctx context.Context, handlerName string) (auth.Handler, error) {
	if h := handlerFromContext(ctx); h != nil {
		return h, nil
	}

	registry := auth.RegistryFromContext(ctx)
	if registry == nil {
		return nil, fmt.Errorf("%w: no auth registry in context", auth.ErrHandlerNotFound)
	}
	return registry.GetContext(ctx, handlerName)
}

// listHandlers returns the names of registered (installed) handlers in the
// registry, invoking any configured local cache discovery callback without
// triggering remote fallback fetches.
func listHandlers(ctx context.Context) []string {
	if h := handlerFromContext(ctx); h != nil {
		return []string{h.Name()}
	}

	registry := auth.RegistryFromContext(ctx)
	if registry == nil {
		return nil
	}
	return registry.ListContext(ctx)
}

// listActiveHandlers returns the handler names to enumerate for bulk operations
// (status, token list, token purge, logout --all, diagnose): the union of
// registered handlers and policy-eligible auth-handler binaries present in the
// binary-scoped plugin cache, with zero network I/O.
func listActiveHandlers(ctx context.Context, binaryName string) []string {
	if h := handlerFromContext(ctx); h != nil {
		return []string{h.Name()}
	}

	seen := make(map[string]struct{})
	registry := auth.RegistryFromContext(ctx)
	if registry != nil {
		for _, name := range registry.ListContext(ctx) {
			seen[name] = struct{}{}
		}
	}

	cfg := config.FromContext(ctx)
	for _, name := range handlerinfo.CandidateCachedHandlerNames(ctx, cfg, registry, binaryName) {
		if _, _, ok := handlerinfo.ResolveCachedBinary(ctx, name, binaryName); ok {
			seen[name] = struct{}{}
		}
	}

	if len(seen) == 0 {
		return nil
	}
	names := make([]string, 0, len(seen))
	for name := range seen {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// listKnownHandlers returns the sorted union of registered, official, and
// config-pinned auth handler names without network I/O. Do NOT iterate this set
// with getHandler because uninstalled official or config-pinned names would
// trigger remote fetches.
func listKnownHandlers(ctx context.Context) []string {
	if h := handlerFromContext(ctx); h != nil {
		return []string{h.Name()}
	}

	names := handlerinfo.DiscoverNames(ctx, handlerinfo.Options{
		BinaryName: settings.BinaryNameFromContext(ctx),
	})
	if len(names) == 0 {
		return nil
	}
	return names
}

// listUnconfiguredOfficialHandlers returns official handler names that are NOT
// currently registered. Use this for hint messages in CLI output.
func listUnconfiguredOfficialHandlers(ctx context.Context) []string {
	official := authofficial.RegistryFromContext(ctx)
	if official == nil {
		return nil
	}

	var eager map[string]struct{}
	if registry := auth.RegistryFromContext(ctx); registry != nil {
		names := registry.ListContext(ctx)
		eager = make(map[string]struct{}, len(names))
		for _, n := range names {
			eager[n] = struct{}{}
		}
	}

	var unconfigured []string
	for _, name := range official.Names() {
		if _, ok := eager[name]; !ok {
			unconfigured = append(unconfigured, name)
		}
	}
	return unconfigured
}

// isHandlerRegistered checks if a handler name is registered or known to be
// lazily resolvable (official allowlist or a config pin under
// auth.handlers.<name>.plugin). It does not probe catalogs.
func isHandlerRegistered(ctx context.Context, name string) bool {
	if h := handlerFromContext(ctx); h != nil {
		return true
	}

	if registry := auth.RegistryFromContext(ctx); registry != nil && registry.HasContext(ctx, name) {
		return true
	}

	return handlerdep.IsKnown(ctx, name)
}

// validateHandlerName checks if a handler name is plausibly resolvable and
// returns a formatted error if not.
func validateHandlerName(ctx context.Context, handlerName string) error {
	if handlerName == "" {
		return fmt.Errorf("auth handler name is required")
	}
	if isHandlerRegistered(ctx, handlerName) {
		return nil
	}
	if _, _, err := handlerdep.Resolve(ctx, handlerName); err != nil {
		handlers := listKnownHandlers(ctx)
		if len(handlers) == 0 {
			return fmt.Errorf("unknown auth handler: %s: %w", handlerName, err)
		}
		return fmt.Errorf("unknown auth handler: %s (registered: %v): %w", handlerName, handlers, err)
	}
	return nil
}
