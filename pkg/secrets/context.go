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
	if ro, ok := st.(*readOnlyStore); ok && ro == nil {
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
// configured with explicit directory/keyring target options, or a secrets.New()
// instance created without WithAutoScoped(true)) or an automatically
// initialized store whose binary scope and secure-keyring policy match
// binaryName.
func UsableContextStore(ctx context.Context, binaryName string) Store {
	candidate := FromContext(ctx)
	if candidate == nil {
		return nil
	}
	if ro, isRO := candidate.(*readOnlyStore); isRO {
		if ro == nil {
			return nil
		}
		if ro.inner == nil {
			return candidate
		}
		if !isBuiltinStoreUsable(ro.inner, binaryName) {
			return nil
		}
		return candidate
	}
	s, isBuiltin := candidate.(*store)
	if isBuiltin && s == nil {
		return nil
	}
	if !isBuiltin {
		return candidate
	}
	if !isBuiltinStoreUsable(s, binaryName) {
		return nil
	}
	return candidate
}

func isBuiltinStoreUsable(s *store, binaryName string) bool {
	if s.explicitTarget || !s.autoScoped {
		return true
	}
	binName := resolveBinaryName(binaryName)
	if s.binaryName != binName {
		return false
	}
	if envVal, ok := os.LookupEnv(requireSecureEnvVarNormalized(binName)); ok && strings.TrimSpace(envVal) != "" {
		wantSecure := strings.EqualFold(strings.TrimSpace(envVal), "true")
		if wantSecure && !s.requireSecure && s.keyringBackend != KeyringBackendOS {
			return false
		}
	}
	return true
}

// ReadOnlyView returns a non-mutating Store view backed by st that preserves
// st's target directory, master key, and keyring backend while suppressing
// corrupt-file deletion during Get and rejecting Set, Delete, and Rotate with
// ErrReadOnlyStore. Returns nil when st is nil.
func ReadOnlyView(st Store) Store {
	if st == nil {
		return nil
	}
	if ro, ok := st.(*readOnlyStore); ok {
		if ro == nil {
			return nil
		}
		return ro
	}
	if s, ok := st.(*store); ok {
		if s == nil {
			return nil
		}
		if s.readOnly {
			return s
		}
		return &readOnlyStore{inner: s}
	}
	return &readOnlyStore{ext: st}
}

type readOnlyStore struct {
	inner *store
	ext   Store
}

func (r *readOnlyStore) isReadOnly() bool {
	return r != nil
}

func (r *readOnlyStore) SecretsDir() string {
	if r.inner != nil {
		return r.inner.SecretsDir()
	}
	if dp, ok := r.ext.(interface{ SecretsDir() string }); ok {
		return dp.SecretsDir()
	}
	return ""
}

func (r *readOnlyStore) Get(ctx context.Context, name string) ([]byte, error) {
	if r.inner != nil {
		return r.inner.get(ctx, name, false)
	}
	return r.ext.Get(ctx, name)
}

func (r *readOnlyStore) Set(ctx context.Context, _ string, _ []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return ErrReadOnlyStore
}

func (r *readOnlyStore) Delete(ctx context.Context, _ string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return ErrReadOnlyStore
}

func (r *readOnlyStore) List(ctx context.Context) ([]string, error) {
	if r.inner != nil {
		return r.inner.List(ctx)
	}
	return r.ext.List(ctx)
}

func (r *readOnlyStore) Exists(ctx context.Context, name string) (bool, error) {
	if r.inner != nil {
		return r.inner.Exists(ctx, name)
	}
	return r.ext.Exists(ctx, name)
}

func (r *readOnlyStore) Rotate(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return ErrReadOnlyStore
}

func (r *readOnlyStore) KeyringBackend() string {
	if r.inner != nil {
		return r.inner.KeyringBackend()
	}
	return r.ext.KeyringBackend()
}
