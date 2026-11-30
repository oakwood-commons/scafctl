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
	assert.False(t, IsProviderDenied(deny, "git", official.CatalogName))

	filtered := FilterOfficialProvidersForPolicy(official.NewRegistry(), deny)
	_, hasExec := filtered.Get("exec")
	assert.False(t, hasExec)

	cfg := &config.Config{}
	cfg.APIServer.Plugins.AllowExternal = true
	cfg.APIServer.Plugins.AllowedCatalogs = []string{"official"}
	cfg.APIServer.Plugins.AllowedPlugins = []string{"official/git"}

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

	err = pol.CheckDependency(solution.PluginDependency{Name: "git", Kind: solution.PluginKindProvider}, false)
	require.NoError(t, err)

	err = pol.CheckDependency(solution.PluginDependency{Name: "other/git", Kind: solution.PluginKindProvider}, false)
	require.ErrorIs(t, err, plugin.ErrPluginNotAllowed)
}
