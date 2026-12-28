// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package integration

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/oakwood-commons/scafctl/pkg/action"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/execute"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

// mergeSubprocessEnv returns a deduplicated environment slice combining base
// entries with overrides. Overridden keys are removed from base before sorted
// overrides are appended so raw cmd.Env never carries duplicate KEY= entries.
// Leading '=' drive-directory entries on Windows (such as "=C:=C:\\work") parse
// the '=' delimiter starting from index 1 so their key is preserved intact.
func mergeSubprocessEnv(base []string, overrides map[string]string, caseInsensitive bool) []string {
	filtered := make([]string, 0, len(base)+len(overrides))
	for _, kv := range base {
		key := envEntryKey(kv)
		overridden := false
		if caseInsensitive {
			for k := range overrides {
				if strings.EqualFold(key, k) {
					overridden = true
					break
				}
			}
		} else {
			_, overridden = overrides[key]
		}
		if overridden {
			continue
		}
		filtered = append(filtered, kv)
	}

	keys := make([]string, 0, len(overrides))
	for k := range overrides {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		filtered = append(filtered, k+"="+overrides[k])
	}
	return filtered
}

func envEntryKey(kv string) string {
	if strings.HasPrefix(kv, "=") && len(kv) > 1 {
		if i := strings.IndexByte(kv[1:], '='); i >= 0 {
			return kv[:i+1]
		}
		return kv
	}
	if i := strings.IndexByte(kv, '='); i >= 0 {
		return kv[:i]
	}
	return kv
}

func TestIntegration_MergeSubprocessEnv(t *testing.T) {
	t.Parallel()

	t.Run("posix exact key replacement removes duplicate entries", func(t *testing.T) {
		t.Parallel()
		base := []string{
			"PATH=/usr/bin",
			"XDG_DATA_HOME=/inherited/data",
			"xdg_data_home=/lowercase/kept",
		}
		got := mergeSubprocessEnv(base, map[string]string{
			"XDG_DATA_HOME": "/override/data",
			"EXTRA_VAR":     "1",
		}, false)

		assert.Equal(t, []string{
			"PATH=/usr/bin",
			"xdg_data_home=/lowercase/kept",
			"EXTRA_VAR=1",
			"XDG_DATA_HOME=/override/data",
		}, got)
	})

	t.Run("windows case-insensitive replacement and hidden drive-cwd preservation", func(t *testing.T) {
		t.Parallel()
		base := []string{
			"=C:=C:\\Users\\dev",
			"Path=C:\\Windows\\System32",
			"xdg_data_home=C:\\Users\\dev\\AppData\\Local",
		}
		got := mergeSubprocessEnv(base, map[string]string{
			"XDG_DATA_HOME": "D:\\Sandbox\\Data",
		}, true)

		assert.Equal(t, []string{
			"=C:=C:\\Users\\dev",
			"Path=C:\\Windows\\System32",
			"XDG_DATA_HOME=D:\\Sandbox\\Data",
		}, got)
	})
}

func TestIntegration_RepoActionsYAML_LintAndStructure(t *testing.T) {
	t.Parallel()

	root := findProjectRoot()
	actionsPath := filepath.Join(root, "actions.yaml")

	raw, err := os.ReadFile(actionsPath)
	require.NoError(t, err, "root actions.yaml must exist")

	var sol solution.Solution
	require.NoError(t, sol.UnmarshalFromBytes(raw), "root actions.yaml must unmarshal cleanly")
	require.NotNil(t, sol.Spec.Workflow, "root actions.yaml must define spec.workflow")
	assert.Nil(t, sol.State, "root actions.yaml must rely on automatic XDG fingerprint caching instead of top-level state:")
	require.NotNil(t, sol.Spec.Workflow.Env, "root actions.yaml must define shared spec.workflow.env defaults")
	assert.Equal(t, "0", sol.Spec.Workflow.Env["CGO_ENABLED"].Literal)
	assert.Equal(t, "off", sol.Spec.Workflow.Env["GOWORK"].Literal)
	assert.NotContains(t, sol.Spec.Resolvers, "missingIntegrationPlugins")
	assert.NotContains(t, sol.Spec.Resolvers, "pluginCacheDir")

	// Legacy go-task file must not coexist at the repository root.
	entries, err := os.ReadDir(root)
	require.NoError(t, err)
	for _, entry := range entries {
		lower := strings.ToLower(entry.Name())
		assert.NotEqual(t, "taskfile.yaml", lower, "legacy taskfile must not exist at repo root")
		assert.NotEqual(t, "taskfile.yml", lower, "legacy taskfile must not exist at repo root")
	}

	gitignoreBytes, err := os.ReadFile(filepath.Join(root, ".gitignore"))
	require.NoError(t, err)
	assert.Contains(t, string(gitignoreBytes), "/.scafctl/", ".gitignore must ignore local action state directory")

	// Root actions.yaml must resolve platform/git metadata declaratively rather than via GOHOSTOS shell snippets.
	assert.NotContains(t, string(raw), "GOHOSTOS", "actions.yaml must use metadata provider instead of go env GOHOSTOS shell snippets")

	// Verify official external plugins are declared in bundle.plugins with semver constraints.
	declaredPlugins := make([]string, 0, len(sol.Bundle.Plugins))
	for _, p := range sol.Bundle.Plugins {
		declaredPlugins = append(declaredPlugins, p.Name)
		assert.NotEmpty(t, p.Version, "bundle plugin %s must declare a version constraint", p.Name)
		assert.NotEqual(t, "latest", strings.ToLower(strings.TrimSpace(p.Version)), "bundle plugin %s must use a semver constraint rather than latest", p.Name)
		_, constraintErr := semver.NewConstraint(p.Version)
		assert.NoError(t, constraintErr, "bundle plugin %s version %q must be a valid semver constraint", p.Name, p.Version)
	}
	assert.ElementsMatch(t, []string{"directory", "env", "exec", "git", "metadata"}, declaredPlugins,
		"bundle.plugins must declare the official external providers used by actions.yaml")

	// Verify native provider and forEach adoption across key actions.
	require.Contains(t, sol.Spec.Workflow.Actions, "clean-dirs")
	assert.Equal(t, "directory", sol.Spec.Workflow.Actions["clean-dirs"].Provider)
	assert.NotNil(t, sol.Spec.Workflow.Actions["clean-dirs"].ForEach)

	require.Contains(t, sol.Spec.Workflow.Actions, "clean-files")
	assert.Equal(t, "file", sol.Spec.Workflow.Actions["clean-files"].Provider)
	assert.NotNil(t, sol.Spec.Workflow.Actions["clean-files"].ForEach)

	require.Contains(t, sol.Spec.Workflow.Actions, "install-tools")
	assert.Equal(t, "file", sol.Spec.Workflow.Actions["install-tools"].Provider)
	assert.NotNil(t, sol.Spec.Workflow.Actions["install-tools"].ForEach)

	require.Contains(t, sol.Spec.Workflow.Actions, "cross-compile")
	assert.NotNil(t, sol.Spec.Workflow.Actions["cross-compile"].ForEach, "cross-compile must iterate via native forEach")

	require.Contains(t, sol.Spec.Workflow.Actions, "release-local")
	assert.Contains(t, sol.Spec.Workflow.Actions["release-local"].DependsOn, "build-index-generator")
	require.Contains(t, sol.Spec.Workflow.Actions, "generate-index")
	assert.Contains(t, sol.Spec.Workflow.Actions["generate-index"].DependsOn, "build-index-generator")

	// Verify unbundled unit/race and parallel integration test actions + composite umbrella.
	require.Contains(t, sol.Spec.Workflow.Actions, "test-unit")
	testUnitCmd, ok := sol.Spec.Workflow.Actions["test-unit"].Inputs["command"].Literal.(string)
	require.True(t, ok)
	assert.Contains(t, testUnitCmd, "-coverprofile=.cache/cover/coverage.txt")
	assert.NotContains(t, testUnitCmd, "-race", "test-unit must keep coverage unstacked from -race")

	require.Contains(t, sol.Spec.Workflow.Actions, "test-race")
	testRaceCmd, ok := sol.Spec.Workflow.Actions["test-race"].Inputs["command"].Literal.(string)
	require.True(t, ok)
	assert.Contains(t, testRaceCmd, "-race")
	assert.NotContains(t, testRaceCmd, "-coverprofile", "test-race must run -race without coverage overhead")
	testRaceEnv, ok := sol.Spec.Workflow.Actions["test-race"].Inputs["env"].Literal.(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "1", testRaceEnv["CGO_ENABLED"], "test-race must override workflow.env CGO_ENABLED to 1")

	require.Contains(t, sol.Spec.Workflow.Actions, "plugins-warm")
	pluginsWarmArgs, ok := sol.Spec.Workflow.Actions["plugins-warm"].Inputs["args"].Literal.([]any)
	require.True(t, ok)
	assert.Contains(t, pluginsWarmArgs, "--if-missing", "plugins-warm must use plugins install --if-missing")

	require.Contains(t, sol.Spec.Workflow.Actions, "lint-solutions")
	lintSolArgs, ok := sol.Spec.Workflow.Actions["lint-solutions"].Inputs["args"].Literal.([]any)
	require.True(t, ok)
	assert.Equal(t, "validate", lintSolArgs[0], "lint-solutions must invoke scafctl validate")
	assert.Contains(t, lintSolArgs, "examples/solutions", "lint-solutions must validate examples/solutions via repeatable -f")
	assert.Contains(t, lintSolArgs, "--exclude", "lint-solutions must filter intentional bad fixtures via --exclude")

	for _, granularInt := range []string{"test-integration-api", "test-integration-cli", "test-functional"} {
		require.Contains(t, sol.Spec.Workflow.Actions, granularInt)
		intAct := sol.Spec.Workflow.Actions[granularInt]
		assert.False(t, intAct.Internal, "%s must be a public runnable action", granularInt)
		assert.ElementsMatch(t, []string{"build", "plugins-warm"}, intAct.DependsOn, "%s must depend only on build and plugins-warm", granularInt)
	}
	require.Contains(t, sol.Spec.Workflow.Actions, "test-integration")
	assert.Equal(t, "message", sol.Spec.Workflow.Actions["test-integration"].Provider)
	assert.ElementsMatch(
		t,
		[]string{"test-integration-api", "test-integration-cli", "test-functional", "lint-solutions"},
		sol.Spec.Workflow.Actions["test-integration"].DependsOn,
		"test-integration umbrella must run API, CLI, functional, and solution-lint suites",
	)

	// All GitHub workflow YAML files (.yml and .yaml) must parse cleanly without scalar quoting errors.
	workflowsDir := filepath.Join(root, ".github", "workflows")
	wfEntries, err := os.ReadDir(workflowsDir)
	require.NoError(t, err)
	wfCount := 0
	var testWfDoc, releaseWfDoc map[string]any
	for _, entry := range wfEntries {
		if entry.IsDir() {
			continue
		}
		ext := strings.ToLower(filepath.Ext(entry.Name()))
		if ext != ".yml" && ext != ".yaml" {
			continue
		}
		wfCount++
		wfPath := filepath.Join(workflowsDir, entry.Name())
		wfBytes, readErr := os.ReadFile(wfPath)
		require.NoError(t, readErr, "failed reading workflow %s", wfPath)
		var wfDoc map[string]any
		require.NoError(t, yaml.Unmarshal(wfBytes, &wfDoc), "workflow %s must be valid YAML", entry.Name())
		assert.NotEmpty(t, wfDoc, "workflow %s must not be empty", entry.Name())
		switch entry.Name() {
		case "test.yml":
			testWfDoc = wfDoc
		case "release.yml":
			releaseWfDoc = wfDoc
		}
	}
	require.NotZero(t, wfCount, "expected workflow YAML files in %s", workflowsDir)

	// Verify test.yml defines pull_request labeled trigger, workflow_dispatch suite selector,
	// concurrency scoping, smoke job, and label/dispatch-opt-in full matrix jobs.
	require.NotNil(t, testWfDoc, "expected .github/workflows/test.yml")
	onMap, ok := testWfDoc["on"].(map[string]any)
	require.True(t, ok, "test.yml must define an on trigger map")
	prTrigger, ok := onMap["pull_request"].(map[string]any)
	require.True(t, ok, "test.yml must define on.pull_request")
	assert.Contains(t, prTrigger["types"], "labeled", "test.yml pull_request.types must include labeled")

	wfDispatch, ok := onMap["workflow_dispatch"].(map[string]any)
	require.True(t, ok, "test.yml must define on.workflow_dispatch")
	dispatchInputs, ok := wfDispatch["inputs"].(map[string]any)
	require.True(t, ok, "test.yml workflow_dispatch must define inputs")
	suiteInput, ok := dispatchInputs["suite"].(map[string]any)
	require.True(t, ok, "test.yml workflow_dispatch.inputs must define suite")
	assert.Equal(t, "choice", suiteInput["type"])
	assert.Equal(t, "full", suiteInput["default"])
	assert.ElementsMatch(
		t,
		[]any{"full", "smoke", "lint", "unit", "race", "integration", "e2e", "cross-compile", "sdk"},
		suiteInput["options"],
		"test.yml workflow_dispatch suite options mismatch",
	)

	concurrencyMap, ok := testWfDoc["concurrency"].(map[string]any)
	require.True(t, ok, "test.yml must define concurrency")
	assert.Contains(t, concurrencyMap["group"], "inputs.suite", "test.yml concurrency.group must scope by inputs.suite on workflow_dispatch")

	testJobs, ok := testWfDoc["jobs"].(map[string]any)
	require.True(t, ok, "test.yml must define jobs")
	smokeJob, ok := testJobs["smoke"].(map[string]any)
	require.True(t, ok, "test.yml must define smoke job")
	smokeIf, ok := smokeJob["if"].(string)
	require.True(t, ok, "smoke job must gate workflow_dispatch on full or smoke")
	assert.Contains(t, smokeIf, "github.event_name != 'workflow_dispatch'")
	assert.Contains(t, smokeIf, "inputs.suite == 'smoke'")

	expectedSuites := map[string]string{
		"lint":                 "lint",
		"test-unit":            "unit",
		"test-race":            "race",
		"test-integration-api": "integration",
		"test-integration-cli": "integration",
		"test-functional":      "integration",
		"test-e2e":             "e2e",
		"cross-compile":        "cross-compile",
		"plugin-sdk-compat":    "sdk",
	}
	for jobID, suiteName := range expectedSuites {
		jobMap, exists := testJobs[jobID].(map[string]any)
		if assert.True(t, exists, "test.yml missing job %s", jobID) {
			ifExpr, hasIf := jobMap["if"].(string)
			if assert.True(t, hasIf, "test.yml job %s must define an if condition", jobID) {
				assert.Contains(t, ifExpr, "oakwood-commons")
				assert.Contains(t, ifExpr, "vars.CI_FULL == 'true'")
				assert.Contains(t, ifExpr, "'ci:full'")
				assert.Contains(t, ifExpr, "'ci:"+suiteName+"'")
				assert.Contains(t, ifExpr, "github.event_name == 'workflow_dispatch'")
				assert.Contains(t, ifExpr, "inputs.suite == '"+suiteName+"'")
			}
		}
	}

	// Verify release.yml uses the lightweight verify pre-flight gate (secret check,
	// main ancestry check, and CI push-run verification on test.yml) before release.
	require.NotNil(t, releaseWfDoc, "expected .github/workflows/release.yml")
	releaseJobs, ok := releaseWfDoc["jobs"].(map[string]any)
	require.True(t, ok)
	assert.NotContains(t, releaseJobs, "test", "release.yml must not keep the legacy serial test job")
	verifyJob, ok := releaseJobs["verify"].(map[string]any)
	require.True(t, ok, "release.yml must define verify pre-flight job")
	assert.Equal(t, "Verify Release Pre-flight", verifyJob["name"])
	verifyPerms, ok := verifyJob["permissions"].(map[string]any)
	require.True(t, ok, "release.yml verify job must declare minimal permissions")
	assert.Equal(t, map[string]any{"contents": "read", "actions": "read"}, verifyPerms)
	verifySteps, ok := verifyJob["steps"].([]any)
	require.True(t, ok, "release.yml verify job must define steps")
	var verifyRunScripts strings.Builder
	verifyEnv := map[string]any{}
	for _, rawStep := range verifySteps {
		stepMap, isMap := rawStep.(map[string]any)
		require.True(t, isMap)
		if envMap, hasEnv := stepMap["env"].(map[string]any); hasEnv {
			for k, v := range envMap {
				verifyEnv[k] = v
			}
		}
		if runScript, hasRun := stepMap["run"].(string); hasRun {
			assert.NotContains(t, runScript, "${{", "release.yml verify step %q must pass expressions via env, not shell interpolation", stepMap["name"])
			verifyRunScripts.WriteString(runScript)
			verifyRunScripts.WriteByte('\n')
		}
	}
	assert.Contains(t, verifyEnv, "SCAFCTL_SECRET_KEY", "release.yml verify job must validate SCAFCTL_SECRET_KEY via env")
	assert.Contains(t, verifyEnv, "GH_TOKEN", "release.yml verify job must pass GH_TOKEN via env")
	assert.Equal(t, "test.yml", verifyEnv["WORKFLOW_FILE"], "release.yml verify job must target test.yml")
	allVerifyRuns := verifyRunScripts.String()
	for _, requiredPreFlightMarker := range []string{
		"SCAFCTL_SECRET_KEY",
		"git merge-base --is-ancestor",
		"verify-release-ci.sh",
	} {
		assert.Contains(t, allVerifyRuns, requiredPreFlightMarker)
	}
	verifyScriptPath := filepath.Join(root, ".github", "workflows", "scripts", "verify-release-ci.sh")
	verifyScriptBytes, err := os.ReadFile(verifyScriptPath)
	require.NoError(t, err, "expected %s", verifyScriptPath)
	for _, requiredScriptMarker := range []string{
		"event=push",
		`conclusion == "success"`,
		"/jobs?filter=all&per_page=100",
		"CI_FULL=true",
	} {
		assert.Contains(t, string(verifyScriptBytes), requiredScriptMarker)
	}
	verifyTestScriptPath := filepath.Join(root, ".github", "workflows", "tests", "test-verify-release-ci.sh")
	_, err = os.Stat(verifyTestScriptPath)
	require.NoError(t, err, "expected workflow script test %s", verifyTestScriptPath)
	functionalJob, ok := testJobs["test-functional"].(map[string]any)
	require.True(t, ok, "test.yml must define test-functional job")
	functionalStepsBytes, err := json.Marshal(functionalJob["steps"])
	require.NoError(t, err)
	assert.Contains(t, string(functionalStepsBytes), "test-verify-release-ci.sh", "test.yml must execute test-verify-release-ci.sh")
	releaseCreateJob, ok := releaseJobs["release"].(map[string]any)
	require.True(t, ok, "release.yml must define release job")
	assert.Contains(t, releaseCreateJob["needs"], "verify", "release job must depend on verify")
	releaseBenchJob, ok := releaseJobs["benchmark"].(map[string]any)
	require.True(t, ok, "release.yml must define benchmark job")
	assert.Contains(t, releaseBenchJob["needs"], "release", "benchmark job must depend on release")

	// Verify fingerprint scoping invariants: only artifact-producing actions
	// declare sources/generates/fingerprint, never test-* or lint-* actions.
	// build uses scope: all so version/commit/target input changes invalidate
	// the cached binary even when Go source files are unchanged; generate-index
	// uses scope: files over README.md and dist/ archives.
	type artifactExpectation struct {
		sources []string
		scope   action.FingerprintScope
	}
	artifactExpectations := map[string]artifactExpectation{
		"build": {
			sources: []string{"actions.yaml", "go.mod", "go.sum"},
			scope:   action.FingerprintScopeAll,
		},
		"generate-index": {
			sources: []string{"actions.yaml", "scripts/go.mod", "scripts/go.sum", "go.mod", "go.sum"},
			scope:   action.FingerprintScopeFiles,
		},
	}
	for name, act := range sol.Spec.Workflow.Actions {
		require.NotNil(t, act, "action %s must not be nil", name)
		assert.True(t, act.Explicit, "action %s must set explicit: true", name)
		if exp, isArtifact := artifactExpectations[name]; isArtifact {
			assert.NotEmpty(t, act.Sources, "artifact action %s must declare sources", name)
			for _, src := range exp.sources {
				assert.Contains(t, act.Sources, src, "artifact action %s must fingerprint %s", name, src)
			}
			assert.NotEmpty(t, act.Generates, "artifact action %s must declare generates", name)
			if assert.NotNil(t, act.Fingerprint, "artifact action %s must declare fingerprint", name) {
				assert.Equal(t, exp.scope, act.Fingerprint.Scope, "artifact action %s fingerprint scope mismatch", name)
			}
		} else {
			assert.Empty(t, act.Sources, "verification/task action %s must not set sources", name)
			assert.Empty(t, act.Generates, "verification/task action %s must not set generates", name)
			assert.Nil(t, act.Fingerprint, "verification/task action %s must not set fingerprint", name)
		}
	}

	// Verify build hashes version, commit, and target platform inputs under scope: all.
	buildAct := sol.Spec.Workflow.Actions["build"]
	require.NotNil(t, buildAct)
	buildWf, err := action.FilterWorkflowActions(sol.Spec.Workflow, []string{"build"})
	require.NoError(t, err)
	buildRefs := execute.WorkflowResolverRefs(&sol, buildWf, nil, nil)
	for _, requiredRef := range []string{"buildVersion", "buildCommit", "targetGOOS", "targetGOARCH", "buildOutput"} {
		assert.Contains(t, buildRefs, requiredRef, "build inputs must depend on %s for cache invalidation", requiredRef)
	}

	// Verify test-integration-api and test-integration-cli partition integration tests
	// cleanly without omitting non-TestIntegration_ tests in tests/integration.
	apiTestAct := sol.Spec.Workflow.Actions["test-integration-api"]
	require.NotNil(t, apiTestAct)
	apiCmdRef := apiTestAct.Inputs["command"]
	require.NotNil(t, apiCmdRef)
	apiCmdStr, ok := apiCmdRef.Literal.(string)
	require.True(t, ok, "test-integration-api command must be a literal string")
	assert.Contains(t, apiCmdStr, `-run "^TestAPI_"`, "test-integration-api must anchor -run to ^TestAPI_")

	cliTestAct := sol.Spec.Workflow.Actions["test-integration-cli"]
	require.NotNil(t, cliTestAct)
	cliArgsRef := cliTestAct.Inputs["args"]
	require.NotNil(t, cliArgsRef)
	cliArgsSlice, ok := cliArgsRef.Literal.([]any)
	require.True(t, ok, "test-integration-cli args must be a literal list")
	require.NotEmpty(t, cliArgsSlice)
	cliRunPattern, ok := cliArgsSlice[len(cliArgsSlice)-1].(string)
	require.True(t, ok, "test-integration-cli last arg must be -run regex string")
	cliRe, err := regexp.Compile(cliRunPattern)
	require.NoError(t, err, "test-integration-cli -run pattern must compile under Go RE2")
	for _, tc := range []struct {
		name    string
		wantAPI bool
		wantCLI bool
	}{
		{name: "TestAPI_HealthEndpoint", wantAPI: true, wantCLI: false},
		{name: "TestIntegration_RepoActionsYAML_LintAndStructure", wantAPI: false, wantCLI: true},
		{name: "TestCLI_ColdOfflineFetchAndSetupExitCodes", wantAPI: false, wantCLI: true},
		{name: "TestPluginDependencyName_DirectAccessGuard", wantAPI: false, wantCLI: true},
		{name: "TestSnippetsMatchSchema", wantAPI: false, wantCLI: true},
		{name: "TestAPIRoutesWithoutUnderscore", wantAPI: false, wantCLI: true},
	} {
		assert.Equal(t, tc.wantAPI, strings.HasPrefix(tc.name, "TestAPI_"), "API selector mismatch for %s", tc.name)
		assert.Equal(t, tc.wantCLI, cliRe.MatchString(tc.name), "CLI selector mismatch for %s", tc.name)
	}

	// Verify .vscode/tasks.json points tasks at the workspace-bootstrapped binary
	// with a Windows .exe override (except clean, which runs via go run outside dist/
	// so removing dist/ never collides with an active dist/scafctl.exe on Windows).
	vscodeTasksBytes, err := os.ReadFile(filepath.Join(root, ".vscode", "tasks.json"))
	require.NoError(t, err)
	var vscodeConfig struct {
		Version string `json:"version"`
		Tasks   []struct {
			Label   string   `json:"label"`
			Command string   `json:"command"`
			Args    []string `json:"args"`
			Windows struct {
				Command string `json:"command"`
			} `json:"windows"`
		} `json:"tasks"`
	}
	require.NoError(t, json.Unmarshal(vscodeTasksBytes, &vscodeConfig))
	require.NotEmpty(t, vscodeConfig.Tasks)
	for _, vt := range vscodeConfig.Tasks {
		var actionName string
		if vt.Label == "clean" {
			assert.Equal(t, "go", vt.Command, "VS Code clean task must run via go outside dist/")
			assert.Empty(t, vt.Windows.Command, "VS Code clean task must not point at dist\\scafctl.exe on Windows")
			if assert.Equal(t, []string{"run", "./cmd/scafctl/scafctl.go", "run", "action", "clean"}, vt.Args) {
				actionName = vt.Args[4]
			}
		} else {
			assert.Equal(t, "${workspaceFolder}/dist/scafctl", vt.Command, "VS Code task %s must use workspace dist/scafctl", vt.Label)
			assert.Equal(t, `${workspaceFolder}\dist\scafctl.exe`, vt.Windows.Command, "VS Code task %s must set Windows scafctl.exe override", vt.Label)
			if assert.Len(t, vt.Args, 3, "VS Code task %s args must be [run action <name>]", vt.Label) {
				assert.Equal(t, "run", vt.Args[0])
				assert.Equal(t, "action", vt.Args[1])
				actionName = vt.Args[2]
			}
		}
		if actionName != "" {
			targetAct, exists := sol.Spec.Workflow.Actions[actionName]
			if assert.True(t, exists, "VS Code task %s references missing action %s", vt.Label, actionName) {
				assert.False(t, targetAct.Internal, "VS Code task %s must target a public action", vt.Label)
			}
		}
	}

	// Validate root actions.yaml and require zero errors and zero warnings.
	lintStdout, lintStderr, lintCode := runScafctl(t, "validate", "-f", actionsPath, "-o", "json")
	require.Equal(t, 0, lintCode, "validating actions.yaml failed: %s\n%s", lintStdout, lintStderr)
	var lintResult struct {
		ErrorCount int `json:"errorCount"`
		WarnCount  int `json:"warnCount"`
	}
	require.NoError(t, json.Unmarshal([]byte(lintStdout), &lintResult))
	assert.Equal(t, 0, lintResult.ErrorCount, "actions.yaml must have zero lint errors: %s", lintStdout)
	assert.Equal(t, 0, lintResult.WarnCount, "actions.yaml must have zero lint warnings: %s", lintStdout)

	// Default action listing matches the exact public entrypoint set and hides internal helpers.
	listStdout, listStderr, listCode := runScafctl(t, "run", "action", "--list", "-f", actionsPath, "-o", "json")
	require.Equal(t, 0, listCode, "listing actions.yaml failed: %s\n%s", listStdout, listStderr)
	var listed []struct {
		Name string `json:"name"`
	}
	require.NoError(t, json.Unmarshal([]byte(listStdout), &listed))
	listedNames := make([]string, 0, len(listed))
	for _, item := range listed {
		listedNames = append(listedNames, item.Name)
	}

	expectedPublic := []string{
		"build",
		"clean",
		"format",
		"format-check",
		"mod-tidy",
		"lint",
		"lint-changed",
		"lint-fix",
		"lint-solutions",
		"vulncheck",
		"security-scan",
		"test",
		"test-unit",
		"test-race",
		"test-integration-api",
		"test-integration-cli",
		"test-functional",
		"test-integration",
		"test-e2e",
		"cross-compile",
		"bench",
		"release",
		"release-local",
		"release-dry-run",
		"generate-index",
		"vscode-install",
		"vscode-build",
		"vscode-package",
		"vscode-publish",
		"preview-authpage",
		"sync-tutorials",
	}
	assert.ElementsMatch(t, expectedPublic, listedNames, "default --list output must match public actions and exclude internal helpers")

	// Dry-run execution verifies parameter resolver scoping without mutating state.
	dryStdout, dryStderr, dryCode := runScafctl(
		t,
		"run", "action", "cross-compile",
		"--dry-run", "--no-state",
		"-f", actionsPath,
		"goos=windows", "goarch=amd64",
		"-o", "json",
	)
	require.Equal(t, 0, dryCode, "dry-run cross-compile failed: %s\n%s", dryStdout, dryStderr)

	// Resolver validation guards reject flag injection, unpaired goos/goarch, invalid release tags,
	// and missing publish tokens during real action execution (before any action runs), while unrelated
	// actions prune unreferenced resolvers.
	_, flagStderr, flagCode := runScafctl(t, "run", "action", "bench", "--no-state", "-f", actionsPath, "benchPkg=-bad")
	assert.Equal(t, exitcode.ValidationFailed, flagCode, "flag-prefixed benchPkg must fail resolver validation")
	assert.Contains(t, flagStderr, "cannot start with '-'")

	_, pairStderr, pairCode := runScafctl(t, "run", "action", "cross-compile", "--no-state", "-f", actionsPath, "goos=windows")
	assert.Equal(t, exitcode.ValidationFailed, pairCode, "unpaired goos without goarch must fail crossCompileTargets validation")
	assert.Contains(t, pairStderr, "goos")

	_, tagStderr, tagCode := runScafctlWithEnv(
		t,
		map[string]string{"GIT_EVENT": "push", "GIT_REF": "refs/tags/1.0.0"},
		"run", "action", "build", "--no-state", "-f", actionsPath,
	)
	assert.NotEqual(t, 0, tagCode, "non-v release tag push must fail gitRef validation cleanly")
	assert.Contains(t, tagStderr, "must start with 'v' or 'V'")

	_, pubStderr, pubCode := runScafctlWithEnv(
		t,
		map[string]string{"VSCE_PAT": "", "OVSX_PAT": ""},
		"run", "action", "vscode-publish", "--no-state", "-f", actionsPath,
	)
	assert.Equal(t, exitcode.ValidationFailed, pubCode, "vscode-publish must fail validation when VSCE_PAT/OVSX_PAT are empty")
	assert.Regexp(t, `resolver "(vscePat|ovsxPat)" validation failed`, pubStderr)

	vsPublishWf, err := action.FilterWorkflowActions(sol.Spec.Workflow, []string{"vscode-publish"})
	require.NoError(t, err)
	vsPublishRefs := execute.WorkflowResolverRefs(&sol, vsPublishWf, nil, nil)
	assert.Contains(t, vsPublishRefs, "vscePat")
	assert.Contains(t, vsPublishRefs, "ovsxPat")

	vsBuildWf, err := action.FilterWorkflowActions(sol.Spec.Workflow, []string{"vscode-build"})
	require.NoError(t, err)
	vsBuildRefs := execute.WorkflowResolverRefs(&sol, vsBuildWf, nil, nil)
	assert.NotContains(t, vsBuildRefs, "vscePat", "vscode-build must prune vscePat")
	assert.NotContains(t, vsBuildRefs, "ovsxPat", "vscode-build must prune ovsxPat")

	// Verify lint-changed-root and lint-changed scope golangci-lint to modified Go package directories
	// (including uncommitted/untracked working-tree files) and fall back to ./... on config/module edits.
	lintChangedRootCmd, ok := sol.Spec.Workflow.Actions["lint-changed-root"].Inputs["command"].Literal.(string)
	require.True(t, ok)
	assert.Contains(t, lintChangedRootCmd, `git diff --no-relative --name-only "$MB"`)
	assert.Contains(t, lintChangedRootCmd, `git ls-files --full-name --others --exclude-standard`)
	assert.Contains(t, lintChangedRootCmd, `.golangci.yml|go.mod|go.sum`)
	assert.Contains(t, lintChangedRootCmd, `skipping root golangci-lint`)

	lintChangedE2ECmd, ok := sol.Spec.Workflow.Actions["lint-changed"].Inputs["command"].Literal.(string)
	require.True(t, ok)
	assert.Contains(t, lintChangedE2ECmd, `git diff --no-relative --name-only "$MB"`)
	assert.Contains(t, lintChangedE2ECmd, `.golangci.yml|go.mod|go.sum|e2e/go.mod|e2e/go.sum`)
	assert.Contains(t, lintChangedE2ECmd, `skipping e2e golangci-lint`)

	// Verify golangciLintCache honors explicit GOLANGCI_LINT_CACHE, uses repo-local .cache/golangci-lint
	// when CI=true, and shares user-level XDG/HOME/LOCALAPPDATA cache across local worktrees.
	resolveLintCache := func(overrides map[string]string) string {
		out, errOut, code := runScafctlWithTimeout(
			t,
			180*time.Second,
			findProjectRoot(),
			nil,
			overrides,
			"run", "resolver", "golangciLintCache", "--no-state", "-f", actionsPath, "-o", "json",
		)
		require.Equal(t, 0, code, "resolving golangciLintCache failed: %s\n%s", out, errOut)
		var res map[string]string
		require.NoError(t, json.Unmarshal([]byte(out), &res))
		return filepath.ToSlash(res["golangciLintCache"])
	}

	customCache := filepath.Join(t.TempDir(), "explicit-lint-cache")
	assert.Equal(t, filepath.ToSlash(customCache), resolveLintCache(map[string]string{
		"GOLANGCI_LINT_CACHE": customCache,
		"CI":                  "true",
	}))

	assert.Equal(
		t,
		filepath.ToSlash(filepath.Join(root, ".cache", "golangci-lint")),
		resolveLintCache(map[string]string{
			"GOLANGCI_LINT_CACHE": "",
			"CI":                  "true",
		}),
	)

	hostPluginCache := settings.DefaultPluginCacheDir()

	xdgDir := filepath.Join(t.TempDir(), "xdg-cache")
	seedPluginCacheTree(t, hostPluginCache, filepath.Join(xdgDir, "scafctl", "plugins"))
	assert.Equal(
		t,
		filepath.ToSlash(filepath.Join(xdgDir, "golangci-lint")),
		resolveLintCache(map[string]string{
			"GOLANGCI_LINT_CACHE": "",
			"CI":                  "",
			"XDG_CACHE_HOME":      xdgDir,
		}),
	)

	fakeHome := filepath.Join(t.TempDir(), "fake-home")
	seedPluginCacheTree(t, hostPluginCache, filepath.Join(fakeHome, ".cache", "scafctl", "plugins"))
	seedPluginCacheTree(t, hostPluginCache, filepath.Join(fakeHome, "AppData", "Local", "scafctl", "cache", "plugins"))
	localDefault := resolveLintCache(map[string]string{
		"GOLANGCI_LINT_CACHE": "",
		"CI":                  "",
		"XDG_CACHE_HOME":      "",
		"LOCALAPPDATA":        "",
		"HOME":                fakeHome,
		"USERPROFILE":         fakeHome,
	})
	assert.Equal(t, filepath.ToSlash(filepath.Join(fakeHome, ".cache", "golangci-lint")), localDefault)

	// Unknown action name fails with InvalidInput.
	_, errStderr, errCode := runScafctl(t, "run", "action", "nonexistent-action-name", "--no-state", "-f", actionsPath)
	assert.Equal(t, exitcode.InvalidInput, errCode)
	assert.Contains(t, errStderr, "not found")
}

// TestIntegration_RunScafctlWithEnv_OverridesInheritedVar verifies end-to-end
// that runScafctlWithEnv overrides an inherited environment variable for the
// spawned CLI subprocess.
func TestIntegration_RunScafctlWithEnv_OverridesInheritedVar(t *testing.T) {
	inheritedDataDir := filepath.Join(t.TempDir(), "inherited-data")
	overriddenDataDir := filepath.Join(t.TempDir(), "overridden-data")
	t.Setenv("XDG_DATA_HOME", inheritedDataDir)

	stdout, stderr, code := runScafctlWithEnv(
		t,
		map[string]string{"XDG_DATA_HOME": overriddenDataDir},
		"config", "paths", "-o", "json",
	)
	require.Equal(t, 0, code, "config paths failed: %s\n%s", stdout, stderr)
	assert.Contains(t, stdout, filepath.ToSlash(overriddenDataDir))
	assert.NotContains(t, stdout, filepath.ToSlash(inheritedDataDir))
}

// seedPluginCacheTree links (or copies) cached plugin artifacts from src into dst
// so tests overriding XDG_CACHE_HOME or HOME do not re-download OCI plugins.
func seedPluginCacheTree(t *testing.T, src, dst string) {
	t.Helper()
	info, err := os.Stat(src)
	if err != nil || !info.IsDir() {
		return
	}
	err = filepath.WalkDir(src, func(path string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if err := os.Link(path, target); err == nil {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, fi.Mode())
	})
	require.NoError(t, err)
}

func TestIntegration_ActionsErgonomics_BatchLintAndPluginsIfMissing(t *testing.T) {
	t.Parallel()

	ws := t.TempDir()
	goodDir := filepath.Join(ws, "good")
	badDir := filepath.Join(ws, "fixtures", "bad")
	require.NoError(t, os.MkdirAll(goodDir, 0o755))
	require.NoError(t, os.MkdirAll(badDir, 0o755))

	goodSol := filepath.Join(goodDir, "solution.yaml")
	require.NoError(t, os.WriteFile(goodSol, []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: good-cli-sol
  version: 1.0.0
spec:
  resolvers:
    msg:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: ok
  workflow:
    actions:
      echo:
        provider: message
        inputs:
          message:
            rslvr: msg
`), 0o600))

	require.NoError(t, os.WriteFile(filepath.Join(badDir, "solution.yaml"), []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: bad-cli-sol
  version: 1.0.0
spec:
  resolvers:
    missing:
      type: string
      resolve:
        with:
          - provider: unknown-nonexistent-provider
`), 0o600))

	// 1. Multi-target lint with directory + --exclude succeeds and outputs BatchResult JSON.
	stdout, stderr, exitCode := runScafctl(t, "--cwd", ws, "lint", "-f", ".", "--exclude", "fixtures/**", "-o", "json")
	require.Equal(t, 0, exitCode, "stderr: %s", stderr)
	var batchOut map[string]any
	require.NoError(t, json.Unmarshal([]byte(stdout), &batchOut))
	assert.Equal(t, float64(1), batchOut["totalFiles"])
	assert.Equal(t, float64(0), batchOut["errorCount"])

	// 2. plugins install --if-missing --no-cache fails with InvalidInput.
	_, errOut, badCode := runScafctl(t, "plugins", "install", "--if-missing", "--no-cache", "exec")
	assert.Equal(t, exitcode.InvalidInput, badCode)
	assert.Contains(t, errOut, "--if-missing and --no-cache are mutually exclusive")

	// 3. plugins install --if-missing on a warm cache succeeds offline without network calls.
	cacheHome := t.TempDir()
	seedIntegrationPlugin(t, cacheHome, "exec", "1.5.0", []byte("warm-exec-bin"))
	warmOut, warmErr, warmCode := runScafctlWithEnv(t, map[string]string{
		"XDG_CACHE_HOME": cacheHome,
	}, "plugins", "install", "--if-missing", "exec@^1.0.0")
	require.Equal(t, 0, warmCode, "stderr: %s", warmErr)
	assert.Contains(t, warmOut+warmErr, "Installed 1 plugin(s).")
}
