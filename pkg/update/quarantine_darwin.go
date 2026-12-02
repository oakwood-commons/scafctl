// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

//go:build darwin

package update

import "golang.org/x/sys/unix"

// clearQuarantine removes macOS Gatekeeper's com.apple.quarantine extended
// attribute from stagedPath if present, ignoring ENOATTR / ENOTSUP errors.
func clearQuarantine(stagedPath string) {
	_ = unix.Removexattr(stagedPath, "com.apple.quarantine")
}
