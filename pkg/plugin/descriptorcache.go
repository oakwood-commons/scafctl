// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/go-logr/logr"
	"github.com/oakwood-commons/scafctl/pkg/catalog/catalogindex"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/fs"
	"github.com/oakwood-commons/scafctl/pkg/paths"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/official"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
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

// DescriptorCacheDirFor returns the binary-scoped XDG cache directory used to
// persist provider descriptor JSON files.
func DescriptorCacheDirFor(binaryName string) string {
	return filepath.Join(settings.CacheDirFor(binaryName), paths.ProviderSchemaCacheDirName)
}

// NewDescriptorCacheFor creates a DescriptorCache scoped to binaryName.
func NewDescriptorCacheFor(binaryName string, ttl time.Duration) *DescriptorCache {
	return NewDescriptorCache(DescriptorCacheDirFor(binaryName), ttl)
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

func (c *DescriptorCache) readEntry(name string) (*descriptorCacheEntry, bool) {
	if c == nil {
		return nil, false
	}
	p, err := c.safePath(name)
	if err != nil {
		return nil, false
	}
	data, err := fs.ReadFileConfined(p)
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
	return &entry, true
}

// GetForBinary retrieves a cached descriptor for name, verifying when binaryPath
// is non-empty that the entry was bound to binaryPath and still matches its
// current on-disk path, byte size, and modification timestamp.
func (c *DescriptorCache) GetForBinary(name, binaryPath string) (*provider.Descriptor, bool) {
	entry, ok := c.readEntry(name)
	if !ok {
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

// OfflineDescriptorConfig configures offline provider descriptor resolution
// from the persisted DescriptorCache without network I/O or subprocess probes.
type OfflineDescriptorConfig struct {
	Fetcher         *Fetcher
	DescriptorCache *DescriptorCache
	Cache           *Cache
	CacheDir        string
	BinaryName      string
}

// ResolveOfflineDescriptor resolves a cached provider descriptor for dep
// without network requests or plugin subprocess startup. It honors
// Fetcher.DescriptorCacheAllowed, plugin cache/catalog policies, binary
// fingerprints, and bundle.plugins version constraints, returning nil when no
// eligible cached descriptor is available.
func ResolveOfflineDescriptor(ctx context.Context, dep solution.PluginDependency, cfg OfflineDescriptorConfig) *provider.Descriptor {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return nil
	}
	if dep.Kind == "" {
		dep.Kind = solution.PluginKindProvider
	}
	if dep.Kind != solution.PluginKindProvider {
		return nil
	}
	localName := dep.LocalName()
	if localName == "" || provider.IsBuiltinProvider(localName) {
		return nil
	}

	var fetcherBin string
	if cfg.Fetcher != nil {
		fetcherBin = cfg.Fetcher.binaryName
	}
	binName := cmp.Or(cfg.BinaryName, fetcherBin, settings.BinaryNameFromContext(ctx))

	if hasExplicitOfflinePolicyContext(ctx, cfg.Fetcher) && !cfg.Fetcher.DescriptorCacheAllowed(ctx) {
		return nil
	}

	descCache := cfg.DescriptorCache
	if descCache == nil {
		descCache = NewDescriptorCacheFor(binName, 0)
	}

	entry, ok := descCache.readEntry(localName)
	if !ok {
		if artName := dep.ArtifactName(); artName != "" && artName != localName {
			entry, ok = descCache.readEntry(artName)
		}
	}
	if !ok || !descriptorMatchesDep(&entry.Descriptor, localName, dep.ArtifactName()) {
		return nil
	}

	effectiveCtx := ensureOfflineConfigContext(ctx, cfg.Fetcher, binName)
	if !cfg.Fetcher.DescriptorCacheAllowed(effectiveCtx) {
		return nil
	}
	if config.LoadErrorFromContext(effectiveCtx) != nil {
		return nil
	}
	appCfg := config.FromContext(effectiveCtx)

	if entry.BinaryPath != "" {
		fi, statErr := os.Stat(entry.BinaryPath)
		if statErr != nil || fi.IsDir() {
			return nil
		}
		if entry.BinarySize != fi.Size() || entry.BinaryModNano != fi.ModTime().UnixNano() {
			return nil
		}

		resolveCfg := fetcherCachedResolveConfig(effectiveCtx, cfg.Fetcher, binName, cfg.CacheDir, cfg.Cache, logr.Discard())
		resolveCfg.ReadOnly = true
		if cfg.Cache == nil && (cfg.CacheDir != "" || cfg.Fetcher == nil || cfg.Fetcher.cache == nil) {
			resolveCfg.Cache = NewReadOnlyCache(cmp.Or(cfg.CacheDir, settings.PluginCacheDirFor(binName)))
		}
		if resolveCfg.CatalogIndex == nil && appCfg != nil && len(appCfg.Catalogs) > 0 {
			resolveCfg.CatalogIndex = catalogindex.FromConfig(appCfg)
		}
		if appCfg != nil && len(appCfg.Providers.AllowedCatalogs) > 0 {
			resolveCfg.AllowedCatalogs = slices.Clone(appCfg.Providers.AllowedCatalogs)
		}

		res, found, err := ResolveCachedPlugin(effectiveCtx, dep, resolveCfg)
		if res.Release != nil {
			defer res.Release()
		}
		if err != nil || !found {
			return nil
		}
		if filepath.Clean(res.Path) != filepath.Clean(entry.BinaryPath) {
			return nil
		}
		if !offlineBinaryPolicyAllows(effectiveCtx, appCfg, dep, res, localName) {
			return nil
		}
		return &entry.Descriptor
	}

	// Unbound entries lack binary provenance, so skip when the dependency pins
	// a catalog/source or when catalog/plugin policies restrict plugins.
	if dep.HasRegistry() || dep.HasBuilt() || dep.CatalogName() != "" {
		return nil
	}
	if hasOfflineCatalogRestrictions(effectiveCtx, cfg.Fetcher) {
		return nil
	}
	if !VersionSatisfies(effectiveCtx, entry.Descriptor.Version.String(), dep.VersionConstraint()) {
		return nil
	}
	return &entry.Descriptor
}

func descriptorMatchesDep(desc *provider.Descriptor, localName, artifactName string) bool {
	if desc == nil || desc.Name == "" {
		return false
	}
	return desc.Name == localName || (artifactName != "" && desc.Name == artifactName)
}

func offlineBinaryPolicyAllows(
	ctx context.Context,
	appCfg *config.Config,
	dep solution.PluginDependency,
	res FetchResult,
	localName string,
) bool {
	if appCfg == nil {
		return true
	}
	isOfficialHit := strings.EqualFold(res.Catalog, config.CatalogNameOfficial) ||
		(res.Catalog == "" && IsOfficialCatalogCachePath(res.Path))
	if appCfg.Settings.DisableOfficialCatalog && isOfficialHit {
		return false
	}
	if !appCfg.Providers.HasRestrictions() {
		return true
	}

	rawDenied := appCfg.Providers.Denied
	if rawDenied == nil {
		rawDenied = []string{}
	}
	denyPol, err := BuildDenyPolicy(rawDenied, appCfg.Providers.Allowed)
	if err != nil {
		return false
	}

	cat := res.Catalog
	artName := dep.ArtifactName()
	if (cat != "" && (denyPol.IsDenied(cat, localName) || (artName != "" && denyPol.IsDenied(cat, artName)))) ||
		denyPol.IsDenied("", localName) || (artName != "" && denyPol.IsDenied("", artName)) {
		return false
	}

	effOfficial := official.RegistryFromContext(ctx)
	if effOfficial == nil {
		effOfficial = official.NewRegistry()
	}
	if appCfg.Settings.DisableOfficialProviders {
		effOfficial = official.NewRegistryFrom(nil)
	}
	isOfficial := isOfficialHit && effOfficial.Has(cmp.Or(artName, localName))
	if !appCfg.Providers.IsAllowExternal() && !isOfficial {
		return false
	}

	if len(appCfg.Providers.AllowedCatalogs) > 0 && cat == "" {
		return false
	}
	if len(appCfg.Providers.Allowed) > 0 {
		if !MatchesAllowedPlugins(appCfg.Providers.Allowed, cat, localName) &&
			(artName == "" || !MatchesAllowedPlugins(appCfg.Providers.Allowed, cat, artName)) {
			return false
		}
	}
	return true
}

func hasExplicitOfflinePolicyContext(ctx context.Context, f *Fetcher) bool {
	if f != nil && f.sigPolicy != nil {
		return true
	}
	if ctx == nil {
		return false
	}
	return config.FromContext(ctx) != nil ||
		config.LoadErrorFromContext(ctx) != nil ||
		SignaturePolicyFromContext(ctx) != nil
}

func ensureOfflineConfigContext(ctx context.Context, f *Fetcher, binName string) context.Context {
	if hasExplicitOfflinePolicyContext(ctx, f) {
		return ctx
	}
	cfgPath := filepath.Join(paths.ConfigDirFor(binName), paths.ConfigFileName)
	mgrOpts := []config.ManagerOption{
		config.WithAppName(binName),
		config.WithEnvPrefix(settings.SafeEnvPrefix(binName)),
	}
	if ctxOpts := config.ManagerOptionsFromContext(ctx); len(ctxOpts) > 0 {
		mgrOpts = append(mgrOpts, ctxOpts...)
	}
	appCfg, err := config.NewManager(cfgPath, mgrOpts...).Load()
	if err != nil {
		return config.WithLoadError(ctx, err)
	}
	if appCfg == nil {
		return ctx
	}
	ctx = config.WithConfig(ctx, appCfg)
	if len(appCfg.Catalogs) > 0 && len(catalogindex.FromContext(ctx).All()) == 0 {
		ctx = catalogindex.WithIndex(ctx, catalogindex.FromConfig(appCfg))
	}
	return ctx
}

func hasOfflineCatalogRestrictions(ctx context.Context, f *Fetcher) bool {
	if f != nil {
		if f.noCache || f.disallowLocalBuilds {
			return true
		}
		if f.catalogIndex != nil && (f.catalogIndex.HasAllowlist() || f.catalogIndex.HasPluginPolicies()) {
			return true
		}
	}
	if idx := catalogindex.FromContext(ctx); idx != nil && (idx.HasAllowlist() || idx.HasPluginPolicies()) {
		return true
	}
	if appCfg := config.FromContext(ctx); appCfg != nil {
		if appCfg.Providers.HasRestrictions() {
			return true
		}
	}
	return false
}

func persistDefaultPluginDescriptor(ctx context.Context, f *Fetcher, binaryName, binaryPath, providerName string, desc *provider.Descriptor) {
	if desc == nil || binaryPath == "" || providerName == "" {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if f != nil && f.noCache {
		return
	}
	var fetcherBin string
	if f != nil {
		fetcherBin = f.binaryName
	}
	binName := cmp.Or(binaryName, fetcherBin, settings.BinaryNameFromContext(ctx))
	if !f.DescriptorCacheAllowed(ctx) {
		return
	}
	if !isPathUnderDefaultPluginCache(binaryPath, binName) {
		return
	}
	fp, ok := StatBinaryFingerprint(binaryPath)
	if !ok {
		return
	}
	cache := NewDescriptorCacheFor(binName, 0)
	key := providerName
	if desc.Name != "" {
		key = desc.Name
	}
	_ = cache.PutForFingerprint(key, fp, *desc)
	if key != providerName {
		_ = cache.PutForFingerprint(providerName, fp, *desc)
	}
}

func isPathUnderDefaultPluginCache(binaryPath, binName string) bool {
	defaultDir, err := filepath.EvalSymlinks(settings.PluginCacheDirFor(binName))
	if err != nil {
		return false
	}
	resolvedBin, err := filepath.EvalSymlinks(binaryPath)
	if err != nil {
		return false
	}
	return strings.HasPrefix(resolvedBin, defaultDir+string(filepath.Separator))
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
	if err := os.MkdirAll(c.dir, 0o700); err != nil {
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
	return fs.WriteFileAtomic(p, data, 0o600)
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
		data, readErr := fs.ReadFileConfined(p)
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
	if name == "" || name == "." || strings.ContainsAny(name, "/\\") || strings.Contains(name, "..") {
		return "", fmt.Errorf("invalid provider name for cache key: %q", name)
	}
	p := filepath.Join(c.dir, name+".json")
	// Belt-and-suspenders: verify the cleaned path stays under c.dir.
	if !strings.HasPrefix(p, filepath.Clean(c.dir)+string(filepath.Separator)) {
		return "", fmt.Errorf("resolved cache path escapes cache directory: %q", name)
	}
	return p, nil
}
