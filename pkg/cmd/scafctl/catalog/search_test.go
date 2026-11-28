// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package catalog

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Masterminds/semver/v3"
	"github.com/go-logr/logr"
	"github.com/oakwood-commons/kvx/pkg/core"
	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCommandSearch_StructureAndEmbedder(t *testing.T) {
	t.Parallel()

	cliParams := settings.NewCliParams()
	cliParams.BinaryName = "mycli"
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandSearch(cliParams, ioStreams, "mycli/catalog")

	require.NotNil(t, cmd)
	assert.Equal(t, "search [query]", cmd.Use)
	assert.Contains(t, cmd.Aliases, "find")
	assert.Contains(t, cmd.Long, "mycli catalog search")
	assert.NotContains(t, cmd.Long, "scafctl catalog search")

	k := cmd.Flags().ShorthandLookup("k")
	require.NotNil(t, k)
	assert.Equal(t, "kind", k.Name)

	c := cmd.Flags().ShorthandLookup("c")
	require.NotNil(t, c)
	assert.Equal(t, "catalog", c.Name)

	o := cmd.Flags().ShorthandLookup("o")
	require.NotNil(t, o)
	assert.Equal(t, "output", o.Name)

	assert.Nil(t, cmd.Flags().ShorthandLookup("f"), "reserved -f must not be claimed on catalog search")
}

func TestCatalogSearchSchema_KvxSnapshotAndTable(t *testing.T) {
	_, ds, err := tui.ParseSchemaWithDisplay(catalogSearchSchemaJSON)
	require.NoError(t, err)
	require.NotNil(t, ds)
	require.NotNil(t, ds.List)
	assert.Equal(t, "name", ds.List.TitleField)
	assert.Equal(t, "description", ds.List.SubtitleField)

	items := []SearchItem{
		{
			Name:        "github",
			Kind:        "provider",
			Version:     "1.2.0",
			Catalog:     "local, official",
			Description: "GitHub API provider plugin for issues, PRs, and actions",
			Origin:      "built",
		},
		{
			Name:        "github",
			Kind:        "auth-handler",
			Version:     "1.2.0",
			Catalog:     "official",
			Description: "GitHub OAuth and device-flow authentication handler",
		},
	}

	root, err := core.LoadObject(items)
	require.NoError(t, err)

	for _, width := range []int{90, 120} {
		snapshot := tui.RenderSnapshot(root, tui.Config{
			AppName:       "scafctl catalog search",
			Width:         width,
			Height:        24,
			NoColor:       true,
			DisplaySchema: ds,
		})
		assert.Contains(t, snapshot, "github", "width=%d", width)
		assert.Contains(t, snapshot, "provider", "width=%d", width)
		assert.Contains(t, snapshot, "auth-handler", "width=%d", width)
	}
}

func TestCommandSearch_ExecutionAndEmptyOutputDiscipline(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("XDG_DATA_HOME", tmpDir)

	lc, err := catalog.NewLocalCatalog(logr.Discard())
	require.NoError(t, err)

	v1 := semver.MustParse("1.0.0")
	_, err = lc.Store(context.Background(), catalog.Reference{
		Kind:    catalog.ArtifactKindProvider,
		Name:    "github",
		Version: v1,
	}, []byte("p"), nil, map[string]string{catalog.AnnotationDescription: "GitHub provider"}, false)
	require.NoError(t, err)
	_, err = lc.Store(context.Background(), catalog.Reference{
		Kind:    catalog.ArtifactKindAuthHandler,
		Name:    "github",
		Version: v1,
	}, []byte("a"), nil, map[string]string{catalog.AnnotationDescription: "GitHub auth"}, false)
	require.NoError(t, err)

	execSearch := func(args ...string) (string, string, error) {
		t.Helper()
		var outBuf, errBuf bytes.Buffer
		cliParams := settings.NewCliParams()
		ioStreams := terminal.NewIOStreams(nil, &outBuf, &errBuf, false)
		w := writer.New(ioStreams, cliParams)
		lgr := logr.Discard()
		ctx := logger.WithLogger(writer.WithWriter(context.Background(), w), &lgr)

		cmd := CommandSearch(cliParams, ioStreams, "scafctl/catalog")
		cmd.SetContext(ctx)
		cmd.SetArgs(args)
		execErr := cmd.Execute()
		return outBuf.String(), errBuf.String(), execErr
	}

	// JSON search returns both kinds for "github".
	outJSON, _, err := execSearch("github", "--local", "-o", "json")
	require.NoError(t, err)
	var parsed []SearchItem
	require.NoError(t, json.Unmarshal([]byte(outJSON), &parsed))
	require.Len(t, parsed, 2)

	// Narrowing by -k provider returns only provider.
	outProv, _, err := execSearch("github", "--local", "-k", "provider", "-o", "json")
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal([]byte(outProv), &parsed))
	require.Len(t, parsed, 1)
	assert.Equal(t, "provider", parsed[0].Kind)

	// Empty structured result writes "[]" on stdout and nothing on stdout human prose.
	outEmptyJSON, _, err := execSearch("no-such-artifact", "--local", "-o", "json")
	require.NoError(t, err)
	assert.Equal(t, "[]", strings.TrimSpace(outEmptyJSON))

	// Empty human result leaves stdout clean and writes notice on stderr.
	outEmptyHuman, errEmptyHuman, err := execSearch("no-such-artifact", "--local")
	require.NoError(t, err)
	assert.Empty(t, outEmptyHuman)
	assert.Contains(t, errEmptyHuman, "No artifacts matching")

	// Non-TTY interactive fails cleanly.
	_, _, errInteractive := execSearch("github", "--local", "-i")
	require.Error(t, errInteractive)

	// Conflicting --local + --catalog fails with InvalidInput.
	_, _, errConflict := execSearch("github", "--local", "-c", "official")
	require.Error(t, errConflict)
	assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(errConflict))
}

func BenchmarkCommandSearch(b *testing.B) {
	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_ = CommandSearch(cliParams, ioStreams, "scafctl/catalog")
	}
}
