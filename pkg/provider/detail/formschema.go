// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package detail

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/settings"
)

const (
	providerFormSchemaDraftURI = "https://json-schema.org/draft/2020-12/schema"
	providerFormArgStyle       = "positional-kv"
	providerFormActionLabel    = "run"
)

// BuildProviderFormSchema builds a Draft 2020-12 JSON Schema decorated with
// x-kvx-form for interactively constructing and running a provider invocation.
// When operation is non-empty and the provider declares matching per-operation
// metadata, the schema is scoped to that operation (using its InputSchema when
// available) and initialValues pre-populates "operation". Any fields listed in
// desc.SensitiveFields are marked writeOnly with format "password" and stripped
// of default/examples/enum values so secrets remain masked in the TUI.
func BuildProviderFormSchema(desc *provider.Descriptor, binaryName, operation string) ([]byte, map[string]any, error) {
	if desc == nil {
		return nil, nil, errors.New("provider descriptor cannot be nil")
	}

	bin := strings.TrimSpace(binaryName)
	if bin == "" {
		bin = settings.CliBinaryName
	}

	var opDesc *provider.OperationDescriptor
	if strings.TrimSpace(operation) != "" && len(desc.Operations) > 0 {
		opDesc = desc.GetOperation(operation)
	}

	sourceSchema := desc.Schema
	if opDesc != nil && opDesc.InputSchema != nil && len(opDesc.InputSchema.Properties) > 0 {
		sourceSchema = opDesc.InputSchema
	}

	doc := jsonSchemaToExactMap(sourceSchema)
	doc["$schema"] = providerFormSchemaDraftURI
	doc["type"] = "object"
	props, ok := doc["properties"].(map[string]any)
	if !ok || props == nil {
		props = map[string]any{}
		doc["properties"] = props
	}

	markSensitiveProviderProperties(props, desc.SensitiveFields)
	annotateStructuredProviderProperties(props)

	initialValues := map[string]any{}

	// Ensure operation enum is populated when the provider declares operations.
	// When scoped to a specific operation, lock the selector to that operation
	// so the dropdown stays aligned with the operation-specific InputSchema.
	if len(desc.Operations) > 0 {
		opNames := desc.OperationNames()
		if len(opNames) > 0 {
			opProp, exists := props["operation"].(map[string]any)
			if !exists {
				opProp = map[string]any{
					"type":        "string",
					"title":       "Operation",
					"description": "Provider operation to execute",
				}
				props["operation"] = opProp
			}
			if opDesc != nil {
				opProp["enum"] = []any{opDesc.Name}
				opProp["default"] = opDesc.Name
			} else if _, hasEnum := opProp["enum"]; !hasEnum {
				enumAny := make([]any, len(opNames))
				for i, n := range opNames {
					enumAny[i] = n
				}
				opProp["enum"] = enumAny
			}
		}
		if opDesc != nil {
			initialValues["operation"] = opDesc.Name
		}
	}

	title := desc.DisplayName
	if title == "" {
		title = desc.Name
	}
	description := desc.Description
	if opDesc != nil {
		title = fmt.Sprintf("%s: %s", title, opDesc.Name)
		if opDesc.Description != "" {
			description = opDesc.Description
		}
	}

	fieldOrder := orderProviderFields(doc, len(desc.Operations) > 0)
	formExt := map[string]any{
		"title":         SanitizeInlineText(title),
		"target":        SanitizeInlineText(desc.Name),
		"commandPrefix": SanitizeCommandText(fmt.Sprintf("%s run provider %s", bin, desc.Name)),
		"argStyle":      providerFormArgStyle,
		"actionLabel":   providerFormActionLabel,
	}
	if description != "" {
		formExt["description"] = SanitizeInlineText(description)
	}
	if len(fieldOrder) > 0 {
		orderAny := make([]any, len(fieldOrder))
		for i, name := range fieldOrder {
			orderAny[i] = name
		}
		formExt["fieldOrder"] = orderAny
	}
	doc["x-kvx-form"] = formExt

	raw, err := json.Marshal(doc)
	if err != nil {
		return nil, nil, fmt.Errorf("marshaling provider form schema: %w", err)
	}
	return raw, initialValues, nil
}

func jsonSchemaToExactMap(s *jsonschema.Schema) map[string]any {
	if s == nil {
		return map[string]any{
			"type":       "object",
			"properties": map[string]any{},
		}
	}
	if m, ok := buildOperationSchemaOutput(s).(map[string]any); ok && m != nil {
		return m
	}
	return map[string]any{
		"type":       "object",
		"properties": map[string]any{},
	}
}

func markSensitiveProviderProperties(props map[string]any, sensitiveFields []string) {
	if len(props) == 0 || len(sensitiveFields) == 0 {
		return
	}
	sensitiveSet := make(map[string]bool, len(sensitiveFields))
	for _, f := range sensitiveFields {
		if trimmed := strings.TrimSpace(f); trimmed != "" {
			sensitiveSet[strings.ToLower(trimmed)] = true
		}
	}
	for name, rawProp := range props {
		if !sensitiveSet[strings.ToLower(name)] {
			continue
		}
		prop, ok := rawProp.(map[string]any)
		if !ok {
			continue
		}
		prop["writeOnly"] = true
		prop["format"] = "password"
		delete(prop, "default")
		delete(prop, "examples")
		delete(prop, "enum")
	}
}

func orderProviderFields(doc map[string]any, hasDeclaredOps bool) []string {
	props, ok := doc["properties"].(map[string]any)
	if !ok || len(props) == 0 {
		return nil
	}

	requiredSet := make(map[string]bool)
	if reqRaw, ok := doc["required"].([]any); ok {
		for _, item := range reqRaw {
			if name, ok := item.(string); ok {
				requiredSet[name] = true
			}
		}
	}

	pinOperation := false
	var required, optional []string
	for name := range props {
		if name == "operation" && (requiredSet["operation"] || hasDeclaredOps) {
			pinOperation = true
			continue
		}
		if requiredSet[name] {
			required = append(required, name)
		} else {
			optional = append(optional, name)
		}
	}
	sort.Strings(required)
	sort.Strings(optional)

	out := make([]string, 0, len(props))
	if pinOperation {
		out = append(out, "operation")
	}
	out = append(out, required...)
	out = append(out, optional...)
	return out
}

// annotateStructuredProviderProperties appends JSON editing hints to object and
// untyped schema properties so interactive form users know structured values
// should be entered as JSON.
func annotateStructuredProviderProperties(props map[string]any) {
	for _, rawProp := range props {
		prop, ok := rawProp.(map[string]any)
		if !ok {
			continue
		}
		if _, hasEnum := prop["enum"]; hasEnum {
			continue
		}
		typ, _ := prop["type"].(string)
		var hint string
		switch typ {
		case "object":
			hint = "(JSON object)"
		case "":
			if _, hasTypes := prop["types"]; !hasTypes {
				hint = "(JSON value)"
			}
		}
		if hint == "" {
			continue
		}
		desc, _ := prop["description"].(string)
		if strings.Contains(strings.ToLower(desc), "json") {
			continue
		}
		if desc == "" {
			prop["description"] = strings.Trim(hint, "()")
		} else {
			prop["description"] = desc + " " + hint
		}
	}
}

// DecodeStructuredFormInputs decodes JSON string values submitted through an
// interactive x-kvx-form for object, array-of-object, or untyped provider
// properties so provider schema validation and execution receive structured Go
// maps/slices instead of raw JSON strings.
func DecodeStructuredFormInputs(desc *provider.Descriptor, operation string, values map[string]any) (map[string]any, error) {
	if len(values) == 0 {
		return map[string]any{}, nil
	}

	var sourceSchema *jsonschema.Schema
	if desc != nil {
		sourceSchema = desc.Schema
		if strings.TrimSpace(operation) != "" && len(desc.Operations) > 0 {
			if opDesc := desc.GetOperation(operation); opDesc != nil && opDesc.InputSchema != nil && len(opDesc.InputSchema.Properties) > 0 {
				sourceSchema = opDesc.InputSchema
			}
		}
	}

	out := make(map[string]any, len(values))
	for k, v := range values {
		var propSchema *jsonschema.Schema
		if sourceSchema != nil && sourceSchema.Properties != nil {
			propSchema = sourceSchema.Properties[k]
		}
		if propSchema == nil {
			out[k] = v
			continue
		}

		decoded, keep, err := decodeStructuredValue(k, propSchema, v)
		if err != nil {
			return nil, err
		}
		if keep {
			out[k] = decoded
		}
	}
	return out, nil
}

func schemaPropertyType(s *jsonschema.Schema) string {
	if s == nil {
		return ""
	}
	if s.Type != "" {
		return s.Type
	}
	if len(s.Types) == 1 {
		return s.Types[0]
	}
	return ""
}

func decodeStructuredValue(name string, propSchema *jsonschema.Schema, v any) (any, bool, error) {
	propType := schemaPropertyType(propSchema)
	switch propType {
	case "object":
		str, isStr := v.(string)
		if !isStr {
			return v, true, nil
		}
		trimmed := strings.TrimSpace(str)
		if trimmed == "" {
			return nil, false, nil
		}
		var parsed any
		if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil {
			return nil, false, fmt.Errorf("input %q must be a valid JSON object: %w", name, err)
		}
		obj, ok := parsed.(map[string]any)
		if !ok {
			return nil, false, fmt.Errorf("input %q must be a JSON object (got %T)", name, parsed)
		}
		return obj, true, nil

	case "array":
		if str, isStr := v.(string); isStr {
			trimmed := strings.TrimSpace(str)
			if trimmed == "" {
				return nil, false, nil
			}
			if strings.HasPrefix(trimmed, "[") {
				var parsed []any
				if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil {
					return nil, false, fmt.Errorf("input %q must be a valid JSON array: %w", name, err)
				}
				return parsed, true, nil
			}
			return v, true, nil
		}
		if propSchema.Items != nil && schemaPropertyType(propSchema.Items) == "object" {
			return decodeObjectSliceElements(name, v)
		}
		return v, true, nil

	case "":
		str, isStr := v.(string)
		if !isStr {
			return v, true, nil
		}
		trimmed := strings.TrimSpace(str)
		if strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") {
			var parsed any
			if err := json.Unmarshal([]byte(trimmed), &parsed); err == nil {
				return parsed, true, nil
			}
		}
		return v, true, nil

	default:
		return v, true, nil
	}
}

func decodeObjectSliceElements(name string, v any) (any, bool, error) {
	switch elems := v.(type) {
	case []string:
		out := make([]any, 0, len(elems))
		for i, raw := range elems {
			trimmed := strings.TrimSpace(raw)
			if trimmed == "" {
				continue
			}
			var parsed any
			if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil {
				return nil, false, fmt.Errorf("input %q[%d] must be a valid JSON object: %w", name, i, err)
			}
			obj, ok := parsed.(map[string]any)
			if !ok {
				return nil, false, fmt.Errorf("input %q[%d] must be a JSON object (got %T)", name, i, parsed)
			}
			out = append(out, obj)
		}
		return out, true, nil
	case []any:
		out := make([]any, 0, len(elems))
		for i, elem := range elems {
			if raw, ok := elem.(string); ok {
				trimmed := strings.TrimSpace(raw)
				if trimmed == "" {
					continue
				}
				var parsed any
				if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil {
					return nil, false, fmt.Errorf("input %q[%d] must be a valid JSON object: %w", name, i, err)
				}
				obj, ok := parsed.(map[string]any)
				if !ok {
					return nil, false, fmt.Errorf("input %q[%d] must be a JSON object (got %T)", name, i, parsed)
				}
				out = append(out, obj)
				continue
			}
			out = append(out, elem)
		}
		return out, true, nil
	default:
		return v, true, nil
	}
}
