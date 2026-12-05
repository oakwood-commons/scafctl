// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package inspect

import (
	"fmt"
	"regexp"
	"regexp/syntax"
	"sort"
	"strings"
	"unicode"
)

const maxRegexASTDepth = 64

// normalizeECMA262Pattern validates a Go RE2 regular expression and converts it
// into an equivalent ECMA-262 regular expression suitable for JSON Schema
// "pattern" constraints (both standard RegExp(p) and Unicode-mode RegExp(p, "u"),
// as well as Go's regexp validator). Patterns that are already portable
// ECMA-262 syntax are preserved verbatim; patterns using RE2-only features with
// no faithful ECMA-262 representation (such as multiline line anchors (?m)^/$ or
// astral character classes) return ("", false) so callers omit them rather than
// emitting uncompilable or semantically divergent schemas.
func normalizeECMA262Pattern(raw string) (string, bool) {
	if raw == "" {
		return "", false
	}
	re, err := syntax.Parse(raw, syntax.Perl)
	if err != nil {
		return "", false
	}
	if _, err := regexp.Compile(raw); err != nil {
		return "", false
	}
	if containsUnsupportedRegexAST(re, 0) {
		return "", false
	}
	if isVerbatimECMA262Compatible(raw) {
		return raw, true
	}

	translated, ok := renderECMA262FromAST(re, 0)
	if !ok || translated == "" {
		return "", false
	}
	if _, err := regexp.Compile(translated); err != nil {
		return "", false
	}
	return translated, true
}

func containsUnsupportedRegexAST(re *syntax.Regexp, depth int) bool {
	if re == nil || depth > maxRegexASTDepth {
		return true
	}
	switch re.Op {
	case syntax.OpNoMatch, syntax.OpBeginLine, syntax.OpEndLine:
		return true
	case syntax.OpLiteral:
		if re.Flags&syntax.FoldCase != 0 {
			for _, r := range re.Rune {
				if _, ok := bmpFoldOrbit(r); !ok {
					return true
				}
			}
			return false
		}
		for _, r := range re.Rune {
			if !isSafeRegexBMPRune(r) {
				return true
			}
		}
		return false
	case syntax.OpCharClass:
		_, _, ok := classifyBMPCharClass(re.Rune)
		return !ok
	case syntax.OpStar, syntax.OpPlus, syntax.OpQuest, syntax.OpRepeat:
		if len(re.Sub) != 1 {
			return true
		}
		if re.Op == syntax.OpRepeat && (re.Min < 0 || (re.Max >= 0 && re.Max < re.Min)) {
			return true
		}
		return containsUnsupportedRegexAST(re.Sub[0], depth+1)
	case syntax.OpCapture, syntax.OpConcat, syntax.OpAlternate:
		if re.Op == syntax.OpAlternate && len(re.Sub) == 0 {
			return true
		}
		for _, sub := range re.Sub {
			if containsUnsupportedRegexAST(sub, depth+1) {
				return true
			}
		}
		return false
	case syntax.OpEmptyMatch, syntax.OpAnyCharNotNL, syntax.OpAnyChar,
		syntax.OpBeginText, syntax.OpEndText, syntax.OpWordBoundary, syntax.OpNoWordBoundary:
		return false
	default:
		return true
	}
}

func renderECMA262FromAST(re *syntax.Regexp, depth int) (string, bool) {
	if re == nil || depth > maxRegexASTDepth {
		return "", false
	}

	switch re.Op { //nolint:exhaustive // unsupported ops are rejected upfront and by default
	case syntax.OpEmptyMatch:
		return "", true

	case syntax.OpLiteral:
		var b strings.Builder
		if re.Flags&syntax.FoldCase != 0 {
			for _, r := range re.Rune {
				tok, ok := formatFoldedLiteralRune(r)
				if !ok {
					return "", false
				}
				b.WriteString(tok)
			}
			return b.String(), true
		}
		for _, r := range re.Rune {
			tok, ok := formatRegexLiteralRune(r)
			if !ok {
				return "", false
			}
			b.WriteString(tok)
		}
		return b.String(), true

	case syntax.OpCharClass:
		ranges, negated, ok := classifyBMPCharClass(re.Rune)
		if !ok {
			return "", false
		}
		return formatBMPCharClass(ranges, negated)

	case syntax.OpAnyCharNotNL:
		// RE2 '.' matches every code point except '\n' (including '\r', U+2028, and U+2029),
		// whereas ECMAScript '.' excludes all four line terminators.
		return `[^\n]`, true

	case syntax.OpAnyChar:
		return `[\s\S]`, true

	case syntax.OpBeginText:
		return "^", true

	case syntax.OpEndText:
		return "$", true

	case syntax.OpWordBoundary:
		return `\b`, true

	case syntax.OpNoWordBoundary:
		return `\B`, true

	case syntax.OpCapture:
		if len(re.Sub) != 1 {
			return "", false
		}
		inner, ok := renderECMA262FromAST(re.Sub[0], depth+1)
		if !ok {
			return "", false
		}
		return "(" + inner + ")", true

	case syntax.OpStar, syntax.OpPlus, syntax.OpQuest, syntax.OpRepeat:
		if len(re.Sub) != 1 {
			return "", false
		}
		sub := re.Sub[0]
		inner, ok := renderECMA262FromAST(sub, depth+1)
		if !ok {
			return "", false
		}
		if needsQuantifierParens(sub) {
			inner = "(?:" + inner + ")"
		}
		var quant string
		switch re.Op { //nolint:exhaustive // outer switch constrains Op
		case syntax.OpStar:
			quant = "*"
		case syntax.OpPlus:
			quant = "+"
		case syntax.OpQuest:
			quant = "?"
		case syntax.OpRepeat:
			switch re.Max {
			case -1:
				quant = fmt.Sprintf("{%d,}", re.Min)
			case re.Min:
				quant = fmt.Sprintf("{%d}", re.Min)
			default:
				quant = fmt.Sprintf("{%d,%d}", re.Min, re.Max)
			}
		}
		if re.Flags&syntax.NonGreedy != 0 {
			quant += "?"
		}
		return inner + quant, true

	case syntax.OpConcat:
		var b strings.Builder
		for _, sub := range re.Sub {
			part, ok := renderECMA262FromAST(sub, depth+1)
			if !ok {
				return "", false
			}
			if sub.Op == syntax.OpAlternate {
				b.WriteString("(?:")
				b.WriteString(part)
				b.WriteByte(')')
			} else {
				b.WriteString(part)
			}
		}
		return b.String(), true

	case syntax.OpAlternate:
		if len(re.Sub) == 0 {
			return "", false
		}
		parts := make([]string, len(re.Sub))
		for i, sub := range re.Sub {
			part, ok := renderECMA262FromAST(sub, depth+1)
			if !ok {
				return "", false
			}
			parts[i] = part
		}
		return strings.Join(parts, "|"), true

	default:
		return "", false
	}
}

func needsQuantifierParens(sub *syntax.Regexp) bool {
	if sub == nil {
		return true
	}
	switch sub.Op { //nolint:exhaustive // only atomic single-token ops omit grouping
	case syntax.OpLiteral:
		return len(sub.Rune) != 1
	case syntax.OpCharClass, syntax.OpAnyCharNotNL, syntax.OpAnyChar, syntax.OpCapture:
		return false
	default:
		return true
	}
}

func bmpFoldOrbit(r rune) ([]rune, bool) {
	if !isSafeRegexBMPRune(r) {
		return nil, false
	}
	orbit := []rune{r}
	for next := unicode.SimpleFold(r); next != r; next = unicode.SimpleFold(next) {
		if !isSafeRegexBMPRune(next) {
			return nil, false
		}
		orbit = append(orbit, next)
		if len(orbit) > 8 {
			break
		}
	}
	sort.Slice(orbit, func(i, j int) bool { return orbit[i] < orbit[j] })
	return orbit, true
}

func formatFoldedLiteralRune(r rune) (string, bool) {
	orbit, ok := bmpFoldOrbit(r)
	if !ok || len(orbit) == 0 {
		return "", false
	}
	if len(orbit) == 1 {
		return formatRegexLiteralRune(orbit[0])
	}
	var b strings.Builder
	b.WriteByte('[')
	for _, c := range orbit {
		tok, cOK := formatCharClassRune(c)
		if !cOK {
			return "", false
		}
		b.WriteString(tok)
	}
	b.WriteByte(']')
	return b.String(), true
}

func classifyBMPCharClass(pairs []rune) (ranges []rune, negated, ok bool) {
	if len(pairs) == 0 || len(pairs)%2 != 0 {
		return nil, false, false
	}
	if pairs[len(pairs)-1] <= 0xFFFF {
		for _, r := range pairs {
			if !isSafeRegexBMPRune(r) {
				return nil, false, false
			}
		}
		return pairs, false, true
	}
	if pairs[len(pairs)-1] == unicode.MaxRune {
		comp := complementRunePairs(pairs)
		if len(comp) == 0 || comp[len(comp)-1] >= 0xD800 {
			return nil, false, false
		}
		for _, r := range comp {
			if !isSafeRegexBMPRune(r) {
				return nil, false, false
			}
		}
		return comp, true, true
	}
	return nil, false, false
}

func complementRunePairs(pairs []rune) []rune {
	var out []rune
	var next rune
	for i := 0; i < len(pairs); i += 2 {
		lo, hi := pairs[i], pairs[i+1]
		if next < lo {
			out = append(out, next, lo-1)
		}
		if hi == unicode.MaxRune {
			return out
		}
		next = hi + 1
	}
	if next <= unicode.MaxRune {
		out = append(out, next, unicode.MaxRune)
	}
	return out
}

func formatBMPCharClass(ranges []rune, negated bool) (string, bool) {
	var b strings.Builder
	b.WriteByte('[')
	if negated {
		b.WriteByte('^')
	}
	for i := 0; i < len(ranges); i += 2 {
		lo, hi := ranges[i], ranges[i+1]
		loTok, ok := formatCharClassRune(lo)
		if !ok {
			return "", false
		}
		b.WriteString(loTok)
		if hi > lo {
			hiTok, ok := formatCharClassRune(hi)
			if !ok {
				return "", false
			}
			if hi == lo+1 {
				b.WriteString(hiTok)
			} else {
				b.WriteByte('-')
				b.WriteString(hiTok)
			}
		}
	}
	b.WriteByte(']')
	return b.String(), true
}

func isSafeRegexBMPRune(r rune) bool {
	if r < 0 || r > 0xFFFF {
		return false
	}
	if r >= 0xD800 && r <= 0xDFFF {
		return false
	}
	if r == 0x2028 || r == 0x2029 {
		return false
	}
	return true
}

func formatRegexLiteralRune(r rune) (string, bool) {
	if !isSafeRegexBMPRune(r) {
		return "", false
	}
	switch r {
	case '^', '$', '\\', '.', '*', '+', '?', '(', ')', '[', ']', '{', '}', '|', '/':
		return `\` + string(r), true
	case '\n':
		return `\n`, true
	case '\r':
		return `\r`, true
	case '\t':
		return `\t`, true
	case '\f':
		return `\f`, true
	case '\v':
		return `\v`, true
	}
	if r < 0x20 || (r >= 0x7f && r <= 0x9f) {
		return fmt.Sprintf(`\x%02x`, r), true
	}
	return string(r), true
}

func formatCharClassRune(r rune) (string, bool) {
	if !isSafeRegexBMPRune(r) {
		return "", false
	}
	switch r {
	case '\\', ']', '[', '^', '-', '/':
		return `\` + string(r), true
	case '\n':
		return `\n`, true
	case '\r':
		return `\r`, true
	case '\t':
		return `\t`, true
	case '\f':
		return `\f`, true
	case '\v':
		return `\v`, true
	}
	if r < 0x20 || (r >= 0x7f && r <= 0x9f) {
		return fmt.Sprintf(`\x%02x`, r), true
	}
	return string(r), true
}

// isVerbatimECMA262Compatible reports whether s uses only portable ASCII
// syntax that compiles identically in Go RE2, ECMA-262 RegExp(s), and
// Unicode-mode ECMA-262 RegExp(s, "u") without AST rewriting.
func isVerbatimECMA262Compatible(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] > 0x7e {
			return false
		}
	}

	inClass := false
	classStart := -1
	canQuantify := false

	for i := 0; i < len(s); i++ {
		ch := s[i]
		if inClass {
			switch ch {
			case '\\':
				if i+1 >= len(s) {
					return false
				}
				esc := s[i+1]
				if esc == 'x' {
					if i+3 >= len(s) || !isASCIIHex(s[i+2]) || !isASCIIHex(s[i+3]) {
						return false
					}
					i += 3
					continue
				}
				if !isPortableClassEscape(esc) {
					return false
				}
				i++
			case '[':
				// Reject POSIX classes ([:digit:]) and unescaped nested '[' (invalid in 'v' mode / ambiguous).
				return false
			case ']':
				// In Go RE2, ']' immediately after '[' or '[^' is a literal ']', which is invalid in ECMA-262 'u' mode.
				if i == classStart+1 || (i == classStart+2 && s[classStart+1] == '^') {
					return false
				}
				inClass = false
				canQuantify = true
			}
			continue
		}

		switch ch {
		case '\\':
			if i+1 >= len(s) {
				return false
			}
			esc := s[i+1]
			if esc == 'x' {
				if i+3 >= len(s) || !isASCIIHex(s[i+2]) || !isASCIIHex(s[i+3]) {
					return false
				}
				i += 3
				canQuantify = true
				continue
			}
			if esc == 'b' || esc == 'B' {
				i++
				canQuantify = false
				continue
			}
			if !isPortableAtomEscape(esc) {
				return false
			}
			i++
			canQuantify = true

		case '[':
			inClass = true
			classStart = i
			canQuantify = false

		case '(':
			if i+1 < len(s) && s[i+1] == '?' {
				// Only non-capturing '(?:' is portable across RE2 and ECMA-262.
				if i+2 >= len(s) || s[i+2] != ':' {
					return false
				}
				i += 2
			}
			canQuantify = false

		case ')':
			canQuantify = true

		case '^', '$', '|':
			canQuantify = false

		case '.':
			// Unescaped '.' differs between RE2 and ECMAScript on '\r', U+2028, and U+2029;
			// route through AST rendering so it becomes '[^\n]'.
			return false

		case '*', '+', '?':
			if !canQuantify {
				return false
			}
			// Optional lazy modifier '?'.
			if i+1 < len(s) && s[i+1] == '?' {
				i++
			}
			canQuantify = false

		case '{':
			if !canQuantify {
				return false
			}
			end, ok := scanBraceQuantifier(s, i)
			if !ok {
				return false
			}
			i = end
			if i+1 < len(s) && s[i+1] == '?' {
				i++
			}
			canQuantify = false

		case '}':
			// Unescaped '}' outside a valid '{m,n}' quantifier fails in ECMA-262 'u' mode.
			return false

		default:
			canQuantify = true
		}
	}

	return !inClass
}

func scanBraceQuantifier(s string, start int) (int, bool) {
	j := start + 1
	if j >= len(s) || !isASCIIDigit(s[j]) {
		return 0, false
	}
	for j < len(s) && isASCIIDigit(s[j]) {
		j++
	}
	if j < len(s) && s[j] == ',' {
		j++
		for j < len(s) && isASCIIDigit(s[j]) {
			j++
		}
	}
	if j >= len(s) || s[j] != '}' {
		return 0, false
	}
	return j, true
}

func isPortableAtomEscape(b byte) bool {
	// '\s' and '\S' are excluded here so AST rendering expands them to RE2's
	// exact ASCII whitespace class '[\t\n\f\r ]' / '[^\t\n\f\r ]'.
	switch b {
	case '^', '$', '\\', '.', '*', '+', '?', '(', ')', '[', ']', '{', '}', '|', '/',
		'f', 'n', 'r', 't', 'v',
		'd', 'D', 'w', 'W':
		return true
	default:
		return false
	}
}

func isPortableClassEscape(b byte) bool {
	switch b {
	case '^', '-', '\\', '[', ']', '/',
		'f', 'n', 'r', 't', 'v',
		'd', 'D', 'w', 'W':
		return true
	default:
		return false
	}
}

func isASCIIDigit(b byte) bool {
	return b >= '0' && b <= '9'
}

func isASCIIHex(b byte) bool {
	return isASCIIDigit(b) || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
}
