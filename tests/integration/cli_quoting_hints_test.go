// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package integration

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/cmd/scafctl"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/shellquote"
	"github.com/oakwood-commons/scafctl/pkg/solution/inspect"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegration_CLIQuotingHints_ExplainRedirectHints(t *testing.T) {
	t.Parallel()

	env := isolatedCatalogEnv(t)

	for _, tc := range []struct {
		name     string
		args     []string
		wantHint string
	}{
		{
			name:     "explain provider http redirects to get provider http",
			args:     []string{"--no-color", "explain", "provider", "http"},
			wantHint: "To inspect a specific provider, run: scafctl get provider http",
		},
		{
			name:     "explain solution demo-app redirects to get solution demo-app",
			args:     []string{"--no-color", "explain", "solution", "demo-app"},
			wantHint: "To inspect a specific solution, run: scafctl get solution demo-app",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stdout, stderr, code := runScafctlWithEnv(t, env, tc.args...)
			assert.Equal(t, exitcode.InvalidInput, code)
			assert.Empty(t, stdout)
			assert.Contains(t, stderr, tc.wantHint)
		})
	}

	t.Run("dotted field path and non-instance kinds omit redirect hint", func(t *testing.T) {
		t.Parallel()
		for _, args := range [][]string{
			{"--no-color", "explain", "provider", "schema.nonexistent"},
			{"--no-color", "explain", "action", "http"},
		} {
			stdout, stderr, code := runScafctlWithEnv(t, env, args...)
			assert.Equal(t, exitcode.InvalidInput, code)
			assert.Empty(t, stdout)
			assert.NotContains(t, stderr, "To inspect a specific")
		}
	})

	t.Run("embedder BinaryName mycli appears in explain redirect hints", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		emptyCfg := filepath.Join(dir, "config.yaml")
		require.NoError(t, os.WriteFile(emptyCfg, []byte("{}\n"), 0o600))

		for _, tc := range []struct {
			args     []string
			wantHint string
		}{
			{
				args:     []string{"--no-color", "explain", "provider", "http"},
				wantHint: "To inspect a specific provider, run: mycli get provider http",
			},
			{
				args:     []string{"--no-color", "explain", "solution", "demo-app"},
				wantHint: "To inspect a specific solution, run: mycli get solution demo-app",
			},
		} {
			streams, stdout, stderr := terminal.NewTestIOStreams()
			root, cleanup := scafctl.Root(&scafctl.RootOptions{
				BinaryName: "mycli",
				ConfigPath: emptyCfg,
				IOStreams:  streams,
				ExitFunc:   func(_ int) {},
			})
			root.SetArgs(tc.args)
			err := root.Execute()
			cleanup()
			require.Error(t, err)
			assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))
			assert.Empty(t, stdout.String())
			assert.Contains(t, stderr.String(), tc.wantHint)
			assert.NotContains(t, stderr.String(), "scafctl")
		}
	})
}

func TestIntegration_CLIQuotingHints_LintUnknownProviderInputAndPluginDefaults(t *testing.T) {
	t.Parallel()

	env := isolatedCatalogEnv(t)
	dir := t.TempDir()
	solFile := filepath.Join(dir, "solution.yaml")
	const solYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: lint-hints-demo
  version: 1.0.0
bundle:
  plugins:
    - name: http
      kind: provider
      version: "*"
      defaults:
        method: DELETE
spec:
  resolvers:
    badInput:
      type: string
      resolve:
        with:
          - provider: http
            inputs:
              url: https://api.example.com/items
              bogusKey: value
    mutatingDefault:
      type: string
      resolve:
        with:
          - provider: http
            inputs:
              url: https://api.example.com/items/1
`
	require.NoError(t, os.WriteFile(solFile, []byte(solYAML), 0o600))

	lintOut, stderr, code := runScafctlWithEnv(t, env, "--no-color", "lint", "-f", solFile, "-o", "json")
	require.Equal(t, exitcode.ValidationFailed, code, "expected validation error from unknown input, stderr=%s", stderr)

	var report struct {
		Findings []struct {
			RuleName   string `json:"ruleName"`
			Location   string `json:"location"`
			Suggestion string `json:"suggestion"`
		} `json:"findings"`
	}
	require.NoError(t, json.Unmarshal([]byte(lintOut), &report))

	var foundUnknown bool
	var mutatingLocs []string
	for _, f := range report.Findings {
		switch f.RuleName {
		case "unknown-provider-input":
			foundUnknown = true
			assert.Contains(t, f.Suggestion, "get provider http")
			assert.NotContains(t, f.Suggestion, "explain provider http")
		case "http-mutating-in-resolver":
			mutatingLocs = append(mutatingLocs, f.Location)
		}
	}
	assert.True(t, foundUnknown, "expected unknown-provider-input finding")
	assert.ElementsMatch(t, []string{
		"resolvers.badInput.resolve.with[0]",
		"resolvers.mutatingDefault.resolve.with[0]",
	}, mutatingLocs)
}

func TestIntegration_CLIQuotingHints_GetExamplesTipAndCrossShellUsage(t *testing.T) {
	t.Parallel()

	env := isolatedCatalogEnv(t)

	// Non-interactive get examples includes Tip: on stderr; -o json suppresses it.
	stdout, stderr, code := runScafctlWithEnv(t, env, "--no-color", "get", "examples")
	require.Equal(t, exitcode.Success, code, "get examples failed: %s", stderr)
	assert.NotEmpty(t, stdout)
	assert.Contains(t, stderr, "Tip: run 'scafctl get examples <name>'")

	jsonOut, jsonErr, jsonCode := runScafctlWithEnv(t, env, "--no-color", "get", "examples", "-o", "json")
	require.Equal(t, exitcode.Success, jsonCode, "get examples -o json failed: %s", jsonErr)
	assert.NotEmpty(t, jsonOut)
	assert.NotContains(t, jsonErr, "Tip:")

	// get solution --usage uses cross-shell "..." quoting for single-quoted spaced values.
	dir := t.TempDir()
	solFile := filepath.Join(dir, "solution.yaml")
	const quoteYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: quote-demo
  version: 1.0.0
spec:
  resolvers:
    user_name:
      type: string
      resolve:
        with:
          - provider: parameter
            inputs:
              key: user_name
  workflow:
    actions:
      greet:
        description: Greet with apostrophe
        when: "_.user_name == \"my world is 'cool'\""
        provider: message
        inputs:
          message:
            expr: "_.user_name"
`
	require.NoError(t, os.WriteFile(solFile, []byte(quoteYAML), 0o600))

	usageJSON, usageErr, usageCode := runScafctlWithEnv(t, env, "--no-color", "get", "solution", "-f", solFile, "--usage", "-o", "json")
	require.Equal(t, exitcode.Success, usageCode, "get solution --usage -o json failed: %s", usageErr)

	var usage inspect.UsageInfo
	require.NoError(t, json.Unmarshal([]byte(usageJSON), &usage))
	require.Len(t, usage.Actions, 1)
	assert.Equal(t,
		`scafctl run solution -f `+shellquote.Quote(solFile)+` -r `+shellquote.QuoteKeyValue("user_name", "my world is 'cool'"),
		usage.Actions[0].Command,
	)
}
