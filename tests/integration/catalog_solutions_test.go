// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package integration

import (
	"encoding/json"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/oakwood-commons/scafctl/pkg/cmd/scafctl"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/paths"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/bundler"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

const catalogSolutionTestTimeout = 2 * time.Minute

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
	}
	assert.Equal(t, expectedNames, gotNames)

	publishPath := filepath.Join(root, ".github", "workflows", "publish-tutorials.yml")
	publishBytes, err := os.ReadFile(publishPath) //nolint:gosec // reading workflow fixture
	require.NoError(t, err)
	var publishDoc map[string]any
	require.NoError(t, yaml.Unmarshal(publishBytes, &publishDoc))
	assertWorkflowNoInlineExpressions(t, "publish-tutorials.yml", publishDoc)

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
		"fromJSON(needs.publish.outputs.image-refs)",
		"id: publish-refs",
		"if: always()",
		"!cancelled()",
		"sign-plugin.yml@sign-plugin/v1",
		`TARGET_SOLUTION="scafctl-tutorials"`,
		`if [ "$SOL_NAME" = "scafctl-tutorials" ]; then`,
	} {
		assert.Contains(t, publishText, marker)
	}
	assert.NotContains(t, publishText, `TARGET_SOLUTION="tutorials"`)
	assert.NotContains(t, publishText, `if [ "$SOL_NAME" = "tutorials" ]; then`)

	releasePath := filepath.Join(root, ".github", "workflows", "release.yml")
	releaseBytes, err := os.ReadFile(releasePath) //nolint:gosec // reading workflow fixture
	require.NoError(t, err)
	var releaseDoc map[string]any
	require.NoError(t, yaml.Unmarshal(releaseBytes, &releaseDoc))
	assertWorkflowNoInlineExpressions(t, "release.yml", releaseDoc)

	releaseJobs, ok := releaseDoc["jobs"].(map[string]any)
	require.True(t, ok)
	require.Contains(t, releaseJobs, "publish-tutorials")
	require.Contains(t, releaseJobs, "sign-tutorials")

	releaseText := string(releaseBytes)
	for _, marker := range []string{
		"examples/solutions/catalog/catalog-manifest.txt",
		"plugins install --if-missing -f",
		"fromJSON(needs.publish-tutorials.outputs.image-refs)",
		"id: publish-refs",
		"if: always()",
		"!cancelled()",
		"sign-plugin.yml@sign-plugin/v1",
		`if [ "$SOL_NAME" = "scafctl-tutorials" ]; then`,
	} {
		assert.Contains(t, releaseText, marker)
	}
	assert.NotContains(t, releaseText, `if [ "$SOL_NAME" = "tutorials" ]; then`)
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
