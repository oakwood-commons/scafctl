// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package providerdeps

import (
	"context"
	"errors"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/official"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func isHostProvided(name string) bool { return name == "cel" || name == "static" }

// view builds an official view of reg with the given machine settings.
func view(reg *official.Registry, providersDisabled, catalogDisabled bool) official.View {
	return official.NewView(reg, &config.Config{Settings: config.Settings{
		DisableOfficialProviders: providersDisabled,
		DisableOfficialCatalog:   catalogDisabled,
	}})
}

// effective runs Effective with the test host providers and off.
func effective(sol *solution.Solution, off official.View, opts ...Option) ([]Dep, error) {
	return Effective(sol, append([]Option{WithHostProvided(isHostProvided), WithOfficial(off)}, opts...)...)
}

// solWith builds a solution whose resolvers reference refs and whose
// bundle.plugins holds plugins.
func solWith(refs []string, plugins ...solution.PluginDependency) *solution.Solution {
	sol := &solution.Solution{}
	if len(refs) > 0 {
		sol.Spec.Resolvers = make(map[string]*resolver.Resolver, len(refs))
		for _, ref := range refs {
			sol.Spec.Resolvers["r-"+ref] = &resolver.Resolver{
				Name: "r-" + ref,
				Resolve: &resolver.ResolvePhase{
					With: []resolver.ProviderSource{{Provider: ref}},
				},
			}
		}
	}
	sol.Bundle.Plugins = plugins
	return sol
}

func providerDep(name, version string, src *solution.PluginSource) solution.PluginDependency {
	return solution.PluginDependency{Name: name, Kind: solution.PluginKindProvider, Version: version, Source: src}
}

// chainDep is a declared non-official short name with no source,
// which resolves through the catalog chain.
func chainDep(name string) solution.PluginDependency {
	return providerDep(name, "latest", nil)
}

func implicit(name, version string) Dep {
	return Dep{
		PluginDependency: solution.PluginDependency{
			Name: name, Kind: solution.PluginKindProvider, Version: version, Catalog: official.CatalogName,
		},
		Implicit: true,
	}
}

func TestEffective(t *testing.T) {
	t.Parallel()

	reg := official.NewRegistry()
	corp := &solution.PluginSource{Registry: "ghcr.io/corp"}
	built := &solution.PluginSource{Built: true}

	tests := []struct {
		name              string
		sol               *solution.Solution
		reg               *official.Registry
		disabled          bool
		providersDisabled bool
		opts              []Option
		want              []Dep
		wantErr           []error
	}{
		{
			name: "builtin reference needs no entry",
			sol:  solWith([]string{"cel"}),
			reg:  reg,
		},
		{
			name: "declared builtin is dropped",
			sol:  solWith([]string{"cel"}, providerDep("cel", "1.0.0", nil)),
			reg:  reg,
		},
		{
			name: "explicitly sourced builtin keeps external registry declaration",
			sol:  solWith([]string{"cel"}, providerDep("cel", "^1.0.0", corp)),
			reg:  reg,
			want: []Dep{{PluginDependency: providerDep("cel", "^1.0.0", corp)}},
		},
		{
			name: "explicitly built builtin keeps local build declaration",
			sol:  solWith([]string{"cel"}, providerDep("cel", "latest", built)),
			reg:  reg,
			want: []Dep{{PluginDependency: providerDep("cel", "latest", built)}},
		},
		{
			name: "undeclared official short name is implicit",
			sol:  solWith([]string{"github"}),
			reg:  reg,
			want: []Dep{implicit("github", "latest")},
		},
		{
			name: "declared official short name keeps constraint and binds official",
			sol:  solWith([]string{"github"}, providerDep("github", "^1.2.0", nil)),
			reg:  reg,
			want: []Dep{{PluginDependency: solution.PluginDependency{
				Name: "github", Kind: solution.PluginKindProvider, Version: "^1.2.0", Catalog: official.CatalogName,
			}}},
		},
		{
			name: "source.registry passes through unbound",
			sol:  solWith([]string{"aws"}, providerDep("aws", "^1.0.0", corp)),
			reg:  reg,
			want: []Dep{{PluginDependency: providerDep("aws", "^1.0.0", corp)}},
		},
		{
			name: "source.built passes through unbound",
			sol:  solWith([]string{"mine"}, providerDep("mine", "latest", built)),
			reg:  reg,
			want: []Dep{{PluginDependency: providerDep("mine", "latest", built)}},
		},
		{
			name: "sourced official name uses the declared source",
			sol:  solWith([]string{"github"}, providerDep("github", "^2.0.0", corp)),
			reg:  reg,
			want: []Dep{{PluginDependency: providerDep("github", "^2.0.0", corp)}},
		},
		{
			name: "declared non-official short name resolves through the chain",
			sol:  solWith([]string{"aws"}, providerDep("aws", "^1.0.0", nil)),
			reg:  reg,
			want: []Dep{{PluginDependency: providerDep("aws", "^1.0.0", nil)}},
		},
		{
			name:    "undeclared non-official reference is undeclared",
			sol:     solWith([]string{"aws"}),
			reg:     reg,
			wantErr: []error{ErrUndeclaredProvider},
		},
		{
			name: "unreferenced declared entry is still returned",
			sol:  solWith(nil, providerDep("hcl", "latest", nil)),
			reg:  reg,
			want: []Dep{{PluginDependency: solution.PluginDependency{
				Name: "hcl", Kind: solution.PluginKindProvider, Version: "latest", Catalog: official.CatalogName,
			}}},
		},
		{
			name: "declared entries come first then implicit sorted",
			sol:  solWith([]string{"kubeconfig", "hcl", "aws"}, providerDep("aws", "^1.0.0", corp)),
			reg:  reg,
			want: []Dep{
				{PluginDependency: providerDep("aws", "^1.0.0", corp)},
				implicit("hcl", "latest"),
				implicit("kubeconfig", "latest"),
			},
		},
		{
			name: "auth handler entries are ignored",
			sol: solWith([]string{"github"}, solution.PluginDependency{
				Name: "github", Kind: solution.PluginKindAuthHandler, Version: "latest",
			}),
			reg:  reg,
			want: []Dep{implicit("github", "latest")},
		},
		{
			name: "nil registry is the default list",
			sol:  solWith([]string{"github"}),
			reg:  nil,
			want: []Dep{implicit("github", "latest")},
		},
		{
			name: "empty registry makes declared short names chain deps",
			sol:  solWith([]string{"github"}, providerDep("github", "latest", nil)),
			reg:  official.NewRegistryFrom(nil),
			want: []Dep{{PluginDependency: providerDep("github", "latest", nil)}},
		},
		{
			name:    "empty registry makes short names undeclared",
			sol:     solWith([]string{"github"}),
			reg:     official.NewRegistryFrom(nil),
			wantErr: []error{ErrUndeclaredProvider},
		},
		{
			name:    "strict rejects undeclared official",
			sol:     solWith([]string{"github"}),
			reg:     reg,
			opts:    []Option{WithStrict(true)},
			wantErr: []error{ErrUndeclaredProvider},
		},
		{
			name: "strict allows declared official short name",
			sol:  solWith([]string{"github"}, providerDep("github", "^1.0.0", nil)),
			reg:  reg,
			opts: []Option{WithStrict(true)},
			want: []Dep{{PluginDependency: solution.PluginDependency{
				Name: "github", Kind: solution.PluginKindProvider, Version: "^1.0.0", Catalog: official.CatalogName,
			}}},
		},
		{
			name:     "disabled official catalog rejects implicit",
			sol:      solWith([]string{"github"}),
			reg:      reg,
			disabled: true,
			wantErr:  []error{ErrOfficialCatalogDisabled},
		},
		{
			name:     "disabled official catalog resolves a declared short name through the chain",
			sol:      solWith([]string{"github"}, providerDep("github", "latest", nil)),
			reg:      reg,
			disabled: true,
			want:     []Dep{{PluginDependency: providerDep("github", "latest", nil)}},
		},
		{
			name:     "disabled official catalog keeps sourced deps",
			sol:      solWith([]string{"github"}, providerDep("github", "latest", corp)),
			reg:      reg,
			disabled: true,
			want:     []Dep{{PluginDependency: providerDep("github", "latest", corp)}},
		},
		{
			name:              "disabled official providers reject implicit",
			sol:               solWith([]string{"github"}),
			reg:               reg,
			providersDisabled: true,
			wantErr:           []error{ErrUndeclaredProvider},
		},
		{
			name:              "disabled official providers resolve a declared short name through the chain",
			sol:               solWith([]string{"github"}, providerDep("github", "^1.0.0", nil)),
			reg:               reg,
			providersDisabled: true,
			want:              []Dep{{PluginDependency: providerDep("github", "^1.0.0", nil)}},
		},
		{
			name:              "disabled official providers outrank a disabled catalog",
			sol:               solWith([]string{"github"}),
			reg:               reg,
			providersDisabled: true,
			disabled:          true,
			wantErr:           []error{ErrUndeclaredProvider},
		},
		{
			name: "invalid source is reported",
			sol: solWith([]string{"aws"}, providerDep("aws", "latest", &solution.PluginSource{
				Registry: "ghcr.io/corp", Built: true,
			})),
			reg:     reg,
			wantErr: []error{solution.ErrInvalidPluginSource},
		},
		{
			name: "multiple failures are joined and valid deps returned",
			sol: solWith([]string{"aws", "github", "gcp", "cosign"},
				chainDep("gcp"),
				providerDep("cosign", "latest", nil)),
			reg:      reg,
			disabled: true,
			want: []Dep{
				{PluginDependency: chainDep("gcp")},
				{PluginDependency: providerDep("cosign", "latest", nil)},
			},
			wantErr: []error{ErrUndeclaredProvider, ErrOfficialCatalogDisabled},
		},
		{
			name: "nil solution",
			sol:  nil,
			reg:  reg,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := effective(tt.sol, view(tt.reg, tt.providersDisabled, tt.disabled), tt.opts...)
			if len(tt.wantErr) == 0 {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
				for _, want := range tt.wantErr {
					assert.ErrorIs(t, err, want)
				}
			}
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestEffective_ErrorDetails(t *testing.T) {
	t.Parallel()

	reg := official.NewView(official.NewRegistry(), nil)

	t.Run("undeclared lists names and strict subset", func(t *testing.T) {
		t.Parallel()
		_, err := effective(solWith([]string{"aws", "github"}), reg, WithStrict(true))
		var undeclared *UndeclaredProviderError
		require.ErrorAs(t, err, &undeclared)
		assert.Equal(t, []string{"aws", "github"}, undeclared.Providers)
		assert.Equal(t, []string{"github"}, undeclared.Official)
		assert.EqualError(t, err,
			"providers [aws] are not built in, not official, and not declared in bundle.plugins; "+
				"strict mode: official providers [github] must be declared in bundle.plugins")
	})

	t.Run("undeclared message without strict subset", func(t *testing.T) {
		t.Parallel()
		_, err := effective(solWith([]string{"aws"}), reg)
		assert.EqualError(t, err,
			"providers [aws] are not built in, not official, and not declared in bundle.plugins")
	})

	t.Run("undeclared message with only strict subset", func(t *testing.T) {
		t.Parallel()
		_, err := effective(solWith([]string{"github"}), reg, WithStrict(true))
		assert.EqualError(t, err,
			"strict mode: official providers [github] must be declared in bundle.plugins")
	})

	t.Run("undeclared message with disabled official providers", func(t *testing.T) {
		t.Parallel()
		embedder := official.NewRegistryFrom([]official.Provider{
			{Name: "github", DefaultVersion: "^1.0.0"},
		})
		_, err := effective(solWith([]string{"aws", "github"}), view(embedder, true, false), WithStrict(true))
		var undeclared *UndeclaredProviderError
		require.ErrorAs(t, err, &undeclared)
		assert.Equal(t, []string{"aws", "github"}, undeclared.Providers)
		assert.Empty(t, undeclared.Official, "disabled official providers outrank strict")
		assert.Equal(t, []string{"github"}, undeclared.OfficialDisabled)
		assert.Equal(t, "^1.0.0", undeclared.Suggested[1].Version)
		assert.EqualError(t, err,
			"providers [aws] are not built in, not official, and not declared in bundle.plugins; "+
				"official providers [github] must be declared in bundle.plugins: "+
				"official providers are disabled (settings.disableOfficialProviders)")
	})

	t.Run("undeclared suggests a paste-ready snippet", func(t *testing.T) {
		t.Parallel()
		embedder := official.NewRegistryFrom([]official.Provider{
			{Name: "github", DefaultVersion: "^1.0.0"},
		})
		_, err := effective(solWith([]string{"aws", "github"}), official.NewView(embedder, nil), WithStrict(true))
		var undeclared *UndeclaredProviderError
		require.ErrorAs(t, err, &undeclared)
		assert.Equal(t, []solution.PluginDependency{
			{Name: "aws", Kind: solution.PluginKindProvider, Version: "latest"},
			{Name: "github", Kind: solution.PluginKindProvider, Version: "^1.0.0"},
		}, undeclared.Suggested)
		assert.Equal(t, "bundle:\n  plugins:\n"+
			"    - name: aws\n      kind: provider\n      version: \"latest\"\n"+
			"    - name: github\n      kind: provider\n      version: \"^1.0.0\"\n",
			undeclared.Snippet())
	})

	t.Run("empty snippet", func(t *testing.T) {
		t.Parallel()
		assert.Empty(t, (&UndeclaredProviderError{}).Snippet())
		assert.Empty(t, PluginsSnippet(nil))
	})

	t.Run("disabled lists names", func(t *testing.T) {
		t.Parallel()
		_, err := effective(solWith([]string{"github", "hcl"}, providerDep("hcl", "latest", nil)),
			view(official.NewRegistry(), false, true))
		var disabled *OfficialCatalogDisabledError
		require.ErrorAs(t, err, &disabled)
		assert.Equal(t, []string{"github"}, disabled.Providers, "declared hcl resolves through the chain")
		assert.Contains(t, err.Error(), "disableOfficialCatalog")
	})

	t.Run("sentinels are distinct", func(t *testing.T) {
		t.Parallel()
		assert.NotErrorIs(t, &UndeclaredProviderError{}, ErrOfficialCatalogDisabled)
		assert.False(t, errors.Is(&OfficialCatalogDisabledError{}, ErrUndeclaredProvider))
	})
}

func TestEffective_EmbedderRegistry(t *testing.T) {
	t.Parallel()

	// An embedder (e.g. a "mycli" binary) extends the official set with its
	// own first-party providers: one pins a default version, the other leaves
	// DefaultVersion empty and falls back to latest.
	providers := append(official.DefaultProviders(),
		official.Provider{Name: "mycli-audit", DefaultVersion: "^0.1.0"},
		official.Provider{Name: "mycli-deploy"},
	)
	reg := official.NewRegistryFrom(providers)

	got, err := effective(solWith([]string{"mycli-deploy", "mycli-audit", "github"}), official.NewView(reg, nil))
	require.NoError(t, err)
	assert.Equal(t, []Dep{
		implicit("github", "latest"),
		implicit("mycli-audit", "^0.1.0"),
		implicit("mycli-deploy", provider.VersionLatest),
	}, got)
}

func TestEffective_NoOptions(t *testing.T) {
	t.Parallel()

	t.Run("no builtin predicate treats nothing as built in", func(t *testing.T) {
		t.Parallel()
		got, err := Effective(solWith([]string{"github"}), WithOfficial(official.NewView(official.NewRegistry(), nil)))
		require.NoError(t, err)
		assert.Equal(t, []Dep{implicit("github", "latest")}, got)
	})

	t.Run("no official view makes every external provider undeclared", func(t *testing.T) {
		t.Parallel()
		_, err := Effective(solWith([]string{"github"}))
		assert.ErrorIs(t, err, ErrUndeclaredProvider)
	})
}

func TestEffective_DoesNotMutateSolution(t *testing.T) {
	t.Parallel()
	declared := providerDep("github", "^1.0.0", nil)
	sol := solWith([]string{"github", "hcl"}, declared)

	got, err := effective(sol, official.NewView(official.NewRegistry(), nil))
	require.NoError(t, err)
	require.Len(t, got, 2)
	assert.Equal(t, official.CatalogName, got[0].Catalog)
	assert.Empty(t, sol.Bundle.Plugins[0].Catalog)
	assert.Equal(t, []solution.PluginDependency{declared}, sol.Bundle.Plugins)
}

func TestBundlePlugins(t *testing.T) {
	t.Parallel()

	authHandler := solution.PluginDependency{Name: "env", Kind: solution.PluginKindAuthHandler, Version: "latest"}
	host := providerDep("cel", "latest", nil)
	declared := providerDep("github", "^1.0.0", nil)
	aws := chainDep("aws")
	sol := solWith([]string{"github", "hcl", "aws", "cel"}, aws, authHandler, host, declared)

	deps, err := effective(sol, official.NewView(official.NewRegistry(), nil))
	require.NoError(t, err)

	got := BundlePlugins(sol, deps)
	boundGithub := declared
	boundGithub.Catalog = official.CatalogName
	assert.Equal(t, []solution.PluginDependency{
		aws,
		authHandler,
		boundGithub,
		implicit("hcl", "latest").PluginDependency,
	}, got, "declaration order kept, auth handler unchanged, host dropped, official short name bound, implicit last")
	assert.Empty(t, sol.Bundle.Plugins[3].Catalog, "the solution is not mutated")

	assert.Nil(t, BundlePlugins(nil, deps))
}

func TestClassifier_Classify(t *testing.T) {
	t.Parallel()
	reg := official.NewRegistry()
	sol := solWith(nil, providerDep("hcl", "latest", nil), providerDep("aws", "latest", nil),
		solution.PluginDependency{Name: "cosign", Kind: solution.PluginKindAuthHandler, Version: "latest"})

	tests := []struct {
		name         string
		off          official.View
		lookup       string
		strict       bool
		want         Kind
		wantOfficial string
	}{
		{name: "host", off: official.NewView(reg, nil), lookup: "cel", want: KindHost},
		{name: "host outranks strict", off: official.NewView(reg, nil), lookup: "cel", strict: true, want: KindHost},
		{name: "declared official", off: official.NewView(reg, nil), lookup: "hcl", strict: true, want: KindDeclared, wantOfficial: "hcl"},
		{name: "declared official with providers disabled", off: view(reg, true, true), lookup: "hcl", want: KindDeclared, wantOfficial: "hcl"},
		{name: "declared non-official", off: official.NewView(reg, nil), lookup: "aws", want: KindDeclared},
		{name: "auth handler entry is not a provider declaration", off: official.NewView(reg, nil), lookup: "cosign", want: KindImplicit, wantOfficial: "cosign"},
		{name: "no official names makes names unknown", off: official.None(), lookup: "github", want: KindUnknown},
		{name: "zero view is the default list", off: official.View{}, lookup: "github", want: KindImplicit, wantOfficial: "github"},
		{name: "non-official is unknown", off: official.NewView(reg, nil), lookup: "gcp", want: KindUnknown},
		{name: "non-official under strict is unknown", off: official.NewView(reg, nil), lookup: "gcp", strict: true, want: KindUnknown},
		{name: "official is implicit", off: official.NewView(reg, nil), lookup: "github", want: KindImplicit, wantOfficial: "github"},
		{name: "official under strict", off: official.NewView(reg, nil), lookup: "github", strict: true, want: KindStrictUndeclared, wantOfficial: "github"},
		{name: "official with catalog disabled", off: view(reg, false, true), lookup: "github", want: KindCatalogDisabled, wantOfficial: "github"},
		{name: "strict outranks catalog disabled", off: view(reg, false, true), lookup: "github", strict: true, want: KindStrictUndeclared, wantOfficial: "github"},
		{name: "official with providers disabled", off: view(reg, true, false), lookup: "github", want: KindProvidersDisabled, wantOfficial: "github"},
		{name: "providers disabled outranks strict", off: view(reg, true, false), lookup: "github", strict: true, want: KindProvidersDisabled, wantOfficial: "github"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c := NewClassifier(sol, WithHostProvided(isHostProvided), WithOfficial(tt.off), WithStrict(tt.strict))
			got := c.Classify(tt.lookup)
			assert.Equal(t, tt.lookup, got.Name)
			assert.Equal(t, tt.want, got.Kind)
			assert.Equal(t, tt.wantOfficial, got.Official.Name)
		})
	}

	t.Run("nil solution declares nothing", func(t *testing.T) {
		t.Parallel()
		c := NewClassifier(nil, WithOfficial(official.NewView(reg, nil)))
		assert.Equal(t, KindImplicit, c.Classify("hcl").Kind)
	})
}

func TestClass_Suggestion(t *testing.T) {
	t.Parallel()
	assert.Equal(t,
		solution.PluginDependency{Name: "aws", Kind: solution.PluginKindProvider, Version: provider.VersionLatest},
		Class{Name: "aws", Kind: KindUnknown}.Suggestion())
	assert.Equal(t,
		solution.PluginDependency{Name: "github", Kind: solution.PluginKindProvider, Version: "^1.0.0"},
		Class{Name: "github", Kind: KindStrictUndeclared, Official: official.Provider{Name: "github", DefaultVersion: "^1.0.0"}}.Suggestion())
}

func TestEffective_ViewFromContext(t *testing.T) {
	t.Parallel()
	reg := official.NewRegistryFrom([]official.Provider{{Name: "github", DefaultVersion: "^1.0.0"}})
	withSettings := func(ctx context.Context, s config.Settings) context.Context {
		return config.WithConfig(ctx, &config.Config{Settings: s})
	}

	t.Run("no registry on ctx uses the default list", func(t *testing.T) {
		t.Parallel()
		got, err := effective(solWith([]string{"github"}), official.ViewFromContext(context.Background()))
		require.NoError(t, err)
		assert.Equal(t, []Dep{implicit("github", "latest")}, got)
	})

	t.Run("official providers disabled classifies as disabled, not unknown", func(t *testing.T) {
		t.Parallel()
		ctx := withSettings(context.Background(), config.Settings{DisableOfficialProviders: true})
		_, err := effective(solWith([]string{"github"}), official.ViewFromContext(ctx))
		var undeclared *UndeclaredProviderError
		require.ErrorAs(t, err, &undeclared)
		assert.Equal(t, []string{"github"}, undeclared.OfficialDisabled)
	})

	t.Run("registry on ctx is used", func(t *testing.T) {
		t.Parallel()
		ctx := official.WithRegistry(context.Background(), reg)
		got, err := effective(solWith([]string{"github"}), official.ViewFromContext(ctx))
		require.NoError(t, err)
		assert.Equal(t, []Dep{implicit("github", "^1.0.0")}, got)
	})

	t.Run("registry and config on ctx", func(t *testing.T) {
		t.Parallel()
		ctx := official.WithRegistry(withSettings(context.Background(), config.Settings{DisableOfficialCatalog: true}), reg)
		_, err := effective(solWith([]string{"github"}), official.ViewFromContext(ctx))
		assert.ErrorIs(t, err, ErrOfficialCatalogDisabled)
		assert.ErrorIs(t, err, official.ErrCatalogDisabled)
	})
}

func TestCatalogNameMatchesConfig(t *testing.T) {
	t.Parallel()
	assert.Equal(t, config.CatalogNameOfficial, official.CatalogName)
}
