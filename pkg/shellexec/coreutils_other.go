// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package shellexec

import (
	"context"

	"mvdan.cc/sh/v3/interp"
)

// execHandlers returns nil on non-Windows platforms so the embedded shell
// delegates external commands to native POSIX utilities in PATH without
// linking Go-native u-root coreutils into Linux or macOS binaries.
func execHandlers(_ context.Context, _ []string) []func(next interp.ExecHandlerFunc) interp.ExecHandlerFunc {
	return nil
}
