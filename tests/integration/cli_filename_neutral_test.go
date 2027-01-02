// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package integration

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegration_Validate_FilenameNeutral(t *testing.T) {
	t.Parallel()

	t.Run("identical all-explicit YAML produces identical findings and passes --strict under any filename or stdin", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()

		allExplicitYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: repo-harness
  version: 1.0.0
  description: Opt-in task workflow with public query resolver
spec:
  resolvers:
    queryInfo:
      description: Public query output
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: ready
  workflow:
    actions:
      build:
        alias: b
        description: Build artifacts
        explicit: true
        provider: message
        inputs:
          message: "building"
      verify:
        description: Verify outputs
        explicit: true
        provider: message
        inputs:
          message: "verifying"
`
		actionsFile := filepath.Join(dir, "actions.yaml")
		harnessFile := filepath.Join(dir, "harness.yaml")
		require.NoError(t, os.WriteFile(actionsFile, []byte(allExplicitYAML), 0o600))
		require.NoError(t, os.WriteFile(harnessFile, []byte(allExplicitYAML), 0o600))

		type findingView struct {
			Severity string `json:"severity"`
			Category string `json:"category"`
			Location string `json:"location"`
			Message  string `json:"message"`
			RuleName string `json:"ruleName"`
			Line     int    `json:"line"`
			Column   int    `json:"column"`
		}
		type validatePayload struct {
			ErrorCount int           `json:"errorCount"`
			WarnCount  int           `json:"warnCount"`
			InfoCount  int           `json:"infoCount"`
			Findings   []findingView `json:"findings"`
		}

		readFindings := func(stdout string) validatePayload {
			var p validatePayload
			require.NoError(t, json.Unmarshal([]byte(stdout), &p), "raw stdout: %s", stdout)
			return p
		}

		actOut, actErr, actCode := runScafctl(t, "validate", "--strict", "-f", actionsFile, "-o", "json")
		require.Equal(t, exitcode.Success, actCode, "actions.yaml --strict stderr: %s", actErr)

		harOut, harErr, harCode := runScafctl(t, "validate", "--strict", "-f", harnessFile, "-o", "json")
		require.Equal(t, exitcode.Success, harCode, "harness.yaml --strict stderr: %s", harErr)

		stdinOut, stdinErr, stdinCode := runScafctlWithStdin(t, strings.NewReader(allExplicitYAML), "validate", "--strict", "-f", "-", "-o", "json")
		require.Equal(t, exitcode.Success, stdinCode, "stdin --strict stderr: %s", stdinErr)

		actPayload := readFindings(actOut)
		harPayload := readFindings(harOut)
		stdinPayload := readFindings(stdinOut)

		assert.Equal(t, actPayload, harPayload, "actions.yaml and harness.yaml must produce identical findings")
		assert.Equal(t, actPayload, stdinPayload, "actions.yaml and stdin must produce identical findings")
		assert.Equal(t, 0, actPayload.ErrorCount)
		assert.Equal(t, 0, actPayload.WarnCount)

		rules := make(map[string]string, len(actPayload.Findings))
		for _, f := range actPayload.Findings {
			rules[f.RuleName] = f.Severity
		}
		assert.Equal(t, "info", rules["no-default-action"])
		assert.Equal(t, "info", rules["unused-resolver"])
	})

	t.Run("unused public resolver and write-tree without defaultOutputDir warn on actions.yaml and harness.yaml alike", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()

		defaultWorkflowYAML := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: write-tree-solution
  version: 1.0.0
  description: Default workflow with unreferenced public resolver and write-tree
spec:
  resolvers:
    typoTarget:
      description: Public resolver left unreferenced due to template typo
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: hello
  workflow:
    actions:
      generate:
        description: Write generated files
        provider: file
        inputs:
          operation: write-tree
          basePath: .
          entries: []
`
		for _, name := range []string{"actions.yaml", "harness.yaml"} {
			filePath := filepath.Join(dir, name)
			require.NoError(t, os.WriteFile(filePath, []byte(defaultWorkflowYAML), 0o600))

			stdout, _, code := runScafctl(t, "validate", "--strict", "-f", filePath, "-o", "json")
			assert.Equal(t, exitcode.ValidationFailed, code, "expected --strict failure for %s", name)

			var payload struct {
				Findings []struct {
					Severity string `json:"severity"`
					RuleName string `json:"ruleName"`
				} `json:"findings"`
			}
			require.NoError(t, json.Unmarshal([]byte(stdout), &payload))

			severities := make(map[string]string)
			for _, f := range payload.Findings {
				severities[f.RuleName] = f.Severity
			}
			assert.Equal(t, "warning", severities["unused-resolver"], "expected unused-resolver warning on %s", name)
			assert.Equal(t, "warning", severities["missing-default-output-dir"], "expected missing-default-output-dir warning on %s", name)
		}
	})
}

func TestIntegration_RunSolution_AllExplicitWarning(t *testing.T) {
	t.Parallel()

	t.Run("warns on stderr with future-error notice, lists actions, and hides under --quiet", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		solFile := filepath.Join(dir, "harness.yaml")
		require.NoError(t, os.WriteFile(solFile, []byte(integrationAllExplicitActionsYAML), 0o600))

		stdout, stderr, code := runScafctlInDir(t, dir, "run", "solution", "-f", solFile, "-o", "json")
		require.Equal(t, exitcode.Success, code, "stderr: %s", stderr)
		assert.Contains(t, stderr, "no default actions; use --action <name> to run one of: build, lint, test (this will become an error in a later release)")
		assert.Contains(t, stderr, "Available actions:")
		assert.Contains(t, stderr, "build (b)")
		assert.Contains(t, stderr, "Compile the binary")

		var envelope map[string]any
		require.NoError(t, json.Unmarshal([]byte(stdout), &envelope))
		assert.Equal(t, "succeeded", envelope["status"])

		// --dry-run shows the same warning on stderr and exits 0.
		dryOut, dryErr, dryCode := runScafctlInDir(t, dir, "run", "solution", "-f", solFile, "--dry-run")
		require.Equal(t, exitcode.Success, dryCode, "stderr: %s", dryErr)
		assert.Contains(t, dryErr, "no default actions; use --action <name> to run one of: build, lint, test (this will become an error in a later release)")
		assert.Contains(t, dryErr, "Available actions:")
		assert.Contains(t, dryOut, "0 action(s) planned")

		// --quiet hides both the warning and the action list.
		_, quietErr, quietCode := runScafctlInDir(t, dir, "run", "solution", "-f", solFile, "--quiet")
		require.Equal(t, exitcode.Success, quietCode)
		assert.Empty(t, quietErr)

		// --action <name> runs the selected action without warning.
		_, selErr, selCode := runScafctlInDir(t, dir, "run", "solution", "-f", solFile, "--action", "build")
		require.Equal(t, exitcode.Success, selCode, "stderr: %s", selErr)
		assert.NotContains(t, selErr, "no default actions")
		assert.NotContains(t, selErr, "Available actions:")
	})

	t.Run("omits future-error notice when finally, workflow.outputs, or saved state is present and still executes finally", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()

		finallyFile := filepath.Join(dir, "with-finally.yaml")
		finallyYAML := integrationAllExplicitActionsYAML + `    finally:
      cleanup:
        provider: file
        inputs:
          operation: write
          path: finally-ran.txt
          content: "done"
`
		require.NoError(t, os.WriteFile(finallyFile, []byte(finallyYAML), 0o600))

		jsonOut, finErr, finCode := runScafctlInDir(t, dir, "run", "solution", "-f", finallyFile, "-o", "json")
		require.Equal(t, exitcode.Success, finCode, "stderr: %s", finErr)
		assert.Contains(t, finErr, "no default actions; use --action <name> to run one of: build, lint, test")
		assert.NotContains(t, finErr, "error in a later release")
		assert.Contains(t, finErr, "Available actions:")

		var finEnvelope map[string]any
		require.NoError(t, json.Unmarshal([]byte(jsonOut), &finEnvelope))
		assert.Equal(t, "succeeded", finEnvelope["status"])

		marker, err := os.ReadFile(filepath.Join(dir, "finally-ran.txt"))
		require.NoError(t, err)
		assert.Equal(t, "done", string(marker))

		outputsFile := filepath.Join(dir, "with-outputs.yaml")
		outputsYAML := integrationAllExplicitActionsYAML + `    outputs:
      statusNote:
        value: "completed"
`
		require.NoError(t, os.WriteFile(outputsFile, []byte(outputsYAML), 0o600))
		outStdout, outStderr, outCode := runScafctlInDir(t, dir, "run", "solution", "-f", outputsFile, "-o", "json")
		require.Equal(t, exitcode.Success, outCode, "stderr: %s", outStderr)
		assert.Contains(t, outStderr, "no default actions; use --action <name> to run one of: build, lint, test")
		assert.NotContains(t, outStderr, "error in a later release")
		var outEnvelope map[string]any
		require.NoError(t, json.Unmarshal([]byte(outStdout), &outEnvelope))
		assert.Equal(t, "succeeded", outEnvelope["status"])

		stateFile := filepath.Join(dir, "with-state.yaml")
		stateTarget := filepath.ToSlash(filepath.Join(dir, "state.json"))
		stateYAML := `state:
  save:
    - provider: file
      inputs:
        path: ` + stateTarget + "\n" + integrationAllExplicitActionsYAML
		require.NoError(t, os.WriteFile(stateFile, []byte(stateYAML), 0o600))
		_, stateStderr, stateCode := runScafctlInDir(t, dir, "run", "solution", "-f", stateFile)
		require.Equal(t, exitcode.Success, stateCode, "stderr: %s", stateStderr)
		assert.Contains(t, stateStderr, "no default actions; use --action <name> to run one of: build, lint, test")
		assert.NotContains(t, stateStderr, "error in a later release")
		_, statErr := os.Stat(filepath.Join(dir, "state.json"))
		assert.NoError(t, statErr)

		disabledStateFile := filepath.Join(dir, "with-disabled-state.yaml")
		disabledStateTarget := filepath.ToSlash(filepath.Join(dir, "disabled-state.json"))
		disabledStateYAML := "state:\n  save:\n    - provider: file\n      enabled: \"false\"\n      inputs:\n        path: " + disabledStateTarget + "\n" + integrationAllExplicitActionsYAML
		require.NoError(t, os.WriteFile(disabledStateFile, []byte(disabledStateYAML), 0o600))
		_, disabledStderr, disabledCode := runScafctlInDir(t, dir, "run", "solution", "-f", disabledStateFile)
		require.Equal(t, exitcode.Success, disabledCode, "stderr: %s", disabledStderr)
		assert.Contains(t, disabledStderr, "no default actions; use --action <name> to run one of: build, lint, test (this will become an error in a later release)")
		_, disabledStatErr := os.Stat(filepath.Join(dir, "disabled-state.json"))
		assert.ErrorIs(t, disabledStatErr, os.ErrNotExist)
	})
}
