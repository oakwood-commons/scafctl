// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package solutionprovider

import (
	"context"
	"encoding/json"

	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/bundler"
	"github.com/oakwood-commons/scafctl/pkg/solution/execute"
)

// ChildRegistryBuilder builds the provider registry a child solution runs on.
// It resolves the child's own provider dependencies against lock (the child's
// scoped lock, nil when it has none) and binds them into the run's shared
// plugin state, so two scopes pinning the same plugin version share one
// process. The returned release function must be called when the child
// finishes; it is never nil on success.
type ChildRegistryBuilder func(ctx context.Context, child *solution.Solution, lock *bundler.LockFile) (execute.ProviderLookup, func(), error)

// Scope describes the solution a solution provider call runs inside: the
// solution whose bundle.solutions it may reference, the lock its children are
// pinned in, the directory its vendored and path children are relative to,
// and the builder for child registries. The root scope is attached once per
// run; each child replaces it with its own.
type Scope struct {
	// Solution is the current solution; its bundle.solutions lists the
	// aliases the solution provider may run.
	Solution *solution.Solution
	// Lock is the current scope's lock: solution.lock for the root, and
	// solutions.<alias>.lock for a child. Nil when the scope has no lock.
	Lock *bundler.LockFile
	// BundleRoot is the directory that lock vendoredAt and source.path
	// entries are relative to.
	BundleRoot string
	// Build builds a child's provider registry. It is a closure over the
	// run's shared plugin state and is reused down the tree.
	Build ChildRegistryBuilder
	// Catalog returns the resolver used to fetch catalog children that are
	// not vendored under BundleRoot, or that have no usable lock entry. It is
	// called lazily, only when such a child runs. Nil when the host has no
	// catalog access (the API server): those children then fail.
	Catalog func(ctx context.Context) (bundler.SolutionResolver, error)
	// RequireLock fails a child with no lock entry, or a stale one, instead
	// of resolving it from its bundle.solutions declaration with a warning.
	// Hosts set it for the strict and constrained lock modes.
	RequireLock bool
	// Settings returns the per-solution execution settings attached for a
	// child's providers. Nil keeps the parent's settings.
	Settings func(child *solution.Solution) map[string]json.RawMessage
}

// child returns the scope a child solution runs inside: its own solution,
// lock, and bundle root, sharing the parent's builder, catalog, lock policy,
// and settings function.
func (s *Scope) child(sol *solution.Solution, lock *bundler.LockFile, root string) *Scope {
	c := *s
	c.Solution, c.Lock, c.BundleRoot = sol, lock, root
	return &c
}

type scopeKey struct{}

// WithScope returns ctx carrying s as the current solution scope. The scope
// key is deliberately not masked by the isolated child context: each child
// overwrites it with its own scope.
func WithScope(ctx context.Context, s *Scope) context.Context {
	return context.WithValue(ctx, scopeKey{}, s)
}

// ScopeFromContext returns the current solution scope, or nil when none is
// attached (the provider was invoked outside a prepared run).
func ScopeFromContext(ctx context.Context) *Scope {
	s, _ := ctx.Value(scopeKey{}).(*Scope)
	return s
}

type childRegistryBuilderKey struct{}

// WithChildRegistryBuilder returns ctx carrying an embedder-supplied child
// registry builder. Hosts that attach a root Scope use it in place of their
// built-in builder.
func WithChildRegistryBuilder(ctx context.Context, b ChildRegistryBuilder) context.Context {
	return context.WithValue(ctx, childRegistryBuilderKey{}, b)
}

// ChildRegistryBuilderFromContext returns the embedder-supplied child registry
// builder, or nil when none is attached.
func ChildRegistryBuilderFromContext(ctx context.Context) ChildRegistryBuilder {
	b, _ := ctx.Value(childRegistryBuilderKey{}).(ChildRegistryBuilder)
	return b
}
