// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package bundler

import (
	"context"
	"fmt"
	"path/filepath"

	"github.com/Masterminds/semver/v3"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/solution"
)

// VendoredSolutionFileName is the file a vendored child's document is stored
// in, relative to its lock entry's vendoredAt directory.
const VendoredSolutionFileName = vendoredSolutionFile

// LookupSubSolution returns the bundle.solutions entry of sol that a solution
// provider source names. A source that is not an alias (a path, versioned
// name, registry reference, or URL) fails with a hint showing the entry that
// replaces it; an undeclared alias fails with a suggestion. path is the spec
// path reported in the error; it may be empty.
func LookupSubSolution(sol *solution.Solution, path, source, binaryName string) (solution.SubSolution, error) {
	alias, depErr := classifySourceLiteral(path, source, binaryName)
	if depErr != nil {
		return solution.SubSolution{}, depErr
	}
	var declared []solution.SubSolution
	if sol != nil {
		if dep, ok := sol.Bundle.SubSolution(alias); ok {
			return dep, nil
		}
		declared = sol.Bundle.Solutions
	}
	return solution.SubSolution{}, undeclaredError(SolutionRef{Path: path, Alias: alias}, declared)
}

// LockEntryMatches reports whether entry was locked from dep (2a): the
// recorded source is unchanged and, for a catalog entry, so are the artifact
// name and declared version, and a version was resolved. A stale entry must
// not be used to run dep.
func LockEntryMatches(dep solution.SubSolution, entry LockSolution) bool {
	if !sourcesEqual(entry.Source, recordedSource(dep)) {
		return false
	}
	if dep.HasPath() {
		return true
	}
	return entry.Version != "" && entry.Name == dep.ArtifactName() && entry.Constraint == dep.Version
}

// FetchLockedSolution fetches the artifact a catalog lock entry pins, from the
// catalog it was resolved from, and verifies the served digest. It fails when
// that catalog is no longer configured or the entry pins a local build.
func FetchLockedSolution(ctx context.Context, r SolutionResolver, entry LockSolution) (*FetchedParts, error) {
	if r == nil {
		return nil, fmt.Errorf("no catalog resolver configured")
	}
	if entry.ResolvedCanonical == "" || entry.Digest == "" {
		return nil, fmt.Errorf("locked %s@%s has no registry to fetch it from", entry.Name, entry.Version)
	}
	parts, configured, err := fetchLocked(ctx, r, entry)
	if err != nil {
		return nil, err
	}
	if !configured {
		return nil, fmt.Errorf("locked %s@%s was resolved from %s, which is not a configured catalog",
			entry.Name, entry.Version, entry.ResolvedCanonical)
	}
	return parts, nil
}

// fetchLocked fetches the pinned artifact of entry. configured is false, with
// no error, when entry's catalog is no longer configured.
func fetchLocked(ctx context.Context, r SolutionResolver, entry LockSolution) (parts *FetchedParts, configured bool, err error) {
	remoteID, _, ok := r.ConfiguredRemote(entry.ResolvedCanonical)
	if !ok {
		return nil, false, nil
	}
	ver, err := semver.NewVersion(entry.Version)
	if err != nil {
		return nil, true, fmt.Errorf("locked version %q: %w", entry.Version, err)
	}
	ref := catalog.Reference{Kind: catalog.ArtifactKindSolution, Name: entry.Name, Version: ver, Digest: entry.Digest, Remote: remoteID}
	parts, err = r.FetchParts(ctx, ref)
	if err != nil {
		return nil, true, fmt.Errorf("fetching locked %s@%s (%s): %w", entry.Name, entry.Version, entry.Digest, err)
	}
	if parts.Ref.Digest != entry.Digest {
		return nil, true, fmt.Errorf("locked %s@%s: served digest %s does not match lock digest %s",
			entry.Name, entry.Version, parts.Ref.Digest, entry.Digest)
	}
	return parts, true, nil
}

// ResolveSubSolution resolves a catalog dependency from its declaration, as
// a build does without a usable lock entry (2b, 2c): built and registry
// origins search only their catalog, an exact version is fetched as is, and
// a short name takes the highest matching version across the chain. It fails
// when the child declares dependencies but was published without a lock.
func ResolveSubSolution(ctx context.Context, r SolutionResolver, dep solution.SubSolution) (*FetchedParts, error) {
	if dep.HasPath() {
		return nil, fmt.Errorf("%s: source.path dependencies are not resolved from a catalog", dep.Name)
	}
	if r == nil {
		return nil, fmt.Errorf("no catalog resolver configured")
	}
	v := &solutionVendor{opts: SolutionVendorOptions{Resolver: r}}
	parts, err := v.resolve(ctx, PlannedSolutionDep{Dep: dep, Origin: OriginOf(dep)})
	if err != nil {
		return nil, err
	}
	if parts.Ref.Version == nil {
		return nil, fmt.Errorf("%s served no version", dep.ArtifactName())
	}
	if err := checkChildLock(dep.ArtifactName(), parts.Ref.Version.String(), parts); err != nil {
		return nil, err
	}
	return parts, nil
}

// FetchedLock returns the lock a fetched child was published with, as the
// child's scoped lock. It returns nil when the child published no lock.
func FetchedLock(parts *FetchedParts) (*LockFile, error) {
	if parts == nil || parts.SolutionParts == nil {
		return nil, nil
	}
	dl, err := newDependencyLock(parts.Lock)
	if err != nil {
		return nil, fmt.Errorf("reading lock of %s: %w", parts.Ref.Name, err)
	}
	return dl.LockFile(), nil
}

// ResolvePathChild returns the absolute solution file of a source.path
// dependency, with the same checks as PlanSolutionDeps: relPath is joined to
// solutionDir and must stay inside bundleRoot, a directory is searched with
// the solution discovery names, and the child must be a valid solution that
// runs no sub-solutions of its own.
func ResolvePathChild(solutionDir, bundleRoot, relPath string, opts ...SolutionPlanOption) (string, error) {
	cfg := newSolutionPlanConfig(opts)
	rel, depErr := checkPathChild(cfg, "", relPath, solutionDir, bundleRoot)
	if depErr != nil {
		return "", depErr
	}
	return filepath.Join(bundleRoot, filepath.FromSlash(rel)), nil
}
