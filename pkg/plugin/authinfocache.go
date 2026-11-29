// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/paths"
	"github.com/oakwood-commons/scafctl/pkg/settings"
)

const (
	// AuthHandlerSchemaCacheDirName is the cache subdirectory storing serialized
	// static AuthHandlerInfo entries alongside cached plugin binaries.
	AuthHandlerSchemaCacheDirName = "auth-handler-schemas"

	// DefaultAuthHandlerProbeTimeout bounds short-lived plugin subprocess probes
	// executed when static AuthHandlerInfo metadata is not yet cached on disk.
	DefaultAuthHandlerProbeTimeout = 10 * time.Second
)

// AuthHandlerInfoCacheDirFor returns the binary-scoped XDG cache directory
// used to persist static AuthHandlerInfo JSON files.
func AuthHandlerInfoCacheDirFor(binaryName string) string {
	return filepath.Join(paths.CacheHome(), settings.SanitizeBinaryName(binaryName), AuthHandlerSchemaCacheDirName)
}

// ValidAuthHandlerName reports whether handlerName is a valid plugin auth-handler
// identifier: a single lowercase alphanumeric/hyphen segment without dots,
// matching WithSecretScope's scafctl.auth.<handler>. prefix isolation rule.
func ValidAuthHandlerName(handlerName string) bool {
	return validSecretScopeName(handlerName)
}

// AuthHandlerInfoCache persists static AuthHandlerInfo metadata as JSON files
// so listing auth handlers does not spawn gRPC plugin subprocesses on every
// invocation. Entries are keyed by handler name, optionally bound to the
// cached binary's path, size, and modification timestamp so upgrades
// invalidate stale metadata automatically.
//
// Cache layout:
//
//	<dir>/<name>.json
type AuthHandlerInfoCache struct {
	dir string
	ttl time.Duration
}

// BinaryFingerprint captures the path, byte size, and modification timestamp
// of a plugin binary at the moment its static metadata is inspected so later
// cache writes skip persistence if the on-disk file was replaced in the meantime.
type BinaryFingerprint struct {
	Path    string
	Size    int64
	ModNano int64
}

// StatBinaryFingerprint snapshots the current BinaryFingerprint of binaryPath.
// Returns (zero, false) when binaryPath is empty, missing, or a directory.
func StatBinaryFingerprint(binaryPath string) (BinaryFingerprint, bool) {
	if binaryPath == "" {
		return BinaryFingerprint{}, false
	}
	fi, err := os.Stat(binaryPath)
	if err != nil || fi.IsDir() {
		return BinaryFingerprint{}, false
	}
	return BinaryFingerprint{
		Path:    filepath.Clean(binaryPath),
		Size:    fi.Size(),
		ModNano: fi.ModTime().UnixNano(),
	}, true
}

type authHandlerInfoCacheEntry struct {
	CachedAt      time.Time       `json:"cachedAt"`
	BinaryPath    string          `json:"binaryPath,omitempty"`
	BinarySize    int64           `json:"binarySize,omitempty"`
	BinaryModNano int64           `json:"binaryModNano,omitempty"`
	Info          AuthHandlerInfo `json:"info"`
}

// NewAuthHandlerInfoCache creates an AuthHandlerInfoCache backed by dir.
// When dir is empty, AuthHandlerInfoCacheDirFor(settings.CliBinaryName) is used.
// A zero ttl means entries do not expire by wall-clock age.
func NewAuthHandlerInfoCache(dir string, ttl time.Duration) *AuthHandlerInfoCache {
	if dir == "" {
		dir = AuthHandlerInfoCacheDirFor(settings.CliBinaryName)
	}
	return &AuthHandlerInfoCache{dir: dir, ttl: ttl}
}

// NewAuthHandlerInfoCacheFor creates an AuthHandlerInfoCache scoped to binaryName.
func NewAuthHandlerInfoCacheFor(binaryName string, ttl time.Duration) *AuthHandlerInfoCache {
	return NewAuthHandlerInfoCache(AuthHandlerInfoCacheDirFor(binaryName), ttl)
}

// Dir returns the cache directory path.
func (c *AuthHandlerInfoCache) Dir() string {
	if c == nil {
		return ""
	}
	return c.dir
}

// Get retrieves cached static metadata for name without checking binary stats.
// Returns nil when absent, expired, or invalid.
func (c *AuthHandlerInfoCache) Get(name string) *AuthHandlerInfo {
	info, ok := c.GetForBinary(name, "")
	if !ok {
		return nil
	}
	return info
}

// GetForBinary retrieves cached static metadata for name, verifying that any
// recorded binary path, size, and modification time still match binaryPath when
// binaryPath is non-empty.
func (c *AuthHandlerInfoCache) GetForBinary(name, binaryPath string) (*AuthHandlerInfo, bool) {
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
	var entry authHandlerInfoCacheEntry
	if err := json.Unmarshal(data, &entry); err != nil {
		return nil, false
	}
	if c.ttl > 0 && time.Since(entry.CachedAt) > c.ttl {
		return nil, false
	}
	if entry.Info.Name == "" {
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

	out := normalizeAuthHandlerInfo(entry.Info)
	return &out, true
}

// Put stores static metadata for name without binding it to a specific binary file.
func (c *AuthHandlerInfoCache) Put(name string, info AuthHandlerInfo) error {
	return c.PutForBinary(name, "", info)
}

// PutForBinary stores static metadata for name and, when binaryPath points to an
// existing regular file, binds the cache entry to its path, size, and mtime.
func (c *AuthHandlerInfoCache) PutForBinary(name, binaryPath string, info AuthHandlerInfo) error {
	if binaryPath == "" {
		return c.writeEntry(name, BinaryFingerprint{}, info)
	}
	fi, statErr := os.Stat(binaryPath)
	if statErr != nil {
		return fmt.Errorf("stat auth handler binary %s: %w", binaryPath, statErr)
	}
	if fi.IsDir() {
		return fmt.Errorf("auth handler binary path %s is a directory", binaryPath)
	}
	return c.writeEntry(name, BinaryFingerprint{
		Path:    filepath.Clean(binaryPath),
		Size:    fi.Size(),
		ModNano: fi.ModTime().UnixNano(),
	}, info)
}

// PutForFingerprint stores static metadata for name bound to fp only when the
// current on-disk file at fp.Path still matches fp's size and modification
// timestamp. When the file has been replaced or removed since fp was captured,
// persistence is skipped without error so stale metadata is never paired with a
// newer binary's fingerprint.
func (c *AuthHandlerInfoCache) PutForFingerprint(name string, fp BinaryFingerprint, info AuthHandlerInfo) error {
	if c == nil {
		return fmt.Errorf("auth handler info cache is nil")
	}
	if fp.Path == "" {
		return nil
	}
	cur, ok := StatBinaryFingerprint(fp.Path)
	if !ok || cur != fp {
		return nil
	}
	return c.writeEntry(name, fp, info)
}

func (c *AuthHandlerInfoCache) writeEntry(name string, fp BinaryFingerprint, info AuthHandlerInfo) error {
	if c == nil {
		return fmt.Errorf("auth handler info cache is nil")
	}
	p, err := c.safePath(name)
	if err != nil {
		return err
	}
	if info.Name == "" {
		info.Name = name
	}
	info = normalizeAuthHandlerInfo(info)

	entry := authHandlerInfoCacheEntry{
		CachedAt:      time.Now().UTC(),
		BinaryPath:    fp.Path,
		BinarySize:    fp.Size,
		BinaryModNano: fp.ModNano,
		Info:          info,
	}

	if err := os.MkdirAll(c.dir, 0o700); err != nil {
		return fmt.Errorf("creating auth handler schema cache directory: %w", err)
	}
	data, err := json.Marshal(entry)
	if err != nil {
		return fmt.Errorf("marshaling auth handler info cache entry: %w", err)
	}

	tmpFile, err := os.CreateTemp(c.dir, name+".*.tmp")
	if err != nil {
		return fmt.Errorf("creating temp auth handler cache file: %w", err)
	}
	tmpPath := tmpFile.Name()
	if err := tmpFile.Chmod(0o600); err != nil {
		_ = tmpFile.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("setting auth handler cache file permissions: %w", err)
	}
	if _, err := tmpFile.Write(data); err != nil {
		_ = tmpFile.Close()
		_ = os.Remove(tmpPath)
		return fmt.Errorf("writing auth handler cache file: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("closing auth handler cache file: %w", err)
	}
	if err := os.Rename(tmpPath, p); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("renaming auth handler cache file: %w", err)
	}
	return nil
}

// Invalidate removes a cached entry by handler name.
func (c *AuthHandlerInfoCache) Invalidate(name string) {
	if c == nil {
		return
	}
	if p, err := c.safePath(name); err == nil {
		_ = os.Remove(p)
	}
}

// InvalidateAll removes all cached entries in c.dir.
func (c *AuthHandlerInfoCache) InvalidateAll() {
	if c == nil || c.dir == "" {
		return
	}
	_ = os.RemoveAll(c.dir)
}

func (c *AuthHandlerInfoCache) safePath(name string) (string, error) {
	if name == "" || name == "." || strings.ContainsAny(name, `/\`) || strings.Contains(name, "..") {
		return "", fmt.Errorf("invalid auth handler name for cache key: %q", name)
	}
	cleanDir := filepath.Clean(c.dir)
	p := filepath.Join(cleanDir, name+".json")
	if !strings.HasPrefix(p, cleanDir+string(filepath.Separator)) {
		return "", fmt.Errorf("resolved cache path escapes cache directory: %q", name)
	}
	return p, nil
}

func normalizeAuthHandlerInfo(info AuthHandlerInfo) AuthHandlerInfo {
	if info.DisplayName == "" {
		info.DisplayName = info.Name
	}
	if info.Flows == nil {
		info.Flows = []auth.Flow{}
	} else {
		info.Flows = slices.Clone(info.Flows)
	}
	if info.Capabilities == nil {
		info.Capabilities = []auth.Capability{}
	} else {
		info.Capabilities = slices.Clone(info.Capabilities)
	}
	return info
}

// ProbeAuthHandlerInfo starts an auth-handler plugin binary in a sanitized,
// short-lived subprocess without HostService access, queries GetAuthHandlers
// for handlerName, and terminates the process immediately. Any extraOpts are
// applied before the mandatory start-timeout, sanitized-env, and nil-host-deps
// isolation options so HostService and environment isolation cannot be weakened.
func ProbeAuthHandlerInfo(ctx context.Context, binaryPath, handlerName string, extraOpts ...ClientOption) (*AuthHandlerInfo, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	fi, statErr := os.Stat(binaryPath)
	if statErr != nil {
		return nil, fmt.Errorf("stat auth handler plugin binary %s: %w", binaryPath, statErr)
	}
	if fi.IsDir() {
		return nil, fmt.Errorf("auth handler plugin path %s is a directory", binaryPath)
	}

	probeCtx, cancel := context.WithTimeout(ctx, DefaultAuthHandlerProbeTimeout)
	defer cancel()

	startTimeout := DefaultAuthHandlerProbeTimeout
	if dl, ok := probeCtx.Deadline(); ok {
		remaining := time.Until(dl)
		if remaining <= 0 {
			return nil, probeCtx.Err()
		}
		if remaining < startTimeout {
			startTimeout = remaining
		}
	}

	clientOpts := make([]ClientOption, 0, len(extraOpts)+3)
	clientOpts = append(clientOpts, extraOpts...)
	clientOpts = append(clientOpts,
		WithStartTimeout(startTimeout),
		WithSanitizedEnv(),
		WithHostDeps(nil),
	)

	client, err := NewAuthHandlerClient(binaryPath, clientOpts...)
	if err != nil {
		return nil, fmt.Errorf("starting auth handler plugin binary %s: %w", binaryPath, err)
	}
	defer client.Kill()

	handlers, err := client.GetAuthHandlers(probeCtx)
	if err != nil {
		return nil, fmt.Errorf("querying auth handlers from %s: %w", binaryPath, err)
	}

	available := make([]string, 0, len(handlers))
	for _, h := range handlers {
		available = append(available, h.Name)
		if h.Name == handlerName {
			out := normalizeAuthHandlerInfo(h)
			return &out, nil
		}
	}
	if len(available) == 0 {
		return nil, fmt.Errorf("plugin %s exposes no auth handlers", binaryPath)
	}
	return nil, fmt.Errorf("auth handler %q not found in plugin %s (available: %v)", handlerName, binaryPath, available)
}

// ResolveOrProbeAuthHandlerInfo returns static AuthHandlerInfo for handlerName
// from cache when fresh for binaryPath, otherwise probes binaryPath once and
// persists the result to cache when binaryPath's fingerprint is unchanged.
func ResolveOrProbeAuthHandlerInfo(ctx context.Context, cache *AuthHandlerInfoCache, binaryPath, handlerName string) (*AuthHandlerInfo, error) {
	if cache != nil {
		if cached, ok := cache.GetForBinary(handlerName, binaryPath); ok {
			return cached, nil
		}
	}
	fp, hasFP := StatBinaryFingerprint(binaryPath)
	info, err := ProbeAuthHandlerInfo(ctx, binaryPath, handlerName)
	if err != nil {
		return nil, err
	}
	if cache != nil && info != nil && hasFP {
		_ = cache.PutForFingerprint(handlerName, fp, *info)
	}
	return info, nil
}
