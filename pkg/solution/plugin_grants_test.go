// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package solution

import (
	"fmt"
	"reflect"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func repeat(entry string, n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = entry
	}
	return out
}

func TestPluginDependency_GrantProblems(t *testing.T) {
	t.Parallel()

	provider := func(mutate func(*PluginDependency)) PluginDependency {
		p := PluginDependency{Name: "deployer", Kind: PluginKindProvider, Version: "^1.0.0"}
		mutate(&p)
		return p
	}

	tests := map[string]struct {
		dep        PluginDependency
		binaryName string
		// want holds "location: substring" for each expected problem, in order.
		want []string
	}{
		"no grants": {dep: provider(func(*PluginDependency) {})},
		"valid grants": {dep: provider(func(p *PluginDependency) {
			p.Env = []string{"MYAPP_TOKEN", "MYAPP_*"}
			p.AuthHandlers = []string{"github", "gitlab-sso"}
			p.Secrets = []string{"npm-token", "mydb-*", "team.prefix.*"}
		})},
		"bad env entries": {
			dep: provider(func(p *PluginDependency) { p.Env = []string{"OK", "bad-name", "*", "A**", "1ABC"} }),
			want: []string{
				"env[1]: \"bad-name\"", "env[2]: \"*\"", "env[3]: \"A**\"", "env[4]: \"1ABC\"",
			},
		},
		"env over the limit": {
			dep:  provider(func(p *PluginDependency) { p.Env = repeat("V", MaxPluginEnvGrants+1) }),
			want: []string{fmt.Sprintf("env: at most %d entries", MaxPluginEnvGrants)},
		},
		"bad auth handler names": {
			dep: provider(func(p *PluginDependency) { p.AuthHandlers = []string{"github", "GitHub", "gcp.prod", "", "-x"} }),
			want: []string{
				"authHandlers[1]: \"GitHub\"", "authHandlers[2]: \"gcp.prod\"", "authHandlers[3]: \"\"", "authHandlers[4]: \"-x\"",
			},
		},
		"auth handlers over the limit": {
			dep:  provider(func(p *PluginDependency) { p.AuthHandlers = repeat("github", MaxPluginAuthHandlerGrants+1) }),
			want: []string{fmt.Sprintf("authHandlers: at most %d entries", MaxPluginAuthHandlerGrants)},
		},
		"malformed secret entries": {
			dep: provider(func(p *PluginDependency) {
				p.Secrets = []string{"ok", "*", "a**", "a*b", "../escape", "spaced name", ".hidden", ""}
			}),
			want: []string{
				"secrets[1]: \"*\"", "secrets[2]: \"a**\"", "secrets[3]: \"a*b\"", "secrets[4]: \"../escape\"",
				"secrets[5]: \"spaced name\"", "secrets[6]: \".hidden\"", "secrets[7]: \"\"",
			},
		},
		"secrets over the limit": {
			dep:  provider(func(p *PluginDependency) { p.Secrets = repeat("s", MaxPluginSecretGrants+1) }),
			want: []string{fmt.Sprintf("secrets: at most %d entries", MaxPluginSecretGrants)},
		},
		"internal namespace is never grantable": {
			dep: provider(func(p *PluginDependency) {
				p.Secrets = []string{"scafctl.auth.entra.refresh_token", "scafctl.*", "scafctl.", "user-secret"}
			}),
			want: []string{
				"secrets[0]: \"scafctl.auth.entra.refresh_token\" is in the reserved internal namespace \"scafctl.\"",
				"secrets[1]: \"scafctl.*\" is in the reserved internal namespace",
				"secrets[2]: \"scafctl.\" is in the reserved internal namespace",
			},
		},
		"embedder internal namespace is never grantable": {
			dep:        provider(func(p *PluginDependency) { p.Secrets = []string{"mycli.auth.github.token", "mycli.*", "mydb-*"} }),
			binaryName: "mycli",
			want: []string{
				"secrets[0]: \"mycli.auth.github.token\" is in the reserved internal namespace \"mycli.\"",
				"secrets[1]: \"mycli.*\" is in the reserved internal namespace \"mycli.\"",
			},
		},
		"the embedder prefix is only reserved for that embedder": {
			dep: provider(func(p *PluginDependency) { p.Secrets = []string{"mycli.shared-name"} }),
		},
		"grants on an auth handler plugin": {
			dep: PluginDependency{Name: "entra", Kind: PluginKindAuthHandler, Version: "^1.0.0", Secrets: []string{"x"}},
			want: []string{
				": plugin \"entra\": env, authHandlers and secrets grants are only valid on kind: provider",
			},
		},
	}

	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			problems := tt.dep.GrantProblems(tt.binaryName)
			got := make([]string, len(problems))
			for i, p := range problems {
				got[i] = p.Location() + ": " + p.Message
			}
			require.Len(t, got, len(tt.want), "problems: %v", got)
			for i, want := range tt.want {
				assert.Contains(t, got[i], want)
			}

			err := tt.dep.ValidateGrants(tt.binaryName)
			if len(tt.want) == 0 {
				assert.NoError(t, err)
			} else {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.dep.Name)
			}
		})
	}
}

func TestPluginDependency_HasGrants(t *testing.T) {
	t.Parallel()

	assert.False(t, PluginDependency{}.HasGrants())
	assert.True(t, PluginDependency{Env: []string{"A"}}.HasGrants())
	assert.True(t, PluginDependency{AuthHandlers: []string{"github"}}.HasGrants())
	assert.True(t, PluginDependency{Secrets: []string{"s"}}.HasGrants())
}

func TestPluginDependency_GrantTagsMatchLimits(t *testing.T) {
	t.Parallel()

	typ := reflect.TypeOf(PluginDependency{})
	for field, want := range map[string]int{
		"Env":          MaxPluginEnvGrants,
		"AuthHandlers": MaxPluginAuthHandlerGrants,
		"Secrets":      MaxPluginSecretGrants,
	} {
		f, ok := typ.FieldByName(field)
		require.True(t, ok, "PluginDependency has no field %s", field)
		raw, ok := f.Tag.Lookup("maxItems")
		require.True(t, ok, "%s is missing its maxItems tag", field)
		got, err := strconv.Atoi(raw)
		require.NoError(t, err)
		assert.Equal(t, want, got, "%s maxItems tag must match the runtime limit", field)
	}
}

func TestSolution_GrantsRoundTripAndValidate(t *testing.T) {
	t.Parallel()

	const yamlDoc = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: grants
  version: 1.0.0
bundle:
  plugins:
    - name: github
      kind: provider
      version: "^1.0.0"
      env: [GH_*]
      authHandlers: [github]
      secrets: [npm-token, "mydb-*"]
spec:
  resolvers:
    r:
      resolve:
        with:
          - provider: github
            inputs: {}
`

	var sol Solution
	require.NoError(t, sol.FromYAML([]byte(yamlDoc)))
	require.Len(t, sol.Bundle.Plugins, 1)
	p := sol.Bundle.Plugins[0]
	assert.Equal(t, []string{"GH_*"}, p.Env)
	assert.Equal(t, []string{"github"}, p.AuthHandlers)
	assert.Equal(t, []string{"npm-token", "mydb-*"}, p.Secrets)
	require.NoError(t, sol.Validate())

	// The grants survive a marshal/unmarshal round trip.
	out, err := sol.ToYAML()
	require.NoError(t, err)
	var back Solution
	require.NoError(t, back.FromYAML(out))
	assert.Equal(t, p.Env, back.Bundle.Plugins[0].Env)
	assert.Equal(t, p.AuthHandlers, back.Bundle.Plugins[0].AuthHandlers)
	assert.Equal(t, p.Secrets, back.Bundle.Plugins[0].Secrets)
}

func TestSolution_ValidateRejectsInvalidGrants(t *testing.T) {
	t.Parallel()

	sol := Solution{
		APIVersion: DefaultAPIVersion,
		Kind:       SolutionKind,
		Metadata:   Metadata{Name: "bad-grants"},
		Bundle: Bundle{Plugins: []PluginDependency{
			{Name: "ok", Kind: PluginKindProvider, Version: "^1.0.0", Secrets: []string{"fine"}},
			{Name: "leaky", Kind: PluginKindProvider, Version: "^1.0.0", Secrets: []string{"scafctl.*"}, Env: []string{"bad-env"}},
		}},
	}
	err := sol.Validate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "bundle.plugins[1] (leaky).secrets[0]")
	assert.Contains(t, err.Error(), "reserved internal namespace")
	assert.Contains(t, err.Error(), "bundle.plugins[1] (leaky).env[0]")
	assert.NotContains(t, err.Error(), "bundle.plugins[0]")
}
