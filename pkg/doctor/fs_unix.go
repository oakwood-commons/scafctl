// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package doctor

import (
	"errors"
	"fmt"
	"io/fs"
	"os"

	"golang.org/x/sys/unix"
)

func isNotDirError(err error) bool {
	return errors.Is(err, unix.ENOTDIR)
}

// checkExecutableAccess verifies that filePath can be executed without
// launching it. When targetGOOS is "windows", POSIX mode bits are not enforced.
func checkExecutableAccess(filePath, targetGOOS string, info fs.FileInfo) error {
	if targetGOOS == "windows" {
		return nil
	}
	if info != nil && info.Mode().Perm()&0o111 == 0 {
		return fmt.Errorf("file lacks execute permission (mode %04o)", info.Mode().Perm())
	}
	if err := unix.Access(filePath, unix.X_OK); err != nil {
		if err == unix.EACCES || err == unix.EPERM {
			return &os.PathError{Op: "access", Path: filePath, Err: os.ErrPermission}
		}
		return err
	}
	return nil
}

// checkDirReadWrite verifies that an existing directory is readable, writable,
// and traversable by the current user without creating temporary files on disk.
func checkDirReadWrite(dir string) error {
	info, err := os.Stat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%s exists and is not a directory", dir)
	}
	if err := unix.Access(dir, unix.R_OK|unix.W_OK|unix.X_OK); err != nil {
		if err == unix.EACCES || err == unix.EROFS || err == unix.EPERM {
			return &os.PathError{Op: "access", Path: dir, Err: os.ErrPermission}
		}
		return err
	}
	return nil
}
