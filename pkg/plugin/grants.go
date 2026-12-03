// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"context"
	"slices"

	"github.com/oakwood-commons/scafctl/pkg/solution"
)

// GrantClientOptions derives the per-plugin credential grant client options
// from a provider plugin declaration: environment grants (consumed only when
// the plugin's environment is sanitized), auth handler grants, and user
// secret grants. A non-provider dependency yields no options: auth-handler
// plugins are scoped by the host (WithSecretScope) and no other kind spawns
// a client. nameForMessages overrides dep's name in denial messages so pool
// and one-shot paths can pass the name the user wrote; empty uses the
// declaration's local name.
func GrantClientOptions(dep solution.PluginDependency, nameForMessages string) []ClientOption {
	if dep.Kind != solution.PluginKindProvider {
		return nil
	}
	name := nameForMessages
	if name == "" {
		name = dep.LocalName()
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

// DenyCredentialOptions returns the client options that deny a provider plugin
// every auth handler and every user secret: an empty (non-nil) grant set for
// each. A declaration's GrantClientOptions, applied after these, replaces the
// empty sets with the plugin's own grants. Without any grant option a client
// keeps whatever its HostServiceDeps say (nil is unrestricted), which stays
// the embedder's choice for clients it composes itself.
func DenyCredentialOptions() []ClientOption {
	return []ClientOption{
		WithAuthHandlerGrants("", []string{}),
		WithSecretGrants("", []string{}),
	}
}

// ProviderClientOptions returns the client options for a provider plugin the
// host starts on its own behalf, before any declaration's grants: the
// sanitized environment with the operator-wide grants (SanitizedEnvOptions)
// and default-deny credentials (DenyCredentialOptions). Every host spawn site
// that has no declaration to derive grants from composes its options with it;
// sites that do have one append GrantClientOptions after it.
func ProviderClientOptions(ctx context.Context) []ClientOption {
	return append(SanitizedEnvOptions(ctx), DenyCredentialOptions()...)
}

// EffectiveProviderHostDeps returns the HostServiceDeps a provider plugin
// client built with opts would give its plugin: src with the client's grant
// options applied (read-only secrets, the reserved internal namespaces denied,
// and any auth handler or secret grant set). It lets callers and tests verify
// option composition, for example that a spawn site is default deny, without
// starting a plugin process. It returns nil when src is nil.
func EffectiveProviderHostDeps(src *HostServiceDeps, opts ...ClientOption) *HostServiceDeps {
	return providerPluginHostDeps(src, resolveClientOptions(opts))
}
