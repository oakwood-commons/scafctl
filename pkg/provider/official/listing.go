// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package official

import (
	"context"
	"slices"
)

// ListItem is a structured representation of an official provider for
// listing purposes. Both CLI and MCP surfaces use this to avoid
// duplicating the display/description logic.
type ListItem struct {
	Name         string   `json:"name" yaml:"name" doc:"Provider name" maxLength:"64" example:"github"`
	DisplayName  string   `json:"displayName" yaml:"displayName" doc:"Human-friendly display name" maxLength:"128" example:"github"`
	Description  string   `json:"description" yaml:"description" doc:"Human-readable summary of the provider" maxLength:"512" example:"Interact with the GitHub API"`
	Source       string   `json:"source" yaml:"source" doc:"Provider source classification" maxLength:"32" example:"official"`
	Version      string   `json:"version,omitempty" yaml:"version,omitempty" doc:"Default catalog version constraint" maxLength:"64" example:"latest"`
	Capabilities []string `json:"capabilities" yaml:"capabilities" doc:"Declared provider capabilities" maxItems:"16"`
	AuthHandler  string   `json:"authHandler,omitempty" yaml:"authHandler,omitempty" doc:"Associated auth handler name when authentication is supported" maxLength:"64" pattern:"^[a-z0-9][a-z0-9-]*$" patternDescription:"Lowercase alphanumeric with hyphens" example:"github"`
}

// ListItems returns the listing items for all official providers in the
// registry found in ctx. Returns nil if no registry is available.
func ListItems(ctx context.Context) []ListItem {
	reg := RegistryFromContext(ctx)
	if reg == nil {
		return nil
	}

	names := reg.Names()
	items := make([]ListItem, 0, len(names))
	for _, name := range names {
		p, _ := reg.Get(name)
		desc := p.descriptionOrFallback()
		caps := []string{}
		if len(p.Capabilities) > 0 {
			caps = slices.Clone(p.Capabilities)
		}
		items = append(items, ListItem{
			Name:         p.Name,
			DisplayName:  p.Name,
			Description:  desc,
			Source:       "official",
			Version:      p.DefaultVersion,
			Capabilities: caps,
			AuthHandler:  p.AuthHandler,
		})
	}
	return items
}

// Detail returns a map with the structured detail payload for a single
// official provider. Used by both CLI structured output and MCP
// get_provider_schema fallback.
func Detail(p Provider) map[string]any {
	detail := map[string]any{
		"name":        p.Name,
		"source":      "official",
		"catalogRef":  p.CatalogRef,
		"version":     p.DefaultVersion,
		"description": p.descriptionOrFallback(),
	}
	if len(p.Capabilities) > 0 {
		detail["capabilities"] = slices.Clone(p.Capabilities)
	}
	if p.AuthHandler != "" {
		detail["authHandler"] = p.AuthHandler
	}
	return detail
}
