// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"

	"github.com/go-logr/logr"
	"github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/auth/handlerdep"
	authofficial "github.com/oakwood-commons/scafctl/pkg/auth/official"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/provider/official"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/bundler"
)

// StandaloneInstallMode describes how a standalone plugin install plan resolves its target kind(s).
type StandaloneInstallMode int

const (
	// StandaloneInstallSingle installs a single resolved plugin dependency.
	StandaloneInstallSingle StandaloneInstallMode = iota
	// StandaloneInstallDualBoth installs both provider and auth-handler binaries when available.
	StandaloneInstallDualBoth
	// StandaloneInstallUnknownFallback tries provider resolution first, then falls back to auth-handler.
	StandaloneInstallUnknownFallback
)

// StandaloneInstallPlan describes the resolved dependency plan for a single
// standalone plugin reference passed to 'plugins install' or library callers.
type StandaloneInstallPlan struct {
	Dependency          solution.PluginDependency
	Companion           *solution.PluginDependency
	CompanionDisableErr error
	Mode                StandaloneInstallMode
	ProviderName        string
	HandlerName         string
}

// DryRunDependencies returns the dependency entries previewed for this plan.
func (p StandaloneInstallPlan) DryRunDependencies() []solution.PluginDependency {
	if p.Mode == StandaloneInstallDualBoth && p.Companion != nil {
		return []solution.PluginDependency{p.Dependency, *p.Companion}
	}
	return []solution.PluginDependency{p.Dependency}
}

// StandaloneFetchedPlugin pairs a fetched plugin binary with the Fetcher that
// resolved it and the user-facing provider/handler names associated with the plan.
type StandaloneFetchedPlugin struct {
	Result       FetchResult
	Fetcher      *Fetcher
	ProviderName string
	HandlerName  string
	// PreCached indicates the binary satisfied an --if-missing offline cache
	// lookup without contacting any remote catalog or mutating on-disk files.
	PreCached bool
}

// StandaloneInstallConfig configures InstallStandalonePlans execution.
type StandaloneInstallConfig struct {
	// DefaultFetcher fetches auth-handler plugins (and providers when ProviderFetcher is nil).
	DefaultFetcher *Fetcher

	// ProviderFetcher fetches provider plugins when distinct catalog policies apply
	// (for example, when official providers are disabled). Defaults to DefaultFetcher.
	ProviderFetcher *Fetcher

	// IfMissing resolves already-cached plugins offline before contacting any
	// configured catalog, fetching only targets missing from the local cache.
	IfMissing bool

	// OnFetched is an optional callback invoked immediately as each FetchResult is
	// produced, even if a later plan in the batch fails. Callers use this hook to
	// invalidate warm metadata caches as soon as an on-disk binary is mutated.
	OnFetched func(r FetchResult, providerName, handlerName string)

	// OnSkippedCompanion is an optional callback invoked when a dual-kind plugin
	// exists in configured catalogs for only one of its two kinds.
	OnSkippedCompanion func(displayName string, skippedKind solution.PluginKind)
}

// ParseNameVersion splits "name@version" into (name, version).
// If no "@" separator appears after the first character, returns (s, "").
func ParseNameVersion(s string) (string, string) {
	if idx := strings.LastIndex(s, "@"); idx > 0 {
		return s[:idx], s[idx+1:]
	}
	return s, ""
}

// StandaloneResolveExitCode maps standalone plugin resolution errors to CLI exit codes.
func StandaloneResolveExitCode(err error) int {
	if errors.Is(err, handlerdep.ErrOfficialDisabled) || errors.Is(err, handlerdep.ErrThirdPartyDisabled) {
		return exitcode.ConfigError
	}
	return exitcode.InvalidInput
}

// ReleaseFetchResults invokes Release on every non-nil Release callback in results.
func ReleaseFetchResults(results []FetchResult) {
	for i := range results {
		if results[i].Release != nil {
			results[i].Release()
		}
	}
}

// ReleaseStandaloneFetchedPlugins invokes Release on every fetched plugin in items.
func ReleaseStandaloneFetchedPlugins(items []StandaloneFetchedPlugin) {
	for i := range items {
		if items[i].Result.Release != nil {
			items[i].Result.Release()
		}
	}
}

// CompleteInstallPluginNames returns sorted candidate plugin names for standalone
// installation based on active official provider/auth-handler registries and
// configured auth.handlers.<name>.plugin entries, excluding names already present
// in existing.
func CompleteInstallPluginNames(ctx context.Context, kind string, existing []string) []string {
	ctx = ensureDefaultOfficialRegistriesForLifecycle(ctx)
	cfg := config.FromContext(ctx)
	taken := make(map[string]bool, len(existing))
	for _, a := range existing {
		n, _ := ParseNameVersion(a)
		taken[n] = true
	}

	candidates := make(map[string]bool)
	if kind == "" || kind == string(solution.PluginKindProvider) {
		if provReg := activeOfficialProvidersForLifecycle(ctx); provReg != nil {
			for _, n := range provReg.Names() {
				if !taken[n] {
					candidates[n] = true
				}
			}
		}
	}
	if kind == "" || kind == string(solution.PluginKindAuthHandler) {
		if cfg == nil || !cfg.Settings.DisableOfficialAuthHandlers {
			if authReg := authofficial.RegistryFromContext(ctx); authReg != nil {
				for _, n := range authReg.Names() {
					if !taken[n] {
						candidates[n] = true
					}
				}
			}
		}
		if cfg != nil && !cfg.Settings.DisableThirdPartyAuthHandlers {
			for n, hc := range cfg.Auth.Handlers {
				if hc.Plugin != nil && !taken[n] {
					candidates[n] = true
				}
			}
		}
	}

	out := make([]string, 0, len(candidates))
	for n := range candidates {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// ExpandPluginCacheKeys expands a user-supplied plugin name or cache key into
// kind-specific on-disk cache keys, preserving the kind of each config-pinned
// alias so an auth-handler alias never matches a provider key and vice versa.
func ExpandPluginCacheKeys(ctx context.Context, rawName, kindFilter string) []string {
	if strings.HasPrefix(rawName, "auth-handler-") {
		if kindFilter != "" && kindFilter != string(solution.PluginKindAuthHandler) {
			return nil
		}
		return []string{rawName}
	}

	var out []string
	seen := make(map[string]bool, 4)
	add := func(key string) {
		if key != "" && !seen[key] {
			seen[key] = true
			out = append(out, key)
		}
	}

	if kindFilter == "" || kindFilter == string(solution.PluginKindProvider) {
		add(PluginCacheKey(rawName, solution.PluginKindProvider))
	}
	if kindFilter == "" || kindFilter == string(solution.PluginKindAuthHandler) {
		add(PluginCacheKey(rawName, solution.PluginKindAuthHandler))
		if cfg := config.FromContext(ctx); cfg != nil {
			if hc, ok := cfg.Auth.Handlers[rawName]; ok && hc.Plugin != nil && hc.Plugin.Ref != "" {
				add(PluginCacheKey(hc.Plugin.Ref, solution.PluginKindAuthHandler))
			}
		}
	}
	return out
}

// ResolveUpdateCachedKeys expands rawName via ExpandPluginCacheKeys and returns
// the subset of on-disk cache keys currently present in cache for platform.
func ResolveUpdateCachedKeys(ctx context.Context, cache *Cache, rawName, kindFilter, platform string) []string {
	if cache == nil {
		return nil
	}
	if platform == "" {
		platform = CurrentPlatform()
	}
	candidates := ExpandPluginCacheKeys(ctx, rawName, kindFilter)
	seen := make(map[string]bool, len(candidates))
	var out []string
	for _, candKey := range candidates {
		if seen[candKey] {
			continue
		}
		if _, _, ok := cache.GetLatestCached(candKey, platform); ok {
			seen[candKey] = true
			out = append(out, candKey)
		}
	}
	return out
}

// ResolveStandalonePlugins converts standalone plugin references into flat
// PluginDependency entries using smart kind detection when kind is empty.
func ResolveStandalonePlugins(ctx context.Context, names []string, kind, version string) ([]solution.PluginDependency, error) {
	plans, err := PlanStandalonePlugins(ctx, names, kind, version)
	if err != nil {
		return nil, err
	}
	deps := make([]solution.PluginDependency, 0, len(plans))
	for _, p := range plans {
		deps = append(deps, p.DryRunDependencies()...)
	}
	return deps, nil
}

// PlanStandalonePlugins resolves standalone plugin references (such as "entra",
// "github", or "exec@0.5.0") into StandaloneInstallPlan entries, auto-detecting
// provider vs auth-handler kinds when kind is empty.
func PlanStandalonePlugins(ctx context.Context, names []string, kind, version string) ([]StandaloneInstallPlan, error) {
	ctx = ensureDefaultOfficialRegistriesForLifecycle(ctx)
	if kind != "" && !solution.PluginKind(kind).IsValid() {
		err := fmt.Errorf("invalid plugin kind %q (valid: provider, auth-handler)", kind)
		return nil, exitcode.WithCode(err, exitcode.InvalidInput)
	}

	provReg := activeOfficialProvidersForLifecycle(ctx)
	plans := make([]StandaloneInstallPlan, 0, len(names))

	for _, rawArg := range names {
		if strings.HasSuffix(rawArg, "@") || strings.HasPrefix(rawArg, "@") {
			err := fmt.Errorf("invalid plugin reference %q: expected <name>[@<version>]", rawArg)
			return nil, exitcode.WithCode(err, exitcode.InvalidInput)
		}
		pluginName, pluginVersion := ParseNameVersion(rawArg)
		bareName, _ := PluginKindFromCacheKey(pluginName)
		if !IsValidPluginSegment(pluginName) || !IsValidPluginSegment(bareName) {
			err := fmt.Errorf("invalid plugin name %q: must be a single path segment", pluginName)
			return nil, exitcode.WithCode(err, exitcode.InvalidInput)
		}
		if version != "" {
			pluginVersion = version
		}
		if pluginVersion != "" && (pluginVersion == "." || pluginVersion == ".." || strings.ContainsAny(pluginVersion, `/\`)) {
			err := fmt.Errorf("invalid plugin version %q", pluginVersion)
			return nil, exitcode.WithCode(err, exitcode.InvalidInput)
		}

		if kind != "" {
			switch solution.PluginKind(kind) {
			case solution.PluginKindProvider:
				dep := buildProviderDependency(provReg, pluginName, pluginVersion)
				plans = append(plans, StandaloneInstallPlan{
					Dependency:   dep,
					Mode:         StandaloneInstallSingle,
					ProviderName: pluginName,
				})
			case solution.PluginKindAuthHandler:
				dep, _, err := handlerdep.Resolve(ctx, pluginName)
				if err != nil {
					wrapped := fmt.Errorf("cannot install auth handler %q: %w", pluginName, err)
					return nil, exitcode.WithCode(wrapped, StandaloneResolveExitCode(err))
				}
				if pluginVersion != "" {
					dep.Version = pluginVersion
				}
				plans = append(plans, StandaloneInstallPlan{
					Dependency:  dep,
					Mode:        StandaloneInstallSingle,
					HandlerName: pluginName,
				})
			}
			continue
		}

		knownProv := provReg != nil && provReg.Has(pluginName)
		knownAuth := handlerdep.IsKnown(ctx, pluginName)

		switch {
		case knownProv && knownAuth:
			if pluginVersion != "" {
				err := fmt.Errorf(
					"plugin %q exists as both a provider and an auth-handler; specify --kind provider or --kind auth-handler when installing a specific version",
					pluginName,
				)
				return nil, exitcode.WithCode(err, exitcode.InvalidInput)
			}
			provDep := buildProviderDependency(provReg, pluginName, "")
			authDep, _, err := handlerdep.Resolve(ctx, pluginName)
			if err != nil {
				wrapped := fmt.Errorf("cannot install auth handler %q: %w", pluginName, err)
				return nil, exitcode.WithCode(wrapped, StandaloneResolveExitCode(err))
			}
			plans = append(plans, StandaloneInstallPlan{
				Dependency:   provDep,
				Companion:    &authDep,
				Mode:         StandaloneInstallDualBoth,
				ProviderName: pluginName,
				HandlerName:  pluginName,
			})

		case knownProv:
			plans = append(plans, StandaloneInstallPlan{
				Dependency:   buildProviderDependency(provReg, pluginName, pluginVersion),
				Mode:         StandaloneInstallSingle,
				ProviderName: pluginName,
			})

		case knownAuth:
			authDep, _, err := handlerdep.Resolve(ctx, pluginName)
			if err != nil {
				wrapped := fmt.Errorf("cannot install auth handler %q: %w", pluginName, err)
				return nil, exitcode.WithCode(wrapped, StandaloneResolveExitCode(err))
			}
			if pluginVersion != "" {
				authDep.Version = pluginVersion
			}
			plans = append(plans, StandaloneInstallPlan{
				Dependency:  authDep,
				Mode:        StandaloneInstallSingle,
				HandlerName: pluginName,
			})

		default:
			provDep := buildProviderDependency(nil, pluginName, pluginVersion)
			authDep, _, authErr := handlerdep.Resolve(ctx, pluginName)
			if authErr == nil && pluginVersion != "" {
				authDep.Version = pluginVersion
			}
			plan := StandaloneInstallPlan{
				Dependency:   provDep,
				Mode:         StandaloneInstallUnknownFallback,
				ProviderName: pluginName,
				HandlerName:  pluginName,
			}
			if authErr != nil {
				plan.CompanionDisableErr = authErr
			} else {
				plan.Companion = &authDep
			}
			plans = append(plans, plan)
		}
	}

	return plans, nil
}

// PlanOfficialPlugins builds standalone install plans for all configured official
// external providers and auth handlers, filtered optionally by kind and version.
func PlanOfficialPlugins(ctx context.Context, kind, version string) ([]StandaloneInstallPlan, error) {
	ctx = ensureDefaultOfficialRegistriesForLifecycle(ctx)
	if kind != "" && !solution.PluginKind(kind).IsValid() {
		err := fmt.Errorf("invalid plugin kind %q (valid: provider, auth-handler)", kind)
		return nil, exitcode.WithCode(err, exitcode.InvalidInput)
	}
	if version != "" && (version == "." || version == ".." || strings.ContainsAny(version, `/\`)) {
		err := fmt.Errorf("invalid plugin version %q", version)
		return nil, exitcode.WithCode(err, exitcode.InvalidInput)
	}

	cfg := config.FromContext(ctx)
	provDisabled := cfg != nil && cfg.Settings.DisableOfficialProviders
	authDisabled := cfg != nil && cfg.Settings.DisableOfficialAuthHandlers

	switch solution.PluginKind(kind) {
	case solution.PluginKindProvider:
		if provDisabled {
			return nil, exitcode.WithCode(errors.New("official providers are disabled in configuration"), exitcode.ConfigError)
		}
	case solution.PluginKindAuthHandler:
		if authDisabled {
			return nil, exitcode.WithCode(errors.New("official auth handlers are disabled in configuration"), exitcode.ConfigError)
		}
	case "":
		if provDisabled && authDisabled {
			return nil, exitcode.WithCode(errors.New("official providers and official auth handlers are disabled in configuration"), exitcode.ConfigError)
		}
	}

	var plans []StandaloneInstallPlan
	if (kind == "" || kind == string(solution.PluginKindProvider)) && !provDisabled {
		if provReg := activeOfficialProvidersForLifecycle(ctx); provReg != nil {
			for _, name := range provReg.Names() {
				plans = append(plans, StandaloneInstallPlan{
					Dependency:   buildProviderDependency(provReg, name, version),
					Mode:         StandaloneInstallSingle,
					ProviderName: name,
				})
			}
		}
	}
	if (kind == "" || kind == string(solution.PluginKindAuthHandler)) && !authDisabled {
		if authReg := authofficial.RegistryFromContext(ctx); authReg != nil {
			for _, name := range authReg.Names() {
				dep, _, err := handlerdep.Resolve(ctx, name)
				if err != nil {
					wrapped := fmt.Errorf("cannot plan official auth handler %q: %w", name, err)
					return nil, exitcode.WithCode(wrapped, StandaloneResolveExitCode(err))
				}
				if version != "" {
					dep.Version = version
				}
				plans = append(plans, StandaloneInstallPlan{
					Dependency:  dep,
					Mode:        StandaloneInstallSingle,
					HandlerName: name,
				})
			}
		}
	}

	return plans, nil
}

func buildProviderDependency(provReg *official.Registry, name, version string) solution.PluginDependency {
	if provReg != nil {
		if p, ok := provReg.Get(name); ok {
			dep := p.ToPluginDependency()
			if version != "" {
				dep.Version = version
			}
			return dep
		}
	}
	return solution.PluginDependency{
		Name:    name,
		Kind:    solution.PluginKindProvider,
		Version: version,
	}
}

// InstallStandalonePlans executes standalone plugin installation plans across
// single-kind, dual-kind, and unknown-kind fallback modes. On error, any
// pinned FetchResult leases acquired earlier in the batch are released before
// returning.
func InstallStandalonePlans(ctx context.Context, plans []StandaloneInstallPlan, cfg StandaloneInstallConfig) ([]StandaloneFetchedPlugin, error) {
	if len(plans) == 0 {
		return nil, nil
	}
	if cfg.DefaultFetcher == nil {
		return nil, fmt.Errorf("default plugin fetcher is required")
	}
	provFetcher := cfg.ProviderFetcher
	if provFetcher == nil {
		provFetcher = cfg.DefaultFetcher
	}

	fetcherForKind := func(kind solution.PluginKind) *Fetcher {
		if kind == solution.PluginKindProvider {
			return provFetcher
		}
		return cfg.DefaultFetcher
	}

	notifyFetched := func(r FetchResult, provName, handlerName string) {
		if cfg.OnFetched != nil {
			cfg.OnFetched(r, provName, handlerName)
		}
	}

	var fetched []StandaloneFetchedPlugin
	recordFetched := func(r FetchResult, f *Fetcher, provName, handlerName string, preCached bool) {
		fetched = append(fetched, StandaloneFetchedPlugin{
			Result:       r,
			Fetcher:      f,
			ProviderName: provName,
			HandlerName:  handlerName,
			PreCached:    preCached,
		})
	}

	failAndRelease := func(err error) ([]StandaloneFetchedPlugin, error) {
		ReleaseStandaloneFetchedPlugins(fetched)
		return nil, err
	}

	for _, plan := range plans {
		switch plan.Mode {
		case StandaloneInstallSingle:
			if isBuiltinProviderDep(plan.Dependency) {
				continue
			}
			f := fetcherForKind(plan.Dependency.Kind)
			if cfg.IfMissing {
				cachedRes, ok, cacheErr := resolveIfMissingCached(ctx, f, plan.Dependency)
				if cacheErr != nil {
					return failAndRelease(cacheErr)
				}
				if ok {
					recordFetched(cachedRes, f, plan.ProviderName, plan.HandlerName, true)
					continue
				}
			}
			res, fetchErr := f.FetchPlugins(ctx, []solution.PluginDependency{plan.Dependency}, nil)
			if fetchErr != nil {
				ReleaseFetchResults(res)
				return failAndRelease(fetchErr)
			}
			for _, r := range res {
				notifyFetched(r, plan.ProviderName, plan.HandlerName)
				recordFetched(r, f, plan.ProviderName, plan.HandlerName, false)
			}

		case StandaloneInstallDualBoth:
			var (
				resProv       []FetchResult
				errProv       error
				provPreCached bool
			)
			if cfg.IfMissing {
				cachedProv, ok, cacheErr := resolveIfMissingCached(ctx, provFetcher, plan.Dependency)
				if cacheErr != nil {
					return failAndRelease(cacheErr)
				}
				if ok {
					resProv = []FetchResult{cachedProv}
					provPreCached = true
				}
			}
			if !provPreCached {
				resProv, errProv = provFetcher.FetchPlugins(ctx, []solution.PluginDependency{plan.Dependency}, nil)
				if errProv != nil {
					ReleaseFetchResults(resProv)
				} else {
					for _, r := range resProv {
						notifyFetched(r, plan.ProviderName, "")
					}
				}
			}

			var (
				resAuth       []FetchResult
				errAuth       error
				authPreCached bool
			)
			if plan.Companion != nil {
				if cfg.IfMissing {
					cachedAuth, ok, cacheErr := resolveIfMissingCached(ctx, cfg.DefaultFetcher, *plan.Companion)
					if cacheErr != nil {
						ReleaseFetchResults(resProv)
						return failAndRelease(cacheErr)
					}
					if ok {
						resAuth = []FetchResult{cachedAuth}
						authPreCached = true
					}
				}
				if !authPreCached {
					resAuth, errAuth = cfg.DefaultFetcher.FetchPlugins(ctx, []solution.PluginDependency{*plan.Companion}, nil)
					if errAuth != nil {
						ReleaseFetchResults(resAuth)
					} else {
						for _, r := range resAuth {
							notifyFetched(r, "", plan.HandlerName)
						}
					}
				}
			}

			appendProv := func() {
				for _, r := range resProv {
					recordFetched(r, provFetcher, plan.ProviderName, "", provPreCached)
				}
			}
			appendAuth := func() {
				for _, r := range resAuth {
					recordFetched(r, cfg.DefaultFetcher, "", plan.HandlerName, authPreCached)
				}
			}

			switch {
			case errProv == nil && errAuth == nil:
				appendProv()
				appendAuth()
			case errProv == nil && catalog.IsNotFound(errAuth):
				appendProv()
				if cfg.OnSkippedCompanion != nil {
					cfg.OnSkippedCompanion(plan.Dependency.DisplayName(), solution.PluginKindAuthHandler)
				}
			case errAuth == nil && catalog.IsNotFound(errProv):
				appendAuth()
				if cfg.OnSkippedCompanion != nil {
					cfg.OnSkippedCompanion(plan.Dependency.DisplayName(), solution.PluginKindProvider)
				}
			case errProv != nil && !catalog.IsNotFound(errProv):
				ReleaseFetchResults(resAuth)
				return failAndRelease(errProv)
			case errAuth != nil && !catalog.IsNotFound(errAuth):
				ReleaseFetchResults(resProv)
				return failAndRelease(errAuth)
			default:
				return failAndRelease(errors.Join(errProv, errAuth))
			}

		case StandaloneInstallUnknownFallback:
			if isBuiltinProviderDep(plan.Dependency) {
				continue
			}
			if cfg.IfMissing {
				cachedProv, okProv, cacheProvErr := resolveIfMissingCached(ctx, provFetcher, plan.Dependency)
				if cacheProvErr != nil {
					return failAndRelease(cacheProvErr)
				}
				if okProv {
					recordFetched(cachedProv, provFetcher, plan.ProviderName, "", true)
					continue
				}
				if plan.Companion != nil {
					cachedAuth, okAuth, cacheAuthErr := resolveIfMissingCached(ctx, cfg.DefaultFetcher, *plan.Companion)
					if cacheAuthErr != nil {
						return failAndRelease(cacheAuthErr)
					}
					if okAuth {
						recordFetched(cachedAuth, cfg.DefaultFetcher, "", plan.HandlerName, true)
						continue
					}
				}
			}
			resProv, errProv := provFetcher.FetchPlugins(ctx, []solution.PluginDependency{plan.Dependency}, nil)
			if errProv == nil {
				for _, r := range resProv {
					notifyFetched(r, plan.ProviderName, "")
					recordFetched(r, provFetcher, plan.ProviderName, "", false)
				}
				continue
			}
			ReleaseFetchResults(resProv)
			if !catalog.IsNotFound(errProv) {
				return failAndRelease(errProv)
			}
			if plan.CompanionDisableErr != nil {
				combined := fmt.Errorf(
					"plugin %q not found as provider in any catalog, and auth-handler resolution failed: %w",
					plan.Dependency.DisplayName(),
					plan.CompanionDisableErr,
				)
				return failAndRelease(exitcode.WithCode(combined, StandaloneResolveExitCode(plan.CompanionDisableErr)))
			}
			if plan.Companion == nil {
				return failAndRelease(errProv)
			}
			resAuth, errAuth := cfg.DefaultFetcher.FetchPlugins(ctx, []solution.PluginDependency{*plan.Companion}, nil)
			if errAuth == nil {
				for _, r := range resAuth {
					notifyFetched(r, "", plan.HandlerName)
					recordFetched(r, cfg.DefaultFetcher, "", plan.HandlerName, false)
				}
				continue
			}
			ReleaseFetchResults(resAuth)
			if !catalog.IsNotFound(errAuth) {
				return failAndRelease(errAuth)
			}
			return failAndRelease(errProv)
		}
	}

	return fetched, nil
}

func resolveIfMissingCached(ctx context.Context, f *Fetcher, dep solution.PluginDependency) (FetchResult, bool, error) {
	res, ok, err := f.ResolveCached(ctx, dep)
	if errors.Is(err, ErrSignatureUnverifiable) {
		return FetchResult{}, false, nil
	}
	return res, ok, err
}

func resolveIfMissingCachedWithLock(
	ctx context.Context,
	f *Fetcher,
	dep solution.PluginDependency,
	lp *bundler.LockPlugin,
) (FetchResult, bool, error) {
	res, ok, err := f.ResolveCachedWithLock(ctx, dep, lp)
	if errors.Is(err, ErrSignatureUnverifiable) {
		return FetchResult{}, false, nil
	}
	return res, ok, err
}

// SolutionInstallConfig configures solution-mode plugin installation.
type SolutionInstallConfig struct {
	Fetcher      *Fetcher
	Dependencies []solution.PluginDependency
	LockPlugins  []bundler.LockPlugin
	IfMissing    bool
	// OnFetched is invoked for each non-PreCached fetched result.
	OnFetched func(r FetchResult, localName string)
	// OnFetchError is invoked for each attempted dependency when FetchPlugins fails.
	OnFetchError func(dep solution.PluginDependency)
}

// InstallSolutionPlugins resolves and installs dependencies declared in a
// solution's bundle.plugins block, skipping built-in providers, enforcing
// solution.lock version/digest/staleness constraints, and consulting the local
// plugin cache first without network I/O when cfg.IfMissing is true.
func InstallSolutionPlugins(ctx context.Context, cfg SolutionInstallConfig) ([]StandaloneFetchedPlugin, error) {
	if cfg.Fetcher == nil {
		return nil, errors.New("plugin fetcher is required")
	}

	filtered := make([]solution.PluginDependency, 0, len(cfg.Dependencies))
	for _, dep := range cfg.Dependencies {
		if isBuiltinProviderDep(dep) {
			continue
		}
		filtered = append(filtered, dep)
	}
	if len(filtered) == 0 {
		return nil, nil
	}

	var matchedLocks []*bundler.LockPlugin
	if len(cfg.LockPlugins) > 0 {
		lf := &bundler.LockFile{Version: bundler.LockFileVersion, Plugins: cfg.LockPlugins}
		matchedLocks = make([]*bundler.LockPlugin, len(filtered))
		for i, dep := range filtered {
			if lp := lf.FindPluginByVersionConstraint(dep); lp != nil {
				matchedLocks[i] = lp
				if lp.Version != "" {
					filtered[i].Version = lp.Version
				}
			} else {
				// Preserve non-matching lock entries for the same artifact so
				// ResolveCachedWithLock / FetchPlugins fail closed with ErrLockStale.
				matchedLocks[i] = findLockPluginByDep(cfg.LockPlugins, dep)
			}
		}
	}

	if cfg.IfMissing {
		slots := make([]StandaloneFetchedPlugin, len(filtered))
		var missingDeps []solution.PluginDependency
		var missingIdx []int
		for i, dep := range filtered {
			var lp *bundler.LockPlugin
			if i < len(matchedLocks) {
				lp = matchedLocks[i]
			}
			cachedRes, ok, cacheErr := resolveIfMissingCachedWithLock(ctx, cfg.Fetcher, dep, lp)
			if cacheErr != nil {
				ReleaseStandaloneFetchedPlugins(slots[:i])
				return nil, cacheErr
			}
			if ok {
				localName := dep.LocalName()
				slots[i] = StandaloneFetchedPlugin{
					Result:       cachedRes,
					Fetcher:      cfg.Fetcher,
					ProviderName: localName,
					HandlerName:  localName,
					PreCached:    true,
				}
				continue
			}
			missingDeps = append(missingDeps, dep)
			missingIdx = append(missingIdx, i)
		}
		if len(missingDeps) > 0 {
			results, fetchErr := cfg.Fetcher.FetchPlugins(ctx, missingDeps, cfg.LockPlugins)
			if fetchErr != nil {
				if cfg.OnFetchError != nil {
					for _, dep := range missingDeps {
						cfg.OnFetchError(dep)
					}
				}
				ReleaseFetchResults(results)
				ReleaseStandaloneFetchedPlugins(slots)
				return nil, fetchErr
			}
			for j, r := range results {
				origIdx := missingIdx[j]
				localName := filtered[origIdx].LocalName()
				if cfg.OnFetched != nil {
					cfg.OnFetched(r, localName)
				}
				slots[origIdx] = StandaloneFetchedPlugin{
					Result:       r,
					Fetcher:      cfg.Fetcher,
					ProviderName: localName,
					HandlerName:  localName,
				}
			}
		}
		return slots, nil
	}

	results, fetchErr := cfg.Fetcher.FetchPlugins(ctx, filtered, cfg.LockPlugins)
	if fetchErr != nil {
		if cfg.OnFetchError != nil {
			for _, dep := range filtered {
				cfg.OnFetchError(dep)
			}
		}
		ReleaseFetchResults(results)
		return nil, fetchErr
	}
	slots := make([]StandaloneFetchedPlugin, 0, len(results))
	for i, r := range results {
		var localName string
		if i < len(filtered) {
			localName = filtered[i].LocalName()
		}
		if cfg.OnFetched != nil {
			cfg.OnFetched(r, localName)
		}
		slots = append(slots, StandaloneFetchedPlugin{
			Result:       r,
			Fetcher:      cfg.Fetcher,
			ProviderName: localName,
			HandlerName:  localName,
		})
	}
	return slots, nil
}

// CheckAuthHandlerUpdatePolicy verifies that updating or fetching the given
// auth-handler artifact or configured handler name is permitted under the
// active official and third-party auth-handler settings in ctx.
func CheckAuthHandlerUpdatePolicy(ctx context.Context, artifactOrHandlerName string) error {
	ctx = ensureDefaultOfficialRegistriesForLifecycle(ctx)
	target := artifactOrHandlerName
	if cfg := config.FromContext(ctx); cfg != nil {
		if _, ok := cfg.Auth.Handlers[target]; !ok {
			for hName, hc := range cfg.Auth.Handlers {
				if hc.Plugin != nil && hc.Plugin.Ref == artifactOrHandlerName {
					target = hName
					break
				}
			}
		}
	}
	_, _, err := handlerdep.Resolve(ctx, target)
	return err
}

// RemotePolicyFetchers holds policy-aware remote catalog fetchers constructed
// for plugin update planning and execution.
type RemotePolicyFetchers struct {
	// CatalogFetcher enforces provider and auth-handler enablement policies across
	// DefaultRemote and ProviderRemote. Nil when no remote catalogs or policies apply.
	CatalogFetcher CatalogFetcher
	// DefaultRemote is the remote plugin fetcher built with the full catalog config.
	DefaultRemote *catalog.PluginFetcher
	// ProviderRemote is the remote plugin fetcher built with the official catalog
	// disabled when settings.disableOfficialProviders is true.
	ProviderRemote *catalog.PluginFetcher
}

// BuildRemotePolicyCatalogFetchers constructs remote catalog fetchers honoring
// provider and auth-handler enablement policies from cfg. Any supplied chainOpts
// are forwarded to catalog.BuildRemotePluginFetcher after WithChainContext(ctx).
func BuildRemotePolicyCatalogFetchers(
	ctx context.Context,
	cfg *config.Config,
	authRegistry *auth.Registry,
	lgr logr.Logger,
	chainOpts ...catalog.ChainCatalogOption,
) RemotePolicyFetchers {
	if lgr.GetSink() == nil {
		lgr = logr.Discard()
	}

	opts := make([]catalog.ChainCatalogOption, 0, len(chainOpts)+1)
	opts = append(opts, catalog.WithChainContext(ctx))
	opts = append(opts, chainOpts...)

	excludeOfficialProv := cfg != nil && cfg.Settings.DisableOfficialProviders

	remoteFetcher, err := catalog.BuildRemotePluginFetcher(cfg, authRegistry, lgr, opts...)
	if err != nil {
		lgr.V(1).Info("remote catalogs not available, proceeding without catalog", "error", err)
	}

	var provRemoteFetcher *catalog.PluginFetcher
	if excludeOfficialProv {
		cfgNoOfficial := *cfg
		cfgNoOfficial.Settings.DisableOfficialCatalog = true
		if pf, pfErr := catalog.BuildRemotePluginFetcher(&cfgNoOfficial, authRegistry, lgr, opts...); pfErr == nil && pf != nil {
			provRemoteFetcher = pf
		}
	}

	policyCtx := ctx
	if cfg != nil && config.FromContext(policyCtx) != cfg {
		policyCtx = config.WithConfig(policyCtx, cfg)
	}

	var catalogFetcher CatalogFetcher
	if remoteFetcher != nil || provRemoteFetcher != nil || excludeOfficialProv ||
		(cfg != nil && (cfg.Settings.DisableOfficialAuthHandlers || cfg.Settings.DisableThirdPartyAuthHandlers)) {
		catalogFetcher = NewPolicyCatalogFetcher(policyCtx, PolicyCatalogFetcherConfig{
			DefaultFetcher:           remoteFetcher,
			ProviderFetcher:          provRemoteFetcher,
			ExcludeOfficialProviders: excludeOfficialProv,
		})
	}

	return RemotePolicyFetchers{
		CatalogFetcher: catalogFetcher,
		DefaultRemote:  remoteFetcher,
		ProviderRemote: provRemoteFetcher,
	}
}

// PolicyCatalogFetcherConfig configures a PolicyCatalogFetcher.
type PolicyCatalogFetcherConfig struct {
	DefaultFetcher           CatalogFetcher
	ProviderFetcher          CatalogFetcher
	ExcludeOfficialProviders bool
}

// PolicyCatalogFetcher wraps CatalogFetcher instances to enforce per-kind
// provider and auth-handler enablement policies during plugin resolution and updates.
type PolicyCatalogFetcher struct {
	ctx            context.Context
	defaultFetcher CatalogFetcher
	provFetcher    CatalogFetcher
	excludeOffProv bool
}

var (
	_ CatalogFetcher = (*PolicyCatalogFetcher)(nil)
	_ catalogsLister = (*PolicyCatalogFetcher)(nil)
)

// NewPolicyCatalogFetcher creates a PolicyCatalogFetcher bound to ctx's policy
// configuration, normalizing typed-nil CatalogFetcher pointers to nil.
func NewPolicyCatalogFetcher(ctx context.Context, cfg PolicyCatalogFetcherConfig) *PolicyCatalogFetcher {
	return &PolicyCatalogFetcher{
		ctx:            ctx,
		defaultFetcher: normalizeCatalogFetcher(cfg.DefaultFetcher),
		provFetcher:    normalizeCatalogFetcher(cfg.ProviderFetcher),
		excludeOffProv: cfg.ExcludeOfficialProviders,
	}
}

func normalizeCatalogFetcher(cf CatalogFetcher) CatalogFetcher {
	if cf == nil {
		return nil
	}
	rv := reflect.ValueOf(cf)
	if rv.Kind() == reflect.Pointer && rv.IsNil() {
		return nil
	}
	return cf
}

func (p *PolicyCatalogFetcher) policyContext(callCtx context.Context) context.Context {
	if p.ctx != nil {
		return p.ctx
	}
	return callCtx
}

func (p *PolicyCatalogFetcher) selectFetcher(callCtx context.Context, name string, kind catalog.ArtifactKind) (CatalogFetcher, error) {
	if kind == catalog.ArtifactKindAuthHandler {
		if err := CheckAuthHandlerUpdatePolicy(p.policyContext(callCtx), name); err != nil {
			return nil, err
		}
		if p.defaultFetcher == nil {
			return nil, fmt.Errorf("no remote catalogs configured; cannot check for updates")
		}
		return p.defaultFetcher, nil
	}
	if p.excludeOffProv {
		if p.provFetcher == nil {
			return nil, fmt.Errorf("official providers are disabled in settings (disableOfficialProviders) and no custom remote catalogs are configured")
		}
		return p.provFetcher, nil
	}
	if p.defaultFetcher == nil {
		return nil, fmt.Errorf("no remote catalogs configured; cannot check for updates")
	}
	return p.defaultFetcher, nil
}

// ResolvePlugin resolves the latest matching artifact version while enforcing kind-specific policy gates.
func (p *PolicyCatalogFetcher) ResolvePlugin(ctx context.Context, name string, kind catalog.ArtifactKind, versionConstraint string, opts ...catalog.Option) (catalog.ArtifactInfo, error) {
	f, err := p.selectFetcher(ctx, name, kind)
	if err != nil {
		return catalog.ArtifactInfo{}, err
	}
	return f.ResolvePlugin(ctx, name, kind, versionConstraint, opts...)
}

// FetchPlugin fetches a plugin binary while enforcing kind-specific policy gates.
func (p *PolicyCatalogFetcher) FetchPlugin(ctx context.Context, name string, kind catalog.ArtifactKind, version, platform string, opts ...catalog.Option) ([]byte, catalog.ArtifactInfo, error) {
	f, err := p.selectFetcher(ctx, name, kind)
	if err != nil {
		return nil, catalog.ArtifactInfo{}, err
	}
	return f.FetchPlugin(ctx, name, kind, version, platform, opts...)
}

// ResolveContentDigest resolves a binary layer digest while enforcing kind-specific policy gates.
func (p *PolicyCatalogFetcher) ResolveContentDigest(ctx context.Context, name string, kind catalog.ArtifactKind, version, platform, mediaType string, opts ...catalog.Option) (catalog.ContentDigestInfo, error) {
	f, err := p.selectFetcher(ctx, name, kind)
	if err != nil {
		return catalog.ContentDigestInfo{}, err
	}
	return f.ResolveContentDigest(ctx, name, kind, version, platform, mediaType, opts...)
}

// Catalogs returns the underlying catalogs for catalog-index construction.
func (p *PolicyCatalogFetcher) Catalogs() []catalog.Catalog {
	if p == nil {
		return nil
	}
	active := p.defaultFetcher
	if p.excludeOffProv {
		active = p.provFetcher
	}
	if cl, ok := active.(catalogsLister); ok && cl != nil {
		return cl.Catalogs()
	}
	return nil
}

// ChainMode returns the underlying catalog fetcher's chain traversal mode.
func (p *PolicyCatalogFetcher) ChainMode() catalog.ChainMode {
	if p == nil {
		return catalog.ChainModeBestEffort
	}
	active := p.defaultFetcher
	if p.excludeOffProv {
		active = p.provFetcher
	}
	if cm, ok := active.(interface{ ChainMode() catalog.ChainMode }); ok && cm != nil {
		return cm.ChainMode()
	}
	return catalog.ChainModeBestEffort
}
