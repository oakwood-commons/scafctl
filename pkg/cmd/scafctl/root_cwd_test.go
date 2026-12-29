// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package scafctl

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/doctor"
	"github.com/oakwood-commons/scafctl/pkg/paths"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func evalPathForTest(t *testing.T, p string) string {
	t.Helper()
	resolved, err := filepath.EvalSymlinks(p)
	if err == nil {
		return resolved
	}
	return filepath.Clean(p)
}

func setupIsolatedCwdEnv(t *testing.T) {
	t.Helper()
	origApp := paths.AppName()
	t.Cleanup(func() {
		paths.SetAppName(origApp)
	})
	root := t.TempDir()
	for _, dir := range []string{"xdg-config", "xdg-data", "xdg-cache", "xdg-state"} {
		require.NoError(t, os.MkdirAll(filepath.Join(root, dir), 0o700))
	}
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, "xdg-config"))
	t.Setenv("XDG_DATA_HOME", filepath.Join(root, "xdg-data"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(root, "xdg-cache"))
	t.Setenv("XDG_STATE_HOME", filepath.Join(root, "xdg-state"))
	t.Setenv("SCAFCTL_SECRET_KEY", "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=")
	t.Setenv("SCAFCTL_REQUIRE_SECURE_KEYRING", "false")
	t.Setenv("MYCLI_LOG_PATH", "")
	t.Setenv("SCAFCTL_LOG_PATH", "")
}

func TestResolveRelativeToCwd(t *testing.T) {
	t.Parallel()

	absCwd := filepath.Join(string(filepath.Separator), "workspace", "track")
	absExplicit := filepath.Join(string(filepath.Separator), "etc", "scafctl", "config.yaml")

	tests := []struct {
		name   string
		absCwd string
		input  string
		want   string
	}{
		{
			name:   "empty cwd returns input unchanged",
			absCwd: "",
			input:  "minimal-config.yaml",
			want:   "minimal-config.yaml",
		},
		{
			name:   "empty input stays empty",
			absCwd: absCwd,
			input:  "",
			want:   "",
		},
		{
			name:   "simple relative file joins with cwd",
			absCwd: absCwd,
			input:  "minimal-config.yaml",
			want:   filepath.Join(absCwd, "minimal-config.yaml"),
		},
		{
			name:   "nested relative path joins with cwd",
			absCwd: absCwd,
			input:  filepath.Join("nested", "app.log"),
			want:   filepath.Join(absCwd, "nested", "app.log"),
		},
		{
			name:   "parent-relative path resolves from cwd",
			absCwd: absCwd,
			input:  filepath.Join("..", "shared.yaml"),
			want:   filepath.Join(filepath.Dir(absCwd), "shared.yaml"),
		},
		{
			name:   "absolute unix path is preserved",
			absCwd: absCwd,
			input:  absExplicit,
			want:   absExplicit,
		},
		{
			name:   "windows drive prefix is preserved",
			absCwd: absCwd,
			input:  `C:\cfg\config.yaml`,
			want:   `C:\cfg\config.yaml`,
		},
		{
			name:   "leading backslash root path is preserved",
			absCwd: absCwd,
			input:  `\server\share\config.yaml`,
			want:   `\server\share\config.yaml`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, resolveRelativeToCwd(tc.absCwd, tc.input))
		})
	}
}

func TestRoot_CwdResolvesRelativeConfigAndLogPaths(t *testing.T) {
	setupIsolatedCwdEnv(t)

	workspace := t.TempDir()
	opsConfigDir := filepath.Join(workspace, "operations", "config")
	secDir := filepath.Join(workspace, "core", "security-hardening")
	require.NoError(t, os.MkdirAll(opsConfigDir, 0o755))
	require.NoError(t, os.MkdirAll(secDir, 0o755))

	minimalCfg := "version: 1\nsettings:\n  defaultCatalog: local-track\ncatalogs:\n  - name: local-track\n    type: filesystem\n    path: ./catalog\n"
	require.NoError(t, os.WriteFile(filepath.Join(opsConfigDir, "minimal-config.yaml"), []byte(minimalCfg), 0o600))

	prodCfg := "version: 1\nsettings:\n  defaultCatalog: hardened-track\ncatalogs:\n  - name: hardened-track\n    type: filesystem\n    path: ./catalog\n"
	require.NoError(t, os.WriteFile(filepath.Join(secDir, "production-config.yaml"), []byte(prodCfg), 0o600))

	t.Chdir(workspace)

	t.Run("default binary -C resolves relative --config for config view", func(t *testing.T) {
		ioStreams, outBuf, errBuf := terminal.NewTestIOStreams()
		cmd, cleanup := Root(&RootOptions{
			IOStreams: ioStreams,
			ExitFunc:  func(code int) { t.Fatalf("unexpected exit %d: %s", code, errBuf.String()) },
		})
		defer cleanup()

		cmd.SetArgs([]string{"-C", filepath.Join("operations", "config"), "config", "view", "--config", "minimal-config.yaml", "-o", "json"})
		require.NoError(t, cmd.Execute(), "stderr: %s", errBuf.String())

		var parsed map[string]any
		require.NoError(t, json.Unmarshal(outBuf.Bytes(), &parsed))
		settingsMap, ok := parsed["settings"].(map[string]any)
		require.True(t, ok, "expected settings object in config view output: %s", outBuf.String())
		assert.Equal(t, "local-track", settingsMap["defaultCatalog"])
	})

	t.Run("custom binary mycli resolves relative --config for config get, validate, init, and mounted doctor", func(t *testing.T) {
		ioStreams, outBuf, errBuf := terminal.NewTestIOStreams()
		cmd, cleanup := Root(&RootOptions{
			BinaryName: "mycli",
			IOStreams:  ioStreams,
			ExitFunc:   func(code int) { t.Fatalf("unexpected exit %d: %s", code, errBuf.String()) },
		})
		defer cleanup()

		cmd.SetArgs([]string{"-C", filepath.Join("operations", "config"), "config", "get", "settings.defaultCatalog", "--config", "minimal-config.yaml"})
		require.NoError(t, cmd.Execute(), "stderr: %s", errBuf.String())
		assert.Contains(t, outBuf.String(), "local-track")

		// config validate positional relative path resolves under -C.
		valStreams, valOut, valErr := terminal.NewTestIOStreams()
		valCmd, valCleanup := Root(&RootOptions{
			BinaryName: "mycli",
			IOStreams:  valStreams,
			ExitFunc:   func(code int) { t.Fatalf("unexpected exit %d: %s", code, valErr.String()) },
		})
		defer valCleanup()
		valCmd.SetArgs([]string{"-C", filepath.Join("operations", "config"), "config", "validate", "minimal-config.yaml", "-o", "json"})
		require.NoError(t, valCmd.Execute(), "stderr: %s", valErr.String())

		var valResult struct {
			File           string `json:"file"`
			Valid          bool   `json:"valid"`
			DefaultCatalog string `json:"defaultCatalog"`
		}
		require.NoError(t, json.Unmarshal(valOut.Bytes(), &valResult))
		assert.True(t, valResult.Valid)
		assert.Equal(t, "local-track", valResult.DefaultCatalog)
		assert.Equal(t, evalPathForTest(t, filepath.Join(opsConfigDir, "minimal-config.yaml")), evalPathForTest(t, valResult.File))

		// config init --output-file relative path writes inside -C, not caller CWD.
		initStreams, _, initErr := terminal.NewTestIOStreams()
		initCmd, initCleanup := Root(&RootOptions{
			BinaryName: "mycli",
			IOStreams:  initStreams,
			ExitFunc:   func(code int) { t.Fatalf("unexpected exit %d: %s", code, initErr.String()) },
		})
		defer initCleanup()
		initCmd.SetArgs([]string{"-C", filepath.Join("operations", "config"), "config", "init", "--output-file", "generated.yaml"})
		require.NoError(t, initCmd.Execute(), "stderr: %s", initErr.String())
		assert.FileExists(t, filepath.Join(opsConfigDir, "generated.yaml"))
		assert.NoFileExists(t, filepath.Join(workspace, "generated.yaml"))

		// Mounted subtree doctor --category config --config resolves inside -C.
		docStreams, docOut, docErr := terminal.NewTestIOStreams()
		platformCmd, docCleanup := Root(&RootOptions{
			BinaryName: "acme",
			Use:        "platform",
			IOStreams:  docStreams,
			ExitFunc:   func(code int) { t.Fatalf("unexpected exit %d: %s", code, docErr.String()) },
		})
		defer docCleanup()
		parentCmd := &cobra.Command{Use: "acme", SilenceErrors: true, SilenceUsage: true}
		parentCmd.AddCommand(platformCmd)
		parentCmd.SetOut(docStreams.Out)
		parentCmd.SetErr(docStreams.ErrOut)
		parentCmd.SetArgs([]string{"platform", "-C", filepath.Join("core", "security-hardening"), "--config", "production-config.yaml", "doctor", "--offline", "--category", "config", "-o", "json"})
		require.NoError(t, parentCmd.Execute(), "stderr: %s", docErr.String())

		var checks []doctor.CheckResult
		require.NoError(t, json.Unmarshal(docOut.Bytes(), &checks))
		var foundConfigCheck bool
		for _, chk := range checks {
			if chk.Category == doctor.CategoryConfig && chk.Check == "config file" {
				foundConfigCheck = true
				assert.Equal(t, doctor.StatusPass, chk.Status)
				gotPath := strings.TrimPrefix(chk.Message, "valid configuration loaded from ")
				assert.Equal(t, evalPathForTest(t, filepath.Join(secDir, "production-config.yaml")), evalPathForTest(t, gotPath))
			}
		}
		assert.True(t, foundConfigCheck, "expected config file diagnostic check in doctor output")
	})

	t.Run("RootOptions.ConfigPath re-resolves cleanly across repeated Execute calls", func(t *testing.T) {
		require.NoError(t, os.WriteFile(filepath.Join(opsConfigDir, "shared.yaml"), []byte("settings:\n  defaultCatalog: ops-shared\n"), 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(secDir, "shared.yaml"), []byte("settings:\n  defaultCatalog: sec-shared\n"), 0o600))

		var outBuf, errBuf bytes.Buffer
		streams := terminal.NewIOStreams(io.NopCloser(bytes.NewReader(nil)), &outBuf, &errBuf, false)
		cmd, cleanup := Root(&RootOptions{
			BinaryName: "mycli",
			IOStreams:  streams,
			ConfigPath: "shared.yaml",
			ExitFunc:   func(code int) { t.Fatalf("unexpected exit %d: %s", code, errBuf.String()) },
		})
		defer cleanup()

		cmd.SetArgs([]string{"-C", filepath.Join("operations", "config"), "config", "get", "settings.defaultCatalog"})
		require.NoError(t, cmd.Execute())
		assert.Contains(t, outBuf.String(), "ops-shared")

		outBuf.Reset()
		cmd.SetArgs([]string{"-C", filepath.Join("core", "security-hardening"), "config", "get", "settings.defaultCatalog"})
		require.NoError(t, cmd.Execute())
		assert.Contains(t, outBuf.String(), "sec-shared")

		// An explicit absolute --config that happens to equal the previously resolved
		// relative path must stay pinned to that absolute path under a different -C.
		explicitStreams, explicitOut, explicitErr := terminal.NewTestIOStreams()
		explicitCmd, explicitCleanup := Root(&RootOptions{
			BinaryName: "mycli",
			IOStreams:  explicitStreams,
			ExitFunc:   func(code int) { t.Fatalf("unexpected exit %d: %s", code, explicitErr.String()) },
		})
		defer explicitCleanup()

		explicitCmd.SetArgs([]string{"-C", filepath.Join("operations", "config"), "--config", "shared.yaml", "config", "get", "settings.defaultCatalog"})
		require.NoError(t, explicitCmd.Execute(), "stderr: %s", explicitErr.String())
		assert.Contains(t, explicitOut.String(), "ops-shared")

		explicitOut.Reset()
		absOpsShared := filepath.Join(opsConfigDir, "shared.yaml")
		explicitCmd.SetArgs([]string{"-C", filepath.Join("core", "security-hardening"), "--config", absOpsShared, "config", "get", "settings.defaultCatalog"})
		require.NoError(t, explicitCmd.Execute(), "stderr: %s", explicitErr.String())
		assert.Contains(t, explicitOut.String(), "ops-shared")
		assert.NotContains(t, explicitOut.String(), "sec-shared")
	})

	t.Run("relative --log-file and env LOG_PATH resolve against -C while absolute paths stay unchanged", func(t *testing.T) {
		logSandbox, err := os.MkdirTemp("", "scafctl-cwd-log-*")
		require.NoError(t, err)
		t.Cleanup(func() {
			_ = os.RemoveAll(logSandbox)
		})

		subDir := filepath.Join(logSandbox, "sub")
		require.NoError(t, os.MkdirAll(subDir, 0o755))

		ioStreams, _, errBuf := terminal.NewTestIOStreams()
		cmd, cleanup := Root(&RootOptions{
			BinaryName: "mycli",
			IOStreams:  ioStreams,
			ExitFunc:   func(code int) { t.Fatalf("unexpected exit %d: %s", code, errBuf.String()) },
		})
		defer cleanup()

		cmd.SetArgs([]string{"-C", subDir, "--log-file", "flag.log", "--log-level", "info", "version", "--offline"})
		require.NoError(t, cmd.Execute(), "stderr: %s", errBuf.String())
		assert.FileExists(t, filepath.Join(subDir, "flag.log"))
		assert.NoFileExists(t, filepath.Join(workspace, "flag.log"))

		t.Setenv("MYCLI_LOG_PATH", "env.log")
		ioStreams2, _, errBuf2 := terminal.NewTestIOStreams()
		cmd2, cleanup2 := Root(&RootOptions{
			BinaryName: "mycli",
			IOStreams:  ioStreams2,
			ExitFunc:   func(code int) { t.Fatalf("unexpected exit %d: %s", code, errBuf2.String()) },
		})
		defer cleanup2()
		cmd2.SetArgs([]string{"-C", subDir, "--log-level", "info", "version", "--offline"})
		require.NoError(t, cmd2.Execute(), "stderr: %s", errBuf2.String())
		assert.FileExists(t, filepath.Join(subDir, "env.log"))
		assert.NoFileExists(t, filepath.Join(workspace, "env.log"))

		absLog := filepath.Join(logSandbox, "abs.log")
		ioStreams3, _, errBuf3 := terminal.NewTestIOStreams()
		cmd3, cleanup3 := Root(&RootOptions{
			BinaryName: "mycli",
			IOStreams:  ioStreams3,
			ExitFunc:   func(code int) { t.Fatalf("unexpected exit %d: %s", code, errBuf3.String()) },
		})
		defer cleanup3()
		cmd3.SetArgs([]string{"-C", subDir, "--log-file", absLog, "--log-level", "info", "version", "--offline"})
		require.NoError(t, cmd3.Execute(), "stderr: %s", errBuf3.String())
		assert.FileExists(t, absLog)
		assert.NoFileExists(t, filepath.Join(subDir, "abs.log"))

		ioStreams4, _, errBuf4 := terminal.NewTestIOStreams()
		cmd4, cleanup4 := Root(&RootOptions{
			BinaryName: "mycli",
			IOStreams:  ioStreams4,
			ExitFunc:   func(code int) { t.Fatalf("unexpected exit %d: %s", code, errBuf4.String()) },
		})
		defer cleanup4()
		cmd4.SetArgs([]string{"-C", subDir, "mcp", "serve", "--info", "--log-file", "mcp-subcmd.log", "--log-level", "info"})
		require.NoError(t, cmd4.Execute(), "stderr: %s", errBuf4.String())
		assert.FileExists(t, filepath.Join(subDir, "mcp-subcmd.log"))
		assert.NoFileExists(t, filepath.Join(workspace, "mcp-subcmd.log"))

		// Reusing a Root where --log-file was previously set must still honor
		// the active subcommand's changed --log-file flag.
		reusedStreams, _, reusedErr := terminal.NewTestIOStreams()
		reusedCmd, reusedCleanup := Root(&RootOptions{
			BinaryName: "mycli",
			IOStreams:  reusedStreams,
			ExitFunc:   func(code int) { t.Fatalf("unexpected exit %d: %s", code, reusedErr.String()) },
		})
		defer reusedCleanup()

		reusedCmd.SetArgs([]string{"version", "--offline", "--log-level", "info", "--log-file", "first.log"})
		require.NoError(t, reusedCmd.Execute(), "stderr: %s", reusedErr.String())
		assert.FileExists(t, filepath.Join(workspace, "first.log"))

		reusedCmd.SetArgs([]string{"-C", subDir, "mcp", "serve", "--info", "--log-level", "info", "--log-file", "second.log"})
		require.NoError(t, reusedCmd.Execute(), "stderr: %s", reusedErr.String())
		assert.FileExists(t, filepath.Join(subDir, "second.log"))
		assert.NoFileExists(t, filepath.Join(subDir, "first.log"))
		assert.NoFileExists(t, filepath.Join(workspace, "second.log"))
	})
}

func TestRoot_CwdLeavesDefaultXDGConfigDiscoveryUnchanged(t *testing.T) {
	setupIsolatedCwdEnv(t)

	xdgConfigFile := filepath.Join(paths.ConfigHome(), "mycli", paths.ConfigFileName)
	require.NoError(t, os.MkdirAll(filepath.Dir(xdgConfigFile), 0o700))
	require.NoError(t, os.WriteFile(xdgConfigFile, []byte("version: 1\nsettings:\n  defaultCatalog: xdg-home\ncatalogs:\n  - name: xdg-home\n    type: filesystem\n    path: ./xdg-cat\n"), 0o600))

	subDir := filepath.Join(t.TempDir(), "track")
	require.NoError(t, os.MkdirAll(subDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(subDir, "config.yaml"), []byte("version: 1\nsettings:\n  defaultCatalog: decoy-cwd\n"), 0o600))

	ioStreams, outBuf, errBuf := terminal.NewTestIOStreams()
	cmd, cleanup := Root(&RootOptions{
		BinaryName: "mycli",
		IOStreams:  ioStreams,
		ExitFunc:   func(code int) { t.Fatalf("unexpected exit %d: %s", code, errBuf.String()) },
	})
	defer cleanup()

	cmd.SetArgs([]string{"-C", subDir, "config", "get", "settings.defaultCatalog"})
	require.NoError(t, cmd.Execute(), "stderr: %s", errBuf.String())
	assert.Contains(t, outBuf.String(), "xdg-home")
	assert.NotContains(t, outBuf.String(), "decoy-cwd")

	docStreams, docOut, docErr := terminal.NewTestIOStreams()
	docCmd, docCleanup := Root(&RootOptions{
		BinaryName: "mycli",
		IOStreams:  docStreams,
		ExitFunc:   func(code int) { t.Fatalf("unexpected exit %d: %s", code, docErr.String()) },
	})
	defer docCleanup()
	docCmd.SetArgs([]string{"-C", subDir, "doctor", "--offline", "--category", "config", "-o", "json"})
	require.NoError(t, docCmd.Execute(), "stderr: %s", docErr.String())

	var checks []doctor.CheckResult
	require.NoError(t, json.Unmarshal(docOut.Bytes(), &checks))
	var found bool
	for _, chk := range checks {
		if chk.Category == doctor.CategoryConfig && chk.Check == "config file" {
			found = true
			assert.Equal(t, doctor.StatusPass, chk.Status)
			gotPath := strings.TrimPrefix(chk.Message, "valid configuration loaded from ")
			assert.Equal(t, evalPathForTest(t, xdgConfigFile), evalPathForTest(t, gotPath))
			assert.NotContains(t, chk.Message, filepath.Join(subDir, "config.yaml"))
		}
	}
	assert.True(t, found, "expected config file diagnostic check in doctor output")
}

func TestRoot_InvalidCwdExitsCleanlyBeforeConfigLoad(t *testing.T) {
	setupIsolatedCwdEnv(t)

	fileAsDir := filepath.Join(t.TempDir(), "not-a-dir.txt")
	require.NoError(t, os.WriteFile(fileAsDir, []byte("hello"), 0o600))

	tests := []struct {
		name       string
		cwdArg     string
		wantSubstr string
	}{
		{
			name:       "nonexistent directory",
			cwdArg:     filepath.Join(t.TempDir(), "does-not-exist"),
			wantSubstr: "does not exist",
		},
		{
			name:       "regular file passed to cwd",
			cwdArg:     fileAsDir,
			wantSubstr: "is not a directory",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ioStreams, _, errBuf := terminal.NewTestIOStreams()
			exitCode := 0
			cmd, cleanup := Root(&RootOptions{
				BinaryName: "mycli",
				IOStreams:  ioStreams,
				ExitFunc: func(code int) {
					exitCode = code
				},
			})
			defer cleanup()

			cmd.SetArgs([]string{"-C", tc.cwdArg, "--config", "minimal-config.yaml", "config", "view"})
			_ = cmd.Execute()

			assert.Equal(t, 1, exitCode)
			errText := errBuf.String()
			assert.Contains(t, errText, "--cwd:")
			assert.Contains(t, errText, tc.wantSubstr)
			assert.NotContains(t, strings.ToLower(errText), "failed to load config")
		})
	}
}
