// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package solutionprovider

import (
	"context"
	"fmt"

	"github.com/oakwood-commons/scafctl/pkg/catalog/catalogindex"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/official"
	"github.com/oakwood-commons/scafctl/pkg/runmode"
	"github.com/oakwood-commons/scafctl/pkg/solution"
)

// ParentExecutionProviders exposes the resolved parent execution providers and
// their provenance so child runtime policy construction can seed non-denied,
// sandboxed parent providers without depending on API handler types.
type ParentExecutionProviders interface {
	List() []provider.Provider
	ProviderInfo(name string) (version, source string, ok bool)
}

// APIChildPolicyOptions supplies host server dependencies to AttachAPIChildRuntimePolicy.
type APIChildPolicyOptions struct {
	Config            *config.Config
	ProviderRegistry  *provider.Registry
	CompositeRegistry *provider.CompositeRegistry
	OfficialProviders *official.Registry
	PluginFetcher     *plugin.Fetcher
	PluginPool        any
	ServerPool        ChildAcquirePool
	ParentExecution   ParentExecutionProviders
	DenyPolicy        *plugin.DenyPolicy
}

// IsProviderDenied reports whether provName resolved from source is blocked by policy.
func IsProviderDenied(policy *plugin.DenyPolicy, provName, source string) bool {
	if policy == nil || provName == "" {
		return false
	}
	if source != "" && source != provider.SourceBuiltin && source != provider.SourcePlugin && source != "local" {
		return policy.IsDenied(source, provName)
	}
	if provider.IsBuiltinProvider(provName) {
		return policy.IsDenied("", provName)
	}
	return policy.IsDenied(official.CatalogName, provName)
}

// FilterOfficialProvidersForPolicy returns an official provider registry with
// entries denied by denyPolicy removed.
func FilterOfficialProvidersForPolicy(srcReg *official.Registry, denyPolicy *plugin.DenyPolicy) *official.Registry {
	if srcReg == nil {
		srcReg = official.NewRegistry()
	}
	if denyPolicy == nil {
		return srcReg
	}
	allowed := make([]official.Provider, 0, srcReg.Len())
	for _, name := range srcReg.Names() {
		if IsProviderDenied(denyPolicy, name, official.CatalogName) {
			continue
		}
		if op, ok := srcReg.Get(name); ok {
			allowed = append(allowed, op)
		}
	}
	return official.NewRegistryFrom(allowed)
}

// AttachAPIChildRuntimePolicy constructs and attaches a ChildRuntimePolicy
// enforcing deny lists, catalog/plugin allowlists, pool reference acquisition,
// and API provider sandboxing across nested solution executions.
func AttachAPIChildRuntimePolicy(ctx context.Context, opts APIChildPolicyOptions) (context.Context, func()) {
	var trackerRelease func()
	if ChildClientTrackerFromContext(ctx) == nil {
		tracker := NewChildClientTracker()
		ctx = WithChildClientTracker(ctx, tracker)
		trackerRelease = tracker.Close
	}

	type poolOwnerChecker interface {
		OwnsProviderInstance(p provider.Provider) (solution.PluginDependency, bool)
	}
	var poolOwners poolOwnerChecker
	if opts.PluginPool != nil {
		poolOwners, _ = opts.PluginPool.(poolOwnerChecker)
	}

	fallbackReg := provider.NewRegistry(provider.WithAllowOverwrite(true))
	if opts.ProviderRegistry != nil {
		for _, p := range opts.ProviderRegistry.ListProviders() {
			if p == nil || p.Descriptor() == nil {
				continue
			}
			if poolOwners != nil {
				if _, ownedByPool := poolOwners.OwnsProviderInstance(p); ownedByPool {
					continue
				}
			}
			name := p.Descriptor().Name
			_, src := provider.InfoFromInstance(name, p)
			if !IsProviderDenied(opts.DenyPolicy, name, src) {
				_ = fallbackReg.Register(plugin.WrapAPISandboxedProvider(p))
			}
		}
	}
	if opts.ParentExecution != nil {
		for _, p := range opts.ParentExecution.List() {
			if p == nil || p.Descriptor() == nil {
				continue
			}
			_, src, _ := opts.ParentExecution.ProviderInfo(p.Descriptor().Name)
			if !IsProviderDenied(opts.DenyPolicy, p.Descriptor().Name, src) {
				_ = fallbackReg.Register(plugin.WrapAPISandboxedProvider(p))
			}
		}
	}

	filteredOfficial := FilterOfficialProvidersForPolicy(opts.OfficialProviders, opts.DenyPolicy)
	isAPI := runmode.FromContext(ctx) == runmode.API

	policy := &ChildRuntimePolicy{
		FallbackRegistry:          fallbackReg,
		FallbackOfficialProviders: filteredOfficial,
		FallbackFetcher:           opts.PluginFetcher,
		ServerPool:                opts.ServerPool,
		PoolRegistry:              opts.ProviderRegistry,
		CompositeRegistry:         opts.CompositeRegistry,
		CheckDependency: func(dep solution.PluginDependency, alreadyCached bool) error {
			cat := dep.CatalogName()
			if cat == "" {
				cat = official.CatalogName
			}
			if opts.DenyPolicy != nil && (opts.DenyPolicy.IsDenied(cat, dep.ArtifactName()) || opts.DenyPolicy.IsDenied(cat, dep.LocalName())) {
				return fmt.Errorf("plugin %q: %w", dep.DisplayName(), plugin.ErrPluginDenied)
			}
			if !alreadyCached && isAPI && opts.Config != nil {
				if !opts.Config.APIServer.Plugins.AllowExternal {
					return fmt.Errorf("plugin %q: %w", dep.DisplayName(), plugin.ErrExternalDisabled)
				}
				if allowedCats := opts.Config.APIServer.Plugins.AllowedCatalogs; len(allowedCats) > 0 {
					if err := catalogindex.FromConfig(nil).WithAllowed(allowedCats).CheckAllowed(cat); err != nil {
						return fmt.Errorf("plugin %q: %w: %w", dep.DisplayName(), plugin.ErrPluginNotAllowed, err)
					}
				}
				allowed := opts.Config.APIServer.Plugins.AllowedPlugins
				if len(allowed) > 0 &&
					!plugin.MatchesAllowedPlugins(allowed, cat, dep.ArtifactName()) &&
					!plugin.MatchesAllowedPlugins(allowed, cat, dep.LocalName()) {
					return fmt.Errorf("plugin %q: %w", dep.DisplayName(), plugin.ErrPluginNotAllowed)
				}
			}
			return nil
		},
		FilterAndWrap: func(p provider.Provider) (provider.Provider, error) {
			if p == nil || p.Descriptor() == nil {
				return p, nil
			}
			name := p.Descriptor().Name
			_, src := provider.InfoFromInstance(name, p)
			if IsProviderDenied(opts.DenyPolicy, name, src) {
				return nil, fmt.Errorf("plugin %q: %w", name, plugin.ErrPluginDenied)
			}
			return plugin.WrapAPISandboxedProvider(p), nil
		},
	}

	ctx = WithChildRuntimePolicy(ctx, policy)
	return ctx, trackerRelease
}
