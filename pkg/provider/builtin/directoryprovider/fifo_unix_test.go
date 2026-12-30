// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

//go:build unix

package directoryprovider

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDirectoryProvider_CopyRejectsExistingDestinationFIFO(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	srcDir := filepath.Join(tmpDir, "src")
	dstDir := filepath.Join(tmpDir, "dst")
	require.NoError(t, os.MkdirAll(srcDir, 0o755))
	require.NoError(t, os.MkdirAll(dstDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(srcDir, "item.txt"), []byte("payload"), 0o600))
	require.NoError(t, syscall.Mkfifo(filepath.Join(dstDir, "item.txt"), 0o600))

	ctx := provider.WithExecutionMode(context.Background(), provider.CapabilityAction)
	_, err := New().Execute(ctx, map[string]any{
		"operation":   "copy",
		"path":        srcDir,
		"destination": dstDir,
		"overwrite":   true,
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "destination is not a regular file")
}
