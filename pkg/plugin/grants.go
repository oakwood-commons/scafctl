// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"context"
	"errors"
	"slices"

	"github.com/oakwood-commons/scafctl/pkg/solution"
)

// ErrPluginGrantsConflict is returned by a plugin pool when a request needs a
// plugin with environment, auth handler or secret grants other than those of
// the process that is already running it, and that process is still serving
// other requests. A pooled process carries the grants it was started with for
// its whole life and is shared by every request that uses the plugin, so it is
// reused only by requests whose declaration grants exactly the same things; an
// idle process is replaced, a busy one is never handed to a request with
// different grants.
var ErrPluginGrantsConflict = errors.New("plugin is in use with different grants")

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

// grantSet returns the sorted, de-duplicated entries of list, so two lists
// compare equal regardless of order and repetition.
func grantSet(list []string) []string {
	if len(list) == 0 {
		return nil
	}
	set := slices.Clone(list)
	slices.Sort(set)
	return slices.Compact(set)
}

// sameGrants reports whether two declarations grant a plugin the same
// environment variables, auth handlers and secrets. Order and repetition do
// not matter.
func sameGrants(a, b solution.PluginDependency) bool {
	return slices.Equal(grantSet(a.Env), grantSet(b.Env)) &&
		slices.Equal(grantSet(a.AuthHandlers), grantSet(b.AuthHandlers)) &&
		slices.Equal(grantSet(a.Secrets), grantSet(b.Secrets))
}

// SameGrants reports whether two plugin dependency declarations grant a
// plugin the same environment variables, auth handlers and secrets (order and
// repetition do not matter). It is the exported form of the comparison the
// pools use to decide whether a process may be reused, for callers outside
// this package that must decide whether to reuse an already-running provider
// instance for a declaration -- for example a nested solution deciding whether
// it may inherit a provider its parent resolved. It always compares env
// grants; a pool that does not sanitize environments ignores them, and such a
// pool exposes that through its GrantsMatch method, which callers holding a
// pool instance should prefer.
func SameGrants(a, b solution.PluginDependency) bool {
	return sameGrants(a, b)
}

// sameGrantsIgnoringEnv is sameGrants without the environment comparison, for
// a pool whose spawned plugins are not environment-sanitized (sanitizeEnv
// false, as mcp serve configures): every plugin there inherits the full host
// environment regardless of what a declaration's env list says, so that list
// has no effect on the running process and two declarations that differ only
// in Env are still the same grants for reuse and conflict purposes.
func sameGrantsIgnoringEnv(a, b solution.PluginDependency) bool {
	return slices.Equal(grantSet(a.AuthHandlers), grantSet(b.AuthHandlers)) &&
		slices.Equal(grantSet(a.Secrets), grantSet(b.Secrets))
}

// providerSpawnOptions returns the client options a plugin pool starts a
// provider plugin with: default-deny credentials (DenyCredentialOptions), then
// the pool's own options (see buildSpawnClientOpts). The declaration's
// GrantClientOptions, appended after by the pool, replace the empty credential
// sets with the plugin's own grants, so a spawn path that forgets to append
// them is still default deny.
func providerSpawnOptions(sanitize bool, extraOpts []ClientOption) []ClientOption {
	return slices.Concat(DenyCredentialOptions(), buildSpawnClientOpts(sanitize, extraOpts))
}
