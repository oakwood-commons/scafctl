// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package lint

import (
	"fmt"
	"strings"

	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/spec"
)

const (
	execProviderName                 = "exec"
	execFailOnErrorInput             = "failOnError"
	ruleExecSourceWithoutFailOnError = "exec-source-without-fail-on-error"
)

// lintExecFallbackSources warns when a non-final 'exec' source in a resolver's
// resolve.with fallback chain does not fail on non-zero exit codes. The built-in
// 'exec' provider defaults failOnError to true, so omitted inputs fall through
// safely unless failOnError is explicitly disabled (including via bundle.plugins
// defaults) or an explicitly sourced external exec plugin is used without
// failOnError: true.
func lintExecFallbackSources(sol *solution.Solution, result *Result) {
	if sol == nil || len(sol.Spec.Resolvers) == 0 {
		return
	}

	execDefaults := execPluginDefaults(sol)
	defaultTrue := execDefaultsToFailOnError(sol)

	for _, name := range sortedResolverKeys(sol.Spec.Resolvers) {
		res := sol.Spec.Resolvers[name]
		if res == nil || res.Resolve == nil || len(res.Resolve.With) < 2 {
			continue
		}

		for i := 0; i < len(res.Resolve.With)-1; i++ {
			step := res.Resolve.With[i]

			switch {
			case step.Provider == execProviderName && step.Call == "":
				var vr *spec.ValueRef
				if step.Inputs != nil {
					var exists bool
					vr, exists = step.Inputs[execFailOnErrorInput]
					if !exists && execDefaults != nil {
						vr = execDefaults[execFailOnErrorInput]
					}
				}
				if execFailOnErrorSatisfied(vr, defaultTrue) {
					continue
				}

				location := fmt.Sprintf("resolvers.%s.resolve.with[%d]", name, i)
				msg := fmt.Sprintf("resolver '%s' uses 'exec' source at resolve.with[%d] before a fallback source without 'failOnError: true'; non-zero exit codes succeed with empty output and prevent subsequent sources from running", name, i)
				suggestion := "Add 'failOnError: true' to the exec source inputs (or via bundle.plugins defaults) so non-zero exit codes fall through to the next source in resolve.with"
				if defaultTrue {
					msg = fmt.Sprintf("resolver '%s' uses 'exec' source at resolve.with[%d] before a fallback source with 'failOnError' disabled; non-zero exit codes succeed with empty output and prevent subsequent sources from running", name, i)
					suggestion = "Remove 'failOnError: false' or set 'failOnError: true' on the exec source inputs so non-zero exit codes fall through to the next source in resolve.with"
				}
				result.addFinding(
					SeverityWarning,
					"provider",
					location,
					msg,
					suggestion,
					ruleExecSourceWithoutFailOnError,
				)

			case step.Call != "" && step.Provider == "":
				def, ok := sol.Spec.Calls[step.Call]
				if !ok || def == nil || def.Provider != execProviderName {
					continue
				}
				// Call definitions do not inherit bundle.plugins defaults (matching MergePluginDefaults).
				if execFailOnErrorSatisfied(def.Inputs[execFailOnErrorInput], defaultTrue) {
					continue
				}

				location := fmt.Sprintf("resolvers.%s.resolve.with[%d]", name, i)
				msg := fmt.Sprintf("resolver '%s' invokes call '%s' (exec) at resolve.with[%d] before a fallback source without 'failOnError: true'; non-zero exit codes succeed with empty output and prevent subsequent sources from running", name, step.Call, i)
				suggestion := fmt.Sprintf("Add 'failOnError: true' to spec.calls.%s.inputs so non-zero exit codes fall through to the next source in resolve.with", step.Call)
				if defaultTrue {
					msg = fmt.Sprintf("resolver '%s' invokes call '%s' (exec) at resolve.with[%d] before a fallback source with 'failOnError' disabled; non-zero exit codes succeed with empty output and prevent subsequent sources from running", name, step.Call, i)
					suggestion = fmt.Sprintf("Remove 'failOnError: false' or set 'failOnError: true' on spec.calls.%s.inputs so non-zero exit codes fall through to the next source in resolve.with", step.Call)
				}
				result.addFinding(
					SeverityWarning,
					"provider",
					location,
					msg,
					suggestion,
					ruleExecSourceWithoutFailOnError,
				)
			}
		}
	}
}

func execPluginEntry(sol *solution.Solution) *solution.PluginDependency {
	if sol == nil {
		return nil
	}
	var entry *solution.PluginDependency
	for i := range sol.Bundle.Plugins {
		p := &sol.Bundle.Plugins[i]
		if (p.Kind == "" || p.Kind == solution.PluginKindProvider) && p.LocalName() == execProviderName {
			entry = p
		}
	}
	return entry
}

// execDefaultsToFailOnError reports whether the solution's exec provider
// resolves to the built-in implementation (which defaults failOnError to true).
// Explicitly sourced external exec plugins (custom registry, local build, or
// non-official catalog) retain the false default check.
func execDefaultsToFailOnError(sol *solution.Solution) bool {
	p := execPluginEntry(sol)
	if p == nil {
		return true
	}
	return provider.IsBuiltinProviderDependency(string(p.PluginKind()), p.ArtifactName(), p.CatalogName(), p.HasBuilt(), p.HasRegistry())
}

// execPluginDefaults returns the default inputs configured on a bundle.plugins
// provider entry whose local name is "exec", matching MergePluginDefaults.
// Runtime provider registration keys providers by the name returned from the
// plugin binary's GetProviders RPC ("exec") rather than the OCI artifact leaf.
func execPluginDefaults(sol *solution.Solution) map[string]*spec.ValueRef {
	return providerPluginDefaults(sol, execProviderName)
}

// execFailOnErrorSatisfied reports whether vr configures failOnError to a
// non-false value (or falls back to defaultTrue when omitted). Dynamic
// references (rslvr, tmpl, scrt, tkn, and CEL expressions other than literal
// "false") are treated as satisfied to avoid false positives when failOnError
// is parameterized.
func execFailOnErrorSatisfied(vr *spec.ValueRef, defaultTrue bool) bool {
	if vr == nil {
		return defaultTrue
	}
	if vr.Expr != nil {
		return strings.TrimSpace(string(*vr.Expr)) != "false"
	}
	if vr.Resolver != nil || vr.Tmpl != nil || vr.Secret != nil || vr.Token != nil {
		return true
	}
	if vr.Literal == nil {
		return defaultTrue
	}
	b, ok := vr.Literal.(bool)
	return ok && b
}
