// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package solution

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution/inspect"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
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

	t.Run("usage default is borderless and explicit -o card is bordered", func(t *testing.T) {
		richPath := filepath.Join(solDir, "rich.yaml")
		const richYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: usage-card-demo
  version: 1.0.0
  description: Rich solution for card borders and Actions.Command visibility
spec:
  resolvers:
    targets:
      type: array
      resolve:
        with:
          - provider: parameter
            inputs:
              key: targets
              default:
                - host: api-1.example.com
                  port: 8443
                - host: api-2.example.com
                  port: 8443
  workflow:
    actions:
      deploy:
        description: Deploy service across target cluster nodes with staged rollout verification
        provider: message
        inputs:
          message:
            tmpl: "deploying to {{ len .targets }} target(s)"
      rollback:
        explicit: true
        description: Roll back the last deployment revision
        provider: message
        inputs:
          message: rolling back
`
		require.NoError(t, os.WriteFile(richPath, []byte(richYAML), 0o600))

		ioStreams, out, errOut := terminal.NewTestIOStreams()
		params := settings.NewCliParams()
		params.BinaryName = "mycli"
		params.NoColor = true
		ctx := writer.WithWriter(t.Context(), writer.New(ioStreams, params))

		cmd := CommandSolution(params, ioStreams, "mycli/get")
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"-f", richPath, "--usage"})
		require.NoError(t, cmd.Execute())
		defaultOut := out.String()
		assert.NotContains(t, defaultOut, "╭")
		assert.NotContains(t, defaultOut, "╰")
		assert.Contains(t, defaultOut, "default: [2 items]")
		assert.Contains(t, defaultOut, "Command")
		assert.Contains(t, defaultOut, "mycli run action rollback")
		assert.Empty(t, errOut.String())

		ioStreamsCard, outCard, _ := terminal.NewTestIOStreams()
		ctxCard := writer.WithWriter(t.Context(), writer.New(ioStreamsCard, params))
		cmdCard := CommandSolution(params, ioStreamsCard, "mycli/get")
		cmdCard.SetContext(ctxCard)
		cmdCard.SetArgs([]string{"-f", richPath, "--usage", "-o", "card"})
		require.NoError(t, cmdCard.Execute())
		assert.Contains(t, outCard.String(), "╭")
		assert.Contains(t, outCard.String(), "╰")

		ioStreamsAuto, outAuto, _ := terminal.NewTestIOStreams()
		ctxAuto := writer.WithWriter(t.Context(), writer.New(ioStreamsAuto, params))
		cmdAuto := CommandSolution(params, ioStreamsAuto, "mycli/get")
		cmdAuto.SetContext(ctxAuto)
		cmdAuto.SetArgs([]string{"-f", richPath, "--usage", "-o", "auto"})
		require.NoError(t, cmdAuto.Execute())
		assert.NotContains(t, outAuto.String(), "╭")
		assert.Contains(t, outAuto.String(), "default: [2 items]")

		ioStreamsI, _, _ := terminal.NewTestIOStreams()
		ctxI := writer.WithWriter(t.Context(), writer.New(ioStreamsI, params))
		cmdI := CommandSolution(params, ioStreamsI, "mycli/get")
		cmdI.SetContext(ctxI)
		cmdI.SetArgs([]string{"-f", richPath, "--usage", "-i"})
		errI := cmdI.Execute()
		require.Error(t, errI)
		assert.Contains(t, errI.Error(), "interactive mode requires a terminal")
	})

	t.Run("interactive tree and table retain full UsageInfo while auto and card project card data", func(t *testing.T) {
		usage := &inspect.UsageInfo{
			Name:    "usage-card-demo",
			Version: "1.0.0",
			Params: []inspect.ParamUsage{
				{
					Name:    "targets",
					Type:    "array",
					Default: []any{map[string]any{"host": "api-1.example.com"}},
				},
			},
		}

		for _, fmtKind := range []kvx.OutputFormat{kvx.OutputFormatTree, kvx.OutputFormatTable} {
			opts := &kvx.OutputOptions{Format: fmtKind}
			payload, err := configureUsageKvxPayload(usage, opts, true, "", "")
			require.NoError(t, err)
			assert.Same(t, usage, payload, "format %s must retain full UsageInfo", fmtKind)
			assert.Nil(t, opts.DisplaySchemaJSON, "format %s must not attach card schema", fmtKind)
			assert.Nil(t, opts.ColumnHints, "format %s must not attach card column hints", fmtKind)
		}

		for _, fmtKind := range []kvx.OutputFormat{kvx.OutputFormatAuto, kvx.OutputFormatCard} {
			opts := &kvx.OutputOptions{Format: fmtKind}
			payload, err := configureUsageKvxPayload(usage, opts, true, "", "")
			require.NoError(t, err)
			cardMap, ok := payload.(map[string]any)
			require.True(t, ok, "format %s should project card data map", fmtKind)
			assert.Equal(t, "usage-card-demo (1.0.0)", cardMap["title"])
			assert.NotNil(t, opts.DisplaySchemaJSON, "format %s should attach card schema", fmtKind)
			assert.NotNil(t, opts.ColumnHints, "format %s should attach card column hints", fmtKind)
		}
	})
}
