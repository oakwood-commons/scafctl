// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package secrets

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
)

const (
	// InternalSecretPrefix is the default prefix used for internal secrets (e.g. auth tokens).
	InternalSecretPrefix = "scafctl." //nolint:gosec // Not a credential, just a naming prefix
)

// SecretListItem describes a stored secret's metadata without exposing its value.
type SecretListItem struct {
	Name        string            `json:"name" yaml:"name" doc:"Secret name" maxLength:"255" example:"api-token"`
	Type        string            `json:"type" yaml:"type" doc:"Secret classification (user or internal)" maxLength:"16" example:"user"`
	Description string            `json:"description,omitempty" yaml:"description,omitempty" doc:"Optional plaintext description" maxLength:"1024" example:"Production API token"`
	Tags        map[string]string `json:"tags,omitempty" yaml:"tags,omitempty" doc:"Optional plaintext key-value labels"`
	CreatedAt   string            `json:"createdAt,omitempty" yaml:"createdAt,omitempty" doc:"Creation timestamp (RFC3339 UTC)" maxLength:"64" example:"2026-01-01T00:00:00Z"`
	UpdatedAt   string            `json:"updatedAt,omitempty" yaml:"updatedAt,omitempty" doc:"Last update timestamp (RFC3339 UTC)" maxLength:"64" example:"2026-01-01T00:00:00Z"`
}

// InternalSecretPrefixFor returns the internal-secret prefix for the given binary name.
// Falls back to the default prefix when binaryName is empty.
func InternalSecretPrefixFor(binaryName string) string {
	trimmed := strings.TrimSpace(binaryName)
	if trimmed == "" {
		return InternalSecretPrefix
	}
	return resolveBinaryName(trimmed) + "."
}

// IsInternalSecret returns true if the secret name belongs to the default internal namespace.
func IsInternalSecret(name string) bool {
	return IsInternalSecretFor(name, InternalSecretPrefix)
}

// IsInternalSecretFor returns true if the secret name starts with the given prefix.
func IsInternalSecretFor(name, prefix string) bool {
	if prefix == "" {
		prefix = InternalSecretPrefix
	}
	return strings.HasPrefix(name, prefix)
}

// ValidateSecretName validates a secret name using the default internal prefix.
func ValidateSecretName(name string, includeInternal bool) error {
	return ValidateSecretNameFor(name, includeInternal, InternalSecretPrefix)
}

// ValidateSecretNameFor validates a secret name, optionally allowing internal secrets
// identified by the given prefix (as well as the default internal prefix).
func ValidateSecretNameFor(name string, includeInternal bool, prefix string) error {
	if prefix == "" {
		prefix = InternalSecretPrefix
	}
	if !includeInternal {
		if IsInternalSecretFor(name, prefix) {
			return fmt.Errorf("%w: cannot operate on internal secrets (%s*); use --all to include them", ErrInvalidName, prefix)
		}
		if prefix != InternalSecretPrefix && IsInternalSecret(name) {
			return fmt.Errorf("%w: cannot operate on internal secrets (%s*); use --all to include them", ErrInvalidName, InternalSecretPrefix)
		}
	}
	return ValidateName(name)
}

// ValidateUserSecretName validates a secret name for user operations.
// Returns an error if the name is invalid or uses the reserved internal prefix.
func ValidateUserSecretName(name string) error {
	return ValidateSecretName(name, false)
}

// ValidateUserSecretNameFor validates a secret name for user operations, rejecting
// both the configured internal prefix and the default internal prefix.
func ValidateUserSecretNameFor(name, prefix string) error {
	return ValidateSecretNameFor(name, false, prefix)
}

// FilterSecrets filters secret names, optionally including internal secrets.
// When includeInternal is false, internal secrets are excluded using the default prefix.
func FilterSecrets(names []string, includeInternal bool) []string {
	return FilterSecretsFor(names, includeInternal, InternalSecretPrefix)
}

// FilterSecretsFor filters secret names using the given internal-secret prefix.
func FilterSecretsFor(names []string, includeInternal bool, prefix string) []string {
	if includeInternal {
		return names
	}
	return FilterUserSecretsFor(names, prefix)
}

// FilterUserSecrets filters out internal secrets from a list using the default prefix.
func FilterUserSecrets(names []string) []string {
	return FilterUserSecretsFor(names, InternalSecretPrefix)
}

// FilterUserSecretsFor filters out secrets matching the given prefix.
func FilterUserSecretsFor(names []string, prefix string) []string {
	result := make([]string, 0, len(names))
	for _, name := range names {
		if !IsInternalSecretFor(name, prefix) {
			result = append(result, name)
		}
	}
	return result
}

// SecretType returns "internal" or "user" based on the default secret name prefix.
func SecretType(name string) string {
	return SecretTypeFor(name, InternalSecretPrefix)
}

// SecretTypeFor returns "internal" or "user" based on the given internal secret prefix
// as well as the default internal prefix.
func SecretTypeFor(name, prefix string) string {
	if IsInternalSecretFor(name, prefix) || IsInternalSecret(name) {
		return "internal"
	}
	return "user"
}

// ListSecretItems filters, deterministically sorts, and classifies secret names
// into metadata items without reading secret values.
func ListSecretItems(names []string, includeInternal bool, binaryName string) []SecretListItem {
	return ListSecretItemsWithMetadata(names, nil, includeInternal, binaryName)
}

// ListSecretItemsWithMetadata filters, deterministically sorts, and classifies secret names
// while attaching any stored plaintext metadata without reading secret values.
func ListSecretItemsWithMetadata(names []string, metadata map[string]SecretMetadata, includeInternal bool, binaryName string) []SecretListItem {
	prefix := InternalSecretPrefixFor(binaryName)
	filtered := FilterSecretsFor(names, includeInternal, prefix)
	if !includeInternal && prefix != InternalSecretPrefix {
		filtered = FilterSecrets(filtered, false)
	}

	sorted := slices.Clone(filtered)
	slices.Sort(sorted)

	items := make([]SecretListItem, len(sorted))
	for i, name := range sorted {
		item := SecretListItem{
			Name: name,
			Type: SecretTypeFor(name, prefix),
		}
		if meta, ok := metadata[name]; ok {
			item.Description = meta.Description
			if len(meta.Tags) > 0 {
				item.Tags = maps.Clone(meta.Tags)
			}
			if !meta.CreatedAt.IsZero() {
				item.CreatedAt = meta.CreatedAt.UTC().Format(time.RFC3339)
			}
			if !meta.UpdatedAt.IsZero() {
				item.UpdatedAt = meta.UpdatedAt.UTC().Format(time.RFC3339)
			}
		}
		items[i] = item
	}
	return items
}

// FilterSecretItemsByTags returns a non-nil slice containing only items whose
// Tags map contains every key-value pair in requiredTags.
func FilterSecretItemsByTags(items []SecretListItem, requiredTags map[string]string) []SecretListItem {
	if len(requiredTags) == 0 {
		if items == nil {
			return []SecretListItem{}
		}
		return items
	}
	filtered := make([]SecretListItem, 0, len(items))
	for _, item := range items {
		if len(item.Tags) < len(requiredTags) {
			continue
		}
		matched := true
		for k, v := range requiredTags {
			got, ok := item.Tags[k]
			if !ok || got != v {
				matched = false
				break
			}
		}
		if matched {
			filtered = append(filtered, item)
		}
	}
	return filtered
}
