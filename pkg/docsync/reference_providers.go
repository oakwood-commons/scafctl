// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package docsync

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
	authofficial "github.com/oakwood-commons/scafctl/pkg/auth/official"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin"
	"github.com/oakwood-commons/scafctl/pkg/provider/detail"
	"github.com/oakwood-commons/scafctl/pkg/provider/official"
	"github.com/oakwood-commons/scafctl/pkg/settings"
)

func renderBuiltinProvidersReference() (string, error) {
	reg, err := builtin.DefaultRegistry(context.Background())
	if err != nil {
		return "", fmt.Errorf("loading built-in provider registry: %w", err)
	}

	names := reg.List()
	sort.Strings(names)

	officialProvs := official.DefaultProviders()
	sort.Slice(officialProvs, func(i, j int) bool {
		return officialProvs[i].Name < officialProvs[j].Name
	})

	officialHandlers := authofficial.DefaultAuthHandlers()
	sort.Slice(officialHandlers, func(i, j int) bool {
		return officialHandlers[i].Name < officialHandlers[j].Name
	})

	var b strings.Builder
	b.WriteString(renderFrontmatter("Built-In Provider & Official Catalog Reference", 22))
	b.WriteString("# Built-In Provider & Official Catalog Reference\n\n")
	b.WriteString("Auto-generated offline schemas for all compiled-in providers (`pkg/provider/builtin`) alongside the official plugin provider and auth handler catalog manifests (`pkg/provider/official`, `pkg/auth/official`).\n\n")
	fmt.Fprintf(&b, "For the unified %d-provider directory, narrative guides, and detailed examples for the %d official plugin providers, see [Provider Reference](provider-reference.md). For quick output field lookups, see [Provider Output Shapes](provider-output-shapes.md).\n\n", len(names)+len(officialProvs), len(officialProvs))

	// Built-in summary table.
	fmt.Fprintf(&b, "## Built-In Providers (%d)\n\n", len(names))
	b.WriteString("Built-in providers are compiled into the `scafctl` binary and require zero network calls or plugin downloads.\n\n")
	b.WriteString("| Provider | Version | Category | Capabilities | Description |\n")
	b.WriteString("|----------|---------|----------|--------------|-------------|\n")
	for _, name := range names {
		prov, ok := reg.Get(name)
		if !ok {
			continue
		}
		desc := prov.Descriptor()
		cat := desc.Category
		if cat == "" {
			cat = "--"
		}
		caps := detail.CapabilitiesToStrings(desc.Capabilities)
		fmt.Fprintf(&b, "| [%s](#%s) | `%s` | %s | %s | %s |\n",
			"`"+desc.Name+"`",
			markdownAnchor(desc.Name),
			desc.Version.String(),
			escapeTableCell(cat),
			joinInlineCode(caps),
			escapeTableCell(desc.Description),
		)
	}
	b.WriteString("\n")

	// Official plugin providers summary table.
	fmt.Fprintf(&b, "## Official Plugin Providers Catalog (%d)\n\n", len(officialProvs))
	b.WriteString("Official plugin providers are distributed via `ghcr.io/oakwood-commons/providers/<name>` and resolved automatically on first use. Inspect live schemas once cached via `scafctl get provider <name>`.\n\n")
	b.WriteString("| Provider | Default Version | Capabilities | Auth Handler | Description |\n")
	b.WriteString("|----------|-----------------|--------------|--------------|-------------|\n")
	for _, p := range officialProvs {
		ah := "--"
		if p.AuthHandler != "" {
			ah = "`" + p.AuthHandler + "`"
		}
		fmt.Fprintf(&b, "| [`%s`](provider-reference.md#%s) | `%s` | %s | %s | %s |\n",
			p.Name,
			markdownAnchor(p.Name),
			p.DefaultVersion,
			joinInlineCode(p.Capabilities),
			ah,
			escapeTableCell(p.Description),
		)
	}
	b.WriteString("\n")

	// Official auth handlers summary table.
	fmt.Fprintf(&b, "## Official Auth Handlers Catalog (%d)\n\n", len(officialHandlers))
	b.WriteString("Official auth handlers are distributed as standalone gRPC plugins via `ghcr.io/oakwood-commons/auth-handlers/<name>`.\n\n")
	b.WriteString("| Auth Handler | Default Version | Min SDK Version | Trusted Verification Domains |\n")
	b.WriteString("|--------------|-----------------|-----------------|------------------------------|\n")
	for _, h := range officialHandlers {
		domains := "--"
		if len(h.TrustedVerificationDomains) > 0 {
			domains = joinInlineCode(h.TrustedVerificationDomains)
		}
		fmt.Fprintf(&b, "| `%s` | `%s` | `%s` | %s |\n",
			h.Name,
			h.DefaultVersion,
			h.MinSDKVersion,
			domains,
		)
	}
	b.WriteString("\n")

	// Detailed schemas for every built-in provider.
	b.WriteString("## Built-In Provider Schemas\n\n")
	for _, name := range names {
		prov, ok := reg.Get(name)
		if !ok {
			continue
		}
		writeBuiltinProviderSection(&b, prov.Descriptor())
	}

	return b.String(), nil
}

func writeBuiltinProviderSection(b *strings.Builder, desc *provider.Descriptor) {
	fmt.Fprintf(b, "### `%s`\n\n", desc.Name)
	b.WriteString(asciiSanitize(strings.TrimSpace(desc.Description)) + "\n\n")

	caps := detail.CapabilitiesToStrings(desc.Capabilities)
	fmt.Fprintf(b, "- **Version:** `%s` (`%s`)\n", desc.Version.String(), desc.APIVersion)
	fmt.Fprintf(b, "- **Capabilities:** %s\n", joinInlineCode(caps))
	if desc.Category != "" {
		fmt.Fprintf(b, "- **Category:** %s\n", asciiSanitize(desc.Category))
	}
	if len(desc.SensitiveFields) > 0 {
		sensitive := slices.Clone(desc.SensitiveFields)
		sort.Strings(sensitive)
		fmt.Fprintf(b, "- **Sensitive Fields:** %s\n", joinInlineCode(sensitive))
	}
	if writeOps := desc.EffectiveWriteOperations(); len(writeOps) > 0 {
		ops := slices.Clone(writeOps)
		sort.Strings(ops)
		fmt.Fprintf(b, "- **Mutating Operations (disallowed in resolvers):** %s\n", joinInlineCode(ops))
	}
	b.WriteString("\n")

	// Input schema table.
	b.WriteString("#### Inputs\n\n")
	if desc.Schema != nil && len(desc.Schema.Properties) > 0 {
		writeJSONSchemaTable(b, desc.Schema)
	} else {
		b.WriteString("This provider takes no structured input fields.\n\n")
	}

	// Operations table if declared.
	if len(desc.Operations) > 0 {
		ops := slices.Clone(desc.Operations)
		sort.Slice(ops, func(i, j int) bool {
			return ops[i].Name < ops[j].Name
		})
		b.WriteString("#### Operations\n\n")
		b.WriteString("| Operation | Capabilities | Mutating | Description |\n")
		b.WriteString("|-----------|--------------|----------|-------------|\n")
		for _, op := range ops {
			mut := "No"
			if op.IsWrite {
				mut = "Yes"
			}
			opCaps := detail.CapabilitiesToStrings(op.Capabilities)
			fmt.Fprintf(b, "| `%s` | %s | %s | %s |\n",
				op.Name,
				joinInlineCode(opCaps),
				mut,
				escapeTableCell(op.Description),
			)
		}
		b.WriteString("\n")
	}

	// Output schemas per capability.
	if len(desc.OutputSchemas) > 0 {
		b.WriteString("#### Output Schemas\n\n")
		capKeys := make([]string, 0, len(desc.OutputSchemas))
		for cp := range desc.OutputSchemas {
			capKeys = append(capKeys, string(cp))
		}
		sort.Strings(capKeys)
		for _, cp := range capKeys {
			outSchema := desc.OutputSchemas[provider.Capability(cp)]
			fmt.Fprintf(b, "**Capability `%s`:**\n\n", cp)
			switch {
			case outSchema != nil && len(outSchema.Properties) > 0:
				writeJSONSchemaTable(b, outSchema)
			case outSchema != nil && outSchema.Type != "":
				descText := outSchema.Description
				if descText == "" {
					descText = "Returns value of type `" + outSchema.Type + "`."
				}
				fmt.Fprintf(b, "%s (`%s`)\n\n", asciiSanitize(descText), outSchema.Type)
			default:
				b.WriteString("Returns a dynamic value (`any`).\n\n")
			}
		}
	}

	// CLI usage examples.
	if cliCmds := buildSafeProviderCLIExamples(desc); len(cliCmds) > 0 {
		b.WriteString("#### CLI Usage\n\n")
		b.WriteString(renderCodeBlock("shell", strings.Join(cliCmds, "\n")))
		b.WriteString("\n")
	}

	// Descriptor examples.
	if len(desc.Examples) > 0 {
		b.WriteString("#### Examples\n\n")
		for _, ex := range desc.Examples {
			if ex.Name != "" {
				fmt.Fprintf(b, "**%s**", asciiSanitize(ex.Name))
				if ex.Description != "" {
					fmt.Fprintf(b, " -- %s", asciiSanitize(ex.Description))
				}
				b.WriteString("\n\n")
			} else if ex.Description != "" {
				b.WriteString(asciiSanitize(ex.Description) + "\n\n")
			}
			b.WriteString(renderCodeBlock("yaml", ex.YAML))
			b.WriteString("\n")
		}
	}
}

func writeJSONSchemaTable(b *strings.Builder, s *jsonschema.Schema) {
	b.WriteString("| Field | Type | Required | Default | Constraints | Description |\n")
	b.WriteString("|-------|------|----------|---------|-------------|-------------|\n")
	seen := make(map[*jsonschema.Schema]bool)
	writeJSONSchemaRows(b, "", s, 0, 4, seen)
	b.WriteString("\n")
}

func writeJSONSchemaRows(b *strings.Builder, prefix string, s *jsonschema.Schema, depth, maxDepth int, seen map[*jsonschema.Schema]bool) {
	if s == nil || depth >= maxDepth || seen[s] {
		return
	}
	seen[s] = true
	defer delete(seen, s)

	requiredSet := make(map[string]bool, len(s.Required))
	for _, r := range s.Required {
		requiredSet[r] = true
	}

	names := sortedMapKeys(s.Properties)
	sort.SliceStable(names, func(i, j int) bool {
		ri, rj := requiredSet[names[i]], requiredSet[names[j]]
		if ri != rj {
			return ri
		}
		return names[i] < names[j]
	})

	for _, name := range names {
		prop := s.Properties[name]
		fieldPath := name
		if prefix != "" {
			fieldPath = prefix + "." + name
		}
		req := "No"
		if requiredSet[name] {
			req = "Yes"
		}
		if prop == nil {
			fmt.Fprintf(b, "| `%s` | `any` | %s | -- | -- | -- |\n", escapeTableCell(fieldPath), req)
			continue
		}

		typ := schemaTypeLabel(prop)
		def := schemaDefaultLabel(prop)
		constraintText := formatJSONSchemaConstraints(prop)

		fmt.Fprintf(b, "| `%s` | `%s` | %s | %s | %s | %s |\n",
			escapeTableCell(fieldPath),
			escapeTableCell(typ),
			req,
			def,
			constraintText,
			escapeTableCell(prop.Description),
		)

		if len(prop.Properties) > 0 && depth+1 < maxDepth {
			writeJSONSchemaRows(b, fieldPath, prop, depth+1, maxDepth, seen)
		} else if prop.Items != nil && depth+1 < maxDepth {
			itemPath := fieldPath + "[]"
			if len(prop.Items.Properties) > 0 {
				writeJSONSchemaRows(b, itemPath, prop.Items, depth+1, maxDepth, seen)
			} else if itemConstraints := formatJSONSchemaConstraints(prop.Items); itemConstraints != "--" || prop.Items.Description != "" {
				fmt.Fprintf(b, "| `%s` | `%s` | -- | %s | %s | %s |\n",
					escapeTableCell(itemPath),
					escapeTableCell(schemaTypeLabel(prop.Items)),
					schemaDefaultLabel(prop.Items),
					itemConstraints,
					escapeTableCell(prop.Items.Description),
				)
			}
		}
	}
}

func schemaTypeLabel(prop *jsonschema.Schema) string {
	typ := prop.Type
	if typ == "" && len(prop.Types) > 0 {
		typ = strings.Join(prop.Types, "|")
	}
	if typ == "" {
		typ = "any"
	}
	return typ
}

func schemaDefaultLabel(prop *jsonschema.Schema) string {
	if prop.Default == nil {
		return "--"
	}
	var v any
	if err := json.Unmarshal(prop.Default, &v); err == nil {
		return "`" + escapeTableCell(fmt.Sprintf("%v", v)) + "`"
	}
	return "--"
}

func formatJSONSchemaConstraints(prop *jsonschema.Schema) string {
	var constraints []string
	if len(prop.Enum) > 0 {
		vals := make([]string, len(prop.Enum))
		for i, ev := range prop.Enum {
			vals[i] = fmt.Sprintf("%v", ev)
		}
		constraints = append(constraints, "enum: "+strings.Join(vals, ", "))
	}
	if prop.MinLength != nil || prop.MaxLength != nil {
		switch {
		case prop.MinLength != nil && prop.MaxLength != nil:
			constraints = append(constraints, fmt.Sprintf("len: %d..%d", *prop.MinLength, *prop.MaxLength))
		case prop.MinLength != nil:
			constraints = append(constraints, fmt.Sprintf("minLen: %d", *prop.MinLength))
		default:
			constraints = append(constraints, fmt.Sprintf("maxLen: %d", *prop.MaxLength))
		}
	}
	if prop.Minimum != nil || prop.Maximum != nil {
		switch {
		case prop.Minimum != nil && prop.Maximum != nil:
			constraints = append(constraints, fmt.Sprintf("range: %v..%v", *prop.Minimum, *prop.Maximum))
		case prop.Minimum != nil:
			constraints = append(constraints, fmt.Sprintf("min: %v", *prop.Minimum))
		default:
			constraints = append(constraints, fmt.Sprintf("max: %v", *prop.Maximum))
		}
	}
	if prop.MinItems != nil || prop.MaxItems != nil {
		switch {
		case prop.MinItems != nil && prop.MaxItems != nil:
			constraints = append(constraints, fmt.Sprintf("items: %d..%d", *prop.MinItems, *prop.MaxItems))
		case prop.MinItems != nil:
			constraints = append(constraints, fmt.Sprintf("minItems: %d", *prop.MinItems))
		default:
			constraints = append(constraints, fmt.Sprintf("maxItems: %d", *prop.MaxItems))
		}
	}
	if prop.Format != "" {
		constraints = append(constraints, "format: "+prop.Format)
	}
	if prop.Pattern != "" {
		constraints = append(constraints, "pattern: `"+prop.Pattern+"`")
	}
	if len(constraints) == 0 {
		return "--"
	}
	return escapeTableCell(strings.Join(constraints, "; "))
}

func buildSafeProviderCLIExamples(desc *provider.Descriptor) []string {
	if desc == nil || desc.Schema == nil || len(desc.Schema.Properties) == 0 {
		return nil
	}

	requiredSet := make(map[string]bool, len(desc.Schema.Required))
	for _, r := range desc.Schema.Required {
		requiredSet[r] = true
	}
	var reqNames []string
	for name := range desc.Schema.Properties {
		if requiredSet[name] {
			reqNames = append(reqNames, name)
		}
	}
	sort.Strings(reqNames)

	canInlineQuote := true
	inputFlags := make([]string, 0, len(reqNames))
	for _, name := range reqNames {
		ph := detail.SchemaPlaceholder(name, desc.Schema.Properties[name])
		arg := fmt.Sprintf("%s=%s", name, ph)
		if needsShellQuotes(arg) {
			if strings.ContainsRune(arg, '\'') {
				canInlineQuote = false
				break
			}
			arg = "'" + arg + "'"
		}
		inputFlags = append(inputFlags, arg)
	}

	bin := settings.CliBinaryName
	var cmds []string
	if canInlineQuote {
		baseCmd := fmt.Sprintf("%s run provider %s", bin, desc.Name)
		if len(inputFlags) > 0 {
			baseCmd += " " + strings.Join(inputFlags, " ")
		}
		cmds = append(cmds, baseCmd)
		if len(desc.Capabilities) > 1 {
			for _, cp := range desc.Capabilities[1:] {
				cmds = append(cmds, fmt.Sprintf("%s --capability %s", baseCmd, cp))
			}
		}
	}
	cmds = append(cmds, fmt.Sprintf("%s run provider %s '@inputs.yaml'", bin, desc.Name))
	if !canInlineQuote && len(desc.Capabilities) > 1 {
		for _, cp := range desc.Capabilities[1:] {
			cmds = append(cmds, fmt.Sprintf("%s run provider %s '@inputs.yaml' --capability %s", bin, desc.Name, cp))
		}
	}
	return cmds
}

func needsShellQuotes(s string) bool {
	return strings.ContainsAny(s, " \t\n()[]{};|&<>'\"$`*?!")
}
