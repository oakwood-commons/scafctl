// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package solution

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGetSolution_UsageAndEmptyListKvxRouting(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	solDir := t.TempDir()
	solPath := filepath.Join(solDir, "solution.yaml")
	const solYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: usage-routing-demo
  version: 1.0.0
  description: Demo solution for usage routing
spec:
  resolvers:
    env:
      type: string
      resolve:
        with:
          - provider: parameter
            inputs:
              key: env
              default: dev
`
	require.NoError(t, os.WriteFile(solPath, []byte(solYAML), 0o600))

	t.Run("usage with expression evaluates CEL over UsageInfo", func(t *testing.T) {
		ioStreams, out, errOut := terminal.NewTestIOStreams()
		params := settings.NewCliParams()
		params.NoColor = true
		ctx := writer.WithWriter(t.Context(), writer.New(ioStreams, params))

		cmd := CommandSolution(params, ioStreams, "mycli/get")
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"-f", solPath, "--usage", "-e", "_.name"})
		require.NoError(t, cmd.Execute())
		assert.Equal(t, "usage-routing-demo", strings.TrimSpace(out.String()))
		assert.Empty(t, errOut.String())
	})

	t.Run("usage with quiet emits nothing", func(t *testing.T) {
		ioStreams, out, errOut := terminal.NewTestIOStreams()
		params := settings.NewCliParams()
		params.NoColor = true
		ctx := writer.WithWriter(t.Context(), writer.New(ioStreams, params))

		cmd := CommandSolution(params, ioStreams, "mycli/get")
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"-f", solPath, "--usage", "-o", "quiet"})
		require.NoError(t, cmd.Execute())
		assert.Empty(t, out.String())
		assert.Empty(t, errOut.String())
	})

	t.Run("empty list with expression evaluates empty slice via kvx", func(t *testing.T) {
		ioStreams, out, errOut := terminal.NewTestIOStreams()
		params := settings.NewCliParams()
		params.NoColor = true
		ctx := writer.WithWriter(t.Context(), writer.New(ioStreams, params))

		cmd := CommandSolution(params, ioStreams, "mycli/get")
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"-e", "size(_)"})
		require.NoError(t, cmd.Execute())
		assert.Equal(t, "0", strings.TrimSpace(out.String()))
		assert.NotContains(t, errOut.String(), "No solutions found")
	})

	t.Run("collapseDisplayDescriptions flattens multiline descriptions without mutating source items", func(t *testing.T) {
		orig := []catalogItem{
			{
				Name:        "multi-line-sol",
				Version:     "1.0.0",
				Catalog:     "local",
				Description: "First line of summary.\nSecond line with\r\n  extra spacing.",
			},
			{
				Name:        "single-line-sol",
				Version:     "1.0.0",
				Catalog:     "local",
				Description: "Single line description",
			},
		}
		collapsed := collapseDisplayDescriptions(orig)
		require.Len(t, collapsed, 2)
		assert.Equal(t, "First line of summary. Second line with extra spacing.", collapsed[0].Description)
		assert.Equal(t, "Single line description", collapsed[1].Description)
		assert.Contains(t, orig[0].Description, "\n", "source slice must remain untouched for structured json/yaml output")
	})
}
