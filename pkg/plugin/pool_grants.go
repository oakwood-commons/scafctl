// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"context"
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
	p.mu.Unlock()
	if !ok {
		return false
	}
	entry.mu.Lock()
	defer entry.mu.Unlock()
	return entry.state != entryDead && !sameGrants(entry.dep, dep)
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

// grantMismatches returns the live entries of id that could serve dep and were
// started with grants other than dep's. The execution registry, not the pool,
// picks which loaded version runs a latest or range request, so every entry
// that could be picked must carry dep's grants; a request is therefore refused
// when a servable entry of another version has other grants and is in use, even
// if the registry would have picked a different one.
func (vp *VersionPool) grantMismatches(id pluginIdentity, dep solution.PluginDependency) []*poolEntry {
	vp.mu.RLock()
	defer vp.mu.RUnlock()

	var out []*poolEntry
	for key, versions := range vp.index.All() {
		if key != id {
			continue
		}
		for _, sv := range versions {
			if !servesDep(sv, dep) {
				continue
			}
			entry, ok := vp.store.Get(identity.IdentityWithVersion(id, sv.String()))
			if !ok {
				continue
			}
			entry.mu.Lock()
			differs := entry.state != entryDead && !sameGrants(entry.dep, dep)
			entry.mu.Unlock()
			if differs {
				out = append(out, entry)
			}
		}
	}
	return out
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
	vp.evicted++
	vp.mu.Unlock()

	vp.teardownEntry(entry)
	vp.logger.V(1).Info("replaced idle plugin with different grants",
		"plugin", entry.id.Name(), "version", entry.version)
	return true
}

// reconcileGrants replaces every idle entry of id that could serve dep but was
// started with other grants. It fails without touching any entry when the
// pool's spawn policy does not let it start dep again, and fails with
// ErrPluginGrantsConflict when an entry that is in use (or starting) remains.
func (vp *VersionPool) reconcileGrants(id pluginIdentity, dep solution.PluginDependency) error {
	mismatched := vp.grantMismatches(id, dep)
	if len(mismatched) == 0 {
		return nil
	}
	if err := vp.validateEnsure(dep); err != nil {
		return notRestartableError(dep, err)
	}
	conflict := false
	for _, entry := range mismatched {
		if !vp.evictEntryIfIdle(entry) {
			conflict = true
		}
	}
	if conflict {
		return grantsConflictError(dep)
	}
	return nil
}

// ensureOneGranted is ensureOne with the grants guarantee: no request is handed
// an entry started with grants other than its own declaration's. Entries that
// could serve dep with other grants are replaced first when idle, and checked
// again after loading, so a request that raced another onto the same process
// releases it and fails with ErrPluginGrantsConflict instead of running on
// grants it was not declared with.
func (vp *VersionPool) ensureOneGranted(ctx context.Context, dep solution.PluginDependency, acquire bool) (*poolEntry, bool, error) {
	id := identity.DependencyToPluginIdentity(dep)
	for range maxEnsureAttempts {
		if err := vp.reconcileGrants(id, dep); err != nil {
			return nil, false, err
		}
		entry, acquired, err := vp.ensureOne(ctx, dep, acquire)
		if err != nil {
			return entry, acquired, err
		}
		if len(vp.grantMismatches(id, dep)) == 0 {
			return entry, acquired, nil
		}
		if acquired {
			vp.releaseEntry(entry)
		}
		if err := vp.reconcileGrants(id, dep); err != nil {
			return nil, false, err
		}
	}
	return nil, false, fmt.Errorf("plugin %q: concurrent pool state changed repeatedly during acquisition", dep.DisplayName())
}
