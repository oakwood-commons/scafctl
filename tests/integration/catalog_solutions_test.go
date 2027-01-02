// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package integration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/go-logr/logr"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/cmd/scafctl"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/paths"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/builder"
	"github.com/oakwood-commons/scafctl/pkg/solution/bundler"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

const (
	catalogSolutionTestTimeout = 2 * time.Minute
	canonicalCatalogSourceURL  = "https://github.com/oakwood-commons/scafctl"
)

type catalogManifestEntry struct {
	Name string
	Path string
}

func parseCatalogManifest(t *testing.T, raw []byte) []catalogManifestEntry {
	t.Helper()

	var entries []catalogManifestEntry
	for lineNum, rawLine := range strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Fields(line)
		require.Len(t, fields, 2, "manifest line %d must have '<name> <path>': %q", lineNum+1, rawLine)
		entries = append(entries, catalogManifestEntry{
			Name: fields[0],
			Path: fields[1],
		})
	}
	return entries
}

// isolatedCatalogEnvWithPluginCache builds an isolated local catalog
// configuration while preserving the host plugin cache so offline package
// verification can resolve locked official plugins without network calls.
func isolatedCatalogEnvWithPluginCache(t *testing.T) map[string]string {
	t.Helper()
	env := maps.Clone(isolatedCatalogEnv(t))
	if cacheHome := paths.CacheHome(); filepath.IsAbs(cacheHome) {
		env["XDG_CACHE_HOME"] = cacheHome
	}
	return env
}

// offlineCatalogSolutionTestEnv verifies every locked plugin for solRelDir is
// already pre-cached on the host (skipping cleanly on clean offline runners)
// and returns an isolated test environment with remote catalog lookups disabled.
func offlineCatalogSolutionTestEnv(t *testing.T, root, solRelDir string) map[string]string {
	t.Helper()

	lockPath := filepath.Join(root, filepath.FromSlash(solRelDir), bundler.DefaultLockFileName)
	lock, err := bundler.LoadLockFile(lockPath)
	require.NoError(t, err)

	cacheDir := settings.DefaultPluginCacheDir()
	cache := plugin.NewReadOnlyCache(cacheDir)
	platform := runtime.GOOS + "/" + runtime.GOARCH
	for _, p := range lock.Plugins {
		if provider.IsBuiltinProvider(p.Name) {
			continue
		}
		if _, ok := cache.Get(p.Name, p.Version, platform, ""); !ok {
			t.Skipf("skipping %s offline test: locked plugin %s@%s is not pre-cached in %s", solRelDir, p.Name, p.Version, cacheDir)
		}
	}

	env := isolatedCatalogEnvWithPluginCache(t)
	stateDir := filepath.Join(env["XDG_CONFIG_HOME"], "xdg-state")
	require.NoError(t, os.MkdirAll(stateDir, 0o700))
	env["XDG_STATE_HOME"] = stateDir
	return env
}

func assertWorkflowNoInlineExpressions(t *testing.T, wfPath string, wfDoc map[string]any) {
	t.Helper()

	jobs, ok := wfDoc["jobs"].(map[string]any)
	require.True(t, ok, "%s must define jobs", wfPath)
	for jobID, rawJob := range jobs {
		jobMap, isMap := rawJob.(map[string]any)
		require.True(t, isMap, "%s job %s must be a map", wfPath, jobID)
		rawSteps, hasSteps := jobMap["steps"].([]any)
		if !hasSteps {
			continue
		}
		for _, rawStep := range rawSteps {
			stepMap, stepOK := rawStep.(map[string]any)
			require.True(t, stepOK)
			if runScript, hasRun := stepMap["run"].(string); hasRun {
				assert.NotContains(t, runScript, "${{", "%s job %s step %q must pass expressions via env, not shell interpolation", wfPath, jobID, stepMap["name"])
			}
		}
	}
}

func TestCatalogSolutionsManifestAndWorkflows(t *testing.T) {
	t.Parallel()

	root := findProjectRoot()
	rootFS := os.DirFS(root)
	manifestBytes, err := fs.ReadFile(rootFS, "examples/solutions/catalog/catalog-manifest.txt")
	require.NoError(t, err)
	entries := parseCatalogManifest(t, manifestBytes)

	expectedNames := []string{
		"hello-world",
		"scafctl-tutorials",
		"dev-bootstrap",
		"repo-drift-audit",
		"ai-harness-sync",
	}
	gotNames := make([]string, 0, len(entries))
	for _, entry := range entries {
		gotNames = append(gotNames, entry.Name)
		absSol := filepath.Join(root, filepath.FromSlash(entry.Path))
		require.FileExists(t, absSol)
		require.FileExists(t, filepath.Join(filepath.Dir(absSol), "solution.lock"))

		rawSol, readErr := fs.ReadFile(rootFS, strings.TrimPrefix(filepath.ToSlash(entry.Path), "./"))
		require.NoError(t, readErr)
		var sol solution.Solution
		require.NoError(t, sol.UnmarshalFromBytes(rawSol), "unmarshaling %s", entry.Path)
		assert.Equal(t, entry.Name, sol.Metadata.Name, "manifest name must match metadata.name in %s", entry.Path)
		assert.Equal(t, canonicalCatalogSourceURL, sol.Metadata.Source, "%s must declare canonical metadata.source", entry.Path)
	}
	assert.Equal(t, expectedNames, gotNames)

	pkgEnv := isolatedCatalogEnv(t)
	helloSolPath := filepath.Join(root, "examples", "solutions", "hello-world", "solution.yaml")
	pkgOut, pkgErr, pkgCode := runScafctlWithEnvInDir(
		t,
		t.TempDir(),
		pkgEnv,
		"package", "solution",
		"-f", helloSolPath,
		"--strict",
		"--skip-lint",
		"--skip-tests",
		"--no-vendor",
	)
	require.Equal(t, exitcode.Success, pkgCode, "package hello-world failed:\n%s\n%s", pkgOut, pkgErr)
	localCat, err := catalog.NewLocalCatalogAt(filepath.Join(pkgEnv["XDG_DATA_HOME"], "scafctl", "catalog"), logr.Discard())
	require.NoError(t, err)
	helloInfo, err := builder.ResolveBuiltSolution(context.Background(), localCat, "hello-world", semver.MustParse("0.1.0"))
	require.NoError(t, err)
	assert.Equal(t, canonicalCatalogSourceURL, helloInfo.Annotations[catalog.AnnotationSource])

	publishPath := filepath.Join(root, ".github", "workflows", "publish-tutorials.yml")
	publishBytes, err := os.ReadFile(publishPath) //nolint:gosec // reading workflow fixture
	require.NoError(t, err)
	var publishDoc map[string]any
	require.NoError(t, yaml.Unmarshal(publishBytes, &publishDoc))
	assertWorkflowNoInlineExpressions(t, "publish-tutorials.yml", publishDoc)

	publishPerms, ok := publishDoc["permissions"].(map[string]any)
	require.True(t, ok, "publish-tutorials.yml must declare top-level permissions")
	assert.Equal(t, map[string]any{"contents": "read"}, publishPerms)

	publishOn, ok := publishDoc["on"].(map[string]any)
	require.True(t, ok, "publish-tutorials.yml must define an on trigger map")

	expectedPaths := []any{
		"examples/solutions/hello-world/**",
		"examples/solutions/tutorials/**",
		"examples/solutions/catalog/**",
		".github/workflows/publish-tutorials.yml",
	}
	prTrigger, ok := publishOn["pull_request"].(map[string]any)
	require.True(t, ok, "publish-tutorials.yml must define on.pull_request")
	assert.Equal(t, []any{"main", "develop"}, prTrigger["branches"])
	assert.Equal(t, expectedPaths, prTrigger["paths"])

	pushTrigger, ok := publishOn["push"].(map[string]any)
	require.True(t, ok, "publish-tutorials.yml must define on.push")
	assert.Equal(t, []any{"main"}, pushTrigger["branches"])
	assert.Equal(t, expectedPaths, pushTrigger["paths"])

	wfDispatch, ok := publishOn["workflow_dispatch"].(map[string]any)
	require.True(t, ok, "publish-tutorials.yml must define on.workflow_dispatch")
	dispatchInputs, ok := wfDispatch["inputs"].(map[string]any)
	require.True(t, ok)
	forceInput, ok := dispatchInputs["force"].(map[string]any)
	require.True(t, ok, "publish-tutorials.yml workflow_dispatch.inputs must define force")
	assert.Equal(t, "boolean", forceInput["type"])
	assert.Equal(t, false, forceInput["default"])

	publishJobs, ok := publishDoc["jobs"].(map[string]any)
	require.True(t, ok, "publish-tutorials.yml must define jobs")
	validateJob, ok := publishJobs["validate"].(map[string]any)
	require.True(t, ok, "publish-tutorials.yml must define validate job")
	assert.Equal(t, "github.event_name == 'pull_request'", validateJob["if"])

	publishJob, ok := publishJobs["publish"].(map[string]any)
	require.True(t, ok, "publish-tutorials.yml must define publish job")
	assert.Equal(t, "github.event_name != 'pull_request' && github.repository_owner == 'oakwood-commons'", publishJob["if"])
	require.Contains(t, publishJobs, "sign")

	publishText := string(publishBytes)
	for _, marker := range []string{
		"examples/solutions/hello-world/**",
		"examples/solutions/catalog/**",
		"examples/solutions/tutorials/**",
		"examples/solutions/catalog/catalog-manifest.txt",
		"plugins install --if-missing -f",
		"validate --strict -f",
		"test -f",
		"manifests/latest",
		"dev.scafctl.build.commit",
		"dev.scafctl.build.dirty",
		"cosign verify",
		"git merge-base --is-ancestor",
		"git diff --quiet",
		"HIGHEST_PUBLISHED_STABLE",
		`Skipping ${SOL_NAME}: unchanged since`,
		`Re-queuing ${SOL_NAME}: unchanged since`,
		"All catalog solutions are up to date -- nothing to publish.",
		"fromJSON(needs.publish.outputs.image-refs)",
		"id: publish-refs",
		"if: always()",
		"!cancelled()",
		"sign-plugin.yml@sign-plugin/v1",
		`TARGET_SOLUTION="scafctl-tutorials"`,
	} {
		assert.Contains(t, publishText, marker)
	}
	for _, forbidden := range []string{
		`TARGET_SOLUTION="tutorials"`,
		`if [ "$SOL_NAME" = "scafctl-tutorials" ]; then`,
		`if [ "$SOL_NAME" = "tutorials" ]; then`,
		"HIGHEST_VER",
		"-main.",
		"-release.",
	} {
		assert.NotContains(t, publishText, forbidden)
	}

	releasePath := filepath.Join(root, ".github", "workflows", "release.yml")
	releaseBytes, err := os.ReadFile(releasePath) //nolint:gosec // reading workflow fixture
	require.NoError(t, err)
	var releaseDoc map[string]any
	require.NoError(t, yaml.Unmarshal(releaseBytes, &releaseDoc))
	assertWorkflowNoInlineExpressions(t, "release.yml", releaseDoc)

	releaseJobs, ok := releaseDoc["jobs"].(map[string]any)
	require.True(t, ok)
	assert.NotContains(t, releaseJobs, "publish-tutorials")
	assert.NotContains(t, releaseJobs, "sign-tutorials")

	releaseText := string(releaseBytes)
	for _, forbidden := range []string{
		"publish-tutorials",
		"sign-tutorials",
		"catalog-manifest.txt",
		"-release.",
		"-main.",
	} {
		assert.NotContains(t, releaseText, forbidden)
	}
}

func TestCatalogSolutionsValidateTestUsageAndPackage(t *testing.T) {
	t.Parallel()

	root := findProjectRoot()

	cases := []struct {
		name             string
		relDir           string
		expectedCategory string
		expectedParams   []string
		expectedAction   string
	}{
		{
			name:             "hello-world",
			relDir:           "examples/solutions/hello-world",
			expectedCategory: "getting-started",
			expectedParams:   []string{"greeting"},
			expectedAction:   "displayGreeting",
		},
		{
			name:             "dev-bootstrap",
			relDir:           "examples/solutions/catalog/dev-bootstrap",
			expectedCategory: "developer-tools",
			expectedParams:   []string{"customTools", "envExampleFile", "envFile", "strict", "syncEnv", "tools"},
			expectedAction:   "sync-env",
		},
		{
			name:             "repo-drift-audit",
			relDir:           "examples/solutions/catalog/repo-drift-audit",
			expectedCategory: "developer-tools",
			expectedParams:   []string{"backup", "compareLevel", "devcontainerPath", "dockerfilePath", "failOnDrift", "goModFile", "targetVersion", "workflowsDir"},
			expectedAction:   "fix",
		},
		{
			name:             "ai-harness-sync",
			relDir:           "examples/solutions/catalog/ai-harness-sync",
			expectedCategory: "developer-tools",
			expectedParams:   []string{"backup", "configPath", "harness", "overwriteExisting", "scope", "serverSecrets", "servers", "targetOS"},
			expectedAction:   "sync-mcp-config",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			solDir := filepath.Join(root, filepath.FromSlash(tc.relDir))
			solPath := filepath.Join(solDir, "solution.yaml")
			require.FileExists(t, solPath)
			require.FileExists(t, filepath.Join(solDir, "solution.lock"))

			rawSol, err := os.ReadFile(solPath) //nolint:gosec // reading catalog solution fixture
			require.NoError(t, err)
			var sol solution.Solution
			require.NoError(t, sol.UnmarshalFromBytes(rawSol))
			assert.Equal(t, tc.name, sol.Metadata.Name)
			assert.NotEmpty(t, sol.Metadata.DisplayName)
			assert.Equal(t, tc.expectedCategory, sol.Metadata.Category)
			assert.NotEmpty(t, sol.Metadata.Tags)
			assert.NotContains(t, sol.Metadata.Tags, "cookbook")
			require.NotNil(t, sol.Metadata.Version)
			require.NotNil(t, sol.Metadata.Usage)
			assert.NotEmpty(t, sol.Metadata.Usage.Synopsis)
			assert.NotEmpty(t, sol.Metadata.Usage.Details)
			assert.NotEmpty(t, sol.Metadata.Usage.Examples)

			env := offlineCatalogSolutionTestEnv(t, root, tc.relDir)

			// 1. Strict validation emits zero errors and zero warnings.
			lintOut, lintErr, lintCode := runScafctlWithEnvInDir(t, t.TempDir(), env, "validate", "--strict", "-f", solPath, "-o", "json")
			require.Equal(t, exitcode.Success, lintCode, "validate --strict failed for %s:\n%s\n%s", tc.name, lintOut, lintErr)
			var lintReport struct {
				ErrorCount int `json:"errorCount"`
				WarnCount  int `json:"warnCount"`
			}
			require.NoError(t, json.Unmarshal([]byte(lintOut), &lintReport))
			assert.Zero(t, lintReport.ErrorCount)
			assert.Zero(t, lintReport.WarnCount)

			// 2. Functional test suite runs cleanly offline.
			testOut, testErr, testCode := runScafctlWithTimeout(t, catalogSolutionTestTimeout, t.TempDir(), nil, env, "test", "-f", solPath)
			require.Equal(t, exitcode.Success, testCode, "functional tests failed for %s:\n%s\n%s", tc.name, testOut, testErr)

			// 3. Usage output exposes parameters, actions, and curated examples.
			usageOut, usageErr, usageCode := runScafctlWithEnvInDir(t, t.TempDir(), env, "get", "solution", "-f", solPath, "--usage", "-o", "json")
			require.Equal(t, exitcode.Success, usageCode, "get solution --usage failed for %s: %s", tc.name, usageErr)
			var usageDoc struct {
				Name     string `json:"name"`
				Run      string `json:"run"`
				Examples []struct {
					Command string `json:"command"`
				} `json:"examples"`
				Actions []struct {
					Name string `json:"name"`
				} `json:"actions"`
			}
			require.NoError(t, json.Unmarshal([]byte(usageOut), &usageDoc))
			assert.Equal(t, tc.name, usageDoc.Name)
			assert.NotEmpty(t, usageDoc.Examples)
			actionNames := make([]string, 0, len(usageDoc.Actions))
			for _, act := range usageDoc.Actions {
				actionNames = append(actionNames, act.Name)
			}
			assert.Contains(t, actionNames, tc.expectedAction)

			// 4. Interactive parameter schema includes all expected parameters across default and explicit actions.
			schemaOut, schemaErr, schemaCode := runScafctlWithEnvInDir(t, t.TempDir(), env, "get", "schema", "--all", "-f", solPath, "-o", "json")
			require.Equal(t, exitcode.Success, schemaCode, "get schema failed for %s: %s", tc.name, schemaErr)
			var schemaDoc struct {
				Properties map[string]map[string]any `json:"properties"`
			}
			require.NoError(t, json.Unmarshal([]byte(schemaOut), &schemaDoc))
			for _, paramName := range tc.expectedParams {
				prop, exists := schemaDoc.Properties[paramName]
				require.True(t, exists, "%s schema missing parameter %q", tc.name, paramName)
				assert.NotEmpty(t, prop["description"], "%s schema parameter %q must have description", tc.name, paramName)
			}

			// 5. Embedder contract: --usage adapts generated run and action commands to BinaryName.
			emptyCfg := filepath.Join(t.TempDir(), "config.yaml")
			require.NoError(t, os.WriteFile(emptyCfg, []byte("{}\n"), 0o600))
			streams, stdout, stderr := terminal.NewTestIOStreams()
			embedRoot, cleanup := scafctl.Root(&scafctl.RootOptions{
				BinaryName: "mycli",
				ConfigPath: emptyCfg,
				IOStreams:  streams,
				ExitFunc:   func(_ int) {},
			})
			defer cleanup()
			embedRoot.SetArgs([]string{"get", "solution", "-f", solPath, "--usage", "-o", "json"})
			require.NoError(t, embedRoot.Execute(), "embedder usage failed for %s: %s", tc.name, stderr.String())
			var embedUsage struct {
				Run     string `json:"run"`
				Actions []struct {
					Command string `json:"command"`
				} `json:"actions"`
			}
			require.NoError(t, json.Unmarshal(stdout.Bytes(), &embedUsage))
			assert.True(t, strings.HasPrefix(embedUsage.Run, "mycli "), "embedder Run must use custom BinaryName, got %q", embedUsage.Run)
			for _, act := range embedUsage.Actions {
				if act.Command != "" {
					assert.True(t, strings.HasPrefix(act.Command, "mycli "), "embedder action command must use custom BinaryName, got %q", act.Command)
				}
			}

			// 6. Strict packaging into an isolated local catalog succeeds offline and
			// supports catalog-by-name --usage discovery.
			pkgEnv := isolatedCatalogEnvWithPluginCache(t)
			dryOut, dryErr, dryCode := runScafctlWithEnvInDir(t, t.TempDir(), pkgEnv, "package", "solution", "-f", solPath, "--dry-run", "--strict", "--no-vendor")
			require.Equal(t, exitcode.Success, dryCode, "package solution --dry-run --strict --no-vendor failed for %s:\n%s\n%s", tc.name, dryOut, dryErr)

			pkgOut, pkgErr, pkgCode := runScafctlWithEnvInDir(t, t.TempDir(), pkgEnv, "package", "solution", "-f", solPath, "--strict", "--skip-lint", "--skip-tests", "--no-vendor")
			require.Equal(t, exitcode.Success, pkgCode, "package solution --strict --no-vendor failed for %s:\n%s\n%s", tc.name, pkgOut, pkgErr)

			catUsageOut, catUsageErr, catUsageCode := runScafctlWithEnvInDir(t, t.TempDir(), pkgEnv, "get", "solution", tc.name, "--usage", "-o", "json")
			require.Equal(t, exitcode.Success, catUsageCode, "get solution %s --usage failed:\n%s", tc.name, catUsageErr)
			assert.Contains(t, catUsageOut, tc.name)
		})
	}
}

func TestCatalogSolutionsEndToEnd(t *testing.T) {
	t.Parallel()

	root := findProjectRoot()

	t.Run("hello-world runs from any directory via local catalog with zero plugin fetches", func(t *testing.T) {
		t.Parallel()

		solPath := filepath.Join(root, "examples", "solutions", "hello-world", "solution.yaml")
		env := maps.Clone(isolatedCatalogEnv(t))
		emptyCache := t.TempDir()
		env["XDG_CACHE_HOME"] = emptyCache

		pkgOut, pkgErr, pkgCode := runScafctlWithEnvInDir(t, t.TempDir(), env, "package", "solution", "-f", solPath, "--strict", "--skip-lint", "--skip-tests", "--no-vendor")
		require.Equal(t, exitcode.Success, pkgCode, "package hello-world failed:\n%s\n%s", pkgOut, pkgErr)

		foreignDir := t.TempDir()
		runOut, runErr, runCode := runScafctlWithEnvInDir(t, foreignDir, env, "run", "solution", "hello-world")
		require.Equal(t, exitcode.Success, runCode, "run solution hello-world failed:\n%s\n%s", runOut, runErr)
		assert.Contains(t, runOut, "Hello, World!")

		customOut, customErr, customCode := runScafctlWithEnvInDir(t, foreignDir, env, "run", "solution", "hello-world", "-r", "greeting=Hi!")
		require.Equal(t, exitcode.Success, customCode, "run solution hello-world custom greeting failed:\n%s\n%s", customOut, customErr)
		assert.Contains(t, customOut, "Hi!")
	})

	t.Run("dev-bootstrap preserves overrides and aggregates missing tool remediation", func(t *testing.T) {
		t.Parallel()

		solPath := filepath.Join(root, "examples", "solutions", "catalog", "dev-bootstrap", "solution.yaml")
		env := offlineCatalogSolutionTestEnv(t, root, "examples/solutions/catalog/dev-bootstrap")
		workDir := t.TempDir()

		require.NoError(t, os.WriteFile(filepath.Join(workDir, ".env.example"), []byte("PORT=8080\nLOG_LEVEL=info\nAPI_KEY=changeme\nTEMPLATE_SECRET=super-secret-template-value\n"), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(workDir, ".env"), []byte("PORT=9090\nLOCAL_ONLY=yes\nTOP_SECRET_LOCAL_KEY=super-secret-dotenv-value\n"), 0o600))

		_, dryErr, dryCode := runScafctlWithEnvInDir(t, workDir, env, "run", "solution", "-f", solPath, "--dry-run")
		require.Equal(t, exitcode.Success, dryCode, "dev-bootstrap --dry-run failed: %s", dryErr)
		rawAfterDry, err := os.ReadFile(filepath.Join(workDir, ".env")) //nolint:gosec // reading test sandbox file
		require.NoError(t, err)
		assert.Equal(t, "PORT=9090\nLOCAL_ONLY=yes\nTOP_SECRET_LOCAL_KEY=super-secret-dotenv-value\n", string(rawAfterDry))

		rslvOut, rslvErr, rslvCode := runScafctlWithEnvInDir(t, workDir, env, "run", "resolver", "-f", solPath, "-o", "json")
		require.Equal(t, exitcode.Success, rslvCode, "dev-bootstrap run resolver failed:\n%s\n%s", rslvOut, rslvErr)
		assert.NotContains(t, rslvOut, "super-secret-dotenv-value", "existing .env values must stay out of resolver JSON output")
		assert.NotContains(t, rslvOut, "super-secret-template-value", "template values must stay out of resolver JSON output")

		separateOutDir := t.TempDir()
		out, errOut, code := runScafctlWithEnvInDir(t, workDir, env, "run", "solution", "-f", solPath, "--output-dir", separateOutDir, "-o", "json")
		require.Equal(t, exitcode.Success, code, "dev-bootstrap failed:\n%s\n%s", out, errOut)
		assert.NotContains(t, out, "super-secret-dotenv-value", "existing .env values must stay out of solution JSON output")
		assert.NoFileExists(t, filepath.Join(separateOutDir, ".env"), "env sync must stay anchored to __cwd rather than --output-dir")

		merged, err := os.ReadFile(filepath.Join(workDir, ".env")) //nolint:gosec // reading test sandbox file
		require.NoError(t, err)
		assert.Contains(t, string(merged), "PORT=9090")
		assert.NotContains(t, string(merged), "PORT=8080")
		assert.Contains(t, string(merged), "LOCAL_ONLY=yes")
		assert.Contains(t, string(merged), "TOP_SECRET_LOCAL_KEY=super-secret-dotenv-value")
		assert.Contains(t, string(merged), "LOG_LEVEL=info")
		assert.Contains(t, string(merged), "API_KEY=changeme")

		_, failErr, failCode := runScafctlWithEnvInDir(
			t,
			workDir,
			env,
			"run",
			"solution",
			"-f",
			solPath,
			"-r",
			`tools=["missing-one>=1.0.0"]`,
			"-r",
			`customTools=[{"name":"missing-two","minVersion":"2.0.0","brew":"two-brew","apt":"two-apt","winget":"Example.Two"}]`,
		)
		require.NotEqual(t, exitcode.Success, failCode)
		assert.Contains(t, failErr, "missing-one")
		assert.Contains(t, failErr, "missing-two")
		assert.Contains(t, failErr, "brew install missing-one two-brew")
		assert.Contains(t, failErr, "apt-get install -y missing-one two-apt")
		assert.Contains(t, failErr, "winget install --exact --id Example.Two")
	})

	t.Run("repo-drift-audit reports drift and remediates with -a fix", func(t *testing.T) {
		t.Parallel()

		solPath := filepath.Join(root, "examples", "solutions", "catalog", "repo-drift-audit", "solution.yaml")
		env := offlineCatalogSolutionTestEnv(t, root, "examples/solutions/catalog/repo-drift-audit")
		workDir := t.TempDir()

		require.NoError(t, os.MkdirAll(filepath.Join(workDir, ".devcontainer"), 0o750))
		require.NoError(t, os.MkdirAll(filepath.Join(workDir, ".github", "workflows"), 0o750))
		require.NoError(t, os.WriteFile(filepath.Join(workDir, "go.mod"), []byte("module example.com/app\n\ngo 1.24.2\n"), 0o600))
		_, initDockerErr, initDockerCode := runScafctlWithEnvInDir(
			t, workDir, env, "run", "provider", "file",
			"operation=write", "onConflict=overwrite", "permissions=0644",
			"path="+filepath.Join(workDir, "Dockerfile"), "content=FROM golang:1.22-alpine\n",
		)
		require.Equal(t, exitcode.Success, initDockerCode, "creating Dockerfile fixture failed: %s", initDockerErr)
		require.NoError(t, os.WriteFile(
			filepath.Join(workDir, ".devcontainer", "devcontainer.json"),
			[]byte("// keep comment\n{\n  \"image\": \"mcr.microsoft.com/devcontainers/go:1-1.23-bookworm\",\n  \"features\": {\n    \"ghcr.io/devcontainers/features/go:1\": {\n      \"version\": \"1.23\"\n    },\n    \"ghcr.io/devcontainers/features/node:1\": {\n      \"version\": \"20.11.0\"\n    }\n  }\n}\n"),
			0o600,
		))
		require.NoError(t, os.WriteFile(
			filepath.Join(workDir, ".github", "workflows", "ci.yml"),
			[]byte("jobs:\n  test:\n    steps:\n      - uses: actions/setup-go@v5\n        with:\n          go-version: \"1.23\"\n"),
			0o600,
		))

		_, auditErr, auditCode := runScafctlWithEnvInDir(t, workDir, env, "run", "solution", "-f", solPath)
		require.NotEqual(t, exitcode.Success, auditCode)
		assert.Contains(t, auditErr, "Dockerfile")
		assert.Contains(t, auditErr, ".devcontainer/devcontainer.json")
		assert.Contains(t, auditErr, ".github/workflows/ci.yml")

		_, fixDryErr, fixDryCode := runScafctlWithEnvInDir(t, workDir, env, "run", "solution", "-f", solPath, "-a", "fix", "--dry-run")
		require.Equal(t, exitcode.Success, fixDryCode, "repo-drift-audit -a fix --dry-run failed: %s", fixDryErr)
		rawDockerAfterDry, err := os.ReadFile(filepath.Join(workDir, "Dockerfile")) //nolint:gosec // reading test sandbox file
		require.NoError(t, err)
		assert.Equal(t, "FROM golang:1.22-alpine\n", string(rawDockerAfterDry))

		separateOutDir := t.TempDir()
		fixOut, fixErr, fixCode := runScafctlWithEnvInDir(t, workDir, env, "run", "solution", "-f", solPath, "-a", "fix", "--output-dir", separateOutDir, "-r", "backup=true")
		require.Equal(t, exitcode.Success, fixCode, "repo-drift-audit -a fix failed:\n%s\n%s", fixOut, fixErr)
		require.FileExists(t, filepath.Join(workDir, "Dockerfile.bak"))
		assert.NoFileExists(t, filepath.Join(separateOutDir, "Dockerfile"), "fixes must remain anchored to __cwd when --output-dir is set")

		rawDocker, err := os.ReadFile(filepath.Join(workDir, "Dockerfile")) //nolint:gosec // reading test sandbox file
		require.NoError(t, err)
		assert.Equal(t, "FROM golang:1.24-alpine\n", string(rawDocker))
		if runtime.GOOS != "windows" {
			dockerInfo, statErr := os.Stat(filepath.Join(workDir, "Dockerfile"))
			require.NoError(t, statErr)
			assert.Equal(t, os.FileMode(0o644), dockerInfo.Mode().Perm(), "repo-drift-audit -a fix must preserve existing file permissions")
		}

		rawDC, err := os.ReadFile(filepath.Join(workDir, ".devcontainer", "devcontainer.json")) //nolint:gosec // reading test sandbox file
		require.NoError(t, err)
		assert.Contains(t, string(rawDC), "// keep comment")
		assert.Contains(t, string(rawDC), "devcontainers/go:1-1.24-bookworm")
		assert.Contains(t, string(rawDC), `"1.24"`)
		assert.Contains(t, string(rawDC), `"20.11.0"`)

		rawWF, err := os.ReadFile(filepath.Join(workDir, ".github", "workflows", "ci.yml")) //nolint:gosec // reading test sandbox file
		require.NoError(t, err)
		assert.Contains(t, string(rawWF), `"1.24"`)

		cleanOut, cleanErr, cleanCode := runScafctlWithEnvInDir(t, workDir, env, "run", "solution", "-f", solPath)
		require.Equal(t, exitcode.Success, cleanCode, "post-fix audit failed:\n%s\n%s", cleanOut, cleanErr)

		// Verify compact same-line devcontainer spans, Dockerfile command exclusion,
		// unrelated workflow inputs, and clean re-audit in an isolated fixture.
		compactDir := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Join(compactDir, ".devcontainer"), 0o750))
		require.NoError(t, os.MkdirAll(filepath.Join(compactDir, ".github", "workflows"), 0o750))
		require.NoError(t, os.WriteFile(filepath.Join(compactDir, "go.mod"), []byte("module example.com/compact\n\ngo 1.24.2\n"), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(compactDir, "Dockerfile"), []byte("FROM golang:1.23-alpine\nRUN echo \"golang:1.23-alpine GO_VERSION=1.23\"\n"), 0o600))
		require.NoError(t, os.WriteFile(
			filepath.Join(compactDir, ".devcontainer", "devcontainer.json"),
			[]byte("{\"image\":\"golang:1.9-alpine\",\"features\":{\"ghcr.io/devcontainers/features/go:1\":{\"version\":\"1.9\"}}} // keep 1.9\n"),
			0o600,
		))
		require.NoError(t, os.WriteFile(
			filepath.Join(compactDir, ".github", "workflows", "ci.yml"),
			[]byte("jobs:\n  test:\n    steps:\n      - uses: actions/setup-go@v5\n        with:\n          go-version: \"1.23\"\n      - uses: example/other-action@v1\n        with:\n          go-version: \"1.23\"\n"),
			0o600,
		))

		_, compactFixErr, compactFixCode := runScafctlWithEnvInDir(t, compactDir, env, "run", "solution", "-f", solPath, "-a", "fix")
		require.Equal(t, exitcode.Success, compactFixCode, "compact repo-drift-audit -a fix failed: %s", compactFixErr)

		compactDocker, err := os.ReadFile(filepath.Join(compactDir, "Dockerfile")) //nolint:gosec // reading test sandbox file
		require.NoError(t, err)
		assert.Equal(t, "FROM golang:1.24-alpine\nRUN echo \"golang:1.23-alpine GO_VERSION=1.23\"\n", string(compactDocker))

		compactDC, err := os.ReadFile(filepath.Join(compactDir, ".devcontainer", "devcontainer.json")) //nolint:gosec // reading test sandbox file
		require.NoError(t, err)
		assert.Contains(t, string(compactDC), `"image":"golang:1.24-alpine"`)
		assert.Contains(t, string(compactDC), `"version":"1.24"`)
		assert.Contains(t, string(compactDC), "// keep 1.9")

		compactWF, err := os.ReadFile(filepath.Join(compactDir, ".github", "workflows", "ci.yml")) //nolint:gosec // reading test sandbox file
		require.NoError(t, err)
		assert.Contains(t, string(compactWF), "- uses: actions/setup-go@v5\n        with:\n          go-version: \"1.24\"")
		assert.Contains(t, string(compactWF), "- uses: example/other-action@v1\n        with:\n          go-version: \"1.23\"")

		compactReauditOut, compactReauditErr, compactReauditCode := runScafctlWithEnvInDir(t, compactDir, env, "run", "solution", "-f", solPath)
		require.Equal(t, exitcode.Success, compactReauditCode, "compact post-fix re-audit failed:\n%s\n%s", compactReauditOut, compactReauditErr)

		// Verify CRLF devcontainer.json edits align image, feature version, and build.args.GO_VERSION.
		crlfDir := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Join(crlfDir, ".devcontainer"), 0o750))
		require.NoError(t, os.WriteFile(filepath.Join(crlfDir, "go.mod"), []byte("module example.com/crlf\n\ngo 1.24.2\n"), 0o600))
		crlfDC := "// keep CRLF comment\r\n{\r\n  \"image\": \"mcr.microsoft.com/devcontainers/go:1-1.23-bookworm\",\r\n  \"features\": {\r\n    \"ghcr.io/devcontainers/features/go:1\": {\r\n      \"version\": \"1.23\"\r\n    }\r\n  },\r\n  \"build\": {\r\n    \"args\": {\r\n      \"GO_VERSION\": \"1.23\"\r\n    }\r\n  }\r\n}\r\n"
		require.NoError(t, os.WriteFile(filepath.Join(crlfDir, ".devcontainer", "devcontainer.json"), []byte(crlfDC), 0o600))

		_, crlfFixErr, crlfFixCode := runScafctlWithEnvInDir(t, crlfDir, env, "run", "solution", "-f", solPath, "-a", "fix")
		require.Equal(t, exitcode.Success, crlfFixCode, "crlf repo-drift-audit -a fix failed: %s", crlfFixErr)

		crlfFixedBytes, err := os.ReadFile(filepath.Join(crlfDir, ".devcontainer", "devcontainer.json")) //nolint:gosec // reading test sandbox file
		require.NoError(t, err)
		crlfFixed := string(crlfFixedBytes)
		assert.Contains(t, crlfFixed, "\r\n")
		assert.Contains(t, crlfFixed, "// keep CRLF comment\r\n")
		assert.Contains(t, crlfFixed, "devcontainers/go:1-1.24-bookworm")
		assert.Contains(t, crlfFixed, "\"version\": \"1.24\"")
		assert.Contains(t, crlfFixed, "\"GO_VERSION\": \"1.24\"")
		assert.NotContains(t, crlfFixed, "1.23")

		crlfReauditOut, crlfReauditErr, crlfReauditCode := runScafctlWithEnvInDir(t, crlfDir, env, "run", "solution", "-f", solPath)
		require.Equal(t, exitcode.Success, crlfReauditCode, "crlf post-fix re-audit failed:\n%s\n%s", crlfReauditOut, crlfReauditErr)

		if runtime.GOOS != "windows" && os.Geteuid() != 0 {
			unreadableDir := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(unreadableDir, "go.mod"), []byte("module example.com/app\n\ngo 1.24.2\n"), 0o600))
			dockerfile := filepath.Join(unreadableDir, "Dockerfile")
			require.NoError(t, os.WriteFile(dockerfile, []byte("FROM golang:1.22-alpine\n"), 0o000))
			t.Cleanup(func() {
				_ = os.Chmod(dockerfile, 0o600)
			})
			_, readFailErr, readFailCode := runScafctlWithEnvInDir(t, unreadableDir, env, "run", "solution", "-f", solPath)
			require.NotEqual(t, exitcode.Success, readFailCode, "unreadable existing Dockerfile must fail audit")
			assert.NotEmpty(t, readFailErr)
		}
	})

	t.Run("ai-harness-sync resolves OS paths and deep-merges with backup", func(t *testing.T) {
		t.Parallel()

		solPath := filepath.Join(root, "examples", "solutions", "catalog", "ai-harness-sync", "solution.yaml")
		env := offlineCatalogSolutionTestEnv(t, root, "examples/solutions/catalog/ai-harness-sync")
		workDir := t.TempDir()
		userHome := filepath.Join(workDir, "user-home")
		require.NoError(t, os.MkdirAll(userHome, 0o700))

		srcCfgBytes, err := os.ReadFile(filepath.Join(env["XDG_CONFIG_HOME"], "scafctl", "config.yaml")) //nolint:gosec // copying isolated test config
		require.NoError(t, err)
		userScafctlCfgDir := filepath.Join(userHome, ".config", "scafctl")
		require.NoError(t, os.MkdirAll(userScafctlCfgDir, 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(userScafctlCfgDir, "config.yaml"), srcCfgBytes, 0o600))

		env["HOME"] = userHome
		env["USERPROFILE"] = userHome
		env["APPDATA"] = filepath.Join(userHome, "AppData", "Roaming")
		env["XDG_CONFIG_HOME"] = filepath.Join(userHome, ".config")

		existingClaude := "{\n  \"theme\": \"solarized\",\n  \"mcpServers\": {\n    \"personal\": {\n      \"command\": \"my-mcp\"\n    }\n  }\n}\n"
		claudePath := filepath.Join(userHome, ".claude.json")
		require.NoError(t, os.WriteFile(claudePath, []byte(existingClaude), 0o600))

		_, dryErr, dryCode := runScafctlWithEnvInDir(t, workDir, env, "run", "solution", "-f", solPath, "-r", "harness=claude-code", "--dry-run")
		require.Equal(t, exitcode.Success, dryCode, "ai-harness-sync --dry-run failed: %s", dryErr)
		assert.NoFileExists(t, claudePath+".bak")

		syncOut, syncErr, syncCode := runScafctlWithEnvInDir(t, workDir, env, "run", "solution", "-f", solPath, "-r", "harness=claude-code", "-o", "json")
		require.Equal(t, exitcode.Success, syncCode, "ai-harness-sync failed:\n%s\n%s", syncOut, syncErr)
		require.FileExists(t, claudePath+".bak")

		mergedBytes, err := os.ReadFile(claudePath) //nolint:gosec // reading test sandbox file
		require.NoError(t, err)
		var parsed map[string]any
		require.NoError(t, json.Unmarshal(mergedBytes, &parsed))
		assert.Equal(t, "solarized", parsed["theme"])
		mcpServers, ok := parsed["mcpServers"].(map[string]any)
		require.True(t, ok)
		assert.Contains(t, mcpServers, "personal")
		assert.Contains(t, mcpServers, "scafctl")

		// Tracked secret values injected via serverSecrets must reach the config file
		// without appearing in verbose dry-run output or JSON/YAML resolver output.
		const secretToken = "mcp-tracked-secret-98765"
		_, setErr, setCode := runScafctlWithEnvInDir(t, workDir, env, "secrets", "set", "mcp-api-token", secretToken)
		require.Equal(t, exitcode.Success, setCode, "secrets set failed: %s", setErr)

		secretParam := `serverSecrets={"api":{"env":{"API_TOKEN":"mcp-api-token"}}}`
		serverParam := `servers={"api":{"command":"npx","args":["-y","@example/mcp"]}}`

		dryVerboseOut, dryVerboseErr, dryVerboseCode := runScafctlWithEnvInDir(
			t, workDir, env, "run", "solution", "-f", solPath,
			"-r", "harness=claude-code", "-r", "scope=workspace",
			"-r", serverParam, "-r", secretParam,
			"--dry-run", "--verbose",
		)
		require.Equal(t, exitcode.Success, dryVerboseCode, "dry-run --verbose failed:\n%s\n%s", dryVerboseOut, dryVerboseErr)
		assert.NotContains(t, dryVerboseOut, secretToken)
		assert.NotContains(t, dryVerboseErr, secretToken)

		rslvJSONOut, rslvJSONErr, rslvJSONCode := runScafctlWithEnvInDir(
			t, workDir, env, "run", "resolver", "-f", solPath,
			"-r", "harness=claude-code", "-r", "scope=workspace",
			"-r", serverParam, "-r", secretParam,
			"-o", "json",
		)
		require.Equal(t, exitcode.Success, rslvJSONCode, "run resolver -o json failed:\n%s\n%s", rslvJSONOut, rslvJSONErr)
		assert.NotContains(t, rslvJSONOut, secretToken)

		rslvYAMLOut, rslvYAMLErr, rslvYAMLCode := runScafctlWithEnvInDir(
			t, workDir, env, "run", "resolver", "-f", solPath,
			"-r", "harness=claude-code", "-r", "scope=workspace",
			"-r", serverParam, "-r", secretParam,
			"-o", "yaml",
		)
		require.Equal(t, exitcode.Success, rslvYAMLCode, "run resolver -o yaml failed:\n%s\n%s", rslvYAMLOut, rslvYAMLErr)
		assert.NotContains(t, rslvYAMLOut, secretToken)

		applyOut, applyErr, applyCode := runScafctlWithEnvInDir(
			t, workDir, env, "run", "solution", "-f", solPath,
			"-r", "harness=claude-code", "-r", "scope=workspace",
			"-r", serverParam, "-r", secretParam,
			"-o", "json",
		)
		require.Equal(t, exitcode.Success, applyCode, "ai-harness-sync with serverSecrets failed:\n%s\n%s", applyOut, applyErr)
		assert.NotContains(t, applyOut, secretToken)

		wsConfigBytes, err := os.ReadFile(filepath.Join(workDir, ".mcp.json")) //nolint:gosec // reading test sandbox file
		require.NoError(t, err)
		assert.Contains(t, string(wsConfigBytes), secretToken)

		// Existing JSONC credentials on disk must not appear in resolver JSON/YAML output,
		// relative configPath overrides must stay anchored to __cwd with --output-dir,
		// and updating a 0644 config must tighten permissions to 0600.
		const diskSecret = "existing-disk-jsonc-secret-54321"
		customRel := "custom/mcp-settings.json"
		customAbs := filepath.Join(workDir, filepath.FromSlash(customRel))
		require.NoError(t, os.MkdirAll(filepath.Dir(customAbs), 0o750))
		const customJSONC = "// existing JSONC config\n{\n  \"servers\": {\n    \"existing\": {\n      \"command\": \"existing-mcp\",\n      \"env\": { \"TOKEN\": \"" + diskSecret + "\" },\n    },\n  },\n}\n"
		_, initCustomErr, initCustomCode := runScafctlWithEnvInDir(
			t, workDir, env, "run", "provider", "file",
			"operation=write", "onConflict=overwrite", "permissions=0644",
			"path="+customAbs, "content="+customJSONC,
		)
		require.Equal(t, exitcode.Success, initCustomCode, "creating custom JSONC fixture failed: %s", initCustomErr)

		jsoncRslvJSON, jsoncRslvJSONErr, jsoncRslvJSONCode := runScafctlWithEnvInDir(
			t, workDir, env, "run", "resolver", "-f", solPath,
			"-r", "harness=vscode", "-r", "configPath="+customRel,
			"-r", serverParam, "-r", secretParam,
			"-o", "json",
		)
		require.Equal(t, exitcode.Success, jsoncRslvJSONCode, "jsonc run resolver -o json failed:\n%s\n%s", jsoncRslvJSON, jsoncRslvJSONErr)
		assert.NotContains(t, jsoncRslvJSON, diskSecret)
		assert.NotContains(t, jsoncRslvJSON, secretToken)

		jsoncRslvYAML, jsoncRslvYAMLErr, jsoncRslvYAMLCode := runScafctlWithEnvInDir(
			t, workDir, env, "run", "resolver", "-f", solPath,
			"-r", "harness=vscode", "-r", "configPath="+customRel,
			"-r", serverParam, "-r", secretParam,
			"-o", "yaml",
		)
		require.Equal(t, exitcode.Success, jsoncRslvYAMLCode, "jsonc run resolver -o yaml failed:\n%s\n%s", jsoncRslvYAML, jsoncRslvYAMLErr)
		assert.NotContains(t, jsoncRslvYAML, diskSecret)
		assert.NotContains(t, jsoncRslvYAML, secretToken)

		separateOutDir := t.TempDir()
		jsoncApplyOut, jsoncApplyErr, jsoncApplyCode := runScafctlWithEnvInDir(
			t, workDir, env, "run", "solution", "-f", solPath,
			"-a", "sync-mcp-config",
			"--output-dir", separateOutDir,
			"-r", "harness=vscode", "-r", "configPath="+customRel,
			"-r", serverParam, "-r", secretParam,
			"-o", "json",
		)
		require.Equal(t, exitcode.Success, jsoncApplyCode, "jsonc configPath sync via -a sync-mcp-config failed:\n%s\n%s", jsoncApplyOut, jsoncApplyErr)
		assert.NotContains(t, jsoncApplyOut, diskSecret, "existing disk secret must not leak into -a sync-mcp-config JSON output")
		assert.NotContains(t, jsoncApplyOut, secretToken, "tracked secret must not leak into -a sync-mcp-config JSON output")
		assert.NoFileExists(t, filepath.Join(separateOutDir, filepath.FromSlash(customRel)))

		updatedCustom, err := os.ReadFile(customAbs) //nolint:gosec // reading test sandbox file
		require.NoError(t, err)
		assert.Contains(t, string(updatedCustom), diskSecret)
		assert.Contains(t, string(updatedCustom), secretToken)
		if runtime.GOOS != "windows" {
			info, statErr := os.Stat(customAbs)
			require.NoError(t, statErr)
			assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
		}

		// Full run solution (without -a) on existing JSONC configs must not expose
		// disk-derived credentials in either -o json or -o yaml action output.
		for _, outFmt := range []string{"json", "yaml"} {
			fullRel := "custom/full-mcp-" + outFmt + ".json"
			fullAbs := filepath.Join(workDir, filepath.FromSlash(fullRel))
			_, initFullErr, initFullCode := runScafctlWithEnvInDir(
				t, workDir, env, "run", "provider", "file",
				"operation=write", "onConflict=overwrite", "permissions=0644",
				"path="+fullAbs, "content="+customJSONC,
			)
			require.Equal(t, exitcode.Success, initFullCode, "creating full JSONC fixture (%s) failed: %s", outFmt, initFullErr)

			fullOut, fullErr, fullCode := runScafctlWithEnvInDir(
				t, workDir, env, "run", "solution", "-f", solPath,
				"-r", "harness=vscode", "-r", "configPath="+fullRel,
				"-r", serverParam, "-r", secretParam,
				"-o", outFmt,
			)
			require.Equal(t, exitcode.Success, fullCode, "full JSONC run solution -o %s failed:\n%s\n%s", outFmt, fullOut, fullErr)
			assert.Contains(t, fullOut, "overwritten")
			assert.NotContains(t, fullOut, diskSecret, "existing disk secret must not leak into full run solution -o %s output", outFmt)
			assert.NotContains(t, fullOut, secretToken, "tracked secret must not leak into full run solution -o %s output", outFmt)

			updatedFull, readFullErr := os.ReadFile(fullAbs) //nolint:gosec // reading test sandbox file
			require.NoError(t, readFullErr)
			assert.Contains(t, string(updatedFull), diskSecret)
			assert.Contains(t, string(updatedFull), secretToken)
			if runtime.GOOS != "windows" {
				info, statErr := os.Stat(fullAbs)
				require.NoError(t, statErr)
				assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
			}
		}

		// Plain JSON merge on a group/world-readable file must also enforce 0600 permissions.
		plainCfg := filepath.Join(workDir, "plain-permissive.json")
		_, initPlainErr, initPlainCode := runScafctlWithEnvInDir(
			t, workDir, env, "run", "provider", "file",
			"operation=write", "onConflict=overwrite", "permissions=0644",
			"path="+plainCfg, "content={\"mcpServers\":{\"other\":{\"command\":\"other\"}}}\n",
		)
		require.Equal(t, exitcode.Success, initPlainCode, "creating plain JSON fixture failed: %s", initPlainErr)
		if runtime.GOOS != "windows" {
			beforeInfo, statErr := os.Stat(plainCfg)
			require.NoError(t, statErr)
			require.NotZero(t, beforeInfo.Mode().Perm()&0o077, "fixture should start readable beyond owner")
		}
		_, plainErr, plainCode := runScafctlWithEnvInDir(
			t, workDir, env, "run", "solution", "-f", solPath,
			"-r", "harness=claude-code", "-r", "configPath=plain-permissive.json",
			"-r", serverParam, "-r", secretParam,
			"-o", "json",
		)
		require.Equal(t, exitcode.Success, plainCode, "plain permissive merge failed: %s", plainErr)
		if runtime.GOOS != "windows" {
			info, statErr := os.Stat(plainCfg)
			require.NoError(t, statErr)
			assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
		}
	})
}

func extractWorkflowStepRun(t *testing.T, wfDoc map[string]any, jobID, stepName, stepID string) string {
	t.Helper()

	jobs, ok := wfDoc["jobs"].(map[string]any)
	require.True(t, ok)
	jobMap, ok := jobs[jobID].(map[string]any)
	require.True(t, ok, "missing job %s", jobID)
	rawSteps, ok := jobMap["steps"].([]any)
	require.True(t, ok, "missing steps in job %s", jobID)
	for _, rawStep := range rawSteps {
		stepMap, isMap := rawStep.(map[string]any)
		require.True(t, isMap)
		if stepID != "" && stepMap["id"] == stepID {
			run, hasRun := stepMap["run"].(string)
			require.True(t, hasRun, "step id %s missing run", stepID)
			return run
		}
		if stepName != "" && stepMap["name"] == stepName {
			run, hasRun := stepMap["run"].(string)
			require.True(t, hasRun, "step %s missing run", stepName)
			return run
		}
	}
	require.FailNow(t, "workflow step not found", "job=%s name=%s id=%s", jobID, stepName, stepID)
	return ""
}

func runGitFixtureCmd(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "git %v failed: %s", args, string(out))
	return strings.TrimSpace(string(out))
}

type mockCatalogRegistryState struct {
	TokenCode        string
	TokenBody        string
	LatestCode       string
	LatestVersion    string
	LatestCommit     string
	LatestDirty      string
	LatestDigest     string
	Unsigned         bool
	UnsignedDigest   string
	TreeOutput       string
	TreeFail         bool
	RawLatestBody    string
	InspectLatestRC  string
	InspectLatestVer string
	InspectTagFail   string
	ForceLatestFalse bool
	ExistingTags     []string
}

func TestCatalogSolutionsPublishWorkflowScript(t *testing.T) {
	t.Parallel()

	if runtime.GOOS == "windows" {
		t.Skip("workflow bash script tests require a POSIX shell")
	}
	for _, tool := range []string{"bash", "git", "jq", "openssl"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not available on PATH: %v", tool, err)
		}
	}

	root := findProjectRoot()
	publishBytes, err := os.ReadFile(filepath.Join(root, ".github", "workflows", "publish-tutorials.yml")) //nolint:gosec // reading workflow fixture
	require.NoError(t, err)
	var publishDoc map[string]any
	require.NoError(t, yaml.Unmarshal(publishBytes, &publishDoc))

	validateScript := extractWorkflowStepRun(t, publishDoc, "validate", "Validate and test catalog solutions", "")
	pushScript := extractWorkflowStepRun(t, publishDoc, "publish", "", "push")
	refsScript := extractWorkflowStepRun(t, publishDoc, "publish", "", "publish-refs")

	type fixtureRepo struct {
		repoDir    string
		runnerTemp string
		stateDir   string
		binDir     string
		firstSHA   string
		secondSHA  string
	}

	setupFixture := func(t *testing.T, manifestContent string, solVersions map[string]string) fixtureRepo {
		t.Helper()
		base := t.TempDir()
		repoDir := filepath.Join(base, "repo")
		runnerTemp := filepath.Join(base, "runner-temp")
		stateDir := filepath.Join(base, "state")
		binDir := filepath.Join(base, "bin")
		for _, dir := range []string{repoDir, runnerTemp, stateDir, binDir} {
			require.NoError(t, os.MkdirAll(dir, 0o700))
		}

		parseReferrersScript, readRefErr := os.ReadFile(filepath.Join(root, ".github", "workflows", "scripts", "parse-referrers.sh")) //nolint:gosec // reading workflow script fixture
		require.NoError(t, readRefErr)
		require.NoError(t, os.MkdirAll(filepath.Join(repoDir, ".github", "workflows", "scripts"), 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(repoDir, ".github", "workflows", "scripts", "parse-referrers.sh"), parseReferrersScript, 0o600))

		runGitFixtureCmd(t, repoDir, "init")
		runGitFixtureCmd(t, repoDir, "config", "user.name", "Test User")
		runGitFixtureCmd(t, repoDir, "config", "user.email", "test@example.com")

		manifestRel := filepath.Join("examples", "solutions", "catalog", "catalog-manifest.txt")
		require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(repoDir, manifestRel)), 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(repoDir, manifestRel), []byte(manifestContent), 0o600))

		solPaths := map[string]string{
			"hello-world":       filepath.Join("examples", "solutions", "hello-world", "solution.yaml"),
			"scafctl-tutorials": filepath.Join("examples", "solutions", "tutorials", "solution.yaml"),
		}
		for name, rel := range solPaths {
			ver := solVersions[name]
			if ver == "" {
				ver = "0.1.0"
			}
			abs := filepath.Join(repoDir, rel)
			require.NoError(t, os.MkdirAll(filepath.Dir(abs), 0o700))
			content := fmt.Sprintf("apiVersion: scafctl.io/v1\nkind: Solution\nmetadata:\n  name: %s\n  version: %s\n", name, ver)
			require.NoError(t, os.WriteFile(abs, []byte(content), 0o600))
		}

		runGitFixtureCmd(t, repoDir, "add", ".")
		runGitFixtureCmd(t, repoDir, "commit", "-m", "initial catalog solutions")
		firstSHA := runGitFixtureCmd(t, repoDir, "rev-parse", "--short", "HEAD")

		// Modify only scafctl-tutorials payload without bumping metadata.version.
		tutReadme := filepath.Join(repoDir, "examples", "solutions", "tutorials", "README.md")
		require.NoError(t, os.WriteFile(tutReadme, []byte("# Updated tutorial lab\n"), 0o600))
		runGitFixtureCmd(t, repoDir, "add", ".")
		runGitFixtureCmd(t, repoDir, "commit", "-m", "update tutorial lab")
		secondSHA := runGitFixtureCmd(t, repoDir, "rev-parse", "--short", "HEAD")

		stubDir := filepath.Join(root, "tests", "integration", "testdata", "catalog-publish")
		require.NoError(t, os.Symlink(filepath.Join(stubDir, "curl"), filepath.Join(binDir, "curl")))
		require.NoError(t, os.Symlink(filepath.Join(stubDir, "cosign"), filepath.Join(binDir, "cosign")))
		require.NoError(t, os.Symlink(filepath.Join(stubDir, "scafctl"), filepath.Join(runnerTemp, "scafctl")))

		return fixtureRepo{
			repoDir:    repoDir,
			runnerTemp: runnerTemp,
			stateDir:   stateDir,
			binDir:     binDir,
			firstSHA:   firstSHA,
			secondSHA:  secondSHA,
		}
	}

	writeRegistryState := func(t *testing.T, stateDir, sol string, st mockCatalogRegistryState) {
		t.Helper()
		if st.TokenCode != "" {
			require.NoError(t, os.WriteFile(filepath.Join(stateDir, sol+".token_code"), []byte(st.TokenCode), 0o600))
		}
		if st.TokenBody != "" {
			require.NoError(t, os.WriteFile(filepath.Join(stateDir, sol+".token_body"), []byte(st.TokenBody), 0o600))
		}
		if st.LatestCode != "" {
			require.NoError(t, os.WriteFile(filepath.Join(stateDir, sol+".latest_code"), []byte(st.LatestCode), 0o600))
		}
		if st.RawLatestBody != "" {
			require.NoError(t, os.WriteFile(filepath.Join(stateDir, sol+".latest_body"), []byte(st.RawLatestBody), 0o600))
		} else {
			switch st.LatestCode {
			case "200":
				anns := map[string]string{
					"org.opencontainers.image.version": st.LatestVersion,
					"dev.scafctl.build.commit":         st.LatestCommit,
				}
				if st.LatestDirty != "" {
					anns["dev.scafctl.build.dirty"] = st.LatestDirty
				}
				doc := map[string]any{"annotations": anns}
				raw, encErr := json.Marshal(doc)
				require.NoError(t, encErr)
				require.NoError(t, os.WriteFile(filepath.Join(stateDir, sol+".latest_body"), raw, 0o600))
			case "403":
				require.NoError(t, os.WriteFile(filepath.Join(stateDir, sol+".latest_body"), []byte(`{"errors":[{"code":"DENIED"}]}`), 0o600))
			}
		}
		if st.LatestDigest != "" {
			require.NoError(t, os.WriteFile(filepath.Join(stateDir, sol+".latest_digest"), []byte(st.LatestDigest), 0o600))
		}
		if st.Unsigned {
			require.NoError(t, os.WriteFile(filepath.Join(stateDir, sol+".unsigned"), []byte("1"), 0o600))
		}
		if st.UnsignedDigest != "" {
			require.NoError(t, os.WriteFile(filepath.Join(stateDir, sol+".unsigned_digest"), []byte(st.UnsignedDigest+"\n"), 0o600))
		}
		if st.TreeOutput != "" {
			require.NoError(t, os.WriteFile(filepath.Join(stateDir, sol+".tree_output"), []byte(st.TreeOutput), 0o600))
		}
		if st.TreeFail {
			require.NoError(t, os.WriteFile(filepath.Join(stateDir, sol+".tree_fail"), []byte("1"), 0o600))
		}
		if st.InspectLatestRC != "" {
			require.NoError(t, os.WriteFile(filepath.Join(stateDir, sol+".inspect_latest_rc"), []byte(st.InspectLatestRC), 0o600))
		}
		if st.InspectLatestVer != "" {
			require.NoError(t, os.WriteFile(filepath.Join(stateDir, sol+".inspect_latest_ver"), []byte(st.InspectLatestVer), 0o600))
		}
		if st.InspectTagFail != "" {
			require.NoError(t, os.WriteFile(filepath.Join(stateDir, sol+".inspect_tag_fail"), []byte(st.InspectTagFail), 0o600))
		}
		if st.ForceLatestFalse {
			require.NoError(t, os.WriteFile(filepath.Join(stateDir, sol+".force_latest_false"), []byte("1"), 0o600))
		}
		if len(st.ExistingTags) > 0 {
			require.NoError(t, os.WriteFile(filepath.Join(stateDir, sol+".existing_tags"), []byte(strings.Join(st.ExistingTags, "\n")+"\n"), 0o600))
		}
	}

	runWorkflowBash := func(t *testing.T, fx fixtureRepo, script string, extraEnv map[string]string) (string, string, int) {
		t.Helper()
		ghOut := filepath.Join(fx.runnerTemp, "github-output.txt")
		require.NoError(t, os.WriteFile(ghOut, nil, 0o600))
		env := mergeSubprocessEnv(os.Environ(), map[string]string{
			"PATH":           fx.binDir + string(os.PathListSeparator) + os.Getenv("PATH"),
			"RUNNER_TEMP":    fx.runnerTemp,
			"MOCK_STATE_DIR": fx.stateDir,
			"GITHUB_OUTPUT":  ghOut,
			"MANIFEST_FILE":  "examples/solutions/catalog/catalog-manifest.txt",
			"REGISTRY_USER":  "octocat",
			"REGISTRY_TOKEN": "token",
			"REPO_OWNER":     "oakwood-commons",
			"INPUT_SOLUTION": "",
			"INPUT_VERSION":  "",
			"INPUT_FORCE":    "false",
		}, false)
		env = mergeSubprocessEnv(env, extraEnv, false)

		cmd := exec.CommandContext(t.Context(), "bash", "-c", script) //nolint:gosec // executing workflow bash step in isolated test
		cmd.Dir = fx.repoDir
		cmd.Env = env
		out, runErr := cmd.CombinedOutput()
		rc := 0
		if runErr != nil {
			var exitErr *exec.ExitError
			if errors.As(runErr, &exitErr) {
				rc = exitErr.ExitCode()
			} else {
				rc = 1
			}
		}
		ghBytes, readErr := os.ReadFile(ghOut) //nolint:gosec // reading temp GITHUB_OUTPUT fixture
		require.NoError(t, readErr)
		return string(out), string(ghBytes), rc
	}

	defaultManifest := "hello-world examples/solutions/hello-world/solution.yaml\nscafctl-tutorials examples/solutions/tutorials/solution.yaml\n"

	t.Run("validate job checks all manifest entries and rejects invalid entries", func(t *testing.T) {
		t.Parallel()
		fx := setupFixture(t, defaultManifest, nil)
		out, _, rc := runWorkflowBash(t, fx, validateScript, nil)
		require.Equal(t, 0, rc, out)
		calls, readErr := os.ReadFile(filepath.Join(fx.stateDir, "calls.log")) //nolint:gosec // test log
		require.NoError(t, readErr)
		assert.Contains(t, string(calls), "validate --strict -f examples/solutions/hello-world/solution.yaml")
		assert.Contains(t, string(calls), "validate --strict -f examples/solutions/tutorials/solution.yaml")
		assert.Contains(t, string(calls), "test -f examples/solutions/tutorials/solution.yaml")

		badCases := []struct {
			name     string
			manifest string
			versions map[string]string
			solBody  string
			wantErr  string
		}{
			{
				name:     "extra token",
				manifest: "hello-world examples/solutions/hello-world/solution.yaml extra-token\n",
				wantErr:  "Invalid manifest entry",
			},
			{
				name:     "invalid solution name",
				manifest: "Bad_Name examples/solutions/hello-world/solution.yaml\n",
				wantErr:  "Invalid catalog solution name",
			},
			{
				name:     "missing solution file",
				manifest: "hello-world examples/solutions/does-not-exist/solution.yaml\n",
				wantErr:  "Catalog solution file not found",
			},
			{
				name:     "prerelease metadata.version",
				manifest: "hello-world examples/solutions/hello-world/solution.yaml\n",
				versions: map[string]string{"hello-world": "0.1.0-rc.1"},
				wantErr:  "must be stable semver X.Y.Z",
			},
			{
				name:     "name mismatch",
				manifest: "hello-world examples/solutions/tutorials/solution.yaml\n",
				wantErr:  "does not match metadata.name",
			},
			{
				name:     "empty manifest",
				manifest: "# comments only\n\n",
				wantErr:  "No catalog solutions found",
			},
		}
		for _, bc := range badCases {
			t.Run(bc.name, func(t *testing.T) {
				t.Parallel()
				badFx := setupFixture(t, bc.manifest, bc.versions)
				badOut, _, badRC := runWorkflowBash(t, badFx, validateScript, nil)
				assert.NotEqual(t, 0, badRC)
				assert.Contains(t, badOut, bc.wantErr)
			})
		}
	})

	t.Run("skips unchanged solutions and exits 0 cleanly when nothing changed", func(t *testing.T) {
		t.Parallel()
		fx := setupFixture(t, defaultManifest, nil)
		writeRegistryState(t, fx.stateDir, "hello-world", mockCatalogRegistryState{
			LatestCode: "200", LatestVersion: "0.1.0", LatestCommit: fx.firstSHA,
			InspectLatestRC: "0", InspectLatestVer: "0.1.0",
		})
		writeRegistryState(t, fx.stateDir, "scafctl-tutorials", mockCatalogRegistryState{
			LatestCode: "200", LatestVersion: "0.1.0", LatestCommit: fx.secondSHA,
			InspectLatestRC: "0", InspectLatestVer: "0.1.0",
		})

		out, _, rc := runWorkflowBash(t, fx, pushScript, nil)
		require.Equal(t, 0, rc, out)
		assert.Contains(t, out, fmt.Sprintf("Skipping hello-world: unchanged since 0.1.0 (%s)", fx.firstSHA))
		assert.Contains(t, out, fmt.Sprintf("Skipping scafctl-tutorials: unchanged since 0.1.0 (%s)", fx.secondSHA))
		assert.Contains(t, out, "All catalog solutions are up to date -- nothing to publish.")

		calls, readErr := os.ReadFile(filepath.Join(fx.stateDir, "calls.log")) //nolint:gosec // test log
		require.NoError(t, readErr)
		assert.NotContains(t, string(calls), "package solution")
		assert.NotContains(t, string(calls), "catalog push")

		_, refsOut, refsRC := runWorkflowBash(t, fx, refsScript, nil)
		require.Equal(t, 0, refsRC)
		assert.Contains(t, refsOut, "image-refs=[]")
	})

	t.Run("re-queues unsigned unchanged :latest digest for signing without repackaging", func(t *testing.T) {
		t.Parallel()
		fx := setupFixture(t, defaultManifest, nil)
		unsignedDigest := "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		writeRegistryState(t, fx.stateDir, "hello-world", mockCatalogRegistryState{
			LatestCode: "200", LatestVersion: "0.1.0", LatestCommit: fx.firstSHA,
			InspectLatestRC: "0", InspectLatestVer: "0.1.0",
		})
		writeRegistryState(t, fx.stateDir, "scafctl-tutorials", mockCatalogRegistryState{
			LatestCode: "200", LatestVersion: "0.1.0", LatestCommit: fx.secondSHA,
			LatestDigest: unsignedDigest, Unsigned: true,
			InspectLatestRC: "0", InspectLatestVer: "0.1.0",
		})

		out, _, rc := runWorkflowBash(t, fx, pushScript, nil)
		require.Equal(t, 0, rc, out)
		assert.Contains(t, out, fmt.Sprintf("Skipping hello-world: unchanged since 0.1.0 (%s)", fx.firstSHA))
		assert.Contains(t, out, fmt.Sprintf("Re-queuing scafctl-tutorials: unchanged since 0.1.0 (%s) but %s lacks a valid signature", fx.secondSHA, unsignedDigest))
		assert.Contains(t, out, "All catalog solutions are up to date (re-queued 1 unsigned digest(s) for signing).")

		calls, readErr := os.ReadFile(filepath.Join(fx.stateDir, "calls.log")) //nolint:gosec // test log
		require.NoError(t, readErr)
		assert.NotContains(t, string(calls), "package solution")
		assert.NotContains(t, string(calls), "catalog push")

		_, refsOut, refsRC := runWorkflowBash(t, fx, refsScript, nil)
		require.Equal(t, 0, refsRC)
		assert.Contains(t, refsOut, "ghcr.io/oakwood-commons/solutions/scafctl-tutorials@"+unsignedDigest)
		assert.NotContains(t, refsOut, "hello-world@")
	})

	t.Run("re-queues unchanged :latest digest when SBOM referrer signature is missing or cosign tree fails", func(t *testing.T) {
		t.Parallel()
		fx := setupFixture(t, defaultManifest, nil)
		primaryDigest := "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
		sbomDigest := "sha256:cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
		sigDigest := "sha256:dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd"
		treeWithSBOM := fmt.Sprintf(
			"Supply Chain Security Related artifacts: ghcr.io/oakwood-commons/solutions/scafctl-tutorials@%s\n"+
				"├── 📦 SBOMs for an image tag\n"+
				"   └── %s\n"+
				"└── 🔐 Signatures for an image tag\n"+
				"   └── %s\n",
			primaryDigest, sbomDigest, sigDigest,
		)
		writeRegistryState(t, fx.stateDir, "hello-world", mockCatalogRegistryState{
			LatestCode: "200", LatestVersion: "0.1.0", LatestCommit: fx.firstSHA,
			LatestDigest: primaryDigest, TreeOutput: treeWithSBOM,
			InspectLatestRC: "0", InspectLatestVer: "0.1.0",
		})
		writeRegistryState(t, fx.stateDir, "scafctl-tutorials", mockCatalogRegistryState{
			LatestCode: "200", LatestVersion: "0.1.0", LatestCommit: fx.secondSHA,
			LatestDigest: primaryDigest, TreeOutput: treeWithSBOM, UnsignedDigest: sbomDigest,
			InspectLatestRC: "0", InspectLatestVer: "0.1.0",
		})

		out, _, rc := runWorkflowBash(t, fx, pushScript, nil)
		require.Equal(t, 0, rc, out)
		assert.Contains(t, out, fmt.Sprintf("Skipping hello-world: unchanged since 0.1.0 (%s)", fx.firstSHA))
		assert.Contains(t, out, fmt.Sprintf("Re-queuing scafctl-tutorials: unchanged since 0.1.0 (%s) but %s lacks a valid signature", fx.secondSHA, primaryDigest))

		calls, readErr := os.ReadFile(filepath.Join(fx.stateDir, "calls.log")) //nolint:gosec // test log
		require.NoError(t, readErr)
		assert.NotContains(t, string(calls), "package solution")
		assert.NotContains(t, string(calls), "catalog push")
		assert.Contains(t, string(calls), "cosign verify")
		assert.Contains(t, string(calls), "@"+sbomDigest)
		assert.NotContains(t, string(calls), "@"+sigDigest)

		_, refsOut, refsRC := runWorkflowBash(t, fx, refsScript, nil)
		require.Equal(t, 0, refsRC)
		assert.Contains(t, refsOut, "ghcr.io/oakwood-commons/solutions/scafctl-tutorials@"+primaryDigest)
		assert.NotContains(t, refsOut, "hello-world@")

		fxTreeFail := setupFixture(t, "hello-world examples/solutions/hello-world/solution.yaml\n", nil)
		writeRegistryState(t, fxTreeFail.stateDir, "hello-world", mockCatalogRegistryState{
			LatestCode: "200", LatestVersion: "0.1.0", LatestCommit: fxTreeFail.secondSHA,
			LatestDigest: primaryDigest, TreeFail: true,
			InspectLatestRC: "0", InspectLatestVer: "0.1.0",
		})
		outTreeFail, _, rcTreeFail := runWorkflowBash(t, fxTreeFail, pushScript, nil)
		require.Equal(t, 0, rcTreeFail, outTreeFail)
		assert.Contains(t, outTreeFail, "Re-queuing hello-world:")
	})

	t.Run("publishes changed solution with auto-incremented patch skipping colliding tags", func(t *testing.T) {
		t.Parallel()
		fx := setupFixture(t, defaultManifest, nil)
		writeRegistryState(t, fx.stateDir, "hello-world", mockCatalogRegistryState{
			LatestCode: "200", LatestVersion: "0.1.0", LatestCommit: fx.secondSHA,
			InspectLatestRC: "0", InspectLatestVer: "0.1.0",
		})
		writeRegistryState(t, fx.stateDir, "scafctl-tutorials", mockCatalogRegistryState{
			LatestCode: "200", LatestVersion: "0.1.0", LatestCommit: fx.firstSHA,
			InspectLatestRC: "0", InspectLatestVer: "0.1.0",
			ExistingTags: []string{"0.1.0", "0.1.1"},
		})

		out, _, rc := runWorkflowBash(t, fx, pushScript, nil)
		require.Equal(t, 0, rc, out)
		assert.Contains(t, out, fmt.Sprintf("Skipping hello-world: unchanged since 0.1.0 (%s)", fx.secondSHA))

		calls, readErr := os.ReadFile(filepath.Join(fx.stateDir, "calls.log")) //nolint:gosec // test log
		require.NoError(t, readErr)
		assert.Contains(t, string(calls), "package solution -f examples/solutions/tutorials/solution.yaml --version 0.1.2")
		assert.Contains(t, string(calls), "catalog push scafctl-tutorials@0.1.2 --kind solution --origin built -c ghcr.io/oakwood-commons -o json --latest")
		assert.NotContains(t, string(calls), "catalog push hello-world@")

		_, refsOut, refsRC := runWorkflowBash(t, fx, refsScript, nil)
		require.Equal(t, 0, refsRC)
		assert.Contains(t, refsOut, "ghcr.io/oakwood-commons/solutions/scafctl-tutorials@sha256:")
		assert.NotContains(t, refsOut, "hello-world@sha256:")
	})

	t.Run("publishes brand-new solutions on 404 or 403 DENIED at metadata.version", func(t *testing.T) {
		t.Parallel()
		fx := setupFixture(t, defaultManifest, map[string]string{
			"hello-world":       "0.1.0",
			"scafctl-tutorials": "0.2.0",
		})
		writeRegistryState(t, fx.stateDir, "hello-world", mockCatalogRegistryState{
			LatestCode: "403", InspectLatestRC: "4",
		})
		writeRegistryState(t, fx.stateDir, "scafctl-tutorials", mockCatalogRegistryState{
			TokenCode: "403", TokenBody: `{"errors":[{"code":"DENIED"}]}`, InspectLatestRC: "4",
		})

		out, _, rc := runWorkflowBash(t, fx, pushScript, nil)
		require.Equal(t, 0, rc, out)
		calls, readErr := os.ReadFile(filepath.Join(fx.stateDir, "calls.log")) //nolint:gosec // test log
		require.NoError(t, readErr)
		assert.Contains(t, string(calls), "catalog push hello-world@0.1.0 --kind solution --origin built -c ghcr.io/oakwood-commons -o json --latest")
		assert.Contains(t, string(calls), "catalog push scafctl-tutorials@0.2.0 --kind solution --origin built -c ghcr.io/oakwood-commons -o json --latest")
	})

	t.Run("honors multi-digit metadata.version bumps above published stable", func(t *testing.T) {
		t.Parallel()
		fx := setupFixture(t, "scafctl-tutorials examples/solutions/tutorials/solution.yaml\n", map[string]string{
			"scafctl-tutorials": "0.10.0",
		})
		writeRegistryState(t, fx.stateDir, "scafctl-tutorials", mockCatalogRegistryState{
			LatestCode: "200", LatestVersion: "0.2.0", LatestCommit: fx.secondSHA,
			InspectLatestRC: "0", InspectLatestVer: "0.2.0",
		})

		out, _, rc := runWorkflowBash(t, fx, pushScript, nil)
		require.Equal(t, 0, rc, out)
		calls, readErr := os.ReadFile(filepath.Join(fx.stateDir, "calls.log")) //nolint:gosec // test log
		require.NoError(t, readErr)
		assert.Contains(t, string(calls), "catalog push scafctl-tutorials@0.10.0 --kind solution --origin built -c ghcr.io/oakwood-commons -o json --latest")
	})

	t.Run("does not skip prerelease :latest and ignores prerelease inspect fallback", func(t *testing.T) {
		t.Parallel()
		fx := setupFixture(t, "scafctl-tutorials examples/solutions/tutorials/solution.yaml\n", nil)
		writeRegistryState(t, fx.stateDir, "scafctl-tutorials", mockCatalogRegistryState{
			LatestCode: "200", LatestVersion: "0.1.0-main.5.1", LatestCommit: fx.secondSHA,
			InspectLatestRC: "0", InspectLatestVer: "0.1.0",
		})

		out, _, rc := runWorkflowBash(t, fx, pushScript, nil)
		require.Equal(t, 0, rc, out)
		calls, readErr := os.ReadFile(filepath.Join(fx.stateDir, "calls.log")) //nolint:gosec // test log
		require.NoError(t, readErr)
		assert.Contains(t, string(calls), "catalog push scafctl-tutorials@0.1.1")

		// When only prerelease tags exist, catalog inspect returns prerelease; publish metadata.version 0.1.0.
		fxOnlyPre := setupFixture(t, "scafctl-tutorials examples/solutions/tutorials/solution.yaml\n", nil)
		writeRegistryState(t, fxOnlyPre.stateDir, "scafctl-tutorials", mockCatalogRegistryState{
			LatestCode: "200", LatestVersion: "0.1.0-main.5.1", LatestCommit: fxOnlyPre.secondSHA,
			InspectLatestRC: "0", InspectLatestVer: "0.1.0-main.5.1",
		})
		outPre, _, rcPre := runWorkflowBash(t, fxOnlyPre, pushScript, nil)
		require.Equal(t, 0, rcPre, outPre)
		callsPre, readPreErr := os.ReadFile(filepath.Join(fxOnlyPre.stateDir, "calls.log")) //nolint:gosec // test log
		require.NoError(t, readPreErr)
		assert.Contains(t, string(callsPre), "catalog push scafctl-tutorials@0.1.0 --kind solution --origin built -c ghcr.io/oakwood-commons -o json --latest")
	})

	t.Run("publishes when dev.scafctl.build.commit is missing, dirty, or not an ancestor", func(t *testing.T) {
		t.Parallel()
		fxMissing := setupFixture(t, "hello-world examples/solutions/hello-world/solution.yaml\n", nil)
		writeRegistryState(t, fxMissing.stateDir, "hello-world", mockCatalogRegistryState{
			LatestCode: "200", LatestVersion: "0.1.0", LatestCommit: "",
			InspectLatestRC: "0", InspectLatestVer: "0.1.0",
		})
		outMissing, _, rcMissing := runWorkflowBash(t, fxMissing, pushScript, nil)
		require.Equal(t, 0, rcMissing, outMissing)
		callsMissing, errMissing := os.ReadFile(filepath.Join(fxMissing.stateDir, "calls.log")) //nolint:gosec // test log
		require.NoError(t, errMissing)
		assert.Contains(t, string(callsMissing), "catalog push hello-world@0.1.1")

		fxDirty := setupFixture(t, "hello-world examples/solutions/hello-world/solution.yaml\n", nil)
		writeRegistryState(t, fxDirty.stateDir, "hello-world", mockCatalogRegistryState{
			LatestCode: "200", LatestVersion: "0.1.0", LatestCommit: fxDirty.secondSHA, LatestDirty: "true",
			InspectLatestRC: "0", InspectLatestVer: "0.1.0",
		})
		outDirty, _, rcDirty := runWorkflowBash(t, fxDirty, pushScript, nil)
		require.Equal(t, 0, rcDirty, outDirty)
		callsDirty, errDirty := os.ReadFile(filepath.Join(fxDirty.stateDir, "calls.log")) //nolint:gosec // test log
		require.NoError(t, errDirty)
		assert.Contains(t, string(callsDirty), "catalog push hello-world@0.1.1")

		fxNonAnc := setupFixture(t, "hello-world examples/solutions/hello-world/solution.yaml\n", nil)
		writeRegistryState(t, fxNonAnc.stateDir, "hello-world", mockCatalogRegistryState{
			LatestCode: "200", LatestVersion: "0.1.0", LatestCommit: "deadbeef",
			InspectLatestRC: "0", InspectLatestVer: "0.1.0",
		})
		outNonAnc, _, rcNonAnc := runWorkflowBash(t, fxNonAnc, pushScript, nil)
		require.Equal(t, 0, rcNonAnc, outNonAnc)
		callsNonAnc, errNonAnc := os.ReadFile(filepath.Join(fxNonAnc.stateDir, "calls.log")) //nolint:gosec // test log
		require.NoError(t, errNonAnc)
		assert.Contains(t, string(callsNonAnc), "catalog push hello-world@0.1.1")
	})

	t.Run("INPUT_FORCE, INPUT_SOLUTION filtering, and filter mismatch", func(t *testing.T) {
		t.Parallel()
		fx := setupFixture(t, defaultManifest, nil)
		writeRegistryState(t, fx.stateDir, "hello-world", mockCatalogRegistryState{
			LatestCode: "200", LatestVersion: "0.1.0", LatestCommit: fx.secondSHA,
			InspectLatestRC: "0", InspectLatestVer: "0.1.0",
		})
		writeRegistryState(t, fx.stateDir, "scafctl-tutorials", mockCatalogRegistryState{
			LatestCode: "200", LatestVersion: "0.1.0", LatestCommit: fx.firstSHA,
			InspectLatestRC: "0", InspectLatestVer: "0.1.0",
		})

		// Filter to a single unchanged solution with force=true; sibling is untouched.
		out, _, rc := runWorkflowBash(t, fx, pushScript, map[string]string{
			"INPUT_SOLUTION": "hello-world",
			"INPUT_FORCE":    "true",
		})
		require.Equal(t, 0, rc, out)
		calls, readErr := os.ReadFile(filepath.Join(fx.stateDir, "calls.log")) //nolint:gosec // test log
		require.NoError(t, readErr)
		assert.Contains(t, string(calls), "catalog push hello-world@0.1.1 --kind solution --origin built -c ghcr.io/oakwood-commons -o json --latest")
		assert.NotContains(t, string(calls), "scafctl-tutorials@")

		mismatchOut, _, mismatchRC := runWorkflowBash(t, fx, pushScript, map[string]string{"INPUT_SOLUTION": "does-not-exist"})
		assert.NotEqual(t, 0, mismatchRC)
		assert.Contains(t, mismatchOut, "No catalog solutions matched manifest filter")
	})

	t.Run("INPUT_VERSION override forces version, sets --latest accurately, and scopes to scafctl-tutorials", func(t *testing.T) {
		t.Parallel()
		fx := setupFixture(t, defaultManifest, nil)
		writeRegistryState(t, fx.stateDir, "hello-world", mockCatalogRegistryState{
			LatestCode: "404", InspectLatestRC: "4",
		})
		writeRegistryState(t, fx.stateDir, "scafctl-tutorials", mockCatalogRegistryState{
			LatestCode: "200", LatestVersion: "0.5.0", LatestCommit: fx.secondSHA,
			InspectLatestRC: "0", InspectLatestVer: "0.5.0",
		})

		// Override below BASE_STABLE pushes scafctl-tutorials with --force without --latest; hello-world is skipped by default filter.
		outLow, _, rcLow := runWorkflowBash(t, fx, pushScript, map[string]string{"INPUT_VERSION": "0.4.0"})
		require.Equal(t, 0, rcLow, outLow)
		callsLow, errLow := os.ReadFile(filepath.Join(fx.stateDir, "calls.log")) //nolint:gosec // test log
		require.NoError(t, errLow)
		assert.Contains(t, string(callsLow), "catalog push scafctl-tutorials@0.4.0 --kind solution --origin built -c ghcr.io/oakwood-commons -o json --force\n")
		assert.NotContains(t, string(callsLow), "hello-world@")

		// Prerelease override >= BASE_STABLE pushes with --force and without --latest.
		require.NoError(t, os.WriteFile(filepath.Join(fx.stateDir, "calls.log"), nil, 0o600))
		outPre, _, rcPre := runWorkflowBash(t, fx, pushScript, map[string]string{"INPUT_VERSION": "0.6.0-rc.1"})
		require.Equal(t, 0, rcPre, outPre)
		callsPre, errPre := os.ReadFile(filepath.Join(fx.stateDir, "calls.log")) //nolint:gosec // test log
		require.NoError(t, errPre)
		assert.Contains(t, string(callsPre), "catalog push scafctl-tutorials@0.6.0-rc.1 --kind solution --origin built -c ghcr.io/oakwood-commons -o json --force\n")

		// Equality override == BASE_STABLE pushes with --force --latest.
		require.NoError(t, os.WriteFile(filepath.Join(fx.stateDir, "calls.log"), nil, 0o600))
		outEq, _, rcEq := runWorkflowBash(t, fx, pushScript, map[string]string{"INPUT_VERSION": "0.5.0"})
		require.Equal(t, 0, rcEq, outEq)
		callsEq, errEq := os.ReadFile(filepath.Join(fx.stateDir, "calls.log")) //nolint:gosec // test log
		require.NoError(t, errEq)
		assert.Contains(t, string(callsEq), "catalog push scafctl-tutorials@0.5.0 --kind solution --origin built -c ghcr.io/oakwood-commons -o json --force --latest")

		// Override above BASE_STABLE pushes with --force --latest.
		require.NoError(t, os.WriteFile(filepath.Join(fx.stateDir, "calls.log"), nil, 0o600))
		outHigh, _, rcHigh := runWorkflowBash(t, fx, pushScript, map[string]string{"INPUT_VERSION": "v0.6.0"})
		require.Equal(t, 0, rcHigh, outHigh)
		callsHigh, errHigh := os.ReadFile(filepath.Join(fx.stateDir, "calls.log")) //nolint:gosec // test log
		require.NoError(t, errHigh)
		assert.Contains(t, string(callsHigh), "catalog push scafctl-tutorials@0.6.0 --kind solution --origin built -c ghcr.io/oakwood-commons -o json --force --latest")

		// Invalid semver override fails fast.
		outBad, _, rcBad := runWorkflowBash(t, fx, pushScript, map[string]string{"INPUT_VERSION": "not-semver"})
		assert.NotEqual(t, 0, rcBad)
		assert.Contains(t, outBad, "Invalid scafctl-tutorials solution version override")
	})

	t.Run("publish failure paths and partial-failure publish-refs preservation", func(t *testing.T) {
		t.Parallel()

		t.Run("empty manifest fails", func(t *testing.T) {
			t.Parallel()
			fx := setupFixture(t, "# empty\n", nil)
			out, _, rc := runWorkflowBash(t, fx, pushScript, nil)
			assert.NotEqual(t, 0, rc)
			assert.Contains(t, out, "No catalog solutions found")
		})

		t.Run("manifest name mismatch fails before package", func(t *testing.T) {
			t.Parallel()
			fx := setupFixture(t, "hello-world examples/solutions/tutorials/solution.yaml\n", nil)
			out, _, rc := runWorkflowBash(t, fx, pushScript, nil)
			assert.NotEqual(t, 0, rc)
			assert.Contains(t, out, "does not match metadata.name")
		})

		t.Run("GHCR token 401 error fails", func(t *testing.T) {
			t.Parallel()
			fx := setupFixture(t, "hello-world examples/solutions/hello-world/solution.yaml\n", nil)
			writeRegistryState(t, fx.stateDir, "hello-world", mockCatalogRegistryState{
				TokenCode: "401", TokenBody: `{"errors":[{"code":"UNAUTHORIZED"}]}`,
			})
			out, _, rc := runWorkflowBash(t, fx, pushScript, nil)
			assert.NotEqual(t, 0, rc)
			assert.Contains(t, out, "Failed to acquire GHCR scope token")
		})

		t.Run("unexpected latest manifest HTTP 500 and invalid version annotation fail", func(t *testing.T) {
			t.Parallel()
			fx500 := setupFixture(t, "hello-world examples/solutions/hello-world/solution.yaml\n", nil)
			writeRegistryState(t, fx500.stateDir, "hello-world", mockCatalogRegistryState{LatestCode: "500"})
			out500, _, rc500 := runWorkflowBash(t, fx500, pushScript, nil)
			assert.NotEqual(t, 0, rc500)
			assert.Contains(t, out500, "Failed to inspect literal :latest alias")

			fxBadVer := setupFixture(t, "hello-world examples/solutions/hello-world/solution.yaml\n", nil)
			writeRegistryState(t, fxBadVer.stateDir, "hello-world", mockCatalogRegistryState{
				LatestCode: "200", RawLatestBody: `{"annotations":{"org.opencontainers.image.version":"invalid"}}`,
			})
			outBadVer, _, rcBadVer := runWorkflowBash(t, fxBadVer, pushScript, nil)
			assert.NotEqual(t, 0, rcBadVer)
			assert.Contains(t, outBadVer, "Missing or invalid org.opencontainers.image.version")
		})

		t.Run("non-4 catalog inspect errors fail in baseline and probe loop", func(t *testing.T) {
			t.Parallel()
			fxBase := setupFixture(t, "hello-world examples/solutions/hello-world/solution.yaml\n", nil)
			writeRegistryState(t, fxBase.stateDir, "hello-world", mockCatalogRegistryState{
				LatestCode: "404", InspectLatestRC: "8",
			})
			outBase, _, rcBase := runWorkflowBash(t, fxBase, pushScript, nil)
			assert.NotEqual(t, 0, rcBase)
			assert.Contains(t, outBase, "Failed to inspect hello-world remote tags (exit 8)")

			fxProbe := setupFixture(t, "hello-world examples/solutions/hello-world/solution.yaml\n", nil)
			writeRegistryState(t, fxProbe.stateDir, "hello-world", mockCatalogRegistryState{
				LatestCode: "404", InspectLatestRC: "4", InspectTagFail: "8",
			})
			outProbe, _, rcProbe := runWorkflowBash(t, fxProbe, pushScript, nil)
			assert.NotEqual(t, 0, rcProbe)
			assert.Contains(t, outProbe, "Failed to inspect hello-world:0.1.0 (exit 8)")
		})

		t.Run("MAX_PATCH_PROBES exhaustion fails cleanly", func(t *testing.T) {
			t.Parallel()
			fx := setupFixture(t, "scafctl-tutorials examples/solutions/tutorials/solution.yaml\n", nil)
			tags := make([]string, 0, 51)
			for i := 0; i <= 50; i++ {
				tags = append(tags, fmt.Sprintf("0.1.%d", i))
			}
			writeRegistryState(t, fx.stateDir, "scafctl-tutorials", mockCatalogRegistryState{
				LatestCode: "200", LatestVersion: "0.1.0", LatestCommit: fx.firstSHA,
				InspectLatestRC: "0", InspectLatestVer: "0.1.0",
				ExistingTags: tags,
			})
			out, _, rc := runWorkflowBash(t, fx, pushScript, nil)
			assert.NotEqual(t, 0, rc)
			assert.Contains(t, out, "Could not find an unused stable version for scafctl-tutorials after 50 probes")
		})

		t.Run("latestTagged false fails and partial-failure publish-refs keeps pushed refs", func(t *testing.T) {
			t.Parallel()
			fxLatest := setupFixture(t, "hello-world examples/solutions/hello-world/solution.yaml\n", nil)
			writeRegistryState(t, fxLatest.stateDir, "hello-world", mockCatalogRegistryState{
				LatestCode: "404", InspectLatestRC: "4", ForceLatestFalse: true,
			})
			outLatest, _, rcLatest := runWorkflowBash(t, fxLatest, pushScript, nil)
			assert.NotEqual(t, 0, rcLatest)
			assert.Contains(t, outLatest, "failed to tag :latest")

			fxPartial := setupFixture(t, defaultManifest, nil)
			writeRegistryState(t, fxPartial.stateDir, "hello-world", mockCatalogRegistryState{
				LatestCode: "404", InspectLatestRC: "4",
			})
			writeRegistryState(t, fxPartial.stateDir, "scafctl-tutorials", mockCatalogRegistryState{
				TokenCode: "401", TokenBody: `{"errors":[{"code":"UNAUTHORIZED"}]}`,
			})

			outPartial, _, rcPartial := runWorkflowBash(t, fxPartial, pushScript, nil)
			assert.NotEqual(t, 0, rcPartial)
			assert.Contains(t, outPartial, "Failed to acquire GHCR scope token")

			_, refsOut, refsRC := runWorkflowBash(t, fxPartial, refsScript, nil)
			require.Equal(t, 0, refsRC)
			assert.Contains(t, refsOut, "ghcr.io/oakwood-commons/solutions/hello-world@sha256:")
			assert.NotContains(t, refsOut, "scafctl-tutorials@sha256:")
		})
	})
}
