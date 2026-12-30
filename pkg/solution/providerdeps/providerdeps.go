// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

// Package providerdeps decides which external provider dependencies a solution
// needs:
//
//   - A provider the host already provides (a built-in, or one an embedder
//     registered) needs no bundle.plugins entry.
//   - An official provider short name needs no bundle.plugins entry; it
//     resolves implicitly from the official catalog at the registry's default
//     version. Declaring it in bundle.plugins (without a source) applies a
//     version constraint or defaults and still resolves from the official
//     catalog. An official name never resolves through the catalog chain, so
//     no local or user catalog can shadow it -- unless the official catalog
//     is disabled (settings.disableOfficialCatalog), in which case a declared
//     official short name resolves through the chain like any other short
//     name and an undeclared one is an error.
//   - When official providers are disabled (settings.disableOfficialProviders)
//     an official name gets no implicit resolution: it must be declared, and
//     a declared short name resolves through the catalog chain.
//   - Every other external provider must be declared in bundle.plugins. A
//     source is optional: source.registry binds it to a configured catalog,
//     source.built to the locally built copy, and no source resolves it
//     through the catalog chain (first match).
//
// The decision is split in two. official.View describes what the official
// provider set offers on this machine (the registry and the machine
// settings). Classifier combines it with what the solution and caller say
// (host providers, bundle.plugins, strict) and owns the precedence between
// them.
// Effective and lint both classify through a Classifier.
//
// Effective performs NO network or filesystem I/O; it only classifies
// references and binds official short names to the official catalog. Binding
// source.registry and source.built dependencies to concrete catalogs, walking
// the catalog chain for unbound dependencies, and fetching are the caller's
// responsibility.
package providerdeps

import (
	"errors"
	"fmt"
	"strings"

	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/official"
	"github.com/oakwood-commons/scafctl/pkg/solution"
)

// ErrUndeclaredProvider is returned when a solution references a provider that
// is neither host provided, an implicitly resolvable official provider, nor
// declared in bundle.plugins.
var ErrUndeclaredProvider = errors.New("undeclared provider")

// ErrOfficialCatalogDisabled is returned when a provider would resolve from the
// official catalog but the official catalog is disabled
// (settings.disableOfficialCatalog). It is official.ErrCatalogDisabled, so
// both packages report the condition with one sentinel.
var ErrOfficialCatalogDisabled = official.ErrCatalogDisabled

// UndeclaredProviderError lists provider references that are neither host
// provided nor declared in bundle.plugins, and cannot be resolved implicitly. Use
// errors.Is(err, ErrUndeclaredProvider) to detect it and errors.As to access
// the offending names.
type UndeclaredProviderError struct {
	// Providers lists every undeclared provider reference.
	Providers []string
	// Official lists the subset of Providers that are official providers left
	// undeclared under strict mode, which disables implicit resolution.
	Official []string
	// OfficialDisabled lists the subset of Providers that are official
	// providers left undeclared while official providers are disabled
	// (settings.disableOfficialProviders).
	OfficialDisabled []string
	// Suggested holds one bundle.plugins entry per name in Providers, in the
	// same order: the official default version for an official provider,
	// "latest" otherwise. Snippet renders them.
	Suggested []solution.PluginDependency
}

var _ error = (*UndeclaredProviderError)(nil)

func (e *UndeclaredProviderError) Error() string {
	officialNames := make(map[string]struct{}, len(e.Official))
	for _, name := range e.Official {
		officialNames[name] = struct{}{}
	}
	for _, name := range e.OfficialDisabled {
		officialNames[name] = struct{}{}
	}
	var unknown []string
	for _, name := range e.Providers {
		if _, ok := officialNames[name]; !ok {
			unknown = append(unknown, name)
		}
	}
	var parts []string
	if len(unknown) > 0 {
		parts = append(parts, fmt.Sprintf("providers %v are not built in, not official, and not declared in bundle.plugins", unknown))
	}
	if len(e.Official) > 0 {
		parts = append(parts, fmt.Sprintf("strict mode: official providers %v must be declared in bundle.plugins", e.Official))
	}
	if len(e.OfficialDisabled) > 0 {
		parts = append(parts, fmt.Sprintf(
			"official providers %v must be declared in bundle.plugins: official providers are disabled (settings.disableOfficialProviders)",
			e.OfficialDisabled,
		))
	}
	return strings.Join(parts, "; ")
}

func (e *UndeclaredProviderError) Is(target error) bool {
	return target == ErrUndeclaredProvider
}

// Snippet renders Suggested as a paste-ready bundle.plugins YAML block, or ""
// when there is nothing to suggest.
func (e *UndeclaredProviderError) Snippet() string {
	return PluginsSnippet(e.Suggested)
}

// PluginsSnippet renders deps as a paste-ready bundle.plugins YAML block, or
// "" when deps is empty.
func PluginsSnippet(deps []solution.PluginDependency) string {
	if len(deps) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("bundle:\n  plugins:\n")
	for _, d := range deps {
		fmt.Fprintf(&b, "    - name: %s\n      kind: %s\n      version: %q\n", d.ArtifactName(), d.Kind, d.Version)
	}
	return b.String()
}

// OfficialCatalogDisabledError lists undeclared official providers that would
// resolve implicitly from the official catalog while it is disabled. Use
// errors.Is(err, ErrOfficialCatalogDisabled) to detect it and errors.As to
// access the names.
type OfficialCatalogDisabledError struct {
	// Providers lists the provider names that need the official catalog.
	Providers []string
}

var _ error = (*OfficialCatalogDisabledError)(nil)

func (e *OfficialCatalogDisabledError) Error() string {
	return fmt.Sprintf(
		"providers %v resolve from the official catalog, which is disabled (settings.disableOfficialCatalog); "+
			"declare them in bundle.plugins to resolve them through the catalog chain",
		e.Providers,
	)
}

func (e *OfficialCatalogDisabledError) Is(target error) bool {
	return target == ErrOfficialCatalogDisabled
}

// Dep is one external provider dependency of a solution.
type Dep struct {
	solution.PluginDependency

	// Implicit reports that the dependency was synthesized from the official
	// provider registry rather than declared in bundle.plugins.
	Implicit bool
}

// Kind is how a referenced provider name resolves for a solution.
type Kind int

const (
	// KindHost means the host process already provides the name (a built-in
	// provider, or one an embedder registered): it needs no bundle.plugins
	// entry and a declared entry is ignored.
	KindHost Kind = iota
	// KindDeclared means the name is declared in bundle.plugins.
	KindDeclared
	// KindImplicit means the name is an official provider that resolves from
	// the official catalog without a declaration.
	KindImplicit
	// KindUnknown means the name is not host provided, not official, and not
	// declared.
	KindUnknown
	// KindStrictUndeclared means the name is an official provider, but strict
	// mode requires it to be declared.
	KindStrictUndeclared
	// KindProvidersDisabled means the name is an official provider, but
	// official providers are disabled, so it must be declared.
	KindProvidersDisabled
	// KindCatalogDisabled means the name is an official provider, but the
	// official catalog is disabled, so it must be declared to resolve
	// through the catalog chain.
	KindCatalogDisabled
)

// Class is the classification of one referenced provider name.
type Class struct {
	// Name is the classified provider name.
	Name string
	// Kind is how the name resolves.
	Kind Kind
	// Official is the official registry entry, or the zero Provider when the
	// name is not official (always zero for KindHost).
	Official official.Provider
}

// Suggestion returns the bundle.plugins entry that declares the name: the
// official default version for an official provider, "latest" otherwise.
// It carries no catalog, so it pastes cleanly into a solution.
func (c Class) Suggestion() solution.PluginDependency {
	version := c.Official.DefaultVersion
	if version == "" {
		version = provider.VersionLatest
	}
	return solution.PluginDependency{Name: c.Name, Kind: solution.PluginKindProvider, Version: version}
}

// Classifier decides how each provider name a solution references resolves.
// It is the single decision shared by Effective and lint.
type Classifier struct {
	host             func(string) bool
	off              official.View
	strict           bool
	declared         map[string]struct{}
	explicitExternal map[string]struct{}
}

// Option configures a Classifier.
type Option func(*Classifier)

// WithHostProvided sets the predicate for provider names the host process
// already provides: the built-in providers and any an embedder registered.
// Plugins loaded at runtime are not host provided. Without it no name is
// host provided.
func WithHostProvided(isHostProvided func(string) bool) Option {
	return func(c *Classifier) { c.host = isHostProvided }
}

// WithOfficial sets the official provider view. Without it no name is
// official (official.None), so every external provider must be declared.
func WithOfficial(v official.View) Option {
	return func(c *Classifier) { c.off = v }
}

// WithStrict disables implicit resolution: every official provider a solution
// references must be declared in bundle.plugins. A declared official short
// name still resolves from the official catalog.
func WithStrict(strict bool) Option {
	return func(c *Classifier) { c.strict = strict }
}

// NewClassifier returns a Classifier for sol, which may be nil (nothing
// declared). It does not retain sol.
func NewClassifier(sol *solution.Solution, opts ...Option) *Classifier {
	c := &Classifier{
		off:              official.None(),
		declared:         make(map[string]struct{}),
		explicitExternal: make(map[string]struct{}),
	}
	for _, opt := range opts {
		opt(c)
	}
	if sol != nil {
		for _, p := range sol.Bundle.Plugins {
			if p.Kind == solution.PluginKindProvider {
				name := p.LocalName()
				c.declared[name] = struct{}{}
				if hasExplicitExternalSource(p) {
					c.explicitExternal[name] = struct{}{}
				}
			}
		}
	}
	return c
}

func hasExplicitExternalSource(p solution.PluginDependency) bool {
	if p.HasBuilt() || p.HasRegistry() {
		return true
	}
	cat := p.CatalogName()
	return cat != "" && !strings.EqualFold(cat, official.CatalogName) && !strings.EqualFold(cat, provider.SourceBuiltin)
}

func (c *Classifier) isHost(name string) bool {
	return c.host != nil && c.host(name)
}

// Classify returns how name resolves. Precedence: explicit external source
// declarations, then host provided, then declared, then the official
// availability; strict mode outranks a disabled official catalog but not
// disabled official providers.
func (c *Classifier) Classify(name string) Class {
	if _, ok := c.explicitExternal[name]; ok {
		p, _ := c.off.Lookup(name)
		return Class{Name: name, Kind: KindDeclared, Official: p}
	}
	if c.isHost(name) {
		return Class{Name: name, Kind: KindHost}
	}
	p, avail := c.off.Lookup(name)
	cl := Class{Name: name, Official: p}
	if _, ok := c.declared[name]; ok {
		cl.Kind = KindDeclared
		return cl
	}
	switch avail {
	case official.NotOfficial:
		cl.Kind = KindUnknown
	case official.ProvidersDisabled:
		cl.Kind = KindProvidersDisabled
	case official.Available, official.CatalogDisabled:
		switch {
		case c.strict:
			cl.Kind = KindStrictUndeclared
		case avail == official.CatalogDisabled:
			cl.Kind = KindCatalogDisabled
		default:
			cl.Kind = KindImplicit
		}
	}
	return cl
}

// Effective returns the external provider dependencies sol needs: every
// bundle.plugins provider entry the host does not provide (in declaration
// order) followed by
// an implicit official dependency for each referenced official provider that
// is not declared (sorted by name).
//
// Official short-name dependencies -- declared without a source, or implicit
// -- are bound to the official catalog (Catalog = official.CatalogName).
// Sourced dependencies and declared non-official short names are returned
// unchanged with no catalog: the caller binds sourced ones and resolves the
// rest through the catalog chain. Host-provided names (WithHostProvided) are
// never returned: they are already registered and take precedence over
// plugins. opts configure the
// Classifier that decides every reference; with no WithOfficial no provider
// is official, so every external provider must be declared. Official entries
// resolve by Name; the catalog artifact is the provider name.
//
// Effective never mutates sol. On error it still returns every dependency it
// could classify, and the error reports every problem found in one pass.
// The error joins any of *UndeclaredProviderError,
// *OfficialCatalogDisabledError, and solution.ErrInvalidPluginSource failures.
func Effective(sol *solution.Solution, opts ...Option) ([]Dep, error) {
	if sol == nil {
		return nil, nil
	}
	c := NewClassifier(sol, opts...)

	var (
		deps              []Dep
		sourceErrs        []error
		catalogDisabled   []string
		undeclared        []string
		strictNames       []string
		providersDisabled []string
		suggested         []solution.PluginDependency
	)

	for _, p := range sol.Bundle.Plugins {
		if p.Kind != solution.PluginKindProvider {
			continue
		}
		name := p.LocalName()
		if c.isHost(name) && !hasExplicitExternalSource(p) {
			continue
		}
		if err := p.ValidateSource(); err != nil {
			sourceErrs = append(sourceErrs, err)
			continue
		}
		dep := Dep{PluginDependency: p}
		if p.Source == nil {
			if _, avail := c.off.Lookup(name); avail == official.Available {
				dep.Catalog = official.CatalogName
			}
		}
		deps = append(deps, dep)
	}

	for _, ref := range sol.ReferencedProviderNames() {
		if ref == "" {
			continue
		}
		cl := c.Classify(ref)
		switch cl.Kind {
		case KindHost, KindDeclared:
			// Host provided, or already returned from bundle.plugins above.
		case KindImplicit:
			dep := cl.Suggestion()
			dep.Catalog = official.CatalogName
			deps = append(deps, Dep{PluginDependency: dep, Implicit: true})
		case KindUnknown:
			undeclared = append(undeclared, ref)
			suggested = append(suggested, cl.Suggestion())
		case KindStrictUndeclared:
			undeclared = append(undeclared, ref)
			strictNames = append(strictNames, ref)
			suggested = append(suggested, cl.Suggestion())
		case KindProvidersDisabled:
			undeclared = append(undeclared, ref)
			providersDisabled = append(providersDisabled, ref)
			suggested = append(suggested, cl.Suggestion())
		case KindCatalogDisabled:
			catalogDisabled = append(catalogDisabled, ref)
		}
	}

	var errs []error
	if len(undeclared) > 0 {
		errs = append(errs, &UndeclaredProviderError{
			Providers:        undeclared,
			Official:         strictNames,
			OfficialDisabled: providersDisabled,
			Suggested:        suggested,
		})
	}
	if len(catalogDisabled) > 0 {
		errs = append(errs, &OfficialCatalogDisabledError{Providers: catalogDisabled})
	}
	errs = append(errs, sourceErrs...)
	return deps, errors.Join(errs...)
}

// BundlePlugins merges deps (as returned by Effective for sol) back into the
// bundle.plugins order: each declared provider entry is replaced by its
// classified, catalog-bound dependency (host-provided entries are dropped),
// non-provider entries such as auth handlers pass through unchanged, and
// implicit official providers follow in deps order. This is the plugin list
// packaging pins and vendor update diffs against.
func BundlePlugins(sol *solution.Solution, deps []Dep) []solution.PluginDependency {
	if sol == nil {
		return nil
	}
	declared := make(map[string]solution.PluginDependency, len(deps))
	var implicit []solution.PluginDependency
	for _, dep := range deps {
		if dep.Implicit {
			implicit = append(implicit, dep.PluginDependency)
			continue
		}
		declared[dep.LocalName()] = dep.PluginDependency
	}
	out := make([]solution.PluginDependency, 0, len(sol.Bundle.Plugins))
	for _, p := range sol.Bundle.Plugins {
		if p.Kind != solution.PluginKindProvider {
			out = append(out, p)
			continue
		}
		if dep, ok := declared[p.LocalName()]; ok {
			out = append(out, dep)
		}
	}
	return append(out, implicit...)
}
