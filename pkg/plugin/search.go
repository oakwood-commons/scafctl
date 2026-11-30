// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/go-logr/logr"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/catalog/search"
	"github.com/oakwood-commons/scafctl/pkg/solution"
)

// ErrCacheRead indicates that an explicitly configured plugin cache directory
// could not be inspected.
var ErrCacheRead = errors.New("failed to read plugin cache")

// SearchResult represents an installable plugin discovered in a catalog,
// enriched with local plugin cache installation status for a target platform.
type SearchResult struct {
	Name             string `json:"name"                       yaml:"name"                       doc:"Plugin artifact name" example:"github" maxLength:"255"`
	Kind             string `json:"kind"                       yaml:"kind"                       doc:"Plugin kind (provider or auth-handler)" example:"provider" maxLength:"30"`
	Version          string `json:"version"                    yaml:"version"                    doc:"Available catalog version" example:"1.2.0" maxLength:"64"`
	Installed        bool   `json:"installed"                  yaml:"installed"                  doc:"Whether the plugin is cached locally for the current platform"`
	InstalledVersion string `json:"installedVersion,omitempty" yaml:"installedVersion,omitempty" doc:"Locally cached plugin version for the current platform" example:"1.2.0" maxLength:"64"`
	Catalog          string `json:"catalog"                    yaml:"catalog"                    doc:"Source catalog name(s)" example:"official" maxLength:"255"`
	Description      string `json:"description"                yaml:"description"                doc:"Plugin summary description" example:"Interact with the GitHub API" maxLength:"5000"`
	DisplayName      string `json:"displayName,omitempty"      yaml:"displayName,omitempty"      doc:"Human-friendly plugin name" example:"GitHub" maxLength:"128"`
	Category         string `json:"category,omitempty"         yaml:"category,omitempty"         doc:"Plugin category" example:"scm" maxLength:"64"`
	Origin           string `json:"origin,omitempty"           yaml:"origin,omitempty"           doc:"Local catalog artifact provenance" example:"built" maxLength:"255"`
}

// SearchCatalogOptions configures catalog plugin search and local cache enrichment.
type SearchCatalogOptions struct {
	Query             string
	Kinds             []catalog.ArtifactKind
	Catalog           string
	IncludeLocal      bool
	AllCatalogs       bool
	AllVersions       bool
	IncludePreRelease bool
	Insecure          bool
	Cache             *Cache
	StrictCache       bool
	Platform          string
}

// SearchCatalog searches catalogs for installable plugins and enriches results
// with local installation status from opts.Cache for opts.Platform (defaulting
// to CurrentPlatform() when empty).
func SearchCatalog(ctx context.Context, log logr.Logger, opts SearchCatalogOptions) ([]SearchResult, error) {
	kinds := opts.Kinds
	if len(kinds) == 0 {
		kinds = catalog.PluginKinds()
	}

	cachedKeys, cacheErr := InspectCacheRoot(opts.Cache)
	if cacheErr != nil {
		if opts.StrictCache {
			return nil, fmt.Errorf("%w: %w", ErrCacheRead, cacheErr)
		}
		log.V(1).Info("plugin cache unavailable during search, skipping install status enrichment", "error", cacheErr)
	}

	results, err := search.Search(ctx, log, search.Options{
		Query:             opts.Query,
		Kinds:             kinds,
		Catalog:           opts.Catalog,
		IncludeLocal:      opts.IncludeLocal,
		AllCatalogs:       opts.AllCatalogs,
		AllVersions:       opts.AllVersions,
		IncludePreRelease: opts.IncludePreRelease,
		Insecure:          opts.Insecure,
	})
	if err != nil {
		return nil, err
	}

	platform := opts.Platform
	if platform == "" {
		platform = CurrentPlatform()
	}
	return EnrichSearchResults(results, opts.Cache, cachedKeys, platform, opts.AllVersions), nil
}

// EnrichSearchResults attaches local cache installation metadata to catalog
// search results for hostPlatform without escaping the cache root.
func EnrichSearchResults(
	results []search.Result,
	cache *Cache,
	cachedKeys map[string]struct{},
	hostPlatform string,
	allVersions bool,
) []SearchResult {
	if len(results) == 0 {
		return nil
	}
	items := make([]SearchResult, len(results))
	for i, r := range results {
		var installed bool
		var installedVer string
		if len(cachedKeys) > 0 && IsValidPluginSegment(r.Name) {
			cacheKey := PluginCacheKey(r.Name, solution.PluginKind(r.Kind))
			if _, present := cachedKeys[cacheKey]; present {
				installed, installedVer = ResolveCachedVersion(cache, cacheKey, r.Version, hostPlatform, allVersions)
			}
		}
		items[i] = SearchResult{
			Name:             r.Name,
			Kind:             r.Kind,
			Version:          r.Version,
			Installed:        installed,
			InstalledVersion: installedVer,
			Catalog:          r.Catalog,
			Description:      r.Description,
			DisplayName:      r.DisplayName,
			Category:         r.Category,
			Origin:           r.Origin,
		}
	}
	return items
}

// InspectCacheRoot validates that the root plugin cache directory is either
// absent or a readable directory and returns the set of top-level cached
// plugin keys without descending into version or platform directories.
func InspectCacheRoot(cache *Cache) (map[string]struct{}, error) {
	if cache == nil {
		return nil, nil
	}
	dir := cache.Dir()
	info, err := os.Stat(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("reading plugin cache: %w", err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("reading plugin cache: not a directory: %s", dir)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("reading plugin cache: %w", err)
	}
	if len(entries) == 0 {
		return nil, nil
	}
	keys := make(map[string]struct{}, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
			keys[entry.Name()] = struct{}{}
		}
	}
	return keys, nil
}

// ResolveCachedVersion checks whether cacheKey is cached for hostPlatform,
// validating every untrusted catalog name, version (including the v-trimmed
// fallback), and platform segment before probing on-disk paths.
func ResolveCachedVersion(cache *Cache, cacheKey, resultVersion, hostPlatform string, allVersions bool) (bool, string) {
	baseName, _ := PluginKindFromCacheKey(cacheKey)
	if cache == nil || !IsValidPluginSegment(cacheKey) || !IsValidPluginSegment(baseName) {
		return false, ""
	}
	if ValidateTargetPlatform(hostPlatform) != nil {
		return false, ""
	}
	if allVersions && resultVersion != "" && resultVersion != "latest" {
		if IsValidPluginSegment(resultVersion) {
			if _, ok, err := cache.ResolveVersion(cacheKey, resultVersion, hostPlatform); err == nil && ok {
				return true, resultVersion
			}
		}
		if trimmed := strings.TrimPrefix(resultVersion, "v"); trimmed != resultVersion && IsValidPluginSegment(trimmed) {
			if _, ok, err := cache.ResolveVersion(cacheKey, trimmed, hostPlatform); err == nil && ok {
				return true, trimmed
			}
		}
		return false, ""
	}
	if _, cachedVer, ok := cache.GetLatestCached(cacheKey, hostPlatform); ok {
		return true, cachedVer
	}
	return false, ""
}
