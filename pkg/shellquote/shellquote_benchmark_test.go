// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package shellquote

import "testing"

func BenchmarkQuoteWithDialect(b *testing.B) {
	inputs := []string{
		"simple-arg",
		"my world is 'cool'",
		"it's $HOME $(whoami)",
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		for _, in := range inputs {
			_ = QuoteWithDialect(in, DialectPOSIX)
			_ = QuoteWithDialect(in, DialectPowerShell)
		}
	}
}

func BenchmarkQuoteKeyValueWithDialect(b *testing.B) {
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_ = QuoteKeyValueWithDialect("user_name", "my world is 'cool'", DialectPOSIX)
		_ = QuoteKeyValueWithDialect("user_name", "my world is 'cool'", DialectPowerShell)
	}
}
