// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package initconfig

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestInspectConfigs(t *testing.T) {
	t.Parallel()

	t.Run("returns empty slice when no harness configs exist", func(t *testing.T) {
		t.Parallel()
		env := Env{
			WorkDir:    t.TempDir(),
			HomeDir:    t.TempDir(),
			ConfigHome: t.TempDir(),
			GOOS:       "darwin",
		}
		got := InspectConfigs(context.Background(), env, "scafctl")
		assert.Empty(t, got)
	})

	t.Run("inspects JSONC and OpenCode array commands across project and user scopes", func(t *testing.T) {
		t.Parallel()
		workDir := t.TempDir()
		homeDir := t.TempDir()
		configHome := filepath.Join(homeDir, ".config")

		require.NoError(t, os.MkdirAll(filepath.Join(workDir, ".vscode"), 0o700))
		vscodeCfg := `{
  // VS Code comment
  "servers": {
    "scafctl": {
      "type": "stdio",
      "command": "/opt/bin/scafctl",
      "args": ["mcp", "serve"],
    }
  }
}`
		require.NoError(t, os.WriteFile(filepath.Join(workDir, ".vscode", "mcp.json"), []byte(vscodeCfg), 0o600))

		opencodeCfg := `{
  "mcp": {
    "custom-key": {
      "type": "local",
      "command": ["scafctl", "mcp", "serve"],
      "enabled": true
    }
  }
}`
		require.NoError(t, os.WriteFile(filepath.Join(workDir, "opencode.jsonc"), []byte(opencodeCfg), 0o600))

		require.NoError(t, os.MkdirAll(filepath.Join(homeDir, ".gemini", "config"), 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(homeDir, ".gemini", "config", "mcp_config.json"), []byte(`{"mcpServers":{"other":{"command":"npx","args":["other"]}}}`), 0o600))

		require.NoError(t, os.WriteFile(filepath.Join(workDir, ".mcp.json"), []byte(`{invalid`), 0o600))

		env := Env{
			WorkDir:    workDir,
			HomeDir:    homeDir,
			ConfigHome: configHome,
			GOOS:       "linux",
		}
		got := InspectConfigs(context.Background(), env, "scafctl")
		require.Len(t, got, 4)

		byTarget := make(map[Target]ConfigInspection, len(got))
		for _, item := range got {
			byTarget[item.Target] = item
		}

		vs := byTarget[TargetVSCode]
		assert.True(t, vs.Found)
		assert.NoError(t, vs.ParseErr)
		assert.Equal(t, "scafctl", vs.ServerKey)
		assert.Equal(t, "/opt/bin/scafctl", vs.Command)
		assert.Equal(t, []string{"mcp", "serve"}, vs.Args)

		oc := byTarget[TargetOpenCode]
		assert.True(t, oc.Found)
		assert.NoError(t, oc.ParseErr)
		assert.Equal(t, "custom-key", oc.ServerKey)
		assert.Equal(t, "scafctl", oc.Command)
		assert.Equal(t, []string{"mcp", "serve"}, oc.Args)

		cl := byTarget[TargetClaude]
		assert.Error(t, cl.ParseErr)
		assert.False(t, cl.Found)

		agy := byTarget[TargetAGY]
		assert.NoError(t, agy.ParseErr)
		assert.False(t, agy.Found)
		assert.Equal(t, ScopeUser, agy.Scope)
	})

	t.Run("honors custom embedder binary name", func(t *testing.T) {
		t.Parallel()
		workDir := t.TempDir()
		homeDir := t.TempDir()

		require.NoError(t, os.MkdirAll(filepath.Join(workDir, ".cursor"), 0o700))
		cursorCfg := `{"mcpServers":{"mycli":{"command":"/usr/local/bin/mycli","args":["mcp","serve"]}}}`
		require.NoError(t, os.WriteFile(filepath.Join(workDir, ".cursor", "mcp.json"), []byte(cursorCfg), 0o600))

		got := InspectConfigs(context.Background(), Env{
			WorkDir: workDir,
			HomeDir: homeDir,
			GOOS:    "darwin",
		}, "mycli")

		require.Len(t, got, 1)
		assert.Equal(t, TargetCursor, got[0].Target)
		assert.True(t, got[0].Found)
		assert.Equal(t, "mycli", got[0].ServerKey)
		assert.Equal(t, "/usr/local/bin/mycli", got[0].Command)
	})

	t.Run("symlinked WorkDir and HomeDir do not emit false symlink errors for missing configs", func(t *testing.T) {
		t.Parallel()
		baseDir := t.TempDir()
		realWork := filepath.Join(baseDir, "real-work")
		realHome := filepath.Join(baseDir, "real-home")
		require.NoError(t, os.MkdirAll(filepath.Join(realWork, ".vscode"), 0o700))
		require.NoError(t, os.MkdirAll(realHome, 0o700))
		require.NoError(t, os.WriteFile(
			filepath.Join(realWork, ".vscode", "mcp.json"),
			[]byte(`{"servers":{"scafctl":{"command":"scafctl","args":["mcp","serve"]}}}`),
			0o600,
		))

		symWork := filepath.Join(baseDir, "sym-work")
		symHome := filepath.Join(baseDir, "sym-home")
		require.NoError(t, os.Symlink(realWork, symWork))
		require.NoError(t, os.Symlink(realHome, symHome))

		got := InspectConfigs(context.Background(), Env{
			WorkDir: symWork,
			HomeDir: symHome,
			GOOS:    "linux",
		}, "scafctl")

		require.Len(t, got, 1)
		assert.NoError(t, got[0].ParseErr)
		assert.True(t, got[0].Found)
	})

	t.Run("matches custom-keyed shell-wrapped MCP entries while ignoring unrelated shell scripts", func(t *testing.T) {
		t.Parallel()
		workDir := t.TempDir()
		homeDir := t.TempDir()

		require.NoError(t, os.MkdirAll(filepath.Join(workDir, ".vscode"), 0o700))
		vscodeCfg := `{
  "servers": {
    "mycli-dev": {
      "command": "sh",
      "args": ["-ce", "/opt/my\\ tools/mycli mcp serve"]
    },
    "empty-cmd": {
      "command": "sh",
      "args": ["-c", "\"\" /opt/mycli mcp serve"]
    },
    "empty-arg": {
      "command": "sh",
      "args": ["-c", "/opt/mycli mcp \"\" serve"]
    },
    "unterminated": {
      "command": "sh",
      "args": ["-c", "/opt/mycli mcp \"serve"]
    },
    "unrelated": {
      "command": "sh",
      "args": ["-c", "echo mcp serve"]
    }
  }
}`
		require.NoError(t, os.WriteFile(filepath.Join(workDir, ".vscode", "mcp.json"), []byte(vscodeCfg), 0o600))

		require.NoError(t, os.MkdirAll(filepath.Join(workDir, ".cursor"), 0o700))
		cursorCfg := `{"mcpServers":{"git-srv":{"command":"sh","args":["-c","uvx mcp-server-git --repository /work/mycli"]}}}`
		require.NoError(t, os.WriteFile(filepath.Join(workDir, ".cursor", "mcp.json"), []byte(cursorCfg), 0o600))

		require.NoError(t, os.WriteFile(
			filepath.Join(workDir, ".mcp.json"),
			[]byte(`{"mcpServers":{"ps-custom":{"command":"C:\\Windows\\System32\\PowerShell.exe","args":["-Command","& 'C:\\bin\\mycli.exe' mcp serve"]}}}`),
			0o600,
		))

		got := InspectConfigs(context.Background(), Env{
			WorkDir: workDir,
			HomeDir: homeDir,
			GOOS:    "linux",
		}, "mycli")

		require.Len(t, got, 3)
		byTarget := make(map[Target]ConfigInspection, len(got))
		for _, item := range got {
			byTarget[item.Target] = item
		}

		assert.True(t, byTarget[TargetVSCode].Found)
		assert.Equal(t, "mycli-dev", byTarget[TargetVSCode].ServerKey)
		assert.False(t, byTarget[TargetCursor].Found, "unrelated mcp-server-git referencing /work/mycli must not match")
		assert.True(t, byTarget[TargetClaude].Found)
		assert.Equal(t, "ps-custom", byTarget[TargetClaude].ServerKey)

		// Reject broken shell syntax cleanly across POSIX, PowerShell, and Cmd dialects
		_, _, okUntermPOSIX := ParseShellMCPServe(`/opt/mycli mcp "serve`, ShellDialectPOSIX, "mycli")
		assert.False(t, okUntermPOSIX)
		_, _, okUntermPS := ParseShellMCPServe(`/opt/mycli mcp 'serve`, ShellDialectPowerShell, "mycli")
		assert.False(t, okUntermPS)
		_, _, okEmptyCmd := ParseShellMCPServe(`"" /opt/mycli mcp serve`, ShellDialectPOSIX, "mycli")
		assert.False(t, okEmptyCmd)
		_, _, okEmptyArg := ParseShellMCPServe(`/opt/mycli mcp "" serve`, ShellDialectPOSIX, "mycli")
		assert.False(t, okEmptyArg)
		_, _, okWrongCase := ParseShellMCPServe(`/opt/mycli MCP SERVE`, ShellDialectPOSIX, "mycli")
		assert.False(t, okWrongCase, "Cobra command names 'mcp serve' are case-sensitive")
		_, isComplexCmd, okCmd := ParseShellMCPServe(`set PATH=C:\first;C:\tools& mycli mcp serve`, ShellDialectCmd, "mycli")
		assert.True(t, okCmd)
		assert.True(t, isComplexCmd)
	})
}
