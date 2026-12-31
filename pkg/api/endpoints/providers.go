// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package endpoints

import (
	"context"
	"fmt"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/oakwood-commons/scafctl/pkg/api"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	provdetail "github.com/oakwood-commons/scafctl/pkg/provider/detail"
	"github.com/oakwood-commons/scafctl/pkg/provider/official"
	"github.com/oakwood-commons/scafctl/pkg/solution"
)

// TODO: provider endpoint functions still use the old provider registry. need to review and update if needed.
// ensureAPIProvider attempts to auto-resolve an official plugin provider via
// the plugin pool. On success, returns the resolved provider and a non-nil
// release function that the caller must defer. Returns an error if the
// provider cannot be loaded.
func ensureAPIProvider(ctx context.Context, hctx *api.HandlerContext, name string) (provider.Provider, func(), error) {
	if hctx.PluginPool == nil || hctx.OfficialProviders == nil {
		return nil, nil, api.NotFoundError("provider", name)
	}
	op, found := hctx.OfficialProviders.Get(name)
	if !found {
		return nil, nil, api.NotFoundError("provider", name)
	}
	dep := op.ToPluginDependency()
	if dep.Catalog == "" {
		dep.Catalog = official.CatalogName
	}
	denyPolicy := hctx.EffectiveDenyPolicy(ctx)
	if denyPolicy.IsDenied(dep.Catalog, dep.ArtifactName()) || api.IsProviderDenied(denyPolicy, name, dep.Catalog) {
		return nil, nil, huma.NewError(http.StatusForbidden,
			fmt.Sprintf("failed to load plugin for provider %q: plugin %q: %v", name, dep.ArtifactName(), plugin.ErrPluginDenied))
	}
	acq, err := hctx.PluginPool.EnsureAndAcquire(ctx, []solution.PluginDependency{dep})
	if err != nil {
		status := plugin.PoolErrorHTTPStatus(err)
		return nil, nil, huma.NewError(status, fmt.Sprintf("failed to load plugin for provider %q: %v", name, err))
	}
	if err := plugin.CheckAcquisition(acq, 1); err != nil {
		acq.Release()
		return nil, nil, huma.NewError(http.StatusInternalServerError, fmt.Sprintf("failed to load plugin for provider %q: %v", name, err))
	}
	// Look up the exact version the pool acquired, not the declared
	// constraint, so a concurrently loaded newer version is never returned.
	pinned := acq.Deps[0]
	p, ok := hctx.ProviderRegistry.Get(name)
	if !ok && hctx.CompositeRegistry != nil {
		p, ok = hctx.CompositeRegistry.GetExternal(
			name,
			provider.WithCatalogName(pinned.Catalog),
			provider.WithVersionOrConstraint(pinned.Version),
		)
	}
	if !ok {
		acq.Release()
		return nil, nil, api.NotFoundError("provider", name)
	}
	return plugin.WrapAPISandboxedProvider(p), acq.Release, nil
}

// ProviderListItem represents a provider in API responses.
type ProviderListItem struct {
	Name         string   `json:"name" maxLength:"255" example:"http" doc:"Provider name"`
	Version      string   `json:"version,omitempty" maxLength:"50" example:"1.0.0" doc:"Provider version"`
	Capabilities []string `json:"capabilities,omitempty" maxItems:"10" doc:"Provider capabilities"`
	Category     string   `json:"category,omitempty" maxLength:"50" doc:"Provider category"`
	Description  string   `json:"description,omitempty" maxLength:"1000" doc:"Provider description"`
}

// ProviderListResponse wraps a list of providers.
type ProviderListResponse struct {
	Body struct {
		Items      []ProviderListItem `json:"items" doc:"List of providers"`
		Pagination api.PaginationInfo `json:"pagination" doc:"Pagination metadata"`
	}
}

// ProviderDetailResponse wraps a single provider's details.
type ProviderDetailResponse struct {
	Body struct {
		Name            string    `json:"name" maxLength:"255" example:"http" doc:"Provider name"`
		Version         string    `json:"version,omitempty" maxLength:"50" doc:"Provider version"`
		Capabilities    []string  `json:"capabilities,omitempty" maxItems:"10" doc:"Provider capabilities"`
		Category        string    `json:"category,omitempty" maxLength:"50" doc:"Provider category"`
		Description     string    `json:"description,omitempty" maxLength:"1000" doc:"Provider description"`
		InputSchema     any       `json:"inputSchema,omitempty" doc:"Input JSON schema"`
		OutputSchemas   any       `json:"outputSchemas,omitempty" doc:"Output schemas by operation"`
		WriteOperations *[]string `json:"writeOperations,omitempty" maxItems:"500" doc:"Operation names that mutate external state"`
		Operations      any       `json:"operations,omitempty" doc:"Per-operation metadata"`
	}
}

// ProviderSchemaResponse wraps a provider's JSON schema.
type ProviderSchemaResponse struct {
	Body struct {
		Name       string `json:"name" maxLength:"255" doc:"Provider name"`
		SchemaData any    `json:"schema" doc:"JSON Schema"`
	}
}

// RegisterProviderEndpoints registers provider-related API endpoints.
func RegisterProviderEndpoints(humaAPI huma.API, hctx *api.HandlerContext, prefix string) {
	huma.Register(humaAPI, withDefaults(huma.Operation{
		OperationID: "list-providers",
		Method:      http.MethodGet,
		Path:        fmt.Sprintf("%s/providers", prefix),
		Summary:     "List registered providers",
		Description: "Returns all registered providers with optional CEL filtering.",
		Tags:        []string{"Providers"},
	}, hctx, http.StatusOK), func(ctx context.Context, input *struct {
		api.PaginationParams
		api.FilterParam
	},
	) (*ProviderListResponse, error) {
		if hctx.ProviderRegistry == nil {
			resp := &ProviderListResponse{}
			resp.Body.Items = []ProviderListItem{}
			resp.Body.Pagination = api.NewPaginationInfo(0, input.Page, input.PerPage)
			return resp, nil
		}

		items := buildFilteredProviderList(hctx.ProviderRegistry, hctx.EffectiveDenyPolicy(ctx))

		// Apply CEL filter
		if input.Filter != "" {
			filtered, err := api.FilterItems(ctx, items, input.Filter)
			if err != nil {
				return nil, huma.NewError(http.StatusBadRequest, fmt.Sprintf("invalid filter: %v", err))
			}
			items = filtered
		}

		total := len(items)
		paged := api.Paginate(items, input.Page, input.PerPage)
		pagination := api.NewPaginationInfo(total, input.Page, input.PerPage)

		resp := &ProviderListResponse{}
		resp.Body.Items = paged
		resp.Body.Pagination = pagination
		return resp, nil
	})

	huma.Register(humaAPI, withDefaults(huma.Operation{
		OperationID: "get-provider",
		Method:      http.MethodGet,
		Path:        fmt.Sprintf("%s/providers/{name}", prefix),
		Summary:     "Get provider details",
		Description: "Returns detailed information about a specific provider.",
		Tags:        []string{"Providers"},
	}, hctx, http.StatusOK), func(ctx context.Context, input *struct {
		Name string `path:"name" maxLength:"255" doc:"Provider name"`
	},
	) (*ProviderDetailResponse, error) {
		if hctx.ProviderRegistry == nil {
			return nil, api.NotFoundError("provider", input.Name)
		}

		denyPolicy := hctx.EffectiveDenyPolicy(ctx)
		p, ok := hctx.ProviderRegistry.Get(input.Name)
		if ok {
			_, src := provider.InfoFromInstance(input.Name, p)
			art := provider.ArtifactName(p, input.Name)
			if api.IsProviderDenied(denyPolicy, input.Name, src) || (art != input.Name && api.IsProviderDenied(denyPolicy, art, src)) {
				return nil, huma.NewError(http.StatusForbidden,
					fmt.Sprintf("failed to load plugin for provider %q: plugin %q: %v", input.Name, art, plugin.ErrPluginDenied))
			}
		} else {
			// Try auto-resolving via the plugin pool
			resolved, release, err := ensureAPIProvider(ctx, hctx, input.Name)
			if err != nil {
				return nil, err
			}
			defer release()
			p = resolved
		}

		desc := p.Descriptor()
		resp := &ProviderDetailResponse{}
		resp.Body.Name = desc.Name
		resp.Body.Version = versionString(desc.Version)
		resp.Body.Description = desc.Description
		resp.Body.Capabilities = capabilityStrings(desc.Capabilities)
		resp.Body.Category = desc.Category
		resp.Body.InputSchema = desc.Schema
		resp.Body.OutputSchemas = desc.OutputSchemas
		if writeOps := desc.EffectiveWriteOperations(); writeOps != nil {
			resp.Body.WriteOperations = &writeOps
		}
		if ops := provdetail.BuildOperationsOutput(desc.Operations); len(ops) > 0 {
			resp.Body.Operations = ops
		}
		return resp, nil
	})

	huma.Register(humaAPI, withDefaults(huma.Operation{
		OperationID: "get-provider-schema",
		Method:      http.MethodGet,
		Path:        fmt.Sprintf("%s/providers/{name}/schema", prefix),
		Summary:     "Get provider JSON schema",
		Description: "Returns the input JSON schema for a specific provider.",
		Tags:        []string{"Providers"},
	}, hctx, http.StatusOK), func(ctx context.Context, input *struct {
		Name string `path:"name" maxLength:"255" doc:"Provider name"`
	},
	) (*ProviderSchemaResponse, error) {
		if hctx.ProviderRegistry == nil {
			return nil, api.NotFoundError("provider", input.Name)
		}

		denyPolicy := hctx.EffectiveDenyPolicy(ctx)
		p, ok := hctx.ProviderRegistry.Get(input.Name)
		if ok {
			_, src := provider.InfoFromInstance(input.Name, p)
			art := provider.ArtifactName(p, input.Name)
			if api.IsProviderDenied(denyPolicy, input.Name, src) || (art != input.Name && api.IsProviderDenied(denyPolicy, art, src)) {
				return nil, huma.NewError(http.StatusForbidden,
					fmt.Sprintf("failed to load plugin for provider %q: plugin %q: %v", input.Name, art, plugin.ErrPluginDenied))
			}
		} else {
			// Try auto-resolving via the plugin pool
			resolved, release, err := ensureAPIProvider(ctx, hctx, input.Name)
			if err != nil {
				return nil, err
			}
			defer release()
			p = resolved
		}

		desc := p.Descriptor()
		resp := &ProviderSchemaResponse{}
		resp.Body.Name = desc.Name
		resp.Body.SchemaData = desc.Schema
		return resp, nil
	})
}

func buildProviderList(reg *provider.Registry) []ProviderListItem {
	return buildFilteredProviderList(reg, nil)
}

func buildFilteredProviderList(reg *provider.Registry, denyPolicy *plugin.DenyPolicy) []ProviderListItem {
	providers := reg.ListProviders()
	items := make([]ProviderListItem, 0, len(providers))
	for _, p := range providers {
		desc := p.Descriptor()
		_, src := provider.InfoFromInstance(desc.Name, p)
		art := provider.ArtifactName(p, desc.Name)
		if api.IsProviderDenied(denyPolicy, desc.Name, src) || (art != desc.Name && api.IsProviderDenied(denyPolicy, art, src)) {
			continue
		}
		items = append(items, ProviderListItem{
			Name:         desc.Name,
			Version:      versionString(desc.Version),
			Capabilities: capabilityStrings(desc.Capabilities),
			Category:     desc.Category,
			Description:  desc.Description,
		})
	}
	return items
}

func capabilityStrings(caps []provider.Capability) []string {
	if len(caps) == 0 {
		return nil
	}
	result := make([]string, len(caps))
	for i, c := range caps {
		result[i] = string(c)
	}
	return result
}

// versionString safely converts a *semver.Version to string.
func versionString(v fmt.Stringer) string {
	if v == nil {
		return ""
	}
	return v.String()
}
