// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugintestutil

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
)

// NewSandbox points the process temp directory at the sandbox it creates, so
// every later sandbox made from the same test would be created inside the
// previous one if the fixture asked the current temp directory for its place.
// Each level of nesting lengthens the path of the plugin's unix socket until it
// passes the platform limit and the plugin can no longer start.
func TestNewSandbox_SandboxesDoNotNest(t *testing.T) {
	first := NewSandbox(t, Config{})
	second := NewSandbox(t, Config{})
	third := NewSandbox(t, Config{})

	root := filepath.Clean(sandboxRoot)
	for name, sb := range map[string]*Sandbox{"first": first, "second": second, "third": third} {
		assert.Equal(t, root, filepath.Dir(sb.Dir), "the %s sandbox is a direct child of the original temp directory", name)
	}
	assert.NotEqual(t, first.Dir, second.Dir)
	assert.NotEqual(t, second.Dir, third.Dir)
}
