// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"slices"

	"github.com/oakwood-commons/scafctl/pkg/solution"
)

// GrantClientOptions derives the per-plugin credential grant client options
// from a provider plugin declaration: environment grants (consumed only when
// the plugin's environment is sanitized), auth handler grants, and user
// secret grants. A non-provider dependency yields no options: auth-handler
// plugins are scoped by the host (WithSecretScope) and no other kind spawns
// a client. nameForMessages overrides dep's name in denial messages so pool
// and one-shot paths can pass the name the user wrote; empty uses
// dep.Name.
func GrantClientOptions(dep solution.PluginDependency, nameForMessages string) []ClientOption {
	if dep.Kind != solution.PluginKindProvider {
		return nil
	}
	name := nameForMessages
	if name == "" {
		name = dep.Name
	}
	var opts []ClientOption
	if len(dep.Env) > 0 {
		opts = append(opts, WithEnvGrants(dep.Env...))
	}
	// Always materialize the credential grant options for provider clients so
	// the host applies default deny even when the declaration lists nothing.
	opts = append(opts,
		WithAuthHandlerGrants(name, slices.Clone(dep.AuthHandlers)),
		WithSecretGrants(name, slices.Clone(dep.Secrets)),
	)
	return opts
}
