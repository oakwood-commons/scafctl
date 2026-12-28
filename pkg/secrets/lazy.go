// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package secrets

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync/atomic"
)

// lazyStore defers master-key keyring access, directory creation, and orphan
// cleanup until an operation requires decrypting or mutating encrypted secrets.
// Discovery operations (List, ListMetadata, Exists, GetMetadata) and Get calls
// for non-existent secret names inspect the secrets directory read-only.
type lazyStore struct {
	opts               []Option
	binaryName         string
	secretsDir         string
	explicitSecretsDir bool
	readOnly           bool
	requireSecure      bool
	requireSecureSet   bool
	nonChainKeyring    bool
	autoScoped         bool
	explicitTarget     bool

	initSem chan struct{}
	ptr     atomic.Pointer[store]
}

func newLazyStore(opts ...Option) *lazyStore {
	cfg := defaultConfig()
	for _, opt := range opts {
		opt(cfg)
	}

	binName := resolveBinaryName(cfg.binaryName)
	requireSecure := cfg.requireSecureKeyring
	if !cfg.requireSecureKeyringSet {
		requireSecure = strings.EqualFold(strings.TrimSpace(os.Getenv(requireSecureEnvVarNormalized(binName))), "true")
	}
	_, isChain := cfg.keyring.(*chainKeyring)
	nonChainKR := cfg.keyring != nil && !isChain

	return &lazyStore{
		opts:               slices.Clone(opts),
		binaryName:         binName,
		secretsDir:         cfg.secretsDir,
		explicitSecretsDir: cfg.secretsDir != "",
		readOnly:           cfg.readOnly,
		requireSecure:      requireSecure,
		requireSecureSet:   cfg.requireSecureKeyringSet,
		nonChainKeyring:    nonChainKR,
		autoScoped:         cfg.autoScoped,
		explicitTarget:     cfg.secretsDirExplicit || cfg.keyringExplicit,
		initSem:            make(chan struct{}, 1),
	}
}

func (l *lazyStore) satisfiesSecure() bool {
	if l == nil {
		return false
	}
	if loaded := l.ptr.Load(); loaded != nil {
		backend := loaded.KeyringBackend()
		return backend != KeyringBackendFile && backend != KeyringBackendEnv
	}
	if l.nonChainKeyring {
		return true
	}
	if l.requireSecureSet {
		return l.requireSecure
	}
	return EffectiveRequireSecureKeyring(l.binaryName, false)
}

func (l *lazyStore) resolvedSecretsDir() string {
	if l.explicitSecretsDir {
		return l.secretsDir
	}
	return secretsDirPathNormalized(l.binaryName)
}

func (l *lazyStore) ensureStore(ctx context.Context) (*store, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if st := l.ptr.Load(); st != nil {
		return st, nil
	}
	select {
	case l.initSem <- struct{}{}:
		defer func() { <-l.initSem }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if st := l.ptr.Load(); st != nil {
		return st, nil
	}
	st, err := newStoreWithContext(ctx, l.opts...)
	if err != nil {
		return nil, err
	}
	l.ptr.Store(st)
	return st, nil
}

func (l *lazyStore) SecretsDir() string {
	if st := l.ptr.Load(); st != nil {
		return st.SecretsDir()
	}
	return l.resolvedSecretsDir()
}

func (l *lazyStore) isReadOnly() bool {
	return l != nil && l.readOnly
}

func (l *lazyStore) KeyringBackend() string {
	if st := l.ptr.Load(); st != nil {
		return st.KeyringBackend()
	}
	return ""
}

func (l *lazyStore) inspectExistingSecretOnDisk(name string) (bool, error) {
	dir := l.resolvedSecretsDir()
	info, err := os.Stat(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("checking secrets directory: %w", err)
	}
	if !info.IsDir() {
		return false, fmt.Errorf("secrets path exists but is not a directory: %s", dir)
	}
	return secretExists(dir, name)
}

func (l *lazyStore) Get(ctx context.Context, name string) ([]byte, error) {
	return l.get(ctx, name, l.readOnly)
}

func (l *lazyStore) get(ctx context.Context, name string, readOnlyAccess bool) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := ValidateName(name); err != nil {
		return nil, err
	}

	if st := l.ptr.Load(); st != nil {
		return st.get(ctx, name, !readOnlyAccess && !st.readOnly)
	}

	exists, err := l.inspectExistingSecretOnDisk(name)
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, ErrNotFound
	}

	if readOnlyAccess && !l.readOnly {
		roOpts := append(slices.Clone(l.opts), WithOrphanCleanup(false), WithReadOnly(true))
		roStore, initErr := newStoreWithContext(ctx, roOpts...)
		if initErr != nil {
			return nil, fmt.Errorf("initializing read-only secret store: %w", initErr)
		}
		return roStore.get(ctx, name, false)
	}

	st, err := l.ensureStore(ctx)
	if err != nil {
		return nil, err
	}
	return st.get(ctx, name, !readOnlyAccess && !st.readOnly)
}

func (l *lazyStore) Set(ctx context.Context, name string, value []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if l.readOnly {
		return ErrReadOnlyStore
	}
	if err := ValidateName(name); err != nil {
		return err
	}
	st, err := l.ensureStore(ctx)
	if err != nil {
		return err
	}
	return st.Set(ctx, name, value)
}

func (l *lazyStore) Delete(ctx context.Context, name string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if l.readOnly {
		return ErrReadOnlyStore
	}
	if err := ValidateName(name); err != nil {
		return err
	}
	st, err := l.ensureStore(ctx)
	if err != nil {
		return err
	}
	return st.Delete(ctx, name)
}

func (l *lazyStore) List(ctx context.Context) ([]string, error) {
	if st := l.ptr.Load(); st != nil {
		return st.List(ctx)
	}
	return listNamesReadOnly(ctx, l.opts...)
}

func (l *lazyStore) Exists(ctx context.Context, name string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if err := ValidateName(name); err != nil {
		return false, err
	}
	if st := l.ptr.Load(); st != nil {
		return st.Exists(ctx, name)
	}
	return l.inspectExistingSecretOnDisk(name)
}

func (l *lazyStore) Rotate(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if l.readOnly {
		return ErrReadOnlyStore
	}
	st, err := l.ensureStore(ctx)
	if err != nil {
		return err
	}
	return st.Rotate(ctx)
}

func (l *lazyStore) GetMetadata(ctx context.Context, name string) (SecretMetadata, error) {
	if err := ctx.Err(); err != nil {
		return SecretMetadata{}, err
	}
	if err := ValidateName(name); err != nil {
		return SecretMetadata{}, err
	}
	if st := l.ptr.Load(); st != nil {
		return st.GetMetadata(ctx, name)
	}
	exists, err := l.inspectExistingSecretOnDisk(name)
	if err != nil {
		return SecretMetadata{}, err
	}
	if !exists {
		return SecretMetadata{}, ErrNotFound
	}
	entries, err := readMetadataIndex(l.resolvedSecretsDir())
	if err != nil {
		return SecretMetadata{}, err
	}
	meta, ok := entries[name]
	if !ok {
		return SecretMetadata{}, ErrNotFound
	}
	return cloneMetadata(meta), nil
}

func (l *lazyStore) SetMetadata(ctx context.Context, name string, meta SecretMetadata) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if l.readOnly {
		return ErrReadOnlyStore
	}
	if err := ValidateName(name); err != nil {
		return err
	}
	if err := ValidateMetadata(meta); err != nil {
		return err
	}
	st, err := l.ensureStore(ctx)
	if err != nil {
		return err
	}
	return st.SetMetadata(ctx, name, meta)
}

func (l *lazyStore) ListMetadata(ctx context.Context) (map[string]SecretMetadata, error) {
	if st := l.ptr.Load(); st != nil {
		return st.ListMetadata(ctx)
	}
	return listMetadataReadOnly(ctx, l.opts...)
}

var (
	_ Store         = (*lazyStore)(nil)
	_ MetadataStore = (*lazyStore)(nil)
)
