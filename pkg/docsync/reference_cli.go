// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package docsync

import (
	"fmt"
	"sort"
	"strings"

	"github.com/oakwood-commons/scafctl/pkg/cmd/scafctl"
	"github.com/oakwood-commons/scafctl/pkg/cmdinfo"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

var deprecatedRootAliasSet = map[string]bool{
	"build":    true,
	"diagnose": true,
}

func renderCLIReference() (string, error) {
	streams, _, _ := terminal.NewTestIOStreams()
	rootCmd, cleanup := scafctl.Root(&scafctl.RootOptions{
		IOStreams: streams,
		ExitFunc:  func(int) {},
	})
	defer cleanup()

	rootCmd.InitDefaultHelpCmd()
	rootCmd.InitDefaultCompletionCmd()

	var b strings.Builder
	b.WriteString(renderFrontmatter("CLI Command Reference", 12))
	b.WriteString("# CLI Command Reference\n\n")
	b.WriteString("Complete command tree, flags, and usage examples generated directly from the `scafctl` Cobra command registry.\n\n")
	b.WriteString("For interactive discovery in your terminal, run `scafctl explore` or pass `--help` to any command.\n\n")

	// Global options from root PersistentFlags.
	b.WriteString("## Global Options\n\n")
	b.WriteString("These flags apply to every `scafctl` command (also inspectable via `scafctl options`).\n\n")
	writeFlagTable(&b, rootCmd.PersistentFlags())

	// Command groups overview.
	if groups := rootCmd.Groups(); len(groups) > 0 {
		b.WriteString("## Command Groups\n\n")
		b.WriteString("| Group ID | Title |\n")
		b.WriteString("|----------|-------|\n")
		for _, g := range groups {
			fmt.Fprintf(&b, "| `%s` | %s |\n", escapeTableCell(g.ID), escapeTableCell(g.Title))
		}
		b.WriteString("\n")
	}

	var cmds []*cobra.Command
	collectVisibleCommands(rootCmd, &cmds)
	sort.Slice(cmds, func(i, j int) bool {
		return cmds[i].CommandPath() < cmds[j].CommandPath()
	})

	// Command index table.
	b.WriteString("## Command Index\n\n")
	b.WriteString("| Command | Group | Description |\n")
	b.WriteString("|---------|-------|-------------|\n")
	for _, cmd := range cmds {
		cmdPath := cmd.CommandPath()
		group := effectiveCommandGroup(cmd)
		if group == "" {
			group = "--"
		}
		fmt.Fprintf(&b, "| [%s](#%s) | %s | %s |\n",
			"`"+cmdPath+"`",
			markdownAnchor(cmdPath),
			escapeTableCell(group),
			escapeTableCell(cmd.Short),
		)
	}
	b.WriteString("\n")

	// Per-command details.
	b.WriteString("## Commands\n\n")
	for _, cmd := range cmds {
		writeCommandSection(&b, cmd)
	}

	return b.String(), nil
}

func collectVisibleCommands(cmd *cobra.Command, out *[]*cobra.Command) {
	if cmd == nil || isHiddenOrDeprecatedCommand(cmd) {
		return
	}
	*out = append(*out, cmd)

	children := append([]*cobra.Command(nil), cmd.Commands()...)
	sort.Slice(children, func(i, j int) bool {
		return children[i].Name() < children[j].Name()
	})
	for _, child := range children {
		if strings.HasPrefix(child.Name(), "__complete") {
			continue
		}
		collectVisibleCommands(child, out)
	}
}

func isHiddenOrDeprecatedCommand(cmd *cobra.Command) bool {
	if cmd.Hidden || cmd.Deprecated != "" {
		return true
	}
	if cmd.Annotations != nil && cmd.Annotations[cmdinfo.DeprecationAnnotationKey] != "" {
		return true
	}
	return false
}

func effectiveCommandGroup(cmd *cobra.Command) string {
	for cur := cmd; cur != nil; cur = cur.Parent() {
		if cur.GroupID != "" {
			return cur.GroupID
		}
	}
	return ""
}

func writeCommandSection(b *strings.Builder, cmd *cobra.Command) {
	cmdPath := cmd.CommandPath()
	fmt.Fprintf(b, "### `%s`\n\n", cmdPath)

	if cmd.Short != "" {
		b.WriteString(asciiSanitize(strings.TrimSpace(cmd.Short)) + "\n\n")
	}

	if long := sanitizeCommandLong(cmd.Long); long != "" {
		b.WriteString(renderProseWithCodeBlocks(long))
		b.WriteString("\n")
	}

	fmt.Fprintf(b, "**Usage:**\n\n")
	b.WriteString(renderCodeBlock("text", cmd.UseLine()))
	b.WriteString("\n")

	if aliases := visibleCommandAliases(cmd); len(aliases) > 0 {
		fmt.Fprintf(b, "**Aliases:** %s\n\n", joinInlineCode(aliases))
	}

	var childLinks []string
	children := append([]*cobra.Command(nil), cmd.Commands()...)
	sort.Slice(children, func(i, j int) bool {
		return children[i].Name() < children[j].Name()
	})
	for _, child := range children {
		if isHiddenOrDeprecatedCommand(child) || strings.HasPrefix(child.Name(), "__complete") {
			continue
		}
		childPath := child.CommandPath()
		childLinks = append(childLinks, fmt.Sprintf("[`%s`](#%s)", child.Name(), markdownAnchor(childPath)))
	}
	if len(childLinks) > 0 {
		fmt.Fprintf(b, "**Subcommands:** %s\n\n", strings.Join(childLinks, ", "))
	}

	localFlags := cmd.NonInheritedFlags()
	if hasVisibleFlags(localFlags) {
		b.WriteString("**Flags:**\n\n")
		writeFlagTable(b, localFlags)
	}

	if ex := sanitizeCommandExamples(cmd.Example); ex != "" {
		b.WriteString("**Examples:**\n\n")
		b.WriteString(renderCodeBlock("shell", ex))
		b.WriteString("\n")
	}
}

func visibleCommandAliases(cmd *cobra.Command) []string {
	var out []string
	isRootChild := cmd.Parent() != nil && cmd.Parent().Parent() == nil
	for _, alias := range cmd.Aliases {
		if isRootChild && deprecatedRootAliasSet[alias] {
			continue
		}
		out = append(out, alias)
	}
	sort.Strings(out)
	return out
}

func hasVisibleFlags(fs *pflag.FlagSet) bool {
	if fs == nil {
		return false
	}
	found := false
	fs.VisitAll(func(f *pflag.Flag) {
		if !f.Hidden && f.Deprecated == "" {
			found = true
		}
	})
	return found
}

func writeFlagTable(b *strings.Builder, fs *pflag.FlagSet) {
	if !hasVisibleFlags(fs) {
		return
	}
	var flags []*pflag.Flag
	fs.VisitAll(func(f *pflag.Flag) {
		if !f.Hidden && f.Deprecated == "" {
			flags = append(flags, f)
		}
	})
	sort.Slice(flags, func(i, j int) bool {
		return flags[i].Name < flags[j].Name
	})

	b.WriteString("| Flag | Shorthand | Type | Default | Required | Description |\n")
	b.WriteString("|------|-----------|------|---------|----------|-------------|\n")
	for _, f := range flags {
		sh := "--"
		if f.Shorthand != "" {
			sh = "`-" + f.Shorthand + "`"
		}
		def := "--"
		if f.DefValue != "" {
			def = "`" + escapeTableCell(f.DefValue) + "`"
		}
		req := "No"
		if f.Annotations != nil {
			if _, ok := f.Annotations[cobra.BashCompOneRequiredFlag]; ok {
				req = "Yes"
			}
		}
		fmt.Fprintf(b, "| `--%s` | %s | `%s` | %s | %s | %s |\n",
			f.Name,
			sh,
			escapeTableCell(f.Value.Type()),
			def,
			req,
			escapeTableCell(f.Usage),
		)
	}
	b.WriteString("\n")
}

func sanitizeCommandLong(long string) string {
	s := asciiSanitize(strings.TrimSpace(long))
	if s == "" {
		return ""
	}
	// Replace dynamic embedded rule summary blocks with a concise reference link.
	for _, marker := range []string{"VALIDATION RULES (", "LINT RULES ("} {
		if idx := strings.Index(s, marker); idx >= 0 {
			rest := s[idx:]
			exitIdx := strings.Index(rest, "\nEXIT CODES:")
			if exitIdx >= 0 {
				s = strings.TrimRight(s[:idx], "\n") +
					"\n\nSee the [Validation & Lint Rules Reference](lint-rules-reference.md) for the complete rule catalog.\n\n" +
					rest[exitIdx+1:]
			} else {
				s = strings.TrimRight(s[:idx], "\n") +
					"\n\nSee the [Validation & Lint Rules Reference](lint-rules-reference.md) for the complete rule catalog."
			}
			break
		}
	}
	return strings.TrimSpace(s)
}

func renderProseWithCodeBlocks(text string) string {
	// Wrap indented CLI help blocks safely as text fences so markdown tables or
	// angle placeholders inside Cobra Long text never collide with Goldmark rules.
	lines := strings.Split(text, "\n")
	var b strings.Builder
	var codeBuf []string
	flushCode := func() {
		if len(codeBuf) == 0 {
			return
		}
		b.WriteString("\n")
		b.WriteString(renderCodeBlock("text", strings.Join(codeBuf, "\n")))
		b.WriteString("\n")
		codeBuf = nil
	}

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		isIndented := strings.HasPrefix(line, "  ") && trimmed != ""
		if isIndented {
			codeBuf = append(codeBuf, strings.TrimPrefix(line, "  "))
			continue
		}
		if trimmed == "" && len(codeBuf) > 0 {
			codeBuf = append(codeBuf, "")
			continue
		}
		flushCode()
		if trimmed == "" {
			b.WriteString("\n")
			continue
		}
		b.WriteString(trimmed + "\n")
	}
	flushCode()
	return strings.TrimRight(b.String(), "\n") + "\n"
}

func sanitizeCommandExamples(example string) string {
	s := asciiSanitize(strings.TrimSpace(example))
	if s == "" {
		return ""
	}
	lines := strings.Split(s, "\n")
	cleaned := make([]string, 0, len(lines))
	for _, line := range lines {
		line = strings.TrimPrefix(line, "  ")
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "$ ") {
			line = strings.TrimPrefix(trimmed, "$ ")
		}
		// Keep doc-checkers happy when Cobra help examples mention repo fixtures.
		line = strings.ReplaceAll(line, "-f examples/solutions", "-f ./solutions")
		// Keep generated CLI reference examples shell-neutral across Bash and PowerShell.
		line = strings.ReplaceAll(line, "/tmp/scafctl-mcp.log", "./scafctl-mcp.log")
		if strings.HasPrefix(line, "cat template.tmpl | ") {
			line = strings.Replace(line, "cat template.tmpl | ", "echo '{{ ._.config.host }}' | ", 1)
		}
		if strings.HasPrefix(line, "SCAFCTL_MCP_AUTH_TOKEN=<secret> ") {
			cleaned = append(cleaned, "# Set SCAFCTL_MCP_AUTH_TOKEN in your environment first")
			line = strings.TrimPrefix(line, "SCAFCTL_MCP_AUTH_TOKEN=<secret> ")
		}
		cleaned = append(cleaned, line)
	}
	return strings.TrimSpace(strings.Join(cleaned, "\n"))
}
