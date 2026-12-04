// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package lint

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/cmdinfo"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	pkglint "github.com/oakwood-commons/scafctl/pkg/lint"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCommandLint_HiddenDeprecatedShim(t *testing.T) {
	t.Parallel()

	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandLint(cliParams, ioStreams, "scafctl")
	require.NotNil(t, cmd)

	assert.Equal(t, "lint [name[@version]]", cmd.Use)
	assert.Equal(t, []string{"l", "check"}, cmd.Aliases)
	assert.True(t, cmd.Hidden, "lint shim must be hidden from root help")
	assert.Empty(t, cmd.Deprecated, "must not set cobra.Command.Deprecated so stdout stays pure")
	assert.Equal(t, "use 'scafctl validate' instead", cmd.Annotations[cmdinfo.DeprecationAnnotationKey])
	assert.Contains(t, cmd.Long, fmt.Sprintf("LINT RULES (%d total):", len(pkglint.KnownRules)))
	assert.Contains(t, cmd.Long, "scafctl validate rules")

	subCmds := cmd.Commands()
	require.Len(t, subCmds, 4)
	for _, sub := range subCmds {
		assert.Truef(t, sub.Hidden, "subcommand %q must be hidden", sub.Name())
		assert.Emptyf(t, sub.Deprecated, "subcommand %q must not set cobra.Command.Deprecated", sub.Name())
		assert.NotEmptyf(t, sub.Annotations[cmdinfo.DeprecationAnnotationKey], "subcommand %q must carry deprecation annotation", sub.Name())
	}
}

func TestCommandLint_EmbedderSafeAndStderrDeprecation(t *testing.T) {
	t.Parallel()

	solFile := filepath.Join(t.TempDir(), "solution.yaml")
	require.NoError(t, os.WriteFile(solFile, []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: demo
  version: 1.0.0
  description: Demo solution
spec:
  resolvers:
    env:
      description: Target env
      resolve:
        with:
          - provider: static
            inputs:
              value: dev
`), 0o600))

	t.Run("emits deprecation notice on stderr without polluting JSON stdout", func(t *testing.T) {
		t.Parallel()
		cliParams := settings.NewCliParams()
		cliParams.BinaryName = "mycli"
		cliParams.NoColor = true
		ioStreams, stdout, stderr := terminal.NewTestIOStreams()

		cmd := CommandLint(cliParams, ioStreams, "mycli")
		cmd.SetOut(stdout)
		cmd.SetArgs([]string{"-f", solFile, "-o", "json"})
		require.NoError(t, cmd.Execute())

		var res Result
		require.NoError(t, json.Unmarshal(stdout.Bytes(), &res), "stdout must be valid uncorrupted JSON")
		assert.NotContains(t, stdout.String(), "is deprecated")
		assert.Contains(t, stderr.String(), `Command "lint" is deprecated, use 'mycli validate' instead`)
		assert.NotContains(t, stderr.String(), "scafctl")
	})

	t.Run("quiet suppresses deprecation notice on both stdout and stderr", func(t *testing.T) {
		t.Parallel()
		cliParams := settings.NewCliParams()
		ioStreams, stdout, stderr := terminal.NewTestIOStreams()

		cmd := CommandLint(cliParams, ioStreams, "scafctl")
		cmd.SetArgs([]string{"-f", solFile, "-o", "quiet"})
		require.NoError(t, cmd.Execute())
		assert.Empty(t, stdout.String())
		assert.Empty(t, stderr.String())
	})

	t.Run("forwards lint solution, lint rules, lint rule, and lint explain", func(t *testing.T) {
		t.Parallel()
		cliParams := settings.NewCliParams()
		cliParams.NoColor = true

		// lint solution
		ioSol, outSol, errSol := terminal.NewTestIOStreams()
		cmdSol := CommandLint(cliParams, ioSol, "scafctl")
		cmdSol.SetArgs([]string{"solution", "-f", solFile, "-o", "json"})
		require.NoError(t, cmdSol.Execute())
		var res Result
		require.NoError(t, json.Unmarshal(outSol.Bytes(), &res))
		assert.Contains(t, errSol.String(), "use 'scafctl validate solution' instead")

		// lint rules (0-arg list)
		ioRules, outRules, errRules := terminal.NewTestIOStreams()
		cmdRules := CommandLint(cliParams, ioRules, "scafctl")
		cmdRules.SetArgs([]string{"rules", "--severity", "error", "-o", "json"})
		require.NoError(t, cmdRules.Execute())
		var rules []RuleMeta
		require.NoError(t, json.Unmarshal(outRules.Bytes(), &rules))
		assert.NotEmpty(t, rules)
		assert.Contains(t, errRules.String(), "use 'scafctl validate rules' instead")

		// lint rules <name> (1-arg detail)
		ioRulesOne, outRulesOne, errRulesOne := terminal.NewTestIOStreams()
		cmdRulesOne := CommandLint(cliParams, ioRulesOne, "scafctl")
		cmdRulesOne.SetArgs([]string{"rules", "empty-solution", "-o", "json"})
		require.NoError(t, cmdRulesOne.Execute())
		var rulesOneMeta RuleMeta
		require.NoError(t, json.Unmarshal(outRulesOne.Bytes(), &rulesOneMeta))
		assert.Equal(t, "empty-solution", rulesOneMeta.Rule)
		assert.Contains(t, errRulesOne.String(), "use 'scafctl validate rules' instead")

		// lint rule <name> and lint explain <name>
		for _, sub := range []string{"rule", "explain"} {
			ioRule, outRule, errRule := terminal.NewTestIOStreams()
			cmdRule := CommandLint(cliParams, ioRule, "scafctl")
			cmdRule.SetArgs([]string{sub, "empty-solution", "-o", "json"})
			require.NoError(t, cmdRule.Execute())
			var meta RuleMeta
			require.NoError(t, json.Unmarshal(outRule.Bytes(), &meta))
			assert.Equal(t, "empty-solution", meta.Rule)
			assert.Contains(t, errRule.String(), "use 'scafctl validate rules <rule-name>' instead")
		}

		// Nil cmd / nil cliParams safety in emitDeprecationNotice and CommandLint
		emitDeprecationNotice(nil, nil, nil, "", "use 'scafctl validate' instead")
		nilCmd := CommandLint(nil, nil, "scafctl")
		require.NotNil(t, nilCmd)
	})
}

func TestCommandLint_FlagsAndDelegates(t *testing.T) {
	t.Parallel()

	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandLint(cliParams, ioStreams, "scafctl")

	for _, name := range []string{"file", "exclude", "severity", "fix", "fix-dry-run", "diff", "strict", "output"} {
		assert.NotNilf(t, cmd.Flags().Lookup(name), "lint shim must forward --%s", name)
	}

	// Re-exported helpers remain wired.
	sol := &solution.Solution{Metadata: solution.Metadata{Name: "test"}}
	res := Solution(sol, "test.yaml", nil)
	require.NotNil(t, res)
	assert.NotNil(t, FilterBySeverity(res, "error"))
	assert.NotEmpty(t, ListRules())
	_, ok := GetRule("empty-solution")
	assert.True(t, ok)

	ctx := writer.WithWriter(logger.WithLogger(context.Background(), logger.GetNoopLogger()), writer.New(ioStreams, cliParams))
	require.NoError(t, RenderResult(ctx, &Result{}, "scafctl lint", ioStreams, flags.KvxOutputFlags{Output: "quiet"}, true))
	require.NoError(t, RenderBatchResult(ctx, &BatchResult{}, "scafctl lint", ioStreams, flags.KvxOutputFlags{Output: "quiet"}, true))
}

func TestCommandLint_UnreachableCatalogExitsCatalogError(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())

	unreachSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	t.Cleanup(unreachSrv.Close)
	host := strings.TrimPrefix(unreachSrv.URL, "http://")

	appCfg := &config.Config{
		Settings: config.Settings{DisableOfficialCatalog: true, DefaultCatalog: "offline"},
		Catalogs: []config.CatalogConfig{
			{Name: "offline", Type: config.CatalogTypeOCI, URL: "oci://" + host + "/solutions", Insecure: true},
		},
	}

	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandLint(cliParams, ioStreams, "scafctl")
	cmd.SetContext(config.WithConfig(context.Background(), appCfg))
	cmd.SetArgs([]string{"my-app@1.0.0", "-o", "quiet"})
	err := cmd.Execute()
	require.Error(t, err)
	assert.Equal(t, exitcode.CatalogError, exitcode.GetCode(err))
}

func BenchmarkCommandLint(b *testing.B) {
	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		CommandLint(cliParams, ioStreams, "scafctl")
	}
}
