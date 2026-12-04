// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package solutionprovider

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/oakwood-commons/scafctl/pkg/state"
)

type keyProbe struct {
	context.Context
	captured any
}

func (p *keyProbe) Value(key any) any {
	p.captured = key
	return nil
}

func captureContextKey(fn func(context.Context)) any {
	p := &keyProbe{Context: context.Background()}
	fn(p)
	return p.captured
}

var (
	parentParametersKey         = captureContextKey(func(c context.Context) { _, _ = provider.ParametersFromContext(c) })
	parentIterationContextKey   = captureContextKey(func(c context.Context) { _, _ = provider.IterationContextFromContext(c) })
	parentTemplateFuncBinderKey = captureContextKey(func(c context.Context) { _, _ = provider.TemplateFuncBinderFromContext(c) })
	parentStateKey              = captureContextKey(func(c context.Context) { _, _ = state.FromContext(c) })
	parentSecretPropertiesKey   = captureContextKey(func(c context.Context) { _ = provider.SecretPropertiesFromContext(c) })
	parentPreResolvedInputsKey  = captureContextKey(func(c context.Context) { _ = provider.PreResolvedInputsFromContext(c) })
	parentDeclaredScalarTypeKey = captureContextKey(func(c context.Context) { _, _ = provider.DeclaredScalarTypeFromContext(c) })
	parentExecutionModeKey      = captureContextKey(func(c context.Context) { _, _ = provider.ExecutionModeFromContext(c) })
	parentResolverCtxKey        = captureContextKey(func(c context.Context) { _, _ = resolver.FromContext(c) })
	parentWorkingDirectoryKey   = captureContextKey(func(c context.Context) { _, _ = provider.WorkingDirectoryFromContext(c) })
	parentSolutionDirectoryKey  = captureContextKey(func(c context.Context) { _, _ = provider.SolutionDirectoryFromContext(c) })
	parentInvokingDirectoryKey  = captureContextKey(func(c context.Context) { _, _ = provider.InvokingDirectoryFromContext(c) })
)

// isolatedContext masks parent-only context keys so sub-solutions never observe
// parent CLI parameters, forEach iteration variables, state snapshots,
// author-defined template functions, parent step execution metadata, or parent
// working and solution directories during child resolver execution.
// buildIsolatedContext explicitly re-attaches the resolved invoking directory
// so child resolvers receive __cwd without setting WorkingDirectory.
type isolatedContext struct {
	context.Context
}

func (c *isolatedContext) Value(key any) any {
	switch key {
	case parentParametersKey,
		parentIterationContextKey,
		parentTemplateFuncBinderKey,
		parentStateKey,
		parentSecretPropertiesKey,
		parentPreResolvedInputsKey,
		parentDeclaredScalarTypeKey,
		parentExecutionModeKey,
		parentResolverCtxKey,
		parentWorkingDirectoryKey,
		parentSolutionDirectoryKey,
		parentInvokingDirectoryKey:
		return nil
	default:
		return c.Context.Value(key)
	}
}

type ancestorStackKey struct{}

type loaderKey struct{}

// WithLoaderCtx returns a context carrying the Loader child solution files
// are read with, overriding the provider's own loader.
func WithLoaderCtx(ctx context.Context, l Loader) context.Context {
	return context.WithValue(ctx, loaderKey{}, l)
}

// LoaderFromContext retrieves the Loader from the context.
func LoaderFromContext(ctx context.Context) Loader {
	l, _ := ctx.Value(loaderKey{}).(Loader)
	return l
}

// ChildClientTracker tracks plugin clients started during a single execution
// so they can be cleaned up without affecting other concurrent executions
// sharing the same SolutionProvider singleton.
type ChildClientTracker struct {
	mu      sync.Mutex
	clients []*plugin.Client
}

// NewChildClientTracker creates a new per-execution client tracker.
func NewChildClientTracker() *ChildClientTracker {
	return &ChildClientTracker{}
}

// Add appends plugin clients to the tracker for deferred cleanup.
func (t *ChildClientTracker) Add(clients ...*plugin.Client) {
	t.mu.Lock()
	t.clients = append(t.clients, clients...)
	t.mu.Unlock()
}

// AddVersioned appends the processes behind versioned plugin clients to the
// tracker for deferred cleanup. Nil entries are skipped.
func (t *ChildClientTracker) AddVersioned(clients ...*plugin.VersionedClient) {
	t.mu.Lock()
	for _, vc := range clients {
		if vc != nil && vc.Client != nil {
			t.clients = append(t.clients, vc.Client)
		}
	}
	t.mu.Unlock()
}

// Close kills all tracked plugin clients and clears the list.
func (t *ChildClientTracker) Close() {
	t.mu.Lock()
	clients := t.clients
	t.clients = nil
	t.mu.Unlock()
	for _, c := range clients {
		c.Kill()
	}
}

type childClientTrackerKey struct{}

// WithChildClientTracker returns a context carrying a per-execution client tracker.
func WithChildClientTracker(ctx context.Context, t *ChildClientTracker) context.Context {
	return context.WithValue(ctx, childClientTrackerKey{}, t)
}

// ChildClientTrackerFromContext retrieves the per-execution client tracker from context.
func ChildClientTrackerFromContext(ctx context.Context) *ChildClientTracker {
	t, _ := ctx.Value(childClientTrackerKey{}).(*ChildClientTracker)
	return t
}

// WithAncestorStack returns a new context with the given ancestor stack.
// This is used to track the chain of solution invocations for circular reference detection.
func WithAncestorStack(ctx context.Context, stack []string) context.Context {
	return context.WithValue(ctx, ancestorStackKey{}, stack)
}

// AncestorStackFromContext retrieves the ancestor stack from context.
// Returns nil if no stack is set (root-level execution).
func AncestorStackFromContext(ctx context.Context) []string {
	stack, _ := ctx.Value(ancestorStackKey{}).([]string)
	return stack
}

// PushAncestor adds a canonical name to the ancestor stack and returns the updated context.
// Returns an error if the name already exists in the stack (circular reference detected).
func PushAncestor(ctx context.Context, name string) (context.Context, error) {
	stack := AncestorStackFromContext(ctx)

	for _, ancestor := range stack {
		if ancestor == name {
			chain := make([]string, len(stack)+1)
			copy(chain, stack)
			chain[len(stack)] = name
			return ctx, fmt.Errorf("solution: circular reference detected: %s", strings.Join(chain, " \u2192 "))
		}
	}

	newStack := make([]string, len(stack), len(stack)+1)
	copy(newStack, stack)
	newStack = append(newStack, name)

	return WithAncestorStack(ctx, newStack), nil
}

// CheckDepth validates that the current nesting depth does not exceed the maximum allowed.
// Depth is derived from the length of the ancestor stack.
func CheckDepth(ctx context.Context, maxDepth int) error {
	stack := AncestorStackFromContext(ctx)
	if len(stack) >= maxDepth {
		return fmt.Errorf("solution: max nesting depth %d exceeded: %s", maxDepth, strings.Join(stack, " \u2192 "))
	}
	return nil
}
