// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"context"
	"testing"
	"time"

	"github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/plugin/plugintestutil"
	"github.com/oakwood-commons/scafctl/pkg/secrets"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// runHostAction starts the fixture under opts and performs one HostService
// callback action, returning the envelope the fixture produced.
func runHostAction(tb testing.TB, sandbox *plugintestutil.Sandbox, opts []ClientOption, action string, input map[string]any) map[string]any {
	tb.Helper()
	if input == nil {
		input = map[string]any{}
	}
	input["action"] = action

	client, err := NewClient(sandbox.Binary, opts...)
	require.NoError(tb, err)
	defer client.Kill()

	// The production flow configures every provider it serves (the pool and
	// RegisterFetchedPlugins both do), which is what hands the plugin the
	// HostService broker ID. Without it the fixture cannot call back.
	require.NoError(tb, client.ConfigureProvider(context.Background(), plugintestutil.ProviderName, ProviderConfig{}))

	out, err := client.ExecuteProvider(context.Background(), plugintestutil.ProviderName, input)
	require.NoError(tb, err)
	data, ok := out.Data.(map[string]any)
	require.True(tb, ok, "fixture output should decode to a map, got %T", out.Data)
	return data
}

// TestRealBinary_AuthHandlerGrants proves the D3 default-deny with a real
// plugin process on both sides of the gRPC callback: plugin A (granted
// "github") mints a token, plugin B (ungranted) is denied with the exact YAML
// to add, and ListAuthHandlers reports only the granted set per plugin.
func TestRealBinary_AuthHandlerGrants(t *testing.T) {
	if testing.Short() {
		t.Skip("requires go build + real process")
	}

	reg := auth.NewRegistry()
	gh := auth.NewMockHandler("github")
	gh.GetTokenResult = &auth.Token{
		AccessToken: "gho_real_binary_token",
		TokenType:   "Bearer",
		ExpiresAt:   time.Now().Add(time.Hour),
	}
	require.NoError(t, reg.Register(gh))
	require.NoError(t, reg.Register(auth.NewMockHandler("entra")))

	store := secrets.NewMockStore()
	ctx := context.Background()
	ctx = auth.WithRegistry(ctx, reg)
	ctx = secrets.WithStore(ctx, store)

	base := AuthClientOptsFromContext(ctx)

	sandbox := plugintestutil.NewDetachedSandbox(t, plugintestutil.Config{})
	t.Setenv("TMPDIR", sandbox.Dir)

	depA := solution.PluginDependency{
		Name:         "deployer",
		Kind:         solution.PluginKindProvider,
		Version:      "latest",
		AuthHandlers: []string{"github"},
	}
	depB := solution.PluginDependency{
		Name:    "reporter",
		Kind:    solution.PluginKindProvider,
		Version: "latest",
	}
	optsA := append(slicesClone(base), GrantClientOptions(depA, "")...)
	optsB := append(slicesClone(base), GrantClientOptions(depB, "")...)

	// Plugin A: granted handler serves a placeholder (no live registry mock
	// token needed -- placeholder mode is not active here, so the mock
	// handler serves its token).
	out := runHostAction(t, sandbox, optsA, plugintestutil.ActionAuthToken, map[string]any{
		"handler": "github",
	})
	assert.Empty(t, out["error"], "granted handler must serve the token")
	assert.NotEmpty(t, out["accessToken"], "granted handler must serve a token")

	// Plugin A: ListAuthHandlers shows only the granted handler.
	out = runHostAction(t, sandbox, optsA, plugintestutil.ActionAuthHandlers, nil)
	require.Nil(t, out["error"])
	assert.ElementsMatch(t, []any{"github"}, out["handlers"].([]any))

	// Plugin B: ungranted -- denied with the exact YAML to add.
	out = runHostAction(t, sandbox, optsB, plugintestutil.ActionAuthToken, map[string]any{
		"handler": "github",
	})
	errMsg, _ := out["error"].(string)
	assert.Equal(t,
		`plugin "reporter" is not granted auth handler "github": add it to bundle.plugins[name=reporter].authHandlers`,
		errMsg)

	// Plugin B: ListAuthHandlers reports nothing at all.
	out = runHostAction(t, sandbox, optsB, plugintestutil.ActionAuthHandlers, nil)
	handlers, _ := out["handlers"].([]any)
	assert.Empty(t, handlers)

	sandbox.RequireClean(t, 5*time.Second)
}

// TestRealBinary_SecretGrants proves the D4 default-deny with a real plugin
// process: deny-all by default, exact-name and prefix grants, internal
// prefixes never grantable, and one plugin cannot read what only the other
// is granted.
func TestRealBinary_SecretGrants(t *testing.T) {
	if testing.Short() {
		t.Skip("requires go build + real process")
	}

	reg := auth.NewRegistry()
	store := secrets.NewMockStore()
	store.Data["npm-token"] = []byte("npm_user_secret_123")
	store.Data["mydb-password"] = []byte("db_user_secret_456")
	store.Data["mydb-user"] = []byte("db_user")
	store.Data["scafctl.auth.entra.refresh_token"] = []byte("internal_entra_refresh")

	ctx := context.Background()
	ctx = auth.WithRegistry(ctx, reg)
	ctx = secrets.WithStore(ctx, store)
	base := AuthClientOptsFromContext(ctx)

	sandbox := plugintestutil.NewDetachedSandbox(t, plugintestutil.Config{})
	t.Setenv("TMPDIR", sandbox.Dir)

	// Default: provider plugin with no declaration sees no user secrets.
	depNone := solution.PluginDependency{Name: "bare", Kind: solution.PluginKindProvider}
	out := runHostAction(t, sandbox, append(slicesClone(base), GrantClientOptions(depNone, "")...),
		plugintestutil.ActionSecret, map[string]any{"name": "npm-token"})
	assert.Contains(t, out["error"], `plugin "bare" is not granted secret "npm-token"`)

	// Exact-name grant serves the secret; the sibling is still denied.
	depExact := solution.PluginDependency{
		Name:    "deployer",
		Kind:    solution.PluginKindProvider,
		Secrets: []string{"npm-token"},
	}
	optsExact := append(slicesClone(base), GrantClientOptions(depExact, "")...)
	out = runHostAction(t, sandbox, optsExact, plugintestutil.ActionSecret, map[string]any{"name": "npm-token"})
	assert.Empty(t, out["error"])
	assert.Equal(t, "npm_user_secret_123", out["value"])
	out = runHostAction(t, sandbox, optsExact, plugintestutil.ActionSecret, map[string]any{"name": "mydb-password"})
	assert.Contains(t, out["error"], `plugin "deployer" is not granted secret "mydb-password"`)

	// Prefix grant serves every matching name.
	depPrefix := solution.PluginDependency{
		Name:    "reporter",
		Kind:    solution.PluginKindProvider,
		Secrets: []string{"mydb-*"},
	}
	optsPrefix := append(slicesClone(base), GrantClientOptions(depPrefix, "")...)
	out = runHostAction(t, sandbox, optsPrefix, plugintestutil.ActionSecret, map[string]any{"name": "mydb-password"})
	assert.Empty(t, out["error"])
	assert.Equal(t, "db_user_secret_456", out["value"])
	out = runHostAction(t, sandbox, optsPrefix, plugintestutil.ActionSecrets, nil)
	names, _ := out["names"].([]any)
	strNames := make([]string, 0, len(names))
	for _, n := range names {
		s, _ := n.(string)
		strNames = append(strNames, s)
	}
	assert.ElementsMatch(t, []string{"mydb-password", "mydb-user"}, strNames, "ListSecrets reports exactly the granted names")

	// Internal namespace stays denied even when "granted".
	depInternal := solution.PluginDependency{
		Name:    "leaky",
		Kind:    solution.PluginKindProvider,
		Secrets: []string{"scafctl.*"},
	}
	out = runHostAction(t, sandbox, append(slicesClone(base), GrantClientOptions(depInternal, "")...),
		plugintestutil.ActionSecret, map[string]any{"name": "scafctl.auth.entra.refresh_token"})
	assert.Contains(t, out["error"], "reserved internal namespace")

	sandbox.RequireClean(t, 5*time.Second)
}

// TestRealBinary_SecretIsolationBetweenPlugins proves a secret granted only
// to plugin A is unreadable by plugin B even when B has other grants.
func TestRealBinary_SecretIsolationBetweenPlugins(t *testing.T) {
	if testing.Short() {
		t.Skip("requires go build + real process")
	}

	reg := auth.NewRegistry()
	store := secrets.NewMockStore()
	store.Data["deploy-key"] = []byte("deploy_secret")
	store.Data["report-key"] = []byte("report_secret")

	ctx := context.Background()
	ctx = auth.WithRegistry(ctx, reg)
	ctx = secrets.WithStore(ctx, store)
	base := AuthClientOptsFromContext(ctx)

	sandbox := plugintestutil.NewDetachedSandbox(t, plugintestutil.Config{})
	t.Setenv("TMPDIR", sandbox.Dir)

	depA := solution.PluginDependency{Name: "deployer", Kind: solution.PluginKindProvider, Secrets: []string{"deploy-key"}}
	depB := solution.PluginDependency{Name: "reporter", Kind: solution.PluginKindProvider, Secrets: []string{"report-key"}}

	out := runHostAction(t, sandbox, append(slicesClone(base), GrantClientOptions(depA, "")...),
		plugintestutil.ActionSecret, map[string]any{"name": "deploy-key"})
	assert.Equal(t, "deploy_secret", out["value"])

	out = runHostAction(t, sandbox, append(slicesClone(base), GrantClientOptions(depB, "")...),
		plugintestutil.ActionSecret, map[string]any{"name": "deploy-key"})
	assert.Contains(t, out["error"], `plugin "reporter" is not granted secret "deploy-key"`)

	sandbox.RequireClean(t, 5*time.Second)
}

func slicesClone[T any](s []T) []T { return append([]T(nil), s...) }
