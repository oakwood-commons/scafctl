// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

// Package soldiff provides structural comparison of two solutions.
package soldiff

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/oakwood-commons/scafctl/pkg/action"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/inspect"
	"github.com/oakwood-commons/scafctl/pkg/solution/soltesting"
	"github.com/oakwood-commons/scafctl/pkg/spec"
	"gopkg.in/yaml.v3"
)

// Change represents a single structural difference between two solutions.
type Change struct {
	Field    string `json:"field" yaml:"field" doc:"Dot-separated path of the changed field" maxLength:"512" example:"spec.resolvers.appName"`
	Type     string `json:"type" yaml:"type" doc:"Change type (added, removed, changed)" maxLength:"16" example:"changed"`
	OldValue any    `json:"oldValue,omitempty" yaml:"oldValue,omitempty" doc:"Value before the change"`
	NewValue any    `json:"newValue,omitempty" yaml:"newValue,omitempty" doc:"Value after the change"`
}

// Result contains the diff output.
type Result struct {
	PathA   string   `json:"pathA" yaml:"pathA" doc:"Path to the first solution file" maxLength:"512" example:"solution-v1.yaml"`
	PathB   string   `json:"pathB" yaml:"pathB" doc:"Path to the second solution file" maxLength:"512" example:"solution-v2.yaml"`
	Changes []Change `json:"changes" yaml:"changes" doc:"List of structural differences" maxItems:"1000"`
	Summary Summary  `json:"summary" yaml:"summary" doc:"Summary counts by change type"`
}

// Summary counts changes by type.
type Summary struct {
	Total   int `json:"total" yaml:"total" doc:"Total number of changes" maximum:"10000" example:"5"`
	Added   int `json:"added" yaml:"added" doc:"Number of additions" maximum:"10000" example:"2"`
	Removed int `json:"removed" yaml:"removed" doc:"Number of removals" maximum:"10000" example:"1"`
	Changed int `json:"changed" yaml:"changed" doc:"Number of modifications" maximum:"10000" example:"2"`
}

// Compare performs a structural comparison of two solutions.
func Compare(solA, solB *solution.Solution) *Result {
	if solA == nil {
		solA = &solution.Solution{}
	}
	if solB == nil {
		solB = &solution.Solution{}
	}

	var changes []Change

	// Compare metadata
	if solA.Metadata.Name != solB.Metadata.Name {
		changes = append(changes, Change{Field: "metadata.name", Type: "changed", OldValue: solA.Metadata.Name, NewValue: solB.Metadata.Name})
	}
	if solA.Metadata.Description != solB.Metadata.Description {
		changes = append(changes, Change{Field: "metadata.description", Type: "changed", OldValue: solA.Metadata.Description, NewValue: solB.Metadata.Description})
	}
	if solA.Metadata.Version != nil && solB.Metadata.Version != nil {
		if solA.Metadata.Version.String() != solB.Metadata.Version.String() {
			changes = append(changes, Change{Field: "metadata.version", Type: "changed", OldValue: solA.Metadata.Version.String(), NewValue: solB.Metadata.Version.String()})
		}
	}

	// Compare resolvers
	resolversA := solA.Spec.Resolvers
	resolversB := solB.Spec.Resolvers
	for name, rB := range resolversB {
		if _, ok := resolversA[name]; !ok {
			changes = append(changes, Change{
				Field:    fmt.Sprintf("spec.resolvers.%s", name),
				Type:     "added",
				NewValue: normalizeResolver(rB),
			})
		}
	}
	for name, rA := range resolversA {
		if _, ok := resolversB[name]; !ok {
			changes = append(changes, Change{
				Field:    fmt.Sprintf("spec.resolvers.%s", name),
				Type:     "removed",
				OldValue: normalizeResolver(rA),
			})
		}
	}
	for name, rA := range resolversA {
		if rB, ok := resolversB[name]; ok {
			compareResolver(name, rA, rB, &changes)
		}
	}

	// Compare reusable calls
	callsA := solA.Spec.Calls
	callsB := solB.Spec.Calls
	for name, cB := range callsB {
		if _, ok := callsA[name]; !ok {
			changes = append(changes, Change{
				Field:    fmt.Sprintf("spec.calls.%s", name),
				Type:     "added",
				NewValue: normalizeCall(cB),
			})
		}
	}
	for name, cA := range callsA {
		if _, ok := callsB[name]; !ok {
			changes = append(changes, Change{
				Field:    fmt.Sprintf("spec.calls.%s", name),
				Type:     "removed",
				OldValue: normalizeCall(cA),
			})
		}
	}
	for name, cA := range callsA {
		if cB, ok := callsB[name]; ok {
			compareCall(name, cA, cB, &changes)
		}
	}

	// Compare author-defined template functions
	funcsA := solA.Spec.Functions
	funcsB := solB.Spec.Functions
	for name, fnB := range funcsB {
		if _, ok := funcsA[name]; !ok {
			changes = append(changes, Change{
				Field:    fmt.Sprintf("spec.functions.%s", name),
				Type:     "added",
				NewValue: normalizeFunction(fnB),
			})
		}
	}
	for name, fnA := range funcsA {
		if _, ok := funcsB[name]; !ok {
			changes = append(changes, Change{
				Field:    fmt.Sprintf("spec.functions.%s", name),
				Type:     "removed",
				OldValue: normalizeFunction(fnA),
			})
		}
	}
	for name, fnA := range funcsA {
		if fnB, ok := funcsB[name]; ok {
			compareFunction(name, fnA, fnB, &changes)
		}
	}

	// Compare actions
	var actionsA, actionsB map[string]*action.Action
	if solA.Spec.HasWorkflow() && solA.Spec.Workflow.Actions != nil {
		actionsA = solA.Spec.Workflow.Actions
	}
	if solB.Spec.HasWorkflow() && solB.Spec.Workflow.Actions != nil {
		actionsB = solB.Spec.Workflow.Actions
	}
	compareActionMaps("spec.workflow.actions", actionsA, actionsB, &changes)

	// Compare finally actions
	var finallyA, finallyB map[string]*action.Action
	if solA.Spec.HasWorkflow() && solA.Spec.Workflow.Finally != nil {
		finallyA = solA.Spec.Workflow.Finally
	}
	if solB.Spec.HasWorkflow() && solB.Spec.Workflow.Finally != nil {
		finallyB = solB.Spec.Workflow.Finally
	}
	compareActionMaps("spec.workflow.finally", finallyA, finallyB, &changes)

	// Compare workflow outputs
	var outputsA, outputsB map[string]*action.WorkflowOutput
	if solA.Spec.HasWorkflow() && solA.Spec.Workflow.Outputs != nil {
		outputsA = solA.Spec.Workflow.Outputs
	}
	if solB.Spec.HasWorkflow() && solB.Spec.Workflow.Outputs != nil {
		outputsB = solB.Spec.Workflow.Outputs
	}
	for name, outB := range outputsB {
		if _, ok := outputsA[name]; !ok {
			changes = append(changes, Change{
				Field:    fmt.Sprintf("spec.workflow.outputs.%s", name),
				Type:     "added",
				NewValue: normalizeWorkflowOutput(outB),
			})
		}
	}
	for name, outA := range outputsA {
		if _, ok := outputsB[name]; !ok {
			changes = append(changes, Change{
				Field:    fmt.Sprintf("spec.workflow.outputs.%s", name),
				Type:     "removed",
				OldValue: normalizeWorkflowOutput(outA),
			})
		}
	}
	for name, outA := range outputsA {
		if outB, ok := outputsB[name]; ok {
			compareWorkflowOutput(name, outA, outB, &changes)
		}
	}

	// Compare workflow-level settings when both workflows exist, or emit whole-section diff.
	switch {
	case solA.Spec.HasWorkflow() && solB.Spec.HasWorkflow():
		compareWorkflowSettings(solA.Spec.Workflow, solB.Spec.Workflow, &changes)
	case !solA.Spec.HasWorkflow() && solB.Spec.HasWorkflow():
		changes = append(changes, Change{
			Field:    "spec.workflow",
			Type:     "added",
			NewValue: normalizeWorkflow(solB.Spec.Workflow),
		})
	case solA.Spec.HasWorkflow() && !solB.Spec.HasWorkflow():
		changes = append(changes, Change{
			Field:    "spec.workflow",
			Type:     "removed",
			OldValue: normalizeWorkflow(solA.Spec.Workflow),
		})
	}

	// Compare test cases
	var testsA, testsB map[string]*soltesting.TestCase
	if solA.Spec.Testing != nil && solA.Spec.Testing.Cases != nil {
		testsA = solA.Spec.Testing.Cases
	}
	if solB.Spec.Testing != nil && solB.Spec.Testing.Cases != nil {
		testsB = solB.Spec.Testing.Cases
	}
	for name, tcB := range testsB {
		if _, ok := testsA[name]; !ok {
			changes = append(changes, Change{
				Field:    fmt.Sprintf("spec.testing.cases.%s", name),
				Type:     "added",
				NewValue: normalizeTestCase(tcB),
			})
		}
	}
	for name, tcA := range testsA {
		if _, ok := testsB[name]; !ok {
			changes = append(changes, Change{
				Field:    fmt.Sprintf("spec.testing.cases.%s", name),
				Type:     "removed",
				OldValue: normalizeTestCase(tcA),
			})
		}
	}
	for name, tcA := range testsA {
		if tcB, ok := testsB[name]; ok {
			compareTestCase(name, tcA, tcB, &changes)
		}
	}

	// Compare testing config when both testing blocks exist, or emit whole-section diff.
	switch {
	case solA.Spec.Testing != nil && solB.Spec.Testing != nil:
		compareTestConfig(solA.Spec.Testing.Config, solB.Spec.Testing.Config, &changes)
	case solA.Spec.Testing == nil && solB.Spec.Testing != nil:
		changes = append(changes, Change{
			Field:    "spec.testing",
			Type:     "added",
			NewValue: normalizeTestSuite(solB.Spec.Testing),
		})
	case solA.Spec.Testing != nil && solB.Spec.Testing == nil:
		changes = append(changes, Change{
			Field:    "spec.testing",
			Type:     "removed",
			OldValue: normalizeTestSuite(solA.Spec.Testing),
		})
	}

	// Sort changes for deterministic output
	sort.Slice(changes, func(i, j int) bool {
		if changes[i].Field != changes[j].Field {
			return changes[i].Field < changes[j].Field
		}
		return changes[i].Type < changes[j].Type
	})

	// Count by type
	added, removed, changed := 0, 0, 0
	for _, c := range changes {
		switch c.Type {
		case "added":
			added++
		case "removed":
			removed++
		case "changed":
			changed++
		}
	}

	return &Result{
		Changes: changes,
		Summary: Summary{
			Total:   len(changes),
			Added:   added,
			Removed: removed,
			Changed: changed,
		},
	}
}

func compareResolver(name string, rA, rB *resolver.Resolver, changes *[]Change) {
	if rA == nil && rB == nil {
		return
	}
	if rA == nil {
		rA = &resolver.Resolver{}
	}
	if rB == nil {
		rB = &resolver.Resolver{}
	}

	prefix := fmt.Sprintf("spec.resolvers.%s", name)
	if rA.Type != rB.Type {
		*changes = append(*changes, Change{
			Field: prefix + ".type", Type: "changed",
			OldValue: string(rA.Type), NewValue: string(rB.Type),
		})
	}
	if rA.Description != rB.Description {
		*changes = append(*changes, Change{
			Field: prefix + ".description", Type: "changed",
			OldValue: rA.Description, NewValue: rB.Description,
		})
	}

	provA := primaryResolverProvider(rA)
	provB := primaryResolverProvider(rB)
	if provA != provB {
		*changes = append(*changes, Change{
			Field: prefix + ".provider", Type: "changed",
			OldValue: provA, NewValue: provB,
		})
	}

	compareBoolField(prefix+".sensitive", rA.Sensitive, rB.Sensitive, changes)
	compareBoolField(prefix+".internal", rA.Internal, rB.Internal, changes)
	compareBoolField(prefix+".explicit", rA.Explicit, rB.Explicit, changes)
	compareBoolField(prefix+".immutable", rA.Immutable, rB.Immutable, changes)
	compareBoolField(prefix+".persist", rA.Persist, rB.Persist, changes)

	mA := normalizeResolver(rA)
	mB := normalizeResolver(rB)
	stripResolverPromotedFields(mA, rB.Resolve == nil)
	stripResolverPromotedFields(mB, rA.Resolve == nil)
	compareDeepValue(prefix, mA, mB, changes)
}

func primaryResolverProvider(r *resolver.Resolver) string {
	if r != nil && r.Resolve != nil && len(r.Resolve.With) > 0 {
		return r.Resolve.With[0].Provider
	}
	return ""
}

func stripResolverPromotedFields(m map[string]any, dropEmptyResolve bool) {
	for _, k := range []string{"type", "description", "sensitive", "internal", "explicit", "immutable", "persist"} {
		delete(m, k)
	}
	resMap, ok := m["resolve"].(map[string]any)
	if !ok {
		return
	}
	withSlice, ok := resMap["with"].([]any)
	if !ok || len(withSlice) == 0 {
		return
	}
	if first, ok := withSlice[0].(map[string]any); ok {
		delete(first, "provider")
		if dropEmptyResolve && len(first) == 0 && len(withSlice) == 1 {
			delete(resMap, "with")
			if len(resMap) == 0 {
				delete(m, "resolve")
			}
		}
	}
}

func compareActionMaps(prefix string, actionsA, actionsB map[string]*action.Action, changes *[]Change) {
	for name, aB := range actionsB {
		if _, ok := actionsA[name]; !ok {
			*changes = append(*changes, Change{
				Field:    fmt.Sprintf("%s.%s", prefix, name),
				Type:     "added",
				NewValue: normalizeAction(aB),
			})
		}
	}
	for name, aA := range actionsA {
		if _, ok := actionsB[name]; !ok {
			*changes = append(*changes, Change{
				Field:    fmt.Sprintf("%s.%s", prefix, name),
				Type:     "removed",
				OldValue: normalizeAction(aA),
			})
		}
	}
	for name, aA := range actionsA {
		if aB, ok := actionsB[name]; ok {
			compareAction(fmt.Sprintf("%s.%s", prefix, name), aA, aB, changes)
		}
	}
}

func compareAction(prefix string, aA, aB *action.Action, changes *[]Change) {
	if aA == nil && aB == nil {
		return
	}
	if aA == nil {
		aA = &action.Action{}
	}
	if aB == nil {
		aB = &action.Action{}
	}

	if aA.Provider != aB.Provider {
		*changes = append(*changes, Change{
			Field: prefix + ".provider", Type: "changed",
			OldValue: aA.Provider, NewValue: aB.Provider,
		})
	}
	if aA.Description != aB.Description {
		*changes = append(*changes, Change{
			Field: prefix + ".description", Type: "changed",
			OldValue: aA.Description, NewValue: aB.Description,
		})
	}

	compareBoolField(prefix+".sensitive", aA.Sensitive, aB.Sensitive, changes)
	compareBoolField(prefix+".explicit", aA.Explicit, aB.Explicit, changes)
	compareBoolField(prefix+".internal", aA.Internal, aB.Internal, changes)

	mA := normalizeAction(aA)
	mB := normalizeAction(aB)
	for _, k := range []string{"provider", "description", "sensitive", "explicit", "internal"} {
		delete(mA, k)
		delete(mB, k)
	}
	compareDeepValue(prefix, mA, mB, changes)
}

func compareCall(name string, cA, cB *spec.Call, changes *[]Change) {
	if cA == nil && cB == nil {
		return
	}
	if cA == nil {
		cA = &spec.Call{}
	}
	if cB == nil {
		cB = &spec.Call{}
	}

	prefix := fmt.Sprintf("spec.calls.%s", name)
	if cA.Provider != cB.Provider {
		*changes = append(*changes, Change{
			Field: prefix + ".provider", Type: "changed",
			OldValue: cA.Provider, NewValue: cB.Provider,
		})
	}
	if cA.Description != cB.Description {
		*changes = append(*changes, Change{
			Field: prefix + ".description", Type: "changed",
			OldValue: cA.Description, NewValue: cB.Description,
		})
	}
	compareBoolField(prefix+".dedup", cA.Dedup, cB.Dedup, changes)

	mA := normalizeCall(cA)
	mB := normalizeCall(cB)
	for _, k := range []string{"provider", "description", "dedup"} {
		delete(mA, k)
		delete(mB, k)
	}
	compareDeepValue(prefix, mA, mB, changes)
}

func compareFunction(name string, fnA, fnB *spec.Function, changes *[]Change) {
	if fnA == nil && fnB == nil {
		return
	}
	if fnA == nil {
		fnA = &spec.Function{}
	}
	if fnB == nil {
		fnB = &spec.Function{}
	}

	prefix := fmt.Sprintf("spec.functions.%s", name)
	if fnA.Description != fnB.Description {
		*changes = append(*changes, Change{
			Field: prefix + ".description", Type: "changed",
			OldValue: fnA.Description, NewValue: fnB.Description,
		})
	}

	mA := normalizeFunction(fnA)
	mB := normalizeFunction(fnB)
	delete(mA, "description")
	delete(mB, "description")
	compareDeepValue(prefix, mA, mB, changes)
}

func compareWorkflowOutput(name string, outA, outB *action.WorkflowOutput, changes *[]Change) {
	if outA == nil && outB == nil {
		return
	}
	if outA == nil {
		outA = &action.WorkflowOutput{}
	}
	if outB == nil {
		outB = &action.WorkflowOutput{}
	}

	prefix := fmt.Sprintf("spec.workflow.outputs.%s", name)
	if outA.Description != outB.Description {
		*changes = append(*changes, Change{
			Field: prefix + ".description", Type: "changed",
			OldValue: outA.Description, NewValue: outB.Description,
		})
	}
	compareBoolField(prefix+".sensitive", outA.Sensitive, outB.Sensitive, changes)

	mA := normalizeWorkflowOutput(outA)
	mB := normalizeWorkflowOutput(outB)
	delete(mA, "description")
	delete(mB, "description")
	delete(mA, "sensitive")
	delete(mB, "sensitive")
	compareDeepValue(prefix, mA, mB, changes)
}

func compareWorkflowSettings(wfA, wfB *action.Workflow, changes *[]Change) {
	if wfA == nil || wfB == nil {
		return
	}
	envA := yamlStructToMap(wfA.Env)
	envB := yamlStructToMap(wfB.Env)
	if len(envA) > 0 || len(envB) > 0 {
		compareDeepValue("spec.workflow.env", envA, envB, changes)
	}

	hasDirA := wfA.DefaultOutputDir != nil
	hasDirB := wfB.DefaultOutputDir != nil
	switch {
	case !hasDirA && hasDirB:
		*changes = append(*changes, Change{
			Field: "spec.workflow.defaultOutputDir", Type: "added",
			NewValue: yamlValueToAny(wfB.DefaultOutputDir),
		})
	case hasDirA && !hasDirB:
		*changes = append(*changes, Change{
			Field: "spec.workflow.defaultOutputDir", Type: "removed",
			OldValue: yamlValueToAny(wfA.DefaultOutputDir),
		})
	case hasDirA && hasDirB:
		compareDeepValue("spec.workflow.defaultOutputDir", yamlValueToAny(wfA.DefaultOutputDir), yamlValueToAny(wfB.DefaultOutputDir), changes)
	}

	if wfA.ResultSchemaMode != wfB.ResultSchemaMode {
		*changes = append(*changes, Change{
			Field: "spec.workflow.resultSchemaMode", Type: "changed",
			OldValue: string(wfA.ResultSchemaMode), NewValue: string(wfB.ResultSchemaMode),
		})
	}
}

func compareTestCase(name string, tcA, tcB *soltesting.TestCase, changes *[]Change) {
	if tcA == nil && tcB == nil {
		return
	}
	if tcA == nil {
		tcA = &soltesting.TestCase{}
	}
	if tcB == nil {
		tcB = &soltesting.TestCase{}
	}

	prefix := fmt.Sprintf("spec.testing.cases.%s", name)
	if tcA.Description != tcB.Description {
		*changes = append(*changes, Change{
			Field: prefix + ".description", Type: "changed",
			OldValue: tcA.Description, NewValue: tcB.Description,
		})
	}
	compareBoolField(prefix+".expectFailure", tcA.ExpectFailure, tcB.ExpectFailure, changes)

	mA := normalizeTestCase(tcA)
	mB := normalizeTestCase(tcB)
	delete(mA, "description")
	delete(mB, "description")
	delete(mA, "expectFailure")
	delete(mB, "expectFailure")
	compareDeepValue(prefix, mA, mB, changes)
}

func compareTestConfig(cfgA, cfgB *soltesting.TestConfig, changes *[]Change) {
	switch {
	case cfgA == nil && cfgB == nil:
		return
	case cfgA == nil && cfgB != nil:
		*changes = append(*changes, Change{
			Field: "spec.testing.config", Type: "added",
			NewValue: normalizeTestConfig(cfgB),
		})
	case cfgA != nil && cfgB == nil:
		*changes = append(*changes, Change{
			Field: "spec.testing.config", Type: "removed",
			OldValue: normalizeTestConfig(cfgA),
		})
	default:
		compareDeepValue("spec.testing.config", normalizeTestConfig(cfgA), normalizeTestConfig(cfgB), changes)
	}
}

func compareBoolField(field string, a, b bool, changes *[]Change) {
	if a != b {
		*changes = append(*changes, Change{
			Field: field, Type: "changed",
			OldValue: a, NewValue: b,
		})
	}
}

func compareDeepValue(prefix string, a, b any, changes *[]Change) {
	mA, okA := a.(map[string]any)
	mB, okB := b.(map[string]any)
	if okA && okB {
		if len(mA) == 0 && len(mB) == 0 {
			return
		}
		keySet := make(map[string]struct{}, len(mA)+len(mB))
		for k := range mA {
			keySet[k] = struct{}{}
		}
		for k := range mB {
			keySet[k] = struct{}{}
		}
		keys := make([]string, 0, len(keySet))
		for k := range keySet {
			keys = append(keys, k)
		}
		slices.Sort(keys)

		for _, k := range keys {
			path := prefix + "." + k
			va, inA := mA[k]
			vb, inB := mB[k]
			switch {
			case !inA && inB:
				*changes = append(*changes, Change{Field: path, Type: "added", NewValue: vb})
			case inA && !inB:
				*changes = append(*changes, Change{Field: path, Type: "removed", OldValue: va})
			default:
				compareDeepValue(path, va, vb, changes)
			}
		}
		return
	}

	sA, okSA := a.([]any)
	sB, okSB := b.([]any)
	if okSA && okSB {
		if (len(sA) > 0 || len(sB) > 0) && isObjectSlice(sA) && isObjectSlice(sB) {
			common := min(len(sA), len(sB))
			for i := range common {
				compareDeepValue(fmt.Sprintf("%s[%d]", prefix, i), sA[i], sB[i], changes)
			}
			for i := common; i < len(sA); i++ {
				*changes = append(*changes, Change{
					Field:    fmt.Sprintf("%s[%d]", prefix, i),
					Type:     "removed",
					OldValue: sA[i],
				})
			}
			for i := common; i < len(sB); i++ {
				*changes = append(*changes, Change{
					Field:    fmt.Sprintf("%s[%d]", prefix, i),
					Type:     "added",
					NewValue: sB[i],
				})
			}
			return
		}
	}

	if !deepValuesEqual(a, b) {
		*changes = append(*changes, Change{
			Field:    prefix,
			Type:     "changed",
			OldValue: a,
			NewValue: b,
		})
	}
}

func isObjectSlice(s []any) bool {
	for _, elem := range s {
		if elem == nil {
			continue
		}
		if _, ok := elem.(map[string]any); !ok {
			return false
		}
	}
	return true
}

func deepValuesEqual(a, b any) bool {
	if eq, ok := numericEqual(a, b); ok {
		return eq
	}
	if sA, okA := a.([]any); okA {
		if sB, okB := b.([]any); okB {
			if len(sA) != len(sB) {
				return false
			}
			for i := range sA {
				if !deepValuesEqual(sA[i], sB[i]) {
					return false
				}
			}
			return true
		}
	}
	return reflect.DeepEqual(a, b)
}

type numericValue struct {
	signed   int64
	unsigned uint64
	float    float64
	raw      string
	kind     uint8 // 0 = signed, 1 = unsigned, 2 = float, 3 = json.Number
}

func asNumericValue(v any) (numericValue, bool) {
	switch n := v.(type) {
	case int:
		return numericValue{signed: int64(n), kind: 0}, true
	case int8:
		return numericValue{signed: int64(n), kind: 0}, true
	case int16:
		return numericValue{signed: int64(n), kind: 0}, true
	case int32:
		return numericValue{signed: int64(n), kind: 0}, true
	case int64:
		return numericValue{signed: n, kind: 0}, true
	case uint:
		return numericValue{unsigned: uint64(n), kind: 1}, true
	case uint8:
		return numericValue{unsigned: uint64(n), kind: 1}, true
	case uint16:
		return numericValue{unsigned: uint64(n), kind: 1}, true
	case uint32:
		return numericValue{unsigned: uint64(n), kind: 1}, true
	case uint64:
		return numericValue{unsigned: n, kind: 1}, true
	case float32:
		return numericValue{float: float64(n), kind: 2}, true
	case float64:
		return numericValue{float: n, kind: 2}, true
	case json.Number:
		return numericValue{raw: string(n), kind: 3}, true
	default:
		return numericValue{}, false
	}
}

func numericToRat(n numericValue) (*big.Rat, bool) {
	switch n.kind {
	case 0:
		return new(big.Rat).SetInt64(n.signed), true
	case 1:
		return new(big.Rat).SetInt(new(big.Int).SetUint64(n.unsigned)), true
	case 2:
		if math.IsNaN(n.float) || math.IsInf(n.float, 0) {
			return nil, false
		}
		return new(big.Rat).SetFloat64(n.float), true
	case 3:
		r, ok := new(big.Rat).SetString(n.raw)
		return r, ok
	default:
		return nil, false
	}
}

func numericEqual(a, b any) (bool, bool) {
	nA, okA := asNumericValue(a)
	if !okA {
		return false, false
	}
	nB, okB := asNumericValue(b)
	if !okB {
		return false, false
	}

	switch {
	case nA.kind == 0 && nB.kind == 0:
		return nA.signed == nB.signed, true
	case nA.kind == 1 && nB.kind == 1:
		return nA.unsigned == nB.unsigned, true
	case nA.kind == 0 && nB.kind == 1:
		return nA.signed >= 0 && uint64(nA.signed) == nB.unsigned, true
	case nA.kind == 1 && nB.kind == 0:
		return nB.signed >= 0 && uint64(nB.signed) == nA.unsigned, true
	case nA.kind == 2 && nB.kind == 2:
		return nA.float == nB.float, true
	default:
		rA, okRA := numericToRat(nA)
		rB, okRB := numericToRat(nB)
		if !okRA || !okRB {
			return false, true
		}
		return rA.Cmp(rB) == 0, true
	}
}

func isNilValue(v any) bool {
	if v == nil {
		return true
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() { //nolint:exhaustive // only nilable kinds can be nil
	case reflect.Pointer, reflect.Map, reflect.Slice, reflect.Interface, reflect.Func, reflect.Chan:
		return rv.IsNil()
	default:
		return false
	}
}

func yamlValueToAny(v any) any {
	if isNilValue(v) {
		return nil
	}
	raw, err := yaml.Marshal(v)
	if err != nil {
		return nil
	}
	var out any
	if err := yaml.Unmarshal(raw, &out); err != nil {
		return nil
	}
	return normalizeYAMLTree(out)
}

func yamlStructToMap(v any) map[string]any {
	decoded := yamlValueToAny(v)
	if m, ok := decoded.(map[string]any); ok {
		return m
	}
	return map[string]any{}
}

func normalizeYAMLTree(v any) any {
	switch val := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(val))
		for k, item := range val {
			out[k] = normalizeYAMLTree(item)
		}
		return out
	case map[any]any:
		out := make(map[string]any, len(val))
		for k, item := range val {
			out[fmt.Sprint(k)] = normalizeYAMLTree(item)
		}
		return out
	case []any:
		out := make([]any, len(val))
		for i, item := range val {
			out[i] = normalizeYAMLTree(item)
		}
		return out
	default:
		return v
	}
}

func normalizeResolver(r *resolver.Resolver) map[string]any {
	m := yamlStructToMap(r)
	delete(m, "name")
	if r == nil || r.Resolve == nil {
		delete(m, "resolve")
	}
	return m
}

func normalizeJSONTree(v any) any {
	switch val := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(val))
		for k, item := range val {
			out[k] = normalizeJSONTree(item)
		}
		return out
	case []any:
		out := make([]any, len(val))
		for i, item := range val {
			out[i] = normalizeJSONTree(item)
		}
		return out
	case json.Number:
		s := string(val)
		if !strings.ContainsAny(s, ".eE") {
			if i, err := strconv.ParseInt(s, 10, 64); err == nil {
				return i
			}
			if u, err := strconv.ParseUint(s, 10, 64); err == nil {
				return u
			}
			return val
		}
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			return f
		}
		return val
	default:
		return v
	}
}

func normalizeAction(a *action.Action) map[string]any {
	if a == nil {
		return map[string]any{}
	}
	var m map[string]any
	if a.ResultSchema != nil {
		aCopy := *a
		aCopy.ResultSchema = nil
		m = yamlStructToMap(&aCopy)
		if schemaBytes, err := json.Marshal(a.ResultSchema); err == nil {
			var schemaVal any
			dec := json.NewDecoder(bytes.NewReader(schemaBytes))
			dec.UseNumber()
			if err := dec.Decode(&schemaVal); err == nil {
				m["resultSchema"] = normalizeJSONTree(schemaVal)
			}
		}
	} else {
		m = yamlStructToMap(a)
	}
	delete(m, "name")
	return m
}

func normalizeCall(c *spec.Call) map[string]any {
	m := yamlStructToMap(c)
	if c == nil || c.Provider == "" {
		delete(m, "provider")
	}
	return m
}

func normalizeFunction(fn *spec.Function) map[string]any {
	m := yamlStructToMap(fn)
	if params, ok := m["params"].([]any); ok {
		for _, elem := range params {
			if pm, ok := elem.(map[string]any); ok && pm["name"] == "" {
				delete(pm, "name")
			}
		}
	}
	return m
}

func normalizeWorkflowOutput(out *action.WorkflowOutput) map[string]any {
	m := yamlStructToMap(out)
	if out == nil || out.Value == nil {
		delete(m, "value")
	}
	return m
}

func normalizeTestCase(tc *soltesting.TestCase) map[string]any {
	m := yamlStructToMap(tc)
	delete(m, "name")
	if tc == nil || tc.Skip.IsZero() {
		delete(m, "skip")
	}
	return m
}

func normalizeTestConfig(cfg *soltesting.TestConfig) map[string]any {
	m := yamlStructToMap(cfg)
	if cfg == nil || !cfg.SkipBuiltins.IsSkipped() {
		delete(m, "skipBuiltins")
	}
	return m
}

func normalizeWorkflow(wf *action.Workflow) map[string]any {
	m := map[string]any{}
	if wf == nil {
		return m
	}
	if len(wf.Env) > 0 {
		m["env"] = yamlStructToMap(wf.Env)
	}
	if wf.DefaultOutputDir != nil {
		m["defaultOutputDir"] = yamlValueToAny(wf.DefaultOutputDir)
	}
	if wf.ResultSchemaMode != "" {
		m["resultSchemaMode"] = string(wf.ResultSchemaMode)
	}
	if len(wf.Actions) > 0 {
		actions := make(map[string]any, len(wf.Actions))
		for k, act := range wf.Actions {
			actions[k] = normalizeAction(act)
		}
		m["actions"] = actions
	}
	if len(wf.Finally) > 0 {
		finally := make(map[string]any, len(wf.Finally))
		for k, act := range wf.Finally {
			finally[k] = normalizeAction(act)
		}
		m["finally"] = finally
	}
	if len(wf.Outputs) > 0 {
		outputs := make(map[string]any, len(wf.Outputs))
		for k, out := range wf.Outputs {
			outputs[k] = normalizeWorkflowOutput(out)
		}
		m["outputs"] = outputs
	}
	return m
}

func normalizeTestSuite(ts *soltesting.TestSuite) map[string]any {
	m := map[string]any{}
	if ts == nil {
		return m
	}
	if ts.Config != nil {
		m["config"] = normalizeTestConfig(ts.Config)
	}
	if len(ts.Cases) > 0 {
		cases := make(map[string]any, len(ts.Cases))
		for k, tc := range ts.Cases {
			cases[k] = normalizeTestCase(tc)
		}
		m["cases"] = cases
	}
	return m
}

// CompareFiles loads two solution files and compares them structurally.
func CompareFiles(ctx context.Context, pathA, pathB string) (*Result, error) {
	solA, err := inspect.LoadSolution(ctx, pathA)
	if err != nil {
		return nil, fmt.Errorf("loading solution A (%s): %w", pathA, err)
	}

	solB, err := inspect.LoadSolution(ctx, pathB)
	if err != nil {
		return nil, fmt.Errorf("loading solution B (%s): %w", pathB, err)
	}

	result := Compare(solA, solB)
	result.PathA = pathA
	result.PathB = pathB

	return result, nil
}
