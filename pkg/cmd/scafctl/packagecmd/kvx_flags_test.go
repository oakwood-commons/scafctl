// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package packagecmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/paths"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPackageSolution_KvxExpressionAndQuiet(t *testing.T) {
	solFile := writeSolutionFile(t)

	t.Run("-e _.reference emits bare string", func(t *testing.T) {
		opts, outBuf, errBuf := dryRunOpts(t, solFile, "auto")
		opts.Expression = "_.reference"
		ctx := writer.WithWriter(t.Context(), writer.New(opts.IOStreams, opts.CliParams))

		require.NoError(t, runPackageSolution(ctx, opts))
		assert.Equal(t, "report-test@1.0.0", strings.TrimSpace(outBuf.String()))
		assert.Contains(t, errBuf.String(), "Dry run:")
	})

	t.Run("-o quiet suppresses stdout and stderr progress", func(t *testing.T) {
		opts, outBuf, errBuf := dryRunOpts(t, solFile, "quiet")
		ctx := writer.WithWriter(t.Context(), writer.New(opts.IOStreams, opts.CliParams))

		require.NoError(t, runPackageSolution(ctx, opts))
		assert.Empty(t, outBuf.String())
		assert.Empty(t, errBuf.String())
	})
}

func TestPackagePlugin_KvxOutputAndBinaryName(t *testing.T) {
	t.Run("custom BinaryName replaces scafctl in Long help", func(t *testing.T) {
		cliParams := settings.NewCliParams()
		cliParams.BinaryName = "mycli"
		ioStreams, _, _ := terminal.NewTestIOStreams()

		cmd := CommandPackagePlugin(cliParams, ioStreams, "mycli/package")
		assert.Contains(t, cmd.Long, "mycli package plugin")
		assert.NotContains(t, cmd.Long, "scafctl")
	})

	t.Run("-o json emits PluginPackageResult envelope", func(t *testing.T) {
		dataDir := t.TempDir()
		t.Setenv("XDG_DATA_HOME", dataDir)
		origApp := paths.AppName()
		paths.SetAppName("scafctl")
		t.Cleanup(func() { paths.SetAppName(origApp) })

		binDir := t.TempDir()
		binPath := filepath.Join(binDir, "demo-plugin")
		require.NoError(t, os.WriteFile(binPath, []byte("#!/bin/sh\n"), 0o600))

		ioStreams, outBuf, _ := terminal.NewTestIOStreams()
		cliParams := settings.NewCliParams()
		ctx := writer.WithWriter(t.Context(), writer.New(ioStreams, cliParams))

		cmd := CommandPackagePlugin(cliParams, ioStreams, "scafctl/package")
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{
			"--name", "demo-plugin",
			"--kind", "provider",
			"--version", "1.2.0",
			"--platform", "linux/amd64=" + binPath,
			"-o", "json",
		})

		require.NoError(t, cmd.Execute())

		var got PluginPackageResult
		require.NoError(t, json.Unmarshal(outBuf.Bytes(), &got))
		assert.Equal(t, "demo-plugin", got.Name)
		assert.Equal(t, "provider", got.Kind)
		assert.Equal(t, "1.2.0", got.Version)
		assert.Equal(t, "demo-plugin@1.2.0", got.Reference)
		assert.Equal(t, 1, got.PlatformCount)
		assert.NotEmpty(t, got.Digest)
	})

	t.Run("invalid -o format fails with InvalidInput", func(t *testing.T) {
		ioStreams, _, _ := terminal.NewTestIOStreams()
		cliParams := settings.NewCliParams()
		opts := &PluginOptions{
			Name:           "demo",
			Kind:           "provider",
			Version:        "1.0.0",
			Platforms:      []string{"linux/amd64=" + filepath.Join(t.TempDir(), "nope")},
			CliParams:      cliParams,
			IOStreams:      ioStreams,
			KvxOutputFlags: flags.KvxOutputFlags{Output: "bogus"},
		}
		ctx := writer.WithWriter(t.Context(), writer.New(ioStreams, cliParams))
		err := runPackagePlugin(ctx, opts)
		require.Error(t, err)
		assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))
	})
}
