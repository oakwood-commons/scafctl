// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package schema

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
	"sigs.k8s.io/yaml"
)

// Violation represents a single validation error found when validating
// data against the solution JSON schema.
type Violation struct {
	// Path is the dot-notation location of the violation (e.g., "spec.resolvers.env.resolve.with[0]").
	Path string `json:"path" yaml:"path"`
	// Message is a human-readable description of the violation.
	Message string `json:"message" yaml:"message"`
}

// ValidateSolutionAgainstSchema validates raw data (parsed from YAML/JSON as map[string]any)
// against the generated solution JSON schema. It returns a list of violations, or an error
// if the schema itself could not be compiled.
//
// The data parameter should be the result of unmarshalling YAML into a plain any
// (not into a typed Solution struct), so that unknown fields are preserved for detection.
func ValidateSolutionAgainstSchema(data any) ([]Violation, error) {
	schemaBytes, err := GenerateSolutionSchema()
	if err != nil {
		return nil, fmt.Errorf("generating solution schema: %w", err)
	}

	return ValidateDataAgainstSchema(schemaBytes, data)
}

// ValidateComposePartAgainstSchema validates raw data parsed from a composed
// partial YAML/JSON file against the generated compose-part JSON schema.
// Comment-only or empty partials unmarshal to nil and are treated as valid.
func ValidateComposePartAgainstSchema(data any) ([]Violation, error) {
	if data == nil {
		return nil, nil
	}

	schemaBytes, err := GenerateComposePartSchema()
	if err != nil {
		return nil, fmt.Errorf("generating compose part schema: %w", err)
	}

	return ValidateDataAgainstSchema(schemaBytes, data)
}

// ValidateDataAgainstSchema validates arbitrary data against a JSON Schema
// provided as raw bytes. The schemaBytes may be either JSON or YAML -- YAML is
// normalized to JSON before it is unmarshalled into the jsonschema-go schema
// type. It returns a list of violations, or an error if the schema itself
// could not be parsed, resolved, or compiled.
//
// The data parameter should be the result of unmarshalling YAML/JSON into a
// plain any (not into a typed struct), so unknown fields are preserved.
func ValidateDataAgainstSchema(schemaBytes []byte, data any) ([]Violation, error) {
	// Normalize YAML-or-JSON schema bytes to JSON so both formats are
	// accepted. yaml.YAMLToJSON reparses and re-emits the input (it may
	// reorder map keys); for already-JSON input this is a harmless reformat,
	// not a byte-identity no-op.
	jsonBytes, err := yaml.YAMLToJSON(schemaBytes)
	if err != nil {
		return nil, fmt.Errorf("parsing schema: %w", err)
	}

	var s jsonschema.Schema
	if err := json.Unmarshal(jsonBytes, &s); err != nil {
		return nil, fmt.Errorf("unmarshalling schema: %w", err)
	}

	resolved, err := s.Resolve(nil)
	if err != nil {
		return nil, fmt.Errorf("resolving schema: %w", err)
	}

	valErr := resolved.Validate(data)
	if valErr == nil {
		return nil, nil
	}

	var rawSchema map[string]any
	_ = json.Unmarshal(jsonBytes, &rawSchema)

	dataMap, isMap := data.(map[string]any)
	if !isMap || !canIsolateTopLevelProperties(&s) {
		return parseValidationErrorsWithSchema(valErr, rawSchema), nil
	}

	return collectObjectViolations(resolved, &s, rawSchema, dataMap, valErr), nil
}

// canIsolateTopLevelProperties reports whether top-level object properties can
// be validated independently without altering cross-property schema semantics.
func canIsolateTopLevelProperties(s *jsonschema.Schema) bool {
	return s != nil &&
		len(s.Properties) > 0 &&
		s.Ref == "" &&
		s.DynamicRef == "" &&
		s.Enum == nil &&
		s.Const == nil &&
		s.AllOf == nil &&
		s.AnyOf == nil &&
		s.OneOf == nil &&
		s.Not == nil &&
		s.If == nil &&
		s.PatternProperties == nil &&
		s.PropertyNames == nil &&
		s.DependentRequired == nil &&
		s.DependentSchemas == nil &&
		s.DependencyStrings == nil &&
		s.DependencySchemas == nil &&
		s.UnevaluatedProperties == nil &&
		s.MinProperties == nil &&
		s.MaxProperties == nil
}

type parsedViolation struct {
	violation  Violation
	topProp    string
	hasTopProp bool
}

// collectObjectViolations iteratively collects violations across top-level
// object properties so a failure in one property (visited in arbitrary map
// iteration order) does not hide violations in sibling properties, unknown root
// keys, or missing required properties.
func collectObjectViolations(
	resolved *jsonschema.Resolved,
	s *jsonschema.Schema,
	rawSchema map[string]any,
	dataMap map[string]any,
	firstErr error,
) []Violation {
	working := maps.Clone(dataMap)
	var allViolations []Violation

	curErr := firstErr
	for range len(dataMap) + 1 {
		batch := parseValidationErrorsInternal(curErr, rawSchema)
		progressed := false
		for _, pv := range batch {
			v := pv.violation
			if !pv.hasTopProp && v.Path == "" && strings.HasPrefix(v.Message, "required: missing properties:") {
				filteredMsg, keep := filterGenuineMissingProperties(s.Required, dataMap)
				if !keep {
					continue
				}
				v.Message = filteredMsg
			}
			allViolations = append(allViolations, v)

			if pv.hasTopProp {
				if _, isDefinedProp := s.Properties[pv.topProp]; isDefinedProp {
					if _, exists := working[pv.topProp]; exists {
						delete(working, pv.topProp)
						progressed = true
					}
				}
			} else if v.Path == "" {
				if keys := extractUnknownPropertyNames(v.Message); len(keys) > 0 {
					for _, k := range keys {
						if _, exists := working[k]; exists {
							delete(working, k)
							progressed = true
						}
					}
				}
			}
		}
		if !progressed {
			break
		}
		curErr = resolved.Validate(working)
		if curErr == nil {
			break
		}
	}

	slices.SortStableFunc(allViolations, func(a, b Violation) int {
		aRoot := a.Path == ""
		bRoot := b.Path == ""
		if aRoot != bRoot {
			if aRoot {
				return 1
			}
			return -1
		}
		if aRoot {
			return 0
		}
		if c := cmp.Compare(a.Path, b.Path); c != 0 {
			return c
		}
		return cmp.Compare(a.Message, b.Message)
	})
	return allViolations
}

func filterGenuineMissingProperties(required []string, originalMap map[string]any) (string, bool) {
	var missing []string
	for _, req := range required {
		if _, exists := originalMap[req]; !exists {
			missing = append(missing, req)
		}
	}
	if len(missing) == 0 {
		return "", false
	}
	return fmt.Sprintf("required: missing properties: %q", missing), true
}

func extractUnknownPropertyNames(msg string) []string {
	const prefix = `unknown key "`
	idx := strings.Index(msg, prefix)
	if idx < 0 {
		return nil
	}
	rest := msg[idx+len("unknown key "):]
	var keys []string
	for {
		rest = strings.TrimLeft(rest, " ,")
		if !strings.HasPrefix(rest, `"`) {
			break
		}
		end := 1
		for end < len(rest) {
			if rest[end] == '\\' && end+1 < len(rest) {
				end += 2
				continue
			}
			if rest[end] == '"' {
				break
			}
			end++
		}
		if end >= len(rest) {
			break
		}
		unquoted, err := strconv.Unquote(rest[:end+1])
		rest = rest[end+1:]
		if err == nil {
			keys = append(keys, unquoted)
		}
	}
	return keys
}

// parseValidationErrorsWithSchema converts a jsonschema validation error into structured violations.
// The google/jsonschema-go library returns multi-line error strings.
func parseValidationErrorsWithSchema(err error, rawSchema map[string]any) []Violation {
	parsed := parseValidationErrorsInternal(err, rawSchema)
	if parsed == nil {
		return nil
	}
	violations := make([]Violation, len(parsed))
	for i, pv := range parsed {
		violations[i] = pv.violation
	}
	return violations
}

func parseValidationErrorsInternal(err error, rawSchema map[string]any) []parsedViolation {
	if err == nil {
		return nil
	}

	errMsg := err.Error()
	lines := strings.Split(errMsg, "\n")

	var violations []parsedViolation
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}

		violations = append(violations, parseSchemaErrorLineInternal(line, rawSchema))
	}

	if len(violations) == 0 {
		violations = append(violations, parsedViolation{
			violation: Violation{
				Path:    "",
				Message: errMsg,
			},
		})
	}

	return violations
}

// parseSchemaErrorLineWithSchema attempts to extract a path and message from a validation error line.
// The google/jsonschema-go library formats errors as chains of "validating X:" prefixes
// followed by the actual error message. This function collapses that chain into a dot-path.
func parseSchemaErrorLineWithSchema(line string, rawSchema map[string]any) (path, message string) {
	pv := parseSchemaErrorLineInternal(line, rawSchema)
	return pv.violation.Path, pv.violation.Message
}

func parseSchemaErrorLineInternal(line string, rawSchema map[string]any) parsedViolation {
	line = strings.TrimPrefix(line, "- ")
	line = strings.TrimPrefix(line, "at ")

	// Handle "validating X: validating Y: ... actual message" chains
	if strings.HasPrefix(line, "validating ") {
		return parseValidatingChainInternal(line, rawSchema)
	}

	if idx := strings.Index(line, ": "); idx > 0 {
		candidate := line[:idx]
		// JSON pointer paths start with /
		if strings.HasPrefix(candidate, "/") {
			rawMsg := rewritePatternViolationMessage(line[idx+2:], rawSchema, candidate)
			return parsedViolation{
				violation: Violation{
					Path:    jsonPointerToDotPath(candidate),
					Message: cleanSchemaMessage(rawMsg),
				},
			}
		}
	}

	return parsedViolation{
		violation: Violation{
			Path:    "",
			Message: cleanSchemaMessage(rewritePatternViolationMessage(line, rawSchema, "")),
		},
	}
}

// validatingPrefix is the prefix used by google/jsonschema-go in error chains.
const validatingPrefix = "validating "

// parseValidatingChain collapses a "validating X: validating Y: ... message" chain
// into a dot-path and final message. It skips schema URLs, $defs type references,
// and structural JSON pointer segments (properties, additionalProperties, items).
func parseValidatingChain(line string) (string, string) {
	return parseValidatingChainWithSchema(line, nil)
}

func parseValidatingChainWithSchema(line string, rawSchema map[string]any) (string, string) {
	pv := parseValidatingChainInternal(line, rawSchema)
	return pv.violation.Path, pv.violation.Message
}

func parseValidatingChainInternal(line string, rawSchema map[string]any) parsedViolation {
	var segments []string
	var lastSchemaPtr string
	var topProp string
	hasTopProp := false
	sawSchemaFrame := false
	atRootScope := true
	remaining := line

	for strings.HasPrefix(remaining, validatingPrefix) {
		remaining = remaining[len(validatingPrefix):]

		colonIdx := strings.Index(remaining, ": ")
		if colonIdx < 0 {
			// No more colons — the rest is the message
			break
		}

		segment := remaining[:colonIdx]
		remaining = remaining[colonIdx+2:]

		// Skip synthetic anonymous-schema root frames ("root", "<anonymous schema>")
		// and schema $id URIs/anchors; if nested inside an outer schema frame,
		// update lastSchemaPtr so patternDescription lookup resolves against the
		// active schema scope rather than a stale pointer.
		if segment == "root" || segment == "<anonymous schema>" {
			if sawSchemaFrame {
				lastSchemaPtr = "/"
				atRootScope = false
			}
			sawSchemaFrame = true
			continue
		}
		if isSchemaIDSegment(segment) {
			if sawSchemaFrame {
				lastSchemaPtr = segment
				atRootScope = false
			}
			sawSchemaFrame = true
			continue
		}
		sawSchemaFrame = true

		// Handle JSON pointer segments (e.g., /properties/spec, /$defs/SolutionSpec/properties/resolvers)
		if strings.HasPrefix(segment, "/") {
			if atRootScope {
				if rest, ok := strings.CutPrefix(segment, "/properties/"); ok {
					propToken := rest
					if slashIdx := strings.IndexByte(rest, '/'); slashIdx >= 0 {
						propToken = rest[:slashIdx]
					}
					topProp = unescapeJSONPointerToken(propToken)
					hasTopProp = true
				}
				atRootScope = false
			}

			lastSchemaPtr = segment
			parts := strings.Split(strings.TrimPrefix(segment, "/"), "/")
			// Extract only property-name segments, skipping structural parts
			var ptrSegments []string
			skipNext := false
			takeNextAsProp := false
			for _, rawPart := range parts {
				part := unescapeJSONPointerToken(rawPart)
				if skipNext {
					// Skip the type name after $defs
					skipNext = false
					continue
				}
				if takeNextAsProp {
					takeNextAsProp = false
					if part != "" {
						ptrSegments = append(ptrSegments, part)
					}
					continue
				}
				switch rawPart {
				case "$defs":
					skipNext = true // next segment is a type name
				case "properties":
					takeNextAsProp = true // next segment is a literal property name
				case "additionalProperties", "items":
					// structural — skip
				default:
					if part != "" {
						ptrSegments = append(ptrSegments, part)
					}
				}
			}
			overlap := suffixPrefixOverlap(segments, ptrSegments)
			segments = append(segments, ptrSegments[overlap:]...)
			continue
		}

		atRootScope = false

		// Skip CamelCase type names (schema type references like SolutionSpec, ResolverResolver)
		if len(segment) > 0 && segment[0] >= 'A' && segment[0] <= 'Z' {
			continue
		}

		// Keep lowercase property names as path segments
		if segment != "" {
			if !hasTopProp && len(segments) == 0 {
				topProp = segment
				hasTopProp = true
			}
			segments = appendDedupe(segments, segment)
		}
	}

	dotPath := strings.Join(segments, ".")
	remaining = rewritePatternViolationMessage(remaining, rawSchema, lastSchemaPtr)
	message := cleanSchemaMessage(remaining)

	return parsedViolation{
		violation: Violation{
			Path:    dotPath,
			Message: message,
		},
		topProp:    topProp,
		hasTopProp: hasTopProp,
	}
}

func isSchemaIDSegment(segment string) bool {
	if strings.HasPrefix(segment, "#") {
		return true
	}
	if strings.HasPrefix(segment, "/") {
		return false
	}
	return strings.Contains(segment, ":")
}

const (
	patternErrPrefix = "pattern: "
	patternErrInfix  = " does not match regular expression "
)

func rewritePatternViolationMessage(msg string, rawSchema map[string]any, schemaPtr string) string {
	if rawSchema == nil || !strings.HasPrefix(msg, patternErrPrefix) {
		return msg
	}
	node := lookupSchemaJSONPointer(rawSchema, schemaPtr)
	if node == nil {
		return msg
	}
	patternDesc, _ := node["patternDescription"].(string)
	patternStr, _ := node["pattern"].(string)
	if patternDesc == "" || patternStr == "" {
		return msg
	}
	suffix := patternErrInfix + strconv.Quote(patternStr)
	if !strings.HasSuffix(msg, suffix) {
		return msg
	}
	quotedVal := strings.TrimSuffix(strings.TrimPrefix(msg, patternErrPrefix), suffix)
	return fmt.Sprintf("%s does not match expected pattern (%s)", quotedVal, patternDesc)
}

func lookupSchemaJSONPointer(root map[string]any, ptr string) map[string]any {
	if root == nil {
		return nil
	}
	if ptr == "" || ptr == "/" {
		return root
	}
	if !strings.HasPrefix(ptr, "/") {
		return nil
	}
	parts := strings.Split(strings.TrimPrefix(ptr, "/"), "/")
	var cur any = root
	for _, rawPart := range parts {
		part := unescapeJSONPointerToken(rawPart)
		switch node := cur.(type) {
		case map[string]any:
			cur = node[part]
		case []any:
			idx, err := strconv.Atoi(part)
			if err != nil || idx < 0 || idx >= len(node) {
				return nil
			}
			cur = node[idx]
		default:
			return nil
		}
	}
	m, _ := cur.(map[string]any)
	return m
}

// appendDedupe appends s to the slice only if it differs from the last element.
func appendDedupe(slice []string, s string) []string {
	if len(slice) > 0 && slice[len(slice)-1] == s {
		return slice
	}
	return append(slice, s)
}

// suffixPrefixOverlap returns the length of the longest suffix of a that
// equals a prefix of b, collapsing cumulative JSON pointer chains such as
// "/properties/spec" -> "/properties/spec/properties/workflow" without
// dropping genuinely nested identically named properties.
func suffixPrefixOverlap(a, b []string) int {
	maxOverlap := min(len(a), len(b))
	for k := maxOverlap; k > 0; k-- {
		if slices.Equal(a[len(a)-k:], b[:k]) {
			return k
		}
	}
	return 0
}

// defsPattern matches JSON schema $defs references like:
//
//	$defs/SolutionSpec/properties/resolvers/additionalProperties
//	#/$defs/Resolver/properties/resolve
var defsPattern = regexp.MustCompile(`#?/?\$defs/[A-Za-z0-9_]+(?:/[A-Za-z0-9_\[\]]+)*`)

// additionalPropsPattern matches "unexpected additional properties [\"key1\", \"key2\"]"
// (or Go's space-separated %q slice format) and rewrites it to "unknown key ...".
var additionalPropsPattern = regexp.MustCompile(`unexpected additional properties \[("(?:\\.|[^"\\])*"(?:,?\s*"(?:\\.|[^"\\])*")*)\]`)

// cleanSchemaMessage strips verbose $defs/... references and rewrites common
// schema validation phrases to produce cleaner, user-facing output.
func cleanSchemaMessage(msg string) string {
	cleaned := defsPattern.ReplaceAllStringFunc(msg, func(match string) string {
		// Extract the last meaningful segment as a simplified reference
		parts := strings.Split(match, "/")
		// Find last non-structural segment (skip "properties", "additionalProperties", "items", "$defs")
		for i := len(parts) - 1; i >= 0; i-- {
			p := parts[i]
			switch p {
			case "properties", "additionalProperties", "items", "$defs", "#":
				continue
			default:
				return p
			}
		}
		return match
	})
	// Collapse multiple spaces that may result from replacements
	for strings.Contains(cleaned, "  ") {
		cleaned = strings.ReplaceAll(cleaned, "  ", " ")
	}

	// Rewrite "unexpected additional properties" to "unknown key"
	cleaned = additionalPropsPattern.ReplaceAllString(cleaned, "unknown key $1")

	return strings.TrimSpace(cleaned)
}

// jsonPointerToDotPath converts a JSON pointer (e.g., "/spec/resolvers/env") to
// dot-notation (e.g., "spec.resolvers.env"), which matches the lint Finding.Location format.
func jsonPointerToDotPath(ptr string) string {
	ptr = strings.TrimPrefix(ptr, "/")
	if ptr == "" {
		return ""
	}

	parts := strings.Split(ptr, "/")
	var result strings.Builder
	for i, part := range parts {
		part = unescapeJSONPointerToken(part)

		if i > 0 {
			// If part is numeric, use array bracket notation
			if isNumeric(part) {
				result.WriteString("[")
				result.WriteString(part)
				result.WriteString("]")
				continue
			}
			result.WriteString(".")
		}
		result.WriteString(part)
	}
	return result.String()
}

func unescapeJSONPointerToken(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "~1", "/"), "~0", "~")
}

// isNumeric returns true if s consists entirely of digits.
func isNumeric(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}
