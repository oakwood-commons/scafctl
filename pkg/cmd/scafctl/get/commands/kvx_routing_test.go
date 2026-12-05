// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package commands

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCommandCommands_CSVAndTOMLIncludeFullFieldsAndTableFits100Cols(t *testing.T) {
	t.Parallel()

	buildRoot := func(ioStreams *terminal.IOStreams, cliParams *settings.Run) *cobra.Command {
		root := &cobra.Command{Use: "mycli", Short: "Root CLI"}
		sub := CommandCommands(cliParams, ioStreams, "mycli")
		leaf := &cobra.Command{
			Use:        "legacy",
			Short:      "Deprecated leaf command with a fairly descriptive summary line",
			Deprecated: "use modern instead",
			Run:        func(_ *cobra.Command, _ []string) {},
		}
		root.AddCommand(sub, leaf)
		return root
	}

	t.Run("csv and toml include full CommandInfo fields instead of truncated summary", func(t *testing.T) {
		t.Parallel()
		for _, format := range []string{"csv", "toml"} {
			var stdout, stderr bytes.Buffer
			ioStreams := terminal.NewIOStreams(nil, &stdout, &stderr, false)
			cliParams := &settings.Run{BinaryName: "mycli", NoColor: true}
			root := buildRoot(ioStreams, cliParams)
			root.SetContext(writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams)))
			root.SetArgs([]string{"command", "-o", format})
			require.NoError(t, root.Execute())

			out := stdout.String()
			assert.Contains(t, out, "hasChildren", "%s output must include full CommandInfo fields", format)
			assert.Contains(t, out, "deprecated", "%s output must include deprecated field", format)
		}
	})

	t.Run("table fits 100 columns without KV collapse", func(t *testing.T) {
		t.Parallel()
		rows := []CommandSummary{
			{
				Name:  "mycli get template functions",
				Short: "List available Go template extension functions with full descriptions",
			},
		}
		var out bytes.Buffer
		err := kvx.View(rows,
			kvx.WithIO(strings.NewReader(""), &out),
			kvx.WithNoColor(true),
			kvx.WithDimensions(100, 24),
			kvx.WithDisplaySchemaJSON(commandsSchemaJSON),
			kvx.WithColumnOrder([]string{"name", "short"}),
			kvx.WithColumnHints(map[string]tui.ColumnHint{
				"name":      {MaxWidth: 32, Priority: 10},
				"short":     {DisplayName: "description", MaxWidth: 48, Priority: 8, Flex: true},
				"group":     {Hidden: true},
				"aliases":   {Hidden: true},
				"flagCount": {Hidden: true},
			}),
		)
		require.NoError(t, err)
		assert.Contains(t, out.String(), "description")
		assert.NotContains(t, out.String(), "[0]", "get command table must not collapse to KV blocks at 100 columns")
	})

	t.Run("where and expression evaluate full CommandInfo fields in default table mode", func(t *testing.T) {
		t.Parallel()

		var whereOut, whereErr bytes.Buffer
		ioWhere := terminal.NewIOStreams(nil, &whereOut, &whereErr, false)
		cliParams := &settings.Run{BinaryName: "mycli", NoColor: true}
		rootWhere := buildRoot(ioWhere, cliParams)
		rootWhere.SetContext(writer.WithWriter(context.Background(), writer.New(ioWhere, cliParams)))
		rootWhere.SetArgs([]string{"command", "-w", "_.hasChildren"})
		require.NoError(t, rootWhere.Execute())
		assert.Contains(t, whereOut.String(), "mycli")
		assert.NotContains(t, whereOut.String(), "mycli legacy")

		var exprOut, exprErr bytes.Buffer
		ioExpr := terminal.NewIOStreams(nil, &exprOut, &exprErr, false)
		rootExpr := buildRoot(ioExpr, cliParams)
		rootExpr.SetContext(writer.WithWriter(context.Background(), writer.New(ioExpr, cliParams)))
		rootExpr.SetArgs([]string{"command", "-e", "_.filter(c, c.deprecated).map(c, c.name)"})
		require.NoError(t, rootExpr.Execute())
		assert.Equal(t, "mycli legacy", strings.TrimSpace(exprOut.String()))
	})
}
