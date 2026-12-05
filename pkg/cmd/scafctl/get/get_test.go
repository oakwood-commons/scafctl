// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package get

import (
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCommandGet(t *testing.T) {
	t.Parallel()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cliParams := settings.NewCliParams()

	cmd := CommandGet(cliParams, ioStreams, "scafctl")

	require.NotNil(t, cmd)
	assert.Equal(t, "get", cmd.Use)
	assert.Contains(t, cmd.Aliases, "g")
	assert.NotEmpty(t, cmd.Short)
	assert.NotEmpty(t, cmd.Long)
	assert.True(t, cmd.SilenceUsage)

	// Visible subcommands use singular canonical names; deprecated leaves remain wired.
	names := make([]string, 0, len(cmd.Commands()))
	visibleNames := make([]string, 0, len(cmd.Commands()))
	for _, c := range cmd.Commands() {
		names = append(names, c.Name())
		if !c.Hidden {
			visibleNames = append(visibleNames, c.Name())
		}
	}
	for _, want := range []string{"auth-handler", "provider", "solution", "snapshot", "example", "openapi", "schema", "cel", "template", "command"} {
		assert.Contains(t, visibleNames, want, "get should expose canonical singular %q subcommand", want)
	}
	for _, wantDeprecated := range []string{"cel-functions", "go-template-functions"} {
		assert.Contains(t, names, wantDeprecated, "get should retain hidden %q alias", wantDeprecated)
	}

	// Both singular and plural forms resolve across the get command tree.
	for _, lookup := range [][]string{
		{"auth-handler"},
		{"auth-handlers"},
		{"command"},
		{"commands"},
		{"cmd"},
		{"cmds"},
		{"example"},
		{"examples"},
		{"ex"},
		{"openapi"},
		{"openapis"},
		{"schema"},
		{"schemas"},
		{"provider"},
		{"providers"},
		{"snapshot"},
		{"snapshots"},
		{"snap"},
		{"snaps"},
		{"solution"},
		{"solutions"},
		{"cel", "function"},
		{"cel", "functions"},
		{"cel", "func"},
		{"cel", "funcs"},
		{"template", "function"},
		{"template", "functions"},
		{"template", "func"},
		{"template", "funcs"},
		{"templates", "functions"},
	} {
		target, _, err := cmd.Find(lookup)
		require.NoErrorf(t, err, "Find(%v) should resolve", lookup)
		require.NotNil(t, target)
		assert.NotEqual(t, "get", target.Name(), "Find(%v) must resolve to a child command", lookup)
	}
}

// TestCommandGet_UnknownSubcommandErrors verifies that an unknown subcommand
// errors (non-zero) while a bare invocation shows help and exits 0.
func TestCommandGet_UnknownSubcommandErrors(t *testing.T) {
	t.Parallel()
	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()

	cmd := CommandGet(cliParams, ioStreams, "scafctl")
	cmd.SetArgs([]string{"bogus-xyz"})
	cmd.SilenceErrors = true
	cmd.SilenceUsage = true
	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unknown command")

	cmd2 := CommandGet(cliParams, ioStreams, "scafctl")
	cmd2.SetArgs([]string{})
	cmd2.SilenceErrors = true
	cmd2.SilenceUsage = true
	assert.NoError(t, cmd2.Execute())
}
