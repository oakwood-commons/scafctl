// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

// Package formschema generates deterministic JSON Schema (Draft 2020-12)
// documents from solution parameter metadata and applies orchestrator UI
// customization overrides (such as RHDH Orchestrator, Backstage, RJSF, and kvx
// interactive forms).
package formschema

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"sort"
	"strconv"
	"strings"

	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/inspect"
)

const (
	// Draft202012URI is the canonical JSON Schema dialect URI emitted in "$schema".
	Draft202012URI = "https://json-schema.org/draft/2020-12/schema"

	// JSON Schema primitive type names.
	TypeString  = "string"
	TypeInteger = "integer"
	TypeNumber  = "number"
	TypeBoolean = "boolean"
	TypeArray   = "array"
	TypeObject  = "object"
	TypeNull    = "null"

	// JSON Schema string format values.
	FormatPassword = "password"
	FormatDateTime = "date-time"

	// maxExactFloatInt is 2^53 (9007199254740992), the largest integer magnitude
	// representable without rounding in IEEE-754 float64.
	maxExactFloatInt = 1 << 53
)

// Option configures schema generation in FromSolution, FromUsage, and FromParams.
type Option func(*buildConfig)

type buildConfig struct {
	action          string
	includeInternal bool
	binaryName      string
	title           string
	hasTitle        bool
	description     string
	hasDescription  bool
	schemaID        string
	overrides       map[string]any
	lookup          resolver.DescriptorLookup
}

// WithAction scopes parameter extraction in FromSolution to the named workflow
// action (or its alias) and its transitive dependency closure.
func WithAction(name string) Option {
	return func(c *buildConfig) { c.action = name }
}

// WithIncludeInternal includes internal workflow actions and internal parameter
// resolvers when extracting parameters in FromSolution.
func WithIncludeInternal(include bool) Option {
	return func(c *buildConfig) { c.includeInternal = include }
}

// WithBinaryName sets the CLI binary name forwarded to inspect.BuildUsage.
func WithBinaryName(name string) Option {
	return func(c *buildConfig) { c.binaryName = name }
}

// WithTitle overrides the root schema "title" field.
func WithTitle(title string) Option {
	return func(c *buildConfig) {
		c.title = title
		c.hasTitle = true
	}
}

// WithDescription overrides the root schema "description" field.
func WithDescription(description string) Option {
	return func(c *buildConfig) {
		c.description = description
		c.hasDescription = true
	}
}

// WithSchemaID sets an optional "$id" URI on the root schema object.
func WithSchemaID(id string) Option {
	return func(c *buildConfig) { c.schemaID = id }
}

// WithOverrides deep-merges UI or JSON Schema overrides into the generated
// schema before returning it.
func WithOverrides(overrides map[string]any) Option {
	return func(c *buildConfig) { c.overrides = overrides }
}

// WithDescriptorLookup supplies a custom provider descriptor lookup for static
// dependency extraction in FromSolution.
func WithDescriptorLookup(lookup resolver.DescriptorLookup) Option {
	return func(c *buildConfig) { c.lookup = lookup }
}

// FromSolution extracts user-facing parameter usage from sol (optionally scoped
// to a single workflow action via WithAction) and builds a deterministic Draft
// 2020-12 JSON Schema object.
func FromSolution(ctx context.Context, sol *solution.Solution, opts ...Option) (map[string]any, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if sol == nil {
		return nil, errors.New("solution cannot be nil")
	}

	var cfg buildConfig
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}

	binName := cfg.binaryName
	if binName == "" {
		binName = settings.BinaryNameFromContext(ctx)
	}

	var usageOpts []inspect.RunCommandOption
	if cfg.action != "" {
		usageOpts = append(usageOpts, inspect.WithAction(cfg.action))
	}
	if cfg.includeInternal {
		usageOpts = append(usageOpts, inspect.WithIncludeInternal(true))
	}
	if cfg.lookup != nil {
		usageOpts = append(usageOpts, inspect.WithDescriptorLookup(cfg.lookup))
	}

	usage, err := inspect.BuildUsage(ctx, sol, sol.GetPath(), binName, usageOpts...)
	if err != nil {
		return nil, fmt.Errorf("extracting solution usage: %w", err)
	}

	return FromUsage(usage, opts...)
}

// FromUsage builds a deterministic Draft 2020-12 JSON Schema object from an
// extracted inspect.UsageInfo projection.
func FromUsage(usage *inspect.UsageInfo, opts ...Option) (map[string]any, error) {
	if usage == nil {
		return nil, errors.New("usage info cannot be nil")
	}

	var cfg buildConfig
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}

	title := usage.DisplayName
	if title == "" {
		title = usage.Name
	}
	if cfg.hasTitle {
		title = cfg.title
	}

	desc := usage.Synopsis
	if cfg.action != "" && len(usage.Actions) == 1 && usage.Actions[0].Description != "" {
		desc = usage.Actions[0].Description
	} else if desc == "" && len(usage.Actions) == 1 && usage.Actions[0].Description != "" {
		desc = usage.Actions[0].Description
	}
	if cfg.hasDescription {
		desc = cfg.description
	}

	return buildSchemaDocument(title, desc, cfg.schemaID, usage.Params, cfg.overrides)
}

// FromParams builds a deterministic Draft 2020-12 JSON Schema object directly
// from a slice of inspect.ParamUsage descriptors (for example, missing-parameter
// interactive forms during solution execution).
func FromParams(params []inspect.ParamUsage, opts ...Option) (map[string]any, error) {
	var cfg buildConfig
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	return buildSchemaDocument(cfg.title, cfg.description, cfg.schemaID, params, cfg.overrides)
}

func buildSchemaDocument(
	title, description, schemaID string,
	params []inspect.ParamUsage,
	overrides map[string]any,
) (map[string]any, error) {
	mergedParams := mergeDuplicateParams(params)
	properties := make(map[string]any, len(mergedParams))
	requiredSet := make(map[string]struct{})

	for _, p := range mergedParams {
		properties[p.Name] = buildPropertySchema(p)
		if p.Required {
			requiredSet[p.Name] = struct{}{}
		}
	}

	doc := map[string]any{
		"$schema":    Draft202012URI,
		"type":       TypeObject,
		"properties": properties,
	}
	if schemaID != "" {
		doc["$id"] = schemaID
	}
	if title != "" {
		doc["title"] = title
	}
	if description != "" {
		doc["description"] = description
	}

	if len(requiredSet) > 0 {
		names := make([]string, 0, len(requiredSet))
		for name := range requiredSet {
			names = append(names, name)
		}
		sort.Strings(names)
		reqAny := make([]any, len(names))
		for i, name := range names {
			reqAny[i] = name
		}
		doc["required"] = reqAny
	}

	if len(overrides) > 0 {
		if err := ApplyOverrides(doc, overrides); err != nil {
			return nil, err
		}
	}

	return doc, nil
}

// MapParamType maps a scafctl parameter/resolver type name to a JSON Schema
// primitive type ("string", "integer", "number", "boolean", "array", "object")
// and an optional JSON Schema "format" hint. Empty or unrecognized types
// default to "string".
func MapParamType(paramType string) (jsonType, format string) {
	switch strings.ToLower(strings.TrimSpace(paramType)) {
	case "string":
		return TypeString, ""
	case "int", "integer":
		return TypeInteger, ""
	case "float", "number":
		return TypeNumber, ""
	case "bool", "boolean":
		return TypeBoolean, ""
	case "array":
		return TypeArray, ""
	case "object", "map":
		return TypeObject, ""
	case "time", "timestamp", "datetime":
		return TypeString, FormatDateTime
	default:
		return TypeString, ""
	}
}

func mergeDuplicateParams(params []inspect.ParamUsage) []inspect.ParamUsage {
	filtered := make([]inspect.ParamUsage, 0, len(params))
	for _, p := range params {
		if p.Name == "" {
			continue
		}
		filtered = append(filtered, p)
	}
	sort.SliceStable(filtered, func(i, j int) bool {
		return filtered[i].Name < filtered[j].Name
	})

	merged := make([]inspect.ParamUsage, 0, len(filtered))
	for _, p := range filtered {
		if len(merged) > 0 && merged[len(merged)-1].Name == p.Name {
			merged[len(merged)-1] = combineParamUsage(merged[len(merged)-1], p)
			continue
		}
		merged = append(merged, sanitizeMergedParam(p))
	}
	return merged
}

func combineParamUsage(a, b inspect.ParamUsage) inspect.ParamUsage {
	out := a
	out.Required = a.Required || b.Required
	out.Sensitive = a.Sensitive || b.Sensitive

	aType := strings.TrimSpace(out.Type)
	bType := strings.TrimSpace(b.Type)
	if (aType == "" || strings.EqualFold(aType, "any")) && bType != "" && !strings.EqualFold(bType, "any") {
		out.Type = b.Type
	}
	if out.DisplayName == "" {
		out.DisplayName = b.DisplayName
	}
	if out.Description == "" {
		out.Description = b.Description
	}
	if out.Default == nil {
		out.Default = b.Default
	}
	if out.Example == nil {
		out.Example = b.Example
	}
	if len(out.AllowedValues) == 0 {
		out.AllowedValues = b.AllowedValues
	}
	out.Validation = combineParamValidation(a.Validation, b.Validation, out.Sensitive)
	return sanitizeMergedParam(out)
}

func sanitizeMergedParam(p inspect.ParamUsage) inspect.ParamUsage {
	if !p.Sensitive {
		return p
	}
	p.Default = nil
	p.Example = nil
	p.AllowedValues = nil
	if p.Validation != nil {
		// Allowlist only structural size/length constraints on sensitive parameters;
		// value-inspecting constraints (Enum, Patterns, NotPatterns, Minimum,
		// ExclusiveMinimum, Maximum, ExclusiveMaximum) can leak secret values.
		cp := inspect.ParamValidation{
			MinSize: p.Validation.MinSize,
			MaxSize: p.Validation.MaxSize,
		}
		if isParamValidationEmpty(&cp) {
			p.Validation = nil
		} else {
			p.Validation = &cp
		}
	}
	return p
}

func combineParamValidation(a, b *inspect.ParamValidation, sensitive bool) *inspect.ParamValidation {
	if a == nil && b == nil {
		return nil
	}
	out := &inspect.ParamValidation{}
	for _, src := range []*inspect.ParamValidation{a, b} {
		if src == nil {
			continue
		}
		if !sensitive {
			for _, pat := range src.Patterns {
				out.Patterns = appendUniqueString(out.Patterns, pat)
			}
			for _, notPat := range src.NotPatterns {
				out.NotPatterns = appendUniqueString(out.NotPatterns, notPat)
			}
			if src.Minimum != nil && (out.Minimum == nil || *src.Minimum > *out.Minimum) {
				v := *src.Minimum
				out.Minimum = &v
			}
			if src.ExclusiveMinimum != nil && (out.ExclusiveMinimum == nil || *src.ExclusiveMinimum > *out.ExclusiveMinimum) {
				v := *src.ExclusiveMinimum
				out.ExclusiveMinimum = &v
			}
			if src.Maximum != nil && (out.Maximum == nil || *src.Maximum < *out.Maximum) {
				v := *src.Maximum
				out.Maximum = &v
			}
			if src.ExclusiveMaximum != nil && (out.ExclusiveMaximum == nil || *src.ExclusiveMaximum < *out.ExclusiveMaximum) {
				v := *src.ExclusiveMaximum
				out.ExclusiveMaximum = &v
			}
		}
		if src.MinSize != nil && (out.MinSize == nil || *src.MinSize > *out.MinSize) {
			v := *src.MinSize
			out.MinSize = &v
		}
		if src.MaxSize != nil && (out.MaxSize == nil || *src.MaxSize < *out.MaxSize) {
			v := *src.MaxSize
			out.MaxSize = &v
		}
		if !sensitive && src.Enum != nil {
			if out.Enum == nil {
				out.Enum = normalizeEnumSlice(src.Enum)
			} else {
				out.Enum = intersectEnumSlices(out.Enum, src.Enum)
			}
		}
	}
	if isParamValidationEmpty(out) {
		return nil
	}
	return out
}

func isParamValidationEmpty(v *inspect.ParamValidation) bool {
	return v == nil || (len(v.Patterns) == 0 &&
		len(v.NotPatterns) == 0 &&
		v.Minimum == nil &&
		v.ExclusiveMinimum == nil &&
		v.Maximum == nil &&
		v.ExclusiveMaximum == nil &&
		v.MinSize == nil &&
		v.MaxSize == nil &&
		v.Enum == nil)
}

func appendUniqueString(list []string, s string) []string {
	for _, existing := range list {
		if existing == s {
			return list
		}
	}
	return append(list, s)
}

func intersectEnumSlices(a, b []any) []any {
	allowed := make(map[string]struct{}, len(b))
	for _, item := range b {
		allowed[canonicalEnumKey(item)] = struct{}{}
	}
	kept := make([]any, 0, len(a))
	for _, existing := range a {
		if _, ok := allowed[canonicalEnumKey(existing)]; ok {
			kept = append(kept, cloneValue(existing))
		}
	}
	return kept
}

func canonicalEnumKey(v any) string {
	if v == nil {
		return "nil"
	}
	switch x := v.(type) {
	case string:
		return "s:" + x
	case bool:
		if x {
			return "b:true"
		}
		return "b:false"
	}
	rv := reflect.ValueOf(v)
	switch {
	case rv.CanInt():
		return "n:" + strconv.FormatInt(rv.Int(), 10)
	case rv.CanUint():
		return "n:" + strconv.FormatUint(rv.Uint(), 10)
	case rv.CanFloat():
		return "n:" + formatEnumFloatKey(rv.Float(), maxExactFloatInt)
	default:
		raw, err := json.Marshal(v)
		if err != nil {
			return fmt.Sprintf("o:%T:%v", v, v)
		}
		return "j:" + string(raw)
	}
}

func formatEnumFloatKey(f, maxExactInt float64) string {
	if f == 0 {
		return "0"
	}
	if !math.IsNaN(f) && !math.IsInf(f, 0) && f == math.Trunc(f) && f >= -maxExactInt && f <= maxExactInt {
		return strconv.FormatInt(int64(f), 10)
	}
	return strconv.FormatFloat(f, 'g', -1, 64)
}

func buildPropertySchema(p inspect.ParamUsage) map[string]any {
	var enumVals []any
	// Only unconditional validation enums constrain schema inputs; workflow
	// when-clause AllowedValues are advisory execution hints and must not reject
	// valid defaults or non-gated parameter values.
	if !p.Sensitive && p.Validation != nil && len(p.Validation.Enum) > 0 {
		enumVals = p.Validation.Enum
	}

	primaryType, typeUnion, format := resolvePropertySchemaTypes(p, enumVals)
	prop := make(map[string]any, 8)
	if len(typeUnion) > 0 {
		prop["type"] = typeUnion
	} else if primaryType != "" {
		prop["type"] = primaryType
	}

	if p.DisplayName != "" {
		prop["title"] = p.DisplayName
	}
	if p.Description != "" {
		prop["description"] = p.Description
	}

	if p.Sensitive {
		prop["format"] = FormatPassword
		prop["writeOnly"] = true
	} else if format != "" {
		prop["format"] = format
	}

	var normDefault any
	hasNormDefault := false
	var normExample any
	hasNormExample := false

	// Never emit default, examples, or enum literals on sensitive fields.
	if !p.Sensitive {
		if p.Default != nil {
			normDefault, hasNormDefault = normalizePropertyAnnotation(p.Default, primaryType, typeUnion)
			if hasNormDefault {
				prop["default"] = normDefault
			}
		}
		if p.Example != nil {
			normExample, hasNormExample = normalizePropertyAnnotation(p.Example, primaryType, typeUnion)
			if hasNormExample {
				prop["examples"] = []any{normExample}
			}
		}
		if len(enumVals) > 0 {
			prop["enum"] = normalizeEnumSlice(enumVals)
		}
	}

	if primaryType == TypeArray || typeUnionContains(typeUnion, TypeArray) {
		prop["items"] = inferArrayItemsSchema(normDefault, normExample)
	}

	applyValidationConstraints(prop, primaryType, typeUnion, p.Sensitive, p.Validation)
	return prop
}

func resolvePropertySchemaTypes(p inspect.ParamUsage, enumVals []any) (primaryType string, typeUnion []any, format string) {
	trimmed := strings.ToLower(strings.TrimSpace(p.Type))
	if trimmed != "" && trimmed != "any" {
		t, f := MapParamType(trimmed)
		return t, nil, f
	}

	if !p.Sensitive {
		if len(enumVals) > 0 {
			single, union := inferEnumSchemaTypes(enumVals)
			return single, union, ""
		}
		if inferred := goValueJSONType(p.Default); inferred != "" {
			return inferred, nil, ""
		}
		if inferred := goValueJSONType(p.Example); inferred != "" {
			return inferred, nil, ""
		}
	}

	if !p.Sensitive {
		if v := p.Validation; v != nil {
			if v.Minimum != nil || v.ExclusiveMinimum != nil || v.Maximum != nil || v.ExclusiveMaximum != nil {
				return TypeNumber, nil, ""
			}
		}
	}

	return TypeString, nil, ""
}

func inferEnumSchemaTypes(enumVals []any) (string, []any) {
	seen := make(map[string]struct{}, len(enumVals))
	for _, val := range enumVals {
		if val == nil {
			seen[TypeNull] = struct{}{}
			continue
		}
		t := goValueJSONType(val)
		if t == "" {
			// Unknown member kind: omit "type" so "enum" validates directly.
			return "", nil
		}
		seen[t] = struct{}{}
	}
	if _, hasNum := seen[TypeNumber]; hasNum {
		delete(seen, TypeInteger)
	}
	types := make([]string, 0, len(seen))
	for t := range seen {
		types = append(types, t)
	}
	sort.Strings(types)
	if len(types) == 1 {
		return types[0], nil
	}
	union := make([]any, len(types))
	for i, t := range types {
		union[i] = t
	}
	return "", union
}

func typeUnionContains(union []any, target string) bool {
	for _, item := range union {
		if s, ok := item.(string); ok && s == target {
			return true
		}
	}
	return false
}

func normalizePropertyAnnotation(val any, primaryType string, typeUnion []any) (any, bool) {
	if primaryType != "" {
		return normalizeValueForJSONType(val, primaryType)
	}
	if len(typeUnion) == 0 {
		return cloneValue(val), val != nil
	}
	if val == nil {
		if typeUnionContains(typeUnion, TypeNull) {
			return nil, true
		}
		return nil, false
	}
	valType := goValueJSONType(val)
	if valType != "" {
		if typeUnionContains(typeUnion, valType) {
			return normalizeValueForJSONType(val, valType)
		}
		if valType == TypeInteger && typeUnionContains(typeUnion, TypeNumber) {
			return normalizeValueForJSONType(val, TypeNumber)
		}
	}
	for _, item := range typeUnion {
		if t, ok := item.(string); ok && t != TypeNull {
			if norm, nOK := normalizeValueForJSONType(val, t); nOK {
				return norm, true
			}
		}
	}
	return nil, false
}

func normalizeValueForJSONType(val any, jsonType string) (any, bool) {
	if val == nil {
		return nil, false
	}
	switch jsonType {
	case TypeString:
		switch v := val.(type) {
		case string:
			return v, true
		case bool, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64:
			return fmt.Sprintf("%v", v), true
		default:
			return nil, false
		}
	case TypeInteger:
		switch v := val.(type) {
		case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64:
			return cloneValue(v), true
		case float32:
			f := float64(v)
			if f == math.Trunc(f) && !math.IsInf(f, 0) && f >= -maxExactFloatInt && f <= maxExactFloatInt {
				return int64(f), true
			}
			return nil, false
		case float64:
			if v == math.Trunc(v) && !math.IsInf(v, 0) && v >= -maxExactFloatInt && v <= maxExactFloatInt {
				return int64(v), true
			}
			return nil, false
		case string:
			if i, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64); err == nil {
				return i, true
			}
			return nil, false
		default:
			return nil, false
		}
	case TypeNumber:
		switch v := val.(type) {
		case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64:
			return cloneValue(v), true
		case string:
			if f, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
				return f, true
			}
			return nil, false
		default:
			return nil, false
		}
	case TypeBoolean:
		switch v := val.(type) {
		case bool:
			return v, true
		case string:
			if b, err := strconv.ParseBool(strings.TrimSpace(v)); err == nil {
				return b, true
			}
			return nil, false
		default:
			return nil, false
		}
	case TypeArray:
		if str, ok := val.(string); ok {
			return splitCSVDefault(str), true
		}
		rv := reflect.ValueOf(val)
		if rv.Kind() == reflect.Slice || rv.Kind() == reflect.Array {
			return cloneValue(val), true
		}
		return nil, false
	case TypeObject:
		if str, ok := val.(string); ok {
			var m map[string]any
			if err := json.Unmarshal([]byte(str), &m); err == nil && m != nil {
				return m, true
			}
			return nil, false
		}
		rv := reflect.ValueOf(val)
		if rv.Kind() == reflect.Map || rv.Kind() == reflect.Struct {
			cloned := cloneValue(val)
			if m, ok := cloned.(map[string]any); ok {
				return m, true
			}
		}
		return nil, false
	default:
		return cloneValue(val), true
	}
}

func splitCSVDefault(raw string) []any {
	unquoted := raw
	if len(unquoted) >= 2 && ((unquoted[0] == '"' && unquoted[len(unquoted)-1] == '"') || (unquoted[0] == '\'' && unquoted[len(unquoted)-1] == '\'')) {
		unquoted = unquoted[1 : len(unquoted)-1]
	}
	parts := strings.Split(unquoted, ",")
	out := make([]any, len(parts))
	for i, part := range parts {
		out[i] = strings.TrimSpace(part)
	}
	return out
}

func applyValidationConstraints(prop map[string]any, primaryType string, typeUnion []any, sensitive bool, v *inspect.ParamValidation) {
	if v == nil {
		return
	}

	allows := func(target string) bool {
		if primaryType != "" {
			return primaryType == target
		}
		if len(typeUnion) > 0 {
			return typeUnionContains(typeUnion, target)
		}
		return true
	}

	var allOf []any

	if !sensitive && allows(TypeString) {
		switch len(v.Patterns) {
		case 0:
		case 1:
			prop["pattern"] = v.Patterns[0]
		default:
			for _, pat := range v.Patterns {
				allOf = append(allOf, map[string]any{"pattern": pat})
			}
		}

		switch len(v.NotPatterns) {
		case 0:
		case 1:
			prop["not"] = map[string]any{"pattern": v.NotPatterns[0]}
		default:
			for _, pat := range v.NotPatterns {
				allOf = append(allOf, map[string]any{
					"not": map[string]any{"pattern": pat},
				})
			}
		}
	}

	if len(allOf) > 0 {
		prop["allOf"] = allOf
	}

	if !sensitive && (allows(TypeInteger) || allows(TypeNumber)) {
		if v.Minimum != nil {
			prop["minimum"] = normalizeBound(*v.Minimum)
		}
		if v.ExclusiveMinimum != nil {
			prop["exclusiveMinimum"] = normalizeBound(*v.ExclusiveMinimum)
		}
		if v.Maximum != nil {
			prop["maximum"] = normalizeBound(*v.Maximum)
		}
		if v.ExclusiveMaximum != nil {
			prop["exclusiveMaximum"] = normalizeBound(*v.ExclusiveMaximum)
		}
	}

	if allows(TypeString) {
		if v.MinSize != nil {
			prop["minLength"] = *v.MinSize
		}
		if v.MaxSize != nil {
			prop["maxLength"] = *v.MaxSize
		}
	}
	if allows(TypeArray) {
		if v.MinSize != nil {
			prop["minItems"] = *v.MinSize
		}
		if v.MaxSize != nil {
			prop["maxItems"] = *v.MaxSize
		}
	}
	if allows(TypeObject) {
		if v.MinSize != nil {
			prop["minProperties"] = *v.MinSize
		}
		if v.MaxSize != nil {
			prop["maxProperties"] = *v.MaxSize
		}
	}
}

func normalizeBound(n float64) any {
	if !math.IsInf(n, 0) && n == math.Trunc(n) && n >= -maxExactFloatInt && n <= maxExactFloatInt {
		return int64(n)
	}
	return n
}

func inferArrayItemsSchema(defVal, exVal any) map[string]any {
	for _, candidate := range []any{defVal, exVal} {
		if elemType, mixed, ok := sliceElementType(candidate); ok {
			if mixed {
				return map[string]any{}
			}
			return map[string]any{"type": elemType}
		}
	}
	return map[string]any{"type": TypeString}
}

func sliceElementType(val any) (elemType string, mixed, ok bool) {
	if val == nil {
		return "", false, false
	}
	rv := reflect.ValueOf(val)
	if rv.Kind() != reflect.Slice && rv.Kind() != reflect.Array {
		return "", false, false
	}
	if rv.Len() == 0 {
		return "", false, false
	}
	for i := range rv.Len() {
		t := goValueJSONType(rv.Index(i).Interface())
		if t == "" {
			return "", true, true
		}
		if elemType == "" {
			elemType = t
		} else if elemType != t {
			if (elemType == TypeInteger && t == TypeNumber) || (elemType == TypeNumber && t == TypeInteger) {
				elemType = TypeNumber
			} else {
				return "", true, true
			}
		}
	}
	return elemType, false, true
}

func goValueJSONType(val any) string {
	if val == nil {
		return ""
	}
	switch val.(type) {
	case string:
		return TypeString
	case bool:
		return TypeBoolean
	case int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64:
		return TypeInteger
	case float32, float64:
		return TypeNumber
	}
	rv := reflect.ValueOf(val)
	switch rv.Kind() { //nolint:exhaustive // only composite JSON kinds remain
	case reflect.Slice, reflect.Array:
		return TypeArray
	case reflect.Map, reflect.Struct:
		return TypeObject
	default:
		return ""
	}
}

func normalizeEnumSlice(vals []any) []any {
	seen := make(map[string]struct{}, len(vals))
	out := make([]any, 0, len(vals))
	for _, v := range vals {
		cloned := cloneValue(v)
		keyBytes, err := json.Marshal(cloned)
		key := string(keyBytes)
		if err != nil {
			key = fmt.Sprintf("%T:%v", cloned, cloned)
		}
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, cloned)
	}
	return out
}

func cloneValue(v any) any {
	if v == nil {
		return nil
	}
	switch x := v.(type) {
	case string, bool, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64:
		return x
	case map[string]any:
		cp := make(map[string]any, len(x))
		for k, elem := range x {
			cp[k] = cloneValue(elem)
		}
		return cp
	case []any:
		cp := make([]any, len(x))
		for i, elem := range x {
			cp[i] = cloneValue(elem)
		}
		return cp
	case []string:
		cp := make([]any, len(x))
		for i, elem := range x {
			cp[i] = elem
		}
		return cp
	default:
		raw, err := json.Marshal(v)
		if err != nil {
			return v
		}
		var generic any
		if err := json.Unmarshal(raw, &generic); err != nil {
			return v
		}
		return generic
	}
}
