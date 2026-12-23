// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/go-logr/logr"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/catalog/catalogindex"
	"github.com/oakwood-commons/scafctl/pkg/config"
	scafpath "github.com/oakwood-commons/scafctl/pkg/filepath"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/runmode"
	"github.com/oakwood-commons/scafctl/pkg/solution"
)

// Sentinel errors for Pool operations.
var (
	ErrPoolClosed                = errors.New("plugin pool is closed")
	ErrPoolFull                  = errors.New("plugin pool at maximum capacity")
	ErrPluginNotAllowed          = errors.New("plugin not in allowlist")
	ErrPluginDenied              = errors.New("plugin is denied by policy")
	ErrExternalDisabled          = errors.New("external plugins disabled")
	ErrPluginBusyVersionConflict = errors.New("plugin has active in-flight requests at a different version")

	// errEntryEvictedIdle marks an entry replaced or removed while idle so
	// concurrent waiters can retry transparently instead of surfacing a dead-entry error.
	errEntryEvictedIdle = errors.New("plugin evicted while idle")
)

// PoolErrorHTTPStatus maps pool errors to appropriate HTTP status codes.
// Returns 0 if the error is not a recognized pool error.
func PoolErrorHTTPStatus(err error) int {
	switch {
	case errors.Is(err, ErrPluginNotAllowed), errors.Is(err, ErrPluginDenied), errors.Is(err, ErrExternalDisabled), errors.Is(err, ErrLocalBuildNotAllowed), errors.Is(err, catalog.ErrCatalogPolicyDenied):
		return 403 // Forbidden — policy rejection
	case errors.Is(err, ErrUnconfiguredRegistry):
		return 403 // Forbidden — the server does not serve that registry
	case errors.Is(err, ErrCatalogConflict):
		return 400 // Bad Request — the dependency's source and catalog contradict
	case errors.Is(err, ErrPluginBusyVersionConflict):
		return 409 // Conflict — active version in use
	case errors.Is(err, ErrPoolFull):
		return 503 // Service Unavailable — capacity exhaustion
	case errors.Is(err, ErrPoolClosed):
		return 503
	case errors.Is(err, context.Canceled):
		return 499 // Client Closed Request
	case errors.Is(err, context.DeadlineExceeded):
		return 504 // Gateway Timeout
	default:
		return 502 // Bad Gateway — upstream plugin failure
	}
}

// entryState represents the lifecycle state of a pool entry.
type entryState int

const (
	entryStarting entryState = iota
	entryReady
	entryDead
)

// poolEntry tracks a single managed plugin process.
type poolEntry struct {
	mu       sync.Mutex
	client   pluginClient
	state    entryState
	lastUsed time.Time
	refCount int32 // atomic; tracks in-flight requests using this plugin
	dep      solution.PluginDependency
	// id is the plugin's derived identity (leaf artifact name + catalog),
	// built via identity.DependencyToPluginIdentity(dep). Unlike dep.Name --
	// which is the raw reference and may be a full OCI reference
	// (registry/namespace/artifact) -- id.Name() is the leaf artifact name that
	// keys the VersionPool's index and store. Read identity from here (not
	// dep.Name) so logs, errors, and registry keys agree with the pool key.
	// Populated by the VersionPool paths; the classic Pool keys by dep.Name and
	// leaves this zero.
	id     pluginIdentity
	result FetchResult
	// registeredProviders holds the provider names this entry successfully
	// registered in the shared registry. Only these names are unregistered
	// on eviction/death — avoids removing providers owned by other plugins.
	registeredProviders []string
	// ready is closed when the entry transitions from entryStarting to
	// entryReady or entryDead, unblocking waiters.
	ready chan struct{}
	// err holds any error from the spawn attempt (only valid after ready is closed).
	err error
	// pendingKill is set when teardown was requested (eviction or death) while
	// the entry still had active references (refCount > 0). The client's
	// providers are unregistered immediately so no new lookups resolve to it,
	// but the process Kill is deferred until the final Release drains the last
	// reference. This prevents tearing down a plugin mid-request.
	pendingKill bool
	// pinned marks startup-preloaded (Adopt) entries so periodic idle eviction
	// sweeps never evict them; Shutdown still tears down all entries cleanly.
	pinned  bool
	version *semver.Version
	// startFailure is the first failure a call reported while the spawn was
	// still running (see deferStartFailure). The spawn retires the entry with it
	// instead of marking the entry ready.
	startFailure error
}

// poolOptions holds Pool configuration.
type poolOptions struct {
	idleTimeout        time.Duration
	maxPlugins         int
	healthInterval     time.Duration
	spawnTimeout       time.Duration    // bounds the whole spawn (fetch+handshake+configure)
	clock              func() time.Time // for testing
	allowedPlugins     map[string]bool  // nil means allow all
	deniedPlugins      *DenyPolicy      // nil means deny none
	disableExternal    bool             // reject all non-adopted plugins
	clientOpts         []ClientOption   // extra options for spawned plugin clients
	sanitizeEnv        bool             // prepend WithSanitizedEnv() on spawn
	baseConfig         ProviderConfig   // host-static config delivered to each pooled provider at load
	clientSpawner      func(path string, opts ...ClientOption) (*Client, error)
	fetchedPluginCheck FetchedPluginCheckFunc
}

// FetchedPluginCheckFunc validates a fetched or cached plugin binary (including
// its resolved catalog provenance) before the pool spawns or acquires it.
type FetchedPluginCheckFunc func(ctx context.Context, dep solution.PluginDependency, res FetchResult) error

type fetchedPluginCheckCtxKey struct{}

// WithFetchedPluginCheck attaches a per-request resolved-plugin validator onto
// ctx so Pool.EnsureAndAcquire and Pool.EnsureProvider enforce catalog-aware
// provider policy after fetching and before spawning any plugin binary.
func WithFetchedPluginCheck(ctx context.Context, fn func(dep solution.PluginDependency, res FetchResult) error) context.Context {
	if ctx == nil || fn == nil {
		return ctx
	}
	return context.WithValue(ctx, fetchedPluginCheckCtxKey{}, fn)
}

// FetchedPluginCheckFromContext returns any per-request resolved-plugin
// validator stored on ctx, or nil.
func FetchedPluginCheckFromContext(ctx context.Context) func(dep solution.PluginDependency, res FetchResult) error {
	if ctx == nil {
		return nil
	}
	fn, _ := ctx.Value(fetchedPluginCheckCtxKey{}).(func(dep solution.PluginDependency, res FetchResult) error)
	return fn
}

// defaultPoolOptions returns sensible defaults.
func defaultPoolOptions() poolOptions {
	return poolOptions{
		idleTimeout:    5 * time.Minute,
		maxPlugins:     50,
		healthInterval: 30 * time.Second,
		spawnTimeout:   2 * time.Minute,
		clock:          time.Now,
		sanitizeEnv:    true,
	}
}

// PoolOption configures pool behavior.
type PoolOption func(*poolOptions)

// WithIdleTimeout sets how long an unused plugin stays alive before eviction.
// Zero disables idle eviction.
func WithIdleTimeout(d time.Duration) PoolOption {
	return func(o *poolOptions) { o.idleTimeout = d }
}

// WithMaxPlugins sets the maximum number of external plugin processes.
// Zero means unlimited.
func WithMaxPlugins(n int) PoolOption {
	return func(o *poolOptions) { o.maxPlugins = n }
}

// WithHealthCheckInterval sets the background health check frequency.
// Zero disables background checks (health is verified on use).
//
// NOTE: There is no background health checker, by design: the pool learns that
// a plugin is dead from the calls made to it. When a call to run a provider
// (execute, stream, what-if, or dependency extraction) fails because the plugin
// process exited, or because the plugin did not answer before the caller's
// deadline, the pool marks that entry dead, unregisters its providers, and
// kills the process once in-flight calls release it; the next Ensure then
// starts a fresh process. Ping is the only other way an entry is found dead.
// This option only stores the interval and has no effect.
func WithHealthCheckInterval(d time.Duration) PoolOption {
	return func(o *poolOptions) { o.healthInterval = d }
}

// WithSpawnTimeout bounds the entire spawn sequence for a single plugin --
// fetch, process start, gRPC handshake, provider registration, and configure.
// Spawns run under the pool-lifetime context (not the caller's request
// context), so this timeout is the only bound on how long a lazy load may take.
// Zero disables the bound (spawn is limited only by pool shutdown).
func WithSpawnTimeout(d time.Duration) PoolOption {
	return func(o *poolOptions) { o.spawnTimeout = d }
}

// withClock overrides the time source (for testing).
func withClock(fn func() time.Time) PoolOption {
	return func(o *poolOptions) { o.clock = fn }
}

// WithAllowedPlugins restricts which external plugins may be loaded via
// Ensure. Plugins not in this list are rejected with ErrPluginNotAllowed.
// A nil or empty list means all plugins are allowed (no restriction).
// Adopted (pre-loaded) plugins bypass this check.
func WithAllowedPlugins(names []string) PoolOption {
	return func(o *poolOptions) {
		if len(names) == 0 {
			o.allowedPlugins = nil
			return
		}
		o.allowedPlugins = make(map[string]bool, len(names))
		for _, n := range names {
			o.allowedPlugins[n] = true
		}
	}
}

// WithDeniedPlugins sets a DenyPolicy enforced across Ensure and EnsureAndAcquire.
// Denied plugins fail with ErrPluginDenied even if AllowExternal is true or an
// entry was adopted.
func WithDeniedPlugins(policy *DenyPolicy) PoolOption {
	return func(o *poolOptions) {
		o.deniedPlugins = policy
	}
}

// WithDisableExternal rejects all plugin load attempts via Ensure.
// Only pre-loaded (Adopt) plugins are usable. This is the safe default
// for API server deployments.
func WithDisableExternal(disabled bool) PoolOption {
	return func(o *poolOptions) { o.disableExternal = disabled }
}

// WithClientOptions sets additional ClientOption values that are passed to
// every plugin client spawned by the pool. Use this to inject host-side
// dependencies such as auth registries (via WithHostDeps).
func WithClientOptions(opts ...ClientOption) PoolOption {
	return func(o *poolOptions) { o.clientOpts = append(o.clientOpts, opts...) }
}

// WithClientSpawner overrides how the pool launches plugin clients from a
// resolved binary path. When nil (the default), NewClient is used. Intended for
// tests that back pooled providers with in-process ProviderPlugin mocks.
func WithClientSpawner(fn func(path string, opts ...ClientOption) (*Client, error)) PoolOption {
	return func(o *poolOptions) { o.clientSpawner = fn }
}

// WithFetchedPluginValidator configures a dynamic resolved-plugin policy check
// evaluated after fetch/cache resolution and before spawning or reusing any
// pooled plugin process (including across configuration reloads).
func WithFetchedPluginValidator(fn FetchedPluginCheckFunc) PoolOption {
	return func(o *poolOptions) { o.fetchedPluginCheck = fn }
}

// NewClientFromPlugin wraps an in-process ProviderPlugin implementation in a
// Client without starting a subprocess. Intended for unit tests.
func NewClientFromPlugin(impl ProviderPlugin, name string) *Client {
	return &Client{plugin: impl, name: name}
}

// WithSanitizeEnv controls whether spawned plugin clients get a sanitized
// environment (true) or inherit the host environment (false). Defaults to true.
// API server deployments should use true; MCP interactive sessions may use
// false so plugins can access host credentials (SSH_AUTH_SOCK, tokens, etc.).
func WithSanitizeEnv(sanitize bool) PoolOption {
	return func(o *poolOptions) { o.sanitizeEnv = sanitize }
}

// WithBaseProviderConfig sets the host-static ProviderConfig delivered to every
// pooled provider via the one-time ConfigureProvider call at load. Use it to
// carry host runtime metadata (build info, entrypoint, command, args) and the
// binary name into long-lived pool-mode hosts so plugins that read
// ProviderConfig.Settings behave the same as under one-shot per-call hosts.
//
// The config must contain only host-static data (constant for the pool's
// lifetime). Per-solution values vary per request and are delivered on the
// per-execution path instead, never re-configured on the shared wrapper.
//
// The cfg.Settings map is cloned so the long-lived pool never shares the
// caller's map reference; a caller mutating its map afterward cannot race with
// or alter what pooled providers observe.
func WithBaseProviderConfig(cfg ProviderConfig) PoolOption {
	return func(o *poolOptions) { o.baseConfig = cloneProviderConfig(cfg) }
}

// cloneProviderConfig returns a copy of cfg with its Settings map deep-cloned so
// the pool never shares mutable references with the caller in either direction.
// Both the map and each json.RawMessage ([]byte) value are copied, so a caller
// mutating its map entries -- or the bytes of a value returned by
// BaseProviderConfig -- cannot race with or alter what pooled providers observe.
func cloneProviderConfig(cfg ProviderConfig) ProviderConfig {
	if cfg.Settings == nil {
		return cfg
	}
	settings := make(map[string]json.RawMessage, len(cfg.Settings))
	for k, v := range cfg.Settings {
		settings[k] = append(json.RawMessage(nil), v...)
	}
	cfg.Settings = settings
	return cfg
}

// PoolStats holds pool metrics.
type PoolStats struct {
	Active  int // Entries with refCount > 0
	Idle    int // Entries in ready state with refCount == 0
	Dead    int // Entries that crashed and await eviction or re-spawn
	Total   int // All entries
	Evicted int // Cumulative evictions since pool creation
}

// Pool manages shared, long-lived plugin processes with lazy initialization
// and idle eviction. It is safe for concurrent use.
//
// Official providers pre-loaded at startup can be added via Adopt; external
// plugins declared in bundle.plugins are loaded on-demand via Ensure.
//
// The pool owns a lifetime context (derived from the context passed to
// NewPool). All long-lived plugin setup -- fetching binaries, starting
// processes, registering provider wrappers, and configuring them -- runs under
// this context, NOT the per-request context that happened to trigger the lazy
// load. This ensures a registered wrapper is never backed by a client whose
// initialization context died with a transient request. Per-request contexts
// scope only per-operation Execute/ExecuteStream calls.
type Pool struct {
	mu                  sync.Mutex
	entries             map[string]*poolEntry                // keyed by plugin name
	providerOwners      map[string]solution.PluginDependency // provider name -> owning plugin dependency
	knownEntryProviders map[string][]string                  // plugin name -> all provider names ever registered
	fetcher             *Fetcher
	registry            *provider.Registry
	opts                poolOptions
	closed              bool
	evicted             int
	stopOnce            sync.Once
	stop                chan struct{}
	logger              logr.Logger

	// ctx is the pool-lifetime context; cancel tears it down on Shutdown.
	// Long-lived plugin setup (spawn) derives its context from ctx so request
	// cancellation cannot invalidate a registered wrapper.
	ctx    context.Context
	cancel context.CancelFunc
}

// NewPool creates a plugin pool backed by the given fetcher and registry.
// The fetcher may be nil if only Adopt (pre-loaded) plugins are used.
//
// ctx is the pool-lifetime context: it governs the background eviction loop and
// all long-lived plugin initialization. Pass a long-lived context (e.g. the
// server context) so plugin loads survive individual requests; the pool
// cancels its derived child context on Shutdown. A nil ctx defaults to
// context.Background().
func NewPool(ctx context.Context, fetcher *Fetcher, registry *provider.Registry, logger logr.Logger, opts ...PoolOption) *Pool {
	o := defaultPoolOptions()
	for _, opt := range opts {
		opt(&o)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	// cancel is retained in p.cancel and invoked by Shutdown; gosec cannot see
	// the deferred ownership transfer across the struct field.
	poolCtx, cancel := context.WithCancel(ctx) //nolint:gosec // G118: cancel stored in p.cancel, called by Shutdown
	p := &Pool{
		entries:             make(map[string]*poolEntry),
		providerOwners:      make(map[string]solution.PluginDependency),
		knownEntryProviders: make(map[string][]string),
		fetcher:             fetcher,
		registry:            registry,
		opts:                o,
		stop:                make(chan struct{}),
		logger:              logger,
		ctx:                 poolCtx,
		cancel:              cancel,
	}
	if o.idleTimeout > 0 {
		go p.evictionLoop()
	}
	return p
}

// Adopt registers an already-running plugin client into the pool so that its
// lifecycle (shutdown, explicit eviction) is managed by the pool. Startup-adopted
// entries are marked pinned so periodic idle eviction sweeps never reap them.
//
// The pool owns the client from the moment it is handed over. If the pool is
// already closed it cannot manage the client, and nothing else holds a
// reference to stop it, so the client is killed rather than left running.
func (p *Pool) Adopt(name string, client *Client, dep solution.PluginDependency, registeredProviders []string) {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		// Kill can block while the process exits, so it runs outside the lock.
		client.Kill()
		return
	}
	defer p.mu.Unlock()
	ready := make(chan struct{})
	close(ready)
	entry := &poolEntry{
		client:              client,
		state:               entryReady,
		lastUsed:            p.opts.clock(),
		dep:                 dep,
		registeredProviders: registeredProviders,
		ready:               ready,
		pinned:              true,
	}
	p.entries[name] = entry
	// An adopted plugin has no spawn recipe, so when its process dies the pool
	// unregisters its providers and does not restart it by itself.
	observeFailures(client, p.callFailureHook(name, entry))
}

// Ensure guarantees that all plugins in deps are running and registered in
// the provider registry. For plugins already in the pool and healthy, this
// is a no-op. For new plugins, it fetches, spawns, and registers them.
func (p *Pool) Ensure(ctx context.Context, deps []solution.PluginDependency) error {
	for _, dep := range deps {
		if dep.Kind != solution.PluginKindProvider {
			continue
		}
		if _, err := p.ensureOne(ctx, dep, false); err != nil {
			return err
		}
	}
	return nil
}

// EnsureAndAcquire ensures all plugins are available and acquires them
// (increments their refcounts), preventing idle eviction for the duration
// of the caller's work. The returned Acquisition must be released when the
// caller is done using the plugins (typically via defer). Pool keeps one
// version per local name, so Acquisition.Deps is an unmodified copy of deps.
//
// Acquisition happens atomically with readiness validation (under the entry
// lock), closing the window where a just-readied plugin could be evicted or
// torn down before the caller records its reference.
func (p *Pool) EnsureAndAcquire(ctx context.Context, deps []solution.PluginDependency) (*Acquisition, error) {
	var acquired []string
	for _, dep := range deps {
		if dep.Kind != solution.PluginKindProvider {
			continue
		}
		ok, eErr := p.ensureOne(ctx, dep, true)
		if eErr != nil {
			// Release anything already acquired before returning the error.
			for _, name := range acquired {
				p.Release(name)
			}
			return nil, eErr
		}
		if ok {
			acquired = append(acquired, dep.LocalName())
		}
	}

	return NewAcquisition(slices.Clone(deps), func() {
		for _, name := range acquired {
			p.Release(name)
		}
	}), nil
}

// maxEnsureAttempts bounds version-swap/eviction retries under heavy contention
// so Ensure never spins indefinitely or falls back to an unchecked version.
const maxEnsureAttempts = 8

// ensureOne handles a single plugin dependency. When acquire is true, a
// reference is atomically taken on the ready entry (under the entry lock) so
// eviction cannot tear it down before the caller records the reference; the
// returned bool reports whether a reference was actually taken (false for
// builtins/pre-registered providers that are not pool-managed).
// SetFetchedPluginValidator installs or updates the pool-wide resolved-plugin
// policy validator evaluated before spawning or reusing pooled plugin entries.
func (p *Pool) SetFetchedPluginValidator(fn FetchedPluginCheckFunc) {
	if p == nil {
		return
	}
	p.mu.Lock()
	p.opts.fetchedPluginCheck = fn
	p.mu.Unlock()
}

func (p *Pool) fetchedPluginValidator() FetchedPluginCheckFunc {
	if p == nil {
		return nil
	}
	p.mu.Lock()
	fn := p.opts.fetchedPluginCheck
	p.mu.Unlock()
	return fn
}

func (p *Pool) hasCatalogIndexRestrictions(reqCtx context.Context) bool {
	if p != nil && p.fetcher != nil && p.fetcher.catalogIndex != nil &&
		(p.fetcher.catalogIndex.HasAllowlist() || p.fetcher.catalogIndex.HasPluginPolicies()) {
		return true
	}
	if reqCtx != nil {
		if ctxIdx := catalogindex.FromContext(reqCtx); ctxIdx != nil &&
			(ctxIdx.HasAllowlist() || ctxIdx.HasPluginPolicies()) {
			return true
		}
	}
	return false
}

func (p *Pool) checkCatalogIndexPolicy(reqCtx context.Context, dep solution.PluginDependency, res FetchResult) error {
	return checkCatalogIndexPolicy(reqCtx, p.poolFetcher(), dep, res)
}

// checkCatalogIndexPolicy enforces the catalog allowlist and per-catalog
// plugin policies from f's catalog index and any index on reqCtx.
func checkCatalogIndexPolicy(reqCtx context.Context, f *Fetcher, dep solution.PluginDependency, res FetchResult) error {
	artifact := res.Name
	if artifact == "" {
		artifact = dep.ArtifactName()
	}
	cat := res.Catalog
	if cat == "" {
		cat = dep.CatalogName()
	}
	checkIdx := func(idx *catalogindex.Index) error {
		if err := checkIndexPolicy(idx, cat, artifact); err != nil {
			return fmt.Errorf("plugin %q: %w: %w", dep.DisplayName(), ErrPluginNotAllowed, err)
		}
		return nil
	}
	if f != nil {
		if err := checkIdx(f.catalogIndex); err != nil {
			return err
		}
	}
	if reqCtx != nil {
		if err := checkIdx(catalogindex.FromContext(reqCtx)); err != nil {
			return err
		}
	}
	return nil
}

func (p *Pool) candidateSelectionContext(baseCtx, reqCtx context.Context) context.Context {
	out := baseCtx
	if out == nil {
		out = context.Background()
	}
	if reqCtx != nil {
		if idx := catalogindex.FromContext(reqCtx); idx != nil {
			out = catalogindex.WithIndex(out, idx)
		}
	}
	if p != nil && (p.fetchedPluginValidator() != nil || FetchedPluginCheckFromContext(reqCtx) != nil || p.hasCatalogIndexRestrictions(reqCtx)) {
		evalCtx := reqCtx
		if evalCtx == nil {
			evalCtx = out
		}
		out = WithFetchedPluginCheck(out, func(dep solution.PluginDependency, res FetchResult) error {
			return p.evaluateFetchedPolicy(evalCtx, dep, res)
		})
	}
	return out
}

func (p *Pool) evaluateFetchedPolicy(reqCtx context.Context, dep solution.PluginDependency, res FetchResult) error {
	if err := p.checkCatalogIndexPolicy(reqCtx, dep, res); err != nil {
		return err
	}
	if poolFn := p.fetchedPluginValidator(); poolFn != nil {
		if err := poolFn(reqCtx, dep, res); err != nil {
			return err
		}
	}
	if ctxFn := FetchedPluginCheckFromContext(reqCtx); ctxFn != nil {
		if err := ctxFn(dep, res); err != nil {
			return err
		}
	}
	return nil
}

func (p *Pool) checkReadyEntryFetchedPolicy(reqCtx context.Context, entry *poolEntry, reqDep solution.PluginDependency) error {
	if entry == nil {
		return nil
	}
	if p.fetchedPluginValidator() == nil && FetchedPluginCheckFromContext(reqCtx) == nil && !p.hasCatalogIndexRestrictions(reqCtx) {
		return nil
	}
	entry.mu.Lock()
	state := entry.state
	entryDep := entry.dep
	entryRes := entry.result
	entry.mu.Unlock()
	if state != entryReady {
		return nil
	}
	checkDep := reqDep
	if checkDep.LocalName() == "" && checkDep.ArtifactName() == "" && !checkDep.HasRegistry() {
		checkDep = entryDep
	} else if checkDep.Catalog == "" && entryDep.Catalog != "" {
		checkDep.Catalog = entryDep.Catalog
	}
	if entryRes.Name == "" {
		entryRes.Name = entryDep.ArtifactName()
	}
	if entryRes.Catalog == "" {
		entryRes.Catalog = entryDep.CatalogName()
	}
	if entryRes.Kind == "" {
		entryRes.Kind = solution.PluginKindProvider
	}
	return p.evaluateFetchedPolicy(reqCtx, checkDep, entryRes)
}

func (p *Pool) isEntryDenied(entry *poolEntry, reqDep solution.PluginDependency, localName string) bool {
	if p.opts.deniedPlugins == nil || entry == nil {
		return false
	}
	entry.mu.Lock()
	resCat := entry.result.Catalog
	resName := entry.result.Name
	entryCat := entry.dep.CatalogName()
	entryArt := entry.dep.ArtifactName()
	if entryCat == "" {
		if idx := strings.IndexByte(entryArt, '/'); idx > 0 && idx < len(entryArt)-1 {
			entryCat = entryArt[:idx]
			entryArt = entryArt[idx+1:]
		}
	}
	entry.mu.Unlock()
	for _, cat := range []string{resCat, entryCat, reqDep.CatalogName()} {
		if cat == "" {
			continue
		}
		for _, candidate := range []string{resName, entryArt, reqDep.ArtifactName(), localName} {
			if candidate != "" && p.opts.deniedPlugins.IsDenied(cat, candidate) {
				return true
			}
		}
	}
	return false
}

func (p *Pool) ensureOne(ctx context.Context, dep solution.PluginDependency, acquire bool) (bool, error) {
	name := dep.LocalName()
	if p.opts.deniedPlugins.IsDenied(dep.CatalogName(), dep.ArtifactName()) || p.opts.deniedPlugins.IsDenied(dep.CatalogName(), name) {
		return false, fmt.Errorf("plugin %q: %w", dep.DisplayName(), ErrPluginDenied)
	}

	for range maxEnsureAttempts {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		p.mu.Lock()
		if p.closed {
			p.mu.Unlock()
			return false, ErrPoolClosed
		}

		entry, ok := p.entries[name]
		if !ok {
			acq, err := p.spawnLocked(ctx, name, dep, acquire, nil)
			if errors.Is(err, errEntryEvictedIdle) {
				continue
			}
			return acq, err
		}
		if p.isEntryDenied(entry, dep, name) {
			p.mu.Unlock()
			return false, fmt.Errorf("plugin %q: %w", dep.DisplayName(), ErrPluginDenied)
		}

		entry.mu.Lock()
		state := entry.state
		loadedVer := entry.result.Version
		entry.mu.Unlock()

		// If another caller is currently spawning this plugin and a fetcher is
		// configured, wait for spawn completion and re-check version freshness
		// before acquiring so an incompatible version pin is never silently served.
		if state == entryStarting && p.fetcher != nil {
			p.mu.Unlock()
			select {
			case <-entry.ready:
				continue
			case <-ctx.Done():
				return false, ctx.Err()
			}
		}

		if state == entryReady {
			p.mu.Unlock()
			if polErr := p.checkReadyEntryFetchedPolicy(ctx, entry, dep); polErr != nil {
				_ = p.EvictIfIdle(name)
				return false, polErr
			}
			p.mu.Lock()
			if p.closed {
				p.mu.Unlock()
				return false, ErrPoolClosed
			}
			if p.entries[name] != entry {
				p.mu.Unlock()
				continue
			}
		}

		// Pre-loaded Adopt entries (loadedVer == ""), nil-fetcher pools, and
		// dead entries skip cache/version freshness checks.
		if state != entryReady || loadedVer == "" || p.fetcher == nil {
			p.mu.Unlock()
			acq, err := p.waitForEntry(ctx, name, dep, entry, acquire)
			if errors.Is(err, errEntryEvictedIdle) {
				continue
			}
			return acq, err
		}
		p.mu.Unlock()

		stale, versionConflict := p.checkEntryStale(ctx, dep, loadedVer)
		if !stale {
			if polErr := p.checkReadyEntryFetchedPolicy(ctx, entry, dep); polErr != nil {
				_ = p.EvictIfIdle(name)
				return false, polErr
			}
			p.mu.Lock()
			if p.closed {
				p.mu.Unlock()
				return false, ErrPoolClosed
			}
			cur, stillThere := p.entries[name]
			if !stillThere {
				acq, err := p.spawnLocked(ctx, name, dep, acquire, nil)
				if errors.Is(err, errEntryEvictedIdle) {
					continue
				}
				return acq, err
			}
			if cur != entry {
				p.mu.Unlock()
				select {
				case <-cur.ready:
					continue
				case <-ctx.Done():
					return false, ctx.Err()
				}
			}
			if p.isEntryDenied(cur, dep, name) {
				p.mu.Unlock()
				return false, fmt.Errorf("plugin %q: %w", dep.DisplayName(), ErrPluginDenied)
			}
			cur.mu.Lock()
			if cur.state == entryReady {
				cur.lastUsed = p.opts.clock()
				if acquire {
					atomic.AddInt32(&cur.refCount, 1)
				}
				cur.mu.Unlock()
				p.mu.Unlock()
				return acquire, nil
			}
			cur.mu.Unlock()
			p.mu.Unlock()
			acq, err := p.waitForEntry(ctx, name, dep, cur, acquire)
			if errors.Is(err, errEntryEvictedIdle) {
				continue
			}
			return acq, err
		}

		p.mu.Lock()
		if p.closed {
			p.mu.Unlock()
			return false, ErrPoolClosed
		}
		cur, stillThere := p.entries[name]
		if !stillThere {
			acq, err := p.spawnLocked(ctx, name, dep, acquire, nil)
			if errors.Is(err, errEntryEvictedIdle) {
				continue
			}
			return acq, err
		}
		if cur != entry {
			p.mu.Unlock()
			select {
			case <-cur.ready:
				continue
			case <-ctx.Done():
				return false, ctx.Err()
			}
		}

		cur.mu.Lock()
		refs := atomic.LoadInt32(&cur.refCount)
		curState := cur.state
		curVer := cur.result.Version
		if curState == entryReady && refs == 0 {
			registered := cur.registeredProviders
			curDep := cur.dep
			cur.registeredProviders = nil
			cur.state = entryDead
			cur.err = errEntryEvictedIdle
			cur.mu.Unlock()
			p.recordEntryProvidersLocked(name, curDep, registered, false)
			delete(p.entries, name)
			p.evicted++
			p.unregisterProviders(registered)
			acq, err := p.spawnLocked(ctx, name, dep, acquire, cur)
			if errors.Is(err, errEntryEvictedIdle) {
				continue
			}
			return acq, err
		}
		cur.mu.Unlock()
		p.mu.Unlock()

		if curState == entryReady && refs > 0 && versionConflict {
			return false, fmt.Errorf("plugin %q is active at version %s (requested %s): %w",
				dep.DisplayName(), curVer, dep.Version, ErrPluginBusyVersionConflict)
		}
		acq, err := p.waitForEntry(ctx, name, dep, cur, acquire)
		if errors.Is(err, errEntryEvictedIdle) {
			continue
		}
		return acq, err
	}

	return false, fmt.Errorf("plugin %q: concurrent pool state changed repeatedly during acquisition", dep.DisplayName())
}

// spawnLocked validates pool policy and capacity, inserts an entryStarting
// placeholder under p.mu, unlocks p.mu, tears down any replaced idle entry,
// starts the background spawn, and waits for readiness. Callers must hold p.mu.
func (p *Pool) spawnLocked(ctx context.Context, name string, dep solution.PluginDependency, acquire bool, replaced *poolEntry) (bool, error) {
	// Check if already registered (builtin or pre-loaded without Adopt)
	if p.registry.Has(name) {
		p.mu.Unlock()
		if replaced != nil {
			p.teardownEntry(replaced)
		}
		return false, nil
	}

	// Security: reject if external plugins are disabled entirely.
	if p.opts.disableExternal {
		p.mu.Unlock()
		if replaced != nil {
			p.teardownEntry(replaced)
		}
		return false, fmt.Errorf("plugin %q: %w", dep.DisplayName(), ErrExternalDisabled)
	}

	// Security: reject if allowlist is configured and plugin is not on it.
	if !isAllowedByPoolMap(p.opts.allowedPlugins, dep, name) {
		p.mu.Unlock()
		if replaced != nil {
			p.teardownEntry(replaced)
		}
		return false, fmt.Errorf("plugin %q: %w", dep.DisplayName(), ErrPluginNotAllowed)
	}

	// Capacity check
	if p.opts.maxPlugins > 0 && len(p.entries) >= p.opts.maxPlugins {
		p.mu.Unlock()
		if replaced != nil {
			p.teardownEntry(replaced)
		}
		return false, fmt.Errorf("plugin %q: %w", dep.DisplayName(), ErrPoolFull)
	}

	// Create a placeholder entry; the spawn runs in the background under the
	// pool-lifetime context (not the caller's request context) so a cancelled
	// or short-lived request cannot invalidate a registered plugin wrapper.
	entry := &poolEntry{
		state: entryStarting,
		dep:   dep,
		ready: make(chan struct{}),
	}
	p.entries[name] = entry
	p.mu.Unlock()

	if replaced != nil {
		p.teardownEntry(replaced)
	}

	spawnCtx, cancel := p.newSpawnContext()
	reqCtx := context.WithoutCancel(ctx)
	spawnCtx = p.candidateSelectionContext(spawnCtx, reqCtx)
	go p.spawn(spawnCtx, reqCtx, entry, cancel)

	return p.waitForEntry(ctx, name, dep, entry, acquire)
}

// checkEntryStale reports whether a ready pooled plugin at loadedVer should be
// replaced for dep, and whether an inability to replace it while active
// (refCount > 0) is a hard version conflict rather than a best-effort refresh.
func (p *Pool) checkEntryStale(ctx context.Context, dep solution.PluginDependency, loadedVer string) (stale, versionConflict bool) {
	if loadedVer == "" || p.fetcher == nil {
		return false, false
	}
	constraint := dep.VersionConstraint()
	if !isOpenVersionConstraint(constraint) {
		if exactVer, exact := exactSemverSelector(constraint); exact {
			if exactVer != loadedVer {
				return true, true
			}
			return false, false
		}
		satisfies, err := cachedVersionSatisfies(constraint, loadedVer, catalog.IncludePreReleaseFromContext(ctx))
		if err != nil || !satisfies {
			return true, true
		}
	}

	if preferredVer, ok := p.preferredLocalVersion(ctx, dep); ok && preferredVer != loadedVer {
		return true, false
	}
	return false, false
}

// preferredLocalVersion mirrors Fetcher.resolveFromCatalog's non-network
// selection order (local-build shadow check followed by tryCachedAcrossCatalogs
// with offlineFallback=false) so checkEntryStale and Pool.spawn agree on which
// cached version would be started without network I/O.
func (p *Pool) preferredLocalVersion(ctx context.Context, dep solution.PluginDependency) (string, bool) {
	if p.fetcher == nil || !p.fetcher.cacheReadsAllowed() {
		return "", false
	}
	selCtx := p.candidateSelectionContext(ctx, ctx)
	bound, err := p.fetcher.bindCatalog(dep)
	if err != nil {
		return "", false
	}
	kind := pluginKindToArtifactKind(bound.PluginKind())
	if p.fetcher.localBuildShadows(selCtx, bound, kind) {
		info, lErr := p.fetcher.resolveCatalogPlugin(selCtx, kind, bound.ArtifactName(), bound.VersionConstraint(), catalog.LocalCatalogName)
		if lErr == nil && info.Reference.Version != nil && info.Reference.Version.String() != "" {
			return info.Reference.Version.String(), true
		}
		return "", false
	}
	cached, ok, _ := p.fetcher.tryCachedAcrossCatalogs(selCtx, bound, false)
	if cached.Release != nil {
		cached.Release()
	}
	if ok && cached.Version != "" {
		return cached.Version, true
	}
	return "", false
}

func isAllowedByPoolMap(allowed map[string]bool, dep solution.PluginDependency, localName string) bool {
	if allowed == nil {
		return true
	}
	if allowed[localName] || allowed[dep.ArtifactName()] {
		return true
	}
	cat := dep.CatalogName()
	if cat == "" {
		cat = "official"
	}
	for entry, ok := range allowed {
		if !ok || !strings.Contains(entry, "/") {
			continue
		}
		ap := AllowedPlugin(entry)
		if strings.EqualFold(ap.Catalog(), cat) &&
			(ap.IsWildcard() || ap.Plugin() == dep.ArtifactName() || ap.Plugin() == localName) {
			return true
		}
	}
	return false
}

// waitForEntry waits for an entry to become ready (bounded by the caller's
// context), optionally acquiring a reference, and removes the entry if the
// spawn failed so a later Ensure can retry. A context cancellation leaves the
// entry intact -- the background spawn continues under the pool context.
func (p *Pool) waitForEntry(ctx context.Context, name string, reqDep solution.PluginDependency, entry *poolEntry, acquire bool) (bool, error) {
	acquired, err := p.waitAndValidate(ctx, reqDep, entry, acquire)
	if err != nil {
		p.mu.Lock()
		entry.mu.Lock()
		dead := entry.state == entryDead
		refs := atomic.LoadInt32(&entry.refCount)
		var registered []string
		if dead && refs == 0 && p.entries[name] == entry {
			registered = entry.registeredProviders
			entry.registeredProviders = nil
		}
		entry.mu.Unlock()
		// Only remove entries that genuinely failed, are unreferenced, and
		// have not already been replaced at p.entries[name].
		if dead && refs == 0 && p.entries[name] == entry {
			p.unregisterProviders(registered)
			delete(p.entries, name)
			p.mu.Unlock()
			p.teardownEntry(entry)
		} else {
			p.mu.Unlock()
		}
	}
	return acquired, err
}

// newSpawnContext derives a context for a background spawn from the pool
// lifetime context, bounded by the configured spawn timeout. It is fully
// decoupled from any request context so request cancellation cannot abort a
// plugin load in progress; the pool context (cancelled on Shutdown) and the
// spawn timeout are the only bounds.
func (p *Pool) newSpawnContext() (context.Context, context.CancelFunc) {
	if p.opts.spawnTimeout > 0 {
		return context.WithTimeout(p.ctx, p.opts.spawnTimeout)
	}
	return context.WithCancel(p.ctx)
}

// waitAndValidate waits for an entry to become ready and checks health. When
// acquire is true and the entry is ready, a reference is taken under the entry
// lock (atomic with the readiness check) and the returned bool is true.
func (p *Pool) waitAndValidate(ctx context.Context, reqDep solution.PluginDependency, entry *poolEntry, acquire bool) (bool, error) {
	// Wait for entry to be ready (handles concurrent Ensure for same plugin).
	select {
	case <-entry.ready:
	case <-ctx.Done():
		return false, ctx.Err()
	}

	if polErr := p.checkReadyEntryFetchedPolicy(ctx, entry, reqDep); polErr != nil {
		return false, polErr
	}

	entry.mu.Lock()
	defer entry.mu.Unlock()

	if entry.state == entryDead {
		// Dead entries will be re-spawned on next Ensure after eviction.
		return false, fmt.Errorf("plugin %q is dead: %w", entry.dep.DisplayName(), entry.err)
	}

	// Touch last-used time
	entry.lastUsed = p.opts.clock()
	if acquire {
		atomic.AddInt32(&entry.refCount, 1)
		return true, nil
	}
	return false, nil
}

// buildSpawnClientOpts builds the ClientOption slice used when spawning a
// plugin process. When sanitize is true, WithSanitizedEnv() is prepended.
func buildSpawnClientOpts(sanitize bool, extraOpts []ClientOption) []ClientOption {
	if sanitize {
		return slices.Concat([]ClientOption{WithSanitizedEnv()}, extraOpts)
	}
	if len(extraOpts) == 0 {
		return nil
	}
	opts := make([]ClientOption, len(extraOpts))
	copy(opts, extraOpts)
	return opts
}

// spawn fetches and starts a plugin, updating the entry state. It runs in a
// background goroutine under a pool-derived context; cancel releases that
// context when the spawn completes.
func (p *Pool) spawn(ctx, reqCtx context.Context, entry *poolEntry, cancel context.CancelFunc) {
	defer cancel()
	defer close(entry.ready)

	if p.fetcher == nil {
		entry.failWith(errors.New("plugin fetcher not available"))
		return
	}

	// Fetch binary
	results, err := p.fetcher.FetchPlugins(ctx, []solution.PluginDependency{entry.dep}, nil)
	// Release cache pins — placed before error check so partial results
	// are released on failure. After exec, the OS has the binary mapped
	// in memory so the on-disk file can be safely evicted by the LRU cache.
	defer func() {
		for i := range results {
			if results[i].Release != nil {
				results[i].Release()
			}
		}
	}()
	if err != nil {
		entry.failWith(fmt.Errorf("fetching: %w", err))
		return
	}

	if len(results) == 0 {
		entry.failWith(errors.New("no fetch results returned"))
		return
	}

	result := results[0]
	if wantCat := entry.dep.CatalogName(); wantCat != "" {
		if result.Catalog == "" && !result.FromCache {
			entry.failWith(fmt.Errorf("plugin %q resolved without catalog provenance (expected %q): %w", entry.dep.DisplayName(), wantCat, ErrPluginNotAllowed))
			return
		}
		if result.Catalog != "" && !strings.EqualFold(result.Catalog, wantCat) {
			entry.failWith(fmt.Errorf("plugin %q resolved from catalog %q instead of %q: %w", entry.dep.DisplayName(), result.Catalog, wantCat, ErrPluginNotAllowed))
			return
		}
	}
	if result.Catalog != "" && (p.opts.deniedPlugins.IsDenied(result.Catalog, result.Name) ||
		p.opts.deniedPlugins.IsDenied(result.Catalog, entry.dep.ArtifactName()) ||
		p.opts.deniedPlugins.IsDenied(result.Catalog, entry.dep.LocalName())) {
		entry.failWith(fmt.Errorf("plugin %q from catalog %q: %w", entry.dep.DisplayName(), result.Catalog, ErrPluginDenied))
		return
	}
	if result.Catalog != "" && !isAllowedByPoolMap(p.opts.allowedPlugins, solution.PluginDependency{
		Name:    result.Name,
		Catalog: result.Catalog,
		Kind:    result.Kind,
	}, entry.dep.LocalName()) {
		entry.failWith(fmt.Errorf("plugin %q from catalog %q: %w", entry.dep.DisplayName(), result.Catalog, ErrPluginNotAllowed))
		return
	}
	if polErr := p.evaluateFetchedPolicy(reqCtx, entry.dep, result); polErr != nil {
		entry.failWith(polErr)
		return
	}

	// Spawn client, optionally sanitizing the environment.
	clientOpts := buildSpawnClientOpts(p.opts.sanitizeEnv, p.opts.clientOpts)
	spawner := NewClient
	if p.opts.clientSpawner != nil {
		spawner = p.opts.clientSpawner
	}
	client, err := spawner(result.Path, clientOpts...)
	if err != nil {
		entry.failWith(fmt.Errorf("starting process: %w", err))
		return
	}

	// Register providers into the shared registry
	providers, err := client.GetProviders(ctx)
	if err != nil {
		client.Kill()
		entry.failWith(fmt.Errorf("getting providers: %w", err))
		return
	}

	// The hook goes in before the first provider is registered: from then on a
	// request can look the provider up, and a call of its that fails must be
	// seen. While the entry is still starting the hook only records the
	// failure; the finalization below retires the entry with it.
	observeFailures(client, p.callFailureHook(entry.dep.LocalName(), entry))

	var registered []string
	entrySrc := poolEntrySource(result, entry.dep)
	for _, provName := range providers {
		wrapper, wErr := NewProviderWrapper(client, provName,
			WithContext(ctx),
			WithFetchedProvenance(result.Version, entrySrc),
		)
		if wErr != nil {
			p.logger.V(1).Info("failed to create provider wrapper",
				"plugin", entry.dep.DisplayName(), "provider", provName, "error", wErr)
			continue
		}
		if rErr := p.registry.Register(WrapAPISandboxedProvider(wrapper)); rErr != nil {
			p.logger.V(1).Info("provider not registered (name taken)",
				"plugin", entry.dep.DisplayName(), "provider", provName, "error", rErr)
			continue
		}
		// Configure the provider so the plugin receives the host service ID.
		// Without this call, the plugin cannot dial back to the host for auth
		// tokens or other host services. The base config also carries
		// host-static runtime metadata (build info, entrypoint, command, args)
		// so pooled plugins that read ProviderConfig.Settings match per-call
		// hosts; it is empty by default.
		//
		// This lockless read of p.opts.baseConfig is race-free: baseConfig is
		// frozen once any entry exists -- SetBaseProviderConfigIfAbsent refuses
		// to mutate it when len(p.entries) > 0, and this entry was inserted
		// under p.mu before this spawn goroutine ran.
		if cErr := wrapper.Configure(ctx, p.opts.baseConfig); cErr != nil {
			p.logger.V(1).Info("failed to configure plugin provider",
				"plugin", entry.dep.DisplayName(), "provider", provName, "error", cErr)
		}
		registered = append(registered, provName)
	}

	p.mu.Lock()
	if !p.closed {
		p.recordEntryProvidersLocked(entry.dep.LocalName(), entry.dep, registered, true)
	}
	entry.mu.Lock()
	entry.client = client
	entry.result = result
	entry.registeredProviders = registered
	// A call that failed while the providers were being registered was
	// recorded by the hook. The entry stays in its starting state until it is
	// retired below, so nothing is served from it and no request starts a
	// second spawn alongside this one.
	startFailure := entry.startFailure
	if startFailure == nil {
		entry.state = entryReady
	}
	entry.lastUsed = p.opts.clock()
	entry.mu.Unlock()
	p.mu.Unlock()

	if startFailure != nil {
		p.retire(entry.dep.LocalName(), entry, startFailure)
		return
	}

	p.logger.V(0).Info("plugin loaded into pool",
		"plugin", entry.dep.DisplayName(), "version", result.Version, "providers", providers)
}

// recordEntryProvidersLocked updates the pool's provider ownership and
// cumulative provider-name tables for pluginKey. When pruneMissing is true,
// providers previously owned by pluginKey that are absent from providers are
// removed from active ownership while retained in knownEntryProviders so callers
// can invalidate obsolete cached descriptors. Callers must hold p.mu.
func (p *Pool) recordEntryProvidersLocked(pluginKey string, dep solution.PluginDependency, providers []string, pruneMissing bool) {
	if p.providerOwners == nil || p.knownEntryProviders == nil || pluginKey == "" {
		return
	}
	if pruneMissing {
		for provName, ownerDep := range p.providerOwners {
			if ownerDep.LocalName() == pluginKey && !slices.Contains(providers, provName) {
				delete(p.providerOwners, provName)
			}
		}
	}
	known := p.knownEntryProviders[pluginKey]
	for _, provName := range providers {
		p.providerOwners[provName] = dep
		if !slices.Contains(known, provName) {
			known = append(known, provName)
		}
	}
	if len(known) > 0 {
		p.knownEntryProviders[pluginKey] = known
	}
}

// failWith marks the entry as dead with the given error.
func (e *poolEntry) failWith(err error) {
	e.mu.Lock()
	e.state = entryDead
	e.err = err
	e.mu.Unlock()
}

// Has reports whether a plugin with the given name is currently tracked in the pool.
func (p *Pool) Has(name string) bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	_, ok := p.entries[name]
	p.mu.Unlock()
	return ok
}

// DependencyForProvider returns the stored PluginDependency for the pool entry
// that manages providerName, checking active registered providers first,
// preserved ownership across in-progress replacements second, and direct plugin
// entry keys third. Returns (zero, false) when providerName is not pool-managed.
func (p *Pool) DependencyForProvider(providerName string) (solution.PluginDependency, bool) {
	if p == nil || providerName == "" {
		return solution.PluginDependency{}, false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, entry := range p.entries {
		entry.mu.Lock()
		owned := entry.state != entryDead && slices.Contains(entry.registeredProviders, providerName)
		dep := entry.dep
		entry.mu.Unlock()
		if owned {
			return dep, true
		}
	}
	if dep, ok := p.providerOwners[providerName]; ok {
		return dep, true
	}
	if entry, ok := p.entries[providerName]; ok {
		entry.mu.Lock()
		alive := entry.state != entryDead
		dep := entry.dep
		entry.mu.Unlock()
		if alive {
			return dep, true
		}
	}
	return solution.PluginDependency{}, false
}

// ProvenanceForProvider returns the fetched version and catalog/origin source
// for the ready pool entry managing providerName, or ("", "", false) when
// providerName is not backed by a ready pool entry.
func (p *Pool) ProvenanceForProvider(providerName string) (version, source string, ok bool) {
	if p == nil || providerName == "" {
		return "", "", false
	}
	p.mu.Lock()
	var (
		matched bool
		dep     solution.PluginDependency
		res     FetchResult
	)
	for _, entry := range p.entries {
		entry.mu.Lock()
		if entry.state == entryReady && slices.Contains(entry.registeredProviders, providerName) {
			matched = true
			dep = entry.dep
			res = entry.result
		}
		entry.mu.Unlock()
		if matched {
			break
		}
	}
	p.mu.Unlock()
	if !matched {
		return "", "", false
	}
	return res.Version, poolEntrySource(res, dep), true
}

func poolEntrySource(res FetchResult, dep solution.PluginDependency) string {
	switch {
	case res.Catalog != "":
		return res.Catalog
	case dep.CatalogName() != "":
		return dep.CatalogName()
	case dep.Registry() != "":
		return dep.Registry()
	case dep.HasBuilt():
		return "local"
	default:
		return provider.SourcePlugin
	}
}

// ProvidersForPlugin returns all provider names currently or previously
// registered by pluginName so callers can invalidate obsolete descriptor caches
// across version swaps, including providers removed by a newer plugin version.
func (p *Pool) ProvidersForPlugin(pluginName string) []string {
	if p == nil || pluginName == "" {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	out := slices.Clone(p.knownEntryProviders[pluginName])
	if entry, ok := p.entries[pluginName]; ok {
		entry.mu.Lock()
		reg := entry.registeredProviders
		entry.mu.Unlock()
		for _, name := range reg {
			if !slices.Contains(out, name) {
				out = append(out, name)
			}
		}
	}
	return out
}

// EvictIfIdle removes and stops a ready plugin entry when it has zero active
// references (refCount == 0). Returns true when the entry was evicted, or false
// when the plugin is absent, not ready, or actively referenced (refCount > 0).
func (p *Pool) EvictIfIdle(name string) bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	entry, ok := p.entries[name]
	if !ok {
		p.mu.Unlock()
		return false
	}
	entry.mu.Lock()
	if entry.state != entryReady || atomic.LoadInt32(&entry.refCount) != 0 {
		entry.mu.Unlock()
		p.mu.Unlock()
		return false
	}
	registered := entry.registeredProviders
	dep := entry.dep
	entry.registeredProviders = nil
	entry.state = entryDead
	entry.err = errEntryEvictedIdle
	p.recordEntryProvidersLocked(name, dep, registered, false)
	delete(p.entries, name)
	p.evicted++
	p.unregisterProviders(registered)
	entry.mu.Unlock()
	p.mu.Unlock()

	p.teardownEntry(entry)
	p.logger.V(1).Info("evicted idle plugin from pool", "plugin", name)
	return true
}

// Acquire increments the reference count for a plugin, preventing eviction.
// Returns false if the plugin is not in the pool or is dead.
func (p *Pool) Acquire(name string) bool {
	p.mu.Lock()
	entry, ok := p.entries[name]
	p.mu.Unlock()
	if !ok {
		return false
	}
	entry.mu.Lock()
	defer entry.mu.Unlock()
	if entry.state != entryReady {
		return false
	}
	atomic.AddInt32(&entry.refCount, 1)
	entry.lastUsed = p.opts.clock()
	return true
}

// Release decrements the reference count for a plugin. If this drains the last
// reference on an entry whose teardown was deferred (pendingKill), the client is
// killed now.
func (p *Pool) Release(name string) {
	p.mu.Lock()
	entry, ok := p.entries[name]
	p.mu.Unlock()
	if !ok {
		return
	}
	entry.mu.Lock()
	newCount := atomic.AddInt32(&entry.refCount, -1)
	var client pluginClient
	if newCount <= 0 && entry.pendingKill {
		client = entry.client
		entry.client = nil
		entry.pendingKill = false
	}
	retired := newCount <= 0 && entry.state == entryDead
	entry.mu.Unlock()
	if client != nil {
		client.Kill()
	}
	if retired {
		// The entry died while it was in use. With its last reference gone it
		// is dropped, so the next Ensure spawns a replacement.
		p.dropIfDrained(name, entry)
	}
}

// Ping checks if a plugin is alive by issuing a lightweight RPC, and marks the
// entry dead when the RPC fails. Nothing in the pool calls it on a timer.
func (p *Pool) Ping(ctx context.Context, name string) bool {
	p.mu.Lock()
	entry, ok := p.entries[name]
	p.mu.Unlock()
	if !ok {
		return false
	}
	entry.mu.Lock()
	client := entry.client
	state := entry.state
	entry.mu.Unlock()

	if state != entryReady || client == nil {
		return false
	}

	// Use GetProviders as a health probe (lightweight RPC).
	_, err := client.GetProviders(ctx)
	if err != nil {
		p.markDead(name, entry, err)
		return false
	}
	return true
}

// markDead transitions an entry to dead state and unregisters its providers.
// The underlying client is killed immediately if unreferenced, or deferred to
// the final Release if requests are still in flight. Marking an entry that is
// already dead does nothing, so several callers may report one failure.
func (p *Pool) markDead(name string, entry *poolEntry, reason error) {
	entry.mu.Lock()
	if entry.state == entryDead {
		entry.mu.Unlock()
		return
	}
	entry.state = entryDead
	entry.err = reason
	entry.mu.Unlock()

	p.teardownEntry(entry)
	p.logger.V(0).Info("plugin marked dead", "plugin", name, "reason", reason)
}

// teardownEntry unregisters an entry's providers from the shared registry so no
// new lookups resolve to it, then tears down the client. If the entry still has
// active references (refCount > 0), the process Kill is deferred: pendingKill is
// set and the final Release performs the Kill. Otherwise the client is killed
// immediately. Safe to call multiple times.
func (p *Pool) teardownEntry(entry *poolEntry) {
	entry.mu.Lock()
	registered := entry.registeredProviders
	entry.registeredProviders = nil
	client := entry.client
	if client == nil {
		entry.mu.Unlock()
		p.unregisterProviders(registered)
		return
	}
	if atomic.LoadInt32(&entry.refCount) > 0 {
		// Deferred teardown: keep the client so the last Release can kill it,
		// but stop new lookups by unregistering providers now.
		entry.pendingKill = true
		entry.mu.Unlock()
		p.unregisterProviders(registered)
		return
	}
	// No references: safe to kill now. Clear the client to prevent double-kill.
	entry.client = nil
	entry.mu.Unlock()
	p.unregisterProviders(registered)
	client.Kill()
}

// unregisterProviders removes the given provider names from the shared registry.
func (p *Pool) unregisterProviders(names []string) {
	for _, pName := range names {
		p.registry.Unregister(pName)
	}
}

// evictionLoop periodically scans for idle or dead entries and removes them.
func (p *Pool) evictionLoop() {
	ticker := time.NewTicker(p.opts.idleTimeout / 2)
	defer ticker.Stop()

	for {
		select {
		case <-p.stop:
			return
		case <-p.ctx.Done():
			return
		case <-ticker.C:
			p.evict()
		}
	}
}

// evict removes idle and dead entries that have no active references. Entries
// still in use (refCount > 0) are left in place; their teardown is handled by
// the final Release.
func (p *Pool) evict() {
	now := p.opts.clock()
	p.mu.Lock()
	var names []string
	var entries []*poolEntry
	for name, entry := range p.entries {
		entry.mu.Lock()
		refs := atomic.LoadInt32(&entry.refCount)
		idle := !entry.pinned &&
			entry.state == entryReady &&
			refs == 0 &&
			p.opts.idleTimeout > 0 &&
			now.Sub(entry.lastUsed) > p.opts.idleTimeout
		dead := entry.state == entryDead && refs == 0
		if !idle && !dead {
			entry.mu.Unlock()
			continue
		}
		registered := entry.registeredProviders
		dep := entry.dep
		entry.registeredProviders = nil
		if entry.state != entryDead {
			entry.state = entryDead
			entry.err = errEntryEvictedIdle
		}
		entry.mu.Unlock()

		p.recordEntryProvidersLocked(name, dep, registered, false)
		p.unregisterProviders(registered)
		delete(p.entries, name)
		p.evicted++
		names = append(names, name)
		entries = append(entries, entry)
	}
	p.mu.Unlock()

	for i, entry := range entries {
		p.teardownEntry(entry)
		p.logger.V(1).Info("evicted plugin from pool", "plugin", names[i])
	}
}

// Stats returns current pool metrics.
func (p *Pool) Stats() PoolStats {
	p.mu.Lock()
	defer p.mu.Unlock()

	var stats PoolStats
	stats.Total = len(p.entries)
	stats.Evicted = p.evicted

	for _, entry := range p.entries {
		entry.mu.Lock()
		switch entry.state {
		case entryStarting:
			stats.Active++ // starting counts as active (spawn in progress)
		case entryReady:
			if atomic.LoadInt32(&entry.refCount) > 0 {
				stats.Active++
			} else {
				stats.Idle++
			}
		case entryDead:
			stats.Dead++
		}
		entry.mu.Unlock()
	}
	return stats
}

// SanitizeEnv reports whether this pool sanitizes the environment for spawned
// plugin clients. See [WithSanitizeEnv].
func (p *Pool) SanitizeEnv() bool {
	return p.opts.sanitizeEnv
}

// ClientOptsLen returns the number of extra client options configured on the pool.
// This is primarily useful for testing that WithClientOptions was wired correctly.
func (p *Pool) ClientOptsLen() int {
	return len(p.opts.clientOpts)
}

// BaseProviderConfig returns the host-static ProviderConfig delivered to each
// pooled provider at load time. See [WithBaseProviderConfig]. This is primarily
// useful for testing that the base config was wired correctly. The returned
// Settings map is a deep clone (map and value bytes), so callers cannot mutate
// the pool's stored config.
func (p *Pool) BaseProviderConfig() ProviderConfig {
	p.mu.Lock()
	defer p.mu.Unlock()
	return cloneProviderConfig(p.opts.baseConfig)
}

// baseConfigMetadataKey is the ProviderConfig.Settings key under which host
// runtime metadata (including the host entrypoint) is delivered to pooled
// plugins. It mirrors the prepare package's hostMetadataSettingsKey; the value
// must stay in sync, but the packages cannot share a constant without an import
// cycle (prepare imports plugin).
const baseConfigMetadataKey = "metadata"

// BaseEntrypoint returns the host entrypoint (e.g. "cli", "api", "mcp") declared
// in the pool's host-static base ProviderConfig -- that is, the "entrypoint"
// field of Settings["metadata"]. It returns "" when no base config, no metadata
// entry, or no (or malformed) entrypoint is present. Safe for concurrent use.
func (p *Pool) BaseEntrypoint() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return baseEntrypoint(p.opts.baseConfig)
}

// baseEntrypoint extracts the host entrypoint from a base ProviderConfig without
// locking; callers must hold p.mu (or own cfg exclusively).
func baseEntrypoint(cfg ProviderConfig) string {
	raw, ok := cfg.Settings[baseConfigMetadataKey]
	if !ok {
		return ""
	}
	var meta struct {
		Entrypoint string `json:"entrypoint"`
	}
	if err := json.Unmarshal(raw, &meta); err != nil {
		return ""
	}
	return meta.Entrypoint
}

// SetBaseProviderConfigIfAbsent declares the host-static metadata carried by
// cfg (crucially its entrypoint) on the pool's base ProviderConfig, but ONLY IF
// the pool has not yet declared a host entrypoint and no plugin has been loaded
// (or adopted) yet. It is a guarded, one-time escape hatch for a host package
// (e.g. pkg/mcp) to declare the entrypoint it represents on a caller-supplied
// pool without violating the set-once contract of [WithBaseProviderConfig].
//
// It MERGES rather than replaces: cfg's Settings keys are overlaid onto any the
// pool already carried (so an embedder's unrelated settings, e.g. "httpClient",
// are preserved), and cfg.BinaryName is applied only when the pool does not
// already have one. This avoids silently discarding a base config an embedder
// wired for another reason but without an entrypoint.
//
// It is a deliberate no-op (returning false) when the pool already carries an
// entrypoint -- so an embedder or CLI that declared its own entrypoint always
// wins -- or when any plugin has already been loaded, because such a plugin was
// already Configure'd with the previous base config and a late mutation would
// create a configure/execute mismatch. cfg is deep-cloned before merge, and the
// whole operation is mutex-guarded, so it is safe for concurrent use.
//
// Returns true if cfg was applied, false if the call was skipped.
func (p *Pool) SetBaseProviderConfigIfAbsent(cfg ProviderConfig) bool {
	p.mu.Lock()
	defer p.mu.Unlock()

	if p.closed {
		return false
	}
	// A loaded/loading plugin was already configured with the current base
	// config; mutating it now would desync configure- vs execute-time metadata.
	if len(p.entries) > 0 {
		return false
	}
	// Respect any entrypoint the caller already declared (set-once contract).
	if baseEntrypoint(p.opts.baseConfig) != "" {
		return false
	}

	incoming := cloneProviderConfig(cfg)
	merged := p.opts.baseConfig

	// Preserve an already-set binary name; otherwise adopt the incoming one.
	if merged.BinaryName == "" {
		merged.BinaryName = incoming.BinaryName
	}

	// Overlay incoming Settings keys onto any the pool already carried so
	// unrelated embedder settings are never dropped.
	if len(incoming.Settings) > 0 {
		if merged.Settings == nil {
			merged.Settings = make(map[string]json.RawMessage, len(incoming.Settings))
		}
		for k, v := range incoming.Settings {
			merged.Settings[k] = v
		}
	}

	p.opts.baseConfig = merged
	return true
}

// Shutdown kills all managed plugin processes. Called once on server stop.
func (p *Pool) Shutdown() {
	p.stopOnce.Do(func() {
		close(p.stop)
		if p.cancel != nil {
			p.cancel()
		}
	})

	p.mu.Lock()
	p.closed = true
	entries := make(map[string]*poolEntry, len(p.entries))
	for k, v := range p.entries {
		entries[k] = v
	}
	p.entries = make(map[string]*poolEntry)
	p.providerOwners = nil
	p.knownEntryProviders = nil
	p.mu.Unlock()

	for _, entry := range entries {
		entry.mu.Lock()
		registered := entry.registeredProviders
		entry.registeredProviders = nil
		client := entry.client
		entry.client = nil
		entry.mu.Unlock()
		// Unregister providers before killing so the shared registry is not
		// left holding dead-backed wrappers if it outlives the pool.
		p.unregisterProviders(registered)
		if client != nil {
			client.Kill()
		}
	}
}

// apiSandboxedProvider wraps external/official plugin providers ("env" and
// "directory") so API server mode enforces host environment prefix gating and
// per-request workspace path containment before delegating to the plugin.
type apiSandboxedProvider struct {
	provider.Provider
}

func (s *apiSandboxedProvider) ProviderArtifactName() string {
	if s != nil && s.Provider != nil {
		if ap, ok := s.Provider.(interface{ ProviderArtifactName() string }); ok {
			return ap.ProviderArtifactName()
		}
		if d := s.Descriptor(); d != nil {
			return d.Name
		}
	}
	return ""
}

// WrapAPISandboxedProvider wraps p when p is an "env" or "directory" provider
// so runmode.API requests enforce apiServer.sandbox.allowedEnvPrefixes and
// staged workspace path containment. Other providers and already-wrapped
// instances are returned unchanged.
func WrapAPISandboxedProvider(p provider.Provider) provider.Provider {
	if p == nil {
		return nil
	}
	if _, already := p.(*apiSandboxedProvider); already {
		return p
	}
	desc := p.Descriptor()
	if desc == nil {
		return p
	}
	artName := desc.Name
	if ap, ok := p.(interface{ ProviderArtifactName() string }); ok {
		if underlying := ap.ProviderArtifactName(); underlying != "" {
			artName = underlying
		}
	}
	if artName != "env" && artName != "directory" {
		return p
	}
	return &apiSandboxedProvider{Provider: p}
}

// UnwrapAPISandboxedProvider strips any apiSandboxedProvider decorator around p.
func UnwrapAPISandboxedProvider(p provider.Provider) provider.Provider {
	for {
		s, ok := p.(*apiSandboxedProvider)
		if !ok || s == nil {
			return p
		}
		p = s.Provider
	}
}

// OwnsProviderInstance reports whether prov is the exact provider instance
// currently registered by p, returning its owning PluginDependency.
func (p *Pool) OwnsProviderInstance(prov provider.Provider) (solution.PluginDependency, bool) {
	if p == nil || prov == nil || prov.Descriptor() == nil {
		return solution.PluginDependency{}, false
	}
	name := prov.Descriptor().Name
	dep, ok := p.DependencyForProvider(name)
	if !ok || p.registry == nil {
		return solution.PluginDependency{}, false
	}
	regProv, regOK := p.registry.Get(name)
	if !regOK || UnwrapAPISandboxedProvider(regProv) != UnwrapAPISandboxedProvider(prov) {
		return solution.PluginDependency{}, false
	}
	if ver, _, hasVer := p.ProvenanceForProvider(name); hasVer && ver != "" {
		dep.Version = ver
	}
	return dep, true
}

// RegisteredProvider returns the provider currently registered in the pool's
// backing registry under name when owned by p.
func (p *Pool) RegisteredProvider(name string) (provider.Provider, bool) {
	if p == nil || p.registry == nil {
		return nil, false
	}
	if _, ok := p.DependencyForProvider(name); !ok {
		return nil, false
	}
	return p.registry.Get(name)
}

func (s *apiSandboxedProvider) ProviderVersion() string {
	if vp, ok := s.Provider.(interface{ ProviderVersion() string }); ok {
		return vp.ProviderVersion()
	}
	return provider.DescriptorVersion(s.Provider)
}

func (s *apiSandboxedProvider) ProviderSource() string {
	if sp, ok := s.Provider.(interface{ ProviderSource() string }); ok {
		return sp.ProviderSource()
	}
	return ""
}

func (s *apiSandboxedProvider) UsesDynamicHostCredentials() bool {
	if dyn, ok := s.Provider.(provider.DynamicCredentialStreamingProvider); ok {
		return dyn.UsesDynamicHostCredentials()
	}
	return false
}

func (s *apiSandboxedProvider) Configure(ctx context.Context, cfg ProviderConfig) error {
	if c, ok := s.Provider.(interface {
		Configure(context.Context, ProviderConfig) error
	}); ok {
		return c.Configure(ctx, cfg)
	}
	return nil
}

func (s *apiSandboxedProvider) Close() error {
	if closer, ok := s.Provider.(io.Closer); ok {
		return closer.Close()
	}
	return nil
}

func (s *apiSandboxedProvider) Execute(ctx context.Context, input any) (*provider.Output, error) {
	if runmode.FromContext(ctx) != runmode.API {
		return s.Provider.Execute(ctx, input)
	}
	switch s.ProviderArtifactName() {
	case "env":
		return executeSandboxedEnv(ctx, input)
	case "directory":
		sanitizedInput, err := sanitizeDirectoryInputs(ctx, input)
		if err != nil {
			return nil, err
		}
		return s.Provider.Execute(ctx, sanitizedInput)
	default:
		return s.Provider.Execute(ctx, input)
	}
}

func (s *apiSandboxedProvider) ExecuteStream(ctx context.Context, input any, stdout, stderr io.Writer) (*provider.Output, error) {
	if runmode.FromContext(ctx) == runmode.API {
		switch s.ProviderArtifactName() {
		case "env":
			return executeSandboxedEnv(ctx, input)
		case "directory":
			sanitizedInput, err := sanitizeDirectoryInputs(ctx, input)
			if err != nil {
				return nil, err
			}
			input = sanitizedInput
		}
	}
	if sp, ok := s.Provider.(interface {
		ExecuteStream(context.Context, any, io.Writer, io.Writer) (*provider.Output, error)
	}); ok {
		return sp.ExecuteStream(ctx, input, stdout, stderr)
	}
	return s.Provider.Execute(ctx, input)
}

func executeSandboxedEnv(ctx context.Context, input any) (*provider.Output, error) {
	inputs, ok := input.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("env: expected map[string]any, got %T", input)
	}
	operation, _ := inputs["operation"].(string)
	cfg := config.FromContext(ctx)

	switch operation {
	case "get":
		name, _ := inputs["name"].(string)
		if name == "" {
			return nil, errors.New("env: name is required for get operation")
		}
		if cfg == nil || !cfg.APIServer.Sandbox.IsEnvAllowed(name) {
			return nil, fmt.Errorf("env: environment variable %q is not permitted in API server mode (configure apiServer.sandbox.allowedEnvPrefixes)", name)
		}
		if provider.DryRunFromContext(ctx) {
			return &provider.Output{Data: map[string]any{"value": "", "found": false}}, nil
		}
		val, found := os.LookupEnv(name)
		if !found {
			if def, hasDef := inputs["default"].(string); hasDef {
				val = def
			}
		}
		return &provider.Output{
			Data: map[string]any{
				"value": val,
				"found": found,
			},
		}, nil

	case "list":
		if cfg == nil || len(cfg.APIServer.Sandbox.AllowedEnvPrefixes) == 0 {
			return nil, errors.New("env: listing environment variables is not permitted in API server mode (configure apiServer.sandbox.allowedEnvPrefixes)")
		}
		prefix, _ := inputs["prefix"].(string)
		if prefix == "" {
			return nil, errors.New("env: prefix is required for list operation")
		}
		overlaps := false
		for _, allowed := range cfg.APIServer.Sandbox.AllowedEnvPrefixes {
			if allowed != "" && (strings.HasPrefix(prefix, allowed) || strings.HasPrefix(allowed, prefix)) {
				overlaps = true
				break
			}
		}
		if !overlaps {
			return nil, fmt.Errorf("env: prefix %q is not permitted in API server mode (configure apiServer.sandbox.allowedEnvPrefixes)", prefix)
		}
		if provider.DryRunFromContext(ctx) {
			return &provider.Output{Data: map[string]any{"variables": map[string]any{}, "found": false}}, nil
		}
		vars := make(map[string]any)
		for _, kv := range os.Environ() {
			k, v, hasEq := strings.Cut(kv, "=")
			if !hasEq {
				continue
			}
			if strings.HasPrefix(k, prefix) && cfg.APIServer.Sandbox.IsEnvAllowed(k) {
				vars[k] = v
			}
		}
		return &provider.Output{
			Data: map[string]any{
				"variables": vars,
				"found":     len(vars) > 0,
			},
		}, nil

	default:
		return nil, fmt.Errorf("env: unsupported operation %q", operation)
	}
}

func sanitizeDirectoryInputs(ctx context.Context, input any) (map[string]any, error) {
	inputs, ok := input.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("directory: expected map[string]any, got %T", input)
	}
	operation, _ := inputs["operation"].(string)
	rawPath, _ := inputs["path"].(string)
	if rawPath == "" {
		return nil, errors.New("directory: path is required")
	}

	cloned := maps.Clone(inputs)
	switch operation {
	case "list":
		absPath, err := resolveAPISandboxPluginPath(ctx, rawPath, true, false)
		if err != nil {
			return nil, fmt.Errorf("directory: %w", err)
		}
		cloned["path"] = absPath
	case "mkdir":
		absPath, err := resolveAPISandboxPluginPath(ctx, rawPath, false, false)
		if err != nil {
			return nil, fmt.Errorf("directory: %w", err)
		}
		cloned["path"] = absPath
	case "rmdir":
		absPath, err := resolveAPISandboxPluginPath(ctx, rawPath, false, true)
		if err != nil {
			return nil, fmt.Errorf("directory: %w", err)
		}
		cloned["path"] = absPath
	case "copy":
		absSrc, err := resolveAPISandboxPluginPath(ctx, rawPath, true, false)
		if err != nil {
			return nil, fmt.Errorf("directory: %w", err)
		}
		rawDst, _ := inputs["destination"].(string)
		if rawDst == "" {
			return nil, errors.New("directory: destination is required for copy operation")
		}
		absDst, err := resolveAPISandboxPluginPath(ctx, rawDst, false, false)
		if err != nil {
			return nil, fmt.Errorf("directory: %w", err)
		}
		cloned["path"] = absSrc
		cloned["destination"] = absDst
	default:
		return nil, fmt.Errorf("directory: unsupported operation %q", operation)
	}
	return cloned, nil
}

func resolveAPISandboxPluginPath(ctx context.Context, rawPath string, readOnly, forbidRoot bool) (string, error) {
	solDir, _ := provider.SolutionDirectoryFromContext(ctx)
	outDir, _ := provider.OutputDirectoryFromContext(ctx)
	mode, modeOK := provider.ExecutionModeFromContext(ctx)
	isActionWithOutDir := modeOK && mode == provider.CapabilityAction && outDir != ""

	var rawRoots []string
	if readOnly {
		if solDir != "" {
			rawRoots = append(rawRoots, solDir)
		}
		if isActionWithOutDir {
			rawRoots = append(rawRoots, outDir)
		}
	} else {
		if isActionWithOutDir {
			rawRoots = append(rawRoots, outDir)
		} else if solDir != "" {
			rawRoots = append(rawRoots, solDir)
		}
	}

	roots := make([]string, 0, len(rawRoots))
	for _, r := range rawRoots {
		if r == "" {
			continue
		}
		absRoot, err := filepath.Abs(filepath.Clean(r))
		if err != nil {
			return "", err
		}
		roots = append(roots, absRoot)
	}
	if len(roots) == 0 {
		return "", errors.New("filesystem operations in API server mode require a staged workspace directory")
	}

	var resolved string
	if filepath.IsAbs(rawPath) || scafpath.HasWindowsDrivePrefix(rawPath) ||
		strings.HasPrefix(rawPath, "/") || strings.HasPrefix(rawPath, "\\") {
		absClean, err := filepath.Abs(filepath.Clean(rawPath))
		if err != nil {
			return "", err
		}
		resolved = absClean
	} else {
		anchor := roots[0]
		if cwd, ok := provider.WorkingDirectoryFromContext(ctx); ok && cwd != "" {
			if absCwd, err := filepath.Abs(filepath.Clean(cwd)); err == nil {
				for _, root := range roots {
					if provider.ValidatePathContainment(root, absCwd) == nil {
						anchor = absCwd
						break
					}
				}
			}
		}
		resolved = filepath.Clean(filepath.Join(anchor, rawPath))
	}

	matchedRoot := ""
	for _, root := range roots {
		if provider.ValidatePathContainment(root, resolved) == nil &&
			rejectDanglingPluginSymlink(root, resolved) == nil {
			matchedRoot = root
			break
		}
	}
	if matchedRoot == "" {
		return "", fmt.Errorf("path %q escapes the API server workspace sandbox", rawPath)
	}
	if forbidRoot {
		realRoot, rErr := filepath.EvalSymlinks(matchedRoot)
		if rErr != nil {
			realRoot = matchedRoot
		}
		realTarget, tErr := filepath.EvalSymlinks(resolved)
		if tErr != nil {
			realTarget = resolved
		}
		if realTarget == realRoot || resolved == matchedRoot {
			return "", fmt.Errorf("cannot remove workspace root directory %q in API server mode", rawPath)
		}
	}
	return resolved, nil
}

func rejectDanglingPluginSymlink(root, candidate string) error {
	cleanRoot := filepath.Clean(root)
	realRoot := cleanRoot
	if resolvedRoot, err := filepath.EvalSymlinks(cleanRoot); err == nil {
		realRoot = resolvedRoot
	}
	for cur := filepath.Clean(candidate); ; {
		if cur == cleanRoot || cur == realRoot {
			break
		}
		fi, err := os.Lstat(cur)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				return err
			}
		} else if fi.Mode()&os.ModeSymlink != 0 {
			target, evalErr := filepath.EvalSymlinks(cur)
			if evalErr != nil {
				return fmt.Errorf("dangling or unresolvable symlink %q is not permitted", cur)
			}
			rel, relErr := filepath.Rel(realRoot, target)
			if relErr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				return fmt.Errorf("symlink %q resolves outside sandbox root", cur)
			}
			if target == realRoot {
				break
			}
		} else if evalCur, evalErr := filepath.EvalSymlinks(cur); evalErr == nil && evalCur == realRoot {
			break
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
	return nil
}
