// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package state

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCommandShow_QuietAndTreeOmitHumanSummaryHeader(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	statePath := filepath.Join(dir, "state.json")
	const rawState = `{"schemaVersion":2,"metadata":{"solution":"demo-sol","version":"1.2.3"},"parameters":{"env":"prod"}}`
	require.NoError(t, os.WriteFile(statePath, []byte(rawState), 0o600))

	runShow := func(t *testing.T, args ...string) string {
		t.Helper()
		var stdout, stderr bytes.Buffer
		ioStreams := terminal.NewIOStreams(nil, &stdout, &stderr, false)
		cliParams := &settings.Run{BinaryName: "mycli", NoColor: true}
		ctx := writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams))

		cmd := CommandShow(cliParams, ioStreams, "mycli/state")
		cmd.SetContext(ctx)
		cmd.SetArgs(append([]string{"--path", statePath}, args...))
		require.NoError(t, cmd.Execute())
		return stdout.String()
	}

	t.Run("quiet emits zero bytes on stdout", func(t *testing.T) {
		t.Parallel()
		assert.Empty(t, runShow(t, "-o", "quiet"))
	})

	t.Run("tree renders unified state tree without human summary lines", func(t *testing.T) {
		t.Parallel()
		out := runShow(t, "-o", "tree")
		assert.Contains(t, out, "demo-sol")
		assert.NotContains(t, out, "demo-sol@1.2.3  schema v1", "tree output must not prepend human summary header")
	})
}
