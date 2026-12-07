// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package fs

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// FileWriteTarget describes a single file to persist in a checked multi-file write.
type FileWriteTarget struct {
	Path string
	Data []byte
	Mode os.FileMode
}

// PreflightWriteTargets verifies every target exists as a writable regular file
// and that each target's parent directory accepts temporary file creation before
// any file is modified on disk. Mode is populated from each existing file's
// permission bits.
func PreflightWriteTargets(targets []FileWriteTarget) error {
	checkedDirs := make(map[string]bool, len(targets))
	for i := range targets {
		p := targets[i].Path
		fi, err := os.Stat(p)
		if err != nil {
			return fmt.Errorf("preflight check failed for %s: %w (no files were modified)", p, err)
		}
		if !fi.Mode().IsRegular() {
			return fmt.Errorf("preflight check failed for %s: target is not a regular file (no files were modified)", p)
		}
		targets[i].Mode = fi.Mode().Perm()

		dir := filepath.Dir(p)
		base := filepath.Base(p)
		dirRoot, rootErr := os.OpenRoot(dir)
		if rootErr != nil {
			return fmt.Errorf("preflight check failed for %s: %w (no files were modified)", p, rootErr)
		}
		f, openErr := dirRoot.OpenFile(base, os.O_WRONLY, 0)
		_ = dirRoot.Close()
		if openErr != nil {
			return fmt.Errorf("preflight check failed for %s: %w (no files were modified)", p, openErr)
		}
		_ = f.Close()

		if !checkedDirs[dir] {
			probe, probeErr := os.CreateTemp(dir, "."+base+".preflight-*")
			if probeErr != nil {
				return fmt.Errorf("preflight check failed for directory %s: %w (no files were modified)", dir, probeErr)
			}
			probeName := probe.Name()
			_ = probe.Close()
			_ = os.Remove(probeName)
			checkedDirs[dir] = true
		}
	}
	return nil
}

// WriteFilesChecked runs pre-flight writability checks across all targets, then
// writes each target via writeFn (defaulting to WriteFileAtomic when nil). On a
// post-preflight failure, it stops immediately and returns an exact
// written/unwritten report.
func WriteFilesChecked(targets []FileWriteTarget, writeFn func(path string, data []byte, mode os.FileMode) error) error {
	if writeFn == nil {
		writeFn = WriteFileAtomic
	}
	if err := PreflightWriteTargets(targets); err != nil {
		return err
	}
	written := make([]string, 0, len(targets))
	for i, t := range targets {
		if err := writeFn(t.Path, t.Data, t.Mode); err != nil {
			unwritten := make([]string, 0, len(targets)-i)
			for _, rem := range targets[i:] {
				unwritten = append(unwritten, rem.Path)
			}
			if len(written) == 0 {
				return fmt.Errorf("failed to write %s: %w (written: none; unwritten: %s)",
					t.Path, err, strings.Join(unwritten, ", "))
			}
			return fmt.Errorf("partial multi-file write failure on %s: %w (written (%d): %s; unwritten (%d): %s)",
				t.Path, err, len(written), strings.Join(written, ", "), len(unwritten), strings.Join(unwritten, ", "))
		}
		written = append(written, t.Path)
	}
	return nil
}
