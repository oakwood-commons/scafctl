// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package docsync

import (
	"fmt"
	"sort"
	"strings"

	pkglint "github.com/oakwood-commons/scafctl/pkg/lint"
)

func renderLintRulesReference() string {
	rules := pkglint.ListRules()

	counts := map[string]int{
		"error":   0,
		"warning": 0,
		"info":    0,
	}
	bySeverity := map[string][]pkglint.RuleMeta{}
	for _, r := range rules {
		counts[r.Severity]++
		bySeverity[r.Severity] = append(bySeverity[r.Severity], r)
	}

	var b strings.Builder
	b.WriteString(renderFrontmatter("Validation & Lint Rules Reference", 36))
	b.WriteString("# Validation & Lint Rules Reference\n\n")
	fmt.Fprintf(&b, "Complete catalog of all **%d** solution validation rules generated directly from `pkg/lint` (%d errors, %d warnings, %d info).\n\n",
		len(rules), counts["error"], counts["warning"], counts["info"])
	b.WriteString("Browse rules live in your terminal with `scafctl validate rules -i` or explain a single rule with `scafctl validate rules <rule-name>`.\n\n")

	b.WriteString("## Rules Index\n\n")
	b.WriteString("| Rule | Severity | Category | Auto-Fixable | Summary |\n")
	b.WriteString("|------|----------|----------|--------------|---------|\n")
	for _, r := range rules {
		fixable := "No"
		if r.Fixable {
			fixable = "Yes"
		}
		fmt.Fprintf(&b, "| [%s](#%s) | `%s` | `%s` | %s | %s |\n",
			"`"+r.Rule+"`",
			markdownAnchor(r.Rule),
			r.Severity,
			r.Category,
			fixable,
			escapeTableCell(firstSentence(r.Description)),
		)
	}
	b.WriteString("\n")

	tiers := []struct {
		severity string
		heading  string
	}{
		{"error", "Error Rules"},
		{"warning", "Warning Rules"},
		{"info", "Info Rules"},
	}

	for _, tier := range tiers {
		tierRules := bySeverity[tier.severity]
		if len(tierRules) == 0 {
			continue
		}
		sort.Slice(tierRules, func(i, j int) bool {
			return tierRules[i].Rule < tierRules[j].Rule
		})
		fmt.Fprintf(&b, "## %s (%d)\n\n", tier.heading, len(tierRules))
		for _, r := range tierRules {
			writeLintRuleSection(&b, r)
		}
	}

	return b.String()
}

func writeLintRuleSection(b *strings.Builder, r pkglint.RuleMeta) {
	fmt.Fprintf(b, "### `%s`\n\n", r.Rule)
	fixable := "No"
	if r.Fixable {
		fixable = "Yes (`scafctl validate --fix`)"
	}
	fmt.Fprintf(b, "- **Severity:** `%s`\n", r.Severity)
	fmt.Fprintf(b, "- **Category:** `%s`\n", r.Category)
	fmt.Fprintf(b, "- **Auto-Fixable:** %s\n\n", fixable)

	if r.Description != "" {
		b.WriteString(asciiSanitize(strings.TrimSpace(r.Description)) + "\n\n")
	}
	if r.Why != "" {
		fmt.Fprintf(b, "**Why:** %s\n\n", asciiSanitize(strings.TrimSpace(r.Why)))
	}
	if r.Fix != "" {
		fmt.Fprintf(b, "**How to fix:** %s\n\n", asciiSanitize(strings.TrimSpace(r.Fix)))
	}
	if len(r.Examples) > 0 {
		b.WriteString("**Examples:**\n\n")
		for _, ex := range r.Examples {
			b.WriteString(renderCodeBlock("yaml", ex))
			b.WriteString("\n")
		}
	}
}
