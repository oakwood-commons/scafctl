// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

// Package handlerinfo provides shared domain discovery and metadata inspection
// for authentication handlers across built-in, custom-oauth2, config-pinned,
// official, locally cached, and catalog-published sources.
package handlerinfo

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/auth/handlerdep"
	authofficial "github.com/oakwood-commons/scafctl/pkg/auth/official"
	"github.com/oakwood-commons/scafctl/pkg/catalog/catalogindex"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	solprepare "github.com/oakwood-commons/scafctl/pkg/solution/prepare"
)

// CachedDiscoveryConfig configures lazy registration of locally cached official
// and third-party auth-handler plugin binaries into an auth.Registry without
// network I/O or eager subprocess startup.
type CachedDiscoveryConfig struct {
	// Registry is the target auth.Registry to populate.
	Registry *auth.Registry

	// BaseContext returns the wired host context when the discovery call's
	// context does not carry an auth registry.
	BaseContext func() context.Context

	// EffectiveConfig returns the active host configuration (such as a live
	// reloaded config) when the discovery call's context carries none.
	EffectiveConfig func() *config.Config

	// BinaryName is the CLI or embedder binary name used to scope plugin cache
	// lookups. Empty falls back to settings.BinaryNameFromContext.
	BinaryName string

	// PluginCfgFn lazily constructs ProviderConfig only when a plugin starts.
	PluginCfgFn func() *plugin.ProviderConfig

	// BaseClientOpts are shared client options scoped per handler via WithSecretScope.
	BaseClientOpts []plugin.ClientOption

	// OnRegister is invoked whenever a new LazyAuthHandlerWrapper is registered.
	OnRegister func(*plugin.LazyAuthHandlerWrapper)

	// ReadOnly configures catalog and credential-store initialization to avoid
	// creating XDG directories, OCI index files, or secrets master keys.
	ReadOnly bool
}

// NewCachedDiscoveryFunc builds an auth.DiscoveryFunc that registers
// LazyAuthHandlerWrappers for eligible official, config-pinned, and locally
// cached third-party auth-handler plugin binaries with zero network I/O.
//
// Policy guardrails:
//   - Official handler names honor settings.disableOfficialAuthHandlers.
//   - Config-pinned and cached third-party handler names honor
//     settings.disableThirdPartyAuthHandlers.
//   - Cached entries never shadow handlers already registered in Registry
//     (built-in, custom-oauth2, or official).
//   - Cache hits are verified through Fetcher.ResolveCached or
//     plugin.ResolveCachedPlugin, enforcing signature and catalog policies.
func NewCachedDiscoveryFunc(cfg CachedDiscoveryConfig) auth.DiscoveryFunc {
	var (
		fetcherMu        sync.Mutex
		cachedFetcher    *plugin.Fetcher
		cachedFetcherCfg *config.Config
		cachedFetcherBin string
	)

	getFetcher := func(fCtx context.Context, fCfg *config.Config, fBin string) *plugin.Fetcher {
		fetcherMu.Lock()
		defer fetcherMu.Unlock()
		if cachedFetcher == nil || cachedFetcherCfg != fCfg || cachedFetcherBin != fBin {
			cachedFetcher = nil
			cachedFetcherCfg = fCfg
			cachedFetcherBin = fBin
			if built, buildErr := buildCachedPluginFetcherWithMode(fCtx, fBin, cfg.ReadOnly); buildErr == nil {
				cachedFetcher = built
			}
		}
		return cachedFetcher
	}

	return func(discoverCtx context.Context) error {
		if cfg.Registry == nil {
			return nil
		}

		liveCtx := discoverCtx
		if liveCtx == nil {
			liveCtx = context.Background()
		}
		if auth.RegistryFromContext(liveCtx) == nil && cfg.BaseContext != nil {
			if base := cfg.BaseContext(); base != nil {
				liveCtx = base
			}
		}

		var effectiveCfg *config.Config
		if cfg.EffectiveConfig != nil {
			effectiveCfg = cfg.EffectiveConfig()
		}
		if discoverCtx != nil {
			if reqCfg := config.FromContext(discoverCtx); reqCfg != nil {
				effectiveCfg = reqCfg
			}
		}
		if effectiveCfg != nil && effectiveCfg != config.FromContext(liveCtx) {
			liveCtx = config.WithConfig(liveCtx, effectiveCfg)
			liveCtx = catalogindex.WithIndex(liveCtx, catalogindex.FromConfig(effectiveCfg))
		}

		liveCfg := config.FromContext(liveCtx)
		binName := cfg.BinaryName
		if binName == "" {
			binName = settings.BinaryNameFromContext(liveCtx)
		}

		candidates := CandidateCachedHandlerNames(liveCtx, liveCfg, cfg.Registry, binName)
		if len(candidates) == 0 {
			return nil
		}

		fetcher := getFetcher(liveCtx, liveCfg, binName)
		lgr := logger.FromContext(liveCtx)
		officialReg := effectiveOfficialRegistry(liveCtx, liveCfg)

		for _, name := range candidates {
			if _, exists := cfg.Registry.GetRegistered(name); exists {
				continue
			}
			dep, _, resolveErr := handlerdep.Resolve(liveCtx, name)
			if resolveErr != nil {
				continue
			}
			cached, found, cacheErr := resolveCachedFetchResultWithMode(liveCtx, dep, fetcher, binName, cfg.ReadOnly)
			if cacheErr != nil || !found {
				continue
			}

			cachedSnapshot := cached
			verifyBeforeStart := func(vCtx context.Context) error {
				if !cachedSnapshot.FromCache {
					return nil
				}
				callCtx := mergeVerificationContext(vCtx, liveCtx, liveCfg)
				// Build a fresh fetcher at verification time so remote catalogs
				// configured with an authProvider registered later in this
				// discovery pass resolve with authenticated credentials.
				return verifyCachedFetchResultWithMode(callCtx, cachedSnapshot, nil, binName, cfg.ReadOnly)
			}

			lazy := plugin.NewLazyAuthHandlerWrapper(plugin.LazyAuthHandlerConfig{
				Name:              name,
				BinPath:           cached.Path,
				Version:           cached.Version,
				VerifyBeforeStart: verifyBeforeStart,
				PluginCfgFn:       cfg.PluginCfgFn,
				ClientOpts:        slices.Concat(cfg.BaseClientOpts, []plugin.ClientOption{plugin.WithSecretScope(name)}),
				OfficialRegistry:  officialReg,
			})
			lazy.SetContext(liveCtx)
			if err := cfg.Registry.Register(lazy); err != nil {
				lgr.V(1).Info("failed to register lazy auth handler", "handler", name, "error", err)
				continue
			}
			if cfg.OnRegister != nil {
				cfg.OnRegister(lazy)
			}
		}
		return nil
	}
}

// CandidateCachedHandlerNames returns the ordered, deduplicated list of handler
// names not yet registered in reg that should be checked in the local plugin
// cache: official handlers first, then config-pinned handlers, then bare
// auth-handler-* entries present in the binary-scoped plugin cache.
func CandidateCachedHandlerNames(
	ctx context.Context,
	cfg *config.Config,
	reg *auth.Registry,
	binaryName string,
) []string {
	seen := make(map[string]struct{})
	var candidates []string

	isRegistered := func(name string) bool {
		if reg == nil {
			return false
		}
		_, exists := reg.GetRegistered(name)
		return exists
	}

	officialReg := effectiveOfficialRegistry(ctx, cfg)
	if officialReg != nil {
		for _, name := range officialReg.Names() {
			if !isValidHandlerName(name) || isRegistered(name) {
				continue
			}
			seen[name] = struct{}{}
			candidates = append(candidates, name)
		}
	}

	if cfg != nil && cfg.Settings.DisableThirdPartyAuthHandlers {
		return candidates
	}

	mappedArtifactRefs := make(map[string]struct{})
	if cfg != nil && len(cfg.Auth.Handlers) > 0 {
		pinnedNames := make([]string, 0, len(cfg.Auth.Handlers))
		for name, hc := range cfg.Auth.Handlers {
			if hc.Plugin == nil || !isValidHandlerName(name) {
				continue
			}
			if hc.Plugin.Ref != "" && hc.Plugin.Ref != name {
				mappedArtifactRefs[hc.Plugin.Ref] = struct{}{}
			}
			if isRegistered(name) {
				continue
			}
			if _, ok := seen[name]; !ok {
				seen[name] = struct{}{}
				pinnedNames = append(pinnedNames, name)
			}
		}
		sort.Strings(pinnedNames)
		candidates = append(candidates, pinnedNames...)
	}

	cache := plugin.NewReadOnlyCache(settings.PluginCacheDirFor(binaryName))
	cachedEntries, err := cache.List()
	if err != nil || len(cachedEntries) == 0 {
		return candidates
	}

	currentPlatform := plugin.CurrentPlatform()
	var thirdPartyNames []string
	for _, entry := range cachedEntries {
		if entry.Platform != currentPlatform {
			continue
		}
		name, kind := plugin.PluginKindFromCacheKey(entry.Name)
		if kind != solution.PluginKindAuthHandler || !isValidHandlerName(name) {
			continue
		}
		if _, already := seen[name]; already || isRegistered(name) {
			continue
		}
		if _, mapped := mappedArtifactRefs[name]; mapped {
			continue
		}
		if _, _, resolveErr := handlerdep.Resolve(ctx, name); resolveErr != nil {
			continue
		}
		seen[name] = struct{}{}
		thirdPartyNames = append(thirdPartyNames, name)
	}
	sort.Strings(thirdPartyNames)
	candidates = append(candidates, thirdPartyNames...)
	return candidates
}

// ResolveCachedResult resolves a policy-eligible cached auth-handler FetchResult
// (preserving catalog and version provenance) with zero network I/O.
func ResolveCachedResult(ctx context.Context, handlerName, binaryName string) (plugin.FetchResult, *plugin.Fetcher, bool) {
	if ctx == nil {
		ctx = context.Background()
	}
	binName := binaryName
	if binName == "" {
		binName = settings.BinaryNameFromContext(ctx)
	}
	dep, _, err := handlerdep.Resolve(ctx, handlerName)
	if err != nil {
		return plugin.FetchResult{}, nil, false
	}
	fetcher, _ := buildCachedPluginFetcher(ctx, binName)
	res, found, cacheErr := resolveCachedFetchResult(ctx, dep, fetcher, binName)
	if cacheErr != nil || !found {
		return plugin.FetchResult{}, nil, false
	}
	return res, fetcher, true
}

// ResolveCachedBinary resolves a policy-eligible cached auth-handler binary
// path and version for handlerName with zero network I/O.
func ResolveCachedBinary(ctx context.Context, handlerName, binaryName string) (path, version string, found bool) {
	res, _, ok := ResolveCachedResult(ctx, handlerName, binaryName)
	if !ok {
		return "", "", false
	}
	return res.Path, res.Version, true
}

func buildCachedPluginFetcher(ctx context.Context, binaryName string) (*plugin.Fetcher, error) {
	return buildCachedPluginFetcherWithMode(ctx, binaryName, true)
}

func buildCachedPluginFetcherWithMode(ctx context.Context, binaryName string, readOnly bool) (*plugin.Fetcher, error) {
	return solprepare.BuildPluginFetcherWithConfig(ctx, solprepare.PluginFetcherOverrides{
		BinaryName: binaryName,
		ReadOnly:   readOnly,
	})
}

func resolveCachedFetchResult(
	ctx context.Context,
	dep solution.PluginDependency,
	fetcher *plugin.Fetcher,
	binaryName string,
) (plugin.FetchResult, bool, error) {
	return resolveCachedFetchResultWithMode(ctx, dep, fetcher, binaryName, true)
}

func resolveCachedFetchResultWithMode(
	ctx context.Context,
	dep solution.PluginDependency,
	fetcher *plugin.Fetcher,
	binaryName string,
	readOnly bool,
) (plugin.FetchResult, bool, error) {
	var (
		res      plugin.FetchResult
		found    bool
		cacheErr error
	)
	if fetcher != nil {
		res, found, cacheErr = fetcher.ResolveCached(ctx, dep)
	} else {
		res, found, cacheErr = plugin.ResolveCachedPlugin(ctx, dep, plugin.CachedResolveConfig{
			BinaryName: binaryName,
			ReadOnly:   readOnly,
		})
	}
	if res.Release != nil {
		res.Release()
		res.Release = nil
	}
	return res, found, cacheErr
}

func verifyCachedFetchResult(
	ctx context.Context,
	res plugin.FetchResult,
	fetcher *plugin.Fetcher,
	binaryName string,
) error {
	return verifyCachedFetchResultWithMode(ctx, res, fetcher, binaryName, true)
}

func verifyCachedFetchResultWithMode(
	ctx context.Context,
	res plugin.FetchResult,
	fetcher *plugin.Fetcher,
	binaryName string,
	readOnly bool,
) error {
	if !res.FromCache || res.Digest != "" {
		return nil
	}
	if res.Catalog == "" {
		if isRegistryHashedCachePath(res.Path, res.Name, res.Kind, res.Version, binaryName) {
			return fmt.Errorf("cached plugin %s requires catalog digest verification", res.Name)
		}
		return nil
	}
	if fetcher == nil {
		var err error
		fetcher, err = buildCachedPluginFetcherWithMode(ctx, binaryName, readOnly)
		if err != nil {
			return fmt.Errorf("building plugin fetcher to verify cached %s: %w", res.Name, err)
		}
	}
	_, err := fetcher.VerifyCachedResult(ctx, res)
	return err
}

func isRegistryHashedCachePath(binPath, artifactName string, kind solution.PluginKind, version, binaryName string) bool {
	if binPath == "" || artifactName == "" || version == "" {
		return false
	}
	if kind == "" {
		kind = solution.PluginKindAuthHandler
	}
	cacheDir := filepath.Clean(settings.PluginCacheDirFor(binaryName))
	cleanBin := filepath.Clean(binPath)
	if !strings.HasPrefix(cleanBin, cacheDir+string(filepath.Separator)) {
		return false
	}
	flatDir := filepath.Clean(filepath.Join(cacheDir, plugin.PluginCachePath(artifactName, kind, "", version, plugin.CurrentPlatform())))
	return filepath.Dir(cleanBin) != flatDir
}

func mergeVerificationContext(vCtx, baseCtx context.Context, fallbackCfg *config.Config) context.Context {
	if vCtx == nil || vCtx == context.Background() || vCtx == context.TODO() {
		if baseCtx != nil {
			return baseCtx
		}
		return context.Background()
	}
	out := vCtx
	if baseCtx != nil && auth.RegistryFromContext(out) == nil {
		if reg := auth.RegistryFromContext(baseCtx); reg != nil {
			out = auth.WithRegistry(out, reg)
		}
	}
	if config.FromContext(out) == nil && fallbackCfg != nil {
		out = config.WithConfig(out, fallbackCfg)
		out = catalogindex.WithIndex(out, catalogindex.FromConfig(fallbackCfg))
	}
	return out
}

func effectiveOfficialRegistry(ctx context.Context, cfg *config.Config) *authofficial.Registry {
	if cfg != nil && cfg.Settings.DisableOfficialAuthHandlers {
		return nil
	}
	if ctx == nil {
		return nil
	}
	return authofficial.RegistryFromContext(ctx)
}

// isValidHandlerName enforces plugin.ValidAuthHandlerName so discovered and
// config-pinned plugin handlers stay within WithSecretScope's dot-free
// scafctl.auth.<handler>. secret namespace boundary (unlike in-process
// customOAuth2 names, dotted plugin names fail closed under WithSecretScope).
func isValidHandlerName(name string) bool {
	return plugin.ValidAuthHandlerName(name)
}
