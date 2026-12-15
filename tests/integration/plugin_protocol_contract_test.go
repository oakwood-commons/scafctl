// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package integration

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/plugin/plugintestutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// These tests run the built scafctl binary against the lifecycle fixture plugin
// to pin down, at the command line, what the plugin protocol contract promises:
// a plugin that reports a protocol version below the minimum is refused with
// an error that says what to do, a newer one works, and one that predates
// versioning works with a warning. Each case also checks that the refused
// plugin leaves no process, socket or directory behind.
//
// The contract itself, and the rest of the compatibility table, are described in
// docs/design/plugin-protocol-contract.md.

const (
	protocolCleanTimeout = 10 * time.Second

	// protocolUnsupportedFix is the instruction every rejection ends with.
	protocolUnsupportedFix = "upgrade the plugin by rebuilding it with a newer scafctl-plugin-sdk"

	// protocolWarningText is what the warning for a plugin that predates
	// protocol versioning says.
	protocolWarningText = "predates plugin protocol versioning"
)

// isolatedPluginEnv returns an environment that confines a scafctl process to
// directories of the test: the sandbox as its temp directory, and its own
// configuration, data and cache, with the official catalog off.
func isolatedPluginEnv(t *testing.T, sb *plugintestutil.Sandbox) map[string]string {
	t.Helper()
	root := t.TempDir()
	configHome := filepath.Join(root, "config")
	require.NoError(t, os.MkdirAll(filepath.Join(configHome, "scafctl"), 0o700))
	const configYAML = `catalogs:
  - name: local
    type: filesystem
settings:
  disableOfficialCatalog: true
  requireSecureKeyring: false
`
	require.NoError(t, os.WriteFile(filepath.Join(configHome, "scafctl", "config.yaml"), []byte(configYAML), 0o600))

	env := map[string]string{
		"XDG_CONFIG_HOME":     configHome,
		"XDG_DATA_HOME":       filepath.Join(root, "data"),
		"XDG_CACHE_HOME":      filepath.Join(root, "cache"),
		"SCAFCTL_SECRETS_KEY": "integration-test-key",
	}
	for k, v := range sb.Env() {
		env[k] = v
	}
	return env
}

// runWithoutAmbientSocketDir runs the binary with env, and without a plugin
// socket directory inherited from the environment of the test: that would take
// the plugin sockets out of the sandbox that checks they are removed. The
// variable is removed rather than emptied, because go-plugin appends the host's
// environment to the plugin's, so an empty value would win over the directory
// the host makes.
func runWithoutAmbientSocketDir(t *testing.T, env map[string]string, args ...string) (stdout, stderr string, exitCode int) {
	t.Helper()
	return runScafctlIsolatedEnv(t, []string{"PLUGIN_UNIX_SOCKET_DIR"}, env, args...)
}

// requireJSONObject checks that stdout is exactly one JSON document, so that a
// warning printed to stdout would show up here.
func requireJSONObject(t *testing.T, stdout string) map[string]any {
	t.Helper()
	var doc map[string]any
	require.NoError(t, json.Unmarshal([]byte(stdout), &doc), "stdout must be one JSON document; got: %q", stdout)
	return doc
}

func TestIntegration_PluginProtocolContract_PluginDirectory(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("plugin sockets and temp-directory accounting are unix-only")
	}

	tests := map[string]struct {
		cfg               plugintestutil.Config
		wantExit          int
		wantStderr        []string
		wantNoStderr      []string
		wantOutput        bool
		wantWarningsCount int // occurrences of the versioning warning on stderr
	}{
		"a plugin that reports version 1 is skipped with a message that says how to fix it": {
			cfg:      plugintestutil.Config{ProtocolVersion: 1},
			wantExit: exitcode.InvalidInput,
			wantStderr: []string{
				`plugin skipped: protocol version 1 reported by plugin "lifecycleplugin"`,
				"provider plugins must report version 2 or later",
				"this application implements version 3",
				protocolUnsupportedFix,
				`provider "lifecycle-fixture" not found`,
			},
		},
		"a plugin that reports the oldest supported version works": {
			cfg:          plugintestutil.Config{ProtocolVersion: 2},
			wantOutput:   true,
			wantNoStderr: []string{"skipped", protocolWarningText},
		},
		"a plugin that reports the current version works": {
			cfg:          plugintestutil.Config{},
			wantOutput:   true,
			wantNoStderr: []string{"skipped", protocolWarningText},
		},
		"a plugin that reports a newer version works": {
			cfg:          plugintestutil.Config{ProtocolVersion: 4},
			wantOutput:   true,
			wantNoStderr: []string{"skipped", protocolWarningText},
		},
		"a plugin that reports a much newer version works": {
			cfg:          plugintestutil.Config{ProtocolVersion: 99},
			wantOutput:   true,
			wantNoStderr: []string{"skipped", protocolWarningText},
		},
		"a newer plugin that sends fields the host has never heard of works silently": {
			cfg:          plugintestutil.Config{ProtocolVersion: 4, UnknownFields: true},
			wantOutput:   true,
			wantNoStderr: []string{"skipped", protocolWarningText, "unknown"},
		},
		"a plugin that reports no version works, with one warning": {
			cfg:               plugintestutil.Config{OmitProtocolVersion: true},
			wantOutput:        true,
			wantWarningsCount: 1,
			wantStderr:        []string{"a future major release will reject it"},
		},
		"a plugin that predates the configure call works, with one warning": {
			cfg:               plugintestutil.Config{Configure: plugintestutil.ConfigureUnimplemented},
			wantOutput:        true,
			wantWarningsCount: 1,
		},
		"a plugin whose handshake version differs is skipped with a message that says how to fix it": {
			cfg:      plugintestutil.Config{HandshakeVersion: 99},
			wantExit: exitcode.InvalidInput,
			wantStderr: []string{
				`plugin skipped: handshake version 99 announced by plugin "lifecycleplugin"`,
				"does not match the version 1 this application requires of provider plugins",
				"rebuild the plugin with a scafctl-plugin-sdk release that matches this application",
				`provider "lifecycle-fixture" not found`,
			},
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			sb := plugintestutil.NewDetachedSandbox(t, tt.cfg)

			stdout, stderr, exitCode := runWithoutAmbientSocketDir(t, isolatedPluginEnv(t, sb),
				"run", "provider", plugintestutil.ProviderName,
				"--capability", "transform",
				"--plugin-dir", filepath.Dir(sb.Binary),
				"action=echo", "-o", "json")

			assert.Equal(t, tt.wantExit, exitCode, "stdout: %s\nstderr: %s", stdout, stderr)
			for _, want := range tt.wantStderr {
				assert.Contains(t, stderr, want)
			}
			for _, unwanted := range tt.wantNoStderr {
				assert.NotContains(t, stderr, unwanted)
			}
			assert.Equal(t, tt.wantWarningsCount, strings.Count(stderr, protocolWarningText), "stderr: %s", stderr)
			if tt.wantOutput {
				doc := requireJSONObject(t, stdout)
				assert.Contains(t, stdout, plugintestutil.ProviderName)
				assert.Contains(t, doc, "data")
			} else {
				assert.NotContains(t, stdout, "pid", "a plugin that was skipped produced no output")
			}

			require.NotEmpty(t, sb.PIDs(), "the command started the plugin")
			sb.RequireClean(t, protocolCleanTimeout)
		})
	}
}

// packagePluginIntoCatalog publishes the fixture into the test's own catalog so
// that a solution can depend on it like on any other plugin, and writes a
// solution that runs it.
func packagePluginIntoCatalog(t *testing.T, sb *plugintestutil.Sandbox, env map[string]string) (solutionPath string) {
	t.Helper()
	_, stderr, exitCode := runWithoutAmbientSocketDir(t, env, "package", "plugin",
		"--name", plugintestutil.ProviderName,
		"--kind", "provider",
		"--version", "1.0.0",
		"--platform", runtime.GOOS+"/"+runtime.GOARCH+"="+sb.Binary)
	require.Equal(t, 0, exitCode, "package plugin failed: %s", stderr)

	solutionPath = filepath.Join(t.TempDir(), "solution.yaml")
	const solution = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: protocol-contract
  version: 1.0.0
bundle:
  plugins:
    - name: lifecycle-fixture
      kind: provider
      version: "1.0.0"
spec:
  resolvers:
    out:
      resolve:
        with:
          - provider: lifecycle-fixture
            inputs:
              action: echo
`
	require.NoError(t, os.WriteFile(solutionPath, []byte(solution), 0o600))
	return solutionPath
}

// A plugin a solution depends on is fetched from a catalog and started by the
// same code every solution run goes through, so a refusal there is the one most
// users meet. Its exit code is the one scripts act on.
func TestIntegration_PluginProtocolContract_CatalogPlugin(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("plugin sockets and temp-directory accounting are unix-only")
	}

	// setup publishes a fixture configured as cfg into a catalog of its own and
	// returns a function that runs the solution that depends on it.
	setup := func(t *testing.T, cfg plugintestutil.Config) (*plugintestutil.Sandbox, func(*testing.T) (stdout, stderr string, exitCode int)) {
		t.Helper()
		sb := plugintestutil.NewDetachedSandbox(t, cfg)
		env := isolatedPluginEnv(t, sb)
		solutionPath := packagePluginIntoCatalog(t, sb, env)
		return sb, func(t *testing.T) (string, string, int) {
			t.Helper()
			return runWithoutAmbientSocketDir(t, env, "run", "resolver", "-f", solutionPath, "-o", "json")
		}
	}

	t.Run("a plugin that reports version 1 fails the run with the catalog-plugin exit code", func(t *testing.T) {
		t.Parallel()
		sb, run := setup(t, plugintestutil.Config{ProtocolVersion: 1})

		stdout, stderr, exitCode := run(t)

		assert.Equal(t, exitcode.CatalogError, exitCode, "stdout: %s\nstderr: %s", stdout, stderr)
		assert.Contains(t, stderr, "registering fetched plugins:")
		assert.Contains(t, stderr, `protocol version 1 reported by plugin "lifecycle-fixture"`)
		assert.Contains(t, stderr, "provider plugins must report version 2 or later")
		assert.Contains(t, stderr, protocolUnsupportedFix)
		assert.Empty(t, strings.TrimSpace(stdout))
		sb.RequireClean(t, protocolCleanTimeout)
	})

	t.Run("a plugin whose handshake version differs fails the run with the same exit code", func(t *testing.T) {
		t.Parallel()
		sb, run := setup(t, plugintestutil.Config{HandshakeVersion: 99})

		stdout, stderr, exitCode := run(t)

		assert.Equal(t, exitcode.CatalogError, exitCode, "stdout: %s\nstderr: %s", stdout, stderr)
		assert.Contains(t, stderr, `handshake version 99 announced by plugin "lifecycle-fixture"`)
		assert.Contains(t, stderr, "does not match the version 1 this application requires of provider plugins")
		assert.Contains(t, stderr, "rebuild the plugin with a scafctl-plugin-sdk release that matches this application")
		assert.Empty(t, strings.TrimSpace(stdout))
		sb.RequireClean(t, protocolCleanTimeout)
	})

	t.Run("a plugin that reports a newer version runs", func(t *testing.T) {
		t.Parallel()
		sb, run := setup(t, plugintestutil.Config{ProtocolVersion: 4, UnknownFields: true})

		stdout, stderr, exitCode := run(t)

		require.Equal(t, 0, exitCode, "stdout: %s\nstderr: %s", stdout, stderr)
		assert.Contains(t, requireJSONObject(t, stdout), "out")
		assert.NotContains(t, stderr, protocolWarningText)
		assert.NotContains(t, stderr, "reported by plugin")
		sb.RequireClean(t, protocolCleanTimeout)
	})

	t.Run("a plugin that reports no version runs, with one warning on stderr only", func(t *testing.T) {
		t.Parallel()
		sb, run := setup(t, plugintestutil.Config{OmitProtocolVersion: true})

		stdout, stderr, exitCode := run(t)

		require.Equal(t, 0, exitCode, "stdout: %s\nstderr: %s", stdout, stderr)
		requireJSONObject(t, stdout)
		assert.Equal(t, 1, strings.Count(stderr, protocolWarningText), "stderr: %s", stderr)
		assert.NotContains(t, stdout, protocolWarningText, "the warning never reaches structured output")
		sb.RequireClean(t, protocolCleanTimeout)
	})

	t.Run("the same plugin runs once it reports a supported version", func(t *testing.T) {
		t.Parallel()
		sb, run := setup(t, plugintestutil.Config{ProtocolVersion: 1})
		_, _, refused := run(t)
		require.Equal(t, exitcode.CatalogError, refused)
		sb.RequireClean(t, protocolCleanTimeout)

		sb.SetConfig(t, plugintestutil.Config{ProtocolVersion: 2})
		stdout, stderr, exitCode := run(t)

		require.Equal(t, 0, exitCode, "stdout: %s\nstderr: %s", stdout, stderr)
		assert.Contains(t, requireJSONObject(t, stdout), "out")
		assert.Empty(t, strings.TrimSpace(stderr))
		sb.RequireClean(t, protocolCleanTimeout)
	})
}
