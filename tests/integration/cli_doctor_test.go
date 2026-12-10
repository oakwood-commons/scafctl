// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package integration

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/oakwood-commons/scafctl/pkg/cmd/scafctl"
	"github.com/oakwood-commons/scafctl/pkg/doctor"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/secrets"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// runDoctorInDir runs the compiled scafctl binary in dir with env entries
// replacing any inherited os.Environ() keys (Go's syscall.Getenv keeps the
// first duplicate key in cmd.Env, and paths_darwin.go sets XDG_* in init).
func runDoctorInDir(t *testing.T, dir string, env map[string]string, args ...string) (stdout, stderr string, exitCode int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, binaryPath, args...)
	cmd.Dir = dir

	base := os.Environ()
	filtered := make([]string, 0, len(base))
	for _, kv := range base {
		key := kv
		if i := strings.IndexByte(kv, '='); i >= 0 {
			key = kv[:i]
		}
		if _, overridden := env[key]; overridden {
			continue
		}
		filtered = append(filtered, kv)
	}
	for k, v := range env {
		filtered = append(filtered, k+"="+v)
	}
	cmd.Env = filtered

	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf

	if err := cmd.Run(); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			exitCode = exitErr.ExitCode()
		} else {
			exitCode = -1
		}
	}
	return outBuf.String(), errBuf.String(), exitCode
}

func isolatedDoctorEnv(t *testing.T) map[string]string {
	t.Helper()
	env := isolatedCatalogEnv(t)
	fakeHome := t.TempDir()
	env["HOME"] = fakeHome
	env["USERPROFILE"] = fakeHome
	env["APPDATA"] = filepath.Join(fakeHome, "AppData", "Roaming")
	env["LOCALAPPDATA"] = filepath.Join(fakeHome, "AppData", "Local")
	env["XDG_CONFIG_DIRS"] = ""
	env["SCAFCTL_REQUIRE_SECURE_KEYRING"] = "false"
	env["SCAFCTL_SECRETS_DIR"] = ""
	env["GOOGLE_APPLICATION_CREDENTIALS"] = ""
	env["GOOGLE_EXTERNAL_ACCOUNT"] = ""
	env["AZURE_CLIENT_ID"] = ""
	env["AZURE_TENANT_ID"] = ""
	env["AZURE_CLIENT_SECRET"] = ""
	env["AZURE_FEDERATED_TOKEN_FILE"] = ""
	env["GITHUB_TOKEN"] = ""
	env["GH_TOKEN"] = ""
	env["HTTP_PROXY"] = ""
	env["http_proxy"] = ""
	env["HTTPS_PROXY"] = ""
	env["https_proxy"] = ""
	env["NO_PROXY"] = ""
	env["no_proxy"] = ""
	env["SSL_CERT_FILE"] = ""
	env["SSL_CERT_DIR"] = ""

	rawKey := make([]byte, 32)
	for i := range rawKey {
		rawKey[i] = byte(i + 1)
	}
	env["SCAFCTL_SECRET_KEY"] = base64.StdEncoding.EncodeToString(rawKey)
	return env
}

func TestIntegration_CLIDoctor(t *testing.T) {
	t.Parallel()

	t.Run("--offline emits structured JSON across all built-in categories", func(t *testing.T) {
		t.Parallel()
		env := isolatedDoctorEnv(t)
		workDir := t.TempDir()

		stdout, stderr, exitCode := runDoctorInDir(t, workDir, env, "doctor", "--offline", "-o", "json")
		require.Equal(t, 0, exitCode, "stderr: %s", stderr)

		var rows []doctor.CheckResult
		require.NoError(t, json.Unmarshal([]byte(stdout), &rows))
		require.NotEmpty(t, rows)

		seenCats := make(map[string]bool)
		for _, r := range rows {
			seenCats[r.Category] = true
			assert.NotEqual(t, "clock skew", r.Check, "--offline must skip clock skew")
		}
		for _, wantCat := range doctor.BuiltinCategories() {
			assert.True(t, seenCats[wantCat], "expected category %q in doctor output", wantCat)
		}
	})

	t.Run("human output surfaces stale MCP remediation and --strict exits 2 on warnings", func(t *testing.T) {
		t.Parallel()
		env := isolatedDoctorEnv(t)
		workDir := t.TempDir()

		require.NoError(t, os.MkdirAll(filepath.Join(workDir, ".vscode"), 0o700))
		staleMCP := `{"servers":{"scafctl":{"type":"stdio","command":"/nonexistent/opt/scafctl","args":["mcp","serve"]}}}`
		require.NoError(t, os.WriteFile(filepath.Join(workDir, ".vscode", "mcp.json"), []byte(staleMCP), 0o600))

		stdout, stderr, exitCode := runDoctorInDir(t, workDir, env, "doctor", "--offline", "--category", "mcp")
		require.Equal(t, 0, exitCode, "stderr: %s", stderr)
		assert.Empty(t, stderr, "default checklist should write solely to stdout")
		assert.Contains(t, stdout, "mcp\n")
		assert.Contains(t, stdout, "  ! vscode (project)")
		assert.Contains(t, stdout, "-> scafctl mcp init --target vscode --scope project")
		assert.NotContains(t, stdout, "│")
		assert.NotContains(t, stdout, "Remediation:\n")
		assert.NotContains(t, stdout, "[warn]")
		assert.NotContains(t, stdout, "💡")
		assert.NotContains(t, stdout, " i ")

		// Explicit -o table keeps bordered table + bottom Remediation footer
		tableOut, tableErr, tableCode := runDoctorInDir(t, workDir, env, "doctor", "--offline", "--category", "mcp", "-o", "table")
		require.Equal(t, 0, tableCode, "stderr: %s", tableErr)
		tableCombined := tableOut + tableErr
		assert.Contains(t, tableCombined, "-- mcp")
		assert.Contains(t, tableCombined, "Remediation:")
		assert.Contains(t, tableCombined, "  mcp / vscode (project) (warn)")
		assert.Contains(t, tableCombined, "     -> scafctl mcp init --target vscode --scope project")
		assert.NotContains(t, tableCombined, "[warn]")

		// --problems shows only the warning row in JSON and exits 0 without --strict
		probOut, probErr, probCode := runDoctorInDir(t, workDir, env, "doctor", "--offline", "--category", "mcp", "--problems", "-o", "json")
		require.Equal(t, 0, probCode, "stderr: %s", probErr)
		var probRows []doctor.CheckResult
		require.NoError(t, json.Unmarshal([]byte(probOut), &probRows))
		require.Len(t, probRows, 1)
		assert.Equal(t, doctor.StatusWarn, probRows[0].Status)
		assert.Equal(t, "vscode (project)", probRows[0].Check)

		// --strict turns warnings into exitcode.ValidationFailed (2)
		_, _, strictCode := runDoctorInDir(t, workDir, env, "doctor", "--offline", "--category", "mcp", "--strict")
		assert.Equal(t, exitcode.ValidationFailed, strictCode)
	})

	t.Run("diagnose alias, multi-category --category, workspaceFolder, and sh -c MCP entries pass end to end", func(t *testing.T) {
		t.Parallel()
		env := isolatedDoctorEnv(t)
		workDir := t.TempDir()

		// Symlink compiled scafctl binary into workDir/dist/scafctl so ${workspaceFolder}/dist/scafctl resolves to binaryPath.
		require.NoError(t, os.MkdirAll(filepath.Join(workDir, "dist"), 0o700))
		require.NoError(t, os.Symlink(binaryPath, filepath.Join(workDir, "dist", "scafctl")))

		require.NoError(t, os.MkdirAll(filepath.Join(workDir, ".vscode"), 0o700))
		vscodeMCP := `{"servers":{"scafctl":{"type":"stdio","command":"${workspaceFolder}/dist/scafctl","args":["mcp","serve"]}}}`
		require.NoError(t, os.WriteFile(filepath.Join(workDir, ".vscode", "mcp.json"), []byte(vscodeMCP), 0o600))

		require.NoError(t, os.MkdirAll(filepath.Join(workDir, ".cursor"), 0o700))
		cursorMCP := `{"mcpServers":{"scafctl":{"command":"sh","args":["-c","'${workspaceFolder}/dist/scafctl' mcp serve"]}}}`
		require.NoError(t, os.WriteFile(filepath.Join(workDir, ".cursor", "mcp.json"), []byte(cursorMCP), 0o600))

		stdout, stderr, exitCode := runDoctorInDir(t, workDir, env, "diagnose", "--offline", "--category", "cli,mcp", "-o", "json")
		require.Equal(t, 0, exitCode, "stderr: %s", stderr)

		var rows []doctor.CheckResult
		require.NoError(t, json.Unmarshal([]byte(stdout), &rows))
		var sawCLI, sawVSCode, sawCursor bool
		for _, r := range rows {
			if r.Category == doctor.CategoryCLI {
				sawCLI = true
			}
			if r.Category == doctor.CategoryMCP && r.Check == "vscode (project)" {
				sawVSCode = true
				assert.Equal(t, doctor.StatusPass, r.Status, "vscode message: %s", r.Message)
			}
			if r.Category == doctor.CategoryMCP && r.Check == "cursor (project)" {
				sawCursor = true
				assert.Equal(t, doctor.StatusPass, r.Status, "cursor message: %s", r.Message)
			}
		}
		assert.True(t, sawCLI)
		assert.True(t, sawVSCode)
		assert.True(t, sawCursor)
	})

	t.Run("broken config.yaml exits ValidationFailed with config validate remediation and warns on unknown keys", func(t *testing.T) {
		t.Parallel()
		env := isolatedDoctorEnv(t)
		workDir := t.TempDir()

		badCfg := filepath.Join(env["XDG_CONFIG_HOME"], "scafctl", "config.yaml")
		require.NoError(t, os.WriteFile(badCfg, []byte("catalogs:\n  - name: bad\n    type: invalid-type\n"), 0o600))

		stdout, _, exitCode := runDoctorInDir(t, workDir, env, "doctor", "--offline", "--category", "config", "-o", "json")
		assert.Equal(t, exitcode.ValidationFailed, exitCode)

		var rows []doctor.CheckResult
		require.NoError(t, json.Unmarshal([]byte(stdout), &rows))
		require.NotEmpty(t, rows)
		assert.Equal(t, doctor.StatusFail, rows[0].Status)
		assert.Equal(t, "scafctl config validate", rows[0].Remediation)

		// Unrecognized config key produces StatusWarn (and exits 2 under --strict)
		require.NoError(t, os.WriteFile(badCfg, []byte("unknownTopLevelKey: true\n"), 0o600))
		warnOut, _, warnExit := runDoctorInDir(t, workDir, env, "doctor", "--offline", "--category", "config", "-o", "json")
		assert.Equal(t, 0, warnExit)
		var warnRows []doctor.CheckResult
		require.NoError(t, json.Unmarshal([]byte(warnOut), &warnRows))
		require.NotEmpty(t, warnRows)
		assert.Equal(t, doctor.StatusWarn, warnRows[0].Status)
		assert.Contains(t, warnRows[0].Message, "unrecognized keys")
	})

	t.Run("CEL --where filter and --help work cleanly", func(t *testing.T) {
		t.Parallel()
		env := isolatedDoctorEnv(t)
		workDir := t.TempDir()

		helpOut, stderr, helpCode := runDoctorInDir(t, workDir, env, "doctor", "--help")
		require.Equal(t, 0, helpCode, "stderr: %s", stderr)
		assert.Contains(t, helpOut, "--offline")
		assert.Contains(t, helpOut, "--category")
		assert.Contains(t, helpOut, "--strict")
		assert.Contains(t, helpOut, "--problems")

		// --problems with healthy category emits [] in JSON and concise summary in human mode
		probJSON, stderr, probJSONCode := runDoctorInDir(t, workDir, env, "doctor", "--offline", "--category", "config", "--problems", "-o", "json")
		require.Equal(t, 0, probJSONCode, "stderr: %s", stderr)
		assert.JSONEq(t, "[]", probJSON)

		probHuman, probHumanErr, probHumanCode := runDoctorInDir(t, workDir, env, "doctor", "--offline", "--category", "config", "--problems")
		require.Equal(t, 0, probHumanCode, "stderr: %s", probHumanErr)
		assert.Contains(t, probHuman+probHumanErr, "No problems found")

		stdout, stderr, exitCode := runDoctorInDir(t, workDir, env,
			"doctor", "--offline", "-w", `_.status == "fail"`, "-o", "json")
		require.Equal(t, 0, exitCode, "stderr: %s", stderr)
		assert.JSONEq(t, "[]", stdout)
	})

	t.Run("strictly read-only on uninitialized XDG dirs and preserves orphaned secrets", func(t *testing.T) {
		t.Parallel()
		env := isolatedDoctorEnv(t)
		cfgRoot := t.TempDir()
		cacheRoot := t.TempDir()
		dataRoot := t.TempDir()
		workDir := t.TempDir()

		env["XDG_CONFIG_HOME"] = cfgRoot
		env["XDG_CACHE_HOME"] = cacheRoot
		env["XDG_DATA_HOME"] = dataRoot
		env["SCAFCTL_SECRET_KEY"] = ""

		// Seed an orphaned encrypted secret file under XDG_DATA_HOME/scafctl/secrets;
		// running doctor must NOT create XDG_CONFIG_HOME/scafctl, must NOT write master.key,
		// and must NOT delete orphan.enc.
		orphanDir := filepath.Join(dataRoot, "scafctl", "secrets")
		require.NoError(t, os.MkdirAll(orphanDir, 0o700))
		orphanFile := filepath.Join(orphanDir, "orphan.enc")
		require.NoError(t, os.WriteFile(orphanFile, []byte("orphaned-ciphertext"), 0o600))

		stdout, _, _ := runDoctorInDir(t, workDir, env, "doctor", "--offline", "-o", "json")
		var rows []doctor.CheckResult
		require.NoError(t, json.Unmarshal([]byte(stdout), &rows))
		require.NotEmpty(t, rows)

		_, cfgStatErr := os.Stat(filepath.Join(cfgRoot, "scafctl"))
		assert.True(t, os.IsNotExist(cfgStatErr), "doctor must not create XDG_CONFIG_HOME/scafctl")

		_, catStatErr := os.Stat(filepath.Join(dataRoot, "scafctl", "catalog"))
		assert.True(t, os.IsNotExist(catStatErr), "doctor must not create XDG_DATA_HOME/scafctl/catalog")

		_, cacheStatErr := os.Stat(filepath.Join(cacheRoot, "scafctl"))
		assert.True(t, os.IsNotExist(cacheStatErr), "doctor must not create XDG_CACHE_HOME/scafctl")

		_, mkStatErr := os.Stat(filepath.Join(dataRoot, "scafctl", "master.key"))
		assert.True(t, os.IsNotExist(mkStatErr), "doctor must not generate master.key")

		_, orphanStatErr := os.Stat(orphanFile)
		assert.NoError(t, orphanStatErr, "doctor must never delete orphaned encrypted secrets")
	})
}

func TestIntegration_CLIDoctor_EmbedderRootOptions(t *testing.T) {
	cfgDir := t.TempDir()
	dataDir := t.TempDir()
	cacheDir := t.TempDir()
	fakeHome := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", cfgDir)
	t.Setenv("XDG_DATA_HOME", dataDir)
	t.Setenv("XDG_CACHE_HOME", cacheDir)
	t.Setenv("HOME", fakeHome)
	t.Setenv("USERPROFILE", fakeHome)

	rawKey := make([]byte, 32)
	for i := range rawKey {
		rawKey[i] = byte(i + 1)
	}
	t.Setenv("MYCLI_SECRET_KEY", base64.StdEncoding.EncodeToString(rawKey))

	cfgPath := filepath.Join(cfgDir, "mycli", "config.yaml")
	require.NoError(t, os.MkdirAll(filepath.Dir(cfgPath), 0o700))
	require.NoError(t, os.WriteFile(cfgPath, []byte("{}\n"), 0o600))

	ioStreams, stdout, _ := terminal.NewTestIOStreams()
	rootCmd, cleanup := scafctl.Root(&scafctl.RootOptions{
		BinaryName:  "mycli",
		ConfigPath:  cfgPath,
		IOStreams:   ioStreams,
		SecretStore: secrets.NewMockStore(),
		DoctorChecks: []doctor.Check{
			{
				Name:     "cluster-proxy",
				Category: "infra",
				Run: func(_ context.Context, opts doctor.RunOptions) []doctor.CheckResult {
					return []doctor.CheckResult{{
						Status:      doctor.StatusWarn,
						Message:     "proxy tunnel offline",
						Remediation: opts.BinaryName + " kube login",
					}}
				},
			},
		},
	})
	defer cleanup()

	rootCmd.SetArgs([]string{"doctor", "--offline", "-o", "json"})
	require.NoError(t, rootCmd.Execute())

	var rows []doctor.CheckResult
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &rows))

	var foundCustom bool
	for _, r := range rows {
		if r.Category == "infra" && r.Check == "cluster-proxy" {
			foundCustom = true
			assert.Equal(t, "mycli kube login", r.Remediation)
		}
		if r.Remediation != "" {
			assert.NotContains(t, r.Remediation, "scafctl ")
		}
	}
	assert.True(t, foundCustom, "expected custom embedder DoctorChecks entry in output")
}
