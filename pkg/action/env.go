// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package action

import (
	"context"
	"fmt"
	"maps"
	"path"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/oakwood-commons/scafctl/pkg/gotmpl"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/spec"
)

// EnvVarNameRegex matches valid POSIX-style environment variable names.
var EnvVarNameRegex = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)

// knownNonExecOfficialProviders lists official catalog provider artifact names
// whose schemas do not accept an inputs.env map. Kept in sync with
// pkg/provider/official.DefaultProviders() by unit tests.
var knownNonExecOfficialProviders = map[string]bool{
	"cosign":     true,
	"directory":  true,
	"env":        true,
	"git":        true,
	"github":     true,
	"hcl":        true,
	"identity":   true,
	"kubeconfig": true,
	"metadata":   true,
	"oci":        true,
	"secret":     true,
	"sleep":      true,
}

// ValidateEnvVarName checks that name is a valid environment variable identifier.
func ValidateEnvVarName(name string) error {
	if !EnvVarNameRegex.MatchString(name) {
		return fmt.Errorf("environment variable name %q must match ^[a-zA-Z_][a-zA-Z0-9_]*$", name)
	}
	return nil
}

// KnownNonExecOfficialProviderNames returns the sorted list of official catalog
// provider artifact names that do not accept workflow.env.
func KnownNonExecOfficialProviderNames() []string {
	out := make([]string, 0, len(knownNonExecOfficialProviders))
	for name := range knownNonExecOfficialProviders {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// SchemaAcceptsWorkflowEnv reports whether a JSON Schema property accepts an
// object/map value suitable for workflow.env inheritance (including unconstrained
// AnyProp schemas where Type is empty, as used by the exec provider).
func SchemaAcceptsWorkflowEnv(s *jsonschema.Schema) bool {
	if s == nil {
		return false
	}
	if s.Type == "object" || slices.Contains(s.Types, "object") {
		return true
	}
	if s.Type == "" && len(s.Types) == 0 && len(s.AnyOf) == 0 && len(s.OneOf) == 0 && len(s.Enum) == 0 && s.Const == nil {
		return true
	}
	for _, sub := range s.AnyOf {
		if SchemaAcceptsWorkflowEnv(sub) {
			return true
		}
	}
	for _, sub := range s.OneOf {
		if SchemaAcceptsWorkflowEnv(sub) {
			return true
		}
	}
	return false
}

// DescriptorAcceptsWorkflowEnv reports whether desc declares an "env" input
// property whose schema accepts an object/map value.
func DescriptorAcceptsWorkflowEnv(desc *provider.Descriptor) bool {
	if desc == nil || desc.Schema == nil || len(desc.Schema.Properties) == 0 {
		return false
	}
	envProp, ok := desc.Schema.Properties["env"]
	if !ok || envProp == nil {
		return false
	}
	return SchemaAcceptsWorkflowEnv(envProp)
}

// ProviderAcceptsWorkflowEnv reports whether providerName accepts inherited
// workflow.env entries. When lookup yields a loaded Descriptor, its schema is
// authoritative. When no Descriptor is loaded yet (for example during static
// resolver-pruning or offline graph rendering), built-in providers and known
// non-exec official providers are excluded while exec and unknown external
// plugins are conservatively accepted.
func ProviderAcceptsWorkflowEnv(providerName string, lookup any, pluginAliases map[string]string) bool {
	if providerName == "" {
		return false
	}
	if desc := lookupProviderDescriptor(lookup, providerName); desc != nil {
		return DescriptorAcceptsWorkflowEnv(desc)
	}

	artifact := canonicalPluginArtifactName(providerName, pluginAliases)
	if provider.IsBuiltinProvider(artifact) || knownNonExecOfficialProviders[artifact] {
		return false
	}
	return true
}

// AcceptsWorkflowEnv reports whether act (either a direct provider action
// or a call-based action resolved through calls) targets a provider that
// accepts workflow.env defaults.
func AcceptsWorkflowEnv(act *Action, calls map[string]*spec.Call, lookup any, pluginAliases map[string]string) bool {
	if act == nil {
		return false
	}
	provName := act.Provider
	if act.HasCall() {
		def := calls[act.Call]
		if def == nil {
			return false
		}
		provName = def.Provider
	}
	return ProviderAcceptsWorkflowEnv(provName, lookup, pluginAliases)
}

func lookupProviderDescriptor(lookup any, name string) *provider.Descriptor {
	if isNilLookup(lookup) || name == "" {
		return nil
	}
	if dl, ok := lookup.(provider.DescriptorLookup); ok && dl != nil {
		if desc := dl(name); desc != nil {
			return desc
		}
	}
	if fn, ok := lookup.(func(string) *provider.Descriptor); ok && fn != nil {
		if desc := fn(name); desc != nil {
			return desc
		}
	}
	if dlp, ok := lookup.(interface {
		DescriptorLookup() provider.DescriptorLookup
	}); ok {
		if dl := dlp.DescriptorLookup(); dl != nil {
			if desc := dl(name); desc != nil {
				return desc
			}
		}
	}
	if reg, ok := lookup.(interface {
		Get(string) (provider.Provider, bool)
	}); ok {
		if p, exists := reg.Get(name); exists && p != nil {
			return p.Descriptor()
		}
	}
	return nil
}

func isNilLookup(v any) bool {
	if v == nil {
		return true
	}
	rv := reflect.ValueOf(v)
	if k := rv.Kind(); k == reflect.Pointer || k == reflect.Interface || k == reflect.Map || k == reflect.Func || k == reflect.Chan || k == reflect.Slice {
		return rv.IsNil()
	}
	return false
}

func canonicalPluginArtifactName(providerName string, pluginAliases map[string]string) string {
	target := providerName
	if mapped, ok := pluginAliases[providerName]; ok && mapped != "" {
		target = mapped
	}
	target = path.Base(target)
	if idx := strings.IndexAny(target, "@:"); idx > 0 {
		target = target[:idx]
	}
	target = strings.TrimPrefix(target, "scafctl-plugin-")
	if strings.HasSuffix(target, "-provider") && target != "provider" {
		trimmed := strings.TrimPrefix(strings.TrimSuffix(target, "-provider"), "scafctl-")
		if trimmed != "" {
			target = trimmed
		}
	}
	return target
}

// WorkflowEnvValueIsDeferred reports whether a workflow.env ValueRef depends on
// runtime executor state (__cwd, __execution) or credentials (scrt:, tkn:) and
// therefore must be resolved by Executor rather than BuildGraph.
func WorkflowEnvValueIsDeferred(vr *spec.ValueRef) bool {
	if vr == nil {
		return false
	}
	return referencesActionsOrAlias(vr, nil) || vr.ContainsCredentialRef()
}

// WorkflowEnvHasDeferred reports whether any entry in env requires runtime
// evaluation in Executor.
func WorkflowEnvHasDeferred(env map[string]*spec.ValueRef) bool {
	for _, vr := range env {
		if WorkflowEnvValueIsDeferred(vr) {
			return true
		}
	}
	return false
}

// MergeEnvMap merges baseEnv underneath overrideVal when overrideVal is nil or
// a string-keyed map, returning a fresh map where override keys take precedence.
// Non-map override values are returned unchanged so downstream schema coercion
// reports the invalid type accurately.
func MergeEnvMap(baseEnv map[string]any, hasOverride bool, overrideVal any) any {
	if len(baseEnv) == 0 {
		return overrideVal
	}
	if !hasOverride || overrideVal == nil {
		return maps.Clone(baseEnv)
	}
	switch typed := overrideVal.(type) {
	case map[string]any:
		merged := make(map[string]any, len(baseEnv)+len(typed))
		maps.Copy(merged, baseEnv)
		maps.Copy(merged, typed)
		return merged
	case map[string]string:
		merged := make(map[string]any, len(baseEnv)+len(typed))
		maps.Copy(merged, baseEnv)
		for k, v := range typed {
			merged[k] = v
		}
		return merged
	default:
		return overrideVal
	}
}

// ResolveWorkflowEnvMap evaluates all entries in env in sorted key order against
// resolverData and additionalVars (__cwd, __execution).
func ResolveWorkflowEnvMap(
	ctx context.Context,
	env map[string]*spec.ValueRef,
	resolverData map[string]any,
	additionalVars map[string]any,
) (map[string]any, error) {
	if len(env) == 0 {
		return nil, nil
	}
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	resolved := make(map[string]any, len(env))
	for _, k := range keys {
		vr := env[k]
		if vr == nil {
			resolved[k] = nil
			continue
		}
		val, err := evaluateValueRefWithActionVars(ctx, vr, resolverData, additionalVars, nil)
		if err != nil {
			return nil, fmt.Errorf("failed to resolve workflow.env.%s: %w", k, err)
		}
		resolved[k] = val
	}
	return resolved, nil
}

// ResolveDeferredWorkflowEnvMap evaluates only deferred entries in env in
// sorted key order against resolverData and additionalVars (__cwd, __execution).
// Static entries already materialized during BuildGraph are skipped so
// non-deterministic static expressions evaluate once per run.
func ResolveDeferredWorkflowEnvMap(
	ctx context.Context,
	env map[string]*spec.ValueRef,
	resolverData map[string]any,
	additionalVars map[string]any,
) (map[string]any, error) {
	if len(env) == 0 {
		return nil, nil
	}
	keys := make([]string, 0, len(env))
	for k, vr := range env {
		if WorkflowEnvValueIsDeferred(vr) {
			keys = append(keys, k)
		}
	}
	if len(keys) == 0 {
		return nil, nil
	}
	sort.Strings(keys)

	resolved := make(map[string]any, len(keys))
	for _, k := range keys {
		vr := env[k]
		val, err := evaluateValueRefWithActionVars(ctx, vr, resolverData, additionalVars, nil)
		if err != nil {
			return nil, fmt.Errorf("failed to resolve workflow.env.%s: %w", k, err)
		}
		resolved[k] = val
	}
	return resolved, nil
}

func cloneEnvOverrideValue(v any) any {
	switch typed := v.(type) {
	case map[string]any:
		return maps.Clone(typed)
	case map[string]string:
		return maps.Clone(typed)
	default:
		return v
	}
}

type workflowEnvMaterializer struct {
	raw       map[string]*spec.ValueRef
	evaluated bool
	static    map[string]any
	err       error
}

func newWorkflowEnvMaterializer(raw map[string]*spec.ValueRef) *workflowEnvMaterializer {
	return &workflowEnvMaterializer{raw: raw}
}

func (m *workflowEnvMaterializer) resolveStatic(ctx context.Context, resolverData map[string]any) (map[string]any, error) {
	if m == nil || len(m.raw) == 0 {
		return nil, nil
	}
	if m.evaluated {
		return m.static, m.err
	}
	m.evaluated = true

	keys := make([]string, 0, len(m.raw))
	for k := range m.raw {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	static := make(map[string]any, len(m.raw))
	for _, k := range keys {
		vr := m.raw[k]
		if vr == nil {
			static[k] = nil
			continue
		}
		if WorkflowEnvValueIsDeferred(vr) {
			continue
		}
		val, err := vr.Resolve(ctx, resolverData, nil)
		if err != nil {
			m.err = fmt.Errorf("failed to materialize workflow.env.%s: %w", k, err)
			return nil, m.err
		}
		static[k] = val
	}
	if len(static) > 0 {
		m.static = static
	}
	return m.static, nil
}

// collectTopLevelActionAliasRefs collects any references to action aliases in
// vr (via CEL top-level identifiers or Go template root paths other than ._.*).
func collectTopLevelActionAliasRefs(vr *spec.ValueRef, allAliases map[string]string) []string {
	if vr == nil || len(allAliases) == 0 {
		return nil
	}
	found := make(map[string]bool)
	collectAliasRefsFromValueRef(vr, allAliases, found, 0)
	if len(found) == 0 {
		return nil
	}
	out := make([]string, 0, len(found))
	for name := range found {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

func collectAliasRefsFromValueRef(vr *spec.ValueRef, allAliases map[string]string, found map[string]bool, depth int) {
	if vr == nil || depth > maxDeferredLiteralDepth {
		return
	}
	if vr.Expr != nil {
		if reqVars, err := vr.Expr.RequiredVariables(context.Background()); err == nil {
			for _, v := range reqVars {
				if _, isAlias := allAliases[v]; isAlias {
					found[v] = true
				}
			}
		}
	}
	if vr.Tmpl != nil {
		if refs, err := gotmpl.GetGoTemplateReferences(string(*vr.Tmpl), "", ""); err == nil {
			for _, ref := range refs {
				if ref.Scoped {
					continue
				}
				p := strings.TrimPrefix(ref.Path, ".")
				root, _, _ := strings.Cut(p, ".")
				if root != "_" {
					if _, isAlias := allAliases[root]; isAlias {
						found[root] = true
					}
				}
			}
		}
	}
	if vr.Literal != nil {
		collectAliasRefsFromLiteral(vr.Literal, allAliases, found, depth+1)
	}
}

func collectAliasRefsFromLiteral(val any, allAliases map[string]string, found map[string]bool, depth int) {
	if val == nil || depth > maxDeferredLiteralDepth {
		return
	}
	switch typed := val.(type) {
	case map[string]any:
		if spec.IsValueRefMap(typed) {
			if nested, err := spec.ParseNestedValueRef(typed); err == nil {
				collectAliasRefsFromValueRef(nested, allAliases, found, depth+1)
			}
			return
		}
		for _, child := range typed {
			collectAliasRefsFromLiteral(child, allAliases, found, depth+1)
		}
	case []any:
		for _, child := range typed {
			collectAliasRefsFromLiteral(child, allAliases, found, depth+1)
		}
	}
}
