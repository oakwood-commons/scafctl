// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package shellexec

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"mvdan.cc/sh/v3/interp"
)

const fifoWakeRetryInterval = 10 * time.Millisecond

// execHandlers returns nil on non-Windows platforms so the embedded shell
// delegates external commands to native POSIX utilities in PATH without
// linking Go-native u-root coreutils into Linux or macOS binaries.
func execHandlers(_ context.Context, _ []string) []func(next interp.ExecHandlerFunc) interp.ExecHandlerFunc {
	return nil
}

// openPlatformFile delegates to interp.DefaultOpenHandler while waking blocked
// POSIX FIFO opens when ctx is cancelled so background drains and execution
// timeouts do not hang on a FIFO without an active peer.
func openPlatformFile(ctx context.Context, path string, flag int, perm os.FileMode) (io.ReadWriteCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	defaultOpen := interp.DefaultOpenHandler()
	if flag&syscall.O_NONBLOCK != 0 {
		return defaultOpen(ctx, path, flag, perm)
	}

	resolved := path
	if resolved != "" && !filepath.IsAbs(resolved) {
		if dir := interp.HandlerCtx(ctx).Dir; dir != "" {
			resolved = filepath.Join(dir, resolved)
		}
	}

	info, statErr := os.Stat(resolved)
	if statErr != nil || info.Mode()&os.ModeNamedPipe == 0 {
		return defaultOpen(ctx, path, flag, perm)
	}

	var wakeFlag int
	switch flag & syscall.O_ACCMODE {
	case syscall.O_RDONLY:
		wakeFlag = os.O_WRONLY | syscall.O_NONBLOCK
	case syscall.O_WRONLY:
		wakeFlag = os.O_RDONLY | syscall.O_NONBLOCK
	default:
		return defaultOpen(ctx, path, flag, perm)
	}

	done := make(chan struct{})
	wakeDone := make(chan struct{})

	go func() {
		defer close(wakeDone)

		select {
		case <-done:
			return
		case <-ctx.Done():
		}

		tryWake := func() io.ReadWriteCloser {
			curInfo, err := os.Stat(resolved)
			if err != nil || curInfo.Mode()&os.ModeNamedPipe == 0 {
				return nil
			}
			w, err := defaultOpen(ctx, path, wakeFlag, 0)
			if err != nil {
				return nil
			}
			return w
		}

		holdUntilDone := func(w io.ReadWriteCloser) {
			<-done
			_ = w.Close()
		}

		if w := tryWake(); w != nil {
			holdUntilDone(w)
			return
		}

		ticker := time.NewTicker(fifoWakeRetryInterval)
		defer ticker.Stop()

		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				if w := tryWake(); w != nil {
					holdUntilDone(w)
					return
				}
			}
		}
	}()

	rwc, openErr := defaultOpen(ctx, path, flag, perm)
	close(done)
	<-wakeDone

	if ctxErr := ctx.Err(); ctxErr != nil {
		if rwc != nil {
			_ = rwc.Close()
		}
		return nil, ctxErr
	}

	return rwc, openErr
}
