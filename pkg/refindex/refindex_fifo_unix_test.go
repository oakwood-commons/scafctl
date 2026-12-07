// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package refindex

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBuildWithTemplates_SkipsNonRegularFIFOWithoutBlocking(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	tplDir := filepath.Join(dir, "templates")
	require.NoError(t, os.MkdirAll(tplDir, 0o750))
	fifoPath := filepath.Join(tplDir, "pipe.tf")
	require.NoError(t, syscall.Mkfifo(fifoPath, 0o600))

	solYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: fifo-test
bundle:
  include:
    - "templates/*.tf"
spec:
  resolvers:
    environment:
      resolve:
        with:
          - provider: static
            inputs:
              value: dev
`
	sol := loadSolAtPath(t, filepath.Join(dir, "solution.yaml"), solYAML)
	idx, buffers, _, err := BuildWithTemplates(sol, BuildOptions{
		IncludeTemplates: true,
		SolutionDir:      dir,
	})
	require.NoError(t, err)
	assert.NotContains(t, buffers, fifoPath)
	assert.Greater(t, idx.UnresolvedFor(SymbolResolver, "environment"), 0, "non-regular file must register as unresolved without blocking")
}
