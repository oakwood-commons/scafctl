// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

//go:build windows

package telemetry

import (
	"fmt"
	"os"
	"path/filepath"
)

func openRegularCAFile(resolvedPath, rawPath string) (*os.File, error) {
	root, err := os.OpenRoot(filepath.Dir(resolvedPath))
	if err != nil {
		return nil, fmt.Errorf("opening telemetry CA file %q: %w", rawPath, err)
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

	f, err := root.Open(base)
	if err != nil {
		return nil, fmt.Errorf("opening telemetry CA file %q: %w", rawPath, err)
	}
	fi, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("stat telemetry CA file %q: %w", rawPath, err)
	}
	if !fi.Mode().IsRegular() {
		_ = f.Close()
		return nil, fmt.Errorf("telemetry CA file %q must be a regular file", rawPath)
	}
	return f, nil
}
