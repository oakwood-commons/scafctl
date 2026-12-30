package executionregistry

import (
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/solution"
)

type PluginArtifact interface {
	ArtifactName() string
	VersionConstraint() string
	CatalogName() string
}

var _ PluginArtifact = solution.PluginDependency{}

// ExecutionRegistry is a per-execution provider registry that overlays resolved
// external plugin references on top of a shared [provider.CompositeRegistry].
//
// The resolution map maps a raw provider name (as written in the solution YAML)
// to a [PluginArtifact] — the resolved external dependency carrying the
// artifact name, catalog, and version constraint needed to look up the concrete
// provider in the composite registry's external tier.
//
// On a Get or Has call:
//   - If the name is in the resolution map, it is an external provider. The
//     artifact's Name, Catalog, and Version are used as lookup keys into the
//     composite registry's external tier.
//   - If the name is not in the resolution map, it falls through to the
//     composite registry's builtin tier.
type ExecutionRegistry[T PluginArtifact] struct {
	composite  *provider.CompositeRegistry // shared registry with built-in and external providers
	resolution map[string]T                // raw ref -> external resolved dep
}

func NewExecutionRegistry[T PluginArtifact](shared *provider.CompositeRegistry, resolution map[string]T) *ExecutionRegistry[T] {
	return &ExecutionRegistry[T]{
		composite:  shared,
		resolution: resolution,
	}
}

func (sr *ExecutionRegistry[T]) Get(name string) (provider.Provider, bool) {
	p, _, _, ok := sr.GetWithInfo(name)
	return p, ok
}

func (sr *ExecutionRegistry[T]) Has(name string) bool {
	if dep, ok := sr.resolution[name]; ok {
		if isBuiltinArtifact(dep) && sr.composite.HasBase(dep.ArtifactName()) {
			return true
		}
		return sr.hasExternal(dep)
	}
	return sr.composite.HasBase(name)
}

// GetWithInfo atomically resolves a provider alongside its concrete registration
// version and source provenance in a single registry lookup.
func (sr *ExecutionRegistry[T]) GetWithInfo(name string) (p provider.Provider, version, source string, found bool) {
	if sr == nil || sr.composite == nil {
		return nil, "", "", false
	}
	if dep, ok := sr.resolution[name]; ok {
		if isBuiltinArtifact(dep) && sr.composite.HasBase(dep.ArtifactName()) {
			p, ok := sr.composite.GetBase(dep.ArtifactName())
			if !ok || p == nil {
				return nil, "", "", false
			}
			version, source = provider.InfoFromInstance(dep.ArtifactName(), p)
			if source == "" {
				source = provider.SourceBuiltin
			}
			return p, version, source, true
		}
		p, regVer, ok := sr.composite.GetExternalWithVersion(
			dep.ArtifactName(),
			provider.WithCatalogName(dep.CatalogName()),
			provider.WithVersionOrConstraint(dep.VersionConstraint()),
		)
		if !ok || p == nil {
			return nil, "", "", false
		}
		if regVer != nil {
			version = regVer.String()
		} else {
			version = provider.DescriptorVersion(p)
		}
		return p, version, artifactSource(dep), true
	}

	p, ok := sr.composite.GetBase(name)
	if !ok || p == nil {
		return nil, "", "", false
	}
	version, source = provider.InfoFromInstance(name, p)
	if source == "" {
		source = provider.SourceBuiltin
	}
	return p, version, source, true
}

// ProviderInfo returns the resolved version and source provenance for a provider.
// Providers in the resolution map resolve against the external versioned tier
// and report the resolved catalog/origin alongside the concrete version; names
// absent from the resolution map resolve against the base tier and derive
// provenance from the selected instance (honoring bound ProviderVersion() and
// ProviderSource() hooks on preloaded plugin wrappers, defaulting to
// provider.SourceBuiltin for built-in providers). Mirrors Get: a resolved
// external reference missing from the external tier reports found=false without
// falling back to a same-named built-in.
func (sr *ExecutionRegistry[T]) ProviderInfo(name string) (version, source string, found bool) {
	_, version, source, found = sr.GetWithInfo(name)
	return version, source, found
}

func artifactSource[T PluginArtifact](dep T) string {
	if c := dep.CatalogName(); c != "" {
		return c
	}
	if regInfo, ok := any(dep).(interface{ Registry() string }); ok {
		if r := regInfo.Registry(); r != "" {
			return r
		}
	}
	if builtInfo, ok := any(dep).(interface{ HasBuilt() bool }); ok && builtInfo.HasBuilt() {
		return "local"
	}
	return provider.SourcePlugin
}

// DescriptorLookup returns a function that looks up provider descriptors by
// name across both tiers. Built-ins take precedence; if no built-in matches,
// the latest external provider registered under the name is consulted. The
// returned function returns nil when neither tier has the provider. This is
// used for dependency extraction during resolver phase building.
func (sr *ExecutionRegistry[T]) DescriptorLookup() provider.DescriptorLookup {
	return func(name string) *provider.Descriptor {
		if dep, ok := sr.resolution[name]; ok {
			if isBuiltinArtifact(dep) && sr.composite.HasBase(dep.ArtifactName()) {
				if p, ok := sr.composite.GetBase(dep.ArtifactName()); ok {
					return p.Descriptor()
				}
				return nil
			}
			if p, ok := sr.getExternal(dep); ok {
				return p.Descriptor()
			}
		}
		if p, ok := sr.composite.GetBase(name); ok {
			return p.Descriptor()
		}
		return nil
	}
}

func (sr *ExecutionRegistry[T]) List() []provider.Provider {
	builtins := sr.composite.ListBase()
	providers := make([]provider.Provider, 0, len(builtins))
	for _, name := range builtins {
		if p, ok := sr.composite.GetBase(name); ok {
			providers = append(providers, p)
		}
	}
	for _, dep := range sr.resolution {
		if isBuiltinArtifact(dep) && sr.composite.HasBase(dep.ArtifactName()) {
			continue
		}
		if p, ok := sr.getExternal(dep); ok {
			providers = append(providers, p)
		}
	}
	return providers
}

func isBuiltinArtifact[T PluginArtifact](dep T) bool {
	hasBuilt := false
	if b, ok := any(dep).(interface{ HasBuilt() bool }); ok {
		hasBuilt = b.HasBuilt()
	}
	hasRegistry := false
	if r, ok := any(dep).(interface{ HasRegistry() bool }); ok {
		hasRegistry = r.HasRegistry()
	}
	return provider.IsBuiltinProviderDependency("provider", dep.ArtifactName(), dep.CatalogName(), hasBuilt, hasRegistry)
}

// ResolvedNames returns the raw provider names (as written in the solution)
// that resolve against the external tier, in unspecified order.
func (sr *ExecutionRegistry[T]) ResolvedNames() []string {
	if sr == nil {
		return nil
	}
	names := make([]string, 0, len(sr.resolution))
	for name := range sr.resolution {
		names = append(names, name)
	}
	return names
}

func (sr *ExecutionRegistry[T]) getExternal(dep T) (provider.Provider, bool) {
	return sr.composite.GetExternal(dep.ArtifactName(),
		provider.WithCatalogName(dep.CatalogName()),
		provider.WithVersionOrConstraint(dep.VersionConstraint()))
}

func (sr *ExecutionRegistry[T]) hasExternal(dep T) bool {
	return sr.composite.HasExternal(dep.ArtifactName(),
		provider.WithCatalogName(dep.CatalogName()),
		provider.WithVersionOrConstraint(dep.VersionConstraint()))
}
