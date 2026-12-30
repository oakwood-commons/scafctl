// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	scafpath "github.com/oakwood-commons/scafctl/pkg/filepath"
)

// ResolvePath resolves a filesystem path based on the current execution context.
//
// When all of the following are true, the path is resolved against the output directory:
//   - The path is relative
//   - The execution mode is CapabilityAction
//   - An output directory is set in the context
//
// Otherwise, the path is resolved against the context working directory (set via
// WithWorkingDirectory), falling back to the process CWD when no context directory
// is set.
//
// When resolving against an output directory, the result is validated to ensure it
// does not escape the output directory via parent traversal (e.g., "../../../etc/passwd").
func ResolvePath(ctx context.Context, path string) (string, error) {
	if filepath.IsAbs(path) || scafpath.HasWindowsDrivePrefix(path) || strings.HasPrefix(path, "/") || strings.HasPrefix(path, "\\") {
		return filepath.Clean(path), nil
	}

	mode, modeOK := ExecutionModeFromContext(ctx)
	if modeOK && mode == CapabilityAction {
		if outputDir, dirOK := OutputDirectoryFromContext(ctx); dirOK && outputDir != "" {
			resolved := filepath.Clean(filepath.Join(outputDir, path))
			if err := validatePathContainment(outputDir, resolved); err != nil {
				return "", fmt.Errorf("path %q resolves outside output directory %q: %w", path, outputDir, err)
			}
			return resolved, nil
		}
	}

	return AbsFromContext(ctx, path)
}

// GetWorkingDirectory returns the effective working directory from the context.
// It checks the context for a logical working directory first (set via
// WithWorkingDirectory), then falls back to the process CWD via os.Getwd().
func GetWorkingDirectory(ctx context.Context) (string, error) {
	if cwd, ok := WorkingDirectoryFromContext(ctx); ok && cwd != "" {
		return cwd, nil
	}
	return os.Getwd()
}

// ValidateDirectory resolves a directory path to an absolute path and validates
// that it exists and is a directory. Returns the resolved absolute path or an error.
func ValidateDirectory(dir string) (string, error) {
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return "", fmt.Errorf("resolving path %q: %w", dir, err)
	}
	info, err := os.Stat(absDir)
	if err != nil {
		return "", fmt.Errorf("directory %q does not exist: %w", absDir, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("path %q is not a directory", absDir)
	}
	return absDir, nil
}

// AbsFromContext resolves a relative path to an absolute path using the context
// working directory. Resolution priority:
//  1. If the path is absolute, return it cleaned.
//  2. If a working directory is set in context (via WithWorkingDirectory), use it.
//  3. If a solution directory is set in context (via WithSolutionDirectory), use it.
//     This ensures resolver-phase paths resolve relative to the solution file location.
//  4. Fall back to filepath.Abs (which uses os.Getwd()).
//
// Note: this function does NOT perform path containment/traversal validation.
// If the caller needs to restrict resolved paths within a specific directory,
// use ResolvePath (which validates containment for output directories) or
// perform additional checks after calling this function.
func AbsFromContext(ctx context.Context, path string) (string, error) {
	if filepath.IsAbs(path) || scafpath.HasWindowsDrivePrefix(path) || strings.HasPrefix(path, "/") || strings.HasPrefix(path, "\\") {
		return filepath.Clean(path), nil
	}
	if cwd, ok := WorkingDirectoryFromContext(ctx); ok && cwd != "" {
		return filepath.Join(cwd, path), nil
	}
	if solDir, ok := SolutionDirectoryFromContext(ctx); ok && solDir != "" {
		return filepath.Join(solDir, path), nil
	}
	return filepath.Abs(path)
}

// ExpandHomeDir expands a leading "~", "~/", or "~\\" in a user-supplied path
// using os.UserHomeDir(). Paths for another user (e.g. "~alice/dir") and
// regular paths are returned unchanged. Callers must only invoke this on user-,
// config-, or MCP-supplied OutputDir inputs, never on solution-authored paths.
func ExpandHomeDir(path string) (string, error) {
	if path == "~" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("resolving home directory: %w", err)
		}
		return home, nil
	}
	if strings.HasPrefix(path, "~/") || strings.HasPrefix(path, `~\`) {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("resolving home directory: %w", err)
		}
		rest := filepath.FromSlash(strings.ReplaceAll(path[2:], `\`, "/"))
		return filepath.Join(home, rest), nil
	}
	return path, nil
}

// ValidatePathContainment verifies that resolved is inside or equal to baseDir.
// Both paths must already be cleaned/absolute. Symlinks in the resolved path are
// evaluated to prevent escaping the base directory via symlink indirection.
// Callers that need to validate paths outside this package (e.g. providers with
// explicit relativeTo overrides) should use this function.
func ValidatePathContainment(baseDir, resolved string) error {
	return validatePathContainment(baseDir, resolved)
}

// ValidatePathContainmentStrict verifies that absCandidate resolves strictly
// within root and that no existing path component inside root is a dangling or
// escaping symlink.
func ValidatePathContainmentStrict(root, absCandidate string) error {
	if err := validatePathContainment(root, absCandidate); err != nil {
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

// ResolveAPISandboxDirPath resolves rawPath in API server mode against staged
// workspace/output roots, rejecting escaping or dangling symlinks and
// optionally blocking operations targeting a sandbox root itself.
func ResolveAPISandboxDirPath(ctx context.Context, rawPath, relativeTo string, readOnly, forbidRoot bool) (string, error) {
	_, resolved, err := ResolveAPISandboxDirTarget(ctx, rawPath, relativeTo, readOnly, forbidRoot)
	return resolved, err
}

// ResolveAPISandboxDirTarget resolves rawPath in API server mode against staged
// workspace/output roots and returns both the matched pinned root and the
// resolved target path.
func ResolveAPISandboxDirTarget(ctx context.Context, rawPath, relativeTo string, readOnly, forbidRoot bool) (string, string, error) {
	solDir, _ := SolutionDirectoryFromContext(ctx)
	outDir, _ := OutputDirectoryFromContext(ctx)
	mode, modeOK := ExecutionModeFromContext(ctx)
	isActionWithOutDir := modeOK && mode == CapabilityAction && outDir != ""

	var rawRoots []string
	if readOnly {
		if solDir != "" {
			rawRoots = append(rawRoots, solDir)
		}
		if isActionWithOutDir {
			rawRoots = append(rawRoots, outDir)
		}
	} else {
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
			return "", "", err
		}
		roots = append(roots, absRoot)
	}
	if len(roots) == 0 {
		return "", "", errors.New("filesystem operations in API server mode require a staged workspace directory")
	}

	var resolved string
	if filepath.IsAbs(rawPath) || scafpath.HasWindowsDrivePrefix(rawPath) ||
		strings.HasPrefix(rawPath, "/") || strings.HasPrefix(rawPath, "\\") {
		absClean, err := filepath.Abs(filepath.Clean(rawPath))
		if err != nil {
			return "", "", err
		}
		resolved = absClean
	} else {
		anchor := roots[0]
		if relativeTo != "solution" {
			if cwd, ok := WorkingDirectoryFromContext(ctx); ok && cwd != "" {
				if absCwd, err := filepath.Abs(filepath.Clean(cwd)); err == nil {
					for _, root := range roots {
						if ValidatePathContainmentStrict(root, absCwd) == nil {
							anchor = absCwd
							break
						}
					}
				}
			}
		}
		resolved = filepath.Clean(filepath.Join(anchor, rawPath))
	}

	var matchedRoot string
	for _, root := range roots {
		if ValidatePathContainmentStrict(root, resolved) == nil {
			matchedRoot = root
			break
		}
	}
	if matchedRoot == "" {
		return "", "", fmt.Errorf("path %q escapes the API server workspace sandbox", rawPath)
	}

	if forbidRoot {
		realRoot, err := evalSymlinksExisting(matchedRoot)
		if err != nil {
			realRoot = matchedRoot
		}
		realTarget, err := evalSymlinksExisting(resolved)
		if err != nil {
			realTarget = resolved
		}
		if resolved == matchedRoot || realTarget == realRoot {
			return "", "", fmt.Errorf("cannot remove workspace root directory %q in API server mode", rawPath)
		}
	}

	return matchedRoot, resolved, nil
}

// validatePathContainment is the internal implementation.
func validatePathContainment(baseDir, resolved string) error {
	// Resolve symlinks on the base directory so comparisons are consistent.
	realBase, err := evalSymlinksExisting(baseDir)
	if err != nil {
		realBase = baseDir
	}

	// Resolve symlinks on as much of the resolved path as exists.
	realResolved, err := evalSymlinksExisting(resolved)
	if err != nil {
		return fmt.Errorf("evaluating symlinks: %w", err)
	}

	rel, err := filepath.Rel(realBase, realResolved)
	if err != nil {
		return fmt.Errorf("cannot compute relative path: %w", err)
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("resolved path escapes base directory")
	}
	return nil
}

// evalSymlinksExisting resolves symlinks for the longest existing prefix of path,
// then appends the remaining (non-existent) suffix. This handles paths where
// intermediate directories exist as symlinks but the leaf does not yet exist.
func evalSymlinksExisting(path string) (string, error) {
	resolved, err := filepath.EvalSymlinks(path)
	if err == nil {
		return resolved, nil
	}
	if !os.IsNotExist(err) {
		return "", err
	}

	// Walk up until we find an existing ancestor.
	parent := filepath.Dir(path)
	if parent == path {
		// Root; nothing to resolve.
		return path, nil
	}
	resolvedParent, err := evalSymlinksExisting(parent)
	if err != nil {
		return "", err
	}
	return filepath.Join(resolvedParent, filepath.Base(path)), nil
}
