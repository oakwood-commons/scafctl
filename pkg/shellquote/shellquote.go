// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

// Package shellquote formats CLI arguments and key=value pairs for safe
// copy-paste across POSIX shells (Bash, Zsh, sh) and PowerShell.
package shellquote

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/oakwood-commons/kvx/pkg/tui"
)

// Dialect selects the target shell syntax used to quote generated commands.
type Dialect = tui.ShellDialect

const (
	// DialectAuto infers the shell dialect from the current OS and environment.
	DialectAuto Dialect = tui.ShellDialectAuto

	// DialectPOSIX targets POSIX-compatible shells (Bash, Zsh, sh).
	DialectPOSIX Dialect = tui.ShellDialectPOSIX

	// DialectPowerShell targets PowerShell 7.3+ with Standard native argument passing.
	DialectPowerShell Dialect = tui.ShellDialectPowerShell
)

// DetectDialect inspects the current OS and shell environment variables to
// infer whether generated commands should target POSIX shells or PowerShell.
func DetectDialect() Dialect {
	return tui.DetectShellDialect()
}

// ResolveDialect resolves dialect into a concrete dialect (DialectPOSIX or
// DialectPowerShell), auto-detecting when empty or DialectAuto.
func ResolveDialect(dialect Dialect) Dialect {
	switch dialect {
	case DialectPOSIX:
		return DialectPOSIX
	case DialectPowerShell:
		return DialectPowerShell
	case DialectAuto, "":
		return DetectDialect()
	default:
		return DetectDialect()
	}
}

// StripControlRunes removes C0/C1 control runes and invalid UTF-8 bytes while
// preserving printable characters and whitespace spaces.
func StripControlRunes(s string) string {
	hasControl := !utf8.ValidString(s)
	if !hasControl {
		for _, r := range s {
			if unicode.IsControl(r) {
				hasControl = true
				break
			}
		}
	}
	if !hasControl {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size == 1 {
			i++
			continue
		}
		if !unicode.IsControl(r) {
			b.WriteRune(r)
		}
		i += size
	}
	return b.String()
}

// Quote quotes s using the auto-detected shell dialect, preferring portable
// double quotes when safe across Bash and PowerShell.
func Quote(s string) string {
	return QuoteWithDialect(s, DialectAuto)
}

// QuoteWithDialect quotes s for safe literal interpolation in the target shell
// dialect. Values containing spaces or single quotes without double-quote
// metacharacters (", smart double quotes, $, `, \, !, %) are wrapped in double
// quotes so they parse identically in Bash and PowerShell; other non-bareword
// values use dialect-specific single-quote escaping.
func QuoteWithDialect(s string, dialect Dialect) string {
	return tui.ShellQuote(s, dialect)
}

// QuoteKeyValue formats a key=value positional argument using the
// auto-detected shell dialect.
func QuoteKeyValue(key, value string) string {
	return QuoteKeyValueWithDialect(key, value, DialectAuto)
}

// QuoteKeyValueWithDialect formats a key=value positional argument so it parses
// as a single argument in the target shell dialect. In PowerShell, mid-token
// quotes on unquoted positional arguments split into separate tokens, so
// non-bareword key=value pairs are quoted as a single token.
func QuoteKeyValueWithDialect(key, value string, dialect Dialect) string {
	cleanKey := StripControlRunes(key)
	cleanVal := StripControlRunes(value)
	resolved := ResolveDialect(dialect)
	quotedVal := QuoteWithDialect(cleanVal, resolved)

	if isSafeKey(cleanKey) && (resolved != DialectPowerShell || cleanVal == tui.MaskedSecretPlaceholder || quotedVal == cleanVal) {
		return cleanKey + "=" + quotedVal
	}
	return QuoteWithDialect(cleanKey+"="+cleanVal, resolved)
}

func isSafeKey(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		isAlphaNum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		if !isAlphaNum && c != '_' && c != '-' && c != '.' {
			return false
		}
	}
	return true
}
