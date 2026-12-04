// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

// Package refs provides functions for extracting resolver references from
// Go templates and CEL expressions.
package refs

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/oakwood-commons/scafctl/pkg/celexp"
	"github.com/oakwood-commons/scafctl/pkg/contextvars"
	"github.com/oakwood-commons/scafctl/pkg/gotmpl"
)

// Output represents the output structure for resolver reference extraction.
type Output struct {
	Source     string   `json:"source" yaml:"source"`
	SourceType string   `json:"sourceType" yaml:"sourceType"`
	References []string `json:"references" yaml:"references"`
	Count      int      `json:"count" yaml:"count"`
}

// RefsColumnOrder pins the column order for -o csv so the header row matches
// the struct's logical field order instead of kvx's alphabetical fallback.
var RefsColumnOrder = []string{"source", "sourceType", "references", "count"}

// ToMap flattens Output for kvx's CSV writer, which renders slice cells via
// %v; References is joined so the single CSV row stays readable.
func (o Output) ToMap() map[string]any {
	return map[string]any{
		"source":     o.Source,
		"sourceType": o.SourceType,
		"references": strings.Join(o.References, ", "),
		"count":      o.Count,
	}
}

// ReadStdin reads all content from the given reader, trimming trailing newlines.
func ReadStdin(r io.Reader) (string, error) {
	if r == nil {
		return "", fmt.Errorf("stdin is not available")
	}
	data, err := io.ReadAll(r)
	if err != nil {
		return "", fmt.Errorf("failed to read from stdin: %w", err)
	}
	return strings.TrimSuffix(string(data), "\n"), nil
}

// ExtractFromTemplateFile reads a template file and extracts resolver references.
func ExtractFromTemplateFile(filePath, leftDelim, rightDelim string) ([]string, error) {
	content, err := os.ReadFile(filePath)
	if err != nil {
		return nil, fmt.Errorf("failed to read template file: %w", err)
	}

	return ExtractFromTemplate(string(content), leftDelim, rightDelim)
}

// ExtractFromTemplate extracts resolver references from a Go template string.
func ExtractFromTemplate(content, leftDelim, rightDelim string) ([]string, error) {
	templateRefs, err := gotmpl.GetGoTemplateReferences(content, leftDelim, rightDelim)
	if err != nil {
		return nil, fmt.Errorf("failed to parse template: %w", err)
	}

	// Extract resolver names from paths and deduplicate
	seen := make(map[string]bool)
	var result []string

	for _, ref := range templateRefs {
		// Skip scoped references — they refer to fields inside {{ with }}/{{ range }}
		// bodies where dot has been rebound, not to top-level resolvers.
		if ref.Scoped {
			continue
		}

		name := ExtractResolverName(ref.Path)
		if name != "" && !seen[name] {
			seen[name] = true
			result = append(result, name)
		}
	}

	return result, nil
}

// ExtractFromCEL extracts resolver references from a CEL expression.
func ExtractFromCEL(ctx context.Context, expr string) ([]string, error) {
	celExpr := celexp.Expression(expr)
	vars, err := celExpr.GetUnderscoreVariables(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to parse CEL expression: %w", err)
	}

	return vars, nil
}

// ExtractResolverName extracts the resolver name from a template path.
// e.g., "._.config.host" -> "config", ".config" -> "config"
func ExtractResolverName(path string) string {
	path = strings.TrimPrefix(path, ".")
	if path == "" || path == "_" || path == "_." || path == "__dynamic_root" || path == "__dynamic_resolvers" {
		return ""
	}
	path = strings.TrimPrefix(path, "_.")

	// Get first segment (resolver name)
	seg, _, _ := strings.Cut(path, ".")

	// Engine-injected context variables (_, __cwd, __self, __item, __actions, __file*, ...)
	// are not resolver names, while user resolvers like _internal or __region are preserved.
	if contextvars.Has(seg) {
		return ""
	}

	return seg
}
