// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package commands

import (
	"context"
	"encoding/json"
	"io"
	"sync/atomic"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/cmdinfo"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCommandExplore_FlagsEmbedderAndErrors(t *testing.T) {
	t.Parallel()

	out, ioStreams := makeIOStreams()
	cliParams := settings.NewCliParams()
	cliParams.BinaryName = "mycli"

	exploreCmd := CommandExplore(cliParams, ioStreams, "mycli")
	assert.Equal(t, "explore [command...]", exploreCmd.Use)
	assert.Contains(t, exploreCmd.Long, "mycli")
	assert.Contains(t, exploreCmd.Example, "mycli explore")
	assert.NotNil(t, exploreCmd.Flags().Lookup("leaf"))
	assert.NotNil(t, exploreCmd.Flags().Lookup("where"))

	root := buildTestRoot(cliParams, ioStreams, "mycli")
	root.AddCommand(exploreCmd)
	w := writer.New(ioStreams, cliParams)
	root.SetContext(writer.WithWriter(context.Background(), w))
	root.SetOut(out)

	// Non-TTY explore fails cleanly with interactive terminal message.
	root.SetArgs([]string{"explore"})
	err := root.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "interactive mode requires a terminal")

	// Unknown command path fails with FileNotFound exit code.
	root2 := buildTestRoot(cliParams, ioStreams, "mycli")
	root2.AddCommand(CommandExplore(cliParams, ioStreams, "mycli"))
	root2.SetContext(writer.WithWriter(context.Background(), w))
	root2.SetArgs([]string{"explore", "does-not-exist"})
	err = root2.Execute()
	require.Error(t, err)
	assert.Equal(t, exitcode.FileNotFound, exitcode.GetCode(err))

	// Direct command detail via get command <path> -o json.
	detailOut, detailStreams := makeIOStreams()
	detailRoot := buildTestRoot(cliParams, detailStreams, "mycli")
	detailRoot.SetContext(writer.WithWriter(context.Background(), writer.New(detailStreams, cliParams)))
	detailRoot.SetArgs([]string{"get", "command", "run", "solution", "-o", "json"})
	require.NoError(t, detailRoot.Execute())

	var detail cmdinfo.CommandDetail
	require.NoError(t, json.Unmarshal(detailOut.Bytes(), &detail))
	assert.Equal(t, "mycli run solution", detail.Name)
}

func TestCommandsSchema_SplitPreviewFormAndWindowSizeResize(t *testing.T) {
	_, ds, err := tui.ParseSchemaWithDisplay(commandsSchemaJSON)
	require.NoError(t, err)
	require.NotNil(t, ds)
	require.NotNil(t, ds.List)
	assert.Equal(t, tui.SplitPreviewAuto, ds.List.SplitPreview)
	require.NotNil(t, ds.List.Form)
	assert.Equal(t, "formSchema", ds.List.Form.SchemaField)
	assert.Equal(t, "flags", ds.List.Form.ArgStyle)

	_, ioStreams := makeIOStreams()
	cliParams := settings.NewCliParams()
	root := buildTestRoot(cliParams, ioStreams, "mycli")
	root.AddCommand(CommandExplore(cliParams, ioStreams, "mycli"))

	items := cmdinfo.CollectInteractiveCommands(root, true)
	require.NotEmpty(t, items)

	wideSnap, err := kvx.Snapshot(items,
		kvx.WithAppName("mycli explore"),
		kvx.WithDimensions(130, 28),
		kvx.WithNoColor(true),
		kvx.WithDisplaySchemaJSON(commandsSchemaJSON),
	)
	require.NoError(t, err)
	assert.Contains(t, wideSnap, "mycli run solution")

	narrowSnap, err := kvx.Snapshot(items,
		kvx.WithAppName("mycli explore"),
		kvx.WithDimensions(70, 24),
		kvx.WithNoColor(true),
		kvx.WithDisplaySchemaJSON(commandsSchemaJSON),
	)
	require.NoError(t, err)
	assert.Contains(t, narrowSnap, "mycli")

	var sawListResize atomic.Bool
	pr, pw := io.Pipe()
	defer pr.Close()
	defer pw.Close()
	err = kvx.View(items,
		kvx.WithInteractive(true),
		kvx.WithNoColor(true),
		kvx.WithDimensions(130, 28),
		kvx.WithDisplaySchemaJSON(commandsSchemaJSON),
		kvx.WithProgramOptions(
			tea.WithoutRenderer(),
			tea.WithInput(pr),
			tea.WithWindowSize(130, 28),
			tea.WithFilter(func(_ tea.Model, msg tea.Msg) tea.Msg {
				if _, ok := msg.(tea.WindowSizeMsg); ok && sawListResize.CompareAndSwap(false, true) {
					go func() {
						_, _ = pw.Write([]byte("q"))
						_ = pw.Close()
					}()
				}
				return msg
			}),
		),
	)
	require.NoError(t, err)
	assert.True(t, sawListResize.Load(), "expected WindowSizeMsg on explore command list")

	// Verify direct command form snapshot & WindowSizeMsg resize.
	target := cmdinfo.FindCommand(root, "run solution")
	require.NotNil(t, target)
	schemaJSON, err := cmdinfo.BuildCommandFormSchemaJSON(target)
	require.NoError(t, err)

	formSnap, err := kvx.FormSnapshot(nil, schemaJSON, kvx.WithDimensions(110, 26), kvx.WithNoColor(true))
	require.NoError(t, err)
	assert.Contains(t, formSnap, "mycli run solution")
}

func TestCommandExplore_DirectFormPreviewEmbedderMountAndBinaryFallback(t *testing.T) {
	t.Parallel()

	// Binary name fallback coverage.
	assert.Equal(t, "explicit", resolveBinaryName(&settings.Run{BinaryName: "cli"}, "explicit"))
	assert.Equal(t, "cli", resolveBinaryName(&settings.Run{BinaryName: "cli"}, ""))
	assert.Equal(t, settings.CliBinaryName, resolveBinaryName(nil, ""))

	// Preview redacts sensitive CLI flags.
	formCfg := &kvx.FormDisplayConfig{
		Fields: []kvx.FormFieldSchema{
			{Name: "username", Type: "string"},
			{Name: "password", Type: "string", WriteOnly: true, Format: "password"},
		},
	}
	previewFn := buildCommandPreviewFunc(cmdinfo.CommandDetail{
		Name:  "mycli catalog login",
		Usage: "mycli catalog login [flags]",
	}, formCfg, nil)
	previewRaw, err := previewFn(map[string]any{"username": "alice", "password": "secret-pw"})
	require.NoError(t, err)
	previewMap, ok := previewRaw.(map[string]any)
	require.True(t, ok)
	flagsMap, ok := previewMap["flags"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "alice", flagsMap["username"])
	assert.Equal(t, kvx.MaskedSecretPlaceholder, flagsMap["password"])

	// Subcommand-mounted embedder CLI: parent ("acme") mounts "platform" which has "explore" + "run solution".
	_, ioStreams := makeIOStreams()
	cliParams := settings.NewCliParams()
	cliParams.BinaryName = "acme"

	outerRoot := &cobra.Command{Use: "acme"}
	mounted := buildTestRoot(cliParams, ioStreams, "platform")
	exploreCmd := CommandExplore(cliParams, ioStreams, "platform")
	mounted.AddCommand(exploreCmd)
	hiddenCmd := &cobra.Command{Use: "__complete", Hidden: true}
	mounted.AddCommand(hiddenCmd)
	outerRoot.AddCommand(mounted)

	found := findCommandForExplorer(exploreCmd, "run solution")
	require.NotNil(t, found)
	assert.Equal(t, "solution", found.Name())
	assert.Nil(t, findCommandForExplorer(exploreCmd, "__complete"), "hidden commands must not be resolvable")

	// Direct interactive command form on non-TTY returns clean terminal error.
	w := writer.New(ioStreams, cliParams)
	ctx := writer.WithWriter(context.Background(), w)
	err = runInteractiveCommandForm(ctx, w, &Options{
		IOStreams:  ioStreams,
		CliParams:  cliParams,
		BinaryName: "acme",
	}, found, "acme explore")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "interactive mode requires a terminal")
}
