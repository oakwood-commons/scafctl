// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package integration

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/cmd/scafctl"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/paths"
	"github.com/oakwood-commons/scafctl/pkg/secrets"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	zkeyring "github.com/zalando/go-keyring"
)

const providerPolicyPermittedYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: permitted-app
  version: 1.0.0
spec:
  resolvers:
    greeting:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: allowed-ok
  workflow:
    actions:
      announce:
        provider: message
        inputs:
          message:
            rslvr: greeting
          type: info
`

const providerPolicyExecYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: exec-app
  version: 1.0.0
spec:
  resolvers:
    out:
      type: any
      resolve:
        with:
          - provider: exec
            inputs:
              command: echo should-not-run
  workflow:
    actions:
      run-cmd:
        provider: exec
        inputs:
          command: echo should-not-run
`

const providerPolicyFileYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: file-app
  version: 1.0.0
spec:
  resolvers:
    data:
      type: any
      resolve:
        with:
          - provider: file
            inputs:
              operation: exists
              path: ./README.md
`

func TestIntegration_ProviderPolicy_CLI(t *testing.T) {
	t.Parallel()

	t.Run("denylist in config.yaml, env var, and CLI flag blocks exec across run commands and nested solutions while allowing non-denied providers", func(t *testing.T) {
		t.Parallel()
		xdgDir := t.TempDir()
		cfgDir := filepath.Join(xdgDir, "scafctl")
		require.NoError(t, os.MkdirAll(cfgDir, 0o750))

		cfgPath := filepath.Join(cfgDir, "config.yaml")
		require.NoError(t, os.WriteFile(cfgPath, []byte(`version: 1
settings:
  disableOfficialCatalog: true
providers:
  denied:
    - exec
`), 0o600))

		workDir := t.TempDir()
		okPath := filepath.Join(workDir, "ok.yaml")
		execPath := filepath.Join(workDir, "exec.yaml")
		parentPath := filepath.Join(workDir, "parent.yaml")
		require.NoError(t, os.WriteFile(okPath, []byte(providerPolicyPermittedYAML), 0o600))
		require.NoError(t, os.WriteFile(execPath, []byte(providerPolicyExecYAML), 0o600))
		require.NoError(t, os.WriteFile(parentPath, []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: parent-app
  version: 1.0.0
spec:
  workflow:
    actions:
      nested:
        provider: solution
        inputs:
          source: ./exec.yaml
`), 0o600))

		env := map[string]string{
			"XDG_CONFIG_HOME": xdgDir,
			"XDG_DATA_HOME":   xdgDir,
			"XDG_CACHE_HOME":  xdgDir,
		}

		// Non-denied providers succeed across run solution, run action, run resolver, and run provider.
		stdout, stderr, code := runScafctlWithEnvInDir(t, workDir, env, "run", "solution", "-f", okPath, "-o", "json")
		require.Equal(t, 0, code, "stdout=%s stderr=%s", stdout, stderr)
		assert.Contains(t, stdout, "allowed-ok")

		stdout, stderr, code = runScafctlWithEnvInDir(t, workDir, env, "run", "action", "announce", "-f", okPath, "-o", "json")
		require.Equal(t, 0, code, "stdout=%s stderr=%s", stdout, stderr)

		stdout, stderr, code = runScafctlWithEnvInDir(t, workDir, env, "run", "resolver", "-f", okPath, "-o", "json")
		require.Equal(t, 0, code, "stdout=%s stderr=%s", stdout, stderr)
		assert.Contains(t, stdout, "allowed-ok")

		stdout, stderr, code = runScafctlWithEnvInDir(t, workDir, env, "run", "provider", "static", "value=hello")
		require.Equal(t, 0, code, "stdout=%s stderr=%s", stdout, stderr)
		assert.Contains(t, stdout, "hello")

		// Denied exec fails with ConfigError (7) across run solution, run action, run resolver, run provider, and nested solution.
		for _, args := range [][]string{
			{"run", "solution", "-f", execPath},
			{"run", "action", "run-cmd", "-f", execPath},
			{"run", "resolver", "-f", execPath},
			{"run", "provider", "exec", "command=echo blocked"},
		} {
			out, errStr, exit := runScafctlWithEnvInDir(t, workDir, env, args...)
			assert.Equal(t, exitcode.ConfigError, exit, "args=%v stdout=%s stderr=%s", args, out, errStr)
			assert.Contains(t, out+errStr, "exec")
			assert.Contains(t, out+errStr, cfgPath)
		}

		// Nested provider: solution call fails and names exec + policy source.
		out, errStr, exit := runScafctlWithEnvInDir(t, workDir, env, "run", "solution", "-f", parentPath)
		assert.NotEqual(t, 0, exit, "stdout=%s stderr=%s", out, errStr)
		assert.Contains(t, out+errStr, `provider "exec" is denied by provider policy`)
		assert.Contains(t, out+errStr, cfgPath)

		// Env var override without config file also blocks exec and names SCAFCTL_PROVIDERS_DENIED.
		cleanXDG := t.TempDir()
		envOverride := map[string]string{
			"XDG_CONFIG_HOME":          cleanXDG,
			"XDG_DATA_HOME":            cleanXDG,
			"XDG_CACHE_HOME":           cleanXDG,
			"SCAFCTL_PROVIDERS_DENIED": "exec",
		}
		out, errStr, exit = runScafctlWithEnvInDir(t, workDir, envOverride, "run", "solution", "-f", execPath)
		assert.Equal(t, exitcode.ConfigError, exit, "stdout=%s stderr=%s", out, errStr)
		assert.Contains(t, out+errStr, "SCAFCTL_PROVIDERS_DENIED")

		// CLI flag --deny-providers blocks exec and names --deny-providers.
		noPolicyEnv := map[string]string{
			"XDG_CONFIG_HOME": cleanXDG,
			"XDG_DATA_HOME":   cleanXDG,
			"XDG_CACHE_HOME":  cleanXDG,
		}
		out, errStr, exit = runScafctlWithEnvInDir(t, workDir, noPolicyEnv, "--deny-providers", "exec", "run", "provider", "exec", "command=echo blocked")
		assert.Equal(t, exitcode.ConfigError, exit, "stdout=%s stderr=%s", out, errStr)
		assert.Contains(t, out+errStr, "--deny-providers")
	})

	t.Run("allowlist restricts execution to listed providers and denied takes precedence over allowed", func(t *testing.T) {
		t.Parallel()
		xdgDir := t.TempDir()
		workDir := t.TempDir()
		okPath := filepath.Join(workDir, "ok.yaml")
		filePath := filepath.Join(workDir, "file.yaml")
		execPath := filepath.Join(workDir, "exec.yaml")
		require.NoError(t, os.WriteFile(okPath, []byte(providerPolicyPermittedYAML), 0o600))
		require.NoError(t, os.WriteFile(filePath, []byte(providerPolicyFileYAML), 0o600))
		require.NoError(t, os.WriteFile(execPath, []byte(providerPolicyExecYAML), 0o600))

		env := map[string]string{
			"XDG_CONFIG_HOME":           xdgDir,
			"XDG_DATA_HOME":             xdgDir,
			"XDG_CACHE_HOME":            xdgDir,
			"SCAFCTL_PROVIDERS_ALLOWED": "static,message,exec",
			"SCAFCTL_PROVIDERS_DENIED":  "exec",
		}

		// Allowed non-denied solution succeeds.
		stdout, stderr, exit := runScafctlWithEnvInDir(t, workDir, env, "run", "solution", "-f", okPath, "-o", "json")
		require.Equal(t, 0, exit, "stdout=%s stderr=%s", stdout, stderr)
		assert.Contains(t, stdout, "allowed-ok")

		// Unlisted builtin provider "file" is rejected with allowlist source.
		stdout, stderr, exit = runScafctlWithEnvInDir(t, workDir, env, "run", "resolver", "-f", filePath)
		assert.Equal(t, exitcode.ConfigError, exit, "stdout=%s stderr=%s", stdout, stderr)
		assert.Contains(t, stdout+stderr, `provider "file" is not in the allowed provider list (SCAFCTL_PROVIDERS_ALLOWED)`)

		// Denied takes precedence over allowed for "exec".
		stdout, stderr, exit = runScafctlWithEnvInDir(t, workDir, env, "run", "solution", "-f", execPath)
		assert.Equal(t, exitcode.ConfigError, exit, "stdout=%s stderr=%s", stdout, stderr)
		assert.Contains(t, stdout+stderr, `provider "exec" is denied by provider policy (SCAFCTL_PROVIDERS_DENIED)`)

		// Invalid signature mode alongside invalid providers.allowed fails closed even for builtins.
		invalidBothXDG := t.TempDir()
		invalidCfgDir := filepath.Join(invalidBothXDG, "scafctl")
		require.NoError(t, os.MkdirAll(invalidCfgDir, 0o750))
		require.NoError(t, os.WriteFile(filepath.Join(invalidCfgDir, "config.yaml"), []byte(`version: 1
plugins:
  signatures:
    mode: bogus
providers:
  allowed:
    - static
    - INVALID!
`), 0o600))
		invalidEnv := map[string]string{
			"XDG_CONFIG_HOME": invalidBothXDG,
			"XDG_DATA_HOME":   invalidBothXDG,
			"XDG_CACHE_HOME":  invalidBothXDG,
		}
		stdout, stderr, exit = runScafctlWithEnvInDir(t, workDir, invalidEnv, "run", "solution", "-f", okPath)
		assert.Equal(t, exitcode.ConfigError, exit, "stdout=%s stderr=%s", stdout, stderr)
		assert.Contains(t, stdout+stderr, "invalid providers configuration")
	})
}

func TestIntegration_ProviderPolicy_EmbedderMyCLI_ConfigGetAndDoctor(t *testing.T) {
	t.Cleanup(func() {
		paths.SetAppName(settings.CliBinaryName)
	})
	zkeyring.MockInitWithError(zkeyring.ErrUnsupportedPlatform)

	xdgDir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdgDir)
	t.Setenv("XDG_DATA_HOME", xdgDir)
	t.Setenv("XDG_CACHE_HOME", xdgDir)

	workDir := t.TempDir()
	execPath := filepath.Join(workDir, "exec.yaml")
	require.NoError(t, os.WriteFile(execPath, []byte(providerPolicyExecYAML), 0o600))

	embedderDefaults := []byte(`providers:
  allowed:
    - http
    - static
    - cel
  denied:
    - exec
  allowExternal: false
`)

	runEmbedder := func(args ...string) (string, string, int, error) {
		ioStreams, stdout, stderr := terminal.NewTestIOStreams()
		exitCode := 0
		cmd, cleanup := scafctl.Root(&scafctl.RootOptions{
			IOStreams:      ioStreams,
			BinaryName:     "mycli",
			ConfigDefaults: embedderDefaults,
			SecretStore:    secrets.NewMockStore(),
			ExitFunc: func(code int) {
				exitCode = code
			},
		})
		defer cleanup()
		cmd.SetArgs(args)
		err := cmd.Execute()
		if err != nil && exitCode == 0 {
			exitCode = exitcode.GetCode(err)
		}
		return stdout.String(), stderr.String(), exitCode, err
	}

	// 1. Embedder ConfigDefaults blocks exec and attributes source to embedder defaults.
	stdout, stderr, code, err := runEmbedder("run", "solution", "-f", execPath)
	require.Error(t, err)
	assert.Equal(t, exitcode.ConfigError, code)
	assert.Contains(t, stdout+stderr+err.Error(), "providers.denied in embedder defaults")

	// 2. 'mycli config get providers -o json' surfaces the active embedder policy clearly.
	stdout, stderr, code, err = runEmbedder("config", "get", "providers", "-o", "json")
	require.NoError(t, err, "stderr=%s", stderr)
	assert.Equal(t, 0, code)
	var view config.EffectiveProvidersView
	require.NoError(t, json.Unmarshal([]byte(stdout), &view))
	assert.Equal(t, []string{"http", "static", "cel"}, view.Allowed)
	assert.Equal(t, []string{"exec"}, view.Denied)
	assert.False(t, view.AllowExternal)

	// 3. 'mycli doctor --offline --category config -o json' surfaces active restrictions.
	stdout, stderr, code, err = runEmbedder("doctor", "--offline", "--category", "config", "-o", "json")
	require.NoError(t, err, "stderr=%s", stderr)
	assert.Equal(t, 0, code)
	assert.Contains(t, stdout, `"check": "provider policy"`)
	assert.Contains(t, stdout, "denied=[exec]")
	assert.Contains(t, stdout, "allowExternal=false")

	// 4. Custom binary env prefix MYCLI_PROVIDERS_DENIED overrides embedder defaults.
	t.Setenv("MYCLI_PROVIDERS_DENIED", "exec,http")
	stdout, stderr, code, err = runEmbedder("run", "provider", "http", "url=https://example.com")
	require.Error(t, err)
	assert.Equal(t, exitcode.ConfigError, code)
	assert.Contains(t, stdout+stderr+err.Error(), "MYCLI_PROVIDERS_DENIED")
}
