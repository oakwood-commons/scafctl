// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"fmt"
	"reflect"
	"strings"

	"github.com/Masterminds/semver/v3"
	"github.com/google/jsonschema-go/jsonschema"
	sdkprovider "github.com/oakwood-commons/scafctl-plugin-sdk/provider"
)

// --- SDK type aliases ---

// Provider is the core interface that all providers must implement.
type Provider = sdkprovider.Provider

// Descriptor contains provider identity, versioning, schemas, capabilities, and catalog metadata.
type Descriptor = sdkprovider.Descriptor

// Output is the standardized return structure for all provider executions.
type Output = sdkprovider.Output

// Capability represents the types of operations a provider can perform.
type Capability = sdkprovider.Capability

const (
	CapabilityFrom           = sdkprovider.CapabilityFrom
	CapabilityTransform      = sdkprovider.CapabilityTransform
	CapabilityValidation     = sdkprovider.CapabilityValidation
	CapabilityAuthentication = sdkprovider.CapabilityAuthentication
	CapabilityAction         = sdkprovider.CapabilityAction

	// CapabilityState signals that a provider can act as a state persistence backend.
	// Providers with this capability handle load/save/delete operations for solution state.
	CapabilityState = sdkprovider.CapabilityState

	// CapabilityKubeconfig signals that a provider can perform kubeconfig and cluster
	// operations (write/remove kubeconfig entries, detect auth type, check reachability,
	// whoami). Providers with this capability dispatch on an "operation" input field.
	CapabilityKubeconfig = sdkprovider.CapabilityKubeconfig
)

// Contact represents maintainer contact information.
type Contact = sdkprovider.Contact

// Link represents a named hyperlink.
type Link = sdkprovider.Link

// Example represents a usage example for a provider.
type Example = sdkprovider.Example

// OperationDescriptor is re-exported from the SDK so host code can describe and
// round-trip per-operation metadata (including write classification).
type OperationDescriptor = sdkprovider.OperationDescriptor

// ValidateDescriptor validates that a Descriptor meets all requirements.
// It delegates directly to the SDK validator, which understands all capabilities
// including scafctl-host capabilities (CapabilityState, CapabilityKubeconfig).
// A shallow copy is passed so the caller's top-level fields are never reassigned;
// note this does not deep-copy nested maps/slices (e.g. OutputSchemas), which
// remain shared. The SDK validator is read-only and does not mutate them.
func ValidateDescriptor(desc *Descriptor) error {
	if desc == nil {
		return fmt.Errorf("descriptor is nil")
	}
	sdkDesc := *desc
	return sdkprovider.ValidateDescriptor(&sdkDesc)
}

// IsCapabilityValid reports whether the capability is recognized by the SDK.
func IsCapabilityValid(c Capability) bool {
	return c.IsValid()
}

// builtinProviderNames is an O(1) lookup set of provider names that are
// compiled into the scafctl binary. Built-in providers are always
// pre-registered and must not be fetched from catalogs.
var builtinProviderNames = map[string]bool{
	"http":        true,
	"cel":         true,
	"file":        true,
	"validation":  true,
	"debug":       true,
	"go-template": true,
	"message":     true,
	"static":      true,
	"parameter":   true,
	"env":         true,
	"metadata":    true,
	"sleep":       true,
	"directory":   true,
	"git":         true,
	"secret":      true,
	"identity":    true,
	"exec":        true,
	"oci":         true,
	"solution":    true,
	"state":       true,
}

// repatriatedBuiltinProviderNames tracks built-in providers that formerly shipped
// as official catalog plugins so API/runtime allowlists and denylists can honor
// legacy "official/<name>" rules alongside "builtin/<name>" and bare names.
var repatriatedBuiltinProviderNames = map[string]bool{
	"directory": true,
	"env":       true,
	"exec":      true,
	"git":       true,
	"identity":  true,
	"metadata":  true,
	"oci":       true,
	"secret":    true,
	"sleep":     true,
}

// SourceBuiltin identifies a provider compiled into the host binary.
const SourceBuiltin = "builtin"

// SourcePlugin identifies an external plugin provider when no specific catalog
// or registry origin is attached (for example, flat registry or --plugin-dir).
const SourcePlugin = "plugin"

// InfoLookup is implemented by registries (such as ExecutionRegistry and Registry)
// that expose resolved provider version and source provenance by provider name.
type InfoLookup interface {
	ProviderInfo(name string) (version, source string, found bool)
}

// WithInfoLookup is implemented by registries (such as ExecutionRegistry
// and Registry) that atomically resolve a Provider alongside its concrete
// registration version and source provenance in a single lookup.
type WithInfoLookup interface {
	GetWithInfo(name string) (p Provider, version, source string, found bool)
}

// DescriptorVersion extracts the stringified semver from a provider's descriptor,
// returning an empty string when the provider, descriptor, or version is nil.
func DescriptorVersion(p Provider) string {
	if p == nil {
		return ""
	}
	desc := p.Descriptor()
	if desc == nil || desc.Version == nil {
		return ""
	}
	return desc.Version.String()
}

// InfoFromInstance derives version and source provenance from a single
// provider instance in a flat registry, honoring optional ProviderVersion()
// and ProviderSource() hooks bound to external plugin wrappers.
func InfoFromInstance(name string, p Provider) (version, source string) {
	version = DescriptorVersion(p)
	if vp, ok := p.(interface{ ProviderVersion() string }); ok {
		if v := vp.ProviderVersion(); v != "" {
			version = v
		}
	}
	if sp, ok := p.(interface{ ProviderSource() string }); ok {
		if s := sp.ProviderSource(); s != "" {
			return version, s
		}
	}
	if IsBuiltinProvider(name) {
		return version, SourceBuiltin
	}
	if dyn, ok := p.(DynamicCredentialStreamingProvider); ok && dyn.UsesDynamicHostCredentials() {
		return version, SourcePlugin
	}
	return version, ""
}

func providerInfoFromInstance(name string, p Provider) (version, source string) {
	return InfoFromInstance(name, p)
}

func isNilRegistry(reg any) bool {
	if reg == nil {
		return true
	}
	rv := reflect.ValueOf(reg)
	if k := rv.Kind(); k == reflect.Pointer || k == reflect.Interface || k == reflect.Map || k == reflect.Func || k == reflect.Chan || k == reflect.Slice {
		return rv.IsNil()
	}
	return false
}

// ResolveProvider atomically looks up a provider alongside its concrete
// registration version and source provenance so concurrent registrations in a
// shared registry cannot cause version drift between lookup and reporting.
func ResolveProvider(reg any, name string) (p Provider, version, source string, found bool) {
	if name == "" || isNilRegistry(reg) {
		return nil, "", "", false
	}
	if pwil, ok := reg.(WithInfoLookup); ok {
		return pwil.GetWithInfo(name)
	}
	if getter, ok := reg.(interface{ Get(string) (Provider, bool) }); ok {
		p, ok := getter.Get(name)
		if !ok || p == nil {
			return nil, "", "", false
		}
		if il, ok := reg.(InfoLookup); ok {
			if v, s, infoOK := il.ProviderInfo(name); infoOK {
				return p, v, s, true
			}
		}
		v, s := providerInfoFromInstance(name, p)
		return p, v, s, true
	}
	return nil, "", "", false
}

// ResolveProviderInfo returns the resolved version and source provenance for
// provider name in reg. It prefers InfoLookup when implemented (preserving
// per-execution catalog origin from ExecutionRegistry) and falls back to
// Get(name) + descriptor/builtin inspection for plain or mock registries.
func ResolveProviderInfo(reg any, name string) (version, source string, found bool) {
	if name == "" || isNilRegistry(reg) {
		return "", "", false
	}
	if il, ok := reg.(InfoLookup); ok {
		return il.ProviderInfo(name)
	}
	_, version, source, found = ResolveProvider(reg, name)
	return version, source, found
}

// IsBuiltinProvider reports whether name is a built-in provider shipped with
// the scafctl binary. Built-in providers are always pre-registered and must
// not be fetched from a catalog.
func IsBuiltinProvider(name string) bool {
	return builtinProviderNames[name]
}

// IsRepatriatedBuiltinProvider reports whether name is a built-in provider that
// previously shipped as an official catalog plugin.
func IsRepatriatedBuiltinProvider(name string) bool {
	return builtinProviderNames[name] && repatriatedBuiltinProviderNames[name]
}

// ArtifactName returns the underlying provider artifact name for p when p is
// wrapped or aliased, falling back to p's descriptor name and then fallback.
func ArtifactName(p Provider, fallback string) string {
	if p != nil {
		if ap, ok := p.(interface{ ProviderArtifactName() string }); ok {
			if underlying := ap.ProviderArtifactName(); underlying != "" {
				return underlying
			}
		}
		if d := p.Descriptor(); d != nil && d.Name != "" {
			return d.Name
		}
	}
	return fallback
}

// IsBuiltinProviderDependency reports whether a plugin dependency with the
// given attributes resolves to a compiled-in provider rather than an external
// plugin artifact. Entries carrying explicit local-build or registry sources,
// or pinned to non-official custom catalogs, stay external.
func IsBuiltinProviderDependency(kind, artifactName, catalogName string, hasBuilt, hasRegistry bool) bool {
	if kind != "" && kind != "provider" {
		return false
	}
	if hasBuilt || hasRegistry {
		return false
	}
	if catalogName != "" && !strings.EqualFold(catalogName, "official") && !strings.EqualFold(catalogName, SourceBuiltin) {
		return false
	}
	return IsBuiltinProvider(artifactName)
}

type MockProvider struct {
	ExecuteFunc    func() (*Output, error)
	DescriptorFunc func() *Descriptor
	Name           string
}

func (m *MockProvider) Execute(_ context.Context, _ any) (*Output, error) {
	if m.ExecuteFunc == nil {
		return &Output{}, nil
	}
	return m.ExecuteFunc()
}

func (m *MockProvider) Descriptor() *Descriptor {
	if m.DescriptorFunc == nil {
		return &Descriptor{
			Name:         m.Name,
			APIVersion:   "v1",
			Version:      semver.MustParse("1.0.0"),
			Description:  "A test provider",
			Capabilities: []Capability{CapabilityFrom},
			Schema: &jsonschema.Schema{
				Type: "object",
				Properties: map[string]*jsonschema.Schema{
					"test": {Type: "string"},
				},
			},
			OutputSchemas: map[Capability]*jsonschema.Schema{
				CapabilityFrom: {
					Type: "object",
					Properties: map[string]*jsonschema.Schema{
						"result": {Type: "string"},
					},
				},
			},
		}
	}
	return m.DescriptorFunc()
}
