// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"sync/atomic"

	"github.com/oakwood-commons/scafctl/pkg/plugin/identity"
)

// A pooled plugin is shared by every request that needs it, so one request
// finding the process dead or wedged must stop the others from being handed the
// same plugin. A client the pool owns carries a failure hook (Client.setFailureHook)
// that the pool points at the entry that owns it: when a call fails because the
// process exited or did not answer before the caller's deadline, the hook
// retires that entry. Nothing polls for health; the pool learns from calls.
//
// Retiring an entry reuses the existing teardown: the entry's providers are
// unregistered at once, so no new lookup resolves to it, and the process is
// killed when the last in-flight caller releases it. The entry is then dropped,
// so the next Ensure starts a fresh process.
//
// A failure is reported by every in-flight call that observes it, possibly at
// once. The hook is bound to the entry that owned the client when it was
// installed, never to a name, so a late report from a client the pool has
// already replaced retires only the entry that is already dead.
//
// The hook is installed before the client's providers are registered, so a call
// that fails from the first moment a provider can be looked up is never missed.
// An entry that is still starting is not retired at once: the spawn has not yet
// recorded the client and providers to tear down, and dropping the entry would
// let a request start a second spawn alongside the first, whose providers the
// first spawn's teardown would then remove. The hook records the failure on the
// entry instead, and the spawn retires the entry with it rather than marking it
// ready.

// deferStartFailure records cause as the failure of an entry whose spawn is
// still running, and reports true. It keeps the first failure, which is the one
// that names the cause: a call that fails later fails because of it. It reports
// false, and records nothing, for an entry that is no longer starting.
func (e *poolEntry) deferStartFailure(cause error) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.state != entryStarting {
		return false
	}
	if e.startFailure == nil {
		e.startFailure = cause
	}
	return true
}

// callFailureHook returns the hook for the client of entry, which the pool
// keys under name.
func (p *Pool) callFailureHook(name string, entry *poolEntry) func(error) {
	return func(cause error) {
		if entry.deferStartFailure(cause) {
			return
		}
		p.retire(name, entry, cause)
	}
}

// retire marks an entry dead for cause and drops it once nothing holds it.
func (p *Pool) retire(name string, entry *poolEntry, cause error) {
	p.markDead(name, entry, cause)
	p.dropIfDrained(name, entry)
}

// dropIfDrained removes a dead entry from the pool once nothing holds a
// reference to it, so the next Ensure spawns a replacement rather than meeting
// a dead entry. An entry that is still referenced stays until its last Release,
// which calls this again.
func (p *Pool) dropIfDrained(name string, entry *poolEntry) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.entries[name] != entry {
		return
	}
	entry.mu.Lock()
	drained := entry.state == entryDead && atomic.LoadInt32(&entry.refCount) <= 0
	entry.mu.Unlock()
	if drained {
		delete(p.entries, name)
	}
}

// callFailureHook returns the hook for the client of entry.
func (vp *VersionPool) callFailureHook(entry *poolEntry) func(error) {
	return func(cause error) {
		if entry.deferStartFailure(cause) {
			return
		}
		vp.retire(entry, cause)
	}
}

// retire marks an entry dead for cause and drops it once nothing holds it.
func (vp *VersionPool) retire(entry *poolEntry, cause error) {
	vp.markDead(entry, cause)
	vp.dropIfDrained(entry)
}

// markDead retires an entry whose plugin process is gone or wedged: it is
// marked dead and torn down, which unregisters its providers at once and kills
// the process now or, while requests are still in flight, when the last one is
// released. Marking an entry that is already dead does nothing.
func (vp *VersionPool) markDead(entry *poolEntry, reason error) {
	entry.mu.Lock()
	if entry.state == entryDead {
		entry.mu.Unlock()
		return
	}
	entry.state = entryDead
	entry.err = reason
	entry.mu.Unlock()

	vp.teardownEntry(entry)
	vp.logger.V(0).Info("plugin marked dead",
		"plugin", entry.id.Name(), "version", entry.version, "reason", reason)
}

// dropIfDrained removes a dead entry from the index and store once nothing
// holds a reference to it, so the next Ensure spawns a replacement. An entry
// that is still referenced stays until its last release, which calls this
// again. An entry the pool no longer holds (already dropped, or replaced) is
// left alone.
func (vp *VersionPool) dropIfDrained(entry *poolEntry) {
	if entry == nil || entry.version == nil {
		return
	}
	vp.mu.Lock()
	defer vp.mu.Unlock()
	cur, ok := vp.store.Get(identity.IdentityWithVersion(entry.id, entry.version.String()))
	if !ok || cur != entry {
		return
	}
	entry.mu.Lock()
	drained := entry.state == entryDead && atomic.LoadInt32(&entry.refCount) <= 0
	entry.mu.Unlock()
	if drained {
		vp.delete(entry.id, entry.version)
	}
}

// failureObservable is a plugin client that reports calls which show its
// process is gone or wedged. *Client is one; the in-memory fakes the pool tests
// inject are not, and are skipped.
type failureObservable interface {
	setFailureHook(fn func(error))
}

// observeFailures points client's failure hook at hook when client reports
// failures.
func observeFailures(client pluginClient, hook func(error)) {
	if o, ok := client.(failureObservable); ok {
		o.setFailureHook(hook)
	}
}
