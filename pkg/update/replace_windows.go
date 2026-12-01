// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

//go:build windows

package update

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"golang.org/x/sys/windows"
)

// replaceExecutable performs an in-process Windows executable swap without
// spawning PowerShell/cmd.exe helper scripts or executing binaries from %TEMP%:
//  1. Validates the PE MZ signature and target machine architecture in Go.
//  2. Stages bit-for-bit into <targetDir>\<bin>.new.exe (Sync + Close).
//  3. Runs smokeCheck with bounded retry over Defender WdFilter.sys scan locks.
//  4. Renames currentExe -> <bin>.old.exe and <bin>.new.exe -> currentExe,
//     immediately restoring <bin>.old.exe -> currentExe if the final rename fails.
func replaceExecutable(
	ctx context.Context,
	newBinaryPath string,
	resolvedTargetPath string,
	backupPath string,
	smokeCheck SmokeCheckFunc,
) error {
	if err := ValidatePEFile(newBinaryPath, runtime.GOARCH); err != nil {
		return err
	}

	targetDir := filepath.Dir(resolvedTargetPath)
	baseName := filepath.Base(resolvedTargetPath)
	stem := strings.TrimSuffix(baseName, filepath.Ext(baseName))
	if stem == "" {
		stem = "scafctl"
	}

	stagedNewPath := filepath.Join(targetDir, stem+".new.exe")
	oldExePath := filepath.Join(targetDir, stem+".old.exe")

	_ = RetryOnSharingViolation(ctx, func() error {
		if err := os.Remove(stagedNewPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}, isWindowsSharingOrAccessErr)

	if err := copyFileExact(newBinaryPath, stagedNewPath, 0o600); err != nil {
		return fmt.Errorf("staging %s: %w", stagedNewPath, err)
	}
	cleanupNew := true
	defer func() {
		if cleanupNew {
			_ = os.Remove(stagedNewPath)
		}
	}()

	// Remove any leftover .old.exe from an earlier session before renaming the
	// currently running binary onto it.
	_ = RetryOnSharingViolation(ctx, func() error {
		if err := os.Remove(oldExePath); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}, isWindowsSharingOrAccessErr)

	if smokeCheck != nil {
		err := RetryOnSharingViolation(ctx, func() error {
			return smokeCheck(ctx, stagedNewPath)
		}, isWindowsSharingOrAccessErr)
		if err != nil {
			return err
		}
	}

	// NTFS permits renaming a currently running executable in place.
	err := RetryOnSharingViolation(ctx, func() error {
		return os.Rename(resolvedTargetPath, oldExePath)
	}, isWindowsSharingOrAccessErr)
	if err != nil {
		return fmt.Errorf("moving current executable to %s: %w", oldExePath, err)
	}

	err = RetryOnSharingViolation(ctx, func() error {
		return os.Rename(stagedNewPath, resolvedTargetPath)
	}, isWindowsSharingOrAccessErr)
	if err != nil {
		// Immediately restore <bin>.old.exe -> resolvedTargetPath so the binary stays runnable.
		restoreErr := RetryOnSharingViolation(context.Background(), func() error {
			return os.Rename(oldExePath, resolvedTargetPath)
		}, isWindowsSharingOrAccessErr)
		if restoreErr != nil {
			recoveryHint := oldExePath
			if backupPath != "" {
				recoveryHint = fmt.Sprintf("%s and %s", oldExePath, backupPath)
			}
			return fmt.Errorf("%w: activating %s failed (%w) and restoring %s failed (%w); recovery copies remain at %s",
				ErrRecoveryFailed, resolvedTargetPath, err, oldExePath, restoreErr, recoveryHint)
		}
		return fmt.Errorf("activating updated executable %s: %w", resolvedTargetPath, err)
	}

	cleanupNew = false
	// Best-effort immediate removal; if Windows still holds the running image
	// section open, CleanupStaleOldExecutable removes it on the next invocation.
	_ = os.Remove(oldExePath)
	return nil
}

func acquireInstallLock(ctx context.Context, resolvedTargetPath string, nonBlocking bool) (func(), error) {
	targetDir := filepath.Dir(resolvedTargetPath)
	baseName := filepath.Base(resolvedTargetPath)
	stem := strings.TrimSuffix(baseName, filepath.Ext(baseName))
	if stem == "" {
		stem = "scafctl"
	}
	return acquireDirFileLock(ctx, targetDir, stem+".update.lock", nonBlocking)
}

func acquireDirFileLock(ctx context.Context, dirPath, lockFileName string, nonBlocking bool) (func(), error) {
	return acquireWindowsInstallLock(ctx, filepath.Join(dirPath, lockFileName), nonBlocking)
}

func acquireWindowsInstallLock(ctx context.Context, lockPath string, nonBlocking bool) (func(), error) {
	pathPtr, err := windows.UTF16PtrFromString(lockPath)
	if err != nil {
		return nil, err
	}

	handle, err := windows.CreateFile(
		pathPtr,
		windows.GENERIC_READ|windows.GENERIC_WRITE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_ALWAYS,
		windows.FILE_ATTRIBUTE_NORMAL,
		0,
	)
	if err != nil {
		return nil, err
	}

	// Always set LOCKFILE_FAIL_IMMEDIATELY so Windows never blocks inside the
	// syscall and RetryOnSharingViolation can enforce bounded, cancellable waits.
	flags := uint32(windows.LOCKFILE_EXCLUSIVE_LOCK | windows.LOCKFILE_FAIL_IMMEDIATELY)
	lockOnce := func() error {
		var ol windows.Overlapped
		return windows.LockFileEx(handle, flags, 0, 1, 0, &ol)
	}

	if nonBlocking {
		err = lockOnce()
	} else {
		err = RetryOnSharingViolation(ctx, lockOnce, isWindowsSharingOrAccessErr)
	}
	if err != nil {
		_ = windows.CloseHandle(handle)
		return nil, err
	}

	return func() {
		var ol windows.Overlapped
		_ = windows.UnlockFileEx(handle, 0, 1, 0, &ol)
		_ = windows.CloseHandle(handle)
	}, nil
}

func isWindowsSharingOrAccessErr(err error) bool {
	return errors.Is(err, windows.ERROR_SHARING_VIOLATION) ||
		errors.Is(err, windows.ERROR_ACCESS_DENIED) ||
		errors.Is(err, windows.ERROR_LOCK_VIOLATION)
}

func checkDirWritable(dir string, dryRun bool) error {
	info, err := os.Stat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%s is not a directory", dir)
	}
	if dryRun {
		if info.Mode().Perm()&0o200 == 0 {
			return &os.PathError{Op: "stat", Path: dir, Err: os.ErrPermission}
		}
		return nil
	}
	probe, err := os.CreateTemp(dir, "write-check-*.tmp")
	if err != nil {
		return err
	}
	probePath := probe.Name()
	_ = probe.Close()
	_ = os.Remove(probePath)
	return nil
}

func availableDiskBytes(dir string) (uint64, bool) {
	ptr, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return 0, false
	}
	var freeBytesAvailable uint64
	if err := windows.GetDiskFreeSpaceEx(ptr, &freeBytesAvailable, nil, nil); err != nil {
		return 0, false
	}
	return freeBytesAvailable, true
}

func cleanupPlatformStaleArtifacts() {
	execPath, err := os.Executable()
	if err != nil {
		return
	}
	resolved, err := filepath.EvalSymlinks(execPath)
	if err != nil {
		resolved = execPath
	}
	targetDir := filepath.Dir(resolved)
	baseName := filepath.Base(resolved)
	stem := strings.TrimSuffix(baseName, filepath.Ext(baseName))
	if stem == "" {
		return
	}
	oldPath := filepath.Join(targetDir, stem+".old.exe")
	if _, statErr := os.Stat(oldPath); statErr != nil {
		return
	}
	lockPath := filepath.Join(targetDir, stem+".update.lock")
	releaseLock, lockErr := acquireWindowsInstallLock(context.Background(), lockPath, true)
	if lockErr != nil {
		// Another update or rollback holds the exclusive install lock.
		return
	}
	defer releaseLock()
	const (
		cleanupMaxAttempts = 4
		cleanupRetrySleep  = 25 * time.Millisecond
	)
	for attempt := 1; attempt <= cleanupMaxAttempts; attempt++ {
		rmErr := os.Remove(oldPath)
		if rmErr == nil || errors.Is(rmErr, os.ErrNotExist) || !isWindowsSharingOrAccessErr(rmErr) {
			return
		}
		if attempt < cleanupMaxAttempts {
			time.Sleep(cleanupRetrySleep)
		}
	}
}
