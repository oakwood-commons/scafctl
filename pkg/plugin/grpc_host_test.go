// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"context"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"weak"

	"github.com/oakwood-commons/scafctl-plugin-sdk/plugin/proto"
	"github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestValidatePastedRedirectURL_SchemeLessLoopback(t *testing.T) {
	t.Parallel()

	okCases := []struct {
		name        string
		value       string
		redirectURI string
		want        string
	}{
		{
			name:        "scheme-less localhost with callback path",
			value:       "localhost:8400/callback?code=abc&state=xyz",
			redirectURI: "http://localhost:8400/callback",
			want:        "http://localhost:8400/callback?code=abc&state=xyz",
		},
		{
			name:        "scheme-less localhost root path with leading and trailing whitespace",
			value:       "  localhost:45189/?code=abc&state=xyz  ",
			redirectURI: "http://localhost:45189",
			want:        "http://localhost:45189/?code=abc&state=xyz",
		},
		{
			name:        "scheme-less localhost query without slash",
			value:       "localhost:45189?code=abc",
			redirectURI: "http://localhost:45189",
			want:        "http://localhost:45189?code=abc",
		},
		{
			name:        "scheme-less localhost fragment token",
			value:       "localhost:45189#access_token=tok",
			redirectURI: "http://localhost:45189",
			want:        "http://localhost:45189#access_token=tok",
		},
		{
			name:        "uppercase host canonicalized while query case preserved",
			value:       "http://LOCALHOST:8400/callback?code=MixedCase",
			redirectURI: "http://localhost:8400/callback",
			want:        "http://localhost:8400/callback?code=MixedCase",
		},
		{
			name:        "scheme-less 127.0.0.1 loopback",
			value:       "127.0.0.1:8400/callback?code=abc",
			redirectURI: "http://127.0.0.1:8400/callback",
			want:        "http://127.0.0.1:8400/callback?code=abc",
		},
		{
			name:        "scheme-less 127.0.0.2 loopback",
			value:       "127.0.0.2:8400/callback?code=abc",
			redirectURI: "http://127.0.0.2:8400/callback",
			want:        "http://127.0.0.2:8400/callback?code=abc",
		},
		{
			name:        "scheme-less IPv6 loopback",
			value:       "[::1]:8400/callback?code=abc",
			redirectURI: "http://[::1]:8400/callback",
			want:        "http://[::1]:8400/callback?code=abc",
		},
		{
			name:        "scheme-less localhost with URL-valued error_uri query parameter",
			value:       "localhost:8400/callback?error=access_denied&error_uri=https://example.com/help",
			redirectURI: "http://localhost:8400/callback",
			want:        "http://localhost:8400/callback?error=access_denied&error_uri=https://example.com/help",
		},
		{
			name:        "scheme-less 127.0.0.1 with URL-valued iss parameter",
			value:       "127.0.0.1:8400/callback?code=abc&iss=https://issuer.example.com",
			redirectURI: "http://127.0.0.1:8400/callback",
			want:        "http://127.0.0.1:8400/callback?code=abc&iss=https://issuer.example.com",
		},
	}

	for _, tc := range okCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := normalizePastedRedirectURL(tc.value, tc.redirectURI)
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
			assert.NoError(t, validatePastedRedirectURL(tc.value, tc.redirectURI))
		})
	}

	errCases := []struct {
		name        string
		value       string
		redirectURI string
	}{
		{
			name:        "whitespace-only value rejected",
			value:       "   \t\n  ",
			redirectURI: "http://localhost:8400/callback",
		},
		{
			name:        "localhost used as outer scheme rejected",
			value:       "localhost://callback?code=SECRET",
			redirectURI: "http://localhost",
		},
		{
			name:        "scheme-less paste exceeding max length after restoring http scheme rejected",
			value:       "localhost:8400/callback?code=SECRET" + strings.Repeat("x", promptPasteMaxLen-len("localhost:8400/callback?code=SECRET")-2),
			redirectURI: "http://localhost:8400/callback",
		},
		{
			name:        "scheme-less port prefix lookalike rejected",
			value:       "localhost:84000/callback?code=SECRET",
			redirectURI: "http://localhost:8400/callback",
		},
		{
			name:        "scheme-less wrong port rejected",
			value:       "localhost:9999/callback?code=SECRET",
			redirectURI: "http://localhost:8400/callback",
		},
		{
			name:        "scheme-less wrong path rejected",
			value:       "localhost:8400/wrong?code=SECRET",
			redirectURI: "http://localhost:8400/callback",
		},
		{
			name:        "path segment boundary lookalike rejected",
			value:       "http://localhost:8400/callback-evil?code=SECRET",
			redirectURI: "http://localhost:8400/callback",
		},
		{
			name:        "userinfo in loopback URL rejected",
			value:       "http://evil@localhost:8400/callback?code=SECRET",
			redirectURI: "http://localhost:8400/callback",
		},
		{
			name:        "scheme-less rejected when expected redirect uses https",
			value:       "localhost:8400/callback?code=SECRET",
			redirectURI: "https://localhost:8400/callback",
		},
		{
			name:        "scheme-less non-loopback host rejected",
			value:       "example.com:8400/callback?code=SECRET",
			redirectURI: "http://example.com:8400/callback",
		},
	}

	for _, tc := range errCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := validatePastedRedirectURL(tc.value, tc.redirectURI)
			require.Error(t, err)
			assert.NotContains(t, err.Error(), "SECRET", "validation error must never leak pasted value")
		})
	}
}

func TestHostServiceServer_PromptAuthResponse_NormalizesSchemeLessLoopbackPaste(t *testing.T) {
	t.Parallel()

	broker := &AuthPromptBroker{}
	server := &HostServiceServer{Deps: HostServiceDeps{PromptBroker: broker}}
	defer broker.Begin("entra", func(_ context.Context, _, _ string) (string, error) {
		return "  localhost:45189/?code=abc&state=xyz  ", nil
	})()

	resp, err := server.PromptAuthResponse(context.Background(), &proto.PromptAuthResponseRequest{
		HandlerName:      "entra",
		AuthorizationUrl: "https://login.example/authorize",
		RedirectUri:      "http://localhost:45189",
	})
	require.NoError(t, err)
	assert.Equal(t, "http://localhost:45189/?code=abc&state=xyz", resp.Value)
}

func TestHostServiceServer_PromptAuthResponse_RejectsMismatchedSchemeLessPaste(t *testing.T) {
	t.Parallel()

	broker := &AuthPromptBroker{}
	server := &HostServiceServer{Deps: HostServiceDeps{PromptBroker: broker}}
	defer broker.Begin("entra", func(_ context.Context, _, _ string) (string, error) {
		return "localhost:9999/?code=SECRET", nil
	})()

	_, err := server.PromptAuthResponse(context.Background(), &proto.PromptAuthResponseRequest{
		HandlerName:      "entra",
		AuthorizationUrl: "https://login.example/authorize",
		RedirectUri:      "http://localhost:45189",
	})
	require.Error(t, err)
	assert.Equal(t, codes.InvalidArgument, status.Code(err))
	assert.NotContains(t, err.Error(), "SECRET")
}

func BenchmarkNormalizePastedRedirectURL_SchemeLess(b *testing.B) {
	paste := "localhost:8400/callback?code=a-long-authorization-code&state=some-state"
	redirect := "http://localhost:8400/callback"
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, err := normalizePastedRedirectURL(paste, redirect); err != nil {
			b.Fatal(err)
		}
	}
}

func TestAuthClientOptsWithDynamicConfig_LiveReloadAndProfileOverride(t *testing.T) {
	t.Parallel()

	reg := auth.NewRegistry()
	mock := auth.NewMockHandler("openshift")
	mock.CapabilitiesValue = []auth.Capability{auth.CapTokenHostname}
	mock.SetToken(&auth.Token{
		AccessToken: "tok-live",
		TokenType:   "Bearer",
		ExpiresAt:   time.Now().Add(time.Hour),
	})
	require.NoError(t, reg.Register(mock))

	startupCfg := &config.Config{
		Auth: config.GlobalAuthConfig{
			Handlers: map[string]config.HandlerConfig{
				"openshift": {
					ActiveProfile: "startup-prof",
					Hostname: &config.HostnameConfig{
						Aliases: map[string]string{
							"cluster-a": "https://api.startup.example.com:6443",
						},
					},
				},
			},
		},
	}

	var liveCfg atomic.Pointer[config.Config]
	var sessionOverride atomic.Pointer[string]

	baseCtx := config.WithConfig(auth.WithRegistry(context.Background(), reg), startupCfg)
	opts := AuthClientOptsWithDynamicConfig(
		baseCtx,
		func() *config.Config { return liveCfg.Load() },
		func() string {
			if p := sessionOverride.Load(); p != nil {
				return *p
			}
			return ""
		},
	)
	require.Len(t, opts, 1)

	cOpts := &clientOptions{}
	for _, o := range opts {
		o(cOpts)
	}
	require.NotNil(t, cOpts.hostDeps)
	// The openshift helper client is granted exactly the handler it resolves,
	// as a solution declaration would grant it.
	scoped := *providerPluginHostDeps(cOpts.hostDeps, *cOpts)
	scoped.PluginName = "openshift-helper"
	scoped.AllowedAuthHandlers = []string{"openshift"}
	srv := &HostServiceServer{Deps: scoped}

	// 1. When liveCfg is nil, static HostConfig fallback applies.
	resp, err := srv.GetAuthToken(context.Background(), &proto.GetAuthTokenRequest{
		HandlerName: "openshift",
		Hostname:    "cluster-a",
	})
	require.NoError(t, err)
	require.Empty(t, resp.Error)
	assert.Equal(t, "startup-prof", mock.LastContextProfile)
	require.Len(t, mock.GetTokenCalls, 1)
	assert.Equal(t, "https://api.startup.example.com:6443", mock.GetTokenCalls[0].Hostname)

	// 2. Mid-session config reload updates both activeProfile and hostname alias.
	reloadedCfg := &config.Config{
		Auth: config.GlobalAuthConfig{
			Handlers: map[string]config.HandlerConfig{
				"openshift": {
					ActiveProfile: "reloaded-prof",
					Hostname: &config.HostnameConfig{
						Aliases: map[string]string{
							"cluster-b": "https://api.reloaded.example.com:6443",
						},
					},
				},
			},
		},
	}
	liveCfg.Store(reloadedCfg)

	resp, err = srv.GetAuthToken(context.Background(), &proto.GetAuthTokenRequest{
		HandlerName: "openshift",
		Hostname:    "cluster-b",
	})
	require.NoError(t, err)
	require.Empty(t, resp.Error)
	assert.Equal(t, "reloaded-prof", mock.LastContextProfile)
	require.Len(t, mock.GetTokenCalls, 2)
	assert.Equal(t, "https://api.reloaded.example.com:6443", mock.GetTokenCalls[1].Hostname)

	// 3. Session profile override wins over reloaded config activeProfile, while
	// explicit per-request Profile="default" still overrides both.
	work := "session-work"
	sessionOverride.Store(&work)

	resp, err = srv.GetAuthToken(context.Background(), &proto.GetAuthTokenRequest{
		HandlerName: "openshift",
		Hostname:    "cluster-b",
	})
	require.NoError(t, err)
	require.Empty(t, resp.Error)
	assert.Equal(t, "session-work", mock.LastContextProfile)

	resp, err = srv.GetAuthToken(context.Background(), &proto.GetAuthTokenRequest{
		HandlerName: "openshift",
		Hostname:    "cluster-b",
		Profile:     "default",
	})
	require.NoError(t, err)
	require.Empty(t, resp.Error)
	assert.Empty(t, mock.LastContextProfile, "explicit Profile=default must override session profile override")
}

func TestBindAuthRegistryLiveHost_AuthHandlerNestedCallbackReload(t *testing.T) {
	t.Parallel()

	reg := auth.NewRegistry()
	ocp := auth.NewMockHandler("openshift")
	ocp.CapabilitiesValue = []auth.Capability{auth.CapTokenHostname}
	ocp.SetToken(&auth.Token{
		AccessToken: "nested-tok",
		TokenType:   "Bearer",
		ExpiresAt:   time.Now().Add(time.Hour),
	})
	require.NoError(t, reg.Register(ocp))

	startupCfg := &config.Config{
		Auth: config.GlobalAuthConfig{
			Handlers: map[string]config.HandlerConfig{
				"openshift": {
					ActiveProfile: "startup-auth-prof",
					Hostname: &config.HostnameConfig{
						Aliases: map[string]string{
							"init-cluster": "https://api.init.example.com:6443",
						},
					},
				},
			},
		},
	}

	// Simulate CLI startup wiring in root.go BEFORE mcp serve binds live callbacks:
	// auth-handler plugin clients receive scoped copies of HostDepsFromAuthRegistry
	// with static HostConfig and startup ProfileResolverFunc.
	startupCtx := config.WithConfig(context.Background(), startupCfg)
	authHostDeps := HostDepsFromAuthRegistry(reg)
	require.NotNil(t, authHostDeps)
	authHostDeps.HostConfig = startupCfg
	authHostDeps.ProfileResolverFunc = func(handlerName string) string {
		return auth.ResolveActiveProfile(startupCtx, handlerName)
	}
	scopedDeps := ResolvedHostDeps(WithHostDeps(authHostDeps), WithSecretScope("entra"))
	require.NotNil(t, scopedDeps)
	authPluginHostSrv := &HostServiceServer{Deps: *scopedDeps}

	// Before binding, nested callback uses startup config and profile.
	resp, err := authPluginHostSrv.GetAuthToken(context.Background(), &proto.GetAuthTokenRequest{
		HandlerName: "openshift",
		Hostname:    "init-cluster",
	})
	require.NoError(t, err)
	require.Empty(t, resp.Error)
	assert.Equal(t, "startup-auth-prof", ocp.LastContextProfile)
	require.Len(t, ocp.GetTokenCalls, 1)
	assert.Equal(t, "https://api.init.example.com:6443", ocp.GetTokenCalls[0].Hostname)

	// Bind live host callbacks as mcp serve does, then reload config and set session override.
	reloadedCfg := &config.Config{
		Auth: config.GlobalAuthConfig{
			Handlers: map[string]config.HandlerConfig{
				"openshift": {
					ActiveProfile: "reloaded-auth-prof",
					Hostname: &config.HostnameConfig{
						Aliases: map[string]string{
							"reloaded-cluster": "https://api.reloaded-nested.example.com:6443",
						},
					},
				},
			},
		},
	}
	var sessionOverride atomic.Pointer[string]
	unbind := BindAuthRegistryLiveHost(
		reg,
		startupCtx,
		func() *config.Config { return reloadedCfg },
		func() string {
			if p := sessionOverride.Load(); p != nil {
				return *p
			}
			return ""
		},
	)
	defer unbind()

	// Nested callback from already-constructed auth-handler client sees reloaded config.
	resp, err = authPluginHostSrv.GetAuthToken(context.Background(), &proto.GetAuthTokenRequest{
		HandlerName: "openshift",
		Hostname:    "reloaded-cluster",
	})
	require.NoError(t, err)
	require.Empty(t, resp.Error)
	assert.Equal(t, "reloaded-auth-prof", ocp.LastContextProfile)
	require.Len(t, ocp.GetTokenCalls, 2)
	assert.Equal(t, "https://api.reloaded-nested.example.com:6443", ocp.GetTokenCalls[1].Hostname)

	// Session profile override applies to nested auth-handler callbacks too.
	override := "mcp-session-prof"
	sessionOverride.Store(&override)
	resp, err = authPluginHostSrv.GetAuthToken(context.Background(), &proto.GetAuthTokenRequest{
		HandlerName: "openshift",
		Hostname:    "reloaded-cluster",
	})
	require.NoError(t, err)
	require.Empty(t, resp.Error)
	assert.Equal(t, "mcp-session-prof", ocp.LastContextProfile)

	// Unbind restores startup behavior cleanly while preserving the shared liveSource
	// so existing client dependencies observe subsequent rebinds.
	unbind()
	resp, err = authPluginHostSrv.GetAuthToken(context.Background(), &proto.GetAuthTokenRequest{
		HandlerName: "openshift",
		Hostname:    "init-cluster",
	})
	require.NoError(t, err)
	require.Empty(t, resp.Error)
	assert.Equal(t, "startup-auth-prof", ocp.LastContextProfile)

	// Rebind on the same auth.Registry updates already-constructed client dependencies,
	// and invoking the stale unbind from the first session does not clobber the new binding.
	reboundCfg := &config.Config{
		Auth: config.GlobalAuthConfig{
			Handlers: map[string]config.HandlerConfig{
				"openshift": {
					ActiveProfile: "rebound-auth-prof",
					Hostname: &config.HostnameConfig{
						Aliases: map[string]string{
							"rebound-cluster": "https://api.rebound-nested.example.com:6443",
						},
					},
				},
			},
		},
	}
	unbindSecond := BindAuthRegistryLiveHost(
		reg,
		startupCtx,
		func() *config.Config { return reboundCfg },
		func() string { return "rebound-session-prof" },
	)
	defer unbindSecond()

	// Stale unbind must be a no-op once rebound.
	unbind()

	resp, err = authPluginHostSrv.GetAuthToken(context.Background(), &proto.GetAuthTokenRequest{
		HandlerName: "openshift",
		Hostname:    "rebound-cluster",
	})
	require.NoError(t, err)
	require.Empty(t, resp.Error)
	assert.Equal(t, "rebound-session-prof", ocp.LastContextProfile)
	assert.Equal(t, "https://api.rebound-nested.example.com:6443", ocp.GetTokenCalls[len(ocp.GetTokenCalls)-1].Hostname)
}

func TestHostDepsFromAuthRegistry_WeakLiveSourceReclaimedOnGC(t *testing.T) {
	t.Parallel()

	var regKey weak.Pointer[auth.Registry]
	func() {
		reg := auth.NewRegistry()
		handler := auth.NewMockHandler("github")
		require.NoError(t, reg.Register(handler))
		regKey = weak.Make(reg)

		deps := HostDepsFromAuthRegistry(reg)
		require.NotNil(t, deps)
		_, ok := authRegistryLiveSources.Load(regKey)
		require.True(t, ok, "live source entry must exist while registry is reachable")
	}()

	require.Eventually(t, func() bool {
		runtime.GC()
		runtime.Gosched()
		if regKey.Value() != nil {
			return false
		}
		_, stillPresent := authRegistryLiveSources.Load(regKey)
		return !stillPresent
	}, 5*time.Second, 20*time.Millisecond, "unreachable auth.Registry and its weak liveSource map entry must be reclaimed")
}
