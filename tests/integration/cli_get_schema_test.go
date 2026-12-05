// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package integration

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

const integrationGetSchemaSolutionYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: orchestrator-service
  displayName: Orchestrator Service Template
  version: 1.0.0
  description: Provision and deploy a microservice through a workflow UI
  usage:
    synopsis: Self-service microservice provisioning workflow
spec:
  resolvers:
    serviceName:
      type: string
      displayName: Service Name
      description: Lowercase service slug
      example: payments-api
      resolve:
        with:
          - provider: parameter
            inputs:
              key: serviceName
      validate:
        with:
          - provider: validation
            inputs:
              match: "^[a-z][a-z0-9-]{2,62}$"
    environment:
      type: string
      description: Target environment tier
      resolve:
        with:
          - provider: parameter
            inputs:
              key: environment
              default: dev
      validate:
        with:
          - provider: validation
            inputs:
              expression: '__self in ["dev", "staging", "prod"]'
    replicas:
      type: int
      description: Replica count
      resolve:
        with:
          - provider: parameter
            inputs:
              key: replicas
              default: 2
      validate:
        with:
          - provider: validation
            inputs:
              expression: "__self >= 1 && __self <= 10"
    registryToken:
      type: string
      sensitive: true
      description: Container registry token
      resolve:
        with:
          - provider: parameter
            inputs:
              key: registryToken
    rolloutWave:
      type: string
      description: Progressive rollout wave
      resolve:
        with:
          - provider: parameter
            inputs:
              key: rolloutWave
              default: canary
  workflow:
    actions:
      provision:
        description: Provision service infrastructure
        provider: message
        inputs:
          message:
            expr: "_.serviceName + ':' + _.environment + ':' + string(_.replicas) + ':' + _.registryToken"
      deploy:
        alias: d
        description: Execute progressive deployment wave
        explicit: true
        provider: message
        inputs:
          message:
            expr: "_.serviceName + ':' + _.rolloutWave"
`

func TestIntegration_GetSchema_EndToEnd(t *testing.T) {
	t.Parallel()

	env := isolatedCatalogEnv(t)
	solDir := t.TempDir()
	solFile := filepath.Join(solDir, "solution.yaml")
	require.NoError(t, os.WriteFile(solFile, []byte(integrationGetSchemaSolutionYAML), 0o600))

	overrideFile := filepath.Join(solDir, "overrides.yaml")
	require.NoError(t, os.WriteFile(overrideFile, []byte(`
ui:order:
  - serviceName
  - environment
  - replicas
  - registryToken
properties:
  environment:
    ui:widget: radio
    ui:description: Choose deployment tier
    ui:props:
      inline: true
  registryToken:
    ui:widget: password
`), 0o600))

	// 1. Default invocation (-o auto) outputs clean YAML schema; plural alias 'schemas' also resolves.
	yamlOut, stderr, code := runScafctlWithEnv(t, env, "get", "schema", "-f", solFile)
	require.Equal(t, exitcode.Success, code, "get schema YAML failed: %s", stderr)
	var parsedYAML map[string]any
	require.NoError(t, yaml.Unmarshal([]byte(yamlOut), &parsedYAML))
	assert.Equal(t, "https://json-schema.org/draft/2020-12/schema", parsedYAML["$schema"])
	assert.Equal(t, "Orchestrator Service Template", parsedYAML["title"])
	assert.Equal(t, []any{"registryToken", "serviceName"}, parsedYAML["required"])

	pluralOut, stderr, code := runScafctlWithEnv(t, env, "get", "schemas", "-f", solFile, "-o", "json")
	require.Equal(t, exitcode.Success, code, "get schemas -o json failed: %s", stderr)
	var parsedJSON map[string]any
	require.NoError(t, json.Unmarshal([]byte(pluralOut), &parsedJSON))
	props := parsedJSON["properties"].(map[string]any)
	assert.Contains(t, props, "serviceName")
	assert.Contains(t, props, "environment")
	assert.Contains(t, props, "replicas")
	assert.Contains(t, props, "registryToken")
	assert.NotContains(t, props, "rolloutWave")

	tokProp := props["registryToken"].(map[string]any)
	assert.Equal(t, "password", tokProp["format"])
	assert.Equal(t, true, tokProp["writeOnly"])

	// 2. Round-trip generated schema through 'scafctl validate schema'.
	schemaOutPath := filepath.Join(solDir, "generated.schema.json")
	_, stderr, code = runScafctlWithEnv(t, env, "get", "schema", "-f", solFile, "--output-file", schemaOutPath)
	require.Equal(t, exitcode.Success, code, "get schema --output-file failed: %s", stderr)

	validDataPath := filepath.Join(solDir, "valid-params.json")
	require.NoError(t, os.WriteFile(validDataPath, []byte(`{
  "serviceName": "billing-api",
  "environment": "staging",
  "replicas": 3,
  "registryToken": "tok-123"
}`), 0o600))
	_, stderr, code = runScafctlWithEnv(t, env, "validate", "schema", "--schema", schemaOutPath, "--data", validDataPath, "-o", "quiet")
	require.Equal(t, exitcode.Success, code, "validate schema on valid payload failed: %s", stderr)

	invalidDataPath := filepath.Join(solDir, "invalid-params.json")
	require.NoError(t, os.WriteFile(invalidDataPath, []byte(`{
  "serviceName": "BAD_UPPERCASE",
  "environment": "unknown",
  "replicas": 99
}`), 0o600))
	_, _, code = runScafctlWithEnv(t, env, "validate", "schema", "--schema", schemaOutPath, "--data", invalidDataPath, "-o", "quiet")
	assert.Equal(t, exitcode.ValidationFailed, code)

	// 3. Action scoping (--action deploy / -a d) and --override-file deep-merge.
	actOut, stderr, code := runScafctlWithEnv(t, env, "get", "schema", "-f", solFile, "--action", "deploy", "-o", "json")
	require.Equal(t, exitcode.Success, code, "get schema --action deploy failed: %s", stderr)
	var actSchema map[string]any
	require.NoError(t, json.Unmarshal([]byte(actOut), &actSchema))
	actProps := actSchema["properties"].(map[string]any)
	assert.Len(t, actProps, 2)
	assert.Contains(t, actProps, "serviceName")
	assert.Contains(t, actProps, "rolloutWave")
	assert.Equal(t, []any{"serviceName"}, actSchema["required"])

	ovrOut, stderr, code := runScafctlWithEnv(t, env, "get", "schema", "-f", solFile, "--override-file", overrideFile, "-o", "json")
	require.Equal(t, exitcode.Success, code, "get schema --override-file failed: %s", stderr)
	var ovrSchema map[string]any
	require.NoError(t, json.Unmarshal([]byte(ovrOut), &ovrSchema))
	assert.Equal(t, []any{"serviceName", "environment", "replicas", "registryToken"}, ovrSchema["ui:order"])
	ovrEnv := ovrSchema["properties"].(map[string]any)["environment"].(map[string]any)
	assert.Equal(t, "radio", ovrEnv["ui:widget"])
	assert.Equal(t, "Choose deployment tier", ovrEnv["ui:description"])

	// 4. Scalar CEL -e projection emits bare plain text.
	scalarOut, stderr, code := runScafctlWithEnv(t, env, "get", "schema", "-f", solFile, "-e", "_.properties.serviceName.type")
	require.Equal(t, exitcode.Success, code, "get schema -e scalar failed: %s", stderr)
	assert.Equal(t, "string\n", scalarOut)

	// 5. Catalog resolution (bare name and name@version), auto-discovery, and empty-dir bare help.
	_, stderr, code = runScafctlWithEnv(t, env, "package", "solution", "-f", solFile, "--skip-tests")
	require.Equal(t, exitcode.Success, code, "package solution failed: %s", stderr)

	emptyDir := t.TempDir()
	catOut, stderr, code := runScafctlWithEnvInDir(t, emptyDir, env, "get", "schema", "orchestrator-service@1.0.0", "-o", "json")
	require.Equal(t, exitcode.Success, code, "get schema catalog ref failed: %s", stderr)
	assert.Contains(t, catOut, `"Orchestrator Service Template"`)

	// Bare invocation in empty dir prints help and exits 0.
	helpOut, stderr, code := runScafctlWithEnvInDir(t, emptyDir, env, "get", "schema")
	require.Equal(t, exitcode.Success, code, "bare get schema in empty dir failed: %s", stderr)
	assert.Contains(t, helpOut, "Generate a JSON Schema")

	// Bare invocation in solution directory auto-discovers solution.yaml.
	discOut, stderr, code := runScafctlWithEnvInDir(t, solDir, env, "get", "schema")
	require.Equal(t, exitcode.Success, code, "bare get schema auto-discovery failed: %s", stderr)
	assert.Contains(t, discOut, "Orchestrator Service Template")

	// Strict -f rejection on catalog bare name.
	_, stderr, code = runScafctlWithEnvInDir(t, emptyDir, env, "get", "schema", "-f", "orchestrator-service")
	assert.Equal(t, exitcode.InvalidInput, code)
	assert.Contains(t, stderr, "scafctl get schema orchestrator-service")
}

func TestIntegration_GetSchema_CommittedExample(t *testing.T) {
	t.Parallel()

	env := isolatedCatalogEnv(t)
	projectRoot := findProjectRoot()
	exampleFile := filepath.Join(projectRoot, "examples", "inspect", "ui-schema.yaml")
	overridesFile := filepath.Join(projectRoot, "examples", "inspect", "ui-schema-overrides.yaml")

	// Execute default workflow directly against the committed example.
	provOut, stderr, code := runScafctlWithEnv(t, env, "run", "solution", "-f", exampleFile,
		"-r", "serviceName=billing-api", "-r", "environment=staging", "-r", "replicas=3", "-r", "registryToken=tok-123")
	require.Equal(t, exitcode.Success, code, "run solution on ui-schema example failed: %s", stderr)
	assert.Contains(t, provOut, "Provisioning billing-api in staging (3 replicas, auth=true)")

	// Execute the scoped explicit deploy entrypoint directly against the committed example.
	deployOut, stderr, code := runScafctlWithEnv(t, env, "run", "action", "deploy", "-f", exampleFile,
		"-r", "serviceName=billing-api", "-r", "rolloutStrategy=blue-green")
	require.Equal(t, exitcode.Success, code, "run action deploy on ui-schema example failed: %s", stderr)
	assert.Contains(t, deployOut, "Deploying billing-api using blue-green strategy")

	// Verify get schema + overrides against the committed example files.
	schemaOut, stderr, code := runScafctlWithEnv(t, env, "get", "schema", "-f", exampleFile, "--override-file", overridesFile, "-o", "json")
	require.Equal(t, exitcode.Success, code, "get schema on ui-schema example failed: %s", stderr)
	var schemaDoc map[string]any
	require.NoError(t, json.Unmarshal([]byte(schemaOut), &schemaDoc))
	assert.Equal(t, "Service Provisioner", schemaDoc["title"])
	props := schemaDoc["properties"].(map[string]any)
	assert.Contains(t, props, "serviceName")
	assert.Contains(t, props, "registryToken")
	assert.NotContains(t, props, "rolloutStrategy")
}
