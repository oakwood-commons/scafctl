// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/Masterminds/semver/v3"
	"github.com/go-logr/logr"
	authofficial "github.com/oakwood-commons/scafctl/pkg/auth/official"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/provider/official"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type stubInstallCatalogFetcher struct {
	artifacts map[string][]byte
	resolveFn func(name string, kind catalog.ArtifactKind) error
}

func (s *stubInstallCatalogFetcher) key(kind catalog.ArtifactKind, name string) string {
	return string(kind) + "/" + name
}

func (s *stubInstallCatalogFetcher) ResolvePlugin(_ context.Context, name string, kind catalog.ArtifactKind, _ string, _ ...catalog.Option) (catalog.ArtifactInfo, error) {
	if s.resolveFn != nil {
		if err := s.resolveFn(name, kind); err != nil {
			return catalog.ArtifactInfo{}, err
		}
	}
	if _, ok := s.artifacts[s.key(kind, name)]; !ok {
		return catalog.ArtifactInfo{}, &catalog.ArtifactNotFoundError{
			Reference: catalog.Reference{Kind: kind, Name: name},
		}
	}
	return catalog.ArtifactInfo{
		Reference: catalog.Reference{
			Kind:    kind,
			Name:    name,
			Version: semver.MustParse("1.0.0"),
		},
		Catalog: "test-cat",
	}, nil
}

func (s *stubInstallCatalogFetcher) FetchPlugin(_ context.Context, name string, kind catalog.ArtifactKind, _, _ string, _ ...catalog.Option) ([]byte, catalog.ArtifactInfo, error) {
	data, ok := s.artifacts[s.key(kind, name)]
	if !ok {
		return nil, catalog.ArtifactInfo{}, &catalog.ArtifactNotFoundError{
			Reference: catalog.Reference{Kind: kind, Name: name},
		}
	}
	return data, catalog.ArtifactInfo{
		Reference: catalog.Reference{
			Kind:    kind,
			Name:    name,
			Version: semver.MustParse("1.0.0"),
		},
		Catalog: "test-cat",
	}, nil
}

func (s *stubInstallCatalogFetcher) ResolveContentDigest(_ context.Context, name string, kind catalog.ArtifactKind, _, _, _ string, _ ...catalog.Option) (catalog.ContentDigestInfo, error) {
	data, ok := s.artifacts[s.key(kind, name)]
	if !ok {
		return catalog.ContentDigestInfo{}, &catalog.ArtifactNotFoundError{
			Reference: catalog.Reference{Kind: kind, Name: name},
		}
	}
	return catalog.ContentDigestInfo{ContentDigest: fmt.Sprintf("sha256:%x", sha256.Sum256(data))}, nil
}

func TestParseNameVersion_AndCompletionAndKeyExpansion(t *testing.T) {
	t.Parallel()

	n, v := ParseNameVersion("github@0.5.0")
	assert.Equal(t, "github", n)
	assert.Equal(t, "0.5.0", v)

	n, v = ParseNameVersion("@invalid")
	assert.Equal(t, "@invalid", n)
	assert.Empty(t, v)

	cfg := &config.Config{
		Auth: config.GlobalAuthConfig{
			Handlers: map[string]config.HandlerConfig{
				"pinned-sso": {Plugin: &config.HandlerPluginConfig{Ref: "sso-artifact", Version: "^1.0.0"}},
			},
		},
	}
	ctx := config.WithConfig(t.Context(), cfg)

	names := CompleteInstallPluginNames(ctx, "", []string{"entra@0.4.0"})
	assert.Contains(t, names, "hcl")
	assert.Contains(t, names, "github")
	assert.Contains(t, names, "pinned-sso")
	assert.NotContains(t, names, "entra")

	cacheDir := t.TempDir()
	cache := NewCache(cacheDir)
	plat := CurrentPlatform()
	_, err := cache.Put("auth-handler-sso-artifact", "1.0.0", plat, []byte("bin"))
	require.NoError(t, err)

	matched := ResolveUpdateCachedKeys(ctx, cache, "pinned-sso", "", plat)
	assert.Equal(t, []string{"auth-handler-sso-artifact"}, matched)
	assert.Nil(t, ResolveUpdateCachedKeys(ctx, nil, "pinned-sso", "", plat))
	assert.Nil(t, ExpandPluginCacheKeys(ctx, "auth-handler-sso-artifact", "provider"))
}

func TestPlanStandalonePlugins_AndInstallStandalonePlans(t *testing.T) {
	t.Parallel()

	// Validation & dual-kind version guard.
	_, err := PlanStandalonePlugins(t.Context(), []string{"github@0.5.0"}, "", "")
	require.Error(t, err)
	assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))

	_, err = PlanStandalonePlugins(t.Context(), []string{"../bad"}, "", "")
	require.Error(t, err)
	assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))

	// Disabled official auth handlers returns ConfigError when explicitly requested.
	disabledAuthCtx := config.WithConfig(t.Context(), &config.Config{
		Settings: config.Settings{DisableOfficialAuthHandlers: true},
	})
	_, err = PlanStandalonePlugins(disabledAuthCtx, []string{"entra"}, "auth-handler", "")
	require.Error(t, err)
	assert.Equal(t, exitcode.ConfigError, exitcode.GetCode(err))

	// Build standalone plans covering single, dual-both (partial catalog), and unknown fallback.
	ctx := official.WithRegistry(
		authofficial.WithRegistry(t.Context(), authofficial.NewRegistryFrom([]authofficial.AuthHandler{
			{Name: "github", DefaultVersion: "latest"},
			{Name: "entra", DefaultVersion: "latest"},
		})),
		official.NewRegistryFrom([]official.Provider{
			{Name: "github", DefaultVersion: "latest"},
			{Name: "hcl", DefaultVersion: "latest"},
		}),
	)

	plans, err := PlanStandalonePlugins(ctx, []string{"hcl", "github", "custom-auth"}, "", "")
	require.NoError(t, err)
	require.Len(t, plans, 3)
	assert.Equal(t, StandaloneInstallSingle, plans[0].Mode)
	assert.Equal(t, StandaloneInstallDualBoth, plans[1].Mode)
	assert.Len(t, plans[1].DryRunDependencies(), 2)
	assert.Equal(t, StandaloneInstallUnknownFallback, plans[2].Mode)

	stubCat := &stubInstallCatalogFetcher{
		artifacts: map[string][]byte{
			"provider/hcl":             []byte("hcl-bin"),
			"provider/github":          []byte("github-prov-bin"),
			"auth-handler/custom-auth": []byte("custom-auth-bin"),
		},
	}
	fetcher := NewFetcher(FetcherConfig{
		CatalogFetcher: stubCat,
		Cache:          NewCache(t.TempDir()),
		Platform:       CurrentPlatform(),
		Logger:         logr.Discard(),
	})

	var notified []string
	var skipped []string
	installed, err := InstallStandalonePlans(ctx, plans, StandaloneInstallConfig{
		DefaultFetcher: fetcher,
		OnFetched: func(r FetchResult, _, _ string) {
			notified = append(notified, string(r.Kind)+"/"+r.Name)
		},
		OnSkippedCompanion: func(displayName string, skippedKind solution.PluginKind) {
			skipped = append(skipped, displayName+":"+string(skippedKind))
		},
	})
	require.NoError(t, err)
	defer ReleaseStandaloneFetchedPlugins(installed)

	require.Len(t, installed, 3)
	assert.Equal(t, []string{"provider/hcl", "provider/github", "auth-handler/custom-auth"}, notified)
	assert.Equal(t, []string{"github:auth-handler"}, skipped)

	// Unknown fallback with DisableThirdPartyAuthHandlers returns ConfigError.
	thirdPartyOffCtx := config.WithConfig(ctx, &config.Config{
		Settings: config.Settings{DisableThirdPartyAuthHandlers: true},
	})
	fallbackPlans, err := PlanStandalonePlugins(thirdPartyOffCtx, []string{"unknown-third-party"}, "", "")
	require.NoError(t, err)
	_, err = InstallStandalonePlans(thirdPartyOffCtx, fallbackPlans, StandaloneInstallConfig{
		DefaultFetcher: fetcher,
	})
	require.Error(t, err)
	assert.Equal(t, exitcode.ConfigError, exitcode.GetCode(err))
}

func TestPolicyCatalogFetcher_EnforcesKindPoliciesAndTypedNilSafety(t *testing.T) {
	t.Parallel()

	// Typed-nil *catalog.PluginFetcher must normalize to nil rather than panicking.
	var typedNil *catalog.PluginFetcher
	pfNil := NewPolicyCatalogFetcher(t.Context(), PolicyCatalogFetcherConfig{
		DefaultFetcher:           typedNil,
		ProviderFetcher:          typedNil,
		ExcludeOfficialProviders: true,
	})
	_, err := pfNil.ResolvePlugin(t.Context(), "exec", catalog.ArtifactKindProvider, "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "disableOfficialProviders")
	assert.Nil(t, pfNil.Catalogs())

	// Third-party auth-handler blocked while the official handler name is allowed.
	cfg := &config.Config{
		Settings: config.Settings{DisableThirdPartyAuthHandlers: true},
	}
	ctx := authofficial.WithRegistry(config.WithConfig(t.Context(), cfg), authofficial.NewRegistryFrom([]authofficial.AuthHandler{
		{Name: "okta", DefaultVersion: "latest"},
	}))
	stubCat := &stubInstallCatalogFetcher{
		artifacts: map[string][]byte{
			"auth-handler/okta":      []byte("okta-bin"),
			"auth-handler/rogue-idp": []byte("rogue-bin"),
			"provider/custom-prov":   []byte("prov-bin"),
		},
	}
	pf := NewPolicyCatalogFetcher(ctx, PolicyCatalogFetcherConfig{
		DefaultFetcher: stubCat,
	})

	info, err := pf.ResolvePlugin(ctx, "okta", catalog.ArtifactKindAuthHandler, "")
	require.NoError(t, err)
	assert.Equal(t, "1.0.0", info.Reference.Version.String())

	_, err = pf.ResolvePlugin(ctx, "rogue-idp", catalog.ArtifactKindAuthHandler, "")
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrExternalDisabled) || strings.Contains(err.Error(), "third-party auth handlers are disabled"))

	data, _, err := pf.FetchPlugin(ctx, "custom-prov", catalog.ArtifactKindProvider, "1.0.0", CurrentPlatform())
	require.NoError(t, err)
	assert.Equal(t, []byte("prov-bin"), data)

	dgst, err := pf.ResolveContentDigest(ctx, "custom-prov", catalog.ArtifactKindProvider, "1.0.0", CurrentPlatform(), "")
	require.NoError(t, err)
	assert.Equal(t, fmt.Sprintf("sha256:%x", sha256.Sum256([]byte("prov-bin"))), dgst.ContentDigest)
}

func TestBuildRemotePolicyCatalogFetchers(t *testing.T) {
	t.Run("nil config returns empty fetchers", func(t *testing.T) {
		got := BuildRemotePolicyCatalogFetchers(t.Context(), nil, nil, logr.Discard(), catalog.WithReadOnlyChain("testbin"))
		assert.Nil(t, got.DefaultRemote)
		assert.Nil(t, got.ProviderRemote)
		assert.Nil(t, got.CatalogFetcher)
	})

	t.Run("no remote catalogs and no policies returns empty fetchers", func(t *testing.T) {
		cfg := &config.Config{
			Settings: config.Settings{DisableOfficialCatalog: true},
		}
		got := BuildRemotePolicyCatalogFetchers(t.Context(), cfg, nil, logr.Logger{}, catalog.WithReadOnlyChain("testbin"))
		assert.Nil(t, got.DefaultRemote)
		assert.Nil(t, got.ProviderRemote)
		assert.Nil(t, got.CatalogFetcher)
	})

	t.Run("disableOfficialProviders with no custom catalogs builds policy fetcher failing providers", func(t *testing.T) {
		cfg := &config.Config{
			Settings: config.Settings{
				DisableOfficialCatalog:   true,
				DisableOfficialProviders: true,
			},
		}
		got := BuildRemotePolicyCatalogFetchers(t.Context(), cfg, nil, logr.Discard(), catalog.WithReadOnlyChain("testbin"))
		assert.Nil(t, got.DefaultRemote)
		assert.Nil(t, got.ProviderRemote)
		require.NotNil(t, got.CatalogFetcher)

		_, err := got.CatalogFetcher.ResolvePlugin(t.Context(), "exec", catalog.ArtifactKindProvider, "")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "disableOfficialProviders")
	})

	t.Run("disableOfficialProviders excludes official catalog from ProviderRemote while keeping DefaultRemote", func(t *testing.T) {
		cfg := &config.Config{
			Catalogs: []config.CatalogConfig{
				{
					Name: config.CatalogNameOfficial,
					Type: config.CatalogTypeOCI,
					URL:  "oci://ghcr.io/oakwood-commons/scafctl",
				},
				{
					Name: "custom",
					Type: config.CatalogTypeOCI,
					URL:  "oci://registry.example.com/team/plugins",
				},
			},
			Settings: config.Settings{
				DisableOfficialProviders: true,
			},
		}
		got := BuildRemotePolicyCatalogFetchers(t.Context(), cfg, nil, logr.Discard(), catalog.WithReadOnlyChain("testbin"))
		require.NotNil(t, got.DefaultRemote)
		require.NotNil(t, got.ProviderRemote)
		require.NotNil(t, got.CatalogFetcher)

		defaultCats := got.DefaultRemote.Catalogs()
		provCats := got.ProviderRemote.Catalogs()
		assert.Len(t, defaultCats, 2)
		assert.Len(t, provCats, 1)
		assert.Equal(t, "custom", provCats[0].Name())
	})

	t.Run("auth-handler policy binds supplied cfg even when ctx has no config", func(t *testing.T) {
		cfg := &config.Config{
			Catalogs: []config.CatalogConfig{
				{
					Name: "custom",
					Type: config.CatalogTypeOCI,
					URL:  "oci://registry.example.com/team/plugins",
				},
			},
			Settings: config.Settings{
				DisableOfficialCatalog:        true,
				DisableThirdPartyAuthHandlers: true,
			},
		}
		// Pass a plain context without config.WithConfig to verify cfg is bound into the policy wrapper.
		got := BuildRemotePolicyCatalogFetchers(t.Context(), cfg, nil, logr.Discard(), catalog.WithReadOnlyChain("testbin"))
		require.NotNil(t, got.DefaultRemote)
		assert.Nil(t, got.ProviderRemote)
		require.NotNil(t, got.CatalogFetcher)

		_, err := got.CatalogFetcher.ResolvePlugin(t.Context(), "rogue-idp", catalog.ArtifactKindAuthHandler, "")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "third-party auth handlers are disabled")
	})
}

func TestPlanOfficialPlugins(t *testing.T) {
	t.Parallel()

	plans, err := PlanOfficialPlugins(t.Context(), "", "")
	require.NoError(t, err)
	assert.Len(t, plans, len(official.DefaultProviders())+len(authofficial.DefaultAuthHandlers()),
		"default official set should plan all official providers + auth handlers")

	provPlans, err := PlanOfficialPlugins(t.Context(), "provider", ">=0.2.0")
	require.NoError(t, err)
	assert.Len(t, provPlans, len(official.DefaultProviders()))
	for _, p := range provPlans {
		assert.Equal(t, StandaloneInstallSingle, p.Mode)
		assert.Equal(t, solution.PluginKindProvider, p.Dependency.Kind)
		assert.Equal(t, ">=0.2.0", p.Dependency.Version)
	}

	authPlans, err := PlanOfficialPlugins(t.Context(), "auth-handler", "")
	require.NoError(t, err)
	assert.Len(t, authPlans, 4)
	for _, p := range authPlans {
		assert.Equal(t, StandaloneInstallSingle, p.Mode)
		assert.Equal(t, solution.PluginKindAuthHandler, p.Dependency.Kind)
	}

	// Custom embedder registries are honored.
	customCtx := official.WithRegistry(
		authofficial.WithRegistry(t.Context(), authofficial.NewRegistryFrom([]authofficial.AuthHandler{
			{Name: "custom-idp", DefaultVersion: "^2.0.0"},
		})),
		official.NewRegistryFrom([]official.Provider{
			{Name: "custom-prov", DefaultVersion: "^1.0.0"},
		}),
	)
	embedPlans, err := PlanOfficialPlugins(customCtx, "", "")
	require.NoError(t, err)
	require.Len(t, embedPlans, 2)
	assert.Equal(t, "custom-prov", embedPlans[0].Dependency.Name)
	assert.Equal(t, "custom-idp", embedPlans[1].Dependency.Name)

	// Validation and disablement errors.
	_, err = PlanOfficialPlugins(t.Context(), "invalid", "")
	require.Error(t, err)
	assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))

	_, err = PlanOfficialPlugins(t.Context(), "", "../bad")
	require.Error(t, err)
	assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))

	provOff := config.WithConfig(t.Context(), &config.Config{
		Settings: config.Settings{DisableOfficialProviders: true},
	})
	_, err = PlanOfficialPlugins(provOff, "provider", "")
	require.Error(t, err)
	assert.Equal(t, exitcode.ConfigError, exitcode.GetCode(err))

	// When only providers are disabled and kind == "", auth handlers are still planned.
	onlyAuth, err := PlanOfficialPlugins(provOff, "", "")
	require.NoError(t, err)
	assert.Len(t, onlyAuth, 4)

	bothOff := config.WithConfig(t.Context(), &config.Config{
		Settings: config.Settings{
			DisableOfficialProviders:    true,
			DisableOfficialAuthHandlers: true,
		},
	})
	_, err = PlanOfficialPlugins(bothOff, "", "")
	require.Error(t, err)
	assert.Equal(t, exitcode.ConfigError, exitcode.GetCode(err))
}

func TestInstallStandalonePlans_SkipsBuiltinProviders(t *testing.T) {
	t.Parallel()

	stubCat := &stubInstallCatalogFetcher{
		artifacts: map[string][]byte{
			"provider/hcl": []byte("hcl-bin"),
		},
	}
	fetcher := NewFetcher(FetcherConfig{
		CatalogFetcher: stubCat,
		Cache:          NewCache(t.TempDir()),
		Platform:       CurrentPlatform(),
		Logger:         logr.Discard(),
	})

	plans, err := PlanStandalonePlugins(t.Context(), []string{"hcl", "env", "metadata"}, "", "")
	require.NoError(t, err)

	installed, err := InstallStandalonePlans(t.Context(), plans, StandaloneInstallConfig{
		DefaultFetcher: fetcher,
		IfMissing:      true,
	})
	require.NoError(t, err)
	defer ReleaseStandaloneFetchedPlugins(installed)
	require.Len(t, installed, 1)
	assert.Equal(t, "hcl", installed[0].Result.Name)
}

func TestInstallSolutionPlugins_SkipsAliasedBuiltinAndKeepsIndexAlignment(t *testing.T) {
	t.Parallel()

	stubCat := &stubInstallCatalogFetcher{
		artifacts: map[string][]byte{
			"provider/hcl": []byte("hcl-bin"),
		},
	}
	fetcher := NewFetcher(FetcherConfig{
		CatalogFetcher: stubCat,
		Cache:          NewCache(t.TempDir()),
		Platform:       CurrentPlatform(),
		Logger:         logr.Discard(),
	})

	deps := []solution.PluginDependency{
		{Name: "env", Kind: solution.PluginKindProvider, Version: "latest"},
		{Name: "my-env", Kind: solution.PluginKindProvider, Source: &solution.PluginSource{Artifact: "env"}},
		{Name: "hcl", Kind: solution.PluginKindProvider, Version: "latest"},
	}

	installed, err := InstallSolutionPlugins(t.Context(), SolutionInstallConfig{
		Fetcher:      fetcher,
		Dependencies: deps,
		IfMissing:    true,
	})
	require.NoError(t, err)
	defer ReleaseStandaloneFetchedPlugins(installed)
	require.Len(t, installed, 1)
	assert.Equal(t, "hcl", installed[0].Result.Name)
	assert.NotNil(t, installed[0].Fetcher)
}
