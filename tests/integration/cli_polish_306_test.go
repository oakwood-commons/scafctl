// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package integration

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegration_CLIPolish_UsageAndDryRunCards(t *testing.T) {
	t.Parallel()

	t.Run("get solution --usage defaults borderless, summarizes complex defaults, and preserves -o card border", func(t *testing.T) {
		t.Parallel()
		tmpDir := t.TempDir()
		solFile := filepath.Join(tmpDir, "solution.yaml")
		const solYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: usage-card-polish
  version: 1.0.0
  description: Usage card border and column layout test
spec:
  resolvers:
    endpoints:
      type: array
      resolve:
        with:
          - provider: parameter
            inputs:
              key: endpoints
              default:
                - host: api-1.example.com
                  port: 8443
                - host: api-2.example.com
                  port: 8443
  workflow:
    actions:
      deploy:
        description: Deploy service across target hosts
        provider: message
        inputs:
          message:
            tmpl: "deploy {{ len .endpoints }}"
      rollback:
        explicit: true
        description: Roll back active release
        provider: message
        inputs:
          message: rollback
`
		require.NoError(t, os.WriteFile(solFile, []byte(solYAML), 0o600))

		stdout, stderr, exitCode := runScafctl(t, "get", "solution", "-f", solFile, "--usage", "--no-color")
		assert.Equal(t, 0, exitCode, "stderr: %s", stderr)
		assert.NotContains(t, stdout, "╭")
		assert.NotContains(t, stdout, "╰")
		assert.Contains(t, stdout, "default: [2 items]")
		assert.Contains(t, stdout, "Command")
		assert.Contains(t, stdout, "run action rollback")

		cardOut, cardErr, cardExit := runScafctl(t, "get", "solution", "-f", solFile, "--usage", "-o", "card", "--no-color")
		assert.Equal(t, 0, cardExit, "stderr: %s", cardErr)
		assert.Contains(t, cardOut, "╭")
		assert.Contains(t, cardOut, "╰")
	})

	t.Run("package solution --dry-run suppresses stderr warning for covered dynamic paths and warns for uncovered", func(t *testing.T) {
		t.Parallel()
		tmpDir := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Join(tmpDir, "configs"), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(tmpDir, "configs", "dev.yaml"), []byte("env: dev\n"), 0o600))

		coveredSol := filepath.Join(tmpDir, "covered.yaml")
		const coveredYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: covered-dynamic
  version: 1.0.0
bundle:
  include:
    - configs/**/*.yaml
spec:
  resolvers:
    env:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: dev
  workflow:
    actions:
      readCfg:
        provider: file
        inputs:
          operation: read
          path:
            tmpl: "configs/{{ .env }}.yaml"
`
		require.NoError(t, os.WriteFile(coveredSol, []byte(coveredYAML), 0o600))

		stdout, stderr, exitCode := runScafctl(t, "package", "solution", "-f", coveredSol, "--dry-run", "--no-color")
		assert.Equal(t, 0, exitCode, "stderr: %s", stderr)
		assert.NotContains(t, stdout, "╭")
		assert.Contains(t, stdout, "Dynamic paths detected")
		assert.NotContains(t, stderr, "Dynamic paths detected", "covered dynamic paths should not emit a stderr warning")

		uncoveredSol := filepath.Join(tmpDir, "uncovered.yaml")
		const uncoveredYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: uncovered-dynamic
  version: 1.0.0
spec:
  resolvers:
    env:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: dev
  workflow:
    actions:
      readCfg:
        provider: file
        inputs:
          operation: read
          path:
            tmpl: "configs/{{ .env }}.yaml"
`
		require.NoError(t, os.WriteFile(uncoveredSol, []byte(uncoveredYAML), 0o600))

		_, uncStderr, uncExit := runScafctl(t, "package", "solution", "-f", uncoveredSol, "--dry-run", "--no-color")
		assert.Equal(t, 0, uncExit, "stderr: %s", uncStderr)
		assert.Contains(t, uncStderr, "Dynamic paths detected")
	})
}

func TestIntegration_CLIPolish_ExtractListAndLineBufferAndLintEnvFallback(t *testing.T) {
	t.Parallel()

	t.Run("extract bundle --list-only separates file lines cleanly", func(t *testing.T) {
		t.Parallel()
		workDir := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Join(workDir, "templates"), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(workDir, "templates", "a.txt"), []byte("a\n"), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(workDir, "templates", "b.txt"), []byte("b\n"), 0o600))

		solFile := filepath.Join(workDir, "solution.yaml")
		const solYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: extract-list-polish
  version: 1.0.0
bundle:
  include:
    - templates/*.txt
spec:
  workflow:
    actions:
      noop:
        provider: message
        inputs:
          message: ok
`
		require.NoError(t, os.WriteFile(solFile, []byte(solYAML), 0o600))

		env := map[string]string{
			"XDG_DATA_HOME":  filepath.Join(workDir, "xdg-data"),
			"XDG_CACHE_HOME": filepath.Join(workDir, "xdg-cache"),
		}
		_, pkgErr, pkgExit := runScafctlWithEnvInDir(t, workDir, env, "build", "solution", "-f", solFile, "--skip-tests")
		require.Equal(t, 0, pkgExit, "build solution stderr: %s", pkgErr)

		listOut, listErr, listExit := runScafctlWithEnvInDir(t, workDir, env, "extract", "bundle", "extract-list-polish@1.0.0", "--list-only", "--no-color")
		require.Equal(t, 0, listExit, "extract bundle stderr: %s", listErr)
		assert.Contains(t, listOut, "templates/a.txt")
		assert.Contains(t, listOut, "templates/b.txt")
		assert.NotContains(t, listOut, ")  templates/b.txt")
		assert.Contains(t, listOut, "\n\n")
		assert.Contains(t, listOut, "Total: 2 file(s)")
	})

	t.Run("unreachable-env-fallback warns and fails validate --strict", func(t *testing.T) {
		t.Parallel()
		tmpDir := t.TempDir()
		solFile := filepath.Join(tmpDir, "solution.yaml")
		const solYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: env-fallback-polish
  version: 1.0.0
bundle:
  plugins:
    - name: env
      kind: provider
      version: latest
spec:
  resolvers:
    endpoint:
      resolve:
        with:
          - provider: env
            inputs:
              operation: get
              name: API_ENDPOINT
          - provider: static
            inputs:
              value: https://localhost
`
		require.NoError(t, os.WriteFile(solFile, []byte(solYAML), 0o600))

		stdout, _, exitCode := runScafctl(t, "lint", "-f", solFile, "-o", "json")
		assert.Equal(t, 0, exitCode)

		var lintOut struct {
			WarnCount int `json:"warnCount"`
			Findings  []struct {
				RuleName string `json:"ruleName"`
				Severity string `json:"severity"`
				Location string `json:"location"`
			} `json:"findings"`
		}
		require.NoError(t, json.Unmarshal([]byte(stdout), &lintOut))
		assert.GreaterOrEqual(t, lintOut.WarnCount, 1)

		found := false
		for _, f := range lintOut.Findings {
			if f.RuleName == "unreachable-env-fallback" {
				found = true
				assert.Equal(t, "warning", f.Severity)
				assert.Equal(t, "resolvers.endpoint.resolve.with[0]", f.Location)
			}
		}
		assert.True(t, found, "expected unreachable-env-fallback finding in %s", stdout)

		_, _, strictExit := runScafctl(t, "validate", "solution", "-f", solFile, "--strict")
		assert.NotEqual(t, 0, strictExit)

		ruleOut, _, ruleExit := runScafctl(t, "lint", "rule", "unreachable-env-fallback", "-o", "json")
		assert.Equal(t, 0, ruleExit)
		assert.Contains(t, ruleOut, `"unreachable-env-fallback"`)
	})

	t.Run("concurrent sibling and forEach actions flush intact lines without sub-line interleaving", func(t *testing.T) {
		t.Parallel()
		tmpDir := t.TempDir()
		solFile := filepath.Join(tmpDir, "parallel.yaml")
		const solYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: parallel-stream-polish
  version: 1.0.0
spec:
  workflow:
    actions:
      alpha:
        provider: exec
        inputs:
          command: "printf 'ALPHA-FIRST-'; sleep 0.02; printf 'SECOND\\n'"
      beta:
        provider: exec
        inputs:
          command: "printf 'BETA-FIRST-'; sleep 0.02; printf 'SECOND\\n'"
      loop:
        forEach:
          in:
            expr: '["L0", "L1", "L2"]'
          concurrency: 3
        provider: exec
        inputs:
          command:
            tmpl: "printf '{{ .__item }}-PART1-'; sleep 0.02; printf 'PART2\\n'"
`
		require.NoError(t, os.WriteFile(solFile, []byte(solYAML), 0o600))

		stdout, stderr, exitCode := runScafctl(t, "run", "solution", "-f", solFile, "--progress=none")
		assert.Equal(t, 0, exitCode, "stderr: %s", stderr)

		lines := strings.Split(strings.TrimSpace(stdout), "\n")
		for _, line := range lines {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			valid := line == "ALPHA-FIRST-SECOND" ||
				line == "BETA-FIRST-SECOND" ||
				line == "L0-PART1-PART2" ||
				line == "L1-PART1-PART2" ||
				line == "L2-PART1-PART2"
			assert.True(t, valid, "expected complete un-interleaved line, got %q in stdout:\n%s", line, stdout)
		}
		assert.Contains(t, stdout, "ALPHA-FIRST-SECOND")
		assert.Contains(t, stdout, "BETA-FIRST-SECOND")
		assert.Contains(t, stdout, "L0-PART1-PART2")
		assert.Contains(t, stdout, "L1-PART1-PART2")
		assert.Contains(t, stdout, "L2-PART1-PART2")
	})
}
