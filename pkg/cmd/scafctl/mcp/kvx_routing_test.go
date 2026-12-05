// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package mcp

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	mcpserver "github.com/oakwood-commons/scafctl/pkg/mcp"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMCPList_Fits100ColumnsAndSupportsWhere(t *testing.T) {
	t.Parallel()

	sample := []mcpserver.Capability{
		{
			Kind:        mcpserver.CapabilityKind("tool"),
			Name:        "evaluate_go_template",
			Source:      "built-in",
			Description: "Evaluate a Go template expression against input data and return the rendered text.",
		},
	}

	var tableOut bytes.Buffer
	err := kvx.View(sample,
		kvx.WithIO(strings.NewReader(""), &tableOut),
		kvx.WithNoColor(true),
		kvx.WithDimensions(100, 24),
		kvx.WithDisplaySchemaJSON(listSchemaJSON),
		kvx.WithColumnOrder([]string{"kind", "name", "source", "description"}),
		kvx.WithColumnHints(map[string]tui.ColumnHint{
			"kind":        {MaxWidth: 8, Priority: 10},
			"name":        {MaxWidth: 30, Priority: 9},
			"source":      {MaxWidth: 10, Priority: 7},
			"description": {MaxWidth: 32, Priority: 6, Flex: true},
			"title":       {Hidden: true},
			"readOnly":    {Hidden: true},
			"destructive": {Hidden: true},
		}),
	)
	require.NoError(t, err)
	assert.Contains(t, tableOut.String(), "evaluate_go_template")
	assert.NotContains(t, tableOut.String(), "[0]", "mcp list must not collapse to KV blocks at 100 columns")

	var stdout, stderr bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &stdout, &stderr, false)
	cliParams := &settings.Run{BinaryName: "mycli", NoColor: true}
	ctx := logger.WithLogger(context.Background(), logger.Get(0))
	ctx = settings.IntoContext(ctx, cliParams)
	ctx = writer.WithWriter(ctx, writer.New(ioStreams, cliParams))

	cmd := CommandList(cliParams, ioStreams, "mycli/mcp")
	cmd.SetContext(ctx)
	cmd.SetArgs([]string{"-w", `_.kind == "prompt"`, "-e", "size(_)"})
	require.NoError(t, cmd.Execute())
	assert.NotEmpty(t, strings.TrimSpace(stdout.String()))
}
