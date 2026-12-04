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

// TestIntegration_Lint_PreferProviderOverExec verifies CLI lint, suppression,
// and rule explanation behavior for prefer-provider-over-exec.
func TestIntegration_Lint_PreferProviderOverExec(t *testing.T) {
	t.Parallel()

	t.Run("warns on shell stand-ins and stays quiet on external CLIs and suppressed blocks", func(t *testing.T) {
		t.Parallel()
		tmpDir := t.TempDir()
		solutionFile := filepath.Join(tmpDir, "solution.yaml")

		solutionContent := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: exec-standin-cli-test
  version: 1.0.0
  description: Verify prefer-provider-over-exec CLI behavior
bundle:
  plugins:
    - name: exec
      kind: provider
      version: latest
spec:
  resolvers:
    currentBranch:
      description: Shell stand-in for git branch
      resolve:
        with:
          - provider: exec
            inputs:
              command: git rev-parse --abbrev-ref HEAD
    # scafctl-lint-ignore: prefer-provider-over-exec
    suppressedCurl:
      description: Intentionally suppressed curl invocation
      resolve:
        with:
          - provider: exec
            inputs:
              command: curl -fsSL https://api.example.com/health
  workflow:
    actions:
      runTests:
        description: Legitimate external Go toolchain command
        provider: exec
        inputs:
          command: go test ./...
      cleanDist:
        description: Shell stand-in for directory removal
        dependsOn: [runTests]
        provider: exec
        inputs:
          command: rm -rf ./dist
          env:
            BRANCH:
              rslvr: currentBranch
            HEALTH:
              rslvr: suppressedCurl
`
		require.NoError(t, os.WriteFile(solutionFile, []byte(solutionContent), 0o600))

		stdout, _, exitCode := runScafctl(t, "lint", "-f", solutionFile, "-o", "json")
		assert.Equal(t, 0, exitCode, "warning-only lint should exit 0: %s", stdout)

		var lintOut struct {
			ErrorCount int `json:"errorCount"`
			WarnCount  int `json:"warnCount"`
			Findings   []struct {
				RuleName   string `json:"ruleName"`
				Severity   string `json:"severity"`
				Category   string `json:"category"`
				Location   string `json:"location"`
				Message    string `json:"message"`
				Suggestion string `json:"suggestion"`
				Line       int    `json:"line"`
			} `json:"findings"`
		}
		require.NoError(t, json.Unmarshal([]byte(stdout), &lintOut))
		assert.Equal(t, 0, lintOut.ErrorCount)

		var standinLocations []string
		for _, f := range lintOut.Findings {
			assert.NotEqual(t, "unused-suppression", f.RuleName)
			if f.RuleName == "prefer-provider-over-exec" {
				assert.Equal(t, "warning", f.Severity)
				assert.Equal(t, "provider", f.Category)
				assert.Positive(t, f.Line)
				standinLocations = append(standinLocations, f.Location)
			}
		}
		assert.Equal(t, []string{
			"resolvers.currentBranch.resolve.with[0].inputs.command",
			"workflow.actions.cleanDist.inputs.command",
		}, standinLocations)

		_, _, strictExit := runScafctl(t, "validate", "solution", "-f", solutionFile, "--strict")
		assert.NotEqual(t, 0, strictExit, "--strict validation should exit non-zero when prefer-provider-over-exec warnings exist")
	})

	t.Run("lint rule explains prefer-provider-over-exec", func(t *testing.T) {
		t.Parallel()

		stdout, _, exitCode := runScafctl(t, "lint", "rule", "prefer-provider-over-exec", "-o", "json")
		assert.Equal(t, 0, exitCode)

		var ruleMeta struct {
			Rule        string   `json:"rule"`
			Severity    string   `json:"severity"`
			Category    string   `json:"category"`
			Description string   `json:"description"`
			Why         string   `json:"why"`
			Fix         string   `json:"fix"`
			Fixable     bool     `json:"fixable"`
			Examples    []string `json:"examples"`
		}
		require.NoError(t, json.Unmarshal([]byte(stdout), &ruleMeta))
		assert.Equal(t, "prefer-provider-over-exec", ruleMeta.Rule)
		assert.Equal(t, "warning", ruleMeta.Severity)
		assert.Equal(t, "provider", ruleMeta.Category)
		assert.False(t, ruleMeta.Fixable)
		assert.NotEmpty(t, ruleMeta.Description)
		assert.NotEmpty(t, ruleMeta.Why)
		assert.NotEmpty(t, ruleMeta.Fix)
		assert.NotEmpty(t, ruleMeta.Examples)
	})
}
