// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package solutionprovider

import (
	"context"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/provider/official"
	"github.com/oakwood-commons/scafctl/pkg/runmode"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAttachAPIChildRuntimePolicy_DeniesAndEnforcesAllowlist(t *testing.T) {
	t.Parallel()

	deny := plugin.NewDenyPolicy(plugin.DeniedPlugin("official/exec"))
	assert.True(t, IsProviderDenied(deny, "exec", official.CatalogName))
	assert.False(t, IsProviderDenied(deny, "hcl", official.CatalogName))

	filtered := FilterOfficialProvidersForPolicy(official.NewRegistry(), deny)
	_, hasExec := filtered.Get("exec")
	assert.False(t, hasExec)

	cfg := &config.Config{}
	cfg.APIServer.Plugins.AllowExternal = true
	cfg.APIServer.Plugins.AllowedCatalogs = []string{"official"}
	cfg.APIServer.Plugins.AllowedPlugins = []string{"official/hcl"}

	ctx, release := AttachAPIChildRuntimePolicy(runmode.WithMode(context.Background(), runmode.API), APIChildPolicyOptions{
		Config:     cfg,
		DenyPolicy: deny,
	})
	if release != nil {
		defer release()
	}

	pol := ChildRuntimePolicyFromContext(ctx)
	require.NotNil(t, pol)

	err := pol.CheckDependency(solution.PluginDependency{Name: "exec", Kind: solution.PluginKindProvider}, true)
	require.ErrorIs(t, err, plugin.ErrPluginDenied)

	err = pol.CheckDependency(solution.PluginDependency{Name: "hcl", Kind: solution.PluginKindProvider}, false)
	require.NoError(t, err)

	err = pol.CheckDependency(solution.PluginDependency{Name: "other/git", Kind: solution.PluginKindProvider}, false)
	require.ErrorIs(t, err, plugin.ErrPluginNotAllowed)
}

func TestIsProviderDenied_RepatriatedBuiltinCompat(t *testing.T) {
	t.Parallel()

	defDeny, err := plugin.BuildDenyPolicy(nil, nil)
	require.NoError(t, err)
	assert.True(t, IsProviderDenied(defDeny, "exec", "builtin"))
	assert.True(t, IsProviderDenied(defDeny, "exec", ""))
	assert.False(t, IsProviderDenied(defDeny, "identity", "builtin"))

	allowOfficial, err := plugin.BuildDenyPolicy(nil, []string{"official/exec"})
	require.NoError(t, err)
	assert.False(t, IsProviderDenied(allowOfficial, "exec", "builtin"))

	allowBuiltin, err := plugin.BuildDenyPolicy(nil, []string{"builtin/exec"})
	require.NoError(t, err)
	assert.False(t, IsProviderDenied(allowBuiltin, "exec", "builtin"))

	allowBare, err := plugin.BuildDenyPolicy(nil, []string{"exec"})
	require.NoError(t, err)
	assert.False(t, IsProviderDenied(allowBare, "exec", "builtin"))

	denyOfficial, err := plugin.BuildDenyPolicy([]string{"official/exec", "official/git", "official/identity"}, nil)
	require.NoError(t, err)
	assert.True(t, IsProviderDenied(denyOfficial, "exec", "builtin"))
	assert.True(t, IsProviderDenied(denyOfficial, "identity", "builtin"))
	assert.True(t, IsProviderDenied(denyOfficial, "git", official.CatalogName))
}
