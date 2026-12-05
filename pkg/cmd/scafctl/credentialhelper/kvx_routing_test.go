// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package credentialhelper

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCommandInstallAndUninstall_KvxOutputFlagsParity(t *testing.T) {
	t.Parallel()

	binDir := t.TempDir()
	cliParams := &settings.Run{BinaryName: "mycli", NoColor: true}

	// Install with -o json
	var installOut, installErr bytes.Buffer
	installStreams := terminal.NewIOStreams(nil, &installOut, &installErr, false)
	installCtx := settings.IntoContext(context.Background(), cliParams)
	installCtx = writer.WithWriter(installCtx, writer.New(installStreams, cliParams))

	installCmd := commandInstall(installStreams, "mycli")
	installCmd.SetContext(installCtx)
	installCmd.SetArgs([]string{"--bin-dir", binDir, "-o", "json"})
	require.NoError(t, installCmd.Execute())

	var inst InstallOutput
	require.NoError(t, json.Unmarshal(installOut.Bytes(), &inst), "install -o json must emit valid JSON: %s", installOut.String())
	assert.NotEmpty(t, inst.Method)
	assert.Contains(t, inst.HelperPath, "docker-credential-mycli")

	// Uninstall with -e expression
	var uninstOut, uninstErr bytes.Buffer
	uninstStreams := terminal.NewIOStreams(nil, &uninstOut, &uninstErr, false)
	uninstCtx := settings.IntoContext(context.Background(), cliParams)
	uninstCtx = writer.WithWriter(uninstCtx, writer.New(uninstStreams, cliParams))

	uninstCmd := commandUninstall(uninstStreams, "mycli")
	uninstCmd.SetContext(uninstCtx)
	uninstCmd.SetArgs([]string{"--bin-dir", binDir, "-e", "_.removed"})
	require.NoError(t, uninstCmd.Execute())
	assert.Equal(t, "true\n", uninstOut.String())
}
