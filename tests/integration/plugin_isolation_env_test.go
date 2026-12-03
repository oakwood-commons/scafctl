// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package integration

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/oakwood-commons/scafctl/pkg/plugin/plugintestutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// isolationHost is an isolated scafctl installation (config, cache, data and
// temp directories) with the lifecycle fixture plugin published into its local
// catalog, so a solution can declare and run the fixture like any plugin.
type isolationHost struct {
	env     map[string]string
	sandbox *plugintestutil.Sandbox
	dir     string
}

// newIsolationHost publishes the fixture as provider plugin "lifecycle-fixture"
// 1.0.0. extraConfig is appended to the host's config.yaml.
func newIsolationHost(t *testing.T, extraConfig string) *isolationHost {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("plugin sockets and temp-directory accounting are unix-only")
	}

	sandbox := plugintestutil.NewDetachedSandbox(t, plugintestutil.Config{})
	dir := t.TempDir()
	xdgConfig := filepath.Join(dir, "config")
	require.NoError(t, os.MkdirAll(filepath.Join(xdgConfig, "scafctl"), 0o700))

	configYAML := `catalogs:
  - name: local
    type: filesystem
settings:
  disableOfficialCatalog: true
  requireSecureKeyring: false
` + extraConfig
	require.NoError(t, os.WriteFile(filepath.Join(xdgConfig, "scafctl", "config.yaml"), []byte(configYAML), 0o600))

	env := map[string]string{
		"XDG_CONFIG_HOME":     xdgConfig,
		"XDG_CACHE_HOME":      filepath.Join(dir, "cache"),
		"XDG_DATA_HOME":       filepath.Join(dir, "data"),
		"SCAFCTL_SECRETS_KEY": "integration-test-key",
	}
	maps.Copy(env, sandbox.Env())

	_, stderr, exit := runScafctlWithEnv(t, env, "package", "plugin",
		"--name", plugintestutil.ProviderName,
		"--kind", "provider",
		"--version", "1.0.0",
		"--platform", runtime.GOOS+"/"+runtime.GOARCH+"="+sandbox.Binary)
	require.Equal(t, 0, exit, "publishing the fixture failed: %s", stderr)

	return &isolationHost{env: env, sandbox: sandbox, dir: dir}
}

// withEnv returns the host's subprocess environment plus extra variables.
func (h *isolationHost) withEnv(extra map[string]string) map[string]string {
	out := maps.Clone(h.env)
	maps.Copy(out, extra)
	return out
}

// writeSolution writes a solution declaring the fixture with pluginExtra
// (indented YAML lines appended to the plugin entry) and one resolver that
// calls the fixture with inputs (indented YAML lines).
func (h *isolationHost) writeSolution(t *testing.T, name, pluginExtra, inputs string) string {
	t.Helper()
	solution := fmt.Sprintf(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: %s
  version: 1.0.0
bundle:
  plugins:
    - name: %s
      kind: provider
      version: "^1.0.0"
%sspec:
  resolvers:
    probe:
      resolve:
        with:
          - provider: %s
            inputs:
%s`, name, plugintestutil.ProviderName, pluginExtra, plugintestutil.ProviderName, inputs)
	path := filepath.Join(h.dir, name+".yaml")
	require.NoError(t, os.WriteFile(path, []byte(solution), 0o600))
	return path
}

// runProbe runs the solution's "probe" resolver and returns its value.
func (h *isolationHost) runProbe(t *testing.T, solutionPath string, hostEnv map[string]string) map[string]any {
	t.Helper()
	stdout, stderr, exit := runScafctlWithEnv(t, h.withEnv(hostEnv), "run", "resolver", "-f", solutionPath, "-o", "json")
	require.Equal(t, 0, exit, "stdout: %s\nstderr: %s", stdout, stderr)
	var result map[string]map[string]any
	require.NoError(t, json.Unmarshal([]byte(stdout), &result), "stdout: %s", stdout)
	require.Contains(t, result, "probe")
	return result["probe"]
}

func envInputs() string {
	return "              action: env\n              keys: [ISOLATION_PROBE, ISOLATION_OTHER, ISOLATION_GLOBAL, PATH]\n"
}

func probeValues(t *testing.T, probe map[string]any) map[string]any {
	t.Helper()
	values, ok := probe["values"].(map[string]any)
	require.True(t, ok, "probe has no values: %v", probe)
	return values
}

// TestIntegration_PluginIsolation_EnvScopedUnderCLI runs the built CLI with a
// real plugin process and proves the environment the plugin receives is
// exactly the base allowlist plus the operator's plugins.env.allow plus the
// plugin's own bundle.plugins[].env.
func TestIntegration_PluginIsolation_EnvScopedUnderCLI(t *testing.T) {
	t.Parallel()

	hostVars := map[string]string{
		"ISOLATION_PROBE":  "probe-value",
		"ISOLATION_OTHER":  "other-value",
		"ISOLATION_GLOBAL": "global-value",
	}

	tests := map[string]struct {
		config      string
		pluginExtra string
		wantVisible []string
		wantHidden  []string
	}{
		"default sanitizes everything outside the base allowlist": {
			wantHidden: []string{"ISOLATION_PROBE", "ISOLATION_OTHER", "ISOLATION_GLOBAL"},
		},
		"per-plugin grant by exact name": {
			pluginExtra: "      env: [ISOLATION_PROBE]\n",
			wantVisible: []string{"ISOLATION_PROBE"},
			wantHidden:  []string{"ISOLATION_OTHER", "ISOLATION_GLOBAL"},
		},
		"per-plugin grant by prefix": {
			pluginExtra: "      env: [ISOLATION_*]\n",
			wantVisible: []string{"ISOLATION_PROBE", "ISOLATION_OTHER", "ISOLATION_GLOBAL"},
		},
		"operator-wide grant": {
			config:      "plugins:\n  env:\n    allow: [ISOLATION_GLOBAL]\n",
			wantVisible: []string{"ISOLATION_GLOBAL"},
			wantHidden:  []string{"ISOLATION_PROBE", "ISOLATION_OTHER"},
		},
		"operator-wide and per-plugin grants compose": {
			config:      "plugins:\n  env:\n    allow: [ISOLATION_GLOBAL]\n",
			pluginExtra: "      env: [ISOLATION_PROBE]\n",
			wantVisible: []string{"ISOLATION_GLOBAL", "ISOLATION_PROBE"},
			wantHidden:  []string{"ISOLATION_OTHER"},
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			host := newIsolationHost(t, tt.config)
			solution := host.writeSolution(t, "isolation-env", tt.pluginExtra, envInputs())

			values := probeValues(t, host.runProbe(t, solution, hostVars))

			assert.NotEmpty(t, values["PATH"], "the base allowlist always keeps PATH")
			for _, key := range tt.wantVisible {
				assert.Equal(t, hostVars[key], values[key], "%s should be visible to the plugin", key)
			}
			for _, key := range tt.wantHidden {
				assert.NotContains(t, values, key, "%s must not reach the plugin", key)
			}
			require.NotEmpty(t, host.sandbox.PIDs(), "the command started the plugin")
			host.sandbox.RequireClean(t, 10*time.Second)
		})
	}
}

// TestIntegration_PluginIsolation_MCPKeepsFullEnvironment proves the MCP
// server, an interactive host, still starts pooled plugins with the full host
// environment (SSH agent sockets, tokens), unlike every other entry point.
func TestIntegration_PluginIsolation_MCPKeepsFullEnvironment(t *testing.T) {
	t.Parallel()

	host := newIsolationHost(t, "")
	solution := host.writeSolution(t, "isolation-mcp", "", envInputs())

	initMsg := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test","version":"1.0"}}}`
	initialized := `{"jsonrpc":"2.0","method":"notifications/initialized"}`
	call, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      "preview_resolvers",
			"arguments": map[string]any{"path": solution},
		},
	})
	require.NoError(t, err)

	output := runMCPServeSession(t, host.withEnv(map[string]string{
		"ISOLATION_PROBE": "probe-value",
		"ISOLATION_OTHER": "other-value",
	}), []string{initMsg, initialized, string(call)}, 2)

	var resp struct {
		Result struct {
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
			IsError bool `json:"isError"`
		} `json:"result"`
	}
	require.NoError(t, json.Unmarshal([]byte(output), &resp), output)
	require.False(t, resp.Result.IsError, output)
	require.NotEmpty(t, resp.Result.Content)

	var preview struct {
		Resolvers map[string]struct {
			Value map[string]any `json:"value"`
		} `json:"resolvers"`
	}
	require.NoError(t, json.Unmarshal([]byte(resp.Result.Content[0].Text), &preview), resp.Result.Content[0].Text)
	require.Contains(t, preview.Resolvers, "probe", resp.Result.Content[0].Text)

	values, ok := preview.Resolvers["probe"].Value["values"].(map[string]any)
	require.True(t, ok, "probe has no values: %v", preview.Resolvers["probe"].Value)
	assert.Equal(t, "probe-value", values["ISOLATION_PROBE"], "the MCP pool keeps the full host environment")
	assert.Equal(t, "other-value", values["ISOLATION_OTHER"], "the MCP pool keeps the full host environment")
	assert.True(t, strings.Contains(fmt.Sprint(values["PATH"]), "/"), "PATH is inherited")
}
