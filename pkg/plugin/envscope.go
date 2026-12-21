// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"context"
	"runtime"
	"slices"
	"strings"

	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/httpc"
)

// foldEnvNames reports whether environment variable names compare without
// regard to case on this platform: Windows treats Path and PATH as one
// variable and spells many names in mixed case.
func foldEnvNames() bool {
	return runtime.GOOS == "windows"
}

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
// own declaration, either of which may be nil). Names match case-sensitively,
// except on Windows where they match without regard to case. The returned
// slice preserves environ's order and includes a variable at most as often as
// environ itself does.
func composePluginEnv(globalGrants, pluginGrants, environ []string) []string {
	return composeEnv(globalGrants, pluginGrants, environ, foldEnvNames())
}

// composeEnv is composePluginEnv with the platform's name-folding rule made
// explicit. When fold is set, names and grant entries are compared in upper
// case; the base allowlist is spelled in upper case.
func composeEnv(globalGrants, pluginGrants, environ []string, fold bool) []string {
	extra := make([]string, 0, len(globalGrants)+len(pluginGrants))
	extra = append(extra, globalGrants...)
	extra = append(extra, pluginGrants...)
	if fold {
		for i, entry := range extra {
			extra[i] = strings.ToUpper(entry)
		}
	}
	// A prefix grant implies every matching variable, but an exact grant for
	// a variable the host does not set contributes nothing.
	env := make([]string, 0, len(safeEnvKeys)+len(extra))
	for _, kv := range environ {
		key, _, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		if fold {
			key = strings.ToUpper(key)
		}
		if safeEnvKeys[key] || envGranted(extra, key) {
			env = append(env, kv)
		}
	}
	return env
}

type envAllowCtxKey struct{}

// WithEnvAllow attaches operator-wide environment grants to ctx, in addition
// to the configuration's plugins.env.allow. It is the embedder API for
// shipping defaults (for example a corporate proxy or certificate bundle
// variable) without relying on user config: the grants widen the environment
// of every provider plugin started with a sanitized environment from a
// context derived from ctx. Entries that are not a valid grant (an exact
// name or a prefix with one trailing '*') are dropped.
func WithEnvAllow(ctx context.Context, patterns ...string) context.Context {
	valid := make([]string, 0, len(patterns))
	for _, p := range patterns {
		if config.ValidPluginEnvGrant(p) {
			valid = append(valid, p)
		}
	}
	if len(valid) == 0 {
		return ctx
	}
	merged := append(slices.Clone(envAllowFromContext(ctx)), valid...)
	return context.WithValue(ctx, envAllowCtxKey{}, merged)
}

func envAllowFromContext(ctx context.Context) []string {
	allow, _ := ctx.Value(envAllowCtxKey{}).([]string)
	return allow
}

// EnvGrantOptions returns the client option carrying the operator-wide
// environment grants: plugins.env.allow from cfg (from the configuration in
// ctx when cfg is nil) plus any grants attached with WithEnvAllow. It returns
// nil when nothing is granted. The grants widen the environment only of
// plugin processes started with a sanitized environment.
func EnvGrantOptions(ctx context.Context, cfg *config.Config) []ClientOption {
	if cfg == nil {
		cfg = config.FromContext(ctx)
	}
	var grants []string
	if cfg != nil {
		grants = append(grants, cfg.Plugins.Env.Allow...)
	}
	grants = append(grants, envAllowFromContext(ctx)...)
	if len(grants) == 0 {
		return nil
	}
	return []ClientOption{WithEnvGrants(grants...)}
}

// SanitizedEnvOptions returns the client options that give a provider plugin
// process the default sanitized environment: WithSanitizedEnv plus the
// variables an interactive CLI shares with its plugins (see cliEnvGrants) and
// the operator-wide grants (see EnvGrantOptions) for the context. Every spawn
// site that is not an interactive host (the one-shot CLI, the API server's
// pools and preload, helper providers such as kubeconfig) composes its
// options with it.
func SanitizedEnvOptions(ctx context.Context) []ClientOption {
	opts := []ClientOption{WithSanitizedEnv()}
	if grants := cliEnvGrants(ctx); len(grants) > 0 {
		opts = append(opts, WithEnvGrants(grants...))
	}
	return append(opts, EnvGrantOptions(ctx, nil)...)
}

// proxyEnvGrants names the variables that route a plugin's HTTP traffic through
// the user's proxy, in the upper- and lower-case spellings Unix tools read
// (names are case-sensitive there).
var proxyEnvGrants = []string{
	"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "ALL_PROXY",
	"http_proxy", "https_proxy", "no_proxy", "all_proxy",
}

// trustRootEnvGrants names the variables that point Go's TLS stack at a custom
// certificate bundle or directory, which an intercepting corporate proxy
// requires.
var trustRootEnvGrants = []string{"SSL_CERT_FILE", "SSL_CERT_DIR"}

// cliEnvGrants returns the variables an interactive CLI hands every provider
// plugin so it reaches the network the way the host does. The host's own HTTP
// clients honor the ambient proxy and certificate variables in CLI mode (see
// httpc.WithCLIProxyDefaults), and a plugin reads them from its own process
// environment, so withholding them would break a plugin behind a proxy.
//
// The TLS trust-root variables are granted whenever ctx carries the CLI
// marker. They are the CA variables Go's TLS stack honors, so a non-Go plugin
// behind a TLS-intercepting proxy that reads another variable (for example
// REQUESTS_CA_BUNDLE, CURL_CA_BUNDLE, or NODE_EXTRA_CA_CERTS) needs an explicit
// plugins.env.allow entry for it. The proxy variables follow the effective
// httpClient.trustedProxy setting as well, so an explicit opt-out also keeps
// proxy URLs (which can embed credentials) out of the plugin. Without the CLI
// marker (the API server and remote MCP transports) nothing is granted: an
// operator lists what such a server's plugins need under plugins.env.allow.
func cliEnvGrants(ctx context.Context) []string {
	if !httpc.CLIProxyDefaultsFromContext(ctx) {
		return nil
	}
	grants := slices.Clone(trustRootEnvGrants)
	if httpc.TrustedProxyFromContext(ctx) {
		grants = append(grants, proxyEnvGrants...)
	}
	return grants
}
