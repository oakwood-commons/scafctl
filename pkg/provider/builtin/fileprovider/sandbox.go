// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package fileprovider

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	scafpath "github.com/oakwood-commons/scafctl/pkg/filepath"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/runmode"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/state"
)

// apiSandboxAllowedRoots returns the cleaned absolute root directories within
// which file operations are permitted when executing in API server mode.
//
// Read-only operations ("read", "exists", "state_load") may read from the
// staged solution/workspace directory and, when an explicit action output
// directory is active, from that output directory. Mutating operations
// ("write", "merge", "delete", "write-tree", "state_save", "state_delete") are
// confined to the active output directory when set, or otherwise to the staged
// solution/workspace directory. Process CWD (os.Getwd) is never trusted.
func apiSandboxAllowedRoots(ctx context.Context, operation string) ([]string, error) {
	solDir, _ := provider.SolutionDirectoryFromContext(ctx)
	outDir, _ := provider.OutputDirectoryFromContext(ctx)
	mode, modeOK := provider.ExecutionModeFromContext(ctx)
	isActionWithOutDir := modeOK && mode == provider.CapabilityAction && outDir != ""
	isStateOp := strings.HasPrefix(operation, "state_")

	var rawRoots []string
	switch {
	case operation == "state_load":
		if outDir != "" {
			rawRoots = append(rawRoots, outDir)
		}
		if solDir != "" {
			rawRoots = append(rawRoots, solDir)
		}
	case isStateOp:
		if outDir != "" {
			rawRoots = append(rawRoots, outDir)
		} else if solDir != "" {
			rawRoots = append(rawRoots, solDir)
		}
	case isReadOnlyOperation(operation):
		if solDir != "" {
			rawRoots = append(rawRoots, solDir)
		}
		if isActionWithOutDir {
			rawRoots = append(rawRoots, outDir)
		}
	default:
		if isActionWithOutDir {
			rawRoots = append(rawRoots, outDir)
		} else if solDir != "" {
			rawRoots = append(rawRoots, solDir)
		}
	}

	roots := make([]string, 0, len(rawRoots))
	for _, r := range rawRoots {
		if r == "" {
			continue
		}
		absRoot, err := filepath.Abs(filepath.Clean(r))
		if err != nil {
			return nil, fmt.Errorf("resolving sandbox root %q: %w", r, err)
		}
		roots = append(roots, absRoot)
	}
	if len(roots) == 0 {
		return nil, fmt.Errorf("file operations in API server mode require a staged workspace directory")
	}
	return roots, nil
}

// validatePathContainmentStrict verifies that absCandidate resolves strictly
// within root and that no existing path component inside root is a dangling or
// escaping symlink.
func validatePathContainmentStrict(root, absCandidate string) error {
	if err := provider.ValidatePathContainment(root, absCandidate); err != nil {
		return err
	}
	cleanRoot := filepath.Clean(root)
	realRoot := cleanRoot
	if resolvedRoot, err := filepath.EvalSymlinks(cleanRoot); err == nil {
		realRoot = resolvedRoot
	}
	for cur := filepath.Clean(absCandidate); ; {
		if cur == cleanRoot || cur == realRoot {
			break
		}
		fi, err := os.Lstat(cur)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				return err
			}
		} else if fi.Mode()&os.ModeSymlink != 0 {
			target, evalErr := filepath.EvalSymlinks(cur)
			if evalErr != nil {
				return fmt.Errorf("dangling or unresolvable symlink %q is not permitted", cur)
			}
			rel, relErr := filepath.Rel(realRoot, target)
			if relErr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				return fmt.Errorf("symlink %q resolves outside sandbox root", cur)
			}
			if target == realRoot {
				break
			}
		} else if evalCur, evalErr := filepath.EvalSymlinks(cur); evalErr == nil && evalCur == realRoot {
			break
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
	return nil
}

// validateAPISandboxContainment verifies that absCandidate stays strictly
// within at least one allowed API sandbox root (evaluating symlinks on existing
// path prefixes and rejecting dangling symlinks to block both '..' traversal
// and symlink escapes).
func validateAPISandboxContainment(rawPath, absCandidate string, allowedRoots []string) error {
	for _, root := range allowedRoots {
		if err := validatePathContainmentStrict(root, absCandidate); err == nil {
			return nil
		}
	}
	return fmt.Errorf("path %q escapes the API server workspace sandbox", rawPath)
}

// resolveAPISandboxPath resolves path in API server mode without ever falling
// back to os.Getwd(), and enforces strict containment within the request's
// staged workspace/output directory.
func resolveAPISandboxPath(ctx context.Context, path, relativeTo, operation string) (string, error) {
	allowedRoots, err := apiSandboxAllowedRoots(ctx, operation)
	if err != nil {
		return "", err
	}

	if filepath.IsAbs(path) || scafpath.HasWindowsDrivePrefix(path) ||
		strings.HasPrefix(path, "/") || strings.HasPrefix(path, "\\") {
		cleaned, absErr := filepath.Abs(filepath.Clean(path))
		if absErr != nil {
			return "", absErr
		}
		if err := validateAPISandboxContainment(path, cleaned, allowedRoots); err != nil {
			return "", err
		}
		return cleaned, nil
	}

	var anchorDir string
	switch relativeTo {
	case "solution":
		solDir, ok := provider.SolutionDirectoryFromContext(ctx)
		if !ok || solDir == "" {
			return "", fmt.Errorf("file operations in API server mode require a staged solution directory")
		}
		anchorDir = solDir
	case "cwd":
		if cwd, ok := provider.WorkingDirectoryFromContext(ctx); ok && cwd != "" {
			absCwd, absErr := filepath.Abs(filepath.Clean(cwd))
			if absErr == nil && validateAPISandboxContainment(cwd, absCwd, allowedRoots) == nil {
				anchorDir = absCwd
			}
		}
		if anchorDir == "" {
			anchorDir = allowedRoots[0]
		}
	default:
		if cwd, ok := provider.WorkingDirectoryFromContext(ctx); ok && cwd != "" {
			absCwd, absErr := filepath.Abs(filepath.Clean(cwd))
			if absErr == nil && validateAPISandboxContainment(cwd, absCwd, allowedRoots) == nil {
				anchorDir = absCwd
			}
		}
		if anchorDir == "" {
			if mode, modeOK := provider.ExecutionModeFromContext(ctx); modeOK && mode == provider.CapabilityAction {
				if outDir, ok := provider.OutputDirectoryFromContext(ctx); ok && outDir != "" {
					anchorDir = outDir
				}
			}
		}
		if anchorDir == "" {
			anchorDir = allowedRoots[0]
		}
	}

	absAnchor, err := filepath.Abs(filepath.Clean(anchorDir))
	if err != nil {
		return "", err
	}
	resolved := filepath.Clean(filepath.Join(absAnchor, path))
	if err := validateAPISandboxContainment(path, resolved, allowedRoots); err != nil {
		return "", err
	}
	if err := provider.ValidatePathContainment(absAnchor, resolved); err != nil {
		return "", fmt.Errorf("path %q resolves outside workspace directory %q: %w", path, absAnchor, err)
	}
	return resolved, nil
}

// isAPIMode reports whether ctx carries runmode.API.
func isAPIMode(ctx context.Context) bool {
	return runmode.FromContext(ctx) == runmode.API
}

// openAPISandboxTarget resolves absPath against the allowed API sandbox roots
// for operation and opens a kernel-confined *os.Root handle on the matching
// root directory alongside the root-relative path. When createRoot is false and
// the root directory does not yet exist on disk, root is returned as nil with a
// nil error so read/exists/dry-run callers can treat the target as absent.
func openAPISandboxTarget(ctx context.Context, absPath, operation string, createRoot bool) (*os.Root, string, error) {
	allowedRoots, err := apiSandboxAllowedRoots(ctx, operation)
	if err != nil {
		return nil, "", err
	}

	var matchedRoot string
	for _, rootDir := range allowedRoots {
		if validatePathContainmentStrict(rootDir, absPath) == nil {
			matchedRoot = rootDir
			break
		}
	}
	if matchedRoot == "" {
		return nil, "", fmt.Errorf("path %q escapes the API server workspace sandbox", absPath)
	}

	relPath, err := relPathInSandboxRoot(matchedRoot, absPath)
	if err != nil {
		return nil, "", err
	}

	root, openErr := os.OpenRoot(matchedRoot)
	if openErr != nil {
		if errors.Is(openErr, os.ErrNotExist) {
			if !createRoot {
				return nil, relPath, nil
			}
			createdRoot, createErr := createMissingAnchorRoot(matchedRoot)
			if createErr != nil {
				return nil, "", createErr
			}
			return createdRoot, relPath, nil
		}
		return nil, "", openErr
	}
	return root, relPath, nil
}

// openAPISandboxTreeRoot opens a kernel-confined *os.Root for write-tree by
// first opening the trusted workspace/operator sandbox root and then deriving
// any nested basePath subdirectory strictly through parentRoot.OpenRoot.
func openAPISandboxTreeRoot(ctx context.Context, absBasePath string, createSub bool) (*os.Root, error) {
	parentRoot, relBase, err := openAPISandboxTarget(ctx, absBasePath, "write-tree", createSub)
	if err != nil {
		return nil, err
	}
	if parentRoot == nil {
		return nil, nil
	}
	if relBase == "." || relBase == "" {
		return parentRoot, nil
	}
	if createSub {
		if mkErr := parentRoot.MkdirAll(relBase, 0o700); mkErr != nil {
			_ = parentRoot.Close()
			return nil, mkErr
		}
	}
	subRoot, subErr := parentRoot.OpenRoot(relBase)
	_ = parentRoot.Close()
	if subErr != nil {
		if !createSub && errors.Is(subErr, os.ErrNotExist) {
			return nil, nil
		}
		return nil, subErr
	}
	return subRoot, nil
}

func relPathInSandboxRoot(rootDir, absPath string) (string, error) {
	cleanRoot := filepath.Clean(rootDir)
	cleanAbs := filepath.Clean(absPath)
	if cleanAbs == cleanRoot {
		return ".", nil
	}
	if rel, ok, err := relWithinAnchor(cleanRoot, cleanAbs); err == nil && ok {
		return rel, nil
	}
	realRoot, err := evalSymlinksLongestExisting(cleanRoot)
	if err != nil {
		realRoot = cleanRoot
	}
	realParent, err := evalSymlinksLongestExisting(filepath.Dir(cleanAbs))
	if err != nil {
		realParent = filepath.Dir(cleanAbs)
	}
	resolvedTarget := cleanAbs
	if filepath.Dir(cleanAbs) != cleanAbs {
		resolvedTarget = filepath.Join(realParent, filepath.Base(cleanAbs))
	}
	if filepath.Clean(resolvedTarget) == filepath.Clean(realRoot) {
		return ".", nil
	}
	rel, ok, relErr := relWithinAnchor(realRoot, resolvedTarget)
	if relErr != nil {
		return "", relErr
	}
	if !ok {
		return "", fmt.Errorf("path %q resolves outside sandbox root %q", absPath, rootDir)
	}
	return rel, nil
}

func (p *FileProvider) executeReadInSandbox(ctx context.Context, absPath string, inputs map[string]any) (*provider.Output, error) {
	root, relPath, err := openAPISandboxTarget(ctx, absPath, "read", false)
	if err != nil {
		return nil, err
	}
	if root == nil {
		return nil, fmt.Errorf("file does not exist: %s", absPath)
	}
	defer func() { _ = root.Close() }()

	if relPath == "." {
		return nil, fmt.Errorf("path is a directory, not a file: %s", absPath)
	}

	info, err := root.Stat(relPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("file does not exist: %s", absPath)
		}
		return nil, fmt.Errorf("failed to stat file: %w", err)
	}
	if info.IsDir() {
		return nil, fmt.Errorf("path is a directory, not a file: %s", absPath)
	}

	content, err := root.ReadFile(relPath)
	if err != nil {
		return nil, fmt.Errorf("failed to read file: %w", err)
	}

	data := map[string]any{
		"content": string(content),
		"path":    absPath,
		"size":    info.Size(),
	}
	parseMode, _ := inputs["parse"].(string)
	encoding, _ := inputs["encoding"].(string)
	if parseMode != "" && encoding != encodingBinary {
		ext := strings.ToLower(filepath.Ext(absPath))
		object, parseErr := parseContent(content, parseMode, ext)
		if parseErr != nil {
			return nil, fmt.Errorf("failed to parse file %s as %s: %w", absPath, parseMode, parseErr)
		}
		data["object"] = object
	}
	return &provider.Output{Data: data}, nil
}

func (p *FileProvider) executeExistsInSandbox(ctx context.Context, absPath string) (*provider.Output, error) {
	root, relPath, err := openAPISandboxTarget(ctx, absPath, "exists", false)
	if err != nil {
		return nil, err
	}
	exists := false
	if root != nil {
		defer func() { _ = root.Close() }()
		if relPath == "." {
			exists = true
		} else {
			_, statErr := root.Stat(relPath)
			exists = statErr == nil
		}
	}
	return &provider.Output{
		Data: map[string]any{
			"exists": exists,
			"path":   absPath,
		},
	}, nil
}

func (p *FileProvider) executeDeleteInSandbox(ctx context.Context, absPath string) (*provider.Output, error) {
	root, relPath, err := openAPISandboxTarget(ctx, absPath, "delete", false)
	if err != nil {
		return nil, err
	}
	if root == nil || relPath == "." {
		return nil, fmt.Errorf("file does not exist: %s", absPath)
	}
	defer func() { _ = root.Close() }()

	if _, statErr := root.Stat(relPath); statErr != nil {
		if errors.Is(statErr, os.ErrNotExist) {
			return nil, fmt.Errorf("file does not exist: %s", absPath)
		}
		return nil, fmt.Errorf("failed to stat file: %w", statErr)
	}
	if err := root.Remove(relPath); err != nil {
		return nil, fmt.Errorf("failed to delete file: %w", err)
	}
	return &provider.Output{
		Data: map[string]any{
			"success": true,
			"path":    absPath,
		},
	}, nil
}

func (p *FileProvider) executeWriteInSandbox(ctx context.Context, absPath string, inputs map[string]any) (*provider.Output, error) {
	lgr := logger.FromContext(ctx)

	content, err := extractWriteContent(inputs)
	if err != nil {
		return nil, err
	}

	createDirsPtr := boolPtrFromInputs(inputs, "createDirs")
	if v, exists := inputs["createDirs"]; exists && v != nil && createDirsPtr == nil {
		return nil, fmt.Errorf("createDirs must be a boolean, got %T", v)
	}
	createDirs := createDirsPtr == nil || *createDirsPtr

	fileMode := os.FileMode(0o600)
	if permStr, ok := inputs["permissions"].(string); ok && permStr != "" {
		parsed, parseErr := strconv.ParseUint(permStr, 8, 32)
		if parseErr != nil || parsed > 0o777 {
			return nil, fmt.Errorf("invalid permissions %q: must be an octal string like \"0600\"", permStr)
		}
		fileMode = os.FileMode(parsed)
	}

	onConflictStr, _ := inputs["onConflict"].(string)
	strategy := resolveConflictStrategy(ctx, "", onConflictStr)
	backupFlag := resolveBackup(ctx, nil, boolPtrFromInputs(inputs, "backup"))
	dedupeFlag := resolveDedupe(nil, boolPtrFromInputs(inputs, "dedupe"))
	if dedupeFlag && strategy != ConflictAppend {
		return nil, fmt.Errorf("dedupe can only be used with append strategy, got %q", strategy)
	}

	lgr.V(1).Info("file write", "path", absPath, "strategy", string(strategy), "backup", backupFlag)

	unlock, lockErr := p.lockMergeTarget(ctx, absPath)
	if lockErr != nil {
		return nil, lockErr
	}
	defer unlock()

	root, relPath, err := openAPISandboxTarget(ctx, absPath, "write", createDirs)
	if err != nil {
		return nil, err
	}
	if root == nil {
		return nil, fmt.Errorf("failed to write file: parent directory does not exist for %s", absPath)
	}
	defer func() { _ = root.Close() }()

	if relPath == "." {
		return nil, fmt.Errorf("path is a directory, not a file: %s", absPath)
	}
	if createDirs {
		if parentRel := filepath.Dir(relPath); parentRel != "." && parentRel != "" {
			if mkErr := root.MkdirAll(parentRel, 0o700); mkErr != nil {
				return nil, fmt.Errorf("failed to create directories: %w", mkErr)
			}
		}
	}

	userPath, _ := inputs["path"].(string)
	if userPath == "" {
		userPath = absPath
	}
	status, backupPath, err := writeEntryInRoot(
		root, relPath, absPath, userPath, []byte(content), fileMode, strategy, backupFlag, dedupeFlag,
	)
	if err != nil {
		return nil, err
	}
	outputData := map[string]any{
		"success": true,
		"path":    absPath,
		"status":  string(status),
	}
	if backupPath != "" {
		outputData["backupPath"] = backupPath
	}
	return &provider.Output{Data: outputData}, nil
}

func writeEntryInRoot(
	root *os.Root,
	relPath, absPath, conflictDisplayPath string,
	contentBytes []byte,
	fileMode os.FileMode,
	strategy ConflictStrategy,
	backupFlag, dedupeFlag bool,
) (FileWriteStatus, string, error) {
	statInfo, statErr := root.Stat(relPath)
	if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
		return "", "", fmt.Errorf("failed to stat file %s: %w", absPath, statErr)
	}
	fileExists := statErr == nil
	if fileExists && statInfo.IsDir() {
		return "", "", fmt.Errorf("path is a directory, not a file: %s", absPath)
	}

	if !fileExists {
		if strategy == ConflictAppend && len(contentBytes) == 0 {
			return StatusUnchanged, "", nil
		}
		if err := writeFileInRoot(root, relPath, contentBytes, fileMode); err != nil {
			return "", "", err
		}
		return StatusCreated, "", nil
	}

	switch strategy {
	case ConflictError:
		match, err := contentMatchesInRoot(root, relPath, contentBytes)
		if err != nil {
			return "", "", fmt.Errorf("content comparison failed: %w", err)
		}
		if match {
			return StatusUnchanged, "", nil
		}
		return "", "", &FileConflictError{Changed: []string{conflictDisplayPath}}

	case ConflictSkip:
		return StatusSkipped, "", nil

	case ConflictSkipUnchanged:
		match, err := contentMatchesInRoot(root, relPath, contentBytes)
		if err != nil {
			return "", "", fmt.Errorf("content comparison failed: %w", err)
		}
		if match {
			return StatusUnchanged, "", nil
		}
		var bp string
		if backupFlag {
			bp, err = backupFileInRoot(root, relPath, absPath)
			if err != nil {
				return "", "", fmt.Errorf("backup failed: %w", err)
			}
		}
		if err := writeFileInRoot(root, relPath, contentBytes, fileMode); err != nil {
			return "", "", err
		}
		return StatusOverwritten, bp, nil

	case ConflictOverwrite:
		var bp string
		if backupFlag {
			var err error
			bp, err = backupFileInRoot(root, relPath, absPath)
			if err != nil {
				return "", "", fmt.Errorf("backup failed: %w", err)
			}
		}
		if err := writeFileInRoot(root, relPath, contentBytes, fileMode); err != nil {
			return "", "", err
		}
		return StatusOverwritten, bp, nil

	case ConflictAppend:
		if len(contentBytes) == 0 {
			return StatusUnchanged, "", nil
		}
		var bp string
		if backupFlag {
			var err error
			bp, err = backupFileInRoot(root, relPath, absPath)
			if err != nil {
				return "", "", fmt.Errorf("backup failed: %w", err)
			}
		}
		status, err := appendToFileInRoot(root, relPath, contentBytes, fileMode, dedupeFlag)
		if err != nil {
			return "", "", fmt.Errorf("append failed: %w", err)
		}
		return status, bp, nil

	default:
		return "", "", fmt.Errorf("unsupported conflict strategy: %s", strategy)
	}
}

func writeFileInRoot(root *os.Root, relPath string, content []byte, fileMode os.FileMode) error {
	f, err := root.OpenFile(relPath, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, fileMode)
	if err != nil {
		return fmt.Errorf("failed to write file: %w", err)
	}
	if _, wErr := f.Write(content); wErr != nil {
		_ = f.Close()
		return fmt.Errorf("failed to write file: %w", wErr)
	}
	if cErr := f.Chmod(fileMode); cErr != nil {
		_ = f.Close()
		return fmt.Errorf("failed to set file permissions: %w", cErr)
	}
	if closeErr := f.Close(); closeErr != nil {
		return fmt.Errorf("failed to close file: %w", closeErr)
	}
	return nil
}

func contentMatchesInRoot(root *os.Root, relPath string, newContent []byte) (bool, error) {
	if root == nil {
		return false, nil
	}
	f, err := root.Open(relPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("open file for comparison: %w", err)
	}
	defer func() { _ = f.Close() }()

	newHash := sha256.Sum256(newContent)
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return false, fmt.Errorf("hash existing file: %w", err)
	}
	return bytes.Equal(newHash[:], h.Sum(nil)), nil
}

func backupFileInRoot(root *os.Root, relPath, absPath string) (string, error) {
	srcInfo, err := root.Stat(relPath)
	if err != nil {
		return "", fmt.Errorf("stat source for backup: %w", err)
	}
	src, err := root.Open(relPath)
	if err != nil {
		return "", fmt.Errorf("open source for backup: %w", err)
	}
	defer func() { _ = src.Close() }()

	var dst *os.File
	var chosenRel, chosenAbs string
	for i := 0; i < settings.DefaultMaxBackups; i++ {
		candRel := relPath + ".bak"
		candAbs := absPath + ".bak"
		if i > 0 {
			candRel = fmt.Sprintf("%s.bak.%d", relPath, i)
			candAbs = fmt.Sprintf("%s.bak.%d", absPath, i)
		}
		f, openErr := root.OpenFile(candRel, os.O_WRONLY|os.O_CREATE|os.O_EXCL, srcInfo.Mode().Perm())
		if openErr != nil {
			if errors.Is(openErr, os.ErrExist) {
				continue
			}
			return "", fmt.Errorf("create backup file %s: %w", candAbs, openErr)
		}
		dst = f
		chosenRel = candRel
		chosenAbs = candAbs
		break
	}
	if dst == nil {
		return "", fmt.Errorf("backup limit reached (%d backups exist) for %s", settings.DefaultMaxBackups, absPath)
	}
	if _, copyErr := io.Copy(dst, src); copyErr != nil {
		_ = dst.Close()
		_ = root.Remove(chosenRel)
		return "", fmt.Errorf("copy to backup %s: %w", chosenAbs, copyErr)
	}
	if syncErr := dst.Sync(); syncErr != nil {
		_ = dst.Close()
		_ = root.Remove(chosenRel)
		return "", fmt.Errorf("sync backup %s: %w", chosenAbs, syncErr)
	}
	if closeErr := dst.Close(); closeErr != nil {
		return "", fmt.Errorf("close backup %s: %w", chosenAbs, closeErr)
	}
	return chosenAbs, nil
}

func appendToFileInRoot(root *os.Root, relPath string, content []byte, fileMode os.FileMode, dedupe bool) (FileWriteStatus, error) {
	if len(content) == 0 {
		return StatusUnchanged, nil
	}
	if _, err := root.Stat(relPath); errors.Is(err, os.ErrNotExist) {
		if err := writeFileInRoot(root, relPath, content, fileMode); err != nil {
			return "", fmt.Errorf("create file for append: %w", err)
		}
		return StatusCreated, nil
	}
	existing, err := root.ReadFile(relPath)
	if err != nil {
		return "", fmt.Errorf("read file for append: %w", err)
	}
	var payload []byte
	if !dedupe {
		if len(existing) > 0 && existing[len(existing)-1] != '\n' {
			payload = append(payload, '\n')
		}
		payload = append(payload, content...)
	} else {
		existingLines := strings.Split(string(existing), "\n")
		seen := make(map[string]bool, len(existingLines))
		for _, line := range existingLines {
			seen[strings.TrimRight(line, "\r")] = true
		}
		newLines := strings.Split(string(content), "\n")
		var unique []string
		for _, line := range newLines {
			cleaned := strings.TrimRight(line, "\r")
			if !seen[cleaned] {
				unique = append(unique, line)
				seen[cleaned] = true
			}
		}
		if len(unique) == 0 {
			return StatusUnchanged, nil
		}
		if len(existing) > 0 && existing[len(existing)-1] != '\n' {
			payload = append(payload, '\n')
		}
		payload = append(payload, []byte(strings.Join(unique, "\n"))...)
	}

	f, err := root.OpenFile(relPath, os.O_APPEND|os.O_WRONLY, fileMode)
	if err != nil {
		return "", fmt.Errorf("open file for append: %w", err)
	}
	if _, wErr := f.Write(payload); wErr != nil {
		_ = f.Close()
		return "", fmt.Errorf("write append content: %w", wErr)
	}
	if sErr := f.Sync(); sErr != nil {
		_ = f.Close()
		return "", fmt.Errorf("sync file after append: %w", sErr)
	}
	if cErr := f.Chmod(fileMode); cErr != nil {
		_ = f.Close()
		return "", fmt.Errorf("set file permissions after append: %w", cErr)
	}
	if closeErr := f.Close(); closeErr != nil {
		return "", fmt.Errorf("close file after append: %w", closeErr)
	}
	return StatusAppended, nil
}

func computePlannedStatusInRoot(root *os.Root, relPath, absPath string, content []byte, strategy ConflictStrategy, dedupe bool) (FileWriteStatus, error) {
	if root == nil {
		if strategy == ConflictAppend && len(content) == 0 {
			return StatusUnchanged, nil
		}
		return StatusCreated, nil
	}
	statInfo, statErr := root.Stat(relPath)
	if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
		return "", fmt.Errorf("failed to stat file %s: %w", absPath, statErr)
	}
	fileExists := statErr == nil
	if fileExists && statInfo.IsDir() {
		return "", fmt.Errorf("path is a directory, not a file: %s", absPath)
	}
	if !fileExists {
		if strategy == ConflictAppend && len(content) == 0 {
			return StatusUnchanged, nil
		}
		return StatusCreated, nil
	}
	switch strategy {
	case ConflictError:
		return StatusError, nil
	case ConflictSkip:
		return StatusSkipped, nil
	case ConflictSkipUnchanged:
		match, err := contentMatchesInRoot(root, relPath, content)
		if err != nil {
			return "", fmt.Errorf("content comparison failed for %s: %w", absPath, err)
		}
		if match {
			return StatusUnchanged, nil
		}
		return StatusOverwritten, nil
	case ConflictOverwrite:
		return StatusOverwritten, nil
	case ConflictAppend:
		if len(content) == 0 {
			return StatusUnchanged, nil
		}
		if dedupe {
			existing, readErr := root.ReadFile(relPath)
			if readErr != nil {
				return "", fmt.Errorf("read file for dedupe check %s: %w", absPath, readErr)
			}
			existingLines := strings.Split(string(existing), "\n")
			seen := make(map[string]bool, len(existingLines))
			for _, line := range existingLines {
				seen[strings.TrimRight(line, "\r")] = true
			}
			for _, line := range strings.Split(string(content), "\n") {
				if !seen[strings.TrimRight(line, "\r")] {
					return StatusAppended, nil
				}
			}
			return StatusUnchanged, nil
		}
		return StatusAppended, nil
	default:
		return "", fmt.Errorf("unsupported conflict strategy: %q", strategy)
	}
}

func (p *FileProvider) executeStateLoadInSandbox(ctx context.Context, absPath string) (*provider.Output, error) {
	root, relPath, err := openAPISandboxTarget(ctx, absPath, "state_load", false)
	if err != nil {
		return nil, err
	}
	if root == nil || relPath == "." {
		return &provider.Output{
			Data: map[string]any{
				"success":            true,
				state.OutputKeyFound: false,
				state.OutputKeyData:  state.NewData(),
			},
		}, nil
	}
	defer func() { _ = root.Close() }()

	if _, statErr := root.Stat(relPath); errors.Is(statErr, os.ErrNotExist) {
		return &provider.Output{
			Data: map[string]any{
				"success":            true,
				state.OutputKeyFound: false,
				state.OutputKeyData:  state.NewData(),
			},
		}, nil
	}
	data, err := root.ReadFile(relPath)
	if err != nil {
		return nil, fmt.Errorf("state load: %w", err)
	}
	stateData, err := state.DecodeData(data)
	if err != nil {
		return nil, fmt.Errorf("state load: %w", err)
	}
	return &provider.Output{
		Data: map[string]any{
			"success": true,
			"data":    stateData,
		},
	}, nil
}

func (p *FileProvider) executeStateSaveInSandbox(ctx context.Context, absPath string, inputs map[string]any) (*provider.Output, error) {
	rawData, ok := inputs["data"]
	if !ok {
		return nil, fmt.Errorf("state save: data is required")
	}
	jsonBytes, err := json.MarshalIndent(rawData, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("state save: marshal: %w", err)
	}

	root, relPath, err := openAPISandboxTarget(ctx, absPath, "state_save", true)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	if relPath == "." {
		return nil, fmt.Errorf("path is a directory, not a file: %s", absPath)
	}

	parentRel := filepath.Dir(relPath)
	if parentRel != "." && parentRel != "" {
		if err := root.MkdirAll(parentRel, 0o700); err != nil {
			return nil, fmt.Errorf("state save: create directory: %w", err)
		}
	}

	var rnd [8]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return nil, fmt.Errorf("state save: random suffix: %w", err)
	}
	tmpBase := fmt.Sprintf(".state-%s.tmp", hex.EncodeToString(rnd[:]))
	tmpRel := tmpBase
	if parentRel != "." && parentRel != "" {
		tmpRel = filepath.Join(parentRel, tmpBase)
	}

	tmp, err := root.OpenFile(tmpRel, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, fmt.Errorf("state save: create temp file: %w", err)
	}
	defer func() { _ = root.Remove(tmpRel) }()

	if _, err := tmp.Write(jsonBytes); err != nil {
		_ = tmp.Close()
		return nil, fmt.Errorf("state save: write temp file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return nil, fmt.Errorf("state save: close temp file: %w", err)
	}
	renameErr := root.Rename(tmpRel, relPath)
	if renameErr != nil {
		if _, statErr := root.Stat(relPath); statErr == nil {
			if removeErr := root.Remove(relPath); removeErr == nil {
				renameErr = root.Rename(tmpRel, relPath)
			}
		}
		if renameErr != nil {
			return nil, fmt.Errorf("state save: rename: %w", renameErr)
		}
	}
	return &provider.Output{
		Data: map[string]any{"success": true},
	}, nil
}

func (p *FileProvider) executeStateDeleteInSandbox(ctx context.Context, absPath string) (*provider.Output, error) {
	root, relPath, err := openAPISandboxTarget(ctx, absPath, "state_delete", false)
	if err != nil {
		return nil, err
	}
	if root == nil || relPath == "." {
		return &provider.Output{
			Data: map[string]any{"success": true},
		}, nil
	}
	defer func() { _ = root.Close() }()

	if _, statErr := root.Stat(relPath); errors.Is(statErr, os.ErrNotExist) {
		return &provider.Output{
			Data: map[string]any{"success": true},
		}, nil
	}
	if err := root.Remove(relPath); err != nil {
		return nil, fmt.Errorf("state delete: %w", err)
	}
	return &provider.Output{
		Data: map[string]any{"success": true},
	}, nil
}
