// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package executionregistry

import (
	"context"
	"testing"

	"github.com/Masterminds/semver/v3"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeProvider is a minimal Provider that satisfies both the builtin registry's
// descriptor validation (Name, APIVersion, Version, Description, one Capability,
// and an OutputSchema for it) and the external tier's requirement (non-nil
// Version). The tag lets a test assert exactly which registered instance a
// lookup returned.
type fakeProvider struct {
	name    string
	version string
	tag     string
}

func (f *fakeProvider) Descriptor() *provider.Descriptor {
	return &provider.Descriptor{
		Name:         f.name,
		APIVersion:   "v1",
		Version:      semver.MustParse(f.version),
		Description:  "fake provider for executionregistry tests",
		Capabilities: []provider.Capability{provider.CapabilityFrom},
		OutputSchemas: map[provider.Capability]*jsonschema.Schema{
			provider.CapabilityFrom: {
				Type:       "object",
				Properties: map[string]*jsonschema.Schema{"result": {Type: "string"}},
			},
		},
	}
}

func (f *fakeProvider) Execute(_ context.Context, _ any) (*provider.Output, error) {
	return &provider.Output{Data: f.tag}, nil
}

// tagOf runs the provider and returns its tag, so tests can identify which
// concrete instance a Get returned without reaching into unexported state.
func tagOf(t *testing.T, p provider.Provider) string {
	t.Helper()
	out, err := p.Execute(context.Background(), nil)
	require.NoError(t, err)
	tag, ok := out.Data.(string)
	require.True(t, ok, "fake provider must return a string tag")
	return tag
}

func providerDep(name, catalog, version string) solution.PluginDependency { //nolint:unparam // test helper uses constant catalog for clarity
	return solution.PluginDependency{
		Name:    name,
		Kind:    solution.PluginKindProvider,
		Catalog: catalog,
		Version: version,
	}
}

// namesOf extracts provider names from a List() result so tests can assert on
// identity without depending on ordering or reaching into concrete instances.
func namesOf(providers []provider.Provider) []string {
	names := make([]string, 0, len(providers))
	for _, p := range providers {
		names = append(names, p.Descriptor().Name)
	}
	return names
}

func TestExecutionRegistry_Get(t *testing.T) {
	t.Parallel()

	t.Run("name in resolution routes to the external tier", func(t *testing.T) {
		t.Parallel()
		shared := provider.NewCompositeRegistry()
		require.NoError(t, shared.RegisterExternal(
			&fakeProvider{name: "echo", version: "1.2.0", tag: "external"},
			provider.WithCatalogName("ghcr.io/org"),
			provider.WithRegistrationVersion(semver.MustParse("1.2.0")),
		))

		sr := NewExecutionRegistry(shared, map[string]PluginArtifact{
			"echo": providerDep("echo", "ghcr.io/org", "1.2.0"),
		})

		got, ok := sr.Get("echo")
		require.True(t, ok)
		assert.Equal(t, "external", tagOf(t, got))
	})

	t.Run("resolution wins even when a builtin of the same name exists", func(t *testing.T) {
		t.Parallel()
		shared := provider.NewCompositeRegistry()
		// Same name registered in BOTH tiers with distinguishable tags.
		require.NoError(t, shared.RegisterBase(
			&fakeProvider{name: "echo", version: "9.9.9", tag: "builtin"},
		))
		require.NoError(t, shared.RegisterExternal(
			&fakeProvider{name: "echo", version: "1.2.0", tag: "external"},
			provider.WithCatalogName("ghcr.io/org"),
			provider.WithRegistrationVersion(semver.MustParse("1.2.0")),
		))

		sr := NewExecutionRegistry(shared, map[string]PluginArtifact{
			"echo": providerDep("echo", "ghcr.io/org", "1.2.0"),
		})

		got, ok := sr.Get("echo")
		require.True(t, ok)
		assert.Equal(t, "external", tagOf(t, got),
			"a resolved ref must resolve via the external tier, never the builtin")
	})

	t.Run("external lookup uses the resolved catalog and version", func(t *testing.T) {
		t.Parallel()
		shared := provider.NewCompositeRegistry()
		// Two versions under the same catalog; resolution pins 2.0.0.
		require.NoError(t, shared.RegisterExternal(
			&fakeProvider{name: "tf", version: "1.0.0", tag: "v1"},
			provider.WithCatalogName("ghcr.io/org"),
			provider.WithRegistrationVersion(semver.MustParse("1.0.0")),
		))
		require.NoError(t, shared.RegisterExternal(
			&fakeProvider{name: "tf", version: "2.0.0", tag: "v2"},
			provider.WithCatalogName("ghcr.io/org"),
			provider.WithRegistrationVersion(semver.MustParse("2.0.0")),
		))

		sr := NewExecutionRegistry(shared, map[string]PluginArtifact{
			"tf": providerDep("tf", "ghcr.io/org", "2.0.0"),
		})

		got, ok := sr.Get("tf")
		require.True(t, ok)
		assert.Equal(t, "v2", tagOf(t, got), "the pinned version must be selected")
	})

	t.Run("resolved ref missing from the external tier does not fall back to builtin", func(t *testing.T) {
		t.Parallel()
		shared := provider.NewCompositeRegistry()
		// A builtin named "echo" exists, but the resolved ref points at an
		// external entry that was never registered.
		require.NoError(t, shared.RegisterBase(
			&fakeProvider{name: "echo", version: "9.9.9", tag: "builtin"},
		))

		sr := NewExecutionRegistry(shared, map[string]PluginArtifact{
			"echo": providerDep("echo", "ghcr.io/org", "1.2.0"),
		})

		_, ok := sr.Get("echo")
		assert.False(t, ok, "a resolved ref must not silently resolve to a builtin")
	})

	t.Run("name absent from resolution routes to the builtin tier", func(t *testing.T) {
		t.Parallel()
		shared := provider.NewCompositeRegistry()
		require.NoError(t, shared.RegisterBase(
			&fakeProvider{name: "cel", version: "1.0.0", tag: "builtin"},
		))

		sr := NewExecutionRegistry(shared, map[string]PluginArtifact{
			"echo": providerDep("echo", "ghcr.io/org", "1.2.0"),
		})

		got, ok := sr.Get("cel")
		require.True(t, ok)
		assert.Equal(t, "builtin", tagOf(t, got))
	})

	t.Run("unknown name is not found in either tier", func(t *testing.T) {
		t.Parallel()
		shared := provider.NewCompositeRegistry()

		sr := NewExecutionRegistry[PluginArtifact](shared, nil)

		_, ok := sr.Get("nope")
		assert.False(t, ok)
	})

	t.Run("nil resolution routes everything to the builtin tier", func(t *testing.T) {
		t.Parallel()
		shared := provider.NewCompositeRegistry()
		require.NoError(t, shared.RegisterBase(
			&fakeProvider{name: "cel", version: "1.0.0", tag: "builtin"},
		))

		sr := NewExecutionRegistry[PluginArtifact](shared, nil)

		got, ok := sr.Get("cel")
		require.True(t, ok)
		assert.Equal(t, "builtin", tagOf(t, got))
	})
}

func TestExecutionRegistry_Has(t *testing.T) {
	t.Parallel()

	t.Run("mirrors Get across both tiers", func(t *testing.T) {
		t.Parallel()
		shared := provider.NewCompositeRegistry()
		require.NoError(t, shared.RegisterBase(
			&fakeProvider{name: "cel", version: "1.0.0", tag: "builtin"},
		))
		require.NoError(t, shared.RegisterExternal(
			&fakeProvider{name: "echo", version: "1.2.0", tag: "external"},
			provider.WithCatalogName("ghcr.io/org"),
			provider.WithRegistrationVersion(semver.MustParse("1.2.0")),
		))

		sr := NewExecutionRegistry(shared, map[string]PluginArtifact{
			"echo": providerDep("echo", "ghcr.io/org", "1.2.0"),
		})

		assert.True(t, sr.Has("echo"), "resolved external ref is present")
		assert.True(t, sr.Has("cel"), "unresolved builtin ref is present")
		assert.False(t, sr.Has("missing"), "unknown ref is absent")
	})

	t.Run("resolved ref missing from the external tier is absent", func(t *testing.T) {
		t.Parallel()
		shared := provider.NewCompositeRegistry()
		// Builtin of the same name exists but must not satisfy a resolved ref.
		require.NoError(t, shared.RegisterBase(
			&fakeProvider{name: "echo", version: "9.9.9", tag: "builtin"},
		))

		sr := NewExecutionRegistry(shared, map[string]PluginArtifact{
			"echo": providerDep("echo", "ghcr.io/org", "1.2.0"),
		})

		assert.False(t, sr.Has("echo"),
			"a resolved ref must not be reported present via the builtin tier")
	})

	t.Run("wrong pinned version is absent", func(t *testing.T) {
		t.Parallel()
		shared := provider.NewCompositeRegistry()
		require.NoError(t, shared.RegisterExternal(
			&fakeProvider{name: "tf", version: "1.0.0", tag: "v1"},
			provider.WithCatalogName("ghcr.io/org"),
			provider.WithRegistrationVersion(semver.MustParse("1.0.0")),
		))

		// Resolution pins a version that was never registered.
		sr := NewExecutionRegistry(shared, map[string]PluginArtifact{
			"tf": providerDep("tf", "ghcr.io/org", "2.0.0"),
		})

		assert.False(t, sr.Has("tf"))
	})
}

func TestExecutionRegistry_DescriptorLookup(t *testing.T) {
	t.Parallel()

	t.Run("resolved ref returns the external descriptor", func(t *testing.T) {
		t.Parallel()
		shared := provider.NewCompositeRegistry()
		require.NoError(t, shared.RegisterExternal(
			&fakeProvider{name: "echo", version: "1.2.0", tag: "external"},
			provider.WithCatalogName("ghcr.io/org"),
			provider.WithRegistrationVersion(semver.MustParse("1.2.0")),
		))

		sr := NewExecutionRegistry(shared, map[string]PluginArtifact{
			"echo": providerDep("echo", "ghcr.io/org", "1.2.0"),
		})

		desc := sr.DescriptorLookup()("echo")
		require.NotNil(t, desc)
		assert.Equal(t, "echo", desc.Name)
		assert.Equal(t, "1.2.0", desc.Version.String(),
			"the external, resolved-version descriptor must be returned")
	})

	t.Run("resolved ref selects the pinned version", func(t *testing.T) {
		t.Parallel()
		shared := provider.NewCompositeRegistry()
		require.NoError(t, shared.RegisterExternal(
			&fakeProvider{name: "tf", version: "1.0.0", tag: "v1"},
			provider.WithCatalogName("ghcr.io/org"),
			provider.WithRegistrationVersion(semver.MustParse("1.0.0")),
		))
		require.NoError(t, shared.RegisterExternal(
			&fakeProvider{name: "tf", version: "2.0.0", tag: "v2"},
			provider.WithCatalogName("ghcr.io/org"),
			provider.WithRegistrationVersion(semver.MustParse("2.0.0")),
		))

		sr := NewExecutionRegistry[PluginArtifact](shared, map[string]PluginArtifact{
			"tf": providerDep("tf", "ghcr.io/org", "2.0.0"),
		})

		desc := sr.DescriptorLookup()("tf")
		require.NotNil(t, desc)
		assert.Equal(t, "2.0.0", desc.Version.String())
	})

	t.Run("resolution wins over a same-named builtin", func(t *testing.T) {
		t.Parallel()
		shared := provider.NewCompositeRegistry()
		require.NoError(t, shared.RegisterBase(
			&fakeProvider{name: "echo", version: "9.9.9", tag: "builtin"},
		))
		require.NoError(t, shared.RegisterExternal(
			&fakeProvider{name: "echo", version: "1.2.0", tag: "external"},
			provider.WithCatalogName("ghcr.io/org"),
			provider.WithRegistrationVersion(semver.MustParse("1.2.0")),
		))

		sr := NewExecutionRegistry[PluginArtifact](shared, map[string]PluginArtifact{
			"echo": providerDep("echo", "ghcr.io/org", "1.2.0"),
		})

		desc := sr.DescriptorLookup()("echo")
		require.NotNil(t, desc)
		assert.Equal(t, "1.2.0", desc.Version.String(),
			"a resolved ref must return the external descriptor, not the builtin")
	})

	t.Run("name absent from resolution returns the builtin descriptor", func(t *testing.T) {
		t.Parallel()
		shared := provider.NewCompositeRegistry()
		require.NoError(t, shared.RegisterBase(
			&fakeProvider{name: "cel", version: "1.0.0", tag: "builtin"},
		))

		sr := NewExecutionRegistry[PluginArtifact](shared, map[string]PluginArtifact{
			"echo": providerDep("echo", "ghcr.io/org", "1.2.0"),
		})

		desc := sr.DescriptorLookup()("cel")
		require.NotNil(t, desc)
		assert.Equal(t, "cel", desc.Name)
		assert.Equal(t, "1.0.0", desc.Version.String())
	})

	t.Run("resolved ref missing externally falls back to the builtin descriptor", func(t *testing.T) {
		t.Parallel()
		shared := provider.NewCompositeRegistry()
		// A builtin named "echo" exists; the resolved external entry does not.
		// Unlike Get, DescriptorLookup falls through to the builtin tier.
		require.NoError(t, shared.RegisterBase(
			&fakeProvider{name: "echo", version: "9.9.9", tag: "builtin"},
		))

		sr := NewExecutionRegistry[PluginArtifact](shared, map[string]PluginArtifact{
			"echo": providerDep("echo", "ghcr.io/org", "1.2.0"),
		})

		desc := sr.DescriptorLookup()("echo")
		require.NotNil(t, desc)
		assert.Equal(t, "9.9.9", desc.Version.String(),
			"a missing external ref falls back to the builtin descriptor")
	})

	t.Run("unknown name returns nil", func(t *testing.T) {
		t.Parallel()
		shared := provider.NewCompositeRegistry()

		sr := NewExecutionRegistry[PluginArtifact](shared, nil)

		assert.Nil(t, sr.DescriptorLookup()("nope"))
	})
}

func TestExecutionRegistry_List(t *testing.T) {
	t.Parallel()

	t.Run("lists all builtins and resolved external refs", func(t *testing.T) {
		t.Parallel()
		shared := provider.NewCompositeRegistry()
		require.NoError(t, shared.RegisterBase(
			&fakeProvider{name: "cel", version: "1.0.0", tag: "builtin"},
		))
		require.NoError(t, shared.RegisterBase(
			&fakeProvider{name: "env", version: "1.0.0", tag: "builtin"},
		))
		require.NoError(t, shared.RegisterExternal(
			&fakeProvider{name: "echo", version: "1.2.0", tag: "external"},
			provider.WithCatalogName("ghcr.io/org"),
			provider.WithRegistrationVersion(semver.MustParse("1.2.0")),
		))

		sr := NewExecutionRegistry[PluginArtifact](shared, map[string]PluginArtifact{
			"echo": providerDep("echo", "ghcr.io/org", "1.2.0"),
		})

		assert.ElementsMatch(t, []string{"cel", "env", "echo"}, namesOf(sr.List()))
	})

	t.Run("excludes resolved refs that do not resolve externally", func(t *testing.T) {
		t.Parallel()
		shared := provider.NewCompositeRegistry()
		require.NoError(t, shared.RegisterBase(
			&fakeProvider{name: "cel", version: "1.0.0", tag: "builtin"},
		))
		// "tf" is pinned to a version that was never registered externally.
		require.NoError(t, shared.RegisterExternal(
			&fakeProvider{name: "tf", version: "1.0.0", tag: "v1"},
			provider.WithCatalogName("ghcr.io/org"),
			provider.WithRegistrationVersion(semver.MustParse("1.0.0")),
		))

		sr := NewExecutionRegistry[PluginArtifact](shared, map[string]PluginArtifact{
			"tf": providerDep("tf", "ghcr.io/org", "2.0.0"),
		})

		got := namesOf(sr.List())
		assert.ElementsMatch(t, []string{"cel"}, got)
		assert.NotContains(t, got, "tf",
			"an unresolvable external ref must be omitted")
	})

	t.Run("returns only builtins when resolution is nil", func(t *testing.T) {
		t.Parallel()
		shared := provider.NewCompositeRegistry()
		require.NoError(t, shared.RegisterBase(
			&fakeProvider{name: "cel", version: "1.0.0", tag: "builtin"},
		))

		sr := NewExecutionRegistry[PluginArtifact](shared, nil)

		assert.Equal(t, []string{"cel"}, namesOf(sr.List()))
	})

	t.Run("returns empty for an empty registry and no resolution", func(t *testing.T) {
		t.Parallel()
		shared := provider.NewCompositeRegistry()

		sr := NewExecutionRegistry[PluginArtifact](shared, nil)

		assert.Empty(t, sr.List())
	})
}

func TestExecutionRegistry_ResolvedNames(t *testing.T) {
	t.Parallel()

	shared := provider.NewCompositeRegistry()
	sr := NewExecutionRegistry[PluginArtifact](shared, map[string]PluginArtifact{
		"echo":  providerDep("echo", "ghcr.io/org", "1.2.0"),
		"alias": providerDep("tf", "ghcr.io/org", "2.0.0"),
	})
	assert.ElementsMatch(t, []string{"echo", "alias"}, sr.ResolvedNames())

	assert.Empty(t, NewExecutionRegistry[PluginArtifact](shared, nil).ResolvedNames())

	var nilReg *ExecutionRegistry[PluginArtifact]
	assert.Nil(t, nilReg.ResolvedNames())
}

func TestExecutionRegistry_ProviderInfo(t *testing.T) {
	t.Parallel()

	shared := provider.NewCompositeRegistry()
	require.NoError(t, shared.RegisterBase(
		&fakeProvider{name: "cel", version: "1.0.0", tag: "builtin-cel"},
	))
	require.NoError(t, shared.RegisterBase(
		&fakeProvider{name: "shadowed", version: "1.0.0", tag: "builtin-shadowed"},
	))
	require.NoError(t, shared.RegisterBase(
		&fakeProvider{name: "missing-ext", version: "1.0.0", tag: "builtin-missing-ext"},
	))
	require.NoError(t, shared.RegisterExternal(
		&fakeProvider{name: "pinned-ext", version: "1.2.0", tag: "ext-1.2.0"},
		provider.WithCatalogName("ghcr.io/org"),
		provider.WithRegistrationVersion(semver.MustParse("1.2.0")),
	))
	require.NoError(t, shared.RegisterExternal(
		&fakeProvider{name: "range-ext", version: "1.0.0", tag: "ext-1.0.0"},
		provider.WithCatalogName("ghcr.io/org"),
		provider.WithRegistrationVersion(semver.MustParse("1.0.0")),
	))
	require.NoError(t, shared.RegisterExternal(
		&fakeProvider{name: "range-ext", version: "1.5.0", tag: "ext-1.5.0"},
		provider.WithCatalogName("ghcr.io/org"),
		provider.WithRegistrationVersion(semver.MustParse("1.5.0")),
	))
	require.NoError(t, shared.RegisterExternal(
		&fakeProvider{name: "regver-ext", version: "0.1.0", tag: "self-0.1.0"},
		provider.WithCatalogName("local"),
		provider.WithRegistrationVersion(semver.MustParse("2.3.1")),
	))
	require.NoError(t, shared.RegisterExternal(
		&fakeProvider{name: "origin-reg", version: "0.8.0", tag: "origin-reg"},
		provider.WithRegistrationVersion(semver.MustParse("0.8.0")),
	))
	require.NoError(t, shared.RegisterExternal(
		&fakeProvider{name: "origin-built", version: "0.3.0", tag: "origin-built"},
		provider.WithRegistrationVersion(semver.MustParse("0.3.0")),
	))
	require.NoError(t, shared.RegisterExternal(
		&fakeProvider{name: "bare-ext", version: "0.5.0", tag: "bare-ext"},
		provider.WithRegistrationVersion(semver.MustParse("0.5.0")),
	))
	require.NoError(t, shared.RegisterExternal(
		&fakeProvider{name: "shadowed", version: "3.0.0", tag: "ext-shadowed"},
		provider.WithCatalogName("custom-cat"),
		provider.WithRegistrationVersion(semver.MustParse("3.0.0")),
	))

	originRegDep := providerDep("origin-reg", "", "0.8.0")
	originRegDep.Source = &solution.PluginSource{Registry: "ghcr.io/team/plugins"}

	originBuiltDep := providerDep("origin-built", "", "0.3.0")
	originBuiltDep.Source = &solution.PluginSource{Built: true}

	sr := NewExecutionRegistry(shared, map[string]PluginArtifact{
		"pinned-ext":   providerDep("pinned-ext", "ghcr.io/org", "1.2.0"),
		"range-ext":    providerDep("range-ext", "ghcr.io/org", "^1.0.0"),
		"regver-ext":   providerDep("regver-ext", "local", "2.3.1"),
		"origin-reg":   originRegDep,
		"origin-built": originBuiltDep,
		"bare-ext":     providerDep("bare-ext", "", "0.5.0"),
		"shadowed":     providerDep("shadowed", "custom-cat", "3.0.0"),
		"missing-ext":  providerDep("missing-ext", "ghcr.io/org", "9.9.9"),
	})

	tests := []struct {
		name       string
		provider   string
		wantVer    string
		wantSource string
		wantFound  bool
	}{
		{
			name:       "pinned external provider",
			provider:   "pinned-ext",
			wantVer:    "1.2.0",
			wantSource: "ghcr.io/org",
			wantFound:  true,
		},
		{
			name:       "semver constraint resolves concrete version",
			provider:   "range-ext",
			wantVer:    "1.5.0",
			wantSource: "ghcr.io/org",
			wantFound:  true,
		},
		{
			name:       "registration version overrides self-reported descriptor version",
			provider:   "regver-ext",
			wantVer:    "2.3.1",
			wantSource: "local",
			wantFound:  true,
		},
		{
			name:       "dependency origin registry used when catalog empty",
			provider:   "origin-reg",
			wantVer:    "0.8.0",
			wantSource: "ghcr.io/team/plugins",
			wantFound:  true,
		},
		{
			name:       "locally built dependency reports local source",
			provider:   "origin-built",
			wantVer:    "0.3.0",
			wantSource: "local",
			wantFound:  true,
		},
		{
			name:       "external dependency without catalog or origin defaults to plugin",
			provider:   "bare-ext",
			wantVer:    "0.5.0",
			wantSource: provider.SourcePlugin,
			wantFound:  true,
		},
		{
			name:       "external resolution shadows builtin of same name",
			provider:   "shadowed",
			wantVer:    "3.0.0",
			wantSource: "custom-cat",
			wantFound:  true,
		},
		{
			name:       "missing external ref does not fall back to builtin",
			provider:   "missing-ext",
			wantVer:    "",
			wantSource: "",
			wantFound:  false,
		},
		{
			name:       "base builtin provider reports builtin source",
			provider:   "cel",
			wantVer:    "1.0.0",
			wantSource: provider.SourceBuiltin,
			wantFound:  true,
		},
		{
			name:       "unknown provider returns false",
			provider:   "nonexistent",
			wantVer:    "",
			wantSource: "",
			wantFound:  false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ver, src, found := sr.ProviderInfo(tt.provider)
			assert.Equal(t, tt.wantFound, found)
			assert.Equal(t, tt.wantVer, ver)
			assert.Equal(t, tt.wantSource, src)

			// Verify ResolveProviderInfo delegates through InfoLookup identically.
			rVer, rSrc, rFound := provider.ResolveProviderInfo(sr, tt.provider)
			assert.Equal(t, tt.wantFound, rFound)
			assert.Equal(t, tt.wantVer, rVer)
			assert.Equal(t, tt.wantSource, rSrc)
		})
	}

	t.Run("nil receiver is safe", func(t *testing.T) {
		t.Parallel()
		var nilReg *ExecutionRegistry[PluginArtifact]
		ver, src, found := nilReg.ProviderInfo("cel")
		assert.False(t, found)
		assert.Empty(t, ver)
		assert.Empty(t, src)
	})

	t.Run("preloaded plugin wrapper in base tier preserves bound provenance", func(t *testing.T) {
		t.Parallel()
		baseReg := provider.NewRegistry()
		require.NoError(t, baseReg.Register(&boundFakeBaseProvider{
			fakeProvider: fakeProvider{name: "preloaded-ext", version: "0.1.0", tag: "preloaded"},
			boundVer:     "1.4.2",
			boundSrc:     "official",
		}))
		comp := provider.NewCompositeRegistryFromBase(baseReg)
		execReg := NewExecutionRegistry(comp, map[string]PluginArtifact{})

		gotProv, ver, src, found := execReg.GetWithInfo("preloaded-ext")
		require.True(t, found)
		require.NotNil(t, gotProv)
		assert.Equal(t, "1.4.2", ver)
		assert.Equal(t, "official", src)
	})

	t.Run("builtin alias resolves from base tier by artifact name", func(t *testing.T) {
		t.Parallel()
		baseReg := provider.NewRegistry()
		require.NoError(t, baseReg.Register(&fakeProvider{name: "env", version: "1.0.0", tag: "builtin"}))
		comp := provider.NewCompositeRegistryFromBase(baseReg)

		aliasDep := solution.PluginDependency{
			Name:    "my-env",
			Kind:    solution.PluginKindProvider,
			Version: ">= 0.1.0",
			Source:  &solution.PluginSource{Artifact: "env"},
		}
		execReg := NewExecutionRegistry(comp, map[string]solution.PluginDependency{
			"my-env": aliasDep,
		})

		assert.True(t, execReg.Has("my-env"))
		gotProv, ver, src, found := execReg.GetWithInfo("my-env")
		require.True(t, found)
		require.NotNil(t, gotProv)
		assert.Equal(t, "1.0.0", ver)
		assert.Equal(t, provider.SourceBuiltin, src)
		desc := execReg.DescriptorLookup()("my-env")
		require.NotNil(t, desc)
		assert.Equal(t, "env", desc.Name)
		assert.Len(t, execReg.List(), 1)
	})
}

type boundFakeBaseProvider struct {
	fakeProvider
	boundVer string
	boundSrc string
}

func (b *boundFakeBaseProvider) ProviderVersion() string { return b.boundVer }
func (b *boundFakeBaseProvider) ProviderSource() string  { return b.boundSrc }

func BenchmarkExecutionRegistry_ProviderInfo(b *testing.B) {
	shared := provider.NewCompositeRegistry()
	_ = shared.RegisterBase(&fakeProvider{name: "cel", version: "1.0.0", tag: "builtin"})
	_ = shared.RegisterExternal(
		&fakeProvider{name: "echo", version: "1.2.0", tag: "external"},
		provider.WithCatalogName("ghcr.io/org"),
		provider.WithRegistrationVersion(semver.MustParse("1.2.0")),
	)
	sr := NewExecutionRegistry(shared, map[string]PluginArtifact{
		"echo": providerDep("echo", "ghcr.io/org", "1.2.0"),
	})

	b.Run("external", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			_, _, _ = sr.ProviderInfo("echo")
		}
	})
	b.Run("builtin", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			_, _, _ = sr.ProviderInfo("cel")
		}
	})
	b.Run("miss", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			_, _, _ = sr.ProviderInfo("unknown")
		}
	})
}
