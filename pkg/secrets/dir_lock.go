// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package secrets

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const metadataLockFileName = ".metadata-sync"

var (
	errDirLockBusy   = errors.New("secrets directory lock busy")
	inProcessDirLock sync.Map // map[string]chan struct{}
)

func canonicalLockDirKey(dir string) string {
	cleaned := filepath.Clean(dir)
	if abs, err := filepath.Abs(cleaned); err == nil {
		cleaned = abs
	}
	return cleaned
}

func lockDirInProcess(ctx context.Context, scopeKey string) (func(), error) {
	if ctx == nil {
		ctx = context.Background()
	}
	sem := make(chan struct{}, 1)
	actual, _ := inProcessDirLock.LoadOrStore(scopeKey, sem)
	lockCh, ok := actual.(chan struct{})
	if !ok {
		lockCh = sem
	}
	select {
	case lockCh <- struct{}{}:
		return func() { <-lockCh }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// acquireDirMutationLock serializes mutations to secret files and metadata.json
// across goroutines, separate Store instances, and separate OS processes sharing
// dir. If dir does not exist on disk, dirExists is false and no directory or
// lockfile is created.
func acquireDirMutationLock(ctx context.Context, dir string) (unlock func(), dirExists bool, err error) {
	if ctx == nil {
		ctx = context.Background()
	}
	unlockMem, err := lockDirInProcess(ctx, canonicalLockDirKey(dir))
	if err != nil {
		return nil, false, err
	}

	unlockFile, exists, fileErr := lockDirOnDisk(ctx, dir)
	if fileErr != nil {
		unlockMem()
		return nil, false, fileErr
	}
	if !exists {
		return unlockMem, false, nil
	}
	return func() {
		unlockFile()
		unlockMem()
	}, true, nil
}

func lockDirOnDisk(ctx context.Context, dir string) (unlock func(), dirExists bool, err error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return func() {}, false, nil
		}
		return nil, false, fmt.Errorf("opening secrets directory for lock: %w", err)
	}
	f, err := root.OpenFile(metadataLockFileName, os.O_CREATE|os.O_RDWR, filePermissions)
	_ = root.Close()
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return func() {}, false, nil
		}
		return nil, false, fmt.Errorf("opening secrets lock file: %w", err)
	}

	backoff := 4 * time.Millisecond
	const maxBackoff = 24 * time.Millisecond
	var waitTimer *time.Timer
	defer func() {
		if waitTimer != nil {
			waitTimer.Stop()
		}
	}()

	for {
		lockErr := tryLockDirFile(f)
		if lockErr == nil {
			return func() {
				_ = unlockDirFile(f)
				_ = f.Close()
			}, true, nil
		}
		if !errors.Is(lockErr, errDirLockBusy) {
			_ = f.Close()
			return nil, false, fmt.Errorf("acquiring secrets file lock: %w", lockErr)
		}
		if waitTimer == nil {
			waitTimer = time.NewTimer(backoff)
		} else {
			waitTimer.Reset(backoff)
		}
		select {
		case <-ctx.Done():
			_ = f.Close()
			return nil, false, ctx.Err()
		case <-waitTimer.C:
		}
		if backoff < maxBackoff {
			backoff *= 2
			if backoff > maxBackoff {
				backoff = maxBackoff
			}
		}
	}
}
