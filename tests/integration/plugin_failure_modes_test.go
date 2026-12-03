// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package integration

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/plugin/plugintestutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// These tests run the built binary against a plugin that fails in the middle of
// a call, and check what a user and a script see: a message that names the
// plugin and what happened, the exit code, a command that returns instead of
// hanging, and no plugin process, socket or socket directory left behind.

const (
	// publishedFixtureVersion is the version the fixture is published as.
	publishedFixtureVersion = "1.0.0"

	// firstFetchTimeout bounds the first run against a fresh plugin cache, which
	// unpacks the plugin from the catalog.
	firstFetchTimeout = 3 * time.Minute

	// runTimeout bounds every other run. A run that reaches it was hung.
	runTimeout = 90 * time.Second
)

// publishFixture publishes the fixture plugin into a local catalog in an
// isolated XDG tree and returns the environment that runs the binary against
// it, with the plugin's temp directory pointed at the sandbox.
func publishFixture(t *testing.T, sb *plugintestutil.Sandbox) map[string]string {
	t.Helper()
	root := t.TempDir()
	config := filepath.Join(root, "config")
	require.NoError(t, os.MkdirAll(filepath.Join(config, "scafctl"), 0o700))
	configYAML := `catalogs:
  - name: local
    type: filesystem
settings:
  disableOfficialCatalog: true
  requireSecureKeyring: false
`
	require.NoError(t, os.WriteFile(filepath.Join(config, "scafctl", "config.yaml"), []byte(configYAML), 0o600))

	env := map[string]string{
		"XDG_CONFIG_HOME":     config,
		"XDG_CACHE_HOME":      filepath.Join(root, "cache"),
		"XDG_DATA_HOME":       filepath.Join(root, "data"),
		"SCAFCTL_SECRETS_KEY": "integration-test-key",
	}

	// Publishing runs without the sandbox as its temp directory: the sandbox
	// holds only what the plugin itself makes.
	platform := runtime.GOOS + "/" + runtime.GOARCH
	_, stderr, code := runScafctlWithEnv(t, env, "package", "plugin",
		"--name", plugintestutil.ProviderName,
		"--kind", "provider",
		"--version", publishedFixtureVersion,
		"--platform", platform+"="+sb.Binary)
	require.Equal(t, 0, code, "package plugin failed: %s", stderr)

	for k, v := range sb.Env() {
		env[k] = v
	}
	return env
}

// fixtureResolverSolution is a solution whose one resolver calls the fixture
// with the given inputs.
func fixtureResolverSolution(inputs map[string]any) string {
	keys := make([]string, 0, len(inputs))
	for k := range inputs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var lines strings.Builder
	for _, k := range keys {
		fmt.Fprintf(&lines, "              %s: %v\n", k, quoteYAML(inputs[k]))
	}
	return fmt.Sprintf(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: plugin-failure-modes
  version: 1.0.0
bundle:
  plugins:
    - name: %s
      kind: provider
      version: %s
spec:
  resolvers:
    probe:
      resolve:
        with:
          - provider: %s
            inputs:
%s`, plugintestutil.ProviderName, publishedFixtureVersion, plugintestutil.ProviderName, lines.String())
}

func quoteYAML(v any) string {
	if s, ok := v.(string); ok {
		return fmt.Sprintf("%q", s)
	}
	return fmt.Sprint(v)
}

func writeSolution(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
	return path
}

func TestIntegration_PluginFailureModes_Resolver(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("plugin sockets and temp-directory accounting are unix-only")
	}
	sb := plugintestutil.NewDetachedSandbox(t, plugintestutil.Config{})
	env := publishFixture(t, sb)
	dir := t.TempDir()

	// The first run unpacks the plugin from the catalog into a fresh cache,
	// which is slow; doing it once here keeps the timing checks below honest.
	warm := writeSolution(t, dir, "warm.yaml", fixtureResolverSolution(map[string]any{"action": plugintestutil.ActionEcho}))
	stdout, stderr, code := runScafctlWithTimeout(t, firstFetchTimeout, dir, nil, env, "run", "resolver", "-f", warm)
	require.Equal(t, 0, code, "a healthy plugin works:\n%s\n%s", stdout, stderr)
	require.NotEmpty(t, sb.PIDs(), "the plugin was started")
	sb.RequireClean(t, 10*time.Second)

	const (
		exited    = "plugin lifecycle-fixture exited unexpectedly while running lifecycle-fixture"
		undecoded = "plugin lifecycle-fixture returned output that could not be decoded"
	)

	tests := map[string]struct {
		inputs      map[string]any
		args        []string
		wantExit    int
		wantContain []string
		// wantMatch is a regexp the output must match, for a message that
		// states a time the caller's clock has already eaten into.
		wantMatch string
		// wantAbsent are substrings that must not appear.
		wantAbsent []string
		maxElapsed time.Duration
	}{
		"the plugin exits in the middle of the call": {
			inputs:      map[string]any{"action": plugintestutil.ActionCrash},
			wantExit:    exitcode.GeneralError,
			wantContain: []string{exited, "Unavailable"},
			maxElapsed:  30 * time.Second,
		},
		"the plugin panics in the middle of the call": {
			inputs:      map[string]any{"action": plugintestutil.ActionPanic},
			wantExit:    exitcode.GeneralError,
			wantContain: []string{exited},
			maxElapsed:  30 * time.Second,
		},
		"the plugin never answers and the resolver times out": {
			inputs:      map[string]any{"action": plugintestutil.ActionHang},
			args:        []string{"--resolver-timeout", "2s"},
			wantExit:    exitcode.TimeoutError,
			wantContain: []string{"DeadlineExceeded"},
			wantMatch:   `plugin lifecycle-fixture did not respond within (2|1\.9)s while running lifecycle-fixture`,
			maxElapsed:  30 * time.Second,
		},
		"the output is a JSON array": {
			inputs:      map[string]any{"action": plugintestutil.ActionMalformed, "kind": plugintestutil.MalformedArray},
			wantExit:    exitcode.GeneralError,
			wantContain: []string{undecoded},
			maxElapsed:  30 * time.Second,
		},
		"the output is not JSON": {
			inputs:      map[string]any{"action": plugintestutil.ActionMalformed, "kind": plugintestutil.MalformedInvalid},
			wantExit:    exitcode.GeneralError,
			wantContain: []string{undecoded},
			maxElapsed:  30 * time.Second,
		},
		"the output is cut off": {
			inputs:      map[string]any{"action": plugintestutil.ActionMalformed, "kind": plugintestutil.MalformedTruncated},
			wantExit:    exitcode.GeneralError,
			wantContain: []string{undecoded},
			maxElapsed:  30 * time.Second,
		},
		"the plugin returns an empty response": {
			inputs:     map[string]any{"action": plugintestutil.ActionMalformed, "kind": plugintestutil.MalformedEmpty},
			wantExit:   exitcode.Success,
			maxElapsed: 30 * time.Second,
		},
		"the plugin returns null": {
			inputs:     map[string]any{"action": plugintestutil.ActionMalformed, "kind": plugintestutil.MalformedNull},
			wantExit:   exitcode.Success,
			maxElapsed: 30 * time.Second,
		},
		"the provider reports an error": {
			inputs:      map[string]any{"action": plugintestutil.ActionError, "message": "boom"},
			wantExit:    exitcode.GeneralError,
			wantContain: []string{"boom"},
			wantAbsent:  []string{"exited unexpectedly", "did not respond", "could not be decoded"},
			maxElapsed:  30 * time.Second,
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			path := writeSolution(t, dir, "solution.yaml", fixtureResolverSolution(tt.inputs))
			args := append([]string{"run", "resolver", "-f", path}, tt.args...)

			start := time.Now()
			stdout, stderr, code := runScafctlWithTimeout(t, runTimeout, dir, nil, env, args...)
			elapsed := time.Since(start)

			combined := stdout + stderr
			assert.Equal(t, tt.wantExit, code, "stdout: %s\nstderr: %s", stdout, stderr)
			for _, s := range tt.wantContain {
				assert.Contains(t, combined, s)
			}
			if tt.wantMatch != "" {
				assert.Regexp(t, tt.wantMatch, combined)
			}
			for _, s := range tt.wantAbsent {
				assert.NotContains(t, combined, s)
			}
			assert.Less(t, elapsed, tt.maxElapsed, "the command returned instead of hanging")
			require.NotEmpty(t, sb.PIDs(), "the plugin was started")
			sb.RequireClean(t, 10*time.Second)
		})
	}
}

func TestIntegration_PluginFailureModes_RunProvider(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("plugin sockets and temp-directory accounting are unix-only")
	}

	const (
		exited   = "plugin lifecycleplugin exited unexpectedly while running lifecycle-fixture"
		noResult = "plugin lifecycleplugin ended its output stream without a result"
	)

	tests := map[string]struct {
		inputs      []string
		wantContain []string
		// partial is whether the chunk the plugin sent before failing was shown.
		partial bool
	}{
		"the stream ends without a result": {
			inputs:      []string{"action=partial-stream", "kind=no-result"},
			wantContain: []string{noResult},
			partial:     true,
		},
		"the plugin exits after sending output": {
			inputs:      []string{"action=partial-stream", "kind=crash"},
			wantContain: []string{exited},
			partial:     true,
		},
		"the plugin aborts the stream after sending output": {
			inputs:      []string{"action=partial-stream", "kind=abort"},
			wantContain: []string{"stream aborted"},
			partial:     true,
		},
		"the plugin reports an error after sending output": {
			inputs:      []string{"action=stream-error", "message=boom"},
			wantContain: []string{"boom"},
			partial:     true,
		},
		"the plugin exits before sending anything": {
			inputs:      []string{"action=crash"},
			wantContain: []string{exited},
		},
		"the output cannot be decoded": {
			inputs:      []string{"action=malformed", "kind=array"},
			wantContain: []string{"plugin lifecycleplugin returned output that could not be decoded"},
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			sb := plugintestutil.NewDetachedSandbox(t, plugintestutil.Config{})
			args := slices.Concat([]string{
				"run", "provider", plugintestutil.ProviderName,
				"--capability", "transform",
				"--plugin-dir", filepath.Dir(sb.Binary),
			}, tt.inputs)

			start := time.Now()
			stdout, stderr, code := runScafctlWithEnv(t, sb.Env(), args...)
			elapsed := time.Since(start)

			combined := stdout + stderr
			assert.Equal(t, exitcode.GeneralError, code, "the call fails; it is not a silent success\nstdout: %s\nstderr: %s", stdout, stderr)
			for _, s := range tt.wantContain {
				assert.Contains(t, combined, s)
			}
			assert.NotContains(t, combined, "provider execution failed: provider execution failed:", "the prefix is not stacked")
			if tt.partial {
				assert.Contains(t, combined, "partial", "what the plugin printed before it failed stays shown")
			}
			assert.Less(t, elapsed, 30*time.Second)
			require.NotEmpty(t, sb.PIDs(), "the plugin was started")
			sb.RequireClean(t, 10*time.Second)
		})
	}
}

// builtinTimeoutEnv is an isolated environment whose HTTP client may reach the
// loopback address the test server listens on.
func builtinTimeoutEnv(t *testing.T) map[string]string {
	t.Helper()
	root := t.TempDir()
	config := filepath.Join(root, "config")
	require.NoError(t, os.MkdirAll(filepath.Join(config, "scafctl"), 0o700))
	configYAML := `httpClient:
  allowedPrivateCIDRs: ["127.0.0.0/8"]
settings:
  requireSecureKeyring: false
`
	require.NoError(t, os.WriteFile(filepath.Join(config, "scafctl", "config.yaml"), []byte(configYAML), 0o600))
	return map[string]string{
		"XDG_CONFIG_HOME":     config,
		"XDG_CACHE_HOME":      filepath.Join(root, "cache"),
		"XDG_DATA_HOME":       filepath.Join(root, "data"),
		"SCAFCTL_SECRETS_KEY": "integration-test-key",
	}
}

// TestIntegration_TimeoutExitCode checks the exit code of a resolver or action
// that exceeds its timeout, with a builtin provider so that no plugin is
// involved: a timeout exits 9 (timeout), while an ordinary failure of the same
// resolver or action keeps its own code, 1 for a resolver and 6 for an action.
func TestIntegration_TimeoutExitCode(t *testing.T) {
	t.Parallel()

	release := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(func() {
		close(release)
		slow.Close()
	})
	refused := httptest.NewServer(http.NotFoundHandler())
	refusedURL := refused.URL
	refused.Close() // the port is closed, so connections to it are refused

	resolverSolution := func(url string) string {
		return fmt.Sprintf(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: resolver-timeout
  version: 1.0.0
spec:
  resolvers:
    slow:
      resolve:
        with:
          - provider: http
            inputs:
              url: %s
              method: GET
`, url)
	}
	// actionSolution's action declares its own timeout only when one is given;
	// without it the action takes the default, set by --action-timeout.
	actionSolution := func(url, timeout string) string {
		own := ""
		if timeout != "" {
			own = "        timeout: " + timeout + "\n"
		}
		return fmt.Sprintf(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: action-timeout
  version: 1.0.0
spec:
  workflow:
    actions:
      slow:
        provider: http
%s        inputs:
          url: %s
          method: GET
`, own, url)
	}

	tests := map[string]struct {
		solution    string
		args        []string
		wantExit    int
		wantContain string
		// wantJSON is whether stdout must still be a parseable JSON document,
		// which structured output promises even when the command fails.
		wantJSON bool
	}{
		"a resolver that exceeds its timeout": {
			solution:    resolverSolution(slow.URL),
			args:        []string{"run", "resolver", "--resolver-timeout", "1s"},
			wantExit:    exitcode.TimeoutError,
			wantContain: "deadline exceeded",
		},
		"a resolver that exceeds its timeout, with structured output": {
			solution:    resolverSolution(slow.URL),
			args:        []string{"run", "resolver", "--resolver-timeout", "1s", "-o", "json"},
			wantExit:    exitcode.TimeoutError,
			wantContain: "deadline exceeded",
			wantJSON:    true,
		},
		"an action that exceeds its timeout, with structured output": {
			solution:    actionSolution(slow.URL, "1s"),
			args:        []string{"run", "solution", "-o", "json"},
			wantExit:    exitcode.TimeoutError,
			wantContain: `"status": "timeout"`,
			wantJSON:    true,
		},
		"a resolver that fails for another reason": {
			solution:    resolverSolution(refusedURL),
			args:        []string{"run", "resolver", "--resolver-timeout", "30s"},
			wantExit:    exitcode.GeneralError,
			wantContain: "connection refused",
		},
		"an action that exceeds its timeout": {
			solution:    actionSolution(slow.URL, "1s"),
			args:        []string{"run", "solution"},
			wantExit:    exitcode.TimeoutError,
			wantContain: "timeout: slow",
		},
		"an action that exceeds the default action timeout": {
			solution:    actionSolution(slow.URL, ""),
			args:        []string{"run", "solution", "--action-timeout", "1s"},
			wantExit:    exitcode.TimeoutError,
			wantContain: "timeout: slow",
		},
		"an action that fails for another reason": {
			solution:    actionSolution(refusedURL, ""),
			args:        []string{"run", "solution"},
			wantExit:    exitcode.ActionFailed,
			wantContain: "connection refused",
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			env := builtinTimeoutEnv(t)
			dir := t.TempDir()
			path := writeSolution(t, dir, "solution.yaml", tt.solution)
			args := append(append([]string{}, tt.args...), "-f", path)

			start := time.Now()
			stdout, stderr, code := runScafctlWithTimeout(t, runTimeout, dir, nil, env, args...)
			elapsed := time.Since(start)

			assert.Equal(t, tt.wantExit, code, "stdout: %s\nstderr: %s", stdout, stderr)
			assert.Contains(t, stdout+stderr, tt.wantContain)
			if tt.wantJSON {
				assert.True(t, json.Valid([]byte(stdout)), "stdout is a JSON document: %s", stdout)
			}
			assert.Less(t, elapsed, 30*time.Second, "the command returned at its timeout instead of hanging")
		})
	}
}
