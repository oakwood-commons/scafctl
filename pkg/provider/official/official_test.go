// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package official

import (
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/action"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewRegistry_ContainsAllProviders(t *testing.T) {
	r := NewRegistry()
	assert.Equal(t, len(DefaultProviders()), r.Len())
}

func TestRegistry_NilIsEmpty(t *testing.T) {
	var r *Registry
	assert.False(t, r.Has("exec"))
	p, ok := r.Get("exec")
	assert.False(t, ok)
	assert.Equal(t, Provider{}, p)
	assert.Equal(t, 0, r.Len())
	assert.Empty(t, r.Names())
	assert.NotNil(t, r.Names())
}

func TestNewRegistry_AllNamesPresent(t *testing.T) {
	r := NewRegistry()

	expected := []string{
		"cosign", "directory", "env", "exec", "git", "github", "hcl",
		"identity", "kubeconfig", "metadata", "oci", "secret", "sleep",
	}
	assert.Equal(t, expected, r.Names())
}

func TestDefaultProviders_SortedUniqueNames(t *testing.T) {
	providers := DefaultProviders()
	require.NotEmpty(t, providers)

	for i := 1; i < len(providers); i++ {
		assert.Less(t, providers[i-1].Name, providers[i].Name, "DefaultProviders() must remain strictly sorted by Name")
	}
}

func TestRegistry_Get(t *testing.T) {
	tests := []struct {
		name      string
		query     string
		wantFound bool
		wantName  string
	}{
		{name: "known provider", query: "exec", wantFound: true, wantName: "exec"},
		{name: "another known provider", query: "github", wantFound: true, wantName: "github"},
		{name: "cosign provider", query: "cosign", wantFound: true, wantName: "cosign"},
		{name: "oci provider", query: "oci", wantFound: true, wantName: "oci"},
		{name: "unknown provider", query: "nonexistent", wantFound: false},
		{name: "empty string", query: "", wantFound: false},
		{name: "builtin provider not in list", query: "cel", wantFound: false},
		{name: "builtin data-primitive not in list", query: "static", wantFound: false},
	}

	r := NewRegistry()
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, ok := r.Get(tt.query)
			assert.Equal(t, tt.wantFound, ok)
			if tt.wantFound {
				assert.Equal(t, tt.wantName, p.Name)
				assert.NotEmpty(t, p.DefaultVersion)
			}
		})
	}
}

func TestRegistry_Has(t *testing.T) {
	tests := []struct {
		name  string
		query string
		want  bool
	}{
		{name: "known", query: "exec", want: true},
		{name: "cosign", query: "cosign", want: true},
		{name: "oci", query: "oci", want: true},
		{name: "unknown", query: "terraform", want: false},
		{name: "builtin not extracted", query: "file", want: false},
	}

	r := NewRegistry()
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, r.Has(tt.query))
		})
	}
}

func TestRegistry_Names_Sorted(t *testing.T) {
	r := NewRegistry()
	names := r.Names()

	require.NotEmpty(t, names)
	for i := 1; i < len(names); i++ {
		assert.Less(t, names[i-1], names[i], "Names() must return sorted results")
	}
}

func TestNewRegistryFrom_CustomProviders(t *testing.T) {
	caps := []string{"from", "action"}
	custom := []Provider{
		{Name: "aws", DefaultVersion: ">=1.0.0", Capabilities: caps},
		{Name: "vault", DefaultVersion: ">=2.0.0"},
	}

	r := NewRegistryFrom(custom)
	caps[0] = "mutated"

	assert.Equal(t, 2, r.Len())
	assert.True(t, r.Has("aws"))
	awsProv, ok := r.Get("aws")
	require.True(t, ok)
	assert.Equal(t, []string{"from", "action"}, awsProv.Capabilities)
	assert.True(t, r.Has("vault"))
	assert.False(t, r.Has("static"))
}

func TestNewRegistryFrom_Empty(t *testing.T) {
	r := NewRegistryFrom(nil)
	assert.Equal(t, 0, r.Len())
	assert.Empty(t, r.Names())
	assert.False(t, r.Has("static"))
}

func TestNewRegistryFrom_Deduplicates(t *testing.T) {
	dupes := []Provider{
		{Name: "foo", DefaultVersion: ">=1.0.0"},
		{Name: "foo", DefaultVersion: ">=2.0.0"},
	}

	r := NewRegistryFrom(dupes)
	assert.Equal(t, 1, r.Len())

	p, ok := r.Get("foo")
	require.True(t, ok)
	assert.Equal(t, ">=2.0.0", p.DefaultVersion, "last entry wins on duplicate name")
}

func TestDefaultProviders_ReturnsCopy(t *testing.T) {
	a := DefaultProviders()
	b := DefaultProviders()

	require.Equal(t, len(a), len(b))

	// Mutating the returned slice or nested capabilities must not affect subsequent calls.
	a[0].Name = "mutated"
	a[0].Capabilities[0] = "mutated-cap"
	assert.NotEqual(t, a[0].Name, b[0].Name)
	assert.NotEqual(t, a[0].Capabilities[0], b[0].Capabilities[0])
}

func TestDefaultProviders_CapabilitiesAndAuthHandlers(t *testing.T) {
	r := NewRegistry()
	for _, p := range DefaultProviders() {
		assert.NotEmpty(t, p.Capabilities, "official provider %q must declare capabilities", p.Name)
		got, ok := r.Get(p.Name)
		require.True(t, ok)
		assert.Equal(t, p.Capabilities, got.Capabilities)
		got.Capabilities[0] = "mutated"
		again, ok := r.Get(p.Name)
		require.True(t, ok)
		assert.Equal(t, p.Capabilities, again.Capabilities, "Get must clone Capabilities slice")
	}

	gh, ok := r.Get("github")
	require.True(t, ok)
	assert.Equal(t, "github", gh.AuthHandler)
	assert.Equal(t, []string{"from", "transform", "action", "state"}, gh.Capabilities)

	cosignProv, ok := r.Get("cosign")
	require.True(t, ok)
	assert.Equal(t, "cosign", cosignProv.ToPluginDependency().Name)
	assert.Equal(t, "latest", cosignProv.DefaultVersion)
	assert.NotEmpty(t, cosignProv.Description)
	assert.Empty(t, cosignProv.AuthHandler)
	assert.Equal(t, []string{"action"}, cosignProv.Capabilities)

	ociProv, ok := r.Get("oci")
	require.True(t, ok)
	assert.Equal(t, "oci", ociProv.ToPluginDependency().Name)
	assert.Equal(t, "latest", ociProv.DefaultVersion)
	assert.NotEmpty(t, ociProv.Description)
	assert.Empty(t, ociProv.AuthHandler)
	assert.Equal(t, []string{"from", "action"}, ociProv.Capabilities)

	execProv, ok := r.Get("exec")
	require.True(t, ok)
	assert.Contains(t, execProv.Description, "Fallback provider")
	assert.Contains(t, execProv.Description, "disabled by default on the API server")
}

func TestDefaultProviders_Count(t *testing.T) {
	assert.Equal(t, NewRegistry().Len(), len(DefaultProviders()))
}

func TestDefaultProviders_ExtendPattern(t *testing.T) {
	extended := append(DefaultProviders(),
		Provider{Name: "aws", DefaultVersion: ">=1.0.0"},
	)

	r := NewRegistryFrom(extended)
	assert.Equal(t, len(extended), r.Len())
	assert.True(t, r.Has("exec"))
	assert.True(t, r.Has("aws"))
}

func TestProvider_ToPluginDependency(t *testing.T) {
	tests := []struct {
		name     string
		provider Provider
		want     solution.PluginDependency
	}{
		{
			name:     "standard provider",
			provider: Provider{Name: "static", DefaultVersion: "latest"},
			want: solution.PluginDependency{
				Name:    "static",
				Kind:    solution.PluginKindProvider,
				Version: "latest",
			},
		},
		{
			name:     "custom provider",
			provider: Provider{Name: "aws", DefaultVersion: ">=1.0.0"},
			want: solution.PluginDependency{
				Name:    "aws",
				Kind:    solution.PluginKindProvider,
				Version: ">=1.0.0",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.provider.ToPluginDependency()
			assert.Equal(t, tt.want.Name, got.Name)
			assert.Equal(t, tt.want.Kind, got.Kind)
			assert.Equal(t, tt.want.Version, got.Version)
			assert.Nil(t, got.Defaults, "auto-resolved providers have no defaults")
		})
	}
}

func TestProvider_ToPluginDependency_AllDefaults(t *testing.T) {
	for _, p := range DefaultProviders() {
		t.Run(p.Name, func(t *testing.T) {
			dep := p.ToPluginDependency()
			assert.Equal(t, p.Name, dep.Name, "artifact name must equal the provider name")
			assert.Equal(t, solution.PluginKindProvider, dep.Kind)
			assert.Equal(t, p.DefaultVersion, dep.Version)
		})
	}
}

func TestRegistry_Len(t *testing.T) {
	tests := []struct {
		name      string
		providers []Provider
		want      int
	}{
		{name: "default", providers: DefaultProviders(), want: len(DefaultProviders())},
		{name: "empty", providers: nil, want: 0},
		{name: "custom", providers: []Provider{{Name: "a"}, {Name: "b"}}, want: 2},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := NewRegistryFrom(tt.providers)
			assert.Equal(t, tt.want, r.Len())
		})
	}
}

func BenchmarkRegistry_Get(b *testing.B) {
	r := NewRegistry()
	b.ReportAllocs()
	b.ResetTimer()

	for b.Loop() {
		r.Get("exec")
	}
}

func BenchmarkRegistry_Has(b *testing.B) {
	r := NewRegistry()
	b.ReportAllocs()
	b.ResetTimer()

	for b.Loop() {
		r.Has("nonexistent")
	}
}

func BenchmarkRegistry_Names(b *testing.B) {
	r := NewRegistry()
	b.ReportAllocs()
	b.ResetTimer()

	for b.Loop() {
		r.Names()
	}
}

// ── Context helpers ──────────────────────────────────────────────────────────

func TestWithRegistry_RoundTrip(t *testing.T) {
	t.Parallel()

	reg := NewRegistry()
	ctx := WithRegistry(t.Context(), reg)
	got := RegistryFromContext(ctx)

	require.NotNil(t, got)
	assert.Equal(t, reg, got)
}

func TestRegistryFromContext_NilWhenMissing(t *testing.T) {
	t.Parallel()

	got := RegistryFromContext(t.Context())
	assert.Nil(t, got)
}

func TestWithRegistry_CustomRegistry(t *testing.T) {
	t.Parallel()

	custom := NewRegistryFrom([]Provider{
		{Name: "mycli-extra", DefaultVersion: ">=1.0.0"},
	})
	ctx := WithRegistry(t.Context(), custom)
	got := RegistryFromContext(ctx)

	require.NotNil(t, got)
	assert.Equal(t, 1, got.Len())
	assert.True(t, got.Has("mycli-extra"))
}

func TestDefaultProviders_WorkflowEnvEligibilitySync(t *testing.T) {
	t.Parallel()

	var expectedNonExec []string
	for _, p := range DefaultProviders() {
		if p.Name == "exec" {
			continue
		}
		expectedNonExec = append(expectedNonExec, p.Name)
	}

	assert.Equal(t, expectedNonExec, action.KnownNonExecOfficialProviderNames(),
		"official providers without inputs.env must stay in sync with action.KnownNonExecOfficialProviderNames()")
	assert.True(t, action.ProviderAcceptsWorkflowEnv("exec", nil, nil))
	for _, name := range expectedNonExec {
		assert.False(t, action.ProviderAcceptsWorkflowEnv(name, nil, nil),
			"official provider %q should not accept workflow.env without an env schema property", name)
	}
}
