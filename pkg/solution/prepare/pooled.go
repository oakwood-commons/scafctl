// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package prepare

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/solutionprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/executionregistry"
	"github.com/oakwood-commons/scafctl/pkg/provider/official"
	"github.com/oakwood-commons/scafctl/pkg/solution"
)

var errInvalidLockMode = errors.New("prepare: invalid lock mode")

// PooledOptions configures NewPooled. It carries only what every
// long-lived host needs; host-specific concerns (deny lists, sandboxing,
// workspaces, invoking directory, child runtime policy) are applied by the
// caller around NewPooled.
type PooledOptions struct {
	// Shared is the long-lived composite registry the host's version pool
	// registers provider plugins into. Required.
	Shared *provider.CompositeRegistry
	// Resolver maps a plugin's OCI origin to a configured catalog alias.
	// Required; *catalogindex.Index satisfies it and is nil-safe.
	Resolver RegistryAliasResolver
	// OfficialProviders is the official provider list. Nil uses the default
	// list, narrowed by the config on ctx.
	OfficialProviders *official.Registry
	// ResolvePlugins binds short-name dependencies to concrete catalog
	// artifacts. Optional: when nil, preparation fails only if a dependency
	// actually needs upstream resolution.
	ResolvePlugins ResolvePluginsFunc
	// Acquire ensures provider plugins are running in the shared pool and
	// takes a reference on them. Optional: only required when the solution
	// uses external provider plugins.
	Acquire EnsureAndAcquireFunc
	// LockMode selects how the solution lock pins plugin versions. The zero
	// value, LockModeAuto, applies the source-aware default: best-effort for
	// local sources, strict for catalog or registry sources with a lock, and
	// best-effort with a warning for catalog or registry sources without one.
	LockMode LockMode
	// Policy is the runtime provider allowlist/denylist. When it has
	// restrictions, the solution's declared dependencies and referenced
	// providers are checked before anything is acquired, official providers
	// are narrowed to the permitted ones, and every catalog-bound dependency
	// is re-checked at acquisition -- including ones the pool already runs.
	// Nil allows everything.
	Policy *solutionprovider.RuntimeProviderPolicy
}

// Pooled is a staged solution with its per-request execution registry, ready
// to execute in a long-lived host such as the API or MCP server. Release must
// be called when execution finishes.
type Pooled struct {
	// Staged is the staged solution. Its Solution, Lock, and SolutionDir are
	// read-only for the caller; Release removes SolutionDir.
	Staged *Staged
	// Registry resolves the providers this solution may use, scoped to the
	// catalog and version each dependency was bound to.
	Registry *executionregistry.ExecutionRegistry[solution.PluginDependency]
	// LockMode is the resolved lock mode (never LockModeAuto).
	LockMode LockMode

	releases    []func()
	releaseOnce sync.Once
}

// NewPooled builds the per-request execution registry for staged against
// the host's shared composite registry and version pool. It never changes the
// process working directory, so it is safe for concurrent requests.
//
// NewPooled takes ownership of staged: on error staged is cleaned up and
// any partially acquired plugin references are released before returning; on
// success Pooled.Release does both.
func NewPooled(ctx context.Context, staged *Staged, o PooledOptions) (*Pooled, error) {
	if staged == nil || staged.Solution == nil {
		return nil, errStageNilSolution
	}

	mode := o.LockMode
	if mode == LockModeAuto {
		mode = staged.autoLockMode(ctx)
	}
	if !mode.IsValid() {
		staged.Cleanup()
		return nil, fmt.Errorf("%w: %d", errInvalidLockMode, mode)
	}

	if policy := o.Policy; policy.HasRestrictions() {
		var base *provider.Registry
		if o.Shared != nil {
			base = o.Shared.Base()
		}
		if err := enforceSolutionProviderPolicy(ctx, staged.Solution, base, &prepareConfig{}, policy); err != nil {
			staged.Cleanup()
			return nil, err
		}
		if o.OfficialProviders != nil {
			o.OfficialProviders = policy.FilterOfficialRegistry(o.OfficialProviders)
		}
		if o.Acquire != nil {
			o.Acquire = policyCheckedAcquire(o.Acquire, policy)
		}
	}

	reg, release, err := BuildExecutionRegistryAPI(
		ctx, staged.Solution, o.Shared, o.Resolver, o.OfficialProviders,
		o.ResolvePlugins, o.Acquire, mode, staged.Lock,
	)
	if err != nil {
		if release != nil {
			release()
		}
		staged.Cleanup()
		return nil, err
	}

	return &Pooled{
		Staged:   staged,
		Registry: reg,
		LockMode: mode,
		releases: []func(){staged.Cleanup, release},
	}, nil
}

// policyCheckedAcquire wraps acquire so each catalog-bound dependency is
// checked against policy before it is acquired and, once acquired, against the
// catalog it was bound to. The second check runs on every request, so a
// version the pool already runs for another request is still re-validated.
func policyCheckedAcquire(acquire EnsureAndAcquireFunc, policy *solutionprovider.RuntimeProviderPolicy) EnsureAndAcquireFunc {
	return func(ctx context.Context, deps []solution.PluginDependency) (*plugin.Acquisition, error) {
		for _, dep := range deps {
			if err := policy.CheckPluginDependency(dep); err != nil {
				return nil, err
			}
		}
		acq, err := acquire(ctx, deps)
		if err != nil {
			return nil, err
		}
		for _, dep := range deps {
			res := plugin.FetchResult{Name: dep.ArtifactName(), Catalog: dep.CatalogName(), Kind: solution.PluginKindProvider}
			if err := policy.CheckFetchedPlugin(dep, res); err != nil {
				acq.Release()
				return nil, err
			}
		}
		return acq, nil
	}
}

// Context returns ctx carrying the staged solution directory and per-execution
// provider settings. See Staged.Context.
func (p *Pooled) Context(ctx context.Context) context.Context {
	return p.Staged.Context(ctx)
}

// ChildProviderRegistry returns the providers nested solutions inherit: every
// external provider this solution resolved, registered under the name the
// solution uses for it, plus the providers of base whose names the solution
// did not resolve externally. A nested solution that references a parent's
// plugin provider therefore runs the parent's exact version. base may be nil.
func (p *Pooled) ChildProviderRegistry(base *provider.Registry) *provider.Registry {
	reg := provider.NewRegistry()
	resolved := make(map[string]bool)
	for _, name := range p.Registry.ResolvedNames() {
		prov, ok := p.Registry.Get(name)
		if !ok {
			continue
		}
		if err := reg.Register(solutionprovider.AliasProvider(prov, name)); err == nil {
			resolved[name] = true
		}
	}
	if base != nil {
		for _, prov := range base.ListProviders() {
			if d := prov.Descriptor(); d != nil && !resolved[d.Name] {
				_ = reg.Register(prov)
			}
		}
	}
	return reg
}

// OnRelease registers f to run on Release. Functions run in reverse
// registration order, before the plugin references are released and the
// staged directory is removed. A nil f is ignored.
func (p *Pooled) OnRelease(f func()) {
	if f != nil {
		p.releases = append(p.releases, f)
	}
}

// Release runs the registered release functions, releases the plugin
// references taken for this request, and removes the staged directory. It is
// idempotent and safe on a nil receiver.
func (p *Pooled) Release() {
	if p == nil {
		return
	}
	p.releaseOnce.Do(func() {
		for i := len(p.releases) - 1; i >= 0; i-- {
			if f := p.releases[i]; f != nil {
				f()
			}
		}
	})
}
