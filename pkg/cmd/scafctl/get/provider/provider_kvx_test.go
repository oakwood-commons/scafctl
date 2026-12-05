// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"strings"
	"testing"

	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGetProvider_TableColumnHintsAt100Cols(t *testing.T) {
	t.Parallel()

	reg := provider.NewRegistry()
	require.NoError(t, reg.Register(newMockProvider(
		"http",
		"Execute HTTP/HTTPS requests with retries, pagination, and structured authentication.",
		[]provider.Capability{provider.CapabilityFrom},
	)))
	require.NoError(t, reg.Register(newMockProvider(
		"cel",
		"Evaluate Common Expression Language expressions over structured solution inputs.",
		[]provider.Capability{provider.CapabilityTransform},
	)))

	ioStreams, outBuf, _ := terminal.NewTestIOStreams()
	cliParams := settings.NewCliParams()
	cliParams.NoColor = true
	ctx := writer.WithWriter(t.Context(), writer.New(ioStreams, cliParams))

	opts := &Options{
		BinaryName: "scafctl",
		IOStreams:  ioStreams,
		CliParams:  cliParams,
		KvxOutputFlags: flags.KvxOutputFlags{
			Output: "table",
		},
		registry: reg,
	}

	require.NoError(t, opts.RunListProviders(ctx))
	rendered := outBuf.String()
	assert.Contains(t, strings.ToUpper(rendered), "NAME")
	assert.Contains(t, strings.ToUpper(rendered), "DESCRIPTION")

	// Assert production providerListColumnHints directly at width=100 so removing
	// Flex: true on description fails this test.
	assert.True(t, providerListColumnHints["description"].Flex, "description column hint must set Flex: true")
	rows := []map[string]any{
		{
			"name":        "http",
			"version":     "1.0.0",
			"source":      "builtin",
			"description": "Execute HTTP/HTTPS requests with retries, pagination, and structured authentication.",
		},
		{
			"name":        "cel",
			"version":     "1.0.0",
			"source":      "builtin",
			"description": "Evaluate Common Expression Language expressions over structured solution inputs.",
		},
	}
	tableStr := tui.RenderTable(rows, tui.TableOptions{
		AppName:     "scafctl get provider",
		Width:       100,
		NoColor:     true,
		ColumnOrder: providerListColumnOrder,
		ColumnHints: providerListColumnHints,
	})
	var headerFound bool
	for _, line := range strings.Split(strings.TrimSpace(tableStr), "\n") {
		upper := strings.ToUpper(line)
		if strings.Contains(upper, "NAME") && strings.Contains(upper, "VERSION") &&
			strings.Contains(upper, "SOURCE") && strings.Contains(upper, "DESCRIPTION") {
			headerFound = true
			break
		}
	}
	assert.True(t, headerFound, "expected single-line columnar table header at 100 cols, got:\n%s", tableStr)

	// Verify RunListProviders with -e emits bare provider names.
	outBuf.Reset()
	opts.Output = "auto"
	opts.Expression = "_.map(p, p.name)"
	require.NoError(t, opts.RunListProviders(ctx))
	lines := strings.Split(strings.TrimSpace(outBuf.String()), "\n")
	assert.Contains(t, lines, "http")
	assert.Contains(t, lines, "cel")
	assert.NotContains(t, outBuf.String(), "┌")
}
