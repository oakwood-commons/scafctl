// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package initconfig

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestInitConfig_SubcommandMountedCommandPrefix(t *testing.T) {
	t.Parallel()

	workDir := t.TempDir()
	ctx := settings.IntoContext(context.Background(), &settings.Run{
		BinaryName:    "acme",
		CommandPrefix: []string{"platform"},
	})

	res, err := Run(ctx, Options{
		Targets: []string{"vscode", "opencode"},
		Scope:   "project",
		Env:     Env{WorkDir: workDir, HomeDir: t.TempDir(), GOOS: "linux"},
	})
	require.NoError(t, err)
	require.Len(t, res.Files, 4)

	vsBytes, err := os.ReadFile(filepath.Join(workDir, ".vscode", "mcp.json"))
	require.NoError(t, err)
	var vsDoc map[string]any
	require.NoError(t, json.Unmarshal(vsBytes, &vsDoc))
	servers := vsDoc["servers"].(map[string]any)
	acmeSrv := servers["acme"].(map[string]any)
	assert.Equal(t, "acme", acmeSrv["command"])
	assert.Equal(t, []any{"platform", "mcp", "serve"}, acmeSrv["args"])

	ocBytes, err := os.ReadFile(filepath.Join(workDir, "opencode.jsonc"))
	require.NoError(t, err)
	var ocDoc map[string]any
	require.NoError(t, json.Unmarshal(ocBytes, &ocDoc))
	mcpMap := ocDoc["mcp"].(map[string]any)
	acmeOC := mcpMap["acme"].(map[string]any)
	assert.Equal(t, []any{"acme", "platform", "mcp", "serve"}, acmeOC["command"])

	skillBytes, err := os.ReadFile(filepath.Join(workDir, ".github", "skills", "acme", "SKILL.md"))
	require.NoError(t, err)
	assert.Contains(t, string(skillBytes), "acme platform")

	// RenderPrint also reflects CommandPrefix.
	printed, err := RenderPrint(ctx, Options{Targets: []string{"claude"}})
	require.NoError(t, err)
	assert.Equal(t, "acme", printed.ServerKey)
	assert.Contains(t, printed.ConfigJSON, `"platform"`)
	assert.Contains(t, printed.Skill, "acme platform")
}
