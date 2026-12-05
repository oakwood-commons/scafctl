// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

//go:build unix

package formschema

import (
	"os"
	"syscall"
)

// openOverrideInRoot opens base inside root using O_NONBLOCK so a named pipe
// (FIFO) or character device swapped in after stat cannot block the caller.
func openOverrideInRoot(root *os.Root, base string) (*os.File, error) {
	return root.OpenFile(base, os.O_RDONLY|syscall.O_NONBLOCK, 0)
}
