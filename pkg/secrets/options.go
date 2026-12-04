// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package secrets

import (
	"os"
	"strings"

	"github.com/go-logr/logr"
	"github.com/oakwood-commons/scafctl/pkg/paths"
	"github.com/oakwood-commons/scafctl/pkg/settings"
)

// config holds the configuration for the secrets Store.
type config struct {
	binaryName              string
	secretsDir              string
	secretsDirExplicit      bool
	keyring                 Keyring
	keyringExplicit         bool
	logger                  logr.Logger
	requireSecureKeyring    bool
	requireSecureKeyringSet bool
	cleanOrphans            bool
	readOnly                bool
	autoScoped              bool
}

// resolveBinaryName normalizes binaryName into a canonical identifier via
// settings.SanitizeBinaryName, falling back to paths.AppName() when empty.
func resolveBinaryName(binaryName string) string {
	trimmed := strings.TrimSpace(binaryName)
	if trimmed == "" {
		return settings.SanitizeBinaryName(strings.TrimSpace(paths.AppName()))
	}
	return settings.SanitizeBinaryName(trimmed)
}

func secretKeyEnvVarNormalized(binName string) string {
	return settings.SafeEnvPrefix(binName) + "_SECRET_KEY"
}

func dirEnvVarNormalized(binName string) string {
	return settings.SafeEnvPrefix(binName) + "_SECRETS_DIR"
}

func requireSecureEnvVarNormalized(binName string) string {
	return settings.SafeEnvPrefix(binName) + "_REQUIRE_SECURE_KEYRING"
}

// SecretKeyEnvVar returns the master-key fallback environment variable name for binaryName.
func SecretKeyEnvVar(binaryName string) string {
	return secretKeyEnvVarNormalized(resolveBinaryName(binaryName))
}

// DirEnvVar returns the secrets-directory override environment variable name for binaryName.
func DirEnvVar(binaryName string) string {
	return dirEnvVarNormalized(resolveBinaryName(binaryName))
}

// RequireSecureKeyringEnvVar returns the require-secure-keyring environment variable name for binaryName.
func RequireSecureKeyringEnvVar(binaryName string) string {
	return requireSecureEnvVarNormalized(resolveBinaryName(binaryName))
}

// EffectiveRequireSecureKeyring returns the effective secure-keyring requirement
// for binaryName, giving precedence to non-empty <BINARY>_REQUIRE_SECURE_KEYRING
// over fallback.
func EffectiveRequireSecureKeyring(binaryName string, fallback bool) bool {
	if envVal, ok := os.LookupEnv(RequireSecureKeyringEnvVar(binaryName)); ok && strings.TrimSpace(envVal) != "" {
		return strings.EqualFold(strings.TrimSpace(envVal), "true")
	}
	return fallback
}

// KeyringServiceFor returns the OS keyring service name for binaryName.
func KeyringServiceFor(binaryName string) string {
	return resolveBinaryName(binaryName)
}

// defaultConfig returns a config with default values.
func defaultConfig() *config {
	return &config{
		binaryName:           "",
		secretsDir:           "", // Will be determined by platform if empty
		keyring:              nil,
		logger:               logr.Discard(),
		requireSecureKeyring: strings.EqualFold(strings.TrimSpace(os.Getenv(RequireSecureKeyringEnvVar(""))), "true"),
		cleanOrphans:         false,
	}
}

// Option configures the Store.
type Option func(*config)

// WithBinaryName scopes default XDG paths, environment variable prefixes, and
// the OS keyring service name to the given CLI binary name. When empty, the
// default application name is used.
func WithBinaryName(name string) Option {
	return func(c *config) {
		c.binaryName = name
	}
}

// WithSecretsDir overrides the default secrets directory.
// If empty, the XDG-compliant default will be used:
//   - Linux: ~/.local/share/<binary>/secrets/ (XDG_DATA_HOME)
//   - macOS: ~/.local/share/<binary>/secrets/
//   - Windows: %LOCALAPPDATA%\<binary>\secrets\
//
// This can also be overridden by the <BINARY>_SECRETS_DIR environment variable.
func WithSecretsDir(dir string) Option {
	return func(c *config) {
		c.secretsDir = dir
		c.secretsDirExplicit = dir != ""
	}
}

// WithKeyring sets a custom keyring implementation.
// This is primarily useful for testing or for environments where
// the OS keyring is not available.
func WithKeyring(kr Keyring) Option {
	return func(c *config) {
		c.keyring = kr
		c.keyringExplicit = kr != nil
	}
}

// WithLogger sets the logger for the Store.
// If not set, a discard logger is used.
func WithLogger(logger logr.Logger) Option {
	return func(c *config) {
		c.logger = logger
	}
}

// WithRequireSecureKeyring makes store initialization fail if the OS keyring
// is unavailable and the store would have to fall back to an insecure file-based
// or environment-variable-based master key. Enable this in production or shared
// environments to prevent silent degradation of secret protection.
func WithRequireSecureKeyring(require bool) Option {
	return func(c *config) {
		c.requireSecureKeyring = require
		c.requireSecureKeyringSet = true
	}
}

// WithOrphanCleanup controls whether orphaned secrets (encrypted with a lost
// master key) are automatically deleted during store initialization. When false
// (the default), initialization returns an error if orphaned secrets are detected,
// allowing the caller to decide how to proceed.
func WithOrphanCleanup(clean bool) Option {
	return func(c *config) {
		c.cleanOrphans = clean
	}
}

// WithReadOnly opens the secrets store in non-mutating diagnostic mode:
// the secrets directory is not created or chmodded on disk, a missing master
// key neither deletes existing encrypted files nor generates or persists a new
// master key, decryption errors during Get do not delete encrypted files, and
// mutating operations (Set, SetMetadata, Delete, Rotate) return ErrReadOnlyStore.
func WithReadOnly(readOnly bool) Option {
	return func(c *config) {
		c.readOnly = readOnly
	}
}

// WithAutoScoped marks the store as an automatically initialized default store
// for its configured binary scope rather than a caller-injected target
// override. UsableContextStore enforces binaryName and secure-keyring matching
// on auto-scoped stores (including when wrapped in ReadOnlyView).
func WithAutoScoped(autoScoped bool) Option {
	return func(c *config) {
		c.autoScoped = autoScoped
	}
}

// Keyring defines the interface for keyring operations.
// This interface abstracts the OS keychain to allow for testing
// and alternative implementations.
type Keyring interface {
	// Get retrieves a value from the keyring.
	// Returns an error if the key does not exist or cannot be accessed.
	Get(service, account string) (string, error)

	// Set stores a value in the keyring.
	// Creates or updates the existing value.
	Set(service, account, value string) error

	// Delete removes a value from the keyring.
	// Returns an error if the key does not exist or cannot be deleted.
	Delete(service, account string) error
}
