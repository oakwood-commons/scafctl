// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package bundler

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/bmatcuk/doublestar/v4"

	actionpkg "github.com/oakwood-commons/scafctl/pkg/action"
	scafpath "github.com/oakwood-commons/scafctl/pkg/filepath"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/spec"
)

// DiscoverySource indicates how a file was discovered for bundling.
type DiscoverySource int

const (
	// StaticAnalysis means the file was discovered by walking provider inputs.
	StaticAnalysis DiscoverySource = iota
	// ExplicitInclude means the file was declared in bundle.include.
	ExplicitInclude
	// TestInclude means the file was referenced in spec.testing.cases[*].files.
	TestInclude
)

// String returns a human-readable label for the discovery source.
func (d DiscoverySource) String() string {
	switch d {
	case StaticAnalysis:
		return "static-analysis"
	case ExplicitInclude:
		return "explicit-include"
	case TestInclude:
		return "test-include"
	default:
		return "unknown"
	}
}

// FileEntry represents a local file to be bundled.
type FileEntry struct {
	// RelPath is the path relative to the bundle root.
	RelPath string
	// Source indicates how the file was discovered.
	Source DiscoverySource
}

// UnmatchedInclude records a bundle.include glob pattern that matched zero
// non-ignored bundled files during discovery.
type UnmatchedInclude struct {
	// Pattern is the bundle.include glob pattern as declared in the solution.
	Pattern string
	// SolutionPath is the sub-solution's path relative to the parent bundle root
	// (empty for the root solution).
	SolutionPath string
}

// String formats a human-readable warning message for the unmatched pattern.
func (u UnmatchedInclude) String() string {
	if u.SolutionPath == "" {
		return fmt.Sprintf("pattern %q matches no bundled files", u.Pattern)
	}
	return fmt.Sprintf("pattern %q (in %s) matches no bundled files", u.Pattern, u.SolutionPath)
}

// DiscoveryResult contains all files discovered during analysis.
type DiscoveryResult struct {
	// LocalFiles are local file paths relative to the bundle root.
	LocalFiles []FileEntry
	// UnmatchedIncludes lists bundle.include glob patterns (across the root and
	// recursively discovered local sub-solutions) that matched zero files.
	UnmatchedIncludes []UnmatchedInclude
	// DynamicPaths lists dynamic file path warnings detected across the root and
	// recursively discovered local sub-solutions.
	DynamicPaths []DynamicPathWarning
}

// DiscoverOption configures DiscoverFiles behavior.
type DiscoverOption func(*discoverConfig)

type discoverConfig struct {
	ignoreChecker IgnoreChecker
	statFunc      func(string) (os.FileInfo, error)
	readFile      func(string) ([]byte, error)
	walkDir       func(root string, fn filepath.WalkFunc) error
	plan          *SolutionDepPlan
}

// WithSolutionPlan bundles each source.path entry of plan with the root
// solution and discovers the child's own files. Catalog entries are vendored
// separately.
func WithSolutionPlan(plan *SolutionDepPlan) DiscoverOption {
	return func(c *discoverConfig) {
		c.plan = plan
	}
}

// WithIgnoreChecker sets a custom ignore checker for file exclusion.
func WithIgnoreChecker(ic IgnoreChecker) DiscoverOption {
	return func(c *discoverConfig) {
		c.ignoreChecker = ic
	}
}

// WithStatFunc overrides os.Stat for testing.
func WithStatFunc(fn func(string) (os.FileInfo, error)) DiscoverOption {
	return func(c *discoverConfig) {
		c.statFunc = fn
	}
}

// WithDiscoverReadFileFunc overrides os.ReadFile for testing.
func WithDiscoverReadFileFunc(fn func(string) ([]byte, error)) DiscoverOption {
	return func(c *discoverConfig) {
		c.readFile = fn
	}
}

// WithWalkDirFunc overrides filepath.Walk for testing.
func WithWalkDirFunc(fn func(string, filepath.WalkFunc) error) DiscoverOption {
	return func(c *discoverConfig) {
		c.walkDir = fn
	}
}

// DiscoverFiles performs static analysis on a parsed (and composed) solution
// to find local file references, then combines them with explicit bundle
// includes and test files. It returns a deduplicated list of local files.
func DiscoverFiles(sol *solution.Solution, bundleRoot string, opts ...DiscoverOption) (*DiscoveryResult, error) {
	if sol == nil {
		return nil, fmt.Errorf("solution is nil")
	}
	d := newDiscoverer(bundleRoot, opts...)
	if err := d.discover(sol, bundleRoot, "", d.cfg.plan.pathFiles()); err != nil {
		return nil, err
	}
	return d.result, nil
}

// pathFiles returns the source.path child files of p, relative to the bundle
// root. A nil plan has none.
func (p *SolutionDepPlan) pathFiles() []string {
	if p == nil {
		return nil
	}
	var files []string
	for _, e := range p.Entries {
		if e.Origin == OriginPath && e.File != "" {
			files = append(files, filepath.FromSlash(e.File))
		}
	}
	return files
}

// LocalFileDependencies returns the paths, relative to the directory of
// solutionPath, of the local files sol depends on (see DiscoverFiles). It is
// best-effort: a nil solution or a discovery failure returns nil.
func LocalFileDependencies(sol *solution.Solution, solutionPath string) []string {
	if sol == nil {
		return nil
	}
	result, err := DiscoverFiles(sol, filepath.Dir(solutionPath))
	if err != nil || result == nil {
		return nil
	}

	deps := make([]string, 0, len(result.LocalFiles))
	for _, f := range result.LocalFiles {
		deps = append(deps, f.RelPath)
	}
	return deps
}

// globChars are the characters that make a path a glob pattern.
const globChars = "*?[{"

// discoverer accumulates the files of a solution and its source.path
// children. Paths are recorded relative to root, the bundle root.
type discoverer struct {
	cfg    *discoverConfig
	root   string
	result *DiscoveryResult
	seen   map[string]bool
}

func newDiscoverer(root string, opts ...DiscoverOption) *discoverer {
	cfg := &discoverConfig{
		ignoreChecker: &noopIgnoreChecker{},
		statFunc:      os.Stat,
		readFile:      os.ReadFile,
		walkDir:       filepath.Walk,
	}
	for _, opt := range opts {
		opt(cfg)
	}
	return &discoverer{cfg: cfg, root: root, result: &DiscoveryResult{}, seen: make(map[string]bool)}
}

// discover adds the files of sol, which lives in dir. solRelPath is the
// solution file relative to the bundle root (empty for the root solution);
// children are its source.path child files, relative to dir. A path child
// cannot have children of its own, so the recursion is one level deep.
func (d *discoverer) discover(sol *solution.Solution, dir, solRelPath string, children []string) error {
	for _, dw := range DetectDynamicPaths(sol) {
		if solRelPath != "" {
			dw.Location = solRelPath + ":" + dw.Location
		}
		d.result.DynamicPaths = append(d.result.DynamicPaths, dw)
	}

	for _, rel := range append(fileReadPaths(sol), children...) {
		if err := d.add(dir, rel, StaticAnalysis); err != nil {
			return fmt.Errorf("static analysis: %w", err)
		}
	}
	for _, child := range children {
		if err := d.discoverChild(dir, child); err != nil {
			return err
		}
	}
	if err := d.addIncludes(sol, dir, solRelPath); err != nil {
		return err
	}
	d.addTestFiles(sol, dir)
	return nil
}

// discoverChild adds the files of the child solution at dir/file. The child
// file itself is already recorded, so an unreadable or invalid child adds
// nothing more.
func (d *discoverer) discoverChild(dir, file string) error {
	abs := filepath.Join(dir, file)
	child, ok := d.readSolution(abs)
	if !ok {
		return nil
	}
	if err := d.discover(child, filepath.Dir(abs), filepath.ToSlash(filepath.Clean(d.rebase(dir, file))), nil); err != nil {
		return fmt.Errorf("recursive discovery of sub-solution %s: %w", file, err)
	}
	return nil
}

func (d *discoverer) readSolution(path string) (*solution.Solution, bool) {
	content, err := d.cfg.readFile(path)
	if err != nil {
		return nil, false
	}
	var sol solution.Solution
	if err := sol.UnmarshalFromBytes(content); err != nil {
		return nil, false
	}
	return &sol, true
}

// addIncludes expands the bundle.include patterns of a solution in dir and
// records globs that match nothing.
func (d *discoverer) addIncludes(sol *solution.Solution, dir, solRelPath string) error {
	for _, raw := range sol.Bundle.Include {
		pattern := filepath.Clean(raw)
		isGlob := strings.ContainsAny(pattern, globChars)
		matches := []string{pattern}
		if isGlob {
			var err error
			if matches, err = expandSingleGlob(dir, pattern, d.cfg); err != nil {
				return fmt.Errorf("bundle.include expansion: failed to expand glob %q: %w", pattern, err)
			}
		}

		matched := false
		for _, rel := range matches {
			p := d.rebase(dir, rel)
			if err := addFileEntry(d.result, d.seen, d.cfg, d.root, p, ExplicitInclude); err != nil {
				return fmt.Errorf("bundle.include: %w", err)
			}
			matched = matched || d.seen[filepath.ToSlash(filepath.Clean(p))]
		}
		if isGlob && !matched {
			d.result.UnmatchedIncludes = append(d.result.UnmatchedIncludes, UnmatchedInclude{Pattern: raw, SolutionPath: solRelPath})
		}
	}
	return nil
}

// addTestFiles adds the files of spec.testing.cases[*].files. Test files may
// not exist yet and globs are validated at test time, so failures are skipped.
func (d *discoverer) addTestFiles(sol *solution.Solution, dir string) {
	if sol.Spec.Testing == nil {
		return
	}
	for _, tc := range sol.Spec.Testing.Cases {
		if tc == nil {
			continue
		}
		for _, ref := range tc.Files {
			matches := []string{ref}
			if strings.ContainsAny(ref, globChars) {
				expanded, err := expandSingleGlob(dir, ref, d.cfg)
				if err != nil {
					continue
				}
				matches = expanded
			}
			for _, rel := range matches {
				_ = d.add(dir, rel, TestInclude)
			}
		}
	}
}

func (d *discoverer) add(dir, rel string, source DiscoverySource) error {
	return addFileEntry(d.result, d.seen, d.cfg, d.root, d.rebase(dir, rel), source)
}

// rebase turns rel, relative to dir, into a path relative to the bundle root.
func (d *discoverer) rebase(dir, rel string) string {
	if dir == d.root {
		return rel
	}
	if r, err := filepath.Rel(d.root, filepath.Join(dir, rel)); err == nil {
		return r
	}
	return rel
}

// addFileEntry validates and adds a file to the discovery result, respecting ignore rules.
func addFileEntry(result *DiscoveryResult, seen map[string]bool, cfg *discoverConfig, bundleRoot, relPath string, source DiscoverySource) error {
	// Normalize — clean first, then convert to forward slashes so bundle
	// paths are always slash-separated regardless of OS.
	relPath = filepath.ToSlash(filepath.Clean(relPath))

	// Reject absolute paths (covers Unix /…, Windows C:/…, and root-relative /… after ToSlash)
	// Also reject Windows drive-relative paths like "C:foo" that bypass IsAbs().
	if filepath.IsAbs(relPath) || strings.HasPrefix(relPath, "/") || scafpath.HasWindowsDrivePrefix(relPath) {
		return fmt.Errorf("absolute path not allowed in bundle: %s", relPath)
	}

	// Reject path traversal above bundle root
	if strings.HasPrefix(relPath, "../") || relPath == ".." {
		return fmt.Errorf("path escapes bundle root: %s", relPath)
	}

	// Deduplicate
	if seen[relPath] {
		return nil
	}

	// Check ignore rules
	if cfg.ignoreChecker.IsIgnored(relPath) {
		return nil
	}

	// Verify the file exists
	absPath := filepath.Join(bundleRoot, relPath)
	info, err := cfg.statFunc(absPath)
	if err != nil {
		return fmt.Errorf("file not found: %s", relPath)
	}

	// Skip directories
	if info.IsDir() {
		return nil
	}

	// Check for symlinks that escape the bundle root
	resolved, err := filepath.EvalSymlinks(absPath)
	if err == nil {
		// Resolve the bundle root as well so both sides are canonical
		absBundleRoot, errRoot := filepath.EvalSymlinks(bundleRoot)
		if errRoot != nil {
			absBundleRoot, _ = filepath.Abs(bundleRoot)
		} else {
			absBundleRoot, _ = filepath.Abs(absBundleRoot)
		}
		absResolved, _ := filepath.Abs(resolved)
		if !strings.HasPrefix(absResolved, absBundleRoot+string(filepath.Separator)) && absResolved != absBundleRoot {
			return fmt.Errorf("symlink escapes bundle root: %s -> %s", relPath, resolved)
		}
	}

	seen[relPath] = true
	result.LocalFiles = append(result.LocalFiles, FileEntry{
		RelPath: relPath,
		Source:  source,
	})
	return nil
}

// fileReadPaths returns the literal local paths read by file provider steps
// in resolver resolve and transform phases and in workflow actions. Other
// file operations (write, delete, exists) are outputs or runtime checks and
// are not bundled.
func fileReadPaths(sol *solution.Solution) []string {
	var paths []string
	add := func(provider string, inputs map[string]*spec.ValueRef) {
		if provider != fileProviderName {
			return
		}
		if op := extractLiteralString(inputs, "operation"); op != "" && op != "read" {
			return
		}
		if p := extractLiteralString(inputs, "path"); isLocalPath(p) {
			paths = append(paths, p)
		}
	}

	for _, r := range sol.Spec.Resolvers {
		if r == nil {
			continue
		}
		if r.Resolve != nil {
			for _, ps := range r.Resolve.With {
				add(ps.Provider, ps.Inputs)
			}
		}
		if r.Transform != nil {
			for _, pt := range r.Transform.With {
				add(pt.Provider, pt.Inputs)
			}
		}
	}
	if wf := sol.Spec.Workflow; wf != nil {
		for _, actions := range []map[string]*actionpkg.Action{wf.Actions, wf.Finally} {
			for _, a := range actions {
				if a != nil {
					add(a.Provider, a.Inputs)
				}
			}
		}
	}
	return paths
}

// extractLiteralString returns the literal string value from a ValueRef inputs map,
// or empty string if the key is missing, nil, or not a literal string.
func extractLiteralString(inputs map[string]*spec.ValueRef, key string) string {
	if inputs == nil {
		return ""
	}
	vr := inputs[key]
	if vr == nil {
		return ""
	}
	// Only literal values are analyzed — expr, tmpl, rslvr, scrt, tkn are skipped.
	if vr.Expr != nil || vr.Tmpl != nil || vr.Resolver != nil || vr.Secret != nil || vr.Token != nil {
		return ""
	}
	s, ok := vr.Literal.(string)
	if !ok {
		return ""
	}
	return s
}

// isLocalPath returns true if a path looks like a local file reference.
// Local paths start with ./, ../, or are plain relative paths without @ or scheme.
func isLocalPath(path string) bool {
	if path == "" {
		return false
	}
	// URLs
	if strings.Contains(path, "://") {
		return false
	}
	// Catalog references (contain @)
	if strings.Contains(path, "@") {
		return false
	}
	// Absolute paths — technically these are local but forbidden in bundles
	if filepath.IsAbs(path) || strings.HasPrefix(path, "/") || strings.HasPrefix(path, "\\") {
		return false
	}
	return true
}

// expandSingleGlob expands a single glob pattern against the bundle root.
func expandSingleGlob(bundleRoot, pattern string, cfg *discoverConfig) ([]string, error) {
	var matches []string

	err := cfg.walkDir(bundleRoot, func(path string, info os.FileInfo, walkErr error) error {
		if walkErr != nil {
			return nil //nolint:nilerr // skip inaccessible paths
		}
		if info.IsDir() {
			return nil
		}

		rel, relErr := filepath.Rel(bundleRoot, path)
		if relErr != nil {
			return nil //nolint:nilerr // skip paths that can't be made relative
		}

		// Use forward slashes for matching consistency
		rel = filepath.ToSlash(rel)
		patternSlash := filepath.ToSlash(pattern)

		matched, matchErr := doublestar.Match(patternSlash, rel)
		if matchErr != nil {
			return nil //nolint:nilerr // skip invalid patterns
		}
		if matched {
			matches = append(matches, filepath.FromSlash(rel))
		}
		return nil
	})

	return matches, err
}
