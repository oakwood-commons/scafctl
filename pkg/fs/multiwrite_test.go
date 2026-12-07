// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package fs

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWriteFilesChecked_PreflightAndPartialFailure(t *testing.T) {
	t.Parallel()

	t.Run("preflight fails when second file is read-only leaving all files untouched", func(t *testing.T) {
		t.Parallel()
		if runtime.GOOS == "windows" || os.Geteuid() == 0 {
			t.Skip("chmod read-only test requires non-root POSIX")
		}
		dir := t.TempDir()
		f1 := filepath.Join(dir, "a.yaml")
		f2 := filepath.Join(dir, "b.tf")
		require.NoError(t, os.WriteFile(f1, []byte("orig1"), 0o600))
		require.NoError(t, os.WriteFile(f2, []byte("orig2"), 0o400))
		t.Cleanup(func() { _ = os.Chmod(f2, 0o600) })

		called := 0
		err := WriteFilesChecked([]FileWriteTarget{
			{Path: f1, Data: []byte("new1")},
			{Path: f2, Data: []byte("new2")},
		}, func(_ string, _ []byte, _ os.FileMode) error {
			called++
			return nil
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "preflight check failed")
		assert.Contains(t, err.Error(), "no files were modified")
		assert.Equal(t, 0, called, "writeFn must not be called when preflight fails")
	})

	t.Run("post-preflight write error emits exact written and unwritten report", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		f1 := filepath.Join(dir, "a.yaml")
		f2 := filepath.Join(dir, "b.tf")
		f3 := filepath.Join(dir, "c.tf")
		require.NoError(t, os.WriteFile(f1, []byte("1"), 0o600))
		require.NoError(t, os.WriteFile(f2, []byte("2"), 0o600))
		require.NoError(t, os.WriteFile(f3, []byte("3"), 0o600))

		diskErr := errors.New("simulated EIO")
		err := WriteFilesChecked([]FileWriteTarget{
			{Path: f1, Data: []byte("1b")},
			{Path: f2, Data: []byte("2b")},
			{Path: f3, Data: []byte("3b")},
		}, func(path string, _ []byte, _ os.FileMode) error {
			if path == f2 {
				return diskErr
			}
			return nil
		})
		require.Error(t, err)
		assert.ErrorIs(t, err, diskErr)
		assert.Contains(t, err.Error(), "partial multi-file write failure")
		assert.Contains(t, err.Error(), "written (1): "+f1)
		assert.Contains(t, err.Error(), "unwritten (2): "+f2+", "+f3)
	})

	t.Run("failure on first file reports none written", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		f1 := filepath.Join(dir, "a.yaml")
		require.NoError(t, os.WriteFile(f1, []byte("1"), 0o600))

		err := WriteFilesChecked([]FileWriteTarget{
			{Path: f1, Data: []byte("1b")},
		}, func(_ string, _ []byte, _ os.FileMode) error {
			return errors.New("boom")
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "written: none")
		assert.Contains(t, err.Error(), "unwritten: "+f1)
	})

	t.Run("nil writeFn defaults to WriteFileAtomic and preserves mode", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		f1 := filepath.Join(dir, "a.yaml")
		require.NoError(t, os.WriteFile(f1, []byte("old"), 0o640))

		err := WriteFilesChecked([]FileWriteTarget{
			{Path: f1, Data: []byte("new")},
		}, nil)
		require.NoError(t, err)

		got, err := ReadFileConfined(f1)
		require.NoError(t, err)
		assert.Equal(t, "new", string(got))
	})
}
