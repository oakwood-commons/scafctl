// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	authpkg "github.com/oakwood-commons/scafctl/pkg/auth"
	authofficial "github.com/oakwood-commons/scafctl/pkg/auth/official"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/paths"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/official"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
)

// RemoveOptions configures a cached plugin removal operation.
type RemoveOptions struct {
	// Names lists the plugin names or auth-handler-<name> cache keys to remove.
	Names []string

	// Kind optionally restricts removal to "provider" or "auth-handler".
	// When empty, all cached plugin kinds matching each name are removed.
	Kind string

	// DryRun previews targets that would be removed without deleting files or
	// invalidating metadata caches.
	DryRun bool

	// BinaryName identifies the CLI/embedder binary used for default metadata
	// cache invalidation and actionable guardrail error messages. Defaults to
	// settings.BinaryNameFromContext(ctx) or settings.CliBinaryName.
	BinaryName string

	// readDir overrides os.ReadDir in unit tests for deterministic permission
	// and I/O failure injection without mutating global state.
	readDir func(string) ([]os.DirEntry, error)
}

// RemoveTarget describes a single cached plugin directory matched for removal.
type RemoveTarget struct {
	Name     string              `json:"name" yaml:"name" doc:"Plugin name"`
	CacheKey string              `json:"cacheKey" yaml:"cacheKey" doc:"On-disk plugin cache key"`
	Kind     solution.PluginKind `json:"kind" yaml:"kind" doc:"Plugin kind (provider or auth-handler)"`
	Dir      string              `json:"dir" yaml:"dir" doc:"Resolved directory path inside the plugin cache"`
}

// RemoveSummary reports the outcome of a Cache.RemovePlugins operation.
type RemoveSummary struct {
	// Targets lists the matched plugin cache directories (previewed in DryRun
	// mode or deleted when DryRun is false).
	Targets []RemoveTarget `json:"targets" yaml:"targets" doc:"Matched or removed plugin cache targets"`

	// LogoutHandlers lists unique user-facing auth handler names whose stored
	// credentials remain unaffected after removing auth-handler plugin binaries.
	LogoutHandlers []string `json:"logoutHandlers,omitempty" yaml:"logoutHandlers,omitempty" doc:"Auth handler names for optional credential logout"`
}

// ValidateRemoveName verifies that a user-supplied plugin identifier for
// Cache.RemovePlugins does not include a version suffix or path traversal segments.
func ValidateRemoveName(name string) error {
	if strings.Contains(name, "@") {
		return fmt.Errorf("invalid plugin name %q: must not include '@version' ('plugins remove' removes all cached versions)", name)
	}
	bareName, _ := PluginKindFromCacheKey(name)
	if !IsValidPluginSegment(name) || !IsValidPluginSegment(bareName) {
		return fmt.Errorf("invalid plugin name %q: must not contain path separators or '..'", name)
	}
	return nil
}

// RemovePlugins deletes all cached versions and platforms for the named plugins
// in c, enforcing filesystem containment, symlink rejection, managed-cache pin
// tracking, built-in and custom-OAuth2 guardrails, and default descriptor and
// auth-handler metadata cache invalidation.
func (c *Cache) RemovePlugins(ctx context.Context, opts RemoveOptions) (*RemoveSummary, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if len(opts.Names) == 0 {
		return nil, exitcode.WithCode(fmt.Errorf("at least one plugin name is required"), exitcode.InvalidInput)
	}
	if opts.Kind != "" && !solution.PluginKind(opts.Kind).IsValid() {
		return nil, exitcode.WithCode(
			fmt.Errorf("invalid plugin kind %q (valid: provider, auth-handler)", opts.Kind),
			exitcode.InvalidInput,
		)
	}
	for _, rawName := range opts.Names {
		if err := ValidateRemoveName(rawName); err != nil {
			return nil, exitcode.WithCode(err, exitcode.InvalidInput)
		}
	}

	readDir := opts.readDir
	if readDir == nil {
		readDir = os.ReadDir
	}

	binName := opts.BinaryName
	if binName == "" {
		binName = settings.BinaryNameFromContext(ctx)
	}
	if binName == "" {
		binName = settings.CliBinaryName
	}

	validDirs, scanErr := scanCacheRootDirs(filepath.Clean(c.Dir()), readDir)
	if scanErr != nil {
		return nil, scanErr
	}

	ctx = ensureDefaultOfficialRegistriesForLifecycle(ctx)

	var allTargets []RemoveTarget
	seenDirs := make(map[string]bool)

	for _, rawName := range opts.Names {
		targets := findRemoveTargetsInDirs(ctx, validDirs, rawName, opts.Kind)
		if len(targets) == 0 {
			return nil, notInstalledOrGuardrailError(ctx, rawName, opts.Kind, binName)
		}

		for _, t := range targets {
			if !seenDirs[t.Dir] {
				seenDirs[t.Dir] = true
				allTargets = append(allTargets, t)
			}
		}
	}

	summary := &RemoveSummary{Targets: allTargets}
	if opts.DryRun {
		return summary, nil
	}

	var cachedByKey map[string][]CachedPlugin
	if c.managed != nil {
		cachedByKey = make(map[string][]CachedPlugin, len(allTargets))
		for _, t := range allTargets {
			entries, targetScanErr := c.scanTargetCachedPluginsStrict(t, readDir)
			if targetScanErr != nil {
				return nil, fmt.Errorf("reading cached %s plugin %q: %w", t.Kind, t.Name, targetScanErr)
			}
			cachedByKey[t.CacheKey] = entries
		}
		if warmErr := c.WarmUp(); warmErr != nil {
			return nil, fmt.Errorf("warming managed plugin cache before removal: %w", warmErr)
		}
	}

	invalidateMeta := IsDefaultPluginCacheDir(c.Dir(), binName)
	var descCache *DescriptorCache
	var authInfoCache *AuthHandlerInfoCache
	if invalidateMeta {
		descCache = NewDescriptorCache(filepath.Join(settings.CacheDirFor(binName), paths.ProviderSchemaCacheDirName), 0)
		authInfoCache = NewAuthHandlerInfoCacheFor(binName, 0)
	}

	seenLogout := make(map[string]bool)
	for _, t := range allTargets {
		rmErr := c.removePluginTarget(t, cachedByKey)

		if invalidateMeta {
			switch t.Kind {
			case solution.PluginKindProvider:
				InvalidateProviderDescriptorAliases(ctx, descCache, t.Name, t.CacheKey)
			case solution.PluginKindAuthHandler:
				bareFromKey, _ := PluginKindFromCacheKey(t.CacheKey)
				InvalidateAuthHandlerInfoAliases(ctx, authInfoCache, t.Name, bareFromKey)
			}
		}

		if rmErr != nil {
			return nil, fmt.Errorf("removing cached %s plugin %q: %w", t.Kind, t.Name, rmErr)
		}

		if t.Kind == solution.PluginKindAuthHandler {
			bareFromKey, _ := PluginKindFromCacheKey(t.CacheKey)
			for _, logoutName := range ResolveAuthHandlerLogoutNames(ctx, t.Name, bareFromKey) {
				if !seenLogout[logoutName] {
					seenLogout[logoutName] = true
					summary.LogoutHandlers = append(summary.LogoutHandlers, logoutName)
				}
			}
		}
	}

	return summary, nil
}

func (c *Cache) scanTargetCachedPluginsStrict(t RemoveTarget, readDir func(string) ([]os.DirEntry, error)) ([]CachedPlugin, error) {
	subEntries, err := readDir(t.Dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}

	var results []CachedPlugin
	for _, subEntry := range subEntries {
		if subEntry.Type()&os.ModeSymlink != 0 || !subEntry.IsDir() {
			continue
		}
		if registryHashPattern.MatchString(subEntry.Name()) {
			regHash := subEntry.Name()
			hashDir := filepath.Join(t.Dir, regHash)
			versionEntries, vErr := readDir(hashDir)
			if vErr != nil {
				if os.IsNotExist(vErr) {
					continue
				}
				return nil, vErr
			}
			for _, vEntry := range versionEntries {
				if vEntry.Type()&os.ModeSymlink != 0 || !vEntry.IsDir() {
					continue
				}
				versionPlatforms, pErr := c.scanVersionPlatformsStrict(t.CacheKey, vEntry.Name(), regHash, filepath.Join(hashDir, vEntry.Name()), readDir)
				if pErr != nil {
					return nil, pErr
				}
				results = append(results, versionPlatforms...)
			}
			continue
		}

		versionPlatforms, pErr := c.scanVersionPlatformsStrict(t.CacheKey, subEntry.Name(), "", filepath.Join(t.Dir, subEntry.Name()), readDir)
		if pErr != nil {
			return nil, pErr
		}
		results = append(results, versionPlatforms...)
	}
	return results, nil
}

func (c *Cache) scanVersionPlatformsStrict(cacheKey, version, registryHash, versionDir string, readDir func(string) ([]os.DirEntry, error)) ([]CachedPlugin, error) {
	platforms, err := readDir(versionDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}

	var results []CachedPlugin
	for _, platformEntry := range platforms {
		if platformEntry.Type()&os.ModeSymlink != 0 || !platformEntry.IsDir() {
			continue
		}
		platDir := filepath.Join(versionDir, platformEntry.Name())
		if _, platReadErr := readDir(platDir); platReadErr != nil && !os.IsNotExist(platReadErr) {
			return nil, platReadErr
		}

		dashIdx := strings.Index(platformEntry.Name(), "-")
		if dashIdx <= 0 || dashIdx == len(platformEntry.Name())-1 {
			continue
		}
		platform := platformEntry.Name()[:dashIdx] + "/" + platformEntry.Name()[dashIdx+1:]
		candidates := []string{c.binaryPath(cacheKey, version, platform, registryHash)}
		if platformIsWindows(platform) {
			candidates = append(candidates, c.legacyBinaryPath(cacheKey, version, platform, registryHash))
		}
		for _, candidatePath := range candidates {
			info, statErr := os.Stat(candidatePath)
			if statErr != nil {
				if os.IsNotExist(statErr) {
					continue
				}
				return nil, statErr
			}
			if !info.IsDir() {
				results = append(results, CachedPlugin{
					Name:         cacheKey,
					Version:      version,
					Platform:     platform,
					Path:         candidatePath,
					Size:         info.Size(),
					RegistryHash: registryHash,
				})
			}
		}
	}
	return results, nil
}

func (c *Cache) removePluginTarget(t RemoveTarget, cachedByKey map[string][]CachedPlugin) error {
	if c.managed == nil {
		return os.RemoveAll(t.Dir)
	}
	for _, p := range cachedByKey[t.CacheKey] {
		canonicalBinPath := c.binaryPath(p.Name, p.Version, p.Platform, p.RegistryHash)
		targetPath := p.Path
		if targetPath == "" {
			targetPath = canonicalBinPath
		}
		platformDir := filepath.Dir(targetPath)
		if targetPath == canonicalBinPath {
			mn := managedName(p.Name, p.RegistryHash)
			found, deferred, delErr := c.managed.DeleteEntry(mn, p.Version, p.Platform)
			if delErr != nil {
				return delErr
			}
			if deferred {
				continue
			}
			if !found {
				if rmErr := os.Remove(targetPath); rmErr != nil && !os.IsNotExist(rmErr) {
					return rmErr
				}
			}
		} else {
			if rmErr := os.Remove(targetPath); rmErr != nil && !os.IsNotExist(rmErr) {
				return rmErr
			}
		}
		versionDir := filepath.Dir(platformDir)
		cleanEmptyDir(platformDir)
		cleanEmptyDir(versionDir)
		if p.RegistryHash != "" {
			cleanEmptyDir(filepath.Dir(versionDir))
		}
	}
	cleanEmptyDir(t.Dir)
	return nil
}

func scanCacheRootDirs(cleanCacheRoot string, readDir func(string) ([]os.DirEntry, error)) (map[string]string, error) {
	info, statErr := os.Stat(cleanCacheRoot)
	if statErr != nil {
		if os.IsNotExist(statErr) {
			return nil, nil
		}
		return nil, fmt.Errorf("reading plugin cache: %w", statErr)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("reading plugin cache: not a directory: %s", cleanCacheRoot)
	}

	entries, readErr := readDir(cleanCacheRoot)
	if readErr != nil {
		return nil, fmt.Errorf("reading plugin cache: %w", readErr)
	}
	validDirs := make(map[string]string, len(entries))
	for _, entry := range entries {
		entryName := entry.Name()
		if !IsValidPluginSegment(entryName) || entry.Type()&os.ModeSymlink != 0 || !entry.IsDir() {
			continue
		}
		dir := filepath.Join(cleanCacheRoot, entryName)
		rel, relErr := filepath.Rel(cleanCacheRoot, dir)
		if relErr != nil || !IsValidPluginSegment(rel) {
			continue
		}
		validDirs[entryName] = dir
	}
	return validDirs, nil
}

// IsDefaultPluginCacheDir reports whether cacheDir resolves to the default
// plugin cache directory for binaryName (treating an empty cacheDir as the
// default). Both paths are normalized to absolute paths before comparison so
// relative paths such as "." still trigger metadata cache maintenance.
func IsDefaultPluginCacheDir(cacheDir, binaryName string) bool {
	if cacheDir == "" {
		return true
	}
	if binaryName == "" {
		binaryName = settings.CliBinaryName
	}
	defDir := settings.PluginCacheDirFor(binaryName)
	absCache, errCache := filepath.Abs(cacheDir)
	absDef, errDef := filepath.Abs(defDir)
	if errCache == nil && errDef == nil {
		return filepath.Clean(absCache) == filepath.Clean(absDef)
	}
	return filepath.Clean(cacheDir) == filepath.Clean(defDir)
}

// ResolveAuthHandlerLogoutNames maps a removed auth-handler plugin name or
// artifact reference to the sorted, deduplicated user-facing handler name(s)
// accepted by 'auth logout'.
func ResolveAuthHandlerLogoutNames(ctx context.Context, primaryName string, extraNames ...string) []string {
	ctx = ensureDefaultOfficialRegistriesForLifecycle(ctx)
	cfg := config.FromContext(ctx)
	authReg := authofficial.RegistryFromContext(ctx)

	if cfg != nil {
		if _, ok := cfg.Auth.Handlers[primaryName]; ok {
			return []string{primaryName}
		}
	}
	if authReg != nil {
		if _, ok := authReg.Get(primaryName); ok {
			return []string{primaryName}
		}
	}

	refs := map[string]bool{primaryName: true}
	for _, n := range extraNames {
		if n != "" {
			refs[n] = true
		}
	}

	mappedSet := make(map[string]bool)
	if cfg != nil {
		for hName, hc := range cfg.Auth.Handlers {
			if hc.Plugin != nil && refs[hc.Plugin.Ref] {
				mappedSet[hName] = true
			}
		}
	}
	if authReg != nil {
		for _, hName := range authReg.Names() {
			if oh, ok := authReg.Get(hName); ok && refs[oh.CatalogRef] {
				mappedSet[hName] = true
			}
		}
	}
	if len(mappedSet) == 0 {
		return []string{primaryName}
	}
	mapped := make([]string, 0, len(mappedSet))
	for hName := range mappedSet {
		mapped = append(mapped, hName)
	}
	sort.Strings(mapped)
	return mapped
}

// InvalidateAuthHandlerInfoAliases invalidates warm AuthHandlerInfoCache
// entries for names as well as any official or config-pinned handler aliases
// referencing those plugin artifacts.
func InvalidateAuthHandlerInfoAliases(ctx context.Context, authInfoCache *AuthHandlerInfoCache, names ...string) {
	if authInfoCache == nil {
		return
	}
	seen := make(map[string]bool, len(names))
	for _, n := range names {
		if n == "" || seen[n] {
			continue
		}
		seen[n] = true
		authInfoCache.Invalidate(n)
	}
	ctx = ensureDefaultOfficialRegistriesForLifecycle(ctx)
	if cfg := config.FromContext(ctx); cfg != nil {
		for hName, hc := range cfg.Auth.Handlers {
			if hc.Plugin != nil && seen[hc.Plugin.Ref] {
				authInfoCache.Invalidate(hName)
			}
		}
	}
	if authReg := authofficial.RegistryFromContext(ctx); authReg != nil {
		for _, hName := range authReg.Names() {
			if oh, ok := authReg.Get(hName); ok && seen[oh.CatalogRef] {
				authInfoCache.Invalidate(hName)
			}
		}
	}
}

// InvalidateProviderDescriptorAliases invalidates warm DescriptorCache entries
// for names, any official provider aliases referencing those catalog artifacts,
// and any cached descriptors bound to those plugin artifacts or lacking binary
// identity metadata.
func InvalidateProviderDescriptorAliases(ctx context.Context, descCache *DescriptorCache, names ...string) {
	if descCache == nil {
		return
	}
	seen := make(map[string]bool, len(names))
	artifacts := make(map[string]bool, len(names))
	for _, n := range names {
		if n == "" || seen[n] {
			continue
		}
		seen[n] = true
		descCache.Invalidate(n)
		if !strings.HasPrefix(n, "auth-handler-") {
			artifacts[n] = true
		}
	}
	if provReg := activeOfficialProvidersForLifecycle(ensureDefaultOfficialRegistriesForLifecycle(ctx)); provReg != nil {
		for _, pName := range provReg.Names() {
			op, ok := provReg.Get(pName)
			if !ok {
				continue
			}
			if seen[op.CatalogRef] || seen[pName] {
				descCache.Invalidate(pName)
				artifacts[pName] = true
				if op.CatalogRef != "" {
					descCache.Invalidate(op.CatalogRef)
					artifacts[op.CatalogRef] = true
				}
			}
		}
	}
	for artifact := range artifacts {
		descCache.InvalidateByPluginArtifact(artifact)
	}
}

func ensureDefaultOfficialRegistriesForLifecycle(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	cfg := config.FromContext(ctx)
	if (cfg == nil || !cfg.Settings.DisableOfficialProviders) && official.RegistryFromContext(ctx) == nil {
		ctx = official.WithRegistry(ctx, official.NewRegistry())
	}
	if (cfg == nil || !cfg.Settings.DisableOfficialAuthHandlers) && authofficial.RegistryFromContext(ctx) == nil {
		ctx = authofficial.WithRegistry(ctx, authofficial.NewRegistry())
	}
	return ctx
}

func activeOfficialProvidersForLifecycle(ctx context.Context) *official.Registry {
	if cfg := config.FromContext(ctx); cfg != nil && cfg.Settings.DisableOfficialProviders {
		return nil
	}
	return official.RegistryFromContext(ctx)
}

func findRemoveTargetsInDirs(ctx context.Context, validDirs map[string]string, rawName, kindFilter string) []RemoveTarget {
	statDir := func(cacheKey string) (string, bool) {
		if !IsValidPluginSegment(cacheKey) {
			return "", false
		}
		dir, ok := validDirs[cacheKey]
		return dir, ok
	}

	// Support passing an explicit auth-handler-<name> cache key as well as bare names.
	if strings.HasPrefix(rawName, "auth-handler-") {
		if kindFilter != "" && kindFilter != string(solution.PluginKindAuthHandler) {
			return nil
		}
		bareName, _ := PluginKindFromCacheKey(rawName)
		if dir, ok := statDir(rawName); ok {
			return []RemoveTarget{{
				Name:     bareName,
				CacheKey: rawName,
				Kind:     solution.PluginKindAuthHandler,
				Dir:      dir,
			}}
		}
		return nil
	}

	var targets []RemoveTarget
	if kindFilter == "" || kindFilter == string(solution.PluginKindProvider) {
		provKeys := []string{PluginCacheKey(rawName, solution.PluginKindProvider)}
		if provReg := activeOfficialProvidersForLifecycle(ctx); provReg != nil {
			if op, ok := provReg.Get(rawName); ok && op.CatalogRef != "" && op.CatalogRef != rawName {
				provKeys = append(provKeys, PluginCacheKey(op.CatalogRef, solution.PluginKindProvider))
			}
		}
		for _, k := range provKeys {
			if dir, ok := statDir(k); ok {
				targets = append(targets, RemoveTarget{
					Name:     rawName,
					CacheKey: k,
					Kind:     solution.PluginKindProvider,
					Dir:      dir,
				})
			}
		}
	}

	if kindFilter == "" || kindFilter == string(solution.PluginKindAuthHandler) {
		authKeys := []string{PluginCacheKey(rawName, solution.PluginKindAuthHandler)}
		if cfg := config.FromContext(ctx); cfg != nil {
			if hc, ok := cfg.Auth.Handlers[rawName]; ok && hc.Plugin != nil && hc.Plugin.Ref != "" && hc.Plugin.Ref != rawName {
				authKeys = append(authKeys, PluginCacheKey(hc.Plugin.Ref, solution.PluginKindAuthHandler))
			}
		}
		if authReg := authofficial.RegistryFromContext(ctx); authReg != nil {
			if oh, ok := authReg.Get(rawName); ok && oh.CatalogRef != "" && oh.CatalogRef != rawName {
				authKeys = append(authKeys, PluginCacheKey(oh.CatalogRef, solution.PluginKindAuthHandler))
			}
		}
		for _, k := range authKeys {
			if dir, ok := statDir(k); ok {
				targets = append(targets, RemoveTarget{
					Name:     rawName,
					CacheKey: k,
					Kind:     solution.PluginKindAuthHandler,
					Dir:      dir,
				})
			}
		}
	}

	return targets
}

func isBuiltInAuthHandler(handler authpkg.Handler) bool {
	unwrapped := authpkg.UnwrapHandler(handler)
	switch h := unwrapped.(type) {
	case *AuthHandlerWrapper, *LazyAuthHandlerWrapper:
		return false
	case interface{ IsCustomConfig() bool }:
		return !h.IsCustomConfig()
	default:
		return unwrapped != nil
	}
}

func notInstalledOrGuardrailError(ctx context.Context, name, kindFilter, binName string) error {
	if kindFilter == "" || kindFilter == string(solution.PluginKindProvider) {
		if provider.IsBuiltinProvider(name) {
			err := fmt.Errorf("provider %q is a built-in provider (compiled into %s, not a cached plugin)", name, binName)
			return exitcode.WithCode(err, exitcode.InvalidInput)
		}
	}

	if kindFilter == "" || kindFilter == string(solution.PluginKindAuthHandler) {
		if authReg := authpkg.RegistryFromContext(ctx); authReg != nil {
			if registered, ok := authReg.GetRegistered(name); ok && registered != nil && isBuiltInAuthHandler(registered) {
				err := fmt.Errorf("auth handler %q is a built-in handler (not a cached plugin)", name)
				return exitcode.WithCode(err, exitcode.InvalidInput)
			}
		}
		if cfg := config.FromContext(ctx); cfg != nil {
			if _, isCustom := cfg.GetCustomOAuth2(name); isCustom {
				err := fmt.Errorf("auth handler %q is a custom OAuth2 handler configured in config.yaml (not a cached plugin); use '%s auth oauth2 remove %s' instead", name, binName, name)
				return exitcode.WithCode(err, exitcode.InvalidInput)
			}
		}
	}

	if kindFilter != "" {
		err := fmt.Errorf("%s plugin %q is not installed (no cached binaries found)", kindFilter, name)
		return exitcode.WithCode(err, exitcode.FileNotFound)
	}
	err := fmt.Errorf("plugin %q is not installed (no cached binaries found)", name)
	return exitcode.WithCode(err, exitcode.FileNotFound)
}
