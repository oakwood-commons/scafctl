// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package scafctl

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/update"
)

type stubUpdateBackend struct {
	latest string
}

func (s *stubUpdateBackend) Latest(_ context.Context, _ update.ResolveOptions) (*update.Release, error) {
	return &update.Release{
		Tag:     "v" + s.latest,
		Version: s.latest,
		HTMLURL: "https://internal.example.com/releases/v" + s.latest,
	}, nil
}

func (s *stubUpdateBackend) ListReleases(_ context.Context, _ update.ListOptions) ([]update.Release, error) {
	return []update.Release{
		{Tag: "v" + s.latest, Version: s.latest},
	}, nil
}

func (s *stubUpdateBackend) Download(_ context.Context, _ update.Asset, _ io.Writer) error {
	return nil
}

func findChildCommand(root *cobra.Command, name string) *cobra.Command {
	for _, sub := range root.Commands() {
		if sub.Name() == name {
			return sub
		}
		for _, alias := range sub.Aliases {
			if alias == name {
				return sub
			}
		}
	}
	return nil
}

func TestRoot_UpdateEmbedderContract(t *testing.T) {
	t.Parallel()

	t.Run("default scafctl registers ungrouped Lane 3 update and upgrade alias", func(t *testing.T) {
		t.Parallel()
		rootCmd, cleanup := Root(nil)
		defer cleanup()

		upCmd := findChildCommand(rootCmd, "update")
		require.NotNil(t, upCmd, "expected update command on default scafctl root")
		assert.Empty(t, upCmd.GroupID, "update must be a Lane 3 ungrouped command next to version and options")
		assert.NotNil(t, findChildCommand(rootCmd, "upgrade"), "expected upgrade alias")
	})

	t.Run("custom BinaryName with nil UpdateConfig omits update and runs version offline", func(t *testing.T) {
		t.Parallel()
		emptyCfg := filepath.Join(t.TempDir(), "config.yaml")
		require.NoError(t, os.WriteFile(emptyCfg, []byte("{}\n"), 0o600))

		ioStreams, stdout, _ := terminal.NewTestIOStreams()
		rootCmd, cleanup := Root(&RootOptions{
			IOStreams:  ioStreams,
			ConfigPath: emptyCfg,
			BinaryName: "mycli",
		})
		defer cleanup()

		assert.Nil(t, findChildCommand(rootCmd, "update"), "mycli without UpdateConfig must not expose update")

		rootCmd.SetArgs([]string{"version", "-o", "json"})
		require.NoError(t, rootCmd.Execute())
		var verOut map[string]any
		require.NoError(t, json.Unmarshal(stdout.Bytes(), &verOut))
		assert.Equal(t, "skipped", verOut["latestVersion"])
		assert.Equal(t, false, verOut["updateRequired"])

		// Even an explicit --offline=false override must stay offline when updates are disabled.
		ioStreams2, stdout2, _ := terminal.NewTestIOStreams()
		rootCmd2, cleanup2 := Root(&RootOptions{
			IOStreams:  ioStreams2,
			ConfigPath: emptyCfg,
			BinaryName: "mycli",
		})
		defer cleanup2()
		rootCmd2.SetArgs([]string{"version", "--offline=false", "-o", "json"})
		require.NoError(t, rootCmd2.Execute())
		var verOut2 map[string]any
		require.NoError(t, json.Unmarshal(stdout2.Bytes(), &verOut2))
		assert.Equal(t, "skipped", verOut2["latestVersion"])
	})

	t.Run("VersionExtra with nil UpdateConfig omits update", func(t *testing.T) {
		t.Parallel()
		rootCmd, cleanup := Root(&RootOptions{
			VersionExtra: &settings.VersionInfo{BuildVersion: "2.0.0"},
		})
		defer cleanup()

		assert.Nil(t, findChildCommand(rootCmd, "update"), "embedder with VersionExtra and nil UpdateConfig must not expose update")
	})

	t.Run("custom BinaryName with UpdateConfig wires both mycli update and mycli version", func(t *testing.T) {
		t.Parallel()
		emptyCfg := filepath.Join(t.TempDir(), "config.yaml")
		require.NoError(t, os.WriteFile(emptyCfg, []byte("{}\n"), 0o600))

		backend := &stubUpdateBackend{latest: "3.2.0"}

		// 1. Verify 'mycli update --check -o json' uses UpdateConfig.
		ioStreamsChk, stdoutChk, _ := terminal.NewTestIOStreams()
		cmdChk, cleanupChk := Root(&RootOptions{
			IOStreams:  ioStreamsChk,
			ConfigPath: emptyCfg,
			BinaryName: "mycli",
			VersionExtra: &settings.VersionInfo{
				BuildVersion: "3.1.0",
				Commit:       "deadbeef",
				BuildTime:    "2026-06-01T00:00:00Z",
			},
			UpdateConfig: &update.Config{
				Backend: backend,
			},
		})
		defer cleanupChk()

		cmdChk.SetArgs([]string{"upgrade", "--check", "-o", "json"})
		require.NoError(t, cmdChk.Execute())

		var chkRes update.CheckResult
		require.NoError(t, json.Unmarshal(stdoutChk.Bytes(), &chkRes))
		assert.Equal(t, "mycli", chkRes.BinaryName)
		assert.Equal(t, "3.1.0", chkRes.CurrentVersion)
		assert.Equal(t, "3.2.0", chkRes.LatestVersion)
		assert.True(t, chkRes.UpdateAvailable)

		// 2. Verify 'mycli version -o json' shares the UpdateConfig backend automatically.
		ioStreamsVer, stdoutVer, _ := terminal.NewTestIOStreams()
		cmdVer, cleanupVer := Root(&RootOptions{
			IOStreams:  ioStreamsVer,
			ConfigPath: emptyCfg,
			BinaryName: "mycli",
			VersionExtra: &settings.VersionInfo{
				BuildVersion: "3.1.0",
				Commit:       "deadbeef",
				BuildTime:    "2026-06-01T00:00:00Z",
			},
			UpdateConfig: &update.Config{
				Backend: backend,
			},
		})
		defer cleanupVer()

		cmdVer.SetArgs([]string{"version", "-o", "json"})
		require.NoError(t, cmdVer.Execute())

		var verDetails map[string]any
		require.NoError(t, json.Unmarshal(stdoutVer.Bytes(), &verDetails))
		assert.Equal(t, "3.2.0", verDetails["latestVersion"])
		assert.Equal(t, true, verDetails["updateRequired"])
	})
}
