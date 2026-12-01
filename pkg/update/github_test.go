// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package update

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/httpc"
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
