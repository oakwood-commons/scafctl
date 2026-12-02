// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

//go:build windows

package doctor

import (
	"errors"
	"fmt"
	"io/fs"
	"os"

	"golang.org/x/sys/windows"
)

const (
	// Win32 directory access rights sharing numeric values with FILE_WRITE_DATA
	// and FILE_APPEND_DATA (winnt.h).
	winFileAddFile         = windows.FILE_WRITE_DATA
	winFileAddSubdirectory = windows.FILE_APPEND_DATA
)

func isNotDirError(err error) bool {
	return errors.Is(err, windows.ERROR_DIRECTORY) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND)
}

// checkExecutableAccess verifies that filePath grants NTFS execute access
// without launching it.
func checkExecutableAccess(filePath, targetGOOS string, _ fs.FileInfo) error {
	if targetGOOS != "windows" {
		// NTFS never populates POSIX 0111 mode bits on os.FileInfo; skip host ACL
		// probing when simulating non-Windows target OS checks on a Windows runner.
		return nil
	}
	pathPtr, err := windows.UTF16PtrFromString(filePath)
	if err != nil {
		return err
	}
	const shareMode = windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE | windows.FILE_SHARE_DELETE
	h, err := windows.CreateFile(pathPtr, windows.FILE_EXECUTE, shareMode, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		if errors.Is(err, windows.ERROR_ACCESS_DENIED) {
			return &os.PathError{Op: "access", Path: filePath, Err: os.ErrPermission}
		}
		return &os.PathError{Op: "access", Path: filePath, Err: err}
	}
	_ = windows.CloseHandle(h)
	return nil
}

// checkDirReadWrite verifies that an existing directory grants both read/list
// and file/subdirectory creation rights on Windows without creating temporary
// files on disk. NTFS ignores the DOS FILE_ATTRIBUTE_READONLY bit on
// directories, while CreateFile with FILE_LIST_DIRECTORY, FILE_ADD_FILE,
// FILE_ADD_SUBDIRECTORY, and FILE_TRAVERSE evaluates the directory's DACL
// against the caller's effective token.
func checkDirReadWrite(dir string) error {
	info, err := os.Stat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%s exists and is not a directory", dir)
	}
	pathPtr, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return err
	}
	const desiredAccess = windows.FILE_LIST_DIRECTORY |
		winFileAddFile |
		winFileAddSubdirectory |
		windows.FILE_TRAVERSE
	const shareMode = windows.FILE_SHARE_READ |
		windows.FILE_SHARE_WRITE |
		windows.FILE_SHARE_DELETE
	h, err := windows.CreateFile(
		pathPtr,
		desiredAccess,
		shareMode,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS,
		0,
	)
	if err != nil {
		if errors.Is(err, windows.ERROR_ACCESS_DENIED) || errors.Is(err, windows.ERROR_WRITE_PROTECT) {
			return &os.PathError{Op: "access", Path: dir, Err: os.ErrPermission}
		}
		return &os.PathError{Op: "access", Path: dir, Err: err}
	}
	_ = windows.CloseHandle(h)
	return nil
}
