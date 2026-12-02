// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package integration

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegration_DryRun_NestedSolutions(t *testing.T) {
	t.Parallel()

	projectRoot := findProjectRoot()

	t.Run("functional suite passes for nested dry-run fixtures", func(t *testing.T) {
		t.Parallel()
		suitePath := filepath.Join(projectRoot, "tests/integration/solutions/dryrun-nested/solution.yaml")
		stdout, stderr, exitCode := runScafctlLong(t,
			"test", "functional", "-f", suitePath,
		)
		require.Equalf(t, 0, exitCode, "functional suite failed:\nstdout: %s\nstderr: %s", stdout, stderr)
	})

	t.Run("multi-level dry-run renders indented human output and JSON without executing child actions", func(t *testing.T) {
		t.Parallel()
		workDir := t.TempDir()
		suitePath := filepath.Join(projectRoot, "tests/integration/solutions/dryrun-nested/solution.yaml")

		tableOut, tableErr, tableCode := runScafctlInDir(t, workDir,
			"run", "solution", "-f", suitePath, "--dry-run", "-r", "targetEnv=production",
		)
		require.Equalf(t, 0, tableCode, "human dry-run failed: %s", tableErr)
		assert.Contains(t, tableOut, "  What if: [deployComponent]")
		assert.Contains(t, tableOut, "    What if: [prepareConfig]")
		assert.Contains(t, tableOut, "    What if: [deployGrandchild]")
		assert.Contains(t, tableOut, "      What if: [finalizeLeaf]")

		// Confirm zero files were written to workDir by child or grandchild file actions.
		assert.NoFileExists(t, filepath.Join(workDir, "rendered", "child-config.txt"))
		assert.NoFileExists(t, filepath.Join(workDir, "rendered", "grandchild-leaf.txt"))

		jsonOut, jsonErr, jsonCode := runScafctlInDir(t, workDir,
			"run", "solution", "-f", suitePath, "--dry-run", "-o", "json", "--verbose", "-r", "targetEnv=production",
		)
		require.Equalf(t, 0, jsonCode, "json dry-run failed: %s", jsonErr)

		var report map[string]any
		require.NoError(t, json.Unmarshal([]byte(jsonOut), &report))
		assert.Equal(t, true, report["dryRun"])
		assert.Equal(t, float64(1), report["totalActions"])

		plan, ok := report["actionPlan"].([]any)
		require.True(t, ok)
		require.Len(t, plan, 1)

		parentAct := plan[0].(map[string]any)
		assert.Equal(t, "deployComponent", parentAct["name"])
		children, ok := parentAct["children"].([]any)
		require.True(t, ok)
		require.Len(t, children, 2, "explicit child action must stay excluded on bare invocation")

		prepAct := children[0].(map[string]any)
		assert.Equal(t, "prepareConfig", prepAct["name"])
		prepInputs, ok := prepAct["materializedInputs"].(map[string]any)
		require.True(t, ok)
		assert.Equal(t, "reusable-workflow-header:production", prepInputs["content"])

		grandAct := children[1].(map[string]any)
		assert.Equal(t, "deployGrandchild", grandAct["name"])
		grandChildren, ok := grandAct["children"].([]any)
		require.True(t, ok)
		require.Len(t, grandChildren, 1)
		assert.Equal(t, "finalizeLeaf", grandChildren[0].(map[string]any)["name"])
	})

	t.Run("catalog bundled child dry-run extracts bundle, plans targeted explicit action, and cleans temp dirs", func(t *testing.T) {
		t.Parallel()
		catalogHome := t.TempDir()
		buildTmp := t.TempDir()

		childSrcDir := filepath.Join(t.TempDir(), "catalog-child-src")
		require.NoError(t, os.MkdirAll(filepath.Join(childSrcDir, "templates"), 0o750))
		require.NoError(t, os.MkdirAll(filepath.Join(childSrcDir, "grand"), 0o750))
		require.NoError(t, os.WriteFile(
			filepath.Join(childSrcDir, "templates", "deploy.tmpl"),
			[]byte("deploy-template-v1"),
			0o600,
		))

		grandYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: bundled-dryrun-grandchild
  version: 1.0.0
spec:
  resolvers:
    callerCwd:
      type: string
      resolve:
        with:
          - provider: cel
            inputs:
              expression: "__cwd"
  workflow:
    actions:
      grandLeaf:
        provider: file
        inputs:
          operation: write
          path: "out/grand-leaf.txt"
          content:
            rslvr: callerCwd
`
		require.NoError(t, os.WriteFile(filepath.Join(childSrcDir, "grand", "grandchild.yaml"), []byte(grandYAML), 0o600))

		childYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: bundled-dryrun-child
  version: 1.0.0
spec:
  resolvers:
    tmpl:
      type: string
      resolve:
        with:
          - provider: file
            inputs:
              operation: read
              path: "templates/deploy.tmpl"
      transform:
        with:
          - provider: cel
            inputs:
              expression: "__self.content"
  workflow:
    actions:
      defaultStep:
        provider: message
        inputs:
          message: "default-step"
      explicitDeploy:
        explicit: true
        provider: file
        inputs:
          operation: write
          path: "out/deployed.txt"
          content:
            rslvr: tmpl
      explicitChain:
        explicit: true
        dependsOn: [explicitDeploy]
        provider: solution
        inputs:
          source: "./grand/grandchild.yaml"
`
		require.NoError(t, os.WriteFile(filepath.Join(childSrcDir, "solution.yaml"), []byte(childYAML), 0o600))

		_, buildStderr, buildCode := runScafctlWithEnvInDir(t, childSrcDir, isolatedSubprocessEnv(t, catalogHome, buildTmp),
			"build", "solution", "-f", "solution.yaml", "--version", "1.0.0", "--force", "--skip-tests", "--no-cache",
		)
		require.Equalf(t, 0, buildCode, "building catalog child failed: %s", buildStderr)
		require.NoError(t, os.RemoveAll(childSrcDir))

		parentDir := t.TempDir()
		parentYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: catalog-dryrun-parent
  version: 1.0.0
spec:
  workflow:
    actions:
      runBundled:
        provider: solution
        inputs:
          source: "bundled-dryrun-child@1.0.0"
          actions:
            - explicitChain
`
		parentPath := filepath.Join(parentDir, "parent.yaml")
		require.NoError(t, os.WriteFile(parentPath, []byte(parentYAML), 0o600))

		runTmp := t.TempDir()
		workDir := t.TempDir()
		stdout, stderr, exitCode := runScafctlWithEnvInDir(t, workDir, isolatedSubprocessEnv(t, catalogHome, runTmp),
			"run", "solution", "-f", parentPath, "--dry-run", "-o", "json", "--verbose",
		)
		require.Equalf(t, 0, exitCode, "catalog child dry-run failed: %s", stderr)
		assert.NoFileExists(t, filepath.Join(workDir, "out", "deployed.txt"))
		assert.NoFileExists(t, filepath.Join(workDir, "out", "grand-leaf.txt"))
		assertNoLeakedBundleTempDirs(t, runTmp)

		var report map[string]any
		require.NoError(t, json.Unmarshal([]byte(stdout), &report))
		plan := report["actionPlan"].([]any)
		require.Len(t, plan, 1)
		children := plan[0].(map[string]any)["children"].([]any)
		require.Len(t, children, 2)
		childAct := children[0].(map[string]any)
		assert.Equal(t, "explicitDeploy", childAct["name"])
		assert.Equal(t, "deploy-template-v1", childAct["materializedInputs"].(map[string]any)["content"])

		chainAct := children[1].(map[string]any)
		assert.Equal(t, "explicitChain", chainAct["name"])
		grandChildren := chainAct["children"].([]any)
		require.Len(t, grandChildren, 1)
		grandLeaf := grandChildren[0].(map[string]any)
		assert.Equal(t, "grandLeaf", grandLeaf["name"])
		evalWorkDir, _ := filepath.EvalSymlinks(workDir)
		gotCwd, _ := grandLeaf["materializedInputs"].(map[string]any)["content"].(string)
		evalGotCwd, _ := filepath.EvalSymlinks(gotCwd)
		assert.Equal(t, evalWorkDir, evalGotCwd, "3rd-level bundled grandchild __cwd must match caller workDir")
	})

	t.Run("propagateErrors false reports load error on entry while propagateErrors true fails dry-run", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()

		tolerantPath := filepath.Join(dir, "tolerant.yaml")
		tolerantYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: dryrun-tolerant
  version: 1.0.0
spec:
  workflow:
    actions:
      missingSub:
        provider: solution
        inputs:
          source: "./missing-child.yaml"
          propagateErrors: false
`
		require.NoError(t, os.WriteFile(tolerantPath, []byte(tolerantYAML), 0o600))

		stdout, stderr, code := runScafctlInDir(t, dir, "run", "solution", "-f", tolerantPath, "--dry-run")
		require.Equalf(t, 0, code, "tolerant dry-run should succeed: %s", stderr)
		assert.Contains(t, stdout, "[missingSub]")
		assert.Contains(t, stdout, "failed to load")
		assert.Contains(t, stdout, "Warnings:")

		strictPath := filepath.Join(dir, "strict.yaml")
		strictYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: dryrun-strict
  version: 1.0.0
spec:
  workflow:
    actions:
      missingSub:
        provider: solution
        inputs:
          source: "./missing-child.yaml"
          propagateErrors: true
`
		require.NoError(t, os.WriteFile(strictPath, []byte(strictYAML), 0o600))

		_, strictErr, strictCode := runScafctlInDir(t, dir, "run", "solution", "-f", strictPath, "--dry-run")
		assert.NotEqual(t, 0, strictCode)
		assert.Contains(t, strictErr, "failed to load")
	})
}
