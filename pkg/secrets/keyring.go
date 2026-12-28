// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package secrets

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/zalando/go-keyring"
)

const (
	// masterKeyFileName is the name of the file-based master key file.
	masterKeyFileName = "master.key"

	// KeyringBackendOS indicates the OS keyring was used.
	KeyringBackendOS = "os"

	// KeyringBackendEnv indicates the environment variable keyring was used.
	KeyringBackendEnv = "env"

	// KeyringBackendFile indicates the file-based keyring was used.
	KeyringBackendFile = "file"
)

const (
	// KeyringService is the service name used in the OS keyring.
	KeyringService = "scafctl"

	// KeyringMasterKeyAccount is the account name for the master encryption key.
	KeyringMasterKeyAccount = "master-key"

	// EnvSecretKey is the environment variable name for the fallback secret key.
	EnvSecretKey = "SCAFCTL_SECRET_KEY" //nolint:gosec // This is the env var name, not a credential

	// darwinSecurityBin is the macOS security CLI binary invoked for default-keychain discovery.
	darwinSecurityBin = "/usr/bin/security"

	// darwinSecurityTimeout bounds the non-interactive default-keychain lookup on macOS.
	darwinSecurityTimeout = 2 * time.Second
)

// ErrKeyNotFound is returned when a key is not found in the keyring.
var ErrKeyNotFound = errors.New("key not found in keyring")

// ErrKeyringUnavailable is returned when a keyring backend's underlying
// provider is entirely unavailable (as opposed to the key merely being
// absent). On Linux this is the common headless/WSL/CI case where the
// freedesktop Secret Service (org.freedesktop.secrets) is not running, so
// go-keyring returns a raw D-Bus "not provided by any .service files" error.
// Callers treat this as "this backend cannot serve requests" and fall through
// to the next backend in the chain, rather than failing hard.
var ErrKeyringUnavailable = errors.New("keyring provider unavailable")

// ErrKeyringReadOnly is returned by a backend that structurally cannot persist
// values (e.g. the environment-variable keyring, which reads SCAFCTL_SECRET_KEY
// but cannot write it back). chainKeyring.Set treats this as "skip this backend
// and try the next writable one" rather than a genuine hard failure.
var ErrKeyringReadOnly = errors.New("keyring backend is read-only")

// osKeyringUnavailableMarkers are substrings that identify errors from
// go-keyring/godbus or macOS Security.framework indicating the OS keyring
// provider is absent or has no configured default user keychain.
//
// We deliberately match only *service-unreachable* or *no-default-keychain*
// phrasings -- D-Bus activation failure, session-bus connection failure, and
// macOS missing-default-keychain errors -- and NOT permission/authorization
// or locked-keychain errors. A permission-denied or locked-keychain error
// (service or keychain present but access blocked) is a genuine hard failure
// and must NOT be misclassified as "unavailable" and silently downgraded to the
// file backend. For that reason we match the specific "connect:" failure
// suffixes rather than the bare "dial unix" prefix (which also appears in
// permission-denied dial errors). The bare service name "org.freedesktop.secrets"
// is likewise excluded because it appears in both activation-failure and
// permission-denied messages.
var osKeyringUnavailableMarkers = []string{
	"was not provided by any .service",         // D-Bus activation failure (no Secret Service)
	"connect: no such file or directory",       // session bus socket missing (no D-Bus session)
	"connect: connection refused",              // session bus present but refusing connections
	"The name org.freedesktop.secrets was not", // explicit activation-failure variant
	"A default keychain could not be found",    // macOS security CLI missing default user keychain
}

// isOSKeyringUnavailable reports whether err indicates the OS keyring provider
// is unavailable (missing Secret Service, unsupported platform) rather than the
// requested key simply being absent.
func isOSKeyringUnavailable(err error) bool {
	if err == nil {
		return false
	}
	// go-keyring exports this sentinel when the platform has no keyring at all.
	if errors.Is(err, keyring.ErrUnsupportedPlatform) {
		return true
	}
	msg := err.Error()
	for _, marker := range osKeyringUnavailableMarkers {
		if strings.Contains(msg, marker) {
			return true
		}
	}
	return false
}

type darwinKeychainOps struct {
	homeDir         func() (string, error)
	stat            func(string) (fs.FileInfo, error)
	defaultKeychain func(context.Context) ([]byte, error)
}

func parseDarwinDefaultKeychainOutput(out []byte) string {
	for _, line := range strings.Split(string(out), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		trimmed = strings.Trim(trimmed, `"`)
		return strings.TrimSpace(trimmed)
	}
	return ""
}

// checkDarwinKeychainAvailable verifies that a macOS user keychain exists on
// disk before go-keyring invokes /usr/bin/security, avoiding modal SecurityAgent
// dialogs in empty or headless HOME environments while failing closed on
// permission or unexpected errors. Read and delete operations fast-path regular
// login keychain files without spawning a subprocess; write operations ("set")
// always validate the configured default keychain via security(1) so a missing
// custom default cannot be masked by an unused login keychain file.
func checkDarwinKeychainAvailable(op string, ops darwinKeychainOps) error {
	home, err := ops.homeDir()
	if err != nil {
		return fmt.Errorf("%w: resolving user home directory: %w", ErrKeyringUnavailable, err)
	}
	home = strings.TrimSpace(home)
	if home == "" {
		return fmt.Errorf("%w: user home directory is empty", ErrKeyringUnavailable)
	}

	// Fast path: check standard macOS login keychain paths without spawning a subprocess
	// for non-write operations, while always failing closed on symlinks/permissions.
	for _, name := range []string{"login.keychain-db", "login.keychain"} {
		candidate := filepath.Join(home, "Library", "Keychains", name)
		info, statErr := ops.stat(candidate)
		if statErr == nil {
			if info.Mode().IsRegular() {
				if op != "set" {
					return nil
				}
				break
			}
			return NewKeyringError(op, fmt.Errorf("keychain path %q is not a regular file", candidate))
		}
		if errors.Is(statErr, fs.ErrNotExist) {
			continue
		}
		return NewKeyringError(op, fmt.Errorf("checking keychain path %q: %w", candidate, statErr))
	}

	// Fallback: honor custom default keychains configured via `security default-keychain -s`.
	ctx, cancel := context.WithTimeout(context.Background(), darwinSecurityTimeout)
	defer cancel()

	out, cmdErr := ops.defaultKeychain(ctx)
	outStr := strings.TrimSpace(string(out))
	if cmdErr != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(cmdErr, context.DeadlineExceeded) ||
			errors.Is(ctx.Err(), context.Canceled) || errors.Is(cmdErr, context.Canceled) {
			return NewKeyringError(op, fmt.Errorf("querying default macOS keychain timed out: %w", cmdErr))
		}
		if errors.Is(cmdErr, fs.ErrPermission) {
			return NewKeyringError(op, fmt.Errorf("executing %s: %w", darwinSecurityBin, cmdErr))
		}
		if errors.Is(cmdErr, fs.ErrNotExist) || errors.Is(cmdErr, exec.ErrNotFound) {
			return fmt.Errorf("%w: %s not found: %w", ErrKeyringUnavailable, darwinSecurityBin, cmdErr)
		}
		if strings.Contains(strings.ToLower(outStr), "could not be found") ||
			strings.Contains(strings.ToLower(cmdErr.Error()), "could not be found") ||
			isOSKeyringUnavailable(cmdErr) {
			return fmt.Errorf("%w: no default macOS user keychain: %w", ErrKeyringUnavailable, cmdErr)
		}
		if outStr != "" {
			return NewKeyringError(op, fmt.Errorf("querying default macOS keychain (%s): %w", outStr, cmdErr))
		}
		return NewKeyringError(op, fmt.Errorf("querying default macOS keychain: %w", cmdErr))
	}

	keychainPath := parseDarwinDefaultKeychainOutput(out)
	if keychainPath == "" || strings.EqualFold(keychainPath, "none") {
		return fmt.Errorf("%w: no default macOS user keychain configured", ErrKeyringUnavailable)
	}

	info, statErr := ops.stat(keychainPath)
	if statErr == nil {
		if info.Mode().IsRegular() {
			return nil
		}
		return NewKeyringError(op, fmt.Errorf("default keychain path %q is not a regular file", keychainPath))
	}
	if errors.Is(statErr, fs.ErrNotExist) {
		return fmt.Errorf("%w: default keychain %q does not exist: %w", ErrKeyringUnavailable, keychainPath, statErr)
	}
	return NewKeyringError(op, fmt.Errorf("checking default keychain %q: %w", keychainPath, statErr))
}

type osKeyringOps struct {
	preflight func(op string) error
	get       func(service, account string) (string, error)
	set       func(service, account, value string) error
	delete    func(service, account string) error
}

func defaultOSKeyringOps() osKeyringOps {
	return osKeyringOps{
		preflight: defaultOSKeyringPreflight,
		get:       keyring.Get,
		set:       keyring.Set,
		delete:    keyring.Delete,
	}
}

// OSKeyring implements Keyring using the OS keychain via go-keyring.
// On darwin, read and delete operations fast-path regular
// $HOME/Library/Keychains/login.keychain-db or login.keychain files, while write
// (set) operations always validate the configured default user keychain via
// `security default-keychain -d user` so missing keychains return
// ErrKeyringUnavailable without triggering a blocking GUI prompt.
type OSKeyring struct {
	ops *osKeyringOps
}

// NewOSKeyring creates a new OS keyring wrapper.
func NewOSKeyring() *OSKeyring {
	ops := defaultOSKeyringOps()
	return &OSKeyring{ops: &ops}
}

func (k *OSKeyring) resolvedOps() osKeyringOps {
	def := defaultOSKeyringOps()
	if k == nil || k.ops == nil {
		return def
	}
	ops := *k.ops
	if ops.preflight == nil {
		ops.preflight = def.preflight
	}
	if ops.get == nil {
		ops.get = def.get
	}
	if ops.set == nil {
		ops.set = def.set
	}
	if ops.delete == nil {
		ops.delete = def.delete
	}
	return ops
}

// Get retrieves a value from the OS keyring.
//
// An unavailable keyring provider (headless/WSL/CI Linux without Secret
// Service, or macOS without a default user keychain) is reported as
// ErrKeyringUnavailable so that chainKeyring.Get can distinguish "this backend
// cannot serve, skip it" from a genuine hard access error (e.g. permission
// denied). A genuine hard error must NOT be masked as key-not-found, since a
// spurious not-found on read can trigger destructive fallback key generation
// and orphan cleanup when encrypted secrets already exist.
func (k *OSKeyring) Get(service, account string) (string, error) {
	ops := k.resolvedOps()
	if err := ops.preflight("get"); err != nil {
		return "", err
	}
	value, err := ops.get(service, account)
	if err != nil {
		if errors.Is(err, keyring.ErrNotFound) {
			return "", ErrKeyNotFound
		}
		if isOSKeyringUnavailable(err) {
			return "", fmt.Errorf("%w: %w", ErrKeyringUnavailable, err)
		}
		return "", NewKeyringError("get", err)
	}
	return value, nil
}

// Set stores a value in the OS keyring.
func (k *OSKeyring) Set(service, account, value string) error {
	ops := k.resolvedOps()
	if err := ops.preflight("set"); err != nil {
		return err
	}
	if err := ops.set(service, account, value); err != nil {
		// The keyring provider is unavailable: report a distinct sentinel so the
		// chain can fall through to a writable backend (env/file) rather than
		// aborting the write.
		if isOSKeyringUnavailable(err) {
			return fmt.Errorf("%w: %w", ErrKeyringUnavailable, err)
		}
		return NewKeyringError("set", err)
	}
	return nil
}

// Delete removes a value from the OS keyring.
func (k *OSKeyring) Delete(service, account string) error {
	ops := k.resolvedOps()
	if err := ops.preflight("delete"); err != nil {
		if errors.Is(err, ErrKeyringUnavailable) {
			return nil // Idempotent when no OS keyring is available
		}
		return err
	}
	if err := ops.delete(service, account); err != nil {
		if errors.Is(err, keyring.ErrNotFound) || errors.Is(err, ErrKeyringUnavailable) || isOSKeyringUnavailable(err) {
			return nil // Idempotent delete
		}
		return NewKeyringError("delete", err)
	}
	return nil
}

// envKeyring implements Keyring using environment variables.
// This is a fallback for environments where the OS keyring is not available.
// It only supports reading the master key from the configured <PREFIX>_SECRET_KEY variable.
type envKeyring struct {
	envKey  string
	service string
}

// newEnvKeyring creates a new environment variable keyring for the default service.
// envKey is the name of the environment variable to read from.
func newEnvKeyring(envKey string) *envKeyring {
	return newEnvKeyringForService(envKey, KeyringService)
}

// newEnvKeyringForService creates a new environment variable keyring scoped to service.
func newEnvKeyringForService(envKey, service string) *envKeyring {
	if service == "" {
		service = KeyringService
	}
	return &envKeyring{envKey: envKey, service: service}
}

// Get retrieves the secret key from the environment variable.
// Only supports the configured service and master key account; other accounts return ErrKeyNotFound.
func (k *envKeyring) Get(service, account string) (string, error) {
	expectedService := k.service
	if expectedService == "" {
		expectedService = KeyringService
	}
	if service != expectedService || account != KeyringMasterKeyAccount {
		return "", ErrKeyNotFound
	}

	value := os.Getenv(k.envKey)
	if value == "" {
		return "", ErrKeyNotFound
	}

	return value, nil
}

// Set is a no-op for envKeyring since we can't modify environment variables persistently.
// Returns ErrKeyringReadOnly so the chain skips to the next writable backend.
func (k *envKeyring) Set(_, _, _ string) error {
	return fmt.Errorf("%w: cannot set values in environment keyring", ErrKeyringReadOnly)
}

// Delete is a no-op for envKeyring.
// Returns ErrKeyringReadOnly so the chain skips to the next writable backend.
func (k *envKeyring) Delete(_, _ string) error {
	return fmt.Errorf("%w: cannot delete values in environment keyring", ErrKeyringReadOnly)
}

// fileKeyring implements Keyring using a file-based key store.
// This is a last-resort fallback for environments where neither the OS keyring
// nor the environment variable is available. The master key is stored in a file
// at the XDG data directory with 0600 permissions.
type fileKeyring struct {
	dir     string // directory where the key file is stored
	service string // expected keyring service name
}

// newFileKeyring creates a new file-based keyring for the default service.
// dir is the directory under which the master key file will be stored.
func newFileKeyring(dir string) *fileKeyring {
	return newFileKeyringForService(dir, KeyringService)
}

// newFileKeyringForService creates a new file-based keyring scoped to service.
func newFileKeyringForService(dir, service string) *fileKeyring {
	if service == "" {
		service = KeyringService
	}
	return &fileKeyring{dir: dir, service: service}
}

func (k *fileKeyring) expectedService() string {
	if k.service == "" {
		return KeyringService
	}
	return k.service
}

// Get retrieves the secret key from a file.
// Only supports the configured service and master key account; other accounts return ErrKeyNotFound.
func (k *fileKeyring) Get(service, account string) (string, error) {
	if service != k.expectedService() || account != KeyringMasterKeyAccount {
		return "", ErrKeyNotFound
	}

	data, err := os.ReadFile(k.keyFilePath())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", ErrKeyNotFound
		}
		return "", NewKeyringError("get", fmt.Errorf("reading key file: %w", err))
	}

	value := string(data)
	if value == "" {
		return "", ErrKeyNotFound
	}

	return value, nil
}

// Set stores a value in a key file with restricted permissions.
// Uses atomic write (temp file + rename) to prevent corruption.
func (k *fileKeyring) Set(service, account, value string) error {
	if service != k.expectedService() || account != KeyringMasterKeyAccount {
		return NewKeyringError("set", errors.New("file keyring only supports master key"))
	}

	// Ensure directory exists with 0700 permissions
	if err := os.MkdirAll(k.dir, 0o700); err != nil {
		return NewKeyringError("set", fmt.Errorf("creating key directory: %w", err))
	}

	// Write to a temp file first, then rename for atomicity
	targetPath := k.keyFilePath()
	tmpFile, err := os.CreateTemp(k.dir, ".master-key-*")
	if err != nil {
		return NewKeyringError("set", fmt.Errorf("creating temp file: %w", err))
	}
	tmpPath := tmpFile.Name()

	// Ensure cleanup on error
	success := false
	defer func() {
		if !success {
			os.Remove(tmpPath)
		}
	}()

	// Set restrictive permissions before writing
	if err := tmpFile.Chmod(0o600); err != nil {
		tmpFile.Close()
		return NewKeyringError("set", fmt.Errorf("setting file permissions: %w", err))
	}

	if _, err := tmpFile.WriteString(value); err != nil {
		tmpFile.Close()
		return NewKeyringError("set", fmt.Errorf("writing key file: %w", err))
	}

	if err := tmpFile.Close(); err != nil {
		return NewKeyringError("set", fmt.Errorf("closing temp file: %w", err))
	}

	// Atomic rename
	if err := os.Rename(tmpPath, targetPath); err != nil { //nolint:gosec // G703: paths are within managed keyring directory
		return NewKeyringError("set", fmt.Errorf("renaming key file: %w", err))
	}

	success = true
	return nil
}

// Delete removes the key file.
func (k *fileKeyring) Delete(service, account string) error {
	if service != k.expectedService() || account != KeyringMasterKeyAccount {
		return nil // Idempotent for unsupported accounts
	}

	err := os.Remove(k.keyFilePath())
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return NewKeyringError("delete", fmt.Errorf("removing key file: %w", err))
	}
	return nil
}

// keyFilePath returns the full path to the master key file.
func (k *fileKeyring) keyFilePath() string {
	return filepath.Join(k.dir, masterKeyFileName)
}

// keyringEntry pairs a keyring with a backend identifier.
type keyringEntry struct {
	keyring Keyring
	backend string
}

// chainKeyring implements Keyring by trying multiple keyrings in order.
// The first keyring that successfully returns a value wins.
// Set/Delete operations are attempted on the first keyring (primary).
type chainKeyring struct {
	entries []keyringEntry
	mu      sync.RWMutex
	// resolvedBackend is set after a successful Get, Set, or setSecureOnly.
	resolvedBackend string
}

// newChainKeyring creates a keyring that tries entries in order.
func newChainKeyring(entries ...keyringEntry) *chainKeyring {
	return &chainKeyring{entries: entries}
}

// Get tries each keyring in order and returns the first successful result.
//
// Error precedence when no backend has a value:
//  1. A genuine hard access error (e.g. permission denied) from any backend
//     wins -- it must surface, never be masked as key-not-found, because a
//     spurious not-found triggers destructive fallback key generation and
//     orphan cleanup when encrypted secrets already exist.
//  2. Otherwise, a clean key-not-found (including from a backend that is merely
//     unavailable, such as a missing OS Secret Service) is returned, which is
//     what lets first-run key generation proceed on headless/WSL/CI systems.
func (k *chainKeyring) Get(service, account string) (string, error) {
	for _, entry := range k.entries {
		value, err := entry.keyring.Get(service, account)
		if err == nil {
			k.mu.Lock()
			k.resolvedBackend = entry.backend
			k.mu.Unlock()
			return value, nil
		}
		if errors.Is(err, ErrKeyNotFound) || errors.Is(err, ErrKeyringUnavailable) {
			continue
		}
		// Genuine hard error on a present backend: fail closed immediately
		// rather than masking the failure with a lower-priority backend.
		return "", err
	}
	return "", ErrKeyNotFound
}

// Set stores a value in the first keyring that accepts it.
// A backend that structurally cannot store the value -- an unavailable provider
// (ErrKeyringUnavailable, e.g. a missing OS Secret Service) or a read-only
// backend (ErrKeyringReadOnly, e.g. the environment) -- is skipped in favor of
// the next writable one. This is what lets the file backend persist a freshly
// generated master key when the OS keyring is absent.
//
// Any OTHER error (e.g. permission denied, disk full, corruption) is a genuine
// hard failure: it is returned immediately rather than silently downgrading to
// a less-secure backend, so a real write failure on a healthy OS keyring is
// never masked.
func (k *chainKeyring) Set(service, account, value string) error {
	var skipErrs []error
	for _, entry := range k.entries {
		err := entry.keyring.Set(service, account, value)
		if err == nil {
			k.mu.Lock()
			k.resolvedBackend = entry.backend
			k.mu.Unlock()
			return nil
		}
		if errors.Is(err, ErrKeyringUnavailable) || errors.Is(err, ErrKeyringReadOnly) {
			skipErrs = append(skipErrs, err)
			continue
		}
		// Genuine hard failure on a backend that is present and writable: do
		// not silently fall through to a less-secure backend.
		return err
	}
	if len(skipErrs) > 0 {
		// Every backend was unavailable or read-only. Join their errors so the
		// upstream (OS) cause is preserved alongside the env/file errors.
		return errors.Join(skipErrs...)
	}
	return NewKeyringError("set", errors.New("no keyrings configured"))
}

// Delete removes a value from keyrings. Tries all keyrings, ignoring errors.
func (k *chainKeyring) Delete(service, account string) error {
	for _, entry := range k.entries {
		_ = entry.keyring.Delete(service, account)
	}
	return nil
}

// BackendReporter is implemented by keyrings that can report which backend
// last satisfied a Get or Set (e.g. the default chain keyring). Callers can
// type-assert a Keyring to BackendReporter to learn the resolved backend
// without mutating.
type BackendReporter interface {
	// Backend returns the backend identifier (os/env/file) that last satisfied
	// a successful Get or Set, or an empty string if none has succeeded yet.
	Backend() string
}

// Backend returns the backend identifier for the keyring that last satisfied a
// Get or Set.
func (k *chainKeyring) Backend() string {
	k.mu.RLock()
	defer k.mu.RUnlock()
	return k.resolvedBackend
}

// setSecureOnly stores a value exclusively in an OS keyring backend entry,
// refusing to fall back to insecure env or file backends.
func (k *chainKeyring) setSecureOnly(service, account, value string) error {
	for _, entry := range k.entries {
		if entry.backend != KeyringBackendOS {
			continue
		}
		err := entry.keyring.Set(service, account, value)
		if err == nil {
			k.mu.Lock()
			k.resolvedBackend = entry.backend
			k.mu.Unlock()
			return nil
		}
		return err
	}
	return ErrKeyringUnavailable
}

// NewDefaultKeyring creates the default keyring with the following fallback order:
//  1. OS keyring (most secure - uses OS keychain)
//  2. Environment variable SCAFCTL_SECRET_KEY (explicit user intent, e.g. CI)
//  3. File-based key storage (auto-fallback, less secure but "just works")
func NewDefaultKeyring() Keyring {
	return NewDefaultKeyringFor("")
}

// NewDefaultKeyringFor creates the default keyring chain scoped to binaryName:
//  1. OS keyring (service = sanitized binaryName)
//  2. Environment variable <PREFIX>_SECRET_KEY
//  3. File-based key storage under <XDG_DATA_HOME>/<binaryName>/master.key
func NewDefaultKeyringFor(binaryName string) Keyring {
	return newDefaultKeyringForNormalized(resolveBinaryName(binaryName))
}

func newDefaultKeyringForNormalized(binName string) Keyring {
	return newChainKeyring(
		keyringEntry{keyring: NewOSKeyring(), backend: KeyringBackendOS},
		keyringEntry{keyring: newEnvKeyringForService(secretKeyEnvVarNormalized(binName), binName), backend: KeyringBackendEnv},
		keyringEntry{keyring: newFileKeyringForService(dataDirForNormalized(binName), binName), backend: KeyringBackendFile},
	)
}

// GetMasterKeyFromKeyring retrieves the master encryption key from the keyring
// using the default application keyring service.
func GetMasterKeyFromKeyring(kr Keyring) ([]byte, error) {
	return GetMasterKeyFromKeyringFor(kr, KeyringServiceFor(""))
}

// GetMasterKeyFromKeyringFor retrieves the master encryption key from the keyring
// for the specified service name.
func GetMasterKeyFromKeyringFor(kr Keyring, service string) ([]byte, error) {
	if service == "" {
		service = KeyringServiceFor("")
	}
	encoded, err := kr.Get(service, KeyringMasterKeyAccount)
	if err != nil {
		return nil, err
	}

	key, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return nil, fmt.Errorf("failed to decode master key: %w", err)
	}

	if len(key) != masterKeySize {
		return nil, fmt.Errorf("invalid master key size: expected %d bytes, got %d", masterKeySize, len(key))
	}

	return key, nil
}

// SetMasterKeyInKeyring stores the master encryption key in the keyring
// using the default application keyring service.
func SetMasterKeyInKeyring(kr Keyring, key []byte) error {
	return SetMasterKeyInKeyringFor(kr, KeyringServiceFor(""), key)
}

// SetMasterKeyInKeyringFor stores the master encryption key in the keyring
// for the specified service name.
func SetMasterKeyInKeyringFor(kr Keyring, service string, key []byte) error {
	if service == "" {
		service = KeyringServiceFor("")
	}
	if len(key) != masterKeySize {
		return fmt.Errorf("invalid master key size: expected %d bytes, got %d", masterKeySize, len(key))
	}

	encoded := base64.StdEncoding.EncodeToString(key)
	return kr.Set(service, KeyringMasterKeyAccount, encoded)
}

// DeleteMasterKeyFromKeyring removes the master encryption key from the keyring
// using the default application keyring service.
func DeleteMasterKeyFromKeyring(kr Keyring) error {
	return DeleteMasterKeyFromKeyringFor(kr, KeyringServiceFor(""))
}

// DeleteMasterKeyFromKeyringFor removes the master encryption key from the keyring
// for the specified service name.
func DeleteMasterKeyFromKeyringFor(kr Keyring, service string) error {
	if service == "" {
		service = KeyringServiceFor("")
	}
	return kr.Delete(service, KeyringMasterKeyAccount)
}
