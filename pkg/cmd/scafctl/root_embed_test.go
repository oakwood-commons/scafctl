// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package scafctl

import (
	"bytes"
	"io"
	"os"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/paths"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRootOptions_WhiteLabelAndSubcommandCustomization(t *testing.T) {
	origApp := paths.AppName()
	t.Cleanup(func() {
		paths.SetAppName(origApp)
	})

	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())

	var outBuf, errBuf bytes.Buffer
	streams := terminal.NewIOStreams(io.NopCloser(bytes.NewReader(nil)), &outBuf, &errBuf, false)

	// Simulate an alias argv0 while mounting under a parent CLI ("acme platform")
	// to verify os.Args alias rewriting is skipped when Use != BinaryName.
	origArgs := os.Args
	os.Args = []string{"docker-credential-acme", "get"}
	t.Cleanup(func() {
		os.Args = origArgs
	})

	platformCmd, cleanup := Root(&RootOptions{
		IOStreams:                   streams,
		BinaryName:                  "acme",
		Use:                         "platform",
		Short:                       "Platform automation engine",
		Long:                        "Detailed platform automation engine help.",
		VersionExtra:                &settings.VersionInfo{BuildVersion: "4.1.0", Commit: "deadbeef", BuildTime: "2026-02-01T00:00:00Z"},
		DisabledCommands:            []string{"serve", "lsp"},
		DisableOfficialCatalog:      true,
		DisableEmbeddedAuthDefaults: true,
		DisableOfficialProviders:    true,
		DisableOfficialAuthHandlers: true,
		ExitFunc:                    func(int) {},
	})
	defer cleanup()

	custom := &cobra.Command{
		Use:     "check",
		Short:   "Check environment",
		GroupID: GroupCore,
	}
	platformCmd.AddCommand(custom)

	parentCmd := &cobra.Command{
		Use:   "acme",
		Short: "Acme root CLI",
	}
	parentCmd.AddCommand(platformCmd)
	parentCmd.SetOut(&outBuf)
	parentCmd.SetErr(&errBuf)
	parentCmd.SetArgs([]string{"platform", "--help"})

	require.NoError(t, parentCmd.Execute())
	help := outBuf.String()
	assert.Contains(t, help, "Detailed platform automation engine help.")
	assert.Contains(t, help, "check")
	assert.Contains(t, help, `Use "acme platform options"`)
	assert.NotContains(t, help, "Server Commands:")
	assert.Equal(t, []string{"platform"}, resolveCommandPrefix(platformCmd))
}
