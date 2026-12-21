// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"

	"github.com/Masterminds/semver/v3"

	"github.com/oakwood-commons/scafctl/pkg/plugin/identity"
	"github.com/oakwood-commons/scafctl/pkg/solution"
)

// A pooled plugin process is started once and shared by every request that
// uses the plugin, so the environment, auth handler and secret grants it was
// started with are the grants of every request it serves. The pools therefore
// reuse a process only for a request whose declaration grants exactly what the
// process was started with. A request that needs different grants replaces the
// process when nothing is using it (including a preloaded one) and is refused
// with ErrPluginGrantsConflict while it is serving other requests, the same
// way a busy process refuses a conflicting version.
//
// A preloaded process is exempt from the pool's spawn policy (external plugins
// disabled, the allowlist, the deny list), so it is replaced only when that
// policy would let the replacement start; otherwise the request is refused with
// the policy error and the preloaded process keeps serving the requests whose
// grants it matches. Replacing it first would lose the provider for every
// later request.

// grantsConflictError names the plugin that cannot be handed out.
func grantsConflictError(dep solution.PluginDependency) error {
	return fmt.Errorf("plugin %q is serving other requests with different env, authHandlers or secrets grants: %w",
		dep.DisplayName(), ErrPluginGrantsConflict)
}

// notRestartableError explains that a request needs a plugin process with
// grants other than those of the running one, and that the pool's policy does
// not let it start one. The running process is left alone.
func notRestartableError(dep solution.PluginDependency, policyErr error) error {
	return fmt.Errorf("plugin %q is running with different env, authHandlers or secrets grants than its declaration lists and may not be started again with them: %w",
		dep.DisplayName(), policyErr)
}

// spawnPermitted reports whether the pool's spawn policy lets it start dep
// again: external plugins enabled and dep on the allowlist. It mirrors the
// checks spawnLocked makes before it starts a process.
func (p *Pool) spawnPermitted(dep solution.PluginDependency) error {
	if p.opts.disableExternal {
		return ErrExternalDisabled
	}
	if !isAllowedByPoolMap(p.opts.allowedPlugins, dep, dep.LocalName()) {
		return ErrPluginNotAllowed
	}
	return nil
}

// cacheSpawnPermitted is spawnPermitted for the cache-only path, which matches
// the allowlist on the plugin's local name alone. It mirrors the checks
// ensureCacheOnly makes before it starts a process.
func (p *Pool) cacheSpawnPermitted(dep solution.PluginDependency) error {
	if p.opts.disableExternal {
		return ErrExternalDisabled
	}
	if p.opts.allowedPlugins != nil && !p.opts.allowedPlugins[dep.LocalName()] {
		return ErrPluginNotAllowed
	}
	return nil
}

// grantsDiffer reports whether the entry serving name was started with grants
// other than dep's. It is false when the pool holds no live entry for name.
func (p *Pool) grantsDiffer(name string, dep solution.PluginDependency) bool {
	p.mu.Lock()
	entry, ok := p.entries[name]
	sanitize := p.opts.sanitizeEnv
	p.mu.Unlock()
	if !ok {
		return false
	}
	same := sameGrants
	if !sanitize {
		same = sameGrantsIgnoringEnv
	}
	entry.mu.Lock()
	defer entry.mu.Unlock()
	return entry.state != entryDead && !same(entry.dep, dep)
}

// GrantsMatch reports whether a plugin declaration may be served by a process
// started for dep, under this pool's grants comparison: identical
// env/authHandlers/secrets grants when the pool sanitizes environments, or
// identical authHandlers/secrets (env ignored) when it does not, because an
// unsanitized process inherits the full host environment either way. Hosts
// deciding whether a nested or child request may reuse a pooled provider
// instance call this instead of SameGrants so their decision matches the
// pool's own reuse decision.
func (p *Pool) GrantsMatch(dep, running solution.PluginDependency) bool {
	p.mu.Lock()
	sanitize := p.opts.sanitizeEnv
	p.mu.Unlock()
	same := sameGrants
	if !sanitize {
		same = sameGrantsIgnoringEnv
	}
	return same(dep, running)
}

// verifyGrants checks that the entry serving dep was started with dep's
// grants, once the caller has loaded it. release drops the caller's reference
// (nil when it holds none). On a mismatch the reference is dropped and the
// entry is replaced when nobody else uses it (retry is true: the caller loads
// dep again); otherwise it fails with ErrPluginGrantsConflict. The check runs
// after loading, so a request that raced another onto the same process never
// runs on grants it was not declared with. permitted is the spawn policy of the
// path that loaded the entry: the entry is left running, and the request
// refused, when the replacement would not be allowed to start.
func (p *Pool) verifyGrants(dep solution.PluginDependency, release func(), permitted func(solution.PluginDependency) error) (retry bool, err error) {
	name := dep.LocalName()
	if !p.grantsDiffer(name, dep) {
		return false, nil
	}
	if release != nil {
		release()
	}
	if pErr := permitted(dep); pErr != nil {
		return false, notRestartableError(dep, pErr)
	}
	if p.EvictIfIdle(name) {
		return true, nil
	}
	return false, grantsConflictError(dep)
}

// ensureGranted is ensureOne followed by the grants check.
func (p *Pool) ensureGranted(ctx context.Context, dep solution.PluginDependency, acquire bool) (bool, error) {
	name := dep.LocalName()
	for range maxEnsureAttempts {
		acquired, err := p.ensureOne(ctx, dep, acquire)
		if err != nil {
			return acquired, err
		}
		var release func()
		if acquired {
			release = func() { p.Release(name) }
		}
		retry, vErr := p.verifyGrants(dep, release, p.spawnPermitted)
		if vErr != nil {
			return false, vErr
		}
		if !retry {
			return acquired, nil
		}
	}
	return false, fmt.Errorf("plugin %q: concurrent pool state changed repeatedly during acquisition", dep.DisplayName())
}

// ensureCacheOnlyGranted is ensureCacheOnly followed by the grants check.
func (p *Pool) ensureCacheOnlyGranted(ctx context.Context, dep solution.PluginDependency, cfg CachedResolveConfig, excludeOfficial bool) (func(), error) {
	for range maxEnsureAttempts {
		release, err := p.ensureCacheOnly(ctx, dep, cfg, excludeOfficial)
		if err != nil {
			return release, err
		}
		retry, vErr := p.verifyGrants(dep, release, p.cacheSpawnPermitted)
		if vErr != nil {
			return nil, vErr
		}
		if !retry {
			return release, nil
		}
	}
	return nil, fmt.Errorf("plugin %q: concurrent pool state changed repeatedly during acquisition", dep.DisplayName())
}

// servesDep reports whether version is one the request for dep could be routed
// to: any version for an open (latest or empty) constraint, otherwise the
// versions that satisfy it.
func servesDep(version *semver.Version, dep solution.PluginDependency) bool {
	if version == nil || isLatestConstraint(dep.Version) {
		return true
	}
	exact, constraint, err := parseVersionOrConstraint(dep.Version)
	if err != nil {
		return true
	}
	if exact != nil {
		return exact.Equal(version)
	}
	return constraint.Check(version)
}

// evictEntryIfIdle removes a ready, unreferenced entry from the pool and tears
// it down. It reports whether the entry is gone: true when it was removed (or
// was already replaced), false when it is starting or in use.
func (vp *VersionPool) evictEntryIfIdle(entry *poolEntry) bool {
	vp.mu.Lock()
	entry.mu.Lock()
	if entry.state == entryDead {
		entry.mu.Unlock()
		vp.mu.Unlock()
		return true
	}
	if entry.state != entryReady || atomic.LoadInt32(&entry.refCount) != 0 {
		entry.mu.Unlock()
		vp.mu.Unlock()
		return false
	}
	if cur, ok := vp.store.Get(identity.IdentityWithVersion(entry.id, entry.version.String())); !ok || cur != entry {
		entry.mu.Unlock()
		vp.mu.Unlock()
		return true
	}
	entry.state = entryDead
	entry.err = errEntryEvictedIdle
	entry.mu.Unlock()
	vp.delete(entry.id, entry.version)
	vp.retractProviders(entry)
	vp.evicted++
	vp.mu.Unlock()

	vp.teardownEntry(entry)
	vp.logger.V(1).Info("replaced idle plugin with different grants",
		"plugin", entry.id.Name(), "version", entry.version)
	return true
}

// ensureOneGranted is ensureOne with the grants guarantee: no request is handed
// an entry started with grants other than its own declaration's. ensureOne runs
// FIRST, before any grants bookkeeping, so a request the request-policy or
// spawn policy rejects never disturbs an entry the pool already holds -- in
// particular a policy-rejected request never evicts an idle preloaded plugin.
// The grants check then applies only to the single entry this call acquired,
// the entry that will serve the request: an acquisition pins execution to the
// exact version it acquired, so no other loaded version can serve this request
// and a mismatch elsewhere in the index is irrelevant to it. When the acquired entry
// carries other grants it is replaced if idle (subject to the pool's spawn
// policy, so a preloaded process exempt from that policy is left running and
// the request refused when the replacement may not start) and the load is
// retried; while it is starting or serving other requests, the request fails
// with ErrPluginGrantsConflict instead of running on grants it was not
// declared with.
func (vp *VersionPool) ensureOneGranted(ctx context.Context, dep solution.PluginDependency, acquire bool) (*poolEntry, bool, error) {
	same := vp.grantsEquator()
	for range maxEnsureAttempts {
		// The load honors acquire directly: a plain Ensure (acquire=false)
		// takes no reference, so it never transiently blocks another
		// request's grant-driven eviction. waitAndValidate still returns the
		// ready entry handle on the non-acquire path, which is all the
		// grants check needs; the handle is borrowed (no reference held).
		entry, acquired, err := vp.ensureOne(ctx, dep, acquire)
		if err != nil {
			// The entry this request was about to use was replaced while it
			// waited (another request needed different grants): load again,
			// as the name-keyed pool does.
			if errors.Is(err, errEntryEvictedIdle) {
				continue
			}
			return entry, acquired, err
		}
		entry.mu.Lock()
		// An entry removed since the load is neither a mismatch nor loaded
		// again: a non-acquiring load holds no reference, so being replaced
		// afterwards is part of its contract, and loading again would only
		// trade evictions with the request that replaced the entry.
		differs := entry.state != entryDead && !same(entry.dep, dep)
		entry.mu.Unlock()
		if !differs {
			// On the non-acquire path the entry must NOT be handed out as if
			// the caller held a reference; Ensure callers ignore it.
			if !acquire {
				return nil, false, nil
			}
			return entry, acquired, nil
		}
		// The entry that would serve dep was started with other grants. Drop
		// this call's reference first (when it took one) so the entry can be
		// evicted. The pool's spawn policy is checked next (preloaded entries
		// are exempt from it until this point), so a preloaded or otherwise
		// policy-exempt entry is left running -- never evicted -- when the
		// replacement may not start; only then is it replaced if idle and the
		// load retried. While it is starting or serving other requests, the
		// request fails with ErrPluginGrantsConflict.
		if acquired {
			vp.releaseEntry(entry)
		}
		if err := vp.validateEnsure(dep); err != nil {
			return nil, false, notRestartableError(dep, err)
		}
		if !vp.evictEntryIfIdle(entry) {
			return nil, false, grantsConflictError(dep)
		}
	}
	return nil, false, fmt.Errorf("plugin %q: concurrent pool state changed repeatedly during acquisition", dep.DisplayName())
}

// grantsEquator returns the grants comparison this VersionPool applies to its
// entries: the full declaration comparison, or -- when the pool does not
// sanitize environments -- one that ignores env grants. A pool with
// sanitizeEnv disabled (mcp serve) hands every spawned plugin the full host
// environment, so a declaration's env grants have no effect on the process
// and must not fork processes or refuse requests over differences only in
// env. Auth handler and secret grants still apply: they scope credentials
// regardless of sanitization.
func (vp *VersionPool) grantsEquator() func(a, b solution.PluginDependency) bool {
	vp.mu.RLock()
	sanitize := vp.opts.sanitizeEnv
	vp.mu.RUnlock()
	if sanitize {
		return sameGrants
	}
	return sameGrantsIgnoringEnv
}

// GrantsMatch reports whether a plugin declaration may be served by a process
// started for dep, under this pool's grants comparison: identical
// env/authHandlers/secrets grants when the pool sanitizes environments, or
// identical authHandlers/secrets (env ignored) when it does not, because an
// unsanitized process inherits the full host environment either way. Hosts
// deciding whether a nested or child request may reuse a pooled provider
// instance call this instead of SameGrants so their decision matches the
// pool's own reuse decision.
func (vp *VersionPool) GrantsMatch(dep, running solution.PluginDependency) bool {
	return vp.grantsEquator()(dep, running)
}
