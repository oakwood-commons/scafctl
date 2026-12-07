// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package solutionprovider

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/oakwood-commons/scafctl/pkg/action"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/official"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/oakwood-commons/scafctl/pkg/solution"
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
	parentParametersKey          = captureContextKey(func(c context.Context) { _, _ = provider.ParametersFromContext(c) })
	parentIterationContextKey    = captureContextKey(func(c context.Context) { _, _ = provider.IterationContextFromContext(c) })
	parentTemplateFuncBinderKey  = captureContextKey(func(c context.Context) { _, _ = provider.TemplateFuncBinderFromContext(c) })
	parentStateKey               = captureContextKey(func(c context.Context) { _, _ = state.FromContext(c) })
	parentSecretPropertiesKey    = captureContextKey(func(c context.Context) { _ = provider.SecretPropertiesFromContext(c) })
	parentPreResolvedInputsKey   = captureContextKey(func(c context.Context) { _ = provider.PreResolvedInputsFromContext(c) })
	parentDeclaredScalarTypeKey  = captureContextKey(func(c context.Context) { _, _ = provider.DeclaredScalarTypeFromContext(c) })
	parentExecutionModeKey       = captureContextKey(func(c context.Context) { _, _ = provider.ExecutionModeFromContext(c) })
	parentResolverCtxKey         = captureContextKey(func(c context.Context) { _, _ = resolver.FromContext(c) })
	parentWorkingDirectoryKey    = captureContextKey(func(c context.Context) { _, _ = provider.WorkingDirectoryFromContext(c) })
	parentSolutionDirectoryKey   = captureContextKey(func(c context.Context) { _, _ = provider.SolutionDirectoryFromContext(c) })
	parentInvokingDirectoryKey   = captureContextKey(func(c context.Context) { _, _ = provider.InvokingDirectoryFromContext(c) })
	parentSensitiveOutputSinkKey = captureContextKey(func(c context.Context) { action.RecordSensitiveOutputKeys(c, nil) })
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
		parentInvokingDirectoryKey,
		parentSensitiveOutputSinkKey:
		return nil
	default:
		return c.Context.Value(key)
	}
}

type ancestorStackKey struct{}

type loaderKey struct{}

type registryKey struct{}

type pluginPoolKey struct{}

type officialProvidersKey struct{}

type pluginFetcherKey struct{}

type pluginConfigKey struct{}

type clientOptsKey struct{}

// WithLoaderCtx returns a context carrying a Loader for the solution provider.
func WithLoaderCtx(ctx context.Context, l Loader) context.Context {
	return context.WithValue(ctx, loaderKey{}, l)
}

// LoaderFromContext retrieves the Loader from the context.
func LoaderFromContext(ctx context.Context) Loader {
	l, _ := ctx.Value(loaderKey{}).(Loader)
	return l
}

// WithProviderRegistry returns a context carrying a provider Registry for
// the solution provider to use when executing sub-solutions.
func WithProviderRegistry(ctx context.Context, r *provider.Registry) context.Context {
	return context.WithValue(ctx, registryKey{}, r)
}

// ProviderRegistryFromContext retrieves the provider Registry from context.
func ProviderRegistryFromContext(ctx context.Context) *provider.Registry {
	r, _ := ctx.Value(registryKey{}).(*provider.Registry)
	return r
}

// WithPluginPoolCtx returns a context carrying a shared plugin Pool so child
// solution official-provider auto-resolution registers and acquires through the
// pool rather than spawning unpooled per-request clients.
func WithPluginPoolCtx(ctx context.Context, p *plugin.Pool) context.Context {
	return context.WithValue(ctx, pluginPoolKey{}, p)
}

// PluginPoolFromContext retrieves the shared plugin Pool from context.
func PluginPoolFromContext(ctx context.Context) *plugin.Pool {
	p, _ := ctx.Value(pluginPoolKey{}).(*plugin.Pool)
	return p
}

// WithOfficialProvidersCtx returns a context carrying an official provider Registry.
func WithOfficialProvidersCtx(ctx context.Context, r *official.Registry) context.Context {
	return context.WithValue(ctx, officialProvidersKey{}, r)
}

// OfficialProvidersFromContext retrieves the official provider Registry from context.
func OfficialProvidersFromContext(ctx context.Context) *official.Registry {
	r, _ := ctx.Value(officialProvidersKey{}).(*official.Registry)
	return r
}

// WithPluginFetcherCtx returns a context carrying a plugin Fetcher.
func WithPluginFetcherCtx(ctx context.Context, f *plugin.Fetcher) context.Context {
	return context.WithValue(ctx, pluginFetcherKey{}, f)
}

// PluginFetcherFromContext retrieves the plugin Fetcher from context.
func PluginFetcherFromContext(ctx context.Context) *plugin.Fetcher {
	f, _ := ctx.Value(pluginFetcherKey{}).(*plugin.Fetcher)
	return f
}

// WithPluginConfigCtx returns a context carrying plugin configuration.
func WithPluginConfigCtx(ctx context.Context, cfg *plugin.ProviderConfig) context.Context {
	return context.WithValue(ctx, pluginConfigKey{}, cfg)
}

// PluginConfigFromContext retrieves the plugin configuration from context.
func PluginConfigFromContext(ctx context.Context) *plugin.ProviderConfig {
	cfg, _ := ctx.Value(pluginConfigKey{}).(*plugin.ProviderConfig)
	return cfg
}

// WithClientOptionsCtx returns a context carrying plugin client options.
func WithClientOptionsCtx(ctx context.Context, opts []plugin.ClientOption) context.Context {
	return context.WithValue(ctx, clientOptsKey{}, opts)
}

// ClientOptionsFromContext retrieves the plugin client options from context.
func ClientOptionsFromContext(ctx context.Context) []plugin.ClientOption {
	opts, _ := ctx.Value(clientOptsKey{}).([]plugin.ClientOption)
	return opts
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

// Canonicalize normalizes a source reference into a canonical name for ancestor tracking.
// Local file paths are resolved to absolute paths; catalog references, OCI refs, and URLs are used as-is.
func Canonicalize(ctx context.Context, src string) string {
	if isLocalFileSource(src) {
		abs, err := provider.AbsFromContext(ctx, src)
		if err != nil {
			return src // fallback to raw value
		}
		return abs
	}
	return src
}

type childRuntimePolicyKey struct{}

// ChildAcquirePool is the subset of a server plugin pool (such as *plugin.Pool
// or *plugin.VersionPool) used by ChildRuntimePolicy to acquire preloaded or
// lazily-resolved child providers with active reference counting. The returned
// Acquisition's Deps are index-aligned with deps and pin the acquired versions.
type ChildAcquirePool interface {
	EnsureAndAcquire(ctx context.Context, deps []solution.PluginDependency) (*plugin.Acquisition, error)
}

// ChildRuntimePolicy enforces host-level provider access rules, pool reference
// acquisition, and provider sandboxing across nested solution executions
// without overriding an embedded SolutionProvider's own configured registry or
// plugin fetcher.
type ChildRuntimePolicy struct {
	FallbackRegistry          *provider.Registry
	FallbackOfficialProviders *official.Registry
	FallbackFetcher           *plugin.Fetcher
	ServerPool                ChildAcquirePool
	PoolRegistry              *provider.Registry
	CompositeRegistry         *provider.CompositeRegistry
	CheckProvider             func(name, source string) error
	CheckDependency           func(dep solution.PluginDependency, alreadyCached bool) error
	CheckFetched              func(dep solution.PluginDependency, res plugin.FetchResult) error
	FilterAndWrap             func(p provider.Provider) (provider.Provider, error)
}

// WithChildRuntimePolicy attaches a ChildRuntimePolicy to ctx.
func WithChildRuntimePolicy(ctx context.Context, policy *ChildRuntimePolicy) context.Context {
	return context.WithValue(ctx, childRuntimePolicyKey{}, policy)
}

// ChildRuntimePolicyFromContext retrieves any ChildRuntimePolicy attached to ctx.
func ChildRuntimePolicyFromContext(ctx context.Context) *ChildRuntimePolicy {
	p, _ := ctx.Value(childRuntimePolicyKey{}).(*ChildRuntimePolicy)
	return p
}
