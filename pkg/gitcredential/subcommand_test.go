// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package gitcredential

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBuildHelperCommandWithOptions_SubcommandPrefix(t *testing.T) {
	t.Parallel()

	cmd, err := BuildHelperCommandWithOptions("/usr/local/bin/acme", "/etc/acme/config.yaml", []string{"platform"}, "work", "entra")
	require.NoError(t, err)
	assert.Equal(t, `!"/usr/local/bin/acme" platform git-credential --config "/etc/acme/config.yaml" --profile work --handler entra`, cmd)
	assert.True(t, IsManagedHelperValue(cmd, "acme"))
	assert.False(t, IsManagedHelperValue(cmd, "other"))

	_, err = BuildHelperCommandWithOptions("/usr/local/bin/acme", "", []string{"--bad-flag"}, "", "")
	require.Error(t, err)
}

func TestInstallAndUninstall_SubcommandMountedShim(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	exePath := filepath.Join(tmpDir, "acme")
	require.NoError(t, os.WriteFile(exePath, []byte("#!/bin/sh\nexit 0\n"), 0o600))
	gitCfg := filepath.Join(tmpDir, "gitconfig")
	binDir := filepath.Join(tmpDir, "bin")

	ctx := context.Background()
	res, err := Install(ctx, InstallOptions{
		BinaryName:     "acme",
		CommandPrefix:  []string{"platform"},
		ExecutablePath: exePath,
		Hosts:          []string{"github.com"},
		File:           gitCfg,
		Shim:           true,
		BinDir:         binDir,
		GOOS:           "linux",
	})
	require.NoError(t, err)
	assert.Contains(t, res.HelperCommand, "platform git-credential")
	assert.Equal(t, ShimMethodShim, res.ShimMethod, "subcommand-mounted install must write a forwarding shim instead of a bare symlink")

	shimBytes, err := os.ReadFile(res.ShimPath)
	require.NoError(t, err)
	assert.Contains(t, string(shimBytes), "platform git-credential")

	// Second install must recognize the existing subcommand helper as managed (idempotent).
	res2, err := Install(ctx, InstallOptions{
		BinaryName:     "acme",
		CommandPrefix:  []string{"platform"},
		ExecutablePath: exePath,
		Hosts:          []string{"github.com"},
		File:           gitCfg,
		Shim:           true,
		BinDir:         binDir,
		GOOS:           "linux",
	})
	require.NoError(t, err)
	assert.Equal(t, res.HelperCommand, res2.HelperCommand)

	// Uninstall removes both the gitconfig entry and the managed shim.
	unRes, err := Uninstall(ctx, UninstallOptions{
		BinaryName: "acme",
		File:       gitCfg,
		Shim:       true,
		BinDir:     binDir,
		GOOS:       "linux",
	})
	require.NoError(t, err)
	assert.Equal(t, []string{"https://github.com"}, unRes.RemovedURLs)
	assert.True(t, unRes.ShimRemoved)
}
