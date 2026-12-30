// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package lint

import (
	"fmt"
	"strings"

	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/spec"
)

const (
	envProviderName            = "env"
	envOperationInput          = "operation"
	ruleUnreachableEnvFallback = "unreachable-env-fallback"
)

// lintEnvFallbackSources warns when a non-final 'env' source in resolve.with
// performs an unguarded 'get' operation without a resolve.until condition.
// Because 'env' 'get' succeeds with an empty string and exists: false when an
// environment variable is unset (unless validation rejects it), subsequent
// resolve.with fallback sources are never reached.
func lintEnvFallbackSources(sol *solution.Solution, result *Result) {
	if sol == nil || len(sol.Spec.Resolvers) == 0 {
		return
	}

	envDefaults := providerPluginDefaults(sol, envProviderName)

	for _, name := range sortedResolverKeys(sol.Spec.Resolvers) {
		res := sol.Spec.Resolvers[name]
		if res == nil || res.Resolve == nil || res.Resolve.Until != nil || len(res.Resolve.With) < 2 {
			continue
		}

		for i := 0; i < len(res.Resolve.With)-1; i++ {
			step := res.Resolve.With[i]
			if step.When != nil {
				continue
			}

			switch {
			case step.Provider == envProviderName && step.Call == "":
				var vr *spec.ValueRef
				var exists bool
				if step.Inputs != nil {
					vr, exists = step.Inputs[envOperationInput]
				}
				if !exists && step.Inputs != nil && envDefaults != nil {
					vr = envDefaults[envOperationInput]
				}
				if !envOperationIsGet(vr) {
					continue
				}

				location := fmt.Sprintf("resolvers.%s.resolve.with[%d]", name, i)
				result.addFinding(
					SeverityWarning,
					"provider",
					location,
					fmt.Sprintf("resolver '%s' uses 'env' source at resolve.with[%d] before a fallback source; 'env' 'get' succeeds when the variable is unset so subsequent fallback sources are unreachable", name, i),
					"Use 'inputs.default' on the 'env' step (with 'raw: true' if a plain string is expected) or guard the step with 'when' / handle fallback in 'transform'",
					ruleUnreachableEnvFallback,
				)

			case step.Call != "" && step.Provider == "":
				def, ok := sol.Spec.Calls[step.Call]
				if !ok || def == nil || def.Provider != envProviderName {
					continue
				}
				vr, exists := step.Inputs[envOperationInput]
				if !exists {
					vr = def.Inputs[envOperationInput]
				}
				if !envOperationIsGet(vr) {
					continue
				}

				location := fmt.Sprintf("resolvers.%s.resolve.with[%d]", name, i)
				result.addFinding(
					SeverityWarning,
					"provider",
					location,
					fmt.Sprintf("resolver '%s' invokes call '%s' (env) at resolve.with[%d] before a fallback source; 'env' 'get' succeeds when the variable is unset so subsequent fallback sources are unreachable", name, step.Call, i),
					fmt.Sprintf("Set 'inputs.default' in spec.calls.%s.inputs (or at the call site) or guard the step with 'when' instead of relying on resolve.with fallback", step.Call),
					ruleUnreachableEnvFallback,
				)
			}
		}
	}
}

func envOperationIsGet(vr *spec.ValueRef) bool {
	if vr == nil {
		return true
	}
	if vr.Expr != nil || vr.Resolver != nil || vr.Tmpl != nil || vr.Secret != nil || vr.Token != nil {
		return false
	}
	s, ok := vr.Literal.(string)
	if !ok {
		return false
	}
	trimmed := strings.TrimSpace(s)
	return trimmed == "" || strings.EqualFold(trimmed, "get")
}
