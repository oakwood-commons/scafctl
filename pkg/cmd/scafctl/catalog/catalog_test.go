// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package catalog

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	appconfig "github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/errfmt"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"oras.land/oras-go/v2/registry/remote/errcode"
)

func TestResolveAuthScope_FromNamedCatalog(t *testing.T) {
	t.Parallel()

	cfg := &appconfig.Config{
		Catalogs: []appconfig.CatalogConfig{
			{
				Name:      "my-registry",
				Type:      appconfig.CatalogTypeOCI,
				URL:       "oci://ghcr.io/myorg",
				AuthScope: "repo:read",
			},
		},
	}

	ctx := appconfig.WithConfig(context.Background(), cfg)
	scope := resolveAuthScope(ctx, "ghcr.io", "my-registry")
	assert.Equal(t, "repo:read", scope)
}

func TestResolveAuthScope_EmptyWhenNoCatalog(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	scope := resolveAuthScope(ctx, "ghcr.io", "nonexistent")
	assert.Equal(t, "", scope)
}

func TestResolveAuthScope_EmptyWhenNoConfig(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	scope := resolveAuthScope(ctx, "ghcr.io", "")
	assert.Equal(t, "", scope)
}

func TestResolveAuthScope_FallsBackToRegistry(t *testing.T) {
	t.Parallel()

	cfg := &appconfig.Config{
		Catalogs: []appconfig.CatalogConfig{
			{
				Name:      "private",
				Type:      appconfig.CatalogTypeOCI,
				URL:       "oci://registry.example.com/team",
				AuthScope: "private:read",
			},
		},
	}
	ctx := appconfig.WithConfig(context.Background(), cfg)

	tests := []struct {
		name        string
		registry    string
		catalogFlag string
		want        string
	}{
		{name: "full reference without --catalog uses the host's scope", registry: "registry.example.com", want: "private:read"},
		{name: "unknown named catalog falls back to the host's scope", registry: "registry.example.com", catalogFlag: "missing", want: "private:read"},
		{name: "unconfigured host has no scope", registry: "other.example.com", want: ""},
		{name: "well-known registry uses the inferred default scope", registry: "us-docker.pkg.dev", want: catalog.InferDefaultScope("us-docker.pkg.dev")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, resolveAuthScope(ctx, tt.registry, tt.catalogFlag))
		})
	}
}

func TestResolveAuthScope_WithoutConfigInfersDefaultScope(t *testing.T) {
	t.Parallel()

	scope := resolveAuthScope(context.Background(), "gcr.io", "")
	assert.NotEmpty(t, scope)
	assert.Equal(t, catalog.InferDefaultScope("gcr.io"), scope)
}

func TestResolveAuthScope_EmptyWhenCatalogHasNoScope(t *testing.T) {
	t.Parallel()

	cfg := &appconfig.Config{
		Catalogs: []appconfig.CatalogConfig{
			{
				Name: "my-registry",
				Type: appconfig.CatalogTypeOCI,
				URL:  "oci://ghcr.io/myorg",
			},
		},
	}

	ctx := appconfig.WithConfig(context.Background(), cfg)
	scope := resolveAuthScope(ctx, "ghcr.io", "my-registry")
	assert.Equal(t, "", scope)
}

func TestResolveAuthProvider_EmptyWhenNoConfig(t *testing.T) {
	t.Parallel()

	w := writer.New(
		testIOStreams(),
		settings.NewCliParams(),
	)
	ctx := writer.WithWriter(context.Background(), w)

	provider := resolveAuthProvider(ctx, "ghcr.io", "")
	assert.Equal(t, "github", provider, "should infer github from ghcr.io")
}

func TestResolveAuthProvider_EmptyWhenNoMatchingCatalog(t *testing.T) {
	t.Parallel()

	cfg := &appconfig.Config{
		Catalogs: []appconfig.CatalogConfig{
			{
				Name: "my-registry",
				Type: appconfig.CatalogTypeOCI,
				URL:  "oci://ghcr.io/myorg",
			},
		},
	}

	w := writer.New(
		testIOStreams(),
		settings.NewCliParams(),
	)
	ctx := writer.WithWriter(context.Background(), w)
	ctx = appconfig.WithConfig(ctx, cfg)

	provider := resolveAuthProvider(ctx, "custom.io", "nonexistent")
	assert.Equal(t, "", provider, "should return empty when catalog not found and no inference match")
}

func TestResolveAuthProvider_FromCatalogConfig(t *testing.T) {
	t.Parallel()

	cfg := &appconfig.Config{
		Catalogs: []appconfig.CatalogConfig{
			{
				Name:         "gh-registry",
				Type:         appconfig.CatalogTypeOCI,
				URL:          "oci://ghcr.io/myorg",
				AuthProvider: "github",
			},
		},
	}

	w := writer.New(
		testIOStreams(),
		settings.NewCliParams(),
	)
	ctx := writer.WithWriter(context.Background(), w)
	ctx = appconfig.WithConfig(ctx, cfg)

	provider := resolveAuthProvider(ctx, "ghcr.io", "gh-registry")
	assert.Equal(t, "github", provider)
}

// TestResolveAuthProvider_InferenceTakesPriorityOverDefault verifies that
// registry-host inference (e.g. *.pkg.dev → gcp) takes priority over the
// default catalog's authProvider. Without this, a full OCI ref to a GCP
// registry would incorrectly use the default catalog's handler (e.g. quay).
func TestResolveAuthProvider_InferenceTakesPriorityOverDefault(t *testing.T) {
	t.Parallel()

	cfg := &appconfig.Config{
		Catalogs: []appconfig.CatalogConfig{
			{
				Name:         "my-solutions",
				Type:         appconfig.CatalogTypeOCI,
				URL:          "oci://quay.io/myorg",
				AuthProvider: "quay",
			},
		},
		Settings: appconfig.Settings{
			DefaultCatalog: "my-solutions",
		},
	}

	w := writer.New(testIOStreams(), settings.NewCliParams())
	ctx := writer.WithWriter(context.Background(), w)
	ctx = appconfig.WithConfig(ctx, cfg)

	// resolveAuthProvider should return "gcp" via inference, NOT "quay" from default catalog.
	provider := resolveAuthProvider(ctx, "us-central1-docker.pkg.dev", "")
	assert.Equal(t, "gcp", provider, "registry host inference should identify gcp for *.pkg.dev")

	// The default catalog would return "quay" -- verify it's different
	defaultCat, ok := cfg.GetDefaultCatalog()
	require.True(t, ok)
	assert.Equal(t, "quay", defaultCat.AuthProvider, "default catalog has a different auth provider")
}

func TestCommandCatalog_HasSubcommands(t *testing.T) {
	t.Parallel()

	cliParams := settings.NewCliParams()
	cliParams.BinaryName = "mycli"
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandCatalog(cliParams, ioStreams, "mycli/catalog")

	require.NotNil(t, cmd)
	assert.Equal(t, "catalog", cmd.Use)
	assert.Contains(t, cmd.Short, "local and remote")
	assert.Contains(t, cmd.Long, "'mycli run'")
	assert.Contains(t, cmd.Long, "~/.local/share/mycli/catalog/")
	assert.NotContains(t, cmd.Long, "scafctl")

	// Verify expected subcommands exist
	expectedSubs := []string{"list", "search", "pull", "push", "delete", "login", "logout", "remote", "inspect", "tags", "attach"}
	for _, name := range expectedSubs {
		found := false
		for _, sub := range cmd.Commands() {
			if sub.Name() == name {
				found = true
				break
			}
		}
		assert.True(t, found, "expected subcommand %q", name)
	}

	// 'catalog tag' was removed: local alias tags shadowed version tags and
	// broke delete. Remote aliasing is only done by 'catalog push --latest'.
	for _, sub := range cmd.Commands() {
		assert.NotEqual(t, "tag", sub.Name(), "'catalog tag' must not be registered")
	}
}

func TestHintOnAuthError_401(t *testing.T) {
	t.Parallel()

	ioStreams, outBuf, errBuf := terminal.NewTestIOStreams()
	w := writer.New(ioStreams, settings.NewCliParams())
	ctx := writer.WithWriter(context.Background(), w)

	testErr := fmt.Errorf("request failed: 401 Unauthorized")
	hintOnAuthError(ctx, w, "ghcr.io", testErr)
	assert.Empty(t, outBuf.String(), "auth hints must write to stderr, never stdout")
	output := errBuf.String()
	assert.Contains(t, output, "Hint: run 'scafctl auth login github'")
	assert.Contains(t, output, "bridged to ghcr.io automatically")
}

func TestHintOnAuthError_EmbedderBinaryName(t *testing.T) {
	t.Parallel()

	ioStreams, outBuf, errBuf := terminal.NewTestIOStreams()
	params := settings.NewCliParams()
	params.BinaryName = "mycli"
	params.CommandPrefix = []string{"platform"}
	w := writer.New(ioStreams, params)
	ctx := writer.WithWriter(context.Background(), w)
	ctx = settings.IntoContext(ctx, params)

	testErr := fmt.Errorf("request failed: 401 Unauthorized")
	hintOnAuthError(ctx, w, "ghcr.io", testErr)
	assert.Empty(t, outBuf.String())
	output := errBuf.String()
	assert.Contains(t, output, "'mycli platform auth login github'")
	assert.NotContains(t, output, "scafctl")
}

func TestHintOnAuthError_403(t *testing.T) {
	t.Parallel()

	ioStreams, outBuf, errBuf := terminal.NewTestIOStreams()
	w := writer.New(ioStreams, settings.NewCliParams())
	ctx := writer.WithWriter(context.Background(), w)

	testErr := fmt.Errorf("request failed: 403 Forbidden")
	hintOnAuthError(ctx, w, "ghcr.io", testErr)
	assert.Empty(t, outBuf.String())
	output := errBuf.String()
	assert.Contains(t, output, "Hint: run 'scafctl auth login github'")
	assert.Contains(t, output, "bridged to ghcr.io automatically")
}

func TestHintOnAuthError_NonAuthError(t *testing.T) {
	t.Parallel()

	ioStreams, outBuf, errBuf := terminal.NewTestIOStreams()
	w := writer.New(ioStreams, settings.NewCliParams())
	ctx := writer.WithWriter(context.Background(), w)

	for _, testErr := range []error{
		fmt.Errorf("network timeout"),
		fmt.Errorf(`HEAD "https://127.0.0.1:56403/v2/p/manifests/1.0.0": response status code 404: Not Found`),
	} {
		hintOnAuthError(ctx, w, "ghcr.io", testErr)
		assert.Empty(t, outBuf.String(), "should not print hint to stdout for non-auth errors")
		assert.Empty(t, errBuf.String(), "should not print hint to stderr for non-auth errors")
	}
}

func TestHintOnAuthError_QuietSuppressesAndDeduplicatesWriterHints(t *testing.T) {
	t.Parallel()

	ioStreams, outBuf, errBuf := terminal.NewTestIOStreams()
	params := settings.NewCliParams()
	params.NoColor = true
	w := writer.New(ioStreams, params, writer.WithErrorFormatter(func(err error, bin string, _ bool) writer.FormattedError {
		return writer.FormattedError{
			Message: err.Error(),
			Hints:   []string{fmt.Sprintf("run '%s auth login github' to authenticate.", bin)},
		}
	}))
	ctx := writer.WithWriter(context.Background(), w)

	testErr := fmt.Errorf("request failed: 401 Unauthorized")
	w.Errorf("failed to push artifact: %v", testErr)
	hintOnAuthError(ctx, w, "ghcr.io", testErr)
	assert.Empty(t, outBuf.String())
	assert.Equal(t, 1, strings.Count(errBuf.String(), "Hint:"), "hintOnAuthError must not emit a duplicate Hint: after WriteError")

	errBuf.Reset()
	params.IsQuiet = true
	w.Error("reset hinted state")
	errBuf.Reset()
	hintOnAuthError(ctx, w, "ghcr.io", testErr)
	assert.Empty(t, errBuf.String(), "--quiet must suppress hints")
}

func TestHintOnAuthError_CustomOAuth2PreservesHandlerGuidance(t *testing.T) {
	t.Parallel()

	regURL, err := url.Parse("https://registry.example.com/v2/org/solutions/app/manifests/1.0.0")
	require.NoError(t, err)
	authErr := &errcode.ErrorResponse{StatusCode: http.StatusUnauthorized, URL: regURL}

	cfg := &appconfig.Config{
		Auth: appconfig.GlobalAuthConfig{
			CustomOAuth2: []appconfig.CustomOAuth2Config{
				{Name: "custom-idp", Registry: "registry.example.com"},
			},
		},
	}

	t.Run("generic formatter without config does not suppress contextual custom OAuth2 hint", func(t *testing.T) {
		t.Parallel()
		ioStreams, outBuf, errBuf := terminal.NewTestIOStreams()
		params := settings.NewCliParams()
		params.NoColor = true
		w := writer.New(ioStreams, params, writer.WithErrorFormatter(errfmt.Format))
		ctx := appconfig.WithConfig(writer.WithWriter(context.Background(), w), cfg)

		w.Errorf("failed to push artifact: %v", authErr)
		hintOnAuthError(ctx, w, "registry.example.com", authErr)

		assert.Empty(t, outBuf.String())
		assert.Contains(t, errBuf.String(), "Hint: run 'scafctl auth login custom-idp' to authenticate (credentials are bridged to registry.example.com automatically)")
	})

	t.Run("config-aware formatter deduplicates equivalent custom OAuth2 hint", func(t *testing.T) {
		t.Parallel()
		ioStreams, outBuf, errBuf := terminal.NewTestIOStreams()
		params := settings.NewCliParams()
		params.NoColor = true
		w := writer.New(ioStreams, params, writer.WithErrorFormatter(errfmt.NewFormatter(cfg)))
		ctx := appconfig.WithConfig(writer.WithWriter(context.Background(), w), cfg)

		w.Errorf("failed to push artifact: %v", authErr)
		hintOnAuthError(ctx, w, "registry.example.com", authErr)

		assert.Empty(t, outBuf.String())
		assert.Contains(t, errBuf.String(), "Hint: run 'scafctl auth login custom-idp' to authenticate.")
		assert.Equal(t, 1, strings.Count(errBuf.String(), "Hint:"), "equivalent auth login hint must not be emitted twice")
	})

	t.Run("shared-host catalogs retain selected profile through CLI remote construction", func(t *testing.T) {
		t.Parallel()
		sharedCfg := &appconfig.Config{
			Catalogs: []appconfig.CatalogConfig{
				{Name: "team-a", URL: "oci://ghcr.io/team-a", AuthProvider: "github@team-a"},
				{Name: "team-b", URL: "oci://ghcr.io/team-b", AuthProvider: "github@team-b"},
			},
		}
		catURL, err := url.Parse("https://ghcr.io/v2/_catalog")
		require.NoError(t, err)
		cat401 := &errcode.ErrorResponse{StatusCode: http.StatusUnauthorized, URL: catURL}

		authReg := auth.NewRegistry()
		require.NoError(t, authReg.Register(auth.NewMockHandler("github")))

		ioStreams, outBuf, errBuf := terminal.NewTestIOStreams()
		params := settings.NewCliParams()
		params.NoColor = true
		w := writer.New(ioStreams, params, writer.WithErrorFormatter(
			errfmt.NewFormatter(sharedCfg, errfmt.WithSelectedCatalog("team-b")),
		))
		ctx := auth.WithRegistry(appconfig.WithConfig(writer.WithWriter(context.Background(), w), sharedCfg), authReg)

		remoteCatalog, err := newRemoteCatalog(ctx, "team-b", false, "ghcr.io", "team-b")
		require.NoError(t, err)
		require.Equal(t, "github", remoteCatalog.AuthHandlerName())

		w.Errorf("failed to list remote artifacts: %v", cat401)
		hintOnCatalogAuthError(ctx, w, "ghcr.io", "team-b", remoteCatalog.AuthHandlerName(), cat401)

		assert.Empty(t, outBuf.String())
		assert.Contains(t, errBuf.String(), "Hint: run 'scafctl auth login github --auth-profile team-b' to authenticate.")
		assert.NotContains(t, errBuf.String(), "team-a", "must never suggest team-a's profile when team-b is selected")
		assert.NotContains(t, errBuf.String(), "scafctl auth login github'", "unqualified handler name from RemoteCatalog must not add a default-profile login hint")
		assert.Equal(t, 1, strings.Count(errBuf.String(), "Hint:"))

		// Also verify standalone hint emission without prior formatter hint preserves @team-b.
		plainStreams, _, plainErrBuf := terminal.NewTestIOStreams()
		plainWriter := writer.New(plainStreams, params)
		plainCtx := auth.WithRegistry(appconfig.WithConfig(writer.WithWriter(context.Background(), plainWriter), sharedCfg), authReg)
		hintOnCatalogAuthError(plainCtx, plainWriter, "ghcr.io", "team-b", remoteCatalog.AuthHandlerName(), cat401)
		assert.Contains(t, plainErrBuf.String(), "Hint: run 'scafctl auth login github --auth-profile team-b' to authenticate (credentials are bridged to ghcr.io automatically)")
		assert.NotContains(t, plainErrBuf.String(), "scafctl auth login github'")

		// Request-level --auth-profile / env override ("ci") supersedes catalog @team-b in both formatter and contextual hints.
		overrideStreams, _, overrideErrBuf := terminal.NewTestIOStreams()
		overrideWriter := writer.New(overrideStreams, params, writer.WithErrorFormatter(
			errfmt.NewFormatter(sharedCfg, errfmt.WithSelectedCatalog("team-b"), errfmt.WithAuthProfile("ci")),
		))
		overrideCtx := auth.WithGlobalProfile(auth.WithRegistry(appconfig.WithConfig(writer.WithWriter(context.Background(), overrideWriter), sharedCfg), authReg), "ci")
		overrideWriter.Errorf("failed to list remote artifacts: %v", cat401)
		hintOnCatalogAuthError(overrideCtx, overrideWriter, "ghcr.io", "team-b", remoteCatalog.AuthHandlerName(), cat401)
		assert.Contains(t, overrideErrBuf.String(), "Hint: run 'scafctl auth login github --auth-profile ci' to authenticate.")
		assert.NotContains(t, overrideErrBuf.String(), "team-b")
		assert.Equal(t, 1, strings.Count(overrideErrBuf.String(), "Hint:"))

		// Explicit built-in/default override ("default") preserves --auth-profile default instead of recommending team-b or an ambient env profile.
		defaultStreams, _, defaultErrBuf := terminal.NewTestIOStreams()
		defaultWriter := writer.New(defaultStreams, params, writer.WithErrorFormatter(
			errfmt.NewFormatter(sharedCfg, errfmt.WithSelectedCatalog("team-b"), errfmt.WithAuthProfile("default")),
		))
		defaultCtx := auth.WithGlobalProfile(auth.WithRegistry(appconfig.WithConfig(writer.WithWriter(context.Background(), defaultWriter), sharedCfg), authReg), "default")
		defaultWriter.Errorf("failed to list remote artifacts: %v", cat401)
		hintOnCatalogAuthError(defaultCtx, defaultWriter, "ghcr.io", "team-b", remoteCatalog.AuthHandlerName(), cat401)
		assert.Contains(t, defaultErrBuf.String(), "Hint: run 'scafctl auth login github --auth-profile default' to authenticate.")
		assert.NotContains(t, defaultErrBuf.String(), "team-b")
		assert.Equal(t, 1, strings.Count(defaultErrBuf.String(), "Hint:"))
	})
}

func testIOStreams() *terminal.IOStreams {
	ioStreams, _, _ := terminal.NewTestIOStreams()
	return ioStreams
}

func TestFilterArtifactsByConstraint(t *testing.T) {
	t.Parallel()

	mustVersion := func(s string) *semver.Version {
		v, err := semver.NewVersion(s)
		require.NoError(t, err)
		return v
	}

	artifacts := []catalog.ArtifactInfo{
		{Reference: catalog.Reference{Name: "app", Version: mustVersion("0.9.0")}},
		{Reference: catalog.Reference{Name: "app", Version: mustVersion("1.0.0")}},
		{Reference: catalog.Reference{Name: "app", Version: mustVersion("1.1.0")}},
		{Reference: catalog.Reference{Name: "app", Version: mustVersion("1.2.0")}},
		{Reference: catalog.Reference{Name: "app", Version: mustVersion("2.0.0")}},
		{Reference: catalog.Reference{Name: "app"}}, // nil version, should be excluded
	}

	tests := []struct {
		name       string
		constraint string
		wantCount  int
		wantFirst  string
	}{
		{
			name:       "empty constraint returns all",
			constraint: "",
			wantCount:  6,
		},
		{
			name:       "caret range ^1.0.0",
			constraint: "^1.0.0",
			wantCount:  3,
			wantFirst:  "1.2.0",
		},
		{
			name:       "exact match",
			constraint: "1.1.0",
			wantCount:  1,
			wantFirst:  "1.1.0",
		},
		{
			name:       "range >= 1.0, < 2.0",
			constraint: ">= 1.0.0, < 2.0.0",
			wantCount:  3,
			wantFirst:  "1.2.0",
		},
		{
			name:       "no matches",
			constraint: "^3.0.0",
			wantCount:  0,
		},
		{
			name:       "wildcard matches all with versions",
			constraint: "*",
			wantCount:  5,
			wantFirst:  "2.0.0",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			filtered, err := filterArtifactsByConstraint(artifacts, tc.constraint)
			require.NoError(t, err)
			assert.Len(t, filtered, tc.wantCount)
			if tc.wantFirst != "" && len(filtered) > 0 {
				assert.Equal(t, tc.wantFirst, filtered[0].Reference.Version.Original())
			}
		})
	}
}

func TestFilterArtifactsByConstraint_InvalidConstraint(t *testing.T) {
	t.Parallel()

	_, err := filterArtifactsByConstraint(nil, "invalid!!")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid version constraint")
}

func TestFilterArtifactsByConstraint_MultipleKindsSameVersion(t *testing.T) {
	t.Parallel()

	mustVersion := func(s string) *semver.Version {
		v, err := semver.NewVersion(s)
		require.NoError(t, err)
		return v
	}

	artifacts := []catalog.ArtifactInfo{
		{Reference: catalog.Reference{Kind: catalog.ArtifactKindSolution, Name: "app", Version: mustVersion("1.0.0")}},
		{Reference: catalog.Reference{Kind: catalog.ArtifactKindProvider, Name: "app", Version: mustVersion("1.0.0")}},
		{Reference: catalog.Reference{Kind: catalog.ArtifactKindSolution, Name: "app", Version: mustVersion("2.0.0")}},
	}

	filtered, err := filterArtifactsByConstraint(artifacts, "^1.0.0")
	require.NoError(t, err)
	assert.Len(t, filtered, 2, "both solution and provider at 1.0.0 should be included")
}

// mockVersionCatalog is a minimal Catalog implementation for testing
// resolveVersionConstraint.
type mockVersionCatalog struct {
	artifacts   []catalog.ArtifactInfo
	listErr     error
	resolveInfo catalog.ArtifactInfo
	resolveErr  error
}

func (m *mockVersionCatalog) Name() string { return "mock" }

func (m *mockVersionCatalog) List(_ context.Context, _ catalog.ArtifactKind, _ string) ([]catalog.ArtifactInfo, error) {
	return m.artifacts, m.listErr
}

func (m *mockVersionCatalog) Store(context.Context, catalog.Reference, []byte, []byte, map[string]string, bool, ...catalog.Layer) (catalog.ArtifactInfo, error) {
	return catalog.ArtifactInfo{}, nil
}

func (m *mockVersionCatalog) Fetch(context.Context, catalog.Reference) ([]byte, catalog.ArtifactInfo, error) {
	return nil, catalog.ArtifactInfo{}, nil
}

func (m *mockVersionCatalog) FetchWithBundle(context.Context, catalog.Reference) ([]byte, []byte, catalog.ArtifactInfo, error) {
	return nil, nil, catalog.ArtifactInfo{}, nil
}

func (m *mockVersionCatalog) FetchWithLayer(context.Context, catalog.Reference, ...string) ([]byte, map[string][]byte, catalog.ArtifactInfo, error) {
	return nil, nil, catalog.ArtifactInfo{}, nil
}

func (m *mockVersionCatalog) Resolve(context.Context, catalog.Reference) (catalog.ArtifactInfo, error) {
	return m.resolveInfo, m.resolveErr
}

func (m *mockVersionCatalog) Exists(context.Context, catalog.Reference) (bool, error) {
	return false, nil
}

func (m *mockVersionCatalog) Delete(context.Context, catalog.Reference) error { return nil }

func TestResolveVersionConstraint(t *testing.T) {
	t.Parallel()

	mustVersion := func(s string) *semver.Version {
		v, err := semver.NewVersion(s)
		require.NoError(t, err)
		return v
	}

	tests := []struct {
		name        string
		artifacts   []catalog.ArtifactInfo
		constraint  string
		wantVersion string
		wantErr     string
	}{
		{
			name: "picks best match",
			artifacts: []catalog.ArtifactInfo{
				{Reference: catalog.Reference{Name: "app", Kind: catalog.ArtifactKindSolution, Version: mustVersion("1.0.0")}},
				{Reference: catalog.Reference{Name: "app", Kind: catalog.ArtifactKindSolution, Version: mustVersion("1.1.0")}},
				{Reference: catalog.Reference{Name: "app", Kind: catalog.ArtifactKindSolution, Version: mustVersion("2.0.0")}},
			},
			constraint:  "^1.0.0",
			wantVersion: "1.1.0",
		},
		{
			name: "no match returns error",
			artifacts: []catalog.ArtifactInfo{
				{Reference: catalog.Reference{Name: "app", Kind: catalog.ArtifactKindSolution, Version: mustVersion("1.0.0")}},
			},
			constraint: "^3.0.0",
			wantErr:    "no versions of",
		},
		{
			name:       "empty artifact list",
			artifacts:  []catalog.ArtifactInfo{},
			constraint: "^1.0.0",
			wantErr:    "no versions of",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			mock := &mockVersionCatalog{artifacts: tc.artifacts}
			ref := catalog.Reference{Name: "app", Kind: catalog.ArtifactKindSolution}
			got, err := resolveVersionConstraint(context.Background(), mock, ref, tc.constraint)
			if tc.wantErr != "" {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tc.wantErr)
			} else {
				require.NoError(t, err)
				assert.Equal(t, tc.wantVersion, got.Version.Original())
			}
		})
	}
}

func TestResolveVersionConstraint_ListError(t *testing.T) {
	t.Parallel()

	mock := &mockVersionCatalog{listErr: fmt.Errorf("network error")}
	ref := catalog.Reference{Name: "app", Kind: catalog.ArtifactKindSolution}
	_, err := resolveVersionConstraint(context.Background(), mock, ref, "^1.0.0")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "failed to list versions")
}

func TestResolvePullFetchReference(t *testing.T) {
	t.Parallel()

	mustVersion := func(s string) *semver.Version {
		v, err := semver.NewVersion(s)
		require.NoError(t, err)
		return v
	}

	t.Run("resolves version constraint before final resolve", func(t *testing.T) {
		t.Parallel()

		ctx := newCatalogTestCtx(t)
		mock := &mockVersionCatalog{
			artifacts: []catalog.ArtifactInfo{
				{Reference: catalog.Reference{Name: "app", Kind: catalog.ArtifactKindSolution, Version: mustVersion("1.0.0")}},
				{Reference: catalog.Reference{Name: "app", Kind: catalog.ArtifactKindSolution, Version: mustVersion("1.1.0")}},
			},
			resolveInfo: catalog.ArtifactInfo{Reference: catalog.Reference{Name: "app", Kind: catalog.ArtifactKindSolution, Version: mustVersion("1.1.0")}},
		}

		ref, err := resolvePullFetchReference(ctx, &PullOptions{VersionConstraint: "^1.0.0"}, mock, catalog.Reference{Name: "app", Kind: catalog.ArtifactKindSolution})
		require.NoError(t, err)
		require.NotNil(t, ref.Version)
		assert.Equal(t, "1.1.0", ref.Version.Original())
	})

	t.Run("resolves final fetch reference without version constraint", func(t *testing.T) {
		t.Parallel()

		ctx := newCatalogTestCtx(t)
		mock := &mockVersionCatalog{
			resolveInfo: catalog.ArtifactInfo{Reference: catalog.Reference{Name: "app", Kind: catalog.ArtifactKindProvider, Version: mustVersion("2.0.0")}},
		}

		ref, err := resolvePullFetchReference(ctx, &PullOptions{}, mock, catalog.Reference{Name: "app", Kind: catalog.ArtifactKindProvider})
		require.NoError(t, err)
		require.NotNil(t, ref.Version)
		assert.Equal(t, "2.0.0", ref.Version.Original())
	})
}

func TestVerboseRemoteInfo_NoProvider(t *testing.T) {
	t.Parallel()

	var errBuf bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &bytes.Buffer{}, &errBuf, false)
	cliParams := settings.NewCliParams()
	cliParams.Verbose = true
	cliParams.NoColor = true
	w := writer.New(ioStreams, cliParams)
	ctx := writer.WithWriter(context.Background(), w)

	verboseRemoteInfo(ctx, w, "ghcr.io", "myorg/catalog", "", "")

	output := errBuf.String()
	assert.Contains(t, output, "Registry: ghcr.io")
	assert.Contains(t, output, "Repository: myorg/catalog")
	assert.Contains(t, output, "Auth provider: none")
}

func TestVerboseRemoteInfo_AuthenticatedHandler(t *testing.T) {
	t.Parallel()

	var errBuf bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &bytes.Buffer{}, &errBuf, false)
	cliParams := settings.NewCliParams()
	cliParams.Verbose = true
	cliParams.NoColor = true
	w := writer.New(ioStreams, cliParams)

	mock := auth.NewMockHandler("gcp")
	mock.StatusResult = &auth.Status{
		Authenticated: true,
		Claims:        &auth.Claims{Email: "user@example.com"},
		ExpiresAt:     time.Now().Add(30 * time.Minute),
	}

	// Register mock handler in auth registry so verboseRemoteInfo can look it up.
	authReg := auth.NewRegistry()
	_ = authReg.Register(mock)
	ctx := writer.WithWriter(context.Background(), w)
	ctx = auth.WithRegistry(ctx, authReg)

	verboseRemoteInfo(ctx, w, "us-docker.pkg.dev", "proj/repo", "gcp", "https://www.googleapis.com/auth/cloud-platform")

	output := errBuf.String()
	assert.Contains(t, output, "Auth provider: gcp")
	assert.Contains(t, output, "Auth scope: https://www.googleapis.com/auth/cloud-platform")
	assert.Contains(t, output, "authenticated as user@example.com")
	assert.Contains(t, output, "remaining")
}

func TestVerboseRemoteInfo_NotAuthenticated(t *testing.T) {
	t.Parallel()

	var errBuf bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &bytes.Buffer{}, &errBuf, false)
	cliParams := settings.NewCliParams()
	cliParams.Verbose = true
	cliParams.NoColor = true
	w := writer.New(ioStreams, cliParams)

	mock := auth.NewMockHandler("github")
	mock.StatusResult = &auth.Status{
		Authenticated: false,
		Reason:        "expired",
	}

	authReg := auth.NewRegistry()
	_ = authReg.Register(mock)
	ctx := writer.WithWriter(context.Background(), w)
	ctx = auth.WithRegistry(ctx, authReg)

	verboseRemoteInfo(ctx, w, "ghcr.io", "myorg/catalog", "github", "")

	output := errBuf.String()
	assert.Contains(t, output, "NOT AUTHENTICATED (expired)")
	assert.Contains(t, output, "auth login github")
}

func TestVerboseRemoteInfo_StatusError(t *testing.T) {
	t.Parallel()

	var errBuf bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &bytes.Buffer{}, &errBuf, false)
	cliParams := settings.NewCliParams()
	cliParams.Verbose = true
	cliParams.NoColor = true
	w := writer.New(ioStreams, cliParams)

	mock := auth.NewMockHandler("entra")
	mock.StatusErr = fmt.Errorf("keychain error")

	authReg := auth.NewRegistry()
	_ = authReg.Register(mock)
	ctx := writer.WithWriter(context.Background(), w)
	ctx = auth.WithRegistry(ctx, authReg)

	verboseRemoteInfo(ctx, w, "quay.io", "myorg/catalog", "entra", "")

	output := errBuf.String()
	assert.Contains(t, output, "unknown (check failed: keychain error)")
}

func TestVerboseRemoteInfo_ExpiredToken(t *testing.T) {
	t.Parallel()

	var errBuf bytes.Buffer
	ioStreams := terminal.NewIOStreams(nil, &bytes.Buffer{}, &errBuf, false)
	cliParams := settings.NewCliParams()
	cliParams.Verbose = true
	cliParams.NoColor = true
	w := writer.New(ioStreams, cliParams)

	mock := auth.NewMockHandler("gcp")
	mock.StatusResult = &auth.Status{
		Authenticated: true,
		Claims:        &auth.Claims{Username: "robot"},
		ExpiresAt:     time.Now().Add(-10 * time.Minute), // expired
	}

	authReg := auth.NewRegistry()
	_ = authReg.Register(mock)
	ctx := writer.WithWriter(context.Background(), w)
	ctx = auth.WithRegistry(ctx, authReg)

	verboseRemoteInfo(ctx, w, "us-docker.pkg.dev", "proj/repo", "gcp", "")

	output := errBuf.String()
	assert.Contains(t, output, "EXPIRED")
}

func TestFilterPreReleaseArtifacts(t *testing.T) {
	t.Parallel()

	mustParse := func(v string) *semver.Version {
		return semver.MustParse(v)
	}

	tests := []struct {
		name     string
		input    []catalog.ArtifactInfo
		wantLen  int
		wantVers []string
	}{
		{
			name: "filters out pre-release versions",
			input: []catalog.ArtifactInfo{
				{Reference: catalog.Reference{Name: "a", Version: mustParse("1.0.0")}},
				{Reference: catalog.Reference{Name: "a", Version: mustParse("1.1.0-beta.1")}},
				{Reference: catalog.Reference{Name: "a", Version: mustParse("0.9.0")}},
			},
			wantLen:  2,
			wantVers: []string{"1.0.0", "0.9.0"},
		},
		{
			name: "keeps all if no pre-releases",
			input: []catalog.ArtifactInfo{
				{Reference: catalog.Reference{Name: "a", Version: mustParse("1.0.0")}},
				{Reference: catalog.Reference{Name: "a", Version: mustParse("2.0.0")}},
			},
			wantLen:  2,
			wantVers: []string{"1.0.0", "2.0.0"},
		},
		{
			name: "returns all if only pre-releases exist",
			input: []catalog.ArtifactInfo{
				{Reference: catalog.Reference{Name: "a", Version: mustParse("1.0.0-alpha")}},
				{Reference: catalog.Reference{Name: "a", Version: mustParse("2.0.0-rc.1")}},
			},
			wantLen:  2,
			wantVers: []string{"1.0.0-alpha", "2.0.0-rc.1"},
		},
		{
			name:     "handles empty slice",
			input:    []catalog.ArtifactInfo{},
			wantLen:  0,
			wantVers: nil,
		},
		{
			name: "handles nil version gracefully",
			input: []catalog.ArtifactInfo{
				{Reference: catalog.Reference{Name: "a", Version: nil}},
				{Reference: catalog.Reference{Name: "a", Version: mustParse("1.0.0-beta")}},
			},
			wantLen:  1,
			wantVers: []string{""},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			result := filterPreReleaseArtifacts(tt.input)
			assert.Len(t, result, tt.wantLen)
			if tt.wantVers != nil {
				for i, v := range tt.wantVers {
					if result[i].Reference.Version != nil {
						assert.Equal(t, v, result[i].Reference.Version.String())
					} else {
						assert.Equal(t, v, "")
					}
				}
			}
		})
	}
}

func TestFilterArtifactsByCatalog(t *testing.T) {
	t.Parallel()

	artifacts := []catalog.ArtifactInfo{
		{Reference: catalog.Reference{Name: "a", Kind: catalog.ArtifactKindSolution}, Catalog: "local"},
		{Reference: catalog.Reference{Name: "b", Kind: catalog.ArtifactKindSolution}, Catalog: "remote"},
		{Reference: catalog.Reference{Name: "c", Kind: catalog.ArtifactKindSolution}, Catalog: "local"},
	}

	result := filterArtifactsByCatalog(artifacts, "local")
	assert.Len(t, result, 2)
	assert.Equal(t, "a", result[0].Reference.Name)
	assert.Equal(t, "c", result[1].Reference.Name)
}

func TestFilterArtifactsByCatalog_NoMatch(t *testing.T) {
	t.Parallel()

	artifacts := []catalog.ArtifactInfo{
		{Reference: catalog.Reference{Name: "a"}, Catalog: "local"},
	}

	result := filterArtifactsByCatalog(artifacts, "remote")
	assert.Empty(t, result)
}

func TestIsConfiguredCatalog(t *testing.T) {
	t.Parallel()

	cfg := &appconfig.Config{
		Catalogs: []appconfig.CatalogConfig{
			{Name: "local", Type: appconfig.CatalogTypeFilesystem},
			{Name: "official", Type: appconfig.CatalogTypeOCI},
		},
	}
	ctx := appconfig.WithConfig(context.Background(), cfg)

	assert.True(t, isConfiguredCatalog(ctx, "local"))
	assert.True(t, isConfiguredCatalog(ctx, "official"))
	assert.False(t, isConfiguredCatalog(ctx, "unknown"))
	assert.False(t, isConfiguredCatalog(context.Background(), "local"))
}

func TestResolveDiscoveryStrategy(t *testing.T) {
	t.Parallel()

	cfg := &appconfig.Config{
		Catalogs: []appconfig.CatalogConfig{
			{Name: "official", Type: appconfig.CatalogTypeOCI, DiscoveryStrategy: appconfig.DiscoveryStrategyIndex},
			{Name: "other", Type: appconfig.CatalogTypeOCI},
		},
	}
	ctx := appconfig.WithConfig(context.Background(), cfg)

	assert.Equal(t, appconfig.DiscoveryStrategyIndex, resolveDiscoveryStrategy(ctx, "official"))
	assert.Equal(t, appconfig.DiscoveryStrategy(""), resolveDiscoveryStrategy(ctx, "other"))
	assert.Equal(t, appconfig.DiscoveryStrategy(""), resolveDiscoveryStrategy(ctx, "unknown"))
	assert.Equal(t, appconfig.DiscoveryStrategy(""), resolveDiscoveryStrategy(ctx, ""))
	assert.Equal(t, appconfig.DiscoveryStrategy(""), resolveDiscoveryStrategy(context.Background(), "official"))
}

func TestResolveCatalogInsecure(t *testing.T) {
	t.Parallel()

	cfg := &appconfig.Config{
		Catalogs: []appconfig.CatalogConfig{
			{Name: "dev", Type: appconfig.CatalogTypeOCI, URL: "oci://127.0.0.1:5000/org", Insecure: true},
			{Name: "prod-same-host", Type: appconfig.CatalogTypeOCI, URL: "oci://127.0.0.1:5000/secure", Insecure: false},
			{Name: "dev-only-host", Type: appconfig.CatalogTypeOCI, URL: "oci://127.0.0.1:5001/org", Insecure: true},
			{Name: "prod", Type: appconfig.CatalogTypeOCI, URL: "oci://ghcr.io/org", Insecure: false},
		},
	}
	ctx := appconfig.WithConfig(context.Background(), cfg)

	assert.True(t, resolveCatalogInsecure(ctx, "", "", true))
	assert.True(t, resolveCatalogInsecure(ctx, "", "dev", false))
	assert.False(t, resolveCatalogInsecure(ctx, "127.0.0.1:5000", "prod-same-host", false), "explicitly selected secure catalog must not inherit insecure from sibling on same host")
	assert.False(t, resolveCatalogInsecure(ctx, "127.0.0.1:5000", "", false), "mixed secure/insecure host must fail safe to TLS verification when catalog name is absent")
	assert.True(t, resolveCatalogInsecure(ctx, "127.0.0.1:5001", "", false))
	assert.False(t, resolveCatalogInsecure(ctx, "ghcr.io", "prod", false))
	assert.False(t, resolveCatalogInsecure(context.Background(), "127.0.0.1:5000", "dev", false))
}

func TestDeduplicateArtifacts(t *testing.T) {
	t.Parallel()

	now := time.Now()
	artifacts := []catalog.ArtifactInfo{
		{
			Reference: catalog.Reference{Name: "app", Kind: catalog.ArtifactKindSolution, Version: semver.MustParse("1.0.0")},
			Digest:    "sha256:abc",
			CreatedAt: now,
			Catalog:   "local",
		},
		{
			Reference: catalog.Reference{Name: "app", Kind: catalog.ArtifactKindSolution, Version: semver.MustParse("1.0.0")},
			Digest:    "",
			Catalog:   "remote",
		},
	}

	result := deduplicateArtifacts(artifacts)
	require.Len(t, result, 1)
	assert.Equal(t, "local, remote", result[0].Catalog)
	assert.Equal(t, "sha256:abc", result[0].Digest, "should prefer row with digest")
	assert.Equal(t, now, result[0].CreatedAt, "should prefer row with createdAt")
}

func TestDeduplicateArtifacts_PreferSecondRowMetadata(t *testing.T) {
	t.Parallel()

	now := time.Now()
	artifacts := []catalog.ArtifactInfo{
		{
			Reference: catalog.Reference{Name: "app", Kind: catalog.ArtifactKindSolution, Version: semver.MustParse("1.0.0")},
			Digest:    "",
			Catalog:   "remote",
		},
		{
			Reference: catalog.Reference{Name: "app", Kind: catalog.ArtifactKindSolution, Version: semver.MustParse("1.0.0")},
			Digest:    "sha256:abc",
			CreatedAt: now,
			Catalog:   "local",
		},
	}

	result := deduplicateArtifacts(artifacts)
	require.Len(t, result, 1)
	assert.Equal(t, "remote, local", result[0].Catalog)
	assert.Equal(t, "sha256:abc", result[0].Digest)
	assert.Equal(t, now, result[0].CreatedAt)
}

func TestDeduplicateArtifacts_DifferentVersionsNotMerged(t *testing.T) {
	t.Parallel()

	artifacts := []catalog.ArtifactInfo{
		{
			Reference: catalog.Reference{Name: "app", Kind: catalog.ArtifactKindSolution, Version: semver.MustParse("1.0.0")},
			Catalog:   "local",
		},
		{
			Reference: catalog.Reference{Name: "app", Kind: catalog.ArtifactKindSolution, Version: semver.MustParse("2.0.0")},
			Catalog:   "remote",
		},
	}

	result := deduplicateArtifacts(artifacts)
	assert.Len(t, result, 2)
}

func TestDeduplicateArtifacts_DifferentKindsNotMerged(t *testing.T) {
	t.Parallel()

	artifacts := []catalog.ArtifactInfo{
		{
			Reference: catalog.Reference{Name: "app", Kind: catalog.ArtifactKindSolution, Version: semver.MustParse("1.0.0")},
			Catalog:   "local",
		},
		{
			Reference: catalog.Reference{Name: "app", Kind: catalog.ArtifactKindProvider, Version: semver.MustParse("1.0.0")},
			Catalog:   "remote",
		},
	}

	result := deduplicateArtifacts(artifacts)
	assert.Len(t, result, 2)
}

func TestDeduplicateArtifacts_SubstringCatalogNames(t *testing.T) {
	t.Parallel()

	artifacts := []catalog.ArtifactInfo{
		{
			Reference: catalog.Reference{Name: "app", Kind: catalog.ArtifactKindSolution, Version: semver.MustParse("1.0.0")},
			Catalog:   "production",
		},
		{
			Reference: catalog.Reference{Name: "app", Kind: catalog.ArtifactKindSolution, Version: semver.MustParse("1.0.0")},
			Catalog:   "prod",
		},
	}

	result := deduplicateArtifacts(artifacts)
	require.Len(t, result, 1)
	assert.Equal(t, "production, prod", result[0].Catalog,
		"substring catalog name must not be treated as duplicate")
}

func TestDeduplicateArtifacts_ExactDuplicateCatalog(t *testing.T) {
	t.Parallel()

	artifacts := []catalog.ArtifactInfo{
		{
			Reference: catalog.Reference{Name: "app", Kind: catalog.ArtifactKindSolution, Version: semver.MustParse("1.0.0")},
			Catalog:   "prod",
		},
		{
			Reference: catalog.Reference{Name: "app", Kind: catalog.ArtifactKindSolution, Version: semver.MustParse("1.0.0")},
			Catalog:   "prod",
		},
	}

	result := deduplicateArtifacts(artifacts)
	require.Len(t, result, 1)
	assert.Equal(t, "prod", result[0].Catalog,
		"exact duplicate catalog should not be appended")
}

func TestDeduplicateArtifacts_AnnotationMerging(t *testing.T) {
	t.Parallel()

	artifacts := []catalog.ArtifactInfo{
		{
			Reference:   catalog.Reference{Name: "app", Kind: catalog.ArtifactKindSolution, Version: semver.MustParse("1.0.0")},
			Catalog:     "prod",
			Annotations: map[string]string{"desc": "production app", "team": "platform"},
		},
		{
			Reference:   catalog.Reference{Name: "app", Kind: catalog.ArtifactKindSolution, Version: semver.MustParse("1.0.0")},
			Catalog:     "staging",
			Annotations: map[string]string{"desc": "staging override", "env": "staging"},
		},
	}

	result := deduplicateArtifacts(artifacts)
	require.Len(t, result, 1)
	assert.Equal(t, "production app", result[0].Annotations["desc"],
		"existing annotation should not be overwritten")
	assert.Equal(t, "platform", result[0].Annotations["team"],
		"existing-only annotation should be preserved")
	assert.Equal(t, "staging", result[0].Annotations["env"],
		"new annotation should be merged from second artifact")
}

func TestDeduplicateArtifacts_AnnotationMergingNilTarget(t *testing.T) {
	t.Parallel()

	artifacts := []catalog.ArtifactInfo{
		{
			Reference: catalog.Reference{Name: "app", Kind: catalog.ArtifactKindSolution, Version: semver.MustParse("1.0.0")},
			Catalog:   "prod",
			// No annotations on first entry
		},
		{
			Reference:   catalog.Reference{Name: "app", Kind: catalog.ArtifactKindSolution, Version: semver.MustParse("1.0.0")},
			Catalog:     "staging",
			Annotations: map[string]string{"env": "staging"},
		},
	}

	result := deduplicateArtifacts(artifacts)
	require.Len(t, result, 1)
	require.NotNil(t, result[0].Annotations)
	assert.Equal(t, "staging", result[0].Annotations["env"],
		"annotations should be initialized from second artifact when first has none")
}

func TestWarnStaleCredentials_NoStale(t *testing.T) {
	t.Parallel()

	ioStreams, _, errBuf := terminal.NewTestIOStreams()
	w := writer.New(ioStreams, settings.NewCliParams())
	ctx := writer.WithWriter(context.Background(), w)
	ctx = settings.IntoContext(ctx, settings.NewCliParams())

	warnStaleCredentials(ctx, w)
	warnStaleCredentials(catalog.WithCredentialRejections(ctx), w)
	assert.Empty(t, errBuf.String(), "should not emit warning when no credentials were rejected")
}

// rejectedCtx returns ctx with a recorded credential rejection for registry.
func rejectedCtx(ctx context.Context, rejection catalog.AuthDegradedError) context.Context {
	ctx = catalog.WithCredentialRejections(ctx)
	catalog.RecordCredentialRejection(ctx, rejection)
	return ctx
}

func TestWarnStaleCredentials_WithStale_KnownHandler(t *testing.T) {
	t.Parallel()

	ioStreams, _, errBuf := terminal.NewTestIOStreams()
	params := settings.NewCliParams()
	w := writer.New(ioStreams, params)
	ctx := writer.WithWriter(context.Background(), w)
	ctx = settings.IntoContext(ctx, params)

	warnStaleCredentials(rejectedCtx(ctx, catalog.AuthDegradedError{Registry: "ghcr.io"}), w)
	output := errBuf.String()
	assert.Contains(t, output, "rejected")
	assert.Contains(t, output, "anonymous access")
	assert.Contains(t, output, "auth login github",
		"should suggest auth login for known registry handler")
}

func TestWarnStaleCredentials_WithStale_UnknownRegistry(t *testing.T) {
	t.Parallel()

	ioStreams, _, errBuf := terminal.NewTestIOStreams()
	params := settings.NewCliParams()
	w := writer.New(ioStreams, params)
	ctx := writer.WithWriter(context.Background(), w)
	ctx = settings.IntoContext(ctx, params)

	warnStaleCredentials(rejectedCtx(ctx, catalog.AuthDegradedError{Registry: "registry.example.com"}), w)
	output := errBuf.String()
	assert.Contains(t, output, "rejected")
	assert.Contains(t, output, "stored credentials")
	assert.Contains(t, output, "catalog login registry.example.com",
		"should suggest catalog login for unknown registry")
}

func TestWarnStaleCredentials_WithHandler(t *testing.T) {
	t.Parallel()

	ioStreams, _, errBuf := terminal.NewTestIOStreams()
	params := settings.NewCliParams()
	w := writer.New(ioStreams, params)
	ctx := writer.WithWriter(context.Background(), w)
	ctx = settings.IntoContext(ctx, params)

	warnStaleCredentials(rejectedCtx(ctx, catalog.AuthDegradedError{Registry: "registry.example.com", Handler: "corp-sso"}), w)
	output := errBuf.String()
	assert.Contains(t, output, "corp-sso auth handler credentials")
	assert.Contains(t, output, "auth login corp-sso", "should prefer the handler that supplied the credentials")
}

func TestWarnStaleCredentials_WithCredentialSource(t *testing.T) {
	t.Parallel()

	ioStreams, _, errBuf := terminal.NewTestIOStreams()
	params := settings.NewCliParams()
	w := writer.New(ioStreams, params)
	ctx := writer.WithWriter(context.Background(), w)
	ctx = settings.IntoContext(ctx, params)

	warnStaleCredentials(rejectedCtx(ctx, catalog.AuthDegradedError{
		Registry:         "ghcr.io",
		CredentialSource: "docker credential helper (desktop)",
	}), w)
	output := errBuf.String()
	assert.Contains(t, output, "docker credential helper (desktop)")
}

func TestWarnStaleCredentials_EmbedderBinaryName(t *testing.T) {
	t.Parallel()

	ioStreams, _, errBuf := terminal.NewTestIOStreams()
	params := settings.NewCliParams()
	params.BinaryName = "mycli"
	w := writer.New(ioStreams, params)
	ctx := writer.WithWriter(context.Background(), w)
	ctx = settings.IntoContext(ctx, params)

	warnStaleCredentials(rejectedCtx(ctx, catalog.AuthDegradedError{Registry: "ghcr.io"}), w)
	output := errBuf.String()
	assert.Contains(t, output, "mycli auth login github")
	assert.NotContains(t, output, "scafctl")
}

func TestVerboseCredentialSource_WithSource(t *testing.T) {
	t.Parallel()

	ioStreams, _, errBuf := terminal.NewTestIOStreams()
	params := settings.NewCliParams()
	params.Verbose = true
	w := writer.New(ioStreams, params)

	rc, err := catalog.NewRemoteCatalog(catalog.RemoteCatalogConfig{
		Registry:   "ghcr.io",
		Repository: "myorg/solutions",
	})
	require.NoError(t, err)
	rc.SetCredentialSourceForTest("docker credential helper (desktop)")

	verboseCredentialSource(w, rc)
	output := errBuf.String()
	assert.Contains(t, output, "Credential source: docker credential helper (desktop)")
}

func TestVerboseCredentialSource_Empty(t *testing.T) {
	t.Parallel()

	ioStreams, _, errBuf := terminal.NewTestIOStreams()
	params := settings.NewCliParams()
	params.Verbose = true
	w := writer.New(ioStreams, params)

	rc, err := catalog.NewRemoteCatalog(catalog.RemoteCatalogConfig{
		Registry:   "ghcr.io",
		Repository: "myorg/solutions",
	})
	require.NoError(t, err)

	verboseCredentialSource(w, rc)
	assert.Empty(t, errBuf.String(), "should not log when credential source is empty")
}

func TestResolveAuthHandler_ReturnsHandler(t *testing.T) {
	t.Parallel()

	mock := auth.NewMockHandler("github")
	authReg := auth.NewRegistry()
	_ = authReg.Register(mock) //nolint:errcheck

	ctx := newCatalogTestCtx(t)
	ctx = auth.WithRegistry(ctx, authReg)

	handler := resolveAuthHandler(ctx, "ghcr.io", "")
	require.NotNil(t, handler)
	assert.Equal(t, "github", handler.Name())
}

func TestResolveAuthHandler_ReturnsNilWhenNoProvider(t *testing.T) {
	t.Parallel()

	ctx := newCatalogTestCtx(t)
	// No config, no auth registry — resolveAuthProvider returns ""
	handler := resolveAuthHandler(ctx, "custom-registry.example.com", "")
	assert.Nil(t, handler)
}

func TestResolveAuthHandler_ReturnsNilWhenHandlerNotInRegistry(t *testing.T) {
	t.Parallel()

	// Config infers "github" for ghcr.io, but registry has no handler registered.
	authReg := auth.NewRegistry()
	ctx := newCatalogTestCtx(t)
	ctx = auth.WithRegistry(ctx, authReg)

	handler := resolveAuthHandler(ctx, "ghcr.io", "")
	assert.Nil(t, handler, "should return nil when handler not found in registry")
}

func TestAuthHandlerName_Nil(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "", authHandlerName(nil))
}

func TestAuthHandlerName_NonNil(t *testing.T) {
	t.Parallel()

	mock := auth.NewMockHandler("entra")
	assert.Equal(t, "entra", authHandlerName(mock))
}

// TestCommandCatalog_UnknownSubcommandErrors verifies that an unknown
// subcommand errors (non-zero) while a bare invocation shows help and exits 0.
func TestCommandCatalog_UnknownSubcommandErrors(t *testing.T) {
	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()

	cmd := CommandCatalog(cliParams, ioStreams, "scafctl/catalog")
	cmd.SetArgs([]string{"bogus-xyz"})
	cmd.SilenceErrors = true
	cmd.SilenceUsage = true
	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unknown command")

	cmd2 := CommandCatalog(cliParams, ioStreams, "scafctl/catalog")
	var out bytes.Buffer
	cmd2.SetArgs([]string{})
	cmd2.SetOut(&out)
	cmd2.SilenceErrors = true
	cmd2.SilenceUsage = true
	assert.NoError(t, cmd2.Execute())
	assert.Contains(t, out.String(), "Usage:", "bare catalog must render help")
}

// TestCommandIndex_UnknownSubcommandErrors verifies the nested 'catalog index'
// group rejects unknown subcommands while bare invocation shows help.
func TestCommandIndex_UnknownSubcommandErrors(t *testing.T) {
	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()

	cmd := CommandIndex(cliParams, ioStreams, "scafctl/catalog")
	cmd.SetArgs([]string{"bogus-xyz"})
	cmd.SilenceErrors = true
	cmd.SilenceUsage = true
	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unknown command")

	cmd2 := CommandIndex(cliParams, ioStreams, "scafctl/catalog")
	var out bytes.Buffer
	cmd2.SetArgs([]string{})
	cmd2.SetOut(&out)
	cmd2.SilenceErrors = true
	cmd2.SilenceUsage = true
	assert.NoError(t, cmd2.Execute())
	assert.Contains(t, out.String(), "Usage:", "bare catalog index must render help")
}

// TestCommandRemote_UnknownSubcommandErrors verifies the nested 'catalog
// remote' group rejects unknown subcommands while bare invocation shows help.
func TestCommandRemote_UnknownSubcommandErrors(t *testing.T) {
	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()

	cmd := CommandRemote(cliParams, ioStreams, "scafctl/catalog")
	cmd.SetArgs([]string{"bogus-xyz"})
	cmd.SilenceErrors = true
	cmd.SilenceUsage = true
	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unknown command")

	cmd2 := CommandRemote(cliParams, ioStreams, "scafctl/catalog")
	cmd2.SetArgs([]string{})
	cmd2.SilenceErrors = true
	cmd2.SilenceUsage = true
	assert.NoError(t, cmd2.Execute())
}
