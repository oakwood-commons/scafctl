// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package secrets_test

import (
	"bytes"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/secrets"
	"github.com/oakwood-commons/scafctl/pkg/shellquote"
	skvx "github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSetFormSchema_AndResizeSnapshots(t *testing.T) {
	schemaJSON, err := secrets.SetFormSchema("mycli")
	require.NoError(t, err)

	_, ds, err := tui.ParseSchemaWithDisplay(schemaJSON)
	require.NoError(t, err)
	require.NotNil(t, ds)
	require.NotNil(t, ds.Form)
	assert.Equal(t, "mycli secrets set", ds.Form.CommandPrefix)
	assert.Equal(t, tui.FormArgStyleFlags, ds.Form.ArgStyle)
	require.Len(t, ds.Form.Fields, 5)
	assert.Equal(t, "name", ds.Form.Fields[0].Name)
	assert.Equal(t, "value", ds.Form.Fields[1].Name)
	assert.True(t, ds.Form.Fields[1].IsSecret())

	for _, dims := range [][2]int{{120, 30}, {80, 24}, {48, 14}, {36, 10}} {
		snap, snapErr := skvx.RenderFormSnapshot(
			map[string]any{
				"name":        "api-token",
				"value":       "top-secret-val",
				"description": "Prod token",
				"tags":        "env=prod,team=platform",
			},
			schemaJSON,
			tui.Config{
				AppName: "mycli secrets set",
				Width:   dims[0],
				Height:  dims[1],
				NoColor: true,
			},
		)
		require.NoError(t, snapErr)
		assert.Contains(t, snap, "Set Secret")
		assert.NotContains(t, snap, "top-secret-val")

		cfg := tui.DefaultConfig()
		cfg.Width = dims[0]
		cfg.Height = dims[1]
		cfg.NoColor = true
		cfg.StartKeys = []string{"<Ctrl+s>"}
		res, runErr := tui.RunForm(
			map[string]any{
				"name":        "api-token",
				"value":       "top-secret-val",
				"description": "Prod token",
				"tag":         "note=a,b",
				"overwrite":   true,
			},
			schemaJSON,
			cfg,
			tea.WithoutRenderer(),
			tea.WithInput(bytes.NewReader(nil)),
			tea.WithWindowSize(dims[0], dims[1]),
		)
		require.NoError(t, runErr)
		require.NotNil(t, res)
		assert.True(t, res.Submitted)
		assert.NotContains(t, res.Command, "top-secret-val")
		assert.Contains(t, res.Command, "--tag "+shellquote.QuoteWithDialect("note=a,b", shellquote.DetectDialect()))

		parsed := secrets.ParseSetFormValues(res.Values)
		assert.Equal(t, "api-token", parsed.Name)
		assert.Equal(t, "top-secret-val", parsed.Value)
		assert.Equal(t, "Prod token", parsed.Description)
		assert.True(t, parsed.DescriptionSet)
		assert.Equal(t, []string{"note=a,b"}, parsed.Tags, "comma-containing tag values must round-trip losslessly")
		assert.True(t, parsed.Overwrite)
	}
}

func TestSetFormSchemaWithOptions_RepeatedTagsInCommandPrefix(t *testing.T) {
	t.Parallel()

	posixRaw, err := secrets.SetFormSchemaWithOptions("mycli", secrets.SetFormOptions{
		ExtraTags:    []string{"env=prod", "my world is 'cool'"},
		ClearTags:    true,
		ShellDialect: shellquote.DialectPOSIX,
	})
	require.NoError(t, err)

	_, posixDS, err := tui.ParseSchemaWithDisplay(posixRaw)
	require.NoError(t, err)
	require.NotNil(t, posixDS)
	require.NotNil(t, posixDS.Form)
	assert.Equal(t, `mycli secrets set --clear-tags --tag "env=prod" --tag "my world is 'cool'"`, posixDS.Form.CommandPrefix)

	psRaw, err := secrets.SetFormSchemaWithOptions("mycli", secrets.SetFormOptions{
		ExtraTags:    []string{"env=prod", "note=a,b", "it's"},
		ClearTags:    true,
		ShellDialect: shellquote.DialectPowerShell,
	})
	require.NoError(t, err)

	_, psDS, err := tui.ParseSchemaWithDisplay(psRaw)
	require.NoError(t, err)
	require.NotNil(t, psDS)
	require.NotNil(t, psDS.Form)
	assert.Equal(t, `mycli secrets set --clear-tags --tag "env=prod" --tag "note=a,b" --tag "it's"`, psDS.Form.CommandPrefix)
	assert.Equal(t, tui.ShellDialectPowerShell, psDS.Form.ShellDialect)
}

func BenchmarkSetFormSchema(b *testing.B) {
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_, _ = secrets.SetFormSchema("scafctl")
	}
}
