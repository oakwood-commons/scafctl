// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package metadataprovider

// parentProcessName is a no-op on non-Windows platforms.
func parentProcessName() string {
	return ""
}
