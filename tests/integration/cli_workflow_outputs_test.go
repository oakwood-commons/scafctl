// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package integration

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegration_WorkflowOutputsCLI(t *testing.T) {
	t.Parallel()

	const standaloneSolutionYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: workflow-outputs-cli
  version: 1.0.0
spec:
  resolvers:
    host:
      resolve:
        with:
          - provider: static
            inputs:
              value: svc.example.test
  workflow:
    actions:
      build:
        provider: cel
        inputs:
          expression: '{"appId": "app-789", "token": "my-secret-cli-token", "pin": "42"}'
      optional:
        provider: message
        when:
          expr: "false"
        inputs:
          message: "never"
    outputs:
      appId:
        description: Application identifier
        value:
          expr: "__actions.build.results.appId"
      url:
        value:
          tmpl: "https://{{ ._.host }}/apps/{{ .__actions.build.results.appId }}"
      apiToken:
        sensitive: true
        value:
          expr: "__actions.build.results.token"
      shortPin:
        sensitive: true
        value:
          expr: "__actions.build.results.pin"
      skippedRef:
        value:
          expr: "__actions.optional.results.message"
`

	t.Run("standalone human output renders Outputs section, masks sensitive, and warns on stderr", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		solFile := filepath.Join(dir, "solution.yaml")
		require.NoError(t, os.WriteFile(solFile, []byte(standaloneSolutionYAML), 0o600))

		env := map[string]string{
			"XDG_CONFIG_HOME": filepath.Join(dir, "cfg"),
			"XDG_DATA_HOME":   filepath.Join(dir, "data"),
			"XDG_CACHE_HOME":  filepath.Join(dir, "cache"),
			"NO_COLOR":        "1",
		}
		stdout, stderr, code := runBinaryIsolatedEnv(t, binaryPath, dir, []string{"GITHUB_ACTIONS"}, env, "run", "solution", "-f", solFile)
		require.Equal(t, 0, code, "stderr=%s", stderr)

		assert.Contains(t, stdout, "Outputs:")
		assert.Contains(t, stdout, "appId = app-789")
		assert.Contains(t, stdout, "url = https://svc.example.test/apps/app-789")
		assert.Contains(t, stdout, "apiToken = <sensitive>")
		assert.Contains(t, stdout, "shortPin = <sensitive>")
		assert.Contains(t, stdout, "skippedRef = null")
		assert.NotContains(t, stdout, "my-secret-cli-token")
		assert.Contains(t, stderr, "skippedRef")
	})

	t.Run("standalone JSON output includes top-level outputs and masks sensitive values including short strings", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		solFile := filepath.Join(dir, "solution.yaml")
		require.NoError(t, os.WriteFile(solFile, []byte(standaloneSolutionYAML), 0o600))

		env := map[string]string{
			"XDG_CONFIG_HOME": filepath.Join(dir, "cfg"),
			"XDG_DATA_HOME":   filepath.Join(dir, "data"),
			"XDG_CACHE_HOME":  filepath.Join(dir, "cache"),
			"NO_COLOR":        "1",
		}
		stdout, stderr, code := runBinaryIsolatedEnv(t, binaryPath, dir, []string{"GITHUB_ACTIONS"}, env, "run", "solution", "-f", solFile, "-o", "json")
		require.Equal(t, 0, code, "stderr=%s", stderr)

		var doc map[string]any
		require.NoError(t, json.Unmarshal([]byte(stdout), &doc))
		assert.Equal(t, "succeeded", doc["status"])

		outputs, ok := doc["outputs"].(map[string]any)
		require.True(t, ok, "expected top-level outputs object")
		assert.Equal(t, "app-789", outputs["appId"])
		assert.Equal(t, "https://svc.example.test/apps/app-789", outputs["url"])
		assert.Equal(t, redact.RedactedPlaceholder, outputs["apiToken"])
		assert.Equal(t, redact.RedactedPlaceholder, outputs["shortPin"])
		assert.Nil(t, outputs["skippedRef"])
		assert.NotContains(t, stdout, "my-secret-cli-token")

		actions, ok := doc["actions"].(map[string]any)
		require.True(t, ok)
		buildRes := actions["build"].(map[string]any)["results"].(map[string]any)
		assert.Equal(t, redact.RedactedPlaceholder, buildRes["token"])
		assert.Equal(t, redact.RedactedPlaceholder, buildRes["pin"])
	})

	t.Run("failure JSON envelope preserves outputs that evaluated while setting failed-action output to null", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		solFile := filepath.Join(dir, "solution.yaml")
		const failingYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: workflow-outputs-fail
  version: 1.0.0
spec:
  workflow:
    actions:
      good:
        provider: cel
        inputs:
          expression: '{"id": "created-1"}'
      bad:
        provider: cel
        dependsOn: [good]
        inputs:
          expression: "1 / 0"
    outputs:
      createdId:
        value:
          expr: "__actions.good.results.id"
      badRef:
        value:
          expr: "__actions.bad.results"
`
		require.NoError(t, os.WriteFile(solFile, []byte(failingYAML), 0o600))

		env := map[string]string{
			"XDG_CONFIG_HOME": filepath.Join(dir, "cfg"),
			"XDG_DATA_HOME":   filepath.Join(dir, "data"),
			"XDG_CACHE_HOME":  filepath.Join(dir, "cache"),
			"NO_COLOR":        "1",
		}
		stdout, stderr, code := runBinaryIsolatedEnv(t, binaryPath, dir, []string{"GITHUB_ACTIONS"}, env, "run", "solution", "-f", solFile, "-o", "json")
		assert.Equal(t, exitcode.ActionFailed, code, "stderr=%s", stderr)

		var doc map[string]any
		require.NoError(t, json.Unmarshal([]byte(stdout), &doc))
		assert.Equal(t, "failed", doc["status"])

		outputs, ok := doc["outputs"].(map[string]any)
		require.True(t, ok, "failure envelope must include outputs that evaluated")
		assert.Equal(t, "created-1", outputs["createdId"])
		assert.Nil(t, outputs["badRef"])
	})

	t.Run("run action subset emits outputs for executed actions and null with warning for pruned aliased actions", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		solFile := filepath.Join(dir, "solution.yaml")
		const subsetYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: workflow-outputs-subset
  version: 1.0.0
spec:
  workflow:
    actions:
      keep:
        provider: cel
        inputs:
          expression: '{"id": "kept-1"}'
      pruned:
        alias: pr
        provider: cel
        inputs:
          expression: '{"id": "pruned-1"}'
    outputs:
      keptId:
        value:
          expr: "__actions.keep.results.id"
      prunedByAlias:
        value:
          expr: "pr.results.id"
`
		require.NoError(t, os.WriteFile(solFile, []byte(subsetYAML), 0o600))

		env := map[string]string{
			"XDG_CONFIG_HOME": filepath.Join(dir, "cfg"),
			"XDG_DATA_HOME":   filepath.Join(dir, "data"),
			"XDG_CACHE_HOME":  filepath.Join(dir, "cache"),
			"NO_COLOR":        "1",
		}
		stdout, stderr, code := runBinaryIsolatedEnv(t, binaryPath, dir, []string{"GITHUB_ACTIONS"}, env, "run", "action", "keep", "-f", solFile)
		require.Equal(t, 0, code, "stderr=%s", stderr)
		assert.Contains(t, stdout, "Outputs:")
		assert.Contains(t, stdout, "keptId = kept-1")
		assert.Contains(t, stdout, "prunedByAlias = null")
		assert.Contains(t, stderr, "pruned (not-run)")

		jsonOut, jsonErr, jsonCode := runBinaryIsolatedEnv(t, binaryPath, dir, []string{"GITHUB_ACTIONS"}, env, "run", "action", "keep", "-f", solFile, "-o", "json")
		require.Equal(t, 0, jsonCode, "stderr=%s", jsonErr)
		var doc map[string]any
		require.NoError(t, json.Unmarshal([]byte(jsonOut), &doc))
		outputs, ok := doc["outputs"].(map[string]any)
		require.True(t, ok)
		assert.Equal(t, "kept-1", outputs["keptId"])
		assert.Nil(t, outputs["prunedByAlias"])
	})
}
