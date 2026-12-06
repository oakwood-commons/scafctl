// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package scaffold_test

import (
	"bytes"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/scaffold"
	skvx "github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSolutionFormSchema_PreviewAndResizeSnapshots(t *testing.T) {
	schemaJSON, err := scaffold.SolutionFormSchema("mycli")
	require.NoError(t, err)

	_, ds, err := tui.ParseSchemaWithDisplay(schemaJSON)
	require.NoError(t, err)
	require.NotNil(t, ds)
	require.NotNil(t, ds.Form)
	assert.Equal(t, "mycli new solution", ds.Form.CommandPrefix)
	assert.Equal(t, tui.FormArgStyleFlags, ds.Form.ArgStyle)
	require.Len(t, ds.Form.Fields, 6)

	for _, dims := range [][2]int{{120, 30}, {80, 24}, {48, 14}, {36, 10}} {
		snap, snapErr := skvx.RenderFormSnapshot(
			map[string]any{
				"name":        "deploy-svc",
				"description": "Deploy service",
			},
			schemaJSON,
			tui.Config{
				AppName: "mycli new solution",
				Width:   dims[0],
				Height:  dims[1],
				NoColor: true,
			},
		)
		require.NoError(t, snapErr)
		assert.Contains(t, snap, "New Solution")

		cfg := tui.DefaultConfig()
		cfg.Width = dims[0]
		cfg.Height = dims[1]
		cfg.NoColor = true
		cfg.StartKeys = []string{"<Ctrl+s>"}
		res, runErr := tui.RunForm(
			map[string]any{
				"name":        "deploy-svc",
				"description": "Deploy service",
				"version":     "1.0.0",
				"features":    []string{"parameters", "actions"},
				"providers":   []string{"exec"},
				"output-file": "./deploy-svc.yaml",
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

		opts, outFile := scaffold.OptionsFromFormValues(res.Values)
		assert.Equal(t, "deploy-svc", opts.Name)
		assert.Equal(t, "Deploy service", opts.Description)
		assert.Equal(t, "1.0.0", opts.Version)
		assert.Equal(t, map[string]bool{"parameters": true, "actions": true}, opts.Features)
		assert.Equal(t, []string{"exec"}, opts.Providers)
		assert.Equal(t, "./deploy-svc.yaml", outFile)
	}

	// Verify live YAML preview via OnFormPreview (Alt+D) renders generated solution YAML.
	previewSnap, err := skvx.RenderFormSnapshot(
		map[string]any{
			"name":        "preview-app",
			"description": "Live preview test",
		},
		schemaJSON,
		tui.Config{
			AppName:   "mycli new solution",
			Width:     100,
			Height:    28,
			NoColor:   true,
			StartKeys: []string{"<Alt+d>"},
			OnFormPreview: func(values map[string]any) (any, error) {
				return scaffold.PreviewFromFormValues(values), nil
			},
		},
	)
	require.NoError(t, err)
	assert.Contains(t, previewSnap, "preview-app")
	assert.Contains(t, previewSnap, "apiVersion: scafctl.io/v1")

	// Empty feature selection must fail validation and never silently restore defaults in preview.
	require.Error(t, scaffold.ValidateFormValues(map[string]any{
		"name":        "empty-app",
		"description": "No features",
		"features":    []string{},
	}))
	emptyPreview := scaffold.PreviewFromFormValues(map[string]any{
		"name":        "empty-app",
		"description": "No features",
		"features":    []string{},
	})
	assert.Empty(t, emptyPreview["features"])
}

func BenchmarkSolutionFormSchema(b *testing.B) {
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_, _ = scaffold.SolutionFormSchema("scafctl")
	}
}
