// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package bundler

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"

	"github.com/Masterminds/semver/v3"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/catalog/catalogindex"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/official"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/providerdeps"
)

// Change status values recorded on UpdateEntry and PluginUpdateEntry.
const (
	UpdateStatusAdded     = "added"
	UpdateStatusUpdated   = "updated"
	UpdateStatusUnchanged = "unchanged"
	UpdateStatusPruned    = "pruned"
)

// Domain sentinel errors returned by vendor update helpers.
var (
	ErrInvalidUpdateTarget = errors.New("invalid update target")
	ErrSolutionRead        = errors.New("failed to read solution file")
)

// UpdateEntry tracks the change state of a single sub-solution dependency.
type UpdateEntry struct {
	Alias         string `json:"alias" yaml:"alias" doc:"Sub-solution alias (lock key)" maxLength:"255" example:"deploy-to-k8s"`
	Name          string `json:"name,omitempty" yaml:"name,omitempty" doc:"Catalog artifact name" maxLength:"255" example:"deploy-to-k8s"`
	Constraint    string `json:"constraint,omitempty" yaml:"constraint,omitempty" doc:"Requested version constraint as declared" maxLength:"100" example:"^2.0.0"`
	Status        string `json:"status,omitempty" yaml:"status,omitempty" doc:"Change status (added, updated, unchanged, pruned)" maxLength:"20" example:"updated"`
	LockedVersion string `json:"lockedVersion" yaml:"lockedVersion" doc:"Version from the existing lock file" maxLength:"50" example:"2.0.0"`
	LockedDigest  string `json:"lockedDigest" yaml:"lockedDigest" doc:"Digest from the existing lock file" maxLength:"128" example:"sha256:abc123..."`
	LatestVersion string `json:"latestVersion" yaml:"latestVersion" doc:"Latest resolved version from catalog" maxLength:"50" example:"2.1.0"`
	LatestDigest  string `json:"latestDigest" yaml:"latestDigest" doc:"Digest of the latest content" maxLength:"128" example:"sha256:def456..."`
	NeedsUpdate   bool   `json:"needsUpdate" yaml:"needsUpdate" doc:"Whether this entry changed relative to the existing lock"`
}

// PluginUpdateEntry tracks the change state of a single plugin dependency.
type PluginUpdateEntry struct {
	Name          string `json:"name" yaml:"name" doc:"Plugin artifact name" maxLength:"100" example:"exec"`
	Alias         string `json:"alias,omitempty" yaml:"alias,omitempty" doc:"Solution-local plugin alias when aliased" maxLength:"100" example:"custom-exec"`
	Kind          string `json:"kind" yaml:"kind" doc:"Plugin kind" maxLength:"50" example:"provider"`
	Constraint    string `json:"constraint,omitempty" yaml:"constraint,omitempty" doc:"Requested version constraint" maxLength:"50" example:"^1.5.0"`
	Status        string `json:"status,omitempty" yaml:"status,omitempty" doc:"Change status (added, updated, unchanged, pruned)" maxLength:"20" example:"updated"`
	LockedVersion string `json:"lockedVersion,omitempty" yaml:"lockedVersion,omitempty" doc:"Version from the existing lock file" maxLength:"50" example:"1.5.0"`
	LockedDigest  string `json:"lockedDigest,omitempty" yaml:"lockedDigest,omitempty" doc:"Primary digest from the existing lock file" maxLength:"128" example:"sha256:abc123..."`
	LatestVersion string `json:"latestVersion" yaml:"latestVersion" doc:"Latest resolved version from catalog" maxLength:"50" example:"1.5.2"`
	LatestDigest  string `json:"latestDigest" yaml:"latestDigest" doc:"Primary digest of the latest resolved plugin" maxLength:"128" example:"sha256:def456..."`
	ResolvedFrom  string `json:"resolvedFrom,omitempty" yaml:"resolvedFrom,omitempty" doc:"Catalog alias that served the latest version" maxLength:"255" example:"official"`
	NeedsUpdate   bool   `json:"needsUpdate" yaml:"needsUpdate" doc:"Whether this plugin entry changed relative to the existing lock"`
}

// DisplayName returns "alias (name)" when the plugin is aliased, or Name otherwise.
func (e PluginUpdateEntry) DisplayName() string {
	if e.Alias != "" && e.Alias != e.Name {
		return fmt.Sprintf("%s (%s)", e.Alias, e.Name)
	}
	return e.Name
}

// VendorUpdateRunOptions configures UpdateVendoredDependencies.
type VendorUpdateRunOptions struct {
	BundleRoot, LockPath string
	Dependencies         []string
	DryRun, LockOnly     bool
	// SolutionResolver resolves bundle.solutions catalog entries.
	SolutionResolver SolutionResolver
	PluginOptions    *VendorAllPluginsOptions
}

// VendorUpdateResult describes the outcome of a vendor update operation.
type VendorUpdateResult struct {
	Entries        []UpdateEntry       `json:"entries" yaml:"entries" doc:"Resolved sub-solution update entries" maxItems:"1000"`
	PluginEntries  []PluginUpdateEntry `json:"pluginEntries" yaml:"pluginEntries" doc:"Resolved plugin update entries" maxItems:"100"`
	UpdateCount    int                 `json:"updateCount" yaml:"updateCount" doc:"Number of entries changed" maximum:"1100" example:"3"`
	DryRun         bool                `json:"dryRun" yaml:"dryRun" doc:"Whether the operation ran in dry-run mode"`
	Messages       []string            `json:"messages,omitempty" yaml:"messages,omitempty" doc:"Informational messages" maxItems:"500"`
	PluginMessages []string            `json:"pluginMessages,omitempty" yaml:"pluginMessages,omitempty" doc:"Plugin status messages" maxItems:"100"`
}

// LoadComposedSolution reads, composes, applies defaults to, and validates solutionPath via os.Root.
func LoadComposedSolution(solutionPath string) (*solution.Solution, string, error) {
	cleanPath := filepath.Clean(solutionPath)
	bundleRoot, base := filepath.Dir(cleanPath), filepath.Base(cleanPath)
	root, err := os.OpenRoot(bundleRoot)
	if err != nil {
		return nil, "", fmt.Errorf("%w: %w", ErrSolutionRead, err)
	}
	defer root.Close()
	if info, sErr := root.Lstat(base); sErr != nil || !info.Mode().IsRegular() {
		if sErr == nil {
			sErr = fmt.Errorf("refusing non-regular solution file %s", base)
		}
		return nil, "", fmt.Errorf("%w: %w", ErrSolutionRead, sErr)
	}
	raw, err := root.ReadFile(base)
	if err != nil {
		return nil, "", fmt.Errorf("%w: %w", ErrSolutionRead, err)
	}
	var sol solution.Solution
	sol.SetPath(cleanPath)
	if err := sol.UnmarshalFromBytes(raw); err != nil {
		return nil, "", fmt.Errorf("failed to parse solution: %w", err)
	}
	composed := &sol
	if len(sol.Compose) > 0 {
		cleanBundle := filepath.Clean(bundleRoot)
		composed, err = Compose(&sol, bundleRoot, WithReadFileFunc(func(absTarget string) ([]byte, error) {
			rel, relErr := filepath.Rel(cleanBundle, filepath.Clean(absTarget))
			if relErr != nil || rel == "." || rel == ".." || strings.HasPrefix(filepath.ToSlash(rel), "../") || filepath.IsAbs(rel) {
				return nil, fmt.Errorf("compose path %q escapes bundle root", absTarget)
			}
			return root.ReadFile(rel)
		}))
		if err != nil {
			return nil, "", fmt.Errorf("composing solution: %w", err)
		}
	}
	composed.ApplyDefaults()
	if err := composed.Validate(); err != nil {
		return nil, "", fmt.Errorf("solution validation failed: %w", err)
	}
	if err := ValidatePlugins(composed); err != nil {
		return nil, "", fmt.Errorf("plugin validation failed: %w", err)
	}
	return composed, bundleRoot, nil
}

// UpdateVendoredDependencies re-resolves the targeted bundle.solutions
// aliases via VendorSolutions, updates targeted plugins via
// VendorAllPlugins, and commits changes atomically.
func UpdateVendoredDependencies(ctx context.Context, sol *solution.Solution, existingLock *LockFile, opts VendorUpdateRunOptions) (*VendorUpdateResult, error) {
	if sol == nil {
		return nil, fmt.Errorf("solution is nil")
	}
	if existingLock == nil {
		existingLock = &LockFile{Version: LockFileVersion}
	}
	var discOpts []DiscoverOption
	if opts.BundleRoot != "" {
		if ic, icErr := LoadScafctlIgnore(opts.BundleRoot); icErr == nil {
			discOpts = append(discOpts, WithIgnoreChecker(ic))
		}
	}
	plan, err := PlanSolutionDeps(sol, opts.BundleRoot, opts.BundleRoot,
		WithSolutionPlanBinaryName(settings.BinaryNameFromContext(ctx)))
	if err != nil {
		return nil, fmt.Errorf("invalid sub-solution dependencies:\n%w", err)
	}
	// Plugin updates must diff against the same effective, catalog-bound
	// dependency list packaging uses. Otherwise an implicit official provider
	// (present in the lock but absent from bundle.plugins) looks undeclared to
	// a full update and is pruned, breaking strict-lock execution. Only the
	// plugin-update path needs this; the raw list still drives filter matching
	// when plugins are not being resolved.
	pluginDeps := sol.Bundle.Plugins
	if opts.PluginOptions != nil {
		effective, effErr := effectivePluginDeps(ctx, sol)
		if effErr != nil {
			return nil, fmt.Errorf("classifying provider dependencies: %w", effErr)
		}
		pluginDeps = effective
	}
	sel, err := matchUpdateFilters(plan.aliases(), pluginDeps, existingLock, opts.Dependencies)
	if err != nil {
		return nil, err
	}

	var vendorRes *VendorResult
	newSolutions := maps.Clone(existingLock.Solutions)
	if len(opts.Dependencies) == 0 || len(sel.deps) > 0 {
		if vendorRes, err = updateDeclaredSolutions(ctx, plan, existingLock, opts, sel, discOpts); err != nil {
			return nil, err
		}
		newSolutions = vendorRes.Lock.Solutions
	}

	entries := diffLockSolutions(existingLock.Solutions, newSolutions)
	newPlugins := slices.Clone(existingLock.Plugins)
	pluginEntries := []PluginUpdateEntry{}
	var pluginMessages []string
	if opts.PluginOptions != nil {
		if newPlugins, pluginEntries, err = resolveAndDiffPlugins(ctx, pluginDeps, existingLock, sel, len(opts.Dependencies) == 0, *opts.PluginOptions); err != nil {
			return nil, err
		}
	} else if len(opts.Dependencies) == 0 {
		pluginMessages = CheckPluginUpdates(existingLock)
	}

	res := buildVendorUpdateResult(entries, pluginEntries, pluginMessages, opts.DryRun)
	if opts.DryRun || res.UpdateCount == 0 {
		return res, nil
	}
	if !opts.LockOnly && opts.BundleRoot != "" {
		if err := syncVendorDir(opts.BundleRoot, vendorRes, existingLock.Solutions, newSolutions); err != nil {
			return nil, err
		}
	}
	if opts.LockPath != "" {
		if err := WriteLockFile(opts.LockPath, &LockFile{Version: LockFileVersion, Solutions: newSolutions, Plugins: newPlugins}); err != nil {
			return nil, err
		}
	}
	return res, nil
}

// updateDeclaredSolutions re-resolves the selected bundle.solutions aliases
// (all when no filter is given) and replays the rest from the lock.
func updateDeclaredSolutions(ctx context.Context, plan *SolutionDepPlan, existingLock *LockFile, opts VendorUpdateRunOptions, sel filterTargets, discOpts []DiscoverOption) (*VendorResult, error) {
	update := UpdateAll
	if len(opts.Dependencies) > 0 {
		update = func(alias string) bool { return sel.deps[alias] }
	}
	var pathPlugins PathPluginResolver
	if opts.PluginOptions != nil {
		pluginOpts := *opts.PluginOptions
		if pluginOpts.Platform == "" {
			pluginOpts.Platform = runtime.GOOS + "/" + runtime.GOARCH
		}
		pathPlugins = NewPathPluginResolver(effectivePluginDeps, pluginOpts)
	}
	res, err := VendorSolutions(ctx, plan, SolutionVendorOptions{
		BundleRoot:      opts.BundleRoot,
		ExistingLock:    existingLock,
		Resolver:        opts.SolutionResolver,
		Update:          update,
		DiscoverOptions: discOpts,
		PathPlugins:     pathPlugins,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to vendor sub-solutions:\n%w", err)
	}
	return res, nil
}

// effectivePluginDeps returns the plugin dependencies a vendor update should
// diff against: the same list packaging pins (providerdeps.BundlePlugins) --
// declared bundle.plugins entries in order with declared official short names
// bound to the official catalog, auth handlers unchanged, then implicit
// official providers (referenced but not declared). Without the bindings a
// declared official short name would resolve through the catalog chain and a
// competing same-name artifact could replace its official pin; without the
// implicit entries a full update would prune their pins as undeclared.
func effectivePluginDeps(ctx context.Context, sol *solution.Solution) ([]solution.PluginDependency, error) {
	deps, err := classifyPluginDeps(ctx, sol)
	if err != nil {
		return nil, err
	}
	return providerdeps.BundlePlugins(sol, deps), nil
}

func classifyPluginDeps(ctx context.Context, sol *solution.Solution) ([]providerdeps.Dep, error) {
	return providerdeps.Effective(sol,
		providerdeps.WithHostProvided(provider.IsBuiltinProvider),
		providerdeps.WithOfficial(official.ViewFromContext(ctx)),
	)
}

// HasPluginDependencies reports whether a vendor update of sol should resolve
// plugins: the lock pins plugins (at the root or scoped to a source.path
// child), bundle.plugins declares any, or the solution references an official
// provider that packaging would pin implicitly. A classification error is not
// fatal here; UpdateVendoredDependencies reports it when plugin updates run.
func HasPluginDependencies(ctx context.Context, sol *solution.Solution, lock *LockFile) bool {
	if lock != nil && len(lock.Plugins) > 0 {
		return true
	}
	if lock != nil {
		for _, s := range lock.Solutions {
			if len(scopedPins(s.Lock)) > 0 {
				return true
			}
		}
	}
	if sol == nil {
		return false
	}
	if len(sol.Bundle.Plugins) > 0 {
		return true
	}
	deps, _ := classifyPluginDeps(ctx, sol)
	return len(deps) > 0
}

func formatChangeMsg(label, status, lockedVer, latestVer, unchangedSuffix string, dryRun bool) string {
	lv := cmp.Or(lockedVer, "(unlocked)")
	switch {
	case status == UpdateStatusPruned && dryRun:
		return fmt.Sprintf("%s: would prune (%s)", label, lv)
	case status == UpdateStatusPruned:
		return fmt.Sprintf("%s: pruned (%s)", label, lv)
	case status == UpdateStatusUnchanged:
		return fmt.Sprintf("%s: %s", label, unchangedSuffix)
	case dryRun:
		return fmt.Sprintf("%s: locked %s -> latest %s (would update)", label, lv, latestVer)
	default:
		return fmt.Sprintf("%s: updated %s -> %s", label, lv, latestVer)
	}
}

func buildVendorUpdateResult(entries []UpdateEntry, pluginEntries []PluginUpdateEntry, fallbackPluginMsgs []string, dryRun bool) *VendorUpdateResult {
	res := &VendorUpdateResult{Entries: entries, PluginEntries: pluginEntries, DryRun: dryRun, PluginMessages: fallbackPluginMsgs}
	for _, e := range entries {
		if e.NeedsUpdate {
			res.UpdateCount++
		}
		res.Messages = append(res.Messages, formatChangeMsg(e.Alias, e.Status, e.LockedVersion, e.LatestVersion, "up to date ("+e.LatestVersion+")", dryRun))
	}
	for _, pe := range pluginEntries {
		if pe.NeedsUpdate {
			res.UpdateCount++
		}
		res.PluginMessages = append(res.PluginMessages, formatChangeMsg(pe.DisplayName()+" ("+pe.Kind+")", pe.Status, pe.LockedVersion, pe.LatestVersion, pe.LatestVersion+" up to date", dryRun))
	}
	return res
}

type filterTargets struct {
	deps               map[string]bool
	plugins, lockPlugs map[int]bool
}

func matchUpdateFilters(aliases []string, plugins []solution.PluginDependency, lock *LockFile, filters []string) (filterTargets, error) {
	if len(filters) == 0 {
		return filterTargets{}, nil
	}
	sel := filterTargets{deps: make(map[string]bool), plugins: make(map[int]bool), lockPlugs: make(map[int]bool)}
	var unmatched []string
	for _, f := range filters {
		matched := false
		if slices.Contains(aliases, f) {
			sel.deps[f], matched = true, true
		} else if _, locked := lock.Solutions[f]; locked {
			return filterTargets{}, fmt.Errorf("%w: %q is not a direct sub-solution dependency of this solution; update the sub-solution that depends on it, or run a full update to prune it", ErrInvalidUpdateTarget, f)
		}
		for i, p := range plugins {
			kp := string(p.Kind) + "/"
			if p.LocalName() == f || p.ArtifactName() == f || kp+p.LocalName() == f || kp+p.ArtifactName() == f {
				sel.plugins[i], matched = true, true
			}
		}
		for li, lp := range lock.Plugins {
			if lp.Name == f || lp.Kind+"/"+lp.Name == f {
				sel.lockPlugs[li], matched = true, true
			}
		}
		if !matched && !slices.Contains(unmatched, f) {
			unmatched = append(unmatched, f)
		}
	}
	if len(unmatched) == 1 {
		return filterTargets{}, fmt.Errorf("%w: dependency %q not found in solution or lock file", ErrInvalidUpdateTarget, unmatched[0])
	}
	if len(unmatched) > 1 {
		return filterTargets{}, fmt.Errorf("%w: dependencies not found in solution or lock file: %s", ErrInvalidUpdateTarget, strings.Join(unmatched, ", "))
	}
	return sel, nil
}

func updateStatusFor(changed bool) string {
	if changed {
		return UpdateStatusUpdated
	}
	return UpdateStatusUnchanged
}

func diffLockSolutions(oldSolutions, newSolutions map[string]LockSolution) []UpdateEntry {
	entries := make([]UpdateEntry, 0, len(newSolutions))
	for _, alias := range slices.Sorted(maps.Keys(newSolutions)) {
		ns := newSolutions[alias]
		old, locked := oldSolutions[alias]
		if !locked {
			entries = append(entries, UpdateEntry{Alias: alias, Name: ns.Name, Constraint: ns.Constraint, Status: UpdateStatusAdded, LatestVersion: ns.Version, LatestDigest: ns.Digest, NeedsUpdate: true})
			continue
		}
		changed := !lockSolutionsEqual(old, ns)
		entries = append(entries, UpdateEntry{
			Alias: alias, Name: ns.Name, Constraint: ns.Constraint, Status: updateStatusFor(changed), NeedsUpdate: changed,
			LockedVersion: old.Version, LockedDigest: old.Digest,
			LatestVersion: ns.Version, LatestDigest: ns.Digest,
		})
	}
	for _, alias := range slices.Sorted(maps.Keys(oldSolutions)) {
		if _, kept := newSolutions[alias]; kept {
			continue
		}
		old := oldSolutions[alias]
		entries = append(entries, UpdateEntry{Alias: alias, Name: old.Name, Constraint: old.Constraint, Status: UpdateStatusPruned, LockedVersion: old.Version, LockedDigest: old.Digest, NeedsUpdate: true})
	}
	return entries
}

// lockSolutionsEqual reports whether two entries pin the same thing. The
// informational ResolvedFrom alias is not compared, and a published nested
// lock is compared by its digest; a path child's nested plugin pins have no
// digest and are compared directly.
func lockSolutionsEqual(a, b LockSolution) bool {
	srcEq := (a.Source == nil && b.Source == nil) || (a.Source != nil && b.Source != nil && *a.Source == *b.Source)
	return a.Name == b.Name && a.Constraint == b.Constraint && a.Version == b.Version && a.Digest == b.Digest &&
		a.ResolvedCanonical == b.ResolvedCanonical && a.VendoredAt == b.VendoredAt && lockDigest(a.Lock) == lockDigest(b.Lock) &&
		reflect.DeepEqual(scopedPins(a.Lock), scopedPins(b.Lock)) && srcEq
}

// scopedPins returns the plugin pins of a nested lock with no digest (a path
// child's), or nil.
func scopedPins(dl *DependencyLock) []LockPlugin {
	if dl == nil || dl.Digest != "" || len(dl.Plugins) == 0 {
		return nil
	}
	return dl.Plugins
}

// lockedPluginMatchesConstraint reports whether lockedVer still satisfies
// constraint; any locked version satisfies an empty or "latest" constraint.
// A prerelease lock is matched against prerelease ranges.
func lockedPluginMatchesConstraint(constraint, lockedVer string) bool {
	if c := strings.TrimSpace(constraint); c == "" || strings.EqualFold(c, "latest") {
		return lockedVer != ""
	}
	locked, err := semver.NewVersion(lockedVer)
	if err != nil {
		return false
	}
	c, err := parseVersionConstraint(constraint)
	if err != nil {
		return false
	}
	c.IncludePrerelease = catalog.IsPreRelease(locked)
	return c.Check(locked)
}

func resolveAndDiffPlugins(ctx context.Context, declared []solution.PluginDependency, existingLock *LockFile, sel filterTargets, updateAll bool, opts VendorAllPluginsOptions) ([]LockPlugin, []PluginUpdateEntry, error) {
	if opts.Platform == "" {
		opts.Platform = runtime.GOOS + "/" + runtime.GOARCH
	}
	resolved := make([]LockPlugin, 0, len(declared))
	entries := make([]PluginUpdateEntry, 0, len(declared))
	usedOld := make(map[int]bool, len(existingLock.Plugins))
	claimOld := func(p solution.PluginDependency) *LockPlugin {
		for exact := range 2 {
			for i := range existingLock.Plugins {
				single := &LockFile{Plugins: existingLock.Plugins[i : i+1]}
				if !usedOld[i] && ((exact == 0 && single.FindPluginByVersionConstraint(p) != nil) || (exact == 1 && single.FindPluginByDep(p) != nil)) {
					usedOld[i] = true
					return &existingLock.Plugins[i]
				}
			}
		}
		return nil
	}

	for i, p := range declared {
		locked := claimOld(p)
		var latest LockPlugin
		if !updateAll && !sel.plugins[i] && locked != nil && lockedPluginMatchesConstraint(p.Version, locked.Version) {
			latest = cloneLockPlugin(*locked)
			latest.Constraint = p.Version
		} else {
			vr, err := VendorAllPlugins(ctx, []solution.PluginDependency{p}, nil, opts)
			if err != nil {
				return nil, nil, err
			}
			latest = cloneLockPlugin(vr.ResolvedPlugins[0])
			if locked != nil && locked.Version == latest.Version && lockedDigestsMatch(locked, latest.Digests, latest.Digest) &&
				locked.IsBuilt() == latest.IsBuilt() && locked.ResolvedCanonical == latest.ResolvedCanonical &&
				(locked.ResolvedCanonical != "" || locked.ResolvedFrom == latest.ResolvedFrom) {
				latest.Digest = locked.Digest
				if locked.ResolvedCanonical != "" && locked.ResolvedFrom != "" {
					latest.ResolvedFrom = locked.ResolvedFrom
				}
				if opts.VerifySignature == nil && locked.Signature != nil && !latest.IsBuilt() && latest.ResolvedCanonical != "" {
					sig := *locked.Signature
					latest.Signature = &sig
				}
			}
		}
		resolved = append(resolved, latest)

		pe := PluginUpdateEntry{
			Name: latest.Name, Kind: latest.Kind, Constraint: latest.Constraint,
			LatestVersion: latest.Version, LatestDigest: latest.Digest, ResolvedFrom: latest.ResolvedFrom,
		}
		if p.IsAliased() {
			pe.Alias = p.LocalName()
		}
		if locked == nil {
			pe.Status, pe.NeedsUpdate = UpdateStatusAdded, true
		} else {
			pe.LockedVersion, pe.LockedDigest = locked.Version, locked.Digest
			pe.NeedsUpdate = !lockPluginsEqual(*locked, latest)
			pe.Status = updateStatusFor(pe.NeedsUpdate)
		}
		entries = append(entries, pe)
	}

	for i, lp := range existingLock.Plugins {
		switch {
		case usedOld[i]:
		case updateAll || sel.lockPlugs[i]:
			entries = append(entries, PluginUpdateEntry{Name: lp.Name, Kind: lp.Kind, Constraint: lp.Constraint, Status: UpdateStatusPruned, LockedVersion: lp.Version, LockedDigest: lp.Digest, NeedsUpdate: true})
		default:
			resolved = append(resolved, cloneLockPlugin(lp))
		}
	}
	if len(resolved) == 0 {
		resolved = nil
	}
	return resolved, entries, nil
}

func lockPluginsEqual(a, b LockPlugin) bool {
	srcEq := (a.Source == nil && b.Source == nil) || (a.Source != nil && b.Source != nil && *a.Source == *b.Source)
	sigEq := (a.Signature == nil && b.Signature == nil) || (a.Signature != nil && b.Signature != nil && *a.Signature == *b.Signature)
	return a.Name == b.Name && a.Kind == b.Kind && a.Version == b.Version && a.Constraint == b.Constraint &&
		a.Digest == b.Digest && len(a.Digests) == len(b.Digests) && maps.Equal(a.Digests, b.Digests) &&
		a.ResolvedFrom == b.ResolvedFrom && a.ResolvedCanonical == b.ResolvedCanonical && srcEq && sigEq
}

func syncVendorDir(bundleRoot string, vendorRes *VendorResult, oldSolutions, newSolutions map[string]LockSolution) error {
	if vendorRes != nil {
		if err := vendorRes.WriteFiles(bundleRoot); err != nil {
			return err
		}
	}
	return PruneVendored(bundleRoot, oldSolutions, newSolutions)
}

// PruneVendored removes the vendored files and directories of oldSolutions
// that no entry of newSolutions references any more. A path still used by
// another alias stays.
func PruneVendored(bundleRoot string, oldSolutions, newSolutions map[string]LockSolution) error {
	active := make(map[string]bool, len(newSolutions))
	for _, ns := range newSolutions {
		if slashPath, _, ok := cleanVendorPath(ns.VendoredAt); ok {
			active[slashPath] = true
		}
	}
	var toRemove []string
	for _, alias := range slices.Sorted(maps.Keys(oldSolutions)) {
		if slashPath, subRel, ok := cleanVendorPath(oldSolutions[alias].VendoredAt); ok && !active[slashPath] {
			toRemove = append(toRemove, subRel)
		}
	}
	if len(toRemove) == 0 {
		return nil
	}
	vRoot, err := openVendorSubRoot(bundleRoot, false)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("opening vendor root: %w", err)
	}
	defer vRoot.Close()
	for _, subRel := range toRemove {
		if rmErr := vRoot.RemoveAll(subRel); rmErr != nil {
			return fmt.Errorf("removing pruned vendored file %s: %w", subRel, rmErr)
		}
	}
	return nil
}

// CatalogChainAdapter implements SolutionResolver over a catalog chain.
// Versions are listed across every catalog of the chain; a chosen version is
// fetched by a catalog.SolutionFetcher that searches the chain's solution
// catalogs in the chain's priority order and caches what it pulls in the local
// catalog verbatim, bundle and lock layers included. Build it with
// NewCatalogChainAdapter.
type CatalogChainAdapter struct {
	chain       *catalog.ChainCatalog
	fetcher     *catalog.SolutionFetcher
	searchOrder []catalog.SearchSource
	localName   string
	remoteNames map[string]string // remote canonical ID -> catalog name
	index       *catalogindex.Index
	noCache     bool
	mode        catalog.ChainMode // zero value: catalog.ChainModeStrict
}

// CatalogChainAdapterOption configures a CatalogChainAdapter.
type CatalogChainAdapterOption func(*CatalogChainAdapter)

// WithoutSolutionCache makes the adapter neither read cached copies of remote
// solutions nor cache what it pulls, so a dry run leaves the local catalog
// untouched. Local builds are still served.
func WithoutSolutionCache() CatalogChainAdapterOption {
	return func(a *CatalogChainAdapter) { a.noCache = true }
}

// WithAdapterChainMode sets how the adapter's search moves past a catalog that
// fails. The default, catalog.ChainModeStrict, moves on only when a catalog
// reports the solution not found; catalog.ChainModeBestEffort also moves on
// past a remote catalog that fails (see catalog.WithSolutionChainMode). The
// chain's own mode is not inherited.
func WithAdapterChainMode(mode catalog.ChainMode) CatalogChainAdapterOption {
	return func(a *CatalogChainAdapter) { a.mode = mode }
}

// NewCatalogChainAdapter returns an adapter that lists versions across chain
// and fetches them from chain's solution catalogs. local serves local builds
// and receives cached copies of pulled solutions; it should be the local
// catalog chain was built with.
func NewCatalogChainAdapter(chain *catalog.ChainCatalog, local *catalog.LocalCatalog, opts ...CatalogChainAdapterOption) (*CatalogChainAdapter, error) {
	if chain == nil {
		return nil, fmt.Errorf("catalog chain is nil")
	}
	if local == nil {
		return nil, fmt.Errorf("local catalog is nil")
	}
	sources, err := catalog.ChainSolutionSources(chain)
	if err != nil {
		return nil, fmt.Errorf("building solution search order: %w", err)
	}
	a := &CatalogChainAdapter{
		chain:       chain,
		localName:   local.Name(),
		remoteNames: make(map[string]string, len(sources)),
		index:       catalogindex.FromCatalogs(chain.Catalogs()),
	}
	var remotes []catalog.SolutionRemote
	for _, src := range sources {
		a.searchOrder = append(a.searchOrder, src.Search)
		if src.Remote != nil {
			remotes = append(remotes, src.Remote)
			a.remoteNames[src.Remote.CanonicalID()] = src.Name
		}
	}
	for _, opt := range opts {
		opt(a)
	}
	a.fetcher = catalog.NewSolutionFetcher(catalog.NewLocalSolutionStore(local), "", remotes,
		catalog.WithSolutionChainMode(a.mode))
	return a, nil
}

// servedBy returns the name of the catalog that served ref.
func (a *CatalogChainAdapter) servedBy(ref catalog.Reference) string {
	if ref.Remote == "" {
		return a.localName
	}
	return cmp.Or(a.remoteNames[ref.Remote], ref.Remote)
}

// FetchParts fetches a solution's parts. A ref naming no origin searches the
// chain's solution catalogs in priority order unless opts set another search
// order. Catalog names the catalog that served it.
func (a *CatalogChainAdapter) FetchParts(ctx context.Context, ref catalog.Reference, opts ...catalog.FetchOption) (*FetchedParts, error) {
	if a == nil || a.fetcher == nil {
		return nil, fmt.Errorf("catalog adapter is not initialized")
	}
	fetchOpts := make([]catalog.FetchOption, 0, len(opts)+2)
	fetchOpts = append(fetchOpts, catalog.WithSearchOrder(a.searchOrder...))
	if a.noCache {
		fetchOpts = append(fetchOpts, catalog.WithNoCache())
	}
	fetchOpts = append(fetchOpts, opts...)
	parts, err := a.fetcher.FetchSolution(ctx, ref, fetchOpts...)
	if err != nil {
		return nil, err
	}
	return &FetchedParts{SolutionParts: parts, Catalog: a.servedBy(parts.Ref)}, nil
}

// ConfiguredRemote maps a registry (canonical ID, or any form the catalog
// index accepts) to a configured remote solution catalog.
func (a *CatalogChainAdapter) ConfiguredRemote(origin string) (remoteID, catalogName string, ok bool) {
	if a == nil || origin == "" {
		return "", "", false
	}
	if name, found := a.remoteNames[origin]; found {
		return origin, name, true
	}
	alias, found := a.index.AliasForRegistry(origin)
	if !found {
		return "", "", false
	}
	for id, name := range a.remoteNames {
		if strings.EqualFold(name, alias) {
			return id, name, true
		}
	}
	return "", "", false
}

// ListSolutions returns all available versions of a named solution artifact from the catalog chain.
func (a *CatalogChainAdapter) ListSolutions(ctx context.Context, name string) ([]catalog.ArtifactInfo, error) {
	if a == nil || a.chain == nil {
		return nil, fmt.Errorf("catalog adapter is not initialized")
	}
	return a.chain.List(ctx, catalog.ArtifactKindSolution, name)
}

// TruncateDigest truncates a digest string for display purposes.
func TruncateDigest(digest string) string {
	if len(digest) > 19 {
		return digest[:19] + "..."
	}
	return digest
}

// CheckPluginUpdates returns formatted status messages for locked plugin entries.
func CheckPluginUpdates(lock *LockFile) []string {
	if lock == nil {
		return nil
	}
	messages := make([]string, 0, len(lock.Plugins))
	for _, p := range lock.Plugins {
		messages = append(messages, fmt.Sprintf("  - %s (%s): %s (locked at %s)", p.Name, p.Kind, p.Version, TruncateDigest(p.Digest)))
	}
	return messages
}
