// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package httpprovider

import (
	"context"
	"net/http"
	"strings"

	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/runmode"
)

// allowedUpstreamHostsFromContext returns the active API server upstream host
// allowlist when executing in runmode.API, or nil otherwise.
func allowedUpstreamHostsFromContext(ctx context.Context) []string {
	if runmode.FromContext(ctx) != runmode.API {
		return nil
	}
	cfg := config.FromContext(ctx)
	if cfg == nil || len(cfg.APIServer.Sandbox.AllowedUpstreamHosts) == 0 {
		return nil
	}
	return cfg.APIServer.Sandbox.AllowedUpstreamHosts
}

// upstreamAllowlistKey returns a deterministic cache-key fragment for pooled
// HTTP clients so configurations remain distinguishable.
func upstreamAllowlistKey(ctx context.Context) string {
	hosts := allowedUpstreamHostsFromContext(ctx)
	if len(hosts) == 0 {
		return ""
	}
	return strings.Join(hosts, ",")
}

// validateUpstreamURL enforces apiServer.sandbox.allowedUpstreamHosts when
// running in API server mode.
func validateUpstreamURL(ctx context.Context, rawURL string) error {
	hosts := allowedUpstreamHostsFromContext(ctx)
	if len(hosts) == 0 {
		return nil
	}
	return config.MatchAllowedUpstreamURL(rawURL, hosts)
}

// enforceUpstreamAllowlistOnRedirect wraps an HTTP client's CheckRedirect hook
// so redirects to disallowed upstream hosts are blocked in API server mode.
func enforceUpstreamAllowlistOnRedirect(prev func(req *http.Request, via []*http.Request) error) func(req *http.Request, via []*http.Request) error {
	return func(req *http.Request, via []*http.Request) error {
		if req != nil && req.URL != nil {
			if err := validateUpstreamURL(req.Context(), req.URL.String()); err != nil {
				return err
			}
		}
		if prev != nil {
			return prev(req, via)
		}
		return nil
	}
}
