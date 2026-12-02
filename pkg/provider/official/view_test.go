// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package official

import (
	"context"
	"errors"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func settingsConfig(providersDisabled, catalogDisabled bool) *config.Config {
	return &config.Config{Settings: config.Settings{
		DisableOfficialProviders: providersDisabled,
		DisableOfficialCatalog:   catalogDisabled,
	}}
}

func TestView_Lookup(t *testing.T) {
	custom := NewRegistryFrom([]Provider{{Name: "acme", DefaultVersion: "^1.0.0"}})

	tests := []struct {
		name      string
		view      View
		lookup    string
		wantAvail Availability
		wantName  string
	}{
		{name: "zero view uses default set", view: View{}, lookup: "exec", wantAvail: Available, wantName: "exec"},
		{name: "nil registry uses default set", view: NewView(nil, nil), lookup: "git", wantAvail: Available, wantName: "git"},
		{name: "not official", view: NewView(nil, nil), lookup: "my-tool", wantAvail: NotOfficial},
		{name: "custom registry replaces default", view: NewView(custom, nil), lookup: "exec", wantAvail: NotOfficial},
		{name: "custom registry entry", view: NewView(custom, nil), lookup: "acme", wantAvail: Available, wantName: "acme"},
		{name: "none", view: None(), lookup: "exec", wantAvail: NotOfficial},
		{name: "empty registry", view: NewView(NewRegistryFrom(nil), nil), lookup: "exec", wantAvail: NotOfficial},
		{name: "providers disabled", view: NewView(nil, settingsConfig(true, false)), lookup: "exec", wantAvail: ProvidersDisabled, wantName: "exec"},
		{name: "catalog disabled", view: NewView(nil, settingsConfig(false, true)), lookup: "exec", wantAvail: CatalogDisabled, wantName: "exec"},
		{name: "providers disabled outranks catalog disabled", view: NewView(nil, settingsConfig(true, true)), lookup: "exec", wantAvail: ProvidersDisabled, wantName: "exec"},
		{name: "settings do not make a name official", view: NewView(nil, settingsConfig(true, true)), lookup: "my-tool", wantAvail: NotOfficial},
		{name: "nil config applies no settings", view: NewView(nil, nil), lookup: "exec", wantAvail: Available, wantName: "exec"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, avail := tt.view.Lookup(tt.lookup)
			assert.Equal(t, tt.wantAvail, avail)
			assert.Equal(t, tt.wantName, p.Name)
		})
	}
}

func TestView_Settings(t *testing.T) {
	tests := []struct {
		name        string
		view        View
		autoResolve bool
		catalog     bool
	}{
		{name: "zero view", view: View{}, autoResolve: true, catalog: true},
		{name: "none", view: None(), autoResolve: true, catalog: true},
		{name: "nil config", view: NewView(nil, nil), autoResolve: true, catalog: true},
		{name: "empty settings", view: NewView(nil, &config.Config{}), autoResolve: true, catalog: true},
		{name: "providers disabled", view: NewView(nil, settingsConfig(true, false)), autoResolve: false, catalog: true},
		{name: "catalog disabled", view: NewView(nil, settingsConfig(false, true)), autoResolve: true, catalog: false},
		{name: "both disabled", view: NewView(nil, settingsConfig(true, true)), autoResolve: false, catalog: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.autoResolve, tt.view.AutoResolve())
			assert.Equal(t, tt.catalog, tt.view.CatalogEnabled())
		})
	}
}

func TestView_Names(t *testing.T) {
	assert.Equal(t, NewRegistry().Names(), View{}.Names())
	assert.Equal(t, NewRegistry().Names(), NewView(nil, settingsConfig(true, true)).Names(),
		"settings do not change which names are official")
	assert.Equal(t, []string{"acme"}, NewView(NewRegistryFrom([]Provider{{Name: "acme"}}), nil).Names())

	names := None().Names()
	assert.Empty(t, names)
	assert.NotNil(t, names)
}

func TestView_Static(t *testing.T) {
	custom := NewRegistryFrom([]Provider{{Name: "acme"}})

	tests := []struct {
		name string
		view View
	}{
		{name: "providers disabled", view: NewView(nil, settingsConfig(true, false))},
		{name: "catalog disabled", view: NewView(nil, settingsConfig(false, true))},
		{name: "both disabled", view: NewView(custom, settingsConfig(true, true))},
		{name: "no settings", view: NewView(nil, nil)},
		{name: "zero view", view: View{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			static := tt.view.Static()
			assert.True(t, static.AutoResolve())
			assert.True(t, static.CatalogEnabled())
			assert.Equal(t, tt.view.Names(), static.Names(), "Static keeps the official names")
			for _, name := range static.Names() {
				_, avail := static.Lookup(name)
				assert.Equal(t, Available, avail, name)
			}
		})
	}

	t.Run("none stays none", func(t *testing.T) {
		_, avail := None().Static().Lookup("exec")
		assert.Equal(t, NotOfficial, avail)
	})

	t.Run("does not modify the receiver", func(t *testing.T) {
		v := NewView(nil, settingsConfig(true, true))
		_ = v.Static()
		assert.False(t, v.AutoResolve())
		assert.False(t, v.CatalogEnabled())
	})
}

func TestView_Resolve(t *testing.T) {
	custom := NewRegistryFrom([]Provider{{Name: "acme", DefaultVersion: "^1.0.0"}})

	tests := []struct {
		name    string
		view    View
		lookup  string
		wantErr error
		wantDep solution.PluginDependency
	}{
		{
			name: "available", view: NewView(nil, nil), lookup: "exec",
			wantDep: solution.PluginDependency{Name: "exec", Kind: solution.PluginKindProvider, Version: "latest", Catalog: CatalogName},
		},
		{
			name: "zero view", view: View{}, lookup: "git",
			wantDep: solution.PluginDependency{Name: "git", Kind: solution.PluginKindProvider, Version: "latest", Catalog: CatalogName},
		},
		{
			name: "custom registry entry", view: NewView(custom, nil), lookup: "acme",
			wantDep: solution.PluginDependency{Name: "acme", Kind: solution.PluginKindProvider, Version: "^1.0.0", Catalog: CatalogName},
		},
		{name: "not official", view: NewView(nil, nil), lookup: "my-tool", wantErr: ErrNotOfficial},
		{name: "none", view: None(), lookup: "exec", wantErr: ErrNotOfficial},
		{name: "providers disabled", view: NewView(nil, settingsConfig(true, false)), lookup: "exec", wantErr: ErrProvidersDisabled},
		{name: "catalog disabled", view: NewView(nil, settingsConfig(false, true)), lookup: "exec", wantErr: ErrCatalogDisabled},
		{name: "providers disabled outranks catalog disabled", view: NewView(nil, settingsConfig(true, true)), lookup: "exec", wantErr: ErrProvidersDisabled},
		{name: "not official outranks settings", view: NewView(nil, settingsConfig(true, true)), lookup: "my-tool", wantErr: ErrNotOfficial},
		{
			name: "static ignores settings", view: NewView(nil, settingsConfig(true, true)).Static(), lookup: "exec",
			wantDep: solution.PluginDependency{Name: "exec", Kind: solution.PluginKindProvider, Version: "latest", Catalog: CatalogName},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dep, err := tt.view.Resolve(tt.lookup)
			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr)
				assert.Contains(t, err.Error(), `"`+tt.lookup+`"`, "error names the provider")
				assert.Equal(t, solution.PluginDependency{}, dep)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.wantDep, dep)
		})
	}
}

func TestView_Resolve_ErrorsAreDistinct(t *testing.T) {
	errs := []error{ErrNotOfficial, ErrProvidersDisabled, ErrCatalogDisabled}
	for i, a := range errs {
		for j, b := range errs {
			assert.Equal(t, i == j, errors.Is(a, b), "%v vs %v", a, b)
		}
	}
}

func TestView_Registry(t *testing.T) {
	custom := NewRegistryFrom([]Provider{{Name: "acme"}})

	tests := []struct {
		name string
		view View
		want []string
	}{
		{name: "zero view is the default list", view: View{}, want: NewRegistry().Names()},
		{name: "nil registry is the default list", view: NewView(nil, settingsConfig(true, true)), want: NewRegistry().Names()},
		{name: "custom registry", view: NewView(custom, nil), want: []string{"acme"}},
		{name: "none", view: None(), want: []string{}},
		{name: "static keeps the list", view: NewView(custom, settingsConfig(true, true)).Static(), want: []string{"acme"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reg := tt.view.Registry()
			require.NotNil(t, reg)
			assert.Equal(t, tt.want, reg.Names())
		})
	}

	t.Run("returns the same registry", func(t *testing.T) {
		assert.Same(t, custom, NewView(custom, settingsConfig(true, false)).Registry())
	})

	t.Run("rebuilding from Registry keeps the list and takes new settings", func(t *testing.T) {
		v := NewView(custom, settingsConfig(true, true))
		rebuilt := NewView(v.Registry(), nil)
		assert.Equal(t, v.Names(), rebuilt.Names())
		assert.True(t, rebuilt.AutoResolve())
		assert.True(t, rebuilt.CatalogEnabled())
	})
}

func TestViewFromContext(t *testing.T) {
	custom := NewRegistryFrom([]Provider{{Name: "acme"}})

	t.Run("stored view wins over config", func(t *testing.T) {
		ctx := config.WithConfig(context.Background(), settingsConfig(true, true))
		ctx = WithView(ctx, NewView(custom, nil))
		v := ViewFromContext(ctx)
		assert.Equal(t, []string{"acme"}, v.Names())
		assert.True(t, v.AutoResolve())
		assert.True(t, v.CatalogEnabled())
	})

	t.Run("stored none is kept", func(t *testing.T) {
		ctx := WithView(context.Background(), None())
		_, avail := ViewFromContext(ctx).Lookup("exec")
		assert.Equal(t, NotOfficial, avail)
	})

	t.Run("absent view uses default set and config", func(t *testing.T) {
		ctx := config.WithConfig(context.Background(), settingsConfig(true, false))
		v := ViewFromContext(ctx)
		assert.Equal(t, NewRegistry().Names(), v.Names())
		_, avail := v.Lookup("exec")
		assert.Equal(t, ProvidersDisabled, avail)
	})

	t.Run("absent view and config", func(t *testing.T) {
		v := ViewFromContext(context.Background())
		_, avail := v.Lookup("exec")
		assert.Equal(t, Available, avail)
	})

	t.Run("falls back to the registry on ctx", func(t *testing.T) {
		ctx := WithRegistry(context.Background(), custom)
		assert.Equal(t, []string{"acme"}, ViewFromContext(ctx).Names())
	})

	t.Run("registry fallback applies the config on ctx", func(t *testing.T) {
		ctx := config.WithConfig(WithRegistry(context.Background(), custom), settingsConfig(true, false))
		_, avail := ViewFromContext(ctx).Lookup("acme")
		assert.Equal(t, ProvidersDisabled, avail)
	})

	t.Run("a stored view outranks the registry", func(t *testing.T) {
		ctx := WithView(WithRegistry(context.Background(), custom), None())
		assert.Empty(t, ViewFromContext(ctx).Names())
	})
}

func BenchmarkView_Lookup(b *testing.B) {
	v := NewView(nil, settingsConfig(false, true))
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_, _ = v.Lookup("exec")
	}
}

func BenchmarkView_Resolve(b *testing.B) {
	v := NewView(nil, nil)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_, _ = v.Resolve("exec")
	}
}

func BenchmarkViewFromContext(b *testing.B) {
	ctx := WithView(context.Background(), NewView(nil, nil))
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_ = ViewFromContext(ctx)
	}
}
