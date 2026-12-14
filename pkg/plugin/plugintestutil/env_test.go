// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugintestutil

import (
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestClearAmbientSocketDir_RemovesThenRestoresTheValue(t *testing.T) {
	const ambient = "/ambient/socket/dir"
	t.Setenv(EnvUnixSocketDir, ambient)

	t.Run("inside a test the variable is unset, not empty", func(t *testing.T) {
		ClearAmbientSocketDir(t)
		_, set := os.LookupEnv(EnvUnixSocketDir)
		assert.False(t, set, "an empty value would still reach a plugin and override the host's directory")
	})

	assert.Equal(t, ambient, os.Getenv(EnvUnixSocketDir), "the original value is restored when the test ends")
}

func TestSandbox_IsolatesTheAmbientSocketDir(t *testing.T) {
	t.Setenv(EnvUnixSocketDir, t.TempDir())

	sb := NewSandbox(t, Config{})

	_, set := os.LookupEnv(EnvUnixSocketDir)
	assert.False(t, set, "a sandboxed host must not inherit another host's socket directory")
	assert.Equal(t, []string{EnvUnixSocketDir}, sb.UnsetEnv(), "a subprocess host is told to drop it too")
}
