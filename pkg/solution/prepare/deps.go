package prepare

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/Masterminds/semver/v3"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/executionregistry"
	"github.com/oakwood-commons/scafctl/pkg/provider/official"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/bundler"
	"github.com/oakwood-commons/scafctl/pkg/solution/providerdeps"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
)

// ErrUndeclaredProvider is returned when a solution references a provider that
// is neither a builtin, an (implicitly resolved) official provider, nor
// declared in bundle.plugins. It is the same sentinel as
// providerdeps.ErrUndeclaredProvider.
var ErrUndeclaredProvider = providerdeps.ErrUndeclaredProvider

// ErrMissingLockFile is returned when a strict or constrained resolution needs
// a lock file but none was provided. It is a sentinel so callers (notably the
// API boundary) can match with errors.Is and classify it as a client error
// (400) rather than a server fault (500).
var ErrMissingLockFile = errors.New("missing lock file")

// RegistryAliasResolver maps a plugin's canonical OCI origin ("registry" or
// "registry/repository") to a configured catalog alias. It is the single lookup
// dependency-scoping needs from the catalog topology; *catalogindex.Index
// satisfies it and is nil-safe. An origin the resolver does not recognize names
// an unconfigured catalog and must be rejected rather than fetched.
type RegistryAliasResolver interface {
	AliasForRegistry(origin string) (string, bool)
}

// ResolvePluginFunc binds a short name + version constraint to a concrete
// catalog artifact. *plugin.Fetcher.ResolvePlugin has this exact shape, so you
// pass the method value directly: prepare.ResolveDeps(ctx, fetcher.ResolvePlugin, deps).
//
// Implementations must be safe for concurrent use: resolvePluginDependencies
// fans out and may invoke the function from multiple goroutines at once.
type ResolvePluginFunc func(ctx context.Context, kind catalog.ArtifactKind, name, version, catalog string) (catalog.ArtifactInfo, error)

// ResolvePluginsFunc resolves a batch of short-name dependencies in one call.
// It returns exactly one ArtifactInfo per input dep, in the same order; callers
// rely on that positional correspondence to scatter results back.
type ResolvePluginsFunc func(ctx context.Context, deps []solution.PluginDependency) ([]catalog.ArtifactInfo, error)

// resolveRegistryToCatalog maps a sourced plugin's raw registry origin
// (PluginSource.Registry) to a configured catalog alias. The resolver is
// authoritative: an origin it does not resolve (including a nil resolver) names
// an unconfigured registry and is rejected rather than fetched from an
// unintended catalog. This preserves the invariant that a plugin is only
// fetched from a catalog the user has explicitly configured.
func resolveRegistryToCatalog(registry string, resolver RegistryAliasResolver) (string, error) {
	if alias, ok := resolver.AliasForRegistry(registry); ok {
		// Normalize to lowercase so a catalog identity (dep.Catalog, the dedupe
		// and lock key) is uniform regardless of the alias's configured case.
		return strings.ToLower(alias), nil
	}
	return "", fmt.Errorf(
		"provider registry %q is not a configured catalog; add it to the catalogs "+
			"configuration or reference a configured registry", registry,
	)
}

// UndeclaredProviderError lists provider references that bundle.plugins does
// not cover. Use errors.Is(err, ErrUndeclaredProvider) to detect it and
// errors.As to access the offending names. It is the same type as
// providerdeps.UndeclaredProviderError.
type UndeclaredProviderError = providerdeps.UndeclaredProviderError

// ErrUnconfiguredCatalog is returned when a provider dependency names a registry
// origin that is not a configured catalog.
var ErrUnconfiguredCatalog = errors.New("unconfigured catalog")

// UnconfiguredCatalogError lists provider registry origins that are not
// configured catalogs. Use errors.Is(err, ErrUnconfiguredCatalog) to detect it
// and errors.As to access the offending registries.
type UnconfiguredCatalogError struct {
	Registries []string
}

var _ error = (*UnconfiguredCatalogError)(nil)

func (e *UnconfiguredCatalogError) Error() string {
	return fmt.Sprintf(
		"provider registries %v are not configured catalogs; add them to the catalogs "+
			"configuration or reference a configured registry",
		e.Registries,
	)
}

func (e *UnconfiguredCatalogError) Is(target error) bool {
	return target == ErrUnconfiguredCatalog
}

type providerDependency struct {
	reference string
	solution.PluginDependency
}

// effectiveProviderDependencies classifies the solution's provider references
// with providerdeps.Effective -- host-provided names need nothing, official short names
// bind to the official catalog (implicitly when undeclared), declared
// non-official short names stay catalogless and resolve through the catalog
// chain, and any other reference is rejected -- and returns the external
// dependencies the solution references, in reference order. Declared entries
// the solution never references are dropped: a run fetches only what it
// executes. strategy.official decides which names are official and whether
// the official catalog is available.
func effectiveProviderDependencies(sol *solution.Solution, strategy executionRegistryStrategy) ([]providerDependency, error) {
	if sol == nil {
		return nil, nil
	}
	deps, err := providerdeps.Effective(sol,
		providerdeps.WithHostProvided(strategy.isHostProvided),
		providerdeps.WithOfficial(strategy.official),
		providerdeps.WithStrict(strategy.strict),
	)
	if err != nil {
		return nil, err
	}
	byName := make(map[string]solution.PluginDependency, len(deps))
	for _, dep := range deps {
		byName[dep.LocalName()] = dep.PluginDependency
	}
	var result []providerDependency
	for _, name := range sol.ReferencedProviderNames() {
		if dep, ok := byName[name]; ok {
			result = append(result, providerDependency{reference: name, PluginDependency: dep})
		}
	}
	return result, nil
}

// isOfficialShortName reports whether dep is a short-name dependency bound to
// the official catalog by providerdeps.Effective.
func isOfficialShortName(dep solution.PluginDependency) bool {
	return dep.Source == nil && strings.EqualFold(dep.Catalog, official.CatalogName)
}

// resolveRemoteRegistry resolves the registry origins of sourced provider dependencies to configured catalog aliases. It returns an error if any registry is not a configured catalog.
func resolveRemoteRegistry(deps []providerDependency, resolver RegistryAliasResolver) ([]providerDependency, error) {
	var unconfiguredRegistries []string
	for i, dep := range deps {
		if dep.HasRegistry() {
			catalogAlias, err := resolveRegistryToCatalog(dep.Registry(), resolver)
			if err != nil {
				unconfiguredRegistries = append(unconfiguredRegistries, dep.Registry())
				continue
			}
			deps[i].Catalog = catalogAlias
		}
	}
	if len(unconfiguredRegistries) > 0 {
		return deps, &UnconfiguredCatalogError{Registries: unconfiguredRegistries}
	}
	return deps, nil
}

// resolveBuiltCatalog binds source.built provider dependencies to the local
// catalog. A built plugin only exists in the local catalog (a local build
// published it there), and the local catalog's alias is reserved and pinned
// first in the runtime chain by catalog.BuildCatalogChain, so no topology lookup
// is needed. Binding here means a built dep never reaches a catalog binder
// catalogless (where it would be resolved across the whole chain). A source that
// also names a registry is rejected: the two origins are mutually exclusive.
func resolveBuiltCatalog(deps []providerDependency) ([]providerDependency, error) {
	for i, dep := range deps {
		if !dep.HasBuilt() {
			continue
		}
		if err := dep.ValidateSource(); err != nil {
			return nil, err
		}
		deps[i].Catalog = catalog.LocalCatalogName
	}
	return deps, nil
}

// lockEntryCatalog derives the catalog alias a lock entry resolved from. Built
// entries (see bundler.LockPlugin.IsBuilt) map to the local catalog; every
// other entry maps its rename-proof canonical origin through the resolver. The
// bool is false when the canonical names no configured catalog.
func lockEntryCatalog(lp *bundler.LockPlugin, resolver RegistryAliasResolver) (string, bool) {
	if lp.IsBuilt() {
		return catalog.LocalCatalogName, true
	}
	return resolver.AliasForRegistry(lp.ResolvedCanonical)
}

// bindingCatalog returns the catalog the solution itself binds dep to, or ""
// for a chain dep (a non-official short name without a source), whose catalog
// comes from the lock or the catalog chain. source.built binds the local
// catalog, source.registry its configured catalog, and an official short name
// the official catalog (set by providerdeps.Effective). An unconfigured
// registry falls back to dep.Catalog; the fetcher fails closed on it.
func bindingCatalog(dep solution.PluginDependency, resolver RegistryAliasResolver) string {
	switch {
	case dep.HasBuilt():
		return catalog.LocalCatalogName
	case dep.HasRegistry():
		if alias, ok := resolver.AliasForRegistry(dep.Registry()); ok {
			return strings.ToLower(alias)
		}
	}
	return dep.Catalog
}

// lockedCatalog returns the catalog a matched lock entry pins dep to, failing
// closed. A chain dep adopts the entry's catalog. A bound dep keeps its
// binding, so an entry resolved from another catalog (for example a local or
// user-catalog plugin named like an official provider) means the lock is out of
// sync with bundle.plugins. An entry from an unconfigured catalog is an error.
func lockedCatalog(dep solution.PluginDependency, lp *bundler.LockPlugin, resolver RegistryAliasResolver) (string, error) {
	label := depKindLabel(dep)
	cat, ok := lockEntryCatalog(lp, resolver)
	if !ok {
		return "", fmt.Errorf(
			"%s %q: lock entry resolved to registry %q, which is not a configured catalog",
			label, dep.ArtifactName(), lp.ResolvedCanonical,
		)
	}
	binding := bindingCatalog(dep, resolver)
	if binding == "" {
		return cat, nil
	}
	if !strings.EqualFold(binding, cat) {
		return "", fmt.Errorf(
			"%s %q: lock entry resolved from catalog %q, but bundle.plugins binds it to catalog %q; "+
				"the solution lock is out of sync with bundle.plugins",
			label, dep.ArtifactName(), cat, binding,
		)
	}
	return binding, nil
}

// resolveLockMode applies the lock mode to every dependency and returns the
// lock entries the fetcher may use. Best-effort mode ignores entries it cannot
// use (see resolveBestEffort); they are left out of the returned entries so the
// fetcher neither pins a dep to them nor binds it to their catalog. The
// returned entries are nil when lock is nil.
func resolveLockMode(ctx context.Context, deps []providerDependency, lock *bundler.LockFile, mode LockMode, resolver RegistryAliasResolver) ([]providerDependency, []bundler.LockPlugin, error) {
	var ignored []*bundler.LockPlugin
	for i, dep := range deps {
		resolved, skip, err := resolveByLockModeInternal(ctx, dep.PluginDependency, lock, mode, resolver)
		if err != nil {
			return nil, nil, err
		}
		if skip != nil {
			ignored = append(ignored, skip)
		}
		deps[i].PluginDependency = resolved
	}
	return deps, usableLockPlugins(lock, ignored), nil
}

// usableLockPlugins returns the entries of lock except the ignored ones. The
// ignored pointers alias lock.Plugins, so entries are matched by identity.
func usableLockPlugins(lock *bundler.LockFile, ignored []*bundler.LockPlugin) []bundler.LockPlugin {
	if lock == nil {
		return nil
	}
	if len(ignored) == 0 {
		return lock.Plugins
	}
	usable := make([]bundler.LockPlugin, 0, len(lock.Plugins))
	for i := range lock.Plugins {
		if !slices.Contains(ignored, &lock.Plugins[i]) {
			usable = append(usable, lock.Plugins[i])
		}
	}
	return usable
}

func depKindLabel(dep solution.PluginDependency) string {
	if dep.Kind == solution.PluginKindAuthHandler {
		return "auth handler"
	}
	return "provider"
}

// resolveByLockModeInternal applies the lock-mode resolution strategy to a
// single plugin dependency. It returns the resolved dep and, in best-effort
// mode, the lock entry it ignored (nil when none), which the caller must
// withhold from the fetcher.
func resolveByLockModeInternal(ctx context.Context, dep solution.PluginDependency, lock *bundler.LockFile, mode LockMode, resolver RegistryAliasResolver) (solution.PluginDependency, *bundler.LockPlugin, error) {
	switch mode.OrDefault() {
	case LockModeStrict:
		resolved, err := resolveStrict(dep, lock, resolver)
		return resolved, nil, err
	case LockModeConstrained:
		resolved, err := resolveConstrained(dep, lock, resolver)
		return resolved, nil, err
	case LockModeBestEffort:
		resolved, ignored := resolveBestEffort(ctx, dep, lock, resolver)
		return resolved, ignored, nil
	default:
		return solution.PluginDependency{}, nil, fmt.Errorf("%s %q: unknown lock mode %d", depKindLabel(dep), dep.ArtifactName(), mode)
	}
}

// findLockEntry is the shared preamble for strict and constrained modes. It
// validates that a lock file is present and finds the entry matching the
// dependency's name, kind, and version constraint. It does not resolve or
// require a catalog: the caller derives the catalog from the entry's
// ResolvedCanonical after this returns.
func findLockEntry(dep solution.PluginDependency, lock *bundler.LockFile, mode LockMode) (*bundler.LockPlugin, error) {
	label := depKindLabel(dep)
	if lock == nil {
		return nil, fmt.Errorf(
			"%s %q: %s mode requires a lock file but none was provided: %w",
			label, dep.ArtifactName(), mode, ErrMissingLockFile,
		)
	}
	lp := lock.FindPluginByVersionConstraint(dep)
	if lp == nil {
		return nil, fmt.Errorf(
			"%s %q: no lock entry matches constraint %q; "+
				"the solution lock is out of sync with bundle.plugins",
			label, dep.ArtifactName(), dep.Version,
		)
	}
	return lp, nil
}

func resolveStrict(dep solution.PluginDependency, lock *bundler.LockFile, resolver RegistryAliasResolver) (solution.PluginDependency, error) {
	label := depKindLabel(dep)
	lp, err := findLockEntry(dep, lock, LockModeStrict)
	if err != nil {
		return solution.PluginDependency{}, err
	}
	if lp.Version == "" {
		return solution.PluginDependency{}, fmt.Errorf(
			"%s %q: lock entry has no resolved version; "+
				"cannot pin in strict mode", label, dep.ArtifactName(),
		)
	}
	catalog, err := lockedCatalog(dep, lp, resolver)
	if err != nil {
		return solution.PluginDependency{}, err
	}
	dep.Catalog = catalog
	dep.Version = lp.Version
	return dep, nil
}

// resolveConstrained keeps the catalog the lock entry was resolved from (see
// lockedCatalog) and re-resolves the declared constraint within it. It does
// not pin the locked version, so the locked digest is not verified.
func resolveConstrained(dep solution.PluginDependency, lock *bundler.LockFile, resolver RegistryAliasResolver) (solution.PluginDependency, error) {
	label := depKindLabel(dep)
	lp, err := findLockEntry(dep, lock, LockModeConstrained)
	if err != nil {
		return solution.PluginDependency{}, err
	}
	version := lp.Constraint
	if version == "" {
		version = dep.Version
	}
	if version == "" {
		return solution.PluginDependency{}, fmt.Errorf(
			"%s %q: no version constraint in bundle.plugins or lock entry; "+
				"cannot resolve in constrained mode", label, dep.ArtifactName(),
		)
	}
	catalog, err := lockedCatalog(dep, lp, resolver)
	if err != nil {
		return solution.PluginDependency{}, err
	}
	dep.Version = version
	dep.Catalog = catalog
	return dep, nil
}

// resolveBestEffort uses the lock when it has a usable entry for dep and
// otherwise resolves dep from the solution alone. A usable entry pins dep to
// the locked version, so the fetcher verifies the locked digest, and binds a
// chain dep to the locked catalog. An entry it cannot use is ignored with a
// warning and returned, so the caller withholds it from the fetcher; dep then
// resolves from its binding or the catalog chain with its declared constraint.
// An entry is unusable when its constraint no longer matches bundle.plugins,
// it was resolved from a catalog that is not configured, it was resolved from
// a catalog other than a bound dep's binding, or its version does not satisfy
// the declared constraint.
func resolveBestEffort(ctx context.Context, dep solution.PluginDependency, lock *bundler.LockFile, resolver RegistryAliasResolver) (solution.PluginDependency, *bundler.LockPlugin) {
	if lock == nil {
		return dep, nil
	}
	lp := lock.FindPluginByVersionConstraint(dep)
	if lp == nil {
		// The fetcher looks entries up without the constraint, so an entry
		// recorded for another constraint must be withheld from it.
		stale := lock.FindPluginByDep(dep)
		if stale != nil {
			reason := fmt.Sprintf("lock constraint %q does not match %q in bundle.plugins", stale.Constraint, dep.Version)
			warnIgnoredLockEntry(ctx, dep, reason)
		}
		return dep, stale
	}
	cat, ok := lockEntryCatalog(lp, resolver)
	if !ok {
		warnIgnoredLockEntry(ctx, dep, fmt.Sprintf(
			"lock entry resolved from %q, which is not a configured catalog", lp.ResolvedCanonical,
		))
		return dep, lp
	}
	if binding := bindingCatalog(dep, resolver); binding != "" {
		if !strings.EqualFold(binding, cat) {
			warnIgnoredLockEntry(ctx, dep, fmt.Sprintf(
				"lock entry resolved from catalog %q, but bundle.plugins binds it to catalog %q", cat, binding,
			))
			return dep, lp
		}
		cat = binding
	}
	if !lockedVersionSatisfies(dep.Version, lp.Version) {
		warnIgnoredLockEntry(ctx, dep, fmt.Sprintf(
			"locked version %q does not satisfy %q in bundle.plugins", lp.Version, dep.Version,
		))
		return dep, lp
	}
	dep.Catalog = cat
	dep.Version = lp.Version
	return dep, nil
}

// lockedVersionSatisfies reports whether a locked version satisfies the
// declared constraint. An empty or "latest" constraint accepts any version; an
// empty or unparseable locked version satisfies nothing.
func lockedVersionSatisfies(constraint, version string) bool {
	if version == "" {
		return false
	}
	if constraint == "" || strings.EqualFold(constraint, "latest") {
		return true
	}
	ok, err := bundler.CheckVersionConstraint(constraint, version)
	return err == nil && ok
}

// warnIgnoredLockEntry reports a lock entry best-effort mode cannot use. The
// warning goes to stderr so structured stdout stays parseable, and to the
// logger for non-CLI callers that have no writer.
func warnIgnoredLockEntry(ctx context.Context, dep solution.PluginDependency, reason string) {
	if w := writer.FromContext(ctx); w != nil {
		w.WarnStderrf("ignoring out-of-date lock entry for %s %q (%s); resolving without it -- re-package the solution to refresh %s",
			depKindLabel(dep), dep.ArtifactName(), reason, bundler.DefaultLockFileName)
	}
	if lgr := logger.FromContext(ctx); lgr != nil {
		lgr.V(1).Info("ignoring out-of-date lock entry",
			"kind", depKindLabel(dep),
			"name", dep.ArtifactName(),
			"reason", reason)
	}
}

func dependencyMap(deps []solution.PluginDependency) map[string]solution.PluginDependency {
	resolution := make(map[string]solution.PluginDependency, len(deps))
	for _, dep := range deps {
		resolution[dep.LocalName()] = dep
	}
	return resolution
}

// resolveProviderDependencies resolves the external provider dependencies of a
// solution according to the given lock mode and lock file. It classifies the
// referenced providers (see effectiveProviderDependencies), binds sourced deps
// to their catalogs, and applies the lock mode resolution strategy. It returns
// the resolved dependencies and the lock entries the fetcher may use (see
// resolveLockMode), or an error if any issues are encountered.
func resolveProviderDependencies(ctx context.Context, sol *solution.Solution, mode LockMode, lock *bundler.LockFile, resolver RegistryAliasResolver, strategy executionRegistryStrategy) ([]providerDependency, []bundler.LockPlugin, error) {
	dependencies, err := effectiveProviderDependencies(sol, strategy)
	if err != nil {
		return nil, nil, err
	}
	dependencies, err = resolveRemoteRegistry(dependencies, resolver)
	if err != nil {
		return nil, nil, err
	}
	dependencies, err = resolveBuiltCatalog(dependencies)
	if err != nil {
		return nil, nil, err
	}
	dependencies, lockPlugins, err := resolveLockMode(ctx, dependencies, lock, mode, resolver)
	if err != nil {
		return nil, nil, err
	}
	// Bind each catalogless dep to a concrete catalog per the injected strategy
	// (noop for the fetch path, registry resolution for the pool path). Only
	// best-effort chain deps without a usable lock entry reach here still
	// catalogless: official short names were bound to the official catalog by
	// effectiveProviderDependencies, registry and built deps above, and the lock
	// mode bound every chain dep it resolved from the lock.
	dependencies, err = strategy.bindCatalogs(ctx, dependencies)
	if err != nil {
		return nil, nil, err
	}

	return dependencies, lockPlugins, nil
}

// catalogBinder ensures each external provider dependency is bound to a
// concrete catalog before the pipeline hands off to the ProviderBinder. Each
// implementation is total: it defines and satisfies its own postcondition, so
// downstream stages trust the result without re-checking. The fetch path
// injects noopCatalogBinder; the pool path injects registryCatalogBinder.
type catalogBinder func(ctx context.Context, deps []providerDependency) ([]providerDependency, error)

// noopCatalogBinder is the fetch-path strategy: it deliberately leaves
// short-name deps catalogless. The fetch path learns each dep's catalog from
// fetch results (backfill), so no pre-resolution is wanted here.
// Postcondition: deps are returned unchanged.
func noopCatalogBinder(_ context.Context, deps []providerDependency) ([]providerDependency, error) {
	return deps, nil
}

// poisonPluginResolver is the default plugin resolver injected when a caller
// supplies none. A resolver is only genuinely needed when a catalogless
// best-effort dep reaches registryCatalogBinder (the "need the upstream
// catalog" case); callers whose deps are all builtin or fully qualified never
// invoke it. Deferring the failure to the point of use lets those callers
// succeed while still failing loudly, with errNilPluginResolver, exactly when
// upstream catalog resolution is actually required.
func poisonPluginResolver(_ context.Context, _ []solution.PluginDependency) ([]catalog.ArtifactInfo, error) {
	return nil, errNilPluginResolver
}

// registryCatalogBinder is the pool-path strategy: it resolves every catalogless
// dep to a concrete catalog via the registry batch resolver and guarantees a
// non-empty catalog on every dep, erroring if the resolver leaves one unbound.
// It also pins official short-name deps that carry a constraint (or "latest")
// to a concrete version within the official catalog, so the pool acquires the
// same version for every request.
// Postcondition: no catalogless deps remain.
func registryCatalogBinder(resolve ResolvePluginsFunc) catalogBinder {
	return func(ctx context.Context, deps []providerDependency) ([]providerDependency, error) {
		depsToResolve := make([]solution.PluginDependency, 0, len(deps))
		originalIndices := make([]int, 0, len(deps))
		for i, dep := range deps {
			if needsRegistryResolution(dep.PluginDependency) {
				depsToResolve = append(depsToResolve, dep.PluginDependency)
				originalIndices = append(originalIndices, i)
			}
		}
		if len(depsToResolve) == 0 {
			return deps, nil
		}

		artifacts, err := resolve(ctx, depsToResolve)
		if err != nil {
			return nil, fmt.Errorf("resolving plugin dependencies: %w", err)
		}
		if len(artifacts) != len(depsToResolve) {
			return nil, fmt.Errorf(
				"resolver returned %d artifacts for %d dependencies",
				len(artifacts), len(depsToResolve),
			)
		}

		for i, artifact := range artifacts {
			originalIndex := originalIndices[i]
			if artifact.Catalog == "" {
				return nil, fmt.Errorf(
					"resolver returned no catalog for provider %q",
					deps[originalIndex].ArtifactName(),
				)
			}
			deps[originalIndex].Catalog = artifact.Catalog
			if ref := artifact.Reference; ref.Version != nil {
				deps[originalIndex].Version = ref.Version.String()
			}
		}

		return deps, nil
	}
}

// needsRegistryResolution reports whether the pool path must resolve dep
// through the registry before acquiring it:
//   - a catalogless dep needs a catalog bound;
//   - an official short name declared with a constraint or "latest" needs a
//     concrete version pinned, so every request acquires the same version.
func needsRegistryResolution(dep solution.PluginDependency) bool {
	switch {
	case dep.CatalogName() == "":
		return true
	case isOfficialShortName(dep):
		return !isExactVersion(dep.Version)
	default:
		return false
	}
}

// isExactVersion reports whether v is a concrete semantic version rather than
// a constraint or "latest".
func isExactVersion(v string) bool {
	_, err := semver.StrictNewVersion(strings.TrimPrefix(v, "v"))
	return err == nil
}

// ProviderBinder makes deps available in a composite registry. lockPlugins
// are the lock entries the lock mode left usable for the fetch (see
// resolveLockMode); binders that do not fetch ignore them. On success the
// returned Acquisition is non-nil: its Deps are index-aligned with deps (with
// any version the binder resolved pinned) and are what execution routes on, and
// its Release frees whatever the binder acquired or started.
type ProviderBinder func(ctx context.Context, deps []solution.PluginDependency, lockPlugins []bundler.LockPlugin) (*provider.CompositeRegistry, *plugin.Acquisition, error)

// API: pool-managed, base is the pre-existing shared composite.
func PoolBinder(composite *provider.CompositeRegistry, acquire EnsureAndAcquireFunc) ProviderBinder {
	return func(ctx context.Context, deps []solution.PluginDependency, _ []bundler.LockPlugin) (*provider.CompositeRegistry, *plugin.Acquisition, error) {
		if len(deps) == 0 {
			return composite, plugin.NewAcquisition(deps, nil), nil
		}
		// There are external plugins to pin, so an acquire function is
		// genuinely required here. A nil acquire is only valid when there is
		// nothing to pin (the early pass-through above).
		if acquire == nil {
			return nil, nil, errNilAcquire
		}
		acq, err := acquire(ctx, deps)
		if err != nil {
			return nil, nil, fmt.Errorf("acquiring plugins: %w", err)
		}
		if err := plugin.CheckAcquisition(acq, len(deps)); err != nil {
			acq.Release()
			return nil, nil, fmt.Errorf("acquiring plugins: %w", err)
		}
		return composite, acq, nil
	}
}

// CLI: build a fresh composite, fetch + register, cleanup kills the clients.
// The CLI composite holds one version per plugin, so deps are not re-pinned.
func FetchBinder(composite *provider.CompositeRegistry, cfg *prepareConfig) ProviderBinder {
	return func(ctx context.Context, deps []solution.PluginDependency, lockPlugins []bundler.LockPlugin) (*provider.CompositeRegistry, *plugin.Acquisition, error) {
		if len(deps) == 0 {
			return composite, plugin.NewAcquisition(deps, nil), nil
		}
		// A fetcher is only required once there are external deps to fetch;
		// builtin-only and pure-CEL solutions reach the early return above.
		if cfg.pluginFetcher == nil {
			if cfg.pluginFetcherErr != nil {
				return nil, nil, fmt.Errorf("%w: %w", errNilPluginFetcher, cfg.pluginFetcherErr)
			}
			return nil, nil, errNilPluginFetcher
		}
		fetchResults, vClients, err := fetchAndRegisterIntoComposite(ctx, composite, deps, lockPlugins, cfg)
		if err != nil {
			return composite, nil, err
		}
		if lgr := logger.FromContext(ctx); lgr != nil {
			for _, r := range fetchResults {
				src := "catalog"
				if r.FromCache {
					src = "cache"
				}
				lgr.V(1).Info("plugin loaded", "name", r.Name, "version", r.Version, "source", src)
			}
		}
		return composite, plugin.NewAcquisition(deps, func() {
			for _, c := range vClients {
				c.Kill()
			}
		}), nil
	}
}

// executionRegistryStrategy bundles the per-path strategy functions the
// execution-registry pipeline is parameterized over: how to recognize
// host-provided providers, which providers are official, how to bind catalogs,
// and how to bind providers. The two wrappers are the only place these differ.
type executionRegistryStrategy struct {
	// isHostProvided reports names the host process already provides
	// (builtins and embedder-registered providers); they are never fetched.
	isHostProvided func(string) bool
	bindCatalogs   catalogBinder
	binder         ProviderBinder
	// official decides which short names resolve from the official catalog
	// and whether that catalog is available. The zero value is the default
	// official list with no settings applied.
	official official.View
	// strict requires official providers to be declared in bundle.plugins.
	strict bool
}

func buildExecutionRegistry(
	ctx context.Context,
	sol *solution.Solution,
	mode LockMode,
	lock *bundler.LockFile,
	resolver RegistryAliasResolver,
	strategy executionRegistryStrategy,
) (*executionregistry.ExecutionRegistry[solution.PluginDependency], func(), error) {
	providerDependencies, lockPlugins, err := resolveProviderDependencies(ctx, sol, mode, lock, resolver, strategy)
	if err != nil {
		return nil, nil, err
	}

	deps := make([]solution.PluginDependency, len(providerDependencies))
	for i, pd := range providerDependencies {
		deps[i] = pd.PluginDependency
	}

	composite, acq, err := strategy.binder(ctx, deps, lockPlugins)
	if err != nil {
		return nil, nil, err
	}
	// Route on the binder's deps, not the declared ones: they carry any
	// version the binder resolved (e.g. "latest" pinned to the exact version
	// the pool acquired), so execution never re-resolves to a version this
	// request holds no reference on.
	resolution := dependencyMap(acq.Deps)
	execRegistry := executionregistry.NewExecutionRegistry(composite, resolution)
	return execRegistry, acq.Release, nil
}
