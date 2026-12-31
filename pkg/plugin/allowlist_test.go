// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAllowedPlugin_Validate(t *testing.T) {
	tests := []struct {
		name    string
		input   AllowedPlugin
		wantErr string
	}{
		{name: "valid official/exec", input: "official/exec"},
		{name: "valid internal/my-plugin", input: "internal/my-plugin"},
		{name: "valid with numbers", input: "catalog1/provider2"},
		{name: "empty", input: "", wantErr: "must not be empty"},
		{name: "no slash", input: "exec", wantErr: "must be in catalog/plugin format"},
		{name: "uppercase", input: "Official/Exec", wantErr: "does not match required pattern"},
		{name: "spaces", input: "official/ exec", wantErr: "does not match required pattern"},
		{name: "trailing slash", input: "official/", wantErr: "does not match required pattern"},
		{name: "leading slash", input: "/exec", wantErr: "does not match required pattern"},
		{name: "double slash", input: "official//exec", wantErr: "does not match required pattern"},
		{name: "underscores", input: "my_catalog/my_plugin", wantErr: "does not match required pattern"},
		{name: "single char segments", input: "a/b", wantErr: "does not match required pattern"},
		{name: "starts with hyphen", input: "-catalog/exec", wantErr: "does not match required pattern"},
		{name: "ends with hyphen", input: "catalog-/exec", wantErr: "does not match required pattern"},
		{name: "wildcard official/*", input: "official/*"},
		{name: "wildcard internal/*", input: "internal/*"},
		{name: "bare wildcard", input: "*/exec", wantErr: "does not match required pattern"},
		{name: "double wildcard", input: "*/*", wantErr: "does not match required pattern"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.input.Validate()
			if tt.wantErr == "" {
				assert.NoError(t, err)
			} else {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
			}
		})
	}
}

func TestAllowedPlugin_Catalog(t *testing.T) {
	tests := []struct {
		input AllowedPlugin
		want  string
	}{
		{"official/exec", "official"},
		{"internal/my-plugin", "internal"},
		{"no-slash", ""},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.want, tt.input.Catalog())
	}
}

func TestAllowedPlugin_Plugin(t *testing.T) {
	tests := []struct {
		input AllowedPlugin
		want  string
	}{
		{"official/exec", "exec"},
		{"internal/my-plugin", "my-plugin"},
		{"no-slash", ""},
		{"official/*", "*"},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.want, tt.input.Plugin())
	}
}

func TestAllowedPlugin_IsWildcard(t *testing.T) {
	assert.True(t, AllowedPlugin("official/*").IsWildcard())
	assert.True(t, AllowedPlugin("internal/*").IsWildcard())
	assert.False(t, AllowedPlugin("official/exec").IsWildcard())
	assert.False(t, AllowedPlugin("official/git").IsWildcard())
}

func TestParseAllowedPlugins(t *testing.T) {
	tests := []struct {
		name    string
		input   []string
		want    []AllowedPlugin
		wantErr string
	}{
		{
			name:  "nil input",
			input: nil,
			want:  nil,
		},
		{
			name:  "empty input",
			input: []string{},
			want:  nil,
		},
		{
			name:  "valid entries",
			input: []string{"official/exec", "official/git", "internal/custom"},
			want:  []AllowedPlugin{"official/exec", "official/git", "internal/custom"},
		},
		{
			name:    "invalid entry fails early",
			input:   []string{"official/exec", "bad"},
			wantErr: "must be in catalog/plugin format",
		},
		{
			name:  "wildcard entry",
			input: []string{"official/*"},
			want:  []AllowedPlugin{"official/*"},
		},
		{
			name:  "mixed wildcard and explicit",
			input: []string{"official/*", "internal/custom"},
			want:  []AllowedPlugin{"official/*", "internal/custom"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseAllowedPlugins(tt.input)
			if tt.wantErr == "" {
				require.NoError(t, err)
				assert.Equal(t, tt.want, got)
			} else {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErr)
			}
		})
	}
}

func TestGroupByCatalog(t *testing.T) {
	tests := []struct {
		name  string
		input []AllowedPlugin
		want  map[string]catalog.PluginPolicy
	}{
		{
			name:  "nil",
			input: nil,
			want:  nil,
		},
		{
			name:  "single catalog explicit",
			input: []AllowedPlugin{"official/exec", "official/git"},
			want: map[string]catalog.PluginPolicy{
				"official": {Plugins: []string{"exec", "git"}},
			},
		},
		{
			name:  "multiple catalogs explicit",
			input: []AllowedPlugin{"official/exec", "internal/custom", "official/git"},
			want: map[string]catalog.PluginPolicy{
				"official": {Plugins: []string{"exec", "git"}},
				"internal": {Plugins: []string{"custom"}},
			},
		},
		{
			name:  "wildcard catalog",
			input: []AllowedPlugin{"official/*"},
			want: map[string]catalog.PluginPolicy{
				"official": {AllowAll: true},
			},
		},
		{
			name:  "wildcard overrides explicit same catalog",
			input: []AllowedPlugin{"official/exec", "official/*"},
			want: map[string]catalog.PluginPolicy{
				"official": {AllowAll: true},
			},
		},
		{
			name:  "explicit after wildcard ignored",
			input: []AllowedPlugin{"official/*", "official/exec"},
			want: map[string]catalog.PluginPolicy{
				"official": {AllowAll: true},
			},
		},
		{
			name:  "mixed wildcard and explicit different catalogs",
			input: []AllowedPlugin{"official/*", "internal/custom"},
			want: map[string]catalog.PluginPolicy{
				"official": {AllowAll: true},
				"internal": {Plugins: []string{"custom"}},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := GroupByCatalog(tt.input)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestBareNames(t *testing.T) {
	tests := []struct {
		name  string
		input []AllowedPlugin
		want  []string
	}{
		{name: "nil", input: nil, want: nil},
		{
			name:  "extracts plugin names",
			input: []AllowedPlugin{"official/exec", "internal/custom"},
			want:  []string{"exec", "custom"},
		},
		{
			name:  "skips wildcards",
			input: []AllowedPlugin{"official/*", "internal/custom"},
			want:  []string{"custom"},
		},
		{
			name:  "all wildcards returns nil",
			input: []AllowedPlugin{"official/*", "internal/*"},
			want:  nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, BareNames(tt.input))
		})
	}
}

func TestCatalogNames(t *testing.T) {
	tests := []struct {
		name  string
		input []AllowedPlugin
		want  []string
	}{
		{name: "nil", input: nil, want: nil},
		{
			name:  "deduplicates catalogs",
			input: []AllowedPlugin{"official/exec", "official/git", "internal/custom"},
			want:  []string{"official", "internal"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, CatalogNames(tt.input))
		})
	}
}

func TestPolicyPlugins(t *testing.T) {
	policies := map[string]catalog.PluginPolicy{
		"official": {AllowAll: true},
		"internal": {Plugins: []string{"custom", "git"}},
	}

	// Wildcard catalog returns nil (unrestricted)
	assert.Nil(t, PolicyPlugins(policies, "official"))

	// Explicit catalog returns plugin list
	assert.Equal(t, []string{"custom", "git"}, PolicyPlugins(policies, "internal"))

	// Absent catalog returns nil
	assert.Nil(t, PolicyPlugins(policies, "unknown"))

	// Nil map returns nil
	assert.Nil(t, PolicyPlugins(nil, "official"))
}

func TestDeniedPlugin_ValidateAndMatches(t *testing.T) {
	t.Parallel()

	validCases := []struct {
		input   DeniedPlugin
		wantCat string
		wantPlg string
		wantWC  bool
	}{
		{input: "exec", wantCat: "", wantPlg: "exec", wantWC: false},
		{input: "my-plugin", wantCat: "", wantPlg: "my-plugin", wantWC: false},
		{input: "official/exec", wantCat: "official", wantPlg: "exec", wantWC: false},
		{input: "internal/custom-1", wantCat: "internal", wantPlg: "custom-1", wantWC: false},
		{input: "official/*", wantCat: "official", wantPlg: "*", wantWC: true},
	}
	for _, tc := range validCases {
		t.Run("valid_"+string(tc.input), func(t *testing.T) {
			t.Parallel()
			require.NoError(t, tc.input.Validate())
			assert.Equal(t, tc.wantCat, tc.input.Catalog())
			assert.Equal(t, tc.wantPlg, tc.input.Plugin())
			assert.Equal(t, tc.wantWC, tc.input.IsWildcard())
		})
	}

	invalidInputs := []DeniedPlugin{
		"",
		"*",
		"a",
		"Exec",
		"official/Exec",
		"*/exec",
		"*/*",
		"official/",
		"/exec",
		"-exec",
		"exec-",
		"my_plugin",
	}
	for _, bad := range invalidInputs {
		t.Run("invalid_"+string(bad), func(t *testing.T) {
			t.Parallel()
			require.Error(t, bad.Validate())
		})
	}

	assert.True(t, DeniedPlugin("exec").Matches("official", "exec"))
	assert.True(t, DeniedPlugin("exec").Matches("internal", "exec"))
	assert.True(t, DeniedPlugin("exec").Matches("", "exec"))
	assert.False(t, DeniedPlugin("exec").Matches("official", "git"))
	assert.True(t, DeniedPlugin("official/exec").Matches("Official", "exec"))
	assert.False(t, DeniedPlugin("official/exec").Matches("internal", "exec"))
	assert.True(t, DeniedPlugin("official/*").Matches("official", "git"))
	assert.False(t, DeniedPlugin("official/*").Matches("internal", "git"))
	assert.False(t, DeniedPlugin("exec").Matches("official", ""))
}

func TestBuildDenyPolicy_Precedence(t *testing.T) {
	t.Parallel()

	t.Run("nil deniedPlugins defaults to blocking exec across catalogs", func(t *testing.T) {
		t.Parallel()
		pol, err := BuildDenyPolicy(nil, nil)
		require.NoError(t, err)
		assert.True(t, pol.IsDenied("official", "exec"))
		assert.True(t, pol.IsDenied("custom", "exec"))
		assert.True(t, pol.IsDenied("", "exec"))
		assert.False(t, pol.IsDenied("official", "git"))
	})

	t.Run("wildcard allowedPlugins does not override implicit default deny", func(t *testing.T) {
		t.Parallel()
		pol, err := BuildDenyPolicy(nil, []string{"official/*"})
		require.NoError(t, err)
		assert.True(t, pol.IsDenied("official", "exec"))
		assert.False(t, pol.IsDenied("official", "git"))
	})

	t.Run("explicit catalog-qualified allowedPlugins overrides implicit default for that catalog only", func(t *testing.T) {
		t.Parallel()
		pol, err := BuildDenyPolicy(nil, []string{"official/exec", "other/*"})
		require.NoError(t, err)
		assert.False(t, pol.IsDenied("official", "exec"))
		assert.True(t, pol.IsDenied("other", "exec"))
	})

	t.Run("explicit unqualified allowedPlugins overrides implicit default across catalogs", func(t *testing.T) {
		t.Parallel()
		pol, err := BuildDenyPolicy(nil, []string{"exec"})
		require.NoError(t, err)
		assert.False(t, pol.IsDenied("official", "exec"))
		assert.False(t, pol.IsDenied("other", "exec"))
		assert.False(t, pol.IsDenied("", "exec"))
	})

	t.Run("explicit empty deniedPlugins slice clears default deny", func(t *testing.T) {
		t.Parallel()
		pol, err := BuildDenyPolicy([]string{}, nil)
		require.NoError(t, err)
		assert.False(t, pol.IsDenied("official", "exec"))
		assert.False(t, pol.IsDenied("custom", "exec"))
	})

	t.Run("explicit deniedPlugins always wins over allowedPlugins", func(t *testing.T) {
		t.Parallel()
		pol, err := BuildDenyPolicy([]string{"exec"}, []string{"official/exec", "exec"})
		require.NoError(t, err)
		assert.True(t, pol.IsDenied("official", "exec"))
		assert.True(t, pol.IsDenied("custom", "exec"))

		qualPol, err := BuildDenyPolicy([]string{"official/exec"}, []string{"official/exec", "internal/exec"})
		require.NoError(t, err)
		assert.True(t, qualPol.IsDenied("official", "exec"))
		assert.False(t, qualPol.IsDenied("internal", "exec"))
	})

	t.Run("FilterCatalogPolicies strips denied entries and wildcard-denied catalogs", func(t *testing.T) {
		t.Parallel()
		pol, err := BuildDenyPolicy([]string{"exec", "blocked/*"}, nil)
		require.NoError(t, err)

		filtered := pol.FilterCatalogPolicies(map[string]catalog.PluginPolicy{
			"official": {Plugins: []string{"exec", "git"}},
			"blocked":  {AllowAll: true},
			"open":     {AllowAll: true},
		})
		assert.Equal(t, []string{"git"}, filtered["official"].Plugins)
		assert.False(t, filtered["blocked"].AllowAll)
		assert.Empty(t, filtered["blocked"].Plugins)
		assert.True(t, filtered["open"].AllowAll)
	})

	t.Run("NewDenyPolicy and ParseDeniedPlugins error handling", func(t *testing.T) {
		t.Parallel()
		empty := NewDenyPolicy()
		assert.False(t, empty.IsDenied("official", "exec"))

		explicit := NewDenyPolicy(DeniedPlugin("exec"), DeniedPlugin("internal/*"))
		assert.True(t, explicit.IsDenied("official", "exec"))
		assert.True(t, explicit.IsDenied("internal", "custom"))
		assert.False(t, explicit.IsDenied("official", "git"))

		_, err := ParseDeniedPlugins([]string{"exec", "BAD_UPPER"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "parsing denied plugins")

		_, err = BuildDenyPolicy([]string{"BAD_UPPER"}, nil)
		require.Error(t, err)
	})
}

func TestDenyPolicy_IsDeniedForCatalogs(t *testing.T) {
	t.Parallel()

	t.Run("nil and empty receiver return false", func(t *testing.T) {
		t.Parallel()
		var nilPol *DenyPolicy
		assert.False(t, nilPol.IsDeniedForCatalogs("exec", "builtin", "official"))
		assert.False(t, NewDenyPolicy().IsDeniedForCatalogs("exec", "builtin", "official"))
		assert.False(t, NewDenyPolicy(DeniedPlugin("exec")).IsDeniedForCatalogs("", "builtin", "official"))
	})

	t.Run("implicit default blocks across builtin and official unless either allowed", func(t *testing.T) {
		t.Parallel()
		defPol, err := BuildDenyPolicy(nil, nil)
		require.NoError(t, err)
		assert.True(t, defPol.IsDeniedForCatalogs("exec", "builtin", "official"))

		allowOfficial, err := BuildDenyPolicy(nil, []string{"official/exec"})
		require.NoError(t, err)
		assert.False(t, allowOfficial.IsDeniedForCatalogs("exec", "builtin", "official"))

		allowBuiltin, err := BuildDenyPolicy(nil, []string{"builtin/exec"})
		require.NoError(t, err)
		assert.False(t, allowBuiltin.IsDeniedForCatalogs("exec", "builtin", "official"))

		allowBare, err := BuildDenyPolicy(nil, []string{"exec"})
		require.NoError(t, err)
		assert.False(t, allowBare.IsDeniedForCatalogs("exec", "builtin", "official"))
	})

	t.Run("explicit official-qualified deny matches across repatriated catalogs", func(t *testing.T) {
		t.Parallel()
		pol, err := BuildDenyPolicy([]string{"official/exec", "official/identity"}, []string{"builtin/exec"})
		require.NoError(t, err)
		assert.True(t, pol.IsDeniedForCatalogs("exec", "builtin", "official"))
		assert.True(t, pol.IsDeniedForCatalogs("identity", "builtin", "official"))
		assert.False(t, pol.IsDeniedForCatalogs("secret", "builtin", "official"))
	})
}

func BenchmarkDenyPolicy_IsDenied(b *testing.B) {
	pol, err := BuildDenyPolicy(nil, []string{"internal/custom"})
	require.NoError(b, err)
	for b.Loop() {
		_ = pol.IsDenied("official", "exec")
		_ = pol.IsDenied("official", "git")
	}
}
