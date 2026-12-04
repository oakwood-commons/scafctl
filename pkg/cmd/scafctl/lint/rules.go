// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

// Rule metadata lives in pkg/lint for reuse across CLI, MCP, and API layers;
// these re-exports preserve Go API compatibility for pkg/cmd/scafctl/lint callers.
package lint

import (
	pkglint "github.com/oakwood-commons/scafctl/pkg/lint"
)

// RuleMeta re-export from pkg/lint for backward compatibility.
type RuleMeta = pkglint.RuleMeta

// KnownRules re-exports the authoritative rule registry from pkg/lint.
var KnownRules = pkglint.KnownRules

// ListRules delegates to pkg/lint.ListRules.
func ListRules() []RuleMeta {
	return pkglint.ListRules()
}

// GetRule delegates to pkg/lint.GetRule.
func GetRule(name string) (RuleMeta, bool) {
	return pkglint.GetRule(name)
}
