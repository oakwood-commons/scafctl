// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package integration

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/cmd/scafctl"
	"github.com/oakwood-commons/scafctl/pkg/paths"
	"github.com/oakwood-commons/scafctl/pkg/secrets"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	zkeyring "github.com/zalando/go-keyring"
)

const parentDiscoveryActionsYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: parent-discovery-actions
  version: 1.0.0
  description: Action file used to verify parent-directory auto-discovery
spec:
  resolvers:
    cwd_value:
      type: string
      description: Captures __cwd seen by resolvers
      resolve:
        with:
          - provider: cel
            inputs:
              expression: "__cwd"
    root_marker:
      description: Reads marker file at repository root
      resolve:
        with:
          - provider: file
            inputs:
              operation: read
              path: root-marker.txt
  workflow:
    actions:
      verify:
        description: Verify working directory and root marker
        provider: file
        inputs:
          operation: write
          path: action-output.txt
          content:
            expr: '__cwd + "|" + _.cwd_value + "|" + _.root_marker.content'
`

const parentDiscoverySubdirSolutionYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: subdir-local-solution
  version: 1.0.0
  description: Local solution in subdirectory
spec:
  resolvers:
    cwd_value:
      type: string
      description: Captures __cwd seen by resolvers
      resolve:
        with:
          - provider: cel
            inputs:
              expression: "__cwd"
  workflow:
    actions:
      verify:
        description: Local subdir action
        provider: message
        inputs:
          message:
            expr: '"LOCAL|" + __cwd'
          type: info
`

func evalTempDir(t *testing.T) string {
	t.Helper()
	realDir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	return realDir
}

func readActionOutputFile(t *testing.T, dir string) []byte {
	t.Helper()
	root, err := os.OpenRoot(dir)
	require.NoError(t, err)
	defer func() { _ = root.Close() }()
	data, err := root.ReadFile("action-output.txt")
	require.NoError(t, err, "action write must happen relative to %s", dir)
	return data
}

func TestIntegration_ActionParentDiscovery_CLI(t *testing.T) {
	t.Parallel()

	t.Run("run action walks up across root, scafctl, and .scafctl layouts and anchors cwd", func(t *testing.T) {
		t.Parallel()

		layouts := []struct {
			name          string
			relActionPath string
		}{
			{name: "root actions.yaml", relActionPath: "actions.yaml"},
			{name: "scafctl/actions.yaml", relActionPath: "scafctl/actions.yaml"},
			{name: ".scafctl/actions.yaml", relActionPath: ".scafctl/actions.yaml"},
		}

		for _, tc := range layouts {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()

				rootDir := evalTempDir(t)
				require.NoError(t, os.MkdirAll(filepath.Join(rootDir, ".git"), 0o750))
				require.NoError(t, os.WriteFile(filepath.Join(rootDir, "root-marker.txt"), []byte("repo-root"), 0o600))

				actionPath := filepath.Join(rootDir, filepath.FromSlash(tc.relActionPath))
				require.NoError(t, os.MkdirAll(filepath.Dir(actionPath), 0o750))
				require.NoError(t, os.WriteFile(actionPath, []byte(parentDiscoveryActionsYAML), 0o600))

				subDir := filepath.Join(rootDir, "pkg", "lint", "sub")
				require.NoError(t, os.MkdirAll(subDir, 0o750))

				stdout, stderr, exitCode := runScafctlInDir(t, subDir, "run", "action", "verify", "--verbose", "-o", "json")
				require.Equal(t, 0, exitCode, "stdout=%s stderr=%s", stdout, stderr)

				written := readActionOutputFile(t, rootDir)
				assert.Equal(t, rootDir+"|"+rootDir+"|repo-root", string(written))
				assert.NoFileExists(t, filepath.Join(subDir, "action-output.txt"))
				assert.Contains(t, stderr, "Using "+actionPath+" (project root: "+rootDir+")")
			})
		}
	})

	t.Run("run action --list walks up and lists ancestor actions", func(t *testing.T) {
		t.Parallel()

		rootDir := evalTempDir(t)
		require.NoError(t, os.MkdirAll(filepath.Join(rootDir, ".git"), 0o750))
		require.NoError(t, os.WriteFile(filepath.Join(rootDir, "actions.yaml"), []byte(parentDiscoveryActionsYAML), 0o600))
		subDir := filepath.Join(rootDir, "pkg", "nested")
		require.NoError(t, os.MkdirAll(subDir, 0o750))

		stdout, stderr, exitCode := runScafctlInDir(t, subDir, "run", "action", "--list", "--verbose", "-o", "json")
		require.Equal(t, 0, exitCode, "stdout=%s stderr=%s", stdout, stderr)

		var entries []struct {
			Name    string `json:"name"`
			Command string `json:"command"`
		}
		require.NoError(t, json.Unmarshal([]byte(stdout), &entries))
		require.Len(t, entries, 1)
		assert.Equal(t, "verify", entries[0].Name)
		assert.Contains(t, entries[0].Command, "--cwd "+rootDir)
		assert.Contains(t, stderr, "Using "+filepath.Join(rootDir, "actions.yaml")+" (project root: "+rootDir+")")
	})

	t.Run("starting inside .scafctl subfolder resolves project root to repository root", func(t *testing.T) {
		t.Parallel()

		rootDir := evalTempDir(t)
		require.NoError(t, os.MkdirAll(filepath.Join(rootDir, ".git"), 0o750))
		require.NoError(t, os.WriteFile(filepath.Join(rootDir, "root-marker.txt"), []byte("repo-root"), 0o600))
		actionPath := filepath.Join(rootDir, ".scafctl", "actions.yaml")
		require.NoError(t, os.MkdirAll(filepath.Dir(actionPath), 0o750))
		require.NoError(t, os.WriteFile(actionPath, []byte(parentDiscoveryActionsYAML), 0o600))
		subDir := filepath.Join(rootDir, ".scafctl", "templates", "sub")
		require.NoError(t, os.MkdirAll(subDir, 0o750))

		stdout, stderr, exitCode := runScafctlInDir(t, subDir, "run", "action", "verify", "-o", "json")
		require.Equal(t, 0, exitCode, "stdout=%s stderr=%s", stdout, stderr)
		written := readActionOutputFile(t, rootDir)
		assert.Equal(t, rootDir+"|"+rootDir+"|repo-root", string(written))
	})

	t.Run("run resolver --action and validate resolver --action walk up while plain resolver commands do not", func(t *testing.T) {
		t.Parallel()

		rootDir := evalTempDir(t)
		require.NoError(t, os.MkdirAll(filepath.Join(rootDir, ".git"), 0o750))
		require.NoError(t, os.WriteFile(filepath.Join(rootDir, "root-marker.txt"), []byte("repo-root"), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(rootDir, "actions.yaml"), []byte(parentDiscoveryActionsYAML), 0o600))
		subDir := filepath.Join(rootDir, "pkg", "sub")
		require.NoError(t, os.MkdirAll(subDir, 0o750))

		for _, subCmd := range []string{"run", "validate"} {
			stdout, stderr, exitCode := runScafctlInDir(t, subDir, subCmd, "resolver", "--action", "verify", "-o", "json")
			require.Equal(t, 0, exitCode, "subCmd=%s stdout=%s stderr=%s", subCmd, stdout, stderr)

			var got map[string]any
			require.NoError(t, json.Unmarshal([]byte(stdout), &got))
			assert.Equal(t, rootDir, got["cwd_value"])

			// Plain run/validate resolver (without --action) does not walk parent directories.
			stdout, stderr, exitCode = runScafctlInDir(t, subDir, subCmd, "resolver")
			assert.NotEqual(t, 0, exitCode, "plain %s resolver must not walk parents: stdout=%s stderr=%s", subCmd, stdout, stderr)
			assert.Contains(t, stdout+stderr, "no solution path provided")
		}
	})

	t.Run("solution-mode commands and ancestor solution.yaml do not walk parents", func(t *testing.T) {
		t.Parallel()

		rootDir := evalTempDir(t)
		require.NoError(t, os.MkdirAll(filepath.Join(rootDir, ".git"), 0o750))
		require.NoError(t, os.WriteFile(filepath.Join(rootDir, "solution.yaml"), []byte(parentDiscoverySubdirSolutionYAML), 0o600))
		subDir := filepath.Join(rootDir, "pkg", "sub")
		require.NoError(t, os.MkdirAll(subDir, 0o750))

		// run action ignores ancestor solution.yaml even with walk-up enabled.
		stdout, stderr, exitCode := runScafctlInDir(t, subDir, "run", "action", "verify")
		assert.NotEqual(t, 0, exitCode, "stdout=%s stderr=%s", stdout, stderr)
		assert.Contains(t, stdout+stderr, "no solution path provided")

		// Adding actions.yaml at root still leaves solution-mode commands scoped to CWD.
		require.NoError(t, os.WriteFile(filepath.Join(rootDir, "actions.yaml"), []byte(parentDiscoveryActionsYAML), 0o600))

		for _, args := range [][]string{
			{"run", "solution"},
			{"render", "solution"},
			{"package", "solution", "--dry-run"},
		} {
			stdout, stderr, exitCode := runScafctlInDir(t, subDir, args...)
			assert.NotEqual(t, 0, exitCode, "args=%v stdout=%s stderr=%s", args, stdout, stderr)
			assert.Contains(t, stdout+stderr, "no solution path provided")
		}
	})

	t.Run("stops at .git directory and .git file boundaries", func(t *testing.T) {
		t.Parallel()

		for _, gitAsFile := range []bool{false, true} {
			name := "git-dir"
			if gitAsFile {
				name = "git-file"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()

				outerDir := evalTempDir(t)
				require.NoError(t, os.WriteFile(filepath.Join(outerDir, "actions.yaml"), []byte(parentDiscoveryActionsYAML), 0o600))

				innerRepo := filepath.Join(outerDir, "inner")
				subDir := filepath.Join(innerRepo, "pkg", "sub")
				require.NoError(t, os.MkdirAll(subDir, 0o750))
				if gitAsFile {
					require.NoError(t, os.WriteFile(filepath.Join(innerRepo, ".git"), []byte("gitdir: ../.git/worktrees/inner\n"), 0o600))
				} else {
					require.NoError(t, os.MkdirAll(filepath.Join(innerRepo, ".git"), 0o750))
				}

				for _, dir := range []string{subDir, innerRepo} {
					stdout, stderr, exitCode := runScafctlInDir(t, dir, "run", "action", "verify")
					assert.NotEqual(t, 0, exitCode, "must not cross .git boundary from %s: stdout=%s stderr=%s", dir, stdout, stderr)
					assert.Contains(t, stdout+stderr, "no solution path provided")
				}
			})
		}
	})

	t.Run("explicit --cwd and -f disable walk-up and cwd match wins", func(t *testing.T) {
		t.Parallel()

		rootDir := evalTempDir(t)
		require.NoError(t, os.MkdirAll(filepath.Join(rootDir, ".git"), 0o750))
		require.NoError(t, os.WriteFile(filepath.Join(rootDir, "root-marker.txt"), []byte("repo-root"), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(rootDir, "actions.yaml"), []byte(parentDiscoveryActionsYAML), 0o600))

		subDir := filepath.Join(rootDir, "pkg", "sub")
		require.NoError(t, os.MkdirAll(subDir, 0o750))

		// Explicit --cwd disables parent walk-up.
		stdout, stderr, exitCode := runScafctlInDir(t, rootDir, "--cwd", subDir, "run", "action", "verify")
		assert.NotEqual(t, 0, exitCode, "stdout=%s stderr=%s", stdout, stderr)
		assert.Contains(t, stdout+stderr, "no solution path provided")

		// Explicit -C . inside subDir also disables parent walk-up.
		stdout, stderr, exitCode = runScafctlInDir(t, subDir, "-C", ".", "run", "action", "verify")
		assert.NotEqual(t, 0, exitCode, "stdout=%s stderr=%s", stdout, stderr)
		assert.Contains(t, stdout+stderr, "no solution path provided")

		// Explicit -f keeps caller's CWD rather than switching to the ancestor file's directory.
		stdout, stderr, exitCode = runScafctlInDir(t, subDir, "run", "action", "verify", "-f", filepath.Join(rootDir, "actions.yaml"), "-o", "json")
		require.Equal(t, 0, exitCode, "stdout=%s stderr=%s", stdout, stderr)
		written := readActionOutputFile(t, subDir)
		assert.Equal(t, subDir+"|"+subDir+"|repo-root", string(written))

		// Local solution in subDir takes priority over ancestor actions.yaml.
		require.NoError(t, os.WriteFile(filepath.Join(subDir, "solution.yaml"), []byte(parentDiscoverySubdirSolutionYAML), 0o600))
		stdout, stderr, exitCode = runScafctlInDir(t, subDir, "run", "action", "verify", "-o", "json")
		require.Equal(t, 0, exitCode, "stdout=%s stderr=%s", stdout, stderr)
		assert.Contains(t, stdout, "LOCAL|"+subDir)
	})

	t.Run("help discovery walks up for action mode and honors --cwd gating", func(t *testing.T) {
		t.Parallel()

		rootDir := evalTempDir(t)
		require.NoError(t, os.MkdirAll(filepath.Join(rootDir, ".git"), 0o750))
		require.NoError(t, os.WriteFile(filepath.Join(rootDir, "actions.yaml"), []byte(parentDiscoveryActionsYAML), 0o600))
		subDir := filepath.Join(rootDir, "pkg", "sub")
		require.NoError(t, os.MkdirAll(subDir, 0o750))

		stdout, stderr, exitCode := runScafctlInDir(t, subDir, "run", "action", "--help")
		require.Equal(t, 0, exitCode, "stdout=%s stderr=%s", stdout, stderr)
		assert.Contains(t, stdout, "Solution Actions (parent-discovery-actions):")

		stdout, stderr, exitCode = runScafctlInDir(t, subDir, "run", "resolver", "-a", "verify", "--help")
		require.Equal(t, 0, exitCode, "stdout=%s stderr=%s", stdout, stderr)
		assert.Contains(t, stdout, "Solution Resolvers (parent-discovery-actions):")

		stdout, stderr, exitCode = runScafctlInDir(t, subDir, "run", "resolver", "--help")
		require.Equal(t, 0, exitCode, "stdout=%s stderr=%s", stdout, stderr)
		assert.NotContains(t, stdout, "parent-discovery-actions")

		stdout, stderr, exitCode = runScafctlInDir(t, subDir, "-C", ".", "run", "action", "--help")
		require.Equal(t, 0, exitCode, "stdout=%s stderr=%s", stdout, stderr)
		assert.NotContains(t, stdout, "parent-discovery-actions")
	})
}

func TestIntegration_ActionParentDiscovery_EmbedderMyCLI(t *testing.T) {
	t.Cleanup(func() {
		paths.SetAppName(settings.CliBinaryName)
	})
	zkeyring.MockInitWithError(zkeyring.ErrUnsupportedPlatform)
	xdgDir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdgDir)
	t.Setenv("XDG_DATA_HOME", xdgDir)
	t.Setenv("XDG_CACHE_HOME", xdgDir)

	rootDir := evalTempDir(t)
	require.NoError(t, os.MkdirAll(filepath.Join(rootDir, ".git"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(rootDir, "root-marker.txt"), []byte("embedder-root"), 0o600))
	// Both actions.yaml and mycli.yaml exist at root, but ActionDiscoveryFileNames replaces default action file names.
	require.NoError(t, os.WriteFile(filepath.Join(rootDir, "actions.yaml"), []byte(parentDiscoverySubdirSolutionYAML), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(rootDir, "mycli.yaml"), []byte(parentDiscoverySubdirSolutionYAML), 0o600))
	require.NoError(t, os.MkdirAll(filepath.Join(rootDir, ".mycli"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(rootDir, ".mycli", "deploy.yaml"), []byte(parentDiscoveryActionsYAML), 0o600))

	subDir := filepath.Join(rootDir, "services", "billing")
	require.NoError(t, os.MkdirAll(subDir, 0o750))
	t.Chdir(subDir)

	runEmbedder := func(args ...string) (string, string, error) {
		ioStreams, stdout, stderr := terminal.NewTestIOStreams()
		cmd, cleanup := scafctl.Root(&scafctl.RootOptions{
			IOStreams:                ioStreams,
			BinaryName:               "mycli",
			ConfigPath:               filepath.Join(xdgDir, "missing.yaml"),
			SecretStore:              secrets.NewMockStore(),
			ActionDiscoveryFileNames: []string{"deploy.yaml"},
		})
		defer cleanup()
		cmd.SetArgs(args)
		err := cmd.Execute()
		return stdout.String(), stderr.String(), err
	}

	stdout, stderr, err := runEmbedder("run", "action", "verify", "--verbose", "-o", "json")
	require.NoError(t, err, "stdout=%s stderr=%s", stdout, stderr)
	written := readActionOutputFile(t, rootDir)
	assert.Equal(t, rootDir+"|"+rootDir+"|embedder-root", string(written))
	assert.Contains(t, stderr, "Using "+filepath.Join(rootDir, ".mycli", "deploy.yaml")+" (project root: "+rootDir+")")

	// Explicit --cwd disables parent walk-up for the embedder CLI as well.
	_, _, err = runEmbedder("--cwd", subDir, "run", "action", "verify")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no solution path provided")
}
