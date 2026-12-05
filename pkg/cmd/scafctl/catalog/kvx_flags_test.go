// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package catalog

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Masterminds/semver/v3"
	catalogpkg "github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/paths"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCatalogCommands_KvxOutputAndBinaryName(t *testing.T) {
	t.Run("logout and tags honor custom BinaryName", func(t *testing.T) {
		cliParams := settings.NewCliParams()
		cliParams.BinaryName = "mycli"
		ioStreams, _, _ := terminal.NewTestIOStreams()

		logoutCmd := CommandLogout(cliParams, ioStreams, "mycli/catalog")
		assert.Contains(t, logoutCmd.Long, "mycli catalog logout")
		assert.NotContains(t, logoutCmd.Long, "scafctl")

		tagsCmd := CommandTags(cliParams, ioStreams, "mycli/catalog")
		assert.Contains(t, tagsCmd.Long, "mycli catalog tags")
		assert.NotContains(t, tagsCmd.Long, "scafctl")

		delCmd := CommandDelete(cliParams, ioStreams, "mycli/catalog")
		assert.Contains(t, delCmd.Long, "mycli catalog delete")
		assert.NotContains(t, delCmd.Long, "scafctl")
	})

	t.Run("writePullDryRun -o json and -e emit structured PullOutput", func(t *testing.T) {
		ioStreams, outBuf, _ := terminal.NewTestIOStreams()
		cliParams := settings.NewCliParams()
		w := writer.New(ioStreams, cliParams)
		ctx := writer.WithWriter(context.Background(), w)

		ref := catalogpkg.Reference{
			Kind:    catalogpkg.ArtifactKindSolution,
			Name:    "demo",
			Version: semver.MustParse("1.2.3"),
		}
		opts := &PullOptions{
			TargetName:     "renamed@2.0.0",
			CliParams:      cliParams,
			IOStreams:      ioStreams,
			KvxOutputFlags: flags.KvxOutputFlags{Output: "json"},
		}
		require.NoError(t, writePullDryRun(ctx, w, opts, ref, "ghcr.io", "myorg"))

		var got PullOutput
		require.NoError(t, json.Unmarshal(outBuf.Bytes(), &got))
		assert.Equal(t, "renamed", got.Name)
		assert.Equal(t, "2.0.0", got.Version)
		assert.True(t, got.DryRun)
	})

	t.Run("writePushDryRun -o json emits structured PushOutput", func(t *testing.T) {
		ioStreams, outBuf, _ := terminal.NewTestIOStreams()
		cliParams := settings.NewCliParams()
		w := writer.New(ioStreams, cliParams)
		ctx := writer.WithWriter(context.Background(), w)

		ref := catalogpkg.Reference{
			Kind:    catalogpkg.ArtifactKindSolution,
			Name:    "my-sol",
			Version: semver.MustParse("1.0.0"),
			Built:   true,
		}
		build := pushReferenceBuild{Registry: "ghcr.io", Repository: "org/repo"}
		opts := &pushKindOptions{
			PushOptions: PushOptions{
				CliParams:      cliParams,
				IOStreams:      ioStreams,
				KvxOutputFlags: flags.KvxOutputFlags{Output: "json"},
			},
		}
		require.NoError(t, writePushDryRun(ctx, w, opts, ref, build))

		var got PushOutput
		require.NoError(t, json.Unmarshal(outBuf.Bytes(), &got))
		assert.Equal(t, "my-sol", got.Name)
		assert.Equal(t, "1.0.0", got.Version)
		assert.True(t, got.DryRun)
	})

	t.Run("catalog delete local -o json, --all -o json, and -e", func(t *testing.T) {
		dataDir := t.TempDir()
		t.Setenv("XDG_DATA_HOME", dataDir)
		origApp := paths.AppName()
		paths.SetAppName("scafctl")
		t.Cleanup(func() { paths.SetAppName(origApp) })

		lgr := logger.GetNoopLogger()
		ctx := logger.WithLogger(context.Background(), lgr)
		lc, err := catalogpkg.NewLocalCatalog(*lgr)
		require.NoError(t, err)

		solContent := []byte("apiVersion: scafctl.io/v1\nkind: Solution\nmetadata:\n  name: del-demo\n  version: 1.0.0\nspec: {}\n")
		_, err = lc.Store(ctx, catalogpkg.Reference{
			Kind:    catalogpkg.ArtifactKindSolution,
			Name:    "del-demo",
			Version: semver.MustParse("1.0.0"),
			Built:   true,
		}, solContent, nil, nil, true)
		require.NoError(t, err)

		ioStreams, outBuf, _ := terminal.NewTestIOStreams()
		cliParams := settings.NewCliParams()
		cmdCtx := writer.WithWriter(ctx, writer.New(ioStreams, cliParams))

		// Dry-run single delete -o json
		delCmd := CommandDelete(cliParams, ioStreams, "scafctl/catalog")
		delCmd.SetContext(cmdCtx)
		delCmd.SetArgs([]string{"del-demo@1.0.0", "--dry-run", "-o", "json"})
		require.NoError(t, delCmd.Execute())

		var singleOut DeleteOutput
		require.NoError(t, json.Unmarshal(outBuf.Bytes(), &singleOut))
		assert.Equal(t, "del-demo", singleOut.Name)
		assert.True(t, singleOut.DryRun)
		assert.False(t, singleOut.Deleted)

		// Delete --all --yes -e _.deleted
		outBuf.Reset()
		delAllCmd := CommandDelete(cliParams, ioStreams, "scafctl/catalog")
		delAllCmd.SetContext(cmdCtx)
		delAllCmd.SetArgs([]string{"--all", "--yes", "-e", "_.deleted"})
		require.NoError(t, delAllCmd.Execute())
		assert.Equal(t, "1", strings.TrimSpace(outBuf.String()))
	})
}
