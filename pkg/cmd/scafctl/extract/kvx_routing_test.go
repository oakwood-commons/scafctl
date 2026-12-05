// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package extract

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/Masterminds/semver/v3"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution/bundler"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCommandExtractBundle_KvxOutputFlagsParity(t *testing.T) {
	xdgData := t.TempDir()
	t.Setenv("XDG_DATA_HOME", xdgData)

	lgr := logger.Get(0)
	localCat, err := catalog.NewLocalCatalog(*lgr)
	require.NoError(t, err)

	snap := &bundler.FileSnapshot{
		Files: []bundler.SnapshotFile{
			{
				RelPath: "hello.txt",
				Content: []byte("hello bundle"),
				Digest:  "sha256:1234567890abcdef1234567890abcdef1234567890abcdef1234567890abcdef",
			},
		},
		TotalSize: 12,
	}
	bundleData, _, err := bundler.CreateBundleTar(snap, nil)
	require.NoError(t, err)

	solBytes := []byte("apiVersion: scafctl.io/v1\nkind: Solution\nmetadata:\n  name: bundled-sol\n  version: 1.0.0\nspec: {}\n")
	ref := catalog.Reference{
		Kind:    catalog.ArtifactKindSolution,
		Name:    "bundled-sol",
		Version: semver.MustParse("1.0.0"),
	}
	_, err = localCat.Store(context.Background(), ref, solBytes, bundleData, nil, true)
	require.NoError(t, err)

	execExtract := func(t *testing.T, args ...string) string {
		t.Helper()
		var stdout, stderr bytes.Buffer
		ioStreams := terminal.NewIOStreams(nil, &stdout, &stderr, false)
		cliParams := &settings.Run{BinaryName: "mycli", NoColor: true}
		ctx := writer.WithWriter(logger.WithLogger(context.Background(), lgr), writer.New(ioStreams, cliParams))

		cmd := CommandExtractBundle(cliParams, ioStreams, "mycli/extract")
		cmd.SetContext(ctx)
		cmd.SetArgs(args)
		require.NoError(t, cmd.Execute())
		return stdout.String()
	}

	// --list-only -o json emits array of BundleFileEntry
	listJSON := execExtract(t, "bundled-sol@1.0.0", "--list-only", "-o", "json")
	var files []bundler.BundleFileEntry
	require.NoError(t, json.Unmarshal([]byte(listJSON), &files))
	require.Len(t, files, 1)
	assert.Equal(t, "hello.txt", files[0].Path)

	// Extract with -o json emits BundleOutput envelope
	outDir := filepath.Join(t.TempDir(), "extracted")
	extractJSON := execExtract(t, "bundled-sol@1.0.0", "--output-dir", outDir, "-o", "json")
	var out BundleOutput
	require.NoError(t, json.Unmarshal([]byte(extractJSON), &out))
	assert.Equal(t, "bundled-sol@1.0.0", out.Artifact)
	require.Len(t, out.Files, 1)
	assert.FileExists(t, filepath.Join(outDir, "hello.txt"))

	// Extract with -e expression
	outDir2 := filepath.Join(t.TempDir(), "extracted2")
	exprOut := execExtract(t, "bundled-sol@1.0.0", "--output-dir", outDir2, "-e", "size(_.files)")
	assert.Equal(t, "1\n", exprOut)
}
