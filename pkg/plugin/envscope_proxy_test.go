// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"context"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/httpc"
	"github.com/oakwood-commons/scafctl/pkg/plugin/plugintestutil"
)

// upperProxyEnv is the upper-case proxy and trust-root variables an
// interactive CLI shares with its plugins, with the value each is set to.
var upperProxyEnv = map[string]string{
	"HTTP_PROXY":    "http://proxy.invalid:3128",
	"HTTPS_PROXY":   "http://proxy.invalid:3128",
	"NO_PROXY":      "127.0.0.1,localhost",
	"ALL_PROXY":     "http://proxy.invalid:3128",
	"SSL_CERT_FILE": "/etc/corp/ca.pem",
	"SSL_CERT_DIR":  "/etc/corp/certs",
}

// lowerProxyEnv is the lower-case spelling Unix tools also read.
var lowerProxyEnv = map[string]string{
	"http_proxy":  "http://proxy.invalid:3128",
	"https_proxy": "http://proxy.invalid:3128",
	"no_proxy":    "127.0.0.1,localhost",
	"all_proxy":   "http://proxy.invalid:3128",
}

func setEnvs(t *testing.T, vars map[string]string) {
	t.Helper()
	for k, v := range vars {
		t.Setenv(k, v)
	}
}

func requireEnvHas(t *testing.T, env []string, vars map[string]string) {
	t.Helper()
	for k, v := range vars {
		assert.Contains(t, env, k+"="+v, "%s must reach the plugin", k)
	}
}

func requireEnvLacks(t *testing.T, env []string, vars map[string]string) {
	t.Helper()
	for k, v := range vars {
		assert.NotContains(t, env, k+"="+v, "%s must not reach the plugin", k)
	}
}

func TestSanitizedEnvOptions_CLIModeSharesProxyAndTrustRootVariables(t *testing.T) {
	setEnvs(t, upperProxyEnv)
	t.Setenv("PATH", "/usr/bin")
	t.Setenv("GITHUB_TOKEN", "secret")
	t.Setenv("CURL_CA_BUNDLE", "/other/ca.pem")

	ctx := httpc.WithCLIProxyDefaults(context.Background())
	env, sanitized := SpawnEnvironment(SanitizedEnvOptions(ctx)...)
	require.True(t, sanitized)

	requireEnvHas(t, env, upperProxyEnv)
	assert.Contains(t, env, "PATH=/usr/bin", "the base allowlist is still granted")
	assert.NotContains(t, env, "GITHUB_TOKEN=secret", "credentials stay out of the plugin")
	assert.NotContains(t, env, "CURL_CA_BUNDLE=/other/ca.pem", "only the named trust-root variables are shared")
}

func TestSanitizedEnvOptions_CLIModeSharesLowercaseProxyVariablesOnUnix(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("environment names are case-insensitive on Windows, so one grant covers both spellings")
	}
	setEnvs(t, lowerProxyEnv)

	ctx := httpc.WithCLIProxyDefaults(context.Background())
	env, sanitized := SpawnEnvironment(SanitizedEnvOptions(ctx)...)
	require.True(t, sanitized)

	requireEnvHas(t, env, lowerProxyEnv)
}

func TestSanitizedEnvOptions_WithoutCLIModeStripsProxyAndTrustRootVariables(t *testing.T) {
	setEnvs(t, upperProxyEnv)
	if runtime.GOOS != "windows" {
		setEnvs(t, lowerProxyEnv)
	}
	t.Setenv("PATH", "/usr/bin")

	trusted := true
	explicitTrust := config.WithConfig(context.Background(), &config.Config{
		HTTPClient: config.HTTPClientConfig{TrustedProxy: &trusted},
	})

	tests := []struct {
		name string
		ctx  context.Context
	}{
		{"no marker", context.Background()},
		{"marker cleared by a network server", httpc.WithoutCLIProxyDefaults(httpc.WithCLIProxyDefaults(context.Background()))},
		{"explicit trustedProxy without the marker", explicitTrust},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env, sanitized := SpawnEnvironment(SanitizedEnvOptions(tt.ctx)...)
			require.True(t, sanitized)

			requireEnvLacks(t, env, upperProxyEnv)
			if runtime.GOOS != "windows" {
				requireEnvLacks(t, env, lowerProxyEnv)
			}
			assert.Contains(t, env, "PATH=/usr/bin", "the base allowlist is still granted")
		})
	}
}

func TestSanitizedEnvOptions_ExplicitTrustedProxyDecidesProxyVariablesInCLIMode(t *testing.T) {
	setEnvs(t, upperProxyEnv)

	proxyOnly := map[string]string{
		"HTTP_PROXY": upperProxyEnv["HTTP_PROXY"], "HTTPS_PROXY": upperProxyEnv["HTTPS_PROXY"],
		"NO_PROXY": upperProxyEnv["NO_PROXY"], "ALL_PROXY": upperProxyEnv["ALL_PROXY"],
	}
	trustRoot := map[string]string{
		"SSL_CERT_FILE": upperProxyEnv["SSL_CERT_FILE"], "SSL_CERT_DIR": upperProxyEnv["SSL_CERT_DIR"],
	}

	withTrustedProxy := func(v bool) context.Context {
		return config.WithConfig(httpc.WithCLIProxyDefaults(context.Background()), &config.Config{
			HTTPClient: config.HTTPClientConfig{TrustedProxy: &v},
		})
	}

	t.Run("opt-out keeps proxy URLs out and still shares the trust roots", func(t *testing.T) {
		env, _ := SpawnEnvironment(SanitizedEnvOptions(withTrustedProxy(false))...)
		requireEnvLacks(t, env, proxyOnly)
		requireEnvHas(t, env, trustRoot)
	})

	t.Run("explicit opt-in shares everything", func(t *testing.T) {
		env, _ := SpawnEnvironment(SanitizedEnvOptions(withTrustedProxy(true))...)
		requireEnvHas(t, env, proxyOnly)
		requireEnvHas(t, env, trustRoot)
	})
}

func TestSanitizedEnvOptions_CLIModeMergesOperatorGrants(t *testing.T) {
	setEnvs(t, upperProxyEnv)
	t.Setenv("CORP_REGION", "eu")
	t.Setenv("UNGRANTED", "hidden")

	cfg := &config.Config{}
	cfg.Plugins.Env.Allow = []string{"CORP_*"}
	ctx := config.WithConfig(httpc.WithCLIProxyDefaults(context.Background()), cfg)

	env, _ := SpawnEnvironment(SanitizedEnvOptions(ctx)...)
	requireEnvHas(t, env, upperProxyEnv)
	assert.Contains(t, env, "CORP_REGION=eu", "operator grants widen the CLI set")
	assert.NotContains(t, env, "UNGRANTED=hidden")
}

func TestProviderClientOptions_CLIModeProxyGrantsLeaveCredentialsDenied(t *testing.T) {
	t.Parallel()

	ctx := httpc.WithCLIProxyDefaults(context.Background())
	deps := EffectiveProviderHostDeps(&HostServiceDeps{}, ProviderClientOptions(ctx)...)
	require.NotNil(t, deps)

	assert.NotNil(t, deps.AllowedAuthHandlers)
	assert.Empty(t, deps.AllowedAuthHandlers, "sharing the proxy variables grants no auth handler")
	assert.NotNil(t, deps.AllowedSecretPatterns)
	assert.Empty(t, deps.AllowedSecretPatterns, "sharing the proxy variables grants no secret")
}

func TestEnvGrantOptions_NeverCarriesCLIVariables(t *testing.T) {
	t.Parallel()

	// API server pools compose EnvGrantOptions directly, so it must stay free
	// of the CLI-only variables even when the context carries the marker.
	ctx := httpc.WithCLIProxyDefaults(context.Background())
	assert.Nil(t, EnvGrantOptions(ctx, nil))
}

// TestRealBinary_CLIModeProxyVariablesReachPluginProcess proves, against a
// real plugin process, that an interactive CLI context shares the proxy and
// trust-root variables while a context without the marker does not.
func TestRealBinary_CLIModeProxyVariablesReachPluginProcess(t *testing.T) {
	if testing.Short() {
		t.Skip("requires go build + real process")
	}
	setEnvs(t, upperProxyEnv)
	t.Setenv("ISOLATION_SECRET", "hidden")

	sandbox := plugintestutil.NewDetachedSandbox(t, plugintestutil.Config{})
	t.Setenv("TMPDIR", sandbox.Dir)

	keys := []string{"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "ALL_PROXY", "SSL_CERT_FILE", "SSL_CERT_DIR", "ISOLATION_SECRET"}

	cliCtx := httpc.WithCLIProxyDefaults(context.Background())
	v := runEnvAction(t, sandbox, ProviderClientOptions(cliCtx), keys...)
	for k, want := range upperProxyEnv {
		assert.Equal(t, want, v[k], "%s must be visible to a CLI-mode plugin", k)
	}
	assert.Empty(t, v["ISOLATION_SECRET"], "an ungranted variable stays hidden")

	v = runEnvAction(t, sandbox, ProviderClientOptions(httpc.WithoutCLIProxyDefaults(context.Background())), keys...)
	for k := range upperProxyEnv {
		assert.Empty(t, v[k], "%s must be hidden from a plugin outside CLI mode", k)
	}

	sandbox.RequireClean(t, 5*time.Second)
}
