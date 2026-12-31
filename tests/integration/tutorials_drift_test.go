// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package integration

import (
	"encoding/json"
	"fmt"
	iofs "io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/oakwood-commons/scafctl/pkg/cmd/scafctl"
	"github.com/oakwood-commons/scafctl/pkg/cmdinfo"
	"github.com/oakwood-commons/scafctl/pkg/docsync"
	"github.com/oakwood-commons/scafctl/pkg/gotmpl"
	"github.com/oakwood-commons/scafctl/pkg/paths"
	"github.com/oakwood-commons/scafctl/pkg/schema"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/soltesting"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

const (
	tutorialsSuiteTimeout      = 3 * time.Minute
	tutorialLabTestTimeout     = 2 * time.Minute
	minSyncedTutorialMarker    = 100
	minTutorialDocFiles        = 50
	minTutorialTracks          = 35
	minTutorialLabSolutions    = 10
	minValidatedDocCLICommands = 500
	testTutorialSecretKey      = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="
)

var (
	markdownHTTPLinkRe   = regexp.MustCompile(`\[[^\]]*\]\(https?://[^)\s]+\)`)
	bareHTTPURLRe        = regexp.MustCompile("https?://[^\\s)>\\]\"'`]+")
	examplesFlagRe       = regexp.MustCompile(`(?:^|[\s` + "`" + `"'(])(?:-f|--file|--tests-path|--config|--snapshot-file|--output-dir)(?:\s+|=)["']?(?:\.\.?[\\/])*examples[\\/]`)
	scafctlExamplesArgRe = regexp.MustCompile(`(?:^|[\s` + "`" + `"'($>;|&])(?:\.[\\/]|(?:\.[\\/])?dist[\\/])?scafctl(?:\.exe)?\s+(?:run|validate|test|render|diff|build|lint|inspect|package|catalog|eval|refactor|get|-[a-zA-Z]|--[a-zA-Z])\S*.*?(?:[\s="'])(?:\.\.?[\\/])*examples[\\/]`)
	scafctlCmdStartRe    = regexp.MustCompile(`(?:^|[\s` + "`" + `"'($>;|&])(?:\.[\\/]|(?:\.[\\/])?dist[\\/])?scafctl(?:\.exe)?\b`)
	examplesRelTokenRe   = regexp.MustCompile(`(?:^|[\s="'])(?:\.\.?[\\/])*examples[\\/]`)
	inlineCodeSpanRe     = regexp.MustCompile("`+([^`]+)`+")
	fenceOpenRe          = regexp.MustCompile("^([ \\t]*)(?:(`{3,})([^`]*)|(~{3,})(.*))$")
	pathOnlySpanRe       = regexp.MustCompile(`^["']?(?:\.\.?[\\/])*examples[\\/]`)
	kindSolutionLineRe   = regexp.MustCompile(`(?m)^kind:\s*Solution\s*(?:#.*)?$`)
	staleTutorialRefRe   = regexp.MustCompile(`\b(?:(?:run|get)\s+solution|catalog\s+(?:inspect|pull|push|save)|(?:extract|diff)\s+bundle)\s+tutorials\b`)
)

type unbundledExamplesRef struct {
	File string
	Line int
	Text string
}

// isolatedTutorialTestEnv builds an isolated subprocess environment with per-test
// HOME, USERPROFILE, and XDG data/config/state directories plus a 32-byte
// Base64 SCAFCTL_SECRET_KEY fallback, while preserving paths.CacheHome() as
// XDG_CACHE_HOME so cached plugins remain available.
func isolatedTutorialTestEnv(t *testing.T) map[string]string {
	t.Helper()

	tmpHome := t.TempDir()
	xdgData := filepath.Join(tmpHome, "xdg-data")
	xdgConfig := filepath.Join(tmpHome, "xdg-config")
	xdgState := filepath.Join(tmpHome, "xdg-state")
	for _, dir := range []string{xdgData, xdgConfig, xdgState} {
		require.NoError(t, os.MkdirAll(dir, 0o700))
	}

	env := map[string]string{
		"HOME":                           tmpHome,
		"USERPROFILE":                    tmpHome,
		"XDG_DATA_HOME":                  xdgData,
		"XDG_CONFIG_HOME":                xdgConfig,
		"XDG_STATE_HOME":                 xdgState,
		"SCAFCTL_SECRET_KEY":             testTutorialSecretKey,
		"SCAFCTL_REQUIRE_SECURE_KEYRING": "false",
	}
	if cacheHome := paths.CacheHome(); filepath.IsAbs(cacheHome) {
		env["XDG_CACHE_HOME"] = cacheHome
	}
	return env
}

// findUnbundledExamplesCLIRefs scans markdown content for CLI invocations that
// reference unbundled checkout-relative examples/... paths while allowing
// GitHub HTTPS URLs, embedded "scafctl get examples", and contributor prose.
func findUnbundledExamplesCLIRefs(docPath, content string) []unbundledExamplesRef {
	normalized := strings.ReplaceAll(content, "\r\n", "\n")
	lines := strings.Split(normalized, "\n")

	var refs []unbundledExamplesRef
	var fenceChar byte
	var fenceLen int
	continuedCmd := false

	for idx, line := range lines {
		lineNum := idx + 1
		trimmed := strings.TrimSpace(line)

		if fenceChar != 0 {
			if isClosingMarkdownFence(trimmed, fenceChar, fenceLen) {
				fenceChar = 0
				fenceLen = 0
				continuedCmd = false
				continue
			}

			sanitized := sanitizeTutorialURLs(line)
			segs := splitShellSegments(sanitized)
			matched := matchesScafctlExamplesSegs(segs) ||
				(continuedCmd && len(segs) > 0 && (examplesFlagRe.MatchString(segs[0]) || examplesRelTokenRe.MatchString(segs[0])))
			if matched {
				refs = append(refs, unbundledExamplesRef{
					File: docPath,
					Line: lineNum,
					Text: trimmed,
				})
			}

			rtrimmed := strings.TrimRight(line, " \t")
			isContinuation := strings.HasSuffix(rtrimmed, "\\") ||
				(strings.HasSuffix(rtrimmed, "`") && !strings.HasSuffix(rtrimmed, "``"))
			if isContinuation {
				if len(segs) == 1 {
					continuedCmd = continuedCmd || scafctlCmdStartRe.MatchString(segs[0])
				} else {
					continuedCmd = scafctlCmdStartRe.MatchString(segs[len(segs)-1])
				}
			} else {
				continuedCmd = false
			}
			continue
		}

		if m := fenceOpenRe.FindStringSubmatch(line); m != nil {
			delim := m[2]
			if delim == "" {
				delim = m[4]
			}
			fenceChar = delim[0]
			fenceLen = len(delim)
			continuedCmd = false
			continue
		}

		sanitized := sanitizeTutorialURLs(line)
		matched := false
		for _, span := range inlineCodeSpanRe.FindAllStringSubmatch(sanitized, -1) {
			if matchesScafctlExamplesCmd(span[1]) {
				matched = true
				break
			}
		}
		if !matched {
			unwrapped := inlineCodeSpanRe.ReplaceAllStringFunc(sanitized, func(m string) string {
				sub := inlineCodeSpanRe.FindStringSubmatch(m)
				inner := strings.TrimSpace(sub[1])
				if inner == "" {
					return " "
				}
				if !scafctlCmdStartRe.MatchString(inner) &&
					!strings.HasPrefix(inner, "-") &&
					!pathOnlySpanRe.MatchString(inner) &&
					(examplesFlagRe.MatchString(inner) || examplesRelTokenRe.MatchString(inner)) {
					return " "
				}
				return " " + inner + " "
			})
			matched = matchesScafctlExamplesCmd(unwrapped)
		}
		if matched {
			refs = append(refs, unbundledExamplesRef{
				File: docPath,
				Line: lineNum,
				Text: trimmed,
			})
		}
	}

	return refs
}

func matchesScafctlExamplesCmd(s string) bool {
	return matchesScafctlExamplesSegs(splitShellSegments(s))
}

func matchesScafctlExamplesSegs(segs []string) bool {
	for _, seg := range segs {
		if (scafctlCmdStartRe.MatchString(seg) && examplesFlagRe.MatchString(seg)) ||
			scafctlExamplesArgRe.MatchString(seg) {
			return true
		}
	}
	return false
}

func splitShellSegments(s string) []string {
	var segs []string
	var cur strings.Builder
	var quote byte
	escaped := false

	for i := 0; i < len(s); i++ {
		ch := s[i]
		if escaped {
			cur.WriteByte(ch)
			escaped = false
			continue
		}
		if ch == '\\' && quote != '\'' {
			cur.WriteByte(ch)
			escaped = true
			continue
		}
		if quote != 0 {
			cur.WriteByte(ch)
			if ch == quote {
				quote = 0
			}
			continue
		}
		if ch == '"' || (ch == '\'' && (i == 0 || !isWordChar(s[i-1]))) {
			quote = ch
			cur.WriteByte(ch)
			continue
		}
		if ch == ';' || ch == '|' {
			segs = append(segs, cur.String())
			cur.Reset()
			if ch == '|' && i+1 < len(s) && s[i+1] == '|' {
				i++
			}
			continue
		}
		if ch == '&' && i+1 < len(s) && s[i+1] == '&' {
			segs = append(segs, cur.String())
			cur.Reset()
			i++
			continue
		}
		cur.WriteByte(ch)
	}
	segs = append(segs, cur.String())
	return segs
}

func isWordChar(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

func sanitizeTutorialURLs(line string) string {
	s := markdownHTTPLinkRe.ReplaceAllString(line, " ")
	return bareHTTPURLRe.ReplaceAllString(s, " ")
}

func isClosingMarkdownFence(trimmed string, fenceChar byte, minLen int) bool {
	if len(trimmed) < minLen {
		return false
	}
	for i := range len(trimmed) {
		if trimmed[i] != fenceChar {
			return false
		}
	}
	return true
}

func listUserFacingDocFiles(rootFS iofs.FS) ([]string, error) {
	var docFiles []string
	err := iofs.WalkDir(rootFS, "docs", func(path string, d iofs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if path == "docs/contributing" || strings.HasPrefix(d.Name(), ".") {
				return iofs.SkipDir
			}
			return nil
		}
		if strings.EqualFold(filepath.Ext(d.Name()), ".md") {
			docFiles = append(docFiles, path)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(docFiles)
	return docFiles, nil
}

func checkDocsNoUnbundledExamplesCLI(t *testing.T, projectRoot string) {
	t.Helper()

	root, err := os.OpenRoot(projectRoot)
	require.NoError(t, err)
	t.Cleanup(func() { _ = root.Close() })

	docFiles, err := listUserFacingDocFiles(root.FS())
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(docFiles), minTutorialDocFiles, "expected user-facing markdown files under docs/")

	var allRefs []string
	for _, relPath := range docFiles {
		raw, readErr := root.ReadFile(relPath)
		require.NoError(t, readErr)
		for _, ref := range findUnbundledExamplesCLIRefs(relPath, string(raw)) {
			allRefs = append(allRefs, fmt.Sprintf("%s:%d: %s", ref.File, ref.Line, ref.Text))
		}
	}
	assert.Empty(t, allRefs, "user-facing docs/*.md must not invoke scafctl CLI commands against unbundled checkout-relative examples/... paths:\n%s", strings.Join(allRefs, "\n"))
}

var (
	posixHeredocRe  = regexp.MustCompile(`<<-?\s*['"]?([A-Za-z_][A-Za-z0-9_]*)['"]?`)
	envAssignmentRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)
	psAssignPrefix  = regexp.MustCompile(`^\$[A-Za-z_][A-Za-z0-9_]*=`)
)

type cliFlagSpec struct {
	name       string
	shorthand  string
	deprecated string
	takesValue bool
}

type cliCommandNode struct {
	path               string
	flags              map[string]cliFlagSpec
	shorthands         map[string]cliFlagSpec
	children           map[string]*cliCommandNode
	deprecatedChildren map[string]string
	acceptsPositional  bool
}

type cliGrammarIndex struct {
	root *cliCommandNode
}

type cliGrammarViolation struct {
	File    string
	Line    int
	Command string
	Reason  string
}

type extractedCLICommand struct {
	Line                   int
	Raw                    string
	IsPowerShell           bool
	Inline                 bool
	AllowHistoricalAliases bool
}

// legacyRootAliases lists top-level command aliases retained in Cobra for
// backward compatibility that documentation must no longer teach as primary
// commands.
var legacyRootAliases = map[string]string{
	"build":    "use 'scafctl package' instead",
	"diagnose": "use 'scafctl doctor' instead",
}

func buildCLIGrammarIndex(t *testing.T) *cliGrammarIndex {
	t.Helper()

	streams, _, _ := terminal.NewTestIOStreams()
	rootCmd, cleanup := scafctl.Root(&scafctl.RootOptions{
		IOStreams: streams,
		ExitFunc:  func(int) {},
	})
	defer cleanup()

	rootCmd.InitDefaultHelpCmd()
	rootCmd.InitDefaultCompletionCmd()

	return &cliGrammarIndex{
		root: buildCLICommandNode(rootCmd, true),
	}
}

func buildCLICommandNode(cmd *cobra.Command, isRoot bool) *cliCommandNode {
	cmd.InitDefaultHelpFlag()

	node := &cliCommandNode{
		path:               cmd.CommandPath(),
		flags:              make(map[string]cliFlagSpec),
		shorthands:         make(map[string]cliFlagSpec),
		children:           make(map[string]*cliCommandNode),
		deprecatedChildren: make(map[string]string),
	}

	cmd.Flags().VisitAll(func(f *pflag.Flag) {
		spec := cliFlagSpec{
			name:       f.Name,
			shorthand:  f.Shorthand,
			deprecated: f.Deprecated,
			takesValue: f.NoOptDefVal == "",
		}
		node.flags[f.Name] = spec
		if f.Shorthand != "" {
			node.shorthands[f.Shorthand] = spec
		}
	})

	if isRoot {
		node.acceptsPositional = false
	} else if cmd.Args != nil {
		for n := 1; n <= 4; n++ {
			probe := make([]string, n)
			for i := range probe {
				probe[i] = "probe"
			}
			if cmd.Args(cmd, probe) == nil {
				node.acceptsPositional = true
				break
			}
		}
	} else {
		node.acceptsPositional = cmd.Run != nil || cmd.RunE != nil
	}

	for _, child := range cmd.Commands() {
		name := child.Name()
		if strings.HasPrefix(name, "__complete") {
			continue
		}
		depReason := child.Deprecated
		if depReason == "" {
			depReason = child.Annotations[cmdinfo.DeprecationAnnotationKey]
		}
		if child.Hidden || depReason != "" {
			if depReason == "" {
				depReason = "command is hidden/deprecated"
			}
			node.deprecatedChildren[name] = depReason
			for _, alias := range child.Aliases {
				node.deprecatedChildren[alias] = depReason
			}
			continue
		}

		childNode := buildCLICommandNode(child, false)
		node.children[name] = childNode
		for _, alias := range child.Aliases {
			if isRoot {
				if legacyReason, blocked := legacyRootAliases[alias]; blocked {
					node.deprecatedChildren[alias] = legacyReason
					continue
				}
			}
			node.children[alias] = childNode
		}
	}

	return node
}

func checkMarkdownCLIGrammar(docPath, content string, idx *cliGrammarIndex) (int, []cliGrammarViolation) {
	cmds := extractMarkdownCLICommands(content)
	var violations []cliGrammarViolation
	checked := 0

	for _, cmd := range cmds {
		for _, seg := range expandAndSplitCLISegments(cmd.Raw, cmd.IsPowerShell, cmd.Inline) {
			tokens := tokenizeShellSegment(seg, cmd.IsPowerShell)
			tokens = stripLeadingShellWrappers(tokens, cmd.IsPowerShell)
			if len(tokens) == 0 || !isScafctlBinaryToken(tokens[0]) {
				continue
			}
			checked++
			if reason := validateCLIInvocation(idx, tokens[1:], cmd.Inline); reason != "" {
				if cmd.AllowHistoricalAliases && strings.HasPrefix(reason, "deprecated/hidden command ") {
					continue
				}
				violations = append(violations, cliGrammarViolation{
					File:    docPath,
					Line:    cmd.Line,
					Command: strings.TrimSpace(seg),
					Reason:  reason,
				})
			}
		}
	}

	return checked, violations
}

func extractMarkdownCLICommands(content string) []extractedCLICommand {
	normalized := strings.ReplaceAll(content, "\r\n", "\n")
	lines := strings.Split(normalized, "\n")

	var out []extractedCLICommand
	var fenceChar byte
	var fenceLen int
	var fenceBQDepth int
	var fenceLang string
	var fenceLines []string
	var fenceStartLines []int

	var proseLines []string
	var proseLineNums []int
	flushProse := func() {
		if len(proseLines) == 0 {
			return
		}
		out = append(out, extractProseInlineCommands(proseLines, proseLineNums)...)
		proseLines = nil
		proseLineNums = nil
	}

	for i, line := range lines {
		lineNum := i + 1
		if fenceChar != 0 {
			bqDepth, rest := stripBlockquotePrefix(line)
			trimmedRest := strings.TrimSpace(rest)
			if bqDepth < fenceBQDepth {
				out = append(out, extractFenceCommands(fenceLang, fenceLines, fenceStartLines)...)
				fenceChar = 0
				fenceLen = 0
				fenceBQDepth = 0
				fenceLang = ""
				fenceLines = nil
				fenceStartLines = nil
			} else if isClosingMarkdownFence(trimmedRest, fenceChar, fenceLen) {
				out = append(out, extractFenceCommands(fenceLang, fenceLines, fenceStartLines)...)
				fenceChar = 0
				fenceLen = 0
				fenceBQDepth = 0
				fenceLang = ""
				fenceLines = nil
				fenceStartLines = nil
				continue
			} else {
				fenceLines = append(fenceLines, rest)
				fenceStartLines = append(fenceStartLines, lineNum)
				continue
			}
		}

		bqDepth, rest := stripBlockquotePrefix(line)
		if m := fenceOpenRe.FindStringSubmatch(rest); m != nil {
			flushProse()
			delim := m[2]
			info := m[3]
			if delim == "" {
				delim = m[4]
				info = m[5]
			}
			fenceChar = delim[0]
			fenceLen = len(delim)
			fenceBQDepth = bqDepth
			fenceLang = strings.ToLower(strings.TrimSpace(info))
			if fields := strings.Fields(fenceLang); len(fields) > 0 {
				fenceLang = fields[0]
			}
			continue
		}

		trimmedRest := strings.TrimSpace(rest)
		if trimmedRest == "" {
			flushProse()
			continue
		}
		if isProseBlockBoundary(trimmedRest) {
			flushProse()
		}
		proseLines = append(proseLines, rest)
		proseLineNums = append(proseLineNums, lineNum)
		if strings.HasPrefix(trimmedRest, "|") {
			flushProse()
		}
	}

	if fenceChar != 0 {
		out = append(out, extractFenceCommands(fenceLang, fenceLines, fenceStartLines)...)
	}
	flushProse()

	return out
}

func stripBlockquotePrefix(line string) (int, string) {
	depth := 0
	rest := line
	for {
		trimmed := strings.TrimLeft(rest, " \t")
		if len(rest)-len(trimmed) > 3 || !strings.HasPrefix(trimmed, ">") {
			return depth, rest
		}
		depth++
		rest = strings.TrimPrefix(trimmed[1:], " ")
	}
}

func isProseBlockBoundary(trimmed string) bool {
	if strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, "|") ||
		strings.HasPrefix(trimmed, "- ") || strings.HasPrefix(trimmed, "* ") {
		return true
	}
	for i := 0; i < len(trimmed); i++ {
		if trimmed[i] >= '0' && trimmed[i] <= '9' {
			continue
		}
		return i > 0 && (trimmed[i] == '.' || trimmed[i] == ')') && i+1 < len(trimmed) && trimmed[i+1] == ' '
	}
	return false
}

func isShellFenceLang(lang string) (ok, isPowerShell bool) {
	switch lang {
	case "bash", "sh", "shell", "zsh", "console":
		return true, false
	case "powershell", "pwsh":
		return true, true
	default:
		return false, false
	}
}

func extractFenceCommands(lang string, lines []string, lineNums []int) []extractedCLICommand {
	ok, isPS := isShellFenceLang(lang)
	if !ok {
		return nil
	}

	var out []extractedCLICommand
	var buf strings.Builder
	bufLine := 0
	heredocDelim := ""
	psHereDelim := ""

	flush := func() {
		if buf.Len() > 0 {
			out = append(out, extractedCLICommand{
				Line:         bufLine,
				Raw:          buf.String(),
				IsPowerShell: isPS,
				Inline:       false,
			})
			buf.Reset()
			bufLine = 0
		}
	}

	for idx, rawLine := range lines {
		lineNum := lineNums[idx]
		trimmed := strings.TrimSpace(rawLine)

		if heredocDelim != "" {
			if trimmed == heredocDelim {
				heredocDelim = ""
			}
			continue
		}
		if psHereDelim != "" {
			if trimmed == psHereDelim {
				psHereDelim = ""
			}
			continue
		}

		noComment := stripUnquotedShellComment(rawLine, isPS)
		if strings.TrimSpace(noComment) == "" {
			flush()
			continue
		}

		if isPS {
			if strings.HasSuffix(strings.TrimRight(noComment, " \t"), "@'") {
				psHereDelim = "'@"
			} else if strings.HasSuffix(strings.TrimRight(noComment, " \t"), `@"`) {
				psHereDelim = `"@`
			}
		} else if buf.Len() == 0 {
			if m := posixHeredocRe.FindStringSubmatch(noComment); m != nil {
				heredocDelim = m[1]
			}
		}

		rtrimmed := strings.TrimRight(noComment, " \t")
		continued := false
		if isPS {
			if strings.HasSuffix(rtrimmed, "`") && !strings.HasSuffix(rtrimmed, "``") {
				continued = true
				rtrimmed = strings.TrimSuffix(rtrimmed, "`")
			}
		} else if hasTrailingContinuationBackslash(rtrimmed) {
			continued = true
			rtrimmed = rtrimmed[:len(rtrimmed)-1]
		}

		if buf.Len() == 0 {
			bufLine = lineNum
		} else {
			buf.WriteByte(' ')
		}
		buf.WriteString(strings.TrimSpace(rtrimmed))

		if !continued {
			flush()
		}
	}
	flush()

	return out
}

func hasTrailingContinuationBackslash(s string) bool {
	bs := 0
	for i := len(s) - 1; i >= 0 && s[i] == '\\'; i-- {
		bs++
	}
	return bs%2 == 1
}

func stripUnquotedShellComment(line string, isPowerShell bool) string {
	var quote byte
	escaped := false

	for i := 0; i < len(line); i++ {
		ch := line[i]
		if escaped {
			escaped = false
			continue
		}
		if !isPowerShell && ch == '\\' && quote != '\'' {
			escaped = true
			continue
		}
		if isPowerShell && ch == '`' && quote != '\'' {
			escaped = true
			continue
		}
		if quote != 0 {
			if ch == quote {
				quote = 0
			}
			continue
		}
		if ch == '\'' || ch == '"' {
			quote = ch
			continue
		}
		if ch == '#' && (i == 0 || line[i-1] == ' ' || line[i-1] == '\t') {
			return line[:i]
		}
	}
	return line
}

func extractProseInlineCommands(lines []string, lineNums []int) []extractedCLICommand {
	var joined strings.Builder
	offsetLine := make([]int, 0, len(lines)*40)
	for i, l := range lines {
		if i > 0 {
			joined.WriteByte('\n')
			offsetLine = append(offsetLine, lineNums[i-1])
		}
		for range len(l) {
			offsetLine = append(offsetLine, lineNums[i])
		}
		joined.WriteString(l)
	}

	text := joined.String()
	historicalAlias := isHistoricalAliasProse(text)

	isTableRow := len(lines) == 1 && strings.HasPrefix(strings.TrimSpace(lines[0]), "|")
	var out []extractedCLICommand
	for _, loc := range inlineCodeSpanRe.FindAllStringSubmatchIndex(text, -1) {
		rawSpan := text[loc[2]:loc[3]]
		span := strings.ReplaceAll(rawSpan, "\n", " ")
		if isTableRow {
			span = strings.ReplaceAll(span, `\|`, "|")
		}
		if !strings.Contains(span, "scafctl") {
			continue
		}
		lineNum := lineNums[0]
		if loc[2] < len(offsetLine) {
			lineNum = offsetLine[loc[2]]
		}
		out = append(out, extractedCLICommand{
			Line:                   lineNum,
			Raw:                    span,
			IsPowerShell:           false,
			Inline:                 true,
			AllowHistoricalAliases: historicalAlias,
		})
	}
	return out
}

func isHistoricalAliasProse(text string) bool {
	lower := strings.ToLower(text)
	for _, marker := range []string{
		"deprecated alias",
		"deprecated aliases",
		"removed alias",
		"removed aliases",
		"historical alias",
		"historical aliases",
		"hidden forwarding command",
		"hidden forwarding commands",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

func expandAndSplitCLISegments(raw string, isPowerShell, inline bool) []string {
	var queue []string
	queue = append(queue, raw)
	var segments []string

	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]

		queue = append(queue, extractCommandSubstitutions(cur, isPowerShell)...)

		segments = append(segments, splitCLISegments(cur, isPowerShell, inline)...)
	}
	return segments
}

func extractCommandSubstitutions(s string, isPowerShell bool) []string {
	var subs []string
	var quote byte
	escaped := false

	for i := 0; i < len(s); i++ {
		ch := s[i]
		if escaped {
			escaped = false
			continue
		}
		if !isPowerShell && ch == '\\' && quote != '\'' {
			escaped = true
			continue
		}
		if isPowerShell && ch == '`' && quote != '\'' {
			escaped = true
			continue
		}
		if ch == '\'' && quote != '"' {
			if quote == '\'' {
				quote = 0
			} else {
				quote = '\''
			}
			continue
		}
		if ch == '"' && quote != '\'' {
			if quote == '"' {
				quote = 0
			} else {
				quote = '"'
			}
			continue
		}
		if quote == '\'' {
			continue
		}
		if ch == '$' && i+1 < len(s) && s[i+1] == '(' {
			start := i + 2
			depth := 1
			var innerQuote byte
			innerEsc := false
			j := start
			for j < len(s) && depth > 0 {
				c := s[j]
				if innerEsc {
					innerEsc = false
					j++
					continue
				}
				if !isPowerShell && c == '\\' && innerQuote != '\'' {
					innerEsc = true
					j++
					continue
				}
				if isPowerShell && c == '`' && innerQuote != '\'' {
					innerEsc = true
					j++
					continue
				}
				if c == '\'' && innerQuote != '"' {
					if innerQuote == '\'' {
						innerQuote = 0
					} else {
						innerQuote = '\''
					}
					j++
					continue
				}
				if c == '"' && innerQuote != '\'' {
					if innerQuote == '"' {
						innerQuote = 0
					} else {
						innerQuote = '"'
					}
					j++
					continue
				}
				if innerQuote == 0 {
					switch c {
					case '(':
						depth++
					case ')':
						depth--
					}
				}
				j++
			}
			if depth == 0 && j-1 > start {
				subs = append(subs, s[start:j-1])
			}
		}
	}
	return subs
}

func splitCLISegments(s string, isPowerShell, inline bool) []string {
	var segs []string
	var cur strings.Builder
	var quote byte
	var subStack []byte
	escaped := false

	for i := 0; i < len(s); i++ {
		ch := s[i]
		if escaped {
			cur.WriteByte(ch)
			escaped = false
			continue
		}
		if !isPowerShell && ch == '\\' && quote != '\'' {
			cur.WriteByte(ch)
			escaped = true
			continue
		}
		if isPowerShell && ch == '`' && quote != '\'' {
			cur.WriteByte(ch)
			escaped = true
			continue
		}
		if quote != 0 {
			cur.WriteByte(ch)
			if ch == quote {
				quote = 0
			}
			continue
		}
		if ch == '"' || (ch == '\'' && (i == 0 || !isWordChar(s[i-1]))) {
			quote = ch
			cur.WriteByte(ch)
			continue
		}
		if ch == '$' && i+1 < len(s) {
			if s[i+1] == '(' {
				subStack = append(subStack, ')')
				cur.WriteString("$(")
				i++
				continue
			}
			if s[i+1] == '{' {
				subStack = append(subStack, '}')
				cur.WriteString("${")
				i++
				continue
			}
		}
		if len(subStack) > 0 {
			top := subStack[len(subStack)-1]
			if top == ')' && ch == '(' {
				subStack = append(subStack, ')')
			} else if top == '}' && ch == '{' {
				subStack = append(subStack, '}')
			} else if ch == top {
				subStack = subStack[:len(subStack)-1]
			}
			cur.WriteByte(ch)
			continue
		}
		if ch == ';' {
			segs = append(segs, cur.String())
			cur.Reset()
			continue
		}
		if ch == '|' {
			if i+1 < len(s) && s[i+1] == '|' {
				segs = append(segs, cur.String())
				cur.Reset()
				i++
				continue
			}
			// Keep unspaced a|b|c verb alternations in inline spans intact.
			if inline && i > 0 && !isShellSpace(s[i-1]) && i+1 < len(s) && !isShellSpace(s[i+1]) {
				cur.WriteByte(ch)
				continue
			}
			segs = append(segs, cur.String())
			cur.Reset()
			continue
		}
		if ch == '&' && i+1 < len(s) && s[i+1] == '&' {
			segs = append(segs, cur.String())
			cur.Reset()
			i++
			continue
		}
		if ch == '(' || ch == ')' || ch == '{' || ch == '}' {
			segs = append(segs, cur.String())
			cur.Reset()
			continue
		}
		cur.WriteByte(ch)
	}
	segs = append(segs, cur.String())
	return segs
}

func isShellSpace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r'
}

type shellSubFrame struct {
	closer     byte
	innerQuote byte
	innerEsc   bool
}

func tokenizeShellSegment(seg string, isPowerShell bool) []string {
	var tokens []string
	var cur strings.Builder
	var quote byte
	var subStack []shellSubFrame
	escaped := false
	hasToken := false
	skipNextWord := false

	flush := func() {
		if hasToken {
			tok := cur.String()
			cur.Reset()
			hasToken = false
			if skipNextWord {
				skipNextWord = false
				return
			}
			tokens = append(tokens, tok)
		}
	}

	for i := 0; i < len(seg); i++ {
		ch := seg[i]
		if len(subStack) > 0 {
			top := &subStack[len(subStack)-1]
			if top.innerEsc {
				top.innerEsc = false
				cur.WriteByte(ch)
				hasToken = true
				continue
			}
			if !isPowerShell && ch == '\\' && top.innerQuote != '\'' {
				top.innerEsc = true
				cur.WriteByte(ch)
				hasToken = true
				continue
			}
			if isPowerShell && ch == '`' && top.innerQuote != '\'' {
				top.innerEsc = true
				cur.WriteByte(ch)
				hasToken = true
				continue
			}
			if ch == '\'' && top.innerQuote != '"' {
				if top.innerQuote == '\'' {
					top.innerQuote = 0
				} else {
					top.innerQuote = '\''
				}
				cur.WriteByte(ch)
				hasToken = true
				continue
			}
			if ch == '"' && top.innerQuote != '\'' {
				if top.innerQuote == '"' {
					top.innerQuote = 0
				} else {
					top.innerQuote = '"'
				}
				cur.WriteByte(ch)
				hasToken = true
				continue
			}
			if top.innerQuote == 0 {
				if ch == '$' && i+1 < len(seg) && (seg[i+1] == '(' || seg[i+1] == '{') {
					closer := byte(')')
					if seg[i+1] == '{' {
						closer = '}'
					}
					subStack = append(subStack, shellSubFrame{closer: closer})
					cur.WriteByte(ch)
					cur.WriteByte(seg[i+1])
					hasToken = true
					i++
					continue
				}
				if top.closer == ')' && ch == '(' {
					subStack = append(subStack, shellSubFrame{closer: ')'})
				} else if top.closer == '}' && ch == '{' {
					subStack = append(subStack, shellSubFrame{closer: '}'})
				} else if ch == top.closer {
					subStack = subStack[:len(subStack)-1]
				}
			}
			cur.WriteByte(ch)
			hasToken = true
			continue
		}
		if escaped {
			cur.WriteByte(ch)
			escaped = false
			hasToken = true
			continue
		}
		if !isPowerShell && ch == '\\' && quote != '\'' {
			escaped = true
			hasToken = true
			continue
		}
		if isPowerShell && ch == '`' && quote != '\'' {
			escaped = true
			hasToken = true
			continue
		}
		if quote != '\'' && ch == '$' && i+1 < len(seg) && (seg[i+1] == '(' || seg[i+1] == '{') {
			closer := byte(')')
			if seg[i+1] == '{' {
				closer = '}'
			}
			subStack = append(subStack, shellSubFrame{closer: closer})
			cur.WriteByte(ch)
			cur.WriteByte(seg[i+1])
			hasToken = true
			i++
			continue
		}
		if quote != 0 {
			if ch == quote {
				quote = 0
			} else {
				cur.WriteByte(ch)
			}
			hasToken = true
			continue
		}
		if ch == '"' || (ch == '\'' && (i == 0 || !isWordChar(seg[i-1]))) {
			quote = ch
			hasToken = true
			continue
		}
		if isShellSpace(ch) {
			flush()
			continue
		}
		if !hasToken && (ch == '>' || (ch == '<' && !isAnglePlaceholderAt(seg, i))) {
			if ch == '>' && i+1 < len(seg) && seg[i+1] == '>' {
				i++
			} else if ch == '<' && i+1 < len(seg) && seg[i+1] == '<' {
				i++
				if i+1 < len(seg) && seg[i+1] == '<' {
					i++
				}
			}
			if i+1 < len(seg) && seg[i+1] == '&' {
				for i+1 < len(seg) && !isShellSpace(seg[i+1]) {
					i++
				}
				continue
			}
			if i+1 < len(seg) && !isShellSpace(seg[i+1]) {
				for i+1 < len(seg) && !isShellSpace(seg[i+1]) {
					i++
				}
				continue
			}
			skipNextWord = true
			continue
		}
		if !hasToken && (ch == '1' || ch == '2' || ch == '&') && i+1 < len(seg) && seg[i+1] == '>' {
			i++
			if i+1 < len(seg) && seg[i+1] == '>' {
				i++
			}
			if i+1 < len(seg) && seg[i+1] == '&' {
				for i+1 < len(seg) && !isShellSpace(seg[i+1]) {
					i++
				}
				continue
			}
			if i+1 < len(seg) && !isShellSpace(seg[i+1]) {
				for i+1 < len(seg) && !isShellSpace(seg[i+1]) {
					i++
				}
				continue
			}
			skipNextWord = true
			continue
		}
		cur.WriteByte(ch)
		hasToken = true
	}
	flush()
	return tokens
}

func stripEnvWrapper(tokens []string) []string {
	tokens = tokens[1:] // consume "env"
	parseFlags := true
	for len(tokens) > 0 {
		tok := tokens[0]
		if parseFlags {
			if tok == "--" {
				tokens = tokens[1:]
				parseFlags = false
				continue
			}
			if tok == "-" {
				tokens = tokens[1:]
				continue
			}
			switch tok {
			case "-u", "-C", "-S", "-P", "--unset", "--chdir", "--split-string":
				if len(tokens) >= 2 {
					tokens = tokens[2:]
				} else {
					tokens = tokens[1:]
				}
				continue
			}
			if strings.HasPrefix(tok, "--unset=") ||
				strings.HasPrefix(tok, "--chdir=") ||
				strings.HasPrefix(tok, "--split-string=") ||
				(strings.HasPrefix(tok, "-") && len(tok) > 1) {
				tokens = tokens[1:]
				continue
			}
		}
		if envAssignmentRe.MatchString(tok) {
			tokens = tokens[1:]
			continue
		}
		break
	}
	return tokens
}

func stripLeadingShellWrappers(tokens []string, isPowerShell bool) []string {
	for len(tokens) > 0 {
		tok := tokens[0]
		switch tok {
		case "$", "if", "elif", "while", "until", "then", "do", "else", "!", "time", "exec", "command":
			tokens = tokens[1:]
			continue
		case "env":
			if !isPowerShell {
				tokens = stripEnvWrapper(tokens)
				continue
			}
		}
		if envAssignmentRe.MatchString(tok) {
			tokens = tokens[1:]
			continue
		}
		if isPowerShell {
			if strings.HasPrefix(tok, "$") && len(tokens) >= 2 && tokens[1] == "=" {
				tokens = tokens[2:]
				continue
			}
			if psAssignPrefix.MatchString(tok) {
				tokens = tokens[1:]
				continue
			}
		}
		break
	}
	return tokens
}

func isScafctlBinaryToken(tok string) bool {
	switch tok {
	case "scafctl", "scafctl.exe",
		"./scafctl", `.\scafctl`, `.\scafctl.exe`,
		"dist/scafctl", "./dist/scafctl", `.\dist\scafctl.exe`:
		return true
	default:
		return false
	}
}

func isPlaceholderToken(tok string) bool {
	return tok == "..." || (strings.HasPrefix(tok, "<") && strings.HasSuffix(tok, ">"))
}

func isAnglePlaceholderAt(seg string, idx int) bool {
	if idx+1 >= len(seg) || seg[idx+1] == '<' {
		return false
	}
	for j := idx + 1; j < len(seg); j++ {
		if isShellSpace(seg[j]) || seg[j] == '"' || seg[j] == '\'' {
			return false
		}
		if seg[j] == '>' {
			return j > idx+1
		}
	}
	return false
}

func isKnownFlagOn(node *cliCommandNode, tok string) bool {
	if strings.HasPrefix(tok, "--") {
		name := strings.TrimPrefix(tok, "--")
		if eq := strings.IndexByte(name, '='); eq >= 0 {
			name = name[:eq]
		}
		_, ok := node.flags[name]
		return ok
	}
	if strings.HasPrefix(tok, "-") && len(tok) > 1 {
		_, ok := node.shorthands[string(tok[1])]
		return ok
	}
	return false
}

func normalizeInlineToken(tok string, inline bool) string {
	if !inline {
		return tok
	}
	switch {
	case strings.HasPrefix(tok, "[--") || strings.HasPrefix(tok, "[-"):
		tok = strings.TrimPrefix(tok, "[")
		tok = strings.TrimSuffix(tok, "]")
	case strings.HasPrefix(tok, "<") && strings.HasSuffix(tok, ">]"):
		tok = strings.TrimSuffix(tok, "]")
	}
	return tok
}

func validateCLIInvocation(idx *cliGrammarIndex, args []string, inline bool) string {
	return validateCLIInvocationFrom(idx.root, args, inline)
}

func validateCLIInvocationFrom(startNode *cliCommandNode, args []string, inline bool) string {
	// Pass 1: resolve the target subcommand node (Cobra strips flags while
	// descending into subcommands) and branch independently on a|b alternations.
	target := startNode
	for i := 0; i < len(args); i++ {
		tok := normalizeInlineToken(args[i], inline)
		if tok == "--" {
			break
		}
		if strings.HasPrefix(tok, "--") {
			name := strings.TrimPrefix(tok, "--")
			hasValue := false
			if eq := strings.IndexByte(name, '='); eq >= 0 {
				name = name[:eq]
				hasValue = true
			}
			if isPlaceholderToken(name) {
				break
			}
			if spec, ok := target.flags[name]; (!ok || spec.takesValue) && !hasValue {
				consumeFlagValue(target, args, &i, inline, "--"+name)
			}
			continue
		}
		if strings.HasPrefix(tok, "-") && len(tok) > 1 {
			cluster := tok[1:]
			if len(cluster) == 1 && !strings.Contains(tok, "=") {
				sh := cluster
				if spec, ok := target.shorthands[sh]; !ok || spec.takesValue {
					consumeFlagValue(target, args, &i, inline, "-"+sh)
				}
				continue
			}
			for j := 0; j < len(cluster); j++ {
				sh := string(cluster[j])
				if spec, ok := target.shorthands[sh]; ok && spec.takesValue {
					if j+1 >= len(cluster) {
						consumeFlagValue(target, args, &i, inline, "-"+sh)
					}
					break
				}
			}
			continue
		}
		if isPlaceholderToken(tok) {
			break
		}
		if strings.Contains(tok, "|") {
			for _, branch := range strings.Split(tok, "|") {
				if reason, dep := target.deprecatedChildren[branch]; dep {
					return fmt.Sprintf("deprecated/hidden command %q (%s)", target.path+" "+branch, reason)
				}
				if _, ok := target.children[branch]; !ok {
					return fmt.Sprintf("unknown subcommand %q for %q", branch, target.path)
				}
				branchArgs := make([]string, len(args))
				copy(branchArgs, args)
				branchArgs[i] = branch
				if reason := validateCLIInvocationFrom(startNode, branchArgs, inline); reason != "" {
					return reason
				}
			}
			return ""
		}
		if reason, dep := target.deprecatedChildren[tok]; dep {
			return fmt.Sprintf("deprecated/hidden command %q (%s)", target.path+" "+tok, reason)
		}
		if child, ok := target.children[tok]; ok {
			target = child
			continue
		}
		if !target.acceptsPositional {
			return fmt.Sprintf("unknown subcommand %q for %q", tok, target.path)
		}
		break
	}

	// Pass 2: validate all flags against the resolved target command and
	// collect remaining positional arguments.
	walk := startNode
	flagsEnded := false
	stoppedByPlaceholder := false
	var posArgs []string

	for i := 0; i < len(args); i++ {
		tok := normalizeInlineToken(args[i], inline)

		if !flagsEnded && tok == "--" {
			flagsEnded = true
			continue
		}

		if !flagsEnded && strings.HasPrefix(tok, "--") {
			name := strings.TrimPrefix(tok, "--")
			hasValue := false
			if eq := strings.IndexByte(name, '='); eq >= 0 {
				name = name[:eq]
				hasValue = true
			}
			if isPlaceholderToken(name) {
				stoppedByPlaceholder = true
				continue
			}
			spec, ok := target.flags[name]
			if !ok {
				return fmt.Sprintf("unknown flag --%s on %q", name, target.path)
			}
			if spec.deprecated != "" {
				return fmt.Sprintf("deprecated flag --%s on %q: %s", name, target.path, spec.deprecated)
			}
			if spec.takesValue && !hasValue {
				if errMsg := consumeFlagValue(target, args, &i, inline, "--"+name); errMsg != "" {
					return errMsg
				}
			}
			continue
		}

		if !flagsEnded && strings.HasPrefix(tok, "-") && len(tok) > 1 {
			cluster := tok[1:]
			for j := 0; j < len(cluster); j++ {
				sh := string(cluster[j])
				spec, ok := target.shorthands[sh]
				if !ok {
					return fmt.Sprintf("unknown shorthand flag -%s on %q", sh, target.path)
				}
				if spec.deprecated != "" {
					return fmt.Sprintf("deprecated shorthand flag -%s on %q: %s", sh, target.path, spec.deprecated)
				}
				if spec.takesValue {
					if j+1 < len(cluster) {
						break
					}
					if errMsg := consumeFlagValue(target, args, &i, inline, "-"+sh); errMsg != "" {
						return errMsg
					}
					break
				}
			}
			continue
		}

		if !stoppedByPlaceholder && len(posArgs) == 0 {
			if isPlaceholderToken(tok) {
				if !walk.acceptsPositional {
					stoppedByPlaceholder = true
				} else {
					posArgs = append(posArgs, tok)
				}
				continue
			}
			if child, ok := walk.children[tok]; ok {
				walk = child
				continue
			}
		}

		posArgs = append(posArgs, tok)
	}

	if target.path == "scafctl explain" && len(posArgs) > 0 {
		if reason := validateExplainArgs(posArgs); reason != "" {
			return reason
		}
	}

	return ""
}

func consumeFlagValue(cur *cliCommandNode, args []string, idx *int, inline bool, flagDisplay string) string {
	if *idx+1 < len(args) {
		next := args[*idx+1]
		if !inline || !strings.HasPrefix(next, "-") || !isKnownFlagOn(cur, next) {
			*idx++
		}
		return ""
	}
	if !inline {
		return fmt.Sprintf("flag %s on %q requires a value", flagDisplay, cur.path)
	}
	return ""
}

func validateExplainArgs(posArgs []string) string {
	first := posArgs[0]
	if first == "..." || strings.HasPrefix(first, "<kind") {
		return ""
	}
	parts := strings.SplitN(first, ".", 2)
	kindDef, err := schema.GetKind(parts[0])
	if err != nil {
		return fmt.Sprintf("unknown explain kind %q", parts[0])
	}

	var fieldPath string
	if len(parts) > 1 {
		fieldPath = parts[1]
	}
	if len(posArgs) > 1 {
		tail := strings.Join(posArgs[1:], ".")
		if fieldPath != "" {
			fieldPath = fieldPath + "." + tail
		} else {
			fieldPath = tail
		}
	}
	if fieldPath == "" || fieldPath == "<field>" || fieldPath == "<field.path>" || fieldPath == "[field.path]" {
		return ""
	}
	if _, err := schema.IntrospectField(kindDef.TypeInstance, fieldPath); err != nil {
		return fmt.Sprintf("invalid explain field path %q on kind %q: %v", fieldPath, kindDef.Name, err)
	}
	return ""
}

func renderTutorialTemplateVariants(t *testing.T, tmplPath string, raw []byte) []struct {
	label string
	body  string
} {
	t.Helper()

	svc := gotmpl.NewService(nil)
	variants := []struct {
		label     string
		osName    string
		shellName string
		isWindows bool
	}{
		{label: "unix", osName: "linux", shellName: "bash", isWindows: false},
		{label: "windows", osName: "windows", shellName: "powershell", isWindows: true},
	}

	out := make([]struct {
		label string
		body  string
	}, 0, len(variants))
	for _, v := range variants {
		res, err := svc.Execute(t.Context(), gotmpl.TemplateOptions{
			Name:    tmplPath,
			Content: string(raw),
			Data: map[string]any{
				"bin":          "scafctl",
				"os":           v.osName,
				"arch":         "amd64",
				"shell":        v.shellName,
				"isWindows":    v.isWindows,
				"track":        "all",
				"categories":   []string{},
				"tracks":       []string{},
				"trackCatalog": []map[string]any{},
			},
		})
		require.NoError(t, err, "rendering tutorial README template %s (%s)", tmplPath, v.label)
		out = append(out, struct {
			label string
			body  string
		}{label: v.label, body: res.Output})
	}
	return out
}

func checkDocsCLIGrammar(t *testing.T, projectRoot string) {
	t.Helper()

	idx := buildCLIGrammarIndex(t)

	root, err := os.OpenRoot(projectRoot)
	require.NoError(t, err)
	t.Cleanup(func() { _ = root.Close() })
	rootFS := root.FS()

	userDocs, err := listUserFacingDocFiles(rootFS)
	require.NoError(t, err)

	docTargets := make([]string, 0, 2+len(userDocs))
	docTargets = append(docTargets, "README.md", "home/_index.md")
	docTargets = append(docTargets, userDocs...)

	var tplTargets []string
	err = iofs.WalkDir(rootFS, "examples/solutions/tutorials/files", func(path string, d iofs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if !d.IsDir() && d.Name() == "README.md.tpl" {
			tplTargets = append(tplTargets, path)
		}
		return nil
	})
	require.NoError(t, err)
	sort.Strings(tplTargets)

	totalChecked := 0
	var allViolations []string

	var staleRefs []string
	checkStaleRefs := func(label, body string) {
		for lineIdx, line := range strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n") {
			if staleTutorialRefRe.MatchString(line) {
				staleRefs = append(staleRefs, fmt.Sprintf("%s:%d: %s", label, lineIdx+1, strings.TrimSpace(line)))
			}
		}
	}

	for _, relPath := range docTargets {
		raw, readErr := root.ReadFile(relPath)
		require.NoError(t, readErr)
		n, violations := checkMarkdownCLIGrammar(relPath, string(raw), idx)
		totalChecked += n
		for _, v := range violations {
			allViolations = append(allViolations, fmt.Sprintf("%s:%d: %s (%s)", v.File, v.Line, v.Reason, v.Command))
		}
		if relPath != "README.md" && relPath != "home/_index.md" {
			checkStaleRefs(relPath, string(raw))
		}
	}

	for _, relPath := range tplTargets {
		raw, readErr := root.ReadFile(relPath)
		require.NoError(t, readErr)
		for _, variant := range renderTutorialTemplateVariants(t, relPath, raw) {
			label := relPath + "[" + variant.label + "]"
			n, violations := checkMarkdownCLIGrammar(label, variant.body, idx)
			totalChecked += n
			for _, v := range violations {
				allViolations = append(allViolations, fmt.Sprintf("%s:%d: %s (%s)", v.File, v.Line, v.Reason, v.Command))
			}
			checkStaleRefs(label, variant.body)
		}
	}

	assert.GreaterOrEqual(t, totalChecked, minValidatedDocCLICommands, "expected at least %d validated scafctl invocations across docs", minValidatedDocCLICommands)
	assert.Empty(t, allViolations, "documented scafctl invocations must match the live Cobra command tree:\n%s", strings.Join(allViolations, "\n"))
	assert.Empty(t, staleRefs, "user-facing docs and tutorial templates must reference scafctl-tutorials rather than tutorials:\n%s", strings.Join(staleRefs, "\n"))
}

func TestDocsCLIGrammar(t *testing.T) {
	t.Parallel()
	checkDocsCLIGrammar(t, findProjectRoot())
}

func TestCheckMarkdownCLIGrammar(t *testing.T) {
	t.Parallel()

	idx := buildCLIGrammarIndex(t)

	tests := []struct {
		name           string
		content        string
		wantMinChecked int
		wantViolations int
		wantReasonSub  string
	}{
		{
			name:           "valid subcommands, equals-quoted flags, and shell expansions in bash fence",
			content:        "```bash\nscafctl run resolver -f demo.yaml -o json\nscafctl config paths -q -w='_.name == \"Cache\"' -e '_[0].path'\nscafctl run solution -f $(pwd)/solution.yaml -o json\nscafctl run solution -f $(dirname -- demo.yaml)/solution.yaml -o json\nscafctl run solution -f ${DIR}/solution.yaml --verbose\n```",
			wantMinChecked: 5,
			wantViolations: 0,
		},
		{
			name:           "valid env var prefix, env wrapper, and global/subcommand flag placement",
			content:        "```bash\nFOO=bar scafctl --log-level -1 auth status entra\nenv -u NO_COLOR scafctl run action test --verbose\nscafctl -C /tmp/proj run resolver -f solution.yaml\nscafctl run --output=json solution\nscafctl run --output json solution\nscafctl run -o json solution\n```",
			wantMinChecked: 6,
			wantViolations: 0,
		},
		{
			name:           "valid backslash and powershell backtick continuations",
			content:        "```bash\nscafctl run resolver \\\n  -f demo.yaml \\\n  -o json\n```\n```powershell\n$decoded = .\\scafctl.exe auth login entra `\n  --tenant 00000000-0000-0000-0000-000000000000\n```",
			wantViolations: 0,
		},
		{
			name:           "valid inline flag reference and verb alternation in table",
			content:        "| Auth | `scafctl auth oauth2 add --from-file` | `scafctl auth oauth2 add\\|remove\\|list` | `scafctl cache clear --kind plugins [--name <pattern>] --yes` |",
			wantViolations: 0,
		},
		{
			name:           "valid explain kind and nested field path",
			content:        "```shell\nscafctl explain provider\nscafctl explain provider.schema\nscafctl explain action retry\nscafctl explain valueref\n```",
			wantViolations: 0,
		},
		{
			name:           "allowed explicit historical alias prose still validates replacement spans",
			content:        "> Older `scafctl lint` and `scafctl check` invocations remain supported as hidden, deprecated aliases. Prefer `scafctl validate rules`.",
			wantViolations: 0,
		},
		{
			name:           "allowed hidden forwarding command prose still validates replacement spans",
			content:        "Retained as hidden forwarding commands (for example `scafctl lint` forwarding to `scafctl validate`, or `scafctl vendor` forwarding to `scafctl lock`).",
			wantViolations: 0,
		},
		{
			name:           "historical alias prose rejects invalid replacement command",
			content:        "> Older `scafctl lint` remains a deprecated alias. Prefer `scafctl validate rules --bogus`.",
			wantViolations: 1,
			wantReasonSub:  "unknown flag --bogus",
		},
		{
			name:           "rejects trailing invalid flag after unquoted command or brace expansion",
			content:        "```shell\nscafctl run solution -f $(pwd)/solution.yaml --bogus\nscafctl run solution -f $(dirname -- demo.yaml)/solution.yaml --bogus\nscafctl run solution -f ${DIR}/solution.yaml --bogus\n```",
			wantMinChecked: 3,
			wantViolations: 3,
			wantReasonSub:  "unknown flag --bogus",
		},
		{
			name:           "rejects invalid flag behind env wrapper and before resolved subcommand",
			content:        "```bash\nenv -u NO_COLOR FOO=bar scafctl run action test --bogus\nscafctl run --bogus solution\n```",
			wantMinChecked: 2,
			wantViolations: 2,
			wantReasonSub:  "unknown flag --bogus",
		},
		{
			name:           "rejects branch-specific flags across pipe alternatives",
			content:        "Check `scafctl auth login|logout github --flow device-code`.",
			wantMinChecked: 1,
			wantViolations: 1,
			wantReasonSub:  `unknown flag --flow on "scafctl auth logout"`,
		},
		{
			name:           "rejects unknown subcommand inside command substitution",
			content:        "```bash\nmkdir -p \"$(scafctl paths cache)/plugins\"\n```",
			wantViolations: 1,
			wantReasonSub:  "unknown subcommand \"paths\"",
		},
		{
			name:           "rejects removed get config and get resolver",
			content:        "```shell\nscafctl get config -e '_.goTemplate'\nscafctl get resolver -f solution.yaml\n```",
			wantViolations: 2,
			wantReasonSub:  "unknown subcommand",
		},
		{
			name:           "rejects hidden deprecated commands and legacy root aliases",
			content:        "```shell\nscafctl lint -f solution.yaml\nscafctl build solution -f solution.yaml\nscafctl diagnose\nscafctl vendor update\nscafctl auth handlers\n```",
			wantViolations: 5,
			wantReasonSub:  "deprecated/hidden command",
		},
		{
			name:           "rejects nonexistent or renamed flags",
			content:        "```shell\nscafctl auth login --handler my-idp\nscafctl auth login entra --tenant-id 123\nscafctl auth login github --strict\nscafctl run resolver --plugin-dir ./plugins\nscafctl test functional --watch -v\n```",
			wantViolations: 5,
			wantReasonSub:  "unknown",
		},
		{
			name:           "rejects explain provider http and explain solution -f",
			content:        "```shell\nscafctl explain provider http\nscafctl explain provider <name>\nscafctl explain solution -f solution.yaml\nscafctl explain unknownkind\n```",
			wantViolations: 4,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checked, violations := checkMarkdownCLIGrammar("sample.md", tc.content, idx)
			if tc.wantMinChecked > 0 {
				assert.GreaterOrEqual(t, checked, tc.wantMinChecked, "expected at least %d checked invocations", tc.wantMinChecked)
			}
			assert.Len(t, violations, tc.wantViolations, "unexpected violations: %+v", violations)
			if tc.wantReasonSub != "" && len(violations) > 0 {
				assert.Contains(t, violations[0].Reason, tc.wantReasonSub)
			}
		})
	}
}

// discoverTutorialLabSolutions walks filesDir for standalone kind: Solution YAML
// files that declare or compose functional tests, skipping partial fragments
// and intentionally invalid lint fixtures under core/linting/.
func discoverTutorialLabSolutions(filesDir string) ([]string, error) {
	var solutions []string

	err := filepath.WalkDir(filesDir, func(path string, d iofs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		ext := strings.ToLower(filepath.Ext(d.Name()))
		if ext != ".yaml" && ext != ".yml" {
			return nil
		}

		rel, relErr := filepath.Rel(filesDir, path)
		if relErr != nil {
			return relErr
		}
		relSlash := filepath.ToSlash(rel)
		if relSlash == "core/linting" || strings.HasPrefix(relSlash, "core/linting/") {
			return nil
		}

		raw, readErr := os.ReadFile(path)
		if readErr != nil {
			return fmt.Errorf("reading %s: %w", relSlash, readErr)
		}
		var header struct {
			Kind string `yaml:"kind"`
		}
		if unmarshalErr := yaml.Unmarshal(raw, &header); unmarshalErr != nil {
			if kindSolutionLineRe.Match(raw) {
				return fmt.Errorf("parsing %s: %w", relSlash, unmarshalErr)
			}
			return nil //nolint:nilerr // skip non-Solution YAML and Go-template fixtures
		}
		if header.Kind != "Solution" {
			return nil
		}

		st, discoverErr := soltesting.DiscoverFromFile(path)
		if discoverErr != nil {
			return fmt.Errorf("discovering tests in %s: %w", relSlash, discoverErr)
		}
		if st != nil && len(st.Cases) > 0 {
			solutions = append(solutions, relSlash)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	sort.Strings(solutions)
	return solutions, nil
}

func TestFindUnbundledExamplesCLIRefs(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		content  string
		wantHits int
	}{
		{
			name:     "flag dash f in shell fence",
			content:  "```shell\nscafctl run solution -f examples/dryrun/basic.yaml\n```",
			wantHits: 1,
		},
		{
			name:     "flag long file equals in tilde fence",
			content:  "~~~bash\nscafctl validate --file=examples/soldiff/a.yaml\n~~~",
			wantHits: 1,
		},
		{
			name:     "flag long file space with dot slash",
			content:  "```bash\nscafctl render solution --file ./examples/snapshots/basic.yaml\n```",
			wantHits: 1,
		},
		{
			name:     "positional examples path",
			content:  "```shell\nscafctl diff solution examples/soldiff/a.yaml examples/soldiff/b.yaml\n```",
			wantHits: 1,
		},
		{
			name:     "windows powershell backslash invocation",
			content:  "```powershell\n.\\scafctl.exe run solution -f examples\\dryrun\\basic.yaml\n```",
			wantHits: 1,
		},
		{
			name:     "multiline backslash continuation",
			content:  "```bash\nscafctl run solution \\\n  examples/solutions/output-dir/solution.yaml\n```",
			wantHits: 1,
		},
		{
			name:     "multiline powershell backtick continuation",
			content:  "```powershell\nscafctl run solution `\n  -f examples\\dryrun\\basic.yaml\n```",
			wantHits: 1,
		},
		{
			name:     "labeled fence closes properly before subsequent prose",
			content:  "```bash\nscafctl version\n```\n\nRun `scafctl` with `--file examples/foo.yaml`.",
			wantHits: 1,
		},
		{
			name:     "quoted semicolon in scafctl argument",
			content:  "```bash\nscafctl run solution -r 'name=hello; world' -f examples/foo.yaml\n```",
			wantHits: 1,
		},
		{
			name:     "split inline spans command then path",
			content:  "Run scafctl run solution -f `examples/foo.yaml`.",
			wantHits: 1,
		},
		{
			name:     "split inline spans flag span then path span",
			content:  "Run `scafctl run solution -f` `examples/foo.yaml`.",
			wantHits: 1,
		},
		{
			name:     "inline backtick command in prose",
			content:  "Run `scafctl test --tests-path examples/solutions/foo` locally.",
			wantHits: 1,
		},
		{
			name:     "single-line triple-backtick inline span",
			content:  "```scafctl run solution -f examples/dryrun/basic.yaml```",
			wantHits: 1,
		},
		{
			name:     "parent-relative examples path",
			content:  "```shell\nscafctl run solution -f ../../examples/dryrun/basic.yaml\n```",
			wantHits: 1,
		},
		{
			name:     "table row mixing github link with unbundled cli command",
			content:  "| `a.yaml` ([source](https://github.com/oakwood-commons/scafctl/blob/main/examples/snapshots/a.yaml)) | `scafctl render solution -f examples/snapshots/a.yaml` |",
			wantHits: 1,
		},
		{
			name:     "allowed non-scafctl command in fence",
			content:  "```shell\nkubectl apply -f examples/pod.yaml\n```",
			wantHits: 0,
		},
		{
			name:     "allowed non-scafctl command in inline backticks",
			content:  "Run `kubectl apply -f examples/pod.yaml` instead of `scafctl`.",
			wantHits: 0,
		},
		{
			name:     "allowed non-scafctl command in plain text",
			content:  "Run kubectl apply -f examples/pod.yaml to deploy.",
			wantHits: 0,
		},
		{
			name:     "multiline continued chain resets context on non-scafctl command",
			content:  "```bash\nscafctl version \\\n  && kubectl apply \\\n  -f examples/pod.yaml\n```",
			wantHits: 0,
		},
		{
			name:     "allowed plain prose mentioning scafctl and examples",
			content:  "In scafctl you can inspect examples/providers/.",
			wantHits: 0,
		},
		{
			name:     "allowed github https markdown links",
			content:  "- [examples/soldiff/](https://github.com/oakwood-commons/scafctl/tree/main/examples/soldiff)\n- [`examples/dryrun/`](https://github.com/oakwood-commons/scafctl/tree/main/examples/dryrun)",
			wantHits: 0,
		},
		{
			name:     "allowed direct https url passed to cli",
			content:  "```shell\nscafctl run solution -f https://raw.githubusercontent.com/oakwood-commons/scafctl/main/examples/resolvers/hello-world.yaml\n```",
			wantHits: 0,
		},
		{
			name:     "allowed table row with github link and local filename",
			content:  "| `basic-snapshot.yaml` ([source](https://github.com/oakwood-commons/scafctl/blob/main/examples/snapshots/basic-snapshot.yaml)) | `scafctl render solution -f basic-snapshot.yaml` |",
			wantHits: 0,
		},
		{
			name:     "allowed embedded get examples command",
			content:  "```shell\nscafctl get examples resolvers/hello-world.yaml > hello.yaml\n```",
			wantHits: 0,
		},
		{
			name:     "allowed contributor prose in provider-development",
			content:  "3. **Add documentation** -- tutorial in `docs/tutorials/`, examples in `examples/providers/`.\nBuild `scafctl` and place samples in `examples/providers/`.",
			wantHits: 0,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			refs := findUnbundledExamplesCLIRefs("sample.md", tc.content)
			assert.Len(t, refs, tc.wantHits, "unexpected refs: %+v", refs)
		})
	}
}

func TestDiscoverTutorialLabSolutions(t *testing.T) {
	t.Parallel()

	filesDir := t.TempDir()

	writeFile := func(rel, body string) {
		t.Helper()
		full := filepath.Join(filesDir, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o755))
		require.NoError(t, os.WriteFile(full, []byte(body), 0o600))
	}

	writeFile("core/alpha/solution.yaml", `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: alpha
  version: 1.0.0
spec:
  testing:
    cases:
      ok:
        command: [validate]
        assertions:
          - expression: __exitCode == 0
`)
	writeFile("core/alpha/no-tests.yaml", `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: no-tests
  version: 1.0.0
spec: {}
`)
	writeFile("core/compose-demo/solution.yaml", `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: compose-demo
  version: 1.0.0
compose:
  - tests/smoke.yaml
spec: {}
`)
	writeFile("core/compose-demo/tests/smoke.yaml", `spec:
  testing:
    cases:
      smoke:
        command: [validate]
        assertions:
          - expression: __exitCode == 0
`)
	writeFile("core/linting/broken-solution.yaml", `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: broken
  version: 1.0.0
spec:
  testing:
    cases:
      broken:
        command: [validate]
`)
	writeFile("core/alpha/data.yaml", "key: value\n")

	got, err := discoverTutorialLabSolutions(filesDir)
	require.NoError(t, err)
	assert.Equal(t, []string{
		"core/alpha/solution.yaml",
		"core/compose-demo/solution.yaml",
	}, got)

	writeFile("core/broken/invalid.yaml", "kind: Solution\nspec:\n  resolvers: [\n")
	_, err = discoverTutorialLabSolutions(filesDir)
	require.Error(t, err)
}

func TestDiataxisDocsStructureAndAliases(t *testing.T) {
	t.Parallel()

	root := findProjectRoot()
	docsDir := filepath.Join(root, "docs")

	for _, section := range []string{"getting-started", "concepts", "guides", "examples", "reference", "contributing"} {
		require.DirExists(t, filepath.Join(docsDir, section))
		require.FileExists(t, filepath.Join(docsDir, section, "_index.md"))
	}
	assert.NoDirExists(t, filepath.Join(docsDir, "cookbooks"))
	assert.NoDirExists(t, filepath.Join(root, "examples", "solutions", "cookbooks"))
	assert.NoDirExists(t, filepath.Join(docsDir, "tutorials"))
	assert.NoDirExists(t, filepath.Join(docsDir, "design"))
	assert.NoFileExists(t, filepath.Join(docsDir, "stability.md"))

	gsEntries, err := os.ReadDir(filepath.Join(docsDir, "getting-started"))
	require.NoError(t, err)
	var gsLessons []string
	gsWeights := make(map[int]string)
	for _, entry := range gsEntries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".md") && entry.Name() != "_index.md" {
			gsLessons = append(gsLessons, entry.Name())
			raw, readErr := os.ReadFile(filepath.Join(docsDir, "getting-started", entry.Name()))
			require.NoError(t, readErr)
			text := strings.ReplaceAll(string(raw), "\r\n", "\n")
			if strings.HasPrefix(text, "---\n") {
				if endIdx := strings.Index(text[4:], "\n---\n"); endIdx >= 0 {
					var fm struct {
						Weight int `yaml:"weight"`
					}
					require.NoError(t, yaml.Unmarshal([]byte(text[4:4+endIdx]), &fm))
					require.Positive(t, fm.Weight, "getting-started lesson %s must define positive weight", entry.Name())
					if prev, dup := gsWeights[fm.Weight]; dup {
						t.Fatalf("duplicate getting-started weight %d between %s and %s", fm.Weight, prev, entry.Name())
					}
					gsWeights[fm.Weight] = entry.Name()
				}
			}
		}
	}
	assert.Len(t, gsLessons, 6, "getting-started must contain the 6-lesson Core Onboarding Track, got %v", gsLessons)

	aliasSet := make(map[string]string)
	err = filepath.WalkDir(docsDir, func(path string, d iofs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() || !strings.EqualFold(filepath.Ext(d.Name()), ".md") {
			return nil
		}
		raw, readErr := os.ReadFile(path)
		if readErr != nil {
			return readErr
		}
		text := strings.ReplaceAll(string(raw), "\r\n", "\n")
		if !strings.HasPrefix(text, "---\n") {
			return nil
		}
		endIdx := strings.Index(text[4:], "\n---\n")
		if endIdx < 0 {
			return nil
		}
		var fm struct {
			Aliases []string `yaml:"aliases"`
		}
		if yamlErr := yaml.Unmarshal([]byte(text[4:4+endIdx]), &fm); yamlErr != nil {
			return fmt.Errorf("parsing frontmatter in %s: %w", path, yamlErr)
		}
		rel, _ := filepath.Rel(docsDir, path)
		relSlash := filepath.ToSlash(rel)
		for _, alias := range fm.Aliases {
			if prev, exists := aliasSet[alias]; exists {
				return fmt.Errorf("duplicate Hugo alias %q on %s and %s", alias, prev, relSlash)
			}
			aliasSet[alias] = relSlash
		}
		return nil
	})
	require.NoError(t, err)

	requiredAliases := []string{
		"/docs/tutorials/",
		"/docs/tutorials/getting-started/",
		"/docs/tutorials/resolver-tutorial/",
		"/docs/tutorials/actions-tutorial/",
		"/docs/tutorials/cel-tutorial/",
		"/docs/tutorials/go-templates-tutorial/",
		"/docs/getting-started/cel-tutorial/",
		"/docs/getting-started/go-templates-tutorial/",
		"/docs/tutorials/catalog-tutorial/",
		"/docs/tutorials/api-server-tutorial/",
		"/docs/tutorials/serve-tutorial/",
		"/docs/tutorials/provider-reference/",
		"/docs/tutorials/extension-concepts/",
		"/docs/stability/",
		"/docs/hugo-guide/",
		"/docs/design/",
		"/docs/design/plugin-protocol-contract/",
		"/docs/cookbooks/",
		"/docs/cookbooks/starter-recipes/",
		"/docs/cookbooks/catalog-solutions/",
	}
	for _, alias := range requiredAliases {
		assert.Contains(t, aliasSet, alias, "missing legacy redirect alias %s", alias)
	}

	gettingStartedEntries, readErr := os.ReadDir(filepath.Join(docsDir, "getting-started"))
	require.NoError(t, readErr)
	var gettingStartedPages []string
	for _, entry := range gettingStartedEntries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".md") && entry.Name() != "_index.md" {
			gettingStartedPages = append(gettingStartedPages, entry.Name())
		}
	}
	assert.ElementsMatch(t, []string{
		"getting-started.md",
		"resolver-tutorial.md",
		"actions-tutorial.md",
		"scaffold-lint-test.md",
		"catalog-tutorial.md",
		"connect-ai-agent.md",
	}, gettingStartedPages, "docs/getting-started must contain only the 6 core onboarding lessons")
}

func TestNoChefCookbookOrRecipeTerminology(t *testing.T) {
	t.Parallel()

	root := findProjectRoot()
	containsWord := func(text string, targets ...string) bool {
		for _, tok := range strings.FieldsFunc(text, func(r rune) bool {
			return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '_'
		}) {
			for _, target := range targets {
				if strings.EqualFold(tok, target) {
					return true
				}
			}
		}
		return false
	}

	stripFrontmatter := func(raw []byte) string {
		text := strings.ReplaceAll(string(raw), "\r\n", "\n")
		if strings.HasPrefix(text, "---\n") {
			if endIdx := strings.Index(text[4:], "\n---\n"); endIdx >= 0 {
				return text[4+endIdx+5:]
			}
		}
		return text
	}

	var cookbookHits []string
	checkCookbookFile := func(relPath string) {
		raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(relPath)))
		require.NoError(t, err)
		body := stripFrontmatter(raw)
		if containsWord(body, "cookbook", "cookbooks") {
			cookbookHits = append(cookbookHits, relPath)
		}
	}

	checkCookbookFile("home/_index.md")
	err := filepath.WalkDir(filepath.Join(root, "docs"), func(p string, d iofs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() || !strings.EqualFold(filepath.Ext(d.Name()), ".md") {
			return nil
		}
		rel, relErr := filepath.Rel(root, p)
		require.NoError(t, relErr)
		checkCookbookFile(filepath.ToSlash(rel))
		return nil
	})
	require.NoError(t, err)
	assert.Empty(t, cookbookHits, "docs and homepage bodies must not contain Chef 'cookbook' terminology: %v", cookbookHits)

	recipePaths := []string{
		"home/_index.md",
		"docs/_index.md",
		"docs/contributing/hugo-guide.md",
	}
	for _, dir := range []string{"docs/getting-started", "docs/examples"} {
		walkErr := filepath.WalkDir(filepath.Join(root, filepath.FromSlash(dir)), func(p string, d iofs.DirEntry, wErr error) error {
			if wErr != nil {
				return wErr
			}
			if !d.IsDir() && strings.EqualFold(filepath.Ext(d.Name()), ".md") {
				rel, rErr := filepath.Rel(root, p)
				require.NoError(t, rErr)
				recipePaths = append(recipePaths, filepath.ToSlash(rel))
			}
			return nil
		})
		require.NoError(t, walkErr)
	}
	var recipeHits []string
	for _, relPath := range recipePaths {
		raw, readErr := os.ReadFile(filepath.Join(root, filepath.FromSlash(relPath)))
		require.NoError(t, readErr)
		if containsWord(stripFrontmatter(raw), "recipe", "recipes") {
			recipeHits = append(recipeHits, relPath)
		}
	}
	assert.Empty(t, recipeHits, "homepage, getting-started, examples, and hugo-guide must not contain Chef 'recipe' terminology: %v", recipeHits)

	var metadataHits []string
	solWalkErr := filepath.WalkDir(filepath.Join(root, "examples", "solutions"), func(p string, d iofs.DirEntry, wErr error) error {
		if wErr != nil {
			return wErr
		}
		if d.IsDir() || (!strings.HasSuffix(d.Name(), ".yaml") && !strings.HasSuffix(d.Name(), ".yml")) {
			return nil
		}
		raw, readErr := os.ReadFile(p)
		if readErr != nil {
			return readErr
		}
		var sol solution.Solution
		if yamlErr := sol.UnmarshalFromBytes(raw); yamlErr != nil {
			return nil //nolint:nilerr // non-solution YAML partials are ignored
		}
		rel, _ := filepath.Rel(root, p)
		if strings.EqualFold(sol.Metadata.Category, "cookbooks") || strings.EqualFold(sol.Metadata.Category, "cookbook") {
			metadataHits = append(metadataHits, filepath.ToSlash(rel)+":category="+sol.Metadata.Category)
		}
		for _, tag := range sol.Metadata.Tags {
			if strings.EqualFold(tag, "cookbook") || strings.EqualFold(tag, "cookbooks") {
				metadataHits = append(metadataHits, filepath.ToSlash(rel)+":tag="+tag)
			}
		}
		return nil
	})
	require.NoError(t, solWalkErr)
	assert.Empty(t, metadataHits, "solution metadata must not use cookbook category or tags: %v", metadataHits)
}

func TestTutorialsDrift(t *testing.T) {
	t.Parallel()

	root := findProjectRoot()
	tutorialsDir := filepath.Join(root, "examples", "solutions", "tutorials")
	filesDir := filepath.Join(tutorialsDir, "files")
	docsDir := filepath.Join(root, "docs")
	solPath := filepath.Join(tutorialsDir, "solution.yaml")
	lockPath := filepath.Join(tutorialsDir, "solution.lock")

	checkDocsNoUnbundledExamplesCLI(t, root)
	checkDocsCLIGrammar(t, root)

	summary, err := docsync.CheckDir(filesDir, docsDir)
	require.NoError(t, err, "tutorial documentation blocks must match canonical files under examples/solutions/tutorials/files")
	assert.Empty(t, summary.DriftedFiles)
	assert.GreaterOrEqual(t, summary.SyncedMarkers, minSyncedTutorialMarker)

	refSummary, refErr := docsync.CheckReferenceDir(filepath.Join(docsDir, "reference"))
	require.NoError(t, refErr, "generated reference pages under docs/reference must match live codebase")
	assert.Empty(t, refSummary.DriftedFiles)
	assert.Equal(t, len(docsync.ReferenceFilenames()), refSummary.CheckedFiles)

	rawSol, err := os.ReadFile(solPath)
	require.NoError(t, err)
	var sol solution.Solution
	require.NoError(t, sol.UnmarshalFromBytes(rawSol), "tutorials solution.yaml must unmarshal cleanly")
	assert.Equal(t, "scafctl-tutorials", sol.Metadata.Name)
	assert.Equal(t, "learning", sol.Metadata.Category)
	require.NotNil(t, sol.Metadata.Usage)
	require.NotEmpty(t, sol.Metadata.Usage.Examples)
	for _, ex := range sol.Metadata.Usage.Examples {
		assert.Contains(t, ex.Command, "scafctl run solution scafctl-tutorials")
		assert.NotContains(t, ex.Command, "run solution tutorials")
	}
	require.FileExists(t, lockPath, "tutorials solution.lock must be committed")

	env := isolatedTutorialTestEnv(t)

	usageOut, usageErr, usageCode := runScafctlWithEnvInDir(t, t.TempDir(), env, "get", "solution", "-f", solPath, "--usage", "-o", "json")
	require.Equal(t, 0, usageCode, "tutorials get solution --usage failed:\n%s\n%s", usageOut, usageErr)
	var usageDoc struct {
		Name     string `json:"name"`
		Run      string `json:"run"`
		Examples []struct {
			Command string `json:"command"`
		} `json:"examples"`
	}
	require.NoError(t, json.Unmarshal([]byte(usageOut), &usageDoc))
	assert.Equal(t, "scafctl-tutorials", usageDoc.Name)
	assert.Contains(t, usageDoc.Run, "run solution -f")
	require.NotEmpty(t, usageDoc.Examples)
	for _, ex := range usageDoc.Examples {
		assert.Contains(t, ex.Command, "scafctl run solution scafctl-tutorials")
		assert.NotContains(t, ex.Command, "run solution tutorials")
	}

	valOut, valErr, valCode := runScafctlWithEnvInDir(t, t.TempDir(), env, "validate", "--strict", "-f", solPath)
	require.Equal(t, 0, valCode, "tutorials solution validate --strict failed:\n%s\n%s", valOut, valErr)

	testOut, testErr, testCode := runScafctlWithTimeout(t, tutorialsSuiteTimeout, t.TempDir(), nil, env, "test", "-f", solPath)
	require.Equal(t, 0, testCode, "tutorials solution functional tests failed:\n%s\n%s", testOut, testErr)

	// 1. Default run writes all tracks to ./scafctl-tutorials/ and renders .md.tpl -> .md without leaking .tpl files.
	defaultWork := t.TempDir()
	out, errOut, code := runScafctlWithEnvInDir(t, defaultWork, env, "run", "solution", "-f", solPath)
	require.Equal(t, 0, code, "default tutorials run failed:\n%s\n%s", out, errOut)

	wsDir := filepath.Join(defaultWork, "scafctl-tutorials")
	rootReadmePath := filepath.Join(wsDir, "README.md")
	require.FileExists(t, rootReadmePath)
	rootReadmeBytes, err := os.ReadFile(rootReadmePath)
	require.NoError(t, err)
	assert.Contains(t, string(rootReadmeBytes), "run solution scafctl-tutorials")
	assert.NotContains(t, string(rootReadmeBytes), "run solution tutorials")
	require.FileExists(t, filepath.Join(wsDir, "getting-started", "01-getting-started", "hello.yaml"))
	require.FileExists(t, filepath.Join(wsDir, "getting-started", "01-getting-started", "action-deps.yaml"))
	require.FileExists(t, filepath.Join(wsDir, "getting-started", "02-scaffolding", "my-app.yaml"))
	require.FileExists(t, filepath.Join(wsDir, "getting-started", "02-scaffolding", "project-generator.yaml"))

	var expectedTracks []string
	err = filepath.WalkDir(filesDir, func(path string, d iofs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() || d.Name() != "README.md.tpl" {
			return nil
		}
		rel, relErr := filepath.Rel(filesDir, path)
		if relErr != nil {
			return relErr
		}
		relSlash := filepath.ToSlash(rel)
		if relSlash == "README.md.tpl" {
			return nil
		}
		expectedTracks = append(expectedTracks, strings.TrimSuffix(relSlash, "/README.md.tpl"))
		return nil
	})
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(expectedTracks), minTutorialTracks, "expected dynamically discovered tutorial tracks")
	for _, track := range expectedTracks {
		renderedReadme := filepath.Join(wsDir, filepath.FromSlash(track), "README.md")
		info, statErr := os.Stat(renderedReadme)
		require.NoError(t, statErr, "rendered README.md missing for track %s", track)
		assert.Positive(t, info.Size(), "rendered README.md must be non-empty for track %s", track)
	}

	var leakedTemplates []string
	err = filepath.WalkDir(wsDir, func(path string, d iofs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if !d.IsDir() && strings.HasSuffix(d.Name(), ".md.tpl") {
			leakedTemplates = append(leakedTemplates, path)
		}
		return nil
	})
	require.NoError(t, err)
	assert.Empty(t, leakedTemplates, "unrendered .md.tpl files must not be written into materialized workspace")

	// 2. Single-track and category-track runs with --output-dir write only selected tracks.
	singleOut := filepath.Join(t.TempDir(), "single-track")
	out, errOut, code = runScafctlWithEnvInDir(t, t.TempDir(), env, "run", "solution", "-f", solPath, "track=getting-started/01-getting-started", "--output-dir", singleOut)
	require.Equal(t, 0, code, "single-track tutorials run failed:\n%s\n%s", out, errOut)
	require.FileExists(t, filepath.Join(singleOut, "getting-started", "01-getting-started", "hello.yaml"))
	assert.NoFileExists(t, filepath.Join(singleOut, "README.md"))
	assert.NoDirExists(t, filepath.Join(singleOut, "getting-started", "02-scaffolding"))

	catOut := filepath.Join(t.TempDir(), "category-track")
	out, errOut, code = runScafctlWithEnvInDir(t, t.TempDir(), env, "run", "solution", "-f", solPath, "track=getting-started", "--output-dir", catOut)
	require.Equal(t, 0, code, "category-track tutorials run failed:\n%s\n%s", out, errOut)
	require.FileExists(t, filepath.Join(catOut, "getting-started", "01-getting-started", "hello.yaml"))
	require.FileExists(t, filepath.Join(catOut, "getting-started", "02-scaffolding", "my-app.yaml"))
	assert.NoFileExists(t, filepath.Join(catOut, "README.md"))

	// 3. Clean action refuses --output-dir . and directories containing .git.
	keepWork := t.TempDir()
	keepFile := filepath.Join(keepWork, "keep.txt")
	require.NoError(t, os.WriteFile(keepFile, []byte("keep\n"), 0o600))
	_, cleanErr, cleanCode := runScafctlWithEnvInDir(t, keepWork, env, "run", "solution", "-f", solPath, "-a", "clean", "--output-dir", ".")
	require.NotEqual(t, 0, cleanCode, "clean --output-dir . must refuse to run")
	assert.Contains(t, cleanErr, "refusing to clean")
	require.FileExists(t, keepFile)

	gitDirOut := filepath.Join(t.TempDir(), "git-repo")
	require.NoError(t, os.MkdirAll(filepath.Join(gitDirOut, ".git"), 0o755))
	_, gitCleanErr, gitCleanCode := runScafctlWithEnvInDir(t, t.TempDir(), env, "run", "solution", "-f", solPath, "-a", "clean", "--output-dir", gitDirOut)
	require.NotEqual(t, 0, gitCleanCode, "clean on directory containing .git must refuse to run")
	assert.Contains(t, gitCleanErr, "refusing to clean")
	require.DirExists(t, filepath.Join(gitDirOut, ".git"))

	// 4. Clean action removes the generated default workspace directory cleanly and is idempotent.
	out, errOut, code = runScafctlWithEnvInDir(t, defaultWork, env, "run", "solution", "-f", solPath, "-a", "clean")
	require.Equal(t, 0, code, "clean tutorials workspace failed:\n%s\n%s", out, errOut)
	assert.NoDirExists(t, wsDir)

	out, errOut, code = runScafctlWithEnvInDir(t, defaultWork, env, "run", "solution", "-f", solPath, "-a", "clean")
	require.Equal(t, 0, code, "idempotent second clean tutorials workspace failed:\n%s\n%s", out, errOut)
	assert.NoDirExists(t, wsDir)

	// 5. All standalone bundled lab solutions with inline or composed functional test suites pass scafctl test.
	labFixturesDir := t.TempDir()
	require.NoError(t, copyDir(filesDir, labFixturesDir))

	labSolutions, err := discoverTutorialLabSolutions(labFixturesDir)
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(labSolutions), minTutorialLabSolutions, "expected at least %d standalone lab solutions with tests, got %v", minTutorialLabSolutions, labSolutions)
	assert.Contains(t, labSolutions, "core/functional-testing/compose-demo/solution.yaml")
	assert.NotContains(t, labSolutions, "core/functional-testing/compose-demo/tests/smoke.yaml")
	assert.NotContains(t, labSolutions, "core/functional-testing/compose-demo/tests/validation.yaml")
	assert.NotContains(t, labSolutions, "core/linting/broken-solution.yaml")

	for _, relSol := range labSolutions {
		labSolPath := filepath.Join(labFixturesDir, filepath.FromSlash(relSol))
		labEnv := isolatedTutorialTestEnv(t)
		labOut, labErr, labCode := runScafctlWithTimeout(t, tutorialLabTestTimeout, t.TempDir(), nil, labEnv, "test", "-f", labSolPath)
		require.Equal(t, 0, labCode, "lab solution tests failed for %s:\n%s\n%s", relSol, labOut, labErr)
	}

	// 6. Packaging into an isolated local catalog publishes and resolves under scafctl-tutorials.
	t.Run("local catalog packaging and lookup", func(t *testing.T) {
		t.Parallel()

		pkgEnv := isolatedCatalogEnv(t)
		pkgOut, pkgErr, pkgCode := runScafctlWithEnvInDir(t, t.TempDir(), pkgEnv, "package", "solution", "-f", solPath, "--strict", "--skip-lint", "--skip-tests", "--no-vendor")
		require.Equal(t, 0, pkgCode, "package solution failed:\n%s\n%s", pkgOut, pkgErr)

		catUsageOut, catUsageErr, catUsageCode := runScafctlWithEnvInDir(t, t.TempDir(), pkgEnv, "get", "solution", "scafctl-tutorials", "--usage", "-o", "json")
		require.Equal(t, 0, catUsageCode, "get solution scafctl-tutorials --usage failed:\n%s\n%s", catUsageOut, catUsageErr)
		var catUsage struct {
			Name string `json:"name"`
			Run  string `json:"run"`
		}
		require.NoError(t, json.Unmarshal([]byte(catUsageOut), &catUsage))
		assert.Equal(t, "scafctl-tutorials", catUsage.Name)
		assert.Equal(t, "scafctl run solution scafctl-tutorials", catUsage.Run)
	})
}
