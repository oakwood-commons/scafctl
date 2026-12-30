// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package diff

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution/bundler"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReportFromBundleDiff(t *testing.T) {
	result := &bundler.DiffResult{
		RefA: "x@1",
		RefB: "x@2",
		Solution: &bundler.SolutionDiff{
			Resolvers: bundler.DiffSets{Added: []string{"ra"}, Modified: []string{"rm"}, Removed: []string{"rr"}},
			Actions:   bundler.DiffSets{Added: []string{"aa"}},
		},
		Files: &bundler.FilesDiff{
			Added:    []bundler.FileDiffEntry{{Path: "f.txt", Size: 1024}},
			Modified: []bundler.FileDiffEntry{{Path: "m.txt"}},
			Removed:  []bundler.FileDiffEntry{{Path: "g.txt"}},
		},
		Vendored: &bundler.VendoredDiff{
			Added:    []bundler.VendoredEntry{{Name: "va", Version: "1.0.0"}},
			Upgraded: []bundler.VendoredUpgrade{{Name: "dep", From: "1.0.0", To: "2.0.0"}},
			Removed:  []bundler.VendoredEntry{{Name: "vr", Version: "0.9.0"}},
		},
		Plugins: &bundler.PluginsDiff{
			Added:    []bundler.PluginDiffEntry{{Name: "pa", VersionTo: "1.0.0"}},
			Modified: []bundler.PluginDiffEntry{{Name: "p", VersionFrom: "1.0.0", VersionTo: "2.0.0"}},
			Removed:  []bundler.PluginDiffEntry{{Name: "pr", VersionFrom: "0.9.0"}},
		},
	}

	r := reportFromBundleDiff(result)

	assert.Equal(t, "bundle", r.Kind)
	byGroup := map[string]int{}
	for _, e := range r.Entries {
		byGroup[e.Group]++
	}
	assert.Equal(t, 3, byGroup["resolvers"])
	assert.Equal(t, 1, byGroup["actions"])
	assert.Equal(t, 3, byGroup["files"])
	assert.Equal(t, 3, byGroup["vendored"])
	assert.Equal(t, 3, byGroup["plugins"])

	// Upgraded vendored dependency carries before/after versions and detail.
	var found bool
	for _, e := range r.Entries {
		if e.Group == "vendored" && e.Path == "dep" {
			found = true
			assert.Equal(t, kvx.DiffChangeModified, e.Kind)
			assert.Equal(t, "1.0.0", e.Before)
			assert.Equal(t, "2.0.0", e.After)
			assert.Equal(t, "1.0.0 -> 2.0.0", e.Detail)
		}
	}
	assert.True(t, found, "expected an upgraded vendored entry")
}

func TestReportFromBundleDiff_RichPayloadsAndSnapshot(t *testing.T) {
	result := &bundler.DiffResult{
		RefA: "greeting@1.0.0",
		RefB: "greeting@2.0.0",
		Solution: &bundler.SolutionDiff{
			Resolvers: bundler.DiffSets{Modified: []string{"greeting"}},
			Changes: []bundler.SolutionFieldChange{
				{Field: "metadata.version", Type: "changed", OldValue: "1.0.0", NewValue: "2.0.0"},
				{Field: "metadata.description", Type: "changed", OldValue: "old desc", NewValue: "new desc"},
				{Field: "spec.resolvers.greeting.resolve.with[0].inputs.value", Type: "changed", OldValue: "hi", NewValue: "hello"},
			},
		},
		Files: &bundler.FilesDiff{
			Added:    []bundler.FileDiffEntry{{Path: "templates/new.tmpl", Size: 12, After: "hello world\n"}},
			Modified: []bundler.FileDiffEntry{{Path: "templates/msg.tmpl", SizeBefore: 0, Size: 7, Before: "", After: "hello {{"}},
			Removed:  []bundler.FileDiffEntry{{Path: "templates/old.tmpl", Size: 4, Before: "bye\n"}},
		},
		Vendored: &bundler.VendoredDiff{
			Added: []bundler.VendoredEntry{{Name: "helper", Version: "1.2.0"}},
		},
		Plugins: &bundler.PluginsDiff{
			Modified: []bundler.PluginDiffEntry{{Name: "aws", VersionFrom: "1.0.0", VersionTo: "1.1.0"}},
		},
	}

	r := reportFromBundleDiff(result)
	require.Len(t, r.Entries, 8)
	assert.Equal(t, "0 B -> 7 B", r.Entries[4].Detail)

	wideSnap, err := kvx.DiffSnapshot(r,
		kvx.WithAppName("scafctl diff bundle"),
		kvx.WithDimensions(120, 28),
		kvx.WithNoColor(true),
	)
	require.NoError(t, err)
	assert.Contains(t, wideSnap, "metadata.version")
	assert.Contains(t, wideSnap, "1.0.0")
	assert.Contains(t, wideSnap, "2.0.0")

	narrowSnap, err := kvx.DiffSnapshot(r,
		kvx.WithAppName("scafctl diff bundle"),
		kvx.WithDimensions(68, 30),
		kvx.WithNoColor(true),
	)
	require.NoError(t, err)
	assert.Contains(t, narrowSnap, "metadata.version")
	assert.Contains(t, narrowSnap, "Before:")
	assert.Contains(t, narrowSnap, "After:")
	assert.Contains(t, narrowSnap, "1.0.0")
	assert.Contains(t, narrowSnap, "2.0.0")
}

func TestRunBundleDiff_CatalogFlagsAndPayloads(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())

	lgr := logger.Get(-1)
	cat, err := catalog.NewLocalCatalog(*lgr)
	require.NoError(t, err)
	ctx := context.Background()

	solA := []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: bundle-demo
  version: 1.0.0
  description: initial release
spec:
  resolvers:
    msg:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: old
`)
	solB := []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: bundle-demo
  version: 2.0.0
  description: updated release
spec:
  resolvers:
    msg:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: new
`)

	tarA, _, err := bundler.CreateBundleTar(&bundler.FileSnapshot{
		Files: []bundler.SnapshotFile{
			{RelPath: "templates/msg.tmpl", Content: []byte("before\n"), Digest: "sha256:a1"},
			{RelPath: "ignored.log", Content: []byte("ignore-a"), Digest: "sha256:i1"},
		},
	}, nil)
	require.NoError(t, err)

	tarB, _, err := bundler.CreateBundleTar(&bundler.FileSnapshot{
		Files: []bundler.SnapshotFile{
			{RelPath: "templates/msg.tmpl", Content: []byte("after\n"), Digest: "sha256:a2"},
			{RelPath: "ignored.log", Content: []byte("ignore-b"), Digest: "sha256:i2"},
		},
	}, nil)
	require.NoError(t, err)

	refA, err := catalog.ParseReference(catalog.ArtifactKindSolution, "bundle-demo@1.0.0")
	require.NoError(t, err)
	_, err = cat.Store(ctx, refA, solA, tarA, nil, true)
	require.NoError(t, err)

	refB, err := catalog.ParseReference(catalog.ArtifactKindSolution, "bundle-demo@2.0.0")
	require.NoError(t, err)
	_, err = cat.Store(ctx, refB, solB, tarB, nil, true)
	require.NoError(t, err)

	runCase := func(modify func(*BundleDiffOptions)) bundler.DiffResult {
		var stdout, stderr bytes.Buffer
		ioStreams := &terminal.IOStreams{Out: &stdout, ErrOut: &stderr}
		cliParams := &settings.Run{BinaryName: "mycli", NoColor: true}
		runCtx := logger.WithLogger(ctx, lgr)
		runCtx = writer.WithWriter(runCtx, writer.New(ioStreams, cliParams))
		opts := &BundleDiffOptions{
			RefA:      "bundle-demo@1.0.0",
			RefB:      "bundle-demo@2.0.0",
			CliParams: cliParams,
			IOStreams: ioStreams,
		}
		opts.Output = "json"
		modify(opts)
		require.NoError(t, runBundleDiff(runCtx, opts))
		var decoded bundler.DiffResult
		require.NoError(t, json.Unmarshal(stdout.Bytes(), &decoded))
		return decoded
	}

	full := runCase(func(o *BundleDiffOptions) {
		o.Ignore = []string{"*.log"}
	})
	require.NotNil(t, full.Solution)
	assert.Equal(t, []string{"msg"}, full.Solution.Resolvers.Modified)
	require.NotNil(t, full.Files)
	require.Len(t, full.Files.Modified, 1)
	assert.Equal(t, "templates/msg.tmpl", full.Files.Modified[0].Path)
	assert.Equal(t, "before\n", full.Files.Modified[0].Before)
	assert.Equal(t, "after\n", full.Files.Modified[0].After)

	filesOnly := runCase(func(o *BundleDiffOptions) {
		o.FilesOnly = true
		o.Ignore = []string{"*.log"}
	})
	assert.Nil(t, filesOnly.Solution)
	require.NotNil(t, filesOnly.Files)

	solOnly := runCase(func(o *BundleDiffOptions) {
		o.SolutionOnly = true
	})
	assert.Nil(t, solOnly.Files)
	require.NotNil(t, solOnly.Solution)

	// Custom embedder binary name flows into command help.
	ioStreams, _, _ := terminal.NewTestIOStreams()
	customCmd := CommandDiffBundle(&settings.Run{BinaryName: "mycli"}, ioStreams, "mycli")
	assert.Contains(t, customCmd.Long, "mycli diff bundle")
}

func TestRunBundleDiff_FetchError(t *testing.T) {
	// Cannot use t.Parallel with t.Setenv; isolate the catalog to a temp dir.
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())

	var stdout, stderr bytes.Buffer
	ioStreams := &terminal.IOStreams{Out: &stdout, ErrOut: &stderr}
	cliParams := &settings.Run{NoColor: true}
	ctx := logger.WithLogger(context.Background(), logger.Get(-1))
	ctx = writer.WithWriter(ctx, writer.New(ioStreams, cliParams))

	opts := &BundleDiffOptions{
		RefA:      "nonexistent-solution@1.0.0",
		RefB:      "nonexistent-solution@2.0.0",
		CliParams: cliParams,
		IOStreams: ioStreams,
	}

	err := runBundleDiff(ctx, opts)
	require.Error(t, err, "fetching a nonexistent bundle must fail")
}

func TestCommandDiffBundle(t *testing.T) {
	t.Parallel()

	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()

	cmd := CommandDiffBundle(cliParams, ioStreams, "scafctl")

	require.NotNil(t, cmd)
	assert.Equal(t, "bundle <ref-a> <ref-b>", cmd.Use)
	assert.NotEmpty(t, cmd.Short)
	assert.NotEmpty(t, cmd.Long)
	assert.True(t, cmd.SilenceUsage)
	assert.NotNil(t, cmd.RunE)
	assert.Contains(t, cmd.Long, "scafctl diff bundle")
}

func TestCommandDiffBundle_Flags(t *testing.T) {
	t.Parallel()

	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()

	cmd := CommandDiffBundle(cliParams, ioStreams, "scafctl")

	filesOnlyFlag := cmd.Flags().Lookup("files-only")
	require.NotNil(t, filesOnlyFlag, "files-only flag should exist")
	assert.Equal(t, "false", filesOnlyFlag.DefValue)

	solutionOnlyFlag := cmd.Flags().Lookup("solution-only")
	require.NotNil(t, solutionOnlyFlag, "solution-only flag should exist")
	assert.Equal(t, "false", solutionOnlyFlag.DefValue)

	ignoreFlag := cmd.Flags().Lookup("ignore")
	require.NotNil(t, ignoreFlag, "ignore flag should exist")
	assert.Equal(t, "[]", ignoreFlag.DefValue)

	outputFlag := cmd.Flags().Lookup("output")
	require.NotNil(t, outputFlag, "output flag should exist")

	interactiveFlag := cmd.Flags().Lookup("interactive")
	require.NotNil(t, interactiveFlag, "interactive flag should exist")

	expressionFlag := cmd.Flags().Lookup("expression")
	require.NotNil(t, expressionFlag, "expression flag should exist")
}

func TestCommandDiffBundle_RequiresExactlyTwoArgs(t *testing.T) {
	t.Parallel()

	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()

	// No args should fail
	cmd := CommandDiffBundle(cliParams, ioStreams, "scafctl")
	cmd.SilenceErrors = true
	cmd.SetArgs([]string{})
	err := cmd.Execute()
	assert.Error(t, err)

	// One arg should fail
	cmd2 := CommandDiffBundle(cliParams, ioStreams, "scafctl")
	cmd2.SilenceErrors = true
	cmd2.SetArgs([]string{"ref1"})
	err = cmd2.Execute()
	assert.Error(t, err)

	// Three args should fail
	cmd3 := CommandDiffBundle(cliParams, ioStreams, "scafctl")
	cmd3.SilenceErrors = true
	cmd3.SetArgs([]string{"ref1", "ref2", "ref3"})
	err = cmd3.Execute()
	assert.Error(t, err)
}

func BenchmarkCommandDiffBundle(b *testing.B) {
	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		CommandDiffBundle(cliParams, ioStreams, "scafctl")
	}
}
