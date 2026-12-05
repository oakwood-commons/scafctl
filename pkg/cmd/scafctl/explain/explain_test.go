// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package explain

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCommandExplain(t *testing.T) {
	t.Run("creates schema-only explain command with no instance subcommands", func(t *testing.T) {
		outBuf := &bytes.Buffer{}
		errBuf := &bytes.Buffer{}
		ioStreams := &terminal.IOStreams{
			Out:    outBuf,
			ErrOut: errBuf,
		}
		cliParams := &settings.Run{}

		cmd := CommandExplain(cliParams, ioStreams, "scafctl")

		assert.Equal(t, "explain <kind>[.field.path]", cmd.Use)
		assert.Contains(t, cmd.Aliases, "exp")
		assert.NotEmpty(t, cmd.Short)
		assert.NotEmpty(t, cmd.Long)

		// explain is schema-of-a-kind only; instance views live under 'get'
		// (e.g. 'get solution').
		assert.Empty(t, cmd.Commands())
	})

	t.Run("explain with no args shows help instead of erroring", func(t *testing.T) {
		outBuf := &bytes.Buffer{}
		errBuf := &bytes.Buffer{}
		ioStreams := &terminal.IOStreams{
			Out:    outBuf,
			ErrOut: errBuf,
		}
		cliParams := &settings.Run{}

		cmd := CommandExplain(cliParams, ioStreams, "scafctl")
		cmd.SetOut(outBuf)
		cmd.SetErr(errBuf)
		cmd.SetArgs([]string{})

		err := cmd.Execute()
		require.NoError(t, err)
		// Help output includes the usage line and available kinds.
		assert.Contains(t, outBuf.String(), "explain <kind>")
	})

	t.Run("explain shows provider schema", func(t *testing.T) {
		outBuf := &bytes.Buffer{}
		errBuf := &bytes.Buffer{}
		ioStreams := &terminal.IOStreams{
			Out:    outBuf,
			ErrOut: errBuf,
		}
		cliParams := &settings.Run{}

		cmd := CommandExplain(cliParams, ioStreams, "scafctl")
		cmd.SetOut(outBuf)
		cmd.SetErr(errBuf)
		cmd.SetArgs([]string{"provider"})

		err := cmd.Execute()
		require.NoError(t, err)

		output := outBuf.String()
		assert.Contains(t, output, "KIND:")
		assert.Contains(t, output, "Descriptor")
	})

	t.Run("explain -o json emits structured kind schema", func(t *testing.T) {
		ioStreams, outBuf, errBuf := terminal.NewTestIOStreams()
		cliParams := settings.NewCliParams()

		cmd := CommandExplain(cliParams, ioStreams, "scafctl")
		cmd.SetOut(outBuf)
		cmd.SetErr(errBuf)
		cmd.SetArgs([]string{"action", "-o", "json"})

		require.NoError(t, cmd.Execute())

		var got map[string]any
		require.NoError(t, json.Unmarshal(outBuf.Bytes(), &got))
		assert.Equal(t, "action", got["kind"])
		assert.NotEmpty(t, got["fields"])
	})

	t.Run("explain action.retry -e emits bare scalar slice lines without borders", func(t *testing.T) {
		ioStreams, outBuf, errBuf := terminal.NewTestIOStreams()
		cliParams := settings.NewCliParams()

		cmd := CommandExplain(cliParams, ioStreams, "scafctl")
		cmd.SetOut(outBuf)
		cmd.SetErr(errBuf)
		cmd.SetArgs([]string{"action.retry", "-e", "_.fields.map(f, f.name)"})

		require.NoError(t, cmd.Execute())

		lines := strings.Split(strings.TrimSpace(outBuf.String()), "\n")
		assert.NotEmpty(t, lines)
		assert.Contains(t, lines, "maxAttempts")
		assert.NotContains(t, outBuf.String(), "┌")
		assert.NotContains(t, outBuf.String(), "│")
	})

	t.Run("explain positional space-separated field path and -w filter", func(t *testing.T) {
		ioStreams, outBuf, _ := terminal.NewTestIOStreams()
		cliParams := settings.NewCliParams()

		cmd := CommandExplain(cliParams, ioStreams, "scafctl")
		cmd.SetOut(outBuf)
		cmd.SetArgs([]string{"action", "retry", "-o", "json"})

		require.NoError(t, cmd.Execute())
		var got map[string]any
		require.NoError(t, json.Unmarshal(outBuf.Bytes(), &got))
		assert.Equal(t, "retry", got["name"])

		outBuf.Reset()
		cmd2 := CommandExplain(cliParams, ioStreams, "scafctl")
		cmd2.SetOut(outBuf)
		cmd2.SetArgs([]string{"action", "-w", "_.name == 'provider'", "-o", "json"})
		require.NoError(t, cmd2.Execute())
		var filtered map[string]any
		require.NoError(t, json.Unmarshal(outBuf.Bytes(), &filtered))
		fields, ok := filtered["fields"].([]any)
		require.True(t, ok)
		require.Len(t, fields, 1)
		assert.Equal(t, "provider", fields[0].(map[string]any)["name"])
	})

	t.Run("explain -o quiet suppresses stdout and custom BinaryName replaces scafctl", func(t *testing.T) {
		ioStreams, outBuf, _ := terminal.NewTestIOStreams()
		cliParams := settings.NewCliParams()
		cliParams.BinaryName = "mycli"

		cmd := CommandExplain(cliParams, ioStreams, "mycli")
		assert.Contains(t, cmd.Long, "mycli explain")
		assert.NotContains(t, cmd.Long, "scafctl")

		cmd.SetOut(outBuf)
		cmd.SetArgs([]string{"action", "-o", "quiet"})
		require.NoError(t, cmd.Execute())
		assert.Empty(t, outBuf.String())
	})
}
