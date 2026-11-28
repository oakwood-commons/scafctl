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
	"time"

	"github.com/mark3labs/mcp-go/mcp"
	"github.com/oakwood-commons/scafctl/pkg/celexp"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	provdetail "github.com/oakwood-commons/scafctl/pkg/provider/detail"
	"github.com/oakwood-commons/scafctl/pkg/provider/official"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/inspect"
)

// ensureProvider attempts to auto-resolve a provider that is not in the
// registry by looking it up in the official provider registry and loading
// it via the plugin pool. On success, returns a non-nil release function
// that the caller must defer. Returns an error if the provider cannot be resolved.
func (s *Server) ensureProvider(ctx context.Context, name string, version ...string) (release func(), err error) {
	if s.pluginPool == nil {
		return nil, fmt.Errorf("provider %q not found and plugin pool not configured", name)
	}
	officialReg := official.RegistryFromContext(s.ctx)
	if officialReg == nil {
		return nil, fmt.Errorf("provider %q not found and official registry not available", name)
	}
	op, found := officialReg.Get(name)
	if !found {
		return nil, fmt.Errorf("provider %q is not a known official provider", name)
	}
	dep := op.ToPluginDependency()
	if len(version) > 0 && version[0] != "" {
		dep.Version = version[0]
	}
	rel, err := s.pluginPool.EnsureAndAcquire(ctx, []solution.PluginDependency{dep})
	if err != nil {
		return nil, fmt.Errorf("loading plugin for provider %q: %w", name, err)
	}
	return rel, nil
}

// providerSource returns "official" if the provider is in the official
// registry, otherwise "builtin".
func (s *Server) providerSource(name string) string {
	if officialReg := official.RegistryFromContext(s.ctx); officialReg != nil {
		if _, found := officialReg.Get(name); found {
			return "official"
		}
	}
	return "builtin"
}

// registerProviderTools registers all provider-related MCP tools.
func (s *Server) registerProviderTools() {
	capEnum := append(slices.Clone(providerCapabilityEnumValues), "state", "kubeconfig")

	// list_providers
	listProvidersTool := mcp.NewTool("list_providers",
		mcp.WithDescription("List all available solution providers (e.g. http, static, file, cel, exec, directory, github). Solution providers are the building blocks of solutions -- they fetch data, transform values, validate inputs, and execute actions. Returns name, displayName, description, source, capabilities, authHandler, category, and version for each provider. The 'source' field indicates whether a provider is 'builtin' or 'official' (auto-fetched from catalog). Unloaded official providers include catalog capabilities and authHandler metadata (enriched from local descriptor cache when available), while category may be empty until cached or loaded. To get full input/output schemas, examples, and CLI usage for a specific provider, call get_provider_schema with the provider name."),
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
		mcp.WithDescription("Get comprehensive information about a provider: input schema (properties with types, required/optional, defaults, validation), output schemas per capability, per-operation metadata and write classification, YAML usage examples, CLI usage examples, capabilities, and version info. Pass the optional 'operation' parameter to inspect a single operation's description, capabilities, write status, input/output schemas, and examples. Works for both builtin providers and official plugin providers (directory, env, exec, git, github, hcl, identity, kubeconfig, metadata, secret, sleep) -- plugin providers are auto-resolved from the catalog on first request and their schemas are cached locally for offline access. ALWAYS call this before writing action or resolver YAML to verify exact field names, types, and which fields are required."),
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
		mcp.WithDescription("Get the output shape (field names, types) for a specific provider and capability. Use this to discover what fields a resolver produces after execution — essential for writing CEL expressions that reference resolver output. Returns the output schema for the requested capability, or all capabilities if none specified."),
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
			mcp.Description("Pin to a specific plugin version (e.g., \"0.5.0\"). "+
				"Only applies to official/plugin providers. When set, that exact version is loaded "+
				"(fetching from the catalog if not already cached). Without this, the version is "+
				"resolved automatically from the catalog."),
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

func (s *Server) providerAuthHandler(name string) string {
	if s == nil || s.ctx == nil {
		return ""
	}
	if officialReg := official.RegistryFromContext(s.ctx); officialReg != nil {
		if op, found := officialReg.Get(name); found {
			return op.AuthHandler
		}
	}
	return ""
}

// handleListProviders lists available providers with optional filtering.
func (s *Server) handleListProviders(_ context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
	capability := request.GetString("capability", "")
	category := request.GetString("category", "")

	if s.registry == nil {
		return newStructuredError(ErrCodeConfigError, "provider registry not available",
			WithSuggestion("Ensure the server was started with a provider registry"),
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

	emitted := make(map[string]struct{}, len(providers))
	items := make([]providerItem, 0, len(providers))
	for _, p := range providers {
		d := p.Descriptor()
		emitted[d.Name] = struct{}{}
		if category != "" && d.Category != category {
			continue
		}
		caps := make([]string, 0, len(d.Capabilities))
		for _, c := range d.Capabilities {
			caps = append(caps, string(c))
		}
		item := providerItem{
			Name:         d.Name,
			DisplayName:  d.DisplayName,
			Description:  d.Description,
			Source:       s.providerSource(d.Name),
			Category:     d.Category,
			Capabilities: caps,
			AuthHandler:  s.providerAuthHandler(d.Name),
			Deprecated:   d.IsDeprecated,
			Beta:         d.Beta,
		}
		if d.Version != nil {
			item.Version = d.Version.String()
		}
		items = append(items, item)
	}

	// Include unloaded official plugin providers, deduplicating any provider
	// already registered in s.registry and enriching metadata from the local
	// descriptor cache before applying capability/category filters.
	for _, oi := range official.ListItems(s.ctx) {
		if _, seen := emitted[oi.Name]; seen || s.registry.Has(oi.Name) {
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
		}
		if capability != "" && !slices.Contains(item.Capabilities, capability) {
			continue
		}
		if category != "" && item.Category != category {
			continue
		}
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

	desc, err := inspect.LookupProvider(s.ctx, name, s.registry)
	if err != nil {
		// Try auto-resolving via the plugin pool with a timeout
		fetchCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		release, resolveErr := s.ensureProvider(fetchCtx, name)
		if resolveErr == nil {
			defer release()
			desc, err = inspect.LookupProvider(s.ctx, name, s.registry)
		}
	}

	// On success, cache the descriptor for offline access
	if err == nil && desc != nil && s.descriptorCache != nil {
		_ = s.descriptorCache.Put(name, *desc)
	}

	if err != nil {
		// Try the descriptor cache before falling back to metadata-only
		if s.descriptorCache != nil {
			if cached := s.descriptorCache.Get(name); cached != nil {
				if operation != "" {
					return buildOperationSchemaResult(cached, "cached", operation)
				}
				detail := provdetail.BuildProviderDetail(*cached)
				detail["source"] = "cached"
				if ah := s.providerAuthHandler(name); ah != "" {
					detail["authHandler"] = ah
				}
				return mcp.NewToolResultJSON(detail)
			}
		}

		// Check official provider registry before returning error
		if officialReg := official.RegistryFromContext(s.ctx); officialReg != nil {
			if op, found := officialReg.Get(name); found {
				if operation != "" {
					return newStructuredError(ErrCodeNotFound,
						fmt.Sprintf("cannot inspect operation %q for official provider %q: full descriptor is unavailable because the plugin could not be auto-fetched", operation, name),
						WithField("operation"),
						WithSuggestion(fmt.Sprintf("Run '%s plugins install %s' to fetch the plugin manually", s.name, op.CatalogRef)),
						WithRelatedTools("get_provider_schema"),
					), nil
				}
				detail := official.Detail(op)
				detail["schemaAvailable"] = false
				detail["hint"] = fmt.Sprintf(
					"Full input/output schemas and examples are unavailable. "+
						"The plugin could not be auto-fetched (check network/catalog config). "+
						"Run '%s plugins install %s' to fetch it manually.",
					s.name, op.CatalogRef,
				)
				return mcp.NewToolResultJSON(detail)
			}
		}
		// Build a helpful error with available provider names
		availableNames := ""
		if s.registry != nil {
			names := s.registry.List()
			if len(names) > 0 {
				availableNames = fmt.Sprintf(". Available built-in providers: %v", names)
			}
		}
		return newStructuredError(ErrCodeNotFound, fmt.Sprintf("provider %q not found%s", name, availableNames),
			WithField("name"),
			WithSuggestion("Use list_providers to see available provider names"),
			WithRelatedTools("list_providers"),
		), nil
	}

	source := s.providerSource(name)
	if operation != "" {
		return buildOperationSchemaResult(desc, source, operation)
	}

	// Use BuildProviderDetail for a structured, AI-friendly response that includes:
	// - schema with per-property "required" annotations (easier than parsing JSON Schema required array)
	// - output schemas per capability
	// - operations and writeOperations metadata
	// - examples with YAML
	// - CLI usage examples
	// - version, capabilities, category, tags, links, maintainers
	detail := provdetail.BuildProviderDetail(*desc)
	detail["source"] = source
	if ah := s.providerAuthHandler(name); ah != "" {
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

	desc, err := inspect.LookupProvider(s.ctx, name, s.registry)
	if err != nil {
		// Try auto-resolving via the plugin pool with a timeout
		fetchCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		release, resolveErr := s.ensureProvider(fetchCtx, name)
		if resolveErr == nil {
			defer release()
			desc, err = inspect.LookupProvider(s.ctx, name, s.registry)
		}
	}
	// Track whether the descriptor came from cache to avoid resetting cachedAt.
	fromCache := false
	if err != nil && s.descriptorCache != nil {
		if cached := s.descriptorCache.Get(name); cached != nil {
			desc = cached
			err = nil
			fromCache = true
		}
	}

	// On success, cache the descriptor for offline access -- but only when
	// freshly fetched from a live registry/plugin, not from the cache itself.
	if err == nil && desc != nil && s.descriptorCache != nil && !fromCache {
		_ = s.descriptorCache.Put(name, *desc)
	}

	if err != nil {
		availableNames := ""
		if s.registry != nil {
			names := s.registry.List()
			if len(names) > 0 {
				availableNames = fmt.Sprintf(". Available providers: %v", names)
			}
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

	prov, ok := s.registry.Get(name)
	var prevVersion string
	if ok {
		desc := prov.Descriptor()
		if desc != nil && desc.Version != nil {
			prevVersion = desc.Version.String()
		}
		if pluginVersion != "" && (desc == nil || desc.Version == nil) {
			return newStructuredError(ErrCodeVersionMismatch,
				fmt.Sprintf("provider %q is a builtin and does not support version pinning", name),
				WithField("plugin_version"),
				WithSuggestion("Omit plugin_version for builtin providers, or use a plugin provider instead"),
			), nil
		}
	}

	var (
		officialProv official.Provider
		hasOfficial  bool
		poolDep      solution.PluginDependency
		inPool       bool
	)
	if s.pluginPool != nil {
		if officialReg := official.RegistryFromContext(s.ctx); officialReg != nil {
			officialProv, hasOfficial = officialReg.Get(name)
		}
		poolDep, inPool = s.pluginPool.DependencyForProvider(name)
	}
	if ok && !inPool && !hasOfficial && s.pluginPool != nil {
		if _, isWrapper := prov.(*plugin.ProviderWrapper); isWrapper {
			prov, ok = s.registry.Get(name)
			poolDep, inPool = s.pluginPool.DependencyForProvider(name)
			if !inPool {
				return newStructuredError(ErrCodeLoadFailed,
					fmt.Sprintf("provider %q is no longer backed by an active plugin pool entry", name),
					WithField("provider"),
					WithSuggestion("Retry the request or verify plugin pool availability"),
					WithRelatedTools("list_providers"),
				), nil
			}
		}
	}

	isOfficialPool := s.pluginPool != nil && hasOfficial
	poolManaged := isOfficialPool || inPool
	requestedVerNorm := strings.TrimPrefix(strings.TrimSpace(pluginVersion), "v")

	if ok && pluginVersion != "" && !poolManaged {
		if desc := prov.Descriptor(); desc != nil && desc.Version != nil && desc.Version.String() != requestedVerNorm {
			return newStructuredError(ErrCodeVersionMismatch,
				fmt.Sprintf("provider %q is loaded at version %s but version %s was requested", name, desc.Version, pluginVersion),
				WithField("plugin_version"),
				WithSuggestion("Restart the MCP session to load a different provider version"),
			), nil
		}
	}

	if !ok || poolManaged {
		var (
			release           func()
			resolveErr        error
			resolvedPluginKey string
		)
		if inPool {
			dep := poolDep
			if dep.Kind == "" {
				dep.Kind = solution.PluginKindProvider
			}
			officialDep := officialProv.ToPluginDependency()
			switch {
			case pluginVersion != "":
				dep.Version = pluginVersion
			case hasOfficial && sameOfficialDependency(dep, officialDep) && officialDep.Version != "":
				dep.Version = officialDep.Version
			default:
				dep.Version = "latest"
			}
			resolvedPluginKey = dep.LocalName()
			release, resolveErr = s.pluginPool.EnsureAndAcquire(ctx, []solution.PluginDependency{dep})
		} else {
			resolvedPluginKey = officialProv.ToPluginDependency().LocalName()
			release, resolveErr = s.ensureProvider(ctx, name, pluginVersion)
		}
		if resolveErr != nil {
			if errors.Is(resolveErr, plugin.ErrPluginBusyVersionConflict) {
				return newStructuredError(ErrCodeVersionMismatch,
					fmt.Sprintf("provider %q cannot switch to version %s while another request is active: %v", name, pluginVersion, resolveErr),
					WithField("plugin_version"),
					WithSuggestion("Wait for in-flight provider requests to complete and retry"),
				), nil
			}
			return newStructuredError(ErrCodeLoadFailed,
				fmt.Sprintf("failed to load provider %q: %v", name, resolveErr),
				WithField("provider"),
				WithSuggestion("Check plugin pool configuration and provider availability"),
				WithRelatedTools("list_providers"),
			), nil
		}
		defer release()
		s.syncPoolProviderDescriptors(resolvedPluginKey, name, prevVersion)
		prov, ok = s.registry.Get(name)
	}
	if ok && s.pluginPool != nil {
		if _, isWrapper := prov.(*plugin.ProviderWrapper); isWrapper {
			if _, owned := s.pluginPool.DependencyForProvider(name); !owned {
				if s.descriptorCache != nil {
					s.descriptorCache.Invalidate(name)
				}
				return newStructuredError(ErrCodeLoadFailed,
					fmt.Sprintf("provider %q is no longer backed by an active plugin pool entry", name),
					WithField("provider"),
					WithSuggestion("Retry the request or verify plugin pool availability"),
					WithRelatedTools("list_providers"),
				), nil
			}
		}
	}
	if ok && pluginVersion != "" {
		if desc := prov.Descriptor(); desc != nil && desc.Version != nil && desc.Version.String() != requestedVerNorm {
			return newStructuredError(ErrCodeVersionMismatch,
				fmt.Sprintf("provider %q is loaded at version %s but version %s was requested", name, desc.Version, pluginVersion),
				WithField("plugin_version"),
				WithSuggestion("Restart the MCP session to load a different provider version"),
			), nil
		}
	}
	if !ok {
		availableNames := ""
		if names := s.registry.List(); len(names) > 0 {
			availableNames = fmt.Sprintf(". Available providers: %v", names)
		}
		return newStructuredError(ErrCodeNotFound,
			fmt.Sprintf("provider %q not found%s", name, availableNames),
			WithField("provider"),
			WithSuggestion("Use list_providers to see available provider names"),
			WithRelatedTools("list_providers"),
		), nil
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
		// Convert struct to map for CEL access.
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

func sameOfficialDependency(poolDep, officialDep solution.PluginDependency) bool {
	return poolDep.Name == officialDep.Name &&
		poolDep.Catalog == officialDep.Catalog &&
		poolDep.LocalName() == officialDep.LocalName() &&
		poolDep.ArtifactName() == officialDep.ArtifactName() &&
		poolDep.Registry() == officialDep.Registry() &&
		poolDep.HasBuilt() == officialDep.HasBuilt()
}

func (s *Server) syncPoolProviderDescriptors(pluginKey, requestedName, prevVersion string) {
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
		curProv, curOK := s.registry.Get(pName)
		if !curOK {
			s.descriptorCache.Invalidate(pName)
			continue
		}
		d := curProv.Descriptor()
		if d == nil || d.Version == nil {
			continue
		}
		newVer := d.Version.String()
		staleCache := pName == requestedName && prevVersion != "" && newVer != prevVersion
		if !staleCache {
			if cachedDesc := s.descriptorCache.Get(pName); cachedDesc != nil && cachedDesc.Version != nil && cachedDesc.Version.String() != newVer {
				staleCache = true
			}
		}
		if staleCache {
			s.descriptorCache.Invalidate(pName)
		}
	}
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
