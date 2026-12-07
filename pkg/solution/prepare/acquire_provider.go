// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package prepare

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/official"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/providerdeps"
)

// ErrProviderNotFound reports a provider name the host does not provide and
// the binding policy cannot resolve to a plugin.
var ErrProviderNotFound = errors.New("provider not found")

// AcquireProviderOptions configures AcquireProvider.
type AcquireProviderOptions struct {
	// Shared is the long-lived composite registry. Its base tier holds the
	// host-provided providers (built-ins and embedder registrations); the
	// version pool registers plugins into its external tier. Required.
	Shared *provider.CompositeRegistry
	// Acquire ensures the bound plugin is running in the shared pool and
	// takes a reference on it (VersionPool.EnsureAndAcquire). Required for
	// any name the host does not provide.
	Acquire EnsureAndAcquireFunc
	// ResolvePlugins binds catalogless short names through the configured
	// catalog chain (Fetcher.ResolvePlugins). When nil, acquisition fails
	// only if a catalogless dependency needs resolution.
	ResolvePlugins ResolvePluginsFunc
	// OfficialProviders is the official provider list. Nil uses the default
	// list, narrowed by the config on ctx.
	OfficialProviders *official.Registry
	// AllowCatalogChain lets names that are not available from the official
	// catalog (unknown names, and official names while official providers or
	// the official catalog are disabled) resolve through the catalog chain.
	// When false, only host-provided and available official names resolve.
	AllowCatalogChain bool
	// Check runs on the catalog-bound dependency before it is acquired, for
	// host deny or runtime provider policy. Optional.
	Check func(solution.PluginDependency) error
}

// AcquiredProvider is a provider resolved by AcquireProvider. Call Release
// when finished with Provider.
type AcquiredProvider struct {
	// Provider is the resolved provider instance.
	Provider provider.Provider
	// Dep is the catalog-bound dependency at the exact version the pool
	// acquired. It is the zero value when Host is true.
	Dep solution.PluginDependency
	// Host reports that the name is host provided (no pool reference held).
	Host bool

	release     func()
	releaseOnce sync.Once
}

// Release drops the pool reference taken for the provider. It is idempotent
// and safe on a nil receiver.
func (a *AcquiredProvider) Release() {
	if a == nil {
		return
	}
	a.releaseOnce.Do(func() {
		if a.release != nil {
			a.release()
		}
	})
}

// AcquireProvider resolves a provider short name, with an optional version or
// constraint, to a provider instance for a long-lived host (API or MCP
// server).
//
// The name is classified like a solution reference (providerdeps.Classifier):
// a host-provided name returns the base-tier provider without a pool
// reference; an available official name binds to the official catalog;
// anything else binds through the catalog chain when o.AllowCatalogChain is
// set. The bound dependency is pinned to a concrete version, checked with
// o.Check, acquired from the pool, and looked up in the external tier at the
// exact acquired version, so a concurrently loaded newer version is never
// returned. On error no pool reference is held.
func AcquireProvider(ctx context.Context, name, version string, o AcquireProviderOptions) (*AcquiredProvider, error) {
	if o.Shared == nil {
		return nil, errNilCompositeRegistry
	}

	classifier := providerdeps.NewClassifier(nil,
		providerdeps.WithHostProvided(o.Shared.HasBase),
		providerdeps.WithOfficial(official.NewView(o.OfficialProviders, config.FromContext(ctx))),
	)
	cl := classifier.Classify(name)
	if cl.Kind == providerdeps.KindHost {
		p, _ := o.Shared.GetBase(name)
		return &AcquiredProvider{Provider: p, Host: true}, nil
	}

	dep, err := providerDependencyFor(cl, o.AllowCatalogChain)
	if err != nil {
		return nil, err
	}
	if version != "" {
		dep.Version = version
	}

	resolve := o.ResolvePlugins
	if resolve == nil {
		resolve = poisonPluginResolver
	}
	bound, err := registryCatalogBinder(resolve)(ctx, []providerDependency{{reference: name, PluginDependency: dep}})
	if err != nil {
		return nil, fmt.Errorf("provider %q: %w", name, err)
	}
	dep = bound[0].PluginDependency

	if o.Check != nil {
		if err := o.Check(dep); err != nil {
			return nil, err
		}
	}
	if o.Acquire == nil {
		return nil, fmt.Errorf("provider %q: %w", name, errNilAcquire)
	}

	acq, err := o.Acquire(ctx, []solution.PluginDependency{dep})
	if err != nil {
		acq.Release()
		return nil, fmt.Errorf("provider %q: %w", name, err)
	}
	if err := plugin.CheckAcquisition(acq, 1); err != nil {
		acq.Release()
		return nil, fmt.Errorf("provider %q: %w", name, err)
	}

	pinned := acq.Deps[0]
	p, ok := o.Shared.GetExternal(name,
		provider.WithCatalogName(pinned.CatalogName()),
		provider.WithVersionOrConstraint(pinned.Version),
	)
	if !ok {
		acq.Release()
		return nil, fmt.Errorf("provider %q (catalog %q, version %q): %w",
			name, pinned.CatalogName(), pinned.Version, ErrProviderNotFound)
	}
	return &AcquiredProvider{Provider: p, Dep: pinned, release: acq.Release}, nil
}

// providerDependencyFor builds the unbound dependency for a classified
// provider name that the host does not provide.
func providerDependencyFor(cl providerdeps.Class, allowChain bool) (solution.PluginDependency, error) {
	var unavailable error
	switch cl.Kind {
	case providerdeps.KindImplicit:
		dep := cl.Suggestion()
		dep.Catalog = official.CatalogName
		return dep, nil
	case providerdeps.KindUnknown:
		unavailable = ErrProviderNotFound
	case providerdeps.KindProvidersDisabled:
		unavailable = official.ErrProvidersDisabled
	case providerdeps.KindCatalogDisabled:
		unavailable = official.ErrCatalogDisabled
	case providerdeps.KindHost, providerdeps.KindDeclared, providerdeps.KindStrictUndeclared:
		// Not produced for a non-host name classified without a solution or
		// strict mode.
		return solution.PluginDependency{}, fmt.Errorf("provider %q: unexpected classification %d: %w", cl.Name, cl.Kind, ErrProviderNotFound)
	}
	if !allowChain {
		return solution.PluginDependency{}, fmt.Errorf("provider %q: %w", cl.Name, unavailable)
	}
	// Catalogless: resolves through the configured catalog chain. A disabled
	// official name is treated as a plain short name, so its official
	// default version does not apply.
	return solution.PluginDependency{Name: cl.Name, Kind: solution.PluginKindProvider, Version: provider.VersionLatest}, nil
}
