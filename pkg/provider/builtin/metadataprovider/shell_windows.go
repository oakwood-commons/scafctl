// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

//go:build windows

package metadataprovider

import (
	"math"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

// parentProcessName returns the executable name of the parent process
// on Windows using OpenProcess and QueryFullProcessImageName.
func parentProcessName() string {
	rawPPID := os.Getppid()
	if rawPPID <= 0 || rawPPID > math.MaxUint32 {
		return ""
	}
	ppid := uint32(rawPPID) // #nosec G115 -- rawPPID is bounded in [1, math.MaxUint32] above

	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, ppid)
	if err != nil {
		return ""
	}
	defer windows.CloseHandle(handle) //nolint:errcheck

	buf := make([]uint16, windows.MAX_LONG_PATH)
	size := uint32(len(buf)) // #nosec G115 -- len(buf) is bounded by windows.MAX_LONG_PATH
	if err := windows.QueryFullProcessImageName(handle, 0, &buf[0], &size); err != nil {
		return ""
	}

	name := strings.TrimSpace(windows.UTF16ToString(buf[:size]))
	if name == "" {
		return ""
	}
	return filepath.Base(name)
}
