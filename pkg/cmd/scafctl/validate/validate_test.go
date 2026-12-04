// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package validate

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"

	pkglint "github.com/oakwood-commons/scafctl/pkg/lint"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCommandValidate(t *testing.T) {
	t.Parallel()

	streams, _, _ := terminal.NewTestIOStreams()
	cliParams := settings.NewCliParams()

	cmd := CommandValidate(cliParams, streams, "scafctl")

	assert.Equal(t, "validate [name[@version]]", cmd.Use)
	assert.NotEmpty(t, cmd.Short)
	assert.NotContains(t, cmd.Short, "runs lint")
	assert.NotContains(t, cmd.Long, "runs lint")
	assert.NotContains(t, cmd.Long, "lint warnings")
	assert.NotContains(t, cmd.Long, "does NOT run lint")

	for _, flagName := range []string{"file", "exclude", "severity", "fix", "fix-dry-run", "diff", "strict", "output", "interactive", "expression", "where"} {
		assert.NotNilf(t, cmd.Flags().Lookup(flagName), "validate must register --%s", flagName)
	}
	assert.NotContains(t, cmd.Flags().Lookup("strict").Usage, "lint warnings")

	// All four subcommands must be wired up.
	subs := map[string]bool{}
	for _, sub := range cmd.Commands() {
		subs[sub.Name()] = true
	}
	require.True(t, subs["solution"], "validate must register the solution subcommand")
	require.True(t, subs["resolver"], "validate must register the resolver subcommand")
	require.True(t, subs["schema"], "validate must register the schema subcommand")
	require.True(t, subs["rules"], "validate must register the rules subcommand")
}

func TestCommandValidate_EmbedderBinaryName(t *testing.T) {
	t.Parallel()

	streams, _, _ := terminal.NewTestIOStreams()
	cliParams := settings.NewCliParams()
	cliParams.BinaryName = "mycli"

	cmd := CommandValidate(cliParams, streams, "mycli")
	assert.Contains(t, cmd.Short, "mycli")
	assert.Contains(t, cmd.Long, "mycli validate rules")
	assert.NotContains(t, cmd.Long, "scafctl validate")

	cmd.SetArgs([]string{"-f", "my-app"})
	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "mycli validate my-app")
}

func TestCommandValidateSolution_LongHelpGeneratedRuleSummary(t *testing.T) {
	t.Parallel()

	streams, _, _ := terminal.NewTestIOStreams()
	cliParams := settings.NewCliParams()
	cmd := CommandValidateSolution(cliParams, streams, "scafctl/validate")

	assert.Contains(t, cmd.Long, fmt.Sprintf("VALIDATION RULES (%d total):", len(pkglint.KnownRules)))
	for _, rule := range []string{"resolver-cycle", "exec-command-injection", "deprecated-field", "unused-resolver", "finally-with-foreach"} {
		assert.Containsf(t, cmd.Long, rule, "generated help should list rule %q", rule)
	}
	assert.Contains(t, cmd.Long, "scafctl validate rules")
	assert.Contains(t, cmd.Long, "scafctl validate rules <name>")
}

func TestCommandValidate_DefaultsToValidateSolution(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	p := filepath.Join(dir, "solution.yaml")
	require.NoError(t, os.WriteFile(p, []byte(cleanSolution), 0o600))

	streams, out, errOut := terminal.NewTestIOStreams()
	cliParams := settings.NewCliParams()
	cliParams.NoColor = true

	cmd := CommandValidate(cliParams, streams, "scafctl")
	cmd.SetArgs([]string{"-f", p})
	require.NoError(t, cmd.Execute())
	assert.Contains(t, out.String(), "Solution is valid")
	assert.NotContains(t, out.String(), "No lint issues found")
	assert.Empty(t, errOut.String())

	// Also supports -f - stdin on root validate
	stdinStreams := terminal.NewIOStreams(io.NopCloser(bytes.NewBufferString(cleanSolution)), &bytes.Buffer{}, &bytes.Buffer{}, false)
	cmdStdin := CommandValidate(cliParams, stdinStreams, "scafctl")
	cmdStdin.SetArgs([]string{"-f", "-", "-o", "quiet"})
	require.NoError(t, cmdStdin.Execute())
}

func BenchmarkCommandValidate(b *testing.B) {
	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		CommandValidate(cliParams, ioStreams, "scafctl")
	}
}
