// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package doctor

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution/bundler"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCheckLocalSolutionLock_ActionsYAML(t *testing.T) {
	t.Parallel()

	const actionsYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: repo-tasks
  version: 1.0.0
bundle:
  plugins:
    - name: exec
      kind: provider
      version: "^1.0.0"
spec:
  workflow:
    actions:
      check:
        provider: message
        inputs:
          message: ok
`
	const solutionYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: main-solution
  version: 1.0.0
bundle:
  plugins:
    - name: exec
      kind: provider
      version: "^1.0.0"
spec: {}
`
	writeLock := func(t *testing.T, dir, version string) {
		t.Helper()
		lf := &bundler.LockFile{
			Version: bundler.LockFileVersion,
			Plugins: []bundler.LockPlugin{{
				Name:       "exec",
				Kind:       "provider",
				Version:    version,
				Constraint: "^1.0.0",
			}},
		}
		require.NoError(t, bundler.WriteLockFile(filepath.Join(dir, bundler.DefaultLockFileName), lf))
	}

	t.Run("verifies lock file against actions.yaml when no solution.yaml exists", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "actions.yaml"), []byte(actionsYAML), 0o600))
		writeLock(t, dir, "1.2.0")

		r := &runner{binName: "scafctl", workDir: dir}
		res, ok := checkLocalSolutionLock(context.Background(), r)
		require.True(t, ok)
		assert.Equal(t, StatusPass, res.Status)
		assert.Contains(t, res.Message, "consistent with actions.yaml")
	})

	t.Run("prefers solution.yaml when both solution.yaml and actions.yaml exist", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "solution.yaml"), []byte(solutionYAML), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "actions.yaml"), []byte(actionsYAML), 0o600))
		writeLock(t, dir, "1.2.0")

		r := &runner{binName: "scafctl", workDir: dir}
		res, ok := checkLocalSolutionLock(context.Background(), r)
		require.True(t, ok)
		assert.Equal(t, StatusPass, res.Status)
		assert.Contains(t, res.Message, "consistent with solution.yaml")
	})

	t.Run("does not walk parent directories", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		sub := filepath.Join(root, "sub")
		require.NoError(t, os.MkdirAll(filepath.Join(root, ".git"), 0o750))
		require.NoError(t, os.MkdirAll(sub, 0o750))
		require.NoError(t, os.WriteFile(filepath.Join(root, "actions.yaml"), []byte(actionsYAML), 0o600))
		writeLock(t, root, "1.2.0")

		r := &runner{binName: "scafctl", workDir: sub}
		_, ok := checkLocalSolutionLock(context.Background(), r)
		assert.False(t, ok)
	})

	t.Run("honors custom action file names and binary name", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "tasks-custom.yaml"), []byte(actionsYAML), 0o600))
		writeLock(t, dir, "1.2.0")

		ctx := settings.IntoContext(context.Background(), &settings.Run{
			BinaryName:               "mycli",
			ActionDiscoveryFileNames: []string{"tasks-custom.yaml"},
		})
		r := &runner{binName: "mycli", workDir: dir}
		res, ok := checkLocalSolutionLock(ctx, r)
		require.True(t, ok)
		assert.Equal(t, StatusPass, res.Status)
		assert.Contains(t, res.Message, "consistent with tasks-custom.yaml")
	})

	t.Run("skips unrelated actions.yaml next to solution.lock", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		foreign := "apiVersion: example.io/v1\nkind: Pipeline\nspec:\n  steps: []\n"
		require.NoError(t, os.WriteFile(filepath.Join(dir, "actions.yaml"), []byte(foreign), 0o600))
		writeLock(t, dir, "1.2.0")

		r := &runner{binName: "scafctl", workDir: dir}
		_, ok := checkLocalSolutionLock(context.Background(), r)
		assert.False(t, ok)
	})
}
