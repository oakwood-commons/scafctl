// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package explain

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"charm.land/lipgloss/v2"
	"github.com/oakwood-commons/scafctl/pkg/schema"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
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
		assert.Contains(t, output, "Descriptor")
		assert.Contains(t, output, "provider")
		assert.Contains(t, output, "Fields")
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

	t.Run("auto mode where filter preserves nested fields and expression projection does not hide goName", func(t *testing.T) {
		ioStreams, outBuf, _ := terminal.NewTestIOStreams()
		cliParams := settings.NewCliParams()
		cliParams.NoColor = true

		cmd := CommandExplain(cliParams, ioStreams, "scafctl")
		cmd.SetOut(outBuf)
		cmd.SetArgs([]string{"action", "-w", "has(_.fields)"})
		require.NoError(t, cmd.Execute())
		assert.Contains(t, outBuf.String(), "retry")

		outBuf.Reset()
		cmd2 := CommandExplain(cliParams, ioStreams, "scafctl")
		cmd2.SetOut(outBuf)
		cmd2.SetArgs([]string{"action", "-e", `{"goName": "visible"}`})
		require.NoError(t, cmd2.Execute())
		assert.Contains(t, outBuf.String(), "goName")
		assert.Contains(t, outBuf.String(), "visible")
	})

	t.Run("global quiet suppresses default human card while preserving structured output", func(t *testing.T) {
		t.Parallel()
		var outBuf, errBuf bytes.Buffer
		ioStreams := terminal.NewIOStreams(nil, &outBuf, &errBuf, false)
		cliParams := settings.NewCliParams()
		cliParams.NoColor = true
		cliParams.IsQuiet = true

		cmd := CommandExplain(cliParams, ioStreams, "scafctl")
		cmd.SetOut(&outBuf)
		cmd.SetArgs([]string{"action"})
		require.NoError(t, cmd.Execute())
		assert.Empty(t, outBuf.String(), "global --quiet must suppress default human explain card")

		cmdJSON := CommandExplain(cliParams, ioStreams, "scafctl")
		cmdJSON.SetOut(&outBuf)
		cmdJSON.SetArgs([]string{"action", "-o", "json"})
		require.NoError(t, cmdJSON.Execute())
		assert.Contains(t, outBuf.String(), `"Action"`, "explicit -o json must still render under --quiet")
	})
}

func TestExplainDisplaySchema_ResizeSnapshots(t *testing.T) {
	// Not parallelized: kvx snapshot rendering mutates package-level expression provider state.

	kindDef, err := schema.GetKind("action")
	require.NoError(t, err)
	data := formatExplainCardData(kindDef.TypeInfo.ToMap(kindDef.Name, defaultStructuredDepth))

	for _, width := range []int{60, 80, 120} {
		snap, err := kvx.Snapshot(data,
			kvx.WithNoColor(true),
			kvx.WithDimensions(width, 26),
			kvx.WithDisplaySchemaJSON(explainSchemaJSON),
		)
		require.NoError(t, err)
		assert.Contains(t, snap, "Action")
		assert.Contains(t, snap, "Fields")
		for _, ln := range strings.Split(strings.TrimRight(snap, "\n"), "\n") {
			assert.LessOrEqual(t, lipgloss.Width(ln), width, "explain snapshot line exceeds width %d: %q", width, ln)
		}
	}
}
