// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"context"
	"strings"

	"github.com/oakwood-commons/scafctl/pkg/config"
)

// envGrantMatches reports whether name is granted by entry: either an exact
// match or, when entry ends in '*', name starts with the prefix before the
// star.
func envGrantMatches(entry, name string) bool {
	if prefix, ok := strings.CutSuffix(entry, "*"); ok {
		return strings.HasPrefix(name, prefix)
	}
	return entry == name
}

// envGranted reports whether name matches any grant entry.
func envGranted(entries []string, name string) bool {
	for _, entry := range entries {
		if envGrantMatches(entry, name) {
			return true
		}
	}
	return false
}

// composePluginEnv filters environ down to the variables visible to a
// sanitized provider plugin process: variables matching the base allowlist
// extended with the granted patterns (global config grants and the plugin's
// own declaration, either of which may be nil). Matching is case-sensitive
// against the exact variable name. The returned slice preserves environ's
// order and includes a variable at most as often as environ itself does.
func composePluginEnv(globalGrants, pluginGrants, environ []string) []string {
	extra := make([]string, 0, len(globalGrants)+len(pluginGrants))
	extra = append(extra, globalGrants...)
	extra = append(extra, pluginGrants...)
	if len(extra) == 0 {
		env := make([]string, 0, len(safeEnvKeys))
		for _, kv := range environ {
			if key, _, ok := strings.Cut(kv, "="); ok && safeEnvKeys[key] {
				env = append(env, kv)
			}
		}
		return env
	}
	// A prefix grant implies every matching variable, but an exact grant for
	// a variable the host does not set contributes nothing.
	env := make([]string, 0, len(safeEnvKeys)+len(extra))
	for _, kv := range environ {
		key, _, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		if safeEnvKeys[key] || envGranted(extra, key) {
			env = append(env, kv)
		}
	}
	return env
}

// EnvGrantOptions returns the client option carrying the operator-wide
// environment grants from cfg's plugins.env.allow, or nil when cfg is nil or
// grants nothing. The grants widen the environment only of plugin processes
// started with a sanitized environment.
func EnvGrantOptions(cfg *config.Config) []ClientOption {
	if cfg == nil || len(cfg.Plugins.Env.Allow) == 0 {
		return nil
	}
	return []ClientOption{WithEnvGrants(cfg.Plugins.Env.Allow...)}
}

// SanitizedEnvOptions returns the client options that give a provider plugin
// process the default sanitized environment: WithSanitizedEnv plus the
// operator-wide grants from the configuration carried by ctx. Every spawn
// site that is not an interactive host (the one-shot CLI, the API server's
// pools and preload, helper providers such as kubeconfig) composes its
// options with it.
func SanitizedEnvOptions(ctx context.Context) []ClientOption {
	return append([]ClientOption{WithSanitizedEnv()}, EnvGrantOptions(config.FromContext(ctx))...)
}
