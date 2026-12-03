// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package solution

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/secrets"
	"github.com/oakwood-commons/scafctl/pkg/settings"
)

// Limits on the grant lists of a provider plugin declaration. They match the
// maxItems tags on the PluginDependency fields.
const (
	// MaxPluginEnvGrants is the maximum number of bundle.plugins[].env entries.
	// It matches the operator-wide plugins.env.allow limit.
	MaxPluginEnvGrants = config.MaxEnvAllowEntries

	// MaxPluginAuthHandlerGrants is the maximum number of
	// bundle.plugins[].authHandlers entries.
	MaxPluginAuthHandlerGrants = 32

	// MaxPluginSecretGrants is the maximum number of
	// bundle.plugins[].secrets entries.
	MaxPluginSecretGrants = 64
)

// Names of the grant fields on a plugin declaration, as written in YAML.
const (
	GrantFieldEnv          = "env"
	GrantFieldAuthHandlers = "authHandlers"
	GrantFieldSecrets      = "secrets"
)

// pluginAuthHandlerGrantPattern accepts a lowercase auth handler name
// (alphanumerics and hyphens), the same charset tkn: references use.
var pluginAuthHandlerGrantPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

// GrantProblem describes one invalid grant on a plugin declaration.
type GrantProblem struct {
	// Field is the declaration field the problem is in (GrantFieldEnv,
	// GrantFieldAuthHandlers or GrantFieldSecrets), or empty when the
	// declaration as a whole is at fault.
	Field string

	// Index is the position of the offending entry in Field, or -1 when the
	// problem is with the list or the declaration rather than one entry.
	Index int

	// Message explains the problem and how to fix it.
	Message string
}

// Location renders the problem's position relative to the declaration, for
// example "secrets[1]" or "env".
func (g GrantProblem) Location() string {
	switch {
	case g.Field == "":
		return ""
	case g.Index < 0:
		return g.Field
	default:
		return fmt.Sprintf("%s[%d]", g.Field, g.Index)
	}
}

// HasGrants reports whether the declaration lists any env, auth handler or
// secret grant.
func (p PluginDependency) HasGrants() bool {
	return len(p.Env) > 0 || len(p.AuthHandlers) > 0 || len(p.Secrets) > 0
}

// GrantProblems returns every problem with the grants declared on p: an entry
// that is not valid for its field, a list over its limit, a secret grant that
// names an internal namespace (scafctl. or <binaryName>.), or grants on a
// declaration that is not a provider plugin. binaryName selects the embedder's
// internal namespace and may be empty. A declaration without grants has none.
func (p PluginDependency) GrantProblems(binaryName string) []GrantProblem {
	if !p.HasGrants() {
		return nil
	}
	if p.Kind != PluginKindProvider {
		return []GrantProblem{{
			Index: -1,
			Message: fmt.Sprintf("plugin %q: env, authHandlers and secrets grants are only valid on kind: provider; "+
				"auth-handler plugins are scoped by the host", p.Name),
		}}
	}

	var problems []GrantProblem
	add := func(field string, index int, format string, args ...any) {
		problems = append(problems, GrantProblem{Field: field, Index: index, Message: fmt.Sprintf(format, args...)})
	}

	if len(p.Env) > MaxPluginEnvGrants {
		add(GrantFieldEnv, -1, "at most %d entries are allowed, got %d", MaxPluginEnvGrants, len(p.Env))
	}
	for i, entry := range p.Env {
		if !config.ValidPluginEnvGrant(entry) {
			add(GrantFieldEnv, i, "%q is not a variable name or a prefix with one trailing '*' (for example MYAPP_*)", entry)
		}
	}

	if len(p.AuthHandlers) > MaxPluginAuthHandlerGrants {
		add(GrantFieldAuthHandlers, -1, "at most %d entries are allowed, got %d", MaxPluginAuthHandlerGrants, len(p.AuthHandlers))
	}
	for i, handler := range p.AuthHandlers {
		if !pluginAuthHandlerGrantPattern.MatchString(handler) {
			add(GrantFieldAuthHandlers, i, "%q is not a lowercase auth handler name (alphanumerics and hyphens)", handler)
		}
	}

	if len(p.Secrets) > MaxPluginSecretGrants {
		add(GrantFieldSecrets, -1, "at most %d entries are allowed, got %d", MaxPluginSecretGrants, len(p.Secrets))
	}
	internal := internalSecretPrefixes(binaryName)
	for i, entry := range p.Secrets {
		literal := strings.TrimSuffix(entry, "*")
		if err := secrets.ValidateName(literal); err != nil || strings.Count(entry, "*") > 1 || strings.Contains(literal, "*") {
			add(GrantFieldSecrets, i, "%q is not a secret name or a prefix with one trailing '*' (for example npm-token or mydb-*)", entry)
			continue
		}
		for _, prefix := range internal {
			if strings.HasPrefix(literal, prefix) {
				add(GrantFieldSecrets, i, "%q is in the reserved internal namespace %q, which can never be granted", entry, prefix)
				break
			}
		}
	}
	return problems
}

// ValidateGrants returns an error describing the first problem with p's
// grants, or nil when they are valid. See GrantProblems.
func (p PluginDependency) ValidateGrants(binaryName string) error {
	problems := p.GrantProblems(binaryName)
	if len(problems) == 0 {
		return nil
	}
	if loc := problems[0].Location(); loc != "" {
		return fmt.Errorf("plugin %q: %s: %s", p.Name, loc, problems[0].Message)
	}
	return fmt.Errorf("%s", problems[0].Message)
}

// pluginGrantProblems returns one message per problem across the declarations
// in plugins, for the structural checks in Solution.Validate.
func pluginGrantProblems(plugins []PluginDependency) []string {
	var out []string
	for i, p := range plugins {
		for _, gp := range p.GrantProblems(settings.CliBinaryName) {
			if loc := gp.Location(); loc != "" {
				out = append(out, fmt.Sprintf("bundle.plugins[%d] (%s).%s: %s", i, p.Name, loc, gp.Message))
			} else {
				out = append(out, fmt.Sprintf("bundle.plugins[%d]: %s", i, gp.Message))
			}
		}
	}
	return out
}

// internalSecretPrefixes returns the reserved internal secret namespaces for
// binaryName: the shared "scafctl." prefix plus the embedder's own.
func internalSecretPrefixes(binaryName string) []string {
	prefixes := []string{secrets.InternalSecretPrefix}
	if own := secrets.InternalSecretPrefixFor(binaryName); own != secrets.InternalSecretPrefix {
		prefixes = append(prefixes, own)
	}
	return prefixes
}
