// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package state

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/state"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/input"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func seedClearStateFile(t *testing.T, immutable bool) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	sd := state.NewData()
	sd.Parameters["region"] = "us-east-1"
	sd.Resolvers["dbPassword"] = &state.PersistedEntry{
		Value:     "secret",
		Type:      "string",
		Immutable: immutable,
		CreatedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
	}
	sd.Fingerprints["deploy"] = &state.FingerprintEntry{
		Value: "abc123",
	}
	require.NoError(t, state.SaveToFile(path, dir, sd))
	return path
}

func TestCommandClear_Flags(t *testing.T) {
	t.Parallel()

	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandClear(cliParams, ioStreams, "scafctl/state")

	yes := cmd.Flags().Lookup("yes")
	require.NotNil(t, yes)
	assert.Equal(t, "y", yes.Shorthand)

	force := cmd.Flags().Lookup("force")
	require.NotNil(t, force)
	assert.Empty(t, force.Shorthand, "--force must remain long-only")
}

func TestCommandClear_ConfirmationAndImmutableSafety(t *testing.T) {
	t.Parallel()

	t.Run("non-TTY without --yes fails even when --quiet is set", func(t *testing.T) {
		t.Parallel()
		statePath := seedClearStateFile(t, false)
		cliParams := settings.NewCliParams()
		cliParams.IsQuiet = true
		ioStreams, outBuf, errBuf := terminal.NewTestIOStreams()
		w := writer.New(ioStreams, cliParams)
		in := input.New(ioStreams, cliParams)
		ctx := input.WithInput(writer.WithWriter(context.Background(), w), in)

		cmd := CommandClear(cliParams, ioStreams, "scafctl/state")
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"--path", statePath})

		err := cmd.Execute()
		require.Error(t, err)
		assert.Equal(t, exitcode.GeneralError, exitcode.GetCode(err))
		assert.Empty(t, outBuf.String())
		assert.Contains(t, errBuf.String(), "pass --yes (-y) to confirm")

		sd, loadErr := state.LoadFromFile(statePath, filepath.Dir(statePath))
		require.NoError(t, loadErr)
		assert.Len(t, sd.Parameters, 1, "state must remain intact when confirmation fails")
		assert.Len(t, sd.Resolvers, 1)
	})

	t.Run("interactive cancellation leaves state untouched", func(t *testing.T) {
		t.Parallel()
		statePath := seedClearStateFile(t, false)
		cliParams := settings.NewCliParams()
		ioStreams, outBuf, _ := terminal.NewTestIOStreams()
		w := writer.New(ioStreams, cliParams)
		in := input.NewWithTestResponses(ioStreams, cliParams, "n")
		ctx := input.WithInput(writer.WithWriter(context.Background(), w), in)

		cmd := CommandClear(cliParams, ioStreams, "scafctl/state")
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"--path", statePath})

		require.NoError(t, cmd.Execute())
		assert.Contains(t, outBuf.String(), "State clear cancelled")

		sd, loadErr := state.LoadFromFile(statePath, filepath.Dir(statePath))
		require.NoError(t, loadErr)
		assert.Len(t, sd.Parameters, 1)
		assert.Len(t, sd.Resolvers, 1)
	})

	t.Run("--yes clears mutable state entries", func(t *testing.T) {
		t.Parallel()
		statePath := seedClearStateFile(t, false)
		cliParams := settings.NewCliParams()
		ioStreams, outBuf, _ := terminal.NewTestIOStreams()
		w := writer.New(ioStreams, cliParams)
		ctx := writer.WithWriter(context.Background(), w)

		cmd := CommandClear(cliParams, ioStreams, "scafctl/state")
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"--path", statePath, "--yes"})

		require.NoError(t, cmd.Execute())
		assert.Contains(t, outBuf.String(), "Cleared 3 entries")

		sd, loadErr := state.LoadFromFile(statePath, filepath.Dir(statePath))
		require.NoError(t, loadErr)
		assert.Empty(t, sd.Parameters)
		assert.Empty(t, sd.Resolvers)
		assert.Empty(t, sd.Fingerprints)
	})

	t.Run("immutable entries refuse clear without --force even when --yes is passed", func(t *testing.T) {
		t.Parallel()
		statePath := seedClearStateFile(t, true)
		cliParams := settings.NewCliParams()
		ioStreams, _, errBuf := terminal.NewTestIOStreams()
		w := writer.New(ioStreams, cliParams)
		ctx := writer.WithWriter(context.Background(), w)

		cmd := CommandClear(cliParams, ioStreams, "scafctl/state")
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"--path", statePath, "--yes"})

		err := cmd.Execute()
		require.Error(t, err)
		assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))
		assert.Contains(t, errBuf.String(), "dbPassword")
		assert.Contains(t, errBuf.String(), "--force")

		sd, loadErr := state.LoadFromFile(statePath, filepath.Dir(statePath))
		require.NoError(t, loadErr)
		assert.Len(t, sd.Resolvers, 1)
	})

	t.Run("--force alone does not skip confirmation on non-TTY", func(t *testing.T) {
		t.Parallel()
		statePath := seedClearStateFile(t, true)
		cliParams := settings.NewCliParams()
		ioStreams, _, errBuf := terminal.NewTestIOStreams()
		w := writer.New(ioStreams, cliParams)
		ctx := writer.WithWriter(context.Background(), w)

		cmd := CommandClear(cliParams, ioStreams, "scafctl/state")
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"--path", statePath, "--force"})

		err := cmd.Execute()
		require.Error(t, err)
		assert.Contains(t, errBuf.String(), "pass --yes (-y) to confirm")

		sd, loadErr := state.LoadFromFile(statePath, filepath.Dir(statePath))
		require.NoError(t, loadErr)
		assert.Len(t, sd.Resolvers, 1)
	})

	t.Run("--force with --yes clears immutable state entries", func(t *testing.T) {
		t.Parallel()
		statePath := seedClearStateFile(t, true)
		cliParams := settings.NewCliParams()
		ioStreams, outBuf, _ := terminal.NewTestIOStreams()
		w := writer.New(ioStreams, cliParams)
		ctx := writer.WithWriter(context.Background(), w)

		cmd := CommandClear(cliParams, ioStreams, "scafctl/state")
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"--path", statePath, "--force", "-y"})

		require.NoError(t, cmd.Execute())
		assert.Contains(t, outBuf.String(), "Cleared 3 entries")

		sd, loadErr := state.LoadFromFile(statePath, filepath.Dir(statePath))
		require.NoError(t, loadErr)
		assert.Empty(t, sd.Resolvers)
	})

	t.Run("--fingerprints-only and --action bypass prompt and immutable lock", func(t *testing.T) {
		t.Parallel()
		statePath := seedClearStateFile(t, true)
		cliParams := settings.NewCliParams()
		ioStreams, outBuf, _ := terminal.NewTestIOStreams()
		w := writer.New(ioStreams, cliParams)
		ctx := writer.WithWriter(context.Background(), w)

		cmd := CommandClear(cliParams, ioStreams, "scafctl/state")
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"--path", statePath, "--fingerprints-only"})

		require.NoError(t, cmd.Execute())
		assert.Contains(t, outBuf.String(), "Cleared 1 entries")

		sd, loadErr := state.LoadFromFile(statePath, filepath.Dir(statePath))
		require.NoError(t, loadErr)
		assert.Len(t, sd.Resolvers, 1, "immutable resolver must remain intact")
		assert.Empty(t, sd.Fingerprints)
	})

	t.Run("missing state file returns FileNotFound", func(t *testing.T) {
		t.Parallel()
		missing := filepath.Join(t.TempDir(), "missing.json")
		_, statErr := os.Stat(missing)
		require.True(t, os.IsNotExist(statErr))

		cliParams := settings.NewCliParams()
		ioStreams, _, _ := terminal.NewTestIOStreams()
		w := writer.New(ioStreams, cliParams)
		ctx := writer.WithWriter(context.Background(), w)

		cmd := CommandClear(cliParams, ioStreams, "scafctl/state")
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"--path", missing, "-y"})

		err := cmd.Execute()
		require.Error(t, err)
		assert.Equal(t, exitcode.FileNotFound, exitcode.GetCode(err))
	})
}
