// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package solutionprovider

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/solution"
)

func TestChildSpawnOptions(t *testing.T) {
	t.Setenv("PATH", "/usr/bin")
	t.Setenv("GITHUB_TOKEN", "secret")

	declared := solution.PluginDependency{
		Name: "deployer", Kind: solution.PluginKindProvider, Version: "latest",
		AuthHandlers: []string{"github"}, Secrets: []string{"npm-*"},
	}

	tests := []struct {
		name         string
		clientOpts   []plugin.ClientOption
		declaration  *solution.PluginDependency
		wantHandlers []string
		wantSecrets  []string
	}{
		{
			name: "no host options",
		},
		{
			name:       "host options that already sanitize the environment still start credentials default deny",
			clientOpts: []plugin.ClientOption{plugin.WithSanitizedEnv()},
		},
		{
			name:         "grants carried by the host options replace the defaults",
			clientOpts:   []plugin.ClientOption{plugin.WithSanitizedEnv(), plugin.WithAuthHandlerGrants("deployer", []string{"entra"}), plugin.WithSecretGrants("deployer", []string{"db-*"})},
			wantHandlers: []string{"entra"},
			wantSecrets:  []string{"db-*"},
		},
		{
			name:         "the declaration's grants, added afterwards, replace everything",
			clientOpts:   []plugin.ClientOption{plugin.WithSanitizedEnv(), plugin.WithAuthHandlerGrants("deployer", []string{"entra"})},
			declaration:  &declared,
			wantHandlers: []string{"github"},
			wantSecrets:  []string{"npm-*"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts := childSpawnOptions(testContext(), tt.clientOpts)
			if tt.declaration != nil {
				opts = append(opts, plugin.GrantClientOptions(*tt.declaration, "")...)
			}

			deps := plugin.EffectiveProviderHostDeps(&plugin.HostServiceDeps{}, opts...)
			require.NotNil(t, deps)
			assert.NotNil(t, deps.AllowedAuthHandlers, "an empty grant set must stay non-nil: nil would mean unrestricted")
			assert.NotNil(t, deps.AllowedSecretPatterns, "an empty grant set must stay non-nil: nil would mean unrestricted")
			assert.ElementsMatch(t, tt.wantHandlers, deps.AllowedAuthHandlers)
			assert.ElementsMatch(t, tt.wantSecrets, deps.AllowedSecretPatterns)

			env, sanitized := plugin.SpawnEnvironment(opts...)
			require.True(t, sanitized, "a child provider never inherits the host environment")
			assert.Contains(t, env, "PATH=/usr/bin")
			assert.NotContains(t, env, "GITHUB_TOKEN=secret")
		})
	}
}

// TestChildSpawnOptions_DoesNotMutateTheCallersOptions keeps the host's shared
// option slice intact: concurrent child spawns share it, so each composition
// builds its own slice and never writes into the caller's spare capacity.
func TestChildSpawnOptions_DoesNotMutateTheCallersOptions(t *testing.T) {
	hostOpts := make([]plugin.ClientOption, 1, 8)
	hostOpts[0] = plugin.WithSanitizedEnv()

	first := childSpawnOptions(testContext(), hostOpts)
	second := childSpawnOptions(testContext(), hostOpts)

	assert.Len(t, hostOpts, 1)
	assert.Len(t, first, len(second))
	assert.Nil(t, hostOpts[:2][1], "the caller's spare capacity must stay unwritten")
}
