// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/oakwood-commons/scafctl/pkg/paths"
	"github.com/oakwood-commons/scafctl/pkg/provider"
)

// DescriptorCache persists provider descriptors as JSON files so that
// schemas are available without spawning plugin processes. Each entry
// is keyed by provider name, optionally bound to the cached binary's
// path, size, and modification timestamp, and expires after a configurable TTL.
//
// Cache layout:
//
//	<dir>/<name>.json
type DescriptorCache struct {
	dir string
	ttl time.Duration
}

// descriptorCacheEntry wraps a descriptor with a timestamp and optional binary
// identity metadata for TTL and binary-change checks.
type descriptorCacheEntry struct {
	CachedAt      time.Time           `json:"cachedAt"`
	BinaryPath    string              `json:"binaryPath,omitempty"`
	BinarySize    int64               `json:"binarySize,omitempty"`
	BinaryModNano int64               `json:"binaryModNano,omitempty"`
	Descriptor    provider.Descriptor `json:"descriptor"`
}

// NewDescriptorCache creates a cache backed by the given directory.
// If dir is empty, the default XDG path (paths.ProviderSchemaCacheDir()) is used.
// TTL controls how long entries are considered fresh; zero means entries never expire.
func NewDescriptorCache(dir string, ttl time.Duration) *DescriptorCache {
	if dir == "" {
		dir = paths.ProviderSchemaCacheDir()
	}
	return &DescriptorCache{dir: dir, ttl: ttl}
}

// Get retrieves a cached descriptor by provider name without checking binary stats.
// Returns nil if the entry does not exist, has expired, or is invalid.
func (c *DescriptorCache) Get(name string) *provider.Descriptor {
	desc, ok := c.GetForBinary(name, "")
	if !ok {
		return nil
	}
	return desc
}

// GetForBinary retrieves a cached descriptor for name, verifying when binaryPath
// is non-empty that the entry was bound to binaryPath and still matches its
// current on-disk path, byte size, and modification timestamp.
func (c *DescriptorCache) GetForBinary(name, binaryPath string) (*provider.Descriptor, bool) {
	if c == nil {
		return nil, false
	}
	p, err := c.safePath(name)
	if err != nil {
		return nil, false
	}
	data, err := os.ReadFile(p) //nolint:gosec // G304: p is validated to stay inside c.dir by safePath
	if err != nil {
		return nil, false
	}
	var entry descriptorCacheEntry
	if err := json.Unmarshal(data, &entry); err != nil {
		return nil, false
	}
	if c.ttl > 0 && time.Since(entry.CachedAt) > c.ttl {
		return nil, false
	}
	// Validate required fields to prevent nil-pointer panics downstream.
	if entry.Descriptor.Name == "" || entry.Descriptor.Version == nil {
		return nil, false
	}
	if binaryPath != "" {
		if entry.BinaryPath == "" {
			return nil, false
		}
		fi, statErr := os.Stat(binaryPath)
		if statErr != nil || fi.IsDir() {
			return nil, false
		}
		if filepath.Clean(entry.BinaryPath) != filepath.Clean(binaryPath) ||
			entry.BinarySize != fi.Size() ||
			entry.BinaryModNano != fi.ModTime().UnixNano() {
			return nil, false
		}
	}
	return &entry.Descriptor, true
}

// Put stores a descriptor in the cache without binding it to a specific binary file.
func (c *DescriptorCache) Put(name string, desc provider.Descriptor) error {
	return c.PutForBinary(name, "", desc)
}

// PutForBinary stores a descriptor for name and, when binaryPath points to an
// existing regular file, binds the cache entry to its path, size, and mtime.
func (c *DescriptorCache) PutForBinary(name, binaryPath string, desc provider.Descriptor) error {
	if binaryPath == "" {
		return c.writeEntry(name, BinaryFingerprint{}, desc)
	}
	fi, statErr := os.Stat(binaryPath)
	if statErr != nil {
		return fmt.Errorf("stat provider binary %s: %w", binaryPath, statErr)
	}
	if fi.IsDir() {
		return fmt.Errorf("provider binary path %s is a directory", binaryPath)
	}
	return c.writeEntry(name, BinaryFingerprint{
		Path:    filepath.Clean(binaryPath),
		Size:    fi.Size(),
		ModNano: fi.ModTime().UnixNano(),
	}, desc)
}

// PutForFingerprint stores a descriptor for name bound to fp only when the
// current on-disk file at fp.Path still matches fp's size and modification
// timestamp.
func (c *DescriptorCache) PutForFingerprint(name string, fp BinaryFingerprint, desc provider.Descriptor) error {
	if c == nil {
		return fmt.Errorf("descriptor cache is nil")
	}
	if fp.Path == "" {
		return nil
	}
	cur, ok := StatBinaryFingerprint(fp.Path)
	if !ok || cur != fp {
		return nil
	}
	return c.writeEntry(name, fp, desc)
}

func (c *DescriptorCache) writeEntry(name string, fp BinaryFingerprint, desc provider.Descriptor) error {
	if c == nil {
		return fmt.Errorf("descriptor cache is nil")
	}
	p, err := c.safePath(name)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(c.dir, 0o755); err != nil {
		return err
	}
	entry := descriptorCacheEntry{
		CachedAt:      time.Now(),
		BinaryPath:    fp.Path,
		BinarySize:    fp.Size,
		BinaryModNano: fp.ModNano,
		Descriptor:    desc,
	}
	data, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	return os.WriteFile(p, data, 0o600)
}

// Invalidate removes a cached entry by provider name.
func (c *DescriptorCache) Invalidate(name string) {
	if c == nil {
		return
	}
	if p, err := c.safePath(name); err == nil {
		os.Remove(p)
	}
}

// InvalidateByPluginArtifact removes cached descriptor entries bound to the
// named plugin artifact's binary directory or filename (such as providers
// exported under distinct names by a multi-provider plugin bundle), as well as
// legacy or unbound entries lacking binary identity metadata.
func (c *DescriptorCache) InvalidateByPluginArtifact(artifactName string) {
	if c == nil || c.dir == "" || !IsValidPluginSegment(artifactName) {
		return
	}
	entries, err := os.ReadDir(c.dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if entry.IsDir() || entry.Type()&os.ModeSymlink != 0 || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		p := filepath.Join(c.dir, entry.Name())
		data, readErr := os.ReadFile(p) //nolint:gosec // G304: entry.Name() comes from os.ReadDir(c.dir)
		if readErr != nil {
			continue
		}
		var cached descriptorCacheEntry
		if jsonErr := json.Unmarshal(data, &cached); jsonErr != nil {
			_ = os.Remove(p)
			continue
		}
		if descriptorEntryMatchesArtifact(cached.BinaryPath, artifactName) {
			_ = os.Remove(p)
		}
	}
}

func descriptorEntryMatchesArtifact(binaryPath, artifactName string) bool {
	if binaryPath == "" {
		return true
	}
	slashed := filepath.ToSlash(filepath.Clean(binaryPath))
	base := path.Base(slashed)
	if ext := path.Ext(base); strings.EqualFold(ext, ".exe") {
		base = base[:len(base)-len(ext)]
	}
	if base == artifactName {
		return true
	}
	for _, seg := range []string{"/provider/", "/providers/", "/plugins/"} {
		if strings.Contains(slashed, seg+artifactName+"/") {
			return true
		}
	}
	return false
}

// InvalidateAll removes all cached entries.
func (c *DescriptorCache) InvalidateAll() {
	if c == nil {
		return
	}
	os.RemoveAll(c.dir)
}

// Dir returns the cache directory path.
func (c *DescriptorCache) Dir() string {
	if c == nil {
		return ""
	}
	return c.dir
}

// safePath returns the filesystem path for a provider name after validating
// that it does not contain path separators or traversal sequences.
func (c *DescriptorCache) safePath(name string) (string, error) {
	if name == "" || strings.ContainsAny(name, "/\\") || strings.Contains(name, "..") {
		return "", fmt.Errorf("invalid provider name for cache key: %q", name)
	}
	p := filepath.Join(c.dir, name+".json")
	// Belt-and-suspenders: verify the cleaned path stays under c.dir.
	if !strings.HasPrefix(p, filepath.Clean(c.dir)+string(filepath.Separator)) {
		return "", fmt.Errorf("resolved cache path escapes cache directory: %q", name)
	}
	return p, nil
}
