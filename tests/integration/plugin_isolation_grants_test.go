// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package integration

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/oakwood-commons/scafctl/pkg/plugin/plugintestutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const isolationAuthConfig = `auth:
  customOAuth2:
    - name: gitlab-sso
      displayName: GitLab SSO
      authorizeUrl: https://gitlab.example.com/oauth/authorize
      tokenUrl: https://gitlab.example.com/oauth/token
      clientId: test-client
`

// writeCredentialSolution writes a solution that declares the fixture with
// pluginExtra and exposes one resolver per credential callback the fixture
// can make.
func (h *isolationHost) writeCredentialSolution(t *testing.T, name, pluginExtra string, secretNames ...string) string {
	t.Helper()
	resolvers := `    handlers:
      resolve:
        with:
          - provider: ` + plugintestutil.ProviderName + `
            inputs:
              action: list-auth-handlers
    token:
      resolve:
        with:
          - provider: ` + plugintestutil.ProviderName + `
            inputs:
              action: get-auth-token
              handler: gitlab-sso
    names:
      resolve:
        with:
          - provider: ` + plugintestutil.ProviderName + `
            inputs:
              action: list-secrets
`
	for i, secret := range secretNames {
		resolvers += fmt.Sprintf(`    secret%d:
      resolve:
        with:
          - provider: %s
            inputs:
              action: get-secret
              name: %s
`, i, plugintestutil.ProviderName, secret)
	}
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
%s`, name, plugintestutil.ProviderName, pluginExtra, resolvers)
	path := filepath.Join(h.dir, name+".yaml")
	require.NoError(t, os.WriteFile(path, []byte(solution), 0o600))
	return path
}

// runResolvers runs every resolver of the solution and returns the result map.
func (h *isolationHost) runResolvers(t *testing.T, solutionPath string) map[string]any {
	t.Helper()
	stdout, stderr, exit := runScafctlWithEnv(t, h.env, "run", "resolver", "-f", solutionPath, "-o", "json")
	require.Equal(t, 0, exit, "stdout: %s\nstderr: %s", stdout, stderr)
	var result map[string]any
	require.NoError(t, json.Unmarshal([]byte(stdout), &result), "stdout: %s", stdout)
	return result
}

func (h *isolationHost) setSecret(t *testing.T, name, value string) {
	t.Helper()
	_, stderr, exit := runScafctlWithEnv(t, h.env, "secrets", "set", name, value)
	require.Equal(t, 0, exit, "secrets set %s failed: %s", name, stderr)
}

func asMap(t *testing.T, v any) map[string]any {
	t.Helper()
	m, ok := v.(map[string]any)
	require.True(t, ok, "expected an object, got %T: %v", v, v)
	return m
}

// TestIntegration_PluginIsolation_AuthHandlerGrantsUnderCLI proves, with the
// built CLI and a real plugin process, that a provider plugin can use only
// the auth handlers its own declaration grants: the granted plugin sees the
// handler and is allowed to ask for its token, an ungranted plugin sees no
// handlers and is denied with the exact YAML that would grant it.
func TestIntegration_PluginIsolation_AuthHandlerGrantsUnderCLI(t *testing.T) {
	t.Parallel()

	host := newIsolationHost(t, isolationAuthConfig)

	granted := host.runResolvers(t, host.writeCredentialSolution(t, "granted", "      authHandlers: [gitlab-sso]\n"))
	handlers := asMap(t, granted["handlers"])
	assert.Equal(t, []any{"gitlab-sso"}, handlers["handlers"])
	token := asMap(t, granted["token"])
	assert.NotContains(t, token["error"], "not granted", "the grant must reach the token callback")
	assert.Contains(t, token["error"], "not authenticated", "the request passed the grant and failed only because nobody is logged in")

	ungranted := host.runResolvers(t, host.writeCredentialSolution(t, "ungranted", ""))
	handlers = asMap(t, ungranted["handlers"])
	assert.Empty(t, handlers["handlers"], "an ungranted plugin must not even discover handler names")
	assert.Empty(t, handlers["default"], "the default handler is hidden when it is not granted")
	token = asMap(t, ungranted["token"])
	assert.Equal(t,
		`plugin "lifecycle-fixture" is not granted auth handler "gitlab-sso": add it to bundle.plugins[name=lifecycle-fixture].authHandlers`,
		token["error"])
	assert.Empty(t, token["accessToken"])

	// A grant for a different handler does not extend to this one.
	other := host.runResolvers(t, host.writeCredentialSolution(t, "other", "      authHandlers: [github]\n"))
	token = asMap(t, other["token"])
	assert.Contains(t, token["error"], `is not granted auth handler "gitlab-sso"`)

	host.sandbox.RequireClean(t, 10*time.Second)
}

// TestIntegration_PluginIsolation_SecretGrantsUnderCLI proves the same
// default deny for user secrets: nothing without a grant, exact and prefix
// grants for exactly the matching names, and listing that shows only what the
// plugin may read. A granted secret is read by the plugin and masked in the
// resolver output.
func TestIntegration_PluginIsolation_SecretGrantsUnderCLI(t *testing.T) {
	t.Parallel()

	host := newIsolationHost(t, "")
	host.setSecret(t, "npm-token", "npm_user_secret_123")
	host.setSecret(t, "mydb-password", "db_user_secret_456")
	host.setSecret(t, "mydb-user", "db_user_789")

	deniedMsg := func(secret string) string {
		return fmt.Sprintf(`plugin "lifecycle-fixture" is not granted secret %q: add it to bundle.plugins[name=lifecycle-fixture].secrets`, secret)
	}

	// No declaration: every secret is denied and listing shows nothing.
	none := host.runResolvers(t, host.writeCredentialSolution(t, "none", "", "npm-token", "mydb-password"))
	assert.Equal(t, deniedMsg("npm-token"), asMap(t, none["secret0"])["error"])
	assert.Equal(t, deniedMsg("mydb-password"), asMap(t, none["secret1"])["error"])
	assert.Empty(t, asMap(t, none["names"])["names"])

	// Exact grant: the named secret is read (and masked), its sibling is not.
	exact := host.runResolvers(t, host.writeCredentialSolution(t, "exact", "      secrets: [npm-token]\n", "npm-token", "mydb-password"))
	assert.Equal(t, "[REDACTED]", exact["secret0"], "the plugin read the secret and the host masked it")
	assert.Equal(t, deniedMsg("mydb-password"), asMap(t, exact["secret1"])["error"])
	assert.Equal(t, []any{"npm-token"}, asMap(t, exact["names"])["names"])

	// Prefix grant: every matching name, nothing else.
	prefix := host.runResolvers(t, host.writeCredentialSolution(t, "prefix", "      secrets: [\"mydb-*\"]\n", "mydb-password", "npm-token"))
	assert.Equal(t, "[REDACTED]", prefix["secret0"])
	assert.Equal(t, deniedMsg("npm-token"), asMap(t, prefix["secret1"])["error"])
	assert.ElementsMatch(t, []any{"mydb-password", "mydb-user"}, asMap(t, prefix["names"])["names"])

	host.sandbox.RequireClean(t, 10*time.Second)
}
