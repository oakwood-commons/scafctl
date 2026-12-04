// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package solutionprovider

import (
	"context"
	"errors"
	"strings"

	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/bundler"
)

// ErrSubSolution marks an EnsureTree failure to locate, load, or order a
// declared sub-solution -- a configuration defect in the tree (a missing or
// stale lock entry, a missing vendored copy, an invalid file, a cycle) -- as
// opposed to a failure of the ChildEnsurer, whose errors keep their own
// classification.
var ErrSubSolution = errors.New("invalid sub-solution")

// ensureError names the alias path of the sub-solution an EnsureTree step
// failed on.
type ensureError struct {
	path   string
	err    error
	locate bool
}

func (e *ensureError) Error() string { return "sub-solution " + e.path + ": " + e.err.Error() }

func (e *ensureError) Unwrap() error { return e.err }

// Is reports locate failures as ErrSubSolution.
func (e *ensureError) Is(target error) bool { return e.locate && target == ErrSubSolution }

// ChildEnsurer checks a child solution's provider dependencies against its
// scoped lock (nil when it has none) and makes their plugin artifacts
// available -- resolved, policy-checked, fetched, and digest-verified -- without
// starting any plugin process. It is the ensure-phase counterpart of
// ChildRegistryBuilder, which binds (starts or acquires) them when the child
// runs.
type ChildEnsurer func(ctx context.Context, child *solution.Solution, lock *bundler.LockFile) error

// EnsureTree walks every sub-solution declared in scope's bundle.solutions,
// recursively, before the root runs. Each child is located exactly as the
// solution provider would locate it (lock entry, vendored copy, path, or
// catalog fetch), and ensure, when non-nil, checks and prefetches its provider
// dependencies. Any defect anywhere in the tree -- an undeclared or invalid
// source, a missing or stale lock entry under a required lock, a missing
// vendored copy, a cycle, or a dependency ensure rejects -- is returned before
// the root has side effects, regardless of the referencing call's
// propagateErrors setting. No plugin process is started: children bind their
// plugins only when they run.
//
// A child reached more than once (a diamond in the tree) is ensured once, keyed
// by its absolute file (path children) or name@version (catalog children).
// Every occurrence is still located: each comes from a different parent's
// lock entry and vendored copy, and a defect in any of them must surface
// before the root runs. Only the dependency ensure and the descent into the
// child's own declarations are skipped for repeats.
//
// Located children are not re-hashed: digests of vendored copies and path
// children are verified at build and verify time. A child fetched at its
// pinned lock digest is checked against that digest by the fetch.
// ctx must carry the loader the run loads children with (WithLoaderCtx), if
// any.
func EnsureTree(ctx context.Context, scope *Scope, ensure ChildEnsurer) error {
	if scope == nil || scope.Solution == nil || len(scope.Solution.Bundle.Solutions) == 0 {
		return nil
	}
	w := &treeWalker{p: &SolutionProvider{}, ensure: ensure, seen: make(map[string]struct{})}
	return w.walk(ctx, scope, nil)
}

// treeWalker carries the state of one EnsureTree walk.
type treeWalker struct {
	p      *SolutionProvider
	ensure ChildEnsurer
	seen   map[string]struct{}
}

// walk ensures each child declared in scope and recurses into it. aliases is
// the alias path from the root to scope, used to name the failing child.
func (w *treeWalker) walk(ctx context.Context, scope *Scope, aliases []string) error {
	ctx = WithScope(ctx, scope)
	for _, dep := range scope.Solution.Bundle.Solutions {
		path := make([]string, len(aliases), len(aliases)+1)
		copy(path, aliases)
		path = append(path, dep.Name)
		if err := w.visit(ctx, dep.Name, path); err != nil {
			return err
		}
	}
	return nil
}

// visit locates the child alias names in the scope on ctx, ensures it, and
// walks its own declarations. Errors from descendants are returned as is;
// errors at this level are prefixed with the alias path.
func (w *treeWalker) visit(ctx context.Context, alias string, path []string) error {
	name := strings.Join(path, " > ")
	run, err := w.p.locateChild(ctx, alias)
	if err != nil {
		return &ensureError{path: name, err: err, locate: true}
	}
	defer run.cleanup()
	for _, warning := range run.warnings {
		logger.FromContext(ctx).V(1).Info("sub-solution ensure", "alias", name, "warning", warning)
	}

	ctx, err = PushAncestor(ctx, run.key)
	if err != nil {
		return &ensureError{path: name, err: err, locate: true}
	}
	if _, done := w.seen[run.key]; done {
		return nil
	}
	w.seen[run.key] = struct{}{}

	if w.ensure != nil {
		if err := w.ensure(ctx, run.sol, run.scope.Lock); err != nil {
			return &ensureError{path: name, err: err}
		}
	}
	return w.walk(ctx, run.scope, path)
}
