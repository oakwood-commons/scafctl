// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIsAuthHandlerAllowed_NilUnrestricted(t *testing.T) {
	t.Parallel()

	d := &HostServiceDeps{}
	assert.True(t, d.isAuthHandlerAllowed("anything"))
	assert.True(t, d.isAuthHandlerAllowed(""))
}

func TestIsAuthHandlerAllowed_NonNilExplicitSet(t *testing.T) {
	t.Parallel()

	d := &HostServiceDeps{AllowedAuthHandlers: []string{"github"}}
	assert.True(t, d.isAuthHandlerAllowed("github"))
	assert.False(t, d.isAuthHandlerAllowed("gcp"))
	assert.False(t, d.isAuthHandlerAllowed(""), "the default handler must not bypass an explicit grant set")

	// Empty non-nil denies everything.
	deny := &HostServiceDeps{AllowedAuthHandlers: []string{}}
	assert.False(t, deny.isAuthHandlerAllowed("github"))
}

func TestAuthHandlerGrantHint_NamesPluginAndYAML(t *testing.T) {
	t.Parallel()

	d := &HostServiceDeps{PluginName: "github"}
	assert.Equal(t,
		`plugin "github" is not granted auth handler "github": add it to bundle.plugins[name=github].authHandlers`,
		d.authHandlerGrantHint("github"))

	// Without a plugin name the hint still names the resource and the YAML.
	anon := &HostServiceDeps{}
	assert.Contains(t, anon.authHandlerGrantHint("entra"), `auth handler "entra" is not granted`)
	assert.Contains(t, anon.authHandlerGrantHint("entra"), "bundle.plugins[].authHandlers")

	// An empty handler is labeled as the default.
	assert.Contains(t, anon.authHandlerGrantHint(""), "(default)")
}

func TestIsSecretAllowed_Patterns(t *testing.T) {
	t.Parallel()

	unrestricted := &HostServiceDeps{}
	assert.True(t, unrestricted.isSecretAllowed("anything"))

	denyAll := &HostServiceDeps{AllowedSecretPatterns: []string{}}
	assert.False(t, denyAll.isSecretAllowed("npm-token"))

	granted := &HostServiceDeps{AllowedSecretPatterns: []string{"npm-token", "mydb-*"}}
	assert.True(t, granted.isSecretAllowed("npm-token"))
	assert.True(t, granted.isSecretAllowed("mydb-password"))
	assert.False(t, granted.isSecretAllowed("npm-token2"))
	assert.False(t, granted.isSecretAllowed("otherdb-password"))
}

func TestIsSecretAllowed_PrefixAndPatternsCombine(t *testing.T) {
	t.Parallel()

	d := &HostServiceDeps{
		AllowedSecretPrefix:   "scafctl.auth.entra.",
		AllowedSecretPatterns: []string{"scafctl.auth.entra.*"},
	}
	assert.True(t, d.isSecretAllowed("scafctl.auth.entra.refresh_token"))
	assert.False(t, d.isSecretAllowed("scafctl.auth.github.refresh_token"))
}

func TestSecretGrantHint(t *testing.T) {
	t.Parallel()

	d := &HostServiceDeps{PluginName: "github"}
	assert.Equal(t,
		`plugin "github" is not granted secret "npm-token": add it to bundle.plugins[name=github].secrets`,
		d.secretGrantHint("npm-token"))

	anon := &HostServiceDeps{}
	assert.Contains(t, anon.secretGrantHint("npm-token"), "bundle.plugins[].secrets")
}

func TestProviderPluginHostDeps_DefaultDenyForProviderClients(t *testing.T) {
	t.Parallel()

	src := &HostServiceDeps{SecretStore: &fakeSecretStore{secrets: map[string][]byte{}}}

	// No grant options at all: a provider client still gets default deny for
	// credentials.
	deps := providerPluginHostDeps(src, clientOptions{})
	require.NotNil(t, deps)
	assert.NotNil(t, deps.AllowedAuthHandlers, "provider clients must carry a non-nil allowlist")
	assert.Empty(t, deps.AllowedAuthHandlers)
	assert.NotNil(t, deps.AllowedSecretPatterns, "provider clients must carry a non-nil secret grant set")
	assert.Empty(t, deps.AllowedSecretPatterns)
	assert.True(t, deps.ReadOnlySecrets)
}

func TestProviderPluginHostDeps_AuthHandlerClientUnrestricted(t *testing.T) {
	t.Parallel()

	// The auth-handler client path does not call providerPluginHostDeps; an
	// embedder composing deps by hand keeps unrestricted semantics until a
	// grant option is passed. Documenting the boundary here so a future
	// refactor cannot silently widen provider scoping onto auth clients.
	src := &HostServiceDeps{}
	assert.Nil(t, src.AllowedAuthHandlers)
	assert.Nil(t, src.AllowedSecretPatterns)
	assert.True(t, src.isAuthHandlerAllowed("github"))
	assert.True(t, src.isSecretAllowed("anything"))
}

func TestProviderPluginHostDeps_GrantsApplied(t *testing.T) {
	t.Parallel()

	src := &HostServiceDeps{SecretStore: &fakeSecretStore{secrets: map[string][]byte{}}}

	o := clientOptions{
		authGrantSet:          true,
		authGrantPluginName:   "github",
		authHandlerGrants:     []string{"github"},
		secretGrantSet:        true,
		secretGrantPluginName: "github",
		secretGrants:          []string{"npm-token", "mydb-*"},
	}
	deps := providerPluginHostDeps(src, o)
	require.NotNil(t, deps)
	assert.Equal(t, []string{"github"}, deps.AllowedAuthHandlers)
	assert.Equal(t, []string{"npm-token", "mydb-*"}, deps.AllowedSecretPatterns)
	assert.Equal(t, "github", deps.PluginName)
	assert.True(t, deps.isAuthHandlerAllowed("github"))
	assert.False(t, deps.isAuthHandlerAllowed("gcp"))
	assert.True(t, deps.isSecretAllowed("mydb-password"))
	assert.False(t, deps.isSecretAllowed("other"))
}

func TestProviderPluginHostDeps_DoesNotMutateSrc(t *testing.T) {
	t.Parallel()

	src := &HostServiceDeps{}
	_ = providerPluginHostDeps(src, clientOptions{
		authGrantSet:      true,
		authHandlerGrants: []string{"github"},
	})
	assert.Nil(t, src.AllowedAuthHandlers, "the shared source deps must never be widened or narrowed in place")
	assert.Nil(t, src.AllowedSecretPatterns)
}
