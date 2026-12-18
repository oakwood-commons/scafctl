// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package httpc

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"

	"golang.org/x/net/http/httpproxy"

	upstream "github.com/oakwood-commons/httpc"

	"github.com/oakwood-commons/scafctl/pkg/config"
)

// Configuration path constants cited in user-facing error messages so a denial
// or proxy-policy failure points at a setting the user can actually change,
// rather than at a Go struct field name.
const (
	// AllowedPrivateCIDRsKey is the configuration path users set to exempt an
	// address range from private-address blocking.
	AllowedPrivateCIDRsKey = "httpClient.allowedPrivateCIDRs"

	// TrustedProxyKey is the configuration path controlling whether ambient
	// HTTP_PROXY/HTTPS_PROXY routing is enabled for policy-protected clients.
	TrustedProxyKey = "httpClient.trustedProxy"

	// TrustProxyResolutionKey is the configuration path controlling whether a
	// proxied request whose target host does not resolve locally may proceed.
	TrustProxyResolutionKey = "httpClient.trustProxyResolution"
)

type cliProxyDefaultsKey struct{}

// WithCLIProxyDefaults marks ctx as an interactive CLI execution context where
// unset httpClient.trustedProxy and httpClient.trustProxyResolution settings
// default to true so ambient HTTP_PROXY/HTTPS_PROXY environments work without
// extra configuration. Explicit values in config.Config (including false) always
// take precedence over this marker.
//
// Do not attach this marker to network-serving contexts (REST API server,
// remote HTTP/SSE MCP) or untrusted library hosts; leaving it absent keeps
// proxy routing and proxy DNS resolution fail-closed by default.
func WithCLIProxyDefaults(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, cliProxyDefaultsKey{}, true)
}

// WithoutCLIProxyDefaults clears any CLI proxy default marker on ctx so
// network-serving handlers remain fail-closed even when wrapped around a parent
// context that carried WithCLIProxyDefaults.
func WithoutCLIProxyDefaults(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, cliProxyDefaultsKey{}, false)
}

// CLIProxyDefaultsFromContext reports whether ctx carries the CLI proxy
// defaults marker (WithCLIProxyDefaults). Returns false for nil or unmarked
// contexts.
func CLIProxyDefaultsFromContext(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, _ := ctx.Value(cliProxyDefaultsKey{}).(bool)
	return v
}

// ErrBlockedByPolicy reports that a request was refused because its destination
// address is not permitted. Errors wrap it, so callers match with errors.Is.
var ErrBlockedByPolicy = upstream.ErrBlockedByPolicy

// NormalizeCIDR converts a single allowlist entry into CIDR form.
//
// Re-exported from the config package so that configuration validation and the
// runtime policy always agree on what a valid entry is.
func NormalizeCIDR(entry string) (string, error) {
	return config.NormalizeCIDR(entry)
}

// PolicyFromAppConfig derives the destination-address policy for a client from
// application configuration.
//
// The zero value denies private, loopback, and link-local addresses. Cloud
// metadata addresses are denied unconditionally and cannot be re-enabled by any
// configuration this function produces.
//
// Precedence follows the upstream library exactly, because these settings carry
// the same names there and a reader should not have to learn two rule sets:
//
//   - allowPrivateIPs: true opens every private range at once.
//   - allowedPrivateCIDRs, when present, WINS over allowPrivateIPs and narrows
//     the client to just the listed ranges. Tightening a legacy configuration by
//     adding an allowlist must actually tighten it.
//   - A present but EMPTY allowedPrivateCIDRs means "no exceptions" and still
//     overrides allowPrivateIPs. Only an absent (nil) list leaves it in force.
//
// A nil cfg yields the default deny policy.
func PolicyFromAppConfig(cfg *config.HTTPClientConfig) (*upstream.IPPolicy, error) {
	if cfg == nil {
		return &upstream.IPPolicy{}, nil
	}

	policy := &upstream.IPPolicy{}
	if cfg.AllowPrivateIPs != nil && *cfg.AllowPrivateIPs {
		policy = upstream.AllowAllPrivateIPs()
	}

	// "Set" is the test, not "non-empty": an explicitly empty list is a
	// deliberate "no exceptions" and must override allowPrivateIPs.
	if entries, set := cfg.PrivateCIDRs(); set {
		normalized := make([]string, 0, len(entries))
		for i, entry := range entries {
			cidr, err := NormalizeCIDR(entry)
			if err != nil {
				return nil, fmt.Errorf("%s[%d] %q: %w", AllowedPrivateCIDRsKey, i, entry, err)
			}
			normalized = append(normalized, cidr)
		}

		allowlisted, err := upstream.NewIPPolicy(normalized...)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", AllowedPrivateCIDRsKey, err)
		}
		policy = allowlisted
	}

	// Applies to whichever policy was resolved above, including the implicit
	// deny-all one, so it does not require an allowlist to be set.
	if cfg.TrustProxyResolution != nil {
		withTrust := *policy
		withTrust.TrustProxyResolution = *cfg.TrustProxyResolution
		policy = &withTrust
	}

	return policy, nil
}

// PolicyFromContext derives the destination-address policy from the application
// configuration carried on ctx.
//
// An unusable allowlist yields the default fail-closed deny policy so a
// configuration problem narrows what a client may reach rather than widening
// it. Callers that need to report why an allowlist was rejected should use
// PolicyFromAppConfig directly; configuration validation already rejects a
// malformed allowlist at startup.
//
// TrustProxyResolution follows three-way precedence:
//  1. Explicit httpClient.trustProxyResolution in config (true or false) wins.
//  2. Otherwise, CLIProxyDefaultsFromContext(ctx) defaults it to true in CLI
//     mode.
//  3. Otherwise, it defaults to false (server / library fail-closed default).
func PolicyFromContext(ctx context.Context) *upstream.IPPolicy {
	appCfg := config.FromContext(ctx)
	if appCfg == nil {
		return &upstream.IPPolicy{
			TrustProxyResolution: CLIProxyDefaultsFromContext(ctx),
		}
	}
	policy, err := PolicyFromAppConfig(&appCfg.HTTPClient)
	if err != nil {
		return &upstream.IPPolicy{}
	}
	if appCfg.HTTPClient.TrustProxyResolution == nil && CLIProxyDefaultsFromContext(ctx) {
		withTrust := *policy
		withTrust.TrustProxyResolution = true
		return &withTrust
	}
	return policy
}

// TrustedProxy reports whether cfg marks a configured proxy as trusted to
// enforce its own destination-address egress policy.
//
// A proxied request is dialed to the proxy, not the target, so the dial-time
// IP check never runs for that hop -- only a local-DNS pre-check does, ahead
// of handing the request to the proxy. When the proxy's own resolution can
// differ from that local answer (split-horizon DNS, a rebind between check
// and hand-off), the proxy can still connect somewhere the local check never
// saw. Defaulting to false (nil cfg or unset field) disables proxy routing
// entirely for a policy-protected client rather than accept that gap
// silently; set TrustedProxy explicitly once the proxy is known to enforce
// an equivalent policy itself.
func TrustedProxy(cfg *config.HTTPClientConfig) bool {
	if cfg == nil || cfg.TrustedProxy == nil {
		return false
	}
	return *cfg.TrustedProxy
}

// TrustProxyResolution reports whether cfg explicitly allows a proxied request
// whose target hostname cannot be resolved locally to proceed. Defaults to
// false when cfg is nil or the field is unset.
func TrustProxyResolution(cfg *config.HTTPClientConfig) bool {
	if cfg == nil || cfg.TrustProxyResolution == nil {
		return false
	}
	return *cfg.TrustProxyResolution
}

// TrustedProxyFromContext derives the effective trusted-proxy setting from ctx:
//  1. Explicit httpClient.trustedProxy in config (true or false) wins.
//  2. Otherwise, CLIProxyDefaultsFromContext(ctx) defaults it to true in CLI
//     mode.
//  3. Otherwise, it defaults to false (server / library fail-closed default).
func TrustedProxyFromContext(ctx context.Context) bool {
	if appCfg := config.FromContext(ctx); appCfg != nil && appCfg.HTTPClient.TrustedProxy != nil {
		return *appCfg.HTTPClient.TrustedProxy
	}
	return CLIProxyDefaultsFromContext(ctx)
}

// TrustProxyResolutionFromContext derives the effective proxy DNS resolution
// setting from ctx using the same three-way precedence as
// TrustedProxyFromContext: explicit config value > CLI context marker > false.
func TrustProxyResolutionFromContext(ctx context.Context) bool {
	if appCfg := config.FromContext(ctx); appCfg != nil && appCfg.HTTPClient.TrustProxyResolution != nil {
		return *appCfg.HTTPClient.TrustProxyResolution
	}
	return CLIProxyDefaultsFromContext(ctx)
}

// ExplainBlocked annotates a destination-address denial with the configuration
// key that would permit it, and returns every other error unchanged.
//
// The upstream message names a Go struct field, which is accurate for a library
// consumer and useless to someone editing a configuration file. Call this where
// an error reaches the user.
//
// Upstream also has non-exemptible denials -- cloud metadata addresses and
// IPv6 transition prefixes -- which it marks "cannot be allowed by policy"
// (including through the embedded-IPv4 wrap, which retains the inner text).
// Pointing an operator at the allowlist there would be contradictory (the
// denial already said no policy can allow it), so those get a plain
// "no setting permits this" instead.
func ExplainBlocked(err error) error {
	if err == nil || !errors.Is(err, ErrBlockedByPolicy) {
		return err
	}
	if strings.Contains(err.Error(), "cannot be allowed by policy") {
		return fmt.Errorf("%w (no configuration setting can permit this destination)", err)
	}
	return fmt.Errorf("%w (to permit this destination, add its address range to %s; "+
		"cloud metadata addresses can never be permitted)", err, AllowedPrivateCIDRsKey)
}

// ExplainRequestError annotates an HTTP request error with actionable
// configuration guidance when SSRF or proxy policy blocked the request, and
// returns all other errors unchanged. Every annotated error wraps err with %w
// so callers' errors.Is and errors.As checks continue to match.
//
// In addition to ExplainBlocked's destination-address explanations, this checks
// whether an ambient proxy (HTTP_PROXY/HTTPS_PROXY, honoring NO_PROXY) applies
// to the failing request URL when local DNS returned "no such host" for the
// target host:
//   - If proxy routing is disabled (TrustedProxyFromContext(ctx) == false),
//     points to httpClient.trustedProxy.
//   - If proxy routing is enabled but local DNS resolution is still required
//     (TrustProxyResolutionFromContext(ctx) == false), points to
//     httpClient.trustProxyResolution.
func ExplainRequestError(ctx context.Context, req *http.Request, err error) error {
	if err == nil {
		return nil
	}

	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) && dnsErr.IsNotFound {
		reqURL := requestURL(req, err)
		if dnsMatchesTargetHost(dnsErr, reqURL) && proxyMatchesURL(reqURL) {
			if !TrustedProxyFromContext(ctx) {
				return fmt.Errorf("%w (HTTP_PROXY/HTTPS_PROXY is configured for this host, "+
					"but proxy routing is disabled; set %s to true to route through the proxy)",
					err, TrustedProxyKey)
			}
			if !TrustProxyResolutionFromContext(ctx) {
				return fmt.Errorf("%w (local DNS could not resolve the target host for a proxied request; "+
					"set %s to true to let the proxy resolve it)",
					err, TrustProxyResolutionKey)
			}
		}
	}

	return ExplainBlocked(err)
}

// ExplainURLError is a convenience wrapper around ExplainRequestError for
// callers that only hold the target URL string (such as client.Get calls).
func ExplainURLError(ctx context.Context, rawURL string, err error) error {
	if err == nil {
		return nil
	}
	var req *http.Request
	if rawURL != "" {
		if u, parseErr := url.Parse(rawURL); parseErr == nil {
			req = &http.Request{URL: u}
		}
	}
	return ExplainRequestError(ctx, req, err)
}

// dnsMatchesTargetHost reports whether dnsErr's host matches reqURL's host so a
// DNS failure for the proxy server itself is never misattributed to the target.
func dnsMatchesTargetHost(dnsErr *net.DNSError, reqURL *url.URL) bool {
	if reqURL == nil {
		return false
	}
	targetHost := strings.TrimSuffix(reqURL.Hostname(), ".")
	if dnsErr == nil || dnsErr.Name == "" || targetHost == "" {
		return true
	}
	dnsHost := strings.TrimSuffix(dnsErr.Name, ".")
	return strings.EqualFold(dnsHost, targetHost)
}

// requestURL prefers urlErr.URL over req.URL so failures on a redirect hop are
// evaluated against the failing hop's URL (and NO_PROXY entry) rather than the
// initial request URL.
func requestURL(req *http.Request, err error) *url.URL {
	var urlErr *url.Error
	if errors.As(err, &urlErr) && urlErr.URL != "" {
		if u, parseErr := url.Parse(urlErr.URL); parseErr == nil {
			return u
		}
	}
	if req != nil && req.URL != nil {
		return req.URL
	}
	return nil
}

func proxyMatchesURL(u *url.URL) bool {
	if u == nil {
		return false
	}
	proxyURL, err := httpproxy.FromEnvironment().ProxyFunc()(u)
	return err == nil && proxyURL != nil
}
