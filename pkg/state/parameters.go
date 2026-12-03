// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package state

import (
	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/oakwood-commons/scafctl/pkg/spec"
)

// parameterProviderName is the provider resolvers use to read a parameter
// supplied on the command line.
const parameterProviderName = "parameter"

// Inputs of the parameter provider that name the parameters it reads.
const (
	parameterInputKey  = "key"
	parameterInputKeys = "keys"
	parameterInputAll  = "all"
)

// sensitiveParameterScope identifies the saved parameters that must never be
// persisted in plaintext: those read by a resolver that is sensitive or whose
// execution resolved or derived from a credential.
type sensitiveParameterScope struct {
	// all reports that every parameter must be masked, because a sensitive
	// resolver reads all of them ("all: true") or names the parameters it
	// reads dynamically, which cannot be resolved statically.
	all  bool
	keys map[string]struct{}
}

func (s *sensitiveParameterScope) empty() bool {
	return !s.all && len(s.keys) == 0
}

func (s *sensitiveParameterScope) covers(name string) bool {
	if s.all {
		return true
	}
	_, ok := s.keys[name]
	return ok
}

// sensitiveParameters returns the scope of parameters read, through the
// parameter provider's resolve step, by a resolver that is marked
// sensitive: true or whose result is credential-backed (it resolved or was
// derived from a scrt: or tkn: value). Only resolvers that ran can be
// credential-backed, so resolverCtx may be nil.
func sensitiveParameters(resolvers []*resolver.Resolver, resolverCtx *resolver.Context) sensitiveParameterScope {
	scope := sensitiveParameterScope{keys: make(map[string]struct{})}
	for _, r := range resolvers {
		if r == nil || r.Resolve == nil || !resolverIsSensitive(r, resolverCtx) {
			continue
		}
		for _, src := range r.Resolve.With {
			switch {
			case src.Provider == parameterProviderName:
				scope.addSource(src)
			case src.HasCall():
				// The body of a call is not visible here, so a call may read
				// any parameter.
				scope.all = true
			}
		}
	}
	return scope
}

func resolverIsSensitive(r *resolver.Resolver, resolverCtx *resolver.Context) bool {
	if r.Sensitive {
		return true
	}
	if resolverCtx == nil {
		return false
	}
	result, ok := resolverCtx.GetResult(r.Name)
	return ok && result != nil && result.CredentialBacked
}

// addSource records the parameters one parameter-provider source reads.
func (s *sensitiveParameterScope) addSource(src resolver.ProviderSource) {
	for _, input := range []string{parameterInputKey, parameterInputKeys} {
		ref := src.Inputs[input]
		if ref == nil {
			continue
		}
		switch literal := ref.Literal.(type) {
		case string:
			s.keys[literal] = struct{}{}
		case []string:
			for _, name := range literal {
				s.keys[name] = struct{}{}
			}
		case []any:
			for _, item := range literal {
				if name, ok := item.(string); ok {
					s.keys[name] = struct{}{}
				}
			}
		default:
			// A value that is not a literal name (a reference, expression or
			// template) names its parameters only at run time.
			if isDynamicValueRef(ref) {
				s.all = true
			}
		}
	}
	if ref := src.Inputs[parameterInputAll]; ref != nil {
		if all, ok := ref.Literal.(bool); ok {
			s.all = s.all || all
		} else if isDynamicValueRef(ref) {
			s.all = true
		}
	}
}

// isDynamicValueRef reports whether ref is evaluated at run time rather than
// written literally.
func isDynamicValueRef(ref *spec.ValueRef) bool {
	return ref.Resolver != nil || ref.Expr != nil || ref.Tmpl != nil || ref.Secret != nil || ref.Token != nil
}

// redactCovered returns params with the value of every parameter in scope
// replaced by masked, so a secret passed with -r never reaches a state file.
// params is returned unchanged when nothing needs masking; otherwise a copy is
// returned and params is left as the caller supplied it.
func redactCovered[V any](scope sensitiveParameterScope, params map[string]V, masked V) map[string]V {
	if len(params) == 0 || scope.empty() {
		return params
	}
	out := make(map[string]V, len(params))
	for name, value := range params {
		if scope.covers(name) {
			out[name] = masked
			continue
		}
		out[name] = value
	}
	return out
}

// redactInvocation masks the parameters in scope in the record of the current
// invocation held by stateData. The record is given a fresh map, so the
// caller's own parameter map keeps its values.
func redactInvocation(stateData *Data, scope sensitiveParameterScope) {
	stateData.Command.Parameters = redactCovered(scope, stateData.Command.Parameters, redact.RedactedPlaceholder)
}

// withoutRedactedParameters returns saved without the parameters whose
// persisted value is the redaction placeholder. A masked value is not the
// parameter's real value, so replaying it would hand a resolver the literal
// placeholder; the parameter is treated as not supplied instead and must be
// passed again.
func withoutRedactedParameters(saved map[string]any) map[string]any {
	masked := false
	for _, value := range saved {
		if value == redact.RedactedPlaceholder {
			masked = true
			break
		}
	}
	if !masked {
		return saved
	}
	out := make(map[string]any, len(saved))
	for name, value := range saved {
		if value != redact.RedactedPlaceholder {
			out[name] = value
		}
	}
	return out
}
