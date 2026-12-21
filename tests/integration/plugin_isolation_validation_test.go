// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/oakwood-commons/scafctl/pkg/lint"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin"
	"github.com/oakwood-commons/scafctl/pkg/solution"
)

const invalidGrantsSolution = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: bad-grants
  version: 1.0.0
bundle:
  plugins:
    - name: deploy-tool
      kind: provider
      version: "^1.0.0"
      env: [OK_VAR, bad-name]
      authHandlers: [GitHub]
      secrets: ["scafctl.auth.*", "ok-secret"]
spec:
  resolvers:
    r:
      resolve:
        with:
          - provider: deploy-tool
            inputs: {target: staging}
`

func writeInvalidGrantsSolution(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "solution.yaml")
	require.NoError(t, os.WriteFile(path, []byte(invalidGrantsSolution), 0o600))
	return path
}

// TestIntegration_PluginGrants_LintReportsEachInvalidEntry proves lint points
// at every malformed grant entry, at its own location, with an error.
func TestIntegration_PluginGrants_LintReportsEachInvalidEntry(t *testing.T) {
	t.Parallel()

	stdout, stderr, exit := runScafctl(t, "lint", "-f", writeInvalidGrantsSolution(t), "-o", "json")
	assert.NotEqual(t, 0, exit, "invalid grants are errors; stdout: %s", stdout)

	var result struct {
		Findings []struct {
			RuleName string `json:"ruleName"`
			Severity string `json:"severity"`
			Location string `json:"location"`
			Message  string `json:"message"`
		} `json:"findings"`
	}
	require.NoError(t, json.Unmarshal([]byte(stdout), &result), "stdout: %s\nstderr: %s", stdout, stderr)

	byLocation := map[string]string{}
	for _, f := range result.Findings {
		if f.RuleName == "invalid-plugin-grant" {
			assert.Equal(t, "error", f.Severity)
			byLocation[f.Location] = f.Message
		}
	}
	require.Len(t, byLocation, 3, "findings: %v", byLocation)
	assert.Contains(t, byLocation["bundle.plugins[0].env[1]"], `"bad-name"`)
	assert.Contains(t, byLocation["bundle.plugins[0].authHandlers[0]"], `"GitHub"`)
	assert.Contains(t, byLocation["bundle.plugins[0].secrets[0]"], "reserved internal namespace")
}

// TestIntegration_PluginGrants_RunAndBuildRejectInvalidGrants proves an
// invalid grant stops the solution at load -- for a run and for a build --
// listing every problem, instead of surfacing later as a plugin denial.
func TestIntegration_PluginGrants_RunAndBuildRejectInvalidGrants(t *testing.T) {
	t.Parallel()

	path := writeInvalidGrantsSolution(t)
	for name, args := range map[string][]string{
		"run resolver": {"run", "resolver", "-f", path},
		"build":        {"build", "solution", "-f", path},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			stdout, stderr, exit := runScafctl(t, args...)
			assert.NotEqual(t, 0, exit, "stdout: %s", stdout)
			assert.Contains(t, stderr, "bundle.plugins[0] (deploy-tool).env[1]")
			assert.Contains(t, stderr, "bundle.plugins[0] (deploy-tool).authHandlers[0]")
			assert.Contains(t, stderr, "bundle.plugins[0] (deploy-tool).secrets[0]")
			assert.Contains(t, stderr, "can never be granted")
		})
	}
}

// TestIntegration_PluginGrants_ExplainDocumentsTheGrantFields proves the grant
// fields are part of the schema users and tooling consult.
func TestIntegration_PluginGrants_ExplainDocumentsTheGrantFields(t *testing.T) {
	t.Parallel()

	stdout, stderr, exit := runScafctl(t, "explain", "solution", "bundle.plugins")
	require.Equal(t, 0, exit, "stderr: %s", stderr)
	for _, field := range []string{"env <[]string>", "authHandlers <[]string>", "secrets <[]string>"} {
		assert.Contains(t, stdout, field)
	}

	stdout, stderr, exit = runScafctl(t, "explain", "solution", "bundle.plugins.secrets")
	require.Equal(t, 0, exit, "stderr: %s", stderr)
	assert.Contains(t, stdout, "User secret names or prefix patterns (trailing '*') this provider plugin may read")
}

// TestIntegration_PluginGrants_ConfigSchemaIncludesEnvAllow proves the
// operator-wide environment grant is part of the config schema.
func TestIntegration_PluginGrants_ConfigSchemaIncludesEnvAllow(t *testing.T) {
	t.Parallel()

	stdout, stderr, exit := runScafctl(t, "config", "schema")
	require.Equal(t, 0, exit, "stderr: %s", stderr)

	var schema map[string]any
	require.NoError(t, json.Unmarshal([]byte(stdout), &schema))
	props := asMap(t, schema["properties"])
	plugins := asMap(t, asMap(t, props["plugins"])["properties"])
	env := asMap(t, asMap(t, plugins["env"])["properties"])
	assert.Contains(t, env, "allow")
}

// parseShippedSolution returns the solution held by data, or false when data is
// not a valid solution document.
func parseShippedSolution(data []byte) (solution.Solution, bool) {
	var sol solution.Solution
	if err := sol.FromYAML(data); err != nil {
		return solution.Solution{}, false
	}
	return sol, true
}

// TestIntegration_PluginGrants_NoShippedSolutionTripsTheRule proves the
// invalid-plugin-grant rule reports nothing on any solution the repository
// ships: the examples, the integration fixtures and the root actions file. The
// rule is an error, so a false positive would fail the user's own valid
// solution.
func TestIntegration_PluginGrants_NoShippedSolutionTripsTheRule(t *testing.T) {
	t.Parallel()

	root := findProjectRoot()
	reg, err := builtin.DefaultRegistry(context.Background())
	require.NoError(t, err)

	roots := []string{
		filepath.Join(root, "examples"),
		filepath.Join(root, "tests", "integration", "solutions"),
		filepath.Join(root, "actions.yaml"),
	}

	var linted, declaringGrants int
	for _, start := range roots {
		walkErr := filepath.WalkDir(start, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || (filepath.Ext(path) != ".yaml" && filepath.Ext(path) != ".yml") {
				return nil
			}
			data, readErr := os.ReadFile(path)
			if readErr != nil {
				return readErr
			}
			if !bytes.Contains(data, []byte("kind: Solution")) {
				return nil
			}

			sol, ok := parseShippedSolution(data)
			if !ok {
				// A fixture that is deliberately not a valid document has no
				// plugin grants to report on.
				return nil
			}
			linted++
			for _, p := range sol.Bundle.Plugins {
				if len(p.Env)+len(p.AuthHandlers)+len(p.Secrets) > 0 {
					declaringGrants++
					break
				}
			}

			for _, f := range lint.Solution(&sol, path, reg).Findings {
				if f.RuleName == "invalid-plugin-grant" {
					rel, _ := filepath.Rel(root, path)
					t.Errorf("%s: false positive at %s: %s", filepath.ToSlash(rel), f.Location, strings.TrimSpace(f.Message))
				}
			}
			return nil
		})
		require.NoError(t, walkErr)
	}

	// The check must really have run over the shipped solutions, and over
	// solutions that declare grants, or a broken walk would pass it vacuously.
	assert.Greater(t, linted, 100, "the shipped solutions must have been linted")
	assert.Greater(t, declaringGrants, 5, "the shipped solutions that declare grants must have been linted")
}
