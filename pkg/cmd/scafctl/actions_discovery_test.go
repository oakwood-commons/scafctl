// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package scafctl

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/solution/bundler"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRoot_ActionsDiscoveryAcrossCommands(t *testing.T) {
	const actionsYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: unit-actions
  version: 1.0.0
  description: Unit test actions file
spec:
  resolvers:
    my-env:
      description: Env value
      type: string
      resolve:
        with:
          - provider: parameter
            inputs:
              key: my-env
              default: dev
  workflow:
    actions:
      ping:
        description: Ping action
        provider: message
        inputs:
          message:
            rslvr: my-env
`
	const solutionYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: unit-solution
  version: 1.0.0
  description: Unit test solution file
spec:
  resolvers:
    solEnv:
      description: Solution env
      type: string
      resolve:
        with:
          - provider: parameter
            inputs:
              key: solEnv
              default: prod
  workflow:
    actions:
      deploy:
        description: Deploy action
        provider: message
        inputs:
          message:
            rslvr: solEnv
`

	execInDir := func(t *testing.T, dir string, args ...string) (string, string, error) {
		t.Helper()
		t.Chdir(dir)
		ioStreams, outBuf, errBuf := terminal.NewTestIOStreams()
		cfgPath := filepath.Join(t.TempDir(), "config.yaml")
		cmd, cleanup := Root(&RootOptions{
			ConfigPath:                  cfgPath,
			DisableOfficialCatalog:      true,
			DisableOfficialProviders:    true,
			DisableOfficialAuthHandlers: true,
			IOStreams:                   ioStreams,
			ExitFunc:                    func(int) {},
		})
		defer cleanup()
		cmd.SetArgs(args)
		err := cmd.ExecuteContext(context.Background())
		return outBuf.String(), errBuf.String(), err
	}

	rawRoot := t.TempDir()
	rootDir, err := filepath.EvalSymlinks(rawRoot)
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Join(rootDir, ".git"), 0o750))
	subDir := filepath.Join(rootDir, "sub")
	require.NoError(t, os.MkdirAll(subDir, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(rootDir, "actions.yaml"), []byte(actionsYAML), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(rootDir, "data.txt"), []byte("root-data"), 0o600))
	require.NoError(t, bundler.WriteLockFile(filepath.Join(rootDir, bundler.DefaultLockFileName), &bundler.LockFile{
		Version: bundler.LockFileVersion,
	}))

	// 1. Subdir parent walk for validate, render, get schema, plugins install, test init.
	_, errVal, err := execInDir(t, subDir, "validate")
	require.NoError(t, err)
	assert.Contains(t, errVal, "Using ../actions.yaml")

	outRen, errRen, err := execInDir(t, subDir, "render")
	require.NoError(t, err)
	assert.Contains(t, outRen, "dev")
	assert.Contains(t, errRen, "Using ../actions.yaml")

	outEff, errEff, err := execInDir(t, subDir, "render", "--effective", "-o", "yaml")
	require.NoError(t, err)
	assert.Contains(t, outEff, "unit-actions")
	assert.Contains(t, errEff, "Using ../actions.yaml")

	outSch, errSch, err := execInDir(t, subDir, "get", "schema", "-o", "json")
	require.NoError(t, err)
	assert.Contains(t, outSch, "my-env")
	assert.Contains(t, errSch, "Using ../actions.yaml")

	_, errPlug, err := execInDir(t, subDir, "plugins", "install", "--dry-run")
	require.NoError(t, err)
	assert.Contains(t, errPlug, "Using ../actions.yaml")

	outInit, errInit, err := execInDir(t, subDir, "test", "init")
	require.NoError(t, err)
	assert.Contains(t, outInit, "testing:")
	assert.Contains(t, errInit, "Using ../actions.yaml")

	// 2. Root CWD-only commands: validate --fix, refactor rename, get solution ., lock update --dry-run.
	_, errFix, err := execInDir(t, rootDir, "validate", "--fix")
	require.NoError(t, err)
	assert.Contains(t, errFix, "Using actions.yaml")

	_, errRename, err := execInDir(t, rootDir, "refactor", "rename", "resolver", "myEnv", "targetEnv")
	require.NoError(t, err)
	assert.Contains(t, errRename, "Using actions.yaml")

	outGetSol, errGetSol, err := execInDir(t, rootDir, "get", "solution", ".", "-o", "json")
	require.NoError(t, err)
	assert.Contains(t, outGetSol, "unit-actions")
	assert.Contains(t, errGetSol, "Using actions.yaml")

	_, errLock, err := execInDir(t, rootDir, "lock", "update", "--dry-run")
	require.NoError(t, err)
	assert.Contains(t, errLock, "Using actions.yaml")

	// 3. Coexisting solution.yaml + actions.yaml emits Also found hint.
	require.NoError(t, os.WriteFile(filepath.Join(rootDir, "solution.yaml"), []byte(solutionYAML), 0o600))
	outBoth, errBoth, err := execInDir(t, subDir, "render")
	require.NoError(t, err)
	assert.Contains(t, outBoth, "prod")
	assert.Contains(t, errBoth, "Also found ../actions.yaml; use -f ../actions.yaml to target it.")

	// 4. Unrelated actions.yaml skipped in run action error when action not found.
	require.NoError(t, os.WriteFile(filepath.Join(rootDir, "actions.yaml"), []byte("apiVersion: v1\nkind: ConfigMap\n"), 0o600))
	_, errMiss, err := execInDir(t, rootDir, "run", "action", "missing-act")
	require.Error(t, err)
	assert.Contains(t, errMiss, "skipped actions.yaml (not a scafctl file)")

	// 5. Unrelated actions.yaml only in plugins install and get schema surfaces skipped error.
	require.NoError(t, os.Remove(filepath.Join(rootDir, "solution.yaml")))
	_, errPlugSkip, err := execInDir(t, rootDir, "plugins", "install")
	require.Error(t, err)
	assert.Contains(t, errPlugSkip, "skipped actions.yaml (not a scafctl file)")

	_, errSchSkip, err := execInDir(t, rootDir, "get", "schema")
	require.Error(t, err)
	assert.Contains(t, errSchSkip, "skipped actions.yaml (not a scafctl file)")
}
