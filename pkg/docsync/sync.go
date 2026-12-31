// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

// Package docsync provides deterministic, path-confined synchronization of
// fenced code blocks in tutorial markdown files from canonical payload files.
package docsync

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	iofs "io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
)

const (
	// MarkerOpenPrefix identifies the start of an HTML comment marker.
	MarkerOpenPrefix = "<!--"

	// markerKeyword is the marker tag name enforced across open and close tags.
	markerKeyword = "tutorial-file"
)

var (
	// ErrInvalidMarkerPath indicates a tutorial-file marker path failed containment
	// or syntax validation (empty, whitespace, backslash, absolute, or traversal).
	ErrInvalidMarkerPath = errors.New("invalid tutorial-file marker path")

	// ErrMalformedMarker indicates an unclosed, nested, orphaned, or inline
	// tutorial-file HTML comment marker.
	ErrMalformedMarker = errors.New("malformed tutorial-file marker")

	// ErrDriftDetected indicates one or more tutorial markdown files differ from
	// the canonical files under the tutorial payload directory.
	ErrDriftDetected = errors.New("tutorial documentation drift detected")

	// ErrUnmatchedHighlightSelector indicates a declarative hl="..." selector on a
	// tutorial-file marker matched zero non-blank lines in the target file.
	ErrUnmatchedHighlightSelector = errors.New("unmatched tutorial-file highlight selector")

	openMarkerRe  = regexp.MustCompile(`^([ \t]*)<!--\s*tutorial-file:\s*(.*?)\s*-->[ \t]*$`)
	closeMarkerRe = regexp.MustCompile(`^([ \t]*)<!--\s*/tutorial-file\s*-->[ \t]*$`)
	fenceLineRe   = regexp.MustCompile("^([ \\t]*)(`{3,}|~{3,})(.*)$")
	hlSuffixRe    = regexp.MustCompile(`\s*\{hl_lines=\[[^\]]*\]\}\s*$`)
)

// Summary reports the files inspected, updated, or drifted during a sync or check run.
type Summary struct {
	// CheckedFiles is the number of markdown files inspected under docsDir.
	CheckedFiles int
	// UpdatedFiles lists relative paths of markdown files rewritten by SyncDir.
	UpdatedFiles []string
	// DriftedFiles lists relative paths of markdown files out of sync in CheckDir.
	DriftedFiles []string
	// SyncedMarkers is the total number of tutorial-file markers processed.
	SyncedMarkers int
}

// ValidateMarkerPath validates a relative tutorial payload path from a
// tutorial-file marker before path.Clean is applied so traversal segments such
// as "a/../b" cannot be normalized away.
func ValidateMarkerPath(raw string) (string, error) {
	if raw == "" || strings.TrimSpace(raw) != raw {
		return "", fmt.Errorf("%w: empty or padded path %q", ErrInvalidMarkerPath, raw)
	}
	for _, r := range raw {
		if r == ' ' || r == '\t' || r == '\r' || r == '\n' || r < 0x20 || r == 0x7f {
			return "", fmt.Errorf("%w: whitespace or control character in %q", ErrInvalidMarkerPath, raw)
		}
	}
	if strings.ContainsRune(raw, '\\') {
		return "", fmt.Errorf("%w: backslashes are not allowed in %q", ErrInvalidMarkerPath, raw)
	}
	if strings.HasPrefix(raw, "/") {
		return "", fmt.Errorf("%w: absolute path %q is not allowed", ErrInvalidMarkerPath, raw)
	}
	if len(raw) >= 2 && raw[1] == ':' {
		return "", fmt.Errorf("%w: drive-prefixed path %q is not allowed", ErrInvalidMarkerPath, raw)
	}
	for _, seg := range strings.Split(raw, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", fmt.Errorf("%w: invalid segment %q in %q", ErrInvalidMarkerPath, seg, raw)
		}
	}
	cleaned := path.Clean(raw)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", fmt.Errorf("%w: unsafe cleaned path %q", ErrInvalidMarkerPath, raw)
	}
	return cleaned, nil
}

// SyncContent rewrites every <!-- tutorial-file: <path> --> ... <!-- /tutorial-file -->
// block in docContent using bytes returned by readSource. It preserves leading
// indentation (for nested Hugo steps/lists) and is idempotent on repeated runs.
func SyncContent(docContent, docPath string, readSource func(relPath string) ([]byte, error)) (string, int, error) {
	if readSource == nil {
		return "", 0, errors.New("readSource callback is required")
	}
	normalized := strings.ReplaceAll(docContent, "\r\n", "\n")
	lines := strings.Split(normalized, "\n")

	var out []string
	var syncedCount int

	inBlock := false
	openLineNum := 0
	openIndent := ""
	openPath := ""
	openRawAttrs := ""
	var openSelectors []hlSelector
	var blockLines []string
	var blockFenceChar byte
	var blockFenceLen int
	var blockFenceBQDepth int
	var blockFenceIndent int
	var blockSawNonBlank bool

	var outerFenceChar byte
	var outerFenceLen int
	var outerFenceBQDepth int
	var outerFenceIndent int

	for i, line := range lines {
		lineNum := i + 1

		if !inBlock {
			lineBQDepth, lineIndent, marker, info, hasFence := parseFenceLine(line)
			if outerFenceChar != 0 {
				switch {
				case lineBQDepth < outerFenceBQDepth:
					outerFenceChar = 0
					outerFenceLen = 0
					outerFenceBQDepth = 0
					outerFenceIndent = 0
				case hasFence && lineBQDepth == outerFenceBQDepth && lineIndent <= outerFenceIndent+3 && isClosingFence(marker, info, outerFenceChar, outerFenceLen):
					outerFenceChar = 0
					outerFenceLen = 0
					outerFenceBQDepth = 0
					outerFenceIndent = 0
					out = append(out, line)
					continue
				default:
					out = append(out, line)
					continue
				}
			}
			if outerFenceChar == 0 && hasFence && isOpeningFence(marker, info) {
				outerFenceChar = marker[0]
				outerFenceLen = len(marker)
				outerFenceBQDepth = lineBQDepth
				outerFenceIndent = lineIndent
				out = append(out, line)
				continue
			}
		}

		if inBlock {
			lineBQDepth, lineIndent, marker, info, hasFence := parseFenceLine(line)
			if blockFenceChar != 0 && lineBQDepth < blockFenceBQDepth {
				blockFenceChar = 0
				blockFenceLen = 0
				blockFenceBQDepth = 0
				blockFenceIndent = 0
			}
			if hasFence {
				if blockFenceChar == 0 && !blockSawNonBlank {
					if isOpeningFence(marker, info) {
						blockFenceChar = marker[0]
						blockFenceLen = len(marker)
						blockFenceBQDepth = lineBQDepth
						blockFenceIndent = lineIndent
						blockSawNonBlank = true
						blockLines = append(blockLines, line)
						continue
					}
				} else if blockFenceChar != 0 && lineBQDepth == blockFenceBQDepth && lineIndent <= blockFenceIndent+3 && isClosingFence(marker, info, blockFenceChar, blockFenceLen) {
					blockFenceChar = 0
					blockFenceLen = 0
					blockFenceBQDepth = 0
					blockFenceIndent = 0
					blockLines = append(blockLines, line)
					continue
				}
			}
			if blockFenceChar != 0 {
				blockLines = append(blockLines, line)
				continue
			}
		}

		isOpen := false
		isClose := false
		var matchIndent, matchPath string

		if m := openMarkerRe.FindStringSubmatch(line); m != nil {
			if strings.Contains(m[2], "-->") {
				return "", 0, fmt.Errorf("%w at %s:%d: invalid or inline tutorial-file marker", ErrMalformedMarker, docPath, lineNum)
			}
			isOpen = true
			matchIndent = m[1]
			matchPath = m[2]
		} else if closeMarkerRe.MatchString(line) {
			isClose = true
		} else if containsMarkerComment(line) {
			return "", 0, fmt.Errorf("%w at %s:%d: invalid or inline tutorial-file marker", ErrMalformedMarker, docPath, lineNum)
		}

		switch {
		case isOpen:
			if inBlock {
				return "", 0, fmt.Errorf("%w at %s:%d: nested tutorial-file marker (previous opened at line %d)", ErrMalformedMarker, docPath, lineNum, openLineNum)
			}
			cleanPath, selectors, rawAttrs, err := parseOpenMarkerArgs(matchPath)
			if err != nil {
				return "", 0, fmt.Errorf("%w at %s:%d: %w", ErrMalformedMarker, docPath, lineNum, err)
			}
			inBlock = true
			openLineNum = lineNum
			openIndent = matchIndent
			openPath = cleanPath
			openRawAttrs = rawAttrs
			openSelectors = selectors
			blockLines = blockLines[:0]
			blockFenceChar = 0
			blockFenceLen = 0
			blockFenceBQDepth = 0
			blockFenceIndent = 0
			blockSawNonBlank = false

		case isClose:
			if !inBlock {
				return "", 0, fmt.Errorf("%w at %s:%d: closing /tutorial-file marker without matching open marker", ErrMalformedMarker, docPath, lineNum)
			}
			srcBytes, err := readSource(openPath)
			if err != nil {
				return "", 0, fmt.Errorf("reading tutorial file %q referenced at %s:%d: %w", openPath, docPath, openLineNum, err)
			}
			rendered, err := renderSplicedBlock(openIndent, openPath, openRawAttrs, openSelectors, blockLines, srcBytes)
			if err != nil {
				return "", 0, fmt.Errorf("%s:%d (%s): %w", docPath, openLineNum, openPath, err)
			}
			out = append(out, rendered...)
			syncedCount++
			inBlock = false
			openLineNum = 0
			openIndent = ""
			openPath = ""
			openRawAttrs = ""
			openSelectors = nil
			blockLines = blockLines[:0]
			blockFenceChar = 0
			blockFenceLen = 0
			blockFenceBQDepth = 0
			blockFenceIndent = 0
			blockSawNonBlank = false

		case inBlock:
			if strings.TrimSpace(line) != "" {
				blockSawNonBlank = true
			}
			blockLines = append(blockLines, line)

		default:
			out = append(out, line)
		}
	}

	if inBlock {
		return "", 0, fmt.Errorf("%w at %s:%d: unclosed tutorial-file marker for %q", ErrMalformedMarker, docPath, openLineNum, openPath)
	}

	return strings.Join(out, "\n"), syncedCount, nil
}

// SyncDir updates every markdown document under docsDir in place from filesDir.
func SyncDir(filesDir, docsDir string) (*Summary, error) {
	return processDir(filesDir, docsDir, true)
}

// CheckDir verifies that every markdown document under docsDir matches filesDir
// without modifying any files, returning ErrDriftDetected on mismatch.
func CheckDir(filesDir, docsDir string) (*Summary, error) {
	return processDir(filesDir, docsDir, false)
}

func processDir(filesDir, docsDir string, writeUpdates bool) (*Summary, error) {
	filesRoot, err := os.OpenRoot(filesDir)
	if err != nil {
		return nil, fmt.Errorf("opening tutorial files root %q: %w", filesDir, err)
	}
	defer func() { _ = filesRoot.Close() }()

	docsRoot, err := os.OpenRoot(docsDir)
	if err != nil {
		return nil, fmt.Errorf("opening tutorial docs root %q: %w", docsDir, err)
	}
	defer func() { _ = docsRoot.Close() }()

	docPaths, err := listMarkdownFiles(docsRoot.FS())
	if err != nil {
		return nil, fmt.Errorf("listing markdown files in %q: %w", docsDir, err)
	}

	readSource := func(relPath string) ([]byte, error) {
		return filesRoot.ReadFile(filepath.FromSlash(relPath))
	}

	summary := &Summary{}
	for _, relDoc := range docPaths {
		summary.CheckedFiles++
		osRelDoc := filepath.FromSlash(relDoc)

		rawDoc, err := docsRoot.ReadFile(osRelDoc)
		if err != nil {
			return nil, fmt.Errorf("reading %q: %w", relDoc, err)
		}
		current := strings.ReplaceAll(string(rawDoc), "\r\n", "\n")

		synced, count, err := SyncContent(current, relDoc, readSource)
		if err != nil {
			return nil, err
		}
		summary.SyncedMarkers += count

		if synced == current {
			continue
		}

		if !writeUpdates {
			summary.DriftedFiles = append(summary.DriftedFiles, relDoc)
			continue
		}

		mode := os.FileMode(0o644)
		if info, statErr := docsRoot.Stat(osRelDoc); statErr == nil {
			if perm := info.Mode().Perm(); perm != 0 {
				mode = perm
			}
		}
		if err := writeConfinedFile(docsRoot, osRelDoc, []byte(synced), mode); err != nil {
			return nil, fmt.Errorf("writing %q: %w", relDoc, err)
		}
		summary.UpdatedFiles = append(summary.UpdatedFiles, relDoc)
	}

	if !writeUpdates && len(summary.DriftedFiles) > 0 {
		return summary, fmt.Errorf("%w: %s (run 'scafctl run action sync-tutorials')", ErrDriftDetected, strings.Join(summary.DriftedFiles, ", "))
	}

	return summary, nil
}

func listMarkdownFiles(fsys iofs.FS) ([]string, error) {
	var files []string
	err := iofs.WalkDir(fsys, ".", func(p string, d iofs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if p != "." && strings.HasPrefix(d.Name(), ".") {
				return iofs.SkipDir
			}
			return nil
		}
		if d.Type()&iofs.ModeSymlink != 0 {
			return nil
		}
		if strings.EqualFold(path.Ext(p), ".md") {
			files = append(files, p)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(files)
	return files, nil
}

func writeConfinedFile(root *os.Root, relPath string, data []byte, mode os.FileMode) error {
	var randBytes [8]byte
	if _, err := rand.Read(randBytes[:]); err != nil {
		return fmt.Errorf("generating temp filename entropy: %w", err)
	}
	dir := filepath.Dir(relPath)
	base := filepath.Base(relPath)
	tmpRel := fmt.Sprintf(".%s.tmp-%s", base, hex.EncodeToString(randBytes[:]))
	if dir != "." && dir != "" {
		tmpRel = filepath.Join(dir, tmpRel)
	}

	f, err := root.OpenFile(tmpRel, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	defer func() { _ = root.Remove(tmpRel) }()

	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Chmod(mode); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := root.Rename(tmpRel, relPath); err != nil {
		if runtime.GOOS != "windows" {
			return err
		}
		if fi, statErr := root.Stat(relPath); statErr == nil && !fi.IsDir() {
			if rmErr := root.Remove(relPath); rmErr != nil {
				return rmErr
			}
			if retryErr := root.Rename(tmpRel, relPath); retryErr != nil {
				return retryErr
			}
			return nil
		}
		return err
	}
	return nil
}

func parseFenceLine(line string) (bqDepth, indentCols int, marker, info string, ok bool) {
	bqDepth, rest := blockquoteDepth(line)
	m := fenceLineRe.FindStringSubmatch(rest)
	if m == nil {
		return bqDepth, 0, "", "", false
	}
	return bqDepth, indentColumns(m[1]), m[2], m[3], true
}

func blockquoteDepth(line string) (int, string) {
	depth := 0
	rest := line
	for {
		trimmed := strings.TrimLeft(rest, " \t")
		if indentColumns(rest[:len(rest)-len(trimmed)]) > 3 || !strings.HasPrefix(trimmed, ">") {
			return depth, rest
		}
		depth++
		rest = trimmed[1:]
		if strings.HasPrefix(rest, " ") || strings.HasPrefix(rest, "\t") {
			rest = rest[1:]
		}
	}
}

func indentColumns(s string) int {
	cols := 0
	for _, r := range s {
		if r == '\t' {
			cols += 4 - (cols % 4)
		} else {
			cols++
		}
	}
	return cols
}

func isOpeningFence(marker, info string) bool {
	return marker[0] != '`' || !strings.Contains(info, "`")
}

func isClosingFence(marker, info string, fenceChar byte, fenceLen int) bool {
	return fenceChar != 0 && marker[0] == fenceChar && len(marker) >= fenceLen && strings.TrimSpace(info) == ""
}

func containsMarkerComment(line string) bool {
	return strings.Contains(line, MarkerOpenPrefix) && strings.Contains(line, markerKeyword)
}

type hlSelectorKind int

const (
	hlSelectorSubstring hlSelectorKind = iota
	hlSelectorBlock
	hlSelectorRange
)

type hlSelector struct {
	raw       string
	kind      hlSelectorKind
	substr    string
	endSubstr string
}

func parseOpenMarkerArgs(raw string) (string, []hlSelector, string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		path, err := ValidateMarkerPath("")
		return path, nil, "", err
	}

	splitIdx := strings.IndexAny(trimmed, " \t")
	if splitIdx < 0 {
		cleanPath, err := ValidateMarkerPath(trimmed)
		return cleanPath, nil, "", err
	}

	pathPart := trimmed[:splitIdx]
	cleanPath, err := ValidateMarkerPath(pathPart)
	if err != nil {
		return "", nil, "", err
	}

	attrRest := strings.TrimSpace(trimmed[splitIdx:])
	var selectors []hlSelector
	rest := attrRest
	for rest != "" {
		if !strings.HasPrefix(rest, "hl=") {
			return "", nil, "", fmt.Errorf("unsupported tutorial-file marker attribute %q", rest)
		}
		rest = strings.TrimPrefix(rest, "hl=")
		if rest == "" || (rest[0] != '"' && rest[0] != '\'') {
			return "", nil, "", errors.New("hl attribute value must be quoted")
		}
		quote := rest[0]
		endIdx := strings.IndexByte(rest[1:], quote)
		if endIdx < 0 {
			return "", nil, "", errors.New("unterminated hl attribute quote")
		}
		val := rest[1 : 1+endIdx]
		if val == "" {
			return "", nil, "", errors.New("hl attribute value must not be empty")
		}
		sel, selErr := parseHLSelector(val)
		if selErr != nil {
			return "", nil, "", selErr
		}
		selectors = append(selectors, sel)

		after := rest[1+endIdx+1:]
		if after != "" && after[0] != ' ' && after[0] != '\t' {
			return "", nil, "", fmt.Errorf("unexpected trailing token after hl attribute: %q", after)
		}
		rest = strings.TrimSpace(after)
	}

	return cleanPath, selectors, " " + attrRest, nil
}

func parseHLSelector(val string) (hlSelector, error) {
	if strings.HasPrefix(val, "block:") {
		sub := strings.TrimPrefix(val, "block:")
		if sub == "" {
			return hlSelector{}, fmt.Errorf("empty block selector in %q", val)
		}
		return hlSelector{raw: val, kind: hlSelectorBlock, substr: sub}, nil
	}
	if strings.HasPrefix(val, "range:") {
		body := strings.TrimPrefix(val, "range:")
		startSub, endSub, ok := strings.Cut(body, "..")
		if !ok || startSub == "" || endSub == "" {
			return hlSelector{}, fmt.Errorf("invalid range selector %q (expected range:<start>..<end>)", val)
		}
		return hlSelector{raw: val, kind: hlSelectorRange, substr: startSub, endSubstr: endSub}, nil
	}
	return hlSelector{raw: val, kind: hlSelectorSubstring, substr: val}, nil
}

func evaluateHLSelectors(srcText string, selectors []hlSelector) ([]int, error) {
	if len(selectors) == 0 {
		return nil, nil
	}
	srcLines := strings.Split(srcText, "\n")
	lineSet := make(map[int]struct{})

	for _, sel := range selectors {
		matchedAny := false
		switch sel.kind {
		case hlSelectorSubstring:
			for idx, line := range srcLines {
				if strings.TrimSpace(line) == "" {
					continue
				}
				if strings.Contains(line, sel.substr) {
					lineSet[idx+1] = struct{}{}
					matchedAny = true
				}
			}
		case hlSelectorBlock:
			for idx, line := range srcLines {
				if strings.TrimSpace(line) == "" || !strings.Contains(line, sel.substr) {
					continue
				}
				matchedAny = true
				lineSet[idx+1] = struct{}{}
				baseIndent := indentColumns(leadingWhitespace(line))
				for j := idx + 1; j < len(srcLines); j++ {
					if strings.TrimSpace(srcLines[j]) == "" {
						continue
					}
					if indentColumns(leadingWhitespace(srcLines[j])) <= baseIndent {
						break
					}
					lineSet[j+1] = struct{}{}
				}
			}
		case hlSelectorRange:
			startIdx := -1
			for idx, line := range srcLines {
				if strings.TrimSpace(line) != "" && strings.Contains(line, sel.substr) {
					startIdx = idx
					break
				}
			}
			if startIdx >= 0 {
				endIdx := -1
				for idx := startIdx; idx < len(srcLines); idx++ {
					if strings.TrimSpace(srcLines[idx]) != "" && strings.Contains(srcLines[idx], sel.endSubstr) {
						endIdx = idx
						break
					}
				}
				if endIdx >= 0 {
					matchedAny = true
					for k := startIdx; k <= endIdx; k++ {
						if strings.TrimSpace(srcLines[k]) != "" {
							lineSet[k+1] = struct{}{}
						}
					}
				}
			}
		}
		if !matchedAny {
			return nil, fmt.Errorf("%w: selector %q matched 0 lines", ErrUnmatchedHighlightSelector, sel.raw)
		}
	}

	nums := make([]int, 0, len(lineSet))
	for n := range lineSet {
		nums = append(nums, n)
	}
	sort.Ints(nums)
	return nums, nil
}

func leadingWhitespace(s string) string {
	trimmed := strings.TrimLeft(s, " \t")
	return s[:len(s)-len(trimmed)]
}

func formatHLLinesAttr(nums []int) string {
	if len(nums) == 0 {
		return ""
	}
	parts := make([]string, len(nums))
	for i, n := range nums {
		parts[i] = fmt.Sprintf("%d", n)
	}
	return " {hl_lines=[" + strings.Join(parts, ",") + "]}"
}

func renderSplicedBlock(indent, relPath, rawAttrs string, selectors []hlSelector, existing []string, srcBytes []byte) ([]string, error) {
	lang, preferredDelim := detectExistingFence(existing)
	if len(selectors) > 0 {
		lang = strings.TrimSpace(hlSuffixRe.ReplaceAllString(lang, ""))
	}
	if lang == "" {
		lang = inferLanguage(relPath)
	}

	srcText := strings.ReplaceAll(string(srcBytes), "\r\n", "\n")
	srcText = strings.TrimSuffix(srcText, "\n")

	if len(selectors) > 0 {
		nums, err := evaluateHLSelectors(srcText, selectors)
		if err != nil {
			return nil, err
		}
		lang += formatHLLinesAttr(nums)
	}

	fence := chooseFence(preferredDelim, srcText)

	var lines []string
	lines = append(lines, indent+"<!-- tutorial-file: "+relPath+rawAttrs+" -->")
	lines = append(lines, indent+fence+lang)

	if srcText != "" {
		for _, srcLine := range strings.Split(srcText, "\n") {
			if srcLine == "" {
				lines = append(lines, "")
			} else {
				lines = append(lines, indent+srcLine)
			}
		}
	}

	lines = append(lines, indent+fence)
	lines = append(lines, indent+"<!-- /tutorial-file -->")
	return lines, nil
}

func detectExistingFence(existing []string) (lang, delim string) {
	for _, line := range existing {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if m := fenceLineRe.FindStringSubmatch(line); m != nil {
			marker := m[2]
			info := strings.TrimSpace(m[3])
			return info, marker[:1]
		}
		break
	}
	return "", ""
}

func chooseFence(preferredDelim, content string) string {
	// Use tilde fences when preserving an existing tilde fence or when content
	// contains backticks, avoiding premature fence termination in markdown.
	useTilde := preferredDelim == "~" || strings.Contains(content, "```")
	ch := "`"
	if useTilde {
		ch = "~"
	}
	runLen := 3
	for strings.Contains(content, strings.Repeat(ch, runLen)) {
		runLen++
	}
	return strings.Repeat(ch, runLen)
}

func inferLanguage(relPath string) string {
	ext := strings.ToLower(path.Ext(relPath))
	if ext == ".tmpl" || ext == ".tpl" {
		stem := strings.TrimSuffix(relPath, path.Ext(relPath))
		if stemLang := inferLanguageByExt(strings.ToLower(path.Ext(stem))); stemLang != "" {
			return stemLang
		}
		return "gotmpl"
	}
	return inferLanguageByExt(ext)
}

func inferLanguageByExt(ext string) string {
	switch ext {
	case ".yaml", ".yml":
		return "yaml"
	case ".json":
		return "json"
	case ".hcl", ".tf", ".tfvars":
		return "hcl"
	case ".toml":
		return "toml"
	case ".sh":
		return "bash"
	case ".ps1":
		return "powershell"
	case ".md":
		return "markdown"
	default:
		return ""
	}
}
