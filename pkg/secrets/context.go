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
	if l, ok := st.(*lazyStore); ok && l == nil {
		return ctx
	}
	if ro, ok := st.(*readOnlyStore); ok && ro == nil {
		return ctx
	}
	if rom, ok := st.(*readOnlyMetadataStore); ok && (rom == nil || rom.readOnlyStore == nil) {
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
	if rom, isROM := candidate.(*readOnlyMetadataStore); isROM {
		if rom == nil || rom.readOnlyStore == nil {
			return nil
		}
		if rom.inner != nil && !isBuiltinStoreUsable(rom.inner, binaryName) {
			return nil
		}
		if rom.lazy != nil && !isLazyStoreUsable(rom.lazy, binaryName) {
			return nil
		}
		return candidate
	}
	if ro, isRO := candidate.(*readOnlyStore); isRO {
		if ro == nil {
			return nil
		}
		if ro.inner != nil && !isBuiltinStoreUsable(ro.inner, binaryName) {
			return nil
		}
		if ro.lazy != nil && !isLazyStoreUsable(ro.lazy, binaryName) {
			return nil
		}
		return candidate
	}
	if l, isLazy := candidate.(*lazyStore); isLazy {
		if l == nil || !isLazyStoreUsable(l, binaryName) {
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

func isLazyStoreUsable(l *lazyStore, binaryName string) bool {
	if st := l.ptr.Load(); st != nil {
		return isBuiltinStoreUsable(st, binaryName)
	}
	if l.explicitTarget || !l.autoScoped {
		return true
	}
	binName := resolveBinaryName(binaryName)
	if l.binaryName != binName {
		return false
	}
	if envVal, ok := os.LookupEnv(requireSecureEnvVarNormalized(binName)); ok && strings.TrimSpace(envVal) != "" {
		wantSecure := strings.EqualFold(strings.TrimSpace(envVal), "true")
		if wantSecure && !l.satisfiesSecure() {
			return false
		}
	}
	return true
}

// IsAutoScoped reports whether st is an automatically initialized default CLI/MCP
// store (created via WithAutoScoped(true) without explicit directory/keyring target
// overrides) rather than an explicitly injected custom or targeted Store.
func IsAutoScoped(st Store) bool {
	switch v := st.(type) {
	case *store:
		return v != nil && v.autoScoped && !v.explicitTarget
	case *lazyStore:
		return v != nil && v.autoScoped && !v.explicitTarget
	case *readOnlyStore:
		if v == nil {
			return false
		}
		if v.inner != nil {
			return v.inner.autoScoped && !v.inner.explicitTarget
		}
		if v.lazy != nil {
			return v.lazy.autoScoped && !v.lazy.explicitTarget
		}
		return IsAutoScoped(v.ext)
	case *readOnlyMetadataStore:
		if v == nil || v.readOnlyStore == nil {
			return false
		}
		return IsAutoScoped(v.readOnlyStore)
	default:
		return false
	}
}

// SatisfiesSecureKeyring reports whether st satisfies requireSecure without
// forcing an uninitialized lazy store to touch the OS keyring.
func SatisfiesSecureKeyring(st Store, requireSecure bool) bool {
	if !requireSecure {
		return true
	}
	if st == nil {
		return false
	}
	switch v := st.(type) {
	case *lazyStore:
		return v.satisfiesSecure()
	case *readOnlyStore:
		if v == nil {
			return false
		}
		if v.lazy != nil {
			return SatisfiesSecureKeyring(v.lazy, requireSecure)
		}
		if v.inner != nil {
			backend := v.inner.KeyringBackend()
			return backend != KeyringBackendFile && backend != KeyringBackendEnv
		}
		return SatisfiesSecureKeyring(v.ext, requireSecure)
	case *readOnlyMetadataStore:
		if v == nil || v.readOnlyStore == nil {
			return false
		}
		return SatisfiesSecureKeyring(v.readOnlyStore, requireSecure)
	default:
		backend := st.KeyringBackend()
		return backend != KeyringBackendFile && backend != KeyringBackendEnv
	}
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
		if wantSecure && !s.requireSecure && s.KeyringBackend() != KeyringBackendOS {
			return false
		}
	}
	return true
}

// ReadOnlyView returns a non-mutating Store view backed by st that preserves
// st's target directory, master key, keyring backend, and optional
// MetadataStore capability while suppressing corrupt-file deletion during Get
// and rejecting Set, SetMetadata, Delete, and Rotate with ErrReadOnlyStore.
// Returns nil when st is nil.
func ReadOnlyView(st Store) Store {
	if st == nil {
		return nil
	}
	if rom, ok := st.(*readOnlyMetadataStore); ok {
		if rom == nil || rom.readOnlyStore == nil {
			return nil
		}
		return rom
	}
	if ro, ok := st.(*readOnlyStore); ok {
		if ro == nil {
			return nil
		}
		return ro
	}
	if l, ok := st.(*lazyStore); ok {
		if l == nil {
			return nil
		}
		if l.readOnly {
			return l
		}
		return &readOnlyMetadataStore{readOnlyStore: &readOnlyStore{lazy: l}}
	}
	if s, ok := st.(*store); ok {
		if s == nil {
			return nil
		}
		if s.readOnly {
			return s
		}
		return &readOnlyMetadataStore{readOnlyStore: &readOnlyStore{inner: s}}
	}
	if ms, ok := st.(MetadataStore); ok {
		return &readOnlyMetadataStore{
			readOnlyStore: &readOnlyStore{ext: st},
			extMeta:       ms,
		}
	}
	return &readOnlyStore{ext: st}
}

type readOnlyStore struct {
	inner *store
	lazy  *lazyStore
	ext   Store
}

func (r *readOnlyStore) isReadOnly() bool {
	return r != nil
}

func (r *readOnlyStore) SecretsDir() string {
	if r.inner != nil {
		return r.inner.SecretsDir()
	}
	if r.lazy != nil {
		return r.lazy.SecretsDir()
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
	if r.lazy != nil {
		return r.lazy.get(ctx, name, true)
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
	if r.lazy != nil {
		return r.lazy.List(ctx)
	}
	return r.ext.List(ctx)
}

func (r *readOnlyStore) Exists(ctx context.Context, name string) (bool, error) {
	if r.inner != nil {
		return r.inner.Exists(ctx, name)
	}
	if r.lazy != nil {
		return r.lazy.Exists(ctx, name)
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
	if r.lazy != nil {
		return r.lazy.KeyringBackend()
	}
	return r.ext.KeyringBackend()
}

type readOnlyMetadataStore struct {
	*readOnlyStore
	extMeta MetadataStore
}

func (r *readOnlyMetadataStore) isReadOnly() bool {
	return r != nil && r.readOnlyStore != nil
}

func (r *readOnlyMetadataStore) GetMetadata(ctx context.Context, name string) (SecretMetadata, error) {
	if r.inner != nil {
		return r.inner.GetMetadata(ctx, name)
	}
	if r.lazy != nil {
		return r.lazy.GetMetadata(ctx, name)
	}
	return r.extMeta.GetMetadata(ctx, name)
}

func (r *readOnlyMetadataStore) SetMetadata(ctx context.Context, _ string, _ SecretMetadata) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return ErrReadOnlyStore
}

func (r *readOnlyMetadataStore) ListMetadata(ctx context.Context) (map[string]SecretMetadata, error) {
	if r.inner != nil {
		return r.inner.ListMetadata(ctx)
	}
	if r.lazy != nil {
		return r.lazy.ListMetadata(ctx)
	}
	return r.extMeta.ListMetadata(ctx)
}

// Verify readOnlyStore and readOnlyMetadataStore implement expected interfaces.
var (
	_ Store         = (*readOnlyStore)(nil)
	_ Store         = (*readOnlyMetadataStore)(nil)
	_ MetadataStore = (*readOnlyMetadataStore)(nil)
)
