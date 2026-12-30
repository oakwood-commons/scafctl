// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package docsync

import (
	"fmt"
	"sort"
	"strings"

	"github.com/oakwood-commons/scafctl/pkg/celexp"
	celext "github.com/oakwood-commons/scafctl/pkg/celexp/ext"
	"github.com/oakwood-commons/scafctl/pkg/contextvars"
	"github.com/oakwood-commons/scafctl/pkg/gotmpl"
	gotmplext "github.com/oakwood-commons/scafctl/pkg/gotmpl/ext"
)

func renderCELReference() (string, error) {
	vars := contextvars.List()
	phases := contextvars.Phases()

	customFns := celext.Custom()
	if err := celext.SetFunctionNames(customFns); err != nil {
		return "", fmt.Errorf("introspecting custom CEL function names: %w", err)
	}
	builtinFns := celext.BuiltIn()
	if err := celext.SetFunctionNames(builtinFns); err != nil {
		return "", fmt.Errorf("introspecting built-in CEL function names: %w", err)
	}

	var b strings.Builder
	b.WriteString(renderFrontmatter("CEL Functions & Context Variables Reference", 32))
	b.WriteString("# CEL Functions & Context Variables Reference\n\n")
	b.WriteString("Authoritative offline catalog of injected expression context variables (`pkg/contextvars`) and CEL functions (`pkg/celexp/ext`).\n\n")
	b.WriteString("Query functions interactively from the CLI with `scafctl get cel functions -i`, or test expressions with `scafctl eval cel`.\n\n")

	// Context variables matrix + details.
	b.WriteString("## Context Variables\n\n")
	b.WriteString("These special variables are injected by the evaluation engine depending on language and execution phase.\n\n")

	b.WriteString("### Phase Availability Matrix\n\n")
	b.WriteString("| Variable | Languages | " + strings.Join(phases, " | ") + " |\n")
	b.WriteString("|----------|-----------|" + strings.Repeat("------|", len(phases)) + "\n")
	for _, v := range vars {
		cells := make([]string, len(phases))
		for i, p := range phases {
			if containsString(v.Phases, p) {
				cells[i] = "Yes"
			} else {
				cells[i] = "--"
			}
		}
		fmt.Fprintf(&b, "| [%s](#%s) | %s | %s |\n",
			"`"+v.Name+"`",
			markdownAnchor(v.Name),
			joinInlineCode(v.Languages),
			strings.Join(cells, " | "),
		)
	}
	b.WriteString("\n")

	b.WriteString("### Variable Details\n\n")
	for _, v := range vars {
		fmt.Fprintf(&b, "#### `%s`\n\n", v.Name)
		fmt.Fprintf(&b, "- **Languages:** %s\n", joinInlineCode(v.Languages))
		fmt.Fprintf(&b, "- **Phases:** %s\n\n", joinInlineCode(v.Phases))
		b.WriteString(asciiSanitize(strings.TrimSpace(v.Description)) + "\n\n")
		if v.Example != "" {
			lang := "cel"
			if len(v.Languages) == 1 && v.Languages[0] == contextvars.LangTemplate {
				lang = "gotmpl"
			}
			b.WriteString(renderCodeBlock(lang, v.Example))
			b.WriteString("\n")
		}
	}

	// Custom scafctl CEL extension functions grouped by category.
	fmt.Fprintf(&b, "## Custom `scafctl` CEL Functions (%d)\n\n", len(customFns))
	byCat := make(map[string][]celexp.ExtFunction)
	for _, fn := range customFns {
		cat := fn.Category
		if cat == "" {
			cat = "general"
		}
		byCat[cat] = append(byCat[cat], fn)
	}
	cats := sortedMapKeys(byCat)

	b.WriteString("| Function | Category | Signature | Description |\n")
	b.WriteString("|----------|----------|-----------|-------------|\n")
	sortedCustom := append([]celexp.ExtFunction(nil), customFns...)
	sort.Slice(sortedCustom, func(i, j int) bool {
		return sortedCustom[i].Name < sortedCustom[j].Name
	})
	for _, fn := range sortedCustom {
		cat := fn.Category
		if cat == "" {
			cat = "general"
		}
		sig := "--"
		if fn.Signature != "" {
			sig = "`" + escapeTableCell(fn.Signature) + "`"
		}
		fmt.Fprintf(&b, "| [`%s`](#%s) | %s | %s | %s |\n",
			fn.Name,
			markdownAnchor(fn.Name),
			escapeTableCell(cat),
			sig,
			escapeTableCell(fn.Description),
		)
	}
	b.WriteString("\n")

	for _, cat := range cats {
		fns := byCat[cat]
		sort.Slice(fns, func(i, j int) bool {
			return fns[i].Name < fns[j].Name
		})
		fmt.Fprintf(&b, "### Category: `%s`\n\n", cat)
		for _, fn := range fns {
			fmt.Fprintf(&b, "#### `%s`\n\n", fn.Name)
			if fn.Signature != "" {
				fmt.Fprintf(&b, "- **Signature:** `%s`\n", asciiSanitize(fn.Signature))
			}
			if fn.Namespace != "" {
				fmt.Fprintf(&b, "- **Namespace:** `%s`\n", fn.Namespace)
			}
			b.WriteString("\n")
			if fn.Description != "" {
				b.WriteString(asciiSanitize(strings.TrimSpace(fn.Description)) + "\n\n")
			}
			for _, ex := range fn.Examples {
				if ex.Description != "" {
					b.WriteString("*" + asciiSanitize(ex.Description) + "*\n\n")
				}
				if ex.Expression != "" {
					b.WriteString(renderCodeBlock("cel", ex.Expression))
					b.WriteString("\n")
				}
			}
		}
	}

	// Built-in cel-go function groups.
	fmt.Fprintf(&b, "## Standard `cel-go` Function Groups (%d)\n\n", len(builtinFns))
	sortedBuiltin := append([]celexp.ExtFunction(nil), builtinFns...)
	sort.Slice(sortedBuiltin, func(i, j int) bool {
		return sortedBuiltin[i].Name < sortedBuiltin[j].Name
	})
	for _, fn := range sortedBuiltin {
		fmt.Fprintf(&b, "### `%s`\n\n", fn.Name)
		if fn.Category != "" {
			fmt.Fprintf(&b, "- **Category:** `%s`\n", fn.Category)
		}
		if fn.Namespace != "" {
			fmt.Fprintf(&b, "- **Namespace:** `%s`\n", fn.Namespace)
		}
		if len(fn.FunctionNames) > 0 {
			subNames := append([]string(nil), fn.FunctionNames...)
			sort.Strings(subNames)
			fmt.Fprintf(&b, "- **Functions:** %s\n", joinInlineCode(subNames))
		}
		b.WriteString("\n")
		if fn.Description != "" {
			b.WriteString(asciiSanitize(strings.TrimSpace(fn.Description)) + "\n\n")
		}
		for _, ex := range fn.Examples {
			if ex.Description != "" {
				b.WriteString("*" + asciiSanitize(ex.Description) + "*\n\n")
			}
			if ex.Expression != "" {
				b.WriteString(renderCodeBlock("cel", ex.Expression))
				b.WriteString("\n")
			}
		}
	}

	return b.String(), nil
}

func renderGoTemplateReference() string {
	customFns := gotmplext.Custom()
	sort.Slice(customFns, func(i, j int) bool {
		return customFns[i].Name < customFns[j].Name
	})

	sprigFns := gotmplext.Sprig()
	sort.Slice(sprigFns, func(i, j int) bool {
		return sprigFns[i].Name < sprigFns[j].Name
	})

	var tmplVars []contextvars.ContextVariable
	for _, v := range contextvars.List() {
		if containsString(v.Languages, contextvars.LangTemplate) {
			tmplVars = append(tmplVars, v)
		}
	}

	var b strings.Builder
	b.WriteString(renderFrontmatter("Go Template Functions Reference", 34))
	b.WriteString("# Go Template Functions Reference\n\n")
	b.WriteString("Authoritative offline catalog of Go template context variables, custom `scafctl` helpers, and Sprig library functions (`pkg/gotmpl/ext`).\n\n")
	b.WriteString("Explore functions interactively in your terminal with `scafctl get template functions -i` or `scafctl get template functions --custom`.\n\n")

	b.WriteString("## Template Context Variables\n\n")
	b.WriteString("Template expressions access top-level resolver fields directly via `{{ .resolverName }}` (or `{{ ._.resolverName }}`). Engine-injected variables available in Go templates are summarized below; see [CEL Functions & Context Variables Reference](cel-reference.md#context-variables) for the full cross-phase matrix.\n\n")
	b.WriteString("| Variable | Phases | Summary |\n")
	b.WriteString("|----------|--------|---------|\n")
	for _, v := range tmplVars {
		fmt.Fprintf(&b, "| `{{ .%s }}` | %s | %s |\n",
			v.Name,
			joinInlineCode(v.Phases),
			escapeTableCell(firstSentence(v.Description)),
		)
	}
	b.WriteString("\n")

	fmt.Fprintf(&b, "## Custom `scafctl` Template Functions (%d)\n\n", len(customFns))
	b.WriteString("| Function | Description |\n")
	b.WriteString("|----------|-------------|\n")
	for _, fn := range customFns {
		fmt.Fprintf(&b, "| [%s](#%s) | %s |\n",
			"`"+fn.Name+"`",
			markdownAnchor(fn.Name),
			escapeTableCell(fn.Description),
		)
	}
	b.WriteString("\n")

	for _, fn := range customFns {
		writeGoTemplateFuncSection(&b, fn)
	}

	fmt.Fprintf(&b, "## Sprig Library Functions (%d)\n\n", len(sprigFns))
	b.WriteString("`scafctl` embeds the [Sprig v3](https://masterminds.github.io/sprig/) template function library (with YAML serialization provided by the custom `toYaml` / `fromYaml` helpers above).\n\n")
	b.WriteString("> [!NOTE]\n")
	b.WriteString("> `env` and `expandenv` are **disabled by default** to prevent unintended environment variable or secret exfiltration. Enable them for CLI runs with `goTemplate.allowEnvFunctions: true` in configuration. In API server mode (`scafctl serve`), `env` and `expandenv` remain **hard-disabled** regardless of `goTemplate.allowEnvFunctions`.\n\n")
	b.WriteString("| Function | Description |\n")
	b.WriteString("|----------|-------------|\n")
	for _, fn := range sprigFns {
		desc := fn.Description
		if fn.Name == "env" || fn.Name == "expandenv" {
			desc += " (disabled by default; requires goTemplate.allowEnvFunctions: true in CLI, always disabled in scafctl serve)"
		}
		fmt.Fprintf(&b, "| `%s` | %s |\n",
			fn.Name,
			escapeTableCell(desc),
		)
	}
	b.WriteString("\n")

	return b.String()
}

func writeGoTemplateFuncSection(b *strings.Builder, fn gotmpl.ExtFunction) {
	fmt.Fprintf(b, "### `%s`\n\n", fn.Name)
	if fn.Description != "" {
		b.WriteString(asciiSanitize(strings.TrimSpace(fn.Description)) + "\n\n")
	}
	if len(fn.Examples) > 0 {
		for _, ex := range fn.Examples {
			if ex.Description != "" {
				b.WriteString("*" + asciiSanitize(ex.Description) + "*\n\n")
			}
			if ex.Template != "" {
				b.WriteString(renderCodeBlock("gotmpl", ex.Template))
				b.WriteString("\n")
			}
		}
	}
}
