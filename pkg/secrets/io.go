// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package secrets

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/oakwood-commons/scafctl/pkg/secrets/secretcrypto"
	"gopkg.in/yaml.v3"
)

// IsEncrypted returns true if the data starts with the encrypted header marker.
func IsEncrypted(data []byte) bool {
	return bytes.HasPrefix(data, []byte(secretcrypto.EncryptedHeader))
}

// ImportOptions configures secret import behavior.
type ImportOptions struct {
	// Password for decrypting encrypted imports. Required when data is encrypted.
	Password string `json:"-"` // nosec G117 -- not serialized, used only as function parameter
	// InternalPrefix is an optional internal secret prefix (e.g. "mycli.") to skip
	// in addition to the default internal prefix.
	InternalPrefix string `json:"-"`
}

// ImportResult holds the result of parsing an import file.
type ImportResult struct {
	// Secrets contains the user secrets from the import (internal secrets filtered out).
	Secrets []secretcrypto.ExportedSecret
	// SkippedInternal is the number of internal secrets that were filtered out.
	SkippedInternal int
	// Version is the version string from the import file.
	Version string
	// VersionMismatch is true if the import version differs from the current export version.
	VersionMismatch bool
}

// Import reads secrets from raw bytes, auto-detecting format (encrypted vs plaintext,
// JSON vs YAML), filtering out internal secrets, and returning a structured result.
func Import(data []byte, opts ImportOptions) (*ImportResult, error) {
	var importData secretcrypto.ExportFormat

	if bytes.HasPrefix(data, []byte(secretcrypto.EncryptedHeader)) {
		// Encrypted format
		if opts.Password == "" {
			return nil, fmt.Errorf("data is encrypted but no password provided")
		}
		decrypted, err := secretcrypto.Decrypt(data, opts.Password)
		if err != nil {
			return nil, fmt.Errorf("failed to decrypt: %w", err)
		}

		if err := parseSecretData(decrypted, &importData); err != nil {
			return nil, fmt.Errorf("failed to parse decrypted data: %w", err)
		}
	} else {
		if err := parseSecretData(data, &importData); err != nil {
			return nil, fmt.Errorf("failed to parse file (unsupported format): %w", err)
		}
	}

	// Filter out internal secrets and validate user secret metadata
	userSecrets := make([]secretcrypto.ExportedSecret, 0, len(importData.Secrets))
	skippedInternal := 0
	for _, secret := range importData.Secrets {
		if err := ValidateUserSecretNameFor(secret.Name, opts.InternalPrefix); err != nil {
			if IsInternalSecretFor(secret.Name, opts.InternalPrefix) || IsInternalSecret(secret.Name) {
				skippedInternal++
				continue
			}
			return nil, fmt.Errorf("invalid secret entry %q: %w", secret.Name, err)
		}
		if err := ValidateMetadata(SecretMetadata{
			Description: secret.Description,
			Tags:        secret.Tags,
		}); err != nil {
			return nil, fmt.Errorf("invalid metadata for secret %q: %w", secret.Name, err)
		}
		userSecrets = append(userSecrets, secret)
	}

	return &ImportResult{
		Secrets:         userSecrets,
		SkippedInternal: skippedInternal,
		Version:         importData.Version,
		VersionMismatch: importData.Version != secretcrypto.ExportVersion,
	}, nil
}

// ExportOptions configures secret export behavior.
type ExportOptions struct {
	// Format is the output format: "json" or "yaml" (default: "yaml").
	Format string
	// Encrypt enables password-based encryption of the output.
	Encrypt bool
	// Password for encryption. Required when Encrypt is true.
	Password string `json:"-"` // nosec G117 -- not serialized, used only as function parameter
}

// Export serializes a secret collection to bytes in the specified format,
// optionally encrypting the output.
func Export(exportData *secretcrypto.ExportFormat, opts ExportOptions) ([]byte, error) {
	format := opts.Format
	if format == "" {
		format = "yaml"
	}

	var exportBytes []byte
	var err error

	switch format {
	case "json":
		exportBytes, err = json.Marshal(exportData)
		if err != nil {
			return nil, fmt.Errorf("failed to encode as JSON: %w", err)
		}
	case "yaml":
		exportBytes, err = yaml.Marshal(exportData)
		if err != nil {
			return nil, fmt.Errorf("failed to encode as YAML: %w", err)
		}
	default:
		return nil, fmt.Errorf("unsupported format: %s (use yaml or json)", format)
	}

	if opts.Encrypt {
		if opts.Password == "" {
			return nil, fmt.Errorf("encryption requested but no password provided")
		}
		exportBytes, err = secretcrypto.Encrypt(exportBytes, opts.Password)
		if err != nil {
			return nil, fmt.Errorf("failed to encrypt export: %w", err)
		}
	}

	return exportBytes, nil
}

// parseSecretData tries JSON first, then YAML to parse secret export data.
func parseSecretData(data []byte, out *secretcrypto.ExportFormat) error {
	if err := json.Unmarshal(data, out); err != nil {
		if err := yaml.Unmarshal(data, out); err != nil {
			return err
		}
	}
	return nil
}

// WriteExportFile writes serialized secret export data to filePath while
// enforcing 0600 permissions before writing any bytes, even when overwriting
// an existing file with broader permissions.
func WriteExportFile(filePath string, data []byte) error {
	cleanPath := filepath.Clean(filePath)
	baseName := filepath.Base(cleanPath)
	if baseName == "." || baseName == ".." || baseName == string(filepath.Separator) {
		return fmt.Errorf("invalid export file path %q", filePath)
	}

	root, err := os.OpenRoot(filepath.Dir(cleanPath))
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()

	f, err := root.OpenFile(baseName, os.O_WRONLY|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}

	writeErr := func() error {
		if runtime.GOOS != "windows" {
			if err := f.Chmod(0o600); err != nil {
				return err
			}
		}
		if err := f.Truncate(0); err != nil {
			return err
		}
		_, err := f.Write(data)
		return err
	}()
	closeErr := f.Close()
	if writeErr != nil {
		return writeErr
	}
	return closeErr
}

// ImportEntryOutcome describes the result of importing a single ExportedSecret.
type ImportEntryOutcome int

const (
	// ImportOutcomeSkipped indicates an existing secret was skipped because overwrite was false.
	ImportOutcomeSkipped ImportEntryOutcome = iota
	// ImportOutcomeCreated indicates a new secret (and optional metadata) was created.
	ImportOutcomeCreated
	// ImportOutcomeUpdated indicates an existing secret (and optional metadata) was updated.
	ImportOutcomeUpdated
)

// ImportSecretEntry persists a single exported secret and its optional metadata
// into store, preserving prior CreatedAt timestamps when omitted from the export,
// defaulting timestamps to now, and rolling back newly created secrets if metadata
// persistence fails.
func ImportSecretEntry(ctx context.Context, store Store, secret secretcrypto.ExportedSecret, overwrite bool, now time.Time) (ImportEntryOutcome, error) {
	exists, err := store.Exists(ctx, secret.Name)
	if err != nil {
		return ImportOutcomeSkipped, fmt.Errorf("failed to check if '%s' exists: %w", secret.Name, err)
	}
	if exists && !overwrite {
		return ImportOutcomeSkipped, nil
	}

	ts := normalizeTimestamp(now)
	if ts.IsZero() {
		ts = normalizeTimestamp(time.Now())
	}

	ms, hasMetadataStore := store.(MetadataStore)
	var meta SecretMetadata
	if hasMetadataStore {
		var priorCreatedAt time.Time
		if exists {
			if existingMeta, metaErr := ms.GetMetadata(ctx, secret.Name); metaErr == nil {
				priorCreatedAt = existingMeta.CreatedAt
			} else if !errors.Is(metaErr, ErrNotFound) {
				return ImportOutcomeSkipped, fmt.Errorf("failed to read metadata for '%s': %w", secret.Name, metaErr)
			}
		}

		meta = SecretMetadata{
			Description: secret.Description,
			CreatedAt:   priorCreatedAt,
			UpdatedAt:   ts,
		}
		if len(secret.Tags) > 0 {
			meta.Tags = maps.Clone(secret.Tags)
		}
		if secret.CreatedAt != nil && !secret.CreatedAt.IsZero() {
			meta.CreatedAt = secret.CreatedAt.UTC()
		} else if meta.CreatedAt.IsZero() {
			meta.CreatedAt = ts
		}
		if secret.UpdatedAt != nil && !secret.UpdatedAt.IsZero() {
			meta.UpdatedAt = secret.UpdatedAt.UTC()
		}
		if err := ValidateMetadata(meta); err != nil {
			return ImportOutcomeSkipped, fmt.Errorf("invalid metadata for '%s': %w", secret.Name, err)
		}
	}

	if err := store.Set(ctx, secret.Name, []byte(secret.Value)); err != nil {
		return ImportOutcomeSkipped, fmt.Errorf("failed to import '%s': %w", secret.Name, err)
	}

	if hasMetadataStore {
		if err := ms.SetMetadata(ctx, secret.Name, meta); err != nil {
			if !exists {
				_ = store.Delete(context.WithoutCancel(ctx), secret.Name)
			}
			return ImportOutcomeSkipped, fmt.Errorf("failed to store metadata for '%s': %w", secret.Name, err)
		}
	}

	if exists {
		return ImportOutcomeUpdated, nil
	}
	return ImportOutcomeCreated, nil
}
