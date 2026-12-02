// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package redact

import (
	"encoding/json"
	"io"
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"
)

// ScalarSet indexes string and numeric scalar leaves extracted from sensitive
// or credential-backed values so short strings (< MinSecretLength bytes) and
// numbers can be matched accurately in structured outputs and CLI arguments
// without registering over-broad patterns in substring replacers.
type ScalarSet struct {
	strings map[string]struct{}
	ints    []int64
	uints   []uint64
	floats  []float64
}

// NewScalarSet extracts all non-boolean scalar values recursively from the
// provided value lists.
func NewScalarSet(valueLists ...[]any) ScalarSet {
	s := ScalarSet{
		strings: make(map[string]struct{}),
	}
	for _, list := range valueLists {
		for _, v := range list {
			s.addValue(v, 0)
		}
	}
	return s
}

// Empty reports whether s holds no scalar values.
func (s ScalarSet) Empty() bool {
	return len(s.strings) == 0 && len(s.ints) == 0 && len(s.uints) == 0 && len(s.floats) == 0
}

func (s *ScalarSet) addString(v string) {
	if v == "" {
		return
	}
	s.strings[v] = struct{}{}
	if trimmed := strings.TrimSpace(v); trimmed != "" {
		s.strings[trimmed] = struct{}{}
	}
}

func (s *ScalarSet) addValue(v any, depth int) {
	if v == nil || depth > maxRedactDepth {
		return
	}
	switch val := v.(type) {
	case bool:
		return
	case string:
		s.addString(val)
	case []byte:
		s.addString(string(val))
	case int:
		s.addInt64(int64(val))
	case int8:
		s.addInt64(int64(val))
	case int16:
		s.addInt64(int64(val))
	case int32:
		s.addInt64(int64(val))
	case int64:
		s.addInt64(val)
	case uint:
		s.addUint64(uint64(val))
	case uint8:
		s.addUint64(uint64(val))
	case uint16:
		s.addUint64(uint64(val))
	case uint32:
		s.addUint64(uint64(val))
	case uint64:
		s.addUint64(val)
	case float32:
		f := float64(val)
		if !math.IsNaN(f) && !math.IsInf(f, 0) {
			s.floats = append(s.floats, f)
			s.addString(strconv.FormatFloat(f, 'g', -1, 32))
			s.addString(strconv.FormatFloat(f, 'f', -1, 32))
		}
	case float64:
		if !math.IsNaN(val) && !math.IsInf(val, 0) {
			s.floats = append(s.floats, val)
			s.addString(strconv.FormatFloat(val, 'g', -1, 64))
			s.addString(strconv.FormatFloat(val, 'f', -1, 64))
		}
	case json.Number:
		s.addString(val.String())
		if i, err := val.Int64(); err == nil {
			s.ints = append(s.ints, i)
		}
		if f, err := val.Float64(); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
			s.floats = append(s.floats, f)
		}
	case []string:
		for _, item := range val {
			s.addString(item)
		}
	case []any:
		for _, item := range val {
			s.addValue(item, depth+1)
		}
	// Map keys in structured outputs represent schema property names (matching
	// Tracker.TrackValue); indexing keys here would classify ordinary field
	// names (such as "id", "type", or "name") as secrets and collapse unrelated
	// output maps or reject valid CLI parameter flags.
	case []map[string]string:
		for _, m := range val {
			for _, item := range m {
				s.addString(item)
			}
		}
	case []map[string]any:
		for _, m := range val {
			s.addValue(m, depth+1)
		}
	case map[string]string:
		for _, item := range val {
			s.addString(item)
		}
	case map[string]any:
		for _, item := range val {
			s.addValue(item, depth+1)
		}
	default:
		rv := reflect.ValueOf(v)
		//exhaustive:ignore
		switch rv.Kind() {
		case reflect.Slice, reflect.Array:
			for i := 0; i < rv.Len(); i++ {
				s.addValue(rv.Index(i).Interface(), depth+1)
			}
		case reflect.Map:
			iter := rv.MapRange()
			for iter.Next() {
				s.addValue(iter.Value().Interface(), depth+1)
			}
		}
	}
}

func (s *ScalarSet) addInt64(n int64) {
	s.ints = append(s.ints, n)
	s.addString(strconv.FormatInt(n, 10))
}

func (s *ScalarSet) addUint64(u uint64) {
	s.uints = append(s.uints, u)
	s.addString(strconv.FormatUint(u, 10))
}

func (s ScalarSet) matchesInt64(i int64) bool {
	if slices.Contains(s.ints, i) {
		return true
	}
	if i >= 0 && slices.Contains(s.uints, uint64(i)) {
		return true
	}
	for _, f := range s.floats {
		if float64(i) == f && int64(f) == i {
			return true
		}
	}
	return false
}

func (s ScalarSet) matchesUint64(u uint64) bool {
	if slices.Contains(s.uints, u) {
		return true
	}
	if u <= math.MaxInt64 && slices.Contains(s.ints, int64(u)) {
		return true
	}
	for _, f := range s.floats {
		if float64(u) == f && uint64(f) == u {
			return true
		}
	}
	return false
}

func (s ScalarSet) matchesFloat64(f float64) bool {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return false
	}
	if slices.Contains(s.floats, f) {
		return true
	}
	const maxExactIntFloat = 9223372036854775808.0   // 2^63
	const maxExactUintFloat = 18446744073709551616.0 // 2^64
	if f >= math.MinInt64 && f < maxExactIntFloat && float64(int64(f)) == f {
		if slices.Contains(s.ints, int64(f)) {
			return true
		}
	}
	if f >= 0 && f < maxExactUintFloat && float64(uint64(f)) == f {
		if slices.Contains(s.uints, uint64(f)) {
			return true
		}
	}
	return false
}

// MatchesValue reports whether a Go scalar value (string, []byte, or numeric
// type) matches any scalar indexed in s.
func (s ScalarSet) MatchesValue(v any) bool {
	if v == nil || s.Empty() {
		return false
	}
	switch val := v.(type) {
	case bool:
		return false
	case string:
		if val == "" {
			return false
		}
		if _, ok := s.strings[val]; ok {
			return true
		}
		return s.matchesNumericText(strings.TrimSpace(val))
	case []byte:
		if len(val) == 0 {
			return false
		}
		str := string(val)
		if _, ok := s.strings[str]; ok {
			return true
		}
		return s.matchesNumericText(strings.TrimSpace(str))
	case int:
		return s.matchesInt64(int64(val))
	case int8:
		return s.matchesInt64(int64(val))
	case int16:
		return s.matchesInt64(int64(val))
	case int32:
		return s.matchesInt64(int64(val))
	case int64:
		return s.matchesInt64(val)
	case uint:
		return s.matchesUint64(uint64(val))
	case uint8:
		return s.matchesUint64(uint64(val))
	case uint16:
		return s.matchesUint64(uint64(val))
	case uint32:
		return s.matchesUint64(uint64(val))
	case uint64:
		return s.matchesUint64(val)
	case float32:
		return s.matchesFloat64(float64(val))
	case float64:
		return s.matchesFloat64(val)
	case json.Number:
		return s.MatchesString(val.String())
	default:
		return false
	}
}

// MatchesString reports whether raw (or its trimmed, quote-stripped, unquoted,
// or numeric form) matches a scalar in s.
func (s ScalarSet) MatchesString(raw string) bool {
	if raw == "" || s.Empty() {
		return false
	}
	if _, ok := s.strings[raw]; ok {
		return true
	}
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return false
	}
	if _, ok := s.strings[trimmed]; ok {
		return true
	}
	if stripped, ok := stripOuterQuotes(trimmed); ok && stripped != "" {
		if _, exists := s.strings[stripped]; exists || s.matchesNumericText(stripped) {
			return true
		}
	}
	if unquoted, ok := unquoteValue(trimmed); ok && unquoted != "" {
		if _, exists := s.strings[unquoted]; exists || s.matchesNumericText(unquoted) {
			return true
		}
	}
	return s.matchesNumericText(trimmed)
}

func stripOuterQuotes(trimmed string) (string, bool) {
	if len(trimmed) >= 2 &&
		((trimmed[0] == '"' && trimmed[len(trimmed)-1] == '"') ||
			(trimmed[0] == '\'' && trimmed[len(trimmed)-1] == '\'')) {
		return trimmed[1 : len(trimmed)-1], true
	}
	return trimmed, false
}

func unquoteValue(trimmed string) (string, bool) {
	if len(trimmed) < 2 {
		return trimmed, false
	}
	if trimmed[0] == '"' && trimmed[len(trimmed)-1] == '"' {
		var jsonStr string
		if err := json.Unmarshal([]byte(trimmed), &jsonStr); err == nil {
			return jsonStr, true
		}
	}
	if unquoted, err := strconv.Unquote(trimmed); err == nil {
		return unquoted, true
	}
	return stripOuterQuotes(trimmed)
}

func (s ScalarSet) matchesNumericText(trimmed string) bool {
	if len(s.ints) == 0 && len(s.uints) == 0 && len(s.floats) == 0 {
		return false
	}
	switch strings.ToLower(trimmed) {
	case "true", "false", "nan", "inf", "+inf", "-inf":
		return false
	}
	if i, err := strconv.ParseInt(trimmed, 10, 64); err == nil && s.matchesInt64(i) {
		return true
	}
	if u, err := strconv.ParseUint(trimmed, 10, 64); err == nil && s.matchesUint64(u) {
		return true
	}
	if f, err := strconv.ParseFloat(trimmed, 64); err == nil && s.matchesFloat64(f) {
		return true
	}
	return false
}

// ValueEqual reports whether a and b represent the same non-boolean value,
// normalizing numeric comparisons across Go int/uint/float types and recursing
// into maps and slices so JSON-round-tripped containers match.
func ValueEqual(a, b any) bool {
	return valueEqualDepth(a, b, 0)
}

func valueEqualDepth(a, b any, depth int) bool {
	if a == nil || b == nil || depth > maxRedactDepth {
		return false
	}
	if _, ok := a.(bool); ok {
		return false
	}
	if _, ok := b.(bool); ok {
		return false
	}
	if isNumericValue(a) && isNumericValue(b) {
		return NewScalarSet([]any{b}).MatchesValue(a)
	}
	if reflect.DeepEqual(a, b) {
		return true
	}
	am, aIsMap := toStringAnyMap(a)
	bm, bIsMap := toStringAnyMap(b)
	if aIsMap && bIsMap {
		if len(am) != len(bm) {
			return false
		}
		for k, av := range am {
			bv, exists := bm[k]
			if !exists || !valueEqualDepth(av, bv, depth+1) {
				return false
			}
		}
		return true
	}
	as, aIsSlice := toAnySlice(a)
	bs, bIsSlice := toAnySlice(b)
	if aIsSlice && bIsSlice {
		if len(as) != len(bs) {
			return false
		}
		for i := range as {
			if !valueEqualDepth(as[i], bs[i], depth+1) {
				return false
			}
		}
		return true
	}
	return false
}

func toStringAnyMap(v any) (map[string]any, bool) {
	switch m := v.(type) {
	case map[string]any:
		return m, true
	case map[string]string:
		out := make(map[string]any, len(m))
		for k, val := range m {
			out[k] = val
		}
		return out, true
	default:
		return nil, false
	}
}

func toAnySlice(v any) ([]any, bool) {
	switch s := v.(type) {
	case []any:
		return s, true
	case []string:
		out := make([]any, len(s))
		for i, val := range s {
			out[i] = val
		}
		return out, true
	case []map[string]any:
		out := make([]any, len(s))
		for i, val := range s {
			out[i] = val
		}
		return out, true
	case []map[string]string:
		out := make([]any, len(s))
		for i, val := range s {
			out[i] = val
		}
		return out, true
	default:
		return nil, false
	}
}

func isNumericValue(v any) bool {
	switch v.(type) {
	case int, int8, int16, int32, int64,
		uint, uint8, uint16, uint32, uint64,
		float32, float64, json.Number:
		return true
	default:
		return false
	}
}

// MaskValues deep-clones structured maps and slices (including []map[string]any
// and []map[string]string) and replaces any node, sensitive-keyed map, or
// extracted leaf scalar matching sensitiveValues with RedactedPlaceholder.
func MaskValues(v any, sensitiveValues []any) any {
	if v == nil || len(sensitiveValues) == 0 {
		return v
	}
	scalarSet := NewScalarSet(sensitiveValues)
	return maskValuesDepth(v, sensitiveValues, scalarSet, 0)
}

func maskValuesDepth(v any, sensitiveValues []any, scalarSet ScalarSet, depth int) any {
	if v == nil || len(sensitiveValues) == 0 || depth > maxRedactDepth {
		return v
	}
	if _, isBool := v.(bool); !isBool {
		if scalarSet.MatchesValue(v) {
			return RedactedPlaceholder
		}
		for _, sv := range sensitiveValues {
			if valueEqualDepth(v, sv, 0) {
				return RedactedPlaceholder
			}
		}
	}
	switch typed := v.(type) {
	case map[string]any:
		for k := range typed {
			if scalarSet.MatchesString(k) {
				return RedactedPlaceholder
			}
		}
		out := make(map[string]any, len(typed))
		for k, elem := range typed {
			out[k] = maskValuesDepth(elem, sensitiveValues, scalarSet, depth+1)
		}
		return out
	case map[string]string:
		for k := range typed {
			if scalarSet.MatchesString(k) {
				return RedactedPlaceholder
			}
		}
		out := make(map[string]string, len(typed))
		for k, elem := range typed {
			if masked, ok := maskValuesDepth(elem, sensitiveValues, scalarSet, depth+1).(string); ok {
				out[k] = masked
			} else {
				out[k] = elem
			}
		}
		return out
	case []any:
		out := make([]any, len(typed))
		for i, elem := range typed {
			out[i] = maskValuesDepth(elem, sensitiveValues, scalarSet, depth+1)
		}
		return out
	case []map[string]any:
		out := make([]map[string]any, len(typed))
		for i, elem := range typed {
			if elem == nil {
				continue
			}
			masked := maskValuesDepth(elem, sensitiveValues, scalarSet, depth+1)
			if m, ok := masked.(map[string]any); ok {
				out[i] = m
				continue
			}
			anyOut := make([]any, len(typed))
			for j := 0; j < i; j++ {
				anyOut[j] = out[j]
			}
			anyOut[i] = masked
			for j := i + 1; j < len(typed); j++ {
				anyOut[j] = maskValuesDepth(typed[j], sensitiveValues, scalarSet, depth+1)
			}
			return anyOut
		}
		return out
	case []map[string]string:
		out := make([]map[string]string, len(typed))
		for i, elem := range typed {
			if elem == nil {
				continue
			}
			masked := maskValuesDepth(elem, sensitiveValues, scalarSet, depth+1)
			if m, ok := masked.(map[string]string); ok {
				out[i] = m
				continue
			}
			anyOut := make([]any, len(typed))
			for j := 0; j < i; j++ {
				anyOut[j] = out[j]
			}
			anyOut[i] = masked
			for j := i + 1; j < len(typed); j++ {
				anyOut[j] = maskValuesDepth(typed[j], sensitiveValues, scalarSet, depth+1)
			}
			return anyOut
		}
		return out
	case []string:
		out := make([]string, len(typed))
		for i, elem := range typed {
			if masked, ok := maskValuesDepth(elem, sensitiveValues, scalarSet, depth+1).(string); ok {
				out[i] = masked
			} else {
				out[i] = elem
			}
		}
		return out
	default:
		return v
	}
}

// NewDisplayTracker builds a substring redaction Tracker indexing both string
// leaves and formatted numeric scalars (>= MinSecretLength bytes) from
// sensitiveValues. Returns nil when no trackable patterns exist.
func NewDisplayTracker(sensitiveValues []any) *Tracker {
	if len(sensitiveValues) == 0 {
		return nil
	}
	t := NewTracker()
	scalarSet := NewScalarSet(sensitiveValues)
	for _, sv := range sensitiveValues {
		t.TrackValue(sv)
	}
	for s := range scalarSet.strings {
		t.Track(s)
	}
	if t.Count() == 0 {
		return nil
	}
	return t
}

// DisplayError scrubs sensitiveValues (including numeric scalars and exact
// short scalars) and ctxTracker secrets from err.Error() while preserving
// errors.Is and errors.As matching.
func DisplayError(err error, sensitiveValues []any, ctxTracker *Tracker) error {
	if err == nil {
		return nil
	}
	s := err.Error()
	if masked, ok := MaskValues(s, sensitiveValues).(string); ok {
		s = masked
	}
	if ctxTracker != nil {
		s = ctxTracker.RedactString(s)
	}
	if dispTracker := NewDisplayTracker(sensitiveValues); dispTracker != nil {
		s = dispTracker.RedactString(s)
	}
	return WrapRedactedError(s, err)
}

// ContainsDisallowedArgs reports whether parsed inline CLI parameters
// (excluding opaque @file / key=@file contents), raw path/malformed tokens,
// target literalNames, or testName contain any tracked secret substring or
// sensitive scalar in scalarSet.
func ContainsDisallowedArgs(
	inlineParams map[string]any,
	rawTokens, literalNames []string,
	testName string,
	scalarSet ScalarSet,
	trackers ...*Tracker,
) bool {
	if anyTrackerContains(trackers, inlineParams) ||
		anyTrackerContains(trackers, rawTokens) ||
		anyTrackerContains(trackers, literalNames) ||
		anyTrackerContains(trackers, testName) {
		return true
	}
	if scalarSet.Empty() && !anyTrackerActive(trackers) {
		return false
	}
	if testName != "" && matchesToken(testName, scalarSet, trackers) {
		return true
	}
	for _, name := range literalNames {
		if matchesInlineValue(name, 0, scalarSet, trackers) {
			return true
		}
	}
	for _, tok := range rawTokens {
		if matchesInlineValue(tok, 0, scalarSet, trackers) {
			return true
		}
	}
	for k, v := range inlineParams {
		if matchesToken(k, scalarSet, trackers) || matchesInlineValue(v, 0, scalarSet, trackers) {
			return true
		}
	}
	return false
}

func anyTrackerActive(trackers []*Tracker) bool {
	for _, tr := range trackers {
		if tr != nil && tr.Count() > 0 {
			return true
		}
	}
	return false
}

func anyTrackerContains(trackers []*Tracker, v any) bool {
	for _, tr := range trackers {
		if tr != nil && tr.ContainsTracked(v) {
			return true
		}
	}
	return false
}

func matchesToken(raw string, scalarSet ScalarSet, trackers []*Tracker) bool {
	if raw == "" {
		return false
	}
	if scalarSet.MatchesString(raw) || anyTrackerContains(trackers, raw) {
		return true
	}
	trimmed := strings.TrimSpace(raw)
	if stripped, ok := stripOuterQuotes(trimmed); ok && stripped != "" {
		if scalarSet.MatchesString(stripped) || anyTrackerContains(trackers, stripped) {
			return true
		}
	}
	if unquoted, ok := unquoteValue(trimmed); ok && unquoted != "" {
		if scalarSet.MatchesString(unquoted) || anyTrackerContains(trackers, unquoted) {
			return true
		}
	}
	return false
}

func matchesInlineValue(v any, depth int, scalarSet ScalarSet, trackers []*Tracker) bool {
	if v == nil || depth > maxRedactDepth {
		return false
	}
	switch val := v.(type) {
	case bool:
		return false
	case string:
		if matchesToken(val, scalarSet, trackers) {
			return true
		}
		trimmed := strings.TrimSpace(val)
		stripped, wasStripped := stripOuterQuotes(trimmed)
		unquoted, wasUnquoted := unquoteValue(trimmed)
		if matchesJSONBody(trimmed, depth+1, scalarSet, trackers) ||
			(wasStripped && matchesJSONBody(stripped, depth+1, scalarSet, trackers)) ||
			(wasUnquoted && matchesJSONBody(unquoted, depth+1, scalarSet, trackers)) {
			return true
		}
		// Match ParameterProvider's comma-separated coercion on string values.
		candidates := []string{unquoted}
		if wasStripped && stripped != unquoted {
			candidates = append(candidates, stripped)
		}
		for _, csv := range candidates {
			if !strings.Contains(csv, ",") {
				continue
			}
			for _, part := range strings.Split(csv, ",") {
				part = strings.TrimSpace(part)
				if part == "" {
					continue
				}
				if matchesInlineValue(part, depth+1, scalarSet, trackers) {
					return true
				}
				if kPart, vPart, hasEq := strings.Cut(part, "="); hasEq {
					if matchesToken(kPart, scalarSet, trackers) || matchesInlineValue(vPart, depth+1, scalarSet, trackers) {
						return true
					}
				}
			}
		}
		return false
	case json.Number, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64:
		return scalarSet.MatchesValue(val)
	case []any:
		for _, elem := range val {
			if matchesInlineValue(elem, depth+1, scalarSet, trackers) {
				return true
			}
		}
	case []string:
		for _, elem := range val {
			if matchesInlineValue(elem, depth+1, scalarSet, trackers) {
				return true
			}
		}
	case map[string]any:
		for k, elem := range val {
			if matchesToken(k, scalarSet, trackers) || matchesInlineValue(elem, depth+1, scalarSet, trackers) {
				return true
			}
		}
	}
	return false
}

func matchesJSONBody(candidate string, depth int, scalarSet ScalarSet, trackers []*Tracker) bool {
	if depth > maxRedactDepth {
		return false
	}
	body := strings.TrimSpace(candidate)
	if after, ok := strings.CutPrefix(body, "json://"); ok {
		body = strings.TrimSpace(after)
		if matchesToken(body, scalarSet, trackers) {
			return true
		}
	}
	if !strings.HasPrefix(body, "{") && !strings.HasPrefix(body, "[") && !strings.HasPrefix(body, "\"") {
		return false
	}
	dec := json.NewDecoder(strings.NewReader(body))
	dec.UseNumber()
	var parsed any
	if err := dec.Decode(&parsed); err != nil {
		return false
	}
	if varTrailing := new(any); dec.Decode(varTrailing) != io.EOF {
		return false
	}
	return matchesInlineValue(parsed, depth, scalarSet, trackers)
}
