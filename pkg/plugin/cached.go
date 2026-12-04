// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/Masterminds/semver/v3"
	"github.com/go-logr/logr"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/catalog/catalogindex"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/bundler"
)

// CachedResolveConfig configures cache-only, policy-aware plugin binary
// resolution without performing any network or catalog I/O.
type CachedResolveConfig struct {
	// Cache is the local plugin binary cache to consult. When nil, a cache is
	// opened at CacheDir (or settings.PluginCacheDirFor(BinaryName) when
	// CacheDir is empty).
	Cache *Cache

	// CacheDir overrides the cache directory when Cache is nil.
	CacheDir string

	// BinaryName is the CLI binary name used to derive the default cache
	// directory when both Cache and CacheDir are unset. Defaults to
	// settings.BinaryNameFromContext(ctx).
	BinaryName string

	// Platform overrides the target platform (os/arch). Defaults to
	// CurrentPlatform().
	Platform string

	// NoCache disables cache reads when true, causing resolution to report a
	// cache miss (false, nil).
	NoCache bool

	// CatalogIndex supplies the configured catalog topology (alias <->
	// canonical origin and registry hash). When nil, catalogindex.FromContext(ctx)
	// is used when non-empty. Cached entries nested under configured catalog
	// registry hashes are matched in catalog priority order and attributed to
	// their catalog alias.
	CatalogIndex *catalogindex.Index

	// AllowedCatalogs restricts which catalog aliases may satisfy the lookup.
	AllowedCatalogs []string

	// PerCatalogArtifacts restricts which plugin names each catalog may serve.
	PerCatalogArtifacts map[string]catalog.PluginPolicy

	// AllowedPlugins restricts which plugin artifact names (dep.ArtifactName())
	// may be resolved. When non-nil, unlisted plugins fail closed with
	// ErrPluginNotAllowed (an explicit empty slice []string{} denies all; nil
	// leaves unrestricted).
	AllowedPlugins []string

	// SignaturePolicy configures signature enforcement. When nil, the policy is
	// resolved from SignaturePolicyFromContext(ctx), failing closed on any
	// config.LoadErrorFromContext(ctx), and otherwise validated and derived from
	// config.FromContext(ctx).Plugins.Signatures. In enforce mode, cached
	// binaries cannot be verified without a catalog and fail closed with
	// ErrSignatureUnverifiable.
	SignaturePolicy *SignaturePolicy

	// DisallowLocalBuilds rejects local-build dependencies and unattributed or
	// local-catalog cache entries, failing closed with ErrLocalBuildNotAllowed.
	DisallowLocalBuilds bool

	// ReadOnly prevents legacy Windows binary filename migrations during lookup.
	ReadOnly bool

	// Logger records diagnostic messages during cache resolution.
	Logger logr.Logger
}

// ResolveCached resolves dep strictly from f's local plugin cache without
// performing any catalog or network I/O, enforcing f's signature policy,
// catalog allowlists, per-catalog artifact policies, and local-build rules.
//
// Returns (result, true, nil) on an eligible cache hit, (zero, false, nil) on a
// genuine cache miss (or when NoCache is active), and (zero, false, err) when
// policy forbids serving dep from cache.
func (f *Fetcher) ResolveCached(ctx context.Context, dep solution.PluginDependency) (FetchResult, bool, error) {
	if dep.Kind == "" {
		dep.Kind = solution.PluginKindProvider
	}
	if dep.Kind == solution.PluginKindProvider && provider.IsBuiltinProvider(dep.LocalName()) {
		return FetchResult{}, false, fmt.Errorf("plugin %s (%s): %w", dep.DisplayName(), dep.Kind, ErrBuiltinProvider)
	}
	if err := f.sigPolicy.Validate(); err != nil {
		return FetchResult{}, false, err
	}
	if f.noCache {
		return FetchResult{}, false, nil
	}
	if !f.cacheReadsAllowed() {
		return FetchResult{}, false, withStage(StageSignature, fmt.Errorf(
			"plugin %s: cached binaries cannot be verified without a catalog in enforce mode: %w",
			dep.DisplayName(), ErrSignatureUnverifiable,
		))
	}

	return f.resolveCachedIndexed(ctx, dep)
}

// ResolveCachedWithLock resolves dep from the local plugin cache without
// network or catalog I/O, enforcing lock file provenance and per-platform
// SHA-256 digests offline when locked is non-nil and falling back to
// ResolveCached semver resolution otherwise.
func (f *Fetcher) ResolveCachedWithLock(ctx context.Context, dep solution.PluginDependency, locked *bundler.LockPlugin) (FetchResult, bool, error) {
	if locked == nil {
		return f.ResolveCached(ctx, dep)
	}
	if dep.Kind == "" {
		dep.Kind = solution.PluginKindProvider
	}
	if dep.Kind == solution.PluginKindProvider && provider.IsBuiltinProvider(dep.LocalName()) {
		return FetchResult{}, false, fmt.Errorf("plugin %s (%s): %w", dep.DisplayName(), dep.Kind, ErrBuiltinProvider)
	}
	if err := f.sigPolicy.Validate(); err != nil {
		return FetchResult{}, false, err
	}
	if f.noCache {
		return FetchResult{}, false, nil
	}
	if !f.cacheReadsAllowed() {
		return FetchResult{}, false, withStage(StageSignature, fmt.Errorf(
			"plugin %s: cached binaries cannot be verified without a catalog in enforce mode: %w",
			dep.DisplayName(), ErrSignatureUnverifiable,
		))
	}

	boundDep, err := f.bindCatalog(dep)
	if err != nil {
		return FetchResult{}, false, withStage(StageBind, err)
	}
	rawLocked := locked
	usableLock, err := f.disposeLock(boundDep, locked)
	if err != nil {
		return FetchResult{}, false, withStage(StageLock, err)
	}
	if usableLock == nil {
		if rawLocked != nil && boundDep.CatalogName() == "" {
			lockedCat, catErr := f.lockedCatalogAlias(boundDep, rawLocked)
			if catErr != nil {
				return FetchResult{}, false, withStage(StageResolve, catErr)
			}
			if lockedCat != "" {
				boundDep = boundArtifact{pluginArtifact: boundDep, catalog: lockedCat}
			}
		}
		return f.resolveCachedBound(ctx, boundDep)
	}
	resolved, err := f.resolveFromLock(boundDep, usableLock)
	if err != nil {
		return FetchResult{}, false, withStage(StageResolve, err)
	}
	if err := f.checkLocalSource(boundDep, resolved.resolvedFrom); err != nil {
		return FetchResult{}, false, withStage(StageBind, err)
	}
	if f.disallowLocalBuilds && !f.isConfiguredRemote(resolved.resolvedFrom) {
		return FetchResult{}, false, nil
	}
	if f.cache == nil || resolved.expectedDigest == "" {
		return FetchResult{}, false, nil
	}

	identity := f.resolveCatalogIdentity(resolved.resolvedFrom)
	registryHash := identity.RegistryHash()
	cacheName := PluginCacheKey(boundDep.ArtifactName(), boundDep.PluginKind())
	cachedPath, release, ok := f.cache.GetPin(cacheName, resolved.version, f.platform, resolved.expectedDigest, WithRegistryHash(registryHash))
	if !ok {
		return FetchResult{}, false, nil
	}
	return FetchResult{
		Name:      boundDep.ArtifactName(),
		Kind:      boundDep.PluginKind(),
		Version:   resolved.version,
		Path:      cachedPath,
		Digest:    resolved.expectedDigest,
		FromCache: true,
		Release:   release,
		Catalog:   resolved.resolvedFrom,
	}, true, nil
}

// ResolveCachedPlugin resolves dep from the local plugin cache without network
// or catalog I/O while enforcing signature, allowlist, per-catalog, and
// local-build policies from cfg and ctx.
//
// Reusable by CLI, MCP, and startup lazy auth-handler discovery callers that
// need policy-gated cache lookup without constructing remote catalog clients.
func ResolveCachedPlugin(ctx context.Context, dep solution.PluginDependency, cfg CachedResolveConfig) (FetchResult, bool, error) {
	if dep.Kind == "" {
		dep.Kind = solution.PluginKindProvider
	}
	if dep.Kind == solution.PluginKindProvider && provider.IsBuiltinProvider(dep.LocalName()) {
		return FetchResult{}, false, fmt.Errorf("plugin %s (%s): %w", dep.DisplayName(), dep.Kind, ErrBuiltinProvider)
	}

	sigPolicy, err := resolveCachedSignaturePolicy(ctx, cfg.SignaturePolicy)
	if err != nil {
		return FetchResult{}, false, err
	}
	if cfg.NoCache {
		return FetchResult{}, false, nil
	}
	if sigPolicy != nil && sigPolicy.Mode == SignatureModeEnforce {
		return FetchResult{}, false, withStage(StageSignature, fmt.Errorf(
			"plugin %s: cached binaries cannot be verified without a catalog in enforce mode: %w",
			dep.DisplayName(), ErrSignatureUnverifiable,
		))
	}
	if cfg.AllowedPlugins != nil && !slices.Contains(cfg.AllowedPlugins, dep.ArtifactName()) {
		return FetchResult{}, false, fmt.Errorf("plugin %q: %w", dep.DisplayName(), ErrPluginNotAllowed)
	}

	binName := cfg.BinaryName
	if binName == "" {
		binName = settings.BinaryNameFromContext(ctx)
	}

	cache := cfg.Cache
	if cache == nil {
		cacheDir := cfg.CacheDir
		if cacheDir == "" {
			cacheDir = settings.PluginCacheDirFor(binName)
		}
		if cfg.ReadOnly {
			cache = NewReadOnlyCache(cacheDir)
		} else {
			cache = NewCache(cacheDir)
		}
	}

	platform := cfg.Platform
	if platform == "" {
		platform = CurrentPlatform()
	}

	baseIdx := cfg.CatalogIndex
	if baseIdx == nil {
		if ctxIdx := catalogindex.FromContext(ctx); ctxIdx != nil &&
			(len(ctxIdx.All()) > 0 || ctxIdx.HasAllowlist() || ctxIdx.HasPluginPolicies()) {
			baseIdx = ctxIdx
		}
	}

	if baseIdx != nil {
		idx := baseIdx
		if slices.ContainsFunc(cfg.AllowedCatalogs, func(s string) bool { return s != "" }) {
			idx = idx.WithAllowed(cfg.AllowedCatalogs)
		}
		if len(cfg.PerCatalogArtifacts) > 0 {
			idx = idx.WithPluginPolicies(cfg.PerCatalogArtifacts)
		}
		f := &Fetcher{
			binaryName:          binName,
			cache:               cache,
			platform:            platform,
			noCache:             cfg.NoCache,
			logger:              cfg.Logger.WithName("plugin-cache-resolver"),
			sigPolicy:           sigPolicy,
			catalogIndex:        idx,
			disallowLocalBuilds: cfg.DisallowLocalBuilds,
		}
		return f.resolveCachedIndexed(ctx, dep)
	}

	return resolveCachedUnindexed(ctx, dep, cache, platform, cfg)
}

// VerifyCachedResult validates a catalog-backed cache hit whose content digest
// was not yet checked during resolution (such as an unlocked remote-catalog hit
// returned by tryCachedAcrossCatalogs). It resolves trusted digest metadata for
// the cached artifact's catalog, version, and platform without re-downloading
// the binary blob, verifies the on-disk file's SHA-256 digest, and runs
// advisory signature verification when enabled.
//
// Non-cached results, results whose digest was already verified during
// fetchAndVerify (such as local builds), and unattributed flat-layout cache
// entries (Catalog == "") are returned unchanged.
func (f *Fetcher) VerifyCachedResult(ctx context.Context, res FetchResult) (FetchResult, error) {
	if !res.FromCache || res.Catalog == "" || res.Digest != "" {
		return res, nil
	}
	if err := f.checkLocalSource(solution.PluginDependency{Name: res.Name, Kind: res.Kind}, res.Catalog); err != nil {
		return FetchResult{}, withStage(StageBind, err)
	}

	kind := pluginKindToArtifactKind(res.Kind)
	mediaType := catalog.MediaTypeForKind(kind)
	cdInfo, err := f.resolveContentDigest(ctx, kind, res.Name, res.Version, f.platform, mediaType, res.Catalog)
	if err != nil {
		return FetchResult{}, f.wrapOfflineHint(withStage(StageDigest, fmt.Errorf(
			"plugin %s (%s): resolving trusted digest for cached %s@%s from catalog %q: %w",
			res.Name, res.Kind, res.Name, res.Version, res.Catalog, err,
		)))
	}
	if err := f.checkLocalBuild(cdInfo.ArtifactInfo); err != nil {
		return FetchResult{}, withStage(StageBind, err)
	}
	expectedDigest := cdInfo.ContentDigest
	if expectedDigest == "" {
		return FetchResult{}, withStage(StageDigest, fmt.Errorf(
			"plugin %s (%s): no trusted digest available for cached %s@%s from catalog %q",
			res.Name, res.Kind, res.Name, res.Version, res.Catalog,
		))
	}

	actualDigest, err := fileDigest(res.Path)
	if err != nil {
		return FetchResult{}, withStage(StageDigest, fmt.Errorf(
			"plugin %s (%s): computing digest of cached binary: %w",
			res.Name, res.Kind, err,
		))
	}
	if actualDigest != expectedDigest {
		return FetchResult{}, withStage(StageDigest, fmt.Errorf(
			"plugin binary digest mismatch for %s@%s: expected %s, got %s (possible supply chain attack or corrupted cache)",
			res.Name, res.Version, expectedDigest, actualDigest,
		))
	}
	res.Digest = expectedDigest

	if f.sigPolicy.IsEnabled() {
		dep := solution.PluginDependency{Name: res.Name, Kind: res.Kind, Version: res.Version}
		if cdInfo.ImageRef == "" {
			if sigErr := HandleVerificationError(f.sigPolicy, errUnverifiable(dep, res.Version, cdInfo.ArtifactInfo), f.logger,
				"name", res.Name, "version", res.Version); sigErr != nil {
				return FetchResult{}, withStage(StageSignature, sigErr)
			}
		} else {
			sigResult, sigErr := f.verifySignature(ctx, kind, res.Name, res.Version, cdInfo.ImageRef)
			if sigErr != nil {
				return FetchResult{}, withStage(StageSignature, sigErr)
			}
			res.Signature = sigResult
		}
	}

	return res, nil
}

func resolveCachedSignaturePolicy(ctx context.Context, override *SignaturePolicy) (*SignaturePolicy, error) {
	sigPolicy := override
	if sigPolicy == nil {
		sigPolicy = SignaturePolicyFromContext(ctx)
	}
	if sigPolicy == nil {
		if loadErr := config.LoadErrorFromContext(ctx); loadErr != nil {
			return nil, fmt.Errorf("plugin signature policy: configuration failed to load: %w", loadErr)
		}
		if appCfg := config.FromContext(ctx); appCfg != nil {
			if err := appCfg.Plugins.Signatures.Validate(); err != nil {
				return nil, fmt.Errorf("plugin signature policy: %w", err)
			}
			var rawErr error
			sigPolicy, rawErr = SignaturePolicyFromRaw(
				appCfg.Plugins.Signatures.Mode,
				appCfg.Plugins.Signatures.TrustedIssuers,
				appCfg.Plugins.Signatures.TrustedIdentities,
			)
			if rawErr != nil {
				return nil, fmt.Errorf("plugin signature policy: %w", rawErr)
			}
		}
	}
	if err := sigPolicy.Validate(); err != nil {
		return nil, err
	}
	return sigPolicy, nil
}

// RegisterCachedPluginWithConfig resolves dep from the local plugin cache using
// ResolveCachedPlugin and registers its provider wrappers into registry.
// Returns an error if no matching binary is cached or if policy rejects it.
func RegisterCachedPluginWithConfig(
	ctx context.Context,
	dep solution.PluginDependency,
	registry *provider.Registry,
	providerCfg *ProviderConfig,
	resolveCfg CachedResolveConfig,
	clientOpts ...ClientOption,
) ([]*Client, error) {
	if dep.Kind == "" {
		dep.Kind = solution.PluginKindProvider
	}
	platform := resolveCfg.Platform
	if platform == "" {
		platform = CurrentPlatform()
	}

	res, ok, err := ResolveCachedPlugin(ctx, dep, resolveCfg)
	if err != nil {
		return nil, err
	}
	if !ok {
		if dep.Version != "" {
			return nil, fmt.Errorf("plugin %q version %q not found in cache (platform: %s)", dep.DisplayName(), dep.Version, platform)
		}
		return nil, fmt.Errorf("plugin %q not found in cache", dep.DisplayName())
	}
	if res.Release != nil {
		defer res.Release()
	}

	return RegisterFetchedPlugins(ctx, registry, []FetchResult{res}, providerCfg, clientOpts...)
}

func (f *Fetcher) resolveCachedIndexed(ctx context.Context, dep solution.PluginDependency) (FetchResult, bool, error) {
	bound, err := f.bindCatalog(dep)
	if err != nil {
		return FetchResult{}, false, withStage(StageBind, err)
	}
	return f.resolveCachedBound(ctx, bound)
}

func (f *Fetcher) resolveCachedBound(ctx context.Context, bound pluginArtifact) (FetchResult, bool, error) {
	catalogName := bound.CatalogName()
	if catalogName != "" {
		if err := f.catalogIndex.CheckAllowed(catalogName); err != nil {
			return FetchResult{}, false, err
		}
		if err := f.catalogIndex.CheckPluginAllowed(catalogName, bound.ArtifactName()); err != nil {
			return FetchResult{}, false, err
		}
	}

	cacheName := PluginCacheKey(bound.ArtifactName(), bound.PluginKind())
	constraint := bound.VersionConstraint()
	includePre := catalog.IncludePreReleaseFromContext(ctx)

	var policyErr error
	for _, id := range f.catalogIndex.All() {
		if id.IsLocal() && f.disallowLocalBuilds {
			continue
		}
		if catalogName != "" && !strings.EqualFold(catalogName, id.Alias) {
			continue
		}
		allowedErr := f.catalogIndex.CheckAllowed(id.Alias)
		if allowedErr == nil {
			allowedErr = f.catalogIndex.CheckPluginAllowed(id.Alias, bound.ArtifactName())
		}
		pinPath, cachedVer, release, ok := f.bestEligibleCachedPin(cacheName, constraint, includePre, true, WithRegistryHash(id.RegistryHash()))
		if !ok {
			continue
		}
		if allowedErr != nil {
			if release != nil {
				release()
			}
			if policyErr == nil {
				policyErr = allowedErr
			}
			continue
		}
		return FetchResult{
			Name:      bound.ArtifactName(),
			Kind:      bound.PluginKind(),
			Version:   cachedVer,
			Path:      pinPath,
			FromCache: true,
			Catalog:   id.Alias,
			Release:   release,
		}, true, nil
	}

	if f.disallowLocalBuilds {
		for _, id := range f.catalogIndex.All() {
			if !id.IsLocal() {
				continue
			}
			if catalogName != "" && !strings.EqualFold(catalogName, id.Alias) {
				continue
			}
			if _, _, release, ok := f.bestEligibleCachedPin(cacheName, constraint, includePre, true, WithRegistryHash(id.RegistryHash())); ok {
				if release != nil {
					release()
				}
				return FetchResult{}, false, withStage(StageBind, errLocalBuild(
					fmt.Sprintf("cached plugin %s resolved to local catalog %q", bound.ArtifactName(), id.Alias),
				))
			}
		}
	}

	if catalogName != "" {
		return FetchResult{}, false, policyErr
	}

	pinPath, cachedVer, release, flatOK := f.bestEligibleCachedPin(cacheName, constraint, includePre, true, WithFlatLayoutOnly())
	if !flatOK {
		return FetchResult{}, false, policyErr
	}
	if f.disallowLocalBuilds {
		if release != nil {
			release()
		}
		return FetchResult{}, false, withStage(StageBind, errLocalBuild(
			fmt.Sprintf("cached plugin %s has no verified remote catalog origin", bound.ArtifactName()),
		))
	}
	if err := f.catalogIndex.CheckAllowed(""); err != nil {
		if release != nil {
			release()
		}
		return FetchResult{}, false, err
	}
	if err := f.catalogIndex.CheckPluginAllowed("", bound.ArtifactName()); err != nil {
		if release != nil {
			release()
		}
		return FetchResult{}, false, err
	}

	return FetchResult{
		Name:      bound.ArtifactName(),
		Kind:      bound.PluginKind(),
		Version:   cachedVer,
		Path:      pinPath,
		FromCache: true,
		Release:   release,
	}, true, nil
}

func resolveCachedUnindexed(
	ctx context.Context,
	dep solution.PluginDependency,
	cache *Cache,
	platform string,
	cfg CachedResolveConfig,
) (FetchResult, bool, error) {
	if dep.HasBuilt() && dep.HasRegistry() {
		return FetchResult{}, false, withStage(StageBind, fmt.Errorf("source names both a registry and built: %w", ErrCatalogConflict))
	}
	if dep.HasRegistry() {
		return FetchResult{}, false, withStage(StageBind, fmt.Errorf("registry %q: %w", dep.Registry(), ErrUnconfiguredRegistry))
	}
	if dep.HasBuilt() {
		if cfg.DisallowLocalBuilds {
			return FetchResult{}, false, withStage(StageBind, errLocalBuild("source.built plugins are local builds"))
		}
		return FetchResult{}, false, withStage(StageBind, fmt.Errorf("source.built plugin %q requires a catalog index: %w", dep.DisplayName(), ErrUnconfiguredRegistry))
	}
	if dep.CatalogName() != "" {
		if cfg.DisallowLocalBuilds && strings.EqualFold(dep.CatalogName(), catalog.LocalCatalogName) {
			return FetchResult{}, false, withStage(StageBind, errLocalBuild(
				fmt.Sprintf("plugin %s would be served from local catalog %q", dep.ArtifactName(), dep.CatalogName()),
			))
		}
		return FetchResult{}, false, withStage(StageBind, fmt.Errorf("catalog %q: %w", dep.CatalogName(), ErrUnconfiguredRegistry))
	}
	if cfg.DisallowLocalBuilds {
		return FetchResult{}, false, withStage(StageBind, errLocalBuild(
			fmt.Sprintf("cached plugin %s cannot be verified against a remote catalog without a catalog index", dep.ArtifactName()),
		))
	}
	if len(cfg.AllowedCatalogs) > 0 || len(cfg.PerCatalogArtifacts) > 0 {
		gate := catalogindex.FromConfig(nil).
			WithAllowed(cfg.AllowedCatalogs).
			WithPluginPolicies(cfg.PerCatalogArtifacts)
		if err := gate.CheckAllowed(""); err != nil {
			return FetchResult{}, false, err
		}
		if err := gate.CheckPluginAllowed("", dep.ArtifactName()); err != nil {
			return FetchResult{}, false, err
		}
	}

	cacheName := PluginCacheKey(dep.ArtifactName(), dep.PluginKind())
	constraint := strings.TrimSpace(dep.VersionConstraint())

	if canonicalVer, ok := exactSemverSelector(constraint); ok {
		if cache.managed != nil {
			path, release, pinned := cache.Pin(cacheName, canonicalVer, platform)
			if !pinned {
				return FetchResult{}, false, nil
			}
			return FetchResult{
				Name:      dep.ArtifactName(),
				Kind:      dep.PluginKind(),
				Version:   canonicalVer,
				Path:      path,
				FromCache: true,
				Release:   release,
			}, true, nil
		}

		path, found, err := cache.ResolveVersion(cacheName, canonicalVer, platform)
		if err != nil {
			return FetchResult{}, false, fmt.Errorf("resolving cached plugin %q version %q: %w", dep.DisplayName(), canonicalVer, err)
		}
		if !found {
			return FetchResult{}, false, nil
		}
		return FetchResult{
			Name:      dep.ArtifactName(),
			Kind:      dep.PluginKind(),
			Version:   canonicalVer,
			Path:      path,
			FromCache: true,
			Release:   func() {},
		}, true, nil
	}

	f := &Fetcher{
		cache:    cache,
		platform: platform,
		logger:   cfg.Logger.WithName("plugin-cache-resolver"),
	}
	includePre := catalog.IncludePreReleaseFromContext(ctx)
	pinPath, cachedVer, release, ok := f.bestEligibleCachedPin(cacheName, constraint, includePre, true)
	if !ok {
		return FetchResult{}, false, nil
	}

	return FetchResult{
		Name:      dep.ArtifactName(),
		Kind:      dep.PluginKind(),
		Version:   cachedVer,
		Path:      pinPath,
		FromCache: true,
		Release:   release,
	}, true, nil
}

// exactSemverSelector parses v when it is a full Major.Minor.Patch semantic
// version pin (rather than an open selector, range constraint, or abbreviated
// Major / Major.Minor range) and returns its canonical string form without a
// leading "v" prefix so cache directory lookups match.
func exactSemverSelector(v string) (string, bool) {
	if v == "" || isOpenVersionConstraint(v) {
		return "", false
	}
	if strings.ContainsAny(v, "^~><=*| ") {
		return "", false
	}
	trimmed := v
	if strings.HasPrefix(trimmed, "v") || strings.HasPrefix(trimmed, "V") {
		trimmed = trimmed[1:]
	}
	sv, err := semver.StrictNewVersion(trimmed)
	if err != nil {
		return "", false
	}
	return sv.String(), true
}
