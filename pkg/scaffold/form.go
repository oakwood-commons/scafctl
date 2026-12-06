// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package scaffold

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/settings"
)

// ValidProviders lists the provider examples supported by BuildYAML.
var ValidProviders = []string{
	"http", "env", "file", "exec", "directory", "go-template",
}

// DefaultFeatures lists the default scaffold features pre-selected in interactive forms.
var DefaultFeatures = []string{
	"parameters", "resolvers", "actions", "transforms", "validation", "tests",
}

// SolutionFormSchema returns the JSON Schema with x-kvx-form extensions used by
// 'new solution -i'.
func SolutionFormSchema(binaryName string) ([]byte, error) {
	if strings.TrimSpace(binaryName) == "" {
		binaryName = settings.CliBinaryName
	}

	doc := map[string]any{
		"$schema":  "https://json-schema.org/draft/2020-12/schema",
		"type":     "object",
		"required": []string{"name", "description", "features"},
		"x-kvx-form": map[string]any{
			"title":         "New Solution",
			"description":   "Configure a new solution scaffold. Press Alt+D for live YAML preview, Ctrl+S to generate.",
			"target":        "new-solution",
			"commandPrefix": binaryName + " new solution",
			"argStyle":      tui.FormArgStyleFlags,
			"fieldOrder":    []string{"name", "description", "version", "features", "providers", "output-file"},
		},
		"properties": map[string]any{
			"name": map[string]any{
				"type":        "string",
				"title":       "Solution Name",
				"description": "Lowercase letters, numbers, and hyphens (3-60 characters)",
				"minLength":   3,
				"maxLength":   60,
				"pattern":     "^[a-z][a-z0-9-]*$",
			},
			"description": map[string]any{
				"type":        "string",
				"title":       "Description",
				"description": "Brief description of what the solution does",
				"minLength":   1,
				"maxLength":   200,
			},
			"version": map[string]any{
				"type":        "string",
				"title":       "Version",
				"description": "Optional semantic version (e.g. 1.0.0)",
				"maxLength":   64,
			},
			"features": map[string]any{
				"type":        "array",
				"title":       "Features",
				"description": "Scaffold features to include (select at least one)",
				"uniqueItems": true,
				"minItems":    1,
				"default":     DefaultFeatures,
				"items": map[string]any{
					"type": "string",
					"enum": ValidFeatures,
				},
			},
			"providers": map[string]any{
				"type":        "array",
				"title":       "Provider Examples",
				"description": "Optional provider-specific examples to include",
				"uniqueItems": true,
				"items": map[string]any{
					"type": "string",
					"enum": ValidProviders,
				},
			},
			"output-file": map[string]any{
				"type":        "string",
				"title":       "Output File",
				"description": "Optional destination path (leave empty to print YAML to stdout)",
				"maxLength":   1024,
			},
		},
	}

	raw, err := json.Marshal(doc)
	if err != nil {
		return nil, fmt.Errorf("marshaling new solution form schema: %w", err)
	}
	return raw, nil
}

// OptionsFromFormValues converts submitted kvx form values into scaffold.Options
// and the optional output file path.
func OptionsFromFormValues(values map[string]any) (Options, string) {
	var opts Options
	var outputFile string
	if values == nil {
		return opts, ""
	}
	if s, ok := values["name"].(string); ok {
		opts.Name = strings.TrimSpace(s)
	}
	if s, ok := values["description"].(string); ok {
		opts.Description = strings.TrimSpace(s)
	}
	if s, ok := values["version"].(string); ok {
		opts.Version = strings.TrimSpace(s)
	}
	if s, ok := values["output-file"].(string); ok {
		outputFile = strings.TrimSpace(s)
	}

	if featList := toStringSlice(values["features"]); len(featList) > 0 {
		opts.Features = make(map[string]bool, len(featList))
		for _, f := range featList {
			opts.Features[f] = true
		}
	}
	opts.Providers = toStringSlice(values["providers"])

	return opts, outputFile
}

// ValidateFormValues validates submitted kvx form values for 'new solution -i'.
// It rejects an explicit empty feature selection so deselecting all features
// never silently restores all defaults.
func ValidateFormValues(values map[string]any) error {
	if values == nil {
		return fmt.Errorf("select at least one scaffold feature")
	}
	if _, hasFeatures := values["features"]; hasFeatures {
		if len(toStringSlice(values["features"])) == 0 {
			return fmt.Errorf("select at least one scaffold feature")
		}
	}
	return nil
}

// PreviewFromFormValues generates live preview data (filename, features, YAML)
// for kvx's OnFormPreview callback during 'new solution -i'.
func PreviewFromFormValues(values map[string]any) map[string]any {
	opts, outputFile := OptionsFromFormValues(values)
	if opts.Name == "" {
		opts.Name = "my-solution"
	}
	if opts.Description == "" {
		opts.Description = "Solution description"
	}
	var res *Result
	if _, hasFeatures := values["features"]; hasFeatures && len(opts.Features) == 0 {
		res = &Result{
			YAML:     BuildYAML(opts.Name, opts.Description, opts.Version, map[string]bool{}, opts.Providers),
			Filename: fmt.Sprintf("./%s.yaml", opts.Name),
			Features: []string{},
		}
	} else {
		res = Solution(opts)
	}
	preview := map[string]any{
		"filename": res.Filename,
		"features": res.Features,
		"yaml":     res.YAML,
	}
	if outputFile != "" {
		preview["outputFile"] = outputFile
	}
	return preview
}

func toStringSlice(v any) []string {
	switch tv := v.(type) {
	case []string:
		out := make([]string, 0, len(tv))
		for _, s := range tv {
			if trimmed := strings.TrimSpace(s); trimmed != "" {
				out = append(out, trimmed)
			}
		}
		return out
	case []any:
		out := make([]string, 0, len(tv))
		for _, item := range tv {
			if s, ok := item.(string); ok {
				if trimmed := strings.TrimSpace(s); trimmed != "" {
					out = append(out, trimmed)
				}
			}
		}
		return out
	case string:
		if strings.TrimSpace(tv) == "" {
			return nil
		}
		var out []string
		for _, part := range strings.Split(tv, ",") {
			if trimmed := strings.TrimSpace(part); trimmed != "" {
				out = append(out, trimmed)
			}
		}
		return out
	default:
		return nil
	}
}
