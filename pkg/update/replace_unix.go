// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package update

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// replaceExecutable stages newBinaryPath into a fresh temporary inode inside
// filepath.Dir(resolvedTargetPath), clears macOS com.apple.quarantine if
// present, sets executable permissions, runs smokeCheck, and atomically renames
// onto resolvedTargetPath (preserving symlinks and avoiding darwin/arm64 vnode
// code-signing cache SIGKILL).
func replaceExecutable(
	ctx context.Context,
	newBinaryPath string,
	resolvedTargetPath string,
	backupPath string,
	smokeCheck SmokeCheckFunc,
) error {
	targetDir := filepath.Dir(resolvedTargetPath)

	perm := os.FileMode(0o755)
	if info, err := os.Stat(resolvedTargetPath); err == nil {
		perm = info.Mode().Perm() | 0o100
	}

	srcRoot, err := os.OpenRoot(filepath.Dir(newBinaryPath))
	if err != nil {
		return fmt.Errorf("opening extracted binary directory: %w", err)
	}
	defer func() { _ = srcRoot.Close() }()

	src, err := srcRoot.Open(filepath.Base(newBinaryPath))
	if err != nil {
		return fmt.Errorf("opening extracted binary: %w", err)
	}
	defer src.Close()

	tmpFile, err := os.CreateTemp(targetDir, ".staged-executable-*")
	if err != nil {
		return fmt.Errorf("creating staged binary in %s: %w", targetDir, err)
	}
	tmpPath := tmpFile.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := io.Copy(tmpFile, src); err != nil {
		_ = tmpFile.Close()
		return fmt.Errorf("writing staged binary: %w", err)
	}
	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		return fmt.Errorf("syncing staged binary: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		return fmt.Errorf("closing staged binary: %w", err)
	}

	clearQuarantine(tmpPath)

	if err := os.Chmod(tmpPath, perm); err != nil { //nolint:gosec // executable binary requires execute permission bit
		return fmt.Errorf("setting executable permissions on staged binary: %w", err)
	}

	if smokeCheck != nil {
		if err := smokeCheck(ctx, tmpPath); err != nil {
			return err
		}
	}

	if err := os.Rename(tmpPath, resolvedTargetPath); err != nil {
		// If resolvedTargetPath was somehow disturbed and a backup exists, restore it.
		if backupPath != "" {
			if _, statErr := os.Stat(resolvedTargetPath); statErr != nil {
				if restoreErr := restoreUnixBackup(backupPath, resolvedTargetPath, perm); restoreErr != nil {
					return fmt.Errorf("%w: replacing %s failed (%w) and restoring backup %s failed (%w)",
						ErrRecoveryFailed, resolvedTargetPath, err, backupPath, restoreErr)
				}
			}
		}
		return fmt.Errorf("atomically replacing %s: %w", resolvedTargetPath, err)
	}
	cleanupTmp = false

	// Best-effort directory fsync for durability across crashes.
	if fd, fdErr := unix.Open(targetDir, unix.O_RDONLY, 0); fdErr == nil {
		_ = unix.Fsync(fd)
		_ = unix.Close(fd)
	}

	return nil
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
		if err := unix.Access(dir, unix.W_OK|unix.X_OK); err != nil {
			if err == unix.EACCES || err == unix.EROFS || err == unix.EPERM {
				return &os.PathError{Op: "access", Path: dir, Err: os.ErrPermission}
			}
			return err
		}
		return nil
	}
	probe, err := os.CreateTemp(dir, ".write-check-*")
	if err != nil {
		return err
	}
	probePath := probe.Name()
	_ = probe.Close()
	_ = os.Remove(probePath)
	return nil
}

func availableDiskBytes(dir string) (uint64, bool) {
	var stat unix.Statfs_t
	if err := unix.Statfs(dir, &stat); err != nil {
		return 0, false
	}
	if stat.Bsize <= 0 {
		return 0, false
	}
	return uint64(stat.Bavail) * uint64(stat.Bsize), true //nolint:gosec // Bavail and Bsize verified positive
}

func acquireInstallLock(ctx context.Context, resolvedTargetPath string, nonBlocking bool) (func(), error) {
	targetDir := filepath.Dir(resolvedTargetPath)
	baseName := filepath.Base(resolvedTargetPath)
	stem := strings.TrimSuffix(baseName, filepath.Ext(baseName))
	if stem == "" {
		stem = "scafctl"
	}
	return acquireDirFileLock(ctx, targetDir, "."+stem+".update.lock", nonBlocking)
}

func acquireDirFileLock(ctx context.Context, dirPath, lockFileName string, nonBlocking bool) (func(), error) {
	dirRoot, err := os.OpenRoot(dirPath)
	if err != nil {
		return nil, err
	}

	lockFile, err := dirRoot.OpenFile(lockFileName, os.O_CREATE|os.O_RDWR, 0o600)
	_ = dirRoot.Close()
	if err != nil {
		return nil, err
	}

	fd := int(lockFile.Fd()) //nolint:gosec // G115: file descriptor fits int on all supported platforms
	lockOnce := func() error {
		return unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB)
	}

	if nonBlocking {
		err = lockOnce()
	} else {
		err = RetryOnSharingViolation(ctx, lockOnce, func(e error) bool {
			return errors.Is(e, unix.EWOULDBLOCK) || errors.Is(e, unix.EAGAIN)
		})
	}
	if err != nil {
		_ = lockFile.Close()
		return nil, err
	}

	return func() {
		_ = unix.Flock(fd, unix.LOCK_UN)
		_ = lockFile.Close()
	}, nil
}

func cleanupPlatformStaleArtifacts() {}
