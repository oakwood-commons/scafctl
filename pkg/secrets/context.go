// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package secrets

import (
	"context"
	"os"
	"strings"
)

type storeContextKey struct{}

// WithStore returns a new context carrying store.
func WithStore(ctx context.Context, st Store) context.Context {
	if st == nil {
		return ctx
	}
	if s, ok := st.(*store); ok && s == nil {
		return ctx
	}
	return context.WithValue(ctx, storeContextKey{}, st)
}

// FromContext retrieves the secret Store attached to ctx, or nil if none is set.
func FromContext(ctx context.Context) Store {
	if ctx == nil {
		return nil
	}
	store, _ := ctx.Value(storeContextKey{}).(Store)
	return store
}

// UsableContextStore returns the Store attached to ctx when it is either an
// explicitly constructed/injected store (custom Store implementation, a Store
// configured with explicit target options, or a default secrets.New() instance
// without automatic root orphan-cleanup bootstrap) or an automatically
// initialized default store whose binary scope and secure-keyring policy match
// binaryName.
func UsableContextStore(ctx context.Context, binaryName string) Store {
	candidate := FromContext(ctx)
	if candidate == nil {
		return nil
	}
	s, isBuiltin := candidate.(*store)
	if isBuiltin && s == nil {
		return nil
	}
	if !isBuiltin || s.explicitTarget || !s.cleanOrphans {
		return candidate
	}

	binName := resolveBinaryName(binaryName)
	if s.binaryName != binName {
		return nil
	}
	if envVal, ok := os.LookupEnv(requireSecureEnvVarNormalized(binName)); ok && strings.TrimSpace(envVal) != "" {
		wantSecure := strings.EqualFold(strings.TrimSpace(envVal), "true")
		if wantSecure && !s.requireSecure && s.keyringBackend != KeyringBackendOS {
			return nil
		}
	}
	return candidate
}
