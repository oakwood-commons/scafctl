// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package integration

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/cmd/scafctl"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/solution/bundler"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	intValidSolutionYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: main-solution
  version: 1.0.0
  description: Primary publishable solution
spec:
  resolvers:
    appEnv:
      description: Target environment
      type: string
      resolve:
        with:
          - provider: parameter
            inputs:
              key: appEnv
              default: prod
  workflow:
    actions:
      deploy:
        description: Deploy primary solution
        provider: message
        inputs:
          message:
            expr: '"solution:" + _.appEnv'
  testing:
    cases:
      check-render:
        description: Render primary solution
        command: [render, solution]
        assertions:
          - expression: __exitCode == 0
`

	intValidActionsYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: repo-tasks
  version: 1.0.0
  description: Repository automation tasks
spec:
  resolvers:
    taskTarget:
      description: Task target parameter
      type: string
      resolve:
        with:
          - provider: parameter
            inputs:
              key: taskTarget
              default: ci
  workflow:
    actions:
      verify:
        description: Run verification task
        provider: message
        inputs:
          message:
            expr: '"actions:" + _.taskTarget'
  testing:
    cases:
      check-tasks:
        description: Validate task file
        command: [validate]
        assertions:
          - expression: __exitCode == 0
`

	intUnrelatedActionsYAML = `apiVersion: example.io/v1
kind: Pipeline
metadata:
  name: foreign-tool
spec:
  workflow:
    steps:
      - run: make test
`
)

func setupDiscoveryRepo(t *testing.T, files map[string]string) (rootDir, subDir string) {
	t.Helper()
	raw := t.TempDir()
	resolved, err := filepath.EvalSymlinks(raw)
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Join(resolved, ".git"), 0o750))
	sub := filepath.Join(resolved, "pkg", "sub")
	require.NoError(t, os.MkdirAll(sub, 0o750))
	for rel, content := range files {
		full := filepath.Join(resolved, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o750))
		require.NoError(t, os.WriteFile(full, []byte(content), 0o600))
	}
	return resolved, sub
}

func readRepoFile(t *testing.T, dir, relPath string) string {
	t.Helper()
	root, err := os.OpenRoot(dir)
	require.NoError(t, err)
	defer func() { _ = root.Close() }()
	data, err := root.ReadFile(relPath)
	require.NoError(t, err)
	return string(data)
}

func TestIntegration_ActionsDiscovery_AuthoringParentWalk(t *testing.T) {
	t.Parallel()

	t.Run("actions.yaml only works from root and subdirectory", func(t *testing.T) {
		t.Parallel()
		rootDir, subDir := setupDiscoveryRepo(t, map[string]string{
			"actions.yaml": intValidActionsYAML,
		})

		for _, tc := range []struct {
			label    string
			dir      string
			wantUsed string
		}{
			{label: "root", dir: rootDir, wantUsed: "Using actions.yaml"},
			{label: "subdir", dir: subDir, wantUsed: "Using ../../actions.yaml"},
		} {
			t.Run(tc.label, func(t *testing.T) {
				for _, args := range [][]string{
					{"validate"},
					{"validate", "solution"},
					{"render"},
					{"render", "solution"},
					{"render", "--effective", "-o", "yaml"},
					{"test", "list"},
					{"test", "init"},
					{"test"},
					{"plugins", "install", "--dry-run"},
					{"get", "schema"},
				} {
					stdout, stderr, code := runScafctlInDir(t, tc.dir, args...)
					require.Equalf(t, 0, code, "args=%v stdout=%s stderr=%s", args, stdout, stderr)
					assert.Containsf(t, stderr, tc.wantUsed, "args=%v", args)
					assert.NotContainsf(t, stdout, tc.wantUsed, "args=%v must keep Using notice off stdout", args)
				}

				// -o json keeps stdout clean JSON while writing notice to stderr
				stdoutJSON, stderrJSON, codeJSON := runScafctlInDir(t, tc.dir, "validate", "-o", "json")
				require.Equal(t, 0, codeJSON)
				var parsed map[string]any
				require.NoError(t, json.Unmarshal([]byte(stdoutJSON), &parsed), "stdout must be valid JSON: %s", stdoutJSON)
				assert.Contains(t, stderrJSON, tc.wantUsed)

				// --quiet suppresses stderr notice
				_, stderrQuiet, codeQuiet := runScafctlInDir(t, tc.dir, "--quiet", "validate", "-o", "json")
				require.Equal(t, 0, codeQuiet)
				assert.Empty(t, stderrQuiet)
			})
		}

		// --cwd turns off parent search
		_, stderrCwd, codeCwd := runScafctlInDir(t, rootDir, "--cwd", subDir, "validate")
		assert.NotEqual(t, 0, codeCwd)
		assert.Contains(t, stderrCwd, "no solution")
	})

	t.Run("solution.yaml only works from root and subdirectory", func(t *testing.T) {
		t.Parallel()
		rootDir, subDir := setupDiscoveryRepo(t, map[string]string{
			"solution.yaml": intValidSolutionYAML,
		})

		stdoutRoot, stderrRoot, codeRoot := runScafctlInDir(t, rootDir, "validate", "-o", "json")
		require.Equal(t, 0, codeRoot)
		var parsedRoot map[string]any
		require.NoError(t, json.Unmarshal([]byte(stdoutRoot), &parsedRoot))
		assert.Empty(t, stderrRoot, "single solution.yaml in cwd emits no fallback notice")

		stdoutSub, stderrSub, codeSub := runScafctlInDir(t, subDir, "validate", "-o", "json")
		require.Equal(t, 0, codeSub)
		var parsedSub map[string]any
		require.NoError(t, json.Unmarshal([]byte(stdoutSub), &parsedSub))
		assert.Contains(t, stderrSub, "Using ../../solution.yaml")
	})

	t.Run("both solution.yaml and actions.yaml pick solution.yaml with stderr hint and no ambiguity", func(t *testing.T) {
		t.Parallel()
		rootDir, subDir := setupDiscoveryRepo(t, map[string]string{
			"solution.yaml": intValidSolutionYAML,
			"actions.yaml":  intValidActionsYAML,
		})

		for _, tc := range []struct {
			label    string
			dir      string
			wantHint string
		}{
			{label: "root", dir: rootDir, wantHint: "Also found actions.yaml; use -f actions.yaml to target it."},
			{label: "subdir", dir: subDir, wantHint: "Also found ../../actions.yaml; use -f ../../actions.yaml to target it."},
		} {
			t.Run(tc.label, func(t *testing.T) {
				stdoutVal, stderrVal, codeVal := runScafctlInDir(t, tc.dir, "validate", "-o", "json")
				require.Equal(t, 0, codeVal, "stderr=%s", stderrVal)
				var valMap map[string]any
				require.NoError(t, json.Unmarshal([]byte(stdoutVal), &valMap))
				assert.Contains(t, stderrVal, tc.wantHint)
				assert.NotContains(t, stderrVal, "multiple solution files found")

				stdoutRen, stderrRen, codeRen := runScafctlInDir(t, tc.dir, "render")
				require.Equal(t, 0, codeRen, "stderr=%s", stderrRen)
				assert.Contains(t, stdoutRen, "solution:prod")
				assert.NotContains(t, stdoutRen, "actions:ci")
				assert.Contains(t, stderrRen, tc.wantHint)

				stdoutSchema, stderrSchema, codeSchema := runScafctlInDir(t, tc.dir, "get", "schema", "-o", "json")
				require.Equal(t, 0, codeSchema, "stderr=%s", stderrSchema)
				assert.Contains(t, stdoutSchema, "appEnv")
				assert.NotContains(t, stdoutSchema, "taskTarget")
				assert.Contains(t, stderrSchema, tc.wantHint)

				// --quiet suppresses hint on both validate and render
				stdoutValQ, stderrValQ, codeValQ := runScafctlInDir(t, tc.dir, "--quiet", "validate", "-o", "json")
				require.Equal(t, 0, codeValQ)
				var valMapQ map[string]any
				require.NoError(t, json.Unmarshal([]byte(stdoutValQ), &valMapQ))
				assert.Empty(t, stderrValQ)

				_, stderrQ, codeQ := runScafctlInDir(t, tc.dir, "--quiet", "render")
				require.Equal(t, 0, codeQ)
				assert.Empty(t, stderrQ)
			})
		}

		// get schema --action keeps action-first search and walks parent directories
		for _, dir := range []string{rootDir, subDir} {
			stdoutActSchema, _, codeActSchema := runScafctlInDir(t, dir, "get", "schema", "--action", "verify", "-o", "json")
			require.Equal(t, 0, codeActSchema)
			assert.Contains(t, stdoutActSchema, "taskTarget")
		}
	})

	t.Run("get schema positional directory target formats notice relative to caller cwd", func(t *testing.T) {
		t.Parallel()
		rootDir, _ := setupDiscoveryRepo(t, map[string]string{
			"nested/actions.yaml": intValidActionsYAML,
		})
		stdout, stderr, code := runScafctlInDir(t, rootDir, "get", "schema", "./nested", "-o", "json")
		require.Equal(t, 0, code, "stderr=%s", stderr)
		assert.Contains(t, stdout, "taskTarget")
		assert.Contains(t, stderr, "Using nested/actions.yaml")
	})

	t.Run("neither file fails from root and subdirectory", func(t *testing.T) {
		t.Parallel()
		rootDir, subDir := setupDiscoveryRepo(t, nil)
		for _, dir := range []string{rootDir, subDir} {
			for _, args := range [][]string{
				{"validate"},
				{"render"},
				{"test", "list"},
				{"get", "schema", "-o", "json"},
			} {
				_, stderr, code := runScafctlInDir(t, dir, args...)
				assert.NotEqualf(t, 0, code, "dir=%s args=%v", dir, args)
				assert.Containsf(t, stderr, "no solution", "dir=%s args=%v", dir, args)
			}
		}
	})
}

func TestIntegration_ActionsDiscovery_RenderRelativePathsFromSubdir(t *testing.T) {
	t.Parallel()

	const relFileActionsYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: rel-render
  version: 1.0.0
  description: Reads relative file from project root
spec:
  resolvers:
    greeting:
      description: Greeting loaded from data.txt
      type: any
      resolve:
        with:
          - provider: file
            inputs:
              operation: read
              path: data.txt
  workflow:
    actions:
      emit:
        description: Emit greeting content
        provider: message
        inputs:
          message:
            expr: "_.greeting.content"
`
	rootDir, subDir := setupDiscoveryRepo(t, map[string]string{
		"actions.yaml": relFileActionsYAML,
		"data.txt":     "hello-from-project-root",
	})

	// 1. Plain render from subdir reads root data.txt.
	stdout, stderr, code := runScafctlInDir(t, subDir, "render")
	require.Equal(t, 0, code, "stderr=%s", stderr)
	assert.Contains(t, stdout, "hello-from-project-root")
	assert.Contains(t, stderr, "Using ../../actions.yaml")

	// 2. --output-file stays relative to the caller's subdir, not project root.
	_, stderrOut, codeOut := runScafctlInDir(t, subDir, "render", "--output-file", "out.json")
	require.Equal(t, 0, codeOut, "stderr=%s", stderrOut)
	assert.Contains(t, readRepoFile(t, subDir, "out.json"), "hello-from-project-root", "--output-file must be written in caller subdir")
	assert.NoFileExists(t, filepath.Join(rootDir, "out.json"), "--output-file must not land in project root")

	// 3. --snapshot --snapshot-file stays relative to caller's subdir.
	_, stderrSnap, codeSnap := runScafctlInDir(t, subDir, "render", "--snapshot", "--snapshot-file", "snap.json")
	require.Equal(t, 0, codeSnap, "stderr=%s", stderrSnap)
	assert.Contains(t, readRepoFile(t, subDir, "snap.json"), "hello-from-project-root")
}

func TestIntegration_ActionsDiscovery_CurrentDirOnlyAndMutatingCommands(t *testing.T) {
	t.Parallel()

	const fixableActionsYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: fixable-tasks
  version: 1.0.0
  description: Tasks with hyphenated resolver
spec:
  resolvers:
    my-env:
      description: Target environment
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: dev
  workflow:
    actions:
      show:
        description: Print env
        provider: message
        inputs:
          message:
            rslvr: my-env
`

	t.Run("actions.yaml in cwd works for validate --fix, refactor rename, get solution ., lock update, and doctor", func(t *testing.T) {
		t.Parallel()
		rootDir, subDir := setupDiscoveryRepo(t, map[string]string{
			"actions.yaml": fixableActionsYAML,
		})

		// From subdir, mutating/cwd-only commands MUST fail and NEVER modify ../actions.yaml.
		_, _, fixSubCode := runScafctlInDir(t, subDir, "validate", "--fix")
		assert.NotEqual(t, 0, fixSubCode)
		_, _, renSubCode := runScafctlInDir(t, subDir, "refactor", "rename", "resolver", "my-env", "targetEnv")
		assert.NotEqual(t, 0, renSubCode)
		_, _, getSubCode := runScafctlInDir(t, subDir, "get", "solution", ".", "-o", "json")
		assert.NotEqual(t, 0, getSubCode)
		_, lockSubErr, lockSubCode := runScafctlInDir(t, subDir, "lock", "update", "--dry-run")
		assert.NotEqual(t, 0, lockSubCode)
		assert.Contains(t, lockSubErr, "no solution")

		assert.Contains(t, readRepoFile(t, rootDir, "actions.yaml"), "my-env:", "parent actions.yaml must remain untouched")

		// In rootDir: validate --fix updates actions.yaml.
		_, stderrFix, codeFix := runScafctlInDir(t, rootDir, "validate", "--fix")
		require.Equal(t, 0, codeFix, "stderr=%s", stderrFix)
		assert.Contains(t, stderrFix, "Using actions.yaml")
		assert.Contains(t, readRepoFile(t, rootDir, "actions.yaml"), "myEnv:")

		// In rootDir: refactor rename updates actions.yaml.
		_, stderrRen, codeRen := runScafctlInDir(t, rootDir, "refactor", "rename", "resolver", "myEnv", "targetEnv")
		require.Equal(t, 0, codeRen, "stderr=%s", stderrRen)
		assert.Contains(t, stderrRen, "Using actions.yaml")
		assert.Contains(t, readRepoFile(t, rootDir, "actions.yaml"), "targetEnv:")

		// In rootDir: get solution . inspects actions.yaml.
		stdoutGet, stderrGet, codeGet := runScafctlInDir(t, rootDir, "get", "solution", ".", "-o", "json")
		require.Equal(t, 0, codeGet, "stderr=%s", stderrGet)
		assert.Contains(t, stdoutGet, "fixable-tasks")
		assert.Contains(t, stderrGet, "Using actions.yaml")

		// Add empty lock file and verify lock update --dry-run and doctor --offline work on actions.yaml.
		require.NoError(t, bundler.WriteLockFile(filepath.Join(rootDir, bundler.DefaultLockFileName), &bundler.LockFile{
			Version: bundler.LockFileVersion,
		}))
		_, stderrLock, codeLock := runScafctlInDir(t, rootDir, "lock", "update", "--dry-run")
		require.Equal(t, 0, codeLock, "stderr=%s", stderrLock)
		assert.Contains(t, stderrLock, "Using actions.yaml")

		stdoutDoc, _, codeDoc := runScafctlInDir(t, rootDir, "doctor", "--offline", "-o", "json")
		require.Equal(t, 0, codeDoc)
		assert.Contains(t, stdoutDoc, "consistent with actions.yaml")
	})

	t.Run("with both files present validate --fix and refactor rename edit solution.yaml without ambiguity", func(t *testing.T) {
		t.Parallel()
		rootDir, _ := setupDiscoveryRepo(t, map[string]string{
			"solution.yaml": fixableActionsYAML,
			"actions.yaml":  intValidActionsYAML,
		})

		_, stderrFix, codeFix := runScafctlInDir(t, rootDir, "validate", "--fix")
		require.Equal(t, 0, codeFix, "stderr=%s", stderrFix)
		assert.Contains(t, stderrFix, "Also found actions.yaml; use -f actions.yaml to target it.")

		assert.Contains(t, readRepoFile(t, rootDir, "solution.yaml"), "myEnv:")

		_, stderrRen, codeRen := runScafctlInDir(t, rootDir, "refactor", "rename", "resolver", "myEnv", "renamedEnv")
		require.Equal(t, 0, codeRen, "stderr=%s", stderrRen)
		assert.Contains(t, stderrRen, "Also found actions.yaml; use -f actions.yaml to target it.")

		assert.Contains(t, readRepoFile(t, rootDir, "solution.yaml"), "renamedEnv:")
		assert.Equal(t, intValidActionsYAML, readRepoFile(t, rootDir, "actions.yaml"))
	})
}

func TestIntegration_ActionsDiscovery_PluginsInstallParentLockAndRunPackageIsolation(t *testing.T) {
	t.Parallel()

	t.Run("plugins install reads solution.lock next to actions.yaml in parent directory", func(t *testing.T) {
		t.Parallel()
		const pluginActionsYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: plugin-tasks
  version: 1.0.0
  description: Declares external plugin
bundle:
  plugins:
    - name: custom-ext
      kind: provider
      version: "^1.0.0"
spec: {}
`
		rootDir, subDir := setupDiscoveryRepo(t, map[string]string{
			"actions.yaml":  pluginActionsYAML,
			"solution.lock": "version: [\n",
		})

		// Corrupt lock file next to parent actions.yaml must be detected from subdir.
		_, stderrCorrupt, codeCorrupt := runScafctlInDir(t, subDir, "plugins", "install", "--dry-run")
		assert.NotEqual(t, 0, codeCorrupt)
		assert.Contains(t, stderrCorrupt, "failed to load lock file")

		// Valid lock file next to parent actions.yaml succeeds in dry-run from subdir.
		require.NoError(t, bundler.WriteLockFile(filepath.Join(rootDir, "solution.lock"), &bundler.LockFile{
			Version: bundler.LockFileVersion,
			Plugins: []bundler.LockPlugin{{
				Name:       "custom-ext",
				Kind:       "provider",
				Version:    "1.2.3",
				Constraint: "^1.0.0",
			}},
		}))
		stdoutOK, stderrOK, codeOK := runScafctlInDir(t, subDir, "plugins", "install", "--dry-run", "-o", "json")
		require.Equal(t, 0, codeOK, "stderr=%s", stderrOK)
		assert.Contains(t, stdoutOK, "custom-ext")
		assert.Contains(t, stderrOK, "Using ../../actions.yaml")
	})

	t.Run("run solution and package solution never pick up actions.yaml automatically", func(t *testing.T) {
		t.Parallel()
		onlyActDir, _ := setupDiscoveryRepo(t, map[string]string{
			"actions.yaml": intValidActionsYAML,
		})

		_, stderrRun, codeRun := runScafctlInDir(t, onlyActDir, "run", "solution")
		assert.NotEqual(t, 0, codeRun)
		assert.Contains(t, stderrRun, "no solution")

		_, stderrPkg, codePkg := runScafctlInDir(t, onlyActDir, "package", "solution", "--dry-run")
		assert.NotEqual(t, 0, codePkg)
		assert.Contains(t, stderrPkg, "no solution")

		bothDir, _ := setupDiscoveryRepo(t, map[string]string{
			"solution.yaml": intValidSolutionYAML,
			"actions.yaml":  intValidActionsYAML,
		})
		_, stderrPkgBoth, codePkgBoth := runScafctlInDir(t, bothDir, "package", "solution", "--dry-run")
		require.Equal(t, 0, codePkgBoth, "stderr=%s", stderrPkgBoth)
	})
}

func TestIntegration_ActionsDiscovery_SkipUnrelatedFilesAndHeaders(t *testing.T) {
	t.Parallel()

	t.Run("unrelated actions.yaml beside solution.yaml lets run action use solution.yaml and names skipped file on missing action", func(t *testing.T) {
		t.Parallel()
		rootDir, _ := setupDiscoveryRepo(t, map[string]string{
			"solution.yaml": intValidSolutionYAML,
			"actions.yaml":  intUnrelatedActionsYAML,
		})

		// run action deploy succeeds using solution.yaml.
		stdoutRun, stderrRun, codeRun := runScafctlInDir(t, rootDir, "run", "action", "deploy", "-o", "json")
		require.Equal(t, 0, codeRun, "stderr=%s", stderrRun)
		assert.Contains(t, stdoutRun, "solution:prod")

		// run action missing fails and names skipped actions.yaml.
		_, stderrMiss, codeMiss := runScafctlInDir(t, rootDir, "run", "action", "nonexistent")
		assert.NotEqual(t, 0, codeMiss)
		assert.Contains(t, stderrMiss, "skipped actions.yaml (not a scafctl file)")

		// validate uses solution.yaml and does not mention unrelated actions.yaml as alternate.
		_, stderrVal, codeVal := runScafctlInDir(t, rootDir, "validate")
		require.Equal(t, 0, codeVal)
		assert.NotContains(t, stderrVal, "Also found actions.yaml")
	})

	t.Run("only unrelated actions.yaml reports no solution found and names skipped file while -f still checks it", func(t *testing.T) {
		t.Parallel()
		rootDir, _ := setupDiscoveryRepo(t, map[string]string{
			"actions.yaml": intUnrelatedActionsYAML,
		})

		for _, args := range [][]string{
			{"validate"},
			{"render"},
			{"test"},
			{"plugins", "install"},
			{"get", "schema"},
			{"run", "action", "deploy"},
		} {
			_, stderr, code := runScafctlInDir(t, rootDir, args...)
			assert.NotEqualf(t, 0, code, "args=%v", args)
			assert.Containsf(t, stderr, "skipped actions.yaml (not a scafctl file)", "args=%v stderr=%s", args, stderr)
		}

		// Explicit -f always uses the file and reports validation errors.
		_, stderrExplicit, codeExplicit := runScafctlInDir(t, rootDir, "validate", "-f", "actions.yaml")
		assert.Equal(t, exitcode.ValidationFailed, codeExplicit, "stderr=%s", stderrExplicit)
	})

	t.Run("mistyped scafctl actions.yaml headers report real validation errors", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name    string
			content string
		}{
			{
				name:    "scafctl.io/v2",
				content: "apiVersion: scafctl.io/v2\nkind: Solution\nmetadata:\n  name: bad-ver\n  version: 1.0.0\nspec: {}\n",
			},
			{
				name:    "scafctl/v1",
				content: "apiVersion: scafctl/v1\nkind: Solution\nmetadata:\n  name: bad-group\n  version: 1.0.0\nspec: {}\n",
			},
			{
				name:    "kind Workflow without apiVersion",
				content: "kind: Workflow\nmetadata:\n  name: bad-kind\n  version: 1.0.0\nspec:\n  workflow:\n    actions:\n      a:\n        provider: message\n        inputs:\n          message: hi\n",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				dir, _ := setupDiscoveryRepo(t, map[string]string{"actions.yaml": tc.content})
				stdout, stderr, code := runScafctlInDir(t, dir, "validate")
				assert.Equal(t, exitcode.ValidationFailed, code, "stdout=%s stderr=%s", stdout, stderr)
				assert.NotContains(t, stderr, "skipped actions.yaml")
			})
		}
	})

	t.Run("headerless actions.yaml with metadata and compose still runs", func(t *testing.T) {
		t.Parallel()
		dir, _ := setupDiscoveryRepo(t, map[string]string{
			"actions.yaml": "metadata:\n  name: composed-tasks\n  version: 1.0.0\ncompose:\n  - ./tasks-part.yaml\n",
			"tasks-part.yaml": `spec:
  workflow:
    actions:
      hello:
        description: Say hello from composed part
        provider: message
        inputs:
          message: hello-composed
`,
		})
		stdout, stderr, code := runScafctlInDir(t, dir, "run", "action", "hello", "-o", "json")
		require.Equal(t, 0, code, "stderr=%s", stderr)
		assert.Contains(t, stdout, "hello-composed")
	})

	t.Run("validate -f . ignores unrelated actions.yaml, composed files, templates, and values.yaml while reporting bad solution.yaml", func(t *testing.T) {
		t.Parallel()
		dir, _ := setupDiscoveryRepo(t, map[string]string{
			"actions.yaml":          intUnrelatedActionsYAML,
			"composed-part.yaml":    "spec:\n  resolvers:\n    v:\n      type: string\n",
			"templates/deploy.yaml": "name: {{ .Values.name | upper }}\n",
			"values.yaml":           "replicas: 3\n",
			"sub/solution.yaml":     "apiVersion: example.io/v1\nkind: Custom\n",
		})
		stdout, stderr, code := runScafctlInDir(t, dir, "validate", "-f", ".", "-o", "json")
		assert.Equal(t, exitcode.ValidationFailed, code, "stderr=%s", stderr)
		var batch struct {
			Files []struct {
				File string `json:"file"`
			} `json:"files"`
		}
		require.NoError(t, json.Unmarshal([]byte(stdout), &batch))
		require.Len(t, batch.Files, 1)
		assert.Equal(t, "sub/solution.yaml", batch.Files[0].File)

		// Directory-wildcard glob targeting actions.yaml skips unrelated action files.
		_, stderrGlob, codeGlob := runScafctlInDir(t, dir, "validate", "-f", "**/actions.yaml")
		assert.NotEqual(t, 0, codeGlob)
		assert.Contains(t, stderrGlob, "no solution files matched")
	})
}

func TestIntegration_ActionsDiscovery_CustomActionFilesConfig(t *testing.T) {
	t.Parallel()

	cfgDir := t.TempDir()
	cfgPath := filepath.Join(cfgDir, "config.yaml")
	require.NoError(t, os.WriteFile(cfgPath, []byte("discovery:\n  actionFiles:\n    - repo-ops.yaml\n"), 0o600))

	_, subDir := setupDiscoveryRepo(t, map[string]string{
		"repo-ops.yaml": intValidActionsYAML,
		"actions.yaml":  intUnrelatedActionsYAML,
	})

	stdout, stderr, code := runScafctlInDir(t, subDir, "--config", cfgPath, "validate", "-o", "json")
	require.Equal(t, 0, code, "stderr=%s", stderr)
	assert.Contains(t, stdout, "repo-ops.yaml")
	assert.Contains(t, stderr, "Using ../../repo-ops.yaml")
}

func TestIntegration_ActionsDiscovery_EmbedderBinaryAndActionDiscoveryFileNames(t *testing.T) {
	_, subDir := setupDiscoveryRepo(t, map[string]string{
		"mycli-tasks.yaml": intValidActionsYAML,
	})

	t.Chdir(subDir)
	ioStreams, outBuf, errBuf := terminal.NewTestIOStreams()
	rootCmd, cleanup := scafctl.Root(&scafctl.RootOptions{
		BinaryName:                  "mycli",
		ActionDiscoveryFileNames:    []string{"mycli-tasks.yaml"},
		DisableOfficialCatalog:      true,
		DisableOfficialProviders:    true,
		DisableOfficialAuthHandlers: true,
		ConfigPath:                  filepath.Join(t.TempDir(), "mycli-config.yaml"),
		IOStreams:                   ioStreams,
		ExitFunc:                    func(int) {},
	})
	defer cleanup()

	rootCmd.SetArgs([]string{"render"})
	require.NoError(t, rootCmd.ExecuteContext(context.Background()))
	assert.Contains(t, outBuf.String(), "actions:ci")
	assert.Contains(t, errBuf.String(), "Using ../../mycli-tasks.yaml")

	// Unrelated custom action file names the embedder binary in the skip error.
	foreignDir, _ := setupDiscoveryRepo(t, map[string]string{
		"mycli-tasks.yaml": intUnrelatedActionsYAML,
	})
	t.Chdir(foreignDir)
	ioStreams2, _, errBuf2 := terminal.NewTestIOStreams()
	rootCmd2, cleanup2 := scafctl.Root(&scafctl.RootOptions{
		BinaryName:                  "mycli",
		ActionDiscoveryFileNames:    []string{"mycli-tasks.yaml"},
		DisableOfficialCatalog:      true,
		DisableOfficialProviders:    true,
		DisableOfficialAuthHandlers: true,
		ConfigPath:                  filepath.Join(t.TempDir(), "mycli-config2.yaml"),
		IOStreams:                   ioStreams2,
		ExitFunc:                    func(int) {},
	})
	defer cleanup2()

	rootCmd2.SetArgs([]string{"validate"})
	err := rootCmd2.ExecuteContext(context.Background())
	require.Error(t, err)
	assert.Contains(t, errBuf2.String(), "skipped mycli-tasks.yaml (not a mycli file)")
}
