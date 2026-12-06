// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package state

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/state"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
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

	t.Run("auto renders cohesive x-kvx-detail card at 80 and 120 cols without blank dumps", func(t *testing.T) {
		t.Parallel()
		out := runShow(t)
		assert.Contains(t, out, "demo-sol@1.2.3")
		assert.Contains(t, out, "1 parameters, 0 resolvers, 0 fingerprints")
		assert.Contains(t, out, "Parameters")
		assert.Contains(t, out, "prod")
		assert.NotContains(t, out, "Resolvers", "empty sections must be omitted")
		assert.NotContains(t, out, "Fingerprints", "empty sections must be omitted")
		assert.NotContains(t, out, "{{", "zero runtime struct must not render in Metadata")
	})

	t.Run("explicit table format renders normalized state without synthetic card wrapper", func(t *testing.T) {
		t.Parallel()
		out := runShow(t, "-o", "table")
		assert.Contains(t, out, "schemaVersion")
		assert.NotContains(t, out, "1 parameters, 0 resolvers, 0 fingerprints")
	})

	t.Run("detail card renders cleanly at 80 and 120 columns and resize snapshots", func(t *testing.T) {
		_, ds, err := tui.ParseSchemaWithDisplay(stateShowSchema)
		require.NoError(t, err)
		require.NotNil(t, ds)
		require.NotNil(t, ds.Detail)

		sd := state.NewData()
		sd.Metadata.Solution = "demo-sol"
		sd.Metadata.Version = "1.2.3"
		sd.Metadata.Runtime = state.Runtime{
			Engine: state.RuntimeComponent{Name: "scafctl", Version: "dev"},
			CLI:    state.RuntimeComponent{Name: "mycli", Version: "1.0.0"},
		}
		sd.Parameters["env"] = "prod"
		sd.Resolvers["region"] = &state.PersistedEntry{Value: "us-east-1", Type: "string"}
		sd.Fingerprints["__fingerprint:build:inputs"] = &state.FingerprintEntry{Value: "deadbeef"}
		view := state.BuildListView(sd)
		doc := buildStateShowDocument(sd, view)

		for _, width := range []int{80, 120} {
			var out bytes.Buffer
			require.NoError(t, kvx.View(doc,
				kvx.WithIO(strings.NewReader(""), &out),
				kvx.WithNoColor(true),
				kvx.WithDimensions(width, 24),
				kvx.WithDisplaySchemaJSON(stateShowSchema),
				kvx.WithColumnHints(stateShowColumnHints()),
			))
			got := out.String()
			assert.Contains(t, got, "demo-sol@1.2.3", "width=%d", width)
			assert.Contains(t, got, "Parameters", "width=%d", width)
			assert.Contains(t, got, "Resolvers", "width=%d", width)
			assert.Contains(t, got, "us-east-1", "width=%d", width)
			assert.Contains(t, got, "Fingerprints", "width=%d", width)
			assert.Contains(t, got, "Hash", "width=%d", width)
			assert.Contains(t, got, "deadbeef", "width=%d", width)
			assert.Contains(t, got, "engine scafctl@dev", "width=%d", width)
		}

		for _, dims := range [][2]int{{60, 20}, {80, 24}, {120, 30}} {
			snap, err := kvx.Snapshot(doc,
				kvx.WithNoColor(true),
				kvx.WithDimensions(dims[0], dims[1]),
				kvx.WithDisplaySchemaJSON(stateShowSchema),
				kvx.WithColumnHints(stateShowColumnHints()),
				kvx.WithAppName("mycli state show"),
			)
			require.NoError(t, err, "dims=%dx%d", dims[0], dims[1])
			assert.Contains(t, snap, "demo-sol@1.2.3", "dims=%dx%d", dims[0], dims[1])
		}
	})
}
