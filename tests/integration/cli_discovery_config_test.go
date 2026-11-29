// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package integration

import (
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

const discoveryPipelineSolutionYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: pipeline-app
  version: 1.0.0
  description: Pipeline solution discovered via custom discovery config
spec:
  resolvers:
    stage:
      type: string
      description: Deployment stage
      resolve:
        with:
          - provider: static
            inputs:
              value: canary
  workflow:
    actions:
      announce:
        description: Announce deployment stage
        provider: message
        inputs:
          message:
            tmpl: "stage={{ .stage }}"
          type: info
`

const discoveryStandardSolutionYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: standard-app
  version: 1.0.0
  description: Standard solution.yaml takes priority in the same folder
spec:
  resolvers:
    stage:
      type: string
      description: Standard stage
      resolve:
        with:
          - provider: static
            inputs:
              value: production
  workflow:
    actions:
      announce:
        description: Announce standard stage
        provider: message
        inputs:
          message:
            tmpl: "stage={{ .stage }}"
          type: info
`

func TestIntegration_DiscoveryAdditionalFileNames_CLI(t *testing.T) {
	t.Parallel()

	t.Run("discovers pipeline.yaml from config.yaml across CLI commands while preserving solution.yaml priority", func(t *testing.T) {
		t.Parallel()
		xdgDir := t.TempDir()
		cfgDir := filepath.Join(xdgDir, "scafctl")
		require.NoError(t, os.MkdirAll(cfgDir, 0o750))

		cfgYAML := `version: 1
settings:
  disableOfficialCatalog: true
discovery:
  additionalFileNames:
    - pipeline.yaml
    - workflow.yaml
`
		cfgPath := filepath.Join(cfgDir, "config.yaml")
		require.NoError(t, os.WriteFile(cfgPath, []byte(cfgYAML), 0o600))

		env := map[string]string{
			"XDG_CONFIG_HOME": xdgDir,
			"XDG_DATA_HOME":   xdgDir,
			"XDG_CACHE_HOME":  xdgDir,
		}

		// config validate accepts valid bare additionalFileNames.
		stdout, stderr, exitCode := runScafctlWithEnv(t, env, "config", "validate", cfgPath, "-o", "json")
		require.Equal(t, 0, exitCode, "stdout=%s stderr=%s", stdout, stderr)
		assert.Contains(t, stdout, `"valid": true`)

		// Without solution.yaml, pipeline.yaml is auto-discovered by lint, run resolver, run solution, and package solution.
		workDir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(workDir, "pipeline.yaml"), []byte(discoveryPipelineSolutionYAML), 0o600))

		stdout, stderr, exitCode = runScafctlWithEnvInDir(t, workDir, env, "lint", "-o", "json")
		require.Equal(t, 0, exitCode, "stdout=%s stderr=%s", stdout, stderr)

		stdout, stderr, exitCode = runScafctlWithEnvInDir(t, workDir, env, "run", "resolver", "-o", "json")
		require.Equal(t, 0, exitCode, "stdout=%s stderr=%s", stdout, stderr)
		assert.Contains(t, stdout, `"stage": "canary"`)

		stdout, stderr, exitCode = runScafctlWithEnvInDir(t, workDir, env, "run", "solution", "-o", "json")
		require.Equal(t, 0, exitCode, "stdout=%s stderr=%s", stdout, stderr)
		assert.Contains(t, stdout, "stage=canary")

		stdout, stderr, exitCode = runScafctlWithEnvInDir(t, workDir, env, "package", "solution", "--dry-run", "-o", "json")
		require.Equal(t, 0, exitCode, "stdout=%s stderr=%s", stdout, stderr)
		assert.Contains(t, stdout, "pipeline-app")

		// Adding solution.yaml in the same folder wins over pipeline.yaml (additive, non-replacing).
		require.NoError(t, os.WriteFile(filepath.Join(workDir, "solution.yaml"), []byte(discoveryStandardSolutionYAML), 0o600))

		stdout, stderr, exitCode = runScafctlWithEnvInDir(t, workDir, env, "run", "resolver", "-o", "json")
		require.Equal(t, 0, exitCode, "stdout=%s stderr=%s", stdout, stderr)
		assert.Contains(t, stdout, `"stage": "production"`)

		// High-risk packaging rejects ambiguous solution.yaml + pipeline.yaml without -f.
		stdout, stderr, exitCode = runScafctlWithEnvInDir(t, workDir, env, "package", "solution", "--dry-run")
		assert.NotEqual(t, 0, exitCode, "stdout=%s stderr=%s", stdout, stderr)
		assert.Contains(t, stdout+stderr, "multiple solution files found")
	})

	t.Run("discovers workflow.yaml via SCAFCTL_DISCOVERY_ADDITIONALFILENAMES env var", func(t *testing.T) {
		t.Parallel()
		xdgDir := t.TempDir()
		workDir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(workDir, "workflow.yaml"), []byte(discoveryPipelineSolutionYAML), 0o600))

		env := map[string]string{
			"XDG_CONFIG_HOME":                       xdgDir,
			"XDG_DATA_HOME":                         xdgDir,
			"XDG_CACHE_HOME":                        xdgDir,
			"SCAFCTL_DISCOVERY_ADDITIONALFILENAMES": "pipeline.yaml, workflow.yaml",
		}

		stdout, stderr, exitCode := runScafctlWithEnvInDir(t, workDir, env, "run", "resolver", "-o", "json")
		require.Equal(t, 0, exitCode, "stdout=%s stderr=%s", stdout, stderr)
		assert.Contains(t, stdout, `"stage": "canary"`)
	})

	t.Run("rejects path separators and dot-dot traversal in config validate", func(t *testing.T) {
		t.Parallel()
		tmpDir := t.TempDir()
		badCfgPath := filepath.Join(tmpDir, "bad-discovery.yaml")
		badYAML := "version: 1\ndiscovery:\n  additionalFileNames:\n    - ../outside.yaml\n"
		require.NoError(t, os.WriteFile(badCfgPath, []byte(badYAML), 0o600))

		env := map[string]string{
			"XDG_CONFIG_HOME": tmpDir,
			"XDG_DATA_HOME":   tmpDir,
			"XDG_CACHE_HOME":  tmpDir,
		}

		stdout, stderr, exitCode := runScafctlWithEnv(t, env, "config", "validate", badCfgPath)
		assert.NotEqual(t, 0, exitCode, "stdout=%s stderr=%s", stdout, stderr)
		assert.Contains(t, stdout+stderr, "additionalFileNames[0]")
		assert.Contains(t, stdout+stderr, "bare file name")
	})
}

func TestIntegration_DiscoveryAdditionalFileNames_EmbedderMyCLI(t *testing.T) {
	t.Cleanup(func() {
		paths.SetAppName(settings.CliBinaryName)
	})
	zkeyring.MockInitWithError(zkeyring.ErrUnsupportedPlatform)
	xdgDir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", xdgDir)
	t.Setenv("XDG_DATA_HOME", xdgDir)
	t.Setenv("XDG_CACHE_HOME", xdgDir)

	workDir := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(workDir, "mycli"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(workDir, "mycli", "pipeline.yaml"), []byte(discoveryPipelineSolutionYAML), 0o600))

	ioStreams, stdout, stderr := terminal.NewTestIOStreams()
	cmd, cleanup := scafctl.Root(&scafctl.RootOptions{
		IOStreams:                  ioStreams,
		BinaryName:                 "mycli",
		ConfigPath:                 filepath.Join(xdgDir, "missing.yaml"),
		SecretStore:                secrets.NewMockStore(),
		SolutionDiscoveryFileNames: []string{"pipeline.yaml"},
	})
	defer cleanup()

	cmd.SetArgs([]string{"--cwd", workDir, "run", "solution", "-o", "json"})
	err := cmd.Execute()
	require.NoError(t, err, "stderr: %s", stderr.String())
	assert.Contains(t, stdout.String(), "stage=canary")
}
