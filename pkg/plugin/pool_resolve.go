// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	"github.com/go-logr/logr"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/catalog/catalogindex"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/official"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
)

// DefaultCachedPluginProbeTimeout bounds cached plugin descriptor probes.
const DefaultCachedPluginProbeTimeout = 5 * time.Second

// ErrPoolNotConfigured indicates no plugin pool is available to load an external provider.
var ErrPoolNotConfigured = errors.New("plugin pool not configured")

// HasFetcher reports whether the pool has a non-nil plugin fetcher configured.
func (p *Pool) HasFetcher() bool {
	return p != nil && p.fetcher != nil
}

// CacheDir returns the directory of the pool fetcher's plugin cache, or "".
func (p *Pool) CacheDir() string {
	return p.poolFetcher().CacheDir()
}

// DescriptorCacheAllowed reports whether persisted descriptor-cache fallback is permitted under active signature policy.
func (p *Pool) DescriptorCacheAllowed(ctx context.Context) bool {
	return p.poolFetcher().DescriptorCacheAllowed(ctx)
}

func (p *Pool) poolFetcher() *Fetcher {
	if p == nil {
		return nil
	}
	return p.fetcher
}

// CacheDir returns the directory of the fetcher's plugin cache, or "" when f
// is nil or has no cache.
func (f *Fetcher) CacheDir() string {
	if f == nil || f.cache == nil {
		return ""
	}
	return f.cache.Dir()
}

// DescriptorCacheAllowed reports whether persisted descriptor-cache fallback
// is permitted under the active signature policy. A nil fetcher uses the
// policy from ctx alone.
func (f *Fetcher) DescriptorCacheAllowed(ctx context.Context) bool {
	var override *SignaturePolicy
	if f != nil {
		override = f.sigPolicy
	}
	pol, err := resolveCachedSignaturePolicy(ctx, override)
	return err == nil && (pol == nil || pol.Mode != SignatureModeEnforce)
}

// IsOfficialCatalogCachePath reports whether binPath resides under the official catalog hash directory.
func IsOfficialCatalogCachePath(binPath string) bool {
	idx := catalogindex.FromConfig(&config.Config{Catalogs: []config.CatalogConfig{{Name: config.CatalogNameOfficial, Type: config.CatalogTypeOCI, URL: config.DefaultOfficialCatalogURL}}})
	id, ok := idx.IdentityForAlias(config.CatalogNameOfficial)
	return binPath != "" && ok && id.RegistryHash() != "" && strings.Contains(strings.ReplaceAll(binPath, "\\", "/"), "/"+id.RegistryHash()+"/")
}

// SamePluginDependency reports whether a and b refer to the same plugin artifact, kind, source, and catalog.
func SamePluginDependency(a, b solution.PluginDependency) bool {
	return a.DisplayName() == b.DisplayName() && a.PluginKind() == b.PluginKind() && strings.EqualFold(a.Catalog, b.Catalog) &&
		a.ArtifactName() == b.ArtifactName() && a.Registry() == b.Registry() && a.HasBuilt() == b.HasBuilt()
}

// SelectProviderDependency selects the PluginDependency for name and optional version, reporting whether it is official.
func SelectProviderDependency(name, version string, pool *Pool, officialReg *official.Registry) (solution.PluginDependency, bool) {
	existingDep, inPool := pool.DependencyForProvider(name)
	if officialReg != nil {
		if op, found := officialReg.Get(name); found {
			if offDep := op.ToPluginDependency(); !inPool || SamePluginDependency(existingDep, offDep) {
				offDep.Version = cmp.Or(version, offDep.Version)
				return offDep, true
			}
		}
	}
	if inPool {
		existingDep.Version = version
		return existingDep, false
	}
	return solution.PluginDependency{Name: name, Kind: solution.PluginKindProvider, Version: version}, false
}

// VersionSatisfies reports whether loadedVer satisfies a requested version or semver constraint.
func VersionSatisfies(ctx context.Context, loadedVer, requested string) bool {
	trimmed := strings.TrimSpace(requested)
	if isOpenVersionConstraint(trimmed) {
		return true
	}
	if exactVer, exact := exactSemverSelector(trimmed); exact {
		return loadedVer == exactVer
	}
	ok, err := cachedVersionSatisfies(trimmed, loadedVer, catalog.IncludePreReleaseFromContext(ctx))
	return (err == nil && ok) || (err != nil && loadedVer == strings.TrimPrefix(trimmed, "v"))
}

// PoolProviderOptions configures on-demand provider resolution via Pool.EnsureProvider.
type PoolProviderOptions struct {
	Name, Version, BinaryName, CacheDir string
	OfficialRegistry                    *official.Registry
	ExcludeOfficialCatalog              bool
}

// EnsureProvider resolves and acquires a plugin provider via Pool.EnsureAndAcquire or local cache.
func (p *Pool) EnsureProvider(ctx context.Context, opts PoolProviderOptions) (rel func(), key string, err error) {
	if p == nil {
		return nil, "", fmt.Errorf("provider %q not found and %w", opts.Name, ErrPoolNotConfigured)
	}
	dep, isOfficial := SelectProviderDependency(opts.Name, opts.Version, p, opts.OfficialRegistry)
	if opts.ExcludeOfficialCatalog && isOfficial {
		return nil, "", fmt.Errorf("loading plugin for provider %q: %w", opts.Name, catalog.ErrArtifactNotFound)
	}
	if p.fetcher != nil {
		var acq *Acquisition
		if acq, err = p.EnsureAndAcquire(ctx, []solution.PluginDependency{dep}); err == nil {
			rel = acq.Release
		}
	} else {
		rel, err = p.ensureCacheOnly(ctx, dep, p.cachedResolveConfig(ctx, opts.BinaryName, opts.CacheDir, nil, logr.Logger{}), opts.ExcludeOfficialCatalog)
	}
	if err != nil {
		return nil, "", fmt.Errorf("loading plugin for provider %q: %w", opts.Name, err)
	}
	return rel, dep.LocalName(), nil
}

func (p *Pool) cachedResolveConfig(ctx context.Context, binaryName, cacheDir string, cache *Cache, logger logr.Logger) CachedResolveConfig {
	if p != nil && logger.GetSink() == nil {
		logger = p.logger
	}
	cfg := fetcherCachedResolveConfig(ctx, p.poolFetcher(), binaryName, cacheDir, cache, logger)
	if p != nil {
		for k, ok := range p.opts.allowedPlugins {
			if ok {
				cfg.AllowedPlugins = append(cfg.AllowedPlugins, k)
			}
		}
	}
	return cfg
}

// fetcherCachedResolveConfig builds the cache-only resolve config from f's
// cache, platform, signature policy, and catalog topology, layered with any
// catalog index on ctx. A nil f uses settings defaults.
func fetcherCachedResolveConfig(ctx context.Context, f *Fetcher, binaryName, cacheDir string, cache *Cache, logger logr.Logger) CachedResolveConfig {
	cfg := CachedResolveConfig{BinaryName: binaryName, CacheDir: cacheDir, Cache: cache, Logger: logger}
	if f != nil {
		cfg.BinaryName = cmp.Or(cfg.BinaryName, f.binaryName)
		cfg.Cache, cfg.Platform, cfg.NoCache, cfg.SignaturePolicy, cfg.DisallowLocalBuilds = cmp.Or(cfg.Cache, f.cache), f.platform, f.noCache, f.sigPolicy, f.disallowLocalBuilds
		if f.catalogIndex != nil && (len(f.catalogIndex.All()) > 0 || f.catalogIndex.HasAllowlist() || f.catalogIndex.HasPluginPolicies()) {
			cfg.CatalogIndex = f.catalogIndex
		}
	}
	cfg.BinaryName = cmp.Or(cfg.BinaryName, settings.BinaryNameFromContext(ctx))
	if ctxIdx := catalogindex.FromContext(ctx); ctxIdx != nil &&
		(len(ctxIdx.All()) > 0 || ctxIdx.HasAllowlist() || ctxIdx.HasPluginPolicies()) {
		if cfg.CatalogIndex == nil {
			cfg.CatalogIndex = ctxIdx
		} else {
			cfg.CatalogIndex = cfg.CatalogIndex.Layer(ctxIdx)
		}
	}
	if cfg.Cache == nil {
		cfg.Cache = NewCache(cmp.Or(cfg.CacheDir, settings.PluginCacheDirFor(cfg.BinaryName)))
	}
	return cfg
}

func (p *Pool) ensureCacheOnly(ctx context.Context, dep solution.PluginDependency, cfg CachedResolveConfig, excludeOfficial bool) (func(), error) {
	name := dep.LocalName()
	for range maxEnsureAttempts {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		p.mu.Lock()
		if p.closed {
			p.mu.Unlock()
			return nil, ErrPoolClosed
		}
		if entry, ok := p.entries[name]; ok {
			entry.mu.Lock()
			state, loadedVer, refs := entry.state, entry.result.Version, atomic.LoadInt32(&entry.refCount)
			open := isOpenVersionConstraint(dep.VersionConstraint())
			if state == entryReady && loadedVer != "" && refs == 0 && open {
				entry.mu.Unlock()
				p.mu.Unlock()
				selCtx := p.candidateSelectionContext(ctx, ctx)
				res, found, rErr := ResolveCachedPlugin(selCtx, dep, cfg)
				if res.Release != nil {
					res.Release()
				}
				if rErr == nil && found && (!excludeOfficial || (!strings.EqualFold(res.Catalog, config.CatalogNameOfficial) && !IsOfficialCatalogCachePath(res.Path))) && res.Version != "" && res.Version != loadedVer && p.EvictIfIdle(name) {
					continue
				}
				p.mu.Lock()
				if p.closed || p.entries[name] != entry {
					p.mu.Unlock()
					continue
				}
				entry.mu.Lock()
				state, loadedVer, refs = entry.state, entry.result.Version, atomic.LoadInt32(&entry.refCount)
			}
			if state == entryReady && (open || loadedVer == "" || VersionSatisfies(ctx, loadedVer, dep.VersionConstraint())) {
				entry.mu.Unlock()
				p.mu.Unlock()
				if polErr := p.checkReadyEntryFetchedPolicy(ctx, entry, dep); polErr != nil {
					_ = p.EvictIfIdle(name)
					return nil, polErr
				}
				p.mu.Lock()
				if p.closed {
					p.mu.Unlock()
					return nil, ErrPoolClosed
				}
				if p.entries[name] != entry {
					p.mu.Unlock()
					continue
				}
				entry.mu.Lock()
				if entry.state != entryReady {
					entry.mu.Unlock()
					p.mu.Unlock()
					continue
				}
				entry.lastUsed = p.opts.clock()
				atomic.AddInt32(&entry.refCount, 1)
				entry.mu.Unlock()
				p.mu.Unlock()
				return func() { p.Release(name) }, nil
			}
			entry.mu.Unlock()
			p.mu.Unlock()
			if state != entryReady {
				if _, wErr := p.waitForEntry(ctx, name, dep, entry, false); wErr != nil && !errors.Is(wErr, errEntryEvictedIdle) {
					return nil, wErr
				}
				continue
			}
			if refs > 0 {
				return nil, fmt.Errorf("plugin %q is active at version %s (requested %s): %w", dep.DisplayName(), loadedVer, dep.Version, ErrPluginBusyVersionConflict)
			}
			_ = p.EvictIfIdle(name)
			continue
		}
		if p.registry.Has(name) {
			p.mu.Unlock()
			return func() {}, nil
		}
		var policyErr error
		switch {
		case p.opts.disableExternal:
			policyErr = ErrExternalDisabled
		case p.opts.allowedPlugins != nil && !p.opts.allowedPlugins[name]:
			policyErr = ErrPluginNotAllowed
		case p.opts.maxPlugins > 0 && len(p.entries) >= p.opts.maxPlugins:
			policyErr = ErrPoolFull
		}
		if policyErr != nil {
			p.mu.Unlock()
			return nil, fmt.Errorf("plugin %q: %w", dep.DisplayName(), policyErr)
		}
		placeholder := &poolEntry{state: entryStarting, dep: dep, ready: make(chan struct{})}
		p.entries[name] = placeholder
		p.mu.Unlock()
		spawnCtx, cancel := p.newSpawnContext()
		go p.spawnCacheEntry(spawnCtx, context.WithoutCancel(ctx), placeholder, cancel, cfg, excludeOfficial)
		acq, wErr := p.waitForEntry(ctx, name, dep, placeholder, true)
		if errors.Is(wErr, errEntryEvictedIdle) {
			continue
		}
		if wErr != nil || !acq {
			return func() {}, wErr
		}
		return func() { p.Release(name) }, nil
	}
	return nil, fmt.Errorf("plugin %q: concurrent pool state changed repeatedly", dep.DisplayName())
}

func (p *Pool) spawnCacheEntry(spawnCtx, resolveCtx context.Context, entry *poolEntry, cancel context.CancelFunc, cfg CachedResolveConfig, excludeOfficial bool) {
	defer cancel()
	defer close(entry.ready)
	selCtx := p.candidateSelectionContext(resolveCtx, resolveCtx)
	res, found, err := ResolveCachedPlugin(selCtx, entry.dep, cfg)
	if res.Release != nil {
		defer res.Release()
	}
	if err != nil {
		entry.failWith(fmt.Errorf("fetching: %w", err))
		return
	}
	if !found || (excludeOfficial && (strings.EqualFold(res.Catalog, config.CatalogNameOfficial) || IsOfficialCatalogCachePath(res.Path))) {
		entry.failWith(errors.New("plugin fetcher not available"))
		return
	}
	if polErr := p.evaluateFetchedPolicy(resolveCtx, entry.dep, res); polErr != nil {
		entry.failWith(polErr)
		return
	}
	spawner := p.opts.clientSpawner
	if spawner == nil {
		spawner = NewClient
	}
	client, err := spawner(res.Path, buildSpawnClientOpts(p.opts.sanitizeEnv, p.opts.clientOpts)...)
	if err != nil {
		entry.failWith(fmt.Errorf("starting process: %w", err))
		return
	}
	providers, err := client.GetProviders(spawnCtx)
	if err != nil {
		client.Kill()
		entry.failWith(fmt.Errorf("getting providers: %w", err))
		return
	}
	var registered []string
	entrySrc := poolEntrySource(res, entry.dep)
	for _, provName := range providers {
		if w, wErr := NewProviderWrapper(client, provName, WithContext(spawnCtx), WithFetchedProvenance(res.Version, entrySrc)); wErr == nil && p.registry.Register(w) == nil {
			if cErr := w.Configure(spawnCtx, p.opts.baseConfig); isProtocolRejection(cErr) {
				// The host refuses this plugin. The client has already stopped
				// it; take back everything it registered, this provider
				// included, and fail the spawn.
				p.unregisterProviders(append(registered, provName))
				client.Kill()
				entry.failWith(cErr)
				return
			}
			registered = append(registered, provName)
			var binName string
			if f := p.poolFetcher(); f != nil {
				binName = f.binaryName
			}
			persistDefaultPluginDescriptor(resolveCtx, p.poolFetcher(), binName, res.Path, provName, w.Descriptor())
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		p.unregisterProviders(registered)
		client.Kill()
		entry.failWith(ErrPoolClosed)
		return
	}
	p.recordEntryProvidersLocked(entry.dep.LocalName(), entry.dep, registered, true)
	entry.mu.Lock()
	entry.client, entry.result, entry.registeredProviders, entry.state, entry.lastUsed = client, res, registered, entryReady, p.opts.clock()
	entry.mu.Unlock()
}

// DiscoveredCachedProvider holds metadata for a locally cached third-party provider plugin.
type DiscoveredCachedProvider struct {
	Name, Version, Catalog string
	Descriptor             provider.Descriptor
}

// CachedProviderProbeConfig configures offline descriptor discovery/probing for cached providers.
type CachedProviderProbeConfig struct {
	// Fetcher supplies the cache, platform, signature policy, and catalog
	// topology. Nil uses settings defaults for BinaryName.
	Fetcher *Fetcher
	// DisableExternal suppresses all cached-provider discovery and probing.
	DisableExternal                      bool
	Cache                                *Cache
	DescriptorCache                      *DescriptorCache
	CacheDir, BinaryName                 string
	ExcludeOfficialCatalog, useWarmCache bool
	ProbeTimeout                         time.Duration
	Logger                               logr.Logger
}

// DiscoverCachedProviders scans the local plugin cache via ResolveCachedPlugin and ProbePluginDescriptor.
func DiscoverCachedProviders(ctx context.Context, cfg CachedProviderProbeConfig, skip map[string]bool) []DiscoveredCachedProvider {
	if cfg.DisableExternal {
		return nil
	}
	resolveCfg := fetcherCachedResolveConfig(ctx, cfg.Fetcher, cfg.BinaryName, cfg.CacheDir, cfg.Cache, cfg.Logger)
	cfg.Cache, cfg.BinaryName, cfg.useWarmCache = resolveCfg.Cache, resolveCfg.BinaryName, true
	cached, _ := cfg.Cache.ListCurrentPlatform()
	var out []DiscoveredCachedProvider
	for _, cp := range cached {
		if strings.HasPrefix(cp.Name, "auth-handler-") || skip[cp.Name] || provider.IsBuiltinProvider(cp.Name) {
			continue
		}
		if probed, cat, probeErr := probeCachedProvider(ctx, cp.Name, cfg); probeErr == nil && probed != nil {
			ver := cp.Version
			if probed.Version != nil {
				ver = probed.Version.String()
			}
			out = append(out, DiscoveredCachedProvider{Name: cmp.Or(probed.Name, cp.Name), Version: ver, Catalog: cat, Descriptor: *probed})
		}
	}
	return out
}

// ProbeCachedProviderDescriptor resolves and probes a single cached provider binary via ResolveCachedPlugin.
func ProbeCachedProviderDescriptor(ctx context.Context, name string, cfg CachedProviderProbeConfig) (*provider.Descriptor, error) {
	desc, _, err := probeCachedProvider(ctx, name, cfg)
	return desc, err
}

func probeCachedProvider(ctx context.Context, name string, cfg CachedProviderProbeConfig) (*provider.Descriptor, string, error) {
	if name == "" || strings.HasPrefix(name, "auth-handler-") || provider.IsBuiltinProvider(name) {
		return nil, "", nil
	}
	if cfg.DisableExternal {
		return nil, "", fmt.Errorf("plugin %q: %w", name, ErrExternalDisabled)
	}
	resolveCfg := fetcherCachedResolveConfig(ctx, cfg.Fetcher, cfg.BinaryName, cfg.CacheDir, cfg.Cache, cfg.Logger)
	res, ok, err := ResolveCachedPlugin(ctx, solution.PluginDependency{Name: name, Kind: solution.PluginKindProvider}, resolveCfg)
	if res.Release != nil {
		defer res.Release()
	}
	isOfficialPath := IsOfficialCatalogCachePath(res.Path)
	if err != nil || !ok || (cfg.ExcludeOfficialCatalog && (strings.EqualFold(res.Catalog, config.CatalogNameOfficial) || isOfficialPath)) {
		return nil, "", err
	}
	resolvedCat := res.Catalog
	if resolvedCat == "" && isOfficialPath {
		resolvedCat = config.CatalogNameOfficial
	}
	resWithCat := res
	if resWithCat.Catalog == "" {
		resWithCat.Catalog = resolvedCat
	}
	dep := solution.PluginDependency{Name: name, Kind: solution.PluginKindProvider}
	if polErr := checkCatalogIndexPolicy(ctx, cfg.Fetcher, dep, resWithCat); polErr != nil {
		return nil, "", polErr
	}
	if ctxFn := FetchedPluginCheckFromContext(ctx); ctxFn != nil {
		if polErr := ctxFn(dep, resWithCat); polErr != nil {
			return nil, "", polErr
		}
	}
	if normVer := strings.TrimPrefix(res.Version, "v"); cfg.useWarmCache && cfg.DescriptorCache != nil && normVer != "" {
		if d, warmOK := cfg.DescriptorCache.GetForBinary(name, res.Path); warmOK && d != nil && (d.Version == nil || d.Version.String() == normVer) {
			return d, resolvedCat, nil
		}
	}
	fp, hasFP := StatBinaryFingerprint(res.Path)
	probeCtx, cancel := context.WithTimeout(ctx, cmp.Or(max(cfg.ProbeTimeout, 0), DefaultCachedPluginProbeTimeout))
	defer cancel()
	desc, probeErr := ProbePluginDescriptor(probeCtx, res.Path, name)
	if desc != nil && probeErr == nil && cfg.DescriptorCache != nil && hasFP {
		_ = cfg.DescriptorCache.PutForFingerprint(name, fp, *desc)
	}
	return desc, resolvedCat, probeErr
}
