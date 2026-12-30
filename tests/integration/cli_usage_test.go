// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package integration

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/cmd/scafctl"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/shellquote"
	"github.com/oakwood-commons/scafctl/pkg/solution/inspect"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const integrationRepoToolkitSolutionYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: repo-toolkit
  displayName: Repository Toolkit
  version: 1.0.0
  description: Multi-entrypoint repository automation and CI toolkit
  tags: [ci, automation]
  usage:
    synopsis: Bootstrap repositories and execute language CI workflows
    examples:
      - description: Bootstrap starter files in the current directory
        command: scafctl run solution repo-toolkit --action bootstrap
      - description: Initialize repository settings
        command: scafctl run action init-repo -s repo-toolkit -r repoName=billing-api
spec:
  resolvers:
    projectName:
      type: string
      description: Project name for generated configuration
      resolve:
        with:
          - provider: parameter
            inputs:
              key: projectName
              default: ""
    extraLabels:
      type: object
      description: Optional metadata labels
      resolve:
        with:
          - provider: parameter
            inputs:
              key: extraLabels
              default: {}
    extraTags:
      type: array
      description: Optional repository topics
      resolve:
        with:
          - provider: parameter
            inputs:
              key: extraTags
              default: []
    repoName:
      type: string
      description: Repository slug to initialize
      resolve:
        with:
          - provider: parameter
            inputs:
              key: repoName
    visibility:
      type: string
      description: Repository visibility tier
      resolve:
        with:
          - provider: parameter
            inputs:
              key: visibility
              default: private
    goVersion:
      type: string
      description: Go toolchain version for CI
      resolve:
        with:
          - provider: parameter
            inputs:
              key: goVersion
              default: "1.25"
    baseImage:
      type: string
      description: Container base image reference
      resolve:
        with:
          - provider: parameter
            inputs:
              key: baseImage
              default: registry.access.redhat.com/ubi9/ubi-minimal
    internalTrace:
      type: string
      internal: true
      description: Internal diagnostic trace token
      resolve:
        with:
          - provider: parameter
            inputs:
              key: internalTrace
              default: disabled
    repoEndpoint:
      type: string
      internal: true
      description: Computed repository API endpoint
      resolve:
        with:
          - provider: cel
            inputs:
              expression: "'https://scm.example.com/' + _.repoName + '?vis=' + _.visibility"
  workflow:
    actions:
      bootstrap:
        description: Write starter repository files
        dependsOn: [writeChecksum]
        provider: message
        inputs:
          message:
            expr: "'bootstrap:' + _.projectName"
      writeChecksum:
        description: Write internal checksum manifest
        internal: true
        provider: message
        inputs:
          message:
            expr: "string(size(_.extraLabels)) + ':' + string(size(_.extraTags))"
      init-repo:
        alias: ir
        description: Initialize repository settings and branch rules
        explicit: true
        dependsOn: [prepareStage]
        provider: message
        inputs:
          message: "init-repo-complete"
      prepareStage:
        description: Prepare internal staging workspace
        explicit: true
        internal: true
        provider: message
        inputs:
          message:
            expr: "_.repoEndpoint + ':' + _.internalTrace"
      go-ci:
        description: Run Go build, lint, and test suite
        explicit: true
        provider: message
        inputs:
          message:
            expr: "'go:' + _.goVersion"
      bake-ci-image:
        description: Build CI runner container image
        explicit: true
        provider: message
        inputs:
          message:
            expr: "'bake:' + _.baseImage"
`

func TestIntegration_GetSolutionUsage_CatalogInternalAndDrilldown(t *testing.T) {
	t.Parallel()

	env := isolatedCatalogEnv(t)
	dir := t.TempDir()
	solFile := filepath.Join(dir, "solution.yaml")
	require.NoError(t, os.WriteFile(solFile, []byte(integrationRepoToolkitSolutionYAML), 0o600))

	_, stderr, code := runScafctlWithEnv(t, env, "package", "solution", "-f", solFile, "--skip-tests")
	require.Equal(t, exitcode.Success, code, "package solution failed: %s", stderr)

	// 1. Top-level usage on catalog solution: concise, includes catalog name in Run:,
	// places EXAMPLES near top, retains required params needed by bare runs while
	// hiding optional explicit-only/internal items, and omits empty defaults.
	usageOut, stderr, code := runScafctlWithEnvInDir(t, t.TempDir(), env, "get", "solution", "repo-toolkit", "--usage")
	require.Equal(t, exitcode.Success, code, "get solution --usage failed: %s", stderr)

	lines := strings.Split(strings.TrimRight(usageOut, "\n"), "\n")
	assert.LessOrEqual(t, len(lines), 45, "top-level --usage should stay compact, got %d lines:\n%s", len(lines), usageOut)
	assert.Contains(t, usageOut, "scafctl run solution repo-toolkit")
	assert.NotContains(t, usageOut, "default: ]")
	assert.NotContains(t, usageOut, "default: map[]")
	assert.NotContains(t, usageOut, "default: []")
	assert.NotContains(t, usageOut, "writeChecksum")
	assert.NotContains(t, usageOut, "prepareStage")
	assert.NotContains(t, usageOut, "internalTrace")

	runPos := strings.Index(usageOut, "scafctl run solution repo-toolkit")
	examplesPos := strings.Index(usageOut, "Examples")
	paramsPos := strings.Index(usageOut, "Parameters")
	actionsPos := strings.Index(usageOut, "Actions")
	require.Greater(t, examplesPos, runPos)
	require.Less(t, examplesPos, paramsPos)
	require.Less(t, paramsPos, actionsPos)

	paramsSection := usageOut[paramsPos:actionsPos]
	assert.Contains(t, paramsSection, "repoName")
	assert.Contains(t, paramsSection, "required")
	assert.NotContains(t, paramsSection, "visibility")
	assert.NotContains(t, paramsSection, "goVersion")
	assert.NotContains(t, paramsSection, "baseImage")

	actionsSection := usageOut[actionsPos:]
	assert.Contains(t, actionsSection, "repoName, visibility")
	assert.Contains(t, actionsSection, "goVersion")
	assert.Contains(t, actionsSection, "baseImage")

	// Executing the advertised bare command with the required parameter shown in
	// top-level PARAMETERS succeeds and runs only the default workflow.
	bareOut, stderr, code := runScafctlWithEnvInDir(t, t.TempDir(), env, "run", "solution", "repo-toolkit", "-r", "repoName=billing-api", "-o", "json")
	require.Equal(t, exitcode.Success, code, "bare run solution with advertised required param failed: %s", stderr)
	assert.Contains(t, bareOut, `"bootstrap"`)
	assert.Contains(t, bareOut, `"writeChecksum"`)
	assert.NotContains(t, bareOut, `"init-repo"`)

	// 2. Action drill-down (-a init-repo): scopes parameters to init-repo + transitive internal deps.
	drillOut, stderr, code := runScafctlWithEnvInDir(t, t.TempDir(), env, "get", "solution", "repo-toolkit", "--usage", "-a", "init-repo")
	require.Equal(t, exitcode.Success, code, "get solution --usage -a init-repo failed: %s", stderr)
	assert.Contains(t, drillOut, "scafctl run action init-repo -s repo-toolkit")
	assert.Contains(t, drillOut, "repoName")
	assert.Contains(t, drillOut, "required")
	assert.Contains(t, drillOut, "visibility")
	assert.Contains(t, drillOut, "default: private")
	assert.NotContains(t, drillOut, "goVersion")
	assert.NotContains(t, drillOut, "baseImage")
	assert.NotContains(t, drillOut, "projectName")
	assert.NotContains(t, drillOut, "internalTrace")

	initOut, stderr, code := runScafctlWithEnvInDir(t, t.TempDir(), env, "run", "action", "init-repo", "-s", "repo-toolkit", "-r", "repoName=billing-api", "-o", "json")
	require.Equal(t, exitcode.Success, code, "advertised init-repo action command failed: %s", stderr)
	assert.Contains(t, initOut, `"init-repo"`)
	assert.Contains(t, initOut, `"prepareStage"`)

	// 2b. Action drill-down on non-explicit action (-a bootstrap): selects --action bootstrap,
	// omits repoName from Parameters, and executing the advertised command succeeds without repoName.
	bootDrillOut, stderr, code := runScafctlWithEnvInDir(t, t.TempDir(), env, "get", "solution", "repo-toolkit", "--usage", "-a", "bootstrap")
	require.Equal(t, exitcode.Success, code, "get solution --usage -a bootstrap failed: %s", stderr)
	assert.Contains(t, bootDrillOut, "scafctl run solution repo-toolkit --action bootstrap")
	bootParamsPos := strings.Index(bootDrillOut, "Parameters")
	bootActionsPos := strings.Index(bootDrillOut, "Actions")
	require.Greater(t, bootParamsPos, 0)
	require.Greater(t, bootActionsPos, bootParamsPos)
	assert.NotContains(t, bootDrillOut[bootParamsPos:bootActionsPos], "repoName")

	bootRunOut, stderr, code := runScafctlWithEnvInDir(t, t.TempDir(), env, "run", "solution", "repo-toolkit", "--action", "bootstrap", "-o", "json")
	require.Equal(t, exitcode.Success, code, "advertised --action bootstrap command failed: %s", stderr)
	assert.Contains(t, bootRunOut, `"bootstrap"`)
	assert.NotContains(t, bootRunOut, `"init-repo"`)

	// 3. --all reveals internal steps and internal parameters.
	allOut, stderr, code := runScafctlWithEnvInDir(t, t.TempDir(), env, "get", "solution", "repo-toolkit", "--usage", "--all")
	require.Equal(t, exitcode.Success, code, "get solution --usage --all failed: %s", stderr)
	assert.Contains(t, allOut, "writeChecksum (default)")
	assert.Contains(t, allOut, "prepareStage [internal]")
	assert.Contains(t, allOut, "internalTrace")
	assert.Contains(t, allOut, "default: disabled")

	// 4. Direct execution of an internal action still works; unknown action hint hides internal steps.
	runInternalOut, stderr, code := runScafctl(t, "run", "action", "prepareStage", "-f", solFile, "-r", "repoName=demo", "-o", "json")
	require.Equal(t, exitcode.Success, code, "direct run action on internal step failed: %s", stderr)
	assert.Contains(t, runInternalOut, "prepareStage")

	_, badStderr, badCode := runScafctl(t, "run", "action", "nonexistent", "-f", solFile)
	assert.Equal(t, exitcode.InvalidInput, badCode)
	assert.Contains(t, badStderr, "bootstrap")
	assert.NotContains(t, badStderr, "prepareStage")
	assert.NotContains(t, badStderr, "writeChecksum")
}

func TestIntegration_ActionInternal_ExplainAndLint(t *testing.T) {
	t.Parallel()

	// explain action surfaces the internal field via schema introspection.
	explainOut, stderr, code := runScafctl(t, "explain", "action")
	require.Equal(t, exitcode.Success, code, "explain action failed: %s", stderr)
	assert.Contains(t, explainOut, "internal")

	// lint reports internal-on-finally and unused-internal-action.
	lintYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: lint-internal-actions
  version: 1.0.0
  description: Test lint rules for internal actions
spec:
  workflow:
    actions:
      deploy:
        description: Deploy service
        provider: message
        inputs:
          message: "deploy"
      deadHelper:
        description: Unreferenced internal explicit action
        explicit: true
        internal: true
        provider: message
        inputs:
          message: "dead"
    finally:
      cleanup:
        description: Cleanup step
        internal: true
        provider: message
        inputs:
          message: "clean"
`
	dir := t.TempDir()
	solFile := filepath.Join(dir, "solution.yaml")
	require.NoError(t, os.WriteFile(solFile, []byte(lintYAML), 0o600))

	lintOut, stderr, code := runScafctl(t, "lint", "-f", solFile, "-o", "json")
	require.Equal(t, exitcode.Success, code, "lint failed: %s", stderr)

	var lintReport struct {
		Findings []struct {
			RuleName string `json:"ruleName"`
			Severity string `json:"severity"`
			Location string `json:"location"`
		} `json:"findings"`
	}
	require.NoError(t, json.Unmarshal([]byte(lintOut), &lintReport))

	rules := make(map[string]string)
	for _, f := range lintReport.Findings {
		rules[f.RuleName] = f.Location
	}
	assert.Equal(t, "workflow.actions.deadHelper", rules["unused-internal-action"])
	assert.Equal(t, "workflow.finally.cleanup", rules["internal-on-finally"])
}

func TestIntegration_GetSolutionUsage_EmbedderBinaryName(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	solFile := filepath.Join(dir, "solution.yaml")
	embedderYAML := strings.ReplaceAll(integrationRepoToolkitSolutionYAML, "scafctl ", "mycli ")
	require.NoError(t, os.WriteFile(solFile, []byte(embedderYAML), 0o600))
	emptyCfg := filepath.Join(dir, "config.yaml")
	require.NoError(t, os.WriteFile(emptyCfg, []byte("{}\n"), 0o600))

	runEmbedder := func(args ...string) string {
		streams, stdout, stderr := terminal.NewTestIOStreams()
		root, cleanup := scafctl.Root(&scafctl.RootOptions{
			BinaryName: "mycli",
			ConfigPath: emptyCfg,
			IOStreams:  streams,
			ExitFunc:   func(_ int) {},
		})
		defer cleanup()

		root.SetArgs(args)
		require.NoError(t, root.Execute(), "stderr: %s", stderr.String())
		return stdout.String()
	}

	topOut := runEmbedder("get", "solution", "-f", solFile, "--usage")
	assert.Contains(t, topOut, "mycli run solution -f")
	assert.Contains(t, topOut, "mycli run action init-repo")
	assert.NotContains(t, topOut, "scafctl")

	topJSON := runEmbedder("get", "solution", "-f", solFile, "--usage", "-o", "json")
	assert.Contains(t, topJSON, "mycli run solution -f "+solFile)
	assert.Contains(t, topJSON, "mycli run action init-repo -f "+solFile)

	drillOut := runEmbedder("get", "solution", "-f", solFile, "--usage", "-a", "ir")
	assert.Contains(t, drillOut, "mycli run action init-repo -f")
	assert.Contains(t, drillOut, "repoName")
	assert.Contains(t, drillOut, "required")
	assert.NotContains(t, drillOut, "scafctl")

	drillJSON := runEmbedder("get", "solution", "-f", solFile, "--usage", "-a", "ir", "-o", "json")
	assert.Contains(t, drillJSON, "mycli run action init-repo -f "+solFile)
}

func TestIntegration_GetSolutionUsage_PreservesQuotedSpacesInPathsAndValues(t *testing.T) {
	t.Parallel()

	spacedDir := filepath.Join(t.TempDir(), "my  project")
	require.NoError(t, os.MkdirAll(spacedDir, 0o700))
	solFile := filepath.Join(spacedDir, "solution.yaml")

	const spacedYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: spaced-demo
  version: 1.0.0
  usage:
    examples:
      - description: Custom multi-space mode
        command: scafctl run solution -r mode='dry  run'
spec:
  resolvers:
    mode:
      type: string
      example: "dry  run"
      resolve:
        with:
          - provider: parameter
            inputs:
              key: mode
              default: "fast  check"
  workflow:
    actions:
      verify:
        description: Verify in dry run mode
        when: '_.mode == "dry  run"'
        provider: message
        inputs:
          message: "VERIFIED_SPACED"
`
	require.NoError(t, os.WriteFile(solFile, []byte(spacedYAML), 0o600))

	usageOut, stderr, code := runScafctl(t, "get", "solution", "-f", solFile, "--usage")
	require.Equal(t, exitcode.Success, code, "get solution --usage failed: %s", stderr)
	assert.Contains(t, usageOut, "scafctl run solution -f")
	assert.Contains(t, usageOut, `my  project/solution.yaml"`)
	assert.Contains(t, usageOut, "scafctl run solution -r mode='dry  run'")
	assert.Contains(t, usageOut, "default: fast  check")
	assert.Contains(t, usageOut, "values: dry  run")
	assert.Contains(t, usageOut, "example: dry  run")

	usageJSON, stderr, code := runScafctl(t, "get", "solution", "-f", solFile, "--usage", "-o", "json")
	require.Equal(t, exitcode.Success, code, "get solution --usage -o json failed: %s", stderr)
	var parsedUsage inspect.UsageInfo
	require.NoError(t, json.Unmarshal([]byte(usageJSON), &parsedUsage))
	assert.Equal(t, "scafctl run solution -f "+shellquote.Quote(solFile), parsedUsage.Run)
	require.Len(t, parsedUsage.Actions, 1)
	assert.Equal(t, "scafctl run solution -f "+shellquote.Quote(solFile)+" -r "+shellquote.QuoteKeyValue("mode", "dry  run"), parsedUsage.Actions[0].Command)

	runOut, stderr, code := runScafctl(t, "run", "solution", "-f", solFile, "-r", "mode=dry  run", "-o", "json")
	require.Equal(t, exitcode.Success, code, "running solution with multi-space path and value failed: %s", stderr)
	assert.Contains(t, runOut, `"verify"`)
}
