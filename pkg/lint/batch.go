// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package lint

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	iofs "io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/bmatcuk/doublestar/v4"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/fs"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/source"
	"gopkg.in/yaml.v3"
)

var (
	// ErrInvalidLintTarget indicates malformed glob syntax, invalid flag combinations,
	// or a non-local reference passed to -f/--file.
	ErrInvalidLintTarget = errors.New("invalid lint target")

	// ErrNoMatchedFiles indicates target expansion and --exclude filtering matched zero files.
	ErrNoMatchedFiles = errors.New("no solution files matched")
)

// skippedWalkDirs lists directory names skipped during recursive lint directory walks.
var skippedWalkDirs = map[string]bool{
	".git":         true,
	".hg":          true,
	".svn":         true,
	"node_modules": true,
	"vendor":       true,
}

// BatchFileSummary summarizes lint findings for a single file in a multi-file batch.
type BatchFileSummary struct {
	File       string     `json:"file" yaml:"file" doc:"Solution file path" maxLength:"512" example:"examples/solutions/hello-world/solution.yaml"`
	Findings   []*Finding `json:"findings" yaml:"findings" doc:"Lint findings for this file" maxItems:"1000"`
	ErrorCount int        `json:"errorCount" yaml:"errorCount" doc:"Number of error-level findings" maximum:"1000" example:"0"`
	WarnCount  int        `json:"warnCount" yaml:"warnCount" doc:"Number of warning-level findings" maximum:"1000" example:"0"`
	InfoCount  int        `json:"infoCount" yaml:"infoCount" doc:"Number of info-level findings" maximum:"1000" example:"0"`
}

// BatchResult aggregates lint results across multiple solution files.
type BatchResult struct {
	Files           []*BatchFileSummary `json:"files" yaml:"files" doc:"Per-file lint results" maxItems:"10000"`
	Findings        []*Finding          `json:"findings" yaml:"findings" doc:"All findings across all linted files" maxItems:"100000"`
	TotalFiles      int                 `json:"totalFiles" yaml:"totalFiles" doc:"Total number of solution files linted" maximum:"100000" example:"10"`
	CleanFiles      int                 `json:"cleanFiles" yaml:"cleanFiles" doc:"Number of files with zero error-level findings" maximum:"100000" example:"9"`
	FilesWithErrors int                 `json:"filesWithErrors" yaml:"filesWithErrors" doc:"Number of files with one or more error-level findings" maximum:"100000" example:"1"`
	ErrorCount      int                 `json:"errorCount" yaml:"errorCount" doc:"Total number of error-level findings" maximum:"100000" example:"1"`
	WarnCount       int                 `json:"warnCount" yaml:"warnCount" doc:"Total number of warning-level findings" maximum:"100000" example:"2"`
	InfoCount       int                 `json:"infoCount" yaml:"infoCount" doc:"Total number of info-level findings" maximum:"100000" example:"0"`
}

// ExpandedTargets holds resolved file paths from -f/--file and --exclude expansion.
type ExpandedTargets struct {
	// Files contains deduplicated absolute file paths in deterministic order.
	Files []string
	// DisplayPaths maps each absolute file path in Files to a user-friendly
	// relative (when under baseDir) or clean path for output.
	DisplayPaths map[string]string
	// IsBatch is true when expansion came from multiple -f flags, a directory,
	// or a glob pattern, selecting BatchResult output over single-file Result.
	IsBatch bool
}

// HasGlobMeta reports whether path contains doublestar/shell glob metacharacters.
func HasGlobMeta(p string) bool {
	if strings.ContainsAny(p, "*?[") {
		return true
	}
	openIdx := strings.IndexByte(p, '{')
	if openIdx >= 0 && strings.IndexByte(p[openIdx+1:], '}') >= 0 {
		return true
	}
	return false
}

// ValidateLintFileTarget validates a single -f/--file flag value for the lint
// command. Local files, local directories, doublestar globs, and '-' (stdin)
// are accepted; URLs, OCI references, and non-existent bare catalog names are
// rejected with a hint to pass remote/catalog references positionally.
func ValidateLintFileTarget(ctx context.Context, target, cmdUsage string) error {
	if target == "" || target == "-" {
		return nil
	}
	if strings.Contains(target, "://") {
		_, err := source.ValidateFileFlagPositional(target, cmdUsage)
		return err
	}
	if HasGlobMeta(target) {
		if !doublestar.ValidatePattern(filepath.ToSlash(target)) {
			return fmt.Errorf("%w: invalid glob pattern %q", ErrInvalidLintTarget, target)
		}
		return nil
	}
	if target == "." || target == ".." {
		return nil
	}
	if abs, err := provider.AbsFromContext(ctx, target); err == nil {
		if _, statErr := os.Stat(abs); statErr == nil {
			return nil
		}
	} else if _, statErr := os.Stat(target); statErr == nil {
		return nil
	}
	_, err := source.ValidateFileFlagPositional(target, cmdUsage)
	return err
}

// ShouldUseBatchLint reports whether the supplied targets and excludes should
// execute through multi-target batch expansion rather than the single-target
// auto-discover/reference/single-file path.
func ShouldUseBatchLint(ctx context.Context, targets, excludes []string) bool {
	if len(targets) == 0 {
		return false
	}
	if len(targets) > 1 {
		return true
	}
	t := targets[0]
	if t == "" || t == "-" || strings.Contains(t, "://") {
		return false
	}
	if c, err := source.Classify(t); err == nil {
		switch c.Kind {
		case source.KindURL, source.KindRemoteRef, source.KindCatalogQualified:
			return false
		case source.KindBareName:
			if strings.Contains(t, "@") {
				return false
			}
		case source.KindUnknown, source.KindAutoDiscover, source.KindStdin, source.KindLocalFile:
		}
	}
	if HasGlobMeta(t) {
		return true
	}
	abs, err := provider.AbsFromContext(ctx, t)
	if err != nil {
		abs = t
	}
	if fi, statErr := os.Stat(abs); statErr == nil && fi.IsDir() {
		return true
	}
	return len(excludes) > 0
}

// ExpandTargets resolves files, directories, and doublestar globs into an
// ordered, deduplicated list of local solution files with excludes applied.
func ExpandTargets(
	ctx context.Context,
	targets []string,
	excludes []string,
	binaryName string,
) (*ExpandedTargets, error) {
	if binaryName == "" {
		binaryName = settings.CliBinaryName
	}

	normExcludes := make([]string, 0, len(excludes))
	for _, ex := range excludes {
		trimmed := strings.TrimSpace(ex)
		if trimmed == "" {
			continue
		}
		slashPat := filepath.ToSlash(trimmed)
		if !doublestar.ValidatePattern(slashPat) {
			return nil, fmt.Errorf("%w: invalid --exclude pattern %q", ErrInvalidLintTarget, ex)
		}
		normExcludes = append(normExcludes, slashPat)
	}

	for _, t := range targets {
		if t == "-" && len(targets) > 1 {
			return nil, fmt.Errorf("%w: cannot combine stdin ('-') with multiple -f/--file targets", ErrInvalidLintTarget)
		}
	}

	baseDir, err := provider.GetWorkingDirectory(ctx)
	if err != nil || baseDir == "" {
		baseDir, _ = os.Getwd()
	}

	recognized := buildRecognizedFileNames(ctx, binaryName)
	isBatch := len(targets) > 1
	seen := make(map[string]bool)
	var files []string
	displayPaths := make(map[string]string)

	addCandidate := func(absPath string) {
		cleanAbs := filepath.Clean(absPath)
		if seen[cleanAbs] {
			return
		}
		relDisp := relativeDisplayPath(baseDir, cleanAbs)
		if isExcludedPath(normExcludes, relDisp, cleanAbs) {
			return
		}
		seen[cleanAbs] = true
		files = append(files, cleanAbs)
		displayPaths[cleanAbs] = relDisp
	}

	for _, rawTarget := range targets {
		if rawTarget == "" {
			continue
		}
		absTarget, absErr := provider.AbsFromContext(ctx, rawTarget)
		if absErr != nil {
			absTarget = rawTarget
		}

		if HasGlobMeta(rawTarget) {
			isBatch = true
			slashPattern := filepath.ToSlash(absTarget)
			if !doublestar.ValidatePattern(slashPattern) {
				return nil, fmt.Errorf("%w: invalid glob pattern %q", ErrInvalidLintTarget, rawTarget)
			}
			matches, globErr := doublestar.FilepathGlob(absTarget, doublestar.WithFilesOnly())
			if globErr != nil {
				return nil, fmt.Errorf("%w: expanding glob %q: %w", ErrInvalidLintTarget, rawTarget, globErr)
			}
			sort.Strings(matches)
			filterWildcardLeaf := HasGlobMeta(filepath.Base(filepath.ToSlash(rawTarget)))
			for _, m := range matches {
				if (filterWildcardLeaf || recognized.sniff[filepath.Base(m)]) && !isDiscoveredSolutionFile(m, recognized) {
					continue
				}
				addCandidate(m)
			}
			continue
		}

		fi, statErr := os.Stat(absTarget)
		if statErr != nil {
			if errors.Is(statErr, os.ErrNotExist) {
				return nil, fmt.Errorf("file not found: %s: %w", rawTarget, ErrNoMatchedFiles)
			}
			return nil, statErr
		}

		if fi.IsDir() {
			isBatch = true
			walked, walkErr := discoverSolutionsInDir(absTarget, recognized)
			if walkErr != nil {
				return nil, walkErr
			}
			for _, wPath := range walked {
				addCandidate(wPath)
			}
			continue
		}

		addCandidate(absTarget)
	}

	if len(files) == 0 {
		return nil, fmt.Errorf("%w: 0 files matched %v", ErrNoMatchedFiles, targets)
	}

	return &ExpandedTargets{
		Files:        files,
		DisplayPaths: displayPaths,
		IsBatch:      isBatch,
	}, nil
}

// Batch lints all files in expanded in-process and aggregates findings
// after applying minSeverity filtering per file.
func Batch(
	ctx context.Context,
	expanded *ExpandedTargets,
	minSeverity string,
	registry providerLookup,
	opts ...Option,
) *BatchResult {
	batch := &BatchResult{
		Files:    make([]*BatchFileSummary, 0, len(expanded.Files)),
		Findings: make([]*Finding, 0),
	}
	if expanded == nil {
		return batch
	}

	for _, absFile := range expanded.Files {
		disp := expanded.DisplayPaths[absFile]
		if disp == "" {
			disp = absFile
		}

		var fileRes *Result
		raw, readErr := fs.ReadFileConfined(absFile)
		if readErr != nil {
			fileRes = &Result{
				File: disp,
				Findings: []*Finding{{
					Severity:   SeverityError,
					Category:   "load",
					Location:   disp,
					Message:    fmt.Sprintf("failed to read file: %v", readErr),
					RuleName:   "load-error",
					SourceFile: disp,
				}},
				ErrorCount: 1,
			}
		} else {
			sol, loadErr := LoadComposedFromBytes(raw, absFile)
			if loadErr != nil {
				fileRes = &Result{
					File: disp,
					Findings: []*Finding{{
						Severity:   SeverityError,
						Category:   "syntax",
						Location:   disp,
						Message:    fmt.Sprintf("failed to parse solution: %v", loadErr),
						RuleName:   "parse-error",
						SourceFile: disp,
					}},
					ErrorCount: 1,
				}
			} else {
				fileRes = SolutionWithContext(ctx, sol, absFile, registry, opts...)
				fileRes.File = disp
			}
		}

		fileRes = FilterBySeverity(fileRes, minSeverity)
		baseDir, _ := provider.GetWorkingDirectory(ctx)
		if baseDir == "" {
			baseDir, _ = os.Getwd()
		}
		NormalizeFindingSourceFiles(fileRes.Findings, absFile, disp, baseDir)

		summary := &BatchFileSummary{
			File:       disp,
			Findings:   fileRes.Findings,
			ErrorCount: fileRes.ErrorCount,
			WarnCount:  fileRes.WarnCount,
			InfoCount:  fileRes.InfoCount,
		}
		if summary.Findings == nil {
			summary.Findings = []*Finding{}
		}
		batch.Files = append(batch.Files, summary)
		batch.Findings = append(batch.Findings, summary.Findings...)
		batch.TotalFiles++
		if summary.ErrorCount > 0 {
			batch.FilesWithErrors++
		} else {
			batch.CleanFiles++
		}
		batch.ErrorCount += summary.ErrorCount
		batch.WarnCount += summary.WarnCount
		batch.InfoCount += summary.InfoCount
	}

	return batch
}

type recognizedFileNames struct {
	solution map[string]bool
	sniff    map[string]bool
}

func buildRecognizedFileNames(ctx context.Context, binaryName string) recognizedFileNames {
	solNames := make(map[string]bool)
	var taskNames []string
	for _, n := range settings.SolutionFileNamesFor(binaryName) {
		if settings.IsTaskFile(n) {
			taskNames = append(taskNames, n)
		} else {
			solNames[n] = true
		}
	}
	var (
		customActions, additional            []string
		actionFromConfig, solutionFromConfig bool
	)
	if s, ok := settings.FromContext(ctx); ok && s != nil {
		customActions = s.ActionDiscoveryFileNames
		actionFromConfig = s.ActionDiscoveryFromConfig
		additional = s.SolutionDiscoveryFileNames
		solutionFromConfig = s.SolutionDiscoveryFromConfig
	}
	if cfg := config.FromContext(ctx); cfg != nil {
		if len(customActions) == 0 || actionFromConfig {
			customActions = cfg.Discovery.ActionFiles
		}
		if len(additional) == 0 || solutionFromConfig {
			additional = cfg.Discovery.AdditionalFileNames
		}
	}
	for _, n := range settings.AppendAdditionalFileNames(nil, additional) {
		solNames[n] = true
	}
	sniffNames := make(map[string]bool)
	for _, n := range taskNames {
		if !solNames[n] {
			sniffNames[n] = true
		}
	}
	for _, n := range settings.ActionOnlyFileNames(customActions) {
		if !solNames[n] {
			sniffNames[n] = true
		}
	}
	return recognizedFileNames{solution: solNames, sniff: sniffNames}
}

// NormalizeFindingSourceFiles normalizes finding SourceFile paths for batch
// output so root findings display disp and composed-child paths display
// relative to baseDir when possible.
func NormalizeFindingSourceFiles(findings []*Finding, absFile, disp, baseDir string) {
	cleanAbs := filepath.Clean(absFile)
	for _, f := range findings {
		switch {
		case f.SourceFile == "" || filepath.Clean(f.SourceFile) == cleanAbs:
			f.SourceFile = disp
		case baseDir != "":
			f.SourceFile = relativeDisplayPath(baseDir, f.SourceFile)
		}
		if f.Location == absFile || f.Location == cleanAbs {
			f.Location = disp
		}
	}
}

func discoverSolutionsInDir(rootDir string, recognized recognizedFileNames) ([]string, error) {
	cleanRoot := filepath.Clean(rootDir)
	root, err := os.OpenRoot(cleanRoot)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()

	var discovered []string
	err = filepath.WalkDir(cleanRoot, func(p string, d iofs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if p != cleanRoot && skippedWalkDirs[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		if isDiscoveredSolutionInRoot(root, cleanRoot, p, recognized) {
			discovered = append(discovered, p)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(discovered)
	return discovered, nil
}

func isDiscoveredSolutionInRoot(root *os.Root, cleanRoot, filePath string, recognized recognizedFileNames) bool {
	base := filepath.Base(filePath)
	if recognized.solution[base] {
		return true
	}
	rel, err := filepath.Rel(cleanRoot, filepath.Clean(filePath))
	if err != nil || !filepath.IsLocal(rel) {
		return false
	}
	if recognized.sniff[base] {
		raw, readErr := root.ReadFile(rel)
		if readErr != nil {
			return true
		}
		return solution.MayBeSolutionYAML(raw)
	}
	ext := strings.ToLower(filepath.Ext(base))
	if ext != ".yaml" && ext != ".yml" && ext != ".json" {
		return false
	}
	raw, err := root.ReadFile(rel)
	if err != nil || len(raw) == 0 {
		return false
	}
	return bytesHaveSolutionHeader(ext, raw)
}

func isDiscoveredSolutionFile(filePath string, recognized recognizedFileNames) bool {
	base := filepath.Base(filePath)
	if recognized.solution[base] {
		return true
	}
	if recognized.sniff[base] {
		raw, readErr := fs.ReadFileConfined(filePath)
		if readErr != nil {
			return true
		}
		return solution.MayBeSolutionYAML(raw)
	}
	ext := strings.ToLower(filepath.Ext(base))
	if ext != ".yaml" && ext != ".yml" && ext != ".json" {
		return false
	}
	raw, err := fs.ReadFileConfined(filePath)
	if err != nil || len(raw) == 0 {
		return false
	}
	return bytesHaveSolutionHeader(ext, raw)
}

const solutionAPIVersionPrefix = "scafctl.io/"

func hasSolutionHeaderValues(apiVersion, kind string) bool {
	trimmedAPI := strings.TrimSpace(apiVersion)
	hasScafctlPrefix := len(trimmedAPI) >= len(solutionAPIVersionPrefix) &&
		strings.EqualFold(trimmedAPI[:len(solutionAPIVersionPrefix)], solutionAPIVersionPrefix)
	return hasScafctlPrefix || strings.EqualFold(strings.TrimSpace(kind), solution.SolutionKind)
}

func bytesHaveSolutionHeader(ext string, raw []byte) bool {
	switch ext {
	case ".yaml", ".yml":
		return yamlBytesHaveSolutionHeader(raw)
	case ".json":
		return jsonBytesHaveSolutionHeader(raw)
	default:
		return false
	}
}

func yamlBytesHaveSolutionHeader(raw []byte) bool {
	if len(raw) == 0 {
		return false
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return false
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 {
		return false
	}
	root := doc.Content[0]
	if root.Kind != yaml.MappingNode {
		return false
	}
	var apiVersion, kind string
	for i := 0; i+1 < len(root.Content); i += 2 {
		kNode := root.Content[i]
		vNode := root.Content[i+1]
		if vNode.Kind != yaml.ScalarNode || vNode.Tag == "!!null" {
			continue
		}
		switch kNode.Value {
		case "apiVersion":
			apiVersion = vNode.Value
		case "kind":
			kind = vNode.Value
		}
	}
	return hasSolutionHeaderValues(apiVersion, kind)
}

func jsonBytesHaveSolutionHeader(raw []byte) bool {
	if len(raw) == 0 {
		return false
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return false
	}
	apiVersion, _ := doc["apiVersion"].(string)
	kind, _ := doc["kind"].(string)
	return hasSolutionHeaderValues(apiVersion, kind)
}

func relativeDisplayPath(baseDir, absPath string) string {
	if baseDir != "" {
		if rel, err := filepath.Rel(baseDir, absPath); err == nil && !strings.HasPrefix(rel, "..") {
			return filepath.ToSlash(rel)
		}
	}
	return filepath.ToSlash(absPath)
}

func isExcludedPath(normExcludes []string, relSlash, absPath string) bool {
	if len(normExcludes) == 0 {
		return false
	}
	absSlash := filepath.ToSlash(absPath)
	baseName := filepath.Base(absPath)
	for _, pat := range normExcludes {
		if ok, err := doublestar.Match(pat, relSlash); err == nil && ok {
			return true
		}
		if ok, err := doublestar.Match(pat, absSlash); err == nil && ok {
			return true
		}
		if !strings.Contains(pat, "/") {
			if ok, err := doublestar.Match(pat, baseName); err == nil && ok {
				return true
			}
		}
	}
	return false
}
