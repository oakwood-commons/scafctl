// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package integration

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	pkglint "github.com/oakwood-commons/scafctl/pkg/lint"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegration_Validate_HeaderValidation_APIVersions(t *testing.T) {
	t.Parallel()

	buildSolutionYAML := func(apiVersion string) string {
		return fmt.Sprintf(`# Solution header validation fixture
# Leading comments shift apiVersion to line 3
apiVersion: %s
kind: Solution
metadata:
  name: header-check
  version: 1.0.0
  description: Verify apiVersion validation behavior
spec:
  resolvers:
    greeting:
      description: Static greeting value
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: hello
  workflow:
    actions:
      printGreeting:
        description: Emit greeting message
        provider: message
        inputs:
          message:
            rslvr: greeting
`, apiVersion)
	}

	t.Run("scafctl.io/v1 passes strict validation", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		solPath := filepath.Join(dir, "solution.yaml")
		require.NoError(t, os.WriteFile(solPath, []byte(buildSolutionYAML("scafctl.io/v1")), 0o600))

		stdout, stderr, code := runScafctl(t, "validate", "--strict", "-f", solPath, "-o", "json")
		require.Equal(t, 0, code, "stderr: %s", stderr)

		var res pkglint.Result
		require.NoError(t, json.Unmarshal([]byte(stdout), &res))
		assert.Equal(t, 0, res.ErrorCount)
		assert.Equal(t, 0, res.WarnCount)
	})

	for _, badAPIVersion := range []string{
		"scafctl.io/v2",
		"scafctl.io/v1alpha1",
		"example.io/v1",
	} {
		t.Run(badAPIVersion+" fails and names scafctl.io/v1 at exact line", func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			solPath := filepath.Join(dir, "solution.yaml")
			require.NoError(t, os.WriteFile(solPath, []byte(buildSolutionYAML(badAPIVersion)), 0o600))

			stdout, stderr, code := runScafctl(t, "validate", "--strict", "-f", solPath, "-o", "json")
			assert.Equal(t, exitcode.ValidationFailed, code, "stderr: %s", stderr)

			var res pkglint.Result
			require.NoError(t, json.Unmarshal([]byte(stdout), &res))
			assert.GreaterOrEqual(t, res.ErrorCount, 1)

			var apiFinding *pkglint.Finding
			for _, f := range res.Findings {
				if f.Location == "apiVersion" {
					apiFinding = f
					break
				}
			}
			require.NotNil(t, apiFinding, "expected finding at location apiVersion, got %+v", res.Findings)
			assert.Equal(t, pkglint.SeverityError, apiFinding.Severity)
			assert.Equal(t, "schema-violation", apiFinding.RuleName)
			assert.Equal(t, 3, apiFinding.Line)
			assert.Contains(t, apiFinding.Message, "scafctl.io/v1")
			assert.Contains(t, apiFinding.Message, badAPIVersion)

			humanOut, humanErr, humanCode := runScafctl(t, "validate", "-f", solPath)
			assert.Equal(t, exitcode.ValidationFailed, humanCode)
			assert.Contains(t, humanOut+humanErr, "scafctl.io/v1")
		})
	}
}

func TestIntegration_Validate_HeaderValidation_ReportsMultipleMistakes(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	solPath := filepath.Join(dir, "solution.yaml")
	content := `apiVersion: scafctl.io/v2
kind: solution
metadata:
  name: multi-error-check
  version: 1.0.0
  description: Verify wrong apiVersion does not hide sibling findings
spec:
  resolvers:
    greeting:
      description: References an undefined resolver and carries an unknown key
      unexpectedResolverKey: true
      resolve:
        with:
          - provider: static
            inputs:
              value:
                expr: "_.missingDep"
`
	require.NoError(t, os.WriteFile(solPath, []byte(content), 0o600))

	stdout, stderr, code := runScafctl(t, "validate", "-f", solPath, "-o", "json")
	assert.Equal(t, exitcode.ValidationFailed, code, "stderr: %s", stderr)

	var res pkglint.Result
	require.NoError(t, json.Unmarshal([]byte(stdout), &res))

	var (
		hasAPIVersionViolation bool
		hasKindViolation       bool
		hasSpecSchemaViolation bool
		hasMissingRefViolation bool
	)
	for _, f := range res.Findings {
		switch {
		case f.RuleName == "schema-violation" && f.Location == "apiVersion":
			hasAPIVersionViolation = true
			assert.Equal(t, 1, f.Line)
			assert.Contains(t, f.Message, "scafctl.io/v1")
		case f.RuleName == "schema-violation" && f.Location == "kind":
			hasKindViolation = true
			assert.Equal(t, 2, f.Line)
			assert.Contains(t, f.Message, "Solution")
		case f.RuleName == "schema-violation" && f.Location == "spec.resolvers":
			hasSpecSchemaViolation = true
			assert.Contains(t, f.Message, "unexpectedResolverKey")
		case f.RuleName == "unknown-resolver-reference":
			hasMissingRefViolation = true
		}
	}

	assert.True(t, hasAPIVersionViolation, "expected apiVersion schema violation in %+v", res.Findings)
	assert.True(t, hasKindViolation, "expected kind schema violation in %+v", res.Findings)
	assert.True(t, hasSpecSchemaViolation, "expected spec unknown-key violation in %+v", res.Findings)
	assert.True(t, hasMissingRefViolation, "expected non-schema semantic error in %+v", res.Findings)
}

func TestIntegration_Validate_BatchDiscovery_MistypedHeadersAndIgnoredFiles(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "templates"), 0o750))

	validSolution := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: clean-root
  version: 1.0.0
  description: Clean root solution
spec:
  resolvers:
    val:
      description: Static value
      resolve:
        with:
          - provider: static
            inputs:
              value: ok
`
	otherYAML := `apiVersion: scafctl.io/v2
kind: solution
metadata:
  name: mistyped-both
  version: 1.0.0
  description: Non-standard filename with mistyped apiVersion and lowercase kind
spec:
  resolvers:
    val:
      description: Static value
      resolve:
        with:
          - provider: static
            inputs:
              value: ok
`
	prefixOnlyYML := `apiVersion: scafctl.io/v1alpha1
kind: CustomResource
metadata:
  name: prefix-match
  version: 1.0.0
  description: Discovered via scafctl.io/ prefix
spec:
  resolvers:
    val:
      description: Static value
      resolve:
        with:
          - provider: static
            inputs:
              value: ok
`
	kindOnlyYAML := `apiVersion: example.io/v1
kind: SOLUTION
metadata:
  name: kind-match
  version: 1.0.0
  description: Discovered via case-insensitive Solution kind
spec:
  resolvers:
    val:
      description: Static value
      resolve:
        with:
          - provider: static
            inputs:
              value: ok
`
	validAPILowerKindYAML := `apiVersion: scafctl.io/v1
kind: solution
metadata:
  name: valid-api-lower-kind
  version: 1.0.0
  description: Valid apiVersion with lowercase kind
spec:
  resolvers:
    val:
      description: Static value
      resolve:
        with:
          - provider: static
            inputs:
              value: ok
`
	mistypedJSON := `{
  "apiVersion": "scafctl.io/v2",
  "kind": "solution",
  "metadata": {
    "name": "json-mistyped",
    "version": "1.0.0",
    "description": "JSON solution with mistyped headers"
  },
  "spec": {
    "resolvers": {
      "val": {
        "description": "Static value",
        "resolve": {
          "with": [{"provider": "static", "inputs": {"value": "ok"}}]
        }
      }
    }
  }
}`

	// Files without a scafctl header that must remain ignored in directory and glob discovery.
	composedPartial := `spec:
  resolvers:
    partialVal:
      resolve:
        with:
          - provider: static
            inputs:
              value: from-partial
`
	k8sManifest := `apiVersion: apps/v1
kind: Deployment
metadata:
  name: demo-app
`
	templateFile := "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: {{ .appName }}\n"
	valuesYAML := "replicaCount: 2\nimage:\n  tag: latest\n"
	packageJSON := `{"name": "unrelated-pkg", "version": "1.0.0"}`
	goTaskFile := "version: \"3\"\ntasks:\n  build:\n    cmds:\n      - go build ./...\n"

	require.NoError(t, os.WriteFile(filepath.Join(root, "solution.yaml"), []byte(validSolution), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(root, "other.yaml"), []byte(otherYAML), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(root, "prefix-only.yml"), []byte(prefixOnlyYML), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(root, "kind-only.yaml"), []byte(kindOnlyYAML), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(root, "valid-api-lower-kind.yaml"), []byte(validAPILowerKindYAML), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(root, "other.json"), []byte(mistypedJSON), 0o600))

	require.NoError(t, os.WriteFile(filepath.Join(root, "composed-part.yaml"), []byte(composedPartial), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(root, "templates", "deployment.yaml"), []byte(k8sManifest), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(root, "templates", "configmap.yaml.tpl"), []byte(templateFile), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(root, "values.yaml"), []byte(valuesYAML), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(root, "package.json"), []byte(packageJSON), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(root, "taskfile.yaml"), []byte(goTaskFile), 0o600))

	t.Run("directory target checks mistyped headers and skips unrelated files", func(t *testing.T) {
		t.Parallel()
		stdout, stderr, code := runScafctlInDir(t, root, "validate", "-f", ".", "-o", "json")
		assert.Equal(t, exitcode.ValidationFailed, code, "stderr: %s", stderr)

		var batch pkglint.BatchResult
		require.NoError(t, json.Unmarshal([]byte(stdout), &batch))

		byFile := make(map[string]*pkglint.BatchFileSummary, len(batch.Files))
		for _, f := range batch.Files {
			byFile[f.File] = f
		}

		assert.ElementsMatch(t, []string{
			"kind-only.yaml",
			"other.json",
			"other.yaml",
			"prefix-only.yml",
			"solution.yaml",
			"valid-api-lower-kind.yaml",
		}, mapFileNames(batch.Files))

		assert.Equal(t, 0, byFile["solution.yaml"].ErrorCount)
		for _, broken := range []string{"other.yaml", "prefix-only.yml", "kind-only.yaml", "other.json"} {
			summary := byFile[broken]
			require.NotNil(t, summary, "expected %s in batch results", broken)
			assert.GreaterOrEqual(t, summary.ErrorCount, 1, "expected errors in %s", broken)
			assertFindingMentions(t, summary.Findings, "apiVersion", "scafctl.io/v1")
		}
		lowerKindSummary := byFile["valid-api-lower-kind.yaml"]
		require.NotNil(t, lowerKindSummary)
		assert.Equal(t, 1, lowerKindSummary.ErrorCount)
		assertFindingMentions(t, lowerKindSummary.Findings, "kind", "Solution")
	})

	t.Run("wildcard glob targets apply same header rules", func(t *testing.T) {
		t.Parallel()
		stdout, stderr, code := runScafctlInDir(t, root,
			"validate", "-f", "**/*.yaml", "-f", "**/*.yml", "-f", "**/*.json", "-o", "json")
		assert.Equal(t, exitcode.ValidationFailed, code, "stderr: %s", stderr)

		var batch pkglint.BatchResult
		require.NoError(t, json.Unmarshal([]byte(stdout), &batch))

		assert.ElementsMatch(t, []string{
			"kind-only.yaml",
			"other.json",
			"other.yaml",
			"prefix-only.yml",
			"solution.yaml",
			"valid-api-lower-kind.yaml",
		}, mapFileNames(batch.Files))
	})
}

func TestIntegration_RunSolution_APIVersionBehaviorUnchanged(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	validPath := filepath.Join(dir, "valid.yaml")
	invalidPath := filepath.Join(dir, "invalid.yaml")

	baseYAML := func(apiVersion string) string {
		return fmt.Sprintf(`apiVersion: %s
kind: Solution
metadata:
  name: run-header-check
  version: 1.0.0
spec:
  resolvers:
    out:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: ok
  workflow:
    actions:
      emit:
        provider: message
        inputs:
          message:
            rslvr: out
`, apiVersion)
	}

	require.NoError(t, os.WriteFile(validPath, []byte(baseYAML("scafctl.io/v1")), 0o600))
	require.NoError(t, os.WriteFile(invalidPath, []byte(baseYAML("scafctl.io/v2")), 0o600))

	_, validStderr, validCode := runScafctl(t, "run", "solution", "-f", validPath, "-o", "json")
	assert.Equal(t, 0, validCode, "stderr: %s", validStderr)

	_, invalidStderr, invalidCode := runScafctl(t, "run", "solution", "-f", invalidPath)
	assert.NotEqual(t, 0, invalidCode)
	assert.Contains(t, invalidStderr, "apiVersion must be scafctl.io/v1")
}

func mapFileNames(files []*pkglint.BatchFileSummary) []string {
	out := make([]string, 0, len(files))
	for _, f := range files {
		out = append(out, f.File)
	}
	return out
}

func assertFindingMentions(t *testing.T, findings []*pkglint.Finding, location, substr string) {
	t.Helper()
	for _, f := range findings {
		if f.Location == location && strings.Contains(f.Message, substr) {
			return
		}
	}
	t.Fatalf("no finding at location %q mentioning %q in %+v", location, substr, findings)
}
