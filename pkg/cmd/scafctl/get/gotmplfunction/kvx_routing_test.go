// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package gotmplfunction

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/gotmpl"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGotmplFunction_DetailExpressionAnd100ColTable(t *testing.T) {
	t.Parallel()

	sampleFn := func() gotmpl.ExtFunctionList {
		return gotmpl.ExtFunctionList{
			{
				Name:        "toHcl",
				Description: "Convert structured Go maps and slices into HashiCorp Configuration Language",
				Custom:      true,
			},
		}
	}
	emptyFn := func() gotmpl.ExtFunctionList { return nil }

	t.Run("detail view honors -e and -o quiet", func(t *testing.T) {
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
			embedderFn: emptyFn,
		}
		opts.Output = "auto"
		opts.Expression = "_.name"
		require.NoError(t, opts.RunGetFunction(ctx, "toHcl"))
		assert.Equal(t, "toHcl\n", stdout.String())

		stdout.Reset()
		opts.Expression = ""
		opts.Output = "quiet"
		require.NoError(t, opts.RunGetFunction(ctx, "toHcl"))
		assert.Empty(t, stdout.String())
	})

	t.Run("table fits 100 columns without KV collapse", func(t *testing.T) {
		t.Parallel()
		rows := []FunctionSummary{
			{
				Name:        "toHcl",
				Description: "Convert structured Go maps and slices into HashiCorp Configuration Language",
				Custom:      true,
				Source:      "custom",
			},
		}
		var tableOut bytes.Buffer
		err := kvx.View(rows,
			kvx.WithIO(strings.NewReader(""), &tableOut),
			kvx.WithNoColor(true),
			kvx.WithDimensions(100, 24),
			kvx.WithDisplaySchemaJSON(gotmplFunctionSchemaJSON),
			kvx.WithColumnOrder([]string{"name", "description"}),
			kvx.WithColumnHints(map[string]tui.ColumnHint{
				"name":        {MaxWidth: 24, Priority: 10},
				"description": {MaxWidth: 50, Priority: 8, Flex: true},
				"source":      {Hidden: true},
				"custom":      {Hidden: true},
			}),
		)
		require.NoError(t, err)
		assert.Contains(t, tableOut.String(), "toHcl")
		assert.NotContains(t, tableOut.String(), "[0]", "template function table must not collapse to KV blocks at 100 columns")
	})
}
