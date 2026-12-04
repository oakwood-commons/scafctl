// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package solutionprovider

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/bundler"
	"github.com/oakwood-commons/scafctl/pkg/solution/load"
	"github.com/oakwood-commons/scafctl/pkg/solution/source"
)

// ErrNoScope is returned when the solution provider runs outside a prepared
// solution run, so there is no bundle.solutions to resolve its source in.
var ErrNoScope = errors.New("no solution scope: the solution provider runs only inside a prepared solution run")

// childRun is a sub-solution located through its parent's scope.
type childRun struct {
	// sol is the loaded child solution.
	sol *solution.Solution
	// key identifies the child for cycle detection: the absolute file of a
	// path child, name@version of a catalog child.
	key string
	// dir is the child's solution directory, for its relative reads.
	dir string
	// scope is the scope the child runs inside.
	scope *Scope
	// warnings are surfaced on the child's output.
	warnings []string
	// cleanup removes a temporary materialization; never nil.
	cleanup func()
}

// locateChild resolves alias in the current scope's bundle.solutions and
// loads the child it names. A usable lock entry pins the child: a path child
// is read from the bundle tree, a catalog child from its vendored copy or,
// when that is missing, fetched at the pinned digest. Without a usable entry
// the child is resolved from its declaration with a warning, unless the scope
// requires a lock.
func (p *SolutionProvider) locateChild(ctx context.Context, alias string) (*childRun, error) {
	scope := ScopeFromContext(ctx)
	if scope == nil || scope.Solution == nil {
		return nil, ErrNoScope
	}
	dep, err := bundler.LookupSubSolution(scope.Solution, "", alias, settings.BinaryNameFromContext(ctx))
	if err != nil {
		return nil, err
	}

	entry, locked := scope.Lock.FindSolution(dep.Name)
	usable := locked && bundler.LockEntryMatches(dep, entry)
	var warnings []string
	if !usable {
		warning, err := unlockedChild(ctx, scope, dep, locked)
		if err != nil {
			return nil, err
		}
		if warning != "" {
			warnings = append(warnings, warning)
		}
	}

	var run *childRun
	switch {
	case dep.HasPath():
		run, err = p.locatePathChild(ctx, scope, dep, entry, usable)
	case usable:
		run, err = p.locateLockedChild(ctx, scope, dep, entry)
	default:
		run, err = p.resolveCatalogChild(ctx, scope, dep)
	}
	if err != nil {
		return nil, err
	}
	run.warnings = append(warnings, run.warnings...)
	return run, nil
}

// unlockedChild handles a child with no usable lock entry: it fails when the
// scope requires a lock, and otherwise returns the warning to surface. A path
// child of a solution that has no lock at all is only logged, since that is
// an unbuilt source tree.
func unlockedChild(ctx context.Context, scope *Scope, dep solution.SubSolution, locked bool) (string, error) {
	reason := "has no lock entry"
	if locked {
		reason = "has a stale lock entry (its bundle.solutions declaration changed since the last build)"
	}
	if scope.RequireLock {
		return "", fmt.Errorf("sub-solution %q %s; run build to update the lock", dep.Name, reason)
	}
	msg := fmt.Sprintf("sub-solution %q %s; resolved from its declaration (run build to lock it)", dep.Name, reason)
	if scope.Lock == nil && dep.HasPath() {
		logger.FromContext(ctx).V(1).Info(msg)
		return "", nil
	}
	return msg, nil
}

// locatePathChild loads a source.path child from the bundle tree. It shares
// the parent's bundle root.
func (p *SolutionProvider) locatePathChild(
	ctx context.Context, scope *Scope, dep solution.SubSolution, entry bundler.LockSolution, usable bool,
) (*childRun, error) {
	file, err := bundler.ResolvePathChild(scope.BundleRoot, scope.BundleRoot, dep.Source.Path,
		bundler.WithSolutionPlanBinaryName(settings.BinaryNameFromContext(ctx)))
	if err != nil {
		return nil, err
	}
	sol, err := p.loadChildFile(ctx, file)
	if err != nil {
		return nil, err
	}
	var lock *bundler.LockFile
	if usable {
		lock = entry.Lock.LockFile()
	}
	return &childRun{
		sol:     sol,
		key:     file,
		dir:     filepath.Dir(file),
		scope:   scope.child(sol, lock, scope.BundleRoot),
		cleanup: func() {},
	}, nil
}

// locateLockedChild loads a catalog child pinned by entry: from its vendored
// copy when present, otherwise fetched at the pinned digest.
func (p *SolutionProvider) locateLockedChild(
	ctx context.Context, scope *Scope, dep solution.SubSolution, entry bundler.LockSolution,
) (*childRun, error) {
	lock := entry.Lock.LockFile()
	key := entry.Name + "@" + entry.Version
	if run, err := p.loadVendoredChild(ctx, scope, dep, entry, lock, key); run != nil || err != nil {
		return run, err
	}
	if entry.ResolvedCanonical == "" {
		return nil, fmt.Errorf("sub-solution %q: vendored copy of %s is missing; run build to vendor it", dep.Name, key)
	}
	r, err := scope.resolver(ctx, dep)
	if err != nil {
		return nil, err
	}
	parts, err := bundler.FetchLockedSolution(ctx, r, entry)
	if err != nil {
		return nil, fmt.Errorf("sub-solution %q: %w", dep.Name, err)
	}
	return p.materializeChild(ctx, scope, parts, lock, key)
}

// loadVendoredChild loads entry's vendored copy. It returns a nil run and nil
// error when the entry has no vendored copy on disk.
func (p *SolutionProvider) loadVendoredChild(
	ctx context.Context, scope *Scope, dep solution.SubSolution, entry bundler.LockSolution, lock *bundler.LockFile, key string,
) (*childRun, error) {
	if entry.VendoredAt == "" {
		return nil, nil
	}
	dir, err := vendoredDir(scope.BundleRoot, entry.VendoredAt)
	if err != nil {
		return nil, fmt.Errorf("sub-solution %q: %w", dep.Name, err)
	}
	file := filepath.Join(dir, bundler.VendoredSolutionFileName)
	if _, err := os.Stat(file); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("sub-solution %q: reading vendored copy: %w", dep.Name, err)
	}
	sol, err := p.loadChildFile(ctx, file)
	if err != nil {
		return nil, err
	}
	return &childRun{sol: sol, key: key, dir: dir, scope: scope.child(sol, lock, dir), cleanup: func() {}}, nil
}

// resolveCatalogChild resolves a catalog child with no usable lock entry from
// its declaration. The child runs on the lock it was published with.
func (p *SolutionProvider) resolveCatalogChild(ctx context.Context, scope *Scope, dep solution.SubSolution) (*childRun, error) {
	r, err := scope.resolver(ctx, dep)
	if err != nil {
		return nil, err
	}
	parts, err := bundler.ResolveSubSolution(ctx, r, dep)
	if err != nil {
		return nil, fmt.Errorf("sub-solution %q: %w", dep.Name, err)
	}
	lock, err := bundler.FetchedLock(parts)
	if err != nil {
		return nil, fmt.Errorf("sub-solution %q: %w", dep.Name, err)
	}
	return p.materializeChild(ctx, scope, parts, lock, parts.Ref.Name+"@"+parts.Ref.Version.String())
}

// resolver returns the scope's catalog resolver for fetching dep.
func (s *Scope) resolver(ctx context.Context, dep solution.SubSolution) (bundler.SolutionResolver, error) {
	if s.Catalog == nil {
		return nil, fmt.Errorf("sub-solution %q is not vendored and no catalog is available to fetch it; run build to vendor it", dep.Name)
	}
	r, err := s.Catalog(ctx)
	if err != nil {
		return nil, fmt.Errorf("sub-solution %q: opening catalog: %w", dep.Name, err)
	}
	return r, nil
}

// materializeChild writes a fetched child into a temporary directory laid out
// like a vendored copy (its bundle files plus the document) and loads it.
func (p *SolutionProvider) materializeChild(
	ctx context.Context, scope *Scope, parts *bundler.FetchedParts, lock *bundler.LockFile, key string,
) (*childRun, error) {
	var dir string
	cleanup := func() {}
	var err error
	if len(parts.Bundle) > 0 {
		dir, cleanup, err = extractChildBundle(ctx, parts.Bundle)
	} else {
		dir, err = os.MkdirTemp("", settings.SanitizeBinaryName(settings.BinaryNameFromContext(ctx))+"-solution-*")
		if err == nil {
			tmp := dir
			cleanup = func() { _ = os.RemoveAll(tmp) }
		}
	}
	if err != nil {
		return nil, fmt.Errorf("materializing %s: %w", key, err)
	}
	file := filepath.Join(dir, bundler.VendoredSolutionFileName)
	if _, statErr := os.Lstat(file); statErr == nil {
		cleanup()
		return nil, fmt.Errorf("materializing %s: bundle already contains %s", key, bundler.VendoredSolutionFileName)
	}
	if err := os.WriteFile(file, parts.Content, 0o600); err != nil {
		cleanup()
		return nil, fmt.Errorf("materializing %s: %w", key, err)
	}
	sol, err := p.loadChildFile(ctx, file)
	if err != nil {
		cleanup()
		return nil, err
	}
	return &childRun{sol: sol, key: key, dir: dir, scope: scope.child(sol, lock, dir), cleanup: cleanup}, nil
}

// vendoredDir returns the absolute vendored directory of a lock entry,
// rejecting a vendoredAt that is absolute or escapes root.
func vendoredDir(root, vendoredAt string) (string, error) {
	rel := filepath.FromSlash(vendoredAt)
	if !filepath.IsLocal(rel) {
		return "", fmt.Errorf("lock vendoredAt %q escapes the bundle root", vendoredAt)
	}
	return filepath.Join(root, rel), nil
}

// loadChildFile loads the child solution file at the absolute path file with
// the configured loader, defaulting to the local file loader.
func (p *SolutionProvider) loadChildFile(ctx context.Context, file string) (*solution.Solution, error) {
	loader := LoaderFromContext(ctx)
	if loader == nil {
		p.mu.Lock()
		loader = p.loader
		p.mu.Unlock()
	}
	if loader == nil {
		loader = fileLoader{}
	}
	sol, err := loader.Get(ctx, file)
	if err != nil {
		return nil, err
	}
	p.normalizeSolutionNames(sol)
	return sol, nil
}

// fileLoader loads a child solution file from the local filesystem.
type fileLoader struct{}

// Get loads the solution file at path.
func (fileLoader) Get(ctx context.Context, path string) (*solution.Solution, error) {
	ms, err := load.NewFileLoader().Load(ctx, source.Classification{Kind: source.KindLocalFile, Ref: path})
	if err != nil {
		return nil, err
	}
	return ms.Solution, nil
}
