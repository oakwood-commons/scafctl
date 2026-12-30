// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package formschema

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"reflect"
	"sort"
	"strconv"
	"strings"

	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/inspect"
)

// RunFormOptions configures the x-kvx-form schema generated for interactive
// parameter prompting during solution or resolver execution.
type RunFormOptions struct {
	Title           string
	Description     string
	Target          string
	CommandPrefix   string
	ArgStyle        string
	ShellDialect    string
	MissingRequired []string
}

// MissingRequiredParams returns required parameters from params that do not yet
// have a value in provided.
func MissingRequiredParams(params []inspect.ParamUsage, provided map[string]any) []inspect.ParamUsage {
	var missing []inspect.ParamUsage
	for _, p := range params {
		if !p.Required || p.Name == "" {
			continue
		}
		if provided != nil {
			if _, ok := provided[p.Name]; ok {
				continue
			}
		}
		missing = append(missing, p)
	}
	return missing
}

// FilterParamsForResolvers restricts params to those referenced by activeResolvers.
// When activeResolvers is nil or covers all resolvers in sol, all params are returned.
func FilterParamsForResolvers(sol *solution.Solution, params []inspect.ParamUsage, activeResolvers []*resolver.Resolver) []inspect.ParamUsage {
	if len(params) == 0 || activeResolvers == nil {
		return params
	}
	if sol != nil && len(activeResolvers) >= len(sol.Spec.Resolvers) {
		return params
	}

	activeKeys := make(map[string]struct{}, len(activeResolvers))
	for _, r := range activeResolvers {
		if r == nil || r.Resolve == nil {
			continue
		}
		for _, src := range r.Resolve.With {
			if src.Provider != "parameter" {
				continue
			}
			keyAdded := false
			if keyRef, ok := src.Inputs["key"]; ok && keyRef != nil && keyRef.Literal != nil {
				if keyStr, isStr := keyRef.Literal.(string); isStr && keyStr != "" {
					activeKeys[keyStr] = struct{}{}
					keyAdded = true
				}
			}
			if keysRef, ok := src.Inputs["keys"]; ok && keysRef != nil && keysRef.Literal != nil {
				for _, k := range literalStringSlice(keysRef.Literal) {
					if k != "" {
						activeKeys[k] = struct{}{}
						keyAdded = true
					}
				}
			}
			if !keyAdded && r.Name != "" {
				activeKeys[r.Name] = struct{}{}
			}
		}
	}

	filtered := make([]inspect.ParamUsage, 0, len(params))
	for _, p := range params {
		if _, ok := activeKeys[p.Name]; ok {
			filtered = append(filtered, p)
		}
	}
	return filtered
}

func literalStringSlice(v any) []string {
	switch tv := v.(type) {
	case []string:
		return tv
	case []any:
		out := make([]string, 0, len(tv))
		for _, item := range tv {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	default:
		return nil
	}
}

// BuildRunFormSchema builds a JSON Schema document decorated with x-kvx-form
// for prompting solution parameters interactively. Sensitive parameters remain
// masked (format: "password", writeOnly: true) and never emit defaults,
// examples, or enums. Strict enum pickers are emitted only for unconditional
// validation enums; advisory workflow when-clause AllowedValues are surfaced as
// non-constraining description hints so valid defaults and free-form values are
// never rejected.
func BuildRunFormSchema(params []inspect.ParamUsage, opts RunFormOptions) ([]byte, error) {
	if len(params) == 0 {
		return nil, fmt.Errorf("no parameters available for interactive form")
	}

	// Mark any runtime-required parameters (such as load-time __params.* keys
	// whose resolver has a dynamic default) as required before building the
	// schema and choosing widgets so kvx enforces non-empty input before submit.
	effectiveParams := make([]inspect.ParamUsage, len(params))
	copy(effectiveParams, params)
	if len(opts.MissingRequired) > 0 {
		missingSet := make(map[string]struct{}, len(opts.MissingRequired))
		for _, name := range opts.MissingRequired {
			if name != "" {
				missingSet[name] = struct{}{}
			}
		}
		for i := range effectiveParams {
			if _, isMissing := missingSet[effectiveParams[i].Name]; isMissing {
				effectiveParams[i].Required = true
			}
		}
	}

	var schemaOpts []Option
	if opts.Title != "" {
		schemaOpts = append(schemaOpts, WithTitle(opts.Title))
	}
	if opts.Description != "" {
		schemaOpts = append(schemaOpts, WithDescription(opts.Description))
	}

	doc, err := FromParams(effectiveParams, schemaOpts...)
	if err != nil {
		return nil, err
	}

	// Adjust widget schemas for kvx forms:
	//  - Render sensitive booleans as masked password text fields validated to
	//    "true"/"false" so checkbox widgets never expose sensitive values.
	//  - Render optional booleans without a literal default as tri-state controls
	//    ("", "true", "false") while preserving any strict validation enum.
	//  - JSON-encode structured map/object defaults so kvx string widgets display
	//    and submit valid JSON rather than Go map formatting ("map[...]").
	//  - Surface advisory AllowedValues as non-constraining description hints.
	if props, ok := doc["properties"].(map[string]any); ok {
		for _, p := range effectiveParams {
			prop, pOK := props[p.Name].(map[string]any)
			if !pOK {
				continue
			}
			jsonType, _ := MapParamType(p.Type)
			if p.Sensitive {
				if jsonType == TypeBoolean {
					prop["type"] = TypeString
					prop["format"] = "password"
					prop["writeOnly"] = true
					prop["pattern"] = "^(true|false)$"
				}
				continue
			}
			if !p.Required && p.Default == nil && jsonType == TypeBoolean {
				prop["type"] = TypeString
				prop["enum"] = triStateBoolEnum(prop["enum"])
				prop["default"] = ""
				continue
			}
			if defVal, hasDef := prop["default"]; hasDef {
				if defMap, isMap := defVal.(map[string]any); isMap {
					if rawDef, mErr := json.Marshal(defMap); mErr == nil {
						prop["default"] = string(rawDef)
					}
				}
			}
			if len(p.AllowedValues) == 0 {
				continue
			}
			if _, hasEnum := prop["enum"]; hasEnum {
				continue
			}
			hintVals := make([]string, 0, len(p.AllowedValues))
			for _, v := range p.AllowedValues {
				hintVals = append(hintVals, fmt.Sprintf("%v", v))
			}
			hint := "Suggested values: " + strings.Join(hintVals, ", ")
			if existingDesc, _ := prop["description"].(string); existingDesc != "" {
				prop["description"] = existingDesc + " (" + hint + ")"
			} else {
				prop["description"] = hint
			}
		}
	}

	fieldOrder := buildRunFormFieldOrder(effectiveParams, opts.MissingRequired)

	argStyle := strings.TrimSpace(opts.ArgStyle)
	if argStyle == "" {
		argStyle = tui.FormArgStylePositionalKV
	}

	formExt := map[string]any{
		"argStyle":   argStyle,
		"fieldOrder": fieldOrder,
	}
	if opts.Title != "" {
		formExt["title"] = opts.Title
	}
	if opts.Description != "" {
		formExt["description"] = opts.Description
	}
	if opts.Target != "" {
		formExt["target"] = opts.Target
	}
	if opts.CommandPrefix != "" {
		formExt["commandPrefix"] = opts.CommandPrefix
	}
	if dialect := strings.TrimSpace(opts.ShellDialect); dialect != "" {
		formExt["shellDialect"] = dialect
	}
	doc["x-kvx-form"] = formExt

	raw, err := json.Marshal(doc)
	if err != nil {
		return nil, fmt.Errorf("marshaling run form schema: %w", err)
	}
	return raw, nil
}

func buildRunFormFieldOrder(params []inspect.ParamUsage, missingRequired []string) []string {
	missingSet := make(map[string]struct{}, len(missingRequired))
	for _, name := range missingRequired {
		if name != "" {
			missingSet[name] = struct{}{}
		}
	}

	seen := make(map[string]struct{}, len(params))
	var missingList, otherReq, optional []string
	for _, p := range params {
		if p.Name == "" {
			continue
		}
		if _, dup := seen[p.Name]; dup {
			continue
		}
		seen[p.Name] = struct{}{}

		if _, isMissing := missingSet[p.Name]; isMissing {
			missingList = append(missingList, p.Name)
		} else if p.Required {
			otherReq = append(otherReq, p.Name)
		} else {
			optional = append(optional, p.Name)
		}
	}

	sort.Strings(missingList)
	sort.Strings(otherReq)
	sort.Strings(optional)

	order := make([]string, 0, len(missingList)+len(otherReq)+len(optional))
	order = append(order, missingList...)
	order = append(order, otherReq...)
	order = append(order, optional...)
	return order
}

// PrepareInitialFormValues clones existing CLI parameters for kvx.RunPromptForm,
// JSON-encoding structured map/object values so text inputs display valid JSON
// instead of Go map formatting.
func PrepareInitialFormValues(existing map[string]any, params []inspect.ParamUsage) map[string]any {
	out, _ := PrepareInitialFormValuesWithAliases(existing, params, nil)
	return out
}

// PrepareInitialFormValuesWithAliases clones existing CLI parameters for
// kvx.RunPromptForm, normalizing alias-supplied keys (such as -r e=prod for
// keys: [environment, e, env]) onto their canonical form field name and
// JSON-encoding structured map/object values (including non-sensitive object
// defaults when no supplied value or alias is present). The second return value
// maps each canonical field name populated via an alias to the original alias
// key present in existing.
func PrepareInitialFormValuesWithAliases(
	existing map[string]any,
	params []inspect.ParamUsage,
	aliases map[string][]string,
) (map[string]any, map[string]string) {
	encodeVal := func(v any) any {
		if m, ok := v.(map[string]any); ok {
			if raw, err := json.Marshal(m); err == nil {
				return string(raw)
			}
		}
		return v
	}

	out := make(map[string]any, len(existing))
	for k, v := range existing {
		out[k] = encodeVal(v)
	}

	var aliasUsed map[string]string
	for _, p := range params {
		if p.Name == "" {
			continue
		}
		if _, hasCanonical := existing[p.Name]; hasCanonical {
			continue
		}
		matchedAlias := false
		for _, cand := range aliases[p.Name] {
			if cand == "" || cand == p.Name {
				continue
			}
			if v, ok := existing[cand]; ok {
				out[p.Name] = encodeVal(v)
				if aliasUsed == nil {
					aliasUsed = make(map[string]string)
				}
				aliasUsed[p.Name] = cand
				matchedAlias = true
				break
			}
		}
		if !matchedAlias && !p.Sensitive {
			if defMap, isMap := p.Default.(map[string]any); isMap {
				if raw, err := json.Marshal(defMap); err == nil {
					out[p.Name] = string(raw)
				}
			}
		}
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, aliasUsed
}

// MergeFormValues merges submitted interactive form values into existing CLI
// parameters. Explicitly submitted zero values (false, empty string, empty
// array) are preserved; optional booleans rendered with the tri-state unset
// control ("", "true", "false") treat "" as unset and parse "true"/"false" back
// to booleans. JSON-encoded object strings are decoded with precision-preserving
// numeric normalization so large integers remain exact.
func MergeFormValues(existing, submitted map[string]any, params []inspect.ParamUsage) map[string]any {
	return MergeFormValuesWithAliases(existing, submitted, params, nil)
}

// MergeFormValuesWithAliases merges submitted interactive form values into
// existing CLI parameters while respecting alias keys recorded by
// PrepareInitialFormValuesWithAliases. Unchanged alias-backed values keep their
// original alias key instead of shadowing it with a duplicate canonical key;
// edited values update the canonical key and remove the shadowed alias.
func MergeFormValuesWithAliases(
	existing, submitted map[string]any,
	params []inspect.ParamUsage,
	aliasUsed map[string]string,
) map[string]any {
	merged := make(map[string]any, len(existing)+len(submitted))
	maps.Copy(merged, existing)

	paramByName := make(map[string]inspect.ParamUsage, len(params))
	for _, p := range params {
		if p.Name != "" {
			paramByName[p.Name] = p
		}
	}

	for k, v := range submitted {
		if v == nil {
			continue
		}
		p, known := paramByName[k]
		jsonType := ""
		if known {
			jsonType, _ = MapParamType(p.Type)
		}

		// Handle tri-state optional boolean control ("", "true", "false").
		if known && jsonType == TypeBoolean {
			if s, isStr := v.(string); isStr {
				switch strings.TrimSpace(s) {
				case "":
					delete(merged, k)
					if alias, ok := aliasUsed[k]; ok {
						delete(merged, alias)
					}
					continue
				case "true":
					v = true
				case "false":
					v = false
				}
			}
		}

		if s, isStr := v.(string); isStr {
			origVal := existing[k]
			if origVal == nil {
				if alias, ok := aliasUsed[k]; ok {
					origVal = existing[alias]
				}
			}
			if jsonType == TypeObject || isExistingMap(origVal) {
				if decoded, ok := decodeJSONObject(s); ok {
					v = decoded
				}
			}
		}

		if alias, hadAlias := aliasUsed[k]; hadAlias {
			if ValuesJSONEqual(v, existing[alias]) {
				continue
			}
			delete(merged, alias)
		} else if orig, hadOrig := existing[k]; hadOrig && ValuesJSONEqual(v, orig) {
			// Preserve the original Go representation (e.g. float64 from JSON
			// state vs int/int64 from kvx) so downstream diffs do not mistake
			// numeric/object representation round-trips for user edits.
			merged[k] = orig
			continue
		}
		merged[k] = v
	}

	return merged
}

// ValuesJSONEqual reports whether a and b represent the same value, treating
// JSON-equivalent numeric representations (such as float64(5) from state JSON
// and int(5)/int64(5) from kvx form widgets) as equal while keeping distinct
// large integers (e.g. 9007199254740992 vs 9007199254740993) distinct.
func ValuesJSONEqual(a, b any) bool {
	if reflect.DeepEqual(a, b) {
		return true
	}
	ja, errA := json.Marshal(a)
	jb, errB := json.Marshal(b)
	if errA != nil || errB != nil {
		return false
	}
	return bytes.Equal(ja, jb)
}

func isExistingMap(v any) bool {
	_, ok := v.(map[string]any)
	return ok
}

func triStateBoolEnum(existingEnum any) []string {
	if existingEnum == nil {
		return []string{"", "true", "false"}
	}
	allowed := []string{""}
	seen := map[string]struct{}{"": {}}
	appendBool := func(b bool) {
		s := strconv.FormatBool(b)
		if _, dup := seen[s]; !dup {
			seen[s] = struct{}{}
			allowed = append(allowed, s)
		}
	}
	switch ev := existingEnum.(type) {
	case []any:
		for _, item := range ev {
			if b, ok := item.(bool); ok {
				appendBool(b)
			}
		}
	case []bool:
		for _, b := range ev {
			appendBool(b)
		}
	}
	if len(allowed) == 1 {
		return []string{"", "true", "false"}
	}
	return allowed
}

func decodeJSONObject(raw string) (map[string]any, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, false
	}
	dec := json.NewDecoder(strings.NewReader(trimmed))
	dec.UseNumber()
	var decoded map[string]any
	if err := dec.Decode(&decoded); err != nil || decoded == nil {
		return nil, false
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return nil, false
	}
	normalized, ok := normalizeJSONValue(decoded).(map[string]any)
	return normalized, ok
}

func normalizeJSONValue(v any) any {
	switch tv := v.(type) {
	case json.Number:
		s := tv.String()
		if !strings.ContainsAny(s, ".eE") {
			if i, err := strconv.ParseInt(s, 10, 64); err == nil {
				return i
			}
			if u, err := strconv.ParseUint(s, 10, 64); err == nil {
				return u
			}
		}
		if f, err := tv.Float64(); err == nil {
			return f
		}
		return s
	case map[string]any:
		out := make(map[string]any, len(tv))
		for k, elem := range tv {
			out[k] = normalizeJSONValue(elem)
		}
		return out
	case []any:
		out := make([]any, len(tv))
		for i, elem := range tv {
			out[i] = normalizeJSONValue(elem)
		}
		return out
	default:
		return v
	}
}

// ApplyFormParamDiff applies only keys that were added, modified, or removed
// during an interactive form session onto baseCLI (the CLI-originated inputs,
// without previously replayed state parameters). When a form edit switches the
// loaded state document, reloading with the result prevents saved values from
// the first state document from overriding values in the newly selected state.
func ApplyFormParamDiff(baseCLI, beforeForm, afterForm map[string]any) map[string]any {
	out := make(map[string]any, len(baseCLI))
	maps.Copy(out, baseCLI)

	for k, afterVal := range afterForm {
		beforeVal, existed := beforeForm[k]
		if !existed || !ValuesJSONEqual(beforeVal, afterVal) {
			out[k] = afterVal
		}
	}
	for k := range beforeForm {
		if _, stillExists := afterForm[k]; !stillExists {
			delete(out, k)
		}
	}
	return out
}

// EnrichMissingParamMetadata appends ParamUsage metadata for extraRequired keys
// not already present in scopedParams by looking them up in fullParams (including
// alias resolution back to canonical parameter definitions).
func EnrichMissingParamMetadata(
	scopedParams, fullParams []inspect.ParamUsage,
	extraRequired []string,
	aliases map[string][]string,
) []inspect.ParamUsage {
	if len(extraRequired) == 0 {
		return scopedParams
	}
	existing := make(map[string]struct{}, len(scopedParams))
	metaByName := make(map[string]inspect.ParamUsage, len(scopedParams)+len(fullParams))
	for _, p := range fullParams {
		if p.Name != "" {
			metaByName[p.Name] = p
		}
	}
	for _, p := range scopedParams {
		if p.Name != "" {
			existing[p.Name] = struct{}{}
			if _, ok := metaByName[p.Name]; !ok {
				metaByName[p.Name] = p
			}
		}
	}
	aliasToCanonical := make(map[string]string)
	for canonical, candidates := range aliases {
		for _, cand := range candidates {
			if cand != "" && cand != canonical {
				if _, dup := aliasToCanonical[cand]; !dup {
					aliasToCanonical[cand] = canonical
				}
			}
		}
	}

	out := make([]inspect.ParamUsage, len(scopedParams), len(scopedParams)+len(extraRequired))
	copy(out, scopedParams)
	for _, name := range extraRequired {
		if _, already := existing[name]; already {
			continue
		}
		meta, ok := metaByName[name]
		if !ok {
			if canonical, isAlias := aliasToCanonical[name]; isAlias {
				meta, ok = metaByName[canonical]
			}
		}
		if ok {
			meta.Name = name
			meta.Required = true
			out = append(out, meta)
			existing[name] = struct{}{}
		}
	}
	return out
}

// MergeExtraRequiredParams merges missingNames with any unprovided extraRequired
// keys, returning the deduplicated sorted missing-key list and scopedParams
// augmented with fallback string ParamUsage entries for keys lacking metadata.
func MergeExtraRequiredParams(
	missingNames []string,
	missingDescs map[string]string,
	scopedParams []inspect.ParamUsage,
	extraRequired []string,
	provided map[string]any,
) ([]string, []inspect.ParamUsage) {
	missingSet := make(map[string]struct{}, len(missingNames)+len(extraRequired))
	mergedMissing := make([]string, 0, len(missingNames)+len(extraRequired))
	for _, name := range missingNames {
		if name == "" {
			continue
		}
		if _, dup := missingSet[name]; dup {
			continue
		}
		missingSet[name] = struct{}{}
		mergedMissing = append(mergedMissing, name)
	}
	for _, name := range extraRequired {
		if name == "" {
			continue
		}
		if provided != nil {
			if _, ok := provided[name]; ok {
				continue
			}
		}
		if _, dup := missingSet[name]; dup {
			continue
		}
		missingSet[name] = struct{}{}
		mergedMissing = append(mergedMissing, name)
	}
	sort.Strings(mergedMissing)

	paramSet := make(map[string]struct{}, len(scopedParams))
	for _, p := range scopedParams {
		if p.Name != "" {
			paramSet[p.Name] = struct{}{}
		}
	}

	outParams := make([]inspect.ParamUsage, len(scopedParams), len(scopedParams)+len(mergedMissing))
	copy(outParams, scopedParams)
	for _, name := range mergedMissing {
		if _, exists := paramSet[name]; exists {
			continue
		}
		desc := missingDescs[name]
		if desc == "" {
			desc = "Required parameter"
		}
		outParams = append(outParams, inspect.ParamUsage{
			Name:        name,
			Type:        "string",
			Required:    true,
			Description: desc,
		})
		paramSet[name] = struct{}{}
	}
	return mergedMissing, outParams
}
