// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"charm.land/lipgloss/v2"
	"github.com/Masterminds/semver/v3"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/oakwood-commons/kvx/pkg/core"
	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	provdetail "github.com/oakwood-commons/scafctl/pkg/provider/detail"
	"github.com/oakwood-commons/scafctl/pkg/provider/schemahelper"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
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

func TestGetProviderDetail_ResizeSnapshots(t *testing.T) {
	// Not parallelized: kvx snapshot rendering mutates package-level expression provider state.

	desc := &provider.Descriptor{
		Name:         "http",
		DisplayName:  "HTTP Provider",
		Description:  "Execute HTTP/HTTPS requests with retries and authentication.",
		APIVersion:   "v1",
		Version:      semver.MustParse("1.2.0"),
		Category:     "network",
		Capabilities: []provider.Capability{provider.CapabilityFrom, provider.CapabilityAction},
		Schema: schemahelper.ObjectSchema([]string{"url"}, map[string]*jsonschema.Schema{
			"url":    schemahelper.StringProp("Target URL"),
			"method": schemahelper.StringProp("HTTP method", schemahelper.WithDefault("GET"), schemahelper.WithEnum("GET", "POST")),
		}),
		OutputSchemas: map[provider.Capability]*jsonschema.Schema{
			provider.CapabilityFrom: schemahelper.ObjectSchema(nil, map[string]*jsonschema.Schema{
				"body": schemahelper.StringProp("Response body"),
			}),
		},
		Examples: []provider.Example{
			{Name: "get", Description: "Simple GET", YAML: "url: https://example.com\nmethod: GET"},
		},
		Operations: []provider.OperationDescriptor{
			{
				Name:         "send_request",
				DisplayName:  "Send Request",
				Description:  "Perform an HTTP request",
				Capabilities: []provider.Capability{provider.CapabilityFrom},
				InputSchema: &jsonschema.Schema{
					Type:     "object",
					Required: []string{"url"},
					Properties: map[string]*jsonschema.Schema{
						"url": {Type: "string", Description: "Request URL"},
					},
				},
			},
		},
	}

	provCard := formatDetailCardData(BuildProviderDetail(*desc), true, desc.IsWriteOperation)
	for _, width := range []int{60, 80, 120} {
		snap, err := kvx.Snapshot(provCard,
			kvx.WithNoColor(true),
			kvx.WithDimensions(width, 26),
			kvx.WithDisplaySchemaJSON(providerDetailSchemaJSON),
		)
		require.NoError(t, err)
		assert.Contains(t, snap, "📦 http")
		assert.Contains(t, snap, "Input Schema")
		for _, ln := range strings.Split(strings.TrimRight(snap, "\n"), "\n") {
			assert.LessOrEqual(t, lipgloss.Width(ln), width, "provider detail line exceeds width %d: %q", width, ln)
		}
	}

	opDetail := provdetail.BuildOperationDetail(desc.Operations[0])
	opDetail["provider"] = desc.Name
	opDetail["source"] = "builtin"
	opCard := formatDetailCardData(opDetail, false, desc.IsWriteOperation)
	rootObj, err := core.LoadObject(opCard)
	require.NoError(t, err)
	_, dsOp, err := tui.ParseSchemaWithDisplay(operationDetailSchemaJSON)
	require.NoError(t, err)
	for _, width := range []int{60, 80, 120} {
		cfg := tui.DefaultConfig()
		cfg.Width = width
		cfg.Height = 24
		cfg.NoColor = true
		cfg.DisplaySchema = dsOp
		snap := tui.RenderSnapshot(rootObj, cfg)
		assert.Contains(t, snap, "⚡ send_request")
		assert.Contains(t, snap, "Input Schema")
		for _, ln := range strings.Split(strings.TrimRight(snap, "\n"), "\n") {
			assert.LessOrEqual(t, lipgloss.Width(ln), width, "operation detail line exceeds width %d: %q", width, ln)
		}
	}
}

func TestFormatDetailCardData_SanitizationLegacyWriteAndSchemaNormalization(t *testing.T) {
	t.Parallel()

	t.Run("sanitizes terminal escapes and honors legacy WriteOperations", func(t *testing.T) {
		t.Parallel()
		desc := provider.Descriptor{
			Name:            "plug",
			Version:         semver.MustParse("1.0.0"),
			WriteOperations: []string{"legacy_mutate"},
			Operations: []provider.OperationDescriptor{
				{
					Name:         "legacy_mutate",
					DisplayName:  "\x1b[31mLegacy Mutate\x1b[0m",
					Description:  "Mutates\x1b[2J state",
					Capabilities: []provider.Capability{"\x1b[32maction\x1b[0m"},
					Tags:         []string{"\x1b[33mtag1\x1b[0m"},
					InputSchema: &jsonschema.Schema{
						Type: "object",
						PatternProperties: map[string]*jsonschema.Schema{
							"^env_": {Type: "string", Description: "Env\x1b[31m var"},
						},
					},
					OutputSchema: &jsonschema.Schema{
						Type:  "array",
						Items: &jsonschema.Schema{Type: "string", Description: "Item value"},
					},
				},
			},
		}

		provCard := formatDetailCardData(BuildProviderDetail(desc), true, desc.IsWriteOperation)
		opsRows, ok := provCard["operations"].([]map[string]any)
		require.True(t, ok)
		require.Len(t, opsRows, 1)
		assert.Equal(t, "write", opsRows[0]["isWrite"])
		assert.NotContains(t, opsRows[0]["description"], "\x1b")

		opRaw := provdetail.BuildOperationDetail(desc.Operations[0])
		opRaw["provider"] = desc.Name
		opRaw["source"] = "plugin"
		opCard := formatDetailCardData(opRaw, false, desc.IsWriteOperation)
		assert.Equal(t, "write", opCard["isWrite"])
		assert.NotContains(t, opCard["displayName"], "\x1b")
		assert.NotContains(t, opCard["description"], "\x1b")
		assert.Equal(t, []string{"action"}, opCard["capabilities"])
		assert.Equal(t, []string{"tag1"}, opCard["tags"])

		inSchema, ok := opCard["inputSchema"].(map[string]any)
		require.True(t, ok)
		inProps, ok := inSchema["properties"].(map[string]any)
		require.True(t, ok)
		envProp, ok := inProps["^env_"].(map[string]any)
		require.True(t, ok)
		assert.NotContains(t, envProp["description"], "\x1b")

		outSchema, ok := opCard["outputSchema"].(map[string]any)
		require.True(t, ok)
		outProps, ok := outSchema["properties"].(map[string]any)
		require.True(t, ok)
		assert.Contains(t, outProps, "(items)")
	})

	t.Run("expression projection does not hide fields via root detail schema", func(t *testing.T) {
		t.Parallel()
		var outBuf bytes.Buffer
		ioStreams := terminal.NewIOStreams(nil, &outBuf, &outBuf, false)
		cliParams := settings.NewCliParams()
		cliParams.NoColor = true
		opts := &Options{
			IOStreams: ioStreams,
			CliParams: cliParams,
		}
		opts.Expression = `{"icon": "visible"}`
		require.NoError(t, opts.writeDetailOutputWithSchema(context.Background(), map[string]any{"name": "http", "icon": "x"}, providerDetailSchemaJSON))
		assert.Contains(t, outBuf.String(), "icon")
		assert.Contains(t, outBuf.String(), "visible")
	})

	t.Run("global quiet suppresses default human detail card while preserving structured output", func(t *testing.T) {
		t.Parallel()
		var outBuf bytes.Buffer
		ioStreams := terminal.NewIOStreams(nil, &outBuf, &outBuf, false)
		cliParams := settings.NewCliParams()
		cliParams.NoColor = true
		cliParams.IsQuiet = true
		opts := &Options{
			IOStreams: ioStreams,
			CliParams: cliParams,
		}
		require.NoError(t, opts.writeDetailOutputWithSchema(context.Background(), map[string]any{"name": "http"}, providerDetailSchemaJSON))
		assert.Empty(t, outBuf.String(), "global --quiet must suppress default human provider detail card")

		opts.Output = "json"
		opts.FormatExplicit = true
		require.NoError(t, opts.writeDetailOutputWithSchema(context.Background(), map[string]any{"name": "http"}, providerDetailSchemaJSON))
		assert.Contains(t, outBuf.String(), `"http"`, "explicit -o json must still render under --quiet")
	})
}

func TestGetProviderDetail_InteractiveAndFormatRouting(t *testing.T) {
	t.Parallel()

	desc := &provider.Descriptor{
		Name:         "demo",
		DisplayName:  "Demo Provider",
		Description:  "Multi-operation provider with nested schemas.",
		APIVersion:   "v1",
		Version:      semver.MustParse("1.0.0"),
		Category:     "utility",
		Capabilities: []provider.Capability{provider.CapabilityFrom, provider.CapabilityAction},
		Operations: []provider.OperationDescriptor{
			{
				Name:         "run_task",
				Description:  "Run a task",
				Capabilities: []provider.Capability{provider.CapabilityAction},
				InputSchema: &jsonschema.Schema{
					Type:     "object",
					Required: []string{"command"},
					Properties: map[string]*jsonschema.Schema{
						"command": {Type: "string", Description: "Shell command"},
					},
				},
				OutputSchema: &jsonschema.Schema{
					Type: "object",
					Properties: map[string]*jsonschema.Schema{
						"exitCode": {Type: "integer", Description: "Exit status"},
					},
				},
			},
		},
	}

	t.Run("plain -i launches interactive form", func(t *testing.T) {
		t.Parallel()
		opts := &Options{
			KvxOutputFlags: flags.KvxOutputFlags{Output: "auto", Interactive: true},
		}
		assert.True(t, flags.ShouldLaunchInteractiveForm(&opts.KvxOutputFlags))
		assert.False(t, opts.shouldFormatDetailCard())
	})

	t.Run("-i -o tree and -i -o table bypass card schema and preserve nested operation schemas", func(t *testing.T) {
		t.Parallel()
		for _, format := range []string{"tree", "table"} {
			t.Run(format, func(t *testing.T) {
				t.Parallel()
				opts := &Options{
					KvxOutputFlags: flags.KvxOutputFlags{
						Output:         format,
						FormatExplicit: true,
						Interactive:    true,
					},
				}
				assert.False(t, flags.ShouldLaunchInteractiveForm(&opts.KvxOutputFlags))
				assert.False(t, opts.shouldFormatDetailCard())

				payload, schemaJSON := opts.prepareProviderDetailRender(desc, nil, "builtin", nil)
				assert.Nil(t, schemaJSON, "interactive -o %s must not attach providerDetailSchemaJSON", format)

				ops, ok := payload["operations"].([]map[string]any)
				require.True(t, ok)
				require.Len(t, ops, 1)
				assert.Contains(t, ops[0], "inputSchema", "unprojected provider detail must retain nested operation inputSchema")
				assert.Contains(t, ops[0], "outputSchema", "unprojected provider detail must retain nested operation outputSchema")

				opPayload, opSchemaJSON := opts.prepareProviderDetailRender(desc, &desc.Operations[0], "builtin", nil)
				assert.Nil(t, opSchemaJSON, "interactive -o %s must not attach operationDetailSchemaJSON", format)
				assert.Equal(t, false, opPayload["isWrite"], "unprojected operation detail preserves boolean isWrite")
			})
		}
	})

	t.Run("-i -o card and default auto attach card schema and project operations", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			name        string
			output      string
			explicit    bool
			interactive bool
		}{
			{name: "default non-interactive auto", output: "auto", explicit: false, interactive: false},
			{name: "non-interactive explicit card", output: "card", explicit: true, interactive: false},
			{name: "interactive explicit card", output: "card", explicit: true, interactive: true},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				opts := &Options{
					KvxOutputFlags: flags.KvxOutputFlags{
						Output:         tc.output,
						FormatExplicit: tc.explicit,
						Interactive:    tc.interactive,
					},
				}
				assert.False(t, flags.ShouldLaunchInteractiveForm(&opts.KvxOutputFlags))
				assert.True(t, opts.shouldFormatDetailCard())

				payload, schemaJSON := opts.prepareProviderDetailRender(desc, nil, "builtin", nil)
				assert.Equal(t, providerDetailSchemaJSON, schemaJSON)

				ops, ok := payload["operations"].([]map[string]any)
				require.True(t, ok)
				require.Len(t, ops, 1)
				assert.NotContains(t, ops[0], "inputSchema", "card projection compacts operation rows")
				assert.Equal(t, "read", ops[0]["isWrite"])

				opPayload, opSchemaJSON := opts.prepareProviderDetailRender(desc, &desc.Operations[0], "builtin", nil)
				assert.Equal(t, operationDetailSchemaJSON, opSchemaJSON)
				assert.Equal(t, "read-only", opPayload["isWrite"])
			})
		}
	})

	t.Run("interactive -o tree and -o table fail cleanly with ErrNonInteractive on non-TTY", func(t *testing.T) {
		t.Parallel()
		for _, format := range []string{"tree", "table"} {
			t.Run(format, func(t *testing.T) {
				t.Parallel()
				var out, errBuf bytes.Buffer
				ioStreams := &terminal.IOStreams{Out: &out, ErrOut: &errBuf}
				cliParams := &settings.Run{NoColor: true, BinaryName: "mycli"}
				ctx := writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams))

				cmd := CommandProvider(cliParams, ioStreams, "get")
				cmd.SetArgs([]string{"file", "-i", "-o", format})
				cmd.SetContext(ctx)
				err := cmd.Execute()
				require.Error(t, err)
				require.ErrorIs(t, err, kvx.ErrNonInteractive)
			})
		}
	})
}
