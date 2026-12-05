// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package state

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/state"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func writeSampleStateFile(t *testing.T, withEntries bool) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")

	sd := state.NewData()
	sd.Metadata.Solution = "demo-sol"
	sd.Metadata.Version = "1.0.0"
	now := time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC)
	sd.Metadata.LastUpdatedAt = now

	if withEntries {
		sd.Resolvers["region"] = &state.PersistedEntry{
			Value:     "us-east-1",
			Type:      "string",
			Immutable: true,
			CreatedAt: now,
			UpdatedAt: now,
		}
		sd.Fingerprints["__fingerprint:deploy:inputs"] = &state.FingerprintEntry{
			Value:     "sha256:abcdef0123456789",
			UpdatedAt: now,
		}
	}

	require.NoError(t, state.SaveToFile(path, dir, sd))
	return path
}

func TestStateListAndFingerprints_KvxHintsAndQuiet(t *testing.T) {
	t.Parallel()

	populatedPath := writeSampleStateFile(t, true)
	emptyPath := writeSampleStateFile(t, false)

	t.Run("state list -o table, -e scalar, and -o quiet", func(t *testing.T) {
		t.Parallel()
		ioStreams, outBuf, _ := terminal.NewTestIOStreams()
		cliParams := settings.NewCliParams()
		cliParams.NoColor = true
		ctx := writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams))

		cmd := CommandList(cliParams, ioStreams, "scafctl/state")
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"--path", populatedPath, "-o", "table"})
		require.NoError(t, cmd.Execute())
		assert.Contains(t, outBuf.String(), "region")
		assert.Contains(t, outBuf.String(), "us-east-1")

		outBuf.Reset()
		cmdExpr := CommandList(cliParams, ioStreams, "scafctl/state")
		cmdExpr.SetContext(ctx)
		cmdExpr.SetArgs([]string{"--path", populatedPath, "-e", "_.region.value"})
		require.NoError(t, cmdExpr.Execute())
		assert.Equal(t, "us-east-1", strings.TrimSpace(outBuf.String()))

		outBuf.Reset()
		cmdQuiet := CommandList(cliParams, ioStreams, "scafctl/state")
		cmdQuiet.SetContext(ctx)
		cmdQuiet.SetArgs([]string{"--path", populatedPath, "-o", "quiet"})
		require.NoError(t, cmdQuiet.Execute())
		assert.Empty(t, outBuf.String())
	})

	t.Run("state fingerprints -o table, -e scalar, -o quiet, and empty -o json []", func(t *testing.T) {
		t.Parallel()
		ioStreams, outBuf, _ := terminal.NewTestIOStreams()
		cliParams := settings.NewCliParams()
		cliParams.NoColor = true
		ctx := writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams))

		cmd := CommandFingerprints(cliParams, ioStreams, "scafctl/state")
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"--path", populatedPath, "-o", "table"})
		require.NoError(t, cmd.Execute())
		assert.Contains(t, outBuf.String(), "deploy")
		assert.Contains(t, outBuf.String(), "sha256:abcdef0123456789")

		outBuf.Reset()
		cmdExpr := CommandFingerprints(cliParams, ioStreams, "scafctl/state")
		cmdExpr.SetContext(ctx)
		cmdExpr.SetArgs([]string{"--path", populatedPath, "-e", "_.map(f, f.action)"})
		require.NoError(t, cmdExpr.Execute())
		assert.Equal(t, "deploy", strings.TrimSpace(outBuf.String()))

		outBuf.Reset()
		cmdQuiet := CommandFingerprints(cliParams, ioStreams, "scafctl/state")
		cmdQuiet.SetContext(ctx)
		cmdQuiet.SetArgs([]string{"--path", populatedPath, "-o", "quiet"})
		require.NoError(t, cmdQuiet.Execute())
		assert.Empty(t, outBuf.String())

		outBuf.Reset()
		cmdEmptyJSON := CommandFingerprints(cliParams, ioStreams, "scafctl/state")
		cmdEmptyJSON.SetContext(ctx)
		cmdEmptyJSON.SetArgs([]string{"--path", emptyPath, "-o", "json"})
		require.NoError(t, cmdEmptyJSON.Execute())
		var emptyArr []any
		require.NoError(t, json.Unmarshal(outBuf.Bytes(), &emptyArr))
		assert.Empty(t, emptyArr)
	})
}
