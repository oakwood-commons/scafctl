// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

// Package cache provides domain logic for cache management operations
// including clearing directories, evicting cached plugin binaries, gathering
// cache information, and formatting byte sizes.
package cache

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/oakwood-commons/scafctl/pkg/paths"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal/format"
)

// Kind represents the type of cache to clear.
type Kind string

const (
	// KindAll clears all caches.
	KindAll Kind = "all"
	// KindHTTP clears the HTTP response cache.
	KindHTTP Kind = "http"
	// KindBuild clears the build cache (incremental build fingerprints).
	KindBuild Kind = "build"
	// KindPlugins clears the plugin binary cache.
	KindPlugins Kind = "plugins"
	// KindFingerprints clears the action fingerprint cache.
	KindFingerprints Kind = "fingerprints"
)

// ValidKinds lists all valid cache kinds.
var ValidKinds = []string{string(KindAll), string(KindHTTP), string(KindBuild), string(KindPlugins), string(KindFingerprints)}

// ParseKind validates and normalizes a cache kind string. An empty string
// resolves to KindAll.
func ParseKind(raw string) (Kind, error) {
	normalized := strings.ToLower(strings.TrimSpace(raw))
	switch Kind(normalized) {
	case "", KindAll:
		return KindAll, nil
	case KindHTTP:
		return KindHTTP, nil
	case KindBuild:
		return KindBuild, nil
	case KindPlugins:
		return KindPlugins, nil
	case KindFingerprints:
		return KindFingerprints, nil
	default:
		return "", fmt.Errorf("invalid cache kind %q; valid kinds: %s", raw, strings.Join(ValidKinds, ", "))
	}
}

// ClearOutput represents the result of a cache clear operation.
type ClearOutput struct {
	RemovedFiles int64                 `json:"removedFiles" yaml:"removedFiles" doc:"Number of cached files removed" maximum:"9223372036854775807" example:"3"`
	RemovedBytes int64                 `json:"removedBytes" yaml:"removedBytes" doc:"Total bytes reclaimed" maximum:"9223372036854775807" example:"1048576"`
	RemovedHuman string                `json:"reclaimedHuman" yaml:"reclaimedHuman" doc:"Human-readable reclaimed size" maxLength:"64" example:"1.0 MB"`
	Skipped      []plugin.PruneSkipped `json:"skipped,omitempty" yaml:"skipped,omitempty" doc:"Plugin cache entries skipped because they could not be removed" maxItems:"1000"`
	Kind         string                `json:"kind,omitempty" yaml:"kind,omitempty" doc:"Cache kind cleared" maxLength:"32" example:"all"`
	Name         string                `json:"name,omitempty" yaml:"name,omitempty" doc:"Glob pattern filter" maxLength:"256" example:"aws*"`
}

// Info represents information about a cache directory.
type Info struct {
	Name        string `json:"name" yaml:"name" doc:"Cache display name" maxLength:"64" example:"Plugin Cache"`
	Path        string `json:"path" yaml:"path" doc:"Filesystem path to the cache directory" maxLength:"4096" example:"~/.cache/scafctl/plugins"`
	Size        int64  `json:"size" yaml:"size" doc:"Total size in bytes" maximum:"9223372036854775807" example:"1048576"`
	SizeHuman   string `json:"sizeHuman" yaml:"sizeHuman" doc:"Human-readable size" maxLength:"64" example:"1.0 MB"`
	FileCount   int64  `json:"fileCount" yaml:"fileCount" doc:"Number of cached files" maximum:"9223372036854775807" example:"2"`
	Description string `json:"description" yaml:"description" doc:"Description of cached content" maxLength:"256" example:"Downloaded provider and auth-handler plugins"`
}

// InfoOutput represents aggregated information for multiple cache directories.
type InfoOutput struct {
	Caches     []Info `json:"caches" yaml:"caches" doc:"Per-cache usage entries" maxItems:"16"`
	TotalSize  int64  `json:"totalSize" yaml:"totalSize" doc:"Combined size in bytes" maximum:"9223372036854775807" example:"1048576"`
	TotalHuman string `json:"totalHuman" yaml:"totalHuman" doc:"Human-readable combined size" maxLength:"64" example:"1.0 MB"`
	TotalFiles int64  `json:"totalFiles" yaml:"totalFiles" doc:"Combined number of cached files" maximum:"9223372036854775807" example:"2"`
}

// CollectInfoFor gathers usage information for the HTTP, build, plugin, and
// action fingerprint cache directories scoped to binaryName (defaulting to
// settings.CliBinaryName when binaryName is empty).
func CollectInfoFor(binaryName string) []Info {
	return []Info{
		GetCacheInfo("HTTP Cache", settings.HTTPCacheDirFor(binaryName), "HTTP response cache"),
		GetCacheInfo("Build Cache", settings.BuildCacheDirFor(binaryName), "Incremental build fingerprints"),
		GetCacheInfo("Plugin Cache", settings.PluginCacheDirFor(binaryName), "Downloaded provider and auth-handler plugins"),
		GetCacheInfo("Fingerprint Cache", settings.FingerprintCacheDirFor(binaryName), "Action up-to-date fingerprints"),
	}
}

// ClearByKind clears the cache directory (or directories when kind is KindAll)
// scoped to binaryName, optionally filtering entries by glob pattern. Plugin
// binaries are evicted via the lock-safe plugin pruner so in-use binaries are
// skipped rather than failing the operation.
func ClearByKind(kind Kind, binaryName, pattern string) (ClearOutput, error) {
	var totalFiles int64
	var totalBytes int64
	var skipped []plugin.PruneSkipped

	switch kind {
	case KindAll:
		nonPluginFiles, nonPluginBytes, err := clearNonPluginRoot(settings.CacheDirFor(binaryName), pattern)
		if err != nil {
			return ClearOutput{}, fmt.Errorf("failed to clear cache: %w", err)
		}
		totalFiles += nonPluginFiles
		totalBytes += nonPluginBytes

		pluginFiles, pluginBytes, pluginSkipped, err := ClearPlugins(settings.PluginCacheDirFor(binaryName), pattern)
		if err != nil {
			return ClearOutput{}, err
		}
		totalFiles += pluginFiles
		totalBytes += pluginBytes
		skipped = pluginSkipped

	case KindHTTP:
		files, bytes, err := ClearDirectory(settings.HTTPCacheDirFor(binaryName), pattern)
		if err != nil {
			return ClearOutput{}, fmt.Errorf("failed to clear HTTP cache: %w", err)
		}
		totalFiles += files
		totalBytes += bytes

	case KindBuild:
		files, bytes, err := ClearDirectory(settings.BuildCacheDirFor(binaryName), pattern)
		if err != nil {
			return ClearOutput{}, fmt.Errorf("failed to clear build cache: %w", err)
		}
		totalFiles += files
		totalBytes += bytes

	case KindPlugins:
		files, bytes, pluginSkipped, err := ClearPlugins(settings.PluginCacheDirFor(binaryName), pattern)
		if err != nil {
			return ClearOutput{}, err
		}
		totalFiles += files
		totalBytes += bytes
		skipped = pluginSkipped

	case KindFingerprints:
		files, bytes, err := ClearDirectory(settings.FingerprintCacheDirFor(binaryName), pattern)
		if err != nil {
			return ClearOutput{}, fmt.Errorf("failed to clear fingerprint cache: %w", err)
		}
		totalFiles += files
		totalBytes += bytes

	default:
		return ClearOutput{}, fmt.Errorf("invalid cache kind %q; valid kinds: %s", kind, strings.Join(ValidKinds, ", "))
	}

	out := ClearOutput{
		RemovedFiles: totalFiles,
		RemovedBytes: totalBytes,
		RemovedHuman: format.Bytes(totalBytes),
		Skipped:      skipped,
		Kind:         string(kind),
	}
	if pattern != "" {
		out.Name = pattern
	}
	return out, nil
}

// ClearPlugins removes cached plugin binaries in dir using the lock-safe plugin
// pruner so locked or in-use binaries are skipped rather than failing the
// operation. When pattern is non-empty, only plugins whose name matches pattern
// (via filepath.Match) are evicted.
func ClearPlugins(dir, pattern string) (int64, int64, []plugin.PruneSkipped, error) {
	if dir == "" {
		dir = settings.PluginCacheDirFor(settings.CliBinaryName)
	}

	pc := plugin.NewCache(dir)
	if pattern == "" {
		summary, err := pc.Prune(plugin.PruneOptions{All: true, Force: true}, false)
		if err != nil {
			return 0, 0, nil, fmt.Errorf("failed to clear plugin cache: %w", err)
		}
		return int64(len(summary.Removed)), summary.TotalFreed, summary.Skipped, nil
	}

	cached, err := pc.List()
	if err != nil {
		return 0, 0, nil, fmt.Errorf("failed to list plugin cache: %w", err)
	}

	seen := make(map[string]struct{}, len(cached))
	var matchedNames []string
	for _, p := range cached {
		if _, ok := seen[p.Name]; ok {
			continue
		}
		if matchPattern(pattern, p.Name) {
			seen[p.Name] = struct{}{}
			matchedNames = append(matchedNames, p.Name)
		}
	}
	if len(matchedNames) == 0 {
		return 0, 0, nil, nil
	}

	summary, err := pc.Prune(plugin.PruneOptions{
		Keep:  0,
		Force: true,
		Names: matchedNames,
	}, false)
	if err != nil {
		return 0, 0, nil, fmt.Errorf("failed to clear plugin cache: %w", err)
	}
	for _, r := range summary.Removed {
		if r.RegistryHash != "" {
			removeDirIfEmpty(filepath.Join(dir, r.Name, r.RegistryHash))
			removeDirIfEmpty(filepath.Join(dir, r.Name))
		}
	}
	return int64(len(summary.Removed)), summary.TotalFreed, summary.Skipped, nil
}

func removeDirIfEmpty(dir string) {
	entries, err := os.ReadDir(dir)
	if err == nil && len(entries) == 0 {
		_ = os.Remove(dir)
	}
}

// clearNonPluginRoot clears every subdirectory and file under rootDir except
// the plugin cache subdirectory (which is cleared separately via ClearPlugins),
// honoring optional glob pattern matching.
func clearNonPluginRoot(rootDir, pattern string) (int64, int64, error) {
	info, err := os.Stat(rootDir)
	if os.IsNotExist(err) {
		return 0, 0, nil
	}
	if err != nil {
		return 0, 0, fmt.Errorf("failed to stat directory: %w", err)
	}
	if !info.IsDir() {
		return 0, 0, fmt.Errorf("path is not a directory: %s", rootDir)
	}

	entries, err := os.ReadDir(rootDir)
	if err != nil {
		return 0, 0, fmt.Errorf("failed to read directory: %w", err)
	}

	var filesRemoved int64
	var bytesRemoved int64
	for _, entry := range entries {
		if entry.Name() == paths.PluginCacheDirName {
			continue
		}
		entryPath := filepath.Join(rootDir, entry.Name())
		if entry.IsDir() {
			files, bytes, clearErr := ClearDirectory(entryPath, pattern)
			if clearErr != nil {
				return filesRemoved, bytesRemoved, clearErr
			}
			filesRemoved += files
			bytesRemoved += bytes
			if pattern == "" && entry.Name() == "artifact" {
				removeDirIfEmpty(entryPath)
			}
			continue
		}
		if pattern == "" || matchPattern(pattern, entry.Name()) {
			if fi, infoErr := entry.Info(); infoErr == nil {
				bytesRemoved += fi.Size()
			}
			if rmErr := os.RemoveAll(entryPath); rmErr != nil {
				return filesRemoved, bytesRemoved, fmt.Errorf("failed to remove %s: %w", entryPath, rmErr)
			}
			filesRemoved++
		}
	}

	return filesRemoved, bytesRemoved, nil
}

// ClearDirectory removes files from a directory, optionally matching a pattern.
// Returns the number of files removed and total bytes reclaimed.
func ClearDirectory(dir, pattern string) (int64, int64, error) {
	var filesRemoved int64
	var bytesRemoved int64

	// Check if directory exists
	info, err := os.Stat(dir)
	if os.IsNotExist(err) {
		return 0, 0, nil
	}
	if err != nil {
		return 0, 0, fmt.Errorf("failed to stat directory: %w", err)
	}
	if !info.IsDir() {
		return 0, 0, fmt.Errorf("path is not a directory: %s", dir)
	}

	// If no pattern and clearing everything, just remove the whole directory
	if pattern == "" {
		// Calculate size first (excluding sidecar lockfiles from counts)
		_ = filepath.Walk(dir, func(_ string, info os.FileInfo, walkErr error) error {
			if walkErr != nil || info.IsDir() || isLockSidecarName(info.Name()) {
				return nil //nolint:nilerr // Intentionally ignoring walk errors
			}
			bytesRemoved += info.Size()
			filesRemoved++
			return nil
		})

		// Remove the directory contents (but keep the directory itself)
		entries, err := os.ReadDir(dir)
		if err != nil {
			return 0, 0, fmt.Errorf("failed to read directory: %w", err)
		}
		for _, entry := range entries {
			if isLockSidecarName(entry.Name()) {
				continue
			}
			entryPath := filepath.Join(dir, entry.Name())
			if err := os.RemoveAll(entryPath); err != nil {
				return filesRemoved, bytesRemoved, fmt.Errorf("failed to remove %s: %w", entryPath, err)
			}
		}

		return filesRemoved, bytesRemoved, nil
	}

	// With a pattern, only remove matching files
	_ = filepath.Walk(dir, func(filePath string, info os.FileInfo, walkErr error) error {
		if walkErr != nil || info.IsDir() || isLockSidecarName(info.Name()) {
			return nil //nolint:nilerr // Intentionally ignoring walk errors
		}

		if matchPattern(pattern, filepath.Base(filePath)) {
			bytesRemoved += info.Size()
			_ = os.Remove(filePath) //nolint:gosec // G122: path comes from filepath.Walk on a trusted cache directory we own
			filesRemoved++
		}

		return nil
	})

	return filesRemoved, bytesRemoved, nil
}

// matchPattern matches name against a filepath.Match glob pattern, falling back
// to a prefix match when pattern has invalid glob syntax.
func matchPattern(pattern, name string) bool {
	matched, err := filepath.Match(pattern, name)
	if err != nil {
		return strings.HasPrefix(name, strings.TrimSuffix(pattern, "*"))
	}
	return matched
}

// GetCacheInfo returns information about a cache directory.
func GetCacheInfo(name, dir, description string) Info {
	info := Info{
		Name:        name,
		Path:        dir,
		Description: description,
	}

	// Check if directory exists
	stat, err := os.Stat(dir)
	if os.IsNotExist(err) || !stat.IsDir() {
		info.SizeHuman = "0 B"
		return info
	}

	// Calculate size and file count (excluding sidecar lockfiles)
	_ = filepath.Walk(dir, func(_ string, fileInfo os.FileInfo, walkErr error) error {
		if walkErr != nil || fileInfo.IsDir() || isLockSidecarName(fileInfo.Name()) {
			return nil //nolint:nilerr // Intentionally ignoring walk errors
		}
		info.Size += fileInfo.Size()
		info.FileCount++
		return nil
	})

	info.SizeHuman = format.Bytes(info.Size)
	return info
}

func isLockSidecarName(name string) bool {
	return strings.HasPrefix(name, ".") && strings.HasSuffix(name, ".lock")
}
