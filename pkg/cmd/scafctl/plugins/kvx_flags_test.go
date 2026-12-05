// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugins

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPluginsRemove_KvxOutputFlags(t *testing.T) {
	t.Parallel()

	seedCachedProvider := func(t *testing.T) string {
		t.Helper()
		cacheDir := t.TempDir()
		cache := plugin.NewCache(cacheDir)
		plat := runtime.GOOS + "/" + runtime.GOARCH
		_, err := cache.Put("demo-prov", "1.0.0", plat, []byte("binary"))
		require.NoError(t, err)
		return cacheDir
	}

	t.Run("-o json dry-run and real remove emit RemoveResult envelope", func(t *testing.T) {
		t.Parallel()
		cacheDir := seedCachedProvider(t)
		ioStreams, outBuf, _ := terminal.NewTestIOStreams()
		cliParams := settings.NewCliParams()
		ctx := newInstallTestCtx(t)

		cmd := CommandRemove(cliParams, ioStreams, "scafctl/plugins")
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"demo-prov", "--cache-dir", cacheDir, "--dry-run", "-o", "json"})
		require.NoError(t, cmd.Execute())

		var dry RemoveResult
		require.NoError(t, json.Unmarshal(outBuf.Bytes(), &dry))
		assert.True(t, dry.DryRun)
		assert.Equal(t, 1, dry.Count)
		assert.Equal(t, "demo-prov", dry.Plugins[0].Name)

		outBuf.Reset()
		cmdReal := CommandRemove(cliParams, ioStreams, "scafctl/plugins")
		cmdReal.SetContext(ctx)
		cmdReal.SetArgs([]string{"demo-prov", "--cache-dir", cacheDir, "-o", "json"})
		require.NoError(t, cmdReal.Execute())

		var removed RemoveResult
		require.NoError(t, json.Unmarshal(outBuf.Bytes(), &removed))
		assert.False(t, removed.DryRun)
		assert.Equal(t, 1, removed.Count)
	})

	t.Run("-e scalar and -o quiet", func(t *testing.T) {
		t.Parallel()
		cacheDir := seedCachedProvider(t)
		ioStreams, outBuf, _ := terminal.NewTestIOStreams()
		cliParams := settings.NewCliParams()
		ctx := newInstallTestCtx(t)

		cmd := CommandRemove(cliParams, ioStreams, "scafctl/plugins")
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"demo-prov", "--cache-dir", cacheDir, "--dry-run", "-e", "_.count"})
		require.NoError(t, cmd.Execute())
		assert.Equal(t, "1", strings.TrimSpace(outBuf.String()))

		outBuf.Reset()
		cmdQuiet := CommandRemove(cliParams, ioStreams, "scafctl/plugins")
		cmdQuiet.SetContext(ctx)
		cmdQuiet.SetArgs([]string{"demo-prov", "--cache-dir", cacheDir, "-o", "quiet"})
		require.NoError(t, cmdQuiet.Execute())
		assert.Empty(t, outBuf.String())
	})
}

func TestPluginsInstall_KvxOutputFlags(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	solPath := filepath.Join(dir, "solution.yaml")
	sol := "apiVersion: scafctl.io/v1\nkind: Solution\nmetadata:\n  name: empty-plugins\n  version: 1.0.0\nspec: {}\n"
	require.NoError(t, os.WriteFile(solPath, []byte(sol), 0o600))

	t.Run("empty plugin list -o json emits structured envelope", func(t *testing.T) {
		t.Parallel()
		ioStreams, outBuf, _ := terminal.NewTestIOStreams()
		cliParams := settings.NewCliParams()
		ctx := provider.WithWorkingDirectory(newInstallTestCtx(t), dir)

		cmd := CommandInstall(cliParams, ioStreams, "scafctl/plugins")
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"-f", solPath, "-o", "json"})
		require.NoError(t, cmd.Execute())

		var got InstallResult
		require.NoError(t, json.Unmarshal(outBuf.Bytes(), &got))
		assert.Equal(t, 0, got.Count)
		assert.Empty(t, got.Plugins)
	})

	t.Run("invalid -o format returns error", func(t *testing.T) {
		t.Parallel()
		ioStreams, _, _ := terminal.NewTestIOStreams()
		cliParams := settings.NewCliParams()
		ctx := provider.WithWorkingDirectory(newInstallTestCtx(t), dir)

		cmd := CommandInstall(cliParams, ioStreams, "scafctl/plugins")
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"-f", solPath, "-o", "bogus"})
		err := cmd.Execute()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "invalid output format")
	})
}
