// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package inspect

import (
	"fmt"
	"reflect"
	"strings"

	provdetail "github.com/oakwood-commons/scafctl/pkg/provider/detail"
)

// BuildUsageCardData projects UsageInfo into a sanitized map suitable for
// kvx x-kvx-detail card rendering. All untrusted solution strings are stripped
// of terminal escape sequences and unsafe control characters before returning.
func BuildUsageCardData(u *UsageInfo) map[string]any {
	if u == nil {
		return map[string]any{}
	}

	displayTitle := provdetail.SanitizeInlineText(u.Name)
	if u.DisplayName != "" {
		displayTitle = provdetail.SanitizeInlineText(u.DisplayName)
	}
	title := displayTitle
	if u.Version != "" {
		title = fmt.Sprintf("%s (%s)", displayTitle, provdetail.SanitizeInlineText(u.Version))
	}

	data := map[string]any{
		"title": title,
	}
	if synopsis := provdetail.SanitizeInlineText(u.Synopsis); synopsis != "" {
		data["synopsis"] = synopsis
	}
	if len(u.Tags) > 0 {
		tags := make([]string, 0, len(u.Tags))
		for _, t := range u.Tags {
			if clean := provdetail.SanitizeInlineText(t); clean != "" {
				tags = append(tags, clean)
			}
		}
		if len(tags) > 0 {
			data["tags"] = tags
		}
	}
	if details := provdetail.SanitizeMultilineText(u.Details); details != "" {
		data["details"] = strings.TrimRight(details, "\n")
	}

	runLine := provdetail.SanitizeCommandText(u.Run)
	if runLine != "" {
		data["run"] = runLine
	}

	if len(u.Examples) > 0 {
		examples := make([]string, 0, len(u.Examples))
		for _, ex := range u.Examples {
			var lines []string
			if desc := provdetail.SanitizeInlineText(ex.Description); desc != "" {
				lines = append(lines, "# "+desc)
			}
			if exCmd := provdetail.SanitizeCommandText(ex.Command); exCmd != "" {
				lines = append(lines, exCmd)
			}
			if len(lines) > 0 {
				examples = append(examples, strings.Join(lines, "\n"))
			}
		}
		if len(examples) > 0 {
			data["examples"] = examples
		}
	}

	if len(u.Params) > 0 {
		params := make([]map[string]any, 0, len(u.Params))
		for _, p := range u.Params {
			status := ""
			if p.Required {
				status = "required"
			} else if defStr, ok := formatCardParamValue(p.Default); ok {
				if cleanDef := provdetail.SanitizeCommandText(defStr); cleanDef != "" {
					status = fmt.Sprintf("default: %s", cleanDef)
				}
			}

			var descParts []string
			if desc := provdetail.SanitizeInlineText(p.Description); desc != "" {
				descParts = append(descParts, desc)
			}
			if len(p.AllowedValues) > 0 {
				descParts = append(descParts, "values: "+joinSanitizedAny(p.AllowedValues))
			}
			if exStr, ok := formatCardParamValue(p.Example); ok {
				if cleanEx := provdetail.SanitizeCommandText(exStr); cleanEx != "" {
					descParts = append(descParts, "example: "+cleanEx)
				}
			}

			params = append(params, map[string]any{
				"name":        provdetail.SanitizeCommandText(p.Name),
				"type":        provdetail.SanitizeInlineText(p.Type),
				"status":      status,
				"description": strings.Join(descParts, " | "),
			})
		}
		data["params"] = params
	}

	if len(u.Actions) > 0 {
		actions := make([]map[string]any, 0, len(u.Actions))
		for _, a := range u.Actions {
			name := provdetail.SanitizeInlineText(a.Name)
			if alias := provdetail.SanitizeInlineText(a.Alias); alias != "" {
				name += " (" + alias + ")"
			}
			if a.Default {
				name += " (default)"
			}
			if a.Internal {
				name += " [internal]"
			}

			cmdLine := provdetail.SanitizeCommandText(a.Command)
			if cmdLine == runLine {
				cmdLine = ""
			}

			paramList := ""
			if len(a.Parameters) > 0 {
				cleanParams := make([]string, 0, len(a.Parameters))
				for _, pn := range a.Parameters {
					cleanParams = append(cleanParams, provdetail.SanitizeCommandText(pn))
				}
				paramList = strings.Join(cleanParams, ", ")
			}

			actions = append(actions, map[string]any{
				"name":        name,
				"description": provdetail.SanitizeInlineText(a.Description),
				"parameters":  paramList,
				"command":     cmdLine,
			})
		}
		data["actions"] = actions
	}

	if len(u.Links) > 0 {
		links := make([]map[string]any, 0, len(u.Links))
		for _, l := range u.Links {
			links = append(links, map[string]any{
				"name": provdetail.SanitizeInlineText(l.Name),
				"url":  provdetail.SanitizeCommandText(l.URL),
			})
		}
		data["links"] = links
	}

	return data
}

func joinSanitizedAny(vals []any) string {
	parts := make([]string, len(vals))
	for i, v := range vals {
		parts[i] = provdetail.SanitizeCommandText(fmt.Sprintf("%v", v))
	}
	return strings.Join(parts, ", ")
}

const maxCardParamScalarLen = 40

// formatCardParamValue formats a parameter default or example compactly for
// card table cells, summarizing complex or lengthy arrays, maps, and structs so
// parameter status and description columns stay readable.
func formatCardParamValue(val any) (string, bool) {
	if val == nil {
		return "", false
	}
	rv := reflect.ValueOf(val)
	for rv.Kind() == reflect.Pointer {
		if rv.IsNil() {
			return "", false
		}
		rv = rv.Elem()
	}

	switch rv.Kind() { //nolint:exhaustive // Only structured kinds need card summarization; scalars fall through.
	case reflect.Slice, reflect.Array:
		n := rv.Len()
		if n == 0 {
			return "", false
		}
		complexElem := false
		for i := range n {
			if isComplexCardValue(rv.Index(i)) {
				complexElem = true
				break
			}
		}
		formatted, ok := FormatParamDefault(rv.Interface())
		if complexElem || n > 3 || !ok || len(formatted) > maxCardParamScalarLen {
			if n == 1 {
				return "[1 item]", true
			}
			return fmt.Sprintf("[%d items]", n), true
		}
		return formatted, true

	case reflect.Map:
		n := rv.Len()
		if n == 0 {
			return "", false
		}
		complexVal := false
		iter := rv.MapRange()
		for iter.Next() {
			if isComplexCardValue(iter.Value()) {
				complexVal = true
				break
			}
		}
		formatted, ok := FormatParamDefault(rv.Interface())
		if complexVal || n > 2 || !ok || len(formatted) > maxCardParamScalarLen {
			if n == 1 {
				return "{1 key}", true
			}
			return fmt.Sprintf("{%d keys}", n), true
		}
		return formatted, true

	case reflect.Struct:
		return "{object}", true

	default:
		return FormatParamDefault(rv.Interface())
	}
}

func isComplexCardValue(v reflect.Value) bool {
	for v.IsValid() && (v.Kind() == reflect.Interface || v.Kind() == reflect.Pointer) {
		if v.IsNil() {
			return false
		}
		v = v.Elem()
	}
	if !v.IsValid() {
		return false
	}
	k := v.Kind()
	return k == reflect.Map || k == reflect.Slice || k == reflect.Array || k == reflect.Struct
}
