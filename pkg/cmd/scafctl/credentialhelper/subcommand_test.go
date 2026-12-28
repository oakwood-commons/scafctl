// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package credentialhelper

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/credentialhelper"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	zkeyring "github.com/zalando/go-keyring"
)

func TestShimContentWithOptions_SubcommandAndQuoting(t *testing.T) {
	t.Parallel()

	posix, err := shimContentWithOptions("/usr/local/bin/acme", "linux", "acme", []string{"platform"})
	require.NoError(t, err)
	assert.Contains(t, posix, "# acme-managed forwarding shim")
	assert.Contains(t, posix, `exec "/usr/local/bin/acme" platform credential-helper "$@"`)

	win, err := shimContentWithOptions(`C:\Program Files\100%\acme.exe`, "windows", "acme", []string{"platform"})
	require.NoError(t, err)
	assert.Contains(t, win, "REM acme-managed forwarding shim")
	assert.Contains(t, win, `"C:\Program Files\100%%\acme.exe" platform credential-helper %*`)

	_, err = shimContentWithOptions("/usr/local/bin/acme", "linux", "acme", []string{"--flag-inject"})
	require.Error(t, err)

	_, err = shimContentWithOptions("/usr/local/bin/bad\"path", "linux", "acme", nil)
	require.Error(t, err)

	_, err = shimContentWithOptions("/usr/local/bin/bad$path", "linux", "acme", nil)
	require.Error(t, err)
}

func TestInstallHelperWithOptions_SubcommandManagedShimLifecycle(t *testing.T) {
	t.Parallel()

	tmpDir := t.TempDir()
	targetPath, err := os.Executable()
	require.NoError(t, err)

	shimPath := filepath.Join(tmpDir, "docker-credential-acme")
	method, err := installHelperWithOptions(targetPath, shimPath, "linux", "acme", []string{"platform"})
	require.NoError(t, err)
	assert.Equal(t, methodShim, method)

	managed, err := isManagedShimFor(shimPath, "acme")
	require.NoError(t, err)
	assert.True(t, managed)

	// Re-installing over an existing managed shim succeeds cleanly.
	method2, err := installHelperWithOptions(targetPath, shimPath, "linux", "acme", []string{"platform"})
	require.NoError(t, err)
	assert.Equal(t, methodShim, method2)

	// Directory at shim path is reported as non-regular / unmanaged without hanging.
	dirManaged, err := isManagedShimFor(tmpDir, "acme")
	require.NoError(t, err)
	assert.False(t, dirManaged)

	// Unmanaged regular file is never overwritten.
	foreignPath := filepath.Join(tmpDir, "docker-credential-foreign")
	require.NoError(t, os.WriteFile(foreignPath, []byte("#!/bin/sh\necho custom\n"), 0o600))
	_, err = installHelperWithOptions(targetPath, foreignPath, "linux", "acme", []string{"platform"})
	require.Error(t, err)
}

func TestFormatGetError_SubcommandPrefix(t *testing.T) {
	t.Parallel()

	run := settings.NewCliParams()
	run.BinaryName = "acme"
	run.CommandPrefix = []string{"platform"}
	ctx := settings.IntoContext(context.Background(), run)

	msg := formatGetError(ctx, &credentialhelper.ReauthRequiredError{
		ServerURL: "https://ghcr.io",
		Handler:   "github",
	})
	assert.Contains(t, msg, "acme platform auth login github")

	plain := formatGetError(ctx, errors.New("token expired"))
	assert.Contains(t, plain, "token expired")
}

func TestNewHelper_UsesEmbedderBinaryFromContext(t *testing.T) {
	zkeyring.MockInitWithError(zkeyring.ErrUnsupportedPlatform)
	t.Cleanup(zkeyring.MockRestore)

	tmp := t.TempDir()
	t.Setenv("HOME", tmp)
	t.Setenv("USERPROFILE", tmp)
	t.Setenv("XDG_DATA_HOME", tmp)
	t.Setenv("ACME_SECRET_KEY", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte("k"), 32)))

	run := settings.NewCliParams()
	run.BinaryName = "acme"
	ctx := settings.IntoContext(context.Background(), run)

	h, err := newHelper(ctx)
	require.NoError(t, err)
	require.NotNil(t, h)
}
