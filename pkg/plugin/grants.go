// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"github.com/oakwood-commons/scafctl/pkg/solution"
)

// GrantClientOptions derives the per-plugin grant client options from a
// provider plugin declaration: the environment grants a sanitized plugin
// process additionally receives (bundle.plugins[].env). A non-provider
// dependency yields no options: auth-handler plugins are scoped by the host
// and no other kind spawns a client. nameForMessages is reserved for
// messages that name the plugin; empty uses dep.Name.
func GrantClientOptions(dep solution.PluginDependency, _ string) []ClientOption {
	if dep.Kind != solution.PluginKindProvider {
		return nil
	}
	var opts []ClientOption
	if len(dep.Env) > 0 {
		opts = append(opts, WithEnvGrants(dep.Env...))
	}
	return opts
}
