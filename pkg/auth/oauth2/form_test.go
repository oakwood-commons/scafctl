// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package oauth2_test

import (
	"bytes"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/oakwood-commons/kvx/pkg/tui"
	customoauth2 "github.com/oakwood-commons/scafctl/pkg/auth/oauth2"
	appconfig "github.com/oakwood-commons/scafctl/pkg/config"
	skvx "github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAddFormSchema_ConfigRoundTripAndResizeSnapshots(t *testing.T) {
	schemaJSON, err := customoauth2.AddFormSchema("mycli")
	require.NoError(t, err)

	_, ds, err := tui.ParseSchemaWithDisplay(schemaJSON)
	require.NoError(t, err)
	require.NotNil(t, ds)
	require.NotNil(t, ds.Form)
	assert.Equal(t, "mycli auth oauth2 add", ds.Form.CommandPrefix)
	assert.Equal(t, tui.FormArgStyleFlags, ds.Form.ArgStyle)
	assert.Len(t, ds.Form.Fields, 29)

	// Credential fields must be marked secret so file-loaded literals are never
	// exposed on screen, in snapshots, or in copied commands.
	secretFields := map[string]bool{"client-secret": false, "federated-token": false, "token": false}
	for _, f := range ds.Form.Fields {
		if _, tracked := secretFields[f.Name]; tracked {
			assert.True(t, f.IsSecret(), "field %q must be marked password/writeOnly", f.Name)
			secretFields[f.Name] = true
		}
	}
	for name, seen := range secretFields {
		assert.True(t, seen, "expected secret field %q in schema", name)
	}

	base := appconfig.CustomOAuth2Config{
		Name:           "my-idp",
		DisplayName:    "My IDP",
		DefaultFlow:    "interactive",
		ClientID:       "cli-client",
		ClientSecret:   "raw-file-client-secret",
		FederatedToken: appconfig.SecretRef("raw-file-fed-jwt"),
		Token:          appconfig.SecretRef("raw-file-static-tok"),
		AuthorizeURL:   "https://idp.example.com/authorize",
		TokenURL:       "https://idp.example.com/token",
		Scopes:         []string{"openid", "profile"},
		CallbackPort:   8400,
		DisablePKCE:    true,
		DisableState:   true,
		ResponseType:   "token",
		TokenExchange: &appconfig.TokenExchangeConfig{
			URL: "https://idp.example.com/exchange",
		},
	}
	initVals := customoauth2.InitialFormValues(base, true)
	assert.Equal(t, "my-idp", initVals["name"])
	assert.Equal(t, "openid,profile", initVals["scopes"])
	assert.Equal(t, 8400, initVals["callback-port"])
	assert.Equal(t, true, initVals["disable-pkce"])
	assert.Equal(t, true, initVals["disable-state"])
	assert.Equal(t, "token", initVals["response-type"])
	assert.Equal(t, true, initVals["force"])

	for _, dims := range [][2]int{{120, 32}, {80, 24}, {48, 14}, {36, 10}} {
		snap, snapErr := skvx.RenderFormSnapshot(
			initVals,
			schemaJSON,
			tui.Config{
				AppName: "mycli auth oauth2 add",
				Width:   dims[0],
				Height:  dims[1],
				NoColor: true,
			},
		)
		require.NoError(t, snapErr)
		assert.Contains(t, snap, "Add Custom OAuth2 Handler")
		assert.NotContains(t, snap, "raw-file-client-secret")
		assert.NotContains(t, snap, "raw-file-fed-jwt")
		assert.NotContains(t, snap, "raw-file-static-tok")

		cfg := tui.DefaultConfig()
		cfg.Width = dims[0]
		cfg.Height = dims[1]
		cfg.NoColor = true
		cfg.StartKeys = []string{"<Ctrl+s>"}
		res, runErr := tui.RunForm(
			initVals,
			schemaJSON,
			cfg,
			tea.WithoutRenderer(),
			tea.WithInput(bytes.NewReader(nil)),
			tea.WithWindowSize(dims[0], dims[1]),
		)
		require.NoError(t, runErr)
		require.NotNil(t, res)
		assert.True(t, res.Submitted)
		assert.Contains(t, res.Command, "mycli auth oauth2 add")
		assert.NotContains(t, res.Command, "raw-file-client-secret")
		assert.NotContains(t, res.Command, "raw-file-fed-jwt")
		assert.NotContains(t, res.Command, "raw-file-static-tok")

		got, force := customoauth2.ConfigFromFormValues(base, res.Values)
		assert.Equal(t, "my-idp", got.Name)
		assert.Equal(t, []string{"openid", "profile"}, got.Scopes)
		assert.Equal(t, 8400, got.CallbackPort)
		assert.True(t, got.DisablePKCE)
		assert.True(t, got.DisableState)
		assert.Equal(t, "token", got.ResponseType)
		assert.True(t, force)
		require.NotNil(t, got.TokenExchange, "nested --from-file fields must be preserved")
		assert.Equal(t, "https://idp.example.com/exchange", got.TokenExchange.URL)
	}

	// Preview redacts literal secret strings while preserving SecretRef URIs.
	preview := customoauth2.PreviewFromFormValues(base, map[string]any{
		"name":          "my-idp",
		"client-secret": "raw-literal-secret",
		"token":         "secret://saved-tok",
	})
	assert.Equal(t, tui.MaskedSecretPlaceholder, preview["clientSecret"])
	assert.Equal(t, "secret://saved-tok", preview["token"])
}

func BenchmarkAddFormSchema(b *testing.B) {
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_, _ = customoauth2.AddFormSchema("scafctl")
	}
}
