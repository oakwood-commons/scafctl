// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package newcmd

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	skvx "github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCommandSolution_InteractiveWizard(t *testing.T) {
	t.Parallel()

	t.Run("-i runs wizard with live YAML preview and writes output file", func(t *testing.T) {
		t.Parallel()
		cliParams := settings.NewCliParams()
		cliParams.BinaryName = "mycli"
		ioStreams, outBuf, _ := terminal.NewTestIOStreams()
		outFile := filepath.Join(t.TempDir(), "my-service.yaml")

		var previewMap map[string]any
		ctx := skvx.WithPromptHooks(t.Context(), &skvx.PromptHooks{
			BypassTTY: true,
			RunForm: func(_ context.Context, opts skvx.FormRunOptions) (*tui.FormResult, error) {
				assert.Equal(t, "mycli new solution", opts.AppName)
				assert.Equal(t, "my-service", opts.InitialValues["name"])

				vals := map[string]any{
					"name":        "my-service",
					"description": "Scaffolded via wizard",
					"version":     "1.2.0",
					"features":    []string{"parameters", "actions"},
					"providers":   []string{"exec"},
					"output-file": outFile,
				}
				preview, pErr := opts.OnFormPreview(vals)
				require.NoError(t, pErr)
				previewMap, _ = preview.(map[string]any)
				return &tui.FormResult{
					Submitted: true,
					Values:    vals,
				}, nil
			},
		})

		cmd := CommandSolution(cliParams, ioStreams, "mycli/new")
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"my-service", "-i"})
		require.NoError(t, cmd.Execute())

		require.NotNil(t, previewMap)
		assert.Contains(t, previewMap["yaml"], "name: my-service")
		assert.Contains(t, outBuf.String(), "Solution written to")

		data, err := os.ReadFile(outFile)
		require.NoError(t, err)
		assert.Contains(t, string(data), "name: my-service")
		assert.Contains(t, string(data), "Scaffolded via wizard")
		assert.Contains(t, string(data), "provider: exec")
	})

	t.Run("-i rejects non-TTY and handles cancel cleanly", func(t *testing.T) {
		t.Parallel()
		cliParams := settings.NewCliParams()
		ioStreams, _, _ := terminal.NewTestIOStreams()

		cmdNoTTY := CommandSolution(cliParams, ioStreams, "scafctl/new")
		cmdNoTTY.SetContext(t.Context())
		cmdNoTTY.SetArgs([]string{"-i"})
		err := cmdNoTTY.Execute()
		require.Error(t, err)
		assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))

		ctxCancel := skvx.WithPromptHooks(t.Context(), &skvx.PromptHooks{
			BypassTTY: true,
			RunForm: func(_ context.Context, _ skvx.FormRunOptions) (*tui.FormResult, error) {
				return &tui.FormResult{Submitted: false}, nil
			},
		})
		cmdCancel := CommandSolution(cliParams, ioStreams, "scafctl/new")
		cmdCancel.SetContext(ctxCancel)
		cmdCancel.SetArgs([]string{"-i"})
		err = cmdCancel.Execute()
		require.Error(t, err)
		assert.Equal(t, exitcode.Interrupted, exitcode.GetCode(err))

		ctxEmptyFeat := skvx.WithPromptHooks(t.Context(), &skvx.PromptHooks{
			BypassTTY: true,
			RunForm: func(_ context.Context, _ skvx.FormRunOptions) (*tui.FormResult, error) {
				return &tui.FormResult{
					Submitted: true,
					Values: map[string]any{
						"name":        "empty-feat",
						"description": "Empty features rejected",
						"features":    []string{},
					},
				}, nil
			},
		})
		cmdEmptyFeat := CommandSolution(cliParams, ioStreams, "scafctl/new")
		cmdEmptyFeat.SetContext(ctxEmptyFeat)
		cmdEmptyFeat.SetArgs([]string{"-i"})
		err = cmdEmptyFeat.Execute()
		require.Error(t, err)
		assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))
	})
}
