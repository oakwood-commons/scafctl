// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package solutionprovider

import (
	"bytes"
	"context"
	"errors"
	"io"
	"sync/atomic"
	"testing"

	"github.com/Masterminds/semver/v3"
	"github.com/go-logr/logr"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/oakwood-commons/scafctl/pkg/action"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/catalog/catalogindex"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/dryrun"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/envprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/official"
	"github.com/oakwood-commons/scafctl/pkg/provider/schemahelper"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/oakwood-commons/scafctl/pkg/runmode"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResolveRuntimeProviderPolicy_PrecedenceAndErrors(t *testing.T) {
	t.Parallel()

	t.Run("returns nil when no restrictions are configured", func(t *testing.T) {
		t.Parallel()
		pol, err := ResolveRuntimeProviderPolicy(context.Background(), &config.Config{}, nil)
		require.NoError(t, err)
		assert.Nil(t, pol)
	})

	t.Run("fails closed on config file parse failure", func(t *testing.T) {
		t.Parallel()
		ctx := config.WithLoadError(context.Background(), errors.New("failed to parse config: yaml syntax error"))
		_, err := ResolveRuntimeProviderPolicy(ctx, &config.Config{}, nil)
		require.Error(t, err)
		assert.ErrorIs(t, err, ErrProviderPolicy)
		assert.Contains(t, err.Error(), "configuration failed to load")
	})

	t.Run("fails closed on providers validation error", func(t *testing.T) {
		t.Parallel()
		ctx := config.WithLoadError(context.Background(), errors.New("invalid config: providers: denied[0]: invalid provider name"))
		_, err := ResolveRuntimeProviderPolicy(ctx, &config.Config{}, nil)
		require.Error(t, err)
		assert.ErrorIs(t, err, ErrProviderPolicy)
	})

	t.Run("fails closed when signature load error coexists with invalid providers allowlist", func(t *testing.T) {
		t.Parallel()
		ctx := config.WithLoadError(context.Background(), errors.New("invalid config: plugins: signatures: mode: unknown signature mode \"bogus\""))
		appCfg := &config.Config{
			Providers: config.ProvidersPolicyConfig{
				Allowed: []string{"static", "INVALID!"},
			},
		}
		_, err := ResolveRuntimeProviderPolicy(ctx, appCfg, nil)
		require.Error(t, err)
		assert.ErrorIs(t, err, ErrProviderPolicy)
		assert.Contains(t, err.Error(), "invalid providers configuration")
	})

	t.Run("rejects solution-controlled alias masquerading as an allowed provider", func(t *testing.T) {
		t.Parallel()
		for _, allowedList := range [][]string{{"git"}, {"official/git"}} {
			appCfg := &config.Config{
				Catalogs: []config.CatalogConfig{
					{Name: "official", Type: config.CatalogTypeOCI, URL: "oci://ghcr.io/oakwood-commons"},
				},
				Providers: config.ProvidersPolicyConfig{
					Allowed: allowedList,
					PolicySources: config.ProvidersPolicySources{
						Allowed: "providers.allowed",
					},
				},
			}
			pol, err := ResolveRuntimeProviderPolicy(context.Background(), appCfg, official.NewRegistry())
			require.NoError(t, err)

			aliasedExec := solution.PluginDependency{
				Name: "git",
				Kind: solution.PluginKindProvider,
				Source: &solution.PluginSource{
					Registry: "ghcr.io/oakwood-commons",
					Artifact: "exec",
				},
			}
			err = pol.CheckPluginDependency(aliasedExec)
			require.Error(t, err)
			assert.ErrorIs(t, err, plugin.ErrPluginNotAllowed)

			cataloglessAliasedExec := solution.PluginDependency{
				Name: "git",
				Kind: solution.PluginKindProvider,
				Source: &solution.PluginSource{
					Registry: "unconfigured.example.com/org",
					Artifact: "exec",
				},
			}
			err = pol.CheckPluginDependency(cataloglessAliasedExec)
			require.Error(t, err)
			assert.ErrorIs(t, err, plugin.ErrPluginNotAllowed)

			err = pol.CheckFetchedPlugin(aliasedExec, plugin.FetchResult{
				Name:    "exec",
				Catalog: "official",
				Kind:    solution.PluginKindProvider,
			})
			require.Error(t, err)
			assert.ErrorIs(t, err, plugin.ErrPluginNotAllowed)
		}
	})

	t.Run("FilterOfficialRegistry preserves nil when unrestricted and empty registry when official providers are disabled", func(t *testing.T) {
		t.Parallel()
		var nilPolicy *RuntimeProviderPolicy
		assert.Nil(t, nilPolicy.FilterOfficialRegistry(nil))

		disabledCfg := &config.Config{
			Settings: config.Settings{DisableOfficialProviders: true},
			Providers: config.ProvidersPolicyConfig{
				Allowed: []string{"static"},
			},
		}
		pol, err := ResolveRuntimeProviderPolicy(context.Background(), disabledCfg, nil)
		require.NoError(t, err)
		filtered := pol.FilterOfficialRegistry(nil)
		require.NotNil(t, filtered)
		assert.Equal(t, 0, filtered.Len())
	})

	t.Run("denied always overrides allowed across builtin and plugin providers", func(t *testing.T) {
		t.Parallel()
		appCfg := &config.Config{
			Providers: config.ProvidersPolicyConfig{
				Allowed: []string{"http", "file", "exec", "official/*"},
				Denied:  []string{"exec", "file"},
				PolicySources: config.ProvidersPolicySources{
					Allowed: "SCAFCTL_PROVIDERS_ALLOWED",
					Denied:  "--deny-providers",
				},
			},
		}
		pol, err := ResolveRuntimeProviderPolicy(context.Background(), appCfg, official.NewRegistry())
		require.NoError(t, err)
		require.NotNil(t, pol)

		require.NoError(t, pol.CheckProvider("http", provider.SourceBuiltin))
		require.NoError(t, pol.CheckProvider("git", official.CatalogName))

		err = pol.CheckProvider("file", provider.SourceBuiltin)
		require.Error(t, err)
		assert.ErrorIs(t, err, ErrProviderPolicy)
		assert.ErrorIs(t, err, plugin.ErrPluginDenied)
		assert.Contains(t, err.Error(), `provider "file" is denied by provider policy (--deny-providers)`)

		err = pol.CheckProvider("exec", official.CatalogName)
		require.Error(t, err)
		assert.ErrorIs(t, err, plugin.ErrPluginDenied)
		assert.Contains(t, err.Error(), `--deny-providers`)

		err = pol.CheckProvider("cel", provider.SourceBuiltin)
		require.Error(t, err)
		assert.ErrorIs(t, err, plugin.ErrPluginNotAllowed)
		assert.Contains(t, err.Error(), `provider "cel" is not in the allowed provider list (SCAFCTL_PROVIDERS_ALLOWED)`)
	})

	t.Run("enforces allowExternal false and allowedCatalogs on plugin dependencies while ignoring auth handlers", func(t *testing.T) {
		t.Parallel()
		allowExt := false
		appCfg := &config.Config{
			Catalogs: []config.CatalogConfig{
				{Name: "official", Type: config.CatalogTypeOCI, URL: "oci://ghcr.io/oakwood-commons"},
				{Name: "internal", Type: config.CatalogTypeOCI, URL: "oci://registry.example.com/internal"},
			},
			Providers: config.ProvidersPolicyConfig{
				AllowExternal:   &allowExt,
				AllowedCatalogs: []string{"official"},
				PolicySources: config.ProvidersPolicySources{
					AllowExternal:   "providers.allowExternal in /etc/scafctl/config.yaml",
					AllowedCatalogs: "providers.allowedCatalogs in /etc/scafctl/config.yaml",
				},
			},
		}
		pol, err := ResolveRuntimeProviderPolicy(context.Background(), appCfg, official.NewRegistry())
		require.NoError(t, err)

		// Official provider allowed.
		require.NoError(t, pol.CheckPluginDependency(solution.PluginDependency{
			Name:    "git",
			Catalog: "official",
			Kind:    solution.PluginKindProvider,
		}))

		// Third-party provider blocked by allowExternal: false.
		err = pol.CheckPluginDependency(solution.PluginDependency{
			Name:    "internal/custom-prov",
			Kind:    solution.PluginKindProvider,
			Version: "^1.0.0",
		})
		require.Error(t, err)
		assert.ErrorIs(t, err, plugin.ErrExternalDisabled)
		assert.Contains(t, err.Error(), "providers.allowExternal in /etc/scafctl/config.yaml")

		// Auth-handler dependency is unaffected by provider policy.
		require.NoError(t, pol.CheckPluginDependency(solution.PluginDependency{
			Name:    "internal/custom-auth",
			Kind:    solution.PluginKindAuthHandler,
			Version: "^1.0.0",
		}))

		// When allowExternal is true, allowedCatalogs still blocks non-allowed catalogs.
		allowExtTrue := true
		appCfg.Providers.AllowExternal = &allowExtTrue
		polCats, err := ResolveRuntimeProviderPolicy(context.Background(), appCfg, official.NewRegistry())
		require.NoError(t, err)

		err = polCats.CheckPluginDependency(solution.PluginDependency{
			Name:    "custom-prov",
			Catalog: "internal",
			Kind:    solution.PluginKindProvider,
		})
		require.Error(t, err)
		assert.ErrorIs(t, err, plugin.ErrPluginNotAllowed)
		assert.Contains(t, err.Error(), `catalog "internal" is not in the allowed catalog list`)

		// Catalogless dep verified post-fetch via CheckFetchedPlugin.
		err = polCats.CheckFetchedPlugin(
			solution.PluginDependency{Name: "custom-prov", Kind: solution.PluginKindProvider},
			plugin.FetchResult{Name: "custom-prov", Catalog: "internal", Kind: solution.PluginKindProvider},
		)
		require.Error(t, err)
		assert.ErrorIs(t, err, plugin.ErrPluginNotAllowed)

		// Unqualified official provider name defers catalog-specific restrictions (denied: [official/*], allowedCatalogs: [internal])
		// until provenance is resolved so a permitted copy from "internal" can be selected.
		trustedMirrorPol, err := ResolveRuntimeProviderPolicy(context.Background(), &config.Config{
			Catalogs: []config.CatalogConfig{
				{Name: "official", Type: config.CatalogTypeOCI, URL: "oci://ghcr.io/oakwood-commons"},
				{Name: "internal", Type: config.CatalogTypeOCI, URL: "oci://registry.example.com/internal"},
			},
			Providers: config.ProvidersPolicyConfig{
				Denied:          []string{"official/*"},
				AllowedCatalogs: []string{"internal"},
				Allowed:         []string{"internal/git"},
			},
		}, official.NewRegistry())
		require.NoError(t, err)
		unresolvedGit := solution.PluginDependency{Name: "git", Kind: solution.PluginKindProvider}
		require.NoError(t, trustedMirrorPol.CheckPluginDependency(unresolvedGit))
		require.NoError(t, trustedMirrorPol.CheckProvider("git", ""))
		assert.True(t, trustedMirrorPol.FilterOfficialRegistry(official.NewRegistry()).Has("git"))
		require.NoError(t, trustedMirrorPol.CheckFetchedPlugin(
			unresolvedGit,
			plugin.FetchResult{Name: "git", Catalog: "internal", Kind: solution.PluginKindProvider},
		))
		require.ErrorIs(t, trustedMirrorPol.CheckFetchedPlugin(
			unresolvedGit,
			plugin.FetchResult{Name: "git", Catalog: "official", Kind: solution.PluginKindProvider},
		), plugin.ErrPluginDenied)
	})
}

func TestAttachRuntimeProviderChildPolicy_BlocksDisallowedNestedProviders(t *testing.T) {
	t.Parallel()

	childExecSol := &solution.Solution{
		Metadata: solution.Metadata{Name: "child-exec", Version: semver.MustParse("1.0.0")},
		Spec: solution.Spec{
			Workflow: &action.Workflow{
				Actions: map[string]*action.Action{
					"run-cmd": {
						Provider: "exec",
						Inputs: map[string]*spec.ValueRef{
							"command": {Literal: "echo blocked"},
						},
					},
				},
			},
		},
	}

	appCfg := &config.Config{
		Providers: config.ProvidersPolicyConfig{
			Denied: []string{"exec"},
			PolicySources: config.ProvidersPolicySources{
				Denied: "--deny-providers",
			},
		},
	}
	pol, err := ResolveRuntimeProviderPolicy(context.Background(), appCfg, official.NewRegistry())
	require.NoError(t, err)

	baseReg := provider.NewRegistry()
	solProv := New()
	require.NoError(t, baseReg.Register(solProv))

	loader := &mockLoader{
		solutions: map[string]*solution.Solution{
			"child.yaml": childExecSol,
		},
	}

	ctx := WithLoaderCtx(context.Background(), loader)
	ctx = WithProviderRegistry(ctx, pol.FilterRegistry(baseReg))
	ctx, release := AttachRuntimeProviderChildPolicy(ctx, pol, baseReg, official.NewRegistry(), nil)
	defer release()

	_, execErr := solProv.Execute(ctx, map[string]any{"source": "child.yaml"})
	require.Error(t, execErr)
	assert.Contains(t, execErr.Error(), `provider "exec" is denied by provider policy (--deny-providers)`)

	_, planErr := solProv.GenerateNestedPlan(ctx, map[string]any{"source": "child.yaml"}, dryrun.Options{Registry: pol.FilterRegistry(baseReg)})
	require.Error(t, planErr)
	assert.Contains(t, planErr.Error(), `provider "exec" is denied by provider policy (--deny-providers)`)
}

type stubChildProvider struct {
	desc   *provider.Descriptor
	source string
}

func (s *stubChildProvider) Descriptor() *provider.Descriptor { return s.desc }
func (s *stubChildProvider) ProviderSource() string           { return s.source }
func (s *stubChildProvider) Execute(_ context.Context, _ any) (*provider.Output, error) {
	return &provider.Output{Data: map[string]any{"ok": true}}, nil
}

func TestResolveChildProvidersWithPolicy_AllowsCachedExplicitChildDependencyInAPIMode(t *testing.T) {
	t.Parallel()

	customProv := &stubChildProvider{
		desc: &provider.Descriptor{
			Name:         "custom-ext",
			DisplayName:  "Custom Ext",
			Description:  "Custom external provider",
			Category:     "custom",
			APIVersion:   "v1",
			Version:      semver.MustParse("1.2.0"),
			Capabilities: []provider.Capability{provider.CapabilityAction},
			Schema:       schemahelper.ObjectSchema(nil, nil),
			OutputSchemas: map[provider.Capability]*jsonschema.Schema{
				provider.CapabilityAction: {
					Type: "object",
					Properties: map[string]*jsonschema.Schema{
						"success": {Type: "boolean"},
					},
				},
			},
		},
	}

	comp := provider.NewCompositeRegistry()
	require.NoError(t, comp.RegisterExternal(
		customProv,
		provider.WithCatalogName("internal"),
		provider.WithRegistrationVersion(semver.MustParse("1.2.0")),
	))

	apiCfg := &config.Config{
		Catalogs: []config.CatalogConfig{
			{Name: "internal", Type: config.CatalogTypeOCI, URL: "oci://registry.example.com/internal"},
		},
	}
	apiCfg.APIServer.Plugins.AllowExternal = false

	baseCtx := config.WithConfig(runmode.WithMode(context.Background(), runmode.API), apiCfg)
	ctx, release := AttachAPIChildRuntimePolicy(baseCtx, APIChildPolicyOptions{
		Config:            apiCfg,
		CompositeRegistry: comp,
	})
	if release != nil {
		defer release()
	}

	cachedChildSol := &solution.Solution{
		Metadata: solution.Metadata{Name: "cached-child", Version: semver.MustParse("1.0.0")},
		Bundle: solution.Bundle{
			Plugins: []solution.PluginDependency{
				{
					Name:    "custom-ext",
					Kind:    solution.PluginKindProvider,
					Version: "^1.0.0",
				},
			},
		},
		Spec: solution.Spec{
			Workflow: &action.Workflow{
				Actions: map[string]*action.Action{
					"step": {Provider: "custom-ext"},
				},
			},
		},
	}

	uncachedChildSol := &solution.Solution{
		Metadata: solution.Metadata{Name: "uncached-child", Version: semver.MustParse("1.0.0")},
		Bundle: solution.Bundle{
			Plugins: []solution.PluginDependency{
				{
					Name:    "missing-ext",
					Catalog: "internal",
					Kind:    solution.PluginKindProvider,
					Version: "^1.0.0",
				},
			},
		},
		Spec: solution.Spec{
			Workflow: &action.Workflow{
				Actions: map[string]*action.Action{
					"step": {Provider: "missing-ext"},
				},
			},
		},
	}

	solProv := New()
	baseReg := provider.NewRegistry()

	relCached, resolvedReg, err := solProv.resolveChildProvidersWithPolicy(ctx, cachedChildSol, baseReg)
	require.NoError(t, err)
	if relCached != nil {
		defer relCached()
	}
	assert.True(t, resolvedReg.Has("custom-ext"), "cached explicit child provider must be resolved into child registry")

	_, _, uncachedErr := solProv.resolveChildProvidersWithPolicy(ctx, uncachedChildSol, baseReg)
	require.Error(t, uncachedErr)
	assert.ErrorIs(t, uncachedErr, plugin.ErrExternalDisabled)
}

func TestRuntimeProviderPolicy_CatalogMismatchAliasedChildAndInheritedPinConflict(t *testing.T) {
	t.Parallel()

	mkChildDesc := func(name, ver string) *provider.Descriptor {
		return &provider.Descriptor{
			Name:         name,
			DisplayName:  name,
			Description:  "test provider",
			Category:     "custom",
			APIVersion:   "v1",
			Version:      semver.MustParse(ver),
			Capabilities: []provider.Capability{provider.CapabilityAction},
			Schema:       schemahelper.ObjectSchema(nil, nil),
			OutputSchemas: map[provider.Capability]*jsonschema.Schema{
				provider.CapabilityAction: {
					Type: "object",
					Properties: map[string]*jsonschema.Schema{
						"success": {Type: "boolean"},
					},
				},
			},
		}
	}

	t.Run("CheckFetchedPlugin rejects declared vs resolved catalog mismatch", func(t *testing.T) {
		t.Parallel()
		pol, err := ResolveRuntimeProviderPolicy(context.Background(), &config.Config{
			Catalogs: []config.CatalogConfig{
				{Name: "trusted", Type: config.CatalogTypeOCI, URL: "oci://registry.example.com/trusted"},
				{Name: "untrusted", Type: config.CatalogTypeOCI, URL: "oci://registry.example.com/untrusted"},
			},
			Providers: config.ProvidersPolicyConfig{
				Denied: []string{"untrusted/*"},
			},
		}, official.NewRegistry())
		require.NoError(t, err)

		mismatchErr := pol.CheckFetchedPlugin(
			solution.PluginDependency{Name: "custom-prov", Catalog: "trusted", Kind: solution.PluginKindProvider, Version: "1.0.0"},
			plugin.FetchResult{Name: "custom-prov", Catalog: "untrusted", Kind: solution.PluginKindProvider, Version: "1.0.0"},
		)
		require.Error(t, mismatchErr)
		assert.ErrorIs(t, mismatchErr, plugin.ErrPluginDenied)
	})

	t.Run("replaces inherited v1 provider when child explicitly pins v2 and authorizes aliased artifact", func(t *testing.T) {
		t.Parallel()
		gitV1 := &stubChildProvider{desc: mkChildDesc("git", "1.0.0"), source: official.CatalogName}
		gitV2 := &stubChildProvider{desc: mkChildDesc("git", "2.0.0"), source: official.CatalogName}

		baseReg := provider.NewRegistry(provider.WithAllowOverwrite(true))
		require.NoError(t, baseReg.Register(gitV1))

		comp := provider.NewCompositeRegistry()
		require.NoError(t, comp.RegisterExternal(
			gitV2,
			provider.WithCatalogName(official.CatalogName),
			provider.WithRegistrationVersion(semver.MustParse("2.0.0")),
		))

		pol, err := ResolveRuntimeProviderPolicy(context.Background(), &config.Config{
			Providers: config.ProvidersPolicyConfig{
				Allowed: []string{"solution", "git"},
			},
		}, official.NewRegistry())
		require.NoError(t, err)

		ctx := WithChildRuntimePolicy(context.Background(), &ChildRuntimePolicy{
			CompositeRegistry: comp,
		})
		ctx, release := AttachRuntimeProviderChildPolicy(ctx, pol, baseReg, official.NewRegistry(), nil)
		defer release()

		solProv := New()

		// 1. Unaliased explicit pin git@2.0.0 replaces inherited git@1.0.0 in resolved child registry.
		pinnedSol := &solution.Solution{
			Metadata: solution.Metadata{Name: "child-v2", Version: semver.MustParse("1.0.0")},
			Bundle: solution.Bundle{
				Plugins: []solution.PluginDependency{
					{Name: "git", Kind: solution.PluginKindProvider, Version: "2.0.0"},
				},
			},
			Spec: solution.Spec{
				Workflow: &action.Workflow{
					Actions: map[string]*action.Action{"step": {Provider: "git"}},
				},
			},
		}
		rel, resolvedReg, resolveErr := solProv.resolveChildProvidersWithPolicy(ctx, pinnedSol, baseReg)
		require.NoError(t, resolveErr)
		if rel != nil {
			defer rel()
		}
		resolvedGit, ok := resolvedReg.Get("git")
		require.True(t, ok)
		assert.Equal(t, "2.0.0", resolvedGit.Descriptor().Version.String())

		// 2. Aliased child provider (repo -> git@2.0.0) passes FilterAndWrap under allowed: [solution, git].
		aliasedSol := &solution.Solution{
			Metadata: solution.Metadata{Name: "child-alias", Version: semver.MustParse("1.0.0")},
			Bundle: solution.Bundle{
				Plugins: []solution.PluginDependency{
					{
						Name:    "repo",
						Kind:    solution.PluginKindProvider,
						Version: "2.0.0",
						Source:  &solution.PluginSource{Artifact: "git"},
					},
				},
			},
			Spec: solution.Spec{
				Workflow: &action.Workflow{
					Actions: map[string]*action.Action{"step": {Provider: "repo"}},
				},
			},
		}
		relAlias, aliasReg, aliasErr := solProv.resolveChildProvidersWithPolicy(ctx, aliasedSol, baseReg)
		require.NoError(t, aliasErr)
		if relAlias != nil {
			defer relAlias()
		}
		resolvedRepo, ok := aliasReg.Get("repo")
		require.True(t, ok)
		assert.Equal(t, "2.0.0", resolvedRepo.Descriptor().Version.String())

		// 3. Denying the alias name ("repo") blocks the aliased child provider.
		denyAliasPol, err := ResolveRuntimeProviderPolicy(context.Background(), &config.Config{
			Providers: config.ProvidersPolicyConfig{
				Allowed: []string{"solution", "git"},
				Denied:  []string{"repo"},
			},
		}, official.NewRegistry())
		require.NoError(t, err)
		denyCtx := WithChildRuntimePolicy(context.Background(), &ChildRuntimePolicy{CompositeRegistry: comp})
		denyCtx, denyRel := AttachRuntimeProviderChildPolicy(denyCtx, denyAliasPol, baseReg, official.NewRegistry(), nil)
		defer denyRel()
		_, _, denyErr := solProv.resolveChildProvidersWithPolicy(denyCtx, aliasedSol, baseReg)
		require.Error(t, denyErr)
		assert.ErrorIs(t, denyErr, plugin.ErrPluginDenied)

		// 4. Inherited alias repo -> git@2.0.0 is replaced when child redeclares repo -> github@1.0.0.
		githubV1 := &stubChildProvider{desc: mkChildDesc("github", "1.0.0"), source: official.CatalogName}
		require.NoError(t, comp.RegisterExternal(
			githubV1,
			provider.WithCatalogName(official.CatalogName),
			provider.WithRegistrationVersion(semver.MustParse("1.0.0")),
		))
		redeclaredPol, err := ResolveRuntimeProviderPolicy(context.Background(), &config.Config{
			Providers: config.ProvidersPolicyConfig{
				Allowed: []string{"solution", "git", "github"},
			},
		}, official.NewRegistry())
		require.NoError(t, err)
		redeclaredCtx := WithChildRuntimePolicy(context.Background(), &ChildRuntimePolicy{CompositeRegistry: comp})
		redeclaredCtx, redeclaredRel := AttachRuntimeProviderChildPolicy(redeclaredCtx, redeclaredPol, aliasReg, official.NewRegistry(), nil)
		defer redeclaredRel()
		redeclaredSol := &solution.Solution{
			Metadata: solution.Metadata{Name: "grandchild-redeclared-alias", Version: semver.MustParse("1.0.0")},
			Bundle: solution.Bundle{
				Plugins: []solution.PluginDependency{
					{
						Name:    "repo",
						Kind:    solution.PluginKindProvider,
						Version: "1.0.0",
						Source:  &solution.PluginSource{Artifact: "github"},
					},
				},
			},
			Spec: solution.Spec{
				Workflow: &action.Workflow{
					Actions: map[string]*action.Action{"step": {Provider: "repo"}},
				},
			},
		}
		relRedec, redecReg, redecErr := solProv.resolveChildProvidersWithPolicy(redeclaredCtx, redeclaredSol, aliasReg)
		require.NoError(t, redecErr)
		if relRedec != nil {
			defer relRedec()
		}
		redecProv, ok := redecReg.Get("repo")
		require.True(t, ok)
		assert.Equal(t, "1.0.0", redecProv.Descriptor().Version.String())
		if ap, hasArt := redecProv.(interface{ ProviderArtifactName() string }); assert.True(t, hasArt) {
			assert.Equal(t, "github", ap.ProviderArtifactName())
		}
	})

	t.Run("preserves local catalog provenance and enforces API sandbox on aliased env and directory providers", func(t *testing.T) {
		t.Parallel()
		localPol, err := ResolveRuntimeProviderPolicy(context.Background(), &config.Config{
			Providers: config.ProvidersPolicyConfig{
				AllowedCatalogs: []string{"local"},
				Allowed:         []string{"local/*"},
			},
		}, official.NewRegistry())
		require.NoError(t, err)
		require.NoError(t, localPol.CheckProvider("custom-local", "local"))
		localInst := &stubChildProvider{desc: mkChildDesc("custom-local", "1.0.0"), source: "local"}
		require.NoError(t, localPol.CheckProviderInstance(localInst))

		// Aliases created by executeCheckedChildDeps enforce API sandboxing on both Execute and ExecuteStream.
		pCache := plugin.NewCache(t.TempDir())
		fetcher := plugin.NewFetcher(plugin.FetcherConfig{
			Cache:  pCache,
			Logger: logr.Discard(),
		})
		poolReg := provider.NewRegistry(provider.WithAllowOverwrite(true))
		require.NoError(t, poolReg.Register(envprovider.New()))
		childPool := plugin.NewPool(context.Background(), fetcher, poolReg, logr.Discard(),
			plugin.WithSanitizeEnv(true),
		)
		defer childPool.Shutdown()
		relSeed, seedErr := childPool.EnsureAndAcquire(context.Background(), []solution.PluginDependency{
			{Name: "env", Kind: solution.PluginKindProvider, Version: "1.0.0"},
		})
		require.NoError(t, seedErr)
		defer relSeed.Release()

		apiCfg := &config.Config{}
		apiCfg.APIServer.Plugins.AllowExternal = true
		apiCtx := config.WithConfig(runmode.WithMode(context.Background(), runmode.API), apiCfg)
		apiCtx, apiRel := AttachAPIChildRuntimePolicy(apiCtx, APIChildPolicyOptions{
			Config:           apiCfg,
			ProviderRegistry: poolReg,
		})
		if apiRel != nil {
			defer apiRel()
		}
		apiCtx = WithPluginPoolCtx(apiCtx, childPool)

		aliasedEnvSol := &solution.Solution{
			Metadata: solution.Metadata{Name: "child-aliased-env", Version: semver.MustParse("1.0.0")},
			Bundle: solution.Bundle{
				Plugins: []solution.PluginDependency{
					{
						Name:    "hostenv",
						Kind:    solution.PluginKindProvider,
						Version: "1.0.0",
						Source:  &solution.PluginSource{Artifact: "env"},
					},
				},
			},
			Spec: solution.Spec{
				Workflow: &action.Workflow{
					Actions: map[string]*action.Action{"step": {Provider: "hostenv"}},
				},
			},
		}

		solProv := New()
		workReg := provider.NewRegistry(provider.WithAllowOverwrite(true))
		relExec, execErr := solProv.executeCheckedChildDeps(
			apiCtx,
			aliasedEnvSol,
			aliasedEnvSol.Bundle.Plugins,
			nil,
			workReg,
			ChildRuntimePolicyFromContext(apiCtx),
		)
		require.NoError(t, execErr)
		defer relExec()

		rawAliased, ok := workReg.Get("hostenv")
		require.True(t, ok)
		wrapped, wrapErr := ChildRuntimePolicyFromContext(apiCtx).FilterAndWrap(rawAliased)
		require.NoError(t, wrapErr)

		_, runErr := wrapped.Execute(apiCtx, map[string]any{"operation": "get", "name": "AWS_SECRET_ACCESS_KEY"})
		require.Error(t, runErr)
		assert.Contains(t, runErr.Error(), "not permitted in API server mode")

		streamable, isStream := wrapped.(interface {
			ExecuteStream(context.Context, any, io.Writer, io.Writer) (*provider.Output, error)
		})
		require.True(t, isStream)
		var outBuf, errBuf bytes.Buffer
		_, streamErr := streamable.ExecuteStream(apiCtx, map[string]any{"operation": "get", "name": "AWS_SECRET_ACCESS_KEY"}, &outBuf, &errBuf)
		require.Error(t, streamErr)
		assert.Contains(t, streamErr.Error(), "not permitted in API server mode")
	})
}

func BenchmarkRuntimeProviderPolicy_CheckProvider(b *testing.B) {
	appCfg := &config.Config{
		Providers: config.ProvidersPolicyConfig{
			Allowed: []string{"http", "file", "cel", "parameter", "validation", "official/git"},
			Denied:  []string{"exec"},
		},
	}
	pol, err := ResolveRuntimeProviderPolicy(context.Background(), appCfg, official.NewRegistry())
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_ = pol.CheckProvider("http", provider.SourceBuiltin)
		_ = pol.CheckProvider("exec", official.CatalogName)
	}
}

func TestExecuteCheckedChildDeps_NonPooledAttachesFetchedCheckBeforeCatalogSelection(t *testing.T) {
	t.Parallel()

	appCfg := &config.Config{
		Catalogs: []config.CatalogConfig{
			{Name: "untrusted", Type: config.CatalogTypeOCI, URL: "oci://untrusted.example.com/plugins"},
			{Name: "trusted", Type: config.CatalogTypeOCI, URL: "oci://trusted.example.com/plugins"},
		},
		Providers: config.ProvidersPolicyConfig{
			Denied: []string{"untrusted/*"},
			PolicySources: config.ProvidersPolicySources{
				Denied: "providers.denied",
			},
		},
	}
	idx := catalogindex.FromConfig(appCfg)
	untrustedID, ok := idx.IdentityForAlias("untrusted")
	require.True(t, ok)
	trustedID, ok := idx.IdentityForAlias("trusted")
	require.True(t, ok)

	catFetcher, err := catalog.BuildPluginFetcher(appCfg, nil, logr.Discard())
	require.NoError(t, err)
	cache := plugin.NewCache(t.TempDir())
	cacheKey := plugin.PluginCacheKey("child-prov", solution.PluginKindProvider)
	_, err = cache.Put(cacheKey, "1.0.0", plugin.CurrentPlatform(), []byte("untrusted-bin"), plugin.WithRegistryHash(untrustedID.RegistryHash()))
	require.NoError(t, err)
	_, err = cache.Put(cacheKey, "1.0.0", plugin.CurrentPlatform(), []byte("trusted-bin"), plugin.WithRegistryHash(trustedID.RegistryHash()))
	require.NoError(t, err)

	fetcher := plugin.NewFetcher(plugin.FetcherConfig{
		CatalogFetcher: catFetcher,
		Cache:          cache,
		Logger:         logr.Discard(),
	})

	var preSelectChecked atomic.Bool
	childPolicy := &ChildRuntimePolicy{
		FallbackFetcher: fetcher,
		CheckFetched: func(dep solution.PluginDependency, res plugin.FetchResult) error {
			if res.Path == "" {
				preSelectChecked.Store(true)
			}
			if dep.Catalog == "untrusted" || res.Catalog == "untrusted" {
				return plugin.ErrPluginDenied
			}
			return nil
		},
	}
	ctx := WithChildRuntimePolicy(catalogindex.WithIndex(config.WithConfig(context.Background(), appCfg), idx), childPolicy)

	solProv := New()
	childSol := &solution.Solution{
		Metadata: solution.Metadata{Name: "child", Version: semver.MustParse("1.0.0")},
		Bundle: solution.Bundle{
			Plugins: []solution.PluginDependency{{Name: "child-prov", Kind: solution.PluginKindProvider, Version: "1.0.0"}},
		},
	}
	_, execErr := solProv.executeCheckedChildDeps(
		ctx,
		childSol,
		childSol.Bundle.Plugins,
		nil,
		provider.NewRegistry(),
		childPolicy,
	)
	require.Error(t, execErr)
	assert.NotErrorIs(t, execErr, plugin.ErrPluginDenied)
	assert.Contains(t, execErr.Error(), "registering child solution providers")
	assert.True(t, preSelectChecked.Load(), "CheckFetched must be invoked during non-pooled catalog candidate selection")
}

func TestRuntimeProviderPolicy_BuiltinAliasDenialAndChildLegacyConstraint(t *testing.T) {
	t.Parallel()

	// Aliasing a built-in provider to a denied local name is blocked.
	appCfg := &config.Config{
		Providers: config.ProvidersPolicyConfig{
			Denied: []string{"blocked-env"},
		},
	}
	pol, err := ResolveRuntimeProviderPolicy(config.WithConfig(context.Background(), appCfg), appCfg, official.NewRegistry())
	require.NoError(t, err)
	denyErr := pol.CheckPluginDependency(solution.PluginDependency{
		Name:   "blocked-env",
		Kind:   solution.PluginKindProvider,
		Source: &solution.PluginSource{Artifact: "env"},
	})
	require.ErrorIs(t, denyErr, plugin.ErrPluginDenied)

	// Child solutions with legacy built-in version constraints (e.g. env ^0.2.0) and
	// aliased unsourced built-ins resolve cleanly from the base registry without plugin fetches.
	baseReg := provider.NewRegistry()
	require.NoError(t, baseReg.Register(envprovider.New()))

	childSol := &solution.Solution{
		Metadata: solution.Metadata{Name: "child", Version: semver.MustParse("1.0.0")},
		Bundle: solution.Bundle{
			Plugins: []solution.PluginDependency{
				{Name: "env", Kind: solution.PluginKindProvider, Version: "^0.2.0"},
				{Name: "custom-env", Kind: solution.PluginKindProvider, Source: &solution.PluginSource{Artifact: "env"}, Version: "^0.2.0"},
			},
		},
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"r1": {
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{
							{Provider: "env"},
							{Provider: "custom-env"},
						},
					},
				},
			},
		},
	}

	childPolicy := &ChildRuntimePolicy{
		FallbackRegistry: baseReg,
		PoolRegistry:     baseReg,
		CheckProvider:    pol.CheckProvider,
		CheckDependency: func(dep solution.PluginDependency, _ bool) error {
			return pol.CheckPluginDependency(dep)
		},
	}
	ctx := WithChildRuntimePolicy(context.Background(), childPolicy)
	release, workReg, err := New().resolveChildProvidersWithPolicy(ctx, childSol, baseReg)
	require.NoError(t, err)
	defer release()
	assert.True(t, workReg.Has("env"))
	assert.True(t, workReg.Has("custom-env"))

	// Explicitly external dependency on a built-in name must unregister the
	// host built-in from workReg rather than silently running the host built-in.
	externalEnvChild := &solution.Solution{
		Metadata: solution.Metadata{Name: "child-ext-env", Version: semver.MustParse("1.0.0")},
		Bundle: solution.Bundle{
			Plugins: []solution.PluginDependency{
				{
					Name:    "env",
					Kind:    solution.PluginKindProvider,
					Version: "2.0.0",
					Source:  &solution.PluginSource{Built: true},
				},
			},
		},
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"r1": {
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{{Provider: "env"}},
					},
				},
			},
		},
	}
	extPolicy := &ChildRuntimePolicy{
		FallbackRegistry: baseReg,
	}
	extCtx := WithChildRuntimePolicy(context.Background(), extPolicy)
	_, _, extErr := New().resolveChildProvidersWithPolicy(extCtx, externalEnvChild, baseReg)
	require.Error(t, extErr)
	assert.Contains(t, extErr.Error(), "could not be resolved")
}
