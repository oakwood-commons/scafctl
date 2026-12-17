// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package httpc

import (
	"context"
	"time"

	"github.com/go-logr/logr"

	"github.com/oakwood-commons/scafctl/pkg/config"
)

// parseDurationOr parses s as a time.Duration, returning fallback when s is
// empty or unparseable. Parse failures are logged with the given field name.
func parseDurationOr(s string, fallback time.Duration, logger logr.Logger, field string) time.Duration {
	if s == "" {
		return fallback
	}
	if logger.GetSink() == nil {
		logger = logr.Discard()
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		logger.Error(err, "invalid duration, using default", "field", field, "value", s)
		return fallback
	}
	return d
}

// NewClientFromAppConfig creates an httpc.Client from a scafctl config.HTTPClientConfig.
// It uses scafctl-specific defaults (XDG cache dir, app-name-based prefix, OTel metrics)
// as the base, then overlays the string-based config values.
//
// The cfg parameter can be nil, in which case scafctl defaults are used --
// including the same default deny-private policy and disabled proxy routing
// an explicit, all-fields-unset configuration gets below.
func NewClientFromAppConfig(cfg *config.HTTPClientConfig, logger logr.Logger) *Client {
	return NewClient(httpClientConfigFromAppConfig(cfg, logger))
}

// NewClientFromContext creates an httpc.Client from the application
// configuration and CLI proxy-defaults marker carried on ctx. Callers running
// inside a CLI command receive CLI proxy defaults unless explicitly overridden
// in config; callers outside CLI mode (servers, library embedders) remain
// fail-closed by default.
func NewClientFromContext(ctx context.Context, logger logr.Logger) *Client {
	return NewClient(httpClientConfigFromContext(ctx, logger))
}

// httpClientConfigFromContext builds the ClientConfig for ctx, honoring both
// config.FromContext(ctx) and CLIProxyDefaultsFromContext(ctx).
func httpClientConfigFromContext(ctx context.Context, logger logr.Logger) *ClientConfig {
	var httpCfg *config.HTTPClientConfig
	if appCfg := config.FromContext(ctx); appCfg != nil {
		httpCfg = &appCfg.HTTPClient
	}
	return httpClientConfigFromAppConfigWithDefaults(httpCfg, CLIProxyDefaultsFromContext(ctx), logger)
}

// httpClientConfigFromAppConfig builds the ClientConfig that
// NewClientFromAppConfig hands to NewClient. Split out from
// NewClientFromAppConfig so tests can assert on the resolved IPPolicy and
// Transport directly, rather than reaching through the client's wrapped
// transport chain (OTel, retry, cache) to find them.
func httpClientConfigFromAppConfig(cfg *config.HTTPClientConfig, logger logr.Logger) *ClientConfig {
	return httpClientConfigFromAppConfigWithDefaults(cfg, false, logger)
}

func httpClientConfigFromAppConfigWithDefaults(cfg *config.HTTPClientConfig, cliProxyDefaults bool, logger logr.Logger) *ClientConfig {
	clientCfg := DefaultConfig()
	clientCfg.Logger = logger

	if cfg == nil {
		// nil gets the same protections as an explicit, all-fields-unset
		// configuration: the default deny-private policy, with proxy routing
		// and proxy DNS resolution enabled only when cliProxyDefaults is set.
		clientCfg.IPPolicy = &IPPolicy{
			TrustProxyResolution: cliProxyDefaults,
		}
		clientCfg.Transport = ProxyAwareTransport(cliProxyDefaults)
		return clientCfg
	}

	clientCfg.Timeout = parseDurationOr(cfg.Timeout, clientCfg.Timeout, logger, "timeout")
	if cfg.RetryMax > 0 {
		clientCfg.RetryMax = cfg.RetryMax
	}
	clientCfg.RetryWaitMin = parseDurationOr(cfg.RetryWaitMin, clientCfg.RetryWaitMin, logger, "retryWaitMin")
	clientCfg.RetryWaitMax = parseDurationOr(cfg.RetryWaitMax, clientCfg.RetryWaitMax, logger, "retryWaitMax")

	if cfg.EnableCache != nil {
		clientCfg.EnableCache = *cfg.EnableCache
	}
	if cfg.CacheType != "" {
		clientCfg.CacheType = CacheType(cfg.CacheType)
	}
	if cfg.CacheDir != "" {
		clientCfg.CacheDir = cfg.CacheDir
	}
	clientCfg.CacheTTL = parseDurationOr(cfg.CacheTTL, clientCfg.CacheTTL, logger, "cacheTTL")
	if cfg.CacheKeyPrefix != "" {
		clientCfg.CacheKeyPrefix = cfg.CacheKeyPrefix
	}
	if cfg.MaxCacheFileSize > 0 {
		clientCfg.MaxCacheFileSize = cfg.MaxCacheFileSize
	}
	if cfg.MemoryCacheSize > 0 {
		clientCfg.MemoryCacheSize = cfg.MemoryCacheSize
	}

	if cfg.EnableCircuitBreaker != nil {
		clientCfg.EnableCircuitBreaker = *cfg.EnableCircuitBreaker
	}
	if cfg.CircuitBreakerMaxFailures > 0 || cfg.CircuitBreakerOpenTimeout != "" || cfg.CircuitBreakerHalfOpenMaxRequests > 0 {
		clientCfg.CircuitBreakerConfig = DefaultCircuitBreakerConfig()
		if cfg.CircuitBreakerMaxFailures > 0 {
			clientCfg.CircuitBreakerConfig.MaxFailures = cfg.CircuitBreakerMaxFailures
		}
		clientCfg.CircuitBreakerConfig.OpenTimeout = parseDurationOr(
			cfg.CircuitBreakerOpenTimeout,
			clientCfg.CircuitBreakerConfig.OpenTimeout,
			logger, "circuitBreakerOpenTimeout",
		)
		if cfg.CircuitBreakerHalfOpenMaxRequests > 0 {
			clientCfg.CircuitBreakerConfig.HalfOpenMaxRequests = cfg.CircuitBreakerHalfOpenMaxRequests
		}
	}

	if cfg.EnableCompression != nil {
		clientCfg.EnableCompression = *cfg.EnableCompression
	}

	// Which destination addresses this client may reach. Enforced upstream at
	// dial time, against the resolved address.
	//
	// A malformed entry fails closed: the client keeps the default deny-all
	// policy rather than starting with weaker protection than the operator
	// asked for. Config validation rejects malformed entries at startup, so
	// reaching this branch means validation was bypassed.
	policy, policyErr := PolicyFromAppConfig(cfg)
	if policyErr != nil {
		if logger.GetSink() != nil {
			logger.Error(policyErr, "invalid address allowlist; denying all private addresses",
				"field", AllowedPrivateCIDRsKey)
		}
		policy = &IPPolicy{}
	} else if cfg.TrustProxyResolution == nil && cliProxyDefaults {
		withTrust := *policy
		withTrust.TrustProxyResolution = true
		policy = &withTrust
	}
	clientCfg.IPPolicy = policy

	// A proxied request is dialed to the proxy, not the target, so it never
	// reaches the dial-time check the rest of this policy relies on. Disable
	// proxy routing by default outside CLI mode unless TrustedProxy is set
	// explicitly; see ProxyAwareTransport for the full reasoning.
	trustedProxy := TrustedProxy(cfg)
	if cfg.TrustedProxy == nil && cliProxyDefaults {
		trustedProxy = true
	}
	if clientCfg.Transport == nil {
		clientCfg.Transport = ProxyAwareTransport(trustedProxy)
	}

	if cfg.MaxResponseBodySize > 0 {
		clientCfg.MaxResponseBodySize = cfg.MaxResponseBodySize
	}

	return clientCfg
}
