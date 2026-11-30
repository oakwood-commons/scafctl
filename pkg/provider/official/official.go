// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

// Package official defines the registry of first-party providers that were
// extracted from scafctl's built-in set into standalone plugin repos. The
// registry drives auto-resolution: when a solution references a provider
// that isn't a built-in or an explicitly declared plugin, the runtime
// checks this list and auto-fetches from the official OCI catalog.
package official

import (
	"context"
	"slices"
	"sort"

	"github.com/oakwood-commons/scafctl/pkg/solution"
)

const (
	// CatalogName is the name of the OCI catalog where official providers are published.
	CatalogName = "official"
)

type contextKey struct{}

// WithRegistry stores an official provider registry in the context.
// Used by RootOptions to propagate the embedder's registry to downstream code.
func WithRegistry(ctx context.Context, r *Registry) context.Context {
	return context.WithValue(ctx, contextKey{}, r)
}

// RegistryFromContext retrieves the official provider registry from the
// context. Returns nil if not set.
func RegistryFromContext(ctx context.Context) *Registry {
	r, _ := ctx.Value(contextKey{}).(*Registry)
	return r
}

// Provider describes an official first-party provider available from the
// oakwood-commons OCI catalog.
type Provider struct {
	// Name is the provider name used in solution YAML (e.g., "static").
	Name string

	// CatalogRef is the OCI artifact name within the catalog
	// (e.g., "static" resolves to ghcr.io/oakwood-commons/providers/static).
	CatalogRef string

	// DefaultVersion is the semver constraint applied when auto-resolving
	// (e.g., ">=0.1.0").
	DefaultVersion string

	// Description is a human-readable summary of what the provider does.
	Description string `json:"description,omitempty" yaml:"description,omitempty" doc:"Human-readable summary of the provider" maxLength:"512" example:"Execute shell commands and capture their output"`

	// Capabilities lists the capabilities declared by the provider so unloaded
	// official plugins remain discoverable under capability filters.
	Capabilities []string `json:"capabilities,omitempty" yaml:"capabilities,omitempty" doc:"Capabilities supported by the provider" maxItems:"16"`

	// AuthHandler names the auth handler paired with this provider when
	// authentication is supported (e.g., "github").
	AuthHandler string `json:"authHandler,omitempty" yaml:"authHandler,omitempty" doc:"Associated auth handler name when authentication is supported" maxLength:"64" pattern:"^[a-z0-9][a-z0-9-]*$" patternDescription:"Lowercase alphanumeric with hyphens" example:"github"`
}

// defaultProviders is the canonical list of all first-party providers that the
// runtime can auto-fetch. Sorted alphabetically by name.
//
// DefaultVersion is "latest" so the catalog resolver picks the newest
// available version. This avoids hard-coding a concrete semver that must
// be bumped after every provider release.
//
// NOTE: "static" and "parameter" were brought back as built-ins due to
// performance overhead -- their sub-microsecond execution time was dominated
// by gRPC serialization cost when used as plugins.
var defaultProviders = []Provider{
	{Name: "cosign", CatalogRef: "cosign", DefaultVersion: "latest", Description: "Sign OCI artifacts using Sigstore/Cosign without external binaries", Capabilities: []string{"action"}},
	{Name: "directory", CatalogRef: "directory", DefaultVersion: "latest", Description: "List and read files and directories from the local filesystem", Capabilities: []string{"from", "action"}},
	{Name: "env", CatalogRef: "env", DefaultVersion: "latest", Description: "Read environment variables from the host system", Capabilities: []string{"from"}},
	{Name: "exec", CatalogRef: "exec", DefaultVersion: "latest", Description: "Execute shell commands and capture their output", Capabilities: []string{"action", "from", "transform"}},
	{Name: "git", CatalogRef: "git", DefaultVersion: "latest", Description: "Query Git repository information (branches, tags, commits, status)", Capabilities: []string{"action", "from"}},
	{Name: "github", CatalogRef: "github", DefaultVersion: "latest", Description: "Interact with the GitHub API (repos, issues, PRs, releases, and more)", Capabilities: []string{"from", "transform", "action", "state"}, AuthHandler: "github"},
	{Name: "hcl", CatalogRef: "hcl", DefaultVersion: "latest", Description: "Parse and evaluate HCL/Terraform configuration files", Capabilities: []string{"from", "transform"}},
	{Name: "identity", CatalogRef: "identity", DefaultVersion: "latest", Description: "Retrieve authenticated identity claims and token metadata", Capabilities: []string{"from"}},
	{Name: "kubeconfig", CatalogRef: "kubeconfig", DefaultVersion: "latest", Description: "Write and manage kubeconfig exec-credential entries and probe cluster auth", Capabilities: []string{"kubeconfig"}},
	{Name: "metadata", CatalogRef: "metadata", DefaultVersion: "latest", Description: "Access runtime metadata such as OS, architecture, and build info", Capabilities: []string{"from"}},
	{Name: "oci", CatalogRef: "oci", DefaultVersion: "latest", Description: "Perform daemonless OCI image and artifact operations", Capabilities: []string{"from", "action"}},
	{Name: "secret", CatalogRef: "secret", DefaultVersion: "latest", Description: "Store and retrieve encrypted secrets using the local credential store", Capabilities: []string{"from"}},
	{Name: "sleep", CatalogRef: "sleep", DefaultVersion: "latest", Description: "Pause execution for a specified duration", Capabilities: []string{"from", "transform", "validation", "authentication", "action"}},
}

// Registry holds the set of known official providers.
type Registry struct {
	providers map[string]Provider
}

// NewRegistry returns the default official provider registry containing
// all first-party providers available for auto-fetch.
func NewRegistry() *Registry {
	return NewRegistryFrom(defaultProviders)
}

// descriptionOrFallback returns the provider's Description if set, or a
// generic fallback string.
func (p Provider) descriptionOrFallback() string {
	if p.Description != "" {
		return p.Description
	}
	return "Official plugin provider (auto-fetched from catalog: " + p.CatalogRef + ")"
}

func cloneProvider(p Provider) Provider {
	p.Capabilities = slices.Clone(p.Capabilities)
	return p
}

// NewRegistryFrom creates a registry from a custom provider list.
// Embedders use this via RootOptions.OfficialProviders to extend or
// replace the default set.
func NewRegistryFrom(providers []Provider) *Registry {
	m := make(map[string]Provider, len(providers))
	for _, p := range providers {
		m[p.Name] = cloneProvider(p)
	}
	return &Registry{providers: m}
}

// DefaultProviders returns a copy of the official provider entries.
// Embedders can append their own entries and pass the result to
// NewRegistryFrom to extend rather than replace the defaults.
func DefaultProviders() []Provider {
	out := make([]Provider, len(defaultProviders))
	for i, p := range defaultProviders {
		out[i] = cloneProvider(p)
	}
	return out
}

// Get returns the official provider entry and true if name is a known
// official provider, or a zero Provider and false otherwise.
func (r *Registry) Get(name string) (Provider, bool) {
	p, ok := r.providers[name]
	if !ok {
		return Provider{}, false
	}
	return cloneProvider(p), true
}

// Has returns true if name is a known official provider.
func (r *Registry) Has(name string) bool {
	_, ok := r.providers[name]
	return ok
}

// Names returns a sorted list of all official provider names.
func (r *Registry) Names() []string {
	names := make([]string, 0, len(r.providers))
	for name := range r.providers {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// Len returns the number of providers in the registry.
func (r *Registry) Len() int {
	return len(r.providers)
}

// ToPluginDependency converts an official provider entry to a
// PluginDependency suitable for the existing plugin auto-fetch pipeline.
func (p Provider) ToPluginDependency() solution.PluginDependency {
	return solution.PluginDependency{
		Name:    p.CatalogRef,
		Kind:    solution.PluginKindProvider,
		Version: p.DefaultVersion,
	}
}
