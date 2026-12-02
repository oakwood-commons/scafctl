// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package official

import (
	"context"
	"errors"
	"fmt"

	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/solution"
)

// defaultRegistry backs the zero View. Registry has no mutating methods, so
// sharing one instance is safe.
var defaultRegistry = NewRegistry()

// Availability is what the official provider set offers for a provider name
// under the machine settings.
type Availability int

const (
	// NotOfficial means the name is not an official provider.
	NotOfficial Availability = iota
	// Available means the name is an official provider that resolves from
	// the official catalog by short name.
	Available
	// ProvidersDisabled means the name is an official provider, but official
	// providers are disabled (settings.disableOfficialProviders).
	ProvidersDisabled
	// CatalogDisabled means the name is an official provider, but the
	// official catalog is disabled (settings.disableOfficialCatalog).
	CatalogDisabled
)

// Errors returned by View.Resolve, one per Availability that cannot
// auto-resolve. Match them with errors.Is.
var (
	// ErrNotOfficial reports that a name is not an official provider.
	ErrNotOfficial = errors.New("not an official provider")
	// ErrProvidersDisabled reports that official providers are disabled.
	ErrProvidersDisabled = errors.New("official providers are disabled (settings.disableOfficialProviders)")
	// ErrCatalogDisabled reports that the official catalog is disabled.
	ErrCatalogDisabled = errors.New("official catalog is disabled (settings.disableOfficialCatalog)")
)

// View is the official provider set as configured for this process: which
// names are official (fixed by the binary or the embedder's registry) and
// what this machine allows (the settings). Build it once where the config is
// known, with NewView, and pass it on instead of encoding a setting as a nil
// registry.
//
// The zero View is the default official set with no settings applied. Use
// None for a view in which no name is official.
type View struct {
	reg               *Registry
	providersDisabled bool
	catalogDisabled   bool
}

// NewView returns the view of reg under cfg. A nil reg uses the default
// official set; pass an empty registry (NewRegistryFrom(nil)), or use None, to
// treat no name as official. A nil cfg applies no settings.
func NewView(reg *Registry, cfg *config.Config) View {
	if reg == nil {
		reg = defaultRegistry
	}
	v := View{reg: reg}
	if cfg != nil {
		v.providersDisabled = cfg.Settings.DisableOfficialProviders
		v.catalogDisabled = cfg.Settings.DisableOfficialCatalog
	}
	return v
}

// None returns a view in which no name is official.
func None() View {
	return View{reg: NewRegistryFrom(nil)}
}

func (v View) registry() *Registry {
	if v.reg == nil {
		return defaultRegistry
	}
	return v.reg
}

// Lookup returns the official entry for name and its availability. The entry
// is the zero Provider when name is NotOfficial. Disabled official providers
// take precedence over a disabled official catalog.
func (v View) Lookup(name string) (Provider, Availability) {
	p, ok := v.registry().Get(name)
	switch {
	case !ok:
		return Provider{}, NotOfficial
	case v.providersDisabled:
		return p, ProvidersDisabled
	case v.catalogDisabled:
		return p, CatalogDisabled
	default:
		return p, Available
	}
}

// Resolve returns the plugin dependency that auto-resolves the official
// provider name: the catalog entry at its default version, bound to the
// official catalog. When name cannot auto-resolve, the error wraps
// ErrNotOfficial, ErrProvidersDisabled, or ErrCatalogDisabled, following the
// Lookup precedence.
func (v View) Resolve(name string) (solution.PluginDependency, error) {
	p, avail := v.Lookup(name)
	switch avail {
	case NotOfficial:
		return solution.PluginDependency{}, fmt.Errorf("provider %q: %w", name, ErrNotOfficial)
	case ProvidersDisabled:
		return solution.PluginDependency{}, fmt.Errorf("provider %q: %w", name, ErrProvidersDisabled)
	case CatalogDisabled:
		return solution.PluginDependency{}, fmt.Errorf("provider %q: %w", name, ErrCatalogDisabled)
	case Available:
	}
	dep := p.ToPluginDependency()
	dep.Catalog = CatalogName
	return dep, nil
}

// Registry returns the official provider list the view is built on, without
// the settings; it is never nil. Entry points use it to hand the list to an
// option that takes a *Registry and rebuild the view from their own config.
func (v View) Registry() *Registry {
	return v.registry()
}

// Names returns the sorted official provider names, regardless of the
// settings.
func (v View) Names() []string {
	return v.registry().Names()
}

// AutoResolve reports whether official providers resolve implicitly by short
// name on this machine (settings.disableOfficialProviders is not set).
func (v View) AutoResolve() bool {
	return !v.providersDisabled
}

// CatalogEnabled reports whether the official catalog is usable on this
// machine (settings.disableOfficialCatalog is not set).
func (v View) CatalogEnabled() bool {
	return !v.catalogDisabled
}

// Static returns the view with the machine settings dropped: what the binary
// offers, the same on every machine. Lint classifies with it so its answer
// does not depend on where it runs.
func (v View) Static() View {
	return View{reg: v.registry()}
}

type viewContextKey struct{}

// WithView stores v in the context.
func WithView(ctx context.Context, v View) context.Context {
	return context.WithValue(ctx, viewContextKey{}, v)
}

// ViewFromContext returns the view stored with WithView. Without one it
// returns the registry stored with WithRegistry (or the default list) under
// the config on ctx: NewView(RegistryFromContext(ctx), config.FromContext(ctx)).
// The registry fallback is transitional until every producer stores a view.
func ViewFromContext(ctx context.Context) View {
	if v, ok := ctx.Value(viewContextKey{}).(View); ok {
		return v
	}
	return NewView(RegistryFromContext(ctx), config.FromContext(ctx))
}
