// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/oakwood-commons/scafctl/pkg/plugin/plugintestutil"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// runEnvAction starts the fixture under opts and asks it to report the values
// of the given environment variables. It returns the raw values map the
// plugin process observed.
func runEnvAction(tb testing.TB, sandbox *plugintestutil.Sandbox, opts []ClientOption, keys ...string) map[string]string {
	tb.Helper()
	ctx := context.Background()
	client, err := NewClient(sandbox.Binary, opts...)
	require.NoError(tb, err)
	defer client.Kill()

	out, err := client.ExecuteProvider(ctx, plugintestutil.ProviderName, map[string]any{
		"action": plugintestutil.ActionEnv,
		"keys":   keys,
	})
	require.NoError(tb, err)

	var payload struct {
		Values map[string]string `json:"values"`
	}
	raw, ok := out.Data.(map[string]any)
	require.True(tb, ok, "fixture output should decode to a map, got %T", out.Data)
	values, _ := raw["values"].(map[string]any)
	payload.Values = make(map[string]string, len(values))
	for k, v := range values {
		payload.Values[k], _ = v.(string)
	}
	return payload.Values
}

// TestRealBinary_EnvSanitizedByDefault proves the default-deny environment
// against a real plugin process: an unsanitized spawn sees the host variable,
// the default (grantless) spawn does not, and a granted spawn does again.
func TestRealBinary_EnvSanitizedByDefault(t *testing.T) {
	if testing.Short() {
		t.Skip("requires go build + real process")
	}
	t.Setenv("ISOLATION_PROBE", "present")
	t.Setenv("ISOLATION_OTHER", "present")

	sandbox := plugintestutil.NewDetachedSandbox(t, plugintestutil.Config{})
	t.Setenv("TMPDIR", sandbox.Dir)

	// Unsanitized (MCP-style) spawn: full host environment.
	v := runEnvAction(t, sandbox, nil, "ISOLATION_PROBE", "ISOLATION_OTHER", "PATH")
	assert.Equal(t, "present", v["ISOLATION_PROBE"], "an unsanitized spawn must see the host variable")
	assert.Equal(t, "present", v["ISOLATION_OTHER"])
	assert.NotEmpty(t, v["PATH"])

	// Default spawn: sanitized, nothing granted.
	v = runEnvAction(t, sandbox, []ClientOption{WithSanitizedEnv()}, "ISOLATION_PROBE", "ISOLATION_OTHER", "PATH")
	assert.Empty(t, v["ISOLATION_PROBE"], "a sanitized spawn must not see an ungranted host variable")
	assert.Empty(t, v["ISOLATION_OTHER"])
	assert.NotEmpty(t, v["PATH"], "the base allowlist keeps PATH")

	// Granted spawn: the plugin's own declaration widens the allowlist.
	v = runEnvAction(t, sandbox, []ClientOption{
		WithSanitizedEnv(),
		WithEnvGrants("ISOLATION_PROBE"),
	}, "ISOLATION_PROBE", "ISOLATION_OTHER", "PATH")
	assert.Equal(t, "present", v["ISOLATION_PROBE"])
	assert.Empty(t, v["ISOLATION_OTHER"], "a granted pattern must not leak sibling variables")

	sandbox.RequireClean(t, 5*time.Second)
}

// TestRealBinary_EnvPrefixGrant proves a trailing-'*' grant hands the plugin
// every matching variable.
func TestRealBinary_EnvPrefixGrant(t *testing.T) {
	if testing.Short() {
		t.Skip("requires go build + real process")
	}
	t.Setenv("ISOLATION_A", "a")
	t.Setenv("ISOLATION_B", "b")
	t.Setenv("UNRELATED", "x")

	sandbox := plugintestutil.NewDetachedSandbox(t, plugintestutil.Config{})
	t.Setenv("TMPDIR", sandbox.Dir)

	v := runEnvAction(t, sandbox, []ClientOption{
		WithSanitizedEnv(),
		WithEnvGrants("ISOLATION_*"),
	}, "ISOLATION_A", "ISOLATION_B", "UNRELATED")
	assert.Equal(t, "a", v["ISOLATION_A"])
	assert.Equal(t, "b", v["ISOLATION_B"])
	assert.Empty(t, v["UNRELATED"])

	sandbox.RequireClean(t, 5*time.Second)
}

// TestRealBinary_PoolEnvScopedByDeclaration proves a serve-style pool
// applies the per-plugin environment grants of the dependency that caused
// the spawn: one pooled plugin sees only what its declaration granted, and a
// second plugin with a different grant sees a different slice.
func TestRealBinary_PoolEnvScopedByDeclaration(t *testing.T) {
	if testing.Short() {
		t.Skip("requires go build + real process")
	}
	t.Setenv("ISOLATION_A", "a")
	t.Setenv("ISOLATION_B", "b")

	sandbox := plugintestutil.NewDetachedSandbox(t, plugintestutil.Config{})
	t.Setenv("TMPDIR", sandbox.Dir)

	// Pool needs a fetcher, and the fixture is not in any catalog. Instead of
	// a full fetch path, drive the same composition the pool uses: the
	// buildSpawnClientOpts slice plus GrantClientOptions for the dep. That is
	// exactly what Pool.spawn assembles; asserting the composed options here
	// keeps the test hermetic while the real fetch path is covered by the
	// solution integration tests.
	base := buildSpawnClientOpts(true, nil)
	depA := solution.PluginDependency{
		Name:    "plugin-a",
		Kind:    solution.PluginKindProvider,
		Version: "latest",
		Env:     []string{"ISOLATION_A"},
	}
	depB := solution.PluginDependency{Name: "plugin-b", Kind: solution.PluginKindProvider}

	optsA := append(slices.Clone(base), GrantClientOptions(depA, "")...)
	optsB := append(slices.Clone(base), GrantClientOptions(depB, "")...)

	vA := runEnvAction(t, sandbox, optsA, "ISOLATION_A", "ISOLATION_B")
	assert.Equal(t, "a", vA["ISOLATION_A"], "plugin A must see its declared env grant")
	assert.Empty(t, vA["ISOLATION_B"], "plugin A must not see variables only granted elsewhere")

	vB := runEnvAction(t, sandbox, optsB, "ISOLATION_A", "ISOLATION_B")
	assert.Empty(t, vB["ISOLATION_A"])
	assert.Empty(t, vB["ISOLATION_B"])

	sandbox.RequireClean(t, 5*time.Second)
}
