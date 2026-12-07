// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

// Package tmplfiles discovers external Go template files referenced by a
// solution (via bundle.include globs, standalone directory provider steps, and
// go-template render-tree steps). It is shared by pkg/lint and pkg/refindex so
// both use one consistent discovery implementation.
package tmplfiles

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"

	"github.com/bmatcuk/doublestar/v4"
	"github.com/oakwood-commons/scafctl/pkg/action"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/spec"
)

const (
	// DefaultRawStart is the built-in zero-config ignore fence start marker.
	DefaultRawStart = "{{/* scafctl:ignore:start */}}"
	// DefaultRawEnd is the built-in zero-config ignore fence end marker.
	DefaultRawEnd = "{{/* scafctl:ignore:end */}}"
	// DefaultRawLine is the built-in zero-config per-line ignore marker.
	DefaultRawLine = "# scafctl:ignore"
)

var (
	entriesDotExprRe     = regexp.MustCompile(`^_\.([a-zA-Z_][a-zA-Z0-9_]*)(\.entries)?$`)
	entriesBracketExprRe = regexp.MustCompile(`^_\[(?:"([^"]+)"|'([^']+)')\](\.entries)?$`)
	entriesSelfExprRe    = regexp.MustCompile(`^__self(\.entries)?$`)
)

// Origin identifies how an external template file was discovered.
type Origin int

const (
	// OriginBundleInclude indicates the file matched a bundle.include glob pattern.
	OriginBundleInclude Origin = iota
	// OriginDirectoryProvider indicates the file was walked from a directory provider path.
	OriginDirectoryProvider
)

// String returns a short human-readable label for the discovery origin.
func (o Origin) String() string {
	switch o {
	case OriginBundleInclude:
		return "bundle.include"
	case OriginDirectoryProvider:
		return "directory"
	default:
		return "unknown"
	}
}

// IgnoredBlock describes a verbatim region inside a Go template that is not
// parsed as template syntax (matching go-template's ignoredBlocks input).
type IgnoredBlock struct {
	Start string
	End   string
	Line  string
	Token string
}

// DiscoveredFile is a single external template candidate found on disk.
type DiscoveredFile struct {
	// Path is the cleaned absolute path to the discovered file. Valid in-tree
	// symlinks are normalized to their in-tree target path.
	Path string
	// Source records whether the file came from bundle.include or a directory provider.
	Source Origin
	// OutOfTree reports that the file resolves (after EvalSymlinks) outside solutionDir.
	// Mutating operations (such as refactor rename) must not read or write OutOfTree files.
	OutOfTree bool
	// LeftDelim is the custom left template delimiter configured by a consuming
	// render-tree step, or empty for the default "{{".
	LeftDelim string
	// RightDelim is the custom right template delimiter configured by a consuming
	// render-tree step, or empty for the default "}}".
	RightDelim string
	// IgnoredBlocks carries any literal ignoredBlocks configured on a consuming
	// render-tree step (in addition to the always-on built-in ignore markers).
	IgnoredBlocks []IgnoredBlock
	// ConflictingConfig reports that multiple non-raw render-tree consumers
	// render this file with different delimiters or ignoredBlocks, making a
	// single parsing pass incomplete.
	ConflictingConfig bool
}

// Discovery is the result of statically scanning a solution for external
// template files.
type Discovery struct {
	// Files is the deduplicated, deterministically sorted set of discovered files.
	Files []DiscoveredFile
	// Incomplete reports that at least one discovery input (such as a dynamic
	// directory path, filterGlob, recursive flag, render-tree entries/rawGlobs/
	// delimiters/ignoredBlocks, or invalid glob) could not be statically resolved.
	Incomplete bool
	// Reasons carries human-readable diagnostics for Incomplete inputs and any
	// skipped out-of-tree files.
	Reasons []string
}

type renderTreeUsage struct {
	consumer      string
	rawGlobs      []string
	leftDelim     string
	rightDelim    string
	ignoredBlocks []IgnoredBlock
}

type dirStepCandidate struct {
	ownerLabel string
	resolver   string // non-empty when owned by a resolver (for render-tree linkage)
	inputs     map[string]*spec.ValueRef
}

// Discover finds external template files on disk referenced by sol relative to
// solutionDir. Discovery is role-based (not extension-based): files reached via
// bundle.include or a directory provider are treated as go-template sources
// regardless of extension, except files matched by a consuming render-tree
// step's literal rawGlobs patterns.
//
// Files resolving outside solutionDir (including through symlinks when paths
// exist) are marked OutOfTree and summarized in Discovery.Reasons. Broken
// symlinks are skipped and reported via Discovery.Incomplete/Reasons.
func Discover(sol *solution.Solution, solutionDir string) Discovery {
	var disc Discovery
	if sol == nil || solutionDir == "" {
		return disc
	}

	cleanedBase, baseErr := filepath.Abs(solutionDir)
	if baseErr != nil {
		cleanedBase = filepath.Clean(solutionDir)
	}
	canonicalBase := canonicalPath(cleanedBase)
	basePrefix := cleanedBase
	if !strings.HasSuffix(basePrefix, string(filepath.Separator)) {
		basePrefix += string(filepath.Separator)
	}

	// Collect render-tree step metadata first so directory-provider discovery
	// can honor custom delimiters, ignoredBlocks, and exclude rawGlobs-matched
	// files (including when the same file would also match bundle.include).
	renderTreesBySource := collectRenderTreeUsages(sol, &disc)

	type seenEntry struct {
		idx            int
		fromRenderTree bool
	}
	seenCanonical := make(map[string]seenEntry)
	rawExcluded := make(map[string]bool)
	var outOfTreePaths []string
	outOfTreeSeen := make(map[string]bool)

	recordOutOfTree := func(p string) {
		if !outOfTreeSeen[p] {
			outOfTreeSeen[p] = true
			outOfTreePaths = append(outOfTreePaths, p)
		}
	}

	addFile := func(df DiscoveredFile, fromRenderTree bool) {
		canon := canonicalPath(df.Path)
		if prev, exists := seenCanonical[canon]; exists {
			existing := &disc.Files[prev.idx]
			if fromRenderTree {
				if prev.fromRenderTree {
					if df.ConflictingConfig {
						existing.ConflictingConfig = true
					}
					if existing.LeftDelim != df.LeftDelim || existing.RightDelim != df.RightDelim {
						existing.ConflictingConfig = true
						disc.Incomplete = true
						disc.Reasons = append(disc.Reasons, fmt.Sprintf("template file %s is rendered with conflicting delimiters across render-tree steps", existing.Path))
					}
					if !reflect.DeepEqual(existing.IgnoredBlocks, df.IgnoredBlocks) {
						existing.ConflictingConfig = true
						disc.Incomplete = true
						disc.Reasons = append(disc.Reasons, fmt.Sprintf("template file %s is rendered with conflicting ignoredBlocks across render-tree steps", existing.Path))
					}
				} else {
					existing.LeftDelim = df.LeftDelim
					existing.RightDelim = df.RightDelim
					existing.IgnoredBlocks = df.IgnoredBlocks
					existing.ConflictingConfig = existing.ConflictingConfig || df.ConflictingConfig
					seenCanonical[canon] = seenEntry{idx: prev.idx, fromRenderTree: true}
				}
			}
			return
		}
		seenCanonical[canon] = seenEntry{idx: len(disc.Files), fromRenderTree: fromRenderTree}
		disc.Files = append(disc.Files, df)
		if df.OutOfTree {
			recordOutOfTree(df.Path)
		}
	}

	// 1. Scan directory provider steps across resolvers (resolve/transform) and workflow actions.
	for _, cand := range collectDirectorySteps(sol) {
		pathVal, ok := cand.inputs["path"]
		if !ok || pathVal == nil {
			disc.Incomplete = true
			disc.Reasons = append(disc.Reasons, fmt.Sprintf("directory provider step in %s has no path input", cand.ownerLabel))
			continue
		}
		pathStr, ok := pathVal.Literal.(string)
		if !ok || pathStr == "" {
			disc.Incomplete = true
			disc.Reasons = append(disc.Reasons, fmt.Sprintf("directory provider step in %s has dynamic path input; external templates cannot be statically discovered", cand.ownerLabel))
			continue
		}

		opts, optReasons := readDirectoryWalkOptionsWithDiagnostics(cand.inputs, cand.ownerLabel)
		if len(optReasons) > 0 {
			disc.Incomplete = true
			disc.Reasons = append(disc.Reasons, optReasons...)
		}

		absPath := pathStr
		if !filepath.IsAbs(absPath) {
			absPath = filepath.Join(cleanedBase, absPath)
		}
		absPath = filepath.Clean(absPath)

		var walked []string
		walkErr := walkDirectoryWithOptions(absPath, opts, func(p string) {
			walked = append(walked, filepath.Clean(p))
		})
		if walkErr != nil {
			disc.Incomplete = true
			disc.Reasons = append(disc.Reasons, fmt.Sprintf("directory provider step in %s could not walk %s: %v", cand.ownerLabel, absPath, walkErr))
		}

		var usages []renderTreeUsage
		if cand.resolver != "" {
			usages = renderTreesBySource[cand.resolver]
		}
		for _, f := range walked {
			normPath, outOfTree, broken := resolvePathContainment(f, cleanedBase, canonicalBase)
			if broken {
				disc.Incomplete = true
				disc.Reasons = append(disc.Reasons, fmt.Sprintf("skipped broken symlink %s", f))
				continue
			}

			if len(usages) > 0 {
				leftDelim, rightDelim, ignoredBlocks, allRaw, delimConflict, ignoreConflict := resolveRenderTreeForFile(f, absPath, usages)
				if allRaw {
					rawExcluded[f] = true
					rawExcluded[normPath] = true
					rawExcluded[canonicalPath(normPath)] = true
					continue
				}
				if delimConflict {
					disc.Incomplete = true
					disc.Reasons = append(disc.Reasons, fmt.Sprintf("template file %s is rendered with conflicting delimiters across render-tree steps", normPath))
				}
				if ignoreConflict {
					disc.Incomplete = true
					disc.Reasons = append(disc.Reasons, fmt.Sprintf("template file %s is rendered with conflicting ignoredBlocks across render-tree steps", normPath))
				}
				addFile(DiscoveredFile{
					Path:              normPath,
					Source:            OriginDirectoryProvider,
					OutOfTree:         outOfTree,
					LeftDelim:         leftDelim,
					RightDelim:        rightDelim,
					IgnoredBlocks:     ignoredBlocks,
					ConflictingConfig: delimConflict || ignoreConflict,
				}, true)
				continue
			}
			addFile(DiscoveredFile{
				Path:      normPath,
				Source:    OriginDirectoryProvider,
				OutOfTree: outOfTree,
			}, false)
		}
	}

	// 2. Scan bundle.include patterns confined to the solution directory.
	if len(sol.Bundle.Include) > 0 {
		baseRoot, rootErr := os.OpenRoot(cleanedBase)
		if rootErr != nil {
			disc.Incomplete = true
			disc.Reasons = append(disc.Reasons, fmt.Sprintf("could not open solution directory %s for bundle.include scan: %v", cleanedBase, rootErr))
		} else {
			defer func() { _ = baseRoot.Close() }()
			for _, pattern := range sol.Bundle.Include {
				if filepath.IsAbs(pattern) || strings.HasPrefix(pattern, "/") || strings.HasPrefix(pattern, "\\") {
					disc.Incomplete = true
					disc.Reasons = append(disc.Reasons, fmt.Sprintf("bundle.include pattern %q is absolute and was skipped", pattern))
					continue
				}
				absPattern := filepath.Join(cleanedBase, pattern)
				matches, err := doublestar.FilepathGlob(absPattern)
				if err != nil {
					disc.Incomplete = true
					disc.Reasons = append(disc.Reasons, fmt.Sprintf("bundle.include pattern %q is invalid: %v", pattern, err))
					continue
				}
				for _, match := range matches {
					cleanedMatch := filepath.Clean(match)
					if !strings.HasPrefix(cleanedMatch, basePrefix) {
						recordOutOfTree(cleanedMatch)
						continue
					}
					rel, relErr := filepath.Rel(cleanedBase, cleanedMatch)
					if relErr != nil || !filepath.IsLocal(rel) {
						recordOutOfTree(cleanedMatch)
						continue
					}
					info, statErr := baseRoot.Stat(rel)
					if statErr != nil {
						// os.Root.Stat rejects absolute symlink targets even when they
						// resolve inside solutionDir, as well as escaping or dangling
						// symlinks. Classify containment on the resolved target.
						if linfo, lerr := os.Lstat(cleanedMatch); lerr == nil && linfo.Mode()&os.ModeSymlink != 0 {
							normPath, outOfTree, broken := resolvePathContainment(cleanedMatch, cleanedBase, canonicalBase)
							if broken {
								disc.Incomplete = true
								disc.Reasons = append(disc.Reasons, fmt.Sprintf("skipped broken symlink %s", cleanedMatch))
								continue
							}
							if outOfTree {
								recordOutOfTree(cleanedMatch)
								continue
							}
							targetInfo, targetErr := os.Stat(normPath)
							if targetErr != nil || targetInfo.IsDir() {
								continue
							}
							if rawExcluded[cleanedMatch] || rawExcluded[normPath] || rawExcluded[canonicalPath(normPath)] {
								continue
							}
							addFile(DiscoveredFile{
								Path:      normPath,
								Source:    OriginBundleInclude,
								OutOfTree: false,
							}, false)
						}
						continue
					}
					if info.IsDir() {
						continue
					}
					normPath, outOfTree, broken := resolvePathContainment(cleanedMatch, cleanedBase, canonicalBase)
					if broken {
						disc.Incomplete = true
						disc.Reasons = append(disc.Reasons, fmt.Sprintf("skipped broken symlink %s", cleanedMatch))
						continue
					}
					if rawExcluded[cleanedMatch] || rawExcluded[normPath] || rawExcluded[canonicalPath(normPath)] {
						continue
					}
					addFile(DiscoveredFile{
						Path:      normPath,
						Source:    OriginBundleInclude,
						OutOfTree: outOfTree,
					}, false)
				}
			}
		}
	}

	sort.Slice(disc.Files, func(i, j int) bool {
		return disc.Files[i].Path < disc.Files[j].Path
	})

	if len(outOfTreePaths) > 0 {
		sort.Strings(outOfTreePaths)
		disc.Reasons = append(disc.Reasons, fmt.Sprintf(
			"skipped %d file(s) outside the solution directory: %s",
			len(outOfTreePaths),
			strings.Join(outOfTreePaths, ", "),
		))
	}

	return disc
}

// resolveStep merges a call: reference against spec.calls when provider is
// empty so steps invoking a reusable directory or go-template call are
// discovered identically to inline steps.
func resolveStep(provider, callName string, inputs map[string]*spec.ValueRef, sol *solution.Solution) (string, map[string]*spec.ValueRef) {
	if provider != "" || callName == "" || sol == nil || len(sol.Spec.Calls) == 0 {
		return provider, inputs
	}
	def, ok := sol.Spec.Calls[callName]
	if !ok || def == nil {
		return "", inputs
	}
	merged := maps.Clone(def.Inputs)
	if merged == nil {
		merged = make(map[string]*spec.ValueRef, len(inputs))
	}
	maps.Copy(merged, inputs)
	return def.Provider, merged
}

func collectDirectorySteps(sol *solution.Solution) []dirStepCandidate {
	var out []dirStepCandidate

	if len(sol.Spec.Resolvers) > 0 {
		names := make([]string, 0, len(sol.Spec.Resolvers))
		for name := range sol.Spec.Resolvers {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, resName := range names {
			res := sol.Spec.Resolvers[resName]
			if res == nil {
				continue
			}
			if res.Resolve != nil {
				for _, step := range res.Resolve.With {
					prov, inputs := resolveStep(step.Provider, step.Call, step.Inputs, sol)
					if prov == "directory" {
						out = append(out, dirStepCandidate{
							ownerLabel: fmt.Sprintf("resolver %q", resName),
							resolver:   resName,
							inputs:     inputs,
						})
					}
				}
			}
			if res.Transform != nil {
				for _, step := range res.Transform.With {
					prov, inputs := resolveStep(step.Provider, step.Call, step.Inputs, sol)
					if prov == "directory" {
						out = append(out, dirStepCandidate{
							ownerLabel: fmt.Sprintf("resolver %q transform", resName),
							resolver:   resName,
							inputs:     inputs,
						})
					}
				}
			}
		}
	}

	collectActionDirSteps := func(section string, actions map[string]*action.Action) {
		if len(actions) == 0 {
			return
		}
		names := make([]string, 0, len(actions))
		for name := range actions {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, actName := range names {
			act := actions[actName]
			if act == nil {
				continue
			}
			prov, inputs := resolveStep(act.Provider, act.Call, act.Inputs, sol)
			if prov == "directory" {
				out = append(out, dirStepCandidate{
					ownerLabel: fmt.Sprintf("workflow %s action %q", section, actName),
					inputs:     inputs,
				})
			}
		}
	}

	if sol.Spec.Workflow != nil {
		collectActionDirSteps("actions", sol.Spec.Workflow.Actions)
		collectActionDirSteps("finally", sol.Spec.Workflow.Finally)
	}

	return out
}

// collectRenderTreeUsages scans go-template render-tree steps across all
// resolvers (resolve and transform) and workflow actions, mapping each source
// resolver name to its consuming render-tree configurations (rawGlobs,
// leftDelim, rightDelim, ignoredBlocks). Non-literal inputs or non-directory
// entry sources mark disc.Incomplete and append human-readable reasons.
func collectRenderTreeUsages(sol *solution.Solution, disc *Discovery) map[string][]renderTreeUsage {
	usages := make(map[string][]renderTreeUsage)

	processRenderTree := func(ownerLabel, selfResolver string, inputs map[string]*spec.ValueRef) {
		opVal, ok := inputs["operation"]
		if !ok || opVal == nil {
			return
		}
		opStr, ok := opVal.Literal.(string)
		if !ok {
			disc.Incomplete = true
			disc.Reasons = append(disc.Reasons, fmt.Sprintf("go-template step in %s has non-literal operation input; render-tree configuration could not be determined", ownerLabel))
			return
		}
		if opStr != "render-tree" {
			return
		}

		srcName := findEntriesSourceResolverWithSelf(inputs, selfResolver)
		if srcName == "" {
			disc.Incomplete = true
			disc.Reasons = append(disc.Reasons, fmt.Sprintf("render-tree step in %s has dynamic or unresolved entries input; external templates may be missed", ownerLabel))
			return
		}

		// Verify the referenced source resolver statically reads from a directory
		// provider; non-directory or missing sources may synthesize entries dynamically.
		if !resolverHasOnlyStaticDirectorySources(sol, srcName) {
			disc.Incomplete = true
			disc.Reasons = append(disc.Reasons, fmt.Sprintf("render-tree step in %s reads entries from resolver %q which does not exclusively use a static directory provider; external templates may be missed", ownerLabel, srcName))
		}

		rawGlobs, rawDynamic := rawGlobsFromInputsChecked(inputs)
		if rawDynamic {
			disc.Incomplete = true
			disc.Reasons = append(disc.Reasons, fmt.Sprintf("render-tree step in %s has non-literal rawGlobs; raw file exclusions may be incomplete", ownerLabel))
		}

		leftDelim, leftDynamic := stringInputFromMapChecked(inputs, "leftDelim")
		if leftDynamic {
			disc.Incomplete = true
			disc.Reasons = append(disc.Reasons, fmt.Sprintf("render-tree step in %s has non-literal leftDelim; template parsing may be incomplete", ownerLabel))
		}

		rightDelim, rightDynamic := stringInputFromMapChecked(inputs, "rightDelim")
		if rightDynamic {
			disc.Incomplete = true
			disc.Reasons = append(disc.Reasons, fmt.Sprintf("render-tree step in %s has non-literal rightDelim; template parsing may be incomplete", ownerLabel))
		}

		ignoredBlocks, ignoreDynamic := ignoredBlocksFromInputsChecked(inputs)
		if ignoreDynamic {
			disc.Incomplete = true
			disc.Reasons = append(disc.Reasons, fmt.Sprintf("render-tree step in %s has non-literal ignoredBlocks; ignored-block masking may be incomplete", ownerLabel))
		}

		usages[srcName] = append(usages[srcName], renderTreeUsage{
			consumer:      ownerLabel,
			rawGlobs:      rawGlobs,
			leftDelim:     leftDelim,
			rightDelim:    rightDelim,
			ignoredBlocks: ignoredBlocks,
		})
	}

	if len(sol.Spec.Resolvers) > 0 {
		resolverNames := make([]string, 0, len(sol.Spec.Resolvers))
		for name := range sol.Spec.Resolvers {
			resolverNames = append(resolverNames, name)
		}
		sort.Strings(resolverNames)

		for _, resName := range resolverNames {
			res := sol.Spec.Resolvers[resName]
			if res == nil {
				continue
			}
			if res.Resolve != nil {
				for _, step := range res.Resolve.With {
					prov, inputs := resolveStep(step.Provider, step.Call, step.Inputs, sol)
					if prov == "go-template" {
						processRenderTree(fmt.Sprintf("resolver %q", resName), "", inputs)
					}
				}
			}
			if res.Transform != nil {
				for _, step := range res.Transform.With {
					prov, inputs := resolveStep(step.Provider, step.Call, step.Inputs, sol)
					if prov == "go-template" {
						processRenderTree(fmt.Sprintf("resolver %q transform", resName), resName, inputs)
					}
				}
			}
		}
	}

	if sol.Spec.Workflow != nil {
		scanActions := func(section string, actions map[string]*action.Action) {
			if len(actions) == 0 {
				return
			}
			names := make([]string, 0, len(actions))
			for name := range actions {
				names = append(names, name)
			}
			sort.Strings(names)
			for _, actName := range names {
				act := actions[actName]
				if act == nil {
					continue
				}
				prov, inputs := resolveStep(act.Provider, act.Call, act.Inputs, sol)
				if prov == "go-template" {
					processRenderTree(fmt.Sprintf("workflow %s action %q", section, actName), "", inputs)
				}
			}
		}
		scanActions("actions", sol.Spec.Workflow.Actions)
		scanActions("finally", sol.Spec.Workflow.Finally)
	}

	return usages
}

func resolverHasOnlyStaticDirectorySources(sol *solution.Solution, resolverName string) bool {
	res, ok := sol.Spec.Resolvers[resolverName]
	if !ok || res == nil || res.Resolve == nil || len(res.Resolve.With) == 0 {
		return false
	}
	hasDir := false
	for _, step := range res.Resolve.With {
		prov, _ := resolveStep(step.Provider, step.Call, step.Inputs, sol)
		if prov != "directory" {
			return false
		}
		hasDir = true
	}
	return hasDir
}

// resolveRenderTreeForFile evaluates all render-tree steps consuming a file's
// source directory resolver. It returns allRaw=true when every consuming
// render-tree step treats the file as raw via rawGlobs. Otherwise it returns
// the effective custom delimiters and ignoredBlocks, reporting whether multiple
// non-raw consumers disagreed.
func resolveRenderTreeForFile(file, root string, usages []renderTreeUsage) (leftDelim, rightDelim string, ignoredBlocks []IgnoredBlock, allRaw, delimConflict, ignoreConflict bool) {
	allRaw = true
	seenNonRaw := false
	for _, u := range usages {
		if len(u.rawGlobs) > 0 && fileMatchesAnyGlob(file, root, u.rawGlobs) {
			continue
		}
		allRaw = false
		if !seenNonRaw {
			leftDelim = u.leftDelim
			rightDelim = u.rightDelim
			ignoredBlocks = u.ignoredBlocks
			seenNonRaw = true
			continue
		}
		if u.leftDelim != leftDelim || u.rightDelim != rightDelim {
			delimConflict = true
		}
		if !reflect.DeepEqual(u.ignoredBlocks, ignoredBlocks) {
			ignoreConflict = true
		}
	}
	return leftDelim, rightDelim, ignoredBlocks, allRaw, delimConflict, ignoreConflict
}

// MaskIgnoredBlocks returns a copy of content in which all built-in ignore
// regions (DefaultRawStart..DefaultRawEnd and DefaultRawLine) and any extra
// step-configured IgnoredBlocks have their non-newline bytes replaced with
// spaces (' '). The returned buffer has the exact same length and line breaks
// as content, preserving byte offsets and line/column positions for positioned
// template extraction while preventing ignored regions from being parsed or
// rewritten.
//
// Matching runtime buildIgnoredBlockReplacements + applyReplacements in
// gotmplprovider/gotmpl, exact find strings are collected from the original
// content in two passes (all complete start/end fences first, then line/token
// matches) and then masked in order against the progressively modified buffer.
// If an earlier fence masks part of a line, a subsequent exact-original-line
// match no longer matches that modified line, preserving runtime parity.
func MaskIgnoredBlocks(content []byte, extra []IgnoredBlock) []byte {
	if len(content) == 0 {
		return nil
	}

	orig := string(content)
	var finds []string

	// Pass 1: collect all complete start/end fence blocks (built-in first, then extra).
	collectFences := func(start, end string) {
		if start == "" || end == "" {
			return
		}
		remaining := orig
		for {
			startIdx := strings.Index(remaining, start)
			if startIdx < 0 {
				break
			}
			afterStart := remaining[startIdx+len(start):]
			endIdx := strings.Index(afterStart, end)
			if endIdx < 0 {
				break
			}
			blockEnd := startIdx + len(start) + endIdx + len(end)
			finds = append(finds, remaining[startIdx:blockEnd])
			remaining = remaining[blockEnd:]
		}
	}
	collectFences(DefaultRawStart, DefaultRawEnd)
	for _, b := range extra {
		collectFences(b.Start, b.End)
	}

	// Pass 2: collect line/token find strings from the original content (built-in first, then extra).
	collectLines := func(marker string) {
		if marker == "" {
			return
		}
		for _, line := range strings.Split(orig, "\n") {
			if strings.Contains(line, marker) {
				finds = append(finds, line)
			}
		}
	}
	collectLines(DefaultRawLine)
	for _, b := range extra {
		switch {
		case b.Start != "" && b.End != "":
			// Handled in Pass 1.
		case b.Token != "":
			if strings.Contains(orig, b.Token) {
				finds = append(finds, b.Token)
			}
		case b.Line != "":
			collectLines(b.Line)
		}
	}

	// Apply collected find strings in order against a separate working copy
	// using unique placeholders (mirroring runtime gotmpl.applyReplacements)
	// while mapping matched offsets back to out for space masking. Using
	// placeholders instead of searching inside out prevents masked spaces from
	// creating false matches for later line/token rules.
	out := append([]byte(nil), content...)
	work := orig
	origPos := make([]int, len(content))
	for i := range origPos {
		origPos[i] = i
	}

	for i, find := range finds {
		if find == "" || !strings.Contains(work, find) {
			continue
		}
		// Build a placeholder guaranteed absent from orig (and therefore from
		// every find, since every find is a substring of orig).
		ph := fmt.Sprintf("\x00MASK_%d\x00", i)
		for strings.Contains(orig, ph) {
			ph += "X"
		}

		var nextWork strings.Builder
		nextWork.Grow(len(work))
		nextPos := make([]int, 0, len(origPos))

		pos := 0
		for pos < len(work) {
			idx := strings.Index(work[pos:], find)
			if idx < 0 {
				nextWork.WriteString(work[pos:])
				nextPos = append(nextPos, origPos[pos:]...)
				break
			}
			absStart := pos + idx
			absEnd := absStart + len(find)

			nextWork.WriteString(work[pos:absStart])
			nextPos = append(nextPos, origPos[pos:absStart]...)

			for j := absStart; j < absEnd; j++ {
				if p := origPos[j]; p >= 0 && out[p] != '\n' && out[p] != '\r' {
					out[p] = ' '
				}
			}

			nextWork.WriteString(ph)
			for range len(ph) {
				nextPos = append(nextPos, -1)
			}
			pos = absEnd
		}

		work = nextWork.String()
		origPos = nextPos
	}
	return out
}

// DiscoverFromResolver finds template files by looking at the directory
// provider configuration of the named source resolver.
func DiscoverFromResolver(sol *solution.Solution, resolverName, solutionDir string) []string {
	if sol == nil {
		return nil
	}
	res, ok := sol.Spec.Resolvers[resolverName]
	if !ok || res == nil || res.Resolve == nil {
		return nil
	}

	for _, step := range res.Resolve.With {
		prov, inputs := resolveStep(step.Provider, step.Call, step.Inputs, sol)
		if prov != "directory" {
			continue
		}
		pathVal, ok := inputs["path"]
		if !ok || pathVal == nil {
			continue
		}
		pathStr, ok := pathVal.Literal.(string)
		if !ok || pathStr == "" {
			continue
		}

		absPath := pathStr
		if !filepath.IsAbs(absPath) {
			absPath = filepath.Join(solutionDir, absPath)
		}

		var files []string
		opts := readDirectoryWalkOptions(inputs)
		_ = walkDirectoryWithOptions(absPath, opts, func(path string) {
			files = append(files, path)
		})
		return files
	}

	return nil
}

// DirectoryProviderRoot returns the absolute base path scanned by the directory
// provider step of the named resolver, or an empty string when it cannot be
// determined statically (non-literal path or no directory step).
func DirectoryProviderRoot(sol *solution.Solution, resolverName, solutionDir string) string {
	if sol == nil {
		return ""
	}
	res, ok := sol.Spec.Resolvers[resolverName]
	if !ok || res == nil || res.Resolve == nil {
		return ""
	}
	for _, step := range res.Resolve.With {
		prov, inputs := resolveStep(step.Provider, step.Call, step.Inputs, sol)
		if prov != "directory" {
			continue
		}
		pathVal, ok := inputs["path"]
		if !ok || pathVal == nil {
			continue
		}
		pathStr, ok := pathVal.Literal.(string)
		if !ok || pathStr == "" {
			continue
		}
		absPath := pathStr
		if !filepath.IsAbs(absPath) {
			absPath = filepath.Join(solutionDir, absPath)
		}
		return absPath
	}
	return ""
}

// FindEntriesSourceResolver extracts the resolver name from a render-tree
// step's entries input. Returns the resolver name for a direct rslvr:
// reference, or for exact single-resolver expressions (_.resolverName,
// _.resolverName.entries, _["resolver-name"], _["resolver-name"].entries).
// Compound or dynamic expressions return empty string.
func FindEntriesSourceResolver(step resolver.ProviderSource) string {
	return findEntriesSourceResolverWithSelf(step.Inputs, "")
}

func findEntriesSourceResolverWithSelf(inputs map[string]*spec.ValueRef, selfResolver string) string {
	entriesVal, ok := inputs["entries"]
	if !ok || entriesVal == nil {
		return ""
	}
	if entriesVal.Resolver != nil {
		return *entriesVal.Resolver
	}
	if entriesVal.Expr != nil {
		expr := strings.TrimSpace(string(*entriesVal.Expr))
		if selfResolver != "" && entriesSelfExprRe.MatchString(expr) {
			return selfResolver
		}
		if m := entriesBracketExprRe.FindStringSubmatch(expr); m != nil {
			if m[1] != "" {
				return m[1]
			}
			return m[2]
		}
		if m := entriesDotExprRe.FindStringSubmatch(expr); m != nil {
			return m[1]
		}
	}
	return ""
}

// RawGlobsFromStep returns the literal rawGlobs patterns declared on a
// render-tree step. Non-literal (expr/tmpl) or non-string entries are ignored.
func RawGlobsFromStep(step resolver.ProviderSource) []string {
	globs, _ := rawGlobsFromInputsChecked(step.Inputs)
	return globs
}

func rawGlobsFromInputsChecked(inputs map[string]*spec.ValueRef) (globs []string, dynamic bool) {
	val, ok := inputs["rawGlobs"]
	if !ok || val == nil {
		return nil, false
	}
	if val.Literal == nil {
		return nil, true
	}
	switch list := val.Literal.(type) {
	case []any:
		globs = make([]string, 0, len(list))
		for _, item := range list {
			if s, ok := item.(string); ok && s != "" {
				globs = append(globs, s)
			} else {
				dynamic = true
			}
		}
		return globs, dynamic
	case []string:
		globs = make([]string, 0, len(list))
		for _, s := range list {
			if s != "" {
				globs = append(globs, s)
			}
		}
		return globs, false
	default:
		return nil, true
	}
}

func ignoredBlocksFromInputsChecked(inputs map[string]*spec.ValueRef) (blocks []IgnoredBlock, dynamic bool) {
	val, ok := inputs["ignoredBlocks"]
	if !ok || val == nil {
		return nil, false
	}
	if val.Literal == nil {
		return nil, true
	}
	list, ok := val.Literal.([]any)
	if !ok {
		return nil, true
	}
	blocks = make([]IgnoredBlock, 0, len(list))
	for _, item := range list {
		m, ok := item.(map[string]any)
		if !ok {
			dynamic = true
			continue
		}
		var b IgnoredBlock
		if v, present := m["start"]; present {
			if s, isStr := v.(string); isStr {
				b.Start = s
			} else {
				dynamic = true
			}
		}
		if v, present := m["end"]; present {
			if s, isStr := v.(string); isStr {
				b.End = s
			} else {
				dynamic = true
			}
		}
		if v, present := m["line"]; present {
			if s, isStr := v.(string); isStr {
				b.Line = s
			} else {
				dynamic = true
			}
		}
		if v, present := m["token"]; present {
			if s, isStr := v.(string); isStr {
				b.Token = s
			} else {
				dynamic = true
			}
		}
		if (b.Start != "" && b.End != "") || b.Line != "" || b.Token != "" {
			blocks = append(blocks, b)
		}
	}
	return blocks, dynamic
}

// FilterOutRawFiles drops files whose path, relative to root, matches any
// rawGlobs pattern (doublestar, slash-normalized). Files that cannot be made
// relative to root are retained. When root is empty, no filtering is applied.
func FilterOutRawFiles(files []string, root string, rawGlobs []string) []string {
	if len(rawGlobs) == 0 || root == "" {
		return files
	}
	kept := make([]string, 0, len(files))
	for _, f := range files {
		if !fileMatchesAnyGlob(f, root, rawGlobs) {
			kept = append(kept, f)
		}
	}
	return kept
}

func fileMatchesAnyGlob(file, root string, globs []string) bool {
	if len(globs) == 0 || root == "" {
		return false
	}
	rel, err := filepath.Rel(root, file)
	if err != nil {
		return false
	}
	rel = filepath.ToSlash(rel)
	for _, g := range globs {
		if ok, matchErr := doublestar.Match(g, rel); matchErr == nil && ok {
			return true
		}
	}
	return false
}

// StringInput returns the literal string value of the named step input, or an
// empty string if the input is absent or not a string literal.
func StringInput(step resolver.ProviderSource, key string) string {
	s, _ := stringInputFromMapChecked(step.Inputs, key)
	return s
}

func stringInputFromMapChecked(inputs map[string]*spec.ValueRef, key string) (string, bool) {
	val, ok := inputs[key]
	if !ok || val == nil {
		return "", false
	}
	if val.Literal == nil {
		return "", true
	}
	s, ok := val.Literal.(string)
	if !ok {
		return "", true
	}
	return s, false
}

// directoryWalkOptions holds the subset of directory-provider inputs that
// static discovery can honor so results match runtime directory listing.
type directoryWalkOptions struct {
	recursive  bool
	filterGlob string
}

func readDirectoryWalkOptions(inputs map[string]*spec.ValueRef) directoryWalkOptions {
	opts, _ := readDirectoryWalkOptionsWithDiagnostics(inputs, "")
	return opts
}

func readDirectoryWalkOptionsWithDiagnostics(inputs map[string]*spec.ValueRef, ownerLabel string) (directoryWalkOptions, []string) {
	opts := directoryWalkOptions{recursive: false}
	var reasons []string
	if v, ok := inputs["recursive"]; ok && v != nil {
		if b, isBool := v.Literal.(bool); isBool {
			opts.recursive = b
		} else if ownerLabel != "" {
			reasons = append(reasons, fmt.Sprintf("directory provider step in %s has non-literal recursive input; defaulting to non-recursive", ownerLabel))
		}
	}
	if v, ok := inputs["filterGlob"]; ok && v != nil {
		if s, isStr := v.Literal.(string); isStr {
			if s != "" {
				if !doublestar.ValidatePattern(s) {
					if ownerLabel != "" {
						reasons = append(reasons, fmt.Sprintf("directory provider step in %s has invalid filterGlob %q; ignoring filter", ownerLabel, s))
					}
				} else {
					opts.filterGlob = s
				}
			}
		} else if ownerLabel != "" {
			reasons = append(reasons, fmt.Sprintf("directory provider step in %s has non-literal filterGlob input; scanning without filter", ownerLabel))
		}
	}
	return opts, reasons
}

func walkDirectoryWithOptions(absPath string, opts directoryWalkOptions, addFile func(string)) error {
	return filepath.Walk(absPath, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if info.IsDir() {
			if !opts.recursive && path != absPath {
				return filepath.SkipDir
			}
			return nil
		}
		if opts.filterGlob != "" {
			if matched, matchErr := doublestar.Match(opts.filterGlob, info.Name()); matchErr == nil && !matched {
				return nil
			}
		}
		addFile(path)
		return nil
	})
}

// resolvePathContainment resolves symlinks to classify whether filePath stays
// inside canonicalBase. Broken symlinks return broken=true. Valid in-tree
// symlinks are normalized to their in-tree target path under cleanedBase so
// atomic rewrites update the real target file rather than replacing the link.
func resolvePathContainment(filePath, cleanedBase, canonicalBase string) (normPath string, outOfTree, broken bool) {
	clean := filepath.Clean(filePath)
	linfo, lerr := os.Lstat(clean)
	isSymlink := lerr == nil && linfo.Mode()&os.ModeSymlink != 0

	resolved, evalErr := filepath.EvalSymlinks(clean)
	if evalErr != nil {
		if isSymlink {
			return clean, true, true
		}
		return clean, isOutOfTree(clean, canonicalBase), false
	}

	resolvedClean := filepath.Clean(resolved)
	rel, relErr := filepath.Rel(canonicalBase, resolvedClean)
	if relErr != nil || !filepath.IsLocal(rel) {
		return clean, true, false
	}
	if isSymlink {
		return filepath.Join(cleanedBase, rel), false, false
	}
	return clean, false, false
}

// canonicalPath resolves symlinks when the path exists, falling back to a
// cleaned absolute path when the target does not exist or cannot be resolved.
func canonicalPath(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		abs = filepath.Clean(p)
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return filepath.Clean(resolved)
	}
	return filepath.Clean(abs)
}

func isOutOfTree(filePath, canonicalBase string) bool {
	if canonicalBase == "" {
		return false
	}
	canon := canonicalPath(filePath)
	rel, err := filepath.Rel(canonicalBase, canon)
	if err != nil || !filepath.IsLocal(rel) {
		return true
	}
	return false
}
