// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package secrets

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/settings"
)

// SetFormValues holds parsed values submitted from the interactive 'secrets set -i' form.
type SetFormValues struct {
	Name           string
	Value          string
	Description    string
	DescriptionSet bool
	Tags           []string
	Overwrite      bool
}

// SetFormOptions configures optional pre-populated CLI flags preserved in the
// interactive 'secrets set -i' form's commandPrefix so copied commands emit
// valid repeated --tag arguments.
type SetFormOptions struct {
	ExtraTags []string
	ClearTags bool
}

// SetFormSchema returns the JSON Schema with x-kvx-form extensions used by
// 'secrets set -i'. The secret value field is marked format: "password" and
// writeOnly: true so kvx masks input and redacts copied commands.
func SetFormSchema(binaryName string) ([]byte, error) {
	return SetFormSchemaWithOptions(binaryName, SetFormOptions{})
}

// SetFormSchemaWithOptions returns the JSON Schema with x-kvx-form extensions
// for 'secrets set -i', preserving any pre-supplied repeated --tag flags and
// --clear-tags in commandPrefix so submission and copied commands remain
// lossless and identical.
func SetFormSchemaWithOptions(binaryName string, opts SetFormOptions) ([]byte, error) {
	if strings.TrimSpace(binaryName) == "" {
		binaryName = settings.CliBinaryName
	}

	prefixParts := []string{posixShellQuote(binaryName), "secrets", "set"}
	if opts.ClearTags {
		prefixParts = append(prefixParts, "--clear-tags")
	}
	for _, t := range opts.ExtraTags {
		if trimmed := strings.TrimSpace(t); trimmed != "" {
			prefixParts = append(prefixParts, "--tag", posixShellQuote(trimmed))
		}
	}

	tagTitle := "Tag"
	tagDesc := "Optional plaintext metadata tag in key=value format (pass repeated --tag flags on CLI for multiple tags)"
	if len(opts.ExtraTags) > 0 {
		tagTitle = "Additional Tag"
		tagDesc = "Optional additional plaintext metadata tag in key=value format (appended to pre-specified --tag flags)"
	}

	doc := map[string]any{
		"$schema":  "https://json-schema.org/draft/2020-12/schema",
		"type":     "object",
		"required": []string{"name", "value"},
		"x-kvx-form": map[string]any{
			"title":         "Set Secret",
			"description":   "Store an encrypted secret and optional plaintext metadata.",
			"target":        "secrets-set",
			"commandPrefix": strings.Join(prefixParts, " "),
			"argStyle":      tui.FormArgStyleFlags,
			"fieldOrder":    []string{"name", "value", "description", "tag", "overwrite"},
		},
		"properties": map[string]any{
			"name": map[string]any{
				"type":        "string",
				"title":       "Secret Name",
				"description": "Unique identifier for the secret",
				"minLength":   1,
				"maxLength":   255,
			},
			"value": map[string]any{
				"type":        "string",
				"title":       "Secret Value",
				"description": "Secret payload (masked on screen and in copied commands)",
				"format":      "password",
				"writeOnly":   true,
			},
			"description": map[string]any{
				"type":        "string",
				"title":       "Description",
				"description": "Optional plaintext description stored in metadata.json (never store secrets here)",
				"maxLength":   500,
			},
			"tag": map[string]any{
				"type":        "string",
				"title":       tagTitle,
				"description": tagDesc,
				"maxLength":   1000,
			},
			"overwrite": map[string]any{
				"type":        "boolean",
				"title":       "Overwrite Existing",
				"description": "Replace the secret value if it already exists",
				"default":     false,
			},
		},
	}

	raw, err := json.Marshal(doc)
	if err != nil {
		return nil, fmt.Errorf("marshaling secrets set form schema: %w", err)
	}
	return raw, nil
}

// ParseSetFormValues converts a submitted kvx form values map into SetFormValues.
// String tag inputs are preserved verbatim as a single key=value tag without
// splitting on commas so tag values containing commas round-trip losslessly.
func ParseSetFormValues(values map[string]any) SetFormValues {
	var out SetFormValues
	if values == nil {
		return out
	}
	if s, ok := values["name"].(string); ok {
		out.Name = strings.TrimSpace(s)
	}
	if s, ok := values["value"].(string); ok {
		out.Value = s
	}
	if s, ok := values["description"].(string); ok && s != "" {
		out.Description = s
		out.DescriptionSet = true
	}
	out.Tags = extractFormTags(values["tag"])
	if len(out.Tags) == 0 {
		out.Tags = extractFormTags(values["tags"])
	}
	if b, ok := values["overwrite"].(bool); ok {
		out.Overwrite = b
	}
	return out
}

func extractFormTags(v any) []string {
	switch tv := v.(type) {
	case string:
		trimmed := strings.TrimSpace(tv)
		if trimmed == "" {
			return nil
		}
		return []string{trimmed}
	case []string:
		var out []string
		for _, item := range tv {
			if trimmed := strings.TrimSpace(item); trimmed != "" {
				out = append(out, trimmed)
			}
		}
		return out
	case []any:
		var out []string
		for _, item := range tv {
			if s, ok := item.(string); ok {
				if trimmed := strings.TrimSpace(s); trimmed != "" {
					out = append(out, trimmed)
				}
			}
		}
		return out
	default:
		return nil
	}
}

func posixShellQuote(s string) string {
	if s == "" {
		return "''"
	}
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') ||
			r == '-' || r == '_' || r == '.' || r == '/' || r == ':' || r == '@' || r == '=' {
			continue
		}
		return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'"
	}
	return s
}
