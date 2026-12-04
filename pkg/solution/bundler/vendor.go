// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package bundler

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"

	"github.com/oakwood-commons/scafctl/pkg/catalog"
	scafpath "github.com/oakwood-commons/scafctl/pkg/filepath"
)

const (
	// VendorDirName is the directory name within the bundle for vendored artifacts.
	VendorDirName = ".scafctl/vendor"

	vendorDirPerm  = 0o700
	vendorFilePerm = 0o600
)

// VendorResult describes the outcome of sub-solution vendoring.
type VendorResult struct {
	VendoredFiles []string
	Fetched       map[string][]byte
	Replayed      map[string][]byte
	Lock          *LockFile
	// Dirs are vendored child directories (slash paths under
	// .scafctl/vendor) that WriteFiles replaces wholesale, so files a newer
	// copy of the child no longer ships do not linger.
	Dirs []string
	// Solutions describes each declared sub-solution.
	Solutions []VendoredSolution
	// Warnings are non-fatal vendoring findings.
	Warnings []string
}

// Contents returns the content of every vendored file, fetched or
// replayed, keyed by its slash-separated path relative to the bundle root.
func (r *VendorResult) Contents() map[string][]byte {
	out := make(map[string][]byte, len(r.Fetched))
	maps.Copy(out, r.Replayed)
	maps.Copy(out, r.Fetched)
	return out
}

func cleanVendorPath(p string) (slashPath, subRel string, ok bool) {
	if strings.TrimSpace(p) == "" || filepath.IsAbs(p) || strings.HasPrefix(p, "/") || strings.HasPrefix(p, "\\") || scafpath.HasWindowsDrivePrefix(p) {
		return "", "", false
	}
	cleanRel := filepath.Clean(filepath.FromSlash(p))
	rel, err := filepath.Rel(filepath.Clean(VendorDirName), cleanRel)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(filepath.ToSlash(rel), "../") || filepath.IsAbs(rel) {
		return "", "", false
	}
	return filepath.ToSlash(cleanRel), rel, true
}

func openVendorSubRoot(bundleRoot string, create bool) (*os.Root, error) {
	root, err := os.OpenRoot(bundleRoot)
	if err != nil {
		return nil, err
	}
	defer root.Close()

	var built string
	for _, seg := range strings.Split(VendorDirName, "/") {
		if built == "" {
			built = seg
		} else {
			built = filepath.Join(built, seg)
		}
		info, statErr := root.Lstat(built)
		switch {
		case statErr == nil:
			if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
				return nil, fmt.Errorf("refusing non-directory vendor segment %s", built)
			}
		case errors.Is(statErr, os.ErrNotExist) && create:
			if mkErr := root.Mkdir(built, vendorDirPerm); mkErr != nil {
				return nil, mkErr
			}
		default:
			return nil, statErr
		}
	}
	return root.OpenRoot(filepath.FromSlash(VendorDirName))
}

// WriteFiles writes the fetched vendored content under
// bundleRoot/.scafctl/vendor via a confined os.Root handle.
func (r *VendorResult) WriteFiles(bundleRoot string) error {
	if len(r.Fetched) == 0 && len(r.Dirs) == 0 {
		return nil
	}
	subPaths := make(map[string]string, len(r.Fetched))
	for relPath := range r.Fetched {
		_, subRel, ok := cleanVendorPath(relPath)
		if !ok {
			return fmt.Errorf("failed to write vendored file %s: path must be within %s", relPath, VendorDirName)
		}
		subPaths[relPath] = subRel
	}
	dirs := make([]string, 0, len(r.Dirs))
	for _, d := range r.Dirs {
		_, subRel, ok := cleanVendorPath(d)
		if !ok {
			return fmt.Errorf("failed to write vendored directory %s: path must be within %s", d, VendorDirName)
		}
		dirs = append(dirs, subRel)
	}
	vRoot, err := openVendorSubRoot(bundleRoot, true)
	if err != nil {
		return fmt.Errorf("failed to create vendor directory: %w", err)
	}
	defer vRoot.Close()

	for _, d := range dirs {
		if err := vRoot.RemoveAll(d); err != nil {
			return fmt.Errorf("failed to clear vendored directory %s: %w", d, err)
		}
	}
	for relPath, content := range r.Fetched {
		subRel := subPaths[relPath]
		if dir := filepath.Dir(subRel); dir != "." {
			if err := vRoot.MkdirAll(dir, vendorDirPerm); err != nil {
				return fmt.Errorf("failed to create vendor directory for %s: %w", relPath, err)
			}
		}
		if info, statErr := vRoot.Lstat(subRel); statErr == nil && !info.Mode().IsRegular() {
			return fmt.Errorf("failed to write vendored file %s: target is not a regular file", relPath)
		}
		f, openErr := vRoot.OpenFile(subRel, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, vendorFilePerm)
		if openErr != nil {
			return fmt.Errorf("failed to write vendored file %s: %w", relPath, openErr)
		}
		_, writeErr := f.Write(content)
		chmodErr := f.Chmod(vendorFilePerm)
		closeErr := f.Close()
		if err := cmp.Or(writeErr, chmodErr, closeErr); err != nil {
			return fmt.Errorf("failed to write vendored file %s: %w", relPath, err)
		}
	}
	return nil
}

func formatAvailableVersions(artifacts []catalog.ArtifactInfo) string {
	versions := make([]string, 0, len(artifacts))
	for _, a := range artifacts {
		if a.Reference.Version != nil {
			versions = append(versions, a.Reference.Version.String())
		}
	}
	if len(versions) == 0 {
		return "none"
	}
	return strings.Join(versions, ", ")
}
