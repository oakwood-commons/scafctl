// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/oakwood-commons/scafctl/pkg/catalog/catalogindex"
	"github.com/oakwood-commons/scafctl/pkg/celexp"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/solutionprovider"
	provdetail "github.com/oakwood-commons/scafctl/pkg/provider/detail"
	"github.com/oakwood-commons/scafctl/pkg/provider/official"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/inspect"
	"github.com/oakwood-commons/scafctl/pkg/solution/prepare"
)

func (s *Server) activeProviderConfig(ctx ...context.Context) *config.Config {
	if s == nil {
		return nil
	}
	if len(ctx) > 0 && ctx[0] != nil {
		if cfg := config.FromContext(ctx[0]); cfg != nil && (s.cfgReloader == nil || cfg != s.config) {
			return cfg
		}
	}
	if s.cfgReloader != nil {
		if cfg := s.cfgReloader.Config(); cfg != nil {
			return cfg
		}
	}
	if s.config != nil {
		return s.config
	}
	if s.ctx != nil {
		return config.FromContext(s.ctx)
	}
	return nil
}

func (s *Server) isOfficialProvidersDisabled(ctx ...context.Context) bool {
	cfg := s.activeProviderConfig(ctx...)
	return cfg != nil && cfg.Settings.DisableOfficialProviders
}

func (s *Server) officialProviderRegistry(ctx ...context.Context) *official.Registry {
	if s.isOfficialProvidersDisabled(ctx...) {
		return nil
	}
	if len(ctx) > 0 && ctx[0] != nil {
		if reg := official.RegistryFromContext(ctx[0]); reg != nil {
			return reg
		}
	}
	if s == nil || s.ctx == nil {
		return nil
	}
	return official.RegistryFromContext(s.ctx)
}

func (s *Server) runtimeProviderPolicy(ctx context.Context) (*solutionprovider.RuntimeProviderPolicy, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	hasCallerLoadErr := (s == nil || ctx != s.ctx) && config.LoadErrorFromContext(ctx) != nil
	cfg := s.activeProviderConfig(ctx)
	if s != nil && s.cfgReloader != nil && (config.FromContext(ctx) == nil || config.FromContext(ctx) == s.config) {
		reloadedCfg, loadErr := s.cfgReloader.ConfigWithError()
		if reloadedCfg != nil {
			cfg = reloadedCfg
		}
		if loadErr != nil {
			ctx = config.WithLoadError(ctx, loadErr)
		} else if !hasCallerLoadErr {
			ctx = config.ClearLoadError(ctx)
		}
	}
	return solutionprovider.ResolveRuntimeProviderPolicy(ctx, cfg, s.officialProviderRegistry(ctx))
}

func (s *Server) providerPolicySource(ctx context.Context, name string, prov provider.Provider) string {
	if s != nil && s.pluginPool != nil {
		if _, poolSrc, inPool := s.pluginPool.ProvenanceForProvider(name); inPool && poolSrc != "" && poolSrc != provider.SourcePlugin {
			return poolSrc
		}
	}
	if prov != nil {
		if _, src := provider.InfoFromInstance(name, prov); src != "" {
			return src
		}
		if provider.IsBuiltinProvider(name) {
			return provider.SourceBuiltin
		}
		if officialReg := s.officialProviderRegistry(ctx); officialReg != nil && officialReg.Has(name) {
			return official.CatalogName
		}
		return ""
	}
	if provider.IsBuiltinProvider(name) {
		return provider.SourceBuiltin
	}
	if officialReg := s.officialProviderRegistry(ctx); officialReg != nil && officialReg.Has(name) {
		return official.CatalogName
	}
	return ""
}

func (s *Server) pluginCacheDir() string {
	if s != nil && s.pluginPool != nil {
		if dir := s.pluginPool.CacheDir(); dir != "" {
			return dir
		}
	}
	var name string
	if s != nil {
		name = s.name
	}
	return settings.PluginCacheDirFor(name)
}

func (s *Server) permittedBuiltinNames(ctx context.Context) []string {
	if s == nil || s.registry == nil {
		return nil
	}
	runtimePolicy, polErr := s.runtimeProviderPolicy(ctx)
	if polErr != nil || runtimePolicy == nil || !runtimePolicy.HasRestrictions() {
		return s.registry.List()
	}
	return runtimePolicy.FilterRegistry(s.registry).List()
}

// ensureProvider attempts to auto-resolve a provider that is not yet registered
// by resolving an official, configured-catalog, or locally cached plugin provider
// via the server's plugin pool. On success, returns a non-nil release function
// that the caller must defer.
func (s *Server) ensureProvider(ctx context.Context, name string) (release func(), err error) {
	reqCtx, cancel := s.requestContext(ctx)
	defer cancel()

	officialReg := s.officialProviderRegistry(reqCtx)
	runtimePolicy, policyErr := s.runtimeProviderPolicy(reqCtx)
	if policyErr != nil {
		return nil, policyErr
	}
	if runtimePolicy != nil && runtimePolicy.HasRestrictions() {
		dep, _ := prepare.ResolveProviderDependency(official.WithRegistry(reqCtx, officialReg), name, "")
		if err := runtimePolicy.CheckPluginDependency(dep); err != nil {
			return nil, err
		}
		if allowedCats := runtimePolicy.AllowedCatalogs(); len(allowedCats) > 0 {
			allowedIdx := catalogindex.FromConfig(s.activeProviderConfig(reqCtx)).WithAllowed(allowedCats)
			reqCtx = catalogindex.WithIndex(reqCtx, catalogindex.FromContext(reqCtx).Layer(allowedIdx))
		}
		reqCtx = plugin.WithFetchedPluginCheck(reqCtx, runtimePolicy.CheckFetchedPlugin)
	}

	rel, _, err := s.pluginPool.EnsureProvider(reqCtx, plugin.PoolProviderOptions{
		Name:                   name,
		OfficialRegistry:       officialReg,
		ExcludeOfficialCatalog: s.isOfficialProvidersDisabled(reqCtx),
		BinaryName:             s.name,
		CacheDir:               s.pluginCacheDir(),
	})
	if err == nil && runtimePolicy != nil && runtimePolicy.HasRestrictions() {
		if checkErr := runtimePolicy.CheckProvider(name, s.providerPolicySource(reqCtx, name, nil)); checkErr != nil {
			rel()
			return nil, checkErr
		}
	}
	return rel, err
}

// providerSource classifies a provider as "official", "local" (cached or pooled
// third-party plugin provider), or "builtin".
func (s *Server) providerSource(name string, ctx ...context.Context) string {
	if officialReg := s.officialProviderRegistry(ctx...); officialReg != nil {
		if op, found := officialReg.Get(name); found {
			if s.pluginPool != nil {
				if dep, inPool := s.pluginPool.DependencyForProvider(name); inPool && !sameOfficialDependency(dep, op.ToPluginDependency()) {
					return "local"
				}
			}
			return "official"
		}
	}
	if s != nil && s.pluginPool != nil {
		if _, inPool := s.pluginPool.DependencyForProvider(name); inPool {
			return "local"
		}
	}
	if s != nil && s.registry != nil {
		if prov, ok := s.registry.Get(name); ok {
			if _, isWrapper := prov.(*plugin.ProviderWrapper); isWrapper {
				return "local"
			}
			return "builtin"
		}
	}
	if provider.IsBuiltinProvider(name) {
		return "builtin"
	}
	cacheDir := s.pluginCacheDir()
	cacheKey := plugin.PluginCacheKey(name, solution.PluginKindProvider)
	if binPath, _, found := plugin.NewCache(cacheDir).GetLatestBinary(cacheKey); found {
		if s.isOfficialProvidersDisabled(ctx...) && plugin.IsOfficialCatalogCachePath(binPath) {
			return "builtin"
		}
		return "local"
	}
	return "builtin"
}

// registerProviderTools registers all provider-related MCP tools.
func (s *Server) registerProviderTools() {
	capEnum := append(slices.Clone(providerCapabilityEnumValues), "state", "kubeconfig")

	// list_providers
	listProvidersTool := mcp.NewTool("list_providers",
		mcp.WithDescription("List all available solution providers (e.g. http, static, file, cel, directory, git, github). Solution providers are the building blocks of solutions -- they fetch data, transform values, validate inputs, and execute actions. Provider selection order: (1) prefer deterministic built-in and official providers (http, git, github, directory, file, env, metadata, parameter, cel, validation, oci, cosign) -- typed schemas, cross-platform, and API-compatible; (2) use native workflow control flow (when, forEach, dependsOn) instead of shell if/for loops; (3) reserve 'exec' strictly as the fallback relief valve for external CLIs without a dedicated provider (go, npm, golangci-lint, goreleaser, terraform) -- 'exec' is disabled by default on the API server. Returns name, displayName, description, source, capabilities, authHandler, category, and version for each provider. The 'source' field indicates whether a provider is 'builtin', 'official' (auto-fetched from catalog), or 'local' (installed third-party plugin provider). Unloaded official providers include catalog capabilities and authHandler metadata (enriched from local descriptor cache when available), and cached third-party plugin providers include probed descriptor metadata. To get full input/output schemas, examples, and CLI usage for a specific provider, call get_provider_schema with the provider name."),
		mcp.WithTitleAnnotation("List Providers"),
		mcp.WithToolIcons(toolIcons["provider"]),
		mcp.WithReadOnlyHintAnnotation(true),
		mcp.WithDestructiveHintAnnotation(false),
		mcp.WithIdempotentHintAnnotation(true),
		mcp.WithOpenWorldHintAnnotation(false),
		mcp.WithString("capability",
			mcp.Description("Filter by capability: from, transform, validation, authentication, action, state, kubeconfig"),
			enumOpt(capEnum...),
		),
		mcp.WithString("category",
			mcp.Description("Filter by category"),
		),
	)
	s.addTool(listProvidersTool, s.handleListProviders)

	// get_provider_schema
	getProviderSchemaTool := mcp.NewTool("get_provider_schema",
		mcp.WithDescription("Get comprehensive information about a provider: input schema (properties with types, required/optional, defaults, validation), output schemas per capability, per-operation metadata and write classification, YAML usage examples, CLI usage examples, capabilities, and version info. Pass the optional 'operation' parameter to inspect a single operation's description, capabilities, write classification, input/output schemas, and examples. Works for builtin providers, official plugin providers (cosign, directory, env, exec, git, github, hcl, identity, kubeconfig, metadata, oci, secret, sleep), and locally cached or configured-catalog third-party plugin providers -- plugin providers are resolved on demand and their schemas are cached locally for offline access. ALWAYS call this before writing action or resolver YAML to verify exact field names, types, and which fields are required."),
		mcp.WithTitleAnnotation("Get Provider Schema"),
		mcp.WithToolIcons(toolIcons["provider"]),
		mcp.WithReadOnlyHintAnnotation(true),
		mcp.WithDestructiveHintAnnotation(false),
		mcp.WithIdempotentHintAnnotation(true),
		mcp.WithOpenWorldHintAnnotation(false),
		mcp.WithString("name",
			mcp.Required(),
			mcp.Description("Provider name (e.g., http, static, file, cel, parameter)"),
		),
		mcp.WithString("operation",
			mcp.Description("Optional operation name to return metadata, capabilities, write classification, input/output schemas, and examples for a single operation (e.g., create_issue, get_repo). Omit to return the full provider descriptor including all operations."),
		),
	)
	s.addTool(getProviderSchemaTool, s.handleGetProviderSchema)

	// get_provider_output_shape
	getProviderOutputShapeTool := mcp.NewTool("get_provider_output_shape",
		mcp.WithDescription("Get the output shape (field names, types) for a specific provider and capability. Use this to discover what fields a resolver produces after execution -- essential for writing CEL expressions that reference resolver output. Works for builtin providers, official plugin providers, and locally cached or configured-catalog third-party plugin providers. Returns the output schema for the requested capability, or all capabilities if none specified."),
		mcp.WithTitleAnnotation("Get Provider Output Shape"),
		mcp.WithToolIcons(toolIcons["provider"]),
		mcp.WithReadOnlyHintAnnotation(true),
		mcp.WithDestructiveHintAnnotation(false),
		mcp.WithIdempotentHintAnnotation(true),
		mcp.WithOpenWorldHintAnnotation(false),
		mcp.WithString("name",
			mcp.Required(),
			mcp.Description("Provider name (e.g., http, static, file, cel, exec)"),
		),
		mcp.WithString("capability",
			mcp.Description("Optional capability to filter output schema (from, transform, validation, authentication, action, state, kubeconfig). Omit for all capabilities."),
			enumOpt(capEnum...),
		),
	)
	s.addTool(getProviderOutputShapeTool, s.handleGetProviderOutputShape)

	// run_provider
	runProviderTool := mcp.NewTool("run_provider",
		mcp.WithDescription(fmt.Sprintf(
			"Execute a provider directly and return structured JSON output. "+
				"Providers are the building blocks of %s — they fetch data (http, file, env), "+
				"transform values (cel, static), validate inputs, and perform actions (exec, github, file). "+
				"Use list_providers and get_provider_schema to discover available providers and their input schemas. "+
				"NOTE: Some providers have side effects (e.g., exec runs commands, github creates issues). "+
				"Use dry_run=true to preview what would happen without executing.", s.name,
		)),
		mcp.WithTitleAnnotation("Run Provider"),
		mcp.WithToolIcons(toolIcons["provider"]),
		mcp.WithReadOnlyHintAnnotation(false),
		mcp.WithDestructiveHintAnnotation(true),
		mcp.WithIdempotentHintAnnotation(false),
		mcp.WithOpenWorldHintAnnotation(true),
		mcp.WithString("provider",
			mcp.Required(),
			mcp.Description("Provider name (e.g., http, static, file, cel, exec, github, env)"),
		),
		mcp.WithObject("inputs",
			mcp.Description("Provider input parameters as key-value pairs. Use get_provider_schema to discover required and optional fields."),
		),
		mcp.WithString("capability",
			mcp.Description("Capability to execute. Defaults to the provider's first declared capability."),
			enumOpt(capEnum...),
		),
		mcp.WithBoolean("dry_run",
			mcp.Description("Preview what would happen without executing. Defaults to false."),
		),
		mcp.WithString("expression",
			mcp.Description("Optional CEL expression to filter/transform the provider output before returning. "+
				"The result object is bound to '_' (e.g., '_.data', 'size(_.data)', '_.data.filter(x, x.status == \"open\")'). "+
				"Use this to reduce large outputs to only the fields you need."),
		),
		mcp.WithString("plugin_version",
			mcp.Description("Pin to a specific plugin version or semver constraint (e.g., \"0.5.0\", \"^1.0.0\"). "+
				"Applies to official and third-party plugin providers. When set, a matching version is loaded "+
				"from the local plugin cache or configured catalogs. Without this, the version is "+
				"resolved automatically."),
		),
		mcp.WithString("profile",
			mcp.Description("Optional auth profile to use for this call (e.g., 'work', 'personal'). "+
				"Overrides the session default for this single request. Use auth_set_profile to change the session default."),
		),
	)
	s.addTool(runProviderTool, s.handleRunProvider)
}

// providerItem is a structured response for provider listings.
type providerItem struct {
	Name         string   `json:"name"`
	DisplayName  string   `json:"displayName,omitempty"`
	Description  string   `json:"description,omitempty"`
	Source       string   `json:"source"`
	Category     string   `json:"category,omitempty"`
	Capabilities []string `json:"capabilities"`
	AuthHandler  string   `json:"authHandler,omitempty"`
	Version      string   `json:"version,omitempty"`
	Deprecated   bool     `json:"deprecated,omitempty"`
	Beta         bool     `json:"beta,omitempty"`
}

func (s *Server) providerAuthHandler(name string, ctx ...context.Context) string {
	if officialReg := s.officialProviderRegistry(ctx...); officialReg != nil {
		if op, found := officialReg.Get(name); found {
			return op.AuthHandler
		}
	}
	return ""
}

// handleListProviders lists available builtin, official, and cached third-party providers.
func (s *Server) handleListProviders(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	reqCtx, cancel := s.requestContext(ctx)
	defer cancel()

	capability := request.GetString("capability", "")
	category := request.GetString("category", "")

	if s.registry == nil {
		return newStructuredError(ErrCodeConfigError, "provider registry not available",
			WithSuggestion("Ensure the server was started with a provider registry"),
		), nil
	}

	runtimePolicy, policyErr := s.runtimeProviderPolicy(reqCtx)
	if policyErr != nil {
		return newStructuredError(ErrCodeConfigError, policyErr.Error(),
			WithSuggestion("Fix the providers policy in config.yaml and retry"),
			WithRelatedTools("get_config"),
		), nil
	}

	var providers []provider.Provider
	switch {
	case capability != "":
		providers = s.registry.ListByCapability(provider.Capability(capability))
	case category != "":
		providers = s.registry.ListByCategory(category)
	default:
		providers = s.registry.ListProviders()
	}

	skip := make(map[string]bool, len(providers))
	for _, name := range s.registry.List() {
		skip[name] = true
	}

	emitted := make(map[string]struct{}, len(providers))
	items := make([]providerItem, 0, len(providers))
	for _, p := range providers {
		d := p.Descriptor()
		skip[d.Name] = true
		if runtimePolicy != nil && runtimePolicy.CheckProvider(d.Name, s.providerPolicySource(reqCtx, d.Name, p)) != nil {
			continue
		}
		emitted[d.Name] = struct{}{}
		if category != "" && d.Category != category {
			continue
		}
		item := descriptorToProviderItem(d, s.providerSource(d.Name, reqCtx), s.providerAuthHandler(d.Name, reqCtx), "")
		s.applyOfficialFallbackGuidance(reqCtx, &item)
		items = append(items, item)
	}

	// Include unloaded official plugin providers when enabled, deduplicating any
	// provider already registered in s.registry and enriching metadata from the
	// local descriptor cache before applying capability/category filters.
	if officialReg := s.officialProviderRegistry(reqCtx); officialReg != nil {
		for _, oi := range official.ListItems(official.WithRegistry(reqCtx, officialReg)) {
			skip[oi.Name] = true
			if _, seen := emitted[oi.Name]; seen || s.registry.Has(oi.Name) {
				continue
			}
			if runtimePolicy != nil && runtimePolicy.CheckProvider(oi.Name, official.CatalogName) != nil {
				continue
			}
			item := providerItem{
				Name:         oi.Name,
				DisplayName:  oi.DisplayName,
				Description:  oi.Description,
				Source:       oi.Source,
				Capabilities: oi.Capabilities,
				AuthHandler:  oi.AuthHandler,
				Version:      oi.Version,
			}
			if item.Capabilities == nil {
				item.Capabilities = []string{}
			}
			if s.descriptorCache != nil {
				if cached := s.descriptorCache.Get(oi.Name); cached != nil {
					enrichProviderItemFromDescriptor(&item, cached)
				}
			}
			s.applyOfficialFallbackGuidance(reqCtx, &item)
			if capability != "" && !slices.Contains(item.Capabilities, capability) {
				continue
			}
			if category != "" && item.Category != category {
				continue
			}
			items = append(items, item)
		}
	}

	// Include locally cached non-official plugin providers verified against active
	// signature, pool, and catalog policies.
	probeCtx := reqCtx
	if runtimePolicy != nil && runtimePolicy.HasRestrictions() {
		if allowedCats := runtimePolicy.AllowedCatalogs(); len(allowedCats) > 0 {
			allowedIdx := catalogindex.FromConfig(s.activeProviderConfig(reqCtx)).WithAllowed(allowedCats)
			probeCtx = catalogindex.WithIndex(probeCtx, catalogindex.FromContext(probeCtx).Layer(allowedIdx))
		}
		probeCtx = plugin.WithFetchedPluginCheck(probeCtx, runtimePolicy.CheckFetchedPlugin)
	}
	cachedProviders := plugin.DiscoverCachedProviders(probeCtx, plugin.CachedProviderProbeConfig{
		Pool:                   s.pluginPool,
		CacheDir:               s.pluginCacheDir(),
		BinaryName:             s.name,
		DescriptorCache:        s.descriptorCache,
		ExcludeOfficialCatalog: s.isOfficialProvidersDisabled(reqCtx),
		Logger:                 s.logger,
	}, skip)
	for _, cp := range cachedProviders {
		if _, seen := emitted[cp.Name]; seen {
			continue
		}
		cpSource := cp.Catalog
		if cpSource == "" {
			cpSource = provider.SourcePlugin
		}
		if runtimePolicy != nil && runtimePolicy.CheckProvider(cp.Name, cpSource) != nil {
			continue
		}
		item := descriptorToProviderItem(&cp.Descriptor, "local", "", cp.Version)
		if item.Name == "" {
			item.Name = cp.Name
		}
		if capability != "" && !slices.Contains(item.Capabilities, capability) {
			continue
		}
		if category != "" && item.Category != category {
			continue
		}
		emitted[item.Name] = struct{}{}
		items = append(items, item)
	}

	result, err := mcp.NewToolResultJSON(map[string]any{"providers": items})
	if err != nil {
		return nil, err
	}
	result.Content = append(result.Content,
		mcp.NewResourceLink("provider://reference", "Provider Reference", "Compact reference of all providers", "application/json"),
	)
	return result, nil
}

func descriptorToProviderItem(d *provider.Descriptor, source, authHandler, fallbackVer string) providerItem {
	caps := make([]string, 0, len(d.Capabilities))
	for _, c := range d.Capabilities {
		caps = append(caps, string(c))
	}
	ver := fallbackVer
	if d.Version != nil {
		ver = d.Version.String()
	}
	return providerItem{
		Name:         d.Name,
		DisplayName:  d.DisplayName,
		Description:  d.Description,
		Source:       source,
		Category:     d.Category,
		Capabilities: caps,
		AuthHandler:  authHandler,
		Version:      ver,
		Deprecated:   d.IsDeprecated,
		Beta:         d.Beta,
	}
}

func enrichProviderItemFromDescriptor(item *providerItem, cached *provider.Descriptor) {
	if len(cached.Capabilities) > 0 {
		caps := make([]string, 0, len(cached.Capabilities))
		for _, c := range cached.Capabilities {
			caps = append(caps, string(c))
		}
		item.Capabilities = caps
	}
	if cached.DisplayName != "" {
		item.DisplayName = cached.DisplayName
	}
	if cached.Description != "" {
		item.Description = cached.Description
	}
	if cached.Category != "" {
		item.Category = cached.Category
	}
	if cached.Version != nil {
		item.Version = cached.Version.String()
	}
	item.Deprecated = cached.IsDeprecated
	item.Beta = cached.Beta
}

// applyOfficialFallbackGuidance preserves the official catalog's fallback and
// API-server guidance on the "exec" provider entry even when a loaded plugin
// binary or cached descriptor supplies a generic runtime description.
func (s *Server) applyOfficialFallbackGuidance(ctx context.Context, item *providerItem) {
	if item == nil || item.Name != "exec" || item.Source != "official" {
		return
	}
	if strings.Contains(strings.ToLower(item.Description), "fallback") {
		return
	}
	if officialReg := s.officialProviderRegistry(ctx); officialReg != nil {
		if op, found := officialReg.Get("exec"); found && op.Description != "" {
			item.Description = op.Description
		}
	}
}

// resolveProviderDescriptor resolves a provider's Descriptor across the live
// registry, on-demand plugin pool acquisition, persisted descriptor cache, and
// policy-verified local plugin cache probe. Cache hits on descriptorCache do not
// re-write the cache entry so cachedAt TTL timestamps are preserved.
func (s *Server) resolveProviderDescriptor(ctx context.Context, name string) (desc *provider.Descriptor, source string, err error) {
	reqCtx, cancel := s.requestContext(ctx)
	defer cancel()

	runtimePolicy, polErr := s.runtimeProviderPolicy(reqCtx)
	if polErr != nil {
		return nil, "", polErr
	}
	if runtimePolicy != nil && runtimePolicy.HasRestrictions() {
		if allowedCats := runtimePolicy.AllowedCatalogs(); len(allowedCats) > 0 {
			allowedIdx := catalogindex.FromConfig(s.activeProviderConfig(reqCtx)).WithAllowed(allowedCats)
			reqCtx = catalogindex.WithIndex(reqCtx, catalogindex.FromContext(reqCtx).Layer(allowedIdx))
		}
		reqCtx = plugin.WithFetchedPluginCheck(reqCtx, runtimePolicy.CheckFetchedPlugin)
	}

	desc, err = inspect.LookupProvider(reqCtx, name, s.registry)
	if err == nil && desc != nil && runtimePolicy != nil {
		prov, _ := s.registry.Get(name)
		if checkErr := runtimePolicy.CheckProvider(name, s.providerPolicySource(reqCtx, name, prov)); checkErr != nil {
			return nil, "", checkErr
		}
	}
	if err != nil {
		fetchCtx, fetchCancel := context.WithTimeout(reqCtx, settings.DefaultPluginResolveTimeout)
		defer fetchCancel()
		release, resolveErr := s.ensureProvider(fetchCtx, name)
		if resolveErr == nil {
			defer release()
			desc, err = inspect.LookupProvider(reqCtx, name, s.registry)
		} else if errors.Is(resolveErr, plugin.ErrExternalDisabled) ||
			errors.Is(resolveErr, plugin.ErrPluginNotAllowed) ||
			errors.Is(resolveErr, plugin.ErrPluginDenied) ||
			errors.Is(resolveErr, solutionprovider.ErrProviderPolicy) {
			return nil, "", resolveErr
		}
	}

	if err == nil && desc != nil {
		if s.descriptorCache != nil {
			_ = s.descriptorCache.Put(name, *desc)
		}
		return desc, s.providerSource(name, reqCtx), nil
	}

	if cfg := s.activeProviderConfig(reqCtx); cfg != nil && config.FromContext(reqCtx) == nil {
		reqCtx = config.WithConfig(reqCtx, cfg)
	}

	if s.descriptorCache != nil && s.pluginPool.DescriptorCacheAllowed(reqCtx) && (runtimePolicy == nil || !runtimePolicy.HasRestrictions()) {
		if cached := s.descriptorCache.Get(name); cached != nil {
			if !s.isOfficialProvidersDisabled(reqCtx) || provider.IsBuiltinProvider(name) || s.providerSource(name, reqCtx) == "local" {
				return cached, "cached", nil
			}
		}
	}

	probed, probeErr := plugin.ProbeCachedProviderDescriptor(reqCtx, name, plugin.CachedProviderProbeConfig{
		Pool:                   s.pluginPool,
		CacheDir:               s.pluginCacheDir(),
		BinaryName:             s.name,
		DescriptorCache:        s.descriptorCache,
		ExcludeOfficialCatalog: s.isOfficialProvidersDisabled(reqCtx),
		Logger:                 s.logger,
	})
	if probeErr == nil && probed != nil {
		return probed, s.providerSource(name, reqCtx), nil
	}

	return nil, "", err
}

// handleGetProviderSchema returns comprehensive provider information including
// input schema with required/optional annotations, output schemas, operations,
// examples, CLI usage, and capabilities. Uses the same structured format as
// `get provider <name> -o json` (or `get provider <name> --operation <op> -o json`
// when the optional operation parameter is set).
func (s *Server) handleGetProviderSchema(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	name, err := request.RequireString("name")
	if err != nil {
		return newStructuredError(ErrCodeInvalidInput, err.Error(),
			WithField("name"),
			WithSuggestion("Use list_providers to see available provider names"),
			WithRelatedTools("list_providers"),
		), nil
	}
	operation := request.GetString("operation", "")

	desc, source, err := s.resolveProviderDescriptor(ctx, name)
	if err != nil {
		if errors.Is(err, solutionprovider.ErrProviderPolicy) {
			return newStructuredError(ErrCodeConfigError, err.Error(),
				WithField("name"),
				WithSuggestion("Use list_providers to see providers permitted by the active provider policy"),
				WithRelatedTools("list_providers", "get_config"),
			), nil
		}
		reqCtx, cancel := s.requestContext(ctx)
		defer cancel()
		if officialReg := s.officialProviderRegistry(reqCtx); officialReg != nil &&
			!errors.Is(err, plugin.ErrExternalDisabled) &&
			!errors.Is(err, plugin.ErrPluginNotAllowed) &&
			!errors.Is(err, plugin.ErrPluginDenied) &&
			!errors.Is(err, solutionprovider.ErrProviderPolicy) {
			if op, found := officialReg.Get(name); found {
				if operation != "" {
					return newStructuredError(ErrCodeNotFound,
						fmt.Sprintf("cannot inspect operation %q for official provider %q: full descriptor is unavailable because the plugin could not be auto-fetched", operation, name),
						WithField("operation"),
						WithSuggestion(fmt.Sprintf("Run '%s plugins install %s' to fetch the plugin manually", s.name, op.Name)),
						WithRelatedTools("get_provider_schema"),
					), nil
				}
				detail := official.Detail(op)
				detail["schemaAvailable"] = false
				detail["hint"] = fmt.Sprintf(
					"Full input/output schemas and examples are unavailable. "+
						"The plugin could not be auto-fetched (check network/catalog config). "+
						"Run '%s plugins install %s' to fetch it manually.",
					s.name, op.Name,
				)
				return mcp.NewToolResultJSON(detail)
			}
		}

		availableNames := ""
		if names := s.permittedBuiltinNames(reqCtx); len(names) > 0 {
			availableNames = fmt.Sprintf(". Available built-in providers: %v", names)
		}
		return newStructuredError(ErrCodeNotFound, fmt.Sprintf("provider %q not found%s", name, availableNames),
			WithField("name"),
			WithSuggestion("Use list_providers to see available provider names"),
			WithRelatedTools("list_providers"),
		), nil
	}

	if operation != "" {
		return buildOperationSchemaResult(desc, source, operation)
	}

	reqCtx, cancel := s.requestContext(ctx)
	defer cancel()

	detail := provdetail.BuildProviderDetail(*desc)
	detail["source"] = source
	if ah := s.providerAuthHandler(name, reqCtx); ah != "" {
		detail["authHandler"] = ah
	}

	return mcp.NewToolResultJSON(detail)
}

// buildOperationSchemaResult extracts and formats details for a single named
// operation from a resolved provider descriptor.
func buildOperationSchemaResult(desc *provider.Descriptor, source, operation string) (*mcp.CallToolResult, error) {
	if len(desc.Operations) == 0 {
		return newStructuredError(ErrCodeNotFound,
			fmt.Sprintf("provider %q does not declare per-operation metadata", desc.Name),
			WithField("operation"),
			WithSuggestion("Omit the operation parameter to inspect the provider-level schema"),
			WithRelatedTools("get_provider_schema"),
		), nil
	}

	op := desc.GetOperation(operation)
	if op == nil {
		avail := provdetail.FormatAvailableOperations(desc.OperationNames())
		return newStructuredError(ErrCodeNotFound,
			fmt.Sprintf("operation %q not found on provider %q (available: %s)", operation, desc.Name, avail),
			WithField("operation"),
			WithSuggestion("Call get_provider_schema without the operation parameter to list all operations"),
			WithRelatedTools("get_provider_schema"),
		), nil
	}

	detail := provdetail.BuildOperationDetail(*op)
	detail["provider"] = desc.Name
	detail["source"] = source
	return mcp.NewToolResultJSON(detail)
}

// handleGetProviderOutputShape returns the output schema for a provider, optionally
// filtered by capability. This makes it easy for agents to discover what fields
// resolver results contain after execution.
func (s *Server) handleGetProviderOutputShape(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	name, err := request.RequireString("name")
	if err != nil {
		return newStructuredError(ErrCodeInvalidInput, err.Error(),
			WithField("name"),
			WithSuggestion("Use list_providers to see available provider names"),
			WithRelatedTools("list_providers"),
		), nil
	}
	capability := request.GetString("capability", "")

	desc, _, err := s.resolveProviderDescriptor(ctx, name)
	if err != nil {
		if errors.Is(err, solutionprovider.ErrProviderPolicy) {
			return newStructuredError(ErrCodeConfigError, err.Error(),
				WithField("name"),
				WithSuggestion("Use list_providers to see providers permitted by the active provider policy"),
				WithRelatedTools("list_providers", "get_config"),
			), nil
		}
		reqCtx, cancel := s.requestContext(ctx)
		defer cancel()
		availableNames := ""
		if names := s.permittedBuiltinNames(reqCtx); len(names) > 0 {
			availableNames = fmt.Sprintf(". Available providers: %v", names)
		}
		return newStructuredError(ErrCodeNotFound, fmt.Sprintf("provider %q not found%s", name, availableNames),
			WithField("name"),
			WithSuggestion("Use list_providers to see available provider names"),
			WithRelatedTools("list_providers"),
		), nil
	}

	if len(desc.OutputSchemas) == 0 {
		return newStructuredError(ErrCodeNotFound, fmt.Sprintf("provider %q has no output schemas defined", name),
			WithSuggestion("Not all providers define output schemas. Use get_provider_schema for full details."),
			WithRelatedTools("get_provider_schema"),
		), nil
	}

	result := map[string]any{
		"provider": name,
	}

	if capability != "" {
		provCap := provider.Capability(capability)
		schema, ok := desc.OutputSchemas[provCap]
		if !ok {
			availableCaps := make([]string, 0, len(desc.OutputSchemas))
			for c := range desc.OutputSchemas {
				availableCaps = append(availableCaps, string(c))
			}
			sort.Strings(availableCaps)
			return newStructuredError(ErrCodeNotFound,
				fmt.Sprintf("provider %q has no output schema for capability %q. Available: %v", name, capability, availableCaps),
				WithField("capability"),
				WithSuggestion("Check the capability name against the available capabilities"),
			), nil
		}
		result["capability"] = capability
		result["outputSchema"] = provdetail.BuildSchemaOutput(schema)
	} else {
		outputSchemas := make(map[string]any, len(desc.OutputSchemas))
		for cp, schema := range desc.OutputSchemas {
			outputSchemas[string(cp)] = provdetail.BuildSchemaOutput(schema)
		}
		result["outputSchemas"] = outputSchemas
	}

	return mcp.NewToolResultJSON(result)
}

// handleRunProvider executes a provider directly and returns structured output.
func (s *Server) handleRunProvider(ctx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	ctx, cancel := s.requestContext(ctx)
	defer cancel()
	name, err := request.RequireString("provider")
	if err != nil {
		return newStructuredError(ErrCodeInvalidInput, err.Error(),
			WithField("provider"),
			WithSuggestion("Use list_providers to see available provider names"),
			WithRelatedTools("list_providers"),
		), nil
	}

	inputsRaw := request.GetArguments()["inputs"]
	inputs, ok := inputsRaw.(map[string]any)
	if !ok && inputsRaw != nil {
		return newStructuredError(ErrCodeInvalidInput, "inputs must be a JSON object",
			WithField("inputs"),
			WithSuggestion("Pass inputs as key-value pairs, e.g. {\"url\": \"https://...\"}"),
		), nil
	}
	if inputs == nil {
		inputs = make(map[string]any)
	}

	capability := request.GetString("capability", "")
	dryRun := request.GetBool("dry_run", false)
	pluginVersion := request.GetString("plugin_version", "")

	// Per-call auth profile override.
	ctx, profileErr := applyProfileFromRequest(ctx, request.GetArguments())
	if profileErr != nil {
		return newStructuredError(ErrCodeInvalidInput, profileErr.Error(),
			WithField("profile"),
		), nil
	}

	if s.registry == nil {
		return newStructuredError(ErrCodeConfigError, "provider registry not available",
			WithSuggestion("Ensure the server was started with a provider registry"),
		), nil
	}

	prov, releaseProv, errResult := s.acquireProviderForRun(ctx, name, pluginVersion)
	if errResult != nil {
		return errResult, nil
	}
	defer releaseProv()

	if prov == nil {
		availableNames := ""
		if names := s.permittedBuiltinNames(ctx); len(names) > 0 {
			availableNames = fmt.Sprintf(". Available providers: %v", names)
		}
		return newStructuredError(ErrCodeNotFound,
			fmt.Sprintf("provider %q not found%s", name, availableNames),
			WithField("provider"),
			WithSuggestion("Use list_providers to see available provider names"),
			WithRelatedTools("list_providers"),
		), nil
	}

	if d := prov.Descriptor(); d != nil && d.Name == solutionprovider.ProviderName {
		runtimePolicy, polErr := s.runtimeProviderPolicy(ctx)
		if polErr != nil {
			return newStructuredError(ErrCodeConfigError, polErr.Error(),
				WithField("provider"),
				WithSuggestion("Fix the providers policy in config.yaml and retry"),
				WithRelatedTools("get_config"),
			), nil
		}
		filteredReg := runtimePolicy.FilterRegistry(s.registry)
		if solutionprovider.LoaderFromContext(ctx) == nil {
			ctx = solutionprovider.WithLoaderCtx(ctx, prepare.NewSubSolutionLoaderFromContext(ctx))
		}
		ctx = solutionprovider.WithProviderRegistry(ctx, filteredReg)
		if s.pluginPool != nil {
			ctx = solutionprovider.WithPluginPoolCtx(ctx, s.pluginPool)
		}
		baseOfficial := s.officialProviderRegistry(ctx)
		if baseOfficial == nil {
			if s.isOfficialProvidersDisabled(ctx) {
				baseOfficial = official.NewRegistryFrom(nil)
			} else {
				baseOfficial = official.NewRegistry()
			}
		}
		filteredOfficial := runtimePolicy.FilterOfficialRegistry(baseOfficial)
		ctx = solutionprovider.WithOfficialProvidersCtx(ctx, filteredOfficial)
		var provFetcher *plugin.Fetcher
		fOverrides := prepare.PluginFetcherOverrides{
			ExcludeOfficialCatalog: s.isOfficialProvidersDisabled(ctx),
		}
		if runtimePolicy != nil && len(runtimePolicy.AllowedCatalogs()) > 0 {
			fOverrides.AllowedCatalogs = runtimePolicy.AllowedCatalogs()
			fOverrides.ChainAllowedCatalogs = runtimePolicy.AllowedCatalogs()
		}
		if f, fErr := prepare.BuildPluginFetcherWithConfig(ctx, fOverrides); fErr == nil {
			provFetcher = f
			ctx = solutionprovider.WithPluginFetcherCtx(ctx, f)
		}
		childTracker := solutionprovider.NewChildClientTracker()
		ctx = solutionprovider.WithChildClientTracker(ctx, childTracker)
		defer childTracker.Close()
		if runtimePolicy != nil && runtimePolicy.HasRestrictions() {
			var childCleanup func()
			ctx, childCleanup = solutionprovider.AttachRuntimeProviderChildPolicy(
				ctx,
				runtimePolicy,
				filteredReg,
				filteredOfficial,
				provFetcher,
			)
			defer childCleanup()
		}
	}

	result, err := provider.RunProvider(ctx, provider.RunOptions{
		Provider:   prov,
		Inputs:     inputs,
		Capability: capability,
		DryRun:     dryRun,
	})
	if err != nil {
		if authRes, ok := s.authRequiredToolError(err.Error(), err, name); ok {
			return authRes, nil
		}
		return newStructuredError(ErrCodeExecFailed, err.Error(),
			WithSuggestion("Check inputs with get_provider_schema and retry"),
			WithRelatedTools("get_provider_schema"),
		), nil
	}

	// Apply optional CEL expression to transform/filter the result.
	expression := request.GetString("expression", "")
	if expression != "" {
		resultMap, marshalErr := structToMap(result)
		if marshalErr != nil {
			return newStructuredError(ErrCodeExecFailed,
				fmt.Sprintf("failed to prepare result for CEL evaluation: %v", marshalErr),
			), nil
		}
		transformed, celErr := celexp.EvaluateExpression(ctx, expression, resultMap, nil)
		if celErr != nil {
			return newStructuredError(ErrCodeExecFailed,
				fmt.Sprintf("CEL expression evaluation failed: %v", celErr),
				WithField("expression"),
				WithSuggestion("Use validate_expression to check CEL syntax first"),
				WithRelatedTools("validate_expression", "list_cel_functions"),
			), nil
		}
		return mcp.NewToolResultJSON(transformed)
	}

	return mcp.NewToolResultJSON(result)
}

func (s *Server) acquireProviderForRun(ctx context.Context, name, pluginVersion string) (provider.Provider, func(), *mcp.CallToolResult) {
	runtimePolicy, policyErr := s.runtimeProviderPolicy(ctx)
	if policyErr != nil {
		return nil, nil, newStructuredError(ErrCodeConfigError, policyErr.Error(),
			WithField("provider"),
			WithSuggestion("Fix the providers policy in config.yaml and retry"),
			WithRelatedTools("get_config"),
		)
	}

	prov, ok := s.registry.Get(name)
	officialReg := s.officialProviderRegistry(ctx)
	if runtimePolicy != nil && runtimePolicy.HasRestrictions() {
		if ok {
			if err := runtimePolicy.CheckProvider(name, s.providerPolicySource(ctx, name, prov)); err != nil {
				return nil, nil, newStructuredError(ErrCodeConfigError, err.Error(),
					WithField("provider"),
					WithSuggestion("Use list_providers to see providers permitted by the active provider policy"),
					WithRelatedTools("list_providers", "get_config"),
				)
			}
		} else {
			dep, _ := prepare.ResolveProviderDependency(official.WithRegistry(ctx, officialReg), name, pluginVersion)
			if err := runtimePolicy.CheckPluginDependency(dep); err != nil {
				return nil, nil, newStructuredError(ErrCodeConfigError, err.Error(),
					WithField("provider"),
					WithSuggestion("Use list_providers to see providers permitted by the active provider policy"),
					WithRelatedTools("list_providers", "get_config"),
				)
			}
		}
		if allowedCats := runtimePolicy.AllowedCatalogs(); len(allowedCats) > 0 {
			allowedIdx := catalogindex.FromConfig(s.activeProviderConfig(ctx)).WithAllowed(allowedCats)
			ctx = catalogindex.WithIndex(ctx, catalogindex.FromContext(ctx).Layer(allowedIdx))
		}
		ctx = plugin.WithFetchedPluginCheck(ctx, runtimePolicy.CheckFetchedPlugin)
	}

	var prevVersion string
	if ok {
		if desc := prov.Descriptor(); desc != nil && desc.Version != nil {
			prevVersion = desc.Version.String()
		} else if pluginVersion != "" {
			return nil, nil, newStructuredError(ErrCodeVersionMismatch,
				fmt.Sprintf("provider %q is a builtin and does not support version pinning", name),
				WithField("plugin_version"),
				WithSuggestion("Omit plugin_version for builtin providers, or use a plugin provider instead"),
			)
		}
	}
	var hasOfficial, inPool bool
	if s.pluginPool != nil {
		if officialReg != nil {
			_, hasOfficial = officialReg.Get(name)
		}
		_, inPool = s.pluginPool.DependencyForProvider(name)
		if ok && !inPool && !hasOfficial {
			if _, isWrapper := prov.(*plugin.ProviderWrapper); isWrapper {
				return nil, nil, newStructuredError(ErrCodeLoadFailed,
					fmt.Sprintf("provider %q is no longer backed by an active plugin pool entry", name),
					WithField("provider"), WithSuggestion("Retry the request or verify plugin pool availability"), WithRelatedTools("list_providers"),
				)
			}
		}
	}
	poolManaged := (s.pluginPool != nil && hasOfficial) || inPool
	if ok && pluginVersion != "" && !poolManaged {
		if d := prov.Descriptor(); d != nil && d.Version != nil && !plugin.VersionSatisfies(ctx, d.Version.String(), pluginVersion) {
			return nil, nil, newStructuredError(ErrCodeVersionMismatch,
				fmt.Sprintf("provider %q is loaded at version %s but version %s was requested", name, d.Version, pluginVersion),
				WithField("plugin_version"), WithSuggestion("Restart the MCP session to load a different provider version"),
			)
		}
	}
	release := func() {}
	if !ok || poolManaged {
		rel, key, err := s.pluginPool.EnsureProvider(ctx, plugin.PoolProviderOptions{
			Name: name, Version: pluginVersion, OfficialRegistry: officialReg,
			ExcludeOfficialCatalog: s.isOfficialProvidersDisabled(ctx), BinaryName: s.name, CacheDir: s.pluginCacheDir(),
		})
		if err != nil {
			if errors.Is(err, plugin.ErrPluginBusyVersionConflict) {
				return nil, nil, newStructuredError(ErrCodeVersionMismatch,
					fmt.Sprintf("provider %q cannot switch to version %s while another request is active: %v", name, pluginVersion, err),
					WithField("plugin_version"), WithSuggestion("Wait for in-flight provider requests to complete and retry"),
				)
			}
			return nil, nil, newStructuredError(ErrCodeLoadFailed, fmt.Sprintf("failed to load provider %q: %v", name, err),
				WithField("provider"), WithSuggestion("Check plugin pool configuration and provider availability"), WithRelatedTools("list_providers"),
			)
		}
		release = rel
		s.syncPoolDescriptors(key, name, prevVersion)
		prov, ok = s.registry.Get(name)
		if ok && runtimePolicy != nil && runtimePolicy.HasRestrictions() {
			if err := runtimePolicy.CheckProvider(name, s.providerPolicySource(ctx, name, prov)); err != nil {
				release()
				return nil, nil, newStructuredError(ErrCodeConfigError, err.Error(),
					WithField("provider"),
					WithSuggestion("Use list_providers to see providers permitted by the active provider policy"),
					WithRelatedTools("list_providers", "get_config"),
				)
			}
		}
	}
	if ok && s.pluginPool != nil {
		if _, isWrapper := prov.(*plugin.ProviderWrapper); isWrapper {
			if _, owned := s.pluginPool.DependencyForProvider(name); !owned {
				release()
				return nil, nil, newStructuredError(ErrCodeLoadFailed,
					fmt.Sprintf("provider %q is no longer backed by an active plugin pool entry", name),
					WithField("provider"), WithSuggestion("Retry the request or verify plugin pool availability"), WithRelatedTools("list_providers"),
				)
			}
		}
	}
	if ok && pluginVersion != "" {
		if d := prov.Descriptor(); d != nil && d.Version != nil && !plugin.VersionSatisfies(ctx, d.Version.String(), pluginVersion) {
			release()
			return nil, nil, newStructuredError(ErrCodeVersionMismatch,
				fmt.Sprintf("provider %q is loaded at version %s but version %s was requested", name, d.Version, pluginVersion),
				WithField("plugin_version"), WithSuggestion("Restart the MCP session to load a different provider version"),
			)
		}
	}
	if !ok {
		release()
		return nil, func() {}, nil
	}
	return prov, release, nil
}

func (s *Server) syncPoolDescriptors(pluginKey, requestedName, prevVersion string) {
	if s.descriptorCache == nil || s.registry == nil {
		return
	}
	var candidates []string
	if s.pluginPool != nil && pluginKey != "" {
		candidates = s.pluginPool.ProvidersForPlugin(pluginKey)
	}
	if requestedName != "" && !slices.Contains(candidates, requestedName) {
		candidates = append(candidates, requestedName)
	}
	for _, pName := range candidates {
		curProv, ok := s.registry.Get(pName)
		if !ok {
			s.descriptorCache.Invalidate(pName)
			continue
		}
		if d := curProv.Descriptor(); d != nil && d.Version != nil {
			newVer := d.Version.String()
			cachedDesc := s.descriptorCache.Get(pName)
			if (pName == requestedName && prevVersion != "" && newVer != prevVersion) ||
				(cachedDesc != nil && cachedDesc.Version != nil && cachedDesc.Version.String() != newVer) {
				s.descriptorCache.Invalidate(pName)
			}
		}
	}
}

func sameOfficialDependency(poolDep, officialDep solution.PluginDependency) bool {
	return plugin.SamePluginDependency(poolDep, officialDep)
}

// structToMap converts a Go struct to a map[string]any via JSON round-trip
// so that CEL expressions can access fields by name.
func structToMap(v any) (map[string]any, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	return m, nil
}
