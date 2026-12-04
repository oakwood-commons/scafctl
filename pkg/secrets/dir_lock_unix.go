// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package secrets

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

func tryLockDirFile(f *os.File) error {
	err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
	if err == nil {
		return nil
	}
	if errors.Is(err, unix.EWOULDBLOCK) || errors.Is(err, unix.EAGAIN) || errors.Is(err, unix.EINTR) {
		return errDirLockBusy
	}
	return err
}

func unlockDirFile(f *os.File) error {
	return unix.Flock(int(f.Fd()), unix.LOCK_UN)
}
