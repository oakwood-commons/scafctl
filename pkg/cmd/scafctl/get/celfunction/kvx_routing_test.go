// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package celfunction

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/celexp"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCelFunction_DetailExpressionAnd100ColTable(t *testing.T) {
	t.Parallel()

	sampleFn := func() celexp.ExtFunctionList {
		return celexp.ExtFunctionList{
			{
				Name:          "encoders",
				Description:   "Encode and decode strings and byte sequences across formats",
				FunctionNames: []string{"base64.encode", "base64.decode"},
				Custom:        true,
			},
		}
	}

	t.Run("detail view honors -e and -o quiet instead of human ANSI detail", func(t *testing.T) {
		t.Parallel()
		var stdout, stderr bytes.Buffer
		ioStreams := terminal.NewIOStreams(nil, &stdout, &stderr, false)
		cliParams := &settings.Run{BinaryName: "mycli", NoColor: true}
		ctx := writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams))

		opts := &Options{
			BinaryName: "mycli",
			IOStreams:  ioStreams,
			CliParams:  cliParams,
			allFn:      sampleFn,
		}
		opts.Output = "auto"
		opts.Expression = "_.name"
		require.NoError(t, opts.RunGetFunction(ctx, "encoders"))
		assert.Equal(t, "encoders\n", stdout.String())

		stdout.Reset()
		opts.Expression = ""
		opts.Output = "quiet"
		require.NoError(t, opts.RunGetFunction(ctx, "encoders"))
		assert.Empty(t, stdout.String())
	})

	t.Run("list CSV includes full function detail and table fits 100 columns", func(t *testing.T) {
		t.Parallel()
		var stdout, stderr bytes.Buffer
		ioStreams := terminal.NewIOStreams(nil, &stdout, &stderr, false)
		cliParams := &settings.Run{BinaryName: "mycli", NoColor: true}
		ctx := writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams))

		opts := &Options{
			BinaryName: "mycli",
			IOStreams:  ioStreams,
			CliParams:  cliParams,
			allFn:      sampleFn,
		}
		opts.Output = "csv"
		opts.FormatExplicit = true
		require.NoError(t, opts.RunListFunctions(ctx))
		assert.Contains(t, stdout.String(), "encoders")

		rows := []FunctionSummary{
			{
				Name:        "encoders",
				Functions:   "base64.encode, base64.decode",
				Description: "Encode and decode strings and byte sequences across formats",
			},
		}
		var tableOut bytes.Buffer
		err := kvx.View(rows,
			kvx.WithIO(strings.NewReader(""), &tableOut),
			kvx.WithNoColor(true),
			kvx.WithDimensions(100, 24),
			kvx.WithDisplaySchemaJSON(celFunctionSchemaJSON),
			kvx.WithColumnOrder([]string{"name", "functions", "description"}),
			kvx.WithColumnHints(map[string]tui.ColumnHint{
				"name":        {MaxWidth: 22, Priority: 10},
				"functions":   {MaxWidth: 28, Priority: 8},
				"description": {MaxWidth: 32, Priority: 6, Flex: true},
				"custom":      {Hidden: true},
			}),
		)
		require.NoError(t, err)
		assert.NotContains(t, tableOut.String(), "[0]", "cel function table must not collapse to KV blocks at 100 columns")
	})

	t.Run("default-format expression preserves both functions summary and functionNames detail", func(t *testing.T) {
		t.Parallel()

		for _, tc := range []struct {
			expr string
			want string
		}{
			{expr: "_.map(f, f.functions)", want: "base64.encode, base64.decode\n"},
			{expr: "_[0].functionNames", want: "base64.encode\nbase64.decode\n"},
		} {
			var stdout, stderr bytes.Buffer
			ioStreams := terminal.NewIOStreams(nil, &stdout, &stderr, false)
			cliParams := &settings.Run{BinaryName: "mycli", NoColor: true}
			ctx := writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams))
			opts := &Options{
				BinaryName: "mycli",
				IOStreams:  ioStreams,
				CliParams:  cliParams,
				allFn:      sampleFn,
			}
			opts.Output = "auto"
			opts.Expression = tc.expr
			require.NoError(t, opts.RunListFunctions(ctx))
			assert.Equal(t, tc.want, stdout.String())
		}
	})
}
