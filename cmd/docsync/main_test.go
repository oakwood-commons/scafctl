// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRun(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "docs", defaultDocsDir)
	assert.Equal(t, "examples/solutions/tutorials/files", defaultFilesDir)

	tmp := t.TempDir()
	filesDir := filepath.Join(tmp, "files")
	docsDir := filepath.Join(tmp, "docs")
	refDir := filepath.Join(docsDir, "reference")
	require.NoError(t, os.MkdirAll(filepath.Join(filesDir, "demo"), 0o755))
	require.NoError(t, os.MkdirAll(refDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(filesDir, "demo", "hello.yaml"), []byte("kind: Solution\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(docsDir, "hello.md"), []byte("<!-- tutorial-file: demo/hello.yaml -->\n<!-- /tutorial-file -->\n"), 0o600))

	var out, errBuf bytes.Buffer
	code := run([]string{"--files-dir", filesDir, "--docs-dir", docsDir, "--check"}, &out, &errBuf)
	assert.Equal(t, 1, code)
	assert.Contains(t, errBuf.String(), "drift detected")

	out.Reset()
	errBuf.Reset()
	code = run([]string{"--files-dir", filesDir, "--docs-dir", docsDir, "--reference-dir", refDir}, &out, &errBuf)
	assert.Equal(t, 0, code)
	assert.Contains(t, out.String(), "1 updated")
	assert.Contains(t, out.String(), "6 reference doc(s) updated")

	out.Reset()
	errBuf.Reset()
	code = run([]string{"--files-dir", filesDir, "--docs-dir", docsDir, "--check"}, &out, &errBuf)
	assert.Equal(t, 0, code)
	assert.Contains(t, out.String(), "1 marker(s) in sync")
	assert.Contains(t, out.String(), "6 reference doc(s)")

	// Explicit missing --reference-dir fails cleanly.
	out.Reset()
	errBuf.Reset()
	code = run([]string{"--files-dir", filesDir, "--docs-dir", docsDir, "--reference-dir", filepath.Join(tmp, "missing-ref")}, &out, &errBuf)
	assert.Equal(t, 1, code)
	assert.Contains(t, errBuf.String(), "reference sync failed")

	out.Reset()
	errBuf.Reset()
	code = run([]string{"--unknown-flag"}, &out, &errBuf)
	assert.Equal(t, 2, code)

	out.Reset()
	errBuf.Reset()
	code = run([]string{"check"}, &out, &errBuf)
	assert.Equal(t, 2, code)
	assert.Contains(t, errBuf.String(), "unexpected positional arguments")

	out.Reset()
	errBuf.Reset()
	code = run([]string{"--files-dir", filepath.Join(tmp, "missing"), "--docs-dir", docsDir}, &out, &errBuf)
	assert.Equal(t, 1, code)
}
