// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"

	"github.com/Masterminds/semver/v3"
	"github.com/oakwood-commons/scafctl/pkg/solution"
)

// PruneOptions configures a prune operation.
type PruneOptions struct {
	// Keep is the number of most recent versions to retain per plugin.
	// Defaults to 1 if <= 0.
	Keep int

	// Names limits pruning to the specified plugin names or cache keys.
	// If empty, all cached plugins (matching Kind, when set) are pruned.
	Names []string

	// Kind optionally restricts pruning to "provider" or "auth-handler".
	Kind string

	// Platform limits pruning to the specified platform.
	// If empty, all platforms are pruned.
	Platform string

	// All removes all cached plugins (requires Force).
	All bool

	// Force skips confirmation for destructive operations.
	Force bool
}

// PruneResult describes the outcome of a prune operation for a single plugin version.
type PruneResult struct {
	Name         string `json:"name" yaml:"name" doc:"Plugin name"`
	Kind         string `json:"kind" yaml:"kind" doc:"Plugin kind (provider or auth-handler)"`
	Version      string `json:"version" yaml:"version" doc:"Removed version"`
	Platform     string `json:"platform" yaml:"platform" doc:"Platform"`
	Path         string `json:"path" yaml:"path" doc:"Removed path"`
	Size         int64  `json:"size" yaml:"size" doc:"Freed bytes"`
	RegistryHash string `json:"registryHash,omitempty" yaml:"registryHash,omitempty" doc:"Registry hash directory"`
}

// PruneSkipped describes an entry that could not be removed.
type PruneSkipped struct {
	Name     string `json:"name" yaml:"name" doc:"Plugin name"`
	Kind     string `json:"kind,omitempty" yaml:"kind,omitempty" doc:"Plugin kind (provider or auth-handler)"`
	Version  string `json:"version,omitempty" yaml:"version,omitempty" doc:"Skipped version"`
	Platform string `json:"platform,omitempty" yaml:"platform,omitempty" doc:"Platform"`
	Reason   string `json:"reason" yaml:"reason" doc:"Why removal failed"`
}

// PruneSummary holds the full result of a prune operation.
type PruneSummary struct {
	Removed    []PruneResult  `json:"removed" yaml:"removed" doc:"Removed entries"`
	Skipped    []PruneSkipped `json:"skipped,omitempty" yaml:"skipped,omitempty" doc:"Entries that could not be removed"`
	TotalFreed int64          `json:"totalFreed" yaml:"totalFreed" doc:"Total bytes freed"`
}

func pruneResultFromCached(p CachedPlugin) PruneResult {
	bareName, kind := PluginKindFromCacheKey(p.Name)
	return PruneResult{
		Name:         bareName,
		Kind:         string(kind),
		Version:      p.Version,
		Platform:     p.Platform,
		Path:         p.Path,
		Size:         p.Size,
		RegistryHash: p.RegistryHash,
	}
}

// Prune removes old cached plugin versions according to the given options.
// It returns the list of removed entries. If dryRun is true, nothing is
// deleted but the results reflect what would be removed.
func (c *Cache) Prune(opts PruneOptions, dryRun bool) (*PruneSummary, error) {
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

	if opts.All && !opts.Force {
		return nil, fmt.Errorf("--all requires --force to confirm removal of all cached plugins")
	}

	if opts.All {
		return c.pruneAll(opts.Kind, dryRun)
	}

	// For targeted prune: keep=0 removes everything for the named plugins.
	if opts.Keep == 0 && opts.Force && len(opts.Names) > 0 {
		// Intentional full removal of specific plugins -- allow it.
	} else if opts.Keep <= 0 {
		opts.Keep = 1
	}

	all, err := c.List()
	if err != nil {
		return nil, fmt.Errorf("listing cached plugins: %w", err)
	}

	// Filter by names (matching either bare name or on-disk cache key) if specified.
	nameSet := make(map[string]bool, len(opts.Names))
	for _, n := range opts.Names {
		nameSet[n] = true
	}

	// Group by (cacheKey, platform).
	type groupKey struct {
		name     string
		platform string
	}
	groups := make(map[groupKey][]CachedPlugin)
	for _, p := range all {
		bareName, kind := PluginKindFromCacheKey(p.Name)
		if opts.Kind != "" && string(kind) != opts.Kind {
			continue
		}
		matchedName := nameSet[p.Name] || (opts.Kind == string(solution.PluginKindAuthHandler) && nameSet[bareName])
		if len(nameSet) > 0 && !matchedName {
			continue
		}
		if opts.Platform != "" && p.Platform != opts.Platform {
			continue
		}
		key := groupKey{name: p.Name, platform: p.Platform}
		groups[key] = append(groups[key], p)
	}

	var summary PruneSummary

	// Sort group keys for deterministic output ordering.
	keys := make([]groupKey, 0, len(groups))
	for k := range groups {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		ni, ki := PluginKindFromCacheKey(keys[i].name)
		nj, kj := PluginKindFromCacheKey(keys[j].name)
		if ni != nj {
			return ni < nj
		}
		if ki != kj {
			return ki < kj
		}
		return keys[i].platform < keys[j].platform
	})

	for _, key := range keys {
		plugins := groups[key]
		removals := selectPruneTargets(plugins, opts.Keep)
		for _, r := range removals {
			bareName, kind := PluginKindFromCacheKey(r.Name)
			if !dryRun {
				versionDir := filepath.Dir(filepath.Dir(c.binaryPath(r.Name, r.Version, r.Platform, r.RegistryHash)))
				platformDir := filepath.Dir(c.binaryPath(r.Name, r.Version, r.Platform, r.RegistryHash))
				if err := os.RemoveAll(platformDir); err != nil {
					summary.Skipped = append(summary.Skipped, PruneSkipped{
						Name:     bareName,
						Kind:     string(kind),
						Version:  r.Version,
						Platform: r.Platform,
						Reason:   err.Error(),
					})
					continue
				}
				// Clean up empty version and registry-hash directories.
				cleanEmptyDir(versionDir)
				if r.RegistryHash != "" {
					cleanEmptyDir(filepath.Dir(versionDir))
				}
			}
			summary.Removed = append(summary.Removed, pruneResultFromCached(r))
			summary.TotalFreed += r.Size
		}
		// Clean up the plugin directory when all subdirectories have been removed.
		if !dryRun && len(removals) > 0 {
			nameDir := filepath.Join(c.dir, key.name)
			cleanEmptyDir(nameDir)
		}
	}

	return &summary, nil
}

// pruneAll removes all cached plugin contents (optionally restricted by kindFilter).
func (c *Cache) pruneAll(kindFilter string, dryRun bool) (*PruneSummary, error) {
	all, err := c.List()
	if err != nil {
		return nil, fmt.Errorf("listing cached plugins: %w", err)
	}

	var summary PruneSummary
	for _, p := range all {
		_, kind := PluginKindFromCacheKey(p.Name)
		if kindFilter != "" && string(kind) != kindFilter {
			continue
		}
		summary.Removed = append(summary.Removed, pruneResultFromCached(p))
		summary.TotalFreed += p.Size
	}

	if !dryRun {
		entries, err := os.ReadDir(c.dir)
		if err != nil && !os.IsNotExist(err) {
			return nil, fmt.Errorf("reading cache directory: %w", err)
		}
		for _, entry := range entries {
			bareName, kind := PluginKindFromCacheKey(entry.Name())
			if kindFilter != "" && string(kind) != kindFilter {
				continue
			}
			if err := os.RemoveAll(filepath.Join(c.dir, entry.Name())); err != nil {
				summary.Skipped = append(summary.Skipped, PruneSkipped{
					Name:   bareName,
					Kind:   string(kind),
					Reason: err.Error(),
				})
				// Recalculate removed: exclude entries under this cache directory.
				filtered := summary.Removed[:0]
				for _, r := range summary.Removed {
					if r.Name != bareName || r.Kind != string(kind) {
						filtered = append(filtered, r)
					} else {
						summary.TotalFreed -= r.Size
					}
				}
				summary.Removed = filtered
			}
		}
	}

	return &summary, nil
}

// selectPruneTargets selects which plugins from a same-name, same-platform
// group should be removed (keeping the newest `keep` versions).
func selectPruneTargets(plugins []CachedPlugin, keep int) []CachedPlugin {
	if len(plugins) <= keep {
		return nil
	}

	// Sort by semver descending (newest first).
	sort.Slice(plugins, func(i, j int) bool {
		vi, ei := semver.NewVersion(plugins[i].Version)
		vj, ej := semver.NewVersion(plugins[j].Version)
		if ei != nil || ej != nil {
			// Fallback to lexicographic for non-semver.
			return plugins[i].Version > plugins[j].Version
		}
		return vi.GreaterThan(vj)
	})

	// Everything after the first `keep` entries gets removed.
	return plugins[keep:]
}

// cleanEmptyDir removes a directory if it is empty.
func cleanEmptyDir(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	if len(entries) == 0 {
		os.Remove(dir)
	}
}
