// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package catalog

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/auth/oauth2"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/runmode"
	"github.com/oakwood-commons/scafctl/pkg/secrets"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBridgeAuthToRegistry(t *testing.T) {
	tests := []struct {
		name         string
		handlerName  string
		registryHost string
		scope        string
		token        string
		claims       *auth.Claims
		wantUsername string
		wantPassword string
		wantErr      bool
	}{
		{
			name:         "github handler for ghcr.io",
			handlerName:  "github",
			registryHost: "ghcr.io",
			token:        "ghs_abc123",
			claims:       &auth.Claims{Username: "octocat"},
			wantUsername: "octocat",
			wantPassword: "ghs_abc123",
		},
		{
			name:         "github handler with no username in claims",
			handlerName:  "github",
			registryHost: "ghcr.io",
			token:        "ghs_abc123",
			claims:       &auth.Claims{},
			wantUsername: RegistryUsernameDefault,
			wantPassword: "ghs_abc123",
		},
		{
			name:         "gcp handler for gcr.io",
			handlerName:  "gcp",
			registryHost: "gcr.io",
			token:        "ya29.gcp-token",
			claims:       &auth.Claims{},
			wantUsername: RegistryUsernameDefault,
			wantPassword: "ya29.gcp-token",
		},
		{
			name:         "gcp handler for artifact registry",
			handlerName:  "gcp",
			registryHost: "us-docker.pkg.dev",
			token:        "ya29.gcp-token",
			claims:       &auth.Claims{},
			wantUsername: RegistryUsernameDefault,
			wantPassword: "ya29.gcp-token",
		},
		{
			name:         "entra handler for ACR",
			handlerName:  "entra",
			registryHost: "myacr.azurecr.io",
			token:        "eyJ0entra-token",
			claims:       &auth.Claims{},
			wantUsername: RegistryUsernameACR,
			wantPassword: "eyJ0entra-token",
		},
		{
			name:         "openshift handler uses cluster username",
			handlerName:  "openshift",
			registryHost: "default-route-openshift-image-registry.apps.example.com",
			token:        "sha256~openshift-token",
			claims:       &auth.Claims{Username: "developer"},
			wantUsername: "developer",
			wantPassword: "sha256~openshift-token",
		},
		{
			name:         "openshift handler falls back to default username",
			handlerName:  "openshift",
			registryHost: "image-registry.openshift-image-registry.svc:5000",
			token:        "sha256~openshift-token",
			claims:       &auth.Claims{},
			wantUsername: RegistryUsernameDefault,
			wantPassword: "sha256~openshift-token",
		},
		{
			name:         "generic handler uses oauth2accesstoken",
			handlerName:  "quay",
			registryHost: "quay.io",
			token:        "quay-token",
			claims:       &auth.Claims{},
			wantUsername: RegistryUsernameDefault,
			wantPassword: "quay-token",
		},
		{
			name:         "with scope",
			handlerName:  "gcp",
			registryHost: "gcr.io",
			scope:        "https://www.googleapis.com/auth/cloud-platform",
			token:        "scoped-token",
			claims:       &auth.Claims{},
			wantUsername: RegistryUsernameDefault,
			wantPassword: "scoped-token",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mock := auth.NewMockHandler(tt.handlerName)
			mock.GetTokenResult = &auth.Token{
				AccessToken: tt.token,
				ExpiresAt:   time.Now().Add(time.Hour),
			}
			mock.StatusResult = &auth.Status{
				Authenticated: true,
				Claims:        tt.claims,
			}
			registry := auth.NewRegistry()
			registry.Register(mock)
			ctx := auth.WithRegistry(context.Background(), registry)

			username, password, err := BridgeAuthToRegistry(ctx, mock, tt.registryHost, tt.scope)

			if tt.wantErr {
				require.Error(t, err)
				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.wantUsername, username)
			assert.Equal(t, tt.wantPassword, password)
		})
	}
}

func TestBridgeAuthToRegistry_TokenError(t *testing.T) {
	mock := auth.NewMockHandler("github")
	mock.GetTokenErr = auth.ErrNotAuthenticated
	registry := auth.NewRegistry()
	registry.Register(mock)
	ctx := auth.WithRegistry(context.Background(), registry)
	_, _, err := BridgeAuthToRegistry(ctx, mock, "ghcr.io", "")
	require.Error(t, err)
	assert.ErrorIs(t, err, auth.ErrNotAuthenticated)
}

func TestBridgeAuthToRegistry_NoHandler(t *testing.T) {
	// Nil handler should error gracefully without panic.
	_, _, err := BridgeAuthToRegistry(context.Background(), nil, "ghcr.io", "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "auth handler is nil")
}

func TestBridgeAuthToRegistry_EmptyToken(t *testing.T) {
	// Handler returning empty token should error.
	mock := auth.NewMockHandler("missing")
	mock.GetTokenResult = &auth.Token{AccessToken: "", TokenType: "Bearer"}
	_, _, err := BridgeAuthToRegistry(context.Background(), mock, "ghcr.io", "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "empty token")
}

func TestBridgeAuthToRegistry_APIMode(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		provider     string
		wantUsername string
	}{
		{"github uses oauth2accesstoken", "github", RegistryUsernameDefault},
		{"entra uses ACR GUID", "entra", RegistryUsernameACR},
		{"gcp uses oauth2accesstoken", "gcp", RegistryUsernameDefault},
		{"custom uses oauth2accesstoken", "quay", RegistryUsernameDefault},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			mock := auth.NewMockHandler(tt.provider)
			mock.GetTokenResult = &auth.Token{AccessToken: "api-token", TokenType: "Bearer"}
			registry := auth.NewRegistry()
			registry.Register(mock)
			// API mode context — no claims needed, should use default username.
			ctx := runmode.WithMode(auth.WithRegistry(context.Background(), registry), runmode.API)

			assert.NotPanics(t, func() {
				username, password, err := BridgeAuthToRegistry(ctx, mock, "registry.example.com", "")
				require.NoError(t, err)
				assert.Equal(t, tt.wantUsername, username)
				assert.Equal(t, "api-token", password)
			})
		})
	}
}

func TestInferAuthHandler(t *testing.T) {
	customHandlers := []config.CustomOAuth2Config{
		{Name: "quay", Registry: "quay.io"},
		{Name: "gitlab", Registry: "registry.gitlab.com"},
		{Name: "myapi"}, // no registry field
	}

	tests := []struct {
		host        string
		wantHandler string
	}{
		{"ghcr.io", "github"},
		{"us-docker.pkg.dev", "gcp"},
		{"gcr.io", "gcp"},
		{"us.gcr.io", "gcp"},
		{"myacr.azurecr.io", "entra"},
		{"default-route-openshift-image-registry.apps.example.com", "openshift"},
		{"image-registry.openshift-image-registry.svc", "openshift"},
		{"image-registry.openshift-image-registry.svc:5000", "openshift"},
		{"image-registry.openshift-image-registry.svc.cluster.local:5000", "openshift"},
		// Look-alike hosts must NOT match: the ".svc" segment requires a
		// boundary (end, ":", or ".") so a token is never sent to an impostor.
		{"image-registry.openshift-image-registry.svcevil.example", ""},
		{"image-registry.openshift-image-registry.svc-evil.example", ""},
		{"quay.io", "quay"},
		{"registry.gitlab.com", "gitlab"},
		{"registry-1.docker.io", ""},
		{"unknown-registry.example.com", ""},
	}

	for _, tt := range tests {
		t.Run(tt.host, func(t *testing.T) {
			result := InferAuthHandler(tt.host, customHandlers)
			assert.Equal(t, tt.wantHandler, result)
		})
	}
}

func TestInferAuthHandler_NoCustomHandlers(t *testing.T) {
	assert.Equal(t, "github", InferAuthHandler("ghcr.io", nil))
	assert.Equal(t, "", InferAuthHandler("quay.io", nil))
}

// Benchmarks

func BenchmarkInferAuthHandler(b *testing.B) {
	customHandlers := []config.CustomOAuth2Config{
		{Name: "quay", Registry: "quay.io"},
		{Name: "gitlab", Registry: "registry.gitlab.com"},
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		InferAuthHandler("ghcr.io", customHandlers)
	}
}

func BenchmarkBridgeAuthToRegistry(b *testing.B) {
	mock := auth.NewMockHandler("github")
	mock.GetTokenResult = &auth.Token{
		AccessToken: "ghs_abc123",
		ExpiresAt:   time.Now().Add(time.Hour),
		TokenType:   "Bearer",
	}
	mock.StatusResult = &auth.Status{Authenticated: true, Claims: &auth.Claims{Username: "bench-user"}}
	registry := auth.NewRegistry()
	_ = registry.Register(mock)
	ctx := auth.WithRegistry(context.Background(), registry)

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, _, _ = BridgeAuthToRegistry(ctx, mock, "ghcr.io", "")
	}
}

type contextualUsernameHandler struct {
	*auth.MockHandler
	usernames map[string]string
}

func (h *contextualUsernameHandler) GetToken(ctx context.Context, _ auth.TokenOptions) (*auth.Token, error) {
	p := auth.ProfileFromContext(ctx)
	return &auth.Token{AccessToken: "tok-" + p, TokenType: "Bearer", ExpiresAt: time.Now().Add(time.Hour)}, nil
}

func (h *contextualUsernameHandler) RegistryUsername() string {
	return h.usernames[""]
}

func (h *contextualUsernameHandler) RegistryUsernameForContext(ctx context.Context) string {
	return h.usernames[auth.ProfileFromContext(ctx)]
}

func TestBridgeAuthToRegistry_ContextualProfileUsername(t *testing.T) {
	t.Parallel()
	h := &contextualUsernameHandler{
		MockHandler: auth.NewMockHandler("quay"),
		usernames: map[string]string{
			"":     "acme+default_robot",
			"prod": "acme+prod_robot",
			"dev":  "$oauthtoken",
			"ci":   "",
		},
	}

	prodCtx := auth.WithProfile(context.Background(), "prod")
	devCtx := auth.WithProfile(context.Background(), "dev")
	ciCtx := auth.WithProfile(context.Background(), "ci")

	uProd, pProd, err := BridgeAuthToRegistry(prodCtx, h, "quay.io", "")
	require.NoError(t, err)
	assert.Equal(t, "acme+prod_robot", uProd)
	assert.Equal(t, "tok-prod", pProd)

	uDev, pDev, err := BridgeAuthToRegistry(devCtx, h, "quay.io", "")
	require.NoError(t, err)
	assert.Equal(t, "$oauthtoken", uDev)
	assert.Equal(t, "tok-dev", pDev)

	// Empty contextual username on a named profile must fall back to RegistryUsernameDefault,
	// never consulting RegistryUsername() on the default profile.
	uCI, pCI, err := BridgeAuthToRegistry(ciCtx, h, "registry.example.com", "")
	require.NoError(t, err)
	assert.Equal(t, RegistryUsernameDefault, uCI)
	assert.Equal(t, "tok-ci", pCI)
}

func TestBridgeAuthToRegistry_PATRotationUpdatesStatusAndRegistryCredentials(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	tokFile := filepath.Join(dir, "pat")
	userFile := filepath.Join(dir, "user")
	require.NoError(t, os.WriteFile(tokFile, []byte("pat-token-v1\n"), 0o600))
	require.NoError(t, os.WriteFile(userFile, []byte("acme+robot_v1\n"), 0o600))

	store := secrets.NewMockStore()
	ctx := context.Background()
	h, err := oauth2.New(config.CustomOAuth2Config{
		Name:        "quay-pat-rotate",
		Token:       config.SecretRef("file://" + tokFile),
		Username:    "file://" + userFile,
		Registry:    "quay.io",
		DefaultFlow: "pat",
	}, oauth2.WithSecretStore(store), oauth2.WithLogger(logr.Discard()))
	require.NoError(t, err)

	_, err = h.Login(ctx, auth.LoginOptions{Flow: auth.FlowPAT})
	require.NoError(t, err)

	u1, p1, err := BridgeAuthToRegistry(ctx, h, "quay.io", "")
	require.NoError(t, err)
	assert.Equal(t, "acme+robot_v1", u1)
	assert.Equal(t, "pat-token-v1", p1)

	// Rotate both PAT and username, force-refresh, and verify both Status and BridgeAuthToRegistry update together.
	require.NoError(t, os.WriteFile(tokFile, []byte("pat-token-v2\n"), 0o600))
	require.NoError(t, os.WriteFile(userFile, []byte("acme+robot_v2\n"), 0o600))
	_, err = h.GetToken(ctx, auth.TokenOptions{ForceRefresh: true})
	require.NoError(t, err)

	st, err := h.Status(ctx)
	require.NoError(t, err)
	require.True(t, st.Authenticated)
	require.NotNil(t, st.Claims)
	assert.Equal(t, "acme+robot_v2", st.Claims.Username)

	u2, p2, err := BridgeAuthToRegistry(ctx, h, "quay.io", "")
	require.NoError(t, err)
	assert.Equal(t, "acme+robot_v2", u2)
	assert.Equal(t, "pat-token-v2", p2)
}

func TestInferDefaultScope(t *testing.T) {
	t.Parallel()

	tests := []struct {
		registry string
		want     string
	}{
		{"us-central1-docker.pkg.dev", "https://www.googleapis.com/auth/cloud-platform"},
		{"gcr.io", "https://www.googleapis.com/auth/cloud-platform"},
		{"us.gcr.io", "https://www.googleapis.com/auth/cloud-platform"},
		{"ghcr.io", ""},
		{"myregistry.azurecr.io", ""},
		{"docker.io", ""},
	}

	for _, tc := range tests {
		t.Run(tc.registry, func(t *testing.T) {
			t.Parallel()
			got := InferDefaultScope(tc.registry)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestReadOnlyStoreAndCatalogAuth_NeverRefreshOrCreateLocks(t *testing.T) {
	fakeHome := t.TempDir()
	secretsDir := filepath.Join(t.TempDir(), "secrets")
	t.Setenv("HOME", fakeHome)
	t.Setenv("USERPROFILE", fakeHome)
	t.Setenv("MYCLI_SECRETS_DIR", secretsDir)
	t.Setenv("MYCLI_SECRET_KEY", "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY=")

	var refreshHits int
	var ccMintHits int
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/device/code":
			_, _ = w.Write([]byte(`{"device_code":"dev-1","user_code":"ABCD-1234","verification_uri":"https://example.test/verify","expires_in":60,"interval":0}`))
		case "/token":
			switch r.FormValue("grant_type") {
			case "refresh_token":
				refreshHits++
				_, _ = w.Write([]byte(`{"access_token":"refreshed-tok","token_type":"Bearer","expires_in":3600}`))
			case "client_credentials":
				ccMintHits++
				_, _ = w.Write([]byte(`{"access_token":"cached-cc-tok","token_type":"Bearer","expires_in":3600}`))
			default:
				_, _ = w.Write([]byte(`{"access_token":"initial-tok","refresh_token":"rotating-rt-1","token_type":"Bearer","expires_in":3600}`))
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	ctx := context.Background()
	rwStore, err := secrets.New(secrets.WithBinaryName("mycli"))
	require.NoError(t, err)

	oauthCfg := config.CustomOAuth2Config{
		Name:          "corp-reg",
		ClientID:      "cid",
		TokenURL:      srv.URL + "/token",
		DeviceAuthURL: srv.URL + "/device/code",
		Scopes:        []string{"registry"},
	}

	// Perform a real device_code login to seed genuine metadata + refresh_token fingerprint,
	// then reopen with WithReadOnly(true) and request a different scope to force a cache miss.
	seedHandler, err := oauth2.New(oauthCfg, oauth2.WithSecretStore(rwStore), oauth2.WithHTTPClient(srv.Client()), oauth2.WithLogger(logr.Discard()))
	require.NoError(t, err)
	_, err = seedHandler.Login(ctx, auth.LoginOptions{Flow: auth.FlowDeviceCode})
	require.NoError(t, err)

	roStore, err := secrets.New(secrets.WithBinaryName("mycli"), secrets.WithReadOnly(true))
	require.NoError(t, err)
	assert.True(t, secrets.IsReadOnly(roStore))

	roHandler, err := oauth2.New(oauthCfg, oauth2.WithSecretStore(roStore), oauth2.WithHTTPClient(srv.Client()), oauth2.WithLogger(logr.Discard()))
	require.NoError(t, err)

	_, tokErr := roHandler.GetToken(ctx, auth.TokenOptions{Scope: "pull"})
	require.ErrorIs(t, tokErr, secrets.ErrReadOnlyStore)
	assert.Equal(t, 0, refreshHits, "read-only GetToken must never hit the OAuth2 refresh endpoint")

	entries, err := os.ReadDir(secretsDir)
	require.NoError(t, err)
	for _, e := range entries {
		assert.NotContains(t, e.Name(), ".lock", "read-only GetToken must never create lock files")
	}

	// Also verify readOnlyCatalogAuthHandler blocks GetToken on expired external/mock handlers.
	expiredExt := auth.NewMockHandler("ext-plugin")
	expiredExt.StatusResult = &auth.Status{Authenticated: true, ExpiresAt: time.Now().Add(-time.Minute)}
	expiredExt.GetTokenResult = &auth.Token{AccessToken: "rotated"}

	wrapped := newReadOnlyCatalogAuthHandler(expiredExt)
	_, _, bridgeErr := BridgeAuthToRegistry(ctx, wrapped, "registry.example.com", "pull")
	require.ErrorIs(t, bridgeErr, secrets.ErrReadOnlyStore)
	assert.Empty(t, expiredExt.GetTokenCalls, "expired handler GetToken must not be called in read-only mode")

	// Also verify readOnlyCatalogAuthHandler blocks scope-miss refresh even when wrapping
	// a writable OAuth2 handler whose metadata has valid future expiry and a real refresh token.
	writableOAuth, err := oauth2.New(oauthCfg, oauth2.WithSecretStore(rwStore), oauth2.WithHTTPClient(srv.Client()), oauth2.WithLogger(logr.Discard()))
	require.NoError(t, err)
	wSt, wStErr := writableOAuth.Status(ctx)
	require.NoError(t, wStErr)
	require.True(t, wSt.Authenticated, "precondition: metadata expiry must report Authenticated=true")

	_, _, scopeMissErr := BridgeAuthToRegistry(ctx, newReadOnlyCatalogAuthHandler(writableOAuth), "registry.example.com", "pull")
	require.ErrorIs(t, scopeMissErr, secrets.ErrReadOnlyStore)
	assert.Equal(t, 0, refreshHits, "readOnlyCatalogAuthHandler must not refresh writable OAuth2 handler on scope cache miss")

	// Zero-expiry client-credentials headless flow with no cached token must not mint.
	ccStore := secrets.NewMockStore()
	ccCfg := config.CustomOAuth2Config{
		Name:         "corp-cc",
		ClientID:     "cid",
		ClientSecret: "test-" + "cc-placeholder",
		TokenURL:     srv.URL + "/token",
		DefaultFlow:  "client_credentials",
		Scopes:       []string{"registry"},
	}
	ccHandler, err := oauth2.New(ccCfg, oauth2.WithSecretStore(ccStore), oauth2.WithHTTPClient(srv.Client()), oauth2.WithLogger(logr.Discard()))
	require.NoError(t, err)
	ccSt, ccStErr := ccHandler.Status(ctx)
	require.NoError(t, ccStErr)
	require.True(t, ccSt.Authenticated, "precondition: headless client_credentials must report Authenticated=true with zero expiry")
	require.True(t, ccSt.ExpiresAt.IsZero())

	_, _, headlessBridgeErr := BridgeAuthToRegistry(ctx, newReadOnlyCatalogAuthHandler(ccHandler), "registry.example.com", "registry")
	require.ErrorIs(t, headlessBridgeErr, secrets.ErrReadOnlyStore)
	assert.Equal(t, 0, ccMintHits, "readOnlyCatalogAuthHandler must not mint headless tokens with zero expiry")

	// Once a headless client_credentials token is cached (still without login metadata),
	// readOnlyCatalogAuthHandler must return it without minting.
	_, err = ccHandler.GetToken(ctx, auth.TokenOptions{Scope: "registry"})
	require.NoError(t, err)
	require.Equal(t, 1, ccMintHits)

	ccFresh, err := oauth2.New(ccCfg, oauth2.WithSecretStore(ccStore), oauth2.WithHTTPClient(srv.Client()), oauth2.WithLogger(logr.Discard()))
	require.NoError(t, err)
	_, ccPass, ccCachedErr := BridgeAuthToRegistry(ctx, newReadOnlyCatalogAuthHandler(ccFresh), "registry.example.com", "registry")
	require.NoError(t, ccCachedErr)
	assert.Equal(t, "cached-cc-tok", ccPass)
	assert.Equal(t, 1, ccMintHits, "cached headless token must not re-mint")

	// Static PAT configured on a writable OAuth2 handler without login metadata must work.
	patFile := filepath.Join(t.TempDir(), "catalog-pat")
	patVal := "catalog-" + "static-pat"
	require.NoError(t, os.WriteFile(patFile, []byte(patVal+"\n"), 0o600))

	patStore := secrets.NewMockStore()
	patHandler, err := oauth2.New(config.CustomOAuth2Config{
		Name:        "corp-pat",
		Token:       config.SecretRef("file://" + patFile),
		Username:    "acme+robot",
		Registry:    "registry.example.com",
		DefaultFlow: "pat",
	}, oauth2.WithSecretStore(patStore), oauth2.WithLogger(logr.Discard()))
	require.NoError(t, err)

	patUser, patPass, patBridgeErr := BridgeAuthToRegistry(ctx, newReadOnlyCatalogAuthHandler(patHandler), "registry.example.com", "")
	require.NoError(t, patBridgeErr)
	assert.Equal(t, "acme+robot", patUser)
	assert.Equal(t, patVal, patPass)
	patKeys, err := patStore.List(ctx)
	require.NoError(t, err)
	assert.Empty(t, patKeys, "static PAT bridge in read-only mode must not write to store")

	// Corrupt session_state on a writable disk store must fail without deleting or repairing the file.
	corruptDir := filepath.Join(t.TempDir(), "corrupt-secrets")
	t.Setenv("MYCLI_SECRETS_DIR", corruptDir)
	corruptStore, err := secrets.New(secrets.WithBinaryName("mycli"))
	require.NoError(t, err)
	require.NoError(t, corruptStore.Set(ctx, "scafctl.auth.oauth2.corp-corrupt.session_state", []byte("logged_out")))

	corruptEntries, err := os.ReadDir(corruptDir)
	require.NoError(t, err)
	var corruptEncPath string
	for _, e := range corruptEntries {
		if strings.HasSuffix(e.Name(), ".enc") {
			corruptEncPath = filepath.Join(corruptDir, e.Name())
		}
	}
	require.NotEmpty(t, corruptEncPath)
	corruptPayload := []byte("corrupt-catalog-session-state")
	require.NoError(t, os.WriteFile(corruptEncPath, corruptPayload, 0o600))

	corruptHandler, err := oauth2.New(config.CustomOAuth2Config{
		Name:        "corp-corrupt",
		Token:       config.SecretRef("file://" + patFile),
		DefaultFlow: "pat",
	}, oauth2.WithSecretStore(corruptStore), oauth2.WithLogger(logr.Discard()))
	require.NoError(t, err)

	_, _, corruptErr := BridgeAuthToRegistry(ctx, newReadOnlyCatalogAuthHandler(corruptHandler), "registry.example.com", "")
	require.Error(t, corruptErr)
	gotCorrupt, readErr := os.ReadFile(corruptEncPath)
	require.NoError(t, readErr, "readOnlyCatalogAuthHandler must not delete corrupt session_state file")
	assert.Equal(t, corruptPayload, gotCorrupt, "readOnlyCatalogAuthHandler must not overwrite corrupt session_state file")
}
