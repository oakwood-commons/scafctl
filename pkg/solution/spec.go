// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package solution

import (
	"sort"

	"github.com/oakwood-commons/scafctl/pkg/action"
	"github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/oakwood-commons/scafctl/pkg/solution/soltesting"
	"github.com/oakwood-commons/scafctl/pkg/spec"
)

// Spec defines the execution specification for a solution.
// It contains resolvers that perform data resolution, transformation, and validation,
// and optionally a workflow that defines actions to execute.
type Spec struct {
	// Resolvers is a map of resolver definitions keyed by their name.
	// Resolver names must be unique and cannot start with "__" (reserved for internal use).
	Resolvers map[string]*resolver.Resolver `json:"resolvers,omitempty" yaml:"resolvers,omitempty" doc:"Resolver definitions keyed by name"`

	// Calls is a map of reusable, provider-agnostic call definitions keyed by name.
	// A call declares typed arguments plus a provider and inputs, and can be
	// invoked from any resolve/transform/validate step or action via call + args.
	Calls map[string]*spec.Call `json:"calls,omitempty" yaml:"calls,omitempty" doc:"Reusable, provider-agnostic call definitions keyed by name"`

	// Functions is a map of solution-author-defined Go template helper functions
	// keyed by name. Each function declares ordered, typed parameters and exactly
	// one body (a CEL expression or a Go template) and becomes callable from every
	// Go template the solution renders as {{ name arg... }}.
	Functions map[string]*spec.Function `json:"functions,omitempty" yaml:"functions,omitempty" doc:"Author-defined Go template helper functions keyed by name"`

	// Workflow defines the action execution specification.
	// Actions consume resolved data from resolvers and perform side-effect operations.
	// All resolvers are evaluated before any action execution begins.
	Workflow *action.Workflow `json:"workflow,omitempty" yaml:"workflow,omitempty" doc:"Action workflow specification"`

	// Testing groups all test-related configuration (test cases and config) under one property.
	Testing *soltesting.TestSuite `json:"testing,omitempty" yaml:"testing,omitempty" doc:"Test suite configuration"`

	// Options holds optional tuning parameters for the solution.
	Options *SpecOptions `json:"options,omitempty" yaml:"options,omitempty" doc:"Optional solution-level configuration"`
}

// SpecOptions holds optional tuning parameters for a solution.
type SpecOptions struct {
	// CEL configures CEL expression evaluation for this solution.
	CEL *CELOptions `json:"cel,omitempty" yaml:"cel,omitempty" doc:"CEL expression evaluation options"`
}

// CELOptions configures CEL expression evaluation at the solution level.
type CELOptions struct {
	// CostLimit overrides the global CEL cost limit for this solution.
	// The effective limit is min(solutionLimit, globalLimit) — a solution
	// cannot raise the limit above the operator-configured global default.
	// Set to 0 to use the global default.
	CostLimit *uint64 `json:"costLimit,omitempty" yaml:"costLimit,omitempty" doc:"CEL cost limit override (0 = use global default)" example:"2000000"`
}

// ResolversToSlice converts the Resolvers map to a slice for execution.
// It ensures each resolver's Name field is set to match its map key.
func (s *Spec) ResolversToSlice() []*resolver.Resolver {
	if s == nil || s.Resolvers == nil {
		return nil
	}

	result := make([]*resolver.Resolver, 0, len(s.Resolvers))
	for name, r := range s.Resolvers {
		if r == nil {
			continue
		}
		// Ensure the resolver's Name matches its key in the map
		if r.Name != name {
			r.Name = name
		}
		result = append(result, r)
	}
	return result
}

// HasResolvers returns true if the spec contains any resolver definitions.
func (s *Spec) HasResolvers() bool {
	return s != nil && len(s.Resolvers) > 0
}

// HasCalls returns true if the spec contains any call definitions.
func (s *Spec) HasCalls() bool {
	return s != nil && len(s.Calls) > 0
}

// HasFunctions returns true if the spec contains any author-defined function
// definitions.
func (s *Spec) HasFunctions() bool {
	return s != nil && len(s.Functions) > 0
}

// HasWorkflow returns true if the spec contains a workflow definition.
func (s *Spec) HasWorkflow() bool {
	return s != nil && s.Workflow != nil
}

// HasActions returns true if the workflow contains any actions (regular or finally).
func (s *Spec) HasActions() bool {
	if !s.HasWorkflow() {
		return false
	}
	return len(s.Workflow.Actions) > 0 || len(s.Workflow.Finally) > 0
}

// HasTesting returns true if the spec has a testing suite defined.
func (s *Spec) HasTesting() bool {
	return s != nil && s.Testing != nil
}

// HasTests returns true if the spec contains any test definitions.
func (s *Spec) HasTests() bool {
	return s != nil && s.Testing.HasCases()
}

// HasTestConfig returns true if the spec has test configuration.
func (s *Spec) HasTestConfig() bool {
	return s != nil && s.Testing.HasConfig()
}

// ReferencedProviderNames returns the unique, sorted set of provider names
// referenced across all resolver phases (resolve, transform, validate), reusable
// call definitions, and workflow actions (actions, finally). Used to determine
// which providers must be registered before execution.
func (s *Spec) ReferencedProviderNames() []string {
	if s == nil {
		return nil
	}
	seen := make(map[string]struct{})
	for _, r := range s.Resolvers {
		if r == nil {
			continue
		}
		if r.Resolve != nil {
			for _, src := range r.Resolve.With {
				if src.Provider != "" {
					seen[src.Provider] = struct{}{}
				}
			}
		}
		if r.Transform != nil {
			for _, t := range r.Transform.With {
				if t.Provider != "" {
					seen[t.Provider] = struct{}{}
				}
			}
		}
		if r.Validate != nil {
			for _, v := range r.Validate.With {
				if v.Provider != "" {
					seen[v.Provider] = struct{}{}
				}
			}
		}
	}
	for _, c := range s.Calls {
		if c != nil && c.Provider != "" {
			seen[c.Provider] = struct{}{}
		}
	}
	if s.Workflow != nil {
		for _, a := range s.Workflow.Actions {
			if a.Provider != "" {
				seen[a.Provider] = struct{}{}
			}
		}
		for _, a := range s.Workflow.Finally {
			if a.Provider != "" {
				seen[a.Provider] = struct{}{}
			}
		}
	}
	names := make([]string, 0, len(seen))
	for name := range seen {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// ReferencedAuthHandlerNames returns the unique, sorted set of auth handler
// names statically referenced in the solution spec (via the identity provider's
// literal "handler" input or tkn: ValueRefs across resolvers, workflow actions,
// finally actions, and spec.calls).
func (s *Spec) ReferencedAuthHandlerNames() []string {
	if s == nil {
		return nil
	}
	seen := make(map[string]struct{})

	addValueRefs := func(m map[string]*spec.ValueRef) {
		for _, vr := range m {
			for _, h := range vr.ReferencedAuthHandlers() {
				seen[h] = struct{}{}
			}
		}
	}
	addValueRef := func(vr *spec.ValueRef) {
		for _, h := range vr.ReferencedAuthHandlers() {
			seen[h] = struct{}{}
		}
	}

	// Helper: extract handler name from an inputs map if it uses the identity provider,
	// plus any tkn: ValueRefs in the map.
	extractStep := func(providerName string, inputs, args map[string]*resolver.ValueRef) {
		addValueRefs(inputs)
		addValueRefs(args)
		if providerName != "identity" || inputs == nil {
			return
		}
		handlerRef, ok := inputs["handler"]
		if !ok || handlerRef == nil {
			return
		}
		// Only extract statically-known literal string values, stripping any
		// @profile selector so auto-resolution fetches the base auth handler.
		if str, ok := handlerRef.Literal.(string); ok && str != "" {
			if base, _ := auth.ParseProfileKey(str); base != "" {
				seen[base] = struct{}{}
			}
		}
	}

	for _, r := range s.Resolvers {
		if r == nil {
			continue
		}
		if r.Resolve != nil {
			for _, src := range r.Resolve.With {
				extractStep(src.Provider, src.Inputs, src.Args)
				if src.ForEach != nil {
					addValueRef(src.ForEach.In)
				}
			}
		}
		if r.Transform != nil {
			for _, t := range r.Transform.With {
				extractStep(t.Provider, t.Inputs, t.Args)
				if t.ForEach != nil {
					addValueRef(t.ForEach.In)
				}
			}
		}
		if r.Validate != nil {
			for _, v := range r.Validate.With {
				extractStep(v.Provider, v.Inputs, v.Args)
				addValueRef(v.Message)
			}
		}
		if r.Messages != nil {
			addValueRef(r.Messages.Error)
		}
	}

	if s.Workflow != nil {
		addValueRef(s.Workflow.DefaultOutputDir)
		addValueRefs(s.Workflow.Env)
		for _, act := range s.Workflow.Actions {
			if act == nil {
				continue
			}
			extractStep(act.Provider, act.Inputs, act.Args)
			if act.ForEach != nil {
				addValueRef(act.ForEach.In)
			}
		}
		for _, act := range s.Workflow.Finally {
			if act == nil {
				continue
			}
			extractStep(act.Provider, act.Inputs, act.Args)
			if act.ForEach != nil {
				addValueRef(act.ForEach.In)
			}
		}
		for _, out := range s.Workflow.Outputs {
			if out != nil {
				addValueRef(out.Value)
			}
		}
	}

	for _, c := range s.Calls {
		if c == nil {
			continue
		}
		extractStep(c.Provider, c.Inputs, nil)
	}

	if len(seen) == 0 {
		return nil
	}

	names := make([]string, 0, len(seen))
	for name := range seen {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}
