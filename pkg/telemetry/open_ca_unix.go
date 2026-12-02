// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

//go:build unix

package telemetry

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

func openRegularCAFile(resolvedPath, rawPath string) (*os.File, error) {
	root, err := os.OpenRoot(filepath.Dir(resolvedPath))
	if err != nil {
		return nil, fmt.Errorf("opening telemetry CA directory for %q: %w", rawPath, err)
	}
	defer func() { _ = root.Close() }()

	base := filepath.Base(resolvedPath)
	lfi, err := root.Lstat(base)
	if err != nil {
		return nil, fmt.Errorf("stat telemetry CA file %q: %w", rawPath, err)
	}
	if !lfi.Mode().IsRegular() {
		return nil, fmt.Errorf("telemetry CA file %q must be a regular file", rawPath)
	}

	// Open with O_NONBLOCK|O_NOFOLLOW so a race-swapped FIFO or symlink never blocks or escapes.
	fd, err := syscall.Open(resolvedPath, syscall.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("opening telemetry CA file %q: %w", rawPath, err)
	}
	_ = syscall.SetNonblock(fd, false)
	f := os.NewFile(uintptr(fd), resolvedPath)
	fi, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("stat telemetry CA file %q: %w", rawPath, err)
	}
	if !fi.Mode().IsRegular() || !os.SameFile(lfi, fi) {
		_ = f.Close()
		return nil, fmt.Errorf("telemetry CA file %q must be a regular file", rawPath)
	}
	return f, nil
}
