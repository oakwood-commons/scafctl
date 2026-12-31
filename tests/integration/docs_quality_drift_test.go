// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package integration

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/provider/builtin"
	"github.com/oakwood-commons/scafctl/pkg/provider/official"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
	"mvdan.cc/sh/v3/syntax"
)

type docCodeFence struct {
	Lang       string
	Attrs      string
	StartLine  int
	Lines      []string
	InToggle   bool
	TogglePane string
}

var (
	shellToggleOpenRe  = regexp.MustCompile(`\{\{<\s*shell-toggle\s*>\}\}`)
	shellToggleCloseRe = regexp.MustCompile(`\{\{<\s*/shell-toggle\s*>\}\}`)
	shellPaneOpenRe    = regexp.MustCompile(`\{\{<\s*shell-pane\s+"([^"]+)"\s*>\}\}`)
	shellPaneCloseRe   = regexp.MustCompile(`\{\{<\s*/shell-pane\s*>\}\}`)
	mermaidListLabelRe = regexp.MustCompile(`"(?:[^"]|<br\s*/?>)*\b1\.\s+[^"]*"`)
	asciiBoxRe         = regexp.MustCompile(`(\+[=-]{3,}\+|┌[─┬]+┐|╔[═╦]+╗)`)
	hlLinesAttrRe      = regexp.MustCompile(`hl_lines=\[([^\]]+)\]`)
	hlLinesRangeRe     = regexp.MustCompile(`"(\d+)-(\d+)"|(\d+)`)
	tutorialOpenRe     = regexp.MustCompile(`<!--\s*tutorial-file:\s*([^\s>]+)([^>]*)-->`)
	tutorialCloseRe    = regexp.MustCompile(`<!--\s*/tutorial-file\s*-->`)
	inlineVarAssignRe  = regexp.MustCompile(`^\s*[A-Za-z_][A-Za-z0-9_]*=[^= ]+\s+\S`)
	exportVarRe        = regexp.MustCompile(`^\s*export\s+[A-Za-z_]`)
	singleQuotedJSONRe = regexp.MustCompile(`'[^']*"[^']*'|'\\''`)
	bashVarExpandRe    = regexp.MustCompile(`\$\(|\$\{?[A-Za-z_][A-Za-z0-9_]*\}?`)
	unixPipeFilterRe   = regexp.MustCompile(`\|\s*(grep|jq|cat|head|tail|sed|awk|xargs|tr)\b`)
	wordCurlRe         = regexp.MustCompile(`(?:^|[\s;|&])curl(?:\s|$)`)
	wordChmodRe        = regexp.MustCompile(`(?:^|[\s;|&])chmod(?:\s|$)`)
	interactiveFlagRe  = regexp.MustCompile(`(?:^|\s)(?:-i(?:\s|$)|--interactive\b|--interactive-params\b)`)
	mdRelLinkRe        = regexp.MustCompile(`!?\[[^\]]*\]\(([^)\s]+)`)
	designEmojiRe      = regexp.MustCompile(`[✅❌]`)
	designLintCmdRe    = regexp.MustCompile(`\bscafctl\s+lint(?:\s|$)`)
)

func openDocsRoot(t *testing.T, docsDir string) *os.Root {
	t.Helper()
	docsRoot, err := os.OpenRoot(docsDir)
	require.NoError(t, err)
	t.Cleanup(func() { _ = docsRoot.Close() })
	return docsRoot
}

func hasDocsExamplesDir(docsRoot *os.Root) bool {
	info, err := docsRoot.Stat("examples")
	return err == nil && info.IsDir()
}

func collectDocsInSections(t *testing.T, docsRoot *os.Root, sections []string) []string {
	t.Helper()
	rootFS := docsRoot.FS()
	var files []string
	for _, rawSec := range sections {
		sec := filepath.ToSlash(rawSec)
		if _, err := fs.Stat(rootFS, sec); os.IsNotExist(err) {
			continue
		}
		err := fs.WalkDir(rootFS, sec, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if !d.IsDir() && strings.EqualFold(filepath.Ext(d.Name()), ".md") {
				files = append(files, path)
			}
			return nil
		})
		require.NoError(t, err)
	}
	return files
}

func extractDocCodeFences(content string) []docCodeFence {
	normalized := strings.ReplaceAll(content, "\r\n", "\n")
	lines := strings.Split(normalized, "\n")

	var fences []docCodeFence
	inToggle := false
	pane := ""
	inFence := false
	var fenceChar byte
	fenceLen := 0
	var cur docCodeFence

	for idx, line := range lines {
		lineNum := idx + 1
		trimmed := strings.TrimSpace(line)

		if !inFence {
			if shellToggleOpenRe.MatchString(trimmed) {
				inToggle = true
				pane = ""
			} else if shellToggleCloseRe.MatchString(trimmed) {
				inToggle = false
				pane = ""
			}
			if m := shellPaneOpenRe.FindStringSubmatch(trimmed); len(m) == 2 {
				pane = strings.ToLower(m[1])
			} else if shellPaneCloseRe.MatchString(trimmed) {
				pane = ""
			}

			if m := fenceOpenRe.FindStringSubmatch(line); m != nil {
				marker := m[2]
				info := strings.TrimSpace(m[3])
				if marker == "" {
					marker = m[4]
					info = strings.TrimSpace(m[5])
				}
				lang := ""
				attrs := ""
				if info != "" {
					fields := strings.Fields(info)
					lang = strings.ToLower(fields[0])
					if len(fields) > 1 {
						attrs = strings.TrimSpace(info[len(fields[0]):])
					}
				}
				inFence = true
				fenceChar = marker[0]
				fenceLen = len(marker)
				cur = docCodeFence{
					Lang:       lang,
					Attrs:      attrs,
					StartLine:  lineNum,
					InToggle:   inToggle,
					TogglePane: pane,
				}
			}
			continue
		}

		if isClosingMarkdownFence(trimmed, fenceChar, fenceLen) {
			fences = append(fences, cur)
			inFence = false
			continue
		}
		cur.Lines = append(cur.Lines, line)
	}
	return fences
}

func TestDocsMermaidQuality(t *testing.T) {
	t.Parallel()

	root := findProjectRoot()
	docsDir := filepath.Join(root, "docs")
	docsRoot := openDocsRoot(t, docsDir)
	hasExamples := hasDocsExamplesDir(docsRoot)

	// 1. Validate assets/mermaid.json scales cleanly without squishing wide SVGs.
	mermaidCfgPath := filepath.Join(root, "assets", "mermaid.json")
	cfgRaw, err := os.ReadFile(mermaidCfgPath)
	require.NoError(t, err)

	var cfg struct {
		Flowchart struct {
			UseMaxWidth *bool `json:"useMaxWidth"`
		} `json:"flowchart"`
		Sequence struct {
			UseMaxWidth *bool `json:"useMaxWidth"`
		} `json:"sequence"`
	}
	require.NoError(t, json.Unmarshal(cfgRaw, &cfg))
	require.NotNil(t, cfg.Flowchart.UseMaxWidth)
	assert.False(t, *cfg.Flowchart.UseMaxWidth, "assets/mermaid.json flowchart.useMaxWidth must be false")
	require.NotNil(t, cfg.Sequence.UseMaxWidth)
	assert.False(t, *cfg.Sequence.UseMaxWidth, "assets/mermaid.json sequence.useMaxWidth must be false")

	sections := []string{"concepts", "guides", "reference"}
	if hasExamples {
		sections = append(sections, "getting-started", "examples")
	}
	files := collectDocsInSections(t, docsRoot, sections)

	var violations []string
	for _, docRel := range files {
		rel := "docs/" + docRel
		raw, readErr := docsRoot.ReadFile(docRel)
		require.NoError(t, readErr)

		for _, fence := range extractDocCodeFences(string(raw)) {
			body := strings.Join(fence.Lines, "\n")
			if fence.Lang == "mermaid" {
				if strings.Contains(body, "block-beta") {
					violations = append(violations, rel+":"+strconv.Itoa(fence.StartLine)+": experimental block-beta diagram is disallowed")
				}
				if mermaidListLabelRe.MatchString(body) {
					violations = append(violations, rel+":"+strconv.Itoa(fence.StartLine)+`: numbered list label ("1. ...") triggers Mermaid Unsupported markdown error`)
				}
				if hasOverlongTopLevelLRChain(fence.Lines) {
					violations = append(violations, rel+":"+strconv.Itoa(fence.StartLine)+": top-level flowchart LR chain exceeds 4 horizontal nodes; split into subgraphs")
				}
				continue
			}

			// Non-Mermaid fences (excluding CLI command output captures) must not hold ASCII architecture boxes.
			if fence.Lang != "output" && asciiBoxRe.MatchString(body) {
				violations = append(violations, rel+":"+strconv.Itoa(fence.StartLine)+": ASCII-art box diagram found; convert to Mermaid")
			}
		}
	}
	assert.Empty(t, violations, "Mermaid and diagram quality violations:\n%s", strings.Join(violations, "\n"))
}

var (
	mermaidEdgeSplitRe = regexp.MustCompile(`(?:<-->|---|-->|--\s*"[^"]*"\s*-->)`)
	mermaidNodeLeadRe  = regexp.MustCompile(`^(?:\|[^|]*\|\s*)?([A-Za-z0-9_]+)(?:\s*[\[\(\{<"]|\s*$)`)
)

// hasOverlongTopLevelLRChain flags top-level horizontal `flowchart LR` / `graph LR`
// diagrams whose longest connected horizontal chain exceeds 4 nodes outside subgraphs.
func hasOverlongTopLevelLRChain(lines []string) bool {
	header := ""
	headerIdx := -1
	for i, rawLine := range lines {
		st := strings.TrimSpace(rawLine)
		if st == "" || strings.HasPrefix(st, "%%") {
			continue
		}
		header = st
		headerIdx = i
		break
	}
	if headerIdx < 0 || (!strings.HasPrefix(header, "flowchart LR") && !strings.HasPrefix(header, "graph LR")) {
		return false
	}

	const maxTopLevelLRChainNodes = 4

	adj := make(map[string][]string)
	nodes := make(map[string]struct{})
	subgraphDepth := 0
	for _, rawLine := range lines[headerIdx+1:] {
		st := strings.TrimSpace(rawLine)
		if st == "" || strings.HasPrefix(st, "%%") || strings.HasPrefix(st, "classDef ") || strings.HasPrefix(st, "class ") || strings.HasPrefix(st, "direction ") {
			continue
		}
		if strings.HasPrefix(st, "subgraph ") {
			subgraphDepth++
			continue
		}
		if st == "end" {
			if subgraphDepth > 0 {
				subgraphDepth--
			}
			continue
		}
		if subgraphDepth > 0 {
			continue
		}

		parts := mermaidEdgeSplitRe.Split(st, -1)
		var ids []string
		for _, part := range parts {
			p := strings.TrimSpace(part)
			if m := mermaidNodeLeadRe.FindStringSubmatch(p); len(m) == 2 {
				ids = append(ids, m[1])
				nodes[m[1]] = struct{}{}
			}
		}
		for i := 0; i+1 < len(ids); i++ {
			u, v := ids[i], ids[i+1]
			if !slices.Contains(adj[u], v) {
				adj[u] = append(adj[u], v)
			}
		}
	}

	onStack := make(map[string]bool, len(nodes))
	safeRemaining := make(map[string]int, len(nodes))

	var exceedsLimit func(string, int) (exceeds bool, remaining int, cycled bool)
	exceedsLimit = func(u string, depth int) (bool, int, bool) {
		if depth > maxTopLevelLRChainNodes {
			return true, 0, false
		}
		if rem, ok := safeRemaining[u]; ok {
			return depth+rem-1 > maxTopLevelLRChainNodes, rem, false
		}

		onStack[u] = true
		maxRem := 1
		sawCycle := false
		for _, v := range adj[u] {
			if onStack[v] {
				sawCycle = true
				continue
			}
			ex, childRem, childCycled := exceedsLimit(v, depth+1)
			if ex {
				onStack[u] = false
				return true, 0, false
			}
			if childCycled {
				sawCycle = true
			}
			if 1+childRem > maxRem {
				maxRem = 1 + childRem
			}
		}
		onStack[u] = false
		if !sawCycle {
			safeRemaining[u] = maxRem
		}
		return false, maxRem, sawCycle
	}

	for _, n := range slices.Sorted(maps.Keys(nodes)) {
		if ex, _, _ := exceedsLimit(n, 1); ex {
			return true
		}
	}
	return false
}

func TestHasOverlongTopLevelLRChain(t *testing.T) {
	t.Parallel()

	assert.True(t, hasOverlongTopLevelLRChain([]string{
		"flowchart LR",
		`  A["1"] --> B["2"] --> C["3"] --> D["4"] --> E["5"]`,
	}))
	assert.False(t, hasOverlongTopLevelLRChain([]string{
		"flowchart LR",
		`  A["1"] --> B["2"] --> C["3"] --> D["4"]`,
	}))
	assert.False(t, hasOverlongTopLevelLRChain([]string{
		"flowchart LR",
		`  A["Start"] --> B["Branch 1"]`,
		`  A --> C["Branch 2"]`,
		`  A --> D["Branch 3"]`,
		`  B --> E["End"]`,
		`  C --> E`,
		`  D --> E`,
	}))
	assert.False(t, hasOverlongTopLevelLRChain([]string{
		"flowchart LR",
		`  A["One"] --> B["Two"] --> C["Three"]`,
		`  D["Four"] --> E["Five"] --> F["Six"]`,
	}))
	assert.False(t, hasOverlongTopLevelLRChain([]string{
		"flowchart LR",
		`  A["Editor"] <-->|"RPC"| B["Server"]`,
		`  B -- "events" --> C["Engine"]`,
		`  C --> D["Result"]`,
	}))
	assert.False(t, hasOverlongTopLevelLRChain([]string{
		"flowchart LR",
		`  A --> B1`, `  A --> B2`, `  A --> B3`, `  A --> B4`,
		`  B1 --> C1`, `  B1 --> C2`, `  B2 --> C1`, `  B2 --> C2`,
		`  B3 --> C3`, `  B3 --> C4`, `  B4 --> C3`, `  B4 --> C4`,
		`  C1 --> D`, `  C2 --> D`, `  C3 --> D`, `  C4 --> D`,
	}))
	assert.True(t, hasOverlongTopLevelLRChain([]string{
		"flowchart LR",
		`  A --> B1`, `  A --> B2`,
		`  B1 --> C1`, `  B1 --> C2`, `  B2 --> C1`, `  B2 --> C2`,
		`  C1 --> D`, `  C2 --> D`,
		`  D --> E`,
	}))
}

func TestDocsHighlightLinesBoundsAndSelectors(t *testing.T) {
	t.Parallel()

	root := findProjectRoot()
	docsDir := filepath.Join(root, "docs")
	docsRoot := openDocsRoot(t, docsDir)
	hasExamples := hasDocsExamplesDir(docsRoot)

	var violations []string
	err := fs.WalkDir(docsRoot.FS(), ".", func(docRel string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() || !strings.EqualFold(filepath.Ext(d.Name()), ".md") {
			return nil
		}
		rel := "docs/" + docRel
		raw, readErr := docsRoot.ReadFile(docRel)
		if readErr != nil {
			return readErr
		}
		text := strings.ReplaceAll(string(raw), "\r\n", "\n")

		// 1. Validate every {hl_lines=[...]} fence bounds & non-blank target lines.
		for _, fence := range extractDocCodeFences(text) {
			m := hlLinesAttrRe.FindStringSubmatch(fence.Attrs)
			if len(m) != 2 {
				continue
			}
			matches := hlLinesRangeRe.FindAllStringSubmatch(m[1], -1)
			if len(matches) == 0 {
				violations = append(violations, rel+":"+strconv.Itoa(fence.StartLine)+": empty hl_lines attribute")
				continue
			}
			hasNonBlank := false
			for _, rm := range matches {
				if rm[1] != "" && rm[2] != "" {
					lo, _ := strconv.Atoi(rm[1])
					hi, _ := strconv.Atoi(rm[2])
					if lo < 1 || hi < lo || hi > len(fence.Lines) {
						violations = append(violations, rel+":"+strconv.Itoa(fence.StartLine)+": out-of-bounds hl_lines range")
						continue
					}
					for idx := lo; idx <= hi; idx++ {
						if strings.TrimSpace(fence.Lines[idx-1]) != "" {
							hasNonBlank = true
						}
					}
				} else if rm[3] != "" {
					n, _ := strconv.Atoi(rm[3])
					if n < 1 || n > len(fence.Lines) {
						violations = append(violations, rel+":"+strconv.Itoa(fence.StartLine)+": out-of-bounds hl_lines line "+rm[3])
						continue
					}
					if strings.TrimSpace(fence.Lines[n-1]) != "" {
						hasNonBlank = true
					}
				}
			}
			if !hasNonBlank {
				violations = append(violations, rel+":"+strconv.Itoa(fence.StartLine)+": hl_lines only points to blank lines")
			}
		}

		// 2. Tutorial-file markers carrying {hl_lines=...} in guides (and getting-started when docs/examples exists) must declare hl=.
		enforceSelector := strings.HasPrefix(rel, "docs/guides/") || (hasExamples && strings.HasPrefix(rel, "docs/getting-started/"))
		if enforceSelector {
			lines := strings.Split(text, "\n")
			inFence := false
			var fChar byte
			fLen := 0
			inMarker := false
			hasHLSelector := false
			checkedOpenFence := false
			markerLine := 0
			for i, l := range lines {
				if !inFence {
					if m := tutorialOpenRe.FindStringSubmatch(l); m != nil {
						inMarker = true
						hasHLSelector = strings.Contains(m[2], "hl=")
						checkedOpenFence = false
						markerLine = i + 1
						continue
					}
					if tutorialCloseRe.MatchString(l) {
						inMarker = false
						continue
					}
					if m := fenceOpenRe.FindStringSubmatch(l); m != nil {
						marker := m[2]
						info := strings.TrimSpace(m[3])
						if marker == "" {
							marker = m[4]
							info = strings.TrimSpace(m[5])
						}
						if inMarker && !checkedOpenFence {
							checkedOpenFence = true
							if hlLinesAttrRe.MatchString(info) && !hasHLSelector {
								violations = append(violations, rel+":"+strconv.Itoa(markerLine)+": tutorial-file block with hl_lines must declare declarative hl= selector")
							}
						}
						inFence = true
						fChar = marker[0]
						fLen = len(marker)
					}
				} else if isClosingMarkdownFence(strings.TrimSpace(l), fChar, fLen) {
					inFence = false
				}
			}
		}
		return nil
	})
	require.NoError(t, err)
	assert.Empty(t, violations, "hl_lines bounds and selector violations:\n%s", strings.Join(violations, "\n"))
}

func TestDocsShellToggleAndSyntaxParity(t *testing.T) {
	t.Parallel()

	root := findProjectRoot()
	docsDir := filepath.Join(root, "docs")
	docsRoot := openDocsRoot(t, docsDir)
	hasExamples := hasDocsExamplesDir(docsRoot)

	strictSections := []string{"guides", "concepts"}
	if hasExamples {
		strictSections = append(strictSections, "getting-started", "examples")
	}
	strictFiles := collectDocsInSections(t, docsRoot, strictSections)

	toggleSections := []string{"guides", "concepts", "reference"}
	if hasExamples {
		toggleSections = append(toggleSections, "getting-started", "examples")
	}
	toggleFiles := collectDocsInSections(t, docsRoot, toggleSections)

	var violations []string
	shParser := syntax.NewParser(syntax.Variant(syntax.LangBash))

	type psSample struct {
		Loc  string `json:"loc"`
		Code string `json:"code"`
	}
	var psSamples []psSample

	// 1. Check untoggled shell fences in guides/concepts (and getting-started when docs/examples exists) for Bash-only idioms.
	for _, docRel := range strictFiles {
		rel := "docs/" + docRel
		raw, err := docsRoot.ReadFile(docRel)
		require.NoError(t, err)

		for _, fence := range extractDocCodeFences(string(raw)) {
			if fence.Lang != "shell" && fence.Lang != "bash" && fence.Lang != "sh" && fence.Lang != "zsh" {
				continue
			}
			if fence.InToggle {
				continue
			}
			for _, line := range fence.Lines {
				st := strings.TrimSpace(line)
				if st == "" || strings.HasPrefix(st, "#") {
					continue
				}
				if reason := detectBashOnlyLine(line); reason != "" {
					violations = append(violations, rel+":"+strconv.Itoa(fence.StartLine)+": untoggled "+fence.Lang+" fence uses Bash-only syntax ("+reason+"); wrap in {{< shell-toggle >}} or keep shell-neutral")
					break
				}
			}
		}
	}

	// 2. Check all shell-toggle blocks have both bash and powershell panes, and AST-parse both.
	for _, docRel := range toggleFiles {
		rel := "docs/" + docRel
		raw, err := docsRoot.ReadFile(docRel)
		require.NoError(t, err)
		text := strings.ReplaceAll(string(raw), "\r\n", "\n")

		// Check pane pairing on every shell-toggle shortcode block.
		searchPos := 0
		for {
			openLoc := shellToggleOpenRe.FindStringIndex(text[searchPos:])
			if openLoc == nil {
				break
			}
			start := searchPos + openLoc[0]
			closeLoc := shellToggleCloseRe.FindStringIndex(text[start:])
			if closeLoc == nil {
				violations = append(violations, rel+": unclosed {{< shell-toggle >}}")
				break
			}
			block := text[start : start+closeLoc[1]]
			hasBash := strings.Contains(block, `shell-pane "bash"`)
			hasPS := strings.Contains(block, `shell-pane "powershell"`)
			if !hasBash || !hasPS {
				ln := strings.Count(text[:start], "\n") + 1
				violations = append(violations, rel+":"+strconv.Itoa(ln)+": shell-toggle must define both bash and powershell panes")
			}
			searchPos = start + closeLoc[1]
		}

		// Collect AST checks on toggle panes (and bash fences in guides/concepts).
		for _, fence := range extractDocCodeFences(text) {
			code := strings.Join(fence.Lines, "\n")
			if fence.InToggle && fence.TogglePane == "bash" && (fence.Lang == "bash" || fence.Lang == "sh" || fence.Lang == "shell") {
				if _, parseErr := shParser.Parse(strings.NewReader(code), ""); parseErr != nil {
					violations = append(violations, rel+":"+strconv.Itoa(fence.StartLine)+": bash syntax error: "+parseErr.Error())
				}
			}
			if fence.InToggle && fence.TogglePane == "powershell" && fence.Lang == "powershell" {
				psSamples = append(psSamples, psSample{
					Loc:  rel + ":" + strconv.Itoa(fence.StartLine),
					Code: code,
				})
			}
		}
	}

	// 3. Batch-validate all PowerShell panes using pwsh AST parser when installed.
	if pwshPath, lookErr := exec.LookPath("pwsh"); lookErr == nil && len(psSamples) > 0 {
		payload, err := json.Marshal(psSamples)
		require.NoError(t, err)
		psCmd := `$items = $input | Out-String | ConvertFrom-Json
foreach ($item in $items) {
    $tokens = $null
    $errors = $null
    $null = [System.Management.Automation.Language.Parser]::ParseInput($item.code, [ref]$tokens, [ref]$errors)
    foreach ($e in $errors) {
        Write-Output ("{0}: {1}" -f $item.loc, $e.Message)
    }
}`
		cmd := exec.CommandContext(t.Context(), pwshPath, "-NoProfile", "-NonInteractive", "-Command", psCmd)
		cmd.Stdin = bytes.NewReader(payload)
		var out bytes.Buffer
		var errBuf bytes.Buffer
		cmd.Stdout = &out
		cmd.Stderr = &errBuf
		runErr := cmd.Run()
		require.NoError(t, runErr, "pwsh AST check failed: %s", errBuf.String())
		for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
			if strings.TrimSpace(line) != "" {
				violations = append(violations, "powershell syntax error: "+line)
			}
		}
	}

	assert.Empty(t, violations, "Shell toggle and syntax parity violations:\n%s", strings.Join(violations, "\n"))
}

func detectBashOnlyLine(line string) string {
	trimmed := strings.TrimRight(line, " \t")
	if strings.HasSuffix(trimmed, `\`) {
		return "backslash continuation"
	}
	if exportVarRe.MatchString(line) {
		return "export statement"
	}
	if inlineVarAssignRe.MatchString(line) {
		return "inline VAR=val assignment"
	}
	if strings.Contains(line, "/tmp/") || strings.Contains(line, "/dev/null") {
		return "unix path (/tmp or /dev/null)"
	}
	if strings.Contains(line, "<<") {
		return "heredoc"
	}
	if singleQuotedJSONRe.MatchString(line) {
		return "single-quoted string with inner double quotes or escaping"
	}
	if wordCurlRe.MatchString(line) {
		return "curl"
	}
	if wordChmodRe.MatchString(line) {
		return "chmod"
	}
	// Strip single-quoted literal args containing no inner double quotes before checking operators/env.
	unquoted := stripSimpleSingleQuotes(line)
	if strings.Contains(unquoted, "&&") || strings.Contains(unquoted, "||") {
		return "&& / || operator"
	}
	if bashVarExpandRe.MatchString(unquoted) {
		return "shell variable or $() substitution"
	}
	if unixPipeFilterRe.MatchString(unquoted) {
		return "unix pipe filter"
	}
	return ""
}

func stripSimpleSingleQuotes(s string) string {
	var b strings.Builder
	inSQ := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '\'' {
			inSQ = !inSQ
			continue
		}
		if !inSQ {
			b.WriteByte(c)
		}
	}
	return b.String()
}

func TestDocsInteractiveSingleCommandAndPreviews(t *testing.T) {
	t.Parallel()

	root := findProjectRoot()
	docsDir := filepath.Join(root, "docs")
	docsRoot := openDocsRoot(t, docsDir)
	hasExamples := hasDocsExamplesDir(docsRoot)

	sections := []string{"guides", "concepts"}
	if hasExamples {
		sections = append(sections, "getting-started", "examples")
	}
	files := collectDocsInSections(t, docsRoot, sections)

	var violations []string
	for _, docRel := range files {
		rel := "docs/" + docRel
		raw, err := docsRoot.ReadFile(docRel)
		require.NoError(t, err)

		for _, fence := range extractDocCodeFences(string(raw)) {
			if fence.Lang != "shell" && fence.Lang != "bash" && fence.Lang != "sh" && fence.Lang != "powershell" {
				continue
			}
			logical := joinLogicalCommands(fence.Lines, fence.Lang == "powershell")
			if len(logical) <= 1 {
				continue
			}
			for _, cmdLine := range logical {
				if interactiveFlagRe.MatchString(cmdLine) {
					violations = append(violations, rel+":"+strconv.Itoa(fence.StartLine)+": interactive (-i / --interactive / --interactive-params) command shares fence with other commands")
					break
				}
			}
		}
	}

	// Verify relative markdown links across owned docs resolve on disk.
	ownedSections := []string{"guides", "concepts", "reference", "contributing"}
	if hasExamples {
		ownedSections = append(ownedSections, "getting-started", "examples")
	}
	ownedFiles := collectDocsInSections(t, docsRoot, ownedSections)
	for _, docRel := range ownedFiles {
		rel := "docs/" + docRel
		dir := filepath.Dir(filepath.Join(docsDir, filepath.FromSlash(docRel)))
		raw, err := docsRoot.ReadFile(docRel)
		require.NoError(t, err)
		text := strings.ReplaceAll(string(raw), "\r\n", "\n")

		// Strip fenced code blocks before scanning links.
		inFence := false
		var fChar byte
		fLen := 0
		for lnIdx, line := range strings.Split(text, "\n") {
			tr := strings.TrimSpace(line)
			if !inFence {
				if m := fenceOpenRe.FindStringSubmatch(line); m != nil {
					marker := m[2]
					if marker == "" {
						marker = m[4]
					}
					inFence = true
					fChar = marker[0]
					fLen = len(marker)
					continue
				}
			} else {
				if isClosingMarkdownFence(tr, fChar, fLen) {
					inFence = false
				}
				continue
			}

			cleanLine := inlineCodeSpanRe.ReplaceAllString(line, "")
			for _, m := range mdRelLinkRe.FindAllStringSubmatch(cleanLine, -1) {
				target := m[1]
				if target == "" || strings.HasPrefix(target, "http://") || strings.HasPrefix(target, "https://") ||
					strings.HasPrefix(target, "mailto:") || strings.HasPrefix(target, "#") {
					continue
				}
				// Strip anchor/query
				if i := strings.IndexAny(target, "#?"); i >= 0 {
					target = target[:i]
				}
				if target == "" {
					continue
				}
				if strings.HasPrefix(target, "/images/") {
					imgPath := filepath.Join(root, "static", filepath.FromSlash(target))
					if _, statErr := os.Stat(imgPath); statErr != nil {
						violations = append(violations, rel+":"+strconv.Itoa(lnIdx+1)+": broken image link "+m[1])
					}
					continue
				}
				if strings.HasPrefix(target, "/") {
					continue
				}
				resolved := filepath.Join(dir, filepath.FromSlash(target))
				if strings.HasSuffix(target, "/") {
					resolved = filepath.Join(resolved, "_index.md")
				}
				if _, statErr := os.Stat(resolved); statErr != nil {
					violations = append(violations, rel+":"+strconv.Itoa(lnIdx+1)+": broken relative link "+m[1])
				}
			}
		}
	}

	assert.Empty(t, violations, "Interactive command split or broken link violations:\n%s", strings.Join(violations, "\n"))
}

func joinLogicalCommands(lines []string, isPS bool) []string {
	contChar := `\`
	if isPS {
		contChar = "`"
	}
	var out []string
	var cur strings.Builder
	for _, raw := range lines {
		st := strings.TrimSpace(raw)
		if st == "" || strings.HasPrefix(st, "#") {
			continue
		}
		if strings.HasSuffix(st, contChar) {
			cur.WriteString(strings.TrimSuffix(st, contChar))
			cur.WriteByte(' ')
			continue
		}
		cur.WriteString(st)
		out = append(out, cur.String())
		cur.Reset()
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}

func TestDocsTitlesRelocationAndDesignHygiene(t *testing.T) {
	t.Parallel()

	root := findProjectRoot()
	docsDir := filepath.Join(root, "docs")
	docsRoot := openDocsRoot(t, docsDir)

	// 1. No guide frontmatter title may contain "Tutorial".
	guideFiles := collectDocsInSections(t, docsRoot, []string{"guides"})
	for _, docRel := range guideFiles {
		rel := "docs/" + docRel
		raw, err := docsRoot.ReadFile(docRel)
		require.NoError(t, err)
		text := strings.ReplaceAll(string(raw), "\r\n", "\n")
		if strings.HasPrefix(text, "---\n") {
			if endIdx := strings.Index(text[4:], "\n---\n"); endIdx >= 0 {
				var fm struct {
					Title string `yaml:"title"`
				}
				require.NoError(t, yaml.Unmarshal([]byte(text[4:4+endIdx]), &fm), "frontmatter %s", rel)
				assert.NotContains(t, fm.Title, "Tutorial", "guide title in %s must drop redundant Tutorial suffix", rel)
			}
		}
	}

	// 2. Relocated provider extraction guide & preserved aliases.
	assert.NoFileExists(t, filepath.Join(docsDir, "guides", "extending", "provider-extraction-tutorial.md"))
	extractedPath := filepath.Join(docsDir, "contributing", "provider-extraction.md")
	extractedRaw, err := os.ReadFile(extractedPath)
	require.NoError(t, err)
	assert.Contains(t, string(extractedRaw), "/docs/tutorials/provider-extraction-tutorial/")
	assert.Contains(t, string(extractedRaw), "/docs/guides/extending/provider-extraction-tutorial/")

	// 3. auth-tutorial.md includes openshift.
	authRaw, err := os.ReadFile(filepath.Join(docsDir, "guides", "auth", "auth-tutorial.md"))
	require.NoError(t, err)
	assert.Contains(t, string(authRaw), "openshift")

	// 4. Unified provider-output-shapes.md covers all 20 built-in + 4 official providers and env.exists (not env.found).
	shapesRaw, err := os.ReadFile(filepath.Join(docsDir, "reference", "provider-output-shapes.md"))
	require.NoError(t, err)
	shapesStr := string(shapesRaw)
	for _, name := range builtin.ProviderNames() {
		assert.Regexp(t, `(?m)^###? `+"`"+regexp.QuoteMeta(name)+"`"+`(?:\s|$)`, shapesStr, "provider-output-shapes.md missing built-in provider section %s", name)
	}
	for _, name := range official.NewRegistry().Names() {
		assert.Regexp(t, `(?m)^###? `+"`"+regexp.QuoteMeta(name)+"`"+`(?:\s|$)`, shapesStr, "provider-output-shapes.md missing official provider section %s", name)
	}
	assert.NotContains(t, shapesStr, "| `found` |")

	// 5. Design docs (excluding *-decision.md ADRs) have zero emoji checklists or stale scafctl lint invocations.
	designFiles := collectDocsInSections(t, docsRoot, []string{"contributing/design"})
	for _, docRel := range designFiles {
		if strings.HasSuffix(docRel, "-decision.md") {
			continue
		}
		rel := "docs/" + docRel
		raw, readErr := docsRoot.ReadFile(docRel)
		require.NoError(t, readErr)
		body := string(raw)
		assert.False(t, designEmojiRe.MatchString(body), "%s must not contain emoji checklists", rel)
		assert.False(t, designLintCmdRe.MatchString(body), "%s must use scafctl validate instead of stale scafctl lint", rel)
	}
}
