// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
)

// UpdateTarget specifies the semver boundary for updates.
type UpdateTarget string

const (
	// UpdateTargetLatest allows updates to any newer version.
	UpdateTargetLatest UpdateTarget = "latest"

	// UpdateTargetMinor constrains updates within the same major version (^).
	// For 0.x versions, constrains to same minor (0.x.y only).
	UpdateTargetMinor UpdateTarget = "minor"

	// UpdateTargetPatch constrains updates within the same minor version (~).
	UpdateTargetPatch UpdateTarget = "patch"
)

// UpdateOptions configures an update operation.
type UpdateOptions struct {
	// Names limits updates to the specified plugin names or cache keys.
	// If empty and All is true, all cached plugins (matching Kind, when set) are updated.
	Names []string

	// ExactCacheKeys treats each entry in Names as an already-resolved on-disk
	// cache key instead of expanding bare names across both plugin kinds.
	ExactCacheKeys bool

	// Kind optionally restricts updates to "provider" or "auth-handler".
	Kind string

	// All updates all cached plugins. Required when Names is empty.
	All bool

	// Target specifies the semver constraint boundary.
	Target UpdateTarget

	// Platform overrides the target platform. If empty, CurrentPlatform() is used.
	Platform string

	// ResolveTimeout bounds each catalog version lookup during planning.
	// Zero or negative uses settings.DefaultPluginResolveTimeout.
	ResolveTimeout time.Duration
}

// UpdatePlan describes what an update operation would do.
type UpdatePlan struct {
	Updates  []UpdateEntry   `json:"updates" yaml:"updates" doc:"Plugins with available updates"`
	UpToDate []UpToDateEntry `json:"upToDate" yaml:"upToDate" doc:"Plugins already at latest"`
	Failed   []UpdateError   `json:"failed,omitempty" yaml:"failed,omitempty" doc:"Plugins that failed resolution"`
}

// UpToDateEntry identifies a cached plugin that is already up to date.
type UpToDateEntry struct {
	Name string `json:"name" yaml:"name" doc:"Plugin name"`
	Kind string `json:"kind" yaml:"kind" doc:"Plugin kind (provider or auth-handler)"`
}

// UpdateEntry describes a single pending update.
type UpdateEntry struct {
	Name       string `json:"name" yaml:"name" doc:"Plugin name"`
	Kind       string `json:"kind" yaml:"kind" doc:"Plugin kind (provider or auth-handler)"`
	OldVersion string `json:"oldVersion" yaml:"oldVersion" doc:"Currently cached version"`
	NewVersion string `json:"newVersion" yaml:"newVersion" doc:"Available version"`
}

// UpdateError describes a resolution failure for a plugin.
type UpdateError struct {
	Name  string `json:"name" yaml:"name" doc:"Plugin name"`
	Kind  string `json:"kind,omitempty" yaml:"kind,omitempty" doc:"Plugin kind (provider or auth-handler)"`
	Error string `json:"error" yaml:"error" doc:"Error message"`
}

// PluginKindFromCacheKey infers the plugin kind and bare name from a cache key.
// Cache keys for auth-handlers are prefixed with "auth-handler-".
func PluginKindFromCacheKey(cacheKey string) (name string, kind solution.PluginKind) {
	if strings.HasPrefix(cacheKey, "auth-handler-") {
		return strings.TrimPrefix(cacheKey, "auth-handler-"), solution.PluginKindAuthHandler
	}
	return cacheKey, solution.PluginKindProvider
}

// IsValidPluginSegment reports whether s is a non-empty single path segment
// with no directory separators or traversal components.
func IsValidPluginSegment(s string) bool {
	return s != "" && s != "." && s != ".." && !strings.ContainsAny(s, `/\`)
}

// ValidateTargetPlatform verifies that platform has the os/arch format and
// neither segment contains path separators or traversal components.
func ValidateTargetPlatform(platform string) error {
	osName, arch, err := ParsePlatform(platform)
	if err != nil {
		return err
	}
	if !IsValidPluginSegment(osName) || !IsValidPluginSegment(arch) {
		return fmt.Errorf("invalid platform %q: os and arch must be single path segments", platform)
	}
	return nil
}

// ResolveCachedKeys resolves a bare plugin name (or explicit cache key) to all
// matching cache keys present in cache for platform, optionally restricted by
// kindFilter ("provider" or "auth-handler").
func ResolveCachedKeys(cache *Cache, rawName, kindFilter, platform string) []string {
	if !IsValidPluginSegment(rawName) || cache == nil {
		return nil
	}
	bareName, _ := PluginKindFromCacheKey(rawName)
	if !IsValidPluginSegment(bareName) {
		return nil
	}
	if platform == "" {
		platform = CurrentPlatform()
	} else if ValidateTargetPlatform(platform) != nil {
		return nil
	}

	if strings.HasPrefix(rawName, "auth-handler-") {
		if kindFilter != "" && kindFilter != string(solution.PluginKindAuthHandler) {
			return nil
		}
		if _, _, ok := cache.GetLatestCached(rawName, platform); ok {
			return []string{rawName}
		}
		return nil
	}

	var keys []string
	if kindFilter == "" || kindFilter == string(solution.PluginKindProvider) {
		provKey := PluginCacheKey(rawName, solution.PluginKindProvider)
		if _, _, ok := cache.GetLatestCached(provKey, platform); ok {
			keys = append(keys, provKey)
		}
	}
	if kindFilter == "" || kindFilter == string(solution.PluginKindAuthHandler) {
		authKey := PluginCacheKey(rawName, solution.PluginKindAuthHandler)
		if _, _, ok := cache.GetLatestCached(authKey, platform); ok {
			keys = append(keys, authKey)
		}
	}
	return keys
}

// PlanUpdates checks the catalog for newer versions of cached plugins and
// returns an UpdatePlan describing what would change.
//
// If catalogFetcher is nil, all plugins that require catalog resolution are
// reported as failed with a "no remote catalogs configured" error.
func PlanUpdates(ctx context.Context, cache *Cache, catalogFetcher CatalogFetcher, opts UpdateOptions) (*UpdatePlan, error) {
	if len(opts.Names) == 0 && !opts.All {
		return nil, fmt.Errorf("no plugin names specified; use positional args or --all")
	}
	if opts.Kind != "" && !solution.PluginKind(opts.Kind).IsValid() {
		return nil, fmt.Errorf("invalid plugin kind %q (valid: provider, auth-handler)", opts.Kind)
	}
	if opts.Platform != "" {
		if err := ValidateTargetPlatform(opts.Platform); err != nil {
			return nil, err
		}
	}
	for _, rawName := range opts.Names {
		bareName, _ := PluginKindFromCacheKey(rawName)
		if !IsValidPluginSegment(rawName) || !IsValidPluginSegment(bareName) {
			return nil, fmt.Errorf("invalid plugin name %q: must be a single path segment", rawName)
		}
	}

	platform := opts.Platform
	if platform == "" {
		platform = CurrentPlatform()
	}
	resolveTimeout := opts.ResolveTimeout
	if resolveTimeout <= 0 {
		resolveTimeout = settings.DefaultPluginResolveTimeout
	}

	target := opts.Target
	if target == "" {
		target = UpdateTargetLatest
	}

	// Determine which plugins to check.
	var cacheKeys []string
	if opts.All {
		all, err := cache.List()
		if err != nil {
			return nil, fmt.Errorf("listing cached plugins: %w", err)
		}
		// Deduplicate names that have binaries for the target platform.
		seen := make(map[string]bool)
		for _, p := range all {
			if p.Platform != platform || seen[p.Name] {
				continue
			}
			if opts.Kind != "" {
				_, kind := PluginKindFromCacheKey(p.Name)
				if string(kind) != opts.Kind {
					continue
				}
			}
			seen[p.Name] = true
			cacheKeys = append(cacheKeys, p.Name)
		}
		sort.Strings(cacheKeys)
	} else {
		seen := make(map[string]bool)
		for _, rawName := range opts.Names {
			var matched []string
			if opts.ExactCacheKeys {
				_, keyKind := PluginKindFromCacheKey(rawName)
				if opts.Kind == "" || string(keyKind) == opts.Kind {
					if _, _, ok := cache.GetLatestCached(rawName, platform); ok {
						matched = []string{rawName}
					}
				}
			} else {
				matched = ResolveCachedKeys(cache, rawName, opts.Kind, platform)
			}
			if len(matched) == 0 {
				if opts.Kind != "" {
					return nil, fmt.Errorf("plugin %q (%s) not found in cache; use 'plugins install' to add it", rawName, opts.Kind)
				}
				return nil, fmt.Errorf("plugin %q not found in cache; use 'plugins install' to add it", rawName)
			}
			for _, k := range matched {
				if !seen[k] {
					seen[k] = true
					cacheKeys = append(cacheKeys, k)
				}
			}
		}
	}

	plan := &UpdatePlan{}

	for _, cacheKey := range cacheKeys {
		_, currentVer, ok := cache.GetLatestCached(cacheKey, platform)
		if !ok {
			if opts.All {
				// Skip silently when iterating all — the plugin may
				// exist for a different platform.
				continue
			}
			bareName, _ := PluginKindFromCacheKey(cacheKey)
			return nil, fmt.Errorf("plugin %q not found in cache; use 'plugins install' to add it", bareName)
		}

		name, kind := PluginKindFromCacheKey(cacheKey)
		artifactKind := pluginKindToArtifactKind(kind)

		if catalogFetcher == nil {
			plan.Failed = append(plan.Failed, UpdateError{
				Name:  name,
				Kind:  string(kind),
				Error: "no remote catalogs configured; cannot check for updates",
			})
			continue
		}

		// Build version constraint based on target.
		constraint := buildUpdateConstraint(currentVer, target)

		lookupCtx, cancel := context.WithTimeout(ctx, resolveTimeout)
		info, err := catalogFetcher.ResolvePlugin(lookupCtx, name, artifactKind, constraint)
		cancel()
		if err != nil {
			plan.Failed = append(plan.Failed, UpdateError{
				Name:  name,
				Kind:  string(kind),
				Error: err.Error(),
			})
			continue
		}

		var resolvedVer string
		if info.Reference.Version != nil {
			resolvedVer = info.Reference.Version.String()
		}

		upToDateEntry := UpToDateEntry{Name: name, Kind: string(kind)}
		if resolvedVer == "" || resolvedVer == currentVer {
			plan.UpToDate = append(plan.UpToDate, upToDateEntry)
			continue
		}

		// Compare to ensure it's actually newer.
		current, err := semver.NewVersion(currentVer)
		if err != nil {
			plan.UpToDate = append(plan.UpToDate, upToDateEntry)
			continue
		}
		resolved, err := semver.NewVersion(resolvedVer)
		if err != nil {
			plan.UpToDate = append(plan.UpToDate, upToDateEntry)
			continue
		}
		if !resolved.GreaterThan(current) {
			plan.UpToDate = append(plan.UpToDate, upToDateEntry)
			continue
		}

		plan.Updates = append(plan.Updates, UpdateEntry{
			Name:       name,
			Kind:       string(kind),
			OldVersion: currentVer,
			NewVersion: resolvedVer,
		})
	}

	return plan, nil
}

// buildUpdateConstraint returns a semver constraint string based on the
// current version and the target boundary.
func buildUpdateConstraint(currentVer string, target UpdateTarget) string {
	switch target {
	case UpdateTargetLatest:
		return ""

	case UpdateTargetMinor:
		v, err := semver.NewVersion(currentVer)
		if err != nil {
			return "" // latest
		}
		// For 0.x: constrain to same minor (equivalent to ~0.x.0).
		if v.Major() == 0 {
			return fmt.Sprintf(">=%s, <0.%d.0", currentVer, v.Minor()+1)
		}
		// For 1.x+: constrain to same major (^).
		return fmt.Sprintf(">=%s, <%d.0.0", currentVer, v.Major()+1)

	case UpdateTargetPatch:
		v, err := semver.NewVersion(currentVer)
		if err != nil {
			return "" // latest
		}
		// Constrain to same minor (~).
		return fmt.Sprintf(">=%s, <%d.%d.0", currentVer, v.Major(), v.Minor()+1)
	}

	return ""
}
