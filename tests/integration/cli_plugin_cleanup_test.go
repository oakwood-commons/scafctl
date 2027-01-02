// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package integration

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegration_AuthPluginExitSuppressesBrokerClosedStderr(t *testing.T) {
	t.Parallel()

	root := findProjectRoot()
	tmpDir := t.TempDir()
	binName := "authhandler"
	if runtime.GOOS == "windows" {
		binName += ".exe"
	}
	authPluginBin := filepath.Join(tmpDir, binName)

	buildCtx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	buildCmd := exec.CommandContext(buildCtx, "go", "install", "./pkg/plugin/testdata/authhandler")
	buildCmd.Dir = root
	buildCmd.Env = append(os.Environ(), "GOBIN="+tmpDir)
	buildOut, err := buildCmd.CombinedOutput()
	require.NoError(t, err, "building testdata/authhandler failed:\n%s", buildOut)

	env := isolatedCatalogEnv(t)
	env["SCAFCTL_TEST_AUTH_HANDLER_NAME"] = "github"
	platform := runtime.GOOS + "/" + runtime.GOARCH

	_, pkgErr, pkgCode := runScafctlWithEnv(
		t,
		env,
		"package", "plugin",
		"--name", "github",
		"--kind", "auth-handler",
		"--version", "0.4.0",
		"--platform", platform+"="+authPluginBin,
	)
	require.Equal(t, exitcode.Success, pkgCode, "package plugin failed:\n%s", pkgErr)

	_, instErr, instCode := runScafctlWithEnv(t, env, "plugins", "install", "github", "--kind", "auth-handler")
	require.Equal(t, exitcode.Success, instCode, "plugins install failed:\n%s", instErr)

	statusOut, statusErr, statusCode := runScafctlWithEnv(t, env, "auth", "status", "-o", "json")
	require.Equal(t, exitcode.Success, statusCode, "auth status failed:\nstdout=%s\nstderr=%s", statusOut, statusErr)
	assert.Empty(t, statusErr, "auth status must not emit broker-closed stderr noise on normal plugin exit")
	var statusRows []map[string]any
	require.NoError(t, json.Unmarshal([]byte(statusOut), &statusRows))
	require.Len(t, statusRows, 1)
	assert.Equal(t, "github", statusRows[0]["handler"])

	listOut, listErr, listCode := runScafctlWithEnv(t, env, "auth", "token", "list", "-o", "json")
	require.Equal(t, exitcode.Success, listCode, "auth token list failed:\nstdout=%s\nstderr=%s", listOut, listErr)
	assert.Empty(t, listErr, "auth token list must not emit broker-closed stderr noise on normal plugin exit")
	assert.Equal(t, "[]\n", listOut)

	handlersOut, handlersErr, handlersCode := runScafctlWithEnv(t, env, "get", "auth-handler", "-o", "json")
	require.Equal(t, exitcode.Success, handlersCode, "get auth-handler failed:\nstdout=%s\nstderr=%s", handlersOut, handlersErr)
	assert.Empty(t, handlersErr, "get auth-handler must not emit broker-closed stderr noise on normal plugin exit")
}
