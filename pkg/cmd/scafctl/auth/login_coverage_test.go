// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package auth

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/adrg/xdg"
	zkeyring "github.com/zalando/go-keyring"

	"github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/secrets"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDisplayLoginResult(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name               string
		result             *auth.Result
		flow               auth.Flow
		handlerDisplayName string
		profile            string
		expected           []string
		notExpected        []string
	}{
		{
			name: "full claims interactive",
			result: &auth.Result{
				Claims: &auth.Claims{
					Name:     "Test User",
					Username: "testuser",
					Email:    "test@example.com",
					TenantID: "tenant-123",
				},
				ExpiresAt: time.Now().Add(time.Hour),
			},
			flow:               auth.FlowInteractive,
			handlerDisplayName: "Entra ID",
			profile:            "work",
			expected:           []string{"Logged in to Entra ID as test@example.com", "profile: work"},
			notExpected:        []string{"Test User", "testuser", "tenant-123", "Interactive"},
		},
		{
			name: "service principal flow",
			result: &auth.Result{
				Claims: &auth.Claims{
					Email: "sp@example.com",
				},
			},
			flow:               auth.FlowServicePrincipal,
			handlerDisplayName: "Entra ID",
			expected:           []string{"Logged in to Entra ID as sp@example.com"},
			notExpected:        []string{"Service Principal"},
		},
		{
			name: "workload identity flow",
			result: &auth.Result{
				Claims: &auth.Claims{
					Email: "wi@example.com",
				},
			},
			flow:               auth.FlowWorkloadIdentity,
			handlerDisplayName: "Entra ID",
			expected:           []string{"Logged in to Entra ID as wi@example.com"},
		},
		{
			name: "PAT flow",
			result: &auth.Result{
				Claims: &auth.Claims{
					Username: "ghuser",
				},
			},
			flow:               auth.FlowPAT,
			handlerDisplayName: "GitHub",
			expected:           []string{"Logged in to GitHub as ghuser"},
		},
		{
			name: "metadata flow",
			result: &auth.Result{
				Claims: &auth.Claims{
					Email: "svc@project.iam.gserviceaccount.com",
				},
			},
			flow:               auth.FlowMetadata,
			handlerDisplayName: "GCP",
			expected:           []string{"Logged in to GCP as svc@project.iam.gserviceaccount.com"},
		},
		{
			name: "name equals username should not duplicate",
			result: &auth.Result{
				Claims: &auth.Claims{
					Name:     "sameuser",
					Username: "sameuser",
				},
			},
			flow:               auth.FlowInteractive,
			handlerDisplayName: "GitHub",
			expected:           []string{"Logged in to GitHub as sameuser"},
		},
		{
			name: "minimal claims with device code flow",
			result: &auth.Result{
				Claims: &auth.Claims{},
			},
			flow:               auth.FlowDeviceCode,
			handlerDisplayName: "Entra ID",
			expected:           []string{"Logged in to Entra ID as unknown user"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var buf bytes.Buffer
			streams := terminal.NewIOStreams(nil, &buf, &buf, false)
			w := writer.New(streams, settings.NewCliParams())

			err := displayLoginResult(w, tc.result, tc.flow, tc.handlerDisplayName, tc.profile)
			require.NoError(t, err)

			output := buf.String()
			for _, exp := range tc.expected {
				assert.Contains(t, output, exp)
			}
			for _, nexp := range tc.notExpected {
				assert.NotContains(t, output, nexp, "verbose detail should not appear without --verbose")
			}
		})
	}
}

func TestDisplayLoginResult_VerboseFlowLabel(t *testing.T) {
	t.Parallel()

	tests := []struct {
		flow  auth.Flow
		label string
	}{
		{flow: auth.FlowServicePrincipal, label: "Service Principal"},
		{flow: auth.FlowWorkloadIdentity, label: "Workload Identity"},
		{flow: auth.FlowPAT, label: "Personal Access Token"},
		{flow: auth.FlowMetadata, label: "Metadata Server"},
		{flow: auth.FlowInteractive, label: "Interactive (Browser OAuth)"},
		{flow: auth.FlowDeviceCode, label: "Device Code"},
		{flow: auth.FlowGcloudADC, label: "gcloud Application Default Credentials"},
		{flow: auth.FlowGitHubApp, label: "GitHub App"},
		{flow: auth.FlowClientCredentials, label: "Client Credentials"},
		{flow: auth.FlowOnBehalfOf, label: "On-Behalf-Of"},
	}

	for _, tc := range tests {
		t.Run(string(tc.flow), func(t *testing.T) {
			t.Parallel()
			var buf bytes.Buffer
			streams := terminal.NewIOStreams(nil, &buf, &buf, false)
			params := settings.NewCliParams()
			params.Verbose = true
			w := writer.New(streams, params)

			err := displayLoginResult(w, &auth.Result{Claims: &auth.Claims{}}, tc.flow, "Test", "")
			require.NoError(t, err)
			assert.Contains(t, buf.String(), "Flow:     "+tc.label)
		})
	}

	t.Run("unknown flow omits label", func(t *testing.T) {
		t.Parallel()
		var buf bytes.Buffer
		streams := terminal.NewIOStreams(nil, &buf, &buf, false)
		params := settings.NewCliParams()
		params.Verbose = true
		w := writer.New(streams, params)

		err := displayLoginResult(w, &auth.Result{Claims: &auth.Claims{}}, auth.Flow("unknown"), "Test", "")
		require.NoError(t, err)
		assert.NotContains(t, buf.String(), "Flow:")
	})
}

func TestParseFlow(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		flowStr     string
		handlerName string
		expected    auth.Flow
		wantErr     bool
	}{
		{name: "empty returns default", flowStr: "", handlerName: "entra", expected: auth.Flow(""), wantErr: false},
		{name: "device-code", flowStr: "device-code", handlerName: "entra", expected: auth.FlowDeviceCode, wantErr: false},
		{name: "interactive", flowStr: "interactive", handlerName: "github", expected: auth.FlowInteractive, wantErr: false},
		{name: "service-principal", flowStr: "service-principal", handlerName: "entra", expected: auth.FlowServicePrincipal, wantErr: false},
		{name: "pat", flowStr: "pat", handlerName: "github", expected: auth.FlowPAT, wantErr: false},
		{name: "workload-identity", flowStr: "workload-identity", handlerName: "entra", expected: auth.FlowWorkloadIdentity, wantErr: false},
		{name: "invalid flow", flowStr: "invalid", handlerName: "entra", wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			flow, err := parseFlow(tc.flowStr, tc.handlerName)
			if tc.wantErr {
				assert.Error(t, err)
			} else {
				require.NoError(t, err)
				assert.Equal(t, tc.expected, flow)
			}
		})
	}
}

func TestCommandLogin_Structure(t *testing.T) {
	t.Parallel()

	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()

	cmd := CommandLogin(cliParams, ioStreams, "scafctl/auth")

	assert.Equal(t, "login <handler>", cmd.Use)
	assert.NotEmpty(t, cmd.Short)
	assert.NotEmpty(t, cmd.Long)
	assert.True(t, cmd.SilenceUsage)
	assert.NotNil(t, cmd.RunE)
}

func TestCommandLogin_Flags(t *testing.T) {
	t.Parallel()

	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()

	cmd := CommandLogin(cliParams, ioStreams, "scafctl/auth")

	flags := cmd.Flags()
	assert.NotNil(t, flags.Lookup("tenant"), "tenant flag should exist")
	assert.NotNil(t, flags.Lookup("client-id"), "client-id flag should exist")
	assert.NotNil(t, flags.Lookup("hostname"), "hostname flag should exist")
	assert.NotNil(t, flags.Lookup("timeout"), "timeout flag should exist")
	assert.NotNil(t, flags.Lookup("flow"), "flow flag should exist")
	assert.NotNil(t, flags.Lookup("federated-token"), "federated-token flag should exist")
	assert.NotNil(t, flags.Lookup("scope"), "scope flag should exist")
	assert.NotNil(t, flags.Lookup("impersonate-service-account"), "impersonate flag should exist")
	assert.NotNil(t, flags.Lookup("force"), "force flag should exist")
	assert.NotNil(t, flags.Lookup("skip-if-authenticated"), "skip-if-authenticated flag should exist")
	assert.NotNil(t, flags.Lookup("callback-port"), "callback-port flag should exist")
}

func TestCommandLogin_FlagDefaults(t *testing.T) {
	t.Parallel()

	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()

	cmd := CommandLogin(cliParams, ioStreams, "scafctl/auth")
	flags := cmd.Flags()

	timeout := flags.Lookup("timeout")
	require.NotNil(t, timeout)
	assert.Equal(t, "5m0s", timeout.DefValue)

	force := flags.Lookup("force")
	require.NotNil(t, force)
	assert.Equal(t, "false", force.DefValue)
	assert.Empty(t, force.Shorthand)
	assert.Nil(t, flags.ShorthandLookup("f"))

	skipAuth := flags.Lookup("skip-if-authenticated")
	require.NotNil(t, skipAuth)
	assert.Equal(t, "false", skipAuth.DefValue)

	callbackPort := flags.Lookup("callback-port")
	require.NotNil(t, callbackPort)
	assert.Equal(t, "0", callbackPort.DefValue)
}

func TestCommandLogin_UnsupportedCapabilityFlags(t *testing.T) {
	t.Parallel()

	// Test that --hostname on a handler without CapHostname fails
	ctx, _ := newTestContext(t)

	mock := auth.NewMockHandler("entra")
	mock.CapabilitiesValue = []auth.Capability{
		auth.CapScopesOnLogin,
		auth.CapTenantID,
	}
	// No CapHostname

	ctx = withTestHandler(ctx, mock)

	cliParams := settings.NewCliParams()
	var buf bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &buf, &buf, false)

	cmd := CommandLogin(cliParams, ioStreams, "scafctl/auth")
	cmd.SetContext(ctx)
	cmd.SetArgs([]string{"entra", "--hostname", "enterprise.example.com"})

	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--hostname is not supported")
}

func TestCommandLogin_ImpersonateServiceAccount_NonGCP(t *testing.T) {
	t.Parallel()

	ctx, _ := newTestContext(t)

	mock := auth.NewMockHandler("entra")
	mock.CapabilitiesValue = []auth.Capability{
		auth.CapScopesOnLogin,
		auth.CapTenantID,
		auth.CapFederatedToken,
	}
	mock.SetNotAuthenticated()

	ctx = withTestHandler(ctx, mock)

	cliParams := settings.NewCliParams()
	var buf bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &buf, &buf, false)

	cmd := CommandLogin(cliParams, ioStreams, "scafctl/auth")
	cmd.SetContext(ctx)
	cmd.SetArgs([]string{"entra", "--impersonate-service-account", "sa@project.iam.gserviceaccount.com"})

	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--impersonate-service-account is only supported")
}

func TestCommandLogin_SkipIfAuthenticated(t *testing.T) {
	t.Parallel()
	ctx, buf := newTestContext(t)

	mock := auth.NewMockHandler("entra")
	mock.DisplayNameValue = "Microsoft Entra ID"
	mock.CapabilitiesValue = []auth.Capability{
		auth.CapScopesOnLogin,
		auth.CapTenantID,
		auth.CapFederatedToken,
	}
	mock.SetAuthenticated(&auth.Claims{
		Email: "existing@example.com",
	})

	ctx = withTestHandler(ctx, mock)

	cliParams := settings.NewCliParams()
	ioStreams := terminal.NewIOStreams(nil, buf, buf, false)

	cmd := CommandLogin(cliParams, ioStreams, "scafctl/auth")
	cmd.SetContext(ctx)
	cmd.SetArgs([]string{"entra", "--skip-if-authenticated"})

	err := cmd.Execute()
	require.NoError(t, err)

	output := buf.String()
	assert.Contains(t, output, "Already authenticated")
	assert.Contains(t, output, "skipping login")

	// Login should NOT have been called
	assert.Empty(t, mock.LoginCalls)
}

func TestCommandLogin_ForceReAuth(t *testing.T) {
	t.Parallel()
	ctx, buf := newTestContext(t)

	mock := auth.NewMockHandler("entra")
	mock.DisplayNameValue = "Microsoft Entra ID"
	mock.CapabilitiesValue = []auth.Capability{
		auth.CapScopesOnLogin,
		auth.CapTenantID,
		auth.CapFederatedToken,
	}
	mock.SetAuthenticated(&auth.Claims{
		Email: "existing@example.com",
	})
	mock.LoginResult = &auth.Result{
		Claims: &auth.Claims{
			Email: "new@example.com",
		},
	}

	ctx = withTestHandler(ctx, mock)

	cliParams := settings.NewCliParams()
	ioStreams := terminal.NewIOStreams(nil, buf, buf, false)

	cmd := CommandLogin(cliParams, ioStreams, "scafctl/auth")
	cmd.SetContext(ctx)
	cmd.SetArgs([]string{"entra", "--force"})

	err := cmd.Execute()
	require.NoError(t, err)

	// Login should have been called despite existing auth
	require.NotEmpty(t, mock.LoginCalls)
}

// Benchmarks

func BenchmarkCommandLogin(b *testing.B) {
	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		CommandLogin(cliParams, ioStreams, "scafctl/auth")
	}
}

func BenchmarkDisplayLoginResult(b *testing.B) {
	var buf bytes.Buffer
	streams := terminal.NewIOStreams(nil, &buf, &buf, false)
	w := writer.New(streams, settings.NewCliParams())
	result := &auth.Result{
		Claims: &auth.Claims{
			Name:     "Test User",
			Email:    "test@example.com",
			TenantID: "tenant-123",
		},
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		buf.Reset()
		_ = displayLoginResult(w, result, auth.FlowInteractive, "Entra ID", "")
	}
}

func TestCommandLogin_CustomHandler_Success(t *testing.T) {
	// Tests the loginGeneric() path (non-built-in handler named "quay")
	ctx, buf := newTestContext(t)

	mock := auth.NewMockHandler("quay")
	mock.SetNotAuthenticated()
	mock.LoginResult = &auth.Result{
		Claims:    &auth.Claims{Email: "robot@quay.io"},
		ExpiresAt: time.Now().Add(time.Hour),
	}
	ctx = withTestHandler(ctx, mock)

	cliParams := settings.NewCliParams()
	ioStreams := terminal.NewIOStreams(nil, buf, buf, false)

	cmd := CommandLogin(cliParams, ioStreams, "scafctl/auth")
	cmd.SetContext(ctx)
	cmd.SetArgs([]string{"quay"})

	err := cmd.Execute()
	require.NoError(t, err)
	require.Len(t, mock.LoginCalls, 1)
	assert.Contains(t, buf.String(), "Logged in to quay as robot@quay.io")
}

func TestCommandLogin_CustomHandler_AlreadyAuthenticated(t *testing.T) {
	// loginGeneric should print a warning and return early when already authenticated
	ctx, buf := newTestContext(t)

	mock := auth.NewMockHandler("quay")
	mock.SetAuthenticated(&auth.Claims{Email: "robot@quay.io"})
	mock.LoginResult = &auth.Result{Claims: &auth.Claims{Email: "robot@quay.io"}}
	ctx = withTestHandler(ctx, mock)

	cliParams := settings.NewCliParams()
	ioStreams := terminal.NewIOStreams(nil, buf, buf, false)

	cmd := CommandLogin(cliParams, ioStreams, "scafctl/auth")
	cmd.SetContext(ctx)
	cmd.SetArgs([]string{"quay"})

	err := cmd.Execute()
	require.NoError(t, err)
	// Should NOT call Login (returns early with warning)
	assert.Empty(t, mock.LoginCalls)
	out := buf.String()
	assert.Contains(t, out, "Already authenticated")
}

func TestCommandLogin_CustomHandler_SkipIfAuthenticated(t *testing.T) {
	ctx, buf := newTestContext(t)

	mock := auth.NewMockHandler("quay")
	mock.SetAuthenticated(&auth.Claims{Email: "robot@quay.io"})
	ctx = withTestHandler(ctx, mock)

	cliParams := settings.NewCliParams()
	ioStreams := terminal.NewIOStreams(nil, buf, buf, false)

	cmd := CommandLogin(cliParams, ioStreams, "scafctl/auth")
	cmd.SetContext(ctx)
	cmd.SetArgs([]string{"quay", "--skip-if-authenticated"})

	err := cmd.Execute()
	require.NoError(t, err)
	// Should NOT call Login since skip-if-authenticated is set
	assert.Empty(t, mock.LoginCalls)
	assert.Contains(t, buf.String(), "skipping login")
}

func TestCommandLogin_CustomHandler_Force(t *testing.T) {
	ctx, buf := newTestContext(t)

	mock := auth.NewMockHandler("quay")
	mock.SetAuthenticated(&auth.Claims{Email: "robot@quay.io"})
	mock.LoginResult = &auth.Result{Claims: &auth.Claims{Email: "robot@quay.io"}}
	ctx = withTestHandler(ctx, mock)

	cliParams := settings.NewCliParams()
	ioStreams := terminal.NewIOStreams(nil, buf, buf, false)

	cmd := CommandLogin(cliParams, ioStreams, "scafctl/auth")
	cmd.SetContext(ctx)
	cmd.SetArgs([]string{"quay", "--force"})

	err := cmd.Execute()
	require.NoError(t, err)
	require.Len(t, mock.LoginCalls, 1)
}

// TestBridgeAuthToRegistryPostLogin_Success verifies that credentials are stored
// after a successful token bridge.
func TestBridgeAuthToRegistryPostLogin_Success(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", tmpDir)
	t.Setenv("XDG_DATA_HOME", tmpDir)
	t.Setenv("XDG_STATE_HOME", tmpDir)
	xdg.Reload()

	ctx, buf := newTestContext(t)
	w := writer.New(terminal.NewIOStreams(nil, buf, buf, false), settings.NewCliParams())

	mock := auth.NewMockHandler("quay")
	mock.GetTokenResult = &auth.Token{
		AccessToken: "fake-registry-token",
		TokenType:   "Bearer",
	}

	ctx = configureAuthRegistry(t, ctx, mock)

	err := bridgeAuthToRegistryPostLogin(ctx, w, mock, "quay.io", "", false)
	require.NoError(t, err)

	// Verify the credential is written to the isolated native store.
	// Use the same secrets backend to retrieve the encrypted password.
	ss, err := secrets.New()
	require.NoError(t, err)
	store := catalog.NewNativeCredentialStoreWithSecretsStore(ss)
	cred, err := store.GetCredential("quay.io")
	require.NoError(t, err)
	require.NotNil(t, cred)
	assert.Equal(t, "fake-registry-token", cred.Password)
}

// TestBridgeAuthToRegistryPostLogin_GetTokenError verifies that a GetToken failure
// is propagated as an error.
func TestBridgeAuthToRegistryPostLogin_GetTokenError(t *testing.T) {
	ctx, buf := newTestContext(t)
	w := writer.New(terminal.NewIOStreams(nil, buf, buf, false), settings.NewCliParams())

	mock := auth.NewMockHandler("quay")
	mock.GetTokenErr = fmt.Errorf("token exchange failed")
	ctx = configureAuthRegistry(t, ctx, mock)

	err := bridgeAuthToRegistryPostLogin(ctx, w, mock, "quay.io", "", false)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to bridge quay auth to registry quay.io")
}

// TestCommandLogin_WithRegistryBridge tests the --registry flag path after successful login.
func TestCommandLogin_WithRegistryBridge(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", tmpDir)
	t.Setenv("XDG_DATA_HOME", tmpDir)
	t.Setenv("XDG_STATE_HOME", tmpDir)
	xdg.Reload() // Re-read env vars; cached at init time on Windows.

	ctx, buf := newTestContext(t)

	mock := auth.NewMockHandler("quay")
	mock.SetNotAuthenticated()
	mock.LoginResult = &auth.Result{
		Claims: &auth.Claims{Email: "robot@quay.io"},
	}
	mock.GetTokenResult = &auth.Token{
		AccessToken: "fake-oci-token",
		TokenType:   "Bearer",
	}
	ctx = withTestHandler(ctx, mock)
	ctx = configureAuthRegistry(t, ctx, mock)

	cliParams := settings.NewCliParams()
	ioStreams := terminal.NewIOStreams(nil, buf, buf, false)

	cmd := CommandLogin(cliParams, ioStreams, "scafctl/auth")
	cmd.SetContext(ctx)
	cmd.SetArgs([]string{"quay", "--registry", "quay.io"})

	err := cmd.Execute()
	require.NoError(t, err)
}

// TestDiscoverRegistriesForHandler_CustomOAuth2 verifies that the handler's
// Registry field is picked up when no --registry flag is provided.
func TestDiscoverRegistriesForHandler_CustomOAuth2(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{
		Auth: config.GlobalAuthConfig{
			CustomOAuth2: []config.CustomOAuth2Config{
				{Name: "quay", Registry: "quay.io"},
				{Name: "other", Registry: "other.io"},
			},
		},
	}
	ctx := config.WithConfig(context.Background(), cfg)

	registries := discoverRegistriesForHandler(ctx, "quay")
	assert.Equal(t, []registryWithScope{{Host: "quay.io"}}, registries)
}

// TestDiscoverRegistriesForHandler_CatalogAuthProvider verifies that catalogs
// with a matching authProvider contribute their registry host and scope.
func TestDiscoverRegistriesForHandler_CatalogAuthProvider(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{
		Catalogs: []config.CatalogConfig{
			{Name: "prod", URL: "oci://ghcr.io/myorg/catalog", AuthProvider: "github"},
			{Name: "staging", URL: "oci://ghcr.io/myorg/staging", AuthProvider: "github"},
			{Name: "unrelated", URL: "oci://quay.io/myorg", AuthProvider: "quay"},
		},
	}
	ctx := config.WithConfig(context.Background(), cfg)

	registries := discoverRegistriesForHandler(ctx, "github")
	// ghcr.io appears in two catalogs but should be deduplicated.
	assert.Equal(t, []registryWithScope{{Host: "ghcr.io"}}, registries)
}

// TestDiscoverRegistriesForHandler_CatalogAuthScope verifies that the catalog's
// authScope is carried through to the discovered registry.
func TestDiscoverRegistriesForHandler_CatalogAuthScope(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{
		Catalogs: []config.CatalogConfig{
			{Name: "gcp-catalog", URL: "oci://us-central1-docker.pkg.dev/proj/repo", AuthProvider: "gcp", AuthScope: "https://www.googleapis.com/auth/cloud-platform"},
		},
	}
	ctx := config.WithConfig(context.Background(), cfg)

	registries := discoverRegistriesForHandler(ctx, "gcp")
	assert.Equal(t, []registryWithScope{{
		Host:  "us-central1-docker.pkg.dev",
		Scope: "https://www.googleapis.com/auth/cloud-platform",
	}}, registries)
}

// TestDiscoverRegistriesForHandler_CombinedSources verifies that both custom
// handler registry and catalog auth providers are merged and deduplicated.
func TestDiscoverRegistriesForHandler_CombinedSources(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{
		Auth: config.GlobalAuthConfig{
			CustomOAuth2: []config.CustomOAuth2Config{
				{Name: "quay", Registry: "quay.io"},
			},
		},
		Catalogs: []config.CatalogConfig{
			{Name: "prod", URL: "oci://quay.io/myorg/catalog", AuthProvider: "quay"},
		},
	}
	ctx := config.WithConfig(context.Background(), cfg)

	registries := discoverRegistriesForHandler(ctx, "quay")
	// quay.io from handler config and catalog should be deduplicated.
	assert.Equal(t, []registryWithScope{{Host: "quay.io"}}, registries)
}

// TestDiscoverRegistriesForHandler_NoConfig returns nil when no config is in context.
func TestDiscoverRegistriesForHandler_NoConfig(t *testing.T) {
	t.Parallel()

	registries := discoverRegistriesForHandler(context.Background(), "github")
	assert.Nil(t, registries)
}

// TestDiscoverRegistriesForHandler_NoMatch returns nil when no registries match.
func TestDiscoverRegistriesForHandler_NoMatch(t *testing.T) {
	t.Parallel()

	cfg := &config.Config{
		Auth: config.GlobalAuthConfig{
			CustomOAuth2: []config.CustomOAuth2Config{
				{Name: "quay", Registry: "quay.io"},
			},
		},
		Catalogs: []config.CatalogConfig{
			{Name: "prod", URL: "oci://ghcr.io/myorg", AuthProvider: "github"},
		},
	}
	ctx := config.WithConfig(context.Background(), cfg)

	registries := discoverRegistriesForHandler(ctx, "entra")
	assert.Nil(t, registries)
}

// TestCommandLogin_AutoBridgeFromConfig verifies that auth login automatically
// bridges to registries discovered from config (no --registry needed).
func TestCommandLogin_AutoBridgeFromConfig(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", tmpDir)
	t.Setenv("XDG_DATA_HOME", tmpDir)
	t.Setenv("XDG_STATE_HOME", tmpDir)
	xdg.Reload()

	ctx, buf := newTestContext(t)

	mock := auth.NewMockHandler("quay")
	mock.SetNotAuthenticated()
	mock.LoginResult = &auth.Result{
		Claims: &auth.Claims{Email: "robot@quay.io"},
	}
	mock.GetTokenResult = &auth.Token{
		AccessToken: "auto-bridged-token",
		TokenType:   "Bearer",
	}
	ctx = withTestHandler(ctx, mock)
	ctx = configureAuthRegistry(t, ctx, mock)

	// Inject config with a custom handler that has a registry field.
	cfg := &config.Config{
		Auth: config.GlobalAuthConfig{
			CustomOAuth2: []config.CustomOAuth2Config{
				{Name: "quay", Registry: "quay.io"},
			},
		},
	}
	ctx = config.WithConfig(ctx, cfg)

	cliParams := settings.NewCliParams()
	ioStreams := terminal.NewIOStreams(nil, buf, buf, false)

	cmd := CommandLogin(cliParams, ioStreams, "scafctl/auth")
	cmd.SetContext(ctx)
	cmd.SetArgs([]string{"quay"})

	err := cmd.Execute()
	require.NoError(t, err)

	// Verify credential was stored.
	ss, err := secrets.New()
	require.NoError(t, err)
	store := catalog.NewNativeCredentialStoreWithSecretsStore(ss)
	cred, err := store.GetCredential("quay.io")
	require.NoError(t, err)
	require.NotNil(t, cred)
	assert.Equal(t, "auto-bridged-token", cred.Password)
}

// TestBridgeAuthToRegistryPostLogin_WithScope verifies that bridge passes the
// scope through to GetToken when a scope is provided.
func TestBridgeAuthToRegistryPostLogin_WithScope(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", tmpDir)
	t.Setenv("XDG_DATA_HOME", tmpDir)
	t.Setenv("XDG_STATE_HOME", tmpDir)
	xdg.Reload()

	ctx, buf := newTestContext(t)
	w := writer.New(terminal.NewIOStreams(nil, buf, buf, false), settings.NewCliParams())

	mock := auth.NewMockHandler("gcp")
	mock.CapabilitiesValue = []auth.Capability{auth.CapScopesOnTokenRequest}
	mock.GetTokenResult = &auth.Token{
		AccessToken: "scoped-token",
		TokenType:   "Bearer",
	}

	ctx = configureAuthRegistry(t, ctx, mock)

	err := bridgeAuthToRegistryPostLogin(ctx, w, mock, "us-central1-docker.pkg.dev", "https://www.googleapis.com/auth/cloud-platform", false)
	require.NoError(t, err)

	// Verify GetToken was called with the scope.
	require.NotEmpty(t, mock.GetTokenCalls)
	lastCall := mock.GetTokenCalls[len(mock.GetTokenCalls)-1]
	assert.Equal(t, "https://www.googleapis.com/auth/cloud-platform", lastCall.Scope)
}

// TestCommandLogin_AutoBridgeWithScope verifies that auto-bridge uses the
// catalog's authScope when --registry-scope CLI flag is empty.
func TestCommandLogin_AutoBridgeWithScope(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", tmpDir)
	t.Setenv("XDG_DATA_HOME", tmpDir)
	t.Setenv("XDG_STATE_HOME", tmpDir)
	xdg.Reload()

	ctx, buf := newTestContext(t)

	mock := auth.NewMockHandler("gcp")
	mock.SetNotAuthenticated()
	mock.CapabilitiesValue = []auth.Capability{
		auth.CapScopesOnLogin,
	}
	mock.LoginResult = &auth.Result{
		Claims: &auth.Claims{Email: "svc@project.iam.gserviceaccount.com"},
	}
	mock.CapabilitiesValue = append(mock.CapabilitiesValue, auth.CapScopesOnTokenRequest)
	mock.GetTokenResult = &auth.Token{
		AccessToken: "scoped-auto-token",
		TokenType:   "Bearer",
	}
	ctx = withTestHandler(ctx, mock)
	ctx = configureAuthRegistry(t, ctx, mock)

	// Config has a catalog with authProvider=gcp and an authScope.
	cfg := &config.Config{
		Catalogs: []config.CatalogConfig{
			{
				Name:         "gcp-cat",
				Type:         "oci",
				URL:          "oci://us-central1-docker.pkg.dev/proj/repo",
				AuthProvider: "gcp",
				AuthScope:    "https://www.googleapis.com/auth/cloud-platform",
			},
		},
	}
	ctx = config.WithConfig(ctx, cfg)

	cliParams := settings.NewCliParams()
	ioStreams := terminal.NewIOStreams(nil, buf, buf, false)

	cmd := CommandLogin(cliParams, ioStreams, "scafctl/auth")
	cmd.SetContext(ctx)
	// No --registry-scope flag -- should use config-discovered scope.
	cmd.SetArgs([]string{"gcp"})

	err := cmd.Execute()
	require.NoError(t, err)

	// Verify GetToken was called with the discovered scope.
	require.NotEmpty(t, mock.GetTokenCalls)
	lastCall := mock.GetTokenCalls[len(mock.GetTokenCalls)-1]
	assert.Equal(t, "https://www.googleapis.com/auth/cloud-platform", lastCall.Scope)
}

// TestCommandLogin_EmbedderBinaryName verifies that CommandLogin works with a
// non-default binary name (embedder contract compliance) and falls back to the
// default binary name when BinaryName is empty.
func TestCommandLogin_EmbedderBinaryName(t *testing.T) {
	t.Parallel()

	cliParams := settings.NewCliParams()
	cliParams.BinaryName = "mycli"
	ioStreams, _, _ := terminal.NewTestIOStreams()

	cmd := CommandLogin(cliParams, ioStreams, "mycli/auth")

	assert.Equal(t, "login <handler>", cmd.Use)
	assert.NotNil(t, cmd.RunE)
	assert.Contains(t, cmd.Long, "mycli auth login entra")
	assert.Contains(t, cmd.Long, "mycli auth login entra --flow device-code")
	assert.NotContains(t, cmd.Long, settings.CliBinaryName)

	emptyParams := &settings.Run{}
	fallbackCmd := CommandLogin(emptyParams, ioStreams, "auth")
	assert.Contains(t, fallbackCmd.Long, settings.CliBinaryName+" auth login entra")

	nilCmd := CommandLogin(nil, ioStreams, "auth")
	assert.Contains(t, nilCmd.Long, settings.CliBinaryName+" auth login entra")
}

// TestCommandLogin_InteractiveFlow_SetsDeviceCodeCallback verifies that the
// non-terminal FlowInteractive path sets a DeviceCodeCallback on LoginOptions,
// so handlers that internally use device code (e.g., GitHub without client_secret)
// can still display the code to the user.
func TestCommandLogin_InteractiveFlow_SetsDeviceCodeCallback(t *testing.T) {
	t.Parallel()

	ctx, buf := newTestContext(t)

	mock := auth.NewMockHandler("github")
	mock.DisplayNameValue = "GitHub"
	mock.FlowsValue = []auth.Flow{auth.FlowInteractive, auth.FlowDeviceCode}
	mock.CapabilitiesValue = []auth.Capability{auth.CapHostname}
	mock.SetNotAuthenticated()
	mock.LoginResult = &auth.Result{
		Claims: &auth.Claims{
			Username: "testuser",
		},
	}

	ctx = withTestHandler(ctx, mock)

	cliParams := settings.NewCliParams()
	ioStreams := terminal.NewIOStreams(nil, buf, buf, false)

	cmd := CommandLogin(cliParams, ioStreams, "scafctl/auth")
	cmd.SetContext(ctx)
	cmd.SetArgs([]string{"github", "--flow", "interactive"})

	err := cmd.Execute()
	require.NoError(t, err)

	require.Len(t, mock.LoginCalls, 1)
	assert.Equal(t, auth.FlowInteractive, mock.LoginCalls[0].Flow)
	assert.NotNil(t, mock.LoginCalls[0].DeviceCodeCallback,
		"DeviceCodeCallback should be set for interactive flow so handlers "+
			"that internally use device code can display the code")
}

// TestCommandLogin_DeviceCodeFlow_SetsDeviceCodeCallback verifies that the
// non-terminal FlowDeviceCode path also sets a DeviceCodeCallback.
func TestCommandLogin_DeviceCodeFlow_SetsDeviceCodeCallback(t *testing.T) {
	t.Parallel()

	ctx, buf := newTestContext(t)

	mock := auth.NewMockHandler("entra")
	mock.DisplayNameValue = "Microsoft Entra ID"
	mock.FlowsValue = []auth.Flow{auth.FlowDeviceCode, auth.FlowInteractive}
	mock.CapabilitiesValue = []auth.Capability{
		auth.CapScopesOnLogin,
		auth.CapTenantID,
	}
	mock.SetNotAuthenticated()
	mock.LoginResult = &auth.Result{
		Claims: &auth.Claims{
			Email: "test@example.com",
		},
	}

	ctx = withTestHandler(ctx, mock)

	cliParams := settings.NewCliParams()
	ioStreams := terminal.NewIOStreams(nil, buf, buf, false)

	cmd := CommandLogin(cliParams, ioStreams, "scafctl/auth")
	cmd.SetContext(ctx)
	cmd.SetArgs([]string{"entra", "--flow", "device-code"})

	err := cmd.Execute()
	require.NoError(t, err)

	require.Len(t, mock.LoginCalls, 1)
	assert.Equal(t, auth.FlowDeviceCode, mock.LoginCalls[0].Flow)
	assert.NotNil(t, mock.LoginCalls[0].DeviceCodeCallback,
		"DeviceCodeCallback should be set for device-code flow")
}

func TestCommandLogin_RegistryBridge_HonorsContextSecretStoreAndBinaryName(t *testing.T) {
	cfgHome := t.TempDir()
	dataHome := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", cfgHome)
	t.Setenv("XDG_DATA_HOME", dataHome)
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	xdg.Reload()

	mockStore := secrets.NewMockStore()
	ctx, buf := newTestContext(t)
	ctx = secrets.WithStore(ctx, mockStore)

	mock := auth.NewMockHandler("quay")
	mock.SetNotAuthenticated()
	mock.LoginResult = &auth.Result{Claims: &auth.Claims{Email: "robot@quay.io"}}
	mock.GetTokenResult = &auth.Token{AccessToken: "bridged-embed-secret", TokenType: "Bearer"}
	ctx = withTestHandler(ctx, mock)
	ctx = configureAuthRegistry(t, ctx, mock)

	cliParams := settings.NewCliParams()
	cliParams.BinaryName = "mycli"
	ioStreams := terminal.NewIOStreams(nil, buf, buf, false)

	cmd := CommandLogin(cliParams, ioStreams, "mycli/auth")
	cmd.SetContext(ctx)
	cmd.SetArgs([]string{"quay", "--registry", "quay.io"})

	require.NoError(t, cmd.Execute())

	gotSecret, err := mockStore.Get(ctx, "native-reg-quay.io")
	require.NoError(t, err)
	assert.Equal(t, "bridged-embed-secret", string(gotSecret))

	regPath := filepath.Join(cfgHome, "mycli", "registries.json")
	raw, err := os.ReadFile(regPath)
	require.NoError(t, err)
	assert.NotContains(t, string(raw), "bridged-embed-secret")
}

func TestBridgeAuthToRegistryPostLogin_RequireSecureKeyringFailsClosed(t *testing.T) {
	prevKey, prevKeyErr := zkeyring.Get(secrets.KeyringService, secrets.KeyringMasterKeyAccount)
	t.Cleanup(func() {
		zkeyring.MockInit()
		if prevKeyErr == nil {
			_ = zkeyring.Set(secrets.KeyringService, secrets.KeyringMasterKeyAccount, prevKey)
		}
	})
	zkeyring.MockInitWithError(zkeyring.ErrUnsupportedPlatform)

	fakeHome := t.TempDir()
	cfgHome := t.TempDir()
	t.Setenv("HOME", fakeHome)
	t.Setenv("USERPROFILE", fakeHome)
	t.Setenv("XDG_CONFIG_HOME", cfgHome)
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("MYCLI_REQUIRE_SECURE_KEYRING", "")

	cfg := &config.Config{}
	cfg.Settings.RequireSecureKeyring = true
	ctx, buf := newTestContext(t)
	ctx = config.WithConfig(ctx, cfg)
	w := writer.New(terminal.NewIOStreams(nil, buf, buf, false), settings.NewCliParams())

	mock := auth.NewMockHandler("quay")
	mock.GetTokenResult = &auth.Token{AccessToken: "sensitive-bridged-token", TokenType: "Bearer"}
	ctx = configureAuthRegistry(t, ctx, mock)

	err := bridgeAuthToRegistryPostLoginFor(ctx, "mycli", w, mock, "quay.io", "", false)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "requireSecureKeyring")

	_, statErr := os.Stat(filepath.Join(cfgHome, "mycli", "registries.json"))
	assert.True(t, os.IsNotExist(statErr), "bridge must not fall back to plaintext when requireSecureKeyring is enabled")
}
