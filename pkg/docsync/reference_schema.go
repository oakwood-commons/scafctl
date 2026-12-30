// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package docsync

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/oakwood-commons/scafctl/pkg/schema"
)

var primarySchemaKindOrder = []string{
	"solution",
	"spec",
	"resolver",
	"workflow",
	"action",
	"retry",
	"valueref",
	"tokenref",
	"function",
	"provider",
	"schema",
}

func renderSolutionSchemaReference() (string, error) {
	kinds, err := schema.ListKinds()
	if err != nil {
		return "", fmt.Errorf("listing schema kinds: %w", err)
	}

	solSchemaBytes, err := schema.GenerateSolutionSchema()
	if err != nil {
		return "", fmt.Errorf("generating solution JSON schema: %w", err)
	}
	var solSchemaDoc map[string]any
	if err := json.Unmarshal(solSchemaBytes, &solSchemaDoc); err != nil {
		return "", fmt.Errorf("parsing solution JSON schema: %w", err)
	}
	defs, _ := solSchemaDoc["$defs"].(map[string]any)
	kindSchemas := buildKindSchemaLookup(solSchemaDoc, defs)

	byName := make(map[string]*schema.KindDefinition, len(kinds))
	for _, k := range kinds {
		byName[k.Name] = k
	}

	ordered := make([]*schema.KindDefinition, 0, len(kinds))
	seen := make(map[string]bool, len(kinds))
	for _, name := range primarySchemaKindOrder {
		if k, ok := byName[name]; ok {
			ordered = append(ordered, k)
			seen[name] = true
		}
	}
	var extras []string
	for name := range byName {
		if !seen[name] {
			extras = append(extras, name)
		}
	}
	sort.Strings(extras)
	for _, name := range extras {
		ordered = append(ordered, byName[name])
	}

	var b strings.Builder
	b.WriteString(renderFrontmatter("Solution YAML Schema Reference", 14))
	b.WriteString("# Solution YAML Schema Reference\n\n")
	b.WriteString("Field-level reference for `scafctl.io/v1` Solution YAML types generated from `pkg/schema`.\n\n")
	b.WriteString("Inspect any kind live in your terminal with `scafctl explain <kind>` or `scafctl explain <kind>.<field>`.\n\n")

	b.WriteString("## Kind Overview\n\n")
	b.WriteString("| Kind | Aliases | CLI Lookup | Summary |\n")
	b.WriteString("|------|---------|------------|---------|\n")
	for _, k := range ordered {
		aliases := joinInlineCode(k.Aliases)
		summary := firstSentence(k.Description)
		fmt.Fprintf(&b, "| [%s](#%s) | %s | `scafctl explain %s` | %s |\n",
			"`"+k.Name+"`",
			markdownAnchor(k.Name),
			aliases,
			k.Name,
			escapeTableCell(summary),
		)
	}
	b.WriteString("\n")

	for _, k := range ordered {
		writeSchemaKindSection(&b, k, kindSchemas[k.Name], defs)
	}

	return b.String(), nil
}

func buildKindSchemaLookup(doc, defs map[string]any) map[string]map[string]any {
	specNode := resolveChildSchemaNode(doc, defs, "spec")
	resolverNode := resolveChildSchemaNode(specNode, defs, "resolvers")
	workflowNode := resolveChildSchemaNode(specNode, defs, "workflow")
	actionNode := resolveChildSchemaNode(workflowNode, defs, "actions")
	retryNode := resolveChildSchemaNode(actionNode, defs, "retry")
	functionNode := resolveChildSchemaNode(specNode, defs, "functions")
	valueRefNode := resolveChildSchemaNode(workflowNode, defs, "defaultOutputDir")
	tokenRefNode := findSchemaDefBySuffix(defs, "TokenRef")

	return map[string]map[string]any{
		"solution": doc,
		"spec":     specNode,
		"resolver": resolverNode,
		"workflow": workflowNode,
		"action":   actionNode,
		"retry":    retryNode,
		"valueref": valueRefNode,
		"tokenref": tokenRefNode,
		"function": functionNode,
	}
}

func writeSchemaKindSection(b *strings.Builder, k *schema.KindDefinition, kindSchema, defs map[string]any) {
	fmt.Fprintf(b, "## `%s`\n\n", k.Name)
	if desc := strings.TrimSpace(k.Description); desc != "" {
		b.WriteString(asciiSanitize(collapseWhitespace(desc)) + "\n\n")
	}

	b.WriteString(renderCodeBlock("shell", "scafctl explain "+k.Name))
	b.WriteString("\n")

	if k.TypeInfo == nil || len(k.TypeInfo.Fields) == 0 {
		b.WriteString("No introspectable struct fields.\n\n")
		return
	}

	var rows []schemaFieldRow
	flattenSchemaFields("", k.TypeInfo.Fields, kindSchema, defs, 0, 3, &rows)
	if len(rows) == 0 {
		return
	}

	b.WriteString("| Field | Type | Required | Constraints | Description |\n")
	b.WriteString("|-------|------|----------|-------------|-------------|\n")
	for _, row := range rows {
		req := "No"
		if row.required {
			req = "Yes"
		}
		constraints := row.constraints
		if constraints == "" {
			constraints = "--"
		}
		fmt.Fprintf(b, "| `%s` | `%s` | %s | %s | %s |\n",
			escapeTableCell(row.path),
			escapeTableCell(row.fieldType),
			req,
			escapeTableCell(constraints),
			escapeTableCell(row.description),
		)
	}
	b.WriteString("\n")
}

type schemaFieldRow struct {
	path        string
	fieldType   string
	required    bool
	constraints string
	description string
}

func flattenSchemaFields(prefix string, fields []schema.FieldInfo, schemaNode, defs map[string]any, depth, maxDepth int, out *[]schemaFieldRow) {
	for _, f := range fields {
		fieldPath := f.Name
		if prefix != "" {
			fieldPath = prefix + "." + f.Name
		}

		desc := strings.TrimSpace(f.Description)
		if f.Deprecated {
			marker := "[DEPRECATED]"
			if f.DeprecatedReplacement != "" {
				marker = fmt.Sprintf("[DEPRECATED -- use `%s`]", f.DeprecatedReplacement)
			}
			if desc != "" {
				desc = marker + " " + desc
			} else {
				desc = marker
			}
		}

		req := f.Required || isFieldRequiredInJSONSchema(schemaNode, defs, f.Name)
		*out = append(*out, schemaFieldRow{
			path:        fieldPath,
			fieldType:   schema.FormatFieldType(f),
			required:    req,
			constraints: formatSchemaConstraints(f),
			description: desc,
		})

		if len(f.NestedFields) > 0 && depth+1 < maxDepth {
			childSchema := resolveChildSchemaNode(schemaNode, defs, f.Name)
			flattenSchemaFields(fieldPath, f.NestedFields, childSchema, defs, depth+1, maxDepth, out)
		}
	}
}

func isFieldRequiredInJSONSchema(node, defs map[string]any, fieldName string) bool {
	if node == nil {
		return false
	}
	node = derefSchemaNode(node, defs)
	if hasRequiredField(node, fieldName) {
		return true
	}
	// Check single-object union wrappers (such as TokenRef's string-or-object anyOf).
	for _, key := range []string{"anyOf", "oneOf"} {
		branches, ok := node[key].([]any)
		if !ok {
			continue
		}
		var objBranch map[string]any
		objCount := 0
		for _, raw := range branches {
			m, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			m = derefSchemaNode(m, defs)
			if schemaHasType(m, "object") {
				objBranch = m
				objCount++
			}
		}
		if objCount == 1 && hasRequiredField(objBranch, fieldName) {
			return true
		}
	}
	return false
}

func schemaHasType(node map[string]any, want string) bool {
	if node == nil {
		return false
	}
	switch t := node["type"].(type) {
	case string:
		return t == want
	case []any:
		for _, item := range t {
			if s, ok := item.(string); ok && s == want {
				return true
			}
		}
	}
	return false
}

func hasRequiredField(node map[string]any, fieldName string) bool {
	if node == nil {
		return false
	}
	reqList, ok := node["required"].([]any)
	if !ok {
		return false
	}
	for _, item := range reqList {
		if s, ok := item.(string); ok && s == fieldName {
			return true
		}
	}
	return false
}

func resolveChildSchemaNode(node, defs map[string]any, fieldName string) map[string]any {
	rawProp := lookupPropertySchema(node, defs, fieldName, 0)
	if rawProp == nil {
		return nil
	}
	prop := derefSchemaNode(rawProp, defs)
	if schemaHasType(prop, "array") {
		if items, ok := prop["items"].(map[string]any); ok {
			return derefSchemaNode(items, defs)
		}
	}
	if ap, ok := prop["additionalProperties"].(map[string]any); ok {
		return derefSchemaNode(ap, defs)
	}
	return prop
}

func lookupPropertySchema(node, defs map[string]any, fieldName string, depth int) map[string]any {
	if node == nil || depth >= 8 {
		return nil
	}
	node = derefSchemaNode(node, defs)
	if props, ok := node["properties"].(map[string]any); ok {
		if rawProp, ok := props[fieldName].(map[string]any); ok {
			return rawProp
		}
	}
	for _, key := range []string{"anyOf", "oneOf", "allOf"} {
		branches, ok := node[key].([]any)
		if !ok {
			continue
		}
		for _, raw := range branches {
			m, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			if found := lookupPropertySchema(m, defs, fieldName, depth+1); found != nil {
				return found
			}
		}
	}
	return nil
}

func derefSchemaNode(node, defs map[string]any) map[string]any {
	for i := 0; i < 8 && node != nil; i++ {
		ref, ok := node["$ref"].(string)
		if !ok || !strings.HasPrefix(ref, "#/$defs/") || defs == nil {
			return node
		}
		name := strings.TrimPrefix(ref, "#/$defs/")
		target, ok := defs[name].(map[string]any)
		if !ok {
			return node
		}
		node = target
	}
	return node
}

func findSchemaDefBySuffix(defs map[string]any, suffix string) map[string]any {
	for k, v := range defs {
		if strings.HasSuffix(k, suffix) {
			if m, ok := v.(map[string]any); ok {
				return m
			}
		}
	}
	return nil
}

func formatSchemaConstraints(f schema.FieldInfo) string {
	var parts []string
	if f.Default != "" {
		parts = append(parts, "default: `"+f.Default+"`")
	}
	if f.MinLength != nil || f.MaxLength != nil {
		switch {
		case f.MinLength != nil && f.MaxLength != nil:
			parts = append(parts, fmt.Sprintf("len: %d..%d", *f.MinLength, *f.MaxLength))
		case f.MinLength != nil:
			parts = append(parts, fmt.Sprintf("minLen: %d", *f.MinLength))
		default:
			parts = append(parts, fmt.Sprintf("maxLen: %d", *f.MaxLength))
		}
	}
	if f.Minimum != nil || f.Maximum != nil {
		switch {
		case f.Minimum != nil && f.Maximum != nil:
			parts = append(parts, fmt.Sprintf("range: %v..%v", *f.Minimum, *f.Maximum))
		case f.Minimum != nil:
			parts = append(parts, fmt.Sprintf("min: %v", *f.Minimum))
		default:
			parts = append(parts, fmt.Sprintf("max: %v", *f.Maximum))
		}
	}
	if f.MinItems != nil || f.MaxItems != nil {
		switch {
		case f.MinItems != nil && f.MaxItems != nil:
			parts = append(parts, fmt.Sprintf("items: %d..%d", *f.MinItems, *f.MaxItems))
		case f.MinItems != nil:
			parts = append(parts, fmt.Sprintf("minItems: %d", *f.MinItems))
		default:
			parts = append(parts, fmt.Sprintf("maxItems: %d", *f.MaxItems))
		}
	}
	if len(f.Enum) > 0 {
		parts = append(parts, "enum: "+strings.Join(f.Enum, ", "))
	}
	if f.Format != "" {
		parts = append(parts, "format: "+f.Format)
	}
	if f.Pattern != "" {
		parts = append(parts, "pattern: `"+f.Pattern+"`")
	}
	return strings.Join(parts, "; ")
}

func firstSentence(s string) string {
	s = collapseWhitespace(s)
	if idx := strings.Index(s, ". "); idx >= 0 {
		return s[:idx+1]
	}
	return s
}

func collapseWhitespace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}
