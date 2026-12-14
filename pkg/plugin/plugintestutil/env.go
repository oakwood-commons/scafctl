// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugintestutil

import (
	"os"
	"testing"
)

// EnvUnixSocketDir is the variable a plugin host sets to tell a plugin where to
// create its socket. A process started under a plugin inherits it, so a test run
// through a plugin (the repository's own actions run tests this way) sees a
// value it never set, and a host honors such a value instead of making its own
// socket directory.
const EnvUnixSocketDir = "PLUGIN_UNIX_SOCKET_DIR"

// ClearAmbientSocketDir removes EnvUnixSocketDir from this process's
// environment for the rest of the test and restores the original afterwards.
// It must be called from a test that is not parallel, like any environment
// change. Setting the variable to an empty string would not do: a plugin host
// appends its own environment to the plugin's, so an empty value would reach
// the plugin and override the directory the host made.
func ClearAmbientSocketDir(t testing.TB) {
	t.Helper()
	t.Setenv(EnvUnixSocketDir, "") // registers the restore of the original value
	if err := os.Unsetenv(EnvUnixSocketDir); err != nil {
		t.Fatalf("unset %s: %v", EnvUnixSocketDir, err)
	}
}
