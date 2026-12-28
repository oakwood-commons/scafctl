// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package secrets

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/go-logr/logr"
)

// store implements the Store interface.
type store struct {
	binaryName     string
	keyringService string
	secretsDir     string
	keyring        Keyring
	masterKey      []byte
	logger         logr.Logger
	keyringBackend string
	cleanOrphans   bool
	readOnly       bool
	requireSecure  bool
	autoScoped     bool
	explicitTarget bool
	mu             sync.RWMutex
}

// newStore creates a new store with the given options.
func newStore(opts ...Option) (*store, error) {
	return newStoreWithContext(context.Background(), opts...)
}

func newStoreWithContext(ctx context.Context, opts ...Option) (*store, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	cfg := defaultConfig()
	for _, opt := range opts {
		opt(cfg)
	}

	binName := resolveBinaryName(cfg.binaryName)
	keyringService := binName

	requireSecure := cfg.requireSecureKeyring
	if !cfg.requireSecureKeyringSet {
		requireSecure = strings.EqualFold(strings.TrimSpace(os.Getenv(requireSecureEnvVarNormalized(binName))), "true")
	}

	// Determine secrets directory
	secretsDir := cfg.secretsDir
	if secretsDir == "" {
		if cfg.readOnly {
			secretsDir = secretsDirPathNormalized(binName)
		} else {
			var err error
			secretsDir, err = getSecretsDirForNormalized(binName)
			if err != nil {
				return nil, fmt.Errorf("determining secrets directory: %w", err)
			}
		}
	}

	// Ensure secrets directory exists unless opened read-only
	if !cfg.readOnly {
		if err := ensureSecretsDir(secretsDir); err != nil {
			return nil, fmt.Errorf("ensuring secrets directory: %w", err)
		}
	}

	// Set up keyring
	keyring := cfg.keyring
	if keyring == nil {
		keyring = newDefaultKeyringForNormalized(binName)
	}

	s := &store{
		binaryName:     binName,
		keyringService: keyringService,
		secretsDir:     secretsDir,
		keyring:        keyring,
		logger:         cfg.logger,
		cleanOrphans:   cfg.cleanOrphans && !cfg.readOnly,
		readOnly:       cfg.readOnly,
		requireSecure:  requireSecure,
		autoScoped:     cfg.autoScoped,
		explicitTarget: cfg.secretsDirExplicit || cfg.keyringExplicit,
	}

	// Initialize master key
	if err := s.initMasterKey(ctx); err != nil {
		return nil, fmt.Errorf("initializing master key: %w", err)
	}

	// Capture which keyring backend was used
	if ck, ok := keyring.(*chainKeyring); ok {
		s.keyringBackend = ck.Backend()
	}

	// Warn when falling back to an insecure backend — the master encryption key is stored
	// in a plaintext file or environment variable rather than the OS keychain.
	if s.keyringBackend == KeyringBackendFile || s.keyringBackend == KeyringBackendEnv {
		if requireSecure {
			return nil, fmt.Errorf(
				"OS keyring is unavailable and settings.requireSecureKeyring is enabled; "+
					"insecure keyring backend %q would be used — refusing to proceed. "+
					"Ensure the OS keychain (Keychain/Credential Manager/Secret Service) is accessible, "+
					"or set settings.requireSecureKeyring: false to allow insecure fallback",
				s.keyringBackend,
			)
		}
		s.logger.Info("WARNING: using insecure keyring backend; master key is not protected by OS keychain",
			"backend", s.keyringBackend,
			"recommendation", "ensure the OS keyring (Keychain/Credential Manager/Secret Service) is available for production use",
		)
	}

	return s, nil
}

// SecretsDir returns the filesystem directory backing this secret store.
func (s *store) SecretsDir() string {
	return s.secretsDir
}

// initMasterKey retrieves or creates the master encryption key.
// If the key doesn't exist in the keyring:
//   - If there are existing secrets and cleanOrphans is enabled, they are deleted
//   - A new key is generated and stored in the keyring
func (s *store) initMasterKey(ctx context.Context) error {
	// Try to get existing master key
	key, err := GetMasterKeyFromKeyringFor(s.keyring, s.keyringService)
	if err == nil {
		s.masterKey = key
		s.logger.V(1).Info("loaded existing master key from keyring")
		return nil
	}

	// Key not found - need to generate a new one
	if !errors.Is(err, ErrKeyNotFound) {
		// Some other error occurred
		return fmt.Errorf("accessing keyring: %w", err)
	}

	s.logger.V(1).Info("master key not found in keyring, checking for orphaned secrets")

	if s.readOnly {
		existingSecrets, listErr := listSecrets(s.secretsDir)
		if listErr != nil {
			return fmt.Errorf("listing existing secrets: %w", listErr)
		}
		if len(existingSecrets) > 0 {
			return fmt.Errorf("%w: %d secret(s) encrypted with a missing master key in %s",
				ErrOrphanedSecrets, len(existingSecrets), s.secretsDir)
		}
		return nil
	}

	unlockDir, dirExists, lockErr := acquireDirMutationLock(ctx, s.secretsDir)
	if lockErr != nil {
		return fmt.Errorf("locking secrets directory: %w", lockErr)
	}
	defer unlockDir()

	// Re-check keyring under the directory lock in case another process just
	// initialized the master key concurrently.
	if existingKey, retryErr := GetMasterKeyFromKeyringFor(s.keyring, s.keyringService); retryErr == nil {
		s.masterKey = existingKey
		s.logger.V(1).Info("loaded master key initialized concurrently from keyring")
		return nil
	} else if !errors.Is(retryErr, ErrKeyNotFound) {
		return fmt.Errorf("accessing keyring: %w", retryErr)
	}

	// Check if there are existing secrets (orphaned due to lost key)
	existingSecrets, err := listSecrets(s.secretsDir)
	if err != nil {
		return fmt.Errorf("listing existing secrets: %w", err)
	}

	if len(existingSecrets) > 0 && !s.cleanOrphans {
		return fmt.Errorf("%w: %d secret(s) encrypted with a lost master key in %s; "+
			"use WithOrphanCleanup(true) to auto-delete or manually remove the directory",
			ErrOrphanedSecrets, len(existingSecrets), s.secretsDir)
	}

	// Generate new master key
	newKey, err := generateMasterKey()
	if err != nil {
		return fmt.Errorf("generating master key: %w", err)
	}

	// Store in keyring before deleting any orphaned files so a failed or refused
	// keyring write leaves existing files intact.
	if err := s.storeMasterKey(newKey); err != nil {
		return err
	}

	if len(existingSecrets) > 0 && dirExists {
		s.logger.Info(fmt.Sprintf("WARNING: found orphaned secrets due to missing master key — these secrets "+
			"are no longer decryptable and will be deleted. This typically happens after an OS "+
			"keychain reset or reinstall. Use '%s secrets export' before clearing the keychain "+
			"to create a recoverable backup.", s.binaryName),
			"count", len(existingSecrets),
			"secretsDir", s.secretsDir,
		)

		if delErr := deleteAllSecrets(s.secretsDir); delErr != nil {
			return fmt.Errorf("deleting orphaned secrets: %w", delErr)
		}
	}

	s.masterKey = newKey
	s.logger.V(1).Info("generated and stored new master key")

	return nil
}

// KeyringBackend returns the identifier of the keyring backend used.
func (s *store) KeyringBackend() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.keyringBackend
}

// Get retrieves a secret by name.
func (s *store) Get(ctx context.Context, name string) ([]byte, error) {
	return s.get(ctx, name, !s.readOnly)
}

func (s *store) get(ctx context.Context, name string, deleteCorrupted bool) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	if err := ValidateName(name); err != nil {
		return nil, err
	}

	s.mu.RLock()
	encryptedData, err := readSecret(s.secretsDir, name)
	if err != nil {
		s.mu.RUnlock()
		return nil, err
	}
	if len(s.masterKey) == 0 {
		s.mu.RUnlock()
		return nil, ErrKeyNotFound
	}
	plaintext, err := decrypt(s.masterKey, encryptedData)
	s.mu.RUnlock()

	if err != nil {
		s.logger.Error(err, "failed to decrypt secret, file may be corrupted", "name", name)

		// Delete corrupted file and its metadata under write + interprocess lock unless opened read-only
		if deleteCorrupted {
			s.mu.Lock()
			unlockDir, dirExists, lockErr := acquireDirMutationLock(context.WithoutCancel(ctx), s.secretsDir)
			if lockErr != nil {
				s.logger.Error(lockErr, "failed to lock secrets directory for corrupted secret cleanup", "name", name)
			} else {
				if dirExists {
					if cur, readErr := readSecret(s.secretsDir, name); readErr == nil && bytes.Equal(cur, encryptedData) {
						if delErr := deleteSecret(s.secretsDir, name); delErr != nil {
							s.logger.Error(delErr, "failed to delete corrupted secret file", "name", name)
						} else if metaErr := deleteSecretMetadata(s.secretsDir, name); metaErr != nil {
							s.logger.Error(metaErr, "failed to delete corrupted secret metadata", "name", name)
						}
					}
				}
				unlockDir()
			}
			s.mu.Unlock()
		}

		return nil, NewCorruptedSecretError(name, "decryption failed", err)
	}

	return plaintext, nil
}

// Set stores a secret.
func (s *store) Set(ctx context.Context, name string, value []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.readOnly {
		return ErrReadOnlyStore
	}

	if err := ValidateName(name); err != nil {
		return err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	// Encrypt
	encryptedData, err := encrypt(s.masterKey, value)
	if err != nil {
		return fmt.Errorf("encrypting secret: %w", err)
	}

	unlockDir, _, err := acquireDirMutationLock(ctx, s.secretsDir)
	if err != nil {
		return fmt.Errorf("locking secrets directory: %w", err)
	}
	defer unlockDir()

	existedBefore, err := secretExists(s.secretsDir, name)
	if err != nil {
		return fmt.Errorf("checking secret existence: %w", err)
	}

	// Write to file
	if err := writeSecret(s.secretsDir, name, encryptedData); err != nil {
		return fmt.Errorf("writing secret: %w", err)
	}

	if err := syncMetadataOnSecretWrite(s.secretsDir, name, existedBefore, time.Now()); err != nil {
		s.logger.V(1).Info("failed to sync secret metadata on write", "name", name, "error", err)
	}

	s.logger.V(1).Info("stored secret", "name", name, "size", len(value))

	return nil
}

// Delete removes a secret.
func (s *store) Delete(ctx context.Context, name string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.readOnly {
		return ErrReadOnlyStore
	}

	if err := ValidateName(name); err != nil {
		return err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	unlockDir, dirExists, err := acquireDirMutationLock(ctx, s.secretsDir)
	if err != nil {
		return fmt.Errorf("locking secrets directory: %w", err)
	}
	defer unlockDir()

	if dirExists {
		if err := deleteSecret(s.secretsDir, name); err != nil {
			return fmt.Errorf("deleting secret: %w", err)
		}

		if err := deleteSecretMetadata(s.secretsDir, name); err != nil {
			return fmt.Errorf("deleting secret metadata: %w", err)
		}
	}

	s.logger.V(1).Info("deleted secret", "name", name)

	return nil
}

// List returns the names of all stored secrets.
func (s *store) List(ctx context.Context) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	names, err := listSecrets(s.secretsDir)
	if err != nil {
		return nil, fmt.Errorf("listing secrets: %w", err)
	}

	return names, nil
}

// Exists checks if a secret exists.
func (s *store) Exists(ctx context.Context, name string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}

	if err := ValidateName(name); err != nil {
		return false, err
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	exists, err := secretExists(s.secretsDir, name)
	if err != nil {
		return false, fmt.Errorf("checking secret existence: %w", err)
	}

	return exists, nil
}

// Rotate rotates the master encryption key by re-encrypting all secrets.
// This operation is atomic - if any step fails, all secrets are preserved
// with the original key and the keyring is unchanged.
func (s *store) Rotate(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.readOnly {
		return ErrReadOnlyStore
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	unlockDir, _, err := acquireDirMutationLock(ctx, s.secretsDir)
	if err != nil {
		return fmt.Errorf("locking secrets directory: %w", err)
	}
	defer unlockDir()

	s.logger.Info("starting master key rotation")

	// Step 1: List all secrets
	names, err := listSecrets(s.secretsDir)
	if err != nil {
		return fmt.Errorf("listing secrets: %w", err)
	}

	if len(names) == 0 {
		s.logger.Info("no secrets to rotate")
		// Still rotate the key even if no secrets exist
	}

	// Step 2: Read and decrypt all secrets with current key
	type secretData struct {
		name      string
		plaintext []byte
	}
	secrets := make([]secretData, 0, len(names))

	for _, name := range names {
		// Read encrypted data
		encryptedData, err := readSecret(s.secretsDir, name)
		if err != nil {
			return fmt.Errorf("reading secret %s: %w", name, err)
		}

		// Decrypt with current master key
		plaintext, err := decrypt(s.masterKey, encryptedData)
		if err != nil {
			s.logger.Error(err, "failed to decrypt secret during rotation", "name", name)
			return fmt.Errorf("decrypting secret %s: %w", name, err)
		}

		secrets = append(secrets, secretData{
			name:      name,
			plaintext: plaintext,
		})
	}

	s.logger.V(1).Info("decrypted all secrets with current key", "count", len(secrets))

	// Step 3: Generate new master key
	newKey, err := generateMasterKey()
	if err != nil {
		return fmt.Errorf("generating new master key: %w", err)
	}

	s.logger.V(1).Info("generated new master key")

	// Step 4: Re-encrypt all secrets with new key
	// We'll collect all encrypted data before writing to maintain atomicity
	type encryptedSecret struct {
		name          string
		encryptedData []byte
	}
	reencrypted := make([]encryptedSecret, 0, len(secrets))

	for _, secret := range secrets {
		encryptedData, err := encrypt(newKey, secret.plaintext)
		if err != nil {
			return fmt.Errorf("re-encrypting secret %s: %w", secret.name, err)
		}

		reencrypted = append(reencrypted, encryptedSecret{
			name:          secret.name,
			encryptedData: encryptedData,
		})
	}

	s.logger.V(1).Info("re-encrypted all secrets with new key", "count", len(reencrypted))

	// Step 5: Write re-encrypted secrets atomically
	// If any write fails, we need to rollback all changes
	var written []string
	var writeErr error

	for _, encrypted := range reencrypted {
		if err := writeSecret(s.secretsDir, encrypted.name, encrypted.encryptedData); err != nil {
			writeErr = fmt.Errorf("writing re-encrypted secret %s: %w", encrypted.name, err)
			break
		}
		written = append(written, encrypted.name)
	}

	// If write failed, rollback by re-encrypting with old key
	if writeErr != nil {
		s.logger.Error(writeErr, "failed to write re-encrypted secret, rolling back")

		for _, name := range written {
			// Find original plaintext
			var plaintext []byte
			for _, secret := range secrets {
				if secret.name == name {
					plaintext = secret.plaintext
					break
				}
			}

			// Re-encrypt with old key
			encryptedData, err := encrypt(s.masterKey, plaintext)
			if err != nil {
				s.logger.Error(err, "failed to re-encrypt during rollback", "name", name)
				continue
			}

			// Write back
			if err := writeSecret(s.secretsDir, name, encryptedData); err != nil {
				s.logger.Error(err, "failed to write during rollback", "name", name)
			}
		}

		return writeErr
	}

	// Step 6: Update keyring with new key
	if err := s.storeMasterKey(newKey); err != nil {
		s.logger.Error(err, "failed to update keyring, rolling back all secrets")

		// Rollback all secrets to old key
		for _, secret := range secrets {
			encryptedData, err := encrypt(s.masterKey, secret.plaintext)
			if err != nil {
				s.logger.Error(err, "failed to re-encrypt during keyring rollback", "name", secret.name)
				continue
			}

			if err := writeSecret(s.secretsDir, secret.name, encryptedData); err != nil {
				s.logger.Error(err, "failed to write during keyring rollback", "name", secret.name)
			}
		}

		return fmt.Errorf("updating keyring: %w", err)
	}

	s.logger.V(1).Info("updated keyring with new master key")

	// Step 7: Update in-memory master key
	s.masterKey = newKey

	s.logger.Info("master key rotation completed successfully", "secrets_rotated", len(secrets))

	return nil
}

func (s *store) storeMasterKey(newKey []byte) error {
	if ck, ok := s.keyring.(*chainKeyring); ok && (s.requireSecure || s.keyringBackend == KeyringBackendOS) {
		encoded := base64.StdEncoding.EncodeToString(newKey)
		if setErr := ck.setSecureOnly(s.keyringService, KeyringMasterKeyAccount, encoded); setErr != nil {
			if errors.Is(setErr, ErrKeyringUnavailable) {
				if s.requireSecure {
					return fmt.Errorf(
						"OS keyring is unavailable and settings.requireSecureKeyring is enabled; "+
							"insecure keyring backend %q would be used — refusing to proceed. "+
							"Ensure the OS keychain (Keychain/Credential Manager/Secret Service) is accessible, "+
							"or set settings.requireSecureKeyring: false to allow insecure fallback",
						KeyringBackendFile,
					)
				}
				return fmt.Errorf(
					"refusing to downgrade master key from %q keyring to fallback backend %q: %w",
					KeyringBackendOS, KeyringBackendFile, setErr,
				)
			}
			return fmt.Errorf("storing master key in keyring: %w", setErr)
		}
		s.keyringBackend = ck.Backend()
		return nil
	}
	if err := SetMasterKeyInKeyringFor(s.keyring, s.keyringService, newKey); err != nil {
		return fmt.Errorf("storing master key in keyring: %w", err)
	}
	if ck, ok := s.keyring.(*chainKeyring); ok {
		s.keyringBackend = ck.Backend()
	}
	return nil
}

type readOnlyChecker interface {
	isReadOnly() bool
}

func (s *store) isReadOnly() bool {
	return s != nil && s.readOnly
}

// IsReadOnly reports whether s is a non-mutating read-only store (opened via
// WithReadOnly(true) or wrapped via ReadOnlyView).
func IsReadOnly(s Store) bool {
	if rc, ok := s.(readOnlyChecker); ok {
		return rc.isReadOnly()
	}
	return false
}
