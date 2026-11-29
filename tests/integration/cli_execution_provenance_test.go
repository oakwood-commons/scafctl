// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const mockProvPluginSource = `package main

import (
	"context"
	"fmt"

	"github.com/Masterminds/semver/v3"
	"github.com/google/jsonschema-go/jsonschema"
	sdkplugin "github.com/oakwood-commons/scafctl-plugin-sdk/plugin"
	sdkprovider "github.com/oakwood-commons/scafctl-plugin-sdk/provider"
	sdkhelper "github.com/oakwood-commons/scafctl-plugin-sdk/provider/schemahelper"
)

type mockProvPlugin struct{}

func (p *mockProvPlugin) GetProviders(_ context.Context) ([]string, error) {
	return []string{"mockprov"}, nil
}

func (p *mockProvPlugin) GetProviderDescriptor(_ context.Context, providerName string) (*sdkprovider.Descriptor, error) {
	if providerName != "mockprov" {
		return nil, fmt.Errorf("unknown provider: %s", providerName)
	}
	return &sdkprovider.Descriptor{
		Name:        "mockprov",
		DisplayName: "Mock Provenance Provider",
		Description: "Dual-capability test provider whose catalog version overrides its self-reported descriptor version",
		APIVersion:  "v1",
		Version:     semver.MustParse("0.1.0"),
		Category:    "testing",
		Capabilities: []sdkprovider.Capability{
			sdkprovider.CapabilityFrom,
			sdkprovider.CapabilityAction,
		},
		Schema: sdkhelper.ObjectSchema(
			nil,
			map[string]*jsonschema.Schema{
				"value": sdkhelper.StringProp("Echo value"),
			},
		),
		OutputSchemas: map[sdkprovider.Capability]*jsonschema.Schema{
			sdkprovider.CapabilityFrom: sdkhelper.ObjectSchema(
				nil,
				map[string]*jsonschema.Schema{
					"result": sdkhelper.StringProp("Echoed value"),
				},
			),
			sdkprovider.CapabilityAction: sdkhelper.ObjectSchema(
				nil,
				map[string]*jsonschema.Schema{
					"result":  sdkhelper.StringProp("Echoed value"),
					"success": sdkhelper.BoolProp("Whether execution succeeded"),
				},
			),
		},
	}, nil
}

func (p *mockProvPlugin) ExecuteProvider(_ context.Context, providerName string, input map[string]any) (*sdkprovider.Output, error) {
	if providerName != "mockprov" {
		return nil, fmt.Errorf("unknown provider: %s", providerName)
	}
	val, _ := input["value"].(string)
	if val == "" {
		val = "plugin-ok"
	}
	return &sdkprovider.Output{
		Data: map[string]any{
			"result":  val,
			"success": true,
		},
	}, nil
}

func (p *mockProvPlugin) ExecuteProviderStream(_ context.Context, _ string, _ map[string]any, _ func(sdkplugin.StreamChunk)) error {
	return sdkplugin.ErrStreamingNotSupported
}

func (p *mockProvPlugin) DescribeWhatIf(_ context.Context, _ string, _ map[string]any) (string, error) {
	return "Would execute mockprov", nil
}

func (p *mockProvPlugin) ConfigureProvider(_ context.Context, _ string, _ sdkplugin.ProviderConfig) error {
	return nil
}

func (p *mockProvPlugin) ExtractDependencies(_ context.Context, _ string, _ map[string]any) ([]string, error) {
	return nil, nil
}

func (p *mockProvPlugin) StopProvider(_ context.Context, _ string) error {
	return nil
}

func main() {
	sdkplugin.Serve(&mockProvPlugin{})
}
`

var (
	mockProvPluginOnce sync.Once
	mockProvPluginPath string
	mockProvPluginErr  error
)

func buildMockProvPlugin(t *testing.T) string {
	t.Helper()
	mockProvPluginOnce.Do(func() {
		projectRoot := findProjectRoot()
		tempRoot := filepath.Join(projectRoot, "temp")
		if err := os.MkdirAll(tempRoot, 0o700); err != nil {
			mockProvPluginErr = fmt.Errorf("failed to create temp dir: %w", err)
			return
		}
		srcDir, err := os.MkdirTemp(tempRoot, "mockprov-plugin-src-*")
		if err != nil {
			mockProvPluginErr = fmt.Errorf("failed to create plugin source dir: %w", err)
			return
		}
		defer func() { _ = os.RemoveAll(srcDir) }()

		srcFile := filepath.Join(srcDir, "main.go")
		if err := os.WriteFile(srcFile, []byte(mockProvPluginSource), 0o600); err != nil {
			mockProvPluginErr = fmt.Errorf("failed to write mockprov plugin source: %w", err)
			return
		}

		distDir := filepath.Join(projectRoot, "dist")
		if err := os.MkdirAll(distDir, 0o700); err != nil {
			mockProvPluginErr = fmt.Errorf("failed to create dist dir: %w", err)
			return
		}
		binPath := filepath.Join(distDir, "scafctl-plugin-mockprov")
		if runtime.GOOS == "windows" {
			binPath += ".exe"
		}

		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, "go", "build", "-o", binPath, srcFile)
		cmd.Dir = projectRoot
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0")

		out, err := cmd.CombinedOutput()
		if err != nil {
			mockProvPluginErr = fmt.Errorf("failed to build mockprov plugin: %w\n%s", err, string(out))
			return
		}
		mockProvPluginPath = binPath
	})
	require.NoError(t, mockProvPluginErr)
	return mockProvPluginPath
}

func setupIsolatedCatalogWithMockProv(t *testing.T, appName, catalogVersion string) map[string]string {
	t.Helper()
	pluginBin := buildMockProvPlugin(t)
	xdgRoot := t.TempDir()
	cfgHome := filepath.Join(xdgRoot, "config")
	dataHome := filepath.Join(xdgRoot, "data")
	cacheHome := filepath.Join(xdgRoot, "cache")

	appCfgDir := filepath.Join(cfgHome, appName)
	require.NoError(t, os.MkdirAll(appCfgDir, 0o700))

	cfgYAML := "catalog:\n  disableOfficialCatalog: true\n"
	require.NoError(t, os.WriteFile(filepath.Join(appCfgDir, "config.yaml"), []byte(cfgYAML), 0o600))

	env := map[string]string{
		"XDG_CONFIG_HOME": cfgHome,
		"XDG_DATA_HOME":   dataHome,
		"XDG_CACHE_HOME":  cacheHome,
		"NO_COLOR":        "1",
	}
	unset := []string{"GITHUB_ACTIONS", "SCAFCTL_ACTION_CIOUTPUT", "MYCLI_ACTION_CIOUTPUT"}

	platform := runtime.GOOS + "/" + runtime.GOARCH
	buildArgs := []string{
		"build", "plugin", "--force",
		"--name", "mockprov",
		"--kind", "provider",
		"--version", catalogVersion,
		"--platform", platform + "=" + pluginBin,
	}

	var stdout, stderr string
	var code int
	if appName == "mycli" {
		stdout, stderr, code = runEmbedderMyCLI(t, findProjectRoot(), unset, env, buildArgs...)
	} else {
		stdout, stderr, code = runBinaryIsolatedEnv(t, binaryPath, findProjectRoot(), unset, env, buildArgs...)
	}
	require.Equal(t, 0, code, "build plugin failed: stdout=%s stderr=%s", stdout, stderr)
	return env
}

func TestIntegration_ExecutionProvenance_Builtin(t *testing.T) {
	t.Parallel()

	solDir := t.TempDir()
	outDir := filepath.Join(solDir, "out")
	solFile := filepath.Join(solDir, "solution.yaml")
	const solYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: builtin-provenance
  version: 0.1.0
spec:
  resolvers:
    greeting:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: "hello"
  workflow:
    actions:
      writeGreeting:
        provider: file
        inputs:
          operation: write
          path: greeting.txt
          content:
            rslvr: greeting
`
	require.NoError(t, os.WriteFile(solFile, []byte(solYAML), 0o600))

	xdgRoot := t.TempDir()
	env := map[string]string{
		"XDG_CONFIG_HOME": filepath.Join(xdgRoot, "config"),
		"XDG_DATA_HOME":   filepath.Join(xdgRoot, "data"),
		"XDG_CACHE_HOME":  filepath.Join(xdgRoot, "cache"),
		"NO_COLOR":        "1",
	}
	unset := []string{"GITHUB_ACTIONS"}

	t.Run("run resolver includes builtin version and source in execution and metrics", func(t *testing.T) {
		t.Parallel()
		stdout, stderr, code := runBinaryIsolatedEnv(t, binaryPath, solDir, unset, env,
			"run", "resolver", "-f", solFile, "--show-execution", "--show-metrics", "-o", "json")
		require.Equal(t, 0, code, "stderr=%s", stderr)

		var parsed map[string]any
		require.NoError(t, json.Unmarshal([]byte(stdout), &parsed), "stdout=%s", stdout)

		execMeta, ok := parsed["__execution"].(map[string]any)
		require.True(t, ok)
		resolversMeta := execMeta["resolvers"].(map[string]any)
		greetingMeta := resolversMeta["greeting"].(map[string]any)
		assert.Equal(t, "static", greetingMeta["provider"])
		assert.Equal(t, "1.0.0", greetingMeta["providerVersion"])
		assert.Equal(t, "builtin", greetingMeta["providerSource"])

		provSummary := execMeta["providerSummary"].(map[string]any)
		staticSummary := provSummary["static"].(map[string]any)
		assert.Equal(t, "1.0.0", staticSummary["version"])
		assert.Equal(t, "builtin", staticSummary["source"])

		assert.Contains(t, stderr, "Provider Execution Metrics:")
		assert.Contains(t, stderr, "Version")
		assert.Contains(t, stderr, "static")
		assert.Contains(t, stderr, "1.0.0")
	})

	t.Run("run action and run solution include builtin provenance for resolvers and actions", func(t *testing.T) {
		t.Parallel()
		for _, subcmd := range []string{"action", "solution"} {
			subOutDir := filepath.Join(outDir, subcmd)
			stdout, stderr, code := runBinaryIsolatedEnv(t, binaryPath, solDir, unset, env,
				"run", subcmd, "-f", solFile, "--output-dir", subOutDir,
				"--show-execution", "--show-metrics", "-o", "json")
			require.Equal(t, 0, code, "subcmd=%s stderr=%s", subcmd, stderr)

			var parsed map[string]any
			require.NoError(t, json.Unmarshal([]byte(stdout), &parsed), "subcmd=%s stdout=%s", subcmd, stdout)

			actionsMap := parsed["actions"].(map[string]any)
			writeMeta := actionsMap["writeGreeting"].(map[string]any)
			assert.Equal(t, "file", writeMeta["provider"])
			assert.Equal(t, "1.0.0", writeMeta["providerVersion"])
			assert.Equal(t, "builtin", writeMeta["providerSource"])

			execMeta := parsed["__execution"].(map[string]any)
			resMeta := execMeta["resolvers"].(map[string]any)
			greetingMeta := resMeta["greeting"].(map[string]any)
			assert.Equal(t, "1.0.0", greetingMeta["providerVersion"])
			assert.Equal(t, "builtin", greetingMeta["providerSource"])

			execActions := execMeta["actions"].(map[string]any)
			execWrite := execActions["writeGreeting"].(map[string]any)
			assert.Equal(t, "file", execWrite["provider"])
			assert.Equal(t, "1.0.0", execWrite["providerVersion"])
			assert.Equal(t, "builtin", execWrite["providerSource"])

			assert.Contains(t, stderr, "Provider Execution Metrics:")
			assert.Contains(t, stderr, "Version")
			assert.Contains(t, stderr, "file")
			assert.Contains(t, stderr, "1.0.0")
		}
	})
}

func TestIntegration_ExecutionProvenance_ExternalPinnedPlugin(t *testing.T) {
	t.Parallel()

	env := setupIsolatedCatalogWithMockProv(t, "scafctl", "1.4.2")
	solDir := t.TempDir()
	solFile := filepath.Join(solDir, "solution.yaml")
	const solYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: external-plugin-provenance
  version: 0.1.0
bundle:
  plugins:
    - name: mockprov
      kind: provider
      version: ^1.4.0
spec:
  resolvers:
    localEnv:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: "prod"
    extData:
      resolve:
        with:
          - provider: mockprov
            inputs:
              value: "from-plugin"
  workflow:
    actions:
      extApply:
        provider: mockprov
        inputs:
          value:
            rslvr: localEnv
`
	require.NoError(t, os.WriteFile(solFile, []byte(solYAML), 0o600))
	unset := []string{"GITHUB_ACTIONS"}

	stdout, stderr, code := runBinaryIsolatedEnv(t, binaryPath, solDir, unset, env,
		"run", "solution", "-f", solFile, "--show-execution", "--show-metrics", "-o", "json")
	require.Equal(t, 0, code, "stderr=%s", stderr)

	var parsed map[string]any
	require.NoError(t, json.Unmarshal([]byte(stdout), &parsed), "stdout=%s", stdout)

	actionsMap := parsed["actions"].(map[string]any)
	extApply := actionsMap["extApply"].(map[string]any)
	assert.Equal(t, "mockprov", extApply["provider"])
	assert.Equal(t, "1.4.2", extApply["providerVersion"])
	assert.Equal(t, "local", extApply["providerSource"])

	execMeta := parsed["__execution"].(map[string]any)
	resolversMeta := execMeta["resolvers"].(map[string]any)

	localMeta := resolversMeta["localEnv"].(map[string]any)
	assert.Equal(t, "static", localMeta["provider"])
	assert.Equal(t, "1.0.0", localMeta["providerVersion"])
	assert.Equal(t, "builtin", localMeta["providerSource"])

	extMeta := resolversMeta["extData"].(map[string]any)
	assert.Equal(t, "mockprov", extMeta["provider"])
	assert.Equal(t, "1.4.2", extMeta["providerVersion"])
	assert.Equal(t, "local", extMeta["providerSource"])

	provSummary, ok := execMeta["providerSummary"].(map[string]any)
	require.True(t, ok)
	mockSummary := provSummary["mockprov"].(map[string]any)
	assert.Equal(t, "1.4.2", mockSummary["version"])
	assert.Equal(t, "local", mockSummary["source"])

	assert.Contains(t, stderr, "Provider Execution Metrics:")
	assert.Contains(t, stderr, "Version")
	assert.Contains(t, stderr, "mockprov")
	assert.Contains(t, stderr, "1.4.2")
	assert.Contains(t, stderr, "static")
	assert.Contains(t, stderr, "1.0.0")

	// Also verify `run resolver` with external plugin provenance.
	rslvrStdout, rslvrStderr, rslvrCode := runBinaryIsolatedEnv(t, binaryPath, solDir, unset, env,
		"run", "resolver", "-f", solFile, "--show-execution", "--show-metrics", "-o", "json")
	require.Equal(t, 0, rslvrCode, "stderr=%s", rslvrStderr)

	var rslvrParsed map[string]any
	require.NoError(t, json.Unmarshal([]byte(rslvrStdout), &rslvrParsed), "stdout=%s", rslvrStdout)
	rslvrExec := rslvrParsed["__execution"].(map[string]any)
	rslvrMap := rslvrExec["resolvers"].(map[string]any)
	rslvrExt := rslvrMap["extData"].(map[string]any)
	assert.Equal(t, "1.4.2", rslvrExt["providerVersion"])
	assert.Equal(t, "local", rslvrExt["providerSource"])
	assert.Contains(t, rslvrStderr, "1.4.2")

	// Verify `run action` with external plugin provenance.
	actStdout, actStderr, actCode := runBinaryIsolatedEnv(t, binaryPath, solDir, unset, env,
		"run", "action", "-f", solFile, "--show-execution", "--show-metrics", "-o", "json")
	require.Equal(t, 0, actCode, "stderr=%s", actStderr)

	var actParsed map[string]any
	require.NoError(t, json.Unmarshal([]byte(actStdout), &actParsed), "stdout=%s", actStdout)
	actMap := actParsed["actions"].(map[string]any)
	actExt := actMap["extApply"].(map[string]any)
	assert.Equal(t, "mockprov", actExt["provider"])
	assert.Equal(t, "1.4.2", actExt["providerVersion"])
	assert.Equal(t, "local", actExt["providerSource"])
	assert.Contains(t, actStderr, "1.4.2")

	// Verify `run provider` auto-resolving a catalog plugin reports the catalog version and source.
	provStdout, provStderr, provCode := runBinaryIsolatedEnv(t, binaryPath, solDir, unset, env,
		"run", "provider", "mockprov@1.4.2", "value=direct", "--show-metrics", "-o", "json")
	require.Equal(t, 0, provCode, "stderr=%s", provStderr)

	var provParsed map[string]any
	require.NoError(t, json.Unmarshal([]byte(provStdout), &provParsed), "stdout=%s", provStdout)
	provExec := provParsed["__execution"].(map[string]any)
	assert.Equal(t, "mockprov", provExec["provider"])
	assert.Equal(t, "1.4.2", provExec["providerVersion"])
	assert.Equal(t, "local", provExec["providerSource"])
	assert.Contains(t, provStderr, "1.4.2")
}

func TestIntegration_ExecutionProvenance_CustomEmbedderBinary(t *testing.T) {
	t.Parallel()

	env := setupIsolatedCatalogWithMockProv(t, "mycli", "1.4.2")
	solDir := t.TempDir()
	solFile := filepath.Join(solDir, "solution.yaml")
	const solYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: embedder-provenance
  version: 0.1.0
bundle:
  plugins:
    - name: mockprov
      kind: provider
      version: 1.4.2
spec:
  resolvers:
    extVal:
      resolve:
        with:
          - provider: mockprov
            inputs:
              value: "embedded"
  workflow:
    actions:
      extRun:
        provider: mockprov
        inputs:
          value: "embedded-act"
`
	require.NoError(t, os.WriteFile(solFile, []byte(solYAML), 0o600))
	unset := []string{"GITHUB_ACTIONS"}

	stdout, stderr, code := runEmbedderMyCLI(t, solDir, unset, env,
		"run", "solution", "-f", solFile, "--show-execution", "--show-metrics", "-o", "json")
	require.Equal(t, 0, code, "stderr=%s", stderr)

	var parsed map[string]any
	require.NoError(t, json.Unmarshal([]byte(stdout), &parsed), "stdout=%s", stdout)

	actionsMap := parsed["actions"].(map[string]any)
	extRun := actionsMap["extRun"].(map[string]any)
	assert.Equal(t, "mockprov", extRun["provider"])
	assert.Equal(t, "1.4.2", extRun["providerVersion"])
	assert.Equal(t, "local", extRun["providerSource"])

	execMeta := parsed["__execution"].(map[string]any)
	resolversMeta := execMeta["resolvers"].(map[string]any)
	extVal := resolversMeta["extVal"].(map[string]any)
	assert.Equal(t, "mockprov", extVal["provider"])
	assert.Equal(t, "1.4.2", extVal["providerVersion"])
	assert.Equal(t, "local", extVal["providerSource"])

	assert.Contains(t, stderr, "Provider Execution Metrics:")
	assert.Contains(t, stderr, "Version")
	assert.Contains(t, stderr, "mockprov")
	assert.Contains(t, stderr, "1.4.2")
}
