// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/provider"
)

// allowedPluginPattern validates the "catalog/plugin" format.
// Both segments must be lowercase alphanumeric with hyphens.
// Also accepts "catalog/*" as a wildcard (all plugins from that catalog).
var allowedPluginPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*[a-z0-9]/(\*|[a-z0-9][a-z0-9-]*[a-z0-9])$`)

// unqualifiedPluginPattern validates an unqualified plugin name (e.g. "exec")
// that applies across all catalogs in DeniedPlugin rules.
var unqualifiedPluginPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*[a-z0-9]$`)

// defaultAPIDeniedPlugin is the plugin blocked by default in API server mode
// when apiServer.plugins.deniedPlugins is nil (omitted).
const defaultAPIDeniedPlugin = "exec"

// DeniedPlugin represents an API server plugin denylist entry. It may be either
// an unqualified plugin name ("exec", denying that plugin across all catalogs)
// or a catalog-qualified entry ("official/exec" or "official/*").
type DeniedPlugin string

// Validate checks that the DeniedPlugin matches either the unqualified "plugin"
// pattern or the catalog-qualified "catalog/plugin" / "catalog/*" pattern.
func (d DeniedPlugin) Validate() error {
	s := string(d)
	if s == "" {
		return fmt.Errorf("denied plugin must not be empty")
	}
	if strings.Contains(s, "/") {
		if !allowedPluginPattern.MatchString(s) {
			return fmt.Errorf("denied plugin %q does not match required pattern (lowercase alphanumeric and hyphens, e.g. exec or official/exec)", s)
		}
		return nil
	}
	if !unqualifiedPluginPattern.MatchString(s) {
		return fmt.Errorf("denied plugin %q does not match required pattern (lowercase alphanumeric and hyphens, e.g. exec or official/exec)", s)
	}
	return nil
}

// Catalog returns the catalog segment when qualified ("official/exec" -> "official"),
// or "" when unqualified ("exec" -> "").
func (d DeniedPlugin) Catalog() string {
	idx := strings.IndexByte(string(d), '/')
	if idx < 0 {
		return ""
	}
	return string(d)[:idx]
}

// Plugin returns the plugin segment ("official/exec" -> "exec", "official/*" -> "*",
// "exec" -> "exec").
func (d DeniedPlugin) Plugin() string {
	idx := strings.IndexByte(string(d), '/')
	if idx < 0 {
		return string(d)
	}
	return string(d)[idx+1:]
}

// IsWildcard reports whether this entry denies every plugin in its catalog ("catalog/*").
func (d DeniedPlugin) IsWildcard() bool {
	return d.Plugin() == "*"
}

// Matches reports whether this rule denies pluginName from catalogName.
// Unqualified rules match regardless of catalogName; catalog-qualified rules
// match catalogName case-insensitively.
func (d DeniedPlugin) Matches(catalogName, pluginName string) bool {
	if pluginName == "" {
		return false
	}
	if cat := d.Catalog(); cat != "" {
		if !strings.EqualFold(cat, catalogName) {
			return false
		}
	}
	if d.IsWildcard() {
		return true
	}
	return d.Plugin() == pluginName
}

// ParseDeniedPlugins parses and validates a slice of raw denied-plugin entries.
func ParseDeniedPlugins(raw []string) ([]DeniedPlugin, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	result := make([]DeniedPlugin, 0, len(raw))
	for _, s := range raw {
		dp := DeniedPlugin(s)
		if err := dp.Validate(); err != nil {
			return nil, fmt.Errorf("parsing denied plugins: %w", err)
		}
		result = append(result, dp)
	}
	return result, nil
}

// DenyPolicy evaluates whether a plugin is denied in API server mode.
// A nil or empty *DenyPolicy permits all plugins.
type DenyPolicy struct {
	rules            []DeniedPlugin
	allowedOverrides map[string]bool
}

// NewDenyPolicy constructs an explicit DenyPolicy from pre-validated DeniedPlugin
// rules. Explicit rules always take precedence over allowlists.
func NewDenyPolicy(rules ...DeniedPlugin) *DenyPolicy {
	if len(rules) == 0 {
		return &DenyPolicy{}
	}
	copied := make([]DeniedPlugin, len(rules))
	copy(copied, rules)
	return &DenyPolicy{rules: copied}
}

// BuildDenyPolicy constructs the effective API server DenyPolicy from raw
// deniedPlugins and allowedPlugins configuration slices:
//   - When rawDenied == nil (omitted in config), the implicit default ["exec"]
//     applies. An explicit non-wildcard entry in rawAllowed ("exec" or
//     "<catalog>/exec") overrides that implicit default (across all catalogs
//     for bare "exec", or for "<catalog>" when catalog-qualified). Wildcard
//     allowlist entries ("official/*") do not override the implicit default.
//   - When rawDenied != nil and empty (deniedPlugins: []), the default is
//     cleared and no plugins are denied.
//   - When rawDenied != nil and non-empty, those explicit rules unconditionally
//     take precedence over rawAllowed.
func BuildDenyPolicy(rawDenied, rawAllowed []string) (*DenyPolicy, error) {
	if rawDenied != nil {
		if len(rawDenied) == 0 {
			return &DenyPolicy{}, nil
		}
		parsed, err := ParseDeniedPlugins(rawDenied)
		if err != nil {
			return nil, err
		}
		return &DenyPolicy{rules: parsed}, nil
	}

	var overrides map[string]bool
	for _, raw := range rawAllowed {
		entry := strings.TrimSpace(raw)
		if entry == "" {
			continue
		}
		if idx := strings.IndexByte(entry, '/'); idx >= 0 {
			cat := strings.ToLower(entry[:idx])
			plug := entry[idx+1:]
			if cat != "" && plug != "" && plug != "*" {
				if overrides == nil {
					overrides = make(map[string]bool)
				}
				overrides[cat+"/"+plug] = true
			}
			continue
		}
		if entry != "*" {
			if overrides == nil {
				overrides = make(map[string]bool)
			}
			overrides["*/"+entry] = true
		}
	}

	return &DenyPolicy{
		rules:            []DeniedPlugin{defaultAPIDeniedPlugin},
		allowedOverrides: overrides,
	}, nil
}

// IsDenied reports whether pluginName from catalogName is blocked by p.
// Safe to call on a nil receiver (returns false).
func (p *DenyPolicy) IsDenied(catalogName, pluginName string) bool {
	return p.IsDeniedForCatalogs(pluginName, catalogName)
}

// IsDeniedForCatalogs reports whether pluginName is blocked by p when
// evaluated across catalogNames, checking whether any rule matches any of the
// supplied catalogs and whether an allowlist override permits any of them.
// Safe to call on a nil receiver (returns false).
func (p *DenyPolicy) IsDeniedForCatalogs(pluginName string, catalogNames ...string) bool {
	if p == nil || len(p.rules) == 0 || pluginName == "" {
		return false
	}
	if len(catalogNames) == 0 {
		catalogNames = []string{""}
	}
	matched := false
	for _, rule := range p.rules {
		for _, catalogName := range catalogNames {
			if rule.Matches(catalogName, pluginName) {
				matched = true
				break
			}
		}
		if matched {
			break
		}
	}
	if !matched {
		return false
	}
	if len(p.allowedOverrides) > 0 {
		if p.allowedOverrides["*/"+pluginName] {
			return false
		}
		for _, catalogName := range catalogNames {
			if catalogName != "" && p.allowedOverrides[strings.ToLower(catalogName)+"/"+pluginName] {
				return false
			}
		}
	}
	return true
}

// FilterCatalogPolicies removes explicitly denied plugin names from a
// per-catalog allowlist policy map so catalog-chain fetchers do not permit
// plugins that DenyPolicy blocks. Wildcard catalogs (AllowAll: true) remain
// enforced by Pool, VersionPool, and startup preload via DenyPolicy.
func (p *DenyPolicy) FilterCatalogPolicies(policies map[string]catalog.PluginPolicy) map[string]catalog.PluginPolicy {
	if p == nil || len(p.rules) == 0 || len(policies) == 0 {
		return policies
	}
	out := make(map[string]catalog.PluginPolicy, len(policies))
	for cat, pol := range policies {
		if pol.AllowAll {
			// If the entire catalog is wildcard-denied ("cat/*"), collapse AllowAll
			// to an empty deny-all list so the catalog chain rejects it up front.
			if p.isCatalogWildcardDenied(cat) {
				out[cat] = catalog.PluginPolicy{Plugins: []string{}}
				continue
			}
			out[cat] = pol
			continue
		}
		filtered := make([]string, 0, len(pol.Plugins))
		for _, plug := range pol.Plugins {
			if !p.IsDenied(cat, plug) {
				filtered = append(filtered, plug)
			}
		}
		out[cat] = catalog.PluginPolicy{Plugins: filtered}
	}
	return out
}

func (p *DenyPolicy) isCatalogWildcardDenied(catalogName string) bool {
	for _, rule := range p.rules {
		if rule.IsWildcard() && strings.EqualFold(rule.Catalog(), catalogName) {
			return true
		}
	}
	return false
}

// AllowedPlugin represents a qualified plugin reference in "catalog/pluginName" format.
// It encodes both the catalog a plugin may be fetched from and the plugin name.
type AllowedPlugin string

// Validate checks that the AllowedPlugin matches the required "catalog/plugin" format.
func (a AllowedPlugin) Validate() error {
	s := string(a)
	if s == "" {
		return fmt.Errorf("allowed plugin must not be empty")
	}
	if !strings.Contains(s, "/") {
		return fmt.Errorf("allowed plugin %q must be in catalog/plugin format", s)
	}
	if !allowedPluginPattern.MatchString(s) {
		return fmt.Errorf("allowed plugin %q does not match required pattern (lowercase alphanumeric and hyphens, e.g. official/exec)", s)
	}
	return nil
}

// Catalog returns the catalog segment (left of the slash).
func (a AllowedPlugin) Catalog() string {
	parts := strings.SplitN(string(a), "/", 2)
	if len(parts) < 2 {
		return ""
	}
	return parts[0]
}

// Plugin returns the plugin name segment (right of the slash).
func (a AllowedPlugin) Plugin() string {
	parts := strings.SplitN(string(a), "/", 2)
	if len(parts) < 2 {
		return ""
	}
	return parts[1]
}

// IsWildcard returns true if this entry uses the "catalog/*" wildcard syntax,
// meaning all plugins from that catalog are permitted.
func (a AllowedPlugin) IsWildcard() bool {
	return a.Plugin() == "*"
}

// ParseAllowedPlugins parses and validates a slice of raw "catalog/plugin" strings.
func ParseAllowedPlugins(raw []string) ([]AllowedPlugin, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	result := make([]AllowedPlugin, 0, len(raw))
	for _, s := range raw {
		ap := AllowedPlugin(s)
		if err := ap.Validate(); err != nil {
			return nil, fmt.Errorf("parsing allowed plugins: %w", err)
		}
		result = append(result, ap)
	}
	return result, nil
}

// GroupByCatalog groups parsed AllowedPlugin entries by catalog name.
// Wildcard entries ("catalog/*") set AllowAll=true for that catalog.
// Explicit entries after a wildcard for the same catalog are ignored.
func GroupByCatalog(plugins []AllowedPlugin) map[string]catalog.PluginPolicy {
	if len(plugins) == 0 {
		return nil
	}
	result := make(map[string]catalog.PluginPolicy, len(plugins))
	for _, p := range plugins {
		cat := p.Catalog()
		if p.IsWildcard() {
			result[cat] = catalog.PluginPolicy{AllowAll: true}
			continue
		}
		existing := result[cat]
		if !existing.AllowAll {
			existing.Plugins = append(existing.Plugins, p.Plugin())
			result[cat] = existing
		}
	}
	return result
}

// PolicyPlugins returns the plugin list for a specific catalog from the policy map.
// For wildcard catalogs (AllowAll=true), returns nil (meaning unrestricted).
// For absent catalogs, returns nil.
func PolicyPlugins(policies map[string]catalog.PluginPolicy, catalogName string) []string {
	if policies == nil {
		return nil
	}
	policy, ok := policies[catalogName]
	if !ok {
		return nil
	}
	if policy.AllowAll {
		return nil
	}
	return policy.Plugins
}

// BareNames extracts just the plugin name (right of the slash) from each entry.
// Wildcard entries are skipped since they don't map to a single plugin name.
// Used for pool-level and preload-level fast-reject allowlists that don't need
// catalog qualification.
func BareNames(plugins []AllowedPlugin) []string {
	if len(plugins) == 0 {
		return nil
	}
	names := make([]string, 0, len(plugins))
	for _, p := range plugins {
		if p.IsWildcard() {
			continue
		}
		names = append(names, p.Plugin())
	}
	if len(names) == 0 {
		return nil
	}
	return names
}

// MatchesAllowedPlugins reports whether pluginName in catalogName is permitted
// by rawAllowed. An empty rawAllowed slice imposes no allowlist restriction and
// returns true. Entries may be catalog-qualified ("official/git", "official/*")
// or bare plugin names ("git").
func MatchesAllowedPlugins(rawAllowed []string, catalogName, pluginName string) bool {
	if len(rawAllowed) == 0 {
		return true
	}
	if pluginName == "" {
		return false
	}
	for _, entry := range rawAllowed {
		if strings.Contains(entry, "/") {
			ap := AllowedPlugin(entry)
			if strings.EqualFold(ap.Catalog(), catalogName) && (ap.IsWildcard() || ap.Plugin() == pluginName) {
				return true
			}
			continue
		}
		if entry == pluginName {
			return true
		}
	}
	return false
}

// CatalogNames extracts the unique catalog names from the plugin list.
// Used to derive the WithAllowedCatalogs set for chain construction.
func CatalogNames(plugins []AllowedPlugin) []string {
	if len(plugins) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(plugins))
	names := make([]string, 0, len(plugins))
	for _, p := range plugins {
		cat := p.Catalog()
		if !seen[cat] {
			seen[cat] = true
			names = append(names, cat)
		}
	}
	return names
}

// IsProviderDenied reports whether provName from source is blocked by policy.
// Built-in provenance (source == "builtin" or IsBuiltinProvider(provName)) is
// evaluated under the builtin catalog, with repatriated built-ins also honoring
// legacy "official/<name>" rules. Concrete external catalog sources evaluate
// directly against that catalog, and unattributed providers default to
// "official".
func IsProviderDenied(policy *DenyPolicy, provName, source string) bool {
	if policy == nil || provName == "" {
		return false
	}
	const officialCatalog = "official"
	if source == provider.SourceBuiltin {
		if provider.IsRepatriatedBuiltinProvider(provName) {
			return policy.IsDeniedForCatalogs(provName, provider.SourceBuiltin, officialCatalog)
		}
		return policy.IsDenied(provider.SourceBuiltin, provName)
	}
	if source != "" && source != provider.SourcePlugin && source != "local" {
		if provider.IsRepatriatedBuiltinProvider(provName) && strings.EqualFold(source, officialCatalog) {
			return policy.IsDeniedForCatalogs(provName, provider.SourceBuiltin, officialCatalog)
		}
		return policy.IsDenied(source, provName)
	}
	if provider.IsBuiltinProvider(provName) {
		if provider.IsRepatriatedBuiltinProvider(provName) {
			return policy.IsDeniedForCatalogs(provName, provider.SourceBuiltin, officialCatalog)
		}
		return policy.IsDenied(provider.SourceBuiltin, provName)
	}
	return policy.IsDenied(officialCatalog, provName)
}
