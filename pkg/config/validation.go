// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/oakwood-commons/scafctl/pkg/api/middleware"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/plugin/identity"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/spec"
	"github.com/oakwood-commons/scafctl/pkg/terminal/output"
)

// NormalizeCIDR converts a single address-allowlist entry into CIDR form,
// returning an error describing why an entry is unusable.
//
// A CIDR block is returned in canonical form, not the text supplied:
// net.ParseCIDR accepts host bits (for example "10.42.7.9/24"), and the
// masked network -- what the entry actually covers -- is what is stored, so
// that example comes back as "10.42.7.0/24". A bare address is widened to
// the single-address range covering it (/32 for IPv4, /128 for IPv6), since
// naming one host is the obvious way to express "just this host" and
// rejecting it would be a needless papercut.
//
// This is the single definition shared by configuration validation and by the
// code that builds the runtime policy, so an entry accepted at startup can
// never be one the policy later rejects.
func NormalizeCIDR(entry string) (string, error) {
	trimmed := strings.TrimSpace(entry)
	if trimmed == "" {
		return "", errors.New("empty entry")
	}

	if strings.Contains(trimmed, "/") {
		ip, network, err := net.ParseCIDR(trimmed)
		if err != nil {
			return "", fmt.Errorf("not a valid CIDR block: %w", err)
		}
		// IPv4-mapped IPv6 notation is ambiguous in CIDR form, so refuse it
		// rather than guess. ParseCIDR masks the 16-byte form, so
		// "::ffff:127.0.0.1/32" does not name that one host -- it is the
		// network ::/32, silently exempting a vast range including ::1. The
		// plain-address branch narrows mapped literals to /32 (see below);
		// narrowing a masked network instead would silently do the opposite
		// of what its text says. The equivalent IPv4 CIDR says exactly what
		// the operator means, so require it.
		if strings.Contains(trimmed, ":") && ip.To4() != nil {
			return "", fmt.Errorf(
				"IPv4-mapped IPv6 CIDR notation %q covers %s once masked, not the mapped host it names; write the equivalent IPv4 CIDR instead",
				trimmed, network.String(),
			)
		}
		// Return the masked network rather than the text supplied. "10.42.7.9/24"
		// is accepted by ParseCIDR but covers 10.42.7.0/24, and an operator who
		// wrote it probably meant one host. Storing the effective range makes the
		// widening visible wherever the entry is echoed back.
		return network.String(), nil
	}

	ip := net.ParseIP(trimmed)
	if ip == nil {
		return "", errors.New("not a valid IP address or CIDR block")
	}
	// Build the CIDR from the canonical address rather than the text supplied.
	// An IPv4-mapped IPv6 literal such as "::ffff:192.168.1.1" has a non-nil
	// To4(), but "::ffff:192.168.1.1/32" parses as the IPv6 network ::/32 --
	// silently exempting a vast range including ::1, rather than the single
	// host the operator asked for.
	if v4 := ip.To4(); v4 != nil {
		return v4.String() + "/32", nil
	}
	return ip.String() + "/128", nil
}

// Validate validates the entire configuration.
// Returns an error if any configuration value is invalid.
func (c *Config) Validate() error {
	// Warn about missing or outdated version (but don't fail)
	// This is handled by the caller if needed

	// Validate global HTTP client config
	if err := c.HTTPClient.Validate(); err != nil {
		return fmt.Errorf("httpClient: %w", err)
	}

	// Validate telemetry config
	if err := c.Telemetry.Validate(); err != nil {
		return fmt.Errorf("telemetry: %w", err)
	}

	// Validate CEL config
	if err := c.CEL.Validate(); err != nil {
		return fmt.Errorf("cel: %w", err)
	}

	// Validate resolver config
	if err := c.Resolver.Validate(); err != nil {
		return fmt.Errorf("resolver: %w", err)
	}

	// Validate action config
	if err := c.Action.Validate(); err != nil {
		return fmt.Errorf("action: %w", err)
	}

	// Validate each catalog
	for i, catalog := range c.Catalogs {
		if err := catalog.Validate(); err != nil {
			return fmt.Errorf("catalogs[%d]: %w", i, err)
		}
	}

	// Validate build config
	if err := c.Build.Validate(); err != nil {
		return fmt.Errorf("build: %w", err)
	}

	// Validate API server config
	if err := c.APIServer.Validate(); err != nil {
		return fmt.Errorf("apiServer: %w", err)
	}

	// Validate auth config
	if err := c.Auth.Validate(); err != nil {
		return fmt.Errorf("auth: %w", err)
	}

	// Validate provider execution policy config before plugin signature settings
	// so invalid provider restrictions always surface independently.
	if err := c.Providers.Validate(); err != nil {
		return fmt.Errorf("providers: %w", err)
	}

	// Validate auto-discovery config
	if err := c.Discovery.Validate(); err != nil {
		return fmt.Errorf("discovery: %w", err)
	}

	// Validate plugins config
	if err := c.Plugins.Validate(); err != nil {
		return &signatureOnlyValidationError{err: fmt.Errorf("plugins: %w", err)}
	}

	return nil
}

type signatureOnlyValidationError struct {
	err error
}

func (e *signatureOnlyValidationError) Error() string { return e.err.Error() }
func (e *signatureOnlyValidationError) Unwrap() error { return e.err }

// ErrBuiltinProviderBlocked indicates a built-in provider is blocked by active
// runtime provider policy configuration.
var ErrBuiltinProviderBlocked = errors.New("provider blocked by policy")

// CheckExecProvider verifies whether the exec provider (and equivalent shell
// execution hooks) is permitted by p, matching bare ("exec", "*") and official
// catalog-qualified ("official/exec", "official/*") rules as well as
// providers.allowedCatalogs and allowExternal, with denied taking precedence.
func (p ProvidersPolicyConfig) CheckExecProvider(disableOfficial ...bool) error {
	if !p.HasRestrictions() {
		return nil
	}
	officialDisabled := len(disableOfficial) > 0 && disableOfficial[0]
	matchesExec := func(raw string, allowOfficial bool) bool {
		entry := strings.ToLower(strings.TrimSpace(raw))
		switch entry {
		case "*", "exec":
			return true
		case CatalogNameOfficial + "/*", CatalogNameOfficial + "/exec":
			return allowOfficial
		default:
			return false
		}
	}
	for _, raw := range p.Denied {
		if matchesExec(raw, !officialDisabled) {
			return fmt.Errorf("%w: provider %q is denied by provider policy (%s)", ErrBuiltinProviderBlocked, "exec", p.EffectiveDeniedSource())
		}
	}
	if !p.IsAllowExternal() && officialDisabled {
		return fmt.Errorf("%w: external provider %q is disabled by provider policy (%s)", ErrBuiltinProviderBlocked, "exec", p.EffectiveAllowExternalSource())
	}
	if len(p.AllowedCatalogs) > 0 {
		officialAllowed := false
		for _, cat := range p.AllowedCatalogs {
			if strings.EqualFold(strings.TrimSpace(cat), CatalogNameOfficial) {
				officialAllowed = true
				break
			}
		}
		if officialDisabled || !officialAllowed {
			return fmt.Errorf("%w: catalog %q is not in the allowed catalogs list (%s)", ErrBuiltinProviderBlocked, CatalogNameOfficial, p.EffectiveAllowedCatalogsSource())
		}
	}
	if len(p.Allowed) > 0 {
		for _, raw := range p.Allowed {
			if matchesExec(raw, !officialDisabled) {
				return nil
			}
		}
		return fmt.Errorf("%w: provider %q is not in the allowed provider list (%s)", ErrBuiltinProviderBlocked, "exec", p.EffectiveAllowedSource())
	}
	return nil
}

// CheckProviderConfigLoad validates appCfg.Providers independently first and
// then checks any configuration load error on ctx, permitting a
// plugins.signatures-only validation failure (surfaced by signature policy
// checks) only after confirming the provider policy itself is valid.
func CheckProviderConfigLoad(ctx context.Context, appCfg *Config) error {
	if appCfg == nil && ctx != nil {
		appCfg = FromContext(ctx)
	}
	if appCfg != nil {
		if err := appCfg.Providers.Validate(); err != nil {
			return fmt.Errorf("invalid providers configuration: %w", err)
		}
	}
	if ctx != nil {
		if loadErr := LoadErrorFromContext(ctx); loadErr != nil {
			if !isSignatureOnlyValidationError(loadErr) {
				return fmt.Errorf("configuration failed to load: %w", loadErr)
			}
		}
	}
	return nil
}

func isSignatureOnlyValidationError(loadErr error) bool {
	if loadErr == nil {
		return false
	}
	var sigOnly *signatureOnlyValidationError
	if errors.As(loadErr, &sigOnly) {
		return true
	}
	msg := loadErr.Error()
	return strings.HasPrefix(msg, "invalid config: plugins: signatures:") &&
		!strings.Contains(msg, "providers:")
}

// Validate validates auto-discovery configuration.
func (d *DiscoveryConfig) Validate() error {
	if d == nil {
		return nil
	}
	if err := validateDiscoveryFileNameList("actionFiles", d.ActionFiles); err != nil {
		return err
	}
	if err := validateDiscoveryFileNameList("additionalFileNames", d.AdditionalFileNames); err != nil {
		return err
	}
	return nil
}

func validateDiscoveryFileNameList(field string, names []string) error {
	if len(names) > settings.MaxDiscoveryFileNames {
		return fmt.Errorf("%s: %d entries exceed the maximum of %d", field, len(names), settings.MaxDiscoveryFileNames)
	}
	for i, name := range names {
		if err := settings.ValidateDiscoveryFileName(name); err != nil {
			return fmt.Errorf("%s[%d]: %w", field, i, err)
		}
	}
	return nil
}

// Validate validates the plugin management configuration.
func (p *PluginsConfig) Validate() error {
	if p == nil {
		return nil
	}
	if err := p.Signatures.Validate(); err != nil {
		return fmt.Errorf("signatures: %w", err)
	}
	if err := p.Env.Validate(); err != nil {
		return fmt.Errorf("env: %w", err)
	}
	return nil
}

// Validate validates the provider execution allowlist and denylist policy.
func (p *ProvidersPolicyConfig) Validate() error {
	if p == nil {
		return nil
	}
	if len(p.Allowed) > MaxProviderPolicyEntries {
		return fmt.Errorf("allowed: %d entries exceed the maximum of %d", len(p.Allowed), MaxProviderPolicyEntries)
	}
	for i, entry := range p.Allowed {
		if err := ValidateProviderPolicyEntry(entry); err != nil {
			return fmt.Errorf("allowed[%d]: %w", i, err)
		}
	}
	if len(p.Denied) > MaxProviderPolicyEntries {
		return fmt.Errorf("denied: %d entries exceed the maximum of %d", len(p.Denied), MaxProviderPolicyEntries)
	}
	for i, entry := range p.Denied {
		if err := ValidateProviderPolicyEntry(entry); err != nil {
			return fmt.Errorf("denied[%d]: %w", i, err)
		}
	}
	if len(p.AllowedCatalogs) > MaxProviderAllowedCatalogs {
		return fmt.Errorf("allowedCatalogs: %d entries exceed the maximum of %d", len(p.AllowedCatalogs), MaxProviderAllowedCatalogs)
	}
	for i, cat := range p.AllowedCatalogs {
		if strings.TrimSpace(cat) == "" {
			return fmt.Errorf("allowedCatalogs[%d]: must not be empty", i)
		}
		if cat != strings.TrimSpace(cat) {
			return fmt.Errorf("allowedCatalogs[%d]: must not have leading or trailing whitespace", i)
		}
	}
	return nil
}

// ValidateProviderPolicyEntry validates a single providers.allowed or
// providers.denied entry ("provider", "catalog/provider", or "catalog/*").
func ValidateProviderPolicyEntry(entry string) error {
	if entry == "" {
		return errors.New("must not be empty")
	}
	if idx := strings.IndexByte(entry, '/'); idx >= 0 {
		cat := entry[:idx]
		prov := entry[idx+1:]
		if !validPluginIdentifierSegment(cat) {
			return fmt.Errorf("invalid catalog segment in %q (expected lowercase alphanumeric with hyphens)", entry)
		}
		if prov != "*" && !validPluginIdentifierSegment(prov) {
			return fmt.Errorf("invalid provider segment in %q (expected '*' or lowercase alphanumeric with hyphens)", entry)
		}
		return nil
	}
	if !validPluginIdentifierSegment(entry) {
		return fmt.Errorf("invalid provider name %q (expected lowercase alphanumeric with hyphens, e.g. exec or official/exec)", entry)
	}
	return nil
}

// Validate validates the plugin environment grant configuration. Syntax is
// checked even for empty grants so a typo fails on config load, not at
// plugin spawn time.
func (e *PluginEnvConfig) Validate() error {
	if e == nil {
		return nil
	}
	if len(e.Allow) > MaxEnvAllowEntries {
		return fmt.Errorf("allow: %d entries exceed the maximum of %d", len(e.Allow), MaxEnvAllowEntries)
	}
	for i, entry := range e.Allow {
		if !ValidPluginEnvGrant(entry) {
			return fmt.Errorf("allow[%d]: %q is not a variable name or a prefix with one trailing '*' (e.g. MYAPP_*)", i, entry)
		}
	}
	return nil
}

// pluginEnvGrantPattern accepts an exact environment variable name or a name
// prefix with exactly one trailing '*'.
var pluginEnvGrantPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*\*?$`)

// ValidPluginEnvGrant reports whether entry is a syntactically valid plugin
// environment grant: an exact variable name, or a name prefix followed by one
// trailing '*'. It is the single definition shared by the operator config
// (plugins.env.allow) and the per-plugin declaration (bundle.plugins[].env).
func ValidPluginEnvGrant(entry string) bool {
	return pluginEnvGrantPattern.MatchString(entry)
}

// Validate validates the plugin signature verification configuration.
// Bounds and trusted-identity pattern syntax are checked even when mode is
// "off" so configuration typos fail fast on config load or validation.
func (s *PluginSignaturesConfig) Validate() error {
	if s == nil {
		return nil
	}
	switch s.Mode {
	case "", "off", "warn", "enforce":
	default:
		return fmt.Errorf("mode: unknown signature mode %q: must be off, warn, or enforce", s.Mode)
	}
	if len(s.TrustedIssuers) > MaxTrustedIssuers {
		return fmt.Errorf("trustedIssuers: %d entries exceed the maximum of %d", len(s.TrustedIssuers), MaxTrustedIssuers)
	}
	if len(s.TrustedIdentities) > MaxTrustedIdentities {
		return fmt.Errorf("trustedIdentities: %d entries exceed the maximum of %d", len(s.TrustedIdentities), MaxTrustedIdentities)
	}
	if s.Mode == "warn" || s.Mode == "enforce" {
		if len(s.TrustedIssuers) == 0 || len(s.TrustedIdentities) == 0 {
			return fmt.Errorf("mode %q requires at least one trustedIssuers and one trustedIdentities entry", s.Mode)
		}
	}
	for i, issuer := range s.TrustedIssuers {
		if strings.TrimSpace(issuer) == "" {
			return fmt.Errorf("trustedIssuers[%d]: must not be empty", i)
		}
	}
	for i, pat := range s.TrustedIdentities {
		if err := identity.ValidateTrustedIdentityPattern(pat); err != nil {
			return fmt.Errorf("trustedIdentities[%d]: %w", i, err)
		}
	}
	return nil
}

// Validate validates global authentication configuration.
func (a *GlobalAuthConfig) Validate() error {
	if err := ValidateBrowser(a.Browser); err != nil {
		return fmt.Errorf("browser: %w", err)
	}
	if a.Git != nil {
		if err := a.Git.Validate(); err != nil {
			return fmt.Errorf("git: %w", err)
		}
	}
	for i := range a.CustomOAuth2 {
		if err := a.CustomOAuth2[i].ValidateGitFields(); err != nil {
			return fmt.Errorf("customOAuth2[%d]: %w", i, err)
		}
	}
	return nil
}

// Validate validates Git HTTPS credential helper configuration.
func (g *GitAuthConfig) Validate() error {
	if g == nil {
		return nil
	}
	if len(g.Rules) > MaxGitCredentialRules {
		return fmt.Errorf("rules: %d entries exceed the maximum of %d", len(g.Rules), MaxGitCredentialRules)
	}
	for i := range g.Rules {
		if err := g.Rules[i].Validate(); err != nil {
			return fmt.Errorf("rules[%d]: %w", i, err)
		}
	}
	return nil
}

// Validate validates a single GitCredentialRule entry.
func (r *GitCredentialRule) Validate() error {
	if r == nil {
		return nil
	}
	if strings.TrimSpace(r.Host) == "" {
		return errors.New("host: must not be empty")
	}
	if err := ValidateGitHost(r.Host); err != nil {
		return fmt.Errorf("host: %w", err)
	}
	if err := ValidateGitPathPrefix(r.PathPrefix); err != nil {
		return fmt.Errorf("pathPrefix: %w", err)
	}
	if err := validateGitRuleHandlerName(r.Handler); err != nil {
		return fmt.Errorf("handler: %w", err)
	}
	if err := validateGitRuleProfileName(r.Profile); err != nil {
		return fmt.Errorf("profile: %w", err)
	}
	if err := validateGitAttrString(r.Scope, MaxGitRuleScopeLength); err != nil {
		return fmt.Errorf("scope: %w", err)
	}
	if err := validateGitAttrString(r.Username, MaxGitRuleUsernameLength); err != nil {
		return fmt.Errorf("username: %w", err)
	}
	return nil
}

// ValidateGitFields validates optional Git HTTPS fields on a CustomOAuth2Config.
func (oc *CustomOAuth2Config) ValidateGitFields() error {
	if oc == nil {
		return nil
	}
	if oc.GitHost != "" {
		if strings.TrimSpace(oc.GitHost) == "" {
			return errors.New("gitHost: must not be whitespace-only")
		}
		if err := ValidateGitHost(oc.GitHost); err != nil {
			return fmt.Errorf("gitHost: %w", err)
		}
	}
	if oc.GitUsername != "" {
		if err := validateGitAttrString(oc.GitUsername, MaxGitRuleUsernameLength); err != nil {
			return fmt.Errorf("gitUsername: %w", err)
		}
	}
	return nil
}

// ValidateGitHost validates a bare Git host or host:port selector (no scheme, path, or userinfo).
func ValidateGitHost(raw string) error {
	if len(raw) > MaxGitRuleHostLength {
		return fmt.Errorf("exceeds maximum length of %d characters", MaxGitRuleHostLength)
	}
	if !utf8.ValidString(raw) {
		return errors.New("contains invalid UTF-8")
	}
	if raw != strings.TrimSpace(raw) {
		return errors.New("must not have leading or trailing whitespace")
	}
	if raw == "" {
		return errors.New("must not be empty")
	}
	for _, r := range raw {
		if r < 0x20 || r == 0x7f || unicode.IsControl(r) || unicode.IsSpace(r) {
			return errors.New("must not contain whitespace or control characters")
		}
	}
	if strings.Contains(raw, "://") {
		return fmt.Errorf("must be a bare host without scheme (got %q)", raw)
	}
	if strings.ContainsAny(raw, "/?#@\\") {
		return fmt.Errorf("must not contain path, query, fragment, or userinfo characters (got %q)", raw)
	}

	hostPart := raw
	if strings.HasPrefix(raw, "[") {
		h, portStr, err := net.SplitHostPort(raw)
		if err != nil {
			if !strings.HasSuffix(raw, "]") {
				return fmt.Errorf("invalid bracketed host %q: %w", raw, err)
			}
			h = strings.TrimSuffix(strings.TrimPrefix(raw, "["), "]")
		} else if err := validatePortNumber(portStr); err != nil {
			return err
		}
		if net.ParseIP(h) == nil {
			return fmt.Errorf("invalid IPv6 literal %q", h)
		}
		return nil
	}

	if strings.Count(raw, ":") == 1 {
		h, portStr, err := net.SplitHostPort(raw)
		if err != nil || h == "" {
			return fmt.Errorf("invalid host:port %q", raw)
		}
		if err := validatePortNumber(portStr); err != nil {
			return err
		}
		hostPart = h
	} else if strings.Count(raw, ":") > 1 {
		return fmt.Errorf("IPv6 host %q must be enclosed in brackets", raw)
	}

	for i := range len(hostPart) {
		c := hostPart[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '.' || c == '-' || c == '_' {
			continue
		}
		return fmt.Errorf("invalid character %q in host %q", c, raw)
	}
	return nil
}

func validatePortNumber(portStr string) error {
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return fmt.Errorf("port %q must be between 1 and 65535", portStr)
	}
	return nil
}

// ValidateGitPathPrefix validates an optional repository path prefix.
func ValidateGitPathPrefix(prefix string) error {
	if prefix == "" {
		return nil
	}
	if len(prefix) > MaxGitRulePathPrefixLength {
		return fmt.Errorf("exceeds maximum length of %d characters", MaxGitRulePathPrefixLength)
	}
	if !utf8.ValidString(prefix) {
		return errors.New("contains invalid UTF-8")
	}
	for _, r := range prefix {
		if r < 0x20 || r == 0x7f || unicode.IsControl(r) {
			return errors.New("must not contain control characters")
		}
	}
	if strings.Contains(prefix, "://") || strings.ContainsAny(prefix, "?#\\") {
		return fmt.Errorf("must be a repository path prefix without scheme, query, fragment, or backslashes (got %q)", prefix)
	}
	trimmed := strings.Trim(prefix, "/")
	if trimmed == "" {
		return errors.New("must contain at least one path segment")
	}
	for _, seg := range strings.Split(trimmed, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return fmt.Errorf("contains empty or traversal path segment in %q", prefix)
		}
	}
	return nil
}

func validateGitRuleHandlerName(name string) error {
	if name == "" {
		return errors.New("must not be empty")
	}
	if len(name) > MaxCustomOAuth2NameLength {
		return fmt.Errorf("exceeds maximum length of %d characters", MaxCustomOAuth2NameLength)
	}
	if strings.Contains(name, "..") {
		return fmt.Errorf("must not contain '..' (got %q)", name)
	}
	first := name[0]
	if (first < 'a' || first > 'z') && (first < 'A' || first > 'Z') && (first < '0' || first > '9') {
		return fmt.Errorf("must start with an ASCII letter or digit (got %q)", name)
	}
	for i := 1; i < len(name); i++ {
		c := name[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.' {
			continue
		}
		return fmt.Errorf("contains invalid character %q (allowed: a-z, A-Z, 0-9, -, _, .)", c)
	}
	return nil
}

func validateGitRuleProfileName(profile string) error {
	if profile == "" {
		return nil
	}
	if len(profile) > 64 {
		return fmt.Errorf("exceeds maximum length of 64 characters")
	}
	if strings.EqualFold(profile, "default") || strings.EqualFold(profile, "built-in") {
		return nil
	}
	first := profile[0]
	if (first < 'a' || first > 'z') && (first < 'A' || first > 'Z') && (first < '0' || first > '9') {
		return fmt.Errorf("must start with an ASCII letter or digit (got %q)", profile)
	}
	for i := 1; i < len(profile); i++ {
		c := profile[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' {
			continue
		}
		return fmt.Errorf("contains invalid character %q (allowed: a-z, A-Z, 0-9, -, _)", c)
	}
	return nil
}

func validateGitAttrString(val string, maxLen int) error {
	if val == "" {
		return nil
	}
	if len(val) > maxLen {
		return fmt.Errorf("exceeds maximum length of %d characters", maxLen)
	}
	if !utf8.ValidString(val) {
		return errors.New("contains invalid UTF-8")
	}
	for _, r := range val {
		if r < 0x20 || r == 0x7f || unicode.IsControl(r) {
			return errors.New("must not contain control characters")
		}
	}
	return nil
}

// NormalizeBrowser returns the canonical browser preference token after
// trimming surrounding whitespace and unwrapping a single pair of matching
// outer double or single quotes. Callers must validate raw inputs with
// ValidateBrowser first so control characters, whitespace-only values, and
// overlong strings are rejected before normalization.
func NormalizeBrowser(browser string) string {
	if browser == "" {
		return ""
	}
	s := strings.TrimSpace(browser)
	switch {
	case len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"':
		s = strings.TrimSpace(s[1 : len(s)-1])
	case len(s) >= 2 && s[0] == '\'' && s[len(s)-1] == '\'':
		s = strings.TrimSpace(s[1 : len(s)-1])
	}
	return s
}

// ValidateBrowser validates a raw browser preference string (such as
// auth.browser or --browser). Only the exact empty string is valid as unset.
// Non-empty values must fit within MaxAuthBrowserLength before trimming,
// contain valid UTF-8 with no control characters, not be whitespace-only, have
// balanced outer quotes if quoted, and not start with '-' so config or flag
// values cannot inject command-line options into browser launchers.
func ValidateBrowser(browser string) error {
	if browser == "" {
		return nil
	}
	if len(browser) > MaxAuthBrowserLength {
		return fmt.Errorf("exceeds maximum length of %d characters", MaxAuthBrowserLength)
	}
	if !utf8.ValidString(browser) {
		return errors.New("contains invalid UTF-8")
	}
	for _, r := range browser {
		if r < 0x20 || r == 0x7f || unicode.IsControl(r) {
			return errors.New("must not contain control characters")
		}
	}
	trimmed := strings.TrimSpace(browser)
	if trimmed == "" {
		return errors.New("must not be whitespace-only")
	}
	unquoted := trimmed
	switch {
	case trimmed[0] == '"' || trimmed[len(trimmed)-1] == '"':
		if len(trimmed) < 2 || trimmed[0] != '"' || trimmed[len(trimmed)-1] != '"' {
			return errors.New("must not contain double quotes")
		}
		unquoted = strings.TrimSpace(trimmed[1 : len(trimmed)-1])
	case trimmed[0] == '\'' || trimmed[len(trimmed)-1] == '\'':
		if len(trimmed) < 2 || trimmed[0] != '\'' || trimmed[len(trimmed)-1] != '\'' {
			return errors.New("must not have unmatched single quotes")
		}
		unquoted = strings.TrimSpace(trimmed[1 : len(trimmed)-1])
	}
	if unquoted == "" {
		return errors.New("must not be empty")
	}
	if strings.ContainsRune(unquoted, '"') {
		return errors.New("must not contain double quotes")
	}
	if strings.HasPrefix(unquoted, "'") || strings.HasSuffix(unquoted, "'") {
		return errors.New("must not contain nested or unmatched single quotes")
	}
	if strings.HasPrefix(trimmed, "-") || strings.HasPrefix(unquoted, "-") {
		return fmt.Errorf("must not start with '-' (got %q)", browser)
	}
	return nil
}

// ValidateCredentials validates SecretRef syntax, reserved secret prefixes, and
// workload-identity field constraints on a CustomOAuth2Config.
func (oc *CustomOAuth2Config) ValidateCredentials(binaryNames ...string) error {
	if oc == nil {
		return nil
	}
	if oc.FederatedToken != "" && oc.FederatedTokenFile != "" {
		return fmt.Errorf("federatedToken and federatedTokenFile are mutually exclusive")
	}
	if oc.FederatedTokenFile != "" {
		if strings.TrimSpace(oc.FederatedTokenFile) == "" {
			return fmt.Errorf("invalid federatedTokenFile: path must not be whitespace-only")
		}
		if strings.ContainsRune(oc.FederatedTokenFile, 0) {
			return fmt.Errorf("invalid federatedTokenFile: path must not contain NUL bytes")
		}
	}
	if oc.FederatedToken != "" {
		if err := oc.FederatedToken.ValidateFor(binaryNames...); err != nil {
			return fmt.Errorf("invalid federatedToken: %w", err)
		}
	}
	if oc.Token != "" {
		if err := oc.Token.ValidateFor(binaryNames...); err != nil {
			return fmt.Errorf("invalid token: %w", err)
		}
	}
	if oc.ClientSecret != "" {
		if err := ValidateCredentialValue(oc.ClientSecret, binaryNames...); err != nil {
			return fmt.Errorf("invalid clientSecret: %w", err)
		}
	}
	if oc.Username != "" {
		if err := ValidateCredentialValue(oc.Username, binaryNames...); err != nil {
			return fmt.Errorf("invalid username: %w", err)
		}
	}
	if oc.DynamicClientRegistration != nil && oc.DynamicClientRegistration.InitialAccessToken != "" {
		if err := ValidateCredentialValue(oc.DynamicClientRegistration.InitialAccessToken, binaryNames...); err != nil {
			return fmt.Errorf("invalid dynamicClientRegistration.initialAccessToken: %w", err)
		}
	}
	switch oc.WorkloadIdentityGrantType {
	case "", WorkloadIdentityGrantClientCredentials, WorkloadIdentityGrantTokenExchange:
	default:
		return fmt.Errorf("unknown workloadIdentityGrantType %q (valid: %s, %s)",
			oc.WorkloadIdentityGrantType, WorkloadIdentityGrantClientCredentials, WorkloadIdentityGrantTokenExchange)
	}
	if err := oc.ValidateGitFields(); err != nil {
		return err
	}
	return nil
}

// Validate validates a catalog configuration.
func (c *CatalogConfig) Validate() error {
	// Validate catalog type if specified
	if c.Type != "" && !IsValidCatalogType(c.Type) {
		return fmt.Errorf("type: invalid value %q, must be one of: %v", c.Type, ValidCatalogTypes())
	}

	// Validate discovery strategy if specified
	if c.DiscoveryStrategy != "" && !IsValidDiscoveryStrategy(string(c.DiscoveryStrategy)) {
		return fmt.Errorf("discoveryStrategy: invalid value %q, must be one of: %v", c.DiscoveryStrategy, ValidDiscoveryStrategies())
	}

	// Validate artifactKinds if specified (enforce maxItems and allowed values at load time)
	if len(c.ArtifactKinds) > MaxCatalogArtifactKinds {
		return fmt.Errorf("artifactKinds: %d entries exceed the maximum of %d", len(c.ArtifactKinds), MaxCatalogArtifactKinds)
	}
	if len(c.ArtifactKinds) > 0 {
		seen := make(map[string]bool, len(c.ArtifactKinds))
		for i, kind := range c.ArtifactKinds {
			if !IsValidCatalogArtifactKind(kind) {
				return fmt.Errorf("artifactKinds[%d]: invalid value %q, must be one of: %v", i, kind, ValidCatalogArtifactKinds())
			}
			if seen[kind] {
				return fmt.Errorf("artifactKinds[%d]: duplicate value %q", i, kind)
			}
			seen[kind] = true
		}
	}

	// Validate per-catalog HTTP client config if present
	if c.HTTPClient != nil {
		if err := c.HTTPClient.Validate(); err != nil {
			return fmt.Errorf("httpClient: %w", err)
		}
	}

	return nil
}

// Validate validates the HTTP client configuration.
// Returns an error if any value is invalid.
func (h *HTTPClientConfig) Validate() error {
	// Validate duration fields
	durationFields := map[string]string{
		"timeout":                   h.Timeout,
		"retryWaitMin":              h.RetryWaitMin,
		"retryWaitMax":              h.RetryWaitMax,
		"cacheTTL":                  h.CacheTTL,
		"circuitBreakerOpenTimeout": h.CircuitBreakerOpenTimeout,
	}

	for field, value := range durationFields {
		if value != "" {
			if _, err := time.ParseDuration(value); err != nil {
				return fmt.Errorf("%s: invalid duration %q: %w", field, value, err)
			}
		}
	}

	// Validate cache type
	if h.CacheType != "" && !IsValidHTTPClientCacheType(h.CacheType) {
		return fmt.Errorf("cacheType: invalid value %q, must be one of: %v", h.CacheType, ValidHTTPClientCacheTypes())
	}

	// Validate numeric ranges
	if h.RetryMax < 0 {
		return fmt.Errorf("retryMax: must be non-negative, got %d", h.RetryMax)
	}
	if h.MemoryCacheSize < 0 {
		return fmt.Errorf("memoryCacheSize: must be non-negative, got %d", h.MemoryCacheSize)
	}
	if h.MaxCacheFileSize < 0 {
		return fmt.Errorf("maxCacheFileSize: must be non-negative, got %d", h.MaxCacheFileSize)
	}
	if h.CircuitBreakerMaxFailures < 0 {
		return fmt.Errorf("circuitBreakerMaxFailures: must be non-negative, got %d", h.CircuitBreakerMaxFailures)
	}
	if h.CircuitBreakerHalfOpenMaxRequests < 0 {
		return fmt.Errorf("circuitBreakerHalfOpenMaxRequests: must be non-negative, got %d", h.CircuitBreakerHalfOpenMaxRequests)
	}

	// The `maxItems` struct tag documents this bound for schema consumers, but
	// the config loader never applies struct tags, so an advertised cap that is
	// not checked here is not a cap. Same reasoning as allowedHosts below.
	//
	// An absent list is nothing to validate; a present but empty one is a
	// deliberate "no exceptions" and is valid.
	if entries, set := h.PrivateCIDRs(); set {
		if len(entries) > settings.MaxAllowedPrivateCIDRs {
			return fmt.Errorf("allowedPrivateCIDRs: %d entries exceed the maximum of %d",
				len(entries), settings.MaxAllowedPrivateCIDRs)
		}

		// Reject a malformed address allowlist at startup. A bad entry is
		// refused loudly here rather than dropped, because an operator who
		// mistypes a range would otherwise believe they had granted access they
		// had not.
		for i, entry := range entries {
			if _, err := NormalizeCIDR(entry); err != nil {
				return fmt.Errorf("allowedPrivateCIDRs[%d]: %q: %w", i, entry, err)
			}
		}
	}

	return nil
}

// Validate validates the CEL configuration.
// Returns an error if any value is invalid.
func (c *CELConfig) Validate() error {
	// Validate cache size
	if c.CacheSize < 0 {
		return fmt.Errorf("cacheSize: must be non-negative, got %d", c.CacheSize)
	}

	// Validate cost limit
	if c.CostLimit < 0 {
		return fmt.Errorf("costLimit: must be non-negative, got %d", c.CostLimit)
	}

	return nil
}

// Validate validates the resolver configuration.
// Returns an error if any value is invalid.
func (r *ResolverConfig) Validate() error {
	// Validate duration fields
	durationFields := map[string]string{
		"timeout":      r.Timeout,
		"phaseTimeout": r.PhaseTimeout,
	}

	for field, value := range durationFields {
		if value != "" {
			if _, err := time.ParseDuration(value); err != nil {
				return fmt.Errorf("%s: invalid duration %q: %w", field, value, err)
			}
		}
	}

	// Validate numeric ranges
	if r.MaxConcurrency < 0 {
		return fmt.Errorf("maxConcurrency: must be non-negative, got %d", r.MaxConcurrency)
	}
	if r.WarnValueSize < 0 {
		return fmt.Errorf("warnValueSize: must be non-negative, got %d", r.WarnValueSize)
	}
	if r.MaxValueSize < 0 {
		return fmt.Errorf("maxValueSize: must be non-negative, got %d", r.MaxValueSize)
	}

	return nil
}

// Validate validates the action configuration.
// Returns an error if any value is invalid.
func (a *ActionConfig) Validate() error {
	// Validate duration fields
	durationFields := map[string]string{
		"defaultTimeout": a.DefaultTimeout,
		"gracePeriod":    a.GracePeriod,
	}

	for field, value := range durationFields {
		if value != "" {
			if _, err := time.ParseDuration(value); err != nil {
				return fmt.Errorf("%s: invalid duration %q: %w", field, value, err)
			}
		}
	}

	// Validate numeric ranges
	if a.MaxConcurrency < 0 {
		return fmt.Errorf("maxConcurrency: must be non-negative, got %d", a.MaxConcurrency)
	}

	if a.CIOutput != "" {
		if _, err := output.ParseCIMode(a.CIOutput); err != nil {
			return fmt.Errorf("ciOutput: %w", err)
		}
	}

	return nil
}

// Validate validates the logging configuration.
// Returns an error if any value is invalid.
func (l *LoggingConfig) Validate() error {
	// Validate log level (must be a recognized named level or numeric V-level)
	if l.Level != "" {
		if _, err := logger.ParseLogLevel(l.Level); err != nil {
			return fmt.Errorf("level: %w", err)
		}
	}

	// Validate format
	if l.Format != "" && l.Format != LoggingFormatJSON && l.Format != LoggingFormatText && l.Format != LoggingFormatConsole {
		return fmt.Errorf("format: must be %q, %q, or %q, got %q", LoggingFormatConsole, LoggingFormatJSON, LoggingFormatText, l.Format)
	}

	return nil
}

// Validate validates the OpenTelemetry configuration.
func (t *TelemetryConfig) Validate() error {
	if t == nil {
		return nil
	}

	if ep := strings.TrimSpace(t.Endpoint); ep != "" {
		if len(ep) > 2048 {
			return errors.New("endpoint: exceeds maximum length of 2048 bytes")
		}
		if strings.Contains(ep, "://") {
			u, err := url.Parse(ep)
			if err != nil {
				return errors.New("endpoint: invalid URL")
			}
			scheme := strings.ToLower(u.Scheme)
			if scheme != "http" && scheme != "https" {
				return fmt.Errorf("endpoint: unsupported scheme %q (expected http or https)", u.Scheme)
			}
			if u.User != nil {
				return errors.New("endpoint: must not contain userinfo")
			}
			if u.Host == "" {
				return errors.New("endpoint: missing host")
			}
		} else if strings.ContainsAny(ep, "/?#@\\") {
			return errors.New("endpoint: bare host:port must not contain userinfo, path, or query components without http(s):// scheme")
		}
	}

	switch t.Protocol {
	case "", settings.OTelProtocolGRPC, settings.OTelProtocolHTTPProtobuf:
	default:
		return fmt.Errorf("protocol: invalid value %q, must be one of: %s",
			t.Protocol, strings.Join(ValidTelemetryProtocols(), ", "))
	}

	switch t.SamplerType {
	case "", "always_on", "always_off":
	case "traceidratio":
		if !(t.SamplerArg >= 0 && t.SamplerArg <= 1) {
			return fmt.Errorf("samplerArg: traceidratio requires a value between 0 and 1, got %v", t.SamplerArg)
		}
	default:
		return fmt.Errorf("samplerType: invalid value %q, must be one of: %s",
			t.SamplerType, strings.Join(ValidTelemetrySamplerTypes(), ", "))
	}

	if t.ShutdownTimeout != "" {
		d, err := time.ParseDuration(t.ShutdownTimeout)
		if err != nil {
			return fmt.Errorf("shutdownTimeout: invalid duration %q: %w", t.ShutdownTimeout, err)
		}
		if d <= 0 {
			return fmt.Errorf("shutdownTimeout: must be positive, got %q", t.ShutdownTimeout)
		}
	}

	if len(t.Headers) > settings.MaxTelemetryHeaders {
		return fmt.Errorf("headers: %d entries exceed the maximum of %d", len(t.Headers), settings.MaxTelemetryHeaders)
	}
	for k, v := range t.Headers {
		if k == "" || k != strings.TrimSpace(k) || len(k) > 256 || !validHTTPHeaderFieldName(k) {
			return fmt.Errorf("headers[%q]: invalid HTTP header name", k)
		}
		if len(v) > 8192 {
			return fmt.Errorf("headers[%q]: value exceeds maximum length of 8192 bytes", k)
		}
		if !utf8.ValidString(v) {
			return fmt.Errorf("headers[%q]: value contains invalid UTF-8", k)
		}
		for _, r := range v {
			if (r < 0x20 && r != '\t') || r == 0x7f || (r != '\t' && unicode.IsControl(r)) {
				return fmt.Errorf("headers[%q]: value must not contain control characters", k)
			}
		}
	}

	if t.CAFile != "" {
		if len(t.CAFile) > 4096 {
			return fmt.Errorf("caFile: exceeds maximum length of 4096 bytes")
		}
		if strings.TrimSpace(t.CAFile) == "" {
			return errors.New("caFile: must not be whitespace-only")
		}
		if strings.ContainsRune(t.CAFile, 0) {
			return errors.New("caFile: must not contain NUL bytes")
		}
	}

	if t.CACert != "" {
		if len(t.CACert) > 65536 {
			return fmt.Errorf("caCert: exceeds maximum length of 65536 bytes")
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM([]byte(t.CACert)) {
			return errors.New("caCert: failed to parse PEM certificate")
		}
	}

	if t.AuthProvider != "" {
		if len(t.AuthProvider) > 129 {
			return errors.New("authProvider: exceeds maximum length of 129 bytes")
		}
		handlerPart := t.AuthProvider
		if h, p, hasAt := strings.Cut(t.AuthProvider, "@"); hasAt {
			handlerPart = h
			if p == "" {
				return fmt.Errorf("authProvider: profile name after '@' must not be empty in %q", t.AuthProvider)
			}
			if err := validateGitRuleProfileName(p); err != nil {
				return fmt.Errorf("authProvider: invalid profile in %q: %w", t.AuthProvider, err)
			}
		}
		if err := validateGitRuleHandlerName(handlerPart); err != nil {
			return fmt.Errorf("authProvider: %w", err)
		}
	}

	if t.AuthScope != "" {
		if strings.TrimSpace(t.AuthProvider) == "" {
			return errors.New("authScope: requires authProvider to be set")
		}
		if err := validateGitAttrString(t.AuthScope, 1024); err != nil {
			return fmt.Errorf("authScope: %w", err)
		}
	}

	return nil
}

// CheckVersion checks if the config version is current and returns a warning message if not.
// Returns an empty string if the version is current or if version checking should be skipped.
func (c *Config) CheckVersion() string {
	if c.Version == 0 {
		return "config file has no version specified, consider adding 'version: 1'"
	}
	if c.Version < CurrentConfigVersion {
		return fmt.Sprintf("config file version %d is outdated, current version is %d", c.Version, CurrentConfigVersion)
	}
	if c.Version > CurrentConfigVersion {
		return fmt.Sprintf("config file version %d is newer than supported version %d, some features may not work", c.Version, CurrentConfigVersion)
	}
	return ""
}

// Validate validates the build configuration.
func (b *BuildConfig) Validate() error {
	// CacheDir and PluginCacheDir are validated for length by struct tags;
	// no additional semantic validation needed at this time.
	return nil
}

// Validate validates the API server configuration.
func (c *APIServerConfig) Validate() error {
	// Struct tags document the ceiling for schema consumers, but the config
	// loader does not enforce them, so the bound has to be checked here or an
	// operator can configure an arbitrarily large per-connection header buffer.
	if c.MaxHeaderBytes > settings.MaxAPIMaxHeaderBytes {
		return fmt.Errorf("maxHeaderBytes: %d exceeds the maximum of %d bytes", c.MaxHeaderBytes, settings.MaxAPIMaxHeaderBytes)
	}
	if c.MaxHeaderBytes < 0 {
		return fmt.Errorf("maxHeaderBytes: must not be negative, got %d", c.MaxHeaderBytes)
	}

	// Same reason as maxHeaderBytes above: the `maxItems` struct tag documents
	// the bound for schema consumers, but the config loader never applies
	// struct tags, so an advertised cap that is not checked here is not a cap.
	if len(c.AllowedHosts) > settings.MaxAPIAllowedHosts {
		return fmt.Errorf("allowedHosts: %d entries exceed the maximum of %d", len(c.AllowedHosts), settings.MaxAPIAllowedHosts)
	}

	// An allowlist made entirely of blank or malformed entries would leave this
	// security control configured but inert; refuse to start instead.
	if err := middleware.ValidateAllowedHosts(c.AllowedHosts); err != nil {
		return fmt.Errorf("allowedHosts: %w", err)
	}

	if err := c.Plugins.Validate(); err != nil {
		return fmt.Errorf("plugins: %w", err)
	}

	if err := c.Sandbox.Validate(); err != nil {
		return fmt.Errorf("sandbox: %w", err)
	}

	if err := c.RequestContext.Validate(); err != nil {
		return fmt.Errorf("requestContext: %w", err)
	}

	if c.TokenPassThrough != nil {
		if err := c.TokenPassThrough.Validate(); err != nil {
			return fmt.Errorf("tokenPassThrough: %w", err)
		}
	}
	return nil
}

// Validate validates API server plugin security configuration.
func (c *APIPluginConfig) Validate() error {
	if c == nil {
		return nil
	}
	if len(c.AllowedPlugins) > MaxAPIPluginListEntries {
		return fmt.Errorf("allowedPlugins: %d entries exceed the maximum of %d", len(c.AllowedPlugins), MaxAPIPluginListEntries)
	}
	for i, entry := range c.AllowedPlugins {
		if strings.TrimSpace(entry) == "" {
			return fmt.Errorf("allowedPlugins[%d]: must not be empty", i)
		}
	}
	if len(c.DeniedPlugins) > MaxAPIPluginListEntries {
		return fmt.Errorf("deniedPlugins: %d entries exceed the maximum of %d", len(c.DeniedPlugins), MaxAPIPluginListEntries)
	}
	for i, entry := range c.DeniedPlugins {
		if err := ValidateDeniedPluginEntry(entry); err != nil {
			return fmt.Errorf("deniedPlugins[%d]: %w", i, err)
		}
	}
	if len(c.AllowedCatalogs) > MaxAPIAllowedCatalogs {
		return fmt.Errorf("allowedCatalogs: %d entries exceed the maximum of %d", len(c.AllowedCatalogs), MaxAPIAllowedCatalogs)
	}
	for i, cat := range c.AllowedCatalogs {
		if strings.TrimSpace(cat) == "" {
			return fmt.Errorf("allowedCatalogs[%d]: must not be empty", i)
		}
	}
	return nil
}

// ValidateDeniedPluginEntry validates a single apiServer.plugins.deniedPlugins
// entry ("plugin", "catalog/plugin", or "catalog/*").
func ValidateDeniedPluginEntry(entry string) error {
	if entry == "" {
		return errors.New("must not be empty")
	}
	if idx := strings.IndexByte(entry, '/'); idx >= 0 {
		cat := entry[:idx]
		plug := entry[idx+1:]
		if !validPluginIdentifierSegment(cat) {
			return fmt.Errorf("invalid catalog segment in %q (expected lowercase alphanumeric with hyphens)", entry)
		}
		if plug != "*" && !validPluginIdentifierSegment(plug) {
			return fmt.Errorf("invalid plugin segment in %q (expected '*' or lowercase alphanumeric with hyphens)", entry)
		}
		return nil
	}
	if !validPluginIdentifierSegment(entry) {
		return fmt.Errorf("invalid plugin name %q (expected lowercase alphanumeric with hyphens, e.g. exec or official/exec)", entry)
	}
	return nil
}

func validPluginIdentifierSegment(seg string) bool {
	if len(seg) < 2 {
		return false
	}
	first := seg[0]
	last := seg[len(seg)-1]
	if !isLowerAlnum(first) || !isLowerAlnum(last) {
		return false
	}
	for i := 1; i < len(seg)-1; i++ {
		c := seg[i]
		if !isLowerAlnum(c) && c != '-' {
			return false
		}
	}
	return true
}

func isLowerAlnum(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
}

// Validate validates API server provider and template sandboxing configuration.
func (c *APISandboxConfig) Validate() error {
	if c == nil {
		return nil
	}
	if len(c.AllowedEnvPrefixes) > MaxAPISandboxEnvPrefixes {
		return fmt.Errorf("allowedEnvPrefixes: %d entries exceed the maximum of %d", len(c.AllowedEnvPrefixes), MaxAPISandboxEnvPrefixes)
	}
	for i, prefix := range c.AllowedEnvPrefixes {
		if err := ValidateEnvVarPrefix(prefix); err != nil {
			return fmt.Errorf("allowedEnvPrefixes[%d]: %w", i, err)
		}
	}
	if len(c.AllowedUpstreamHosts) > MaxAPISandboxUpstreamHosts {
		return fmt.Errorf("allowedUpstreamHosts: %d entries exceed the maximum of %d", len(c.AllowedUpstreamHosts), MaxAPISandboxUpstreamHosts)
	}
	for i, pattern := range c.AllowedUpstreamHosts {
		if err := ValidateAllowedUpstreamHost(pattern); err != nil {
			return fmt.Errorf("allowedUpstreamHosts[%d]: %w", i, err)
		}
	}
	return nil
}

// Validate validates API server inbound __request metadata configuration.
func (c *APIRequestContextConfig) Validate() error {
	if c == nil {
		return nil
	}
	if err := spec.ValidateRequestContextHeaders(c.AllowedHeaders); err != nil {
		return fmt.Errorf("allowedHeaders: %w", err)
	}
	return nil
}

// IsEnvAllowed reports whether reading environment variable name is permitted
// under the API server sandbox policy. An empty AllowedEnvPrefixes list denies
// all environment variable reads by default.
func (c APISandboxConfig) IsEnvAllowed(name string) bool {
	if name == "" || len(c.AllowedEnvPrefixes) == 0 {
		return false
	}
	for _, prefix := range c.AllowedEnvPrefixes {
		if prefix != "" && strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}

// ValidateEnvVarPrefix validates an environment variable prefix entry in
// apiServer.sandbox.allowedEnvPrefixes.
func ValidateEnvVarPrefix(prefix string) error {
	if prefix == "" {
		return errors.New("must not be empty")
	}
	if len(prefix) > MaxAPISandboxEnvPrefixLength {
		return fmt.Errorf("exceeds maximum length of %d characters", MaxAPISandboxEnvPrefixLength)
	}
	first := prefix[0]
	if (first < 'a' || first > 'z') && (first < 'A' || first > 'Z') && first != '_' {
		return fmt.Errorf("must start with an ASCII letter or underscore (got %q)", prefix)
	}
	for i := 1; i < len(prefix); i++ {
		ch := prefix[i]
		if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '_' {
			continue
		}
		return fmt.Errorf("contains invalid character %q in %q (allowed: A-Z, a-z, 0-9, _)", ch, prefix)
	}
	return nil
}

type parsedUpstreamHostPattern struct {
	scheme   string
	host     string
	wildcard string
	ip       net.IP
	port     string
}

// ValidateAllowedUpstreamHost validates a single pattern in
// apiServer.sandbox.allowedUpstreamHosts. Accepted forms:
//   - "api.example.com" or "api.example.com:8443" (http or https)
//   - "*.example.com" or "*.example.com:8443" (subdomain wildcard, http or https)
//   - "https://api.example.com" or "https://api.example.com:8443" (scheme + host + port)
//   - "https://*.example.com" or "http://127.0.0.1:8080" or "http://[::1]:8080"
func ValidateAllowedUpstreamHost(pattern string) error {
	_, err := parseUpstreamHostPattern(pattern)
	return err
}

func parseUpstreamHostPattern(raw string) (parsedUpstreamHostPattern, error) {
	if len(raw) > MaxAPISandboxUpstreamHostLength {
		return parsedUpstreamHostPattern{}, fmt.Errorf("exceeds maximum length of %d characters", MaxAPISandboxUpstreamHostLength)
	}
	if !utf8.ValidString(raw) {
		return parsedUpstreamHostPattern{}, errors.New("contains invalid UTF-8")
	}
	if raw != strings.TrimSpace(raw) {
		return parsedUpstreamHostPattern{}, errors.New("must not have leading or trailing whitespace")
	}
	if raw == "" {
		return parsedUpstreamHostPattern{}, errors.New("must not be empty")
	}
	for _, r := range raw {
		if r < 0x20 || r == 0x7f || unicode.IsControl(r) || unicode.IsSpace(r) {
			return parsedUpstreamHostPattern{}, errors.New("must not contain whitespace or control characters")
		}
	}

	var scheme string
	authority := raw
	if schemePart, rest, hasScheme := strings.Cut(raw, "://"); hasScheme {
		scheme = strings.ToLower(schemePart)
		if scheme != "http" && scheme != "https" {
			return parsedUpstreamHostPattern{}, fmt.Errorf("scheme in %q must be http or https", raw)
		}
		authority = rest
	}
	if authority == "" {
		return parsedUpstreamHostPattern{}, fmt.Errorf("missing host in %q", raw)
	}
	if strings.ContainsAny(authority, "/?#@\\") {
		return parsedUpstreamHostPattern{}, fmt.Errorf("must not contain path, query, fragment, or userinfo in %q", raw)
	}

	pat, err := parseHostPortOrWildcard(authority)
	if err != nil {
		return parsedUpstreamHostPattern{}, err
	}
	pat.scheme = scheme
	if scheme != "" && pat.port == "" {
		pat.port = defaultPortForScheme(scheme)
	}
	return pat, nil
}

func parseHostPortOrWildcard(authority string) (parsedUpstreamHostPattern, error) {
	if strings.HasPrefix(authority, "[") {
		var hostStr, portStr string
		if strings.HasSuffix(authority, "]") {
			hostStr = authority[1 : len(authority)-1]
		} else {
			h, p, err := net.SplitHostPort(authority)
			if err != nil {
				return parsedUpstreamHostPattern{}, fmt.Errorf("invalid bracketed host %q: %w", authority, err)
			}
			if err := validatePortNumber(p); err != nil {
				return parsedUpstreamHostPattern{}, err
			}
			hostStr = h
			portStr = p
		}
		ip := net.ParseIP(hostStr)
		if ip == nil {
			return parsedUpstreamHostPattern{}, fmt.Errorf("invalid IPv6 literal %q", hostStr)
		}
		return parsedUpstreamHostPattern{
			host: ip.String(),
			ip:   ip,
			port: portStr,
		}, nil
	}

	hostPart := authority
	var portStr string
	switch strings.Count(authority, ":") {
	case 0:
	case 1:
		h, p, err := net.SplitHostPort(authority)
		if err != nil || h == "" {
			return parsedUpstreamHostPattern{}, fmt.Errorf("invalid host:port %q", authority)
		}
		if err := validatePortNumber(p); err != nil {
			return parsedUpstreamHostPattern{}, err
		}
		hostPart = h
		portStr = p
	default:
		return parsedUpstreamHostPattern{}, fmt.Errorf("IPv6 host %q must be enclosed in brackets", authority)
	}

	if strings.HasPrefix(hostPart, "*.") {
		suffix := strings.ToLower(hostPart[2:])
		if suffix == "" || strings.Contains(suffix, "*") {
			return parsedUpstreamHostPattern{}, fmt.Errorf("invalid wildcard host %q", authority)
		}
		if net.ParseIP(suffix) != nil {
			return parsedUpstreamHostPattern{}, fmt.Errorf("wildcard host %q must not target an IP literal", authority)
		}
		if err := validateDNSName(suffix, authority); err != nil {
			return parsedUpstreamHostPattern{}, err
		}
		return parsedUpstreamHostPattern{
			host:     "*." + suffix,
			wildcard: "." + suffix,
			port:     portStr,
		}, nil
	}
	if strings.Contains(hostPart, "*") {
		return parsedUpstreamHostPattern{}, fmt.Errorf("wildcard '*' is only supported as a leading '*.' subdomain prefix (got %q)", authority)
	}

	if ip := net.ParseIP(hostPart); ip != nil {
		return parsedUpstreamHostPattern{
			host: ip.String(),
			ip:   ip,
			port: portStr,
		}, nil
	}

	lowerHost := strings.ToLower(hostPart)
	if err := validateDNSName(lowerHost, authority); err != nil {
		return parsedUpstreamHostPattern{}, err
	}
	return parsedUpstreamHostPattern{
		host: lowerHost,
		port: portStr,
	}, nil
}

func validateDNSName(host, raw string) error {
	if host == "" || strings.HasPrefix(host, ".") || strings.HasSuffix(host, ".") || strings.Contains(host, "..") {
		return fmt.Errorf("invalid hostname %q", raw)
	}
	labels := strings.Split(host, ".")
	for _, label := range labels {
		if label == "" || strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
			return fmt.Errorf("invalid hostname label in %q", raw)
		}
		for i := range len(label) {
			c := label[i]
			if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' || c == '_' {
				continue
			}
			return fmt.Errorf("invalid character %q in host %q", c, raw)
		}
	}
	// Reject all-numeric rightmost labels (e.g. "*.0.0.1" or partial IPv4 octets)
	// per RFC 3696 section 2.
	tld := labels[len(labels)-1]
	allDigits := true
	for i := range len(tld) {
		if tld[i] < '0' || tld[i] > '9' {
			allDigits = false
			break
		}
	}
	if allDigits {
		return fmt.Errorf("hostname %q top-level label must not be all-numeric", raw)
	}
	return nil
}

func defaultPortForScheme(scheme string) string {
	switch scheme {
	case "http":
		return "80"
	case "https":
		return "443"
	default:
		return ""
	}
}

// MatchAllowedUpstreamURL checks rawURL against patterns when patterns is non-empty.
// Returns nil when patterns is empty (unrestricted) or when at least one pattern
// matches rawURL's scheme, host, and port.
func MatchAllowedUpstreamURL(rawURL string, patterns []string) error {
	if len(patterns) == 0 {
		return nil
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return fmt.Errorf("invalid upstream URL %q: %w", rawURL, err)
	}
	reqScheme := strings.ToLower(u.Scheme)
	if reqScheme != "http" && reqScheme != "https" {
		return fmt.Errorf("upstream URL %q scheme %q is not permitted (expected http or https)", rawURL, u.Scheme)
	}
	if u.User != nil {
		return fmt.Errorf("upstream URL %q must not contain userinfo", rawURL)
	}
	rawHostname := strings.TrimSuffix(u.Hostname(), ".")
	if rawHostname == "" {
		return fmt.Errorf("upstream URL %q has no host", rawURL)
	}
	reqHost := strings.ToLower(rawHostname)
	reqIP := net.ParseIP(reqHost)
	reqPort := u.Port()
	if reqPort == "" {
		reqPort = defaultPortForScheme(reqScheme)
	} else if err := validatePortNumber(reqPort); err != nil {
		return fmt.Errorf("upstream URL %q: %w", rawURL, err)
	}

	for _, rawPat := range patterns {
		pat, pErr := parseUpstreamHostPattern(rawPat)
		if pErr != nil {
			return fmt.Errorf("invalid allowedUpstreamHosts pattern %q: %w", rawPat, pErr)
		}
		if pat.scheme != "" && pat.scheme != reqScheme {
			continue
		}
		if pat.port != "" && pat.port != reqPort {
			continue
		}
		switch {
		case pat.ip != nil:
			if reqIP != nil && pat.ip.Equal(reqIP) {
				return nil
			}
		case pat.wildcard != "":
			if reqIP == nil && len(reqHost) > len(pat.wildcard) && strings.HasSuffix(reqHost, pat.wildcard) {
				return nil
			}
		default:
			if reqIP == nil && reqHost == pat.host {
				return nil
			}
		}
	}

	return fmt.Errorf("upstream host %q is not in apiServer.sandbox.allowedUpstreamHosts", u.Host)
}

// Validate validates token pass-through configuration.
func (c *TokenPassThroughConfig) Validate() error {
	if c == nil {
		return nil
	}
	for i, suffix := range c.AllowedHeaders {
		suffix = strings.TrimSpace(suffix)
		if suffix == "" {
			return fmt.Errorf("allowedHeaders[%d]: must not be empty", i)
		}
		if strings.HasPrefix(http.CanonicalHeaderKey(suffix), middleware.TokenHeaderPrefix) {
			return fmt.Errorf("allowedHeaders[%d]: must not include %s prefix", i, middleware.TokenHeaderPrefix)
		}
		header := http.CanonicalHeaderKey(middleware.TokenHeaderPrefix + suffix)
		if !validHTTPHeaderFieldName(header) {
			return fmt.Errorf("allowedHeaders[%d]: invalid HTTP header suffix %q", i, c.AllowedHeaders[i])
		}
	}
	return nil
}

func validHTTPHeaderFieldName(name string) bool {
	if name == "" {
		return false
	}
	for i := range len(name) {
		c := name[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' {
			continue
		}
		switch c {
		case '!', '#', '$', '%', '&', '\'', '*', '+', '-', '.', '^', '_', '`', '|', '~':
			continue
		default:
			return false
		}
	}
	return true
}
