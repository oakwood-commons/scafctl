// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	authofficial "github.com/oakwood-commons/scafctl/pkg/auth/official"
	rootcmd "github.com/oakwood-commons/scafctl/pkg/cmd/scafctl"
	pluginscmd "github.com/oakwood-commons/scafctl/pkg/cmd/scafctl/plugins"
	"github.com/oakwood-commons/scafctl/pkg/provider/official"
	"github.com/oakwood-commons/scafctl/pkg/solution/soltesting"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBuiltinLocalProviders_OfflineExecution(t *testing.T) {
	t.Parallel()

	env := isolatedCatalogEnv(t)
	env["TEST_BUILTIN_ENV_VAR"] = "from-process-env"
	env["SCAFCTL_SECRET_KEY"] = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="

	// Store a real secret and verify end-to-end retrieval alongside fallback.
	_, setErr, setExit := runScafctlWithEnv(t, env, "secrets", "set", "demo-token", "--value", "top-secret-token-value")
	require.Equal(t, 0, setExit, "secrets set failed: %s", setErr)

	workDir := t.TempDir()
	targetSubdir := filepath.Join(workDir, "created-dir")
	copiedSubdir := filepath.Join(workDir, "copied-dir")
	movedSubdir := filepath.Join(workDir, "moved-dir")
	solPath := filepath.Join(workDir, "solution.yaml")
	solYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: builtin-local-providers-test
  version: 1.0.0
  category: integration
spec:
  resolvers:
    envVal:
      description: Read test environment variable
      type: string
      resolve:
        with:
          - provider: env
            inputs:
              operation: get
              name: TEST_BUILTIN_ENV_VAR
              raw: true
    meta:
      description: Read runtime metadata
      resolve:
        with:
          - provider: metadata
            inputs: {}
    nap:
      description: Short sleep delay
      resolve:
        with:
          - provider: sleep
            inputs:
              duration: 5ms
    dirList:
      description: List working directory
      resolve:
        with:
          - provider: directory
            inputs:
              operation: list
              path: .
              relativeTo: solution
    secretReal:
      description: Read stored secret from host secrets store
      type: string
      sensitive: true
      resolve:
        with:
          - provider: secret
            inputs:
              operation: get
              name: demo-token
      validate:
        with:
          - provider: validation
            inputs:
              failWhen: '__self != "top-secret-token-value"'
              message: "retrieved secret did not match stored value"
    secretFallback:
      description: Read secret fallback
      type: string
      resolve:
        with:
          - provider: secret
            inputs:
              operation: get
              name: nonexistent-secret
              required: false
              fallback: fallback-secret-val
  workflow:
    actions:
      make-dir:
        description: Create test output subdirectory
        provider: directory
        inputs:
          operation: mkdir
          path: created-dir
          relativeTo: solution
      copy-dir:
        description: Copy created directory
        dependsOn:
          - make-dir
        provider: directory
        inputs:
          operation: copy
          path: created-dir
          destination: copied-dir
          relativeTo: solution
      move-dir:
        description: Move copied directory
        dependsOn:
          - copy-dir
        provider: directory
        inputs:
          operation: move
          path: copied-dir
          destination: moved-dir
          relativeTo: solution
      remove-dir:
        description: Remove moved directory
        dependsOn:
          - move-dir
        provider: directory
        inputs:
          operation: rmdir
          path: moved-dir
          force: true
          relativeTo: solution
      summarize:
        description: Reference resolved built-in provider outputs
        dependsOn:
          - remove-dir
        provider: cel
        inputs:
          expression: '_.envVal + ":" + _.meta.entrypoint + ":" + _.nap.duration + ":" + string(_.dirList.fileCount) + ":" + _.secretReal + ":" + _.secretFallback'
`
	require.NoError(t, os.WriteFile(solPath, []byte(solYAML), 0o600))

	// Validate strictly offline (0 errors, 0 warnings).
	_, valErr, valExit := runScafctlWithEnv(t, env, "validate", "--strict", "-f", solPath)
	require.Equal(t, 0, valExit, "validate --strict failed: %s", valErr)

	// Dry-run executes resolvers without mutating directory on disk.
	_, dryErr, dryExit := runScafctlWithEnv(t, env, "run", "solution", "-f", solPath, "--dry-run")
	require.Equal(t, 0, dryExit, "dry-run failed: %s", dryErr)
	_, statErr := os.Stat(targetSubdir)
	assert.True(t, os.IsNotExist(statErr), "dry-run must not create directory on disk")

	// Live offline run resolves all 5 built-in providers and exercises mkdir/copy/move/rmdir.
	resOut, resErr, resExit := runScafctlWithEnv(t, env, "run", "resolver", "-f", solPath, "-o", "json")
	require.Equal(t, 0, resExit, "run resolver failed: %s", resErr)

	var resolved map[string]any
	require.NoError(t, json.Unmarshal([]byte(resOut), &resolved))
	assert.Equal(t, "from-process-env", resolved["envVal"])
	assert.Equal(t, "[REDACTED]", resolved["secretReal"])
	assert.NotContains(t, resOut, "top-secret-token-value")
	assert.Equal(t, "fallback-secret-val", resolved["secretFallback"])
	metaMap, ok := resolved["meta"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "cli", metaMap["entrypoint"])
	assert.NotEmpty(t, metaMap["cwd"])
	solMeta, ok := metaMap["solution"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "builtin-local-providers-test", solMeta["name"])
	napMap, ok := resolved["nap"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "5ms", napMap["duration"])
	dirList, ok := resolved["dirList"].(map[string]any)
	require.True(t, ok)
	assert.GreaterOrEqual(t, int(dirList["fileCount"].(float64)), 1)

	_, actErr, actExit := runScafctlWithEnv(t, env, "run", "solution", "-f", solPath, "-o", "json")
	require.Equal(t, 0, actExit, "run solution failed: %s", actErr)
	info, err := os.Stat(targetSubdir)
	require.NoError(t, err)
	assert.True(t, info.IsDir())
	_, copyErr := os.Stat(copiedSubdir)
	assert.True(t, os.IsNotExist(copyErr))
	_, moveErr := os.Stat(movedSubdir)
	assert.True(t, os.IsNotExist(moveErr))

	// Internal secret namespace access must be denied via run provider.
	_, denyErr, denyExit := runScafctlWithEnv(t, env, "run", "provider", "secret", "operation=get", "name=scafctl.internal.token")
	assert.NotEqual(t, 0, denyExit)
	assert.Contains(t, denyErr, "reserved internal namespace")
}

func TestBuiltinLocalProviders_LegacyBundlePluginsAndLockCompat(t *testing.T) {
	t.Parallel()

	env := isolatedCatalogEnv(t)
	dir := t.TempDir()
	solPath := filepath.Join(dir, "solution.yaml")
	solYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: legacy-local-bundle-plugins
  version: 1.0.0
bundle:
  plugins:
    - name: env
      kind: provider
      version: latest
    - name: metadata
      kind: provider
      version: latest
    - name: directory
      kind: provider
      version: latest
    - name: git
      kind: provider
      version: latest
    - name: secret
      kind: provider
      version: latest
    - name: oci
      kind: provider
      version: latest
    - name: sleep
      kind: provider
      version: latest
    - name: identity
      kind: provider
      version: latest
    - name: exec
      kind: provider
      version: latest
spec:
  resolvers:
    ok:
      resolve:
        with:
          - provider: env
            inputs:
              operation: get
              name: SCAFCTL_LEGACY_NONEXISTENT
              default: legacy-ok
              raw: true
`
	require.NoError(t, os.WriteFile(solPath, []byte(solYAML), 0o600))

	// Lock files referencing built-in providers must not block execution.
	lockPath := filepath.Join(dir, "solution.lock")
	lockJSON := `{
  "version": 1,
  "plugins": [
    {
      "name": "env",
      "kind": "provider",
      "version": "1.0.0",
      "constraint": "latest",
      "digest": "sha256:0000000000000000000000000000000000000000000000000000000000000000",
      "resolvedFrom": "official"
    },
    {
      "name": "identity",
      "kind": "provider",
      "version": "1.0.0",
      "constraint": "latest",
      "digest": "sha256:1111111111111111111111111111111111111111111111111111111111111111",
      "resolvedFrom": "official"
    },
    {
      "name": "exec",
      "kind": "provider",
      "version": "1.0.0",
      "constraint": "latest",
      "digest": "sha256:2222222222222222222222222222222222222222222222222222222222222222",
      "resolvedFrom": "official"
    }
  ]
}`
	require.NoError(t, os.WriteFile(lockPath, []byte(lockJSON), 0o600))

	_, valErr, valExit := runScafctlWithEnv(t, env, "validate", "--strict", "-f", solPath)
	require.Equal(t, 0, valExit, "validate --strict must accept legacy bundle.plugins entries: %s", valErr)

	out, runErr, runExit := runScafctlWithEnv(t, env, "run", "resolver", "-f", solPath, "-o", "json")
	require.Equal(t, 0, runExit, "run resolver with legacy lock/plugins failed: %s", runErr)
	var data map[string]any
	require.NoError(t, json.Unmarshal([]byte(out), &data))
	assert.Equal(t, "legacy-ok", data["ok"])

	// Existing cookbooks declaring local providers in bundle.plugins validate cleanly with --strict.
	for _, cookbook := range []string{
		filepath.Join("examples", "solutions", "cookbooks", "ai-harness-sync", "solution.yaml"),
		filepath.Join("examples", "solutions", "cookbooks", "repo-drift-audit", "solution.yaml"),
	} {
		t.Run(cookbook, func(t *testing.T) {
			t.Parallel()
			absCookbook := filepath.Join(findProjectRoot(), cookbook)
			_, errOut, exitCode := runScafctlWithEnv(t, env, "validate", "--strict", "-f", absCookbook)
			require.Equal(t, 0, exitCode, "cookbook validate --strict failed: %s", errOut)
		})
	}
}

func TestBuiltinLocalProviders_PluginsInstallOfficialAndEmbedder(t *testing.T) {
	t.Parallel()

	env := isolatedCatalogEnv(t)

	// Verify --official --dry-run plans official external providers + official auth handlers.
	out, errOut, exitCode := runScafctlWithEnv(t, env, "plugins", "install", "--official", "--dry-run", "-o", "json")
	require.Equal(t, 0, exitCode, "plugins install --official --dry-run failed: %s", errOut)

	var res pluginscmd.InstallResult
	require.NoError(t, json.Unmarshal([]byte(out), &res))
	assert.True(t, res.DryRun)
	assert.Equal(t, len(official.DefaultProviders())+len(authofficial.DefaultAuthHandlers()), res.Count)

	provOut, provErr, provExit := runScafctlWithEnv(t, env, "plugins", "install", "--official", "--kind", "provider", "--dry-run", "-o", "json")
	require.Equal(t, 0, provExit, "stderr=%s", provErr)
	var provRes pluginscmd.InstallResult
	require.NoError(t, json.Unmarshal([]byte(provOut), &provRes))
	assert.Equal(t, len(official.DefaultProviders()), provRes.Count)
	for _, p := range provRes.Plugins {
		assert.Equal(t, "provider", p.Kind)
		assert.NotContains(t, []string{"env", "metadata", "sleep", "directory", "secret", "git", "identity", "exec", "oci"}, p.Name)
	}

	// Verify RootOptions embedder integration with BinaryName "mycli" and custom official registries.
	tmpCfg := t.TempDir()
	cfgPath := filepath.Join(tmpCfg, "config.yaml")
	require.NoError(t, os.WriteFile(cfgPath, []byte("settings:\n  disableOfficialCatalog: true\n"), 0o600))

	var stdout, stderr bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &stdout, &stderr, false)
	cmd, cleanup := rootcmd.Root(&rootcmd.RootOptions{
		BinaryName: "mycli",
		ConfigPath: cfgPath,
		IOStreams:  ioStreams,
		OfficialProviders: official.NewRegistryFrom([]official.Provider{
			{Name: "acme-deploy", DefaultVersion: "^1.0.0"},
		}),
		OfficialAuthHandlers: authofficial.NewRegistryFrom([]authofficial.AuthHandler{
			{Name: "acme-sso", DefaultVersion: "^2.0.0"},
		}),
	})
	if cleanup != nil {
		defer cleanup()
	}

	cmd.SetArgs([]string{"plugins", "install", "--official", "--dry-run", "-o", "json"})
	require.NoError(t, cmd.Execute())

	var embedRes pluginscmd.InstallResult
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &embedRes))
	assert.Equal(t, 2, embedRes.Count)
	assert.Equal(t, "acme-deploy", embedRes.Plugins[0].Name)
	assert.Equal(t, "acme-sso", embedRes.Plugins[1].Name)
}

func TestBuiltinLocalProviders_SensitiveShortSecretMaskedInDebugStreams(t *testing.T) {
	t.Parallel()

	env := isolatedCatalogEnv(t)
	env["SCAFCTL_SECRET_KEY"] = "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY="

	_, setErr, setExit := runScafctlWithEnv(t, env, "secrets", "set", "short-pin", "--value", "123")
	require.Equal(t, 0, setExit, "secrets set failed: %s", setErr)

	workDir := t.TempDir()
	solPath := filepath.Join(workDir, "solution.yaml")
	solYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: short-pin-debug-stream
  version: 1.0.0
spec:
  resolvers:
    pin:
      type: string
      sensitive: true
      resolve:
        with:
          - provider: secret
            inputs:
              operation: get
              name: short-pin
  workflow:
    actions:
      printPinStdout:
        provider: debug
        inputs:
          format: json
          destination: stdout
          expression: _.pin
      printPinStderr:
        provider: debug
        inputs:
          format: yaml
          destination: stderr
          expression: _.pin
`
	require.NoError(t, os.WriteFile(solPath, []byte(solYAML), 0o600))

	stdout, stderr, exitCode := runScafctlWithEnv(t, env, "run", "solution", "-f", solPath)
	require.Equal(t, 0, exitCode, "run solution failed: stdout=%s stderr=%s", stdout, stderr)
	assert.NotContains(t, stdout, "123")
	assert.NotContains(t, stderr, "123")
	assert.Contains(t, stdout, "[REDACTED]")
	assert.Contains(t, stderr, "[REDACTED]")
}

func TestBuiltinLocalProviders_IdentityAndExecOfflineExecution(t *testing.T) {
	t.Parallel()

	env := isolatedCatalogEnv(t)
	workDir := t.TempDir()
	solPath := filepath.Join(workDir, "solution.yaml")
	solYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: builtin-identity-exec-offline
  version: 1.0.0
  category: integration
spec:
  resolvers:
    handlers:
      description: List registered auth handlers offline
      resolve:
        with:
          - provider: identity
            inputs:
              operation: list
    cmdOut:
      description: Run POSIX command via built-in exec provider
      type: string
      resolve:
        with:
          - provider: exec
            inputs:
              command: "printf ok"
              raw: true
              failOnError: true
  workflow:
    actions:
      runEcho:
        description: Execute action via built-in exec provider
        provider: exec
        inputs:
          command: "printf action-ok"
      summarize:
        description: Reference resolved built-in provider outputs
        dependsOn:
          - runEcho
        provider: cel
        inputs:
          expression: '_.cmdOut + ":" + string(size(_.handlers.handlers))'
`
	require.NoError(t, os.WriteFile(solPath, []byte(solYAML), 0o600))

	valOut, valErr, valExit := runScafctlWithEnv(t, env, "validate", "--strict", "-f", solPath)
	require.Equal(t, 0, valExit, "validate --strict failed: %s\n%s", valErr, valOut)

	resOut, resErr, resExit := runScafctlWithEnv(t, env, "run", "resolver", "-f", solPath, "-o", "json")
	require.Equal(t, 0, resExit, "run resolver failed: %s", resErr)
	var resolved map[string]any
	require.NoError(t, json.Unmarshal([]byte(resOut), &resolved))
	assert.Equal(t, "ok", resolved["cmdOut"])
	handlersMap, ok := resolved["handlers"].(map[string]any)
	require.True(t, ok)
	assert.Contains(t, handlersMap, "handlers")

	solOut, solErr, solExit := runScafctlWithEnv(t, env, "run", "solution", "-f", solPath, "-o", "json")
	require.Equal(t, 0, solExit, "run solution failed: %s", solErr)
	var solData map[string]any
	require.NoError(t, json.Unmarshal([]byte(solOut), &solData))
	actionsMap, ok := solData["actions"].(map[string]any)
	require.True(t, ok)
	runEcho, ok := actionsMap["runEcho"].(map[string]any)
	require.True(t, ok)
	results, ok := runEcho["results"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "action-ok", results["stdout"])
}

func TestBuiltinLocalProviders_ExecMockingInProcess(t *testing.T) {
	t.Parallel()

	solPath := filepath.Join(findProjectRoot(), "tests", "integration", "solutions", "providers", "exec-mocking", "solution.yaml")
	discovered, err := soltesting.DiscoverSolutions(solPath)
	require.NoError(t, err)
	require.Len(t, discovered, 1)

	for _, tc := range discovered[0].Cases {
		tc.Skip = soltesting.SkipValue{}
		tc.SkipReason = ""
	}

	runner := &soltesting.Runner{
		NewCommand: func(ios *terminal.IOStreams, exitFn func(int)) *cobra.Command {
			cmd, cleanup := rootcmd.Root(&rootcmd.RootOptions{
				IOStreams: ios,
				ExitFunc:  exitFn,
			})
			if cleanup != nil {
				t.Cleanup(cleanup)
			}
			return cmd
		},
	}

	results, runErr := runner.Run(context.Background(), discovered)
	require.NoError(t, runErr)
	require.NotEmpty(t, results)
	for _, r := range results {
		assert.Equal(t, soltesting.StatusPass, r.Status, "test %q failed: %s\nstdout:\n%s\nstderr:\n%s", r.Test, r.Message, r.Stdout, r.Stderr)
	}
}
