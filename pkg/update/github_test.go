// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package update

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/auth/oauth2"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/httpc"
	"github.com/oakwood-commons/scafctl/pkg/secrets"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/input"
)

func allowLoopbackCtx(base context.Context) context.Context {
	return config.WithConfig(base, &config.Config{
		HTTPClient: config.HTTPClientConfig{
			AllowedPrivateCIDRs: config.PrivateCIDRList("127.0.0.0/8", "::1/128"),
			RetryMax:            1,
			RetryWaitMin:        "5ms",
			RetryWaitMax:        "10ms",
		},
	})
}

func TestGitHubBackend_DownloadCrossHostRedirectStripsAuthHeader(t *testing.T) {
	// Clear ambient GitHub env vars to ensure deterministic credential resolution.
	t.Setenv("GH_TOKEN", "secret-enterprise-token")
	t.Setenv("GITHUB_TOKEN", "")

	var s3SawAuth atomic.Value
	var s3Hits atomic.Int32

	// Server 2: simulates S3 / Azure Blob signed download storage on a distinct origin.
	s3Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s3Hits.Add(1)
		s3SawAuth.Store(r.Header.Get("Authorization"))
		if r.Header.Get("Authorization") != "" {
			// Real S3 presigned URLs reject requests carrying an extra Authorization header with 400!
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte("InvalidArgument: Only one auth mechanism allowed"))
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("streamed-release-binary-payload"))
	}))
	defer s3Srv.Close()

	var apiSawAccept atomic.Value
	var apiSawAuth atomic.Value

	// Server 1: simulates GitHub REST Release Asset API returning 302 Found to S3.
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		apiSawAccept.Store(r.Header.Get("Accept"))
		apiSawAuth.Store(r.Header.Get("Authorization"))
		require.Equal(t, "/repos/example-org/mycli/releases/assets/42", r.URL.Path)
		http.Redirect(w, r, s3Srv.URL+"/signed-blob?sig=xyz", http.StatusFound)
	}))
	defer apiSrv.Close()

	backend := NewGitHubBackend(GitHubConfig{
		Owner:                "example-org",
		Repo:                 "mycli",
		APIBaseURL:           apiSrv.URL,
		DisableGHCLIFallback: true,
	}, "mycli")

	var downloaded bytes.Buffer
	err := backend.Download(allowLoopbackCtx(context.Background()), Asset{
		ID:     42,
		Name:   "mycli_1.2.0_Linux_x86_64.tar.gz",
		APIURL: apiSrv.URL + "/repos/example-org/mycli/releases/assets/42",
	}, &downloaded)
	require.NoError(t, err)

	assert.Equal(t, "application/octet-stream", apiSawAccept.Load())
	assert.Equal(t, "Bearer secret-enterprise-token", apiSawAuth.Load())
	assert.EqualValues(t, 1, s3Hits.Load())
	assert.Empty(t, s3SawAuth.Load(), "Authorization header MUST be stripped on cross-host 302 redirect")
	assert.Equal(t, "streamed-release-binary-payload", downloaded.String())
}

func TestGitHubBackend_EnforcesHTTPCIPPolicy(t *testing.T) {
	t.Setenv("GH_TOKEN", "")
	t.Setenv("GITHUB_TOKEN", "")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"tag_name":"v1.2.0"}`))
	}))
	defer srv.Close()

	backend := NewGitHubBackend(GitHubConfig{
		Owner:                "oakwood-commons",
		Repo:                 "scafctl",
		APIBaseURL:           srv.URL,
		DisableGHCLIFallback: true,
	}, "scafctl")

	// Default context (no AllowedPrivateCIDRs) must block 127.0.0.1 via httpc IPPolicy.
	_, err := backend.Latest(context.Background(), ResolveOptions{})
	require.Error(t, err)
	assert.ErrorIs(t, err, httpc.ErrBlockedByPolicy)

	err = backend.Download(context.Background(), Asset{
		Name:   "test.tar.gz",
		APIURL: srv.URL + "/repos/oakwood-commons/scafctl/releases/assets/1",
	}, &bytes.Buffer{})
	require.Error(t, err)
	assert.ErrorIs(t, err, httpc.ErrBlockedByPolicy)
}

func TestGitHubBackend_EndpointsAndCredentialChain(t *testing.T) {
	t.Setenv("GH_TOKEN", "")
	t.Setenv("GITHUB_TOKEN", "")

	var lastPath atomic.Value
	var lastAuth atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lastPath.Store(r.URL.Path)
		lastAuth.Store(r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/repos/oakwood-commons/scafctl/releases/latest":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tag_name": "v1.4.0",
				"name":     "v1.4.0",
			})
		case "/repos/oakwood-commons/scafctl/releases/tags/v1.3.0":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tag_name": "v1.3.0",
				"name":     "v1.3.0",
			})
		case "/repos/oakwood-commons/scafctl/releases":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"tag_name": "v1.5.0-alpha.1", "prerelease": true},
				{"tag_name": "v1.4.0", "prerelease": false},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	// Wire a mock auth handler in context to verify auth.Registry token lookup.
	mockHandler := auth.NewMockHandler("github")
	mockHandler.SetAuthenticated(&auth.Claims{Subject: "octocat"})
	mockHandler.GetTokenResult = &auth.Token{AccessToken: "registry-handler-token"}

	reg := auth.NewRegistry()
	require.NoError(t, reg.Register(mockHandler))
	ctx := auth.WithRegistry(allowLoopbackCtx(context.Background()), reg)

	backend := NewGitHubBackend(GitHubConfig{
		Owner:                "oakwood-commons",
		Repo:                 "scafctl",
		APIBaseURL:           srv.URL,
		AuthHandler:          "github",
		DisableGHCLIFallback: true,
	}, "scafctl")

	// Stable default hits /releases/latest and uses registry token.
	rel, err := backend.Latest(ctx, ResolveOptions{})
	require.NoError(t, err)
	assert.Equal(t, "1.4.0", rel.Version)
	assert.Equal(t, "/repos/oakwood-commons/scafctl/releases/latest", lastPath.Load())
	assert.Equal(t, "Bearer registry-handler-token", lastAuth.Load())

	// TargetVersion hits /releases/tags/v1.3.0.
	relPin, err := backend.Latest(ctx, ResolveOptions{TargetVersion: "1.3.0"})
	require.NoError(t, err)
	assert.Equal(t, "1.3.0", relPin.Version)
	assert.Equal(t, "/repos/oakwood-commons/scafctl/releases/tags/v1.3.0", lastPath.Load())

	// IncludePreReleases hits /releases and selects 1.5.0-alpha.1.
	relPre, err := backend.Latest(ctx, ResolveOptions{IncludePreReleases: true})
	require.NoError(t, err)
	assert.Equal(t, "1.5.0-alpha.1", relPre.Version)
	assert.Equal(t, "/repos/oakwood-commons/scafctl/releases", lastPath.Load())
}

func TestGitHubBackend_RequireAuth_TTYPromptStderrVsNonTTYFailFast(t *testing.T) {
	t.Setenv("GH_TOKEN", "")
	t.Setenv("GITHUB_TOKEN", "")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer post-login-token" {
			w.WriteHeader(http.StatusNotFound) // Private GitHub repos return 404 when unauthenticated
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"tag_name":"v2.0.0"}`))
	}))
	defer srv.Close()

	t.Run("non-TTY fails fast with actionable remediation", func(t *testing.T) {
		mockHandler := auth.NewMockHandler("github")
		mockHandler.SetNotAuthenticated()
		reg := auth.NewRegistry()
		require.NoError(t, reg.Register(mockHandler))
		ctx := auth.WithRegistry(allowLoopbackCtx(context.Background()), reg)

		backend := NewGitHubBackend(
			GitHubConfig{
				Owner:                "example-org",
				Repo:                 "private-cli",
				APIBaseURL:           srv.URL,
				AuthHandler:          "github",
				RequireAuth:          true,
				DisableGHCLIFallback: true,
			},
			"mycli",
			WithGitHubTTYDetector(func() bool { return false }),
		)

		_, err := backend.Latest(ctx, ResolveOptions{AllowInteractiveAuth: true})
		require.Error(t, err)
		assert.ErrorIs(t, err, ErrAuthRequired)
		assert.Contains(t, err.Error(), "mycli auth login github")
		assert.Contains(t, err.Error(), "GH_TOKEN")
		assert.Empty(t, mockHandler.LoginCalls, "must not invoke Login on non-TTY")
	})

	t.Run("TTY prompts on stderr, runs handler.Login in-process, leaves stdout clean", func(t *testing.T) {
		ioStreams, outBuf, errBuf := terminal.NewTestIOStreams()
		cliParams := settings.NewCliParams()

		mockHandler := auth.NewMockHandler("github")
		mockHandler.SetNotAuthenticated()
		mockHandler.LoginResult = &auth.Result{Claims: &auth.Claims{Subject: "dev-user"}}

		// When Login is called, flip mockHandler to return the fresh token on GetToken.
		reg := auth.NewRegistry()
		require.NoError(t, reg.Register(&loginFlippingHandler{
			MockHandler: mockHandler,
			freshToken:  "post-login-token",
		}))

		ctx := auth.WithRegistry(allowLoopbackCtx(context.Background()), reg)
		ctx = input.WithInput(ctx, input.NewWithTestResponses(ioStreams, cliParams, "yes"))

		backend := NewGitHubBackend(
			GitHubConfig{
				Owner:                "example-org",
				Repo:                 "private-cli",
				APIBaseURL:           srv.URL,
				AuthHandler:          "github",
				RequireAuth:          true,
				DisableGHCLIFallback: true,
			},
			"mycli",
			WithGitHubIOStreams(ioStreams, cliParams),
			WithGitHubTTYDetector(func() bool { return true }),
		)

		rel, err := backend.Latest(ctx, ResolveOptions{AllowInteractiveAuth: true})
		require.NoError(t, err)
		assert.Equal(t, "2.0.0", rel.Version)
		assert.Len(t, mockHandler.LoginCalls, 1)
		assert.Empty(t, outBuf.String(), "stdout must stay 100% empty during stderr auth prompt + login")
		assert.Contains(t, errBuf.String(), "Authentication is required to access releases in example-org/private-cli")
	})

	t.Run("WithReadOnlyAuth skips fallback downloads and expired registered handler token refresh", func(t *testing.T) {
		t.Setenv("GH_TOKEN", "")
		t.Setenv("GITHUB_TOKEN", "")

		reg := auth.NewRegistry()
		fallbackCalled := false
		reg.SetFallbackResolver(func(_ context.Context, _ string) (auth.Handler, error) {
			fallbackCalled = true
			return nil, errors.New("unexpected fallback fetch")
		})
		ctx := auth.WithRegistry(context.Background(), reg)

		backend := NewGitHubBackend(
			GitHubConfig{
				Owner:                "example-org",
				Repo:                 "private-cli",
				AuthHandler:          "github",
				RequireAuth:          true,
				DisableGHCLIFallback: true,
			},
			"mycli",
			WithReadOnlyAuth(),
		)

		tok, err := backend.resolveTokenFromRegistry(ctx, true)
		require.NoError(t, err)
		assert.Empty(t, tok)
		assert.False(t, fallbackCalled, "read-only auth must not call registry fallback resolver")

		// Registered handler with expired token must not trigger GetToken refresh.
		expiredHandler := auth.NewMockHandler("github")
		expiredHandler.StatusResult = &auth.Status{
			Authenticated: true,
			ExpiresAt:     time.Now().Add(-time.Minute),
		}
		expiredHandler.GetTokenResult = &auth.Token{AccessToken: "refreshed-tok"}
		require.NoError(t, reg.Register(expiredHandler))

		tok, err = backend.resolveTokenFromRegistry(ctx, true)
		require.NoError(t, err)
		assert.Empty(t, tok)
		assert.Empty(t, expiredHandler.GetTokenCalls, "read-only auth must not invoke GetToken on expired credentials")

		// Pre-constructed *GitHubBackend supplied on Config.Backend must also honor
		// WithReadOnlyAuth via LatestVersionNonInteractive without mutating the shared backend.
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
		}))
		t.Cleanup(srv.Close)

		sharedBackend := NewGitHubBackend(
			GitHubConfig{
				Owner:                "example-org",
				Repo:                 "private-cli",
				APIBaseURL:           srv.URL,
				AuthHandler:          "github",
				RequireAuth:          true,
				DisableGHCLIFallback: true,
			},
			"mycli",
		)
		_, lookupErr := LatestVersionNonInteractive(ctx, &Config{
			BinaryName:     "mycli",
			CurrentVersion: "1.0.0",
			Backend:        sharedBackend,
		}, WithReadOnlyAuth())
		require.Error(t, lookupErr)
		assert.False(t, sharedBackend.readOnlyAuth, "LatestVersionNonInteractive must not mutate caller's shared GitHubBackend")
		assert.Empty(t, expiredHandler.GetTokenCalls, "pre-constructed GitHubBackend must not refresh expired credentials under WithReadOnlyAuth")

		// Zero-expiry headless flows without a cached token must not invoke GetToken.
		for _, flow := range []auth.Flow{auth.FlowClientCredentials, auth.FlowWorkloadIdentity} {
			headlessReg := auth.NewRegistry()
			headlessHandler := auth.NewMockHandler("github")
			headlessHandler.StatusResult = &auth.Status{
				Authenticated: true,
				Flow:          flow,
			}
			headlessHandler.GetTokenResult = &auth.Token{AccessToken: "minted-tok"}
			require.NoError(t, headlessReg.Register(headlessHandler))

			headlessTok, headlessErr := backend.resolveTokenFromRegistry(auth.WithRegistry(context.Background(), headlessReg), true)
			require.NoError(t, headlessErr, "flow %s", flow)
			assert.Empty(t, headlessTok, "flow %s", flow)
			assert.Empty(t, headlessHandler.GetTokenCalls, "read-only auth must not mint tokens for zero-expiry flow %s", flow)
		}

		// Non-expiring PAT flows with zero expiry remain readable under WithReadOnlyAuth.
		patReg := auth.NewRegistry()
		patHandler := auth.NewMockHandler("github")
		patHandler.StatusResult = &auth.Status{
			Authenticated: true,
			Flow:          auth.FlowPAT,
		}
		patHandler.GetTokenResult = &auth.Token{AccessToken: "pat-tok"}
		require.NoError(t, patReg.Register(patHandler))

		patTok, patErr := backend.resolveTokenFromRegistry(auth.WithRegistry(context.Background(), patReg), true)
		require.NoError(t, patErr)
		assert.Equal(t, "pat-tok", patTok)
		assert.Len(t, patHandler.GetTokenCalls, 1)

		// Writable OAuth2 handler with valid future metadata expiry and a real matching
		// refresh_token must never refresh or persist credentials on a scope cache miss.
		var refreshHits atomic.Int32
		var ccMintHits atomic.Int32
		oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch r.URL.Path {
			case "/device/code":
				_, _ = w.Write([]byte(`{"device_code":"dev-1","user_code":"ABCD-1234","verification_uri":"https://example.test/verify","expires_in":60,"interval":0}`))
			case "/token":
				switch r.FormValue("grant_type") {
				case "refresh_token":
					refreshHits.Add(1)
					_, _ = w.Write([]byte(`{"access_token":"refreshed-tok","token_type":"Bearer","expires_in":3600}`))
				case "client_credentials":
					ccMintHits.Add(1)
					_, _ = w.Write([]byte(`{"access_token":"cached-cc-gh-tok","token_type":"Bearer","expires_in":3600}`))
				default:
					_, _ = w.Write([]byte(`{"access_token":"initial-tok","refresh_token":"rt-1","token_type":"Bearer","expires_in":3600}`))
				}
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		t.Cleanup(oauthSrv.Close)

		writableStore := secrets.NewMockStore()
		seedOAuth, err := oauth2.New(
			config.CustomOAuth2Config{
				Name:          "github",
				ClientID:      "cid",
				TokenURL:      oauthSrv.URL + "/token",
				DeviceAuthURL: oauthSrv.URL + "/device/code",
				Scopes:        []string{"repo"},
			},
			oauth2.WithSecretStore(writableStore),
			oauth2.WithHTTPClient(oauthSrv.Client()),
			oauth2.WithLogger(logr.Discard()),
		)
		require.NoError(t, err)
		_, err = seedOAuth.Login(context.Background(), auth.LoginOptions{Flow: auth.FlowDeviceCode})
		require.NoError(t, err)

		// Reconfigure with changed scopes over the same store so metadata still has
		// valid future expiry and refresh_token matches, but the token cache misses.
		oauthHandler, err := oauth2.New(
			config.CustomOAuth2Config{
				Name:          "github",
				ClientID:      "cid",
				TokenURL:      oauthSrv.URL + "/token",
				DeviceAuthURL: oauthSrv.URL + "/device/code",
				Scopes:        []string{"repo", "read:org"},
			},
			oauth2.WithSecretStore(writableStore),
			oauth2.WithHTTPClient(oauthSrv.Client()),
			oauth2.WithLogger(logr.Discard()),
		)
		require.NoError(t, err)

		st, stErr := oauthHandler.Status(context.Background())
		require.NoError(t, stErr)
		require.True(t, st.Authenticated, "precondition: metadata expiry must report Authenticated=true so GetToken is actually invoked")

		writableReg := auth.NewRegistry()
		require.NoError(t, writableReg.Register(oauthHandler))

		scopeMissTok, scopeMissErr := backend.resolveTokenFromRegistry(auth.WithRegistry(context.Background(), writableReg), true)
		require.NoError(t, scopeMissErr)
		assert.Empty(t, scopeMissTok)
		assert.Equal(t, int32(0), refreshHits.Load(), "WithReadOnlyAuth must not refresh on scope cache miss with writable store")

		// Real OAuth2 handler with static PAT and writable store (no login metadata) must succeed.
		patFile := filepath.Join(t.TempDir(), "gh-pat")
		patVal := "gh-static-" + "pat-val"
		require.NoError(t, os.WriteFile(patFile, []byte(patVal+"\n"), 0o600))

		patStore := secrets.NewMockStore()
		realPATHandler, err := oauth2.New(
			config.CustomOAuth2Config{
				Name:        "github",
				Token:       config.SecretRef("file://" + patFile),
				DefaultFlow: "pat",
			},
			oauth2.WithSecretStore(patStore),
			oauth2.WithLogger(logr.Discard()),
		)
		require.NoError(t, err)

		realPATReg := auth.NewRegistry()
		require.NoError(t, realPATReg.Register(realPATHandler))

		realPATTok, realPATErr := backend.resolveTokenFromRegistry(auth.WithRegistry(context.Background(), realPATReg), true)
		require.NoError(t, realPATErr)
		assert.Equal(t, patVal, realPATTok)
		patKeys, err := patStore.List(context.Background())
		require.NoError(t, err)
		assert.Empty(t, patKeys, "static PAT lookup under WithReadOnlyAuth must not write to store")

		// Real OAuth2 handler with cached client_credentials token and writable store (no login metadata) must succeed.
		ccStore := secrets.NewMockStore()
		ccCfg := config.CustomOAuth2Config{
			Name:         "github",
			ClientID:     "cid",
			ClientSecret: "test-" + "cc-placeholder",
			TokenURL:     oauthSrv.URL + "/token",
			DefaultFlow:  "client_credentials",
			Scopes:       []string{"repo"},
		}
		ccSeed, err := oauth2.New(ccCfg, oauth2.WithSecretStore(ccStore), oauth2.WithHTTPClient(oauthSrv.Client()), oauth2.WithLogger(logr.Discard()))
		require.NoError(t, err)
		_, err = ccSeed.GetToken(context.Background(), auth.TokenOptions{})
		require.NoError(t, err)
		require.Equal(t, int32(1), ccMintHits.Load())

		ccFresh, err := oauth2.New(ccCfg, oauth2.WithSecretStore(ccStore), oauth2.WithHTTPClient(oauthSrv.Client()), oauth2.WithLogger(logr.Discard()))
		require.NoError(t, err)
		ccReg := auth.NewRegistry()
		require.NoError(t, ccReg.Register(ccFresh))

		ccTok, ccErr := backend.resolveTokenFromRegistry(auth.WithRegistry(context.Background(), ccReg), true)
		require.NoError(t, ccErr)
		assert.Equal(t, "cached-cc-gh-tok", ccTok)
		assert.Equal(t, int32(1), ccMintHits.Load(), "cached headless token lookup under WithReadOnlyAuth must not re-mint")
	})
}

type loginFlippingHandler struct {
	*auth.MockHandler
	freshToken string
}

func (h *loginFlippingHandler) Login(ctx context.Context, opts auth.LoginOptions) (*auth.Result, error) {
	res, err := h.MockHandler.Login(ctx, opts)
	if err == nil {
		h.SetAuthenticated(&auth.Claims{Subject: "dev-user"})
		h.GetTokenResult = &auth.Token{AccessToken: h.freshToken}
		h.GetTokenErr = nil
	}
	return res, err
}

func TestBuildAssetDownloadClientConfig_RespectsCLIProxyDefaults(t *testing.T) {
	t.Parallel()

	trueVal := true
	falseVal := false

	tests := []struct {
		name              string
		ctx               context.Context
		wantProxy         bool
		wantTrustProxyRes bool
	}{
		{
			name:              "CLI mode enables proxy routing and proxy DNS resolution by default",
			ctx:               httpc.WithCLIProxyDefaults(context.Background()),
			wantProxy:         true,
			wantTrustProxyRes: true,
		},
		{
			name:              "non-CLI mode stays fail-closed by default",
			ctx:               context.Background(),
			wantProxy:         false,
			wantTrustProxyRes: false,
		},
		{
			name: "CLI mode respects explicit false opt-outs",
			ctx: httpc.WithCLIProxyDefaults(config.WithConfig(context.Background(), &config.Config{
				HTTPClient: config.HTTPClientConfig{
					TrustedProxy:         &falseVal,
					TrustProxyResolution: &falseVal,
				},
			})),
			wantProxy:         false,
			wantTrustProxyRes: false,
		},
		{
			name: "non-CLI mode honors explicit true settings",
			ctx: config.WithConfig(context.Background(), &config.Config{
				HTTPClient: config.HTTPClientConfig{
					TrustedProxy:         &trueVal,
					TrustProxyResolution: &trueVal,
				},
			}),
			wantProxy:         true,
			wantTrustProxyRes: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			clientCfg := buildAssetDownloadClientConfig(tt.ctx)
			require.NotNil(t, clientCfg.IPPolicy)
			assert.Equal(t, tt.wantTrustProxyRes, clientCfg.IPPolicy.TrustProxyResolution)

			transport, ok := clientCfg.Transport.(*http.Transport)
			require.True(t, ok)
			if tt.wantProxy {
				require.NotNil(t, transport.Proxy)
				assert.Equal(t,
					reflect.ValueOf(http.ProxyFromEnvironment).Pointer(),
					reflect.ValueOf(transport.Proxy).Pointer(),
				)
			} else {
				assert.Nil(t, transport.Proxy)
			}
		})
	}
}
