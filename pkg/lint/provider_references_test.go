// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package lint

import (
	"context"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/action"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/official"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/spec"
	"github.com/oakwood-commons/scafctl/pkg/state"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// solutionReferencingProvider builds a minimal solution whose single resolver
// references the given provider in its resolve phase.
func solutionReferencingProvider(providerName string, plugins ...solution.PluginDependency) *solution.Solution {
	return &solution.Solution{
		Spec: solution.Spec{
			Resolvers: map[string]*resolver.Resolver{
				"data": {
					Name:        "data",
					Description: "data",
					Resolve: &resolver.ResolvePhase{
						With: []resolver.ProviderSource{{Provider: providerName}},
					},
				},
			},
		},
		Bundle: solution.Bundle{Plugins: plugins},
	}
}

func findingLocations(findings []*Finding) []string {
	locs := make([]string, 0, len(findings))
	for _, f := range findings {
		locs = append(locs, f.Location)
	}
	return locs
}

func TestSolution_MissingProvider(t *testing.T) {
	t.Parallel()

	registered := provider.NewRegistry()
	require.NoError(t, registered.Register(newFakeProvider("terraform", nil)))

	tests := []struct {
		name     string
		sol      *solution.Solution
		registry providerLookup
		opts     []Option
		want     []string
	}{
		{
			name: "undeclared non-official provider is reported at its step",
			sol:  solutionReferencingProvider("terraform"),
			want: []string{"resolvers.data.resolve.with[0]"},
		},
		{
			name: "undeclared official provider is clean by default",
			sol:  solutionReferencingProvider("exec"),
		},
		{
			name: "official provider is reported when no provider is official",
			sol:  solutionReferencingProvider("exec"),
			opts: []Option{WithOfficial(official.None())},
			want: []string{"resolvers.data.resolve.with[0]"},
		},
		{
			name: "zero official view is the default list",
			sol:  solutionReferencingProvider("exec"),
			opts: []Option{WithOfficial(official.View{})},
		},
		{
			name: "embedder official provider is clean",
			sol:  solutionReferencingProvider("mycli-audit"),
			opts: []Option{WithOfficial(official.NewView(official.NewRegistryFrom([]official.Provider{
				{Name: "mycli-audit", DefaultVersion: "^0.1.0"},
			}), nil))},
		},
		{
			name: "embedder official provider from context is clean",
			sol:  solutionReferencingProvider("mycli-audit"),
			opts: []Option{WithOfficialFromContext(official.WithView(context.Background(),
				official.NewView(official.NewRegistryFrom([]official.Provider{
					{Name: "mycli-audit", DefaultVersion: "^0.1.0"},
				}), nil)))},
		},
		{
			name: "provider declared in bundle.plugins is clean",
			sol: solutionReferencingProvider("terraform", solution.PluginDependency{
				Name: "terraform", Kind: solution.PluginKindProvider, Version: "^1.0.0",
				Source: &solution.PluginSource{Registry: "ghcr.io/corp"},
			}),
		},
		{
			name: "non-official provider declared without a source resolves through the chain and is clean",
			sol: solutionReferencingProvider("terraform", solution.PluginDependency{
				Name: "terraform", Kind: solution.PluginKindProvider, Version: "^1.0.0",
			}),
		},
		{
			name: "auth handler entry does not declare a provider",
			sol: solutionReferencingProvider("terraform", solution.PluginDependency{
				Name: "terraform", Kind: solution.PluginKindAuthHandler, Version: "^1.0.0",
			}),
			want: []string{"resolvers.data.resolve.with[0]"},
		},
		{
			name:     "provider present in the registry is clean",
			sol:      solutionReferencingProvider("terraform"),
			registry: registered,
		},
		{
			name: "every phase and action reference is reported separately",
			sol: &solution.Solution{
				Spec: solution.Spec{
					Resolvers: map[string]*resolver.Resolver{
						"data": {
							Name:        "data",
							Description: "data",
							Resolve:     &resolver.ResolvePhase{With: []resolver.ProviderSource{{Provider: "cel"}}},
							Transform:   &resolver.TransformPhase{With: []resolver.ProviderTransform{{Provider: "pulumi"}}},
							Validate:    &resolver.ValidatePhase{With: []resolver.ProviderValidation{{Provider: "terraform"}}},
						},
					},
					Workflow: &action.Workflow{
						Actions: map[string]*action.Action{
							"apply": {Description: "apply", Provider: "terraform"},
						},
					},
				},
			},
			registry: celOnlyRegistry(t),
			want: []string{
				"resolvers.data.transform.with[0]",
				"resolvers.data.validate.with[0]",
				"workflow.actions.apply",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			reg := tt.registry
			if reg == nil {
				reg = provider.NewRegistry()
			}
			result := Solution(tt.sol, "test.yaml", reg, tt.opts...)

			findings := filterFindingsByRule(result, "missing-provider")
			assert.ElementsMatch(t, tt.want, findingLocations(findings))
			for _, f := range findings {
				assert.Equal(t, SeverityError, f.Severity)
				assert.Contains(t, f.Message, "not declared in bundle.plugins")
				assert.Contains(t, f.Suggestion, "source.registry is optional")
				assert.Contains(t, f.Suggestion, "bundle:\n  plugins:\n    - name: ")
				assert.Contains(t, f.Suggestion, `version: "latest"`)
			}
		})
	}
}

func celOnlyRegistry(t *testing.T) *provider.Registry {
	t.Helper()
	reg := provider.NewRegistry()
	require.NoError(t, reg.Register(newFakeProvider("cel", nil)))
	return reg
}

func TestSolution_MissingProviderStrict(t *testing.T) {
	t.Parallel()

	registered := provider.NewRegistry()
	require.NoError(t, registered.Register(newFakeProvider("exec", nil)))

	disabledCtx := config.WithConfig(
		official.WithRegistry(context.Background(), official.NewRegistry()),
		&config.Config{Settings: config.Settings{DisableOfficialCatalog: true}},
	)

	tests := []struct {
		name           string
		sol            *solution.Solution
		registry       providerLookup
		opts           []Option
		wantMessage    string
		wantSuggestion string
	}{
		{
			name:           "undeclared official provider is reported",
			sol:            solutionReferencingProvider("exec"),
			opts:           []Option{WithStrict(true)},
			wantMessage:    "strict mode: official provider 'exec' must be declared in bundle.plugins",
			wantSuggestion: "    - name: exec\n      kind: provider\n      version: \"latest\"\n",
		},
		{
			name: "undeclared official provider is clean without strict",
			sol:  solutionReferencingProvider("exec"),
			opts: []Option{WithStrict(false)},
		},
		{
			name: "declared official provider is clean",
			sol: solutionReferencingProvider("exec", solution.PluginDependency{
				Name: "exec", Kind: solution.PluginKindProvider, Version: "^1.0.0",
			}),
			opts: []Option{WithStrict(true)},
		},
		{
			name:     "builtin provider is clean",
			sol:      solutionReferencingProvider("exec"),
			registry: registered,
			opts:     []Option{WithStrict(true)},
		},
		{
			name:        "non-official provider keeps the default message",
			sol:         solutionReferencingProvider("terraform"),
			opts:        []Option{WithStrict(true)},
			wantMessage: "provider 'terraform' is not built in, not an official provider, and not declared in bundle.plugins",
		},
		{
			name: "embedder official provider is reported",
			sol:  solutionReferencingProvider("mycli-audit"),
			opts: []Option{WithStrict(true), WithOfficial(official.NewView(official.NewRegistryFrom([]official.Provider{
				{Name: "mycli-audit", DefaultVersion: "^0.1.0"},
			}), nil))},
			wantMessage:    "strict mode: official provider 'mycli-audit' must be declared in bundle.plugins",
			wantSuggestion: "version: \"^0.1.0\"",
		},
		{
			name: "disabled official catalog in context config is ignored without strict",
			sol:  solutionReferencingProvider("exec"),
			opts: []Option{WithOfficialFromContext(disabledCtx)},
		},
		{
			name:        "disabled official catalog in context config gives the strict finding under strict",
			sol:         solutionReferencingProvider("exec"),
			opts:        []Option{WithOfficialFromContext(disabledCtx), WithStrict(true)},
			wantMessage: "strict mode: official provider 'exec' must be declared in bundle.plugins",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			reg := tt.registry
			if reg == nil {
				reg = provider.NewRegistry()
			}
			result := Solution(tt.sol, "test.yaml", reg, tt.opts...)

			findings := filterFindingsByRule(result, "missing-provider")
			if tt.wantMessage == "" {
				assert.Empty(t, findings)
				return
			}
			require.Len(t, findings, 1)
			assert.Equal(t, SeverityError, findings[0].Severity)
			assert.Equal(t, "resolvers.data.resolve.with[0]", findings[0].Location)
			assert.Equal(t, tt.wantMessage, findings[0].Message)
			assert.Contains(t, findings[0].Suggestion, tt.wantSuggestion)
		})
	}
}

// TestSolution_MissingProviderIgnoresMachineSettings pins that the machine
// settings never change missing-provider findings: the same solution lints
// the same on every machine. None() is the control row proving the rule
// would report the reference if the official list were lost.
func TestSolution_MissingProviderIgnoresMachineSettings(t *testing.T) {
	t.Parallel()

	settings := map[string]config.Settings{
		"no settings":              {},
		"disableOfficialProviders": {DisableOfficialProviders: true},
		"disableOfficialCatalog":   {DisableOfficialCatalog: true},
		"both disabled":            {DisableOfficialProviders: true, DisableOfficialCatalog: true},
	}
	embedder := official.NewRegistryFrom([]official.Provider{{Name: "mycli-audit"}})

	type source struct {
		name     string
		provider string
		opts     func(cfg *config.Config) []Option
	}
	sources := []source{
		{
			name: "config only on ctx", provider: "exec",
			opts: func(cfg *config.Config) []Option {
				return []Option{WithOfficialFromContext(config.WithConfig(context.Background(), cfg))}
			},
		},
		{
			name: "embedder registry on ctx", provider: "mycli-audit",
			opts: func(cfg *config.Config) []Option {
				ctx := official.WithRegistry(config.WithConfig(context.Background(), cfg), embedder)
				return []Option{WithOfficialFromContext(ctx)}
			},
		},
		{
			name: "embedder view on ctx", provider: "mycli-audit",
			opts: func(cfg *config.Config) []Option {
				return []Option{WithOfficialFromContext(official.WithView(context.Background(), official.NewView(embedder, cfg)))}
			},
		},
		{
			name: "explicit view with settings", provider: "exec",
			opts: func(cfg *config.Config) []Option {
				return []Option{WithOfficial(official.NewView(nil, cfg))}
			},
		},
	}

	for settingName, s := range settings {
		cfg := &config.Config{Settings: s}
		for _, src := range sources {
			t.Run(settingName+"/"+src.name, func(t *testing.T) {
				t.Parallel()
				sol := solutionReferencingProvider(src.provider)

				result := Solution(sol, "test.yaml", provider.NewRegistry(), src.opts(cfg)...)
				assert.Empty(t, filterFindingsByRule(result, "missing-provider"))

				strict := Solution(sol, "test.yaml", provider.NewRegistry(), append(src.opts(cfg), WithStrict(true))...)
				findings := filterFindingsByRule(strict, "missing-provider")
				require.Len(t, findings, 1)
				assert.Equal(t, "strict mode: official provider '"+src.provider+"' must be declared in bundle.plugins", findings[0].Message)
			})
		}
	}

	t.Run("control: no official providers", func(t *testing.T) {
		t.Parallel()
		result := Solution(solutionReferencingProvider("exec"), "test.yaml", provider.NewRegistry(), WithOfficial(official.None()))
		findings := filterFindingsByRule(result, "missing-provider")
		require.Len(t, findings, 1)
		assert.Contains(t, findings[0].Message, "not an official provider")
	})
}

func TestLintBundlePlugins(t *testing.T) {
	t.Parallel()

	providerEntry := func(name string, src *solution.PluginSource) solution.PluginDependency {
		return solution.PluginDependency{Name: name, Kind: solution.PluginKindProvider, Version: "^1.0.0", Source: src}
	}

	tests := []struct {
		name        string
		plugins     []solution.PluginDependency
		wantBuiltin []string
	}{
		{
			name: "entries with and without a source are clean",
			plugins: []solution.PluginDependency{
				providerEntry("terraform", nil),
				providerEntry("exec", nil),
				providerEntry("pulumi", &solution.PluginSource{Registry: "ghcr.io/corp"}),
				providerEntry("local-thing", &solution.PluginSource{Built: true}),
			},
		},
		{
			name:        "builtin entry warns at its index",
			plugins:     []solution.PluginDependency{providerEntry("terraform", nil), providerEntry("cel", nil)},
			wantBuiltin: []string{"bundle.plugins[1]"},
		},
		{
			name: "auth handler entry is ignored",
			plugins: []solution.PluginDependency{
				{Name: "cel", Kind: solution.PluginKindAuthHandler, Version: "^1.0.0"},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			sol := &solution.Solution{Bundle: solution.Bundle{Plugins: tt.plugins}}
			result := &Result{Findings: make([]*Finding, 0)}

			lintBundlePlugins(context.Background(), sol, result)

			assert.ElementsMatch(t, tt.wantBuiltin, findingLocations(result.Findings))
			for _, f := range result.Findings {
				assert.Equal(t, "builtin-in-bundle-plugins", f.RuleName)
			}
		})
	}
}

// TestSolution_MissingProviderCallsAndState pins that provider references in
// spec.calls and state are classified, since walk.Walk does not visit them and
// they are real runtime dependencies.
func TestSolution_MissingProviderCallsAndState(t *testing.T) {
	t.Parallel()

	// seedResolvers keeps the solution non-empty so the full lint pass (which
	// owns the provider-reference checks) runs; static is a builtin provider.
	seedResolvers := func() map[string]*resolver.Resolver {
		return map[string]*resolver.Resolver{
			"seed": {
				Resolve: &resolver.ResolvePhase{With: []resolver.ProviderSource{{
					Provider: "static",
					Inputs:   map[string]*spec.ValueRef{"value": {Literal: "x"}},
				}}},
			},
		}
	}
	// The seed resolver needs a registry that knows static as a builtin; the
	// CLI passes builtin.DefaultRegistry.
	seedRegistry := func(t *testing.T) *provider.Registry {
		t.Helper()
		reg := provider.NewRegistry()
		require.NoError(t, reg.Register(newFakeProvider("static", nil)))
		return reg
	}
	callsSol := func(providerName string) *solution.Solution {
		return &solution.Solution{Spec: solution.Spec{
			Resolvers: seedResolvers(),
			Calls:     map[string]*spec.Call{"get": {Provider: providerName}},
		}}
	}
	stateSol := func(cfg *state.Config) *solution.Solution {
		return &solution.Solution{Spec: solution.Spec{Resolvers: seedResolvers()}, State: cfg}
	}

	t.Run("official call provider is clean without strict", func(t *testing.T) {
		t.Parallel()
		result := Solution(callsSol("exec"), "test.yaml", seedRegistry(t))
		assert.Empty(t, filterFindingsByRule(result, "missing-provider"))
	})

	t.Run("official call provider requires declaration under strict", func(t *testing.T) {
		t.Parallel()
		result := Solution(callsSol("exec"), "test.yaml", seedRegistry(t), WithStrict(true))
		findings := filterFindingsByRule(result, "missing-provider")
		require.Len(t, findings, 1)
		assert.Equal(t, SeverityError, findings[0].Severity)
		assert.Equal(t, "calls.get.provider", findings[0].Location)
		assert.Contains(t, findings[0].Message, "official provider 'exec'")
	})

	t.Run("unknown call provider is an error, not an advisory", func(t *testing.T) {
		t.Parallel()
		result := Solution(callsSol("does-not-exist"), "test.yaml", seedRegistry(t))
		findings := filterFindingsByRule(result, "missing-provider")
		require.Len(t, findings, 1)
		assert.Equal(t, SeverityError, findings[0].Severity)
		assert.Equal(t, "calls.get.provider", findings[0].Location)
	})

	t.Run("official state load provider requires declaration under strict", func(t *testing.T) {
		t.Parallel()
		sol := stateSol(&state.Config{Load: &state.LoadConfig{Provider: "exec"}})
		result := Solution(sol, "test.yaml", seedRegistry(t), WithStrict(true))
		findings := filterFindingsByRule(result, "missing-provider")
		require.Len(t, findings, 1)
		assert.Equal(t, "state.load.provider", findings[0].Location)
	})

	t.Run("official state save provider requires declaration under strict", func(t *testing.T) {
		t.Parallel()
		sol := stateSol(&state.Config{Save: []state.SaveTarget{{Provider: "exec"}}})
		result := Solution(sol, "test.yaml", seedRegistry(t), WithStrict(true))
		findings := filterFindingsByRule(result, "missing-provider")
		require.Len(t, findings, 1)
		assert.Equal(t, "state.save[0].provider", findings[0].Location)
	})

	t.Run("unknown state provider is left to the state rules", func(t *testing.T) {
		t.Parallel()
		sol := stateSol(&state.Config{Load: &state.LoadConfig{Provider: "does-not-exist"}})
		result := Solution(sol, "test.yaml", seedRegistry(t))
		assert.Empty(t, filterFindingsByRule(result, "missing-provider"))
		assert.NotEmpty(t, filterFindingsByRule(result, "invalid-state-load-provider"))
	})
}
