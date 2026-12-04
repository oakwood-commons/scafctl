// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package secrets

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	// MaxDescriptionLength is the maximum length in bytes for a secret description.
	MaxDescriptionLength = 1024

	// MaxTagsPerSecret is the maximum number of key-value tags allowed per secret.
	MaxTagsPerSecret = 32

	// MaxTagKeyLength is the maximum length in bytes for a secret tag key.
	MaxTagKeyLength = 63

	// MaxTagValueLength is the maximum length in bytes for a secret tag value.
	MaxTagValueLength = 256

	// metadataFileName is the sidecar filename storing plaintext secret metadata.
	metadataFileName = "metadata.json"

	// metadataIndexVersion is the schema version written to metadata.json.
	metadataIndexVersion = 1
)

var tagKeyRegex = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._/-]{0,62}$`)

// SecretMetadata holds optional plaintext descriptive metadata for a stored secret.
// Metadata is persisted unencrypted in a sidecar index alongside encrypted secret
// files so secrets can be listed and filtered without decrypting secret values or
// accessing the OS keychain. Never place secret values in Description or Tags.
type SecretMetadata struct {
	Description string            `json:"description,omitempty" yaml:"description,omitempty" doc:"Optional human-readable description (stored in plaintext)" maxLength:"1024" example:"Production API token"`
	Tags        map[string]string `json:"tags,omitempty" yaml:"tags,omitempty" doc:"Optional plaintext key-value labels"`
	CreatedAt   time.Time         `json:"createdAt,omitzero" yaml:"createdAt,omitempty" doc:"Timestamp when metadata was first recorded"`
	UpdatedAt   time.Time         `json:"updatedAt,omitzero" yaml:"updatedAt,omitempty" doc:"Timestamp when the secret or metadata was last updated"`
}

// MetadataStore is an optional extension interface implemented by Store
// implementations that persist plaintext secret metadata alongside encrypted
// secret values. Callers should type-assert Store to MetadataStore and handle
// stores that do not implement it gracefully.
type MetadataStore interface {
	// GetMetadata retrieves metadata for an existing secret by name.
	// Returns ErrNotFound if the secret or its metadata entry does not exist.
	// Returns ErrInvalidName if the name is invalid.
	GetMetadata(ctx context.Context, name string) (SecretMetadata, error)

	// SetMetadata stores or replaces metadata for an existing secret.
	// Returns ErrNotFound if the secret does not exist in the store.
	// Returns ErrInvalidName if the name is invalid.
	// Returns ErrInvalidMetadata if the metadata fails validation.
	// Returns ErrReadOnlyStore if the store is opened in read-only mode.
	SetMetadata(ctx context.Context, name string, meta SecretMetadata) error

	// ListMetadata returns metadata keyed by secret name for all existing secrets
	// that have recorded metadata.
	ListMetadata(ctx context.Context) (map[string]SecretMetadata, error)
}

// MetadataUpdate describes incremental metadata changes requested during a set operation.
type MetadataUpdate struct {
	// Description replaces the existing description when non-nil; an empty string clears it.
	Description *string
	// Tags holds key-value pairs to merge into the secret's tags.
	Tags map[string]string
	// ClearTags removes all existing tags before applying Tags.
	ClearTags bool
}

// HasChanges reports whether u specifies at least one explicit metadata flag change.
func (u MetadataUpdate) HasChanges() bool {
	return u.Description != nil || len(u.Tags) > 0 || u.ClearTags
}

// ApplyMetadataUpdate merges u onto existing metadata (when hasExisting is true),
// preserving CreatedAt, Description, and Tags when corresponding fields in u are
// omitted, advancing UpdatedAt to now, and validating the resulting SecretMetadata.
func ApplyMetadataUpdate(existing SecretMetadata, hasExisting bool, u MetadataUpdate, now time.Time) (SecretMetadata, error) {
	ts := normalizeTimestamp(now)
	if ts.IsZero() {
		ts = normalizeTimestamp(time.Now())
	}

	out := SecretMetadata{
		UpdatedAt: ts,
	}
	if hasExisting && !existing.CreatedAt.IsZero() {
		out.CreatedAt = normalizeTimestamp(existing.CreatedAt)
	} else {
		out.CreatedAt = ts
	}

	if u.Description != nil {
		out.Description = *u.Description
	} else if hasExisting {
		out.Description = existing.Description
	}

	var mergedTags map[string]string
	if hasExisting && !u.ClearTags && len(existing.Tags) > 0 {
		mergedTags = maps.Clone(existing.Tags)
	}
	if len(u.Tags) > 0 {
		if mergedTags == nil {
			mergedTags = make(map[string]string, len(u.Tags))
		}
		maps.Copy(mergedTags, u.Tags)
	}
	if len(mergedTags) > 0 {
		out.Tags = mergedTags
	}

	if err := ValidateMetadata(out); err != nil {
		return SecretMetadata{}, err
	}
	return out, nil
}

// ParseTag parses a single "key=value" metadata tag string and validates both key and value.
// Raw input without '=' is intentionally omitted from error text to avoid echoing a
// secret value accidentally passed to --tag.
func ParseTag(raw string) (string, string, error) {
	key, value, ok := strings.Cut(raw, "=")
	if !ok {
		return "", "", fmt.Errorf("%w: tag must be in key=value format (missing '=')", ErrInvalidMetadata)
	}
	if err := validateTagPair(key, value); err != nil {
		return "", "", err
	}
	return key, value, nil
}

// ParseTags parses and validates a slice of "key=value" tag strings for metadata updates.
// When the same key is specified multiple times, the last value wins.
func ParseTags(rawTags []string) (map[string]string, error) {
	if len(rawTags) == 0 {
		return nil, nil
	}
	parsed := make(map[string]string, len(rawTags))
	for _, raw := range rawTags {
		k, v, err := ParseTag(raw)
		if err != nil {
			return nil, err
		}
		parsed[k] = v
	}
	if len(parsed) > MaxTagsPerSecret {
		return nil, fmt.Errorf("%w: number of tags (%d) exceeds maximum of %d", ErrInvalidMetadata, len(parsed), MaxTagsPerSecret)
	}
	return parsed, nil
}

// ParseTagFilters parses and validates "key=value" tag filter predicates.
// Identical duplicate predicates (e.g. "env=prod" twice) are accepted idempotently,
// whereas conflicting values for the same key (e.g. "env=prod" and "env=dev") are
// rejected because all specified tag filters must match simultaneously.
func ParseTagFilters(rawTags []string) (map[string]string, error) {
	if len(rawTags) == 0 {
		return nil, nil
	}
	parsed := make(map[string]string, len(rawTags))
	for _, raw := range rawTags {
		k, v, err := ParseTag(raw)
		if err != nil {
			return nil, err
		}
		if prev, exists := parsed[k]; exists && prev != v {
			return nil, fmt.Errorf("%w: conflicting filter values for tag %q", ErrInvalidMetadata, k)
		}
		parsed[k] = v
	}
	if len(parsed) > MaxTagsPerSecret {
		return nil, fmt.Errorf("%w: number of tags (%d) exceeds maximum of %d", ErrInvalidMetadata, len(parsed), MaxTagsPerSecret)
	}
	return parsed, nil
}

// ValidateMetadata checks that description and tags are valid UTF-8 and satisfy
// length and control-character constraints.
func ValidateMetadata(meta SecretMetadata) error {
	if !utf8.ValidString(meta.Description) {
		return fmt.Errorf("%w: description must be valid UTF-8", ErrInvalidMetadata)
	}
	if len(meta.Description) > MaxDescriptionLength {
		return fmt.Errorf("%w: description exceeds maximum length of %d bytes", ErrInvalidMetadata, MaxDescriptionLength)
	}
	if hasDisallowedControlRunes(meta.Description, true) {
		return fmt.Errorf("%w: description contains invalid control characters", ErrInvalidMetadata)
	}
	if len(meta.Tags) > MaxTagsPerSecret {
		return fmt.Errorf("%w: number of tags (%d) exceeds maximum of %d", ErrInvalidMetadata, len(meta.Tags), MaxTagsPerSecret)
	}
	for k, v := range meta.Tags {
		if err := validateTagPair(k, v); err != nil {
			return err
		}
	}
	return nil
}

func validateTagPair(key, value string) error {
	if key == "" {
		return fmt.Errorf("%w: tag key cannot be empty", ErrInvalidMetadata)
	}
	if !utf8.ValidString(key) {
		return fmt.Errorf("%w: tag key must be valid UTF-8", ErrInvalidMetadata)
	}
	if len(key) > MaxTagKeyLength {
		preview := key[:MaxTagKeyLength] + "..."
		return fmt.Errorf("%w: tag key %q exceeds maximum length of %d characters", ErrInvalidMetadata, preview, MaxTagKeyLength)
	}
	if !tagKeyRegex.MatchString(key) {
		return fmt.Errorf("%w: tag key %q contains invalid characters (allowed: a-z, A-Z, 0-9, ., _, /, -; must start with alphanumeric)", ErrInvalidMetadata, key)
	}
	if !utf8.ValidString(value) {
		return fmt.Errorf("%w: value for tag %q must be valid UTF-8", ErrInvalidMetadata, key)
	}
	if len(value) > MaxTagValueLength {
		return fmt.Errorf("%w: value for tag %q exceeds maximum length of %d bytes", ErrInvalidMetadata, key, MaxTagValueLength)
	}
	if hasDisallowedControlRunes(value, false) {
		return fmt.Errorf("%w: value for tag %q contains invalid control characters", ErrInvalidMetadata, key)
	}
	return nil
}

func hasDisallowedControlRunes(s string, allowNewlineAndTab bool) bool {
	for _, r := range s {
		if allowNewlineAndTab && (r == '\n' || r == '\t') {
			continue
		}
		if unicode.IsControl(r) {
			return true
		}
	}
	return false
}

func normalizeTimestamp(t time.Time) time.Time {
	if t.IsZero() {
		return time.Time{}
	}
	return t.UTC().Truncate(time.Second)
}

func cloneMetadata(meta SecretMetadata) SecretMetadata {
	out := SecretMetadata{
		Description: meta.Description,
		CreatedAt:   normalizeTimestamp(meta.CreatedAt),
		UpdatedAt:   normalizeTimestamp(meta.UpdatedAt),
	}
	if len(meta.Tags) > 0 {
		out.Tags = maps.Clone(meta.Tags)
	}
	return out
}

func normalizeMetadataForSave(existing SecretMetadata, hasExisting bool, meta SecretMetadata, now time.Time) SecretMetadata {
	out := cloneMetadata(meta)
	ts := normalizeTimestamp(now)
	if out.CreatedAt.IsZero() {
		if hasExisting && !existing.CreatedAt.IsZero() {
			out.CreatedAt = normalizeTimestamp(existing.CreatedAt)
		} else {
			out.CreatedAt = ts
		}
	}
	if out.UpdatedAt.IsZero() {
		out.UpdatedAt = ts
	}
	return out
}

type metadataIndex struct {
	Version int                       `json:"version"`
	Secrets map[string]SecretMetadata `json:"secrets"`
}

func metadataFilePath(dir string) string {
	return filepath.Join(dir, metadataFileName)
}

func readMetadataIndex(dir string) (map[string]SecretMetadata, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return map[string]SecretMetadata{}, nil
		}
		return nil, fmt.Errorf("opening secrets directory: %w", err)
	}
	defer func() { _ = root.Close() }()

	info, err := root.Lstat(metadataFileName)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return map[string]SecretMetadata{}, nil
		}
		return nil, fmt.Errorf("checking secrets metadata file: %w", err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("secrets metadata path is not a regular file: %s", metadataFilePath(dir))
	}

	f, err := root.Open(metadataFileName)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return map[string]SecretMetadata{}, nil
		}
		return nil, fmt.Errorf("opening secrets metadata file: %w", err)
	}
	data, readErr := io.ReadAll(f)
	closeErr := f.Close()
	if readErr != nil {
		return nil, fmt.Errorf("reading secrets metadata file: %w", readErr)
	}
	if closeErr != nil {
		return nil, fmt.Errorf("closing secrets metadata file: %w", closeErr)
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return map[string]SecretMetadata{}, nil
	}

	var idx metadataIndex
	if err := json.Unmarshal(data, &idx); err != nil {
		return nil, fmt.Errorf("parsing secrets metadata file: %w", err)
	}
	if idx.Version != metadataIndexVersion {
		return nil, fmt.Errorf("unsupported secrets metadata version %d (expected %d)", idx.Version, metadataIndexVersion)
	}
	if len(idx.Secrets) == 0 {
		return map[string]SecretMetadata{}, nil
	}

	out := make(map[string]SecretMetadata, len(idx.Secrets))
	for name, meta := range idx.Secrets {
		out[name] = cloneMetadata(meta)
	}
	return out, nil
}

func readFilteredMetadata(dir string) (map[string]SecretMetadata, error) {
	raw, err := readMetadataIndex(dir)
	if err != nil || len(raw) == 0 {
		return raw, err
	}
	names, err := listSecrets(dir)
	if err != nil {
		return nil, err
	}
	if len(names) == 0 {
		return map[string]SecretMetadata{}, nil
	}
	existing := make(map[string]struct{}, len(names))
	for _, n := range names {
		existing[n] = struct{}{}
	}
	filtered := make(map[string]SecretMetadata, len(raw))
	for name, meta := range raw {
		if _, ok := existing[name]; ok {
			filtered[name] = meta
		}
	}
	return filtered, nil
}

func writeMetadataIndex(dir string, entries map[string]SecretMetadata) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		if len(entries) == 0 && errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("opening secrets directory: %w", err)
	}
	defer func() { _ = root.Close() }()

	if len(entries) == 0 {
		if err := root.Remove(metadataFileName); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("removing empty secrets metadata file: %w", err)
		}
		return nil
	}

	idx := metadataIndex{
		Version: metadataIndexVersion,
		Secrets: entries,
	}
	payload, err := json.MarshalIndent(idx, "", "  ")
	if err != nil {
		return fmt.Errorf("encoding secrets metadata: %w", err)
	}
	payload = append(payload, '\n')

	tempFile, err := os.CreateTemp(dir, ".metadata-*")
	if err != nil {
		return fmt.Errorf("creating temp metadata file: %w", err)
	}
	tempPath := tempFile.Name()
	tempBase := filepath.Base(tempPath)

	success := false
	defer func() {
		if !success {
			_ = root.Remove(tempBase)
		}
	}()

	if runtime.GOOS != "windows" {
		if err := tempFile.Chmod(filePermissions); err != nil {
			_ = tempFile.Close()
			return fmt.Errorf("setting temp metadata file permissions: %w", err)
		}
	}

	if _, err := tempFile.Write(payload); err != nil {
		_ = tempFile.Close()
		return fmt.Errorf("writing temp metadata file: %w", err)
	}

	if err := tempFile.Close(); err != nil {
		return fmt.Errorf("closing temp metadata file: %w", err)
	}

	if err := root.Rename(tempBase, metadataFileName); err != nil {
		return fmt.Errorf("renaming temp metadata file: %w", err)
	}

	success = true
	return nil
}

func deleteSecretMetadata(dir, name string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("opening secrets directory: %w", err)
	}
	_, statErr := root.Lstat(metadataFileName)
	_ = root.Close()
	if statErr != nil {
		if errors.Is(statErr, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("checking secrets metadata file: %w", statErr)
	}

	raw, err := readMetadataIndex(dir)
	if err != nil {
		return err
	}
	if len(raw) == 0 {
		return writeMetadataIndex(dir, nil)
	}

	names, err := listSecrets(dir)
	if err != nil {
		return err
	}
	existing := make(map[string]struct{}, len(names))
	for _, n := range names {
		existing[n] = struct{}{}
	}
	delete(existing, name)

	filtered := make(map[string]SecretMetadata, len(raw))
	for k, meta := range raw {
		if _, ok := existing[k]; ok {
			filtered[k] = meta
		}
	}
	if len(filtered) == len(raw) {
		return nil
	}
	return writeMetadataIndex(dir, filtered)
}

// syncMetadataOnSecretWrite keeps metadata.json consistent when Store.Set writes
// a secret directly: if the secret did not exist before, any stale ghost metadata
// entry is pruned; if it did exist and already had metadata, UpdatedAt advances.
func syncMetadataOnSecretWrite(dir, name string, existedBefore bool, now time.Time) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	_, statErr := root.Lstat(metadataFileName)
	_ = root.Close()
	if statErr != nil {
		if errors.Is(statErr, os.ErrNotExist) {
			return nil
		}
		return statErr
	}

	entries, err := readFilteredMetadata(dir)
	if err != nil {
		return err
	}
	meta, hasMeta := entries[name]
	if !hasMeta {
		return nil
	}
	if !existedBefore {
		delete(entries, name)
		return writeMetadataIndex(dir, entries)
	}
	meta.UpdatedAt = normalizeTimestamp(now)
	entries[name] = meta
	return writeMetadataIndex(dir, entries)
}

func listMetadataReadOnly(ctx context.Context, opts ...Option) (map[string]SecretMetadata, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	cfg := defaultConfig()
	for _, opt := range opts {
		opt(cfg)
	}

	secretsDir := cfg.secretsDir
	if secretsDir == "" {
		secretsDir = secretsDirPathNormalized(resolveBinaryName(cfg.binaryName))
	}

	info, err := os.Stat(secretsDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return map[string]SecretMetadata{}, nil
		}
		return nil, fmt.Errorf("checking secrets directory: %w", err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("secrets path exists but is not a directory: %s", secretsDir)
	}

	return readFilteredMetadata(secretsDir)
}

// GetMetadata retrieves metadata for an existing secret by name.
func (s *store) GetMetadata(ctx context.Context, name string) (SecretMetadata, error) {
	if err := ctx.Err(); err != nil {
		return SecretMetadata{}, err
	}
	if err := ValidateName(name); err != nil {
		return SecretMetadata{}, err
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	exists, err := secretExists(s.secretsDir, name)
	if err != nil {
		return SecretMetadata{}, fmt.Errorf("checking secret existence: %w", err)
	}
	if !exists {
		return SecretMetadata{}, ErrNotFound
	}

	entries, err := readMetadataIndex(s.secretsDir)
	if err != nil {
		return SecretMetadata{}, err
	}
	meta, ok := entries[name]
	if !ok {
		return SecretMetadata{}, ErrNotFound
	}
	return cloneMetadata(meta), nil
}

// SetMetadata stores or replaces metadata for an existing secret.
func (s *store) SetMetadata(ctx context.Context, name string, meta SecretMetadata) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.readOnly {
		return ErrReadOnlyStore
	}
	if err := ValidateName(name); err != nil {
		return err
	}
	if err := ValidateMetadata(meta); err != nil {
		return err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	unlockDir, dirExists, err := acquireDirMutationLock(ctx, s.secretsDir)
	if err != nil {
		return fmt.Errorf("locking secrets directory: %w", err)
	}
	defer unlockDir()

	if !dirExists {
		return ErrNotFound
	}

	exists, err := secretExists(s.secretsDir, name)
	if err != nil {
		return fmt.Errorf("checking secret existence: %w", err)
	}
	if !exists {
		return ErrNotFound
	}

	entries, err := readFilteredMetadata(s.secretsDir)
	if err != nil {
		return err
	}
	prev, hadPrev := entries[name]
	entries[name] = normalizeMetadataForSave(prev, hadPrev, meta, time.Now())

	return writeMetadataIndex(s.secretsDir, entries)
}

// ListMetadata returns metadata keyed by secret name for all existing secrets.
func (s *store) ListMetadata(ctx context.Context) (map[string]SecretMetadata, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	s.mu.RLock()
	defer s.mu.RUnlock()

	return readFilteredMetadata(s.secretsDir)
}

// Verify store implements MetadataStore interface.
var _ MetadataStore = (*store)(nil)

// UpdateSecretMetadata applies incremental metadata changes to an existing secret
// in store without modifying its encrypted value. Returns ErrMetadataUnsupported
// when store does not implement MetadataStore.
func UpdateSecretMetadata(ctx context.Context, store Store, name string, update MetadataUpdate) (SecretMetadata, error) {
	ms, ok := store.(MetadataStore)
	if !ok {
		return SecretMetadata{}, ErrMetadataUnsupported
	}
	updatedMeta, err := prepareUpdatedMetadata(ctx, ms, name, true, update)
	if err != nil {
		return SecretMetadata{}, err
	}
	if err := ms.SetMetadata(ctx, name, updatedMeta); err != nil {
		return SecretMetadata{}, fmt.Errorf("failed to update metadata for secret '%s': %w", name, err)
	}
	return updatedMeta, nil
}

// SaveSecretWithMetadata persists value to store and records merged metadata when
// store implements MetadataStore. If update specifies explicit metadata changes on
// a store that does not implement MetadataStore, ErrMetadataUnsupported is returned
// before mutating store. When creating a new secret (!secretExists) and metadata
// persistence fails after store.Set, the newly created secret is rolled back.
func SaveSecretWithMetadata(ctx context.Context, store Store, name string, value []byte, secretExists bool, update MetadataUpdate) (SecretMetadata, error) {
	ms, hasMetadataStore := store.(MetadataStore)
	if update.HasChanges() && !hasMetadataStore {
		return SecretMetadata{}, ErrMetadataUnsupported
	}

	var nextMeta SecretMetadata
	if hasMetadataStore {
		var err error
		nextMeta, err = prepareUpdatedMetadata(ctx, ms, name, secretExists, update)
		if err != nil {
			return SecretMetadata{}, err
		}
	}

	if err := store.Set(ctx, name, value); err != nil {
		return SecretMetadata{}, fmt.Errorf("failed to set secret '%s': %w", name, err)
	}

	if hasMetadataStore {
		if err := ms.SetMetadata(ctx, name, nextMeta); err != nil {
			if !secretExists {
				_ = store.Delete(context.WithoutCancel(ctx), name)
			}
			return SecretMetadata{}, fmt.Errorf("failed to store metadata for secret '%s': %w", name, err)
		}
	}

	return nextMeta, nil
}

func prepareUpdatedMetadata(ctx context.Context, ms MetadataStore, name string, secretExists bool, update MetadataUpdate) (SecretMetadata, error) {
	var existing SecretMetadata
	hasExisting := false
	if secretExists {
		meta, err := ms.GetMetadata(ctx, name)
		switch {
		case err == nil:
			existing = meta
			hasExisting = true
		case errors.Is(err, ErrNotFound):
			// Pre-existing secret without a sidecar metadata entry yet.
		default:
			return SecretMetadata{}, fmt.Errorf("failed to read metadata for secret '%s': %w", name, err)
		}
	}
	return ApplyMetadataUpdate(existing, hasExisting, update, time.Now())
}
