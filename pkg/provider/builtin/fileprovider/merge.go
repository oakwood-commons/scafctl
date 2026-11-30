// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package fileprovider

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"

	scafpath "github.com/oakwood-commons/scafctl/pkg/filepath"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	yaml "gopkg.in/yaml.v3"
)

// MergeFormat defines the format strategy used by the merge operation.
type MergeFormat string

const (
	// MergeFormatAuto selects the merge strategy from the target file extension
	// (.json -> json, .yaml/.yml -> yaml, otherwise lines).
	MergeFormatAuto MergeFormat = "auto"

	// MergeFormatJSON parses a JSON object, recursively deep-merges maps, and
	// formats with two-space indentation plus a trailing newline.
	MergeFormatJSON MergeFormat = "json"

	// MergeFormatYAML parses a YAML mapping via map[string]any, recursively
	// deep-merges maps, and marshals YAML.
	MergeFormatYAML MergeFormat = "yaml"

	// MergeFormatLines preserves existing line order and appends incoming lines
	// that are not already present.
	MergeFormatLines MergeFormat = "lines"

	// DefaultMergeFormat is the default merge format when the format input is omitted.
	DefaultMergeFormat = MergeFormatAuto

	// MaxContentBytes is the maximum byte size accepted for file write and merge content.
	MaxContentBytes = 10 * 1024 * 1024

	// maxYAMLNodeVisits bounds expanded YAML AST node visits across alias
	// dereferences so alias bombs fail fast before materialization.
	maxYAMLNodeVisits = 100_000
)

var errMaxContentExceeded = errors.New("content exceeds maximum size")

type mergePathLock struct {
	ch   chan struct{}
	refs int
}

// lockMergeTarget serializes read-merge-write sequences targeting the same
// canonical destination path across concurrent workflow actions while honoring
// context cancellation before and during lock acquisition.
func (p *FileProvider) lockMergeTarget(ctx context.Context, absPath string) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	key := canonicalMergeLockKey(absPath)

	p.mergeMu.Lock()
	if p.mergeLocks == nil {
		p.mergeLocks = make(map[string]*mergePathLock)
	}
	entry, ok := p.mergeLocks[key]
	if !ok {
		entry = &mergePathLock{ch: make(chan struct{}, 1)}
		p.mergeLocks[key] = entry
	}
	entry.refs++
	p.mergeMu.Unlock()

	releaseRef := func() {
		p.mergeMu.Lock()
		entry.refs--
		if entry.refs == 0 {
			delete(p.mergeLocks, key)
		}
		p.mergeMu.Unlock()
	}

	select {
	case entry.ch <- struct{}{}:
		if err := ctx.Err(); err != nil {
			<-entry.ch
			releaseRef()
			return nil, err
		}
		return func() {
			<-entry.ch
			releaseRef()
		}, nil
	case <-ctx.Done():
		releaseRef()
		return nil, ctx.Err()
	}
}

func canonicalMergeLockKey(absPath string) string {
	cleanPath := filepath.Clean(absPath)
	if abs, err := filepath.Abs(cleanPath); err == nil {
		cleanPath = abs
	}
	if resolved, err := evalSymlinksLongestExisting(cleanPath); err == nil {
		return resolved
	}
	return cleanPath
}

// evalSymlinksLongestExisting resolves symlinks on the longest existing ancestor
// prefix of path and appends any not-yet-created trailing segments so lock keys
// and anchor comparisons stay identical before and after directory creation.
func evalSymlinksLongestExisting(path string) (string, error) {
	clean := filepath.Clean(path)
	resolved, err := filepath.EvalSymlinks(clean)
	if err == nil {
		return resolved, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	parent := filepath.Dir(clean)
	if parent == clean {
		return clean, nil
	}
	resolvedParent, err := evalSymlinksLongestExisting(parent)
	if err != nil {
		return "", err
	}
	return filepath.Join(resolvedParent, filepath.Base(clean)), nil
}

// IsValid reports whether f is a supported merge format.
func (f MergeFormat) IsValid() bool {
	switch f {
	case MergeFormatAuto, MergeFormatJSON, MergeFormatYAML, MergeFormatLines:
		return true
	default:
		return false
	}
}

// mergeOutcome holds the computed result of a merge operation before any disk mutation.
type mergeOutcome struct {
	format        MergeFormat
	status        FileWriteStatus
	modified      bool
	existingBytes []byte
	mergedBytes   []byte
	existingMode  os.FileMode
	existingInfo  os.FileInfo
}

// boundedBuffer caps in-memory serialized output at max bytes so amplification
// attacks abort immediately instead of allocating unbounded buffers.
type boundedBuffer struct {
	buf bytes.Buffer
	max int
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	if b.buf.Len()+len(p) > b.max {
		return 0, fmt.Errorf("%w of %d bytes", errMaxContentExceeded, b.max)
	}
	return b.buf.Write(p)
}

func (b *boundedBuffer) Bytes() []byte {
	return b.buf.Bytes()
}

// resolveMergeFormat validates the raw format input and resolves "auto" from absPath's extension.
func resolveMergeFormat(raw any, absPath string) (MergeFormat, MergeFormat, error) {
	declared := DefaultMergeFormat
	if raw != nil {
		s, ok := raw.(string)
		if !ok {
			return "", "", fmt.Errorf("format must be a string, got %T", raw)
		}
		if s != "" {
			declared = MergeFormat(s)
		}
	}
	if !declared.IsValid() {
		return "", "", fmt.Errorf("unsupported merge format %q (expected auto, json, yaml, or lines)", declared)
	}

	if declared != MergeFormatAuto {
		return declared, declared, nil
	}

	switch strings.ToLower(filepath.Ext(absPath)) {
	case ".json":
		return declared, MergeFormatJSON, nil
	case ".yaml", ".yml":
		return declared, MergeFormatYAML, nil
	default:
		return declared, MergeFormatLines, nil
	}
}

func parseMergeOptions(ctx context.Context, inputs map[string]any) (createDirs bool, explicitMode *os.FileMode, backup bool, err error) {
	if onConflictRaw, exists := inputs["onConflict"]; exists && onConflictRaw != nil {
		onConflictStr, ok := onConflictRaw.(string)
		if !ok {
			return false, nil, false, fmt.Errorf("onConflict must be a string, got %T", onConflictRaw)
		}
		if onConflictStr != "" {
			return false, nil, false, fmt.Errorf("onConflict %q is not supported for merge operation (only valid for write and write-tree)", onConflictStr)
		}
	}

	dedupePtr := boolPtrFromInputs(inputs, "dedupe")
	if v, exists := inputs["dedupe"]; exists && v != nil && dedupePtr == nil {
		return false, nil, false, fmt.Errorf("dedupe must be a boolean, got %T", v)
	}
	if dedupePtr != nil && *dedupePtr {
		return false, nil, false, fmt.Errorf("dedupe cannot be set to true for merge operation (format: lines deduplicates automatically)")
	}

	createDirsPtr := boolPtrFromInputs(inputs, "createDirs")
	if v, exists := inputs["createDirs"]; exists && v != nil && createDirsPtr == nil {
		return false, nil, false, fmt.Errorf("createDirs must be a boolean, got %T", v)
	}
	createDirs = createDirsPtr == nil || *createDirsPtr

	backupPtr := boolPtrFromInputs(inputs, "backup")
	if v, exists := inputs["backup"]; exists && v != nil && backupPtr == nil {
		return false, nil, false, fmt.Errorf("backup must be a boolean, got %T", v)
	}
	backup = resolveBackup(ctx, nil, backupPtr)

	if permRaw, exists := inputs["permissions"]; exists && permRaw != nil {
		permStr, ok := permRaw.(string)
		if !ok {
			return false, nil, false, fmt.Errorf("permissions must be an octal string like \"0600\", got %T", permRaw)
		}
		if permStr != "" {
			parsed, parseErr := strconv.ParseUint(permStr, 8, 32)
			if parseErr != nil || parsed > 0o777 {
				return false, nil, false, fmt.Errorf("invalid permissions %q: must be an octal string like \"0600\" (0000-0777)", permStr)
			}
			m := os.FileMode(parsed)
			explicitMode = &m
		}
	}

	return createDirs, explicitMode, backup, nil
}

func isNilMap(v any) bool {
	if v == nil {
		return true
	}
	rv := reflect.ValueOf(v)
	return rv.Kind() == reflect.Map && rv.IsNil()
}

func isExplicitAbsPath(p string) bool {
	return filepath.IsAbs(p) || scafpath.HasWindowsDrivePrefix(p) ||
		strings.HasPrefix(p, "/") || strings.HasPrefix(p, "\\")
}

func relWithinAnchor(anchor, absTarget string) (string, bool, error) {
	if anchor == "" {
		return "", false, nil
	}
	absAnchor, err := filepath.Abs(filepath.Clean(anchor))
	if err != nil {
		return "", false, err
	}
	if filepath.VolumeName(absAnchor) != filepath.VolumeName(absTarget) {
		return "", false, nil
	}
	rel, relErr := filepath.Rel(absAnchor, absTarget)
	if relErr != nil {
		return "", false, relErr
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false, nil
	}
	if rel == "." {
		return "", false, fmt.Errorf("path is a directory, not a file: %s", absTarget)
	}
	return rel, true, nil
}

func splitExistingAncestorDir(parentDir, leafRel string) (string, string, error) {
	cur := filepath.Clean(parentDir)
	rel := leafRel
	for {
		info, err := os.Stat(cur)
		if err == nil {
			if !info.IsDir() {
				return "", "", fmt.Errorf("parent path %s is not a directory", cur)
			}
			return cur, rel, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", "", fmt.Errorf("failed to stat parent directory %s: %w", cur, err)
		}
		next := filepath.Dir(cur)
		if next == cur {
			return cur, rel, nil
		}
		rel = filepath.Join(filepath.Base(cur), rel)
		cur = next
	}
}

// resolveMergeRootSpec resolves the trusted anchor directory and confined relative
// path for a merge target. Relative paths anchor at the active containment directory
// (output-dir, solution-dir, working-dir, or CWD); explicit absolute paths anchor at
// an enclosing context directory when contained within it, or at the deepest existing
// ancestor directory so one confined os.Root handle spans read, mkdir, backup, and write.
func resolveMergeRootSpec(ctx context.Context, absPath string, inputs map[string]any) (string, string, error) {
	absTarget, err := filepath.Abs(filepath.Clean(absPath))
	if err != nil {
		return "", "", err
	}
	parentDir := filepath.Dir(absTarget)
	baseName := filepath.Base(absTarget)
	if baseName == "." || baseName == ".." || baseName == string(filepath.Separator) || absTarget == parentDir {
		return "", "", fmt.Errorf("path is a directory, not a file: %s", absPath)
	}
	resolvedParent, rpErr := evalSymlinksLongestExisting(parentDir)
	if rpErr != nil {
		return "", "", rpErr
	}
	resolvedTargetKeepLeaf := filepath.Join(resolvedParent, baseName)

	if isAPIMode(ctx) {
		allowedRoots, rootErr := apiSandboxAllowedRoots(ctx, "merge")
		if rootErr != nil {
			return "", "", rootErr
		}
		for _, cand := range allowedRoots {
			realCand, rcErr := evalSymlinksLongestExisting(cand)
			if rcErr != nil {
				realCand = cand
			}
			rel, okRel, relErr := relWithinAnchor(realCand, resolvedTargetKeepLeaf)
			if relErr != nil {
				return "", "", relErr
			}
			if okRel {
				return realCand, rel, nil
			}
		}
		return "", "", fmt.Errorf("path %q escapes the API server workspace sandbox", absPath)
	}

	rawPath, _ := inputs["path"].(string)
	relativeTo, _ := inputs["relativeTo"].(string)
	mode, modeOK := provider.ExecutionModeFromContext(ctx)
	outputDir, hasOutputDir := provider.OutputDirectoryFromContext(ctx)
	enforceOutputDir := modeOK && mode == provider.CapabilityAction && hasOutputDir && outputDir != ""

	if rawPath != "" && !isExplicitAbsPath(rawPath) {
		var baseAnchor string
		switch relativeTo {
		case "solution":
			if solDir, ok := provider.SolutionDirectoryFromContext(ctx); ok && solDir != "" {
				baseAnchor = solDir
			} else if cwd, cwdErr := os.Getwd(); cwdErr == nil {
				baseAnchor = cwd
			}
		case "cwd":
			if cwd, ok := provider.WorkingDirectoryFromContext(ctx); ok && cwd != "" {
				baseAnchor = cwd
			} else if cwd, cwdErr := os.Getwd(); cwdErr == nil {
				baseAnchor = cwd
			}
		default:
			switch {
			case enforceOutputDir:
				baseAnchor = outputDir
			default:
				if cwd, ok := provider.WorkingDirectoryFromContext(ctx); ok && cwd != "" {
					baseAnchor = cwd
				} else if solDir, ok := provider.SolutionDirectoryFromContext(ctx); ok && solDir != "" {
					baseAnchor = solDir
				} else if cwd, cwdErr := os.Getwd(); cwdErr == nil {
					baseAnchor = cwd
				}
			}
		}

		_, okLexicalBase, dirErr := relWithinAnchor(baseAnchor, absTarget)
		if dirErr != nil {
			return "", "", dirErr
		}
		if okLexicalBase {
			absBase, absErr := filepath.Abs(filepath.Clean(baseAnchor))
			if absErr != nil {
				return "", "", absErr
			}
			realBase, rbErr := evalSymlinksLongestExisting(absBase)
			if rbErr != nil {
				realBase = absBase
			}
			relResolvedBase, okResolvedBase, resBaseErr := relWithinAnchor(realBase, resolvedTargetKeepLeaf)
			if resBaseErr != nil {
				return "", "", resBaseErr
			}
			if !okResolvedBase {
				return "", "", fmt.Errorf("path %q resolves outside anchor directory %q", absPath, baseAnchor)
			}
			if enforceOutputDir && (relativeTo == "solution" || relativeTo == "cwd") {
				absOut, outErr := filepath.Abs(filepath.Clean(outputDir))
				if outErr != nil {
					return "", "", outErr
				}
				realOut, roErr := evalSymlinksLongestExisting(absOut)
				if roErr != nil {
					realOut = absOut
				}
				relFromOut, okOut, outDirErr := relWithinAnchor(realOut, resolvedTargetKeepLeaf)
				if outDirErr != nil {
					return "", "", outDirErr
				}
				if !okOut {
					return "", "", fmt.Errorf("path %q resolves outside output directory %q", absPath, outputDir)
				}
				if len(relFromOut) < len(relResolvedBase) {
					return realOut, relFromOut, nil
				}
			}
			return realBase, relResolvedBase, nil
		}
	}

	// For explicit absolute paths (or unanchored relative traversals), prefer an
	// enclosing context directory when the target already lies within it.
	var candidates []string
	if enforceOutputDir {
		candidates = append(candidates, outputDir)
	}
	if cwd, ok := provider.WorkingDirectoryFromContext(ctx); ok && cwd != "" {
		candidates = append(candidates, cwd)
	}
	if solDir, ok := provider.SolutionDirectoryFromContext(ctx); ok && solDir != "" {
		candidates = append(candidates, solDir)
	}
	for _, cand := range candidates {
		absCand, absErr := filepath.Abs(filepath.Clean(cand))
		if absErr != nil {
			continue
		}
		realCand, rcErr := evalSymlinksLongestExisting(absCand)
		if rcErr != nil {
			realCand = absCand
		}
		rel, ok, dirErr := relWithinAnchor(realCand, resolvedTargetKeepLeaf)
		if dirErr != nil {
			return "", "", dirErr
		}
		if ok && provider.ValidatePathContainment(realCand, absTarget) == nil {
			return realCand, rel, nil
		}
	}

	return splitExistingAncestorDir(resolvedParent, baseName)
}

func createMissingAnchorRoot(anchorDir string) (*os.Root, error) {
	cleanAnchor := filepath.Clean(anchorDir)
	parentDir := filepath.Dir(cleanAnchor)
	baseName := filepath.Base(cleanAnchor)
	if parentDir == cleanAnchor || baseName == "." || baseName == string(filepath.Separator) {
		return os.OpenRoot(cleanAnchor)
	}
	ancDir, missingRel, err := splitExistingAncestorDir(parentDir, baseName)
	if err != nil {
		return nil, err
	}
	ancRoot, err := os.OpenRoot(ancDir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = ancRoot.Close() }()
	if err := ancRoot.MkdirAll(missingRel, 0o700); err != nil {
		return nil, err
	}
	return ancRoot.OpenRoot(missingRel)
}

func readRegularFileInRoot(root *os.Root, relPath, absPath string) ([]byte, os.FileMode, os.FileInfo, bool, error) {
	if root == nil {
		return nil, 0, nil, false, nil
	}

	lstatInfo, lstatErr := root.Lstat(relPath)
	if lstatErr != nil {
		if errors.Is(lstatErr, os.ErrNotExist) {
			return nil, 0, nil, false, nil
		}
		return nil, 0, nil, false, fmt.Errorf("failed to stat file %s: %w", absPath, lstatErr)
	}

	if lstatInfo.Mode()&os.ModeSymlink != 0 {
		return nil, 0, nil, false, fmt.Errorf("refusing to merge symlink: %s", absPath)
	}
	if lstatInfo.IsDir() {
		return nil, 0, nil, false, fmt.Errorf("path is a directory, not a file: %s", absPath)
	}
	if !lstatInfo.Mode().IsRegular() {
		return nil, 0, nil, false, fmt.Errorf("path is not a regular file: %s", absPath)
	}
	if lstatInfo.Size() > MaxContentBytes {
		return nil, 0, nil, false, fmt.Errorf("existing file %s exceeds maximum size of %d bytes (got %d)", absPath, MaxContentBytes, lstatInfo.Size())
	}

	// root.Open confines traversal within root; os.SameFile verifies that the
	// opened descriptor matches lstatInfo's regular-file inode identity.
	f, err := root.Open(relPath)
	if err != nil {
		return nil, 0, nil, false, fmt.Errorf("failed to open existing file %s: %w", absPath, err)
	}
	defer func() { _ = f.Close() }()

	fInfo, err := f.Stat()
	if err != nil {
		return nil, 0, nil, false, fmt.Errorf("failed to stat opened file %s: %w", absPath, err)
	}
	if !fInfo.Mode().IsRegular() {
		return nil, 0, nil, false, fmt.Errorf("path is not a regular file: %s", absPath)
	}
	if !os.SameFile(lstatInfo, fInfo) {
		return nil, 0, nil, false, fmt.Errorf("file %s was replaced during open", absPath)
	}
	if fInfo.Size() > MaxContentBytes {
		return nil, 0, nil, false, fmt.Errorf("existing file %s exceeds maximum size of %d bytes (got %d)", absPath, MaxContentBytes, fInfo.Size())
	}

	data, err := io.ReadAll(io.LimitReader(f, int64(MaxContentBytes)+1))
	if err != nil {
		return nil, 0, nil, false, fmt.Errorf("failed to read existing file %s: %w", absPath, err)
	}
	if len(data) > MaxContentBytes {
		return nil, 0, nil, false, fmt.Errorf("existing file %s exceeds maximum size of %d bytes", absPath, MaxContentBytes)
	}

	return data, fInfo.Mode(), fInfo, true, nil
}

// computeMerge evaluates the merge in memory without modifying the filesystem.
func computeMerge(absPath string, inputs map[string]any) (*mergeOutcome, error) {
	anchorDir, relPath, err := resolveMergeRootSpec(context.Background(), absPath, inputs)
	if err != nil {
		return nil, err
	}
	root, openErr := os.OpenRoot(anchorDir)
	if openErr != nil && !errors.Is(openErr, os.ErrNotExist) {
		return nil, fmt.Errorf("failed to stat file %s: %w", absPath, openErr)
	}
	if root != nil {
		defer func() { _ = root.Close() }()
	}
	return computeMergeInRoot(root, relPath, absPath, inputs)
}

func computeMergeInRoot(root *os.Root, relPath, absPath string, inputs map[string]any) (*mergeOutcome, error) {
	contentRaw, hasContent := inputs["content"]
	if !hasContent || isNilMap(contentRaw) {
		return nil, fmt.Errorf("content is required for merge operation")
	}
	if s, ok := contentRaw.(string); ok && len(s) > MaxContentBytes {
		return nil, fmt.Errorf("incoming content exceeds maximum size of %d bytes (got %d)", MaxContentBytes, len(s))
	}

	_, effectiveFormat, err := resolveMergeFormat(inputs["format"], absPath)
	if err != nil {
		return nil, err
	}

	existingBytes, existingMode, existingInfo, fileExists, err := readRegularFileInRoot(root, relPath, absPath)
	if err != nil {
		return nil, err
	}

	var mergedBytes []byte
	switch effectiveFormat {
	case MergeFormatJSON:
		mergedBytes, err = mergeJSONContent(absPath, existingBytes, fileExists, contentRaw)
	case MergeFormatYAML:
		mergedBytes, err = mergeYAMLContent(absPath, existingBytes, fileExists, contentRaw)
	case MergeFormatLines:
		mergedBytes, err = mergeLinesContent(existingBytes, fileExists, contentRaw)
	case MergeFormatAuto:
		return nil, fmt.Errorf("unexpected unresolved merge format %q", effectiveFormat)
	default:
		return nil, fmt.Errorf("unsupported merge format %q", effectiveFormat)
	}
	if err != nil {
		return nil, err
	}

	if len(mergedBytes) > MaxContentBytes {
		return nil, fmt.Errorf("merged content exceeds maximum size of %d bytes (got %d)", MaxContentBytes, len(mergedBytes))
	}

	outcome := &mergeOutcome{
		format:        effectiveFormat,
		existingBytes: existingBytes,
		mergedBytes:   mergedBytes,
		existingMode:  existingMode,
		existingInfo:  existingInfo,
	}

	switch {
	case !fileExists:
		outcome.status = StatusCreated
		outcome.modified = true
	case bytes.Equal(existingBytes, mergedBytes):
		outcome.status = StatusUnchanged
		outcome.modified = false
	default:
		outcome.status = StatusUpdated
		outcome.modified = true
	}

	return outcome, nil
}

func (p *FileProvider) executeMerge(ctx context.Context, absPath string, inputs map[string]any) (*provider.Output, error) {
	lgr := logger.FromContext(ctx)

	createDirs, explicitMode, backupFlag, err := parseMergeOptions(ctx, inputs)
	if err != nil {
		return nil, err
	}

	anchorDir, relPath, err := resolveMergeRootSpec(ctx, absPath, inputs)
	if err != nil {
		return nil, err
	}

	unlock, err := p.lockMergeTarget(ctx, absPath)
	if err != nil {
		return nil, err
	}
	defer unlock()

	root, openErr := os.OpenRoot(anchorDir)
	if openErr != nil && !errors.Is(openErr, os.ErrNotExist) {
		return nil, fmt.Errorf("failed to stat file %s: %w", absPath, openErr)
	}
	defer func() {
		if root != nil {
			_ = root.Close()
		}
	}()

	outcome, err := computeMergeInRoot(root, relPath, absPath, inputs)
	if err != nil {
		return nil, err
	}

	lgr.V(1).Info("file merge", "path", absPath, "format", string(outcome.format), "status", string(outcome.status), "modified", outcome.modified)

	outputData := map[string]any{
		"success":  true,
		"path":     absPath,
		"status":   string(outcome.status),
		"modified": outcome.modified,
		"format":   string(outcome.format),
	}

	if !outcome.modified {
		return &provider.Output{Data: outputData}, nil
	}

	if err := ctx.Err(); err != nil {
		return nil, err
	}

	fileMode := os.FileMode(0o600)
	if explicitMode != nil {
		fileMode = *explicitMode
	} else if outcome.status == StatusUpdated {
		fileMode = outcome.existingMode.Perm()
	}

	if root == nil {
		if !createDirs {
			return nil, fmt.Errorf("failed to open parent directory %s: %w", filepath.Dir(absPath), openErr)
		}
		createdRoot, createErr := createMissingAnchorRoot(anchorDir)
		if createErr != nil {
			return nil, fmt.Errorf("failed to create directories: %w", createErr)
		}
		root = createdRoot
	}

	if outcome.status == StatusCreated && createDirs {
		if parentRel := filepath.Dir(relPath); parentRel != "." {
			if err := root.MkdirAll(parentRel, 0o700); err != nil {
				return nil, fmt.Errorf("failed to create directories: %w", err)
			}
		}
	}

	var backupRel string
	if outcome.status == StatusUpdated && backupFlag {
		bpAbs, bpRel, backupErr := writeBackupInRoot(root, relPath, absPath, outcome.existingBytes, outcome.existingMode.Perm())
		if backupErr != nil {
			return nil, fmt.Errorf("backup failed: %w", backupErr)
		}
		backupRel = bpRel
		outputData["backupPath"] = bpAbs
	}

	if err := writeFileAtomicInRoot(root, relPath, absPath, outcome.mergedBytes, fileMode, outcome.existingInfo, outcome.existingBytes); err != nil {
		if backupRel != "" {
			_ = root.Remove(backupRel)
		}
		return nil, err
	}

	return &provider.Output{Data: outputData}, nil
}

func (p *FileProvider) executeDryRunMerge(ctx context.Context, absPath string, inputs map[string]any) (*provider.Output, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	_, _, backupFlag, err := parseMergeOptions(ctx, inputs)
	if err != nil {
		return nil, err
	}

	anchorDir, relPath, err := resolveMergeRootSpec(ctx, absPath, inputs)
	if err != nil {
		return nil, err
	}

	root, openErr := os.OpenRoot(anchorDir)
	if openErr != nil && !errors.Is(openErr, os.ErrNotExist) {
		return nil, fmt.Errorf("failed to stat file %s: %w", absPath, openErr)
	}
	if root != nil {
		defer func() { _ = root.Close() }()
	}

	outcome, err := computeMergeInRoot(root, relPath, absPath, inputs)
	if err != nil {
		return nil, err
	}

	data := map[string]any{
		"success":        true,
		"path":           absPath,
		"status":         string(outcome.status),
		"modified":       outcome.modified,
		"format":         string(outcome.format),
		"_dryRun":        true,
		"_plannedStatus": string(outcome.status),
		"_message":       dryRunMergeMessage(outcome.status, outcome.format, len(outcome.mergedBytes), absPath),
	}
	if backupFlag {
		data["_backup"] = true
	}

	return &provider.Output{Data: data}, nil
}

func dryRunMergeMessage(planned FileWriteStatus, format MergeFormat, contentLen int, absPath string) string {
	switch planned {
	case StatusCreated:
		return fmt.Sprintf("Would create %s via %s merge (%d bytes)", absPath, format, contentLen)
	case StatusUpdated:
		return fmt.Sprintf("Would update %s via %s merge (%d bytes)", absPath, format, contentLen)
	case StatusUnchanged:
		return fmt.Sprintf("Would skip %s (%s merge unchanged)", absPath, format)
	case StatusOverwritten, StatusSkipped, StatusAppended, StatusError:
		return fmt.Sprintf("Would merge %s (%s, planned: %s)", absPath, format, planned)
	default:
		return fmt.Sprintf("Would merge %s (%s, planned: %s)", absPath, format, planned)
	}
}

// writeBackupInRoot creates a backup copy inside root from the already-verified
// existingBytes slice without reopening the source file by pathname.
func writeBackupInRoot(root *os.Root, relPath, absPath string, existingBytes []byte, perm os.FileMode) (string, string, error) {
	var dst *os.File
	var backupRel string
	var backupAbs string

	for i := range settings.DefaultMaxBackups {
		candRel := relPath + ".bak"
		candAbs := absPath + ".bak"
		if i > 0 {
			candRel = fmt.Sprintf("%s.bak.%d", relPath, i)
			candAbs = fmt.Sprintf("%s.bak.%d", absPath, i)
		}
		f, openErr := root.OpenFile(candRel, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if openErr != nil {
			if errors.Is(openErr, os.ErrExist) {
				continue
			}
			return "", "", fmt.Errorf("create backup file %s: %w", candAbs, openErr)
		}
		dst = f
		backupRel = candRel
		backupAbs = candAbs
		break
	}
	if dst == nil {
		return "", "", fmt.Errorf("backup limit reached for %s: maximum %d backups", absPath, settings.DefaultMaxBackups)
	}

	committed := false
	defer func() {
		if !committed {
			_ = root.Remove(backupRel)
		}
	}()

	if _, err := dst.Write(existingBytes); err != nil {
		_ = dst.Close()
		return "", "", fmt.Errorf("copy to backup file: %w", err)
	}
	if perm != 0o600 {
		if err := dst.Chmod(perm); err != nil {
			_ = dst.Close()
			return "", "", fmt.Errorf("set backup permissions: %w", err)
		}
	}
	if err := dst.Sync(); err != nil {
		_ = dst.Close()
		return "", "", fmt.Errorf("sync backup file: %w", err)
	}
	if err := dst.Close(); err != nil {
		return "", "", fmt.Errorf("close backup file: %w", err)
	}

	committed = true
	return backupAbs, backupRel, nil
}

// writeFileAtomicInRoot writes data to a temporary file in relPath's directory
// inside root, sets permissions on the open descriptor, syncs, revalidates the
// target's inode and saved bytes, and atomically renames over relPath.
func writeFileAtomicInRoot(root *os.Root, relPath, absPath string, data []byte, fileMode os.FileMode, existingInfo os.FileInfo, existingBytes []byte) error {
	var randBytes [8]byte
	if _, err := rand.Read(randBytes[:]); err != nil {
		return fmt.Errorf("failed to generate temp file suffix: %w", err)
	}
	tmpRel := filepath.Join(filepath.Dir(relPath), fmt.Sprintf(".merge-%s.tmp", hex.EncodeToString(randBytes[:])))

	tmp, err := root.OpenFile(tmpRel, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("failed to create temp file for %s: %w", absPath, err)
	}
	var tmpInfo os.FileInfo
	committed := false
	defer func() {
		if !committed {
			if tmpInfo == nil {
				_ = root.Remove(tmpRel)
				return
			}
			if curInfo, statErr := root.Lstat(tmpRel); statErr == nil && curInfo.Mode()&os.ModeSymlink == 0 && os.SameFile(tmpInfo, curInfo) {
				_ = root.Remove(tmpRel)
			}
		}
	}()

	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("failed to write temp file: %w", err)
	}
	if fileMode != 0o600 {
		if err := tmp.Chmod(fileMode); err != nil {
			_ = tmp.Close()
			return fmt.Errorf("failed to set file permissions: %w", err)
		}
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("failed to sync temp file: %w", err)
	}
	tmpInfo, err = tmp.Stat()
	if err != nil {
		_ = tmp.Close()
		return fmt.Errorf("failed to stat temp file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("failed to close temp file: %w", err)
	}

	tmpCurrent, tmpStatErr := root.Lstat(tmpRel)
	if tmpStatErr != nil {
		return fmt.Errorf("failed to verify temp file: %w", tmpStatErr)
	}
	if tmpCurrent.Mode()&os.ModeSymlink != 0 || !os.SameFile(tmpInfo, tmpCurrent) {
		return fmt.Errorf("temp file for %s was replaced before rename", absPath)
	}

	if existingInfo == nil {
		if lstatInfo, lstatErr := root.Lstat(relPath); lstatErr == nil {
			if lstatInfo.Mode()&os.ModeSymlink != 0 {
				return fmt.Errorf("refusing to merge symlink: %s", absPath)
			}
			if lstatInfo.IsDir() {
				return fmt.Errorf("path is a directory, not a file: %s", absPath)
			}
			return fmt.Errorf("file %s was created concurrently during merge", absPath)
		} else if !errors.Is(lstatErr, os.ErrNotExist) {
			return fmt.Errorf("failed to stat target %s: %w", absPath, lstatErr)
		}
	} else {
		curBytes, _, curInfo, exists, readErr := readRegularFileInRoot(root, relPath, absPath)
		if readErr != nil {
			return readErr
		}
		if !exists {
			return fmt.Errorf("file %s was removed concurrently during merge", absPath)
		}
		if !os.SameFile(existingInfo, curInfo) || !bytes.Equal(existingBytes, curBytes) {
			return fmt.Errorf("file %s changed during merge", absPath)
		}
	}

	if err := root.Rename(tmpRel, relPath); err != nil {
		return fmt.Errorf("failed to rename merged file: %w", err)
	}
	committed = true
	return nil
}

func mergeJSONContent(absPath string, existingBytes []byte, fileExists bool, contentRaw any) ([]byte, error) {
	incomingMap, err := parseIncomingMap(contentRaw, MergeFormatJSON)
	if err != nil {
		return nil, err
	}

	mergedMap := incomingMap
	if fileExists {
		existingMap, parseErr := parseJSONObject(existingBytes)
		if parseErr != nil {
			return nil, fmt.Errorf("failed to parse existing JSON file %s: %w", absPath, parseErr)
		}
		mergeOwnedMaps(existingMap, incomingMap)
		mergedMap = existingMap
	}

	out := &boundedBuffer{max: MaxContentBytes}
	enc := json.NewEncoder(out)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(mergedMap); err != nil {
		return nil, fmt.Errorf("failed to marshal merged JSON: %w", err)
	}
	return out.Bytes(), nil
}

func mergeYAMLContent(absPath string, existingBytes []byte, fileExists bool, contentRaw any) ([]byte, error) {
	incomingMap, err := parseIncomingMap(contentRaw, MergeFormatYAML)
	if err != nil {
		return nil, err
	}

	mergedMap := incomingMap
	if fileExists {
		existingMap, parseErr := parseYAMLObject(existingBytes, true)
		if parseErr != nil {
			return nil, fmt.Errorf("failed to parse existing YAML file %s: %w", absPath, parseErr)
		}
		mergeOwnedMaps(existingMap, incomingMap)
		mergedMap = existingMap
	}

	prepared := prepareYAMLNumbers(mergedMap)
	out := &boundedBuffer{max: MaxContentBytes}
	enc := yaml.NewEncoder(out)
	if err := enc.Encode(prepared); err != nil {
		_ = enc.Close()
		return nil, fmt.Errorf("failed to marshal merged YAML: %w", err)
	}
	if err := enc.Close(); err != nil {
		return nil, fmt.Errorf("failed to finalize merged YAML: %w", err)
	}
	encoded := out.Bytes()
	if len(encoded) > 0 && encoded[len(encoded)-1] != '\n' {
		if len(encoded)+1 > MaxContentBytes {
			return nil, fmt.Errorf("%w of %d bytes", errMaxContentExceeded, MaxContentBytes)
		}
		encoded = append(encoded, '\n')
	}
	return encoded, nil
}

func mergeLinesContent(existingBytes []byte, fileExists bool, contentRaw any) ([]byte, error) {
	incomingStr, ok := contentRaw.(string)
	if !ok {
		return nil, fmt.Errorf("content for lines merge must be a string, got %T", contentRaw)
	}

	incomingLines := splitMergeLines(incomingStr)

	if !fileExists {
		seen := make(map[string]bool, len(incomingLines))
		unique := make([]string, 0, len(incomingLines))
		for _, line := range incomingLines {
			if !seen[line] {
				seen[line] = true
				unique = append(unique, line)
			}
		}
		if len(unique) == 0 {
			return []byte{}, nil
		}
		return []byte(strings.Join(unique, "\n") + "\n"), nil
	}

	existingLines := splitMergeLines(string(existingBytes))
	seen := make(map[string]bool, len(existingLines))
	for _, line := range existingLines {
		seen[line] = true
	}

	var added []string
	for _, line := range incomingLines {
		if !seen[line] {
			seen[line] = true
			added = append(added, line)
		}
	}

	if len(added) == 0 {
		return existingBytes, nil
	}

	eol := detectLineEnding(existingBytes)
	var buf bytes.Buffer
	if len(existingBytes) <= MaxContentBytes && len(incomingStr) <= MaxContentBytes {
		buf.Grow(len(existingBytes) + len(incomingStr) + 4)
	}
	buf.Write(existingBytes)
	if len(existingBytes) > 0 && existingBytes[len(existingBytes)-1] != '\n' {
		buf.WriteString(eol)
	}
	buf.WriteString(strings.Join(added, eol))
	buf.WriteString(eol)
	return buf.Bytes(), nil
}

// detectLineEnding returns "\r\n" when data exclusively uses CRLF line endings,
// otherwise "\n".
func detectLineEnding(data []byte) string {
	hasCRLF := false
	for i := 0; i < len(data); i++ {
		if data[i] == '\n' {
			if i > 0 && data[i-1] == '\r' {
				hasCRLF = true
			} else {
				return "\n"
			}
		}
	}
	if hasCRLF {
		return "\r\n"
	}
	return "\n"
}

// splitMergeLines splits text into logical lines without introducing a spurious
// trailing empty element from a final line terminator, and strips trailing '\r'.
func splitMergeLines(s string) []string {
	if s == "" {
		return nil
	}
	trimmed := strings.TrimSuffix(s, "\n")
	trimmed = strings.TrimSuffix(trimmed, "\r")
	rawLines := strings.Split(trimmed, "\n")
	lines := make([]string, len(rawLines))
	for i, l := range rawLines {
		lines[i] = strings.TrimRight(l, "\r")
	}
	return lines
}

func parseIncomingMap(contentRaw any, format MergeFormat) (map[string]any, error) {
	if s, ok := contentRaw.(string); ok {
		if format == MergeFormatJSON {
			m, err := parseJSONObject([]byte(s))
			if err != nil {
				return nil, fmt.Errorf("invalid incoming JSON content: %w", err)
			}
			return m, nil
		}
		m, err := parseYAMLObject([]byte(s), false)
		if err != nil {
			return nil, fmt.Errorf("invalid incoming YAML content: %w", err)
		}
		return m, nil
	}

	m, ok, err := normalizeMapValue(contentRaw)
	if err != nil {
		return nil, fmt.Errorf("invalid incoming %s content: %w", format, err)
	}
	if ok {
		return m, nil
	}
	return nil, fmt.Errorf("content for %s merge must be an object or %s string, got %T", format, strings.ToUpper(string(format)), contentRaw)
}

func parseJSONObject(data []byte) (map[string]any, error) {
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, fmt.Errorf("empty JSON content; expected a JSON object")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()

	var raw any
	if err := dec.Decode(&raw); err != nil {
		return nil, err
	}
	var trailing any
	if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
		if err == nil {
			return nil, fmt.Errorf("unexpected trailing JSON token")
		}
		return nil, err
	}

	obj, ok := raw.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("expected a JSON object, got %s", describeDecodedKind(raw))
	}
	return obj, nil
}

func parseYAMLObject(data []byte, allowEmpty bool) (map[string]any, error) {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var first yaml.Node
	if err := dec.Decode(&first); err != nil {
		if errors.Is(err, io.EOF) {
			if allowEmpty {
				return map[string]any{}, nil
			}
			return nil, fmt.Errorf("empty YAML content; expected a YAML mapping")
		}
		return nil, err
	}

	var extra yaml.Node
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		if err == nil {
			return nil, fmt.Errorf("multiple YAML documents are not supported; expected a single YAML mapping")
		}
		return nil, err
	}

	if len(first.Content) == 0 {
		if allowEmpty {
			return map[string]any{}, nil
		}
		return nil, fmt.Errorf("empty YAML content; expected a YAML mapping")
	}

	root := first.Content[0]
	if root.Kind == yaml.ScalarNode && root.ShortTag() == "!!null" && root.Value == "" && root.Style == 0 {
		if allowEmpty {
			return map[string]any{}, nil
		}
		return nil, fmt.Errorf("empty YAML content; expected a YAML mapping")
	}
	if root.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("expected a YAML mapping, got %s", describeYAMLNodeKind(root.Kind))
	}

	if err := validateYAMLNodeBudget(root); err != nil {
		return nil, err
	}

	var raw any
	if err := root.Decode(&raw); err != nil {
		return nil, err
	}
	m, ok, err := normalizeMapValue(raw)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("expected a YAML mapping, got %T", raw)
	}
	return m, nil
}

// validateYAMLNodeBudget walks a parsed YAML node graph following aliases to
// reject recursive alias cycles and alias-expansion bombs before decoding into Go maps.
func validateYAMLNodeBudget(root *yaml.Node) error {
	visits := 0
	scalarBytes := 0
	active := make(map[*yaml.Node]bool)

	var walk func(n *yaml.Node) error
	walk = func(n *yaml.Node) error {
		if n == nil {
			return nil
		}
		visits++
		if visits > maxYAMLNodeVisits {
			return fmt.Errorf("YAML document exceeds maximum expanded node count of %d", maxYAMLNodeVisits)
		}
		if n.Kind == yaml.AliasNode {
			target := n.Alias
			if target == nil {
				return nil
			}
			if active[target] {
				return fmt.Errorf("cyclic YAML alias is not supported")
			}
			active[target] = true
			err := walk(target)
			delete(active, target)
			return err
		}
		scalarBytes += len(n.Value)
		if scalarBytes > MaxContentBytes {
			return fmt.Errorf("expanded YAML content exceeds maximum size of %d bytes", MaxContentBytes)
		}
		for _, child := range n.Content {
			if err := walk(child); err != nil {
				return err
			}
		}
		return nil
	}

	return walk(root)
}

func describeDecodedKind(v any) string {
	switch v.(type) {
	case nil:
		return "null"
	case []any:
		return "array"
	case string:
		return "string"
	case bool:
		return "boolean"
	case json.Number, float64, int, int64:
		return "number"
	default:
		return fmt.Sprintf("%T", v)
	}
}

func describeYAMLNodeKind(k yaml.Kind) string {
	switch k {
	case yaml.DocumentNode:
		return "document"
	case yaml.MappingNode:
		return "mapping"
	case yaml.SequenceNode:
		return "sequence"
	case yaml.ScalarNode:
		return "scalar"
	case yaml.AliasNode:
		return "alias"
	default:
		return "non-mapping node"
	}
}

// normalizeMapValue converts any Go map value into a freshly cloned map[string]any,
// recursively normalizing nested maps and slices. Returns (nil, false, nil) if v is not a map.
func normalizeMapValue(v any) (map[string]any, bool, error) {
	if v == nil {
		return nil, false, nil
	}
	if m, ok := v.(map[string]any); ok {
		if m == nil {
			return map[string]any{}, true, nil
		}
		out := make(map[string]any, len(m))
		for k, val := range m {
			normVal, err := normalizeAnyValue(val)
			if err != nil {
				return nil, false, err
			}
			out[k] = normVal
		}
		return out, true, nil
	}

	rv := reflect.ValueOf(v)
	if rv.Kind() != reflect.Map {
		return nil, false, nil
	}
	if rv.IsNil() {
		return map[string]any{}, true, nil
	}

	out := make(map[string]any, rv.Len())
	iter := rv.MapRange()
	for iter.Next() {
		keyVal := iter.Key().Interface()
		keyStr := fmt.Sprint(keyVal)
		if _, exists := out[keyStr]; exists {
			return nil, false, fmt.Errorf("duplicate map key %q after string normalization", keyStr)
		}
		normVal, err := normalizeAnyValue(iter.Value().Interface())
		if err != nil {
			return nil, false, err
		}
		out[keyStr] = normVal
	}
	return out, true, nil
}

func normalizeAnyValue(v any) (any, error) {
	if v == nil {
		return nil, nil
	}
	if m, ok, err := normalizeMapValue(v); err != nil || ok {
		return m, err
	}
	if s, ok := v.([]any); ok {
		if s == nil {
			return []any(nil), nil
		}
		cloned := make([]any, len(s))
		for i, elem := range s {
			normElem, err := normalizeAnyValue(elem)
			if err != nil {
				return nil, err
			}
			cloned[i] = normElem
		}
		return cloned, nil
	}

	rv := reflect.ValueOf(v)
	if rv.Kind() == reflect.Slice {
		if rv.IsNil() {
			return []any(nil), nil
		}
		cloned := make([]any, rv.Len())
		for i := range rv.Len() {
			normElem, err := normalizeAnyValue(rv.Index(i).Interface())
			if err != nil {
				return nil, err
			}
			cloned[i] = normElem
		}
		return cloned, nil
	}
	return v, nil
}

// prepareYAMLNumbers converts json.Number values into native signed, unsigned, or
// floating-point Go values so gopkg.in/yaml.v3 emits exact unquoted numbers.
func prepareYAMLNumbers(v any) any {
	switch val := v.(type) {
	case json.Number:
		if i, err := val.Int64(); err == nil {
			return i
		}
		if u, err := strconv.ParseUint(val.String(), 10, 64); err == nil {
			return u
		}
		if f, err := val.Float64(); err == nil {
			return f
		}
		return val.String()
	case map[string]any:
		out := make(map[string]any, len(val))
		for k, elem := range val {
			out[k] = prepareYAMLNumbers(elem)
		}
		return out
	case []any:
		out := make([]any, len(val))
		for i, elem := range val {
			out[i] = prepareYAMLNumbers(elem)
		}
		return out
	default:
		return v
	}
}

// deepMergeMaps normalizes and clones dst and src once, then recursively merges
// src into dst without mutating either caller map or re-cloning subtrees.
func deepMergeMaps(dst, src map[string]any) (map[string]any, error) {
	dstOwned, _, err := normalizeMapValue(dst)
	if err != nil {
		return nil, err
	}
	if dstOwned == nil {
		dstOwned = map[string]any{}
	}

	srcOwned, _, err := normalizeMapValue(src)
	if err != nil {
		return nil, err
	}
	if srcOwned == nil {
		return dstOwned, nil
	}

	mergeOwnedMaps(dstOwned, srcOwned)
	return dstOwned, nil
}

// mergeOwnedMaps recursively merges src into dst in place in linear O(N) time.
// Both maps and all nested maps and slices must already be normalized and owned.
func mergeOwnedMaps(dst, src map[string]any) {
	for k, srcVal := range src {
		if srcMap, srcIsMap := srcVal.(map[string]any); srcIsMap {
			if dstMap, dstIsMap := dst[k].(map[string]any); dstIsMap {
				mergeOwnedMaps(dstMap, srcMap)
				continue
			}
		}
		dst[k] = srcVal
	}
}
