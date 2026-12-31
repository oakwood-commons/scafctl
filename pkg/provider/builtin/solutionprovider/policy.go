// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package solutionprovider

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/oakwood-commons/scafctl/pkg/catalog"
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
	return plugin.IsProviderDenied(policy, provName, source)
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
			art := provider.ArtifactName(p, name)
			_, src := provider.InfoFromInstance(name, p)
			if !IsProviderDenied(opts.DenyPolicy, name, src) && (art == name || !IsProviderDenied(opts.DenyPolicy, art, src)) {
				_ = fallbackReg.Register(plugin.WrapAPISandboxedProvider(p))
			}
		}
	}
	if opts.ParentExecution != nil {
		for _, p := range opts.ParentExecution.List() {
			if p == nil || p.Descriptor() == nil {
				continue
			}
			name := p.Descriptor().Name
			art := provider.ArtifactName(p, name)
			_, src, _ := opts.ParentExecution.ProviderInfo(name)
			if !IsProviderDenied(opts.DenyPolicy, name, src) && (art == name || !IsProviderDenied(opts.DenyPolicy, art, src)) {
				_ = fallbackReg.Register(plugin.WrapAPISandboxedProvider(p))
			}
		}
	}

	srcOfficial := opts.OfficialProviders
	if srcOfficial == nil && opts.Config != nil && opts.Config.Settings.DisableOfficialProviders {
		srcOfficial = official.NewRegistryFrom(nil)
	}
	filteredOfficial := FilterOfficialProvidersForPolicy(srcOfficial, opts.DenyPolicy)
	isAPI := runmode.FromContext(ctx) == runmode.API

	policy := &ChildRuntimePolicy{
		FallbackRegistry:          fallbackReg,
		FallbackOfficialProviders: filteredOfficial,
		FallbackFetcher:           opts.PluginFetcher,
		ServerPool:                opts.ServerPool,
		PoolRegistry:              opts.ProviderRegistry,
		CompositeRegistry:         opts.CompositeRegistry,
		CheckDependency: func(dep solution.PluginDependency, alreadyCached bool) error {
			if provider.IsBuiltinProviderDependency(string(dep.PluginKind()), dep.ArtifactName(), dep.CatalogName(), dep.HasBuilt(), dep.HasRegistry()) {
				if opts.DenyPolicy != nil && (IsProviderDenied(opts.DenyPolicy, dep.ArtifactName(), provider.SourceBuiltin) ||
					(dep.LocalName() != "" && dep.LocalName() != dep.ArtifactName() && IsProviderDenied(opts.DenyPolicy, dep.LocalName(), provider.SourceBuiltin))) {
					return fmt.Errorf("plugin %q: %w", dep.DisplayName(), plugin.ErrPluginDenied)
				}
				return nil
			}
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
			art := provider.ArtifactName(p, name)
			_, src := provider.InfoFromInstance(name, p)
			if IsProviderDenied(opts.DenyPolicy, name, src) || (art != name && IsProviderDenied(opts.DenyPolicy, art, src)) {
				return nil, fmt.Errorf("plugin %q: %w", art, plugin.ErrPluginDenied)
			}
			return plugin.WrapAPISandboxedProvider(p), nil
		},
	}

	ctx = WithChildRuntimePolicy(ctx, policy)
	return ctx, trackerRelease
}

// ErrProviderPolicy indicates that a built-in or plugin provider was blocked
// by the runtime providers allowlist/denylist configuration.
var ErrProviderPolicy = errors.New("provider blocked by policy")

// RuntimeProviderPolicy evaluates the top-level providers configuration
// (allowed, denied, allowedCatalogs, allowExternal) across CLI commands,
// nested solution provider executions, and MCP tools.
type RuntimeProviderPolicy struct {
	cfg             config.ProvidersPolicyConfig
	denyPolicy      *plugin.DenyPolicy
	allowedRaw      []string
	allowedCatalogs []string
	catalogIdx      *catalogindex.Index
	allowExternal   bool
	officialReg     *official.Registry
}

// ResolveRuntimeProviderPolicy constructs the active RuntimeProviderPolicy from
// context and application configuration. Fails closed when configuration
// failed to load (config.LoadErrorFromContext) or when the providers section
// fails validation. Returns (nil, nil) when no provider restrictions are active.
func ResolveRuntimeProviderPolicy(
	ctx context.Context,
	appCfg *config.Config,
	officialReg *official.Registry,
) (*RuntimeProviderPolicy, error) {
	if ctx != nil {
		if appCfg == nil {
			appCfg = config.FromContext(ctx)
		}
		if officialReg == nil {
			officialReg = official.RegistryFromContext(ctx)
		}
	}
	if err := config.CheckProviderConfigLoad(ctx, appCfg); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrProviderPolicy, err)
	}
	if appCfg == nil || !appCfg.Providers.HasRestrictions() {
		return nil, nil
	}

	rawDenied := appCfg.Providers.Denied
	if rawDenied == nil {
		rawDenied = []string{}
	}
	denyPolicy, err := plugin.BuildDenyPolicy(rawDenied, appCfg.Providers.Allowed)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrProviderPolicy, err)
	}

	var catIdx *catalogindex.Index
	if ctx != nil {
		catIdx = catalogindex.FromContext(ctx)
	}
	catIdx = catIdx.Layer(catalogindex.FromConfig(appCfg).WithAllowed(appCfg.Providers.AllowedCatalogs))

	effOfficial := officialReg
	if appCfg.Settings.DisableOfficialProviders {
		effOfficial = official.NewRegistryFrom(nil)
	} else if effOfficial == nil {
		effOfficial = official.NewRegistry()
	}

	return &RuntimeProviderPolicy{
		cfg:             appCfg.Providers,
		denyPolicy:      denyPolicy,
		allowedRaw:      slices.Clone(appCfg.Providers.Allowed),
		allowedCatalogs: slices.Clone(appCfg.Providers.AllowedCatalogs),
		catalogIdx:      catIdx,
		allowExternal:   appCfg.Providers.IsAllowExternal(),
		officialReg:     effOfficial,
	}, nil
}

// HasRestrictions reports whether any provider policy rule is active.
func (p *RuntimeProviderPolicy) HasRestrictions() bool {
	return p != nil && p.cfg.HasRestrictions()
}

// AllowedCatalogs returns a copy of the configured provider catalog allowlist.
func (p *RuntimeProviderPolicy) AllowedCatalogs() []string {
	if p == nil || len(p.allowedCatalogs) == 0 {
		return nil
	}
	return slices.Clone(p.allowedCatalogs)
}

// DenyPolicy returns the underlying plugin DenyPolicy.
func (p *RuntimeProviderPolicy) DenyPolicy() *plugin.DenyPolicy {
	if p == nil {
		return nil
	}
	return p.denyPolicy
}

// CheckProvider verifies whether provName with provenance source is permitted.
func (p *RuntimeProviderPolicy) CheckProvider(provName, source string) error {
	if !p.HasRestrictions() || provName == "" {
		return nil
	}

	isBuiltin := source == provider.SourceBuiltin || (source == "" && provider.IsBuiltinProvider(provName))
	if isBuiltin {
		if IsProviderDenied(p.denyPolicy, provName, provider.SourceBuiltin) {
			return fmt.Errorf(
				"%w: %w: provider %q is denied by provider policy (%s)",
				ErrProviderPolicy, plugin.ErrPluginDenied, provName, p.cfg.EffectiveDeniedSource(),
			)
		}
		if len(p.allowedRaw) > 0 {
			allowed := plugin.MatchesAllowedPlugins(p.allowedRaw, provider.SourceBuiltin, provName)
			if !allowed && provider.IsRepatriatedBuiltinProvider(provName) {
				allowed = plugin.MatchesAllowedPlugins(p.allowedRaw, official.CatalogName, provName)
			}
			if !allowed {
				return fmt.Errorf(
					"%w: %w: provider %q is not in the allowed provider list (%s)",
					ErrProviderPolicy, plugin.ErrPluginNotAllowed, provName, p.cfg.EffectiveAllowedSource(),
				)
			}
		}
		return nil
	}

	cat := ""
	if source != "" && source != provider.SourcePlugin && source != provider.SourceBuiltin {
		cat = source
	}

	if (cat != "" && p.denyPolicy.IsDenied(cat, provName)) || p.denyPolicy.IsDenied("", provName) {
		return fmt.Errorf(
			"%w: %w: provider %q is denied by provider policy (%s)",
			ErrProviderPolicy, plugin.ErrPluginDenied, provName, p.cfg.EffectiveDeniedSource(),
		)
	}

	isOfficial := (strings.EqualFold(cat, official.CatalogName) || (cat == "" && source == "")) &&
		p.officialReg != nil && p.officialReg.Has(provName)
	if !p.allowExternal && !isOfficial {
		return fmt.Errorf(
			"%w: %w: external provider %q is disabled by provider policy (%s)",
			ErrProviderPolicy, plugin.ErrExternalDisabled, provName, p.cfg.EffectiveAllowExternalSource(),
		)
	}

	if len(p.allowedCatalogs) > 0 && cat != "" {
		if err := p.catalogIdx.CheckAllowed(cat); err != nil {
			return fmt.Errorf(
				"%w: %w: provider %q from catalog %q is not in the allowed catalog list (%s)",
				ErrProviderPolicy, plugin.ErrPluginNotAllowed, provName, cat, p.cfg.EffectiveAllowedCatalogsSource(),
			)
		}
	}

	// When source is non-empty (e.g. SourcePlugin from a loaded instance) and
	// catalog provenance is missing, fail closed if catalog-specific rules are
	// active. When source == "" (preliminary check prior to catalog resolution),
	// defer catalog-specific checks to candidate/fetched validation.
	if cat == "" && source != "" && p.requiresCatalogProvenance() {
		return fmt.Errorf(
			"%w: %w: provider %q resolved without catalog provenance",
			ErrProviderPolicy, plugin.ErrPluginNotAllowed, provName,
		)
	}

	if len(p.allowedRaw) > 0 {
		switch {
		case cat != "":
			if !plugin.MatchesAllowedPlugins(p.allowedRaw, cat, provName) {
				return fmt.Errorf(
					"%w: %w: provider %q is not in the allowed provider list (%s)",
					ErrProviderPolicy, plugin.ErrPluginNotAllowed, provName, p.cfg.EffectiveAllowedSource(),
				)
			}
		case source == "":
			if !matchesAnyCatalogAllowed(p.allowedRaw, provName) {
				return fmt.Errorf(
					"%w: %w: provider %q is not in the allowed provider list (%s)",
					ErrProviderPolicy, plugin.ErrPluginNotAllowed, provName, p.cfg.EffectiveAllowedSource(),
				)
			}
		default:
			if !plugin.MatchesAllowedPlugins(p.allowedRaw, "", provName) {
				return fmt.Errorf(
					"%w: %w: provider %q is not in the allowed provider list (%s)",
					ErrProviderPolicy, plugin.ErrPluginNotAllowed, provName, p.cfg.EffectiveAllowedSource(),
				)
			}
		}
	}

	return nil
}

// CheckPluginDirLoading rejects directory-based plugin discovery when provider
// policy restrictions are active, because arbitrary executables in a plugin
// directory have no verified artifact identity or catalog provenance prior to
// process execution.
func (p *RuntimeProviderPolicy) CheckPluginDirLoading(dirs []string) error {
	if !p.HasRestrictions() || len(dirs) == 0 {
		return nil
	}
	if !p.allowExternal {
		return fmt.Errorf(
			"%w: %w: --plugin-dir cannot be used when external providers are disabled by provider policy (%s)",
			ErrProviderPolicy, plugin.ErrExternalDisabled, p.cfg.EffectiveAllowExternalSource(),
		)
	}
	sentinel := plugin.ErrPluginNotAllowed
	source := p.activePolicySourceSummary()
	if len(p.allowedRaw) == 0 && len(p.allowedCatalogs) == 0 && len(p.cfg.Denied) > 0 {
		sentinel = plugin.ErrPluginDenied
	}
	return fmt.Errorf(
		"%w: %w: --plugin-dir cannot load unverified directory plugins while provider policy restrictions are active (%s)",
		ErrProviderPolicy, sentinel, source,
	)
}

func (p *RuntimeProviderPolicy) activePolicySourceSummary() string {
	var sources []string
	add := func(s string) {
		if s != "" && !slices.Contains(sources, s) {
			sources = append(sources, s)
		}
	}
	if len(p.allowedRaw) > 0 {
		add(p.cfg.EffectiveAllowedSource())
	}
	if len(p.cfg.Denied) > 0 {
		add(p.cfg.EffectiveDeniedSource())
	}
	if len(p.allowedCatalogs) > 0 {
		add(p.cfg.EffectiveAllowedCatalogsSource())
	}
	if !p.allowExternal {
		add(p.cfg.EffectiveAllowExternalSource())
	}
	if len(sources) == 0 {
		return "providers"
	}
	return strings.Join(sources, ", ")
}

// CheckProviderInstance verifies whether a concrete provider.Provider instance
// is permitted by the runtime policy, honoring underlying artifact identity
// when a child solution aliases an authorized plugin provider while still
// enforcing denylist rules against the local alias name.
func (p *RuntimeProviderPolicy) CheckProviderInstance(prov provider.Provider) error {
	if !p.HasRestrictions() || prov == nil || prov.Descriptor() == nil {
		return nil
	}
	localName := prov.Descriptor().Name
	artName := localName
	if ap, ok := prov.(interface{ ProviderArtifactName() string }); ok {
		if underlying := ap.ProviderArtifactName(); underlying != "" {
			artName = underlying
		}
	}
	_, src := provider.InfoFromInstance(artName, prov)
	if src == "" && !provider.IsBuiltinProvider(artName) {
		src = provider.SourcePlugin
	}
	if localName != "" && localName != artName {
		cat := ""
		if src != "" && src != provider.SourcePlugin && src != provider.SourceBuiltin {
			cat = src
		}
		if (cat != "" && p.denyPolicy.IsDenied(cat, localName)) || p.denyPolicy.IsDenied("", localName) {
			return fmt.Errorf(
				"%w: %w: provider %q is denied by provider policy (%s)",
				ErrProviderPolicy, plugin.ErrPluginDenied, localName, p.cfg.EffectiveDeniedSource(),
			)
		}
	}
	return p.CheckProvider(artName, src)
}

// CheckPluginDependency verifies whether a provider PluginDependency may be
// resolved and loaded under the active runtime policy. Non-provider plugin
// kinds (such as auth-handler) are ignored here.
func (p *RuntimeProviderPolicy) CheckPluginDependency(dep solution.PluginDependency) error {
	if !p.HasRestrictions() {
		return nil
	}
	if dep.Kind != "" && dep.Kind != solution.PluginKindProvider {
		return nil
	}

	artName := dep.ArtifactName()
	localName := dep.LocalName()
	disp := dep.DisplayName()
	if disp == "" {
		disp = artName
	}
	if provider.IsBuiltinProviderDependency(string(dep.PluginKind()), artName, dep.CatalogName(), dep.HasBuilt(), dep.HasRegistry()) {
		if localName != "" && localName != artName && p.denyPolicy.IsDenied("", localName) {
			return fmt.Errorf(
				"%w: %w: provider %q is denied by provider policy (%s)",
				ErrProviderPolicy, plugin.ErrPluginDenied, localName, p.cfg.EffectiveDeniedSource(),
			)
		}
		return p.CheckProvider(artName, provider.SourceBuiltin)
	}
	cat := dep.CatalogName()
	effCat := cat
	switch {
	case effCat != "":
	case dep.HasBuilt():
		effCat = catalog.LocalCatalogName
	case dep.HasRegistry():
		if p.catalogIdx != nil {
			if alias, ok := p.catalogIdx.AliasForRegistry(dep.Registry()); ok {
				effCat = alias
			}
		}
	}

	if (effCat != "" && (p.denyPolicy.IsDenied(effCat, artName) || (localName != "" && localName != artName && p.denyPolicy.IsDenied(effCat, localName)))) ||
		p.denyPolicy.IsDenied("", artName) ||
		(localName != "" && localName != artName && p.denyPolicy.IsDenied("", localName)) {
		return fmt.Errorf(
			"%w: %w: provider %q is denied by provider policy (%s)",
			ErrProviderPolicy, plugin.ErrPluginDenied, disp, p.cfg.EffectiveDeniedSource(),
		)
	}

	unresolvedChain := effCat == "" && !dep.HasRegistry() && !dep.HasBuilt()
	isOfficial := (strings.EqualFold(effCat, official.CatalogName) || unresolvedChain) &&
		p.officialReg != nil && p.officialReg.Has(artName)
	if !p.allowExternal && !isOfficial {
		return fmt.Errorf(
			"%w: %w: external provider plugin %q is disabled by provider policy (%s)",
			ErrProviderPolicy, plugin.ErrExternalDisabled, disp, p.cfg.EffectiveAllowExternalSource(),
		)
	}

	if len(p.allowedCatalogs) > 0 && effCat != "" {
		if err := p.catalogIdx.CheckAllowed(effCat); err != nil {
			return fmt.Errorf(
				"%w: %w: provider plugin %q from catalog %q is not in the allowed catalog list (%s)",
				ErrProviderPolicy, plugin.ErrPluginNotAllowed, disp, effCat, p.cfg.EffectiveAllowedCatalogsSource(),
			)
		}
	}

	if effCat == "" && !unresolvedChain && p.requiresCatalogProvenance() {
		return fmt.Errorf(
			"%w: %w: provider %q is not in the allowed provider list (%s)",
			ErrProviderPolicy, plugin.ErrPluginNotAllowed, disp, p.activePolicySourceSummary(),
		)
	}

	if len(p.allowedRaw) > 0 {
		switch {
		case effCat != "":
			if !plugin.MatchesAllowedPlugins(p.allowedRaw, effCat, artName) {
				return fmt.Errorf(
					"%w: %w: provider %q is not in the allowed provider list (%s)",
					ErrProviderPolicy, plugin.ErrPluginNotAllowed, disp, p.cfg.EffectiveAllowedSource(),
				)
			}
		case unresolvedChain:
			if !matchesAnyCatalogAllowed(p.allowedRaw, artName) {
				return fmt.Errorf(
					"%w: %w: provider %q is not in the allowed provider list (%s)",
					ErrProviderPolicy, plugin.ErrPluginNotAllowed, disp, p.cfg.EffectiveAllowedSource(),
				)
			}
		default:
			if !plugin.MatchesAllowedPlugins(p.allowedRaw, "", artName) {
				return fmt.Errorf(
					"%w: %w: provider %q is not in the allowed provider list (%s)",
					ErrProviderPolicy, plugin.ErrPluginNotAllowed, disp, p.cfg.EffectiveAllowedSource(),
				)
			}
		}
	}

	return nil
}

// CheckFetchedPlugin verifies a fetched provider plugin result once its
// concrete source catalog is known.
func (p *RuntimeProviderPolicy) CheckFetchedPlugin(dep solution.PluginDependency, res plugin.FetchResult) error {
	if !p.HasRestrictions() {
		return nil
	}
	kind := res.Kind
	if kind == "" {
		kind = dep.Kind
	}
	if kind != "" && kind != solution.PluginKindProvider {
		return nil
	}
	verified := dep
	if verified.LocalName() == "" && verified.ArtifactName() == "" && !verified.HasRegistry() {
		verified = solution.PluginDependency{
			Name:     res.Name,
			Kind:     dep.Kind,
			Version:  dep.Version,
			Catalog:  dep.Catalog,
			Defaults: dep.Defaults,
			Source:   dep.Source,
		}
	}
	if res.Catalog == provider.SourceBuiltin && !verified.HasBuilt() && !verified.HasRegistry() && provider.IsBuiltinProvider(verified.ArtifactName()) {
		if ln := verified.LocalName(); ln != "" && ln != verified.ArtifactName() && p.denyPolicy.IsDenied("", ln) {
			return fmt.Errorf(
				"%w: %w: provider %q is denied by provider policy (%s)",
				ErrProviderPolicy, plugin.ErrPluginDenied, ln, p.cfg.EffectiveDeniedSource(),
			)
		}
		return p.CheckProvider(verified.ArtifactName(), provider.SourceBuiltin)
	}
	wantCat := verified.CatalogName()
	if wantCat != "" && res.Catalog != "" && !strings.EqualFold(wantCat, res.Catalog) {
		actualDep := verified
		actualDep.Catalog = res.Catalog
		if err := p.CheckPluginDependency(actualDep); err != nil {
			return err
		}
		disp := verified.DisplayName()
		if disp == "" {
			disp = res.Name
		}
		return fmt.Errorf(
			"%w: %w: provider plugin %q resolved from catalog %q instead of declared catalog %q",
			ErrProviderPolicy, plugin.ErrPluginNotAllowed, disp, res.Catalog, wantCat,
		)
	}
	if res.Catalog != "" && wantCat == "" {
		verified.Catalog = res.Catalog
	}
	if err := p.CheckPluginDependency(verified); err != nil {
		return err
	}
	if res.Name != "" && res.Name != verified.ArtifactName() {
		if err := p.CheckPluginDependency(solution.PluginDependency{
			Name:    res.Name,
			Catalog: verified.CatalogName(),
			Kind:    kind,
			Version: res.Version,
		}); err != nil {
			return err
		}
	}
	if verified.CatalogName() == "" && p.requiresCatalogProvenance() {
		disp := verified.DisplayName()
		if disp == "" {
			disp = res.Name
		}
		return fmt.Errorf(
			"%w: %w: provider plugin %q resolved without catalog provenance",
			ErrProviderPolicy, plugin.ErrPluginNotAllowed, disp,
		)
	}
	return nil
}

func (p *RuntimeProviderPolicy) requiresCatalogProvenance() bool {
	if len(p.allowedCatalogs) > 0 {
		return true
	}
	for _, entry := range p.cfg.Denied {
		if strings.Contains(entry, "/") {
			return true
		}
	}
	if len(p.allowedRaw) > 0 {
		for _, entry := range p.allowedRaw {
			if !strings.Contains(entry, "/") {
				return false
			}
		}
		return true
	}
	return false
}

func matchesAnyCatalogAllowed(allowedRaw []string, artName string) bool {
	for _, entry := range allowedRaw {
		if idx := strings.IndexByte(entry, '/'); idx >= 0 {
			plug := entry[idx+1:]
			if plug == "*" || plug == artName {
				return true
			}
			continue
		}
		if entry == artName {
			return true
		}
	}
	return false
}

// FilterRegistry returns a new provider.Registry containing only providers from
// src permitted by p, leaving src unmodified.
func (p *RuntimeProviderPolicy) FilterRegistry(src *provider.Registry) *provider.Registry {
	if !p.HasRestrictions() || src == nil {
		return src
	}
	dst := provider.NewRegistry(provider.WithAllowOverwrite(true))
	for _, prov := range src.ListProviders() {
		if prov == nil || prov.Descriptor() == nil {
			continue
		}
		if err := p.CheckProviderInstance(prov); err == nil {
			_ = dst.Register(prov)
		}
	}
	return dst
}

// FilterOfficialRegistry returns an official.Registry containing only official
// providers permitted by p, preserving a nil or explicitly empty registry when
// official providers are disabled.
func (p *RuntimeProviderPolicy) FilterOfficialRegistry(src *official.Registry) *official.Registry {
	if !p.HasRestrictions() {
		return src
	}
	if src == nil {
		src = p.officialReg
	}
	if src == nil {
		return official.NewRegistryFrom(nil)
	}
	allowed := make([]official.Provider, 0, src.Len())
	for _, name := range src.Names() {
		op, ok := src.Get(name)
		if !ok {
			continue
		}
		if err := p.CheckPluginDependency(op.ToPluginDependency()); err == nil {
			allowed = append(allowed, op)
		}
	}
	return official.NewRegistryFrom(allowed)
}

// AttachRuntimeProviderChildPolicy attaches or composes a ChildRuntimePolicy on
// ctx so nested solution provider executions inherit the active provider
// allowlist and denylist restrictions.
func AttachRuntimeProviderChildPolicy(
	ctx context.Context,
	runtimePolicy *RuntimeProviderPolicy,
	baseReg *provider.Registry,
	officialReg *official.Registry,
	fetcher *plugin.Fetcher,
) (context.Context, func()) {
	noop := func() {}
	if !runtimePolicy.HasRestrictions() {
		return ctx, noop
	}

	var trackerRelease func()
	if ChildClientTrackerFromContext(ctx) == nil {
		tracker := NewChildClientTracker()
		ctx = WithChildClientTracker(ctx, tracker)
		trackerRelease = tracker.Close
	} else {
		trackerRelease = noop
	}

	if existing := ChildRuntimePolicyFromContext(ctx); existing != nil {
		composed := *existing
		prevCheckProv := existing.CheckProvider
		composed.CheckProvider = func(name, source string) error {
			if err := runtimePolicy.CheckProvider(name, source); err != nil {
				return err
			}
			if prevCheckProv != nil {
				return prevCheckProv(name, source)
			}
			return nil
		}
		prevCheckDep := existing.CheckDependency
		composed.CheckDependency = func(dep solution.PluginDependency, alreadyCached bool) error {
			if err := runtimePolicy.CheckPluginDependency(dep); err != nil {
				return err
			}
			if prevCheckDep != nil {
				return prevCheckDep(dep, alreadyCached)
			}
			return nil
		}
		prevCheckFetched := existing.CheckFetched
		composed.CheckFetched = func(dep solution.PluginDependency, res plugin.FetchResult) error {
			if err := runtimePolicy.CheckFetchedPlugin(dep, res); err != nil {
				return err
			}
			if prevCheckFetched != nil {
				return prevCheckFetched(dep, res)
			}
			return nil
		}
		prevFilter := existing.FilterAndWrap
		composed.FilterAndWrap = func(prov provider.Provider) (provider.Provider, error) {
			if err := runtimePolicy.CheckProviderInstance(prov); err != nil {
				return nil, err
			}
			if prevFilter != nil {
				return prevFilter(prov)
			}
			return prov, nil
		}
		if composed.FallbackRegistry != nil {
			composed.FallbackRegistry = runtimePolicy.FilterRegistry(composed.FallbackRegistry)
		}
		if composed.FallbackOfficialProviders != nil {
			composed.FallbackOfficialProviders = runtimePolicy.FilterOfficialRegistry(composed.FallbackOfficialProviders)
		} else if officialReg != nil || runtimePolicy.officialReg != nil {
			composed.FallbackOfficialProviders = runtimePolicy.FilterOfficialRegistry(officialReg)
		}
		return WithChildRuntimePolicy(ctx, &composed), trackerRelease
	}

	childPolicy := &ChildRuntimePolicy{
		FallbackRegistry:          runtimePolicy.FilterRegistry(baseReg),
		FallbackOfficialProviders: runtimePolicy.FilterOfficialRegistry(officialReg),
		FallbackFetcher:           fetcher,
		CheckProvider:             runtimePolicy.CheckProvider,
		CheckDependency: func(dep solution.PluginDependency, _ bool) error {
			return runtimePolicy.CheckPluginDependency(dep)
		},
		CheckFetched: runtimePolicy.CheckFetchedPlugin,
		FilterAndWrap: func(prov provider.Provider) (provider.Provider, error) {
			if err := runtimePolicy.CheckProviderInstance(prov); err != nil {
				return nil, err
			}
			return prov, nil
		},
	}
	return WithChildRuntimePolicy(ctx, childPolicy), trackerRelease
}
