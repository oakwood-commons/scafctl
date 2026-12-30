// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package redact

import (
	"encoding/json"
	"fmt"
	"io"
	"math"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// DisplayValueSource can be implemented by wrapper types (such as iteration
// results) to expose inner values for secret scanning and display tracking.
type DisplayValueSource interface {
	DisplayValues() []any
}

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
	case DisplayValueSource:
		for _, item := range val.DisplayValues() {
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

// TrackDisplayValues registers all string leaves and formatted numeric scalars
// (>= MinSecretLength bytes) from sensitiveValues on t so execution-time
// redaction passes (such as provider.Executor.Execute) apply longest-match
// redaction across both context secrets and numeric sensitive inputs.
func (t *Tracker) TrackDisplayValues(sensitiveValues []any) {
	if t == nil || len(sensitiveValues) == 0 {
		return
	}
	scalarSet := NewScalarSet(sensitiveValues)
	for _, sv := range sensitiveValues {
		t.TrackValue(sv)
	}
	for s := range scalarSet.strings {
		t.Track(s)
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
	t.TrackDisplayValues(sensitiveValues)
	if t.Count() == 0 {
		return nil
	}
	return t
}

// DisplayError scrubs sensitiveValues (including numeric scalars and short
// scalars) and ctxTracker secrets from err.Error() in a single longest-match
// pass while preserving errors.Is and errors.As matching.
func DisplayError(err error, sensitiveValues []any, ctxTracker *Tracker) error {
	if err == nil {
		return nil
	}
	s := err.Error()
	if masked, ok := MaskValues(s, sensitiveValues).(string); ok {
		s = masked
	}
	dispTracker := NewDisplayTracker(sensitiveValues)
	shortTokens := extractShortTokens(sensitiveValues)
	s = redactStringCombined(s, ctxTracker, dispTracker, shortTokens, false)
	return WrapRedactedError(s, err)
}

// DisplayAny recursively scrubs sensitiveValues (including numeric scalars,
// exact short scalars, and token-bounded short secrets embedded in strings)
// and ctxTracker secrets from v in a single longest-match pass for display output.
// Typed maps and slices (such as []int or map[string]int) are normalized before
// masking and combined redaction so sensitive values cannot bypass traversal.
func DisplayAny(v any, sensitiveValues []any, ctxTracker *Tracker) any {
	if v == nil {
		return nil
	}
	dispTracker := NewDisplayTracker(sensitiveValues)
	shortTokens := extractShortTokens(sensitiveValues)
	hasCtx := ctxTracker != nil && ctxTracker.MaxSecretLen() > 0
	hasDisp := dispTracker != nil && dispTracker.MaxSecretLen() > 0
	if len(sensitiveValues) == 0 && !hasCtx && !hasDisp && len(shortTokens) == 0 {
		return v
	}
	v = normalizeDisplayContainers(v, 0)
	if len(sensitiveValues) > 0 {
		v = MaskValues(v, sensitiveValues)
	}
	if !hasCtx && !hasDisp && len(shortTokens) == 0 {
		return v
	}
	return redactAnyCombined(v, ctxTracker, dispTracker, shortTokens, 0)
}

// normalizeDisplayContainers recursively converts arbitrary typed maps and
// slices/arrays (for example []int, map[string]int, map[int]string) into
// []any / map[string]any so MaskValues and redactAnyCombined traverse every
// element and key without losing redaction coverage on typed Go containers.
func normalizeDisplayContainers(v any, depth int) any {
	if v == nil || depth > maxRedactDepth {
		return v
	}
	switch typed := v.(type) {
	case string, []byte, bool,
		int, int8, int16, int32, int64,
		uint, uint8, uint16, uint32, uint64,
		float32, float64, json.Number,
		[]string, map[string]string, []map[string]string:
		return typed
	case []any:
		out := make([]any, len(typed))
		for i, elem := range typed {
			out[i] = normalizeDisplayContainers(elem, depth+1)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(typed))
		for k, elem := range typed {
			out[k] = normalizeDisplayContainers(elem, depth+1)
		}
		return out
	case []map[string]any:
		out := make([]map[string]any, len(typed))
		for i, elem := range typed {
			if elem == nil {
				continue
			}
			if m, ok := normalizeDisplayContainers(elem, depth+1).(map[string]any); ok {
				out[i] = m
			}
		}
		return out
	default:
		rv := reflect.ValueOf(v)
		//exhaustive:ignore
		switch rv.Kind() {
		case reflect.Pointer:
			if rv.IsNil() {
				return nil
			}
			return normalizeDisplayContainers(rv.Elem().Interface(), depth+1)
		case reflect.Slice:
			if rv.IsNil() {
				return nil
			}
			if rv.Type().Elem().Kind() == reflect.Uint8 {
				return rv.Bytes()
			}
			out := make([]any, rv.Len())
			for i := 0; i < rv.Len(); i++ {
				out[i] = normalizeDisplayContainers(rv.Index(i).Interface(), depth+1)
			}
			return out
		case reflect.Array:
			out := make([]any, rv.Len())
			for i := 0; i < rv.Len(); i++ {
				out[i] = normalizeDisplayContainers(rv.Index(i).Interface(), depth+1)
			}
			return out
		case reflect.Map:
			if rv.IsNil() {
				return nil
			}
			out := make(map[string]any, rv.Len())
			iter := rv.MapRange()
			for iter.Next() {
				k := fmt.Sprint(iter.Key().Interface())
				out[k] = normalizeDisplayContainers(iter.Value().Interface(), depth+1)
			}
			return out
		default:
			return v
		}
	}
}

// redactStringCombined performs a single left-to-right longest-match pass across
// ctxTracker, dispTracker, and boundary-checked shortTokens so a shorter secret
// from one set can never split or partially expose a longer secret from another.
func redactStringCombined(text string, ctxTracker, dispTracker *Tracker, shortTokens []string, prevWord bool) string {
	if text == "" {
		return text
	}
	ctxRoot := ctxTracker.Root()
	dispRoot := dispTracker.Root()
	hasCtx := ctxRoot != nil && ctxRoot.MaxSecretLen() > 0
	hasDisp := dispRoot != nil && dispRoot.MaxSecretLen() > 0
	if !hasCtx && !hasDisp && len(shortTokens) == 0 {
		return text
	}

	if hasCtx {
		ctxRoot.mu.RLock()
		defer ctxRoot.mu.RUnlock()
	}
	if hasDisp && dispRoot != ctxRoot {
		dispRoot.mu.RLock()
		defer dispRoot.mu.RUnlock()
	}

	var out strings.Builder
	i := 0
	changed := false
	for i < len(text) {
		bestLen := 0
		if hasCtx {
			if m := ctxRoot.matchLongestAt(text[i:]); m > bestLen {
				bestLen = m
			}
		}
		if hasDisp {
			if m := dispRoot.matchLongestAt(text[i:]); m > bestLen {
				bestLen = m
			}
		}
		if len(shortTokens) > 0 && !strings.HasPrefix(text[i:], RedactedPlaceholder) {
			if m := matchShortTokenAt(text, i, shortTokens, prevWord); m > bestLen {
				bestLen = m
			}
		}
		if bestLen > 0 {
			if !changed {
				out.Grow(len(text))
				out.WriteString(text[:i])
				changed = true
			}
			out.WriteString(RedactedPlaceholder)
			i += bestLen
			continue
		}
		if strings.HasPrefix(text[i:], RedactedPlaceholder) {
			if changed {
				out.WriteString(RedactedPlaceholder)
			}
			i += len(RedactedPlaceholder)
			continue
		}
		if changed {
			out.WriteByte(text[i])
		}
		i++
	}
	if !changed {
		return text
	}
	return out.String()
}

func redactAnyCombined(v any, ctxTracker, dispTracker *Tracker, shortTokens []string, depth int) any {
	if v == nil || depth > maxRedactDepth {
		return v
	}
	switch typed := v.(type) {
	case string:
		return redactStringCombined(typed, ctxTracker, dispTracker, shortTokens, false)
	case []byte:
		return []byte(redactStringCombined(string(typed), ctxTracker, dispTracker, shortTokens, false))
	case []string:
		out := make([]string, len(typed))
		for i, elem := range typed {
			out[i] = redactStringCombined(elem, ctxTracker, dispTracker, shortTokens, false)
		}
		return out
	case []any:
		out := make([]any, len(typed))
		for i, elem := range typed {
			out[i] = redactAnyCombined(elem, ctxTracker, dispTracker, shortTokens, depth+1)
		}
		return out
	case map[string]string:
		out := make(map[string]string, len(typed))
		for k, elem := range typed {
			rk := redactStringCombined(k, ctxTracker, dispTracker, shortTokens, false)
			out[rk] = redactStringCombined(elem, ctxTracker, dispTracker, shortTokens, false)
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(typed))
		for k, elem := range typed {
			rk := redactStringCombined(k, ctxTracker, dispTracker, shortTokens, false)
			out[rk] = redactAnyCombined(elem, ctxTracker, dispTracker, shortTokens, depth+1)
		}
		return out
	case []map[string]any:
		out := make([]map[string]any, len(typed))
		for i, elem := range typed {
			if elem == nil {
				continue
			}
			if m, ok := redactAnyCombined(elem, ctxTracker, dispTracker, shortTokens, depth+1).(map[string]any); ok {
				out[i] = m
			}
		}
		return out
	case []map[string]string:
		out := make([]map[string]string, len(typed))
		for i, elem := range typed {
			if elem == nil {
				continue
			}
			if m, ok := redactAnyCombined(elem, ctxTracker, dispTracker, shortTokens, depth+1).(map[string]string); ok {
				out[i] = m
			}
		}
		return out
	default:
		return v
	}
}

// extractShortTokens returns unique non-empty scalar string representations
// shorter than MinSecretLength extracted from sensitiveValues, sorted
// longest-first then lexicographically.
func extractShortTokens(sensitiveValues []any) []string {
	if len(sensitiveValues) == 0 {
		return nil
	}
	scalarSet := NewScalarSet(sensitiveValues)
	if len(scalarSet.strings) == 0 {
		return nil
	}
	tokens := make([]string, 0, len(scalarSet.strings))
	for s := range scalarSet.strings {
		if len(s) > 0 && len(s) < MinSecretLength {
			tokens = append(tokens, s)
		}
	}
	if len(tokens) == 0 {
		return nil
	}
	sort.Slice(tokens, func(i, j int) bool {
		if len(tokens[i]) != len(tokens[j]) {
			return len(tokens[i]) > len(tokens[j])
		}
		return tokens[i] < tokens[j]
	})
	return tokens
}

func isWordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_'
}

// matchShortTokenAt reports the byte length of the longest token in tokens
// (pre-sorted longest-first) that matches text at byte offset pos with valid
// non-word boundaries. prevWord indicates whether the character immediately
// preceding text[0] was a word rune (used by chunked stream writers).
func matchShortTokenAt(text string, pos int, tokens []string, prevWord bool) int {
	if len(tokens) == 0 || pos >= len(text) {
		return 0
	}
	rem := text[pos:]
	for _, tok := range tokens {
		if !strings.HasPrefix(rem, tok) {
			continue
		}
		firstTokRune, _ := utf8.DecodeRuneInString(tok)
		if isWordRune(firstTokRune) {
			if pos == 0 {
				if prevWord {
					continue
				}
			} else {
				prevRune, _ := utf8.DecodeLastRuneInString(text[:pos])
				if isWordRune(prevRune) {
					continue
				}
			}
		}
		lastTokRune, _ := utf8.DecodeLastRuneInString(tok)
		end := pos + len(tok)
		if isWordRune(lastTokRune) && end < len(text) {
			nextRune, _ := utf8.DecodeRuneInString(text[end:])
			if isWordRune(nextRune) {
				continue
			}
		}
		return len(tok)
	}
	return 0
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
