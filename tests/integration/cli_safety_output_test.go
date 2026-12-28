// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func isolatedSafetyEnv(t *testing.T) (string, map[string]string) {
	t.Helper()
	root := t.TempDir()
	homeDir := filepath.Join(root, "home")
	dataHome := filepath.Join(root, "data")
	cfgHome := filepath.Join(root, "config")
	cacheHome := filepath.Join(root, "cache")
	require.NoError(t, os.MkdirAll(homeDir, 0o700))
	require.NoError(t, os.MkdirAll(dataHome, 0o700))
	require.NoError(t, os.MkdirAll(cfgHome, 0o700))
	require.NoError(t, os.MkdirAll(cacheHome, 0o700))

	return root, map[string]string{
		"HOME":                           homeDir,
		"USERPROFILE":                    homeDir,
		"XDG_DATA_HOME":                  dataHome,
		"XDG_CONFIG_HOME":                cfgHome,
		"XDG_CACHE_HOME":                 cacheHome,
		"DBUS_SESSION_BUS_ADDRESS":       "unix:path=/nonexistent/scafctl-test-no-dbus",
		"SCAFCTL_SECRETS_DIR":            "",
		"SCAFCTL_SECRET_KEY":             "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=",
		"SCAFCTL_REQUIRE_SECURE_KEYRING": "false",
		"NO_COLOR":                       "",
		"TERM":                           "xterm-256color",
	}
}

func TestIntegration_CLISafety_ConfirmationFlagsAndImmutableState(t *testing.T) {
	t.Parallel()

	root, env := isolatedSafetyEnv(t)

	// 1. secrets delete, secrets rotate, and plaintext secrets export.
	secretFile := filepath.Join(root, "secret.txt")
	require.NoError(t, os.WriteFile(secretFile, []byte("super-secret"), 0o600))
	_, stderr, code := runScafctlWithEnv(t, env, "secrets", "set", "db-pass", "-f", secretFile)
	require.Equal(t, 0, code, "stderr: %s", stderr)

	_, stderr, code = runScafctlWithEnv(t, env, "secrets", "delete", "db-pass", "-q")
	assert.NotEqual(t, 0, code, "-q must never auto-confirm secrets delete")
	assert.Contains(t, stderr, "pass --yes (-y) to confirm")

	_, stderr, code = runScafctlWithEnv(t, env, "secrets", "delete", "db-pass", "--force")
	assert.NotEqual(t, 0, code, "removed --force flag must be rejected on secrets delete")
	assert.Contains(t, stderr, "unknown flag: --force")

	_, stderr, code = runScafctlWithEnv(t, env, "secrets", "rotate", "-q")
	assert.NotEqual(t, 0, code, "-q must never auto-confirm secrets rotate")
	assert.Contains(t, stderr, "pass --yes (-y) to confirm")

	rotOut, rotErr, code := runScafctlWithEnv(t, env, "secrets", "rotate", "-y")
	require.Equal(t, 0, code, "stderr: %s", rotErr)
	assert.Contains(t, rotErr, "Rotating master key...")
	assert.Contains(t, rotOut, "Master key rotated successfully")

	// Clear the seed environment key after rotation so headless environments
	// read the newly rotated master key persisted in the file keyring backend.
	env["SCAFCTL_SECRET_KEY"] = ""

	exportPath := filepath.Join(root, "plain-secrets.json")
	_, stderr, code = runScafctlWithEnv(t, env, "secrets", "export", "--output-file", exportPath, "-o", "json", "-q")
	assert.NotEqual(t, 0, code, "-q must never auto-confirm plaintext secrets export")
	assert.Contains(t, stderr, "pass --yes (-y) to confirm")
	assert.NoFileExists(t, exportPath)

	_, stderr, code = runScafctlWithEnv(t, env, "secrets", "export", "--output-file", exportPath, "-o", "json", "-y")
	require.Equal(t, 0, code, "stderr: %s", stderr)
	assert.FileExists(t, exportPath)

	_, stderr, code = runScafctlWithEnv(t, env, "secrets", "delete", "db-pass", "-y")
	require.Equal(t, 0, code, "stderr: %s", stderr)

	_, stderr, code = runScafctlWithEnv(t, env, "secrets", "import", "-f", exportPath)
	require.Equal(t, 0, code, "stderr: %s", stderr)

	gotSecret, stderr, code := runScafctlWithEnv(t, env, "secrets", "get", "db-pass")
	require.Equal(t, 0, code, "stderr: %s", stderr)
	assert.Contains(t, gotSecret, "super-secret")

	_, stderr, code = runScafctlWithEnv(t, env, "secrets", "delete", "db-pass", "-y")
	require.Equal(t, 0, code, "stderr: %s", stderr)

	// 2. config reset and auth profile delete.
	cfgPath := filepath.Join(env["XDG_CONFIG_HOME"], "scafctl", "config.yaml")
	require.NoError(t, os.MkdirAll(filepath.Dir(cfgPath), 0o700))
	cfgYAML := "version: 1\nauth:\n  github:\n    activeProfile: work\n    profiles:\n      work:\n        clientId: test-client\n"
	require.NoError(t, os.WriteFile(cfgPath, []byte(cfgYAML), 0o600))

	_, stderr, code = runScafctlWithEnv(t, env, "auth", "profile", "delete", "github", "work", "-q")
	assert.NotEqual(t, 0, code)
	assert.Contains(t, stderr, "pass --yes (-y) to confirm")

	_, stderr, code = runScafctlWithEnv(t, env, "auth", "profile", "delete", "github", "work", "--force")
	assert.NotEqual(t, 0, code)
	assert.Contains(t, stderr, "unknown flag: --force")

	_, stderr, code = runScafctlWithEnv(t, env, "auth", "profile", "delete", "github", "work", "-y")
	require.Equal(t, 0, code, "stderr: %s", stderr)

	_, stderr, code = runScafctlWithEnv(t, env, "config", "reset", "-q")
	assert.NotEqual(t, 0, code)
	assert.Contains(t, stderr, "pass --yes (-y) to confirm")

	_, stderr, code = runScafctlWithEnv(t, env, "config", "reset", "--force")
	assert.NotEqual(t, 0, code)
	assert.Contains(t, stderr, "unknown flag: --force")

	_, stderr, code = runScafctlWithEnv(t, env, "config", "reset", "--yes")
	require.Equal(t, 0, code, "stderr: %s", stderr)

	// 3. cache clear.
	httpCacheDir := filepath.Join(env["XDG_CACHE_HOME"], "scafctl", "http-cache")
	require.NoError(t, os.MkdirAll(httpCacheDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(httpCacheDir, "entry1"), []byte("cached"), 0o600))

	_, stderr, code = runScafctlWithEnv(t, env, "cache", "clear", "-q")
	assert.NotEqual(t, 0, code)
	assert.Contains(t, stderr, "pass --yes (-y) to confirm")
	assert.FileExists(t, filepath.Join(httpCacheDir, "entry1"))

	_, stderr, code = runScafctlWithEnv(t, env, "cache", "clear", "--force")
	assert.NotEqual(t, 0, code)
	assert.Contains(t, stderr, "unknown flag: --force")

	_, stderr, code = runScafctlWithEnv(t, env, "cache", "clear", "-y")
	require.Equal(t, 0, code, "stderr: %s", stderr)
	assert.NoFileExists(t, filepath.Join(httpCacheDir, "entry1"))

	// 4. catalog delete --all.
	solDir := filepath.Join(root, "pkg-sol")
	require.NoError(t, os.MkdirAll(solDir, 0o700))
	solPath := filepath.Join(solDir, "solution.yaml")
	solContent := "apiVersion: scafctl.io/v1\nkind: Solution\nmetadata:\n  name: safety-demo\n  version: 1.0.0\n  description: Safety test solution\nspec:\n  resolvers:\n    env:\n      type: string\n      resolve:\n        with:\n          - provider: static\n            inputs:\n              value: dev\n"
	require.NoError(t, os.WriteFile(solPath, []byte(solContent), 0o600))

	_, stderr, code = runScafctlWithEnv(t, env, "package", "solution", "-f", solPath, "--no-verify")
	require.Equal(t, 0, code, "stderr: %s", stderr)

	_, stderr, code = runScafctlWithEnv(t, env, "catalog", "delete", "--all", "-q")
	assert.NotEqual(t, 0, code)
	assert.Contains(t, stderr, "pass --yes (-y) to confirm")

	_, stderr, code = runScafctlWithEnv(t, env, "catalog", "delete", "--all", "--force")
	assert.NotEqual(t, 0, code)
	assert.Contains(t, stderr, "unknown flag: --force")

	delOut, stderr, code := runScafctlWithEnv(t, env, "catalog", "delete", "--all", "-y")
	require.Equal(t, 0, code, "stderr: %s", stderr)
	assert.Contains(t, delOut, "Deleted 1 artifact(s)")

	// 5. state clear confirmation + immutable lock guard.
	statePath := filepath.Join(root, "state.json")
	_, stderr, code = runScafctlWithEnv(t, env, "state", "set", "-f", statePath, "--key", "region", "--value", "us-east-1")
	require.Equal(t, 0, code, "stderr: %s", stderr)
	_, stderr, code = runScafctlWithEnv(t, env, "state", "set", "-f", statePath, "--key", "clusterId", "--value", "cls-123", "--immutable")
	require.Equal(t, 0, code, "stderr: %s", stderr)

	_, stderr, code = runScafctlWithEnv(t, env, "state", "clear", "-f", statePath, "-y")
	assert.Equal(t, 3, code, "clearing immutable state without --force must exit InvalidInput (3)")
	assert.Contains(t, stderr, "clusterId")
	assert.Contains(t, stderr, "--force")

	_, stderr, code = runScafctlWithEnv(t, env, "state", "clear", "-f", statePath, "--force", "-q")
	assert.NotEqual(t, 0, code, "--force must not skip confirmation on state clear")
	assert.Contains(t, stderr, "pass --yes (-y) to confirm")

	clearOut, stderr, code := runScafctlWithEnv(t, env, "state", "clear", "-f", statePath, "--force", "-y")
	require.Equal(t, 0, code, "stderr: %s", stderr)
	assert.Contains(t, clearOut, "Cleared 2 entries")
}

func TestIntegration_CLISafety_StderrWarningsAndStructuredOutputPurity(t *testing.T) {
	t.Parallel()

	_, env := isolatedSafetyEnv(t)
	cfgPath := filepath.Join(env["XDG_CONFIG_HOME"], "scafctl", "config.yaml")
	require.NoError(t, os.MkdirAll(filepath.Dir(cfgPath), 0o700))
	// Invalid profile name triggers w.Warningf in root PersistentPreRun.
	badProfileCfg := "version: 1\nauth:\n  entra:\n    profiles:\n      invalid/slash:\n        clientId: test\n"
	require.NoError(t, os.WriteFile(cfgPath, []byte(badProfileCfg), 0o600))

	stdoutJSON, stderrJSON, code := runScafctlWithEnv(t, env, "version", "-o", "json")
	require.Equal(t, 0, code, "stderr: %s", stderrJSON)
	assert.Contains(t, stderrJSON, "config:")
	var parsedJSON map[string]any
	require.NoError(t, json.Unmarshal([]byte(stdoutJSON), &parsedJSON), "stdout must be valid JSON without warnings: %q", stdoutJSON)

	stdoutYAML, stderrYAML, code := runScafctlWithEnv(t, env, "config", "view", "-o", "yaml")
	require.Equal(t, 0, code, "stderr: %s", stderrYAML)
	assert.Contains(t, stderrYAML, "config:")
	var parsedYAML map[string]any
	require.NoError(t, yaml.Unmarshal([]byte(stdoutYAML), &parsedYAML), "stdout must be valid YAML without warnings: %q", stdoutYAML)
}

func TestIntegration_CLISafety_TermDumbSuppressesANSIAndStatusIcons(t *testing.T) {
	t.Parallel()

	_, env := isolatedSafetyEnv(t)
	env["NO_COLOR"] = ""
	env["TERM"] = "dumb"

	cfgPath := filepath.Join(env["XDG_CONFIG_HOME"], "scafctl", "config.yaml")
	require.NoError(t, os.MkdirAll(filepath.Dir(cfgPath), 0o700))
	require.NoError(t, os.WriteFile(cfgPath, []byte("version: 1\nsettings:\n  defaultCatalog: local\n"), 0o600))

	stdout, stderr, code := runScafctlWithEnv(t, env, "config", "validate", "--config", cfgPath)
	require.Equal(t, 0, code, "stderr: %s", stderr)

	combined := stdout + stderr
	assert.NotContains(t, combined, "\x1b[", "TERM=dumb must suppress ANSI escape sequences")
	assert.NotContains(t, combined, "✅", "TERM=dumb must suppress status emojis")
	assert.NotContains(t, combined, "✓", "TERM=dumb must suppress Unicode status glyphs")
	assert.Contains(t, stdout, "[ok] Valid: "+cfgPath)
	assert.Contains(t, stdout, "  Version: 1")
	assert.Contains(t, stdout, "  Default catalog: local")
}

func TestIntegration_CLISafety_SIGINTCancelsAndExits130(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX SIGINT delivery is not supported on Windows")
	}
	t.Parallel()

	root, env := isolatedSafetyEnv(t)
	arrived := make(chan struct{})
	var once sync.Once
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		once.Do(func() { close(arrived) })
		<-r.Context().Done()
	}))
	defer srv.Close()

	solPath := filepath.Join(root, "slow.yaml")
	solYAML := "apiVersion: scafctl.io/v1\n" +
		"kind: Solution\n" +
		"metadata:\n" +
		"  name: sigint-test\n" +
		"  version: 1.0.0\n" +
		"spec:\n" +
		"  resolvers:\n" +
		"    remote:\n" +
		"      type: any\n" +
		"      resolve:\n" +
		"        with:\n" +
		"          - provider: http\n" +
		"            inputs:\n" +
		"              url: " + srv.URL + "/slow\n"
	require.NoError(t, os.WriteFile(solPath, []byte(solYAML), 0o600))

	cfgPath := filepath.Join(root, "loopback-config.yaml")
	require.NoError(t, os.WriteFile(cfgPath, []byte("version: 1\nhttpClient:\n  allowedPrivateCIDRs:\n    - 127.0.0.0/8\n"), 0o600))
	require.NoError(t, os.Symlink(binaryPath, filepath.Join(root, "scafctl-bin")))

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, "./scafctl-bin", "run", "resolver", "-f", "slow.yaml", "--config", "loopback-config.yaml")
	cmd.Dir = root
	cmd.Env = os.Environ()
	for k, v := range env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf

	require.NoError(t, cmd.Start())

	select {
	case <-arrived:
	case <-time.After(10 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatalf("resolver HTTP request never arrived; stderr=%s", errBuf.String())
	}

	require.NoError(t, cmd.Process.Signal(os.Interrupt))

	waitErr := cmd.Wait()
	require.Error(t, waitErr)
	var exitErr *exec.ExitError
	require.True(t, errors.As(waitErr, &exitErr), "expected ExitError, got %T: %v", waitErr, waitErr)
	assert.Equal(t, 130, exitErr.ExitCode(), "SIGINT must exit with code 130; stdout=%s stderr=%s", outBuf.String(), errBuf.String())

	// Interrupting test --watch (which catches context cancellation internally)
	// must also propagate status 130 through Execute.
	watchDir := filepath.Join(root, "watch-sol")
	require.NoError(t, os.MkdirAll(watchDir, 0o700))
	watchSolPath := filepath.Join(watchDir, "solution.yaml")
	watchSolYAML := "apiVersion: scafctl.io/v1\nkind: Solution\nmetadata:\n  name: watch-int\n  version: 1.0.0\nspec:\n  resolvers:\n    v:\n      type: string\n      resolve:\n        with:\n          - provider: static\n            inputs:\n              value: ok\n  testing:\n    cases:\n      smoke:\n        command: [run, resolver]\n        assertions:\n          - expression: __exitCode == 0\n"
	require.NoError(t, os.WriteFile(watchSolPath, []byte(watchSolYAML), 0o600))
	require.NoError(t, os.Symlink(binaryPath, filepath.Join(watchDir, "scafctl-bin")))

	watchCtx, watchCancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer watchCancel()
	watchCmd := exec.CommandContext(watchCtx, "./scafctl-bin", "test", "functional", "-f", "solution.yaml", "--watch", "--skip-builtins")
	watchCmd.Dir = watchDir
	watchCmd.Env = os.Environ()
	for k, v := range env {
		watchCmd.Env = append(watchCmd.Env, k+"="+v)
	}
	var watchOut, watchErr bytes.Buffer
	var watchMu sync.Mutex
	watchCmd.Stdout = &syncBuffer{mu: &watchMu, buf: &watchOut}
	watchCmd.Stderr = &syncBuffer{mu: &watchMu, buf: &watchErr}
	require.NoError(t, watchCmd.Start())

	var watchReady bool
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		watchMu.Lock()
		watchReady = strings.Contains(watchOut.String()+watchErr.String(), "waiting for file changes")
		watchMu.Unlock()
		if watchReady {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !watchReady {
		_ = watchCmd.Process.Kill()
		watchMu.Lock()
		wStdout, wStderr := watchOut.String(), watchErr.String()
		watchMu.Unlock()
		t.Fatalf("watch mode never reached idle state; stdout=%s stderr=%s", wStdout, wStderr)
	}
	require.NoError(t, watchCmd.Process.Signal(os.Interrupt))
	wErr := watchCmd.Wait()
	require.Error(t, wErr)
	var watchExitErr *exec.ExitError
	require.True(t, errors.As(wErr, &watchExitErr), "expected ExitError on interrupted watch mode, got %T: %v", wErr, wErr)
	watchMu.Lock()
	wStdout, wStderr := watchOut.String(), watchErr.String()
	watchMu.Unlock()
	assert.Equal(t, 130, watchExitErr.ExitCode(), "interrupted test --watch must exit 130; stdout=%s stderr=%s", wStdout, wStderr)
}

type syncBuffer struct {
	mu  *sync.Mutex
	buf *bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.Write(p)
}

func TestIntegration_CLISafety_TestWhereShorthandAndCatalogLoginPasswordStdin(t *testing.T) {
	t.Parallel()

	root, env := isolatedSafetyEnv(t)

	// 1. scafctl test -w filters via --where; --watch is long-only.
	helpOut, helpErr, code := runScafctlWithEnv(t, env, "test", "--help")
	require.Equal(t, 0, code, "stderr: %s", helpErr)
	assert.Contains(t, helpOut, "-w, --where")
	assert.NotContains(t, helpOut, "-w, --watch")
	assert.Contains(t, helpOut, "--watch")

	solPath := filepath.Join(root, "solution.yaml")
	solYAML := "apiVersion: scafctl.io/v1\n" +
		"kind: Solution\n" +
		"metadata:\n" +
		"  name: where-filter-test\n" +
		"  version: 1.0.0\n" +
		"spec:\n" +
		"  resolvers:\n" +
		"    greeting:\n" +
		"      type: string\n" +
		"      resolve:\n" +
		"        with:\n" +
		"          - provider: static\n" +
		"            inputs:\n" +
		"              value: hello\n" +
		"  testing:\n" +
		"    cases:\n" +
		"      alpha:\n" +
		"        command: [run, resolver]\n" +
		"        assertions:\n" +
		"          - expression: __exitCode == 0\n" +
		"      beta:\n" +
		"        command: [run, resolver]\n" +
		"        assertions:\n" +
		"          - expression: __exitCode == 0\n"
	require.NoError(t, os.WriteFile(solPath, []byte(solYAML), 0o600))

	testOut, testErr, code := runScafctlWithEnv(t, env, "test", "-f", solPath, "--skip-builtins", "-w", `_.test == "alpha"`, "-o", "json")
	require.Equal(t, 0, code, "stderr: %s", testErr)
	var testReport struct {
		Results []map[string]any `json:"results"`
	}
	require.NoError(t, json.Unmarshal([]byte(testOut), &testReport), "stdout: %s", testOut)
	require.Len(t, testReport.Results, 1, "-w must filter test results via --where")
	assert.Equal(t, "alpha", testReport.Results[0]["test"])

	// Default piped table output with -w must also suppress unfiltered per-test progress lines.
	tableOut, tableErr, code := runScafctlWithEnv(t, env, "test", "-f", solPath, "--skip-builtins", "-w", `_.test == "alpha"`)
	require.Equal(t, 0, code, "stderr: %s", tableErr)
	assert.Contains(t, tableOut, "alpha")
	assert.NotContains(t, tableOut, "beta", "piped default table output must not emit unfiltered test rows")
	assert.NotContains(t, tableErr, "beta", "stderr must not emit unfiltered test rows")

	// 2. scafctl catalog login --password-stdin reads safely from stdin and hides deprecated --password.
	loginHelp, loginHelpErr, code := runScafctlWithEnv(t, env, "catalog", "login", "--help")
	require.Equal(t, 0, code, "stderr: %s", loginHelpErr)
	assert.Contains(t, loginHelp, "--password-stdin")
	assert.NotContains(t, loginHelp, "--password string")

	loginOut, loginErr, code := runScafctlWithOpts(t, root, strings.NewReader("stdin-registry-token\n"), env,
		"catalog", "login", "registry.example.io", "--username", "deployer", "--password-stdin")
	require.Equal(t, 0, code, "stdout=%s stderr=%s", loginOut, loginErr)
	assert.Contains(t, loginOut, "Login succeeded for registry.example.io")

	_, bothErr, code := runScafctlWithOpts(t, root, strings.NewReader("tok\n"), env,
		"catalog", "login", "registry.example.io", "--username", "deployer", "--password-stdin", "--password", "raw")
	assert.Equal(t, 3, code)
	assert.Contains(t, bothErr, "cannot be used together")
}
