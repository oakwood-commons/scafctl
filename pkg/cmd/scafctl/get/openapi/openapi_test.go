// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package openapi

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCommandOpenAPI(t *testing.T) {
	t.Parallel()
	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()

	cmd := CommandOpenAPI(cliParams, ioStreams, "scafctl/get")
	require.NotNil(t, cmd)
	assert.Equal(t, "openapi", cmd.Use)
	assert.Contains(t, cmd.Aliases, "openapis")
	assert.False(t, cmd.Hidden)
	assert.Empty(t, cmd.Deprecated)
	assert.NotEmpty(t, cmd.Short)
	assert.True(t, cmd.SilenceUsage)
}

func TestCommandOpenAPI_FlagsAndEmbedderBinaryName(t *testing.T) {
	t.Parallel()
	cliParams := settings.NewCliParams()
	cliParams.BinaryName = "mycli"
	ioStreams, _, _ := terminal.NewTestIOStreams()

	cmd := CommandOpenAPI(cliParams, ioStreams, "mycli/get")

	outputFlag := cmd.Flags().Lookup("output")
	require.NotNil(t, outputFlag)
	assert.Equal(t, "json", outputFlag.DefValue)
	assert.Equal(t, "o", outputFlag.Shorthand)

	outputFileFlag := cmd.Flags().Lookup("output-file")
	require.NotNil(t, outputFileFlag)
	assert.Empty(t, outputFileFlag.DefValue)
	assert.Empty(t, outputFileFlag.Shorthand)

	assert.Contains(t, cmd.Example, "mycli get openapi -o yaml --output-file openapi.yaml")
	assert.NotContains(t, cmd.Example, "scafctl")
	assert.Contains(t, cmd.Long, "mycli REST API")
	assert.NotContains(t, cmd.Long, "scafctl")
}

func TestCommandOpenAPI_ExecutionAndEffectiveVersion(t *testing.T) {
	t.Parallel()

	t.Run("default json to stdout preserves EffectiveVersionFromContext and config APIVersion", func(t *testing.T) {
		t.Parallel()
		cliParams := settings.NewCliParams()
		ioStreams, out, _ := terminal.NewTestIOStreams()

		ctx := settings.IntoContext(context.Background(), &settings.Run{
			BinaryName:      "mycli",
			EmbedderVersion: "2.4.6-embed",
		})
		ctx = config.WithConfig(ctx, &config.Config{
			APIServer: config.APIServerConfig{APIVersion: "v2"},
		})

		cmd := CommandOpenAPI(cliParams, ioStreams, "scafctl/get")
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{})
		require.NoError(t, cmd.Execute())

		var parsed map[string]any
		require.NoError(t, json.Unmarshal(out.Bytes(), &parsed))
		info, ok := parsed["info"].(map[string]any)
		require.True(t, ok)
		assert.Equal(t, "2.4.6-embed", info["version"])
		paths, ok := parsed["paths"].(map[string]any)
		require.True(t, ok)
		assert.NotEmpty(t, paths)
	})

	t.Run("-o yaml to file via --output-file", func(t *testing.T) {
		t.Parallel()
		cliParams := settings.NewCliParams()
		ioStreams, out, _ := terminal.NewTestIOStreams()
		outPath := filepath.Join(t.TempDir(), "openapi.yaml")

		cmd := CommandOpenAPI(cliParams, ioStreams, "scafctl/get")
		cmd.SetArgs([]string{"-o", "yaml", "--output-file", outPath})
		require.NoError(t, cmd.Execute())
		assert.Contains(t, out.String(), "OpenAPI spec written to")

		content, err := os.ReadFile(outPath)
		require.NoError(t, err)
		assert.Contains(t, string(content), "openapi:")
	})

	t.Run("invalid -o format returns InvalidInput", func(t *testing.T) {
		t.Parallel()
		cliParams := settings.NewCliParams()
		ioStreams, _, _ := terminal.NewTestIOStreams()

		cmd := CommandOpenAPI(cliParams, ioStreams, "scafctl/get")
		cmd.SetArgs([]string{"-o", "xml"})
		err := cmd.Execute()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "unsupported output format")
		assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))
	})

	t.Run("missing writer and nil IOStreams errors cleanly", func(t *testing.T) {
		t.Parallel()
		opts := &Options{OutputFormat: "json"}
		err := opts.Run(context.Background())
		require.Error(t, err)
		assert.Contains(t, err.Error(), "writer not initialized")
	})

	t.Run("unwritable output-file errors cleanly", func(t *testing.T) {
		t.Parallel()
		cliParams := settings.NewCliParams()
		ioStreams, _, _ := terminal.NewTestIOStreams()
		badPath := filepath.Join(t.TempDir(), "missing-dir", "openapi.json")

		cmd := CommandOpenAPI(cliParams, ioStreams, "scafctl/get")
		cmd.SetArgs([]string{"--output-file", badPath})
		err := cmd.Execute()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "writing OpenAPI spec")
	})
}

func BenchmarkCommandOpenAPI(b *testing.B) {
	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		CommandOpenAPI(cliParams, ioStreams, "scafctl/get")
	}
}
