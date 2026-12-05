// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package integration

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/cmd/scafctl"
	"github.com/oakwood-commons/scafctl/pkg/paths"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const grammarCatalogSolutionYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: grammar-demo
  version: 1.0.0
  description: Demo solution for CLI grammar verification
spec:
  resolvers:
    env:
      description: Target environment
      type: string
      resolve:
        with:
          - provider: parameter
            inputs:
              key: env
              default: dev
  workflow:
    actions:
      greet:
        description: Print greeting
        provider: message
        inputs:
          message:
            expr: "'hello-' + _.env"
      deploy:
        description: Explicit deploy task
        explicit: true
        provider: message
        inputs:
          message:
            expr: "'deploy-' + _.env"
  testing:
    cases:
      smoke:
        description: Verify resolver output
        command: [run, resolver]
        args: ["-o", "json"]
        assertions:
          - expression: __exitCode == 0
`

func TestIntegration_CLIGrammar_RunBareHint(t *testing.T) {
	t.Parallel()

	_, stderr, exitCode := runScafctl(t, "run", "my-app")
	assert.NotEqual(t, 0, exitCode)
	assert.Contains(t, stderr, `"scafctl run solution my-app"`)
	assert.Contains(t, stderr, `"scafctl run action my-app"`)

	stdout, _, helpExit := runScafctl(t, "run")
	assert.Equal(t, 0, helpExit)
	assert.Contains(t, stdout, "SUBCOMMANDS:")
}

func TestIntegration_CLIGrammar_StrictFileFlagRejection(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		args     []string
		wantHint string
	}{
		{name: "run solution -f catalog", args: []string{"run", "solution", "-f", "my-app"}, wantHint: "scafctl run solution my-app"},
		{name: "run action -f catalog", args: []string{"run", "action", "deploy", "-f", "my-app"}, wantHint: "scafctl run action -s my-app"},
		{name: "run resolver -f catalog", args: []string{"run", "resolver", "-f", "my-app"}, wantHint: "scafctl run resolver -s my-app"},
		{name: "validate resolver -f catalog", args: []string{"validate", "resolver", "-f", "my-app"}, wantHint: "scafctl validate resolver -s my-app"},
		{name: "validate -f catalog", args: []string{"validate", "-f", "my-app"}, wantHint: "scafctl validate my-app"},
		{name: "validate solution -f catalog", args: []string{"validate", "solution", "-f", "my-app"}, wantHint: "scafctl validate solution my-app"},
		{name: "lint -f catalog", args: []string{"lint", "-f", "my-app"}, wantHint: "scafctl lint my-app"},
		{name: "lint solution -f catalog", args: []string{"lint", "solution", "-f", "my-app"}, wantHint: "scafctl lint solution my-app"},
		{name: "test -f catalog", args: []string{"test", "-f", "my-app"}, wantHint: "scafctl test my-app"},
		{name: "render -f catalog", args: []string{"render", "-f", "my-app"}, wantHint: "scafctl render my-app"},
		{name: "render solution -f catalog", args: []string{"render", "solution", "-f", "my-app"}, wantHint: "scafctl render solution my-app"},
		{name: "get solution -f catalog", args: []string{"get", "solution", "-f", "my-app"}, wantHint: "scafctl get solution my-app"},
		{name: "diff solution -f catalog", args: []string{"diff", "solution", "-f", "my-app@1.0.0", "-f", "./b.yaml"}, wantHint: "scafctl diff solution my-app@1.0.0"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, stderr, exitCode := runScafctl(t, tc.args...)
			assert.NotEqual(t, 0, exitCode)
			assert.Contains(t, stderr, tc.wantHint)
		})
	}
}

func TestIntegration_CLIGrammar_CatalogWorkflowAndSymmetry(t *testing.T) {
	t.Parallel()

	env := isolatedCatalogEnv(t)
	solDir := t.TempDir()
	solFile := filepath.Join(solDir, "solution.yaml")
	require.NoError(t, os.WriteFile(solFile, []byte(grammarCatalogSolutionYAML), 0o600))

	// Package using the plural alias "solutions"
	_, stderr, exitCode := runScafctlWithEnv(t, env, "package", "solutions", "-f", solFile, "--skip-tests")
	require.Equal(t, 0, exitCode, "package solutions failed: %s", stderr)

	// 1. run solution with positional key=value and -a shorthand
	stdout, stderr, exitCode := runScafctlWithEnvInDir(t, t.TempDir(), env,
		"run", "solution", "grammar-demo", "-a", "deploy", "env=prod", "-o", "json")
	require.Equal(t, 0, exitCode, "run solution -a failed: %s", stderr)
	assert.Contains(t, stdout, "deploy-prod")
	assert.NotContains(t, stdout, "hello-prod")

	// 2. run solution rejects two bare positional args with actionable -a hint
	_, stderr, exitCode = runScafctlWithEnvInDir(t, t.TempDir(), env, "run", "solution", "grammar-demo", "deploy")
	assert.NotEqual(t, 0, exitCode)
	assert.Contains(t, stderr, "scafctl run solution grammar-demo -a deploy")

	// 3. run action -s <catalog-name> and run action --list -s <catalog-name>
	stdout, stderr, exitCode = runScafctlWithEnvInDir(t, t.TempDir(), env,
		"run", "action", "deploy", "-s", "grammar-demo", "env=stage", "-o", "json")
	require.Equal(t, 0, exitCode, "run action -s failed: %s", stderr)
	assert.Contains(t, stdout, "deploy-stage")

	stdout, stderr, exitCode = runScafctlWithEnvInDir(t, t.TempDir(), env,
		"run", "action", "--list", "-s", "grammar-demo", "-o", "json")
	require.Equal(t, 0, exitCode, "run action --list -s failed: %s", stderr)
	assert.True(t, json.Valid([]byte(strings.TrimSpace(stdout))))
	assert.Contains(t, stdout, "scafctl run action deploy -s grammar-demo")

	// 4. run resolver -s <catalog-name>, -a shorthand, and --version dynamic help
	stdout, stderr, exitCode = runScafctlWithEnvInDir(t, t.TempDir(), env,
		"run", "resolver", "-s", "grammar-demo", "-a", "deploy", "env=qa", "-o", "json")
	require.Equal(t, 0, exitCode, "run resolver -s -a failed: %s", stderr)
	assert.Contains(t, stdout, `"env": "qa"`)

	helpStdout, helpStderr, helpCode := runScafctlWithEnvInDir(t, t.TempDir(), env,
		"run", "resolver", "-s", "grammar-demo", "--version", "^1.0.0", "--help")
	require.Equal(t, 0, helpCode, "run resolver -s --version --help failed: %s", helpStderr)
	assert.Contains(t, helpStdout, "Target environment")

	// 5. validate resolver -s <catalog-name>
	_, stderr, exitCode = runScafctlWithEnvInDir(t, t.TempDir(), env,
		"validate", "resolver", "-s", "grammar-demo", "-o", "quiet")
	require.Equal(t, 0, exitCode, "validate resolver -s failed: %s", stderr)

	// 6. lint solution (-f and positional catalog ref, plus sol/s/solutions aliases)
	for _, sub := range []string{"solution", "sol", "s", "solutions"} {
		_, stderr, exitCode = runScafctlWithEnvInDir(t, t.TempDir(), env, "lint", sub, "grammar-demo", "-o", "quiet")
		require.Equal(t, 0, exitCode, "lint %s catalog failed: %s", sub, stderr)
	}
	_, stderr, exitCode = runScafctl(t, "lint", "solution", "-f", solFile, "-o", "quiet")
	require.Equal(t, 0, exitCode, "lint solution -f failed: %s", stderr)

	// 7. root validate (-f file, positional catalog ref, and -f - stdin)
	_, stderr, exitCode = runScafctl(t, "validate", "-f", solFile, "-o", "quiet")
	require.Equal(t, 0, exitCode, "validate -f failed: %s", stderr)

	_, stderr, exitCode = runScafctlWithEnvInDir(t, t.TempDir(), env, "validate", "grammar-demo", "-o", "quiet")
	require.Equal(t, 0, exitCode, "validate catalog ref failed: %s", stderr)

	_, stderr, exitCode = runScafctlWithStdin(t, strings.NewReader(grammarCatalogSolutionYAML), "validate", "-f", "-", "-o", "quiet")
	require.Equal(t, 0, exitCode, "validate -f - failed: %s", stderr)

	getStdinOut, getStdinErr, getStdinCode := runScafctlWithStdin(t, strings.NewReader(grammarCatalogSolutionYAML), "get", "solution", "-f", "-", "-o", "json")
	require.Equal(t, 0, getStdinCode, "get solution -f - failed: %s", getStdinErr)
	assert.Contains(t, getStdinOut, `"name": "grammar-demo"`)

	// 8. root test with FunctionalOptions flags (-f and --dry-run)
	_, stderr, exitCode = runScafctl(t, "test", "-f", solFile, "--dry-run", "-o", "quiet")
	require.Equal(t, 0, exitCode, "test -f --dry-run failed: %s", stderr)

	// 9. Normalized aliases across validate, get, diff, render, plugins
	for _, alias := range []string{"sol", "s", "solutions"} {
		_, stderr, exitCode = runScafctl(t, "validate", alias, "-f", solFile, "-o", "quiet")
		require.Equal(t, 0, exitCode, "validate %s failed: %s", alias, stderr)

		_, stderr, exitCode = runScafctlWithEnvInDir(t, t.TempDir(), env, "get", alias, "grammar-demo", "-o", "json")
		require.Equal(t, 0, exitCode, "get %s failed: %s", alias, stderr)

		_, stderr, exitCode = runScafctl(t, "diff", alias, "-f", solFile, "-f", solFile, "-o", "quiet")
		require.Equal(t, 0, exitCode, "diff %s failed: %s", alias, stderr)

		_, stderr, exitCode = runScafctl(t, "render", alias, "--effective", "-f", solFile, "-o", "yaml")
		require.Equal(t, 0, exitCode, "render %s failed: %s", alias, stderr)
	}

	stdout, stderr, exitCode = runScafctlWithEnv(t, env, "plugin", "list", "-o", "json")
	require.Equal(t, 0, exitCode, "plugin alias failed: %s", stderr)
	assert.True(t, json.Valid([]byte(strings.TrimSpace(stdout))))
}

func TestIntegration_CLIGrammar_EmbedderBinaryName(t *testing.T) {
	origApp := paths.AppName()
	t.Cleanup(func() {
		paths.SetAppName(origApp)
	})
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())

	streams, _, _ := terminal.NewTestIOStreams()
	root, cleanup := scafctl.Root(&scafctl.RootOptions{
		BinaryName: "mycli",
		IOStreams:  streams,
		ExitFunc:   func(_ int) {},
	})
	defer cleanup()

	root.SetArgs([]string{"run", "my-app"})
	err := root.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), `"mycli run solution my-app"`)
	assert.Contains(t, err.Error(), `"mycli run action my-app"`)
	assert.NotContains(t, err.Error(), "scafctl")

	// Deprecated aliases executed under an embedder calling SetOut(stdout) emit
	// compatibility warnings on stderr and keep stdout valid JSON.
	for _, tc := range []struct {
		name     string
		args     []string
		wantWarn string
	}{
		{
			name:     "serve openapi -o json",
			args:     []string{"serve", "openapi", "-o", "json"},
			wantWarn: `Command "openapi" is deprecated, use 'mycli get openapi' instead`,
		},
		{
			name:     "auth handlers -o json",
			args:     []string{"auth", "handlers", "-o", "json"},
			wantWarn: `Command "handlers" is deprecated, use 'mycli get auth-handler' instead`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			aliasStreams, stdout, stderr := terminal.NewTestIOStreams()
			aliasRoot, aliasCleanup := scafctl.Root(&scafctl.RootOptions{
				BinaryName: "mycli",
				IOStreams:  aliasStreams,
				ExitFunc:   func(_ int) {},
			})
			defer aliasCleanup()

			aliasRoot.SetOut(stdout)
			aliasRoot.SetArgs(tc.args)
			require.NoError(t, aliasRoot.Execute())
			assert.Truef(t, json.Valid(stdout.Bytes()), "stdout must be valid JSON for %v, got: %s", tc.args, stdout.String())
			assert.NotContains(t, stdout.String(), "deprecated")
			assert.Contains(t, stderr.String(), tc.wantWarn)
			assert.NotContains(t, stderr.String(), "scafctl")
		})
	}
}

func TestIntegration_CLIGrammar_LockAndDeprecatedVendorAlias(t *testing.T) {
	t.Parallel()

	env := isolatedCatalogEnv(t)

	// Root help advertises 'lock' and hides deprecated 'vendor'.
	rootHelp, _, exitCode := runScafctlWithEnv(t, env, "--help")
	require.Equal(t, 0, exitCode)
	assert.Contains(t, rootHelp, "\n  lock ")
	assert.Contains(t, rootHelp, "Manage solution lockfile and pinned dependencies")
	assert.NotContains(t, rootHelp, "\n  vendor ")

	// Bare 'scafctl lock' shows help and exits 0.
	lockHelp, _, lockCode := runScafctlWithEnv(t, env, "lock")
	require.Equal(t, 0, lockCode)
	assert.Contains(t, lockHelp, "update")

	// Both 'scafctl lock update' and hidden 'scafctl vendor update' execute the lockfile update workflow.
	solDir := t.TempDir()
	solPath := filepath.Join(solDir, "solution.yaml")
	require.NoError(t, os.WriteFile(solPath, []byte(grammarCatalogSolutionYAML), 0o600))

	_, lockErr, lockUpdateCode := runScafctlWithEnvInDir(t, solDir, env, "lock", "update", "-f", solPath)
	assert.NotEqual(t, 0, lockUpdateCode)
	assert.Contains(t, lockErr, "run 'scafctl package solution' first")

	_, vendorErr, vendorUpdateCode := runScafctlWithEnvInDir(t, solDir, env, "vendor", "update", "-f", solPath)
	assert.NotEqual(t, 0, vendorUpdateCode)
	assert.Contains(t, vendorErr, "run 'scafctl package solution' first")
}

func TestIntegration_CLIGrammar_GetOpenAPIAndServeLeaf(t *testing.T) {
	t.Parallel()

	env := isolatedCatalogEnv(t)

	// 'scafctl get openapi' and plural 'openapis' export valid JSON/YAML OpenAPI specs.
	jsonOut, stderr, code := runScafctlWithEnv(t, env, "get", "openapi")
	require.Equal(t, 0, code, "get openapi failed: %s", stderr)
	assert.True(t, json.Valid([]byte(strings.TrimSpace(jsonOut))), "stdout must be valid JSON")
	assert.Contains(t, jsonOut, `"openapi"`)

	outFile := filepath.Join(t.TempDir(), "openapi.yaml")
	_, stderr, code = runScafctlWithEnv(t, env, "get", "openapis", "-o", "yaml", "--output-file", outFile)
	require.Equal(t, 0, code, "get openapis -o yaml failed: %s", stderr)
	written, err := os.ReadFile(outFile)
	require.NoError(t, err)
	assert.Contains(t, string(written), "openapi:")

	// Hidden 'serve openapi' alias continues working, while 'serve --help' shows no visible subcommands.
	aliasOut, aliasErr, aliasCode := runScafctlWithEnv(t, env, "serve", "openapi")
	require.Equal(t, 0, aliasCode, "serve openapi alias failed: %s", aliasErr)
	assert.True(t, json.Valid([]byte(strings.TrimSpace(aliasOut))), "serve openapi stdout must be valid JSON")
	assert.Contains(t, aliasOut, `"openapi"`)
	assert.Contains(t, aliasErr, `Command "openapi" is deprecated, use 'scafctl get openapi' instead`)

	serveHelp, _, serveHelpCode := runScafctlWithEnv(t, env, "serve", "--help")
	require.Equal(t, 0, serveHelpCode)
	assert.NotContains(t, serveHelp, "Available Commands:")

	// 'auth --help' hides 'handlers' and points to 'get auth-handler'.
	authHelp, _, authHelpCode := runScafctlWithEnv(t, env, "auth", "--help")
	require.Equal(t, 0, authHelpCode)
	assert.Contains(t, authHelp, "scafctl get auth-handler")
	assert.NotContains(t, authHelp, "auth handlers")
	assert.NotContains(t, authHelp, "\n  handlers ")
}

func TestIntegration_CLIGrammar_GetSingularPluralAndFormatting(t *testing.T) {
	t.Parallel()

	env := isolatedCatalogEnv(t)

	// 'get --help' lists canonical singular subcommands.
	getHelp, _, getHelpCode := runScafctlWithEnv(t, env, "get", "--help")
	require.Equal(t, 0, getHelpCode)
	for _, want := range []string{"auth-handler", "cel", "command", "example", "openapi", "provider", "schema", "snapshot", "solution", "template"} {
		assert.Contains(t, getHelp, "\n  "+want+" ")
	}
	assert.NotContains(t, getHelp, "\n  commands ")
	assert.NotContains(t, getHelp, "\n  examples ")

	// 'get command --help' has zero %!( formatting artifacts.
	cmdHelp, _, cmdHelpCode := runScafctlWithEnv(t, env, "get", "command", "--help")
	require.Equal(t, 0, cmdHelpCode)
	assert.NotContains(t, cmdHelp, "%!(")

	// Singular and plural forms work across all get targets.
	solDir := t.TempDir()
	solFile := filepath.Join(solDir, "solution.yaml")
	require.NoError(t, os.WriteFile(solFile, []byte(grammarCatalogSolutionYAML), 0o600))
	snapFile := filepath.Join(solDir, "snap.json")
	_, snapErr, snapCode := runScafctlWithEnv(t, env, "render", "solution", "-f", solFile, "--snapshot", "--snapshot-file", snapFile)
	require.Equal(t, 0, snapCode, "snapshot save failed: %s", snapErr)

	for _, args := range [][]string{
		{"get", "command", "-o", "json"},
		{"get", "commands", "-o", "json"},
		{"get", "cmd", "--leaf", "-o", "json"},
		{"get", "cmds", "-o", "json"},
		{"get", "example", "-o", "json"},
		{"get", "examples", "-o", "json"},
		{"get", "ex", "-o", "json"},
		{"get", "auth-handler", "-o", "json"},
		{"get", "auth-handlers", "-o", "json"},
		{"get", "provider", "-o", "json"},
		{"get", "providers", "-o", "json"},
		{"get", "solution", "-o", "json"},
		{"get", "solutions", "-o", "json"},
		{"get", "snapshot", snapFile, "-o", "json"},
		{"get", "snapshots", snapFile, "-o", "json"},
		{"get", "schema", "-f", solFile, "-o", "json"},
		{"get", "schemas", "-f", solFile, "-o", "json"},
		{"get", "cel", "function", "-o", "json"},
		{"get", "cel", "functions", "-o", "json"},
		{"get", "template", "function", "-o", "json"},
		{"get", "template", "functions", "-o", "json"},
		{"get", "templates", "functions", "-o", "json"},
	} {
		out, errOut, code := runScafctlWithEnv(t, env, args...)
		require.Equalf(t, 0, code, "args %v failed: %s", args, errOut)
		assert.Truef(t, json.Valid([]byte(strings.TrimSpace(out))), "args %v must emit valid JSON, got: %s", args, out)
	}
}

func TestIntegration_CLIGrammar_StateAndConfigPositionalErgonomics(t *testing.T) {
	t.Parallel()

	env := isolatedCatalogEnv(t)
	stateFile := filepath.Join(t.TempDir(), "state.json")

	// Positional state set -> positional state get -> 0-arg state get -> positional state delete.
	_, stderr, code := runScafctlWithEnv(t, env, "state", "set", "region", "us-east-1", "-f", stateFile)
	require.Equal(t, 0, code, "state set failed: %s", stderr)

	getKeyOut, stderr, code := runScafctlWithEnv(t, env, "state", "get", "region", "-f", stateFile, "-o", "json")
	require.Equal(t, 0, code, "state get <key> failed: %s", stderr)
	assert.Contains(t, getKeyOut, `"us-east-1"`)

	getAllOut, stderr, code := runScafctlWithEnv(t, env, "state", "get", "-f", stateFile, "-o", "json")
	require.Equal(t, 0, code, "0-arg state get failed: %s", stderr)
	assert.Contains(t, getAllOut, `"schemaVersion"`)
	assert.Contains(t, getAllOut, `"us-east-1"`)

	viewOut, stderr, code := runScafctlWithEnv(t, env, "state", "view", "-f", stateFile, "-o", "json")
	require.Equal(t, 0, code, "state view alias failed: %s", stderr)
	assert.Equal(t, getAllOut, viewOut)

	_, conflictErr, conflictCode := runScafctlWithEnv(t, env, "state", "get", "region", "--key", "other", "-f", stateFile)
	assert.NotEqual(t, 0, conflictCode)
	assert.Contains(t, conflictErr, "conflicting keys")

	_, stderr, code = runScafctlWithEnv(t, env, "state", "delete", "region", "-f", stateFile)
	require.Equal(t, 0, code, "state delete <key> failed: %s", stderr)

	// 0-arg 'config get' renders full sanitized config (redacting secrets).
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(cfgPath, []byte("settings:\n  defaultCatalog: custom-cat\nauth:\n  entra:\n    clientId: pub-id\n    clientSecret: super-secret-val\n"), 0o600))

	cfgOut, stderr, code := runScafctlWithEnv(t, env, "--config", cfgPath, "config", "get", "-o", "json")
	require.Equal(t, 0, code, "0-arg config get failed: %s", stderr)
	assert.True(t, json.Valid([]byte(strings.TrimSpace(cfgOut))))
	assert.Contains(t, cfgOut, `"custom-cat"`)
	assert.Contains(t, cfgOut, `"pub-id"`)
	assert.NotContains(t, cfgOut, "super-secret-val")
}
